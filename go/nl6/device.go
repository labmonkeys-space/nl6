/*
 * © 2025 Sharon Aicler (saichler@gmail.com)
 *
 * Layer 8 Ecosystem is licensed under the Apache License, Version 2.0.
 * You may obtain a copy of the License at:
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package main

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// makeDeviceID builds a device ID from an IP and an optional device-type slug.
// When slug is empty the ID is just the IP; otherwise it is "<slug>-<ip>"
// (e.g. "cisco-catalyst-9500-10.0.0.1"). The "device-" prefix is intentionally
// omitted so the ID reflects the device identity directly.
func makeDeviceID(ip net.IP, typeSlug string) string {
	if typeSlug == "" {
		return ip.String()
	}
	return fmt.Sprintf("%s-%s", typeSlug, ip.String())
}

// The three ways a start IP is refused. Each is a sentinel so a test can
// errors.Is the kind without matching message text.
var (
	errStartIPRequired = errors.New("start_ip is required")
	errStartIPInvalid  = errors.New("invalid start IP address")
	errStartIPNotIPv4  = errors.New("start IP address must be IPv4")
)

// startIPError is the classified refusal of a creation batch's start IP. It is
// the one error type both creation paths (REST and -auto-start-ip) produce for
// a bad start_ip, and the REST boundary maps it to 400 through the
// PublicMessage interface arm in createDevicesErrorResponse (nl6#942).
//
// Unlike resourceFileError it has ONE rendering for log and HTTP body, capped.
// A resource fault's log line needs the whole resolved path; nothing in a bad
// start_ip beyond the first few hundred bytes is diagnostic, and the value is
// caller data of up to the request body limit, so an uncapped log rendering
// was a ~360 KiB log line per unauthenticated request.
type startIPError struct {
	Value string // the caller's start_ip, verbatim
	kind  error  // one of the errStartIP* sentinels
}

// Error renders the kind, then the value strconv.Quote'd so a trailing space,
// a tab or a pasted file name is visible, and capped like the resource_file
// 400 class. Quote escapes every non-printable rune, the bidi and zero-width
// formatting runes included, so a newline cannot forge a log line and U+202E
// cannot reorder the rendered text.
func (e *startIPError) Error() string {
	if e.kind == errStartIPRequired {
		return e.kind.Error()
	}
	return truncateForMessage(e.kind.Error()+": "+strconv.Quote(e.Value), maxResourceMessageBytes)
}

// PublicMessage is Error(): the rendering is already safe for an HTTP body.
func (e *startIPError) PublicMessage() string { return e.Error() }

func (e *startIPError) Unwrap() error { return e.kind }

// parseStartIP is THE start_ip predicate. It accepts an IPv4 address only and
// returns it in its 4-byte form, the shape nextHost and PreAllocateTunInterfaces
// work on.
//
// IPv4 only because the simulator is: TUN addressing, host routes, the DNS
// reverse zone and the chassis MAC all derive from an IPv4. net.ParseIP alone
// accepted "2001:db8::1", and the batch then walked ONE address: nextHost
// returns a non-IPv4 input unchanged, pre-allocation refused it but the batch
// only logged that, and every iteration after the first found the address in
// deviceIPs and counted it as a success (nl6#942).
//
// netip and not net.ParseIP(s).To4(): To4 also accepts the IPv4-mapped IPv6
// literal "::ffff:10.42.0.3", which would then be logged and echoed as the
// batch's start IP in a form no other part of the simulator spells. Addr.Is4
// is false for it, so every IPv6 literal is refused the same way.
func parseStartIP(s string) (net.IP, error) {
	if s == "" {
		return nil, &startIPError{Value: s, kind: errStartIPRequired}
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return nil, &startIPError{Value: s, kind: errStartIPInvalid}
	}
	if !addr.Is4() {
		return nil, &startIPError{Value: s, kind: errStartIPNotIPv4}
	}
	v4 := addr.As4()
	return net.IP(v4[:]), nil
}

func (sm *SimulatorManager) CreateDevices(startIP string, count int, netmask string, resourceFile string, v3Config *SNMPv3Config, roundRobin bool, category string, snmpPort int, seed *ExportSeed) error {
	_, err := sm.CreateDevicesWithOptions(startIP, count, netmask, resourceFile, v3Config, true, 0, roundRobin, category, snmpPort, seed)
	return err
}

// resolveCreateResources loads the resource set(s) a create-devices call needs:
// every round-robin device type when roundRobin is set, otherwise the single
// named file (or the manager's default set when none is named).
//
// It is a function rather than inline code in CreateDevicesWithOptions so the
// nl6#538 classification decisions it makes are reachable from a test:
// CreateDevicesWithOptions refuses to run without root, which puts the whole
// block behind a privilege check on a developer machine.
//
// The rule it enforces: an ABSENT round-robin device type is skipped, an
// INVALID one fails the call.
func (sm *SimulatorManager) resolveCreateResources(roundRobin bool, category, resourceFile string) (
	resources *DeviceResources, roundRobinResources []*DeviceResources, roundRobinResourceFiles []string, err error) {

	if roundRobin {
		// Filter device types by category if specified
		rrTypes := RoundRobinDeviceTypes
		if category != "" {
			var filtered []string
			for _, rrFile := range RoundRobinDeviceTypes {
				name := strings.TrimSuffix(rrFile, ".json")
				if getDeviceCategoryFromName(name) == category {
					filtered = append(filtered, rrFile)
				}
			}
			// A category matching nothing is caller data that is wrong, and it
			// is REJECTED. Falling through to the unfiltered list built the
			// batch from every device type in the fleet — the same "silently
			// changes the device-type mix the caller asked for" failure that
			// makes an invalid type abort — and the log line then printed the
			// requested category beside the unfiltered count, so the
			// substitution was invisible there too.
			if len(filtered) == 0 {
				return nil, nil, nil, invalidResource("category",
					"no round robin device type belongs to category %q", category)
			}
			rrTypes = filtered
			log.Printf("Round Robin mode enabled for category %q - %d device types", category, len(rrTypes))
		} else {
			log.Printf("Round Robin mode enabled - loading %d device type resources...", len(rrTypes))
		}
		for _, rrFile := range rrTypes {
			res, loadErr := sm.LoadSpecificResources(rrFile)
			if loadErr != nil {
				// Skipping is for an ABSENT device type ONLY (nl6#538): a
				// tree that ships some types but not all is ordinary, and a
				// batch-wide round-robin request must still work on it.
				//
				// EVERY other failure aborts the batch, not just an invalid
				// one: an unreadable file or an unlistable directory is not
				// evidence that the type is unshipped, and continuing past it
				// silently changes the device-type MIX the caller asked for.
				// That is a deliberate widening — such a fault used to warn
				// and skip.
				if !errors.Is(loadErr, errResourceNotFound) {
					return nil, nil, nil, fmt.Errorf("failed to load round robin resource %s: %w", rrFile, loadErr)
				}
				log.Printf("WARNING: Failed to load round robin resource %s: %v", rrFile, loadErr)
				continue
			}
			roundRobinResources = append(roundRobinResources, res)
			roundRobinResourceFiles = append(roundRobinResourceFiles, rrFile)
		}
		if len(roundRobinResources) == 0 {
			// Classified, not bare. Each INDIVIDUAL absent type is a
			// not-found fault the REST boundary answers 400; a batch in which
			// they are ALL absent — a trimmed resource tree, or a category
			// matching only unshipped types — is the same fault, and answering
			// it 500 with an opaque message told the caller the server broke.
			return nil, nil, nil, notFoundResource("round robin",
				"none of the %d requested round robin device type(s) is shipped; "+
					"no resource directory or file exists for any of them", len(rrTypes))
		}
		log.Printf("Loaded %d round robin device types", len(roundRobinResources))
		return nil, roundRobinResources, roundRobinResourceFiles, nil
	}

	// Load the specified resource file if provided (for non-round-robin mode)
	if resourceFile != "" {
		res, loadErr := sm.LoadSpecificResources(resourceFile)
		if loadErr != nil {
			// %w, not %v: this is the non-round-robin REST path and so the
			// most likely route to a 400. %v flattens the chain and
			// errors.As at the handler silently returns false.
			return nil, nil, nil, fmt.Errorf("failed to load resource file %s: %w", resourceFile, loadErr)
		}
		return res, nil, nil, nil
	}

	// No resource_file: the startup default. Resolved THROUGH the cache under
	// defaultResourceKey (nl6#519), so that a reload covers the profile the
	// whole -auto-start-ip fleet and every plain REST create serve from, and so
	// that a create naming "asr9k.json" explicitly and one naming nothing share
	// ONE object. sm.deviceResources is read only when loadDefaultResources
	// took the createDefaultResources fallback, which is never in the cache.
	if sm.defaultResourceKey != "" {
		res, loadErr := sm.LoadSpecificResources(sm.defaultResourceKey)
		if loadErr != nil {
			return nil, nil, nil, fmt.Errorf("failed to load default resource file %s: %w", sm.defaultResourceKey, loadErr)
		}
		return res, nil, nil, nil
	}
	return sm.deviceResources, nil, nil, nil
}

// errCreateBatchInProgress is the sentinel a concurrent device-creation batch is
// refused with. Same shape as errResourceInvalid (nl6#538): a package-level
// sentinel, wrapped with %w so the message can carry the in-progress batch's
// numbers, and tested with errors.Is at the REST boundary. That is what keeps
// the refusal a 409 and stops it being confused with the 400 a bad request gets
// or the 500 an unclassified fault gets.
var errCreateBatchInProgress = errors.New("device creation already in progress")

// createBatchInfo identifies the batch holding createBatchGate. Immutable once
// published; the holder publishes it before it proceeds and clears it before it
// unlocks, so a refusal either sees the batch that is actually in the way or
// sees nothing at all — never a previous batch's numbers (review R7).
type createBatchInfo struct {
	id      int64
	count   int
	started time.Time
}

// geteuid is os.Geteuid, indirected for ONE reason: the privilege check sits
// ABOVE the currentIP rewind and the IP walk, so on an unprivileged host a batch
// returns before it reaches the half of the window nl6#565 is about. A test that
// has to observe the gate there fakes this, in both directions — it also fakes
// NON-root, so the privilege-rejection path is exercised on a root CI container
// instead of skipping (review R5). Never reassigned outside tests.
var geteuid = os.Geteuid

// createBatchStage names a point inside the gated body at which a test may
// observe the gate. The three that matter are entry, the far side of the
// pre-allocation reservation, and the instant before the IP walk — which is the
// one that separates nl6#565 from nl6#556: the reservation reserves the TUN
// index, but currentIP is consumed by the WALK.
type createBatchStage int

const (
	stageBatchEntered createBatchStage = iota
	stageAfterReservation
	stageBeforeIPWalk
)

func (s createBatchStage) String() string {
	switch s {
	case stageBatchEntered:
		return "entered"
	case stageAfterReservation:
		return "after-reservation"
	case stageBeforeIPWalk:
		return "before-ip-walk"
	}
	return "unknown"
}

// createBatchStageProbe is nil in production and set only by a test, before a
// batch starts. A non-nil error from it ABORTS the batch through the ordinary
// error return, so the deferred release still runs.
//
// This seam exists because the alternative is no coverage: reaching the IP walk
// needs root AND a Linux TUN device, and every test that "verified" the gate
// without it was verifying a mirror of the code rather than the code (review R1,
// R2). It is the smallest seam that lets a test stand at a named point inside a
// real batch and ask whether the gate is held.
var createBatchStageProbe func(createBatchStage) error

func probeCreateBatchStage(stage createBatchStage) error {
	if createBatchStageProbe == nil {
		return nil
	}
	return createBatchStageProbe(stage)
}

// createBatchSeedProbe is nil in production and set only by a test, before a
// batch starts. It receives the seed the batch was called with, so a test can
// post a request to the create handler and read what the handler passed on.
var createBatchSeedProbe func(*ExportSeed)

// tryEnterCreateBatch takes the one-batch-at-a-time gate WITHOUT blocking, and
// returns the release func on success.
//
// Fail fast rather than queue (nl6#565, the maintainer's decision): a
// 30k-device batch would make a small create wait minutes with no feedback, and
// an HTTP client that times out mid-wait turns a clean queue into an ambiguous
// failure — did the batch run or not?
//
// The refusal names the batch that is in the way from createBatchInfo, never
// from deviceCreateTotal / deviceCreateProgress: those are written inside the
// batch and never reset, so reading them could report a FINISHED batch's numbers
// as a running batch's (review R7).
//
// Two properties of the returned func, both from review R8: it is idempotent (a
// second Unlock of a sync.Mutex is `fatal error: unlock of unlocked mutex`,
// which no recover() catches and which would take the whole simulator down), and
// the REFUSAL path returns a no-op rather than nil, so a caller that ignores the
// error and calls it does not nil-panic.
func (sm *SimulatorManager) tryEnterCreateBatch(count int) (func(), error) {
	if sm.createBatchGate.TryLock() {
		info := &createBatchInfo{id: sm.createBatchSeq.Add(1), count: count, started: time.Now()}
		sm.createBatch.Store(info)
		var once sync.Once
		return func() {
			once.Do(func() {
				// Clear BEFORE the unlock: after it, the info belongs to
				// whichever batch got in next.
				sm.createBatch.Store(nil)
				sm.createBatchGate.Unlock()
			})
		}, nil
	}
	return func() {}, sm.createBatchRefusal()
}

// resourceReloadInfo identifies a profile reload holding createBatchGate
// (nl6#519). Published by ReloadResources after its TryLock and cleared before
// its Unlock, exactly like createBatchInfo, so a refusal names the holder that
// is actually in the way.
type resourceReloadInfo struct {
	started time.Time
}

// deleteAllInfo identifies a delete-all holding createBatchGate for its
// teardown. Published and cleared like resourceReloadInfo.
type deleteAllInfo struct {
	started time.Time
}

// createBatchRefusal composes the errCreateBatchInProgress error for a caller
// that found createBatchGate held. Shared by tryEnterCreateBatch, by
// ReloadResources and by DeleteAllDevices. The last two hold the
// gate without being a batch and so must not go through tryEnterCreateBatch's
// token publish.
//
// THE DIAGNOSIS NAMES THE HOLDER'S KIND. A gate held by a reload is not a
// batch: there is no IP cursor at stake and nothing to wait minutes for, so
// telling a colliding create "another batch is running" with the cursor
// remedy would be a false diagnosis (nl6#519 review). The same holds for a
// delete-all. The batch branch is checked FIRST so a real batch is never
// misreported as another holder.
func (sm *SimulatorManager) createBatchRefusal() error {
	const remedy = "retry once it finishes. Device IP allocation is a shared cursor, so a second " +
		"concurrent batch would hand out overlapping addresses and silently create fewer devices " +
		"than requested (nl6#565)"
	// nil is reachable and is not an error: the holder is between its TryLock
	// and its Store, or between its clear and its Unlock. Say less rather than
	// inventing numbers.
	if running := sm.createBatch.Load(); running != nil {
		return fmt.Errorf("%w: batch #%d (%d devices, started %s ago) is running; %s",
			errCreateBatchInProgress, running.id, running.count,
			time.Since(running.started).Round(time.Millisecond), remedy)
	}
	if reload := sm.resourceReload.Load(); reload != nil {
		return fmt.Errorf("%w: a profile reload (POST /api/v1/resources/reload, started %s ago) holds "+
			"the device-creation gate for the duration of its evict; retry in a moment (nl6#519)",
			errCreateBatchInProgress, time.Since(reload.started).Round(time.Millisecond))
	}
	if deleteAll := sm.deleteAll.Load(); deleteAll != nil {
		return fmt.Errorf("%w: a delete-all (DELETE /api/v1/devices, started %s ago) holds "+
			"the device-creation gate for the duration of its teardown; retry once it finishes",
			errCreateBatchInProgress, time.Since(deleteAll.started).Round(time.Millisecond))
	}
	return fmt.Errorf("%w: another holder of the device-creation gate is running; %s", errCreateBatchInProgress, remedy)
}

// CreateDevicesWithOptions creates devices with optional pre-allocation control.
// `seed`, when non-nil, populates every created device's `flowConfig` /
// `trapConfig` / `syslogConfig` pointer fields with a copy of the seed's
// non-nil blocks (per-device-export-config phase 3).
// Returns the number of devices that were actually created (successCount),
// which can be less than `count` when some devices fail to start (e.g. a
// listener bind error under resource pressure at scale). Callers that care
// about partial failure — notably the REST handler — should compare the
// returned count against the requested `count`.
//
// ONE BATCH AT A TIME (nl6#565). This wrapper exists only to hold
// createBatchGate across the ENTIRE batch: the reservation and the IP walk are
// both inside createDevicesWithOptionsLocked, so there is no point at which an
// early release could be written. `defer` and not a tail call, so the gate is
// released on a panic too.
//
// NOT REENTRANT. It is a try-lock, so a batch that reached this function again
// from inside itself would refuse ITSELF with a 409-shaped error rather than
// deadlocking or failing loudly. There is no such caller today (the two are the
// REST handler and CreateDevices), and the batch info token threaded into the
// locked body is what keeps a future one from bypassing the wrapper by accident.
//
// The gate sits ABOVE everything, the freeze check and the nl6#538 resource
// resolution included, deliberately: a concurrency verdict must not depend on
// caller data, and a caller who fires two creates in parallel needs to hear
// about the collision first. It does not reorder the FR35/FR38 interlock — the
// isCreatingDevices publish still precedes the freeze check inside.
func (sm *SimulatorManager) CreateDevicesWithOptions(startIP string, count int, netmask string, resourceFile string, v3Config *SNMPv3Config, preAllocate bool, maxWorkers int, roundRobin bool, category string, snmpPort int, seed *ExportSeed) (int, error) {
	release, err := sm.tryEnterCreateBatch(count)
	if err != nil {
		return 0, err
	}
	defer release()

	return sm.createDevicesWithOptionsLocked(sm.createBatch.Load(), startIP, count, netmask, resourceFile, v3Config, preAllocate, maxWorkers, roundRobin, category, snmpPort, seed)
}

// createDevicesWithOptionsLocked is CreateDevicesWithOptions' body, run with
// createBatchGate held for its whole duration.
//
// `batch` is the token the wrapper obtained from tryEnterCreateBatch. It carries
// the gate requirement in the signature — nothing else can produce one — and
// names the batch in the log so two batches in one log file are separable.
func (sm *SimulatorManager) createDevicesWithOptionsLocked(batch *createBatchInfo, startIP string, count int, netmask string, resourceFile string, v3Config *SNMPv3Config, preAllocate bool, maxWorkers int, roundRobin bool, category string, snmpPort int, seed *ExportSeed) (int, error) {
	if createBatchSeedProbe != nil {
		createBatchSeedProbe(seed)
	}
	if err := probeCreateBatchStage(stageBatchEntered); err != nil {
		return 0, err
	}

	if snmpPort == 0 {
		snmpPort = DEFAULT_SNMP_PORT
	}

	// start_ip is judged HERE, under the gate but before the batch publishes
	// itself: it reads no server state, and a refused request must not flicker
	// a batch of `count` devices (isCreatingDevices, deviceCreateTotal,
	// create_batch_in_progress on GET /api/v1/status) that never existed, nor
	// refuse a concurrent freezeFleet for the duration of its own 400.
	//
	// This is the ONLY start_ip check, for both callers (the REST handler and
	// the -auto-start-ip batch, which also fails fast on it at flag time). It
	// sits in the batch and not in the handler so the create gate is judged
	// first: a concurrency verdict must not depend on caller data
	// (context/device-creation-batching.md). nl6#941 briefly added a handler
	// copy that answered 400 before the gate; nl6#942 replaced both copies with
	// the typed error createDevicesErrorResponse maps to 400.
	ip, err := parseStartIP(startIP)
	if err != nil {
		return 0, err
	}

	// Publish creation-in-progress BEFORE the freeze check (FR35/FR38
	// interlock): freezeFleet refuses while isCreatingDevices is set, so
	// whichever of {batch, freeze} commits first wins and the other side
	// observes it — a freeze can never land mid-batch. On freeze rejection
	// the deferred Store(false) clears the flag again. Also covers the
	// auto-start batch — a window's fleet is immutable; late devices
	// surface via the scenario's arm-time excluded set instead.
	sm.isCreatingDevices.Store(true)
	sm.deviceCreateProgress.Store(0)
	sm.deviceCreateTotal.Store(count)
	defer sm.isCreatingDevices.Store(false)

	if err := sm.fleetFreezeCheck(); err != nil {
		return 0, err
	}

	// EVERY caller-data check runs before ANY resource is committed (nl6#538).
	//
	// This used to sit below pre-allocation, so a request for 10+ devices
	// naming a bad resource_file allocated the whole TUN pool and only then
	// answered 400 — and never released it, leaving sm.tunPoolSize non-zero for
	// the next call. There is no ordering dependency the other way:
	// resolveCreateResources reads only the filesystem and the resource cache.
	resources, roundRobinResources, roundRobinResourceFiles, err := sm.resolveCreateResources(roundRobin, category, resourceFile)
	if err != nil {
		return 0, err
	}

	// A caller-given sys_name is claimed here, the last check before any
	// resource is committed: a held name is a conflict with server state and
	// answers 409 with nothing to undo. The deferred release drops the claim on
	// every exit that publishes no device, the TUN failure that `continue`s
	// past the per-device Start branch included, and keeps a name the device at
	// ip holds.
	//
	// The identity describes one device, at ip. The handler enforces
	// device_count 1; this refuses any other caller that does not, because
	// every device of the batch would take the same name.
	if seed != nil && (seed.SysName != "" || seed.Location != nil) {
		if count != 1 {
			return 0, &identityCountError{count: count}
		}
		if seed.SysName != "" {
			if err := sm.claimSysName(seed.SysName, ip); err != nil {
				return 0, err
			}
			defer sm.releaseUnpublishedSysName(seed.SysName, ip)
		}
	}

	// Automatically pre-allocate TUN interfaces if creating many devices
	// Pre-allocate by default for 10+ devices unless explicitly disabled
	shouldPreAllocate := preAllocate && count >= 10

	if shouldPreAllocate {
		// Use provided maxWorkers or determine optimal count based on device
		// count. <= 0 (not just == 0) selects the defaults so a negative
		// value can never size a channel (CodeQL go/uncontrolled-allocation-size).
		if maxWorkers <= 0 {
			if count >= 1000 {
				maxWorkers = 200
			} else if count >= 500 {
				maxWorkers = 150
			} else {
				maxWorkers = 100
			}
		}

		log.Printf("Pre-allocating %d TUN interfaces with %d workers for faster device creation...", count, maxWorkers)
		if err := sm.PreAllocateTunInterfaces(count, maxWorkers, ip, netmask); err != nil {
			log.Printf("WARNING: Pre-allocation failed: %v. Falling back to on-demand creation.", err)
			// Continue with device creation even if pre-allocation fails
		}
	}

	if err := probeCreateBatchStage(stageAfterReservation); err != nil {
		return 0, err
	}

	log.Printf("DEVICE STARTUP TEST: Creating %d devices starting from %s/%s (batch #%d)", count, startIP, netmask, batchIDOf(batch))
	log.Printf("Device Creation Parameters:")
	log.Printf("   - Device Count: %d", count)
	log.Printf("   - Start IP: %s/%s", startIP, netmask)
	log.Printf("   - Resource File: %s", resourceFile)
	log.Printf("   - Round Robin: %t", roundRobin)
	log.Printf("   - SNMPv3 Enabled: %t", v3Config != nil && v3Config.Enabled)
	log.Printf("   - Test Started: %s", time.Now().Format("2006-01-02 15:04:05.000"))
	log.Println()

	deviceStartTime := time.Now()
	log.Printf("DEVICE CREATION START TIME: %v", deviceStartTime.Format("15:04:05.000"))

	// Check for root privileges for TUN interface creation. Through `geteuid`,
	// not os.Geteuid directly, so a test can drive a batch past this point on an
	// unprivileged host and observe the gate at the rewind and the walk below —
	// the half of the window nl6#565 is about (review R1/R2/R5).
	if geteuid() != 0 {
		return 0, fmt.Errorf("root privileges required to create TUN interfaces")
	}

	// Rewind the allocation cursor to the batch start under the write lock,
	// then release it for the loop.
	//
	// This UNDOES the currentIP half of reservePreAllocBatch, deliberately and
	// necessarily: the pre-allocated interfaces are addressed startIP..startIP+
	// count-1, so device creation has to walk that same range or every device
	// misses the pool. The consequence is that IP allocation is a shared cursor
	// rather than a reserved range (nl6#556 review R4) — the reservation closes
	// TUN NAMING only. What keeps two batches off the cursor is
	// createBatchGate, held by the caller of this function for the whole batch
	// (nl6#565); do not "fix" the rewind, and do not release that gate before
	// the IP walk below finishes.
	sm.mu.Lock()
	sm.currentIP = ip
	sm.mu.Unlock()

	// The gate MUST still be held here. This is the instant that separates
	// nl6#565 from nl6#556: the reservation above reserved the TUN index, and
	// the cursor this rewind just wrote is consumed by the walk below.
	if err := probeCreateBatchStage(stageBeforeIPWalk); err != nil {
		return 0, err
	}

	// Both pre-allocation settings read as one pair under the lock that owns
	// them; reading them bare here raced a concurrent batch's reservation.
	poolSize, poolWorkers := sm.preAllocSnapshot()

	successCount := 0

	if poolSize > 0 {
		// Pre-allocation was done - create devices in parallel
		sm.createDevicesParallel(count, netmask, resourceFile, resources, v3Config, &successCount, roundRobin, roundRobinResources, roundRobinResourceFiles, snmpPort, seed)
	} else {
		// No pre-allocation - create devices sequentially (original logic)
		prefix := parsePrefix(netmask)
		for i := 0; i < count; i++ {
			// Select resources first so the device-type slug is available for the device ID
			deviceResources := resources
			deviceResourceFile := resourceFile
			if roundRobin && len(roundRobinResources) > 0 {
				rrIndex := i % len(roundRobinResources)
				deviceResources = roundRobinResources[rrIndex]
				deviceResourceFile = roundRobinResourceFiles[rrIndex]
			}
			typeSlug := slugifyDeviceType(deviceResourceFile)

			// Get current IP with a read lock
			sm.mu.RLock()
			currentIP := make(net.IP, len(sm.currentIP))
			copy(currentIP, sm.currentIP)
			deviceID := makeDeviceID(currentIP, typeSlug)

			// Check IP (not deviceID) so re-invocations with a different
			// resource file still detect the collision.
			_, exists := sm.deviceIPs[currentIP.String()]
			sm.mu.RUnlock()

			if exists {
				// An already-present IP counts as a success: the device exists
				// as requested, so it must not inflate the "failed" count the
				// REST handler derives (requested - created). Without this, a
				// re-submit of an existing range (e.g. re-running the Clos
				// wizard on the same subnet) would report false start-failures.
				successCount++
				sm.deviceCreateProgress.Store(successCount)
				sm.mu.Lock()
				sm.incrementIP(prefix)
				sm.mu.Unlock()
				continue
			}

			// Get or create TUN interface
			var tunIface *TunInterface
			var err error

			// Check if we have a pre-allocated interface for this IP
			sm.tunPoolMutex.RLock()
			preAllocated, exists := sm.tunInterfacePool[currentIP.String()]
			sm.tunPoolMutex.RUnlock()

			if exists && preAllocated != nil {
				// Use pre-allocated interface - it already has IP configured
				tunIface = preAllocated
				// log.Printf("Reusing pre-allocated interface %s for IP %s", tunIface.Name, currentIP.String())
			} else {
				// No pre-allocation or not found, create TUN interface on-demand
				sm.mu.Lock()
				tunName := sm.getNextTunName()
				sm.mu.Unlock()

				tunIP := make(net.IP, len(currentIP))
				copy(tunIP, currentIP)

				// Create TUN interface (in namespace if enabled)
				if sm.useNamespace && sm.netNamespace != nil {
					tunIface, err = createTunInterfaceInNamespaceViaExec(sm.netNamespace.Name, tunName, tunIP, netmask)
				} else {
					tunIface, err = createTunInterface(tunName, tunIP, netmask)
				}
				if err != nil {
					log.Printf("Failed to create TUN interface %s for %s: %v", tunName, deviceID, err)
					sm.mu.Lock()
					sm.incrementIP(prefix)
					sm.mu.Unlock()
					continue
				}
			}

			// Create device with default ports (use the copied IP)
			deviceIP := make(net.IP, len(currentIP))
			copy(deviceIP, currentIP)

			sysNameValue, locationValue := sm.reserveDeviceIdentity(seed, typeSlug, deviceIP)
			sysLocationValue := locationValue.Name

			device := &DeviceSimulator{
				ID:           deviceID,
				IP:           deviceIP,
				SNMPPort:     snmpPort,
				SSHPort:      DEFAULT_SSH_PORT,
				APIPort:      DEFAULT_API_PORT,
				tunIface:     tunIface,
				resources:    deviceResources,
				resourceFile: deviceResourceFile,
				sysLocation:  sysLocationValue,
				sysName:      sysNameValue,
			}

			// Set namespace reference if using namespace isolation
			if sm.useNamespace && sm.netNamespace != nil {
				device.netNamespace = sm.netNamespace
			}

			// Apply the batch-level export seed BEFORE initDeviceCyclers so
			// device.IfErrorScenario is populated in time for the cycler
			// to draw scenario-banded ppms.
			applyExportSeed(device, seed)
			initDeviceCyclers(device)
			// Enrol with the shared SD/SF evaluator. No-op for packet types
			// (no engine published) and before the subsystem starts.
			sm.RegisterOpticalDevice(device)

			// Wire the state engine's per-event counters to the
			// simulator-wide aggregates so ON_CHANGE fan-out shows up
			// in /api/v1/gnmi/status (state_events_emitted / dropped).
			if ic := device.metricsCycler.ifCounters.Load(); ic != nil && ic.State() != nil {
				ic.State().SetCounters(&sm.gnmiStateEventsEmitted, &sm.gnmiStateEventsDropped)
			}

			// Register the device with the flap scheduler if a non-clean
			// scenario was seeded. The cycler's State() and IfIndices()
			// are populated by InitIfCountersWithScenario above; the
			// scheduler holds onto the pointer for the device's lifetime.
			flapScenario, _ := ParseIfFlapScenario(device.IfFlapScenario)
			device.IfFlapScenario = string(flapScenario)
			if flapScenario != IfFlapClean {
				if scheduler := getFlapScheduler(sm); scheduler != nil {
					if ic := device.metricsCycler.ifCounters.Load(); ic != nil && ic.State() != nil {
						scheduler.Register(currentIP, ic.IfIndices(), flapScenario, ic.State())
					}
				}
			}

			// Initialize flow exporter if this device has flow config.
			if device.flowConfig != nil {
				if !SupportsFlowExport(deviceResourceFile) {
					// A batch-level flow seed applies to every device in
					// the batch, so a mixed/round-robin batch can hand
					// flow config to a device type that natively exports
					// none. Skip it rather than failing the batch, which
					// would make -flow-collector unusable with
					// -round-robin. Nil the config so ListDevices does
					// not advertise an exporter that does not exist.
					log.Printf("flow export: device type %s exports no flow records; skipping device %s",
						deviceResourceFile, device.IP)
					device.flowConfig = nil
				} else {
					// An NBAR2-incapable type in a mixed batch keeps its flow
					// block and emits plain IPFIX (nbar2_capability.go).
					degradeNbar2IfIncapable(device, deviceResourceFile)
					flowProfile := GetFlowProfile(deviceResourceFile)
					if err := sm.attachFlowExporter(device, flowProfile); err != nil {
						log.Printf("flow export: skipping device %s: %v", device.IP, err)
						// Nil out flowConfig so ListDevices doesn't show
						// config that has no live exporter (review fix P5).
						device.flowConfig = nil
					}
				}
			}

			// Register device type BEFORE starting exporters. startDevice*Exporter
			// calls scheduler.Register which puts the device on the fire heap;
			// any fire that lands before deviceTypesByIP is populated would
			// resolve via CatalogFor → miss → fall through to _universal,
			// silently skipping any per-type overlay for the first fires.
			sm.mu.Lock()
			sm.deviceTypesByIP[currentIP.String()] = resourceDirName(deviceResourceFile)
			sm.mu.Unlock()

			// Initialize SNMP trap exporter if this device has trap
			// config (set by applyExportSeed). In INFORM mode a
			// per-device bind failure is fatal for this device (but
			// not for the simulator as a whole — we log and clear
			// trapConfig so ListDevices doesn't expose a ghost entry).
			if device.trapConfig != nil {
				if err := sm.startDeviceTrapExporter(device); err != nil {
					log.Printf("trap export: skipping device %s: %v", device.IP, err)
					device.mu.Lock()
					device.trapConfig = nil
					device.mu.Unlock()
				}
			}

			// Initialize UDP syslog exporter if this device has syslog
			// config (set by applyExportSeed). Per-device bind failure
			// is non-fatal for syslog — exporter falls back to the
			// shared-pool socket with an in-function warning log. Other
			// errors (bad format, unresolvable collector) nil the config
			// so ListDevices doesn't show a ghost entry.
			if device.syslogConfig != nil {
				if err := sm.startDeviceSyslogExporter(device); err != nil {
					log.Printf("syslog export: skipping device %s: %v", device.IP, err)
					device.mu.Lock()
					device.syslogConfig = nil
					device.mu.Unlock()
				}
			}

			// Initialize gNMI dial-out exporter if this device opted in
			// (set by applyExportSeed). On failure, nil the config so
			// ListDevices doesn't show a ghost. Mirror in createSingleDevice.
			if device.gnmiDialoutConfig != nil {
				if err := sm.startDeviceGnmiDialoutExporter(device); err != nil {
					log.Printf("gnmi dial-out: skipping device %s: %v", device.IP, err)
					device.mu.Lock()
					device.gnmiDialoutConfig = nil
					device.mu.Unlock()
				}
			}

			// Cache the dynamic values using atomic for lock-free access
			device.cachedSysName.Store(sysNameValue)
			device.cachedSysLocation.Store(sysLocationValue)
			device.cachedLocation.Store(locationValue)

			// Create servers with SNMPv3 configuration and the batch's write
			// admission policy (nl6#690). MIRROR IN createSingleDevice — the two
			// creation paths have diverged before, and a device created by the
			// parallel path without this line would admit every SET.
			device.snmpServer = &SNMPServer{
				device:       device,
				v3Config:     v3Config,
				setAdmission: setAdmissionOf(seed),
			}
			device.sshServer = &SSHServer{device: device, signer: sm.sharedSSHSigner}
			device.apiServer = &APIServer{device: device, sharedTLSCert: sm.sharedTLSCert}

			// Start device services
			if err := device.Start(); err != nil {
				log.Printf("Failed to start device %s: %v", deviceID, err)
				device.Stop() // Clean up
				sm.releaseSysName(sysNameValue)
				sm.mu.Lock()
				sm.incrementIP(prefix)
				sm.mu.Unlock()
				continue
			}

			// YANG-Push over UDP-notif, same failure handling as dial-out. It
			// starts after Start: the first messages make the collector SSH to
			// the NETCONF listener Start binds, and a device whose Start failed
			// must not stream. The sysName cache is set above, so the envelope
			// hostname is known. Mirror in createSingleDevice.
			if device.yangPushConfig != nil {
				if err := sm.startDeviceYangPushExporter(device); err != nil {
					log.Printf("yang_push: skipping device %s: %v", device.IP, err)
					device.mu.Lock()
					device.yangPushConfig = nil
					device.mu.Unlock()
				}
			}

			// NETCONF call home dials into the session registry the NETCONF
			// listener created in Start, so it attaches after Start, unlike
			// the exporters above. It attaches before the device is
			// published, so ListDevices reads a call-home config that no
			// longer changes. Mirror in createSingleDevice.
			sm.attachNetconfCallHome(device)

			sm.publishDevice(device)
			sm.mu.Lock()
			sm.incrementIP(prefix)
			sm.mu.Unlock()

			successCount++

			// Update progress counter
			sm.deviceCreateProgress.Store(successCount)

			// log.Printf("Created device: %s on IP %s (interface: %s)", deviceID, currentIP.String(), tunName)
		}

	}

	deviceElapsed := time.Since(deviceStartTime)
	deviceEndTime := time.Now()

	log.Printf("DEVICE CREATION END TIME: %v", deviceEndTime.Format("15:04:05.000"))
	log.Println()

	log.Printf("DEVICE CREATION RESULTS:")
	log.Printf("   Total devices created: %d/%d", successCount, count)
	log.Printf("   Total device creation time: %v", deviceElapsed)
	log.Printf("   Average time per device: %.3f ms", float64(deviceElapsed.Nanoseconds())/float64(successCount*1e6))
	log.Printf("   Devices created per second: %.2f", float64(successCount)/deviceElapsed.Seconds())
	if poolSize > 0 {
		log.Printf("   Mode: Parallel creation with pre-allocated interfaces")
		log.Printf("   Workers used: %d", poolWorkers)
	} else {
		log.Printf("   Mode: Sequential creation with on-demand interfaces")
	}

	if successCount < count {
		log.Printf("   Failed devices: %d", count-successCount)
		log.Printf("   Success rate: %.1f%%", float64(successCount)/float64(count)*100.0)
	} else {
		log.Printf("   Success rate: 100%%")
	}

	log.Printf("Successfully created %d out of %d requested devices", successCount, count)

	// Setup host routes for external access if using namespace
	if sm.useNamespace && sm.netNamespace != nil && successCount > 0 {
		log.Printf("Setting up host routes for external access...")
		if err := sm.SetupRoutesFromDevices(netmask); err != nil {
			log.Printf("Warning: failed to setup some routes: %v", err)
		}
		// Ensure all subnets between startIP and currentIP have routes
		sm.ensureAllSubnetRoutes(ip, netmask)
	}

	return successCount, nil
}

// createDevicesParallel creates devices in parallel when pre-allocation was done.
// `seed` is propagated verbatim to every worker; each worker passes it into
// `createSingleDevice` which copies per-device.
func (sm *SimulatorManager) createDevicesParallel(count int, netmask string, resourceFile string, resources *DeviceResources, v3Config *SNMPv3Config, successCount *int, roundRobin bool, roundRobinResources []*DeviceResources, roundRobinResourceFiles []string, snmpPort int, seed *ExportSeed) {
	// maxWorkers is an sm.mu field too, and sizing the semaphore from a bare
	// read raced a concurrent batch's reservation (nl6#556).
	_, workers := sm.preAllocSnapshot()

	// Get starting IP with read lock
	sm.mu.RLock()
	startingIP := make(net.IP, len(sm.currentIP))
	copy(startingIP, sm.currentIP)
	sm.mu.RUnlock()

	// Worker pool for parallel device creation
	sem := make(chan struct{}, workers) // Limit concurrent workers
	var wg sync.WaitGroup
	var mu sync.Mutex

	log.Printf("Creating %d devices in parallel with %d workers...", count, workers)
	parallelStartTime := time.Now()
	log.Printf("PARALLEL DEVICE START TIME: %v", parallelStartTime.Format("15:04:05.000"))

	// Pre-compute all device IPs in O(n) instead of O(n²)
	prefix := parsePrefix(netmask)
	deviceIPs := make([]net.IP, count)
	currentDevIP := make(net.IP, len(startingIP))
	copy(currentDevIP, startingIP)
	for i := 0; i < count; i++ {
		deviceIPs[i] = make(net.IP, len(currentDevIP))
		copy(deviceIPs[i], currentDevIP)
		if i < count-1 {
			currentDevIP = nextHost(currentDevIP, prefix)
		}
	}

	// Every identity is reserved here, in ascending IP order, before any
	// worker starts. A drawn name depends on the names already held, so a
	// worker that reserved would let goroutine timing decide which of two
	// colliding devices keeps the plain name, and the fleet would come up
	// under other names at the next start. Reserving them all first also
	// means a worker that fails can only give its own name back.
	type pendingDevice struct {
		ip           net.IP
		id           string
		resources    *DeviceResources
		resourceFile string
		sysName      string
		location     WorldCity
	}
	pending := make([]pendingDevice, 0, count)
	for i := 0; i < count; i++ {
		deviceIP := deviceIPs[i]

		// Select resources first so the device-type slug is available for the device ID
		deviceResources := resources
		deviceResourceFile := resourceFile
		if roundRobin && len(roundRobinResources) > 0 {
			rrIndex := i % len(roundRobinResources)
			deviceResources = roundRobinResources[rrIndex]
			deviceResourceFile = roundRobinResourceFiles[rrIndex]
		}
		typeSlug := slugifyDeviceType(deviceResourceFile)
		deviceID := makeDeviceID(deviceIP, typeSlug)

		// Check IP (not deviceID) so the duplicate check stays robust against
		// the device-ID format including a resource-type slug.
		sm.mu.RLock()
		_, exists := sm.deviceIPs[deviceIP.String()]
		sm.mu.RUnlock()

		if exists {
			// Already-present IPs count as successes (see the sequential path):
			// the device exists as requested, so it must not be tallied as a
			// start-failure by the handler's requested-created arithmetic.
			mu.Lock()
			(*successCount)++
			progress := *successCount
			mu.Unlock()
			sm.deviceCreateProgress.Store(progress)
			continue
		}

		sysName, location := sm.reserveDeviceIdentity(seed, typeSlug, deviceIP)
		pending = append(pending, pendingDevice{deviceIP, deviceID, deviceResources, deviceResourceFile, sysName, location})
	}

	for _, dev := range pending {
		wg.Add(1)
		go func(dev pendingDevice) {
			defer wg.Done()

			// Acquire worker slot
			sem <- struct{}{}
			defer func() { <-sem }()

			// Create device in parallel
			if !sm.createSingleDevice(dev.ip, dev.id, dev.sysName, dev.location, netmask, dev.resourceFile, dev.resources, v3Config, snmpPort, seed) {
				// The one release of this path. It covers every failure,
				// the TUN interface included.
				sm.releaseSysName(dev.sysName)
				return
			}
			mu.Lock()
			(*successCount)++
			progress := *successCount
			mu.Unlock()

			// Update progress counter
			sm.deviceCreateProgress.Store(progress)
		}(dev)
	}

	// Wait for all workers to complete
	wg.Wait()

	parallelElapsed := time.Since(parallelStartTime)
	parallelEndTime := time.Now()
	log.Printf("PARALLEL DEVICE END TIME: %v", parallelEndTime.Format("15:04:05.000"))
	log.Printf("Parallel device creation completed: %d devices in %v (%.3f ms per device)",
		*successCount, parallelElapsed, float64(parallelElapsed.Nanoseconds())/float64(*successCount*1e6))
	log.Printf("Parallel creation rate: %.2f devices/second", float64(*successCount)/parallelElapsed.Seconds())
}

// initDeviceCyclers builds a new device's metrics cycler and the engines it
// carries: CPU, memory and temperature curves, GPUs, interface counters and
// optical channels. Both creation paths call it, after applyExportSeed has set
// the scenarios it reads and before the device starts serving; they used to
// carry a copy each, and the copies had diverged before.
//
// Every curve and dial is seeded from a hash of the device's IP. It used to be
// the device's index within its creation request, which restarts at 0 on
// every request, so the first device of every request served identical curves
// (nl6#989). Round-robin type assignment stays on the index.
//
// It also stamps the device's boot instant, once, before any engine or
// exporter is built, so every clock of the device counts from one instant
// (nl6#1031). Each engine used to take its own time.Now(), and the polled
// sysUpTime.0 was a static resource value that never advanced.
func initDeviceCyclers(device *DeviceSimulator) {
	if device.bootTime.IsZero() {
		device.bootTime = time.Now()
	}
	profile := GetDeviceProfile(device.resourceFile)
	device.hrStorageUnits = hrStorageAllocationUnits(device.resources, hrStorageAllocUnits1OID)
	device.hrVirtualMemoryUnits = hrStorageAllocationUnits(device.resources, hrStorageAllocUnits3OID)
	devSeed := deviceSeed(device.IP)
	device.metricsCycler = NewMetricsCycler(devSeed, profile, device.bootTime)
	device.metricsCycler.InitGPUMetrics(devSeed, profile.GPU)

	scenario, _ := ParseIfErrorScenario(device.IfErrorScenario)
	device.IfErrorScenario = string(scenario) // canonicalise for GET /api/v1/devices
	device.metricsCycler.InitIfCountersWithScenario(device.resources, devSeed^0x4843_0000, scenario)

	// Optical value engine, for optical transport types only. A no-op when
	// the device has no OCH inventory, so packet types are unaffected.
	// Single-init, and it must happen in the creation window: the engine is
	// immutable after publication and a device's type is fixed at creation.
	opticalScenario, _ := ParseOpticalScenario(device.OpticalScenario)
	// Canonicalise for GET /api/v1/devices, and only for types that actually
	// have channels — see opticalScenarioFieldFor.
	device.OpticalScenario = opticalScenarioFieldFor(device.resourceFile, opticalScenario)
	device.metricsCycler.InitOpticalCycler(device.resources, devSeed, opticalBandFor(opticalScenario))
}

// createSingleDevice creates a single device - used by parallel device creation.
// `seed` propagates the batch-level export configuration (phase 3).
//
// sysNameValue and locationValue are the identity the dispatcher reserved for the
// device. It reports false when the device was not created; the caller then
// releases the name.
func (sm *SimulatorManager) createSingleDevice(deviceIP net.IP, deviceID string, sysNameValue string, locationValue WorldCity, netmask string, resourceFile string, resources *DeviceResources, v3Config *SNMPv3Config, snmpPort int, seed *ExportSeed) bool {
	// Check if we have a pre-allocated interface for this IP
	var tunIface *TunInterface

	sm.tunPoolMutex.RLock()
	preAllocated, exists := sm.tunInterfacePool[deviceIP.String()]
	sm.tunPoolMutex.RUnlock()

	if exists && preAllocated != nil {
		// Use pre-allocated interface - it already has IP configured
		tunIface = preAllocated
	} else {
		// No pre-allocated interface found, create on-demand
		// Use getNextTunName to ensure unique interface names
		sm.mu.Lock()
		tunName := sm.getNextTunName()
		sm.mu.Unlock()
		var err error
		// Create TUN interface (in namespace if enabled)
		if sm.useNamespace && sm.netNamespace != nil {
			tunIface, err = createTunInterfaceInNamespaceViaExec(sm.netNamespace.Name, tunName, deviceIP, netmask)
		} else {
			tunIface, err = createTunInterface(tunName, deviceIP, netmask)
		}
		if err != nil {
			log.Printf("Failed to create TUN interface %s for device %s: %v", tunName, deviceID, err)
			return false
		}
	}

	sysLocationValue := locationValue.Name

	device := &DeviceSimulator{
		ID:           deviceID,
		IP:           make(net.IP, len(deviceIP)),
		SNMPPort:     snmpPort,
		SSHPort:      DEFAULT_SSH_PORT,
		APIPort:      DEFAULT_API_PORT,
		tunIface:     tunIface,
		resources:    resources,
		resourceFile: resourceFile,
		sysLocation:  sysLocationValue,
		sysName:      sysNameValue,
	}
	copy(device.IP, deviceIP)

	// Set namespace reference if using namespace isolation
	if sm.useNamespace && sm.netNamespace != nil {
		device.netNamespace = sm.netNamespace
	}

	// Apply the batch-level export seed BEFORE initDeviceCyclers so the
	// scenario is known when the cycler draws its ppm bands.
	applyExportSeed(device, seed)
	initDeviceCyclers(device)
	// Mirrors the sequential path: enrol with the shared SD/SF evaluator.
	sm.RegisterOpticalDevice(device)

	// Wire the state engine's per-event counters to the simulator-wide
	// aggregates so ON_CHANGE fan-out shows up in /api/v1/gnmi/status.
	// Mirrors the sequential-path wiring in CreateDevicesWithOptions.
	if ic := device.metricsCycler.ifCounters.Load(); ic != nil && ic.State() != nil {
		ic.State().SetCounters(&sm.gnmiStateEventsEmitted, &sm.gnmiStateEventsDropped)
	}

	// Register with the flap scheduler if a non-clean scenario was seeded.
	flapScenario, _ := ParseIfFlapScenario(device.IfFlapScenario)
	device.IfFlapScenario = string(flapScenario)
	if flapScenario != IfFlapClean {
		if scheduler := getFlapScheduler(sm); scheduler != nil {
			if ic := device.metricsCycler.ifCounters.Load(); ic != nil && ic.State() != nil {
				scheduler.Register(deviceIP, ic.IfIndices(), flapScenario, ic.State())
			}
		}
	}

	// Initialize flow exporter if this device has flow config.
	// Mirrors the sequential path in CreateDevicesWithOptions — these two
	// paths have diverged before, so any change here belongs in both.
	if device.flowConfig != nil {
		if !SupportsFlowExport(resourceFile) {
			log.Printf("flow export: device type %s exports no flow records; skipping device %s",
				resourceFile, device.IP)
			device.flowConfig = nil
		} else {
			// Mirrors the sequential path: degrade before attach.
			degradeNbar2IfIncapable(device, resourceFile)
			flowProfile := GetFlowProfile(resourceFile)
			if err := sm.attachFlowExporter(device, flowProfile); err != nil {
				log.Printf("flow export: skipping device %s: %v", device.IP, err)
				// Nil out flowConfig so ListDevices doesn't show config
				// that has no live exporter (review fix P5).
				device.flowConfig = nil
			}
		}
	}

	// Register device type BEFORE starting exporters so scheduler fires
	// resolve the correct per-type catalog from the first pick onward.
	sm.mu.Lock()
	sm.deviceTypesByIP[deviceIP.String()] = resourceDirName(resourceFile)
	sm.mu.Unlock()

	// Initialize SNMP trap exporter if this device has trap config.
	if device.trapConfig != nil {
		if err := sm.startDeviceTrapExporter(device); err != nil {
			log.Printf("trap export: skipping device %s: %v", device.IP, err)
			device.mu.Lock()
			device.trapConfig = nil
			device.mu.Unlock()
		}
	}

	// Initialize UDP syslog exporter if this device has syslog config.
	if device.syslogConfig != nil {
		if err := sm.startDeviceSyslogExporter(device); err != nil {
			log.Printf("syslog export: skipping device %s: %v", device.IP, err)
			device.mu.Lock()
			device.syslogConfig = nil
			device.mu.Unlock()
		}
	}

	// Initialize gNMI dial-out exporter if this device opted in (mirrors the
	// sequential-path wiring in CreateDevicesWithOptions).
	if device.gnmiDialoutConfig != nil {
		if err := sm.startDeviceGnmiDialoutExporter(device); err != nil {
			log.Printf("gnmi dial-out: skipping device %s: %v", device.IP, err)
			device.mu.Lock()
			device.gnmiDialoutConfig = nil
			device.mu.Unlock()
		}
	}

	// Cache the dynamic values using atomic for lock-free access
	device.cachedSysName.Store(sysNameValue)
	device.cachedSysLocation.Store(sysLocationValue)
	device.cachedLocation.Store(locationValue)

	// Create servers with SNMPv3 configuration and the batch's write admission
	// policy (nl6#690). MIRROR OF the sequential path in
	// createDevicesWithOptionsLocked — keep the two in step.
	device.snmpServer = &SNMPServer{
		device:       device,
		v3Config:     v3Config,
		setAdmission: setAdmissionOf(seed),
	}
	device.sshServer = &SSHServer{device: device, signer: sm.sharedSSHSigner}
	device.apiServer = &APIServer{device: device, sharedTLSCert: sm.sharedTLSCert}

	// Start device services
	if err := device.Start(); err != nil {
		log.Printf("Failed to start device %s: %v", deviceID, err)
		device.Stop() // Clean up
		return false
	}

	// YANG-Push over UDP-notif (mirrors the sequential path): after Start, so
	// a device whose Start failed never streams and the NETCONF listener is up.
	if device.yangPushConfig != nil {
		if err := sm.startDeviceYangPushExporter(device); err != nil {
			log.Printf("yang_push: skipping device %s: %v", device.IP, err)
			device.mu.Lock()
			device.yangPushConfig = nil
			device.mu.Unlock()
		}
	}

	// NETCONF call home attaches after Start and before the device is
	// published (mirrors the sequential path).
	sm.attachNetconfCallHome(device)

	sm.publishDevice(device)

	return true
}

// publishDevice is the tail both creation paths (the sequential batch loop in
// createDevicesWithOptionsLocked and createSingleDevice) run once a device has
// started: it goes into the device maps, DNS republishes, and the topology
// catches up. It is one function rather than a mirrored block so neither path
// can drop a step the other keeps, and so a test can run it without root
// (both paths bind listeners on the device IP before reaching here).
//
// deviceTypesByIP was populated earlier (before exporter registration) to
// avoid a fire-timing race; the batch path's incrementIP stays with the
// caller, which owns the IP cursor.
func (sm *SimulatorManager) publishDevice(device *DeviceSimulator) {
	sm.mu.Lock()
	sm.devices[device.ID] = device
	sm.deviceIPs[device.IP.String()] = struct{}{}
	sm.indexDeviceByIP(device)
	sm.mu.Unlock()
	sm.markDNSDirty() // republish DNS zones (debounced; no-op if DNS off)

	// A new device may resolve a peer that an existing device's topology link
	// referenced before it existed, changing that device's LLDP view and, with
	// link propagation, which of the two ends holds the other down.
	invalidateLLDPServedCache()
	sm.resyncDeviceLinks(device)
}

// incrementIP advances sm.currentIP to the next assignable host of the given
// prefix via the shared nextHost rule (skips only the subnet's network and
// broadcast). Callers hold sm.mu. See ipalloc.go.
func (sm *SimulatorManager) incrementIP(prefix int) {
	sm.currentIP = nextHost(sm.currentIP, prefix)
}

// DeviceSimulator implementation
func (d *DeviceSimulator) Start() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.running {
		return nil
	}

	var errors []string

	// Start SNMP server
	if err := d.snmpServer.Start(); err != nil {
		errors = append(errors, fmt.Sprintf("SNMP: %v", err))
	}

	// Start SSH server
	if err := d.sshServer.Start(); err != nil {
		errors = append(errors, fmt.Sprintf("SSH: %v", err))
	}

	// Start gNMI server (skipped when subsystem is disabled). Wired
	// here — between SSH and HTTPS REST — so the listener is bound
	// before the API server, matching tasks.md §4.5.
	if manager != nil && !manager.gnmiSubsystemDisabled.Load() {
		if err := d.startGnmiServer(manager.gnmiPort); err != nil {
			errors = append(errors, fmt.Sprintf("gNMI: %v", err))
		}
	}

	// Start the NETCONF listeners. startNetconfServer and
	// startNetconfTLSServer decide: off unless -netconf-enable is set, and
	// then only on profiles whose dialect serves that transport.
	if err := d.startNetconfServer(); err != nil {
		errors = append(errors, fmt.Sprintf("NETCONF: %v", err))
	}
	if err := d.startNetconfTLSServer(); err != nil {
		errors = append(errors, fmt.Sprintf("NETCONF TLS: %v", err))
	}

	// Start API server (if device has API resources)
	if d.apiServer != nil && len(d.resources.API) > 0 {
		if err := d.apiServer.Start(); err != nil {
			errors = append(errors, fmt.Sprintf("API: %v", err))
		}
	}

	if len(errors) > 0 {
		// Stop any services that did start
		d.snmpServer.Stop()
		d.sshServer.Stop()
		d.stopGnmiServer()
		d.stopNetconfServer()
		if d.apiServer != nil {
			d.apiServer.Stop()
		}
		return fmt.Errorf("failed to start services: %s", strings.Join(errors, ", "))
	}

	d.running = true
	// log.Printf("Device %s started on %s (interface: %s, SNMP:%d, SSH:%d)",
	//	d.ID, d.IP.String(), d.tunIface.Name, d.SNMPPort, d.SSHPort)

	return nil
}

func (d *DeviceSimulator) Stop() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	wasRunning := d.running
	if !wasRunning &&
		d.snmpServer == nil &&
		d.sshServer == nil &&
		d.apiServer == nil &&
		d.gnmiServer == nil &&
		d.netconfListener == nil &&
		d.netconfTLSListener == nil &&
		d.netconfCallHome == nil &&
		d.flowExporter == nil &&
		d.trapExporter == nil &&
		d.syslogExporter == nil &&
		d.gnmiDialoutExporter == nil &&
		d.yangPushExporter == nil &&
		d.tunIface == nil {
		return nil
	}

	var errors []string

	if d.snmpServer != nil {
		if err := d.snmpServer.Stop(); err != nil {
			errors = append(errors, fmt.Sprintf("SNMP: %v", err))
		}
		d.snmpServer = nil
	}

	if d.sshServer != nil {
		if err := d.sshServer.Stop(); err != nil {
			errors = append(errors, fmt.Sprintf("SSH: %v", err))
		}
		d.sshServer = nil
	}

	if d.apiServer != nil {
		if err := d.apiServer.Stop(); err != nil {
			errors = append(errors, fmt.Sprintf("API: %v", err))
		}
		d.apiServer = nil
	}

	// gNMI graceful stop. No persisted counter aggregate — the manager
	// keeps simulator-wide totals atomically in gnmiUpdatesSent /
	// gnmiUpdatesDropped, which survive device delete by design.
	d.stopGnmiServer()

	// NETCONF: close the listener and every session. Counters live on the
	// manager and survive device delete.
	d.stopNetconfServer()

	if d.flowExporter != nil {
		// Persist cumulative counters into the simulator-wide
		// per-collector aggregate (review decision D1.b) BEFORE closing
		// the exporter so /flows/status reports monotonic totals. The
		// outer `if !d.running` guard above makes this single-shot for
		// running devices; partially-started devices skip persistence.
		if wasRunning && manager != nil {
			manager.persistFlowCounters(d.flowExporter)
		}
		d.flowExporter.Close() //nolint:errcheck
		d.flowExporter = nil
	}

	if d.trapExporter != nil {
		// Persist cumulative counters into the simulator-wide
		// per-(collector, mode) aggregate (review decision D1.b) BEFORE
		// closing the exporter so /traps/status reports monotonic totals.
		// The running-state gate above makes this single-shot for started
		// devices; partially-started devices skip persistence.
		if wasRunning && manager != nil {
			manager.persistTrapCounters(d.trapExporter)
		}
		_ = d.trapExporter.Close()
		// Snapshot the scheduler under manager.mu so the nil-check and
		// the Deregister call can't split across a concurrent Stop*Export
		// that nils the field (phase-5 review D3).
		if sched := getTrapScheduler(manager); sched != nil {
			sched.Deregister(d.IP)
		}
		d.trapExporter = nil
	}

	if d.syslogExporter != nil {
		// Persist counters into the simulator-wide per-(collector,
		// format) aggregate so /syslog/status reports monotonic totals
		// across device churn. sync.Once-gated so it's single-shot even
		// if StopSyslogExport also persists the same exporter. Partially
		// started devices skip persistence because they never exported.
		if wasRunning && manager != nil {
			manager.persistSyslogCounters(d.syslogExporter)
		}
		_ = d.syslogExporter.Close()
		if sched := getSyslogScheduler(manager); sched != nil {
			sched.Deregister(d.IP)
		}
		d.syslogExporter = nil
	}

	// gNMI dial-out: persist cumulative counters into the simulator-wide
	// per-(collector, flavor) aggregate BEFORE closing so
	// /gnmi/dialout/status reports monotonic totals across device churn.
	// countersPersisted is sync.Once-gated (single-shot even if
	// StopGnmiDialout also persists). Close cancels the run loop and closes
	// the ClientConn.
	if d.gnmiDialoutExporter != nil {
		if wasRunning && manager != nil {
			manager.persistGnmiDialoutCounters(d.gnmiDialoutExporter)
		}
		_ = d.gnmiDialoutExporter.Close()
		d.gnmiDialoutExporter = nil
	}

	// YANG-Push: Close first (stops the run loop, so no send is in flight),
	// then persist counters (sync.Once-gated).
	if d.yangPushExporter != nil {
		_ = d.yangPushExporter.Close()
		if wasRunning && manager != nil {
			manager.persistYangPushCounters(d.yangPushExporter)
		}
		d.yangPushExporter = nil
		d.yangPushExporterPtr.Store(nil)
	}

	// Clear the Tier C state-change hook before the engine outlives the
	// exporters. A mid-flight notify on the flap goroutine is already safe via
	// the exporter `closing` guard; this just stops future transitions from
	// resolving now-nil exporters. SetNotify is an atomic store (no device.mu).
	if d.metricsCycler != nil {
		if ic := d.metricsCycler.ifCounters.Load(); ic != nil && ic.State() != nil {
			ic.State().SetNotify(nil)
		}
	}

	// Deregister from the flap scheduler if the device opted in to a
	// non-clean scenario. No per-device exporter to close — the
	// scheduler holds its state directly. Idempotent for clean devices
	// (Deregister no-ops on an unknown IP).
	//
	// Canonicalisation invariant: `device.IfFlapScenario` is always the
	// canonical lowercase form (`"clean"`/`"rare"`/`"typical"`/`"aggressive"`)
	// because both Create paths (auto-start batch in
	// CreateDevicesWithOptions and REST in createDevicesHandler) run
	// `ParseIfFlapScenario` and store the canonical string. Direct callers
	// that bypass these paths and store raw input would skip Deregister
	// silently — flag in a comment, don't add a runtime parse here.
	if d.IfFlapScenario != "" && d.IfFlapScenario != string(IfFlapClean) {
		if sched := getFlapScheduler(manager); sched != nil {
			sched.Deregister(d.IP)
		}
	}

	// Cancel any pending REST auto-revert timers on this device's
	// interfaces. Prevents a duration POST → device DELETE race from
	// firing the revert on an orphaned state engine.
	if manager != nil && d.IP != nil {
		manager.cancelAutoRevertsForDevice(d.IP.String())
	}

	// Only destroy TUN interface if it's not pre-allocated and not part of bulk deletion
	// Individual device stops will close the file descriptor but not delete the interface
	// Bulk deletion handles the actual interface removal
	if d.tunIface != nil && !d.tunIface.PreAllocated {
		d.tunIface.destroy() // Only closes the file descriptor
		d.tunIface = nil
	}
	// Pre-allocated interfaces remain available for reuse

	d.running = false
	// log.Printf("Device %s stopped", d.ID)

	if len(errors) > 0 {
		return fmt.Errorf("errors stopping services: %s", strings.Join(errors, ", "))
	}
	return nil
}

// stopListenersOnly closes all network listeners and TUN FDs without deleting TUN interfaces.
// Used during fast shutdown when the namespace will be deleted to clean up all interfaces at once.
func (d *DeviceSimulator) stopListenersOnly() {
	d.mu.Lock()
	defer d.mu.Unlock()

	if !d.running {
		return
	}

	if d.snmpServer != nil {
		d.snmpServer.Stop()
	}
	if d.sshServer != nil {
		d.sshServer.Stop()
	}
	if d.apiServer != nil {
		d.apiServer.Stop()
	}
	d.stopGnmiServer()
	d.stopNetconfServer()
	if d.flowExporter != nil {
		// Persist counters before Close (review decision D1.b). The
		// `if !d.running` early-return above makes this single-shot.
		if manager != nil {
			manager.persistFlowCounters(d.flowExporter)
		}
		d.flowExporter.Close() //nolint:errcheck
	}
	if d.trapExporter != nil {
		// Persist counters before Close (review decision D1.b).
		if manager != nil {
			manager.persistTrapCounters(d.trapExporter)
		}
		_ = d.trapExporter.Close()
		d.trapExporter = nil
	}
	if d.syslogExporter != nil {
		// Persist counters before Close (sync.Once-gated).
		if manager != nil {
			manager.persistSyslogCounters(d.syslogExporter)
		}
		_ = d.syslogExporter.Close()
		d.syslogExporter = nil
	}
	if d.gnmiDialoutExporter != nil {
		// Persist counters before Close (sync.Once-gated).
		if manager != nil {
			manager.persistGnmiDialoutCounters(d.gnmiDialoutExporter)
		}
		_ = d.gnmiDialoutExporter.Close()
		d.gnmiDialoutExporter = nil
	}
	if d.yangPushExporter != nil {
		_ = d.yangPushExporter.Close()
		if manager != nil {
			manager.persistYangPushCounters(d.yangPushExporter)
		}
		d.yangPushExporter = nil
		d.yangPushExporterPtr.Store(nil)
	}
	if d.tunIface != nil {
		d.tunIface.destroy() // Close FD only, no ip link delete
	}
	d.running = false
}

// batchIDOf renders a batch token's id for a log line, tolerating a nil token so
// a direct call from a test cannot panic a log statement.
func batchIDOf(batch *createBatchInfo) int64 {
	if batch == nil {
		return 0
	}
	return batch.id
}
