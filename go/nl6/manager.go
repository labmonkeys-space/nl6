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
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

var deleteDeviceTunInterfaces = func(sm *SimulatorManager, interfaceNames []string) error {
	return sm.bulkDeleteTunInterfaces(interfaceNames)
}

var deleteDeviceTunInterfacesInNamespace = func(sm *SimulatorManager, interfaceNames []string) error {
	return sm.bulkDeleteTunInterfacesInNamespace(interfaceNames)
}

var createNetNamespace = CreateNetNamespace

// ManagerOption configures a SimulatorManager during construction.
//
// This exists because a post-construction setter cannot configure a subsystem
// the constructor has already started. startFlowTicker latches its period, so
// the flow cadence in particular MUST arrive this way (nl6#446).
//
// Options are applied immediately before the flow subsystem starts, which is
// NOT the same as "before everything": the namespace, shared SSH key and TLS
// cert are already built by then. An option for any of those would be inert,
// so move this application point up before adding one.
type ManagerOption func(*SimulatorManager)

// maxFlowTickInterval bounds the flow cadence. Nothing about a simulator wants
// a tick measured in days, and without a ceiling an out-of-range value is worse
// than an error: `-flow-tick-interval 999999999999` overflows int64 into a
// POSITIVE ~123-year duration, passes a `d > 0` gate, latches, and exports zero
// records for the lifetime of the process with nothing in the log.
const maxFlowTickInterval = time.Hour

// WithFlowTickInterval sets the simulator-wide flow ticker cadence.
//
// Cadence is deliberately construction-time only, not runtime-mutable. It is a
// property OF a measurement rather than a bracket around one: a run whose
// cadence changed mid-window would report a record rate describing neither
// setting, and unlike fidelity mode there is no per-run disclosure that could
// make such a run interpretable.
//
// A value outside (0, maxFlowTickInterval] leaves the default and says so. It
// is a startup flag, so a log line is the only channel available; silently
// falling back is what made the original defect survive so long.
func WithFlowTickInterval(d time.Duration) ManagerOption {
	return func(sm *SimulatorManager) {
		if d <= 0 || d > maxFlowTickInterval {
			if d != 0 {
				log.Printf("flow export: ignoring out-of-range tick interval %s "+
					"(must be >0 and <=%s); using the %s default",
					d, maxFlowTickInterval, defaultFlowTickInterval)
			}
			return
		}
		sm.flowTickInterval = d
	}
}

// WithFlowTickSync selects the synchronized fleet sweep: every device is
// swept on the same ticker firing, producing one fleet-wide burst per period
// (the restart-storm pattern). Off by default; the desynchronized sweep is
// what a real fleet looks like (flow_tick_phase.go). Construction-time only,
// like WithFlowTickInterval.
func WithFlowTickSync(sync bool) ManagerOption {
	return func(sm *SimulatorManager) { sm.flowTickSync = sync }
}

// NewSimulatorManagerWithOptions creates a manager with configurable namespace
// isolation. A requested namespace that cannot be created is an error: there is
// no fallback to the root namespace, because exports for the veth address would
// leave by the default route and be lost while counting as sent. Running in the
// root namespace is only ever chosen with -no-namespace.
func NewSimulatorManagerWithOptions(useNamespace bool, opts ...ManagerOption) (*SimulatorManager, error) {
	// Go 1.20+ auto-seeds the math/rand package, so an explicit Seed call
	// would be a no-op (and is deprecated).

	sm := &SimulatorManager{
		devices:          make(map[string]*DeviceSimulator),
		deviceIPs:        make(map[string]struct{}),
		deviceTypesByIP:  make(map[string]string),
		devicesByIP:      make(map[string]*DeviceSimulator),
		topology:         NewTopology(),
		nextTunIndex:     0,
		resourcesCache:   make(map[string]*DeviceResources),
		tunInterfacePool: make(map[string]*TunInterface),
		useNamespace:     useNamespace,
	}
	// Initialize atomic values
	sm.isPreAllocating.Store(false)
	sm.preAllocProgress.Store(0)
	sm.isCreatingDevices.Store(false)
	sm.deviceCreateProgress.Store(0)
	sm.deviceCreateTotal.Store(0)

	// Initialize network namespace for device isolation
	if useNamespace {
		ns, err := createNetNamespace()
		if err != nil {
			return nil, fmt.Errorf("create network namespace %q: %w", NETNS_NAME, err)
		}
		sm.netNamespace = ns
		log.Printf("Network namespace '%s' active - devices isolated from systemd-networkd", NETNS_NAME)
	}

	// Pre-generate shared SSH host key for all devices
	sm.generateSharedSSHKey()

	// Pre-generate shared TLS certificate for all API servers
	sm.generateSharedTLSCert()

	// Options must land before initFlowSubsystem, which latches the flow
	// cadence; an option applied afterwards would be inert, which is precisely
	// the defect this seam exists to fix.
	//
	// A nil option is skipped rather than dereferenced. The natural way to
	// write a conditional option leaves a nil in the slice, and panicking here
	// would abort AFTER the netns and its iptables rule exist but before any
	// path that removes them, leaking both.
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		opt(sm)
	}

	// Bring up the always-on flow-export infrastructure (buf pool + ticker
	// goroutine + stop channel). No-op at startup when no device has
	// flowConfig; per-device attach via attachFlowExporter enables export
	// later. Phase 3 of per-device-export-config.
	sm.initFlowSubsystem()

	return sm, nil
}

// getNextTunName returns the next on-demand TUN interface name and advances the
// shared index. CALLERS HOLD sm.mu (like incrementIP) — nextTunIndex is the
// source of interface names, and an unlocked increment here races every
// pre-allocation batch's reservation (nl6#556).
func (sm *SimulatorManager) getNextTunName() string {
	name := fmt.Sprintf("%s%d", TUN_DEVICE_PREFIX, sm.nextTunIndex)
	sm.nextTunIndex++
	return name
}

// generateSharedSSHKey generates a single RSA key to be shared by all devices
func (sm *SimulatorManager) generateSharedSSHKey() {
	log.Println("Generating shared SSH host key for all devices...")
	startTime := time.Now()

	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Printf("WARNING: Failed to generate shared SSH key: %v", err)
		return
	}

	privateKeyPEM := &pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(privateKey),
	}
	privateKeyBytes := pem.EncodeToMemory(privateKeyPEM)

	signer, err := ssh.ParsePrivateKey(privateKeyBytes)
	if err != nil {
		log.Printf("WARNING: Failed to parse shared SSH key: %v", err)
		return
	}

	sm.sharedSSHSigner = signer
	elapsed := time.Since(startTime)
	log.Printf("Shared SSH host key generated in %v", elapsed)
}

// generateSharedTLSCert generates a single TLS certificate to be shared by all API servers.
// This avoids expensive per-device 4096-bit RSA key generation (~10-20s each).
func (sm *SimulatorManager) generateSharedTLSCert() {
	log.Println("Generating shared TLS certificate for all API servers...")
	startTime := time.Now()

	// Generate a 2048-bit CA key (sufficient for simulation, ~10x faster than 4096-bit)
	caKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Printf("WARNING: Failed to generate shared TLS CA key: %v", err)
		return
	}

	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2025),
		Subject: pkix.Name{
			CommonName:   "nl6-ca",
			Organization: []string{"nl6"},
		},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}

	caBytes, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		log.Printf("WARNING: Failed to create shared TLS CA: %v", err)
		return
	}

	ca, err := x509.ParseCertificate(caBytes)
	if err != nil {
		log.Printf("WARNING: Failed to parse shared TLS CA: %v", err)
		return
	}

	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caBytes})

	// Generate a server certificate signed by the CA
	serverKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Printf("WARNING: Failed to generate shared TLS server key: %v", err)
		return
	}

	serverTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			CommonName:   "nl6-device",
			Organization: []string{"nl6"},
		},
		// Use wildcard-style: accept any IP by including 0.0.0.0
		IPAddresses: []net.IP{net.IPv4zero, net.IPv6zero},
		NotBefore:   time.Now(),
		NotAfter:    time.Now().AddDate(10, 0, 0),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		KeyUsage:    x509.KeyUsageDigitalSignature,
	}

	serverCertBytes, err := x509.CreateCertificate(rand.Reader, serverTemplate, ca, &serverKey.PublicKey, caKey)
	if err != nil {
		log.Printf("WARNING: Failed to create shared TLS cert: %v", err)
		return
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverCertBytes})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(serverKey)})

	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		log.Printf("WARNING: Failed to load shared TLS cert: %v", err)
		return
	}

	sm.sharedTLSCert = &tlsCert
	sm.sharedTLSCAPEM = caPEM
	elapsed := time.Since(startTime)
	log.Printf("Shared TLS certificate generated in %v", elapsed)
}

func (sm *SimulatorManager) ListDevices() []DeviceInfo {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	// Resolve the simulator-wide cadences ONCE. They are identical for every
	// device, so doing it per device meant 3xN Duration.String() calls inside
	// this read lock on the fleet-list path.
	effSnap := sm.snapshotEffectiveIntervals()

	var devices []DeviceInfo
	for _, device := range sm.devices {
		info := DeviceInfo{
			ID:           device.ID,
			IP:           device.IP.String(),
			SNMPPort:     device.SNMPPort,
			SSHPort:      device.SSHPort,
			Running:      device.running,
			ResourceFile: device.resourceFile,
			DeviceType:   getDeviceTypeFromResourceFile(device.resourceFile),
			SysName:      device.sysName,
		}
		if v, ok := device.cachedSysName.Load().(string); ok && v != "" {
			info.SysName = v
		}
		if device.tunIface != nil {
			info.Interface = device.tunIface.Name
		}
		// Echo the per-device export config blocks verbatim (phase 3 task
		// 3.9), so a GET block stays a valid POST block. The cadence that is
		// actually in effect rides alongside in EffectiveIntervals rather than
		// inside these blocks — nesting it there broke every read-modify-write
		// client, the repo's own scripts/fleet.sh included.
		//
		// The echo* helpers hide an interval the caller never supplied: the
		// stored value is then just whatever ApplyDefaults stamped, and echoing
		// it both reports a choice nobody made and makes a re-POST of this body
		// (scripts/fleet.sh import) warn about an interval the simulator
		// invented. They return the original pointer when nothing needs hiding.
		info.Flow = echoFlowConfig(device.flowConfig)
		info.Traps = echoTrapConfig(device.trapConfig)
		info.Syslog = echoSyslogConfig(device.syslogConfig)
		info.GnmiDialout = device.gnmiDialoutConfig
		info.NetconfCallHome = device.netconfCallHomeConfig
		info.YangPush = device.yangPushConfig
		info.EffectiveIntervals = buildEffectiveIntervals(device, effSnap)
		// Emit scenario on GET only when non-default, so clean-mode
		// devices (the common case) don't clutter the response. Matches
		// the omitempty pattern used by the export blocks.
		if device.OpticalScenario != "" && device.OpticalScenario != string(OpticalClean) {
			info.OpticalScenario = device.OpticalScenario
		}
		if device.IfErrorScenario != "" && device.IfErrorScenario != string(IfErrorClean) {
			info.IfErrorScenario = device.IfErrorScenario
		}
		if device.IfFlapScenario != "" && device.IfFlapScenario != string(IfFlapClean) {
			info.IfFlapScenario = device.IfFlapScenario
		}
		if device.IfLoadScenario != "" && device.IfLoadScenario != string(IfLoadSaturated) {
			info.IfLoadScenario = device.IfLoadScenario
		}
		// Geolocation: the assigned world-city string plus coordinates.
		// Coordinates are emitted only when a location resolved (Name
		// non-empty) so an unset location omits the pair rather than
		// reporting 0,0.
		if loc, ok := device.cachedLocation.Load().(WorldCity); ok && loc.Name != "" {
			info.Location = loc.Name
			// The unknown sentinel has no real coordinates, nor has a
			// caller-given location sent without them; emit the pair only
			// for a location that carries coordinates.
			if loc.Name != unknownLocationName && !loc.NoCoordinates {
				lat, lng := loc.Latitude, loc.Longitude
				info.Latitude = &lat
				info.Longitude = &lng
			}
		}
		devices = append(devices, info)
	}

	return devices
}

func (sm *SimulatorManager) GetStatus() ManagerStatus {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	totalDevices := len(sm.devices)
	runningDevices := 0
	for _, device := range sm.devices {
		if device.running {
			runningDevices++
		}
	}

	batch := sm.createBatch.Load()
	batchRequested := 0
	if batch != nil {
		batchRequested = batch.count
	}

	return ManagerStatus{
		CreateBatchInProgress:    batch != nil,
		CreateBatchRequested:     batchRequested,
		ResourceReloadInProgress: sm.resourceReload.Load() != nil,
		DeleteAllInProgress:      sm.deleteAll.Load() != nil,
		IsPreAllocating:          sm.isPreAllocating.Load().(bool),
		PreAllocProgress:         preAllocProgressFor(sm.preAllocProgress.Load(), sm.preAllocProgressBase.Load()),
		PreAllocTotal:            sm.tunPoolSize,
		IsCreatingDevices:        sm.isCreatingDevices.Load().(bool),
		DeviceCreateProgress:     sm.deviceCreateProgress.Load().(int),
		DeviceCreateTotal:        sm.deviceCreateTotal.Load().(int),
		TotalDevices:             totalDevices,
		RunningDevices:           runningDevices,
	}
}

// freezeFleet marks fleet membership immutable on behalf of the named
// scenario: device create/delete is rejected until every holder has called
// unfreezeFleet. The scenario controller takes it when a scenario starts
// (FR35/FR38).
//
// Refuses while a creation batch is in flight: batches publish
// isCreatingDevices BEFORE their freeze check, so whichever side commits
// first wins and the other observes it: a freeze can never land mid-batch
// and a batch can never start mid-freeze.
func (sm *SimulatorManager) freezeFleet(scenarioID string) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if creating, ok := sm.isCreatingDevices.Load().(bool); ok && creating {
		return fmt.Errorf("cannot freeze fleet for scenario %s: a device-creation batch is in progress; retry after it completes", scenarioID)
	}
	if sm.fleetFrozenBy == nil {
		sm.fleetFrozenBy = make(map[string]struct{}, 1)
	}
	sm.fleetFrozenBy[scenarioID] = struct{}{}
	return nil
}

// unfreezeFleet releases ONE scenario's hold. The freeze lifts only when the
// last holder leaves.
//
// Per scenario rather than a single clear: several scenarios can run at once,
// and with a single slot the first to finish would unfreeze the fleet while
// its peers are still running, re-opening the arm/start membership TOCTOU the
// freeze exists to close, and every rollback path would do the same. Passing
// the ID makes releasing someone else's hold impossible rather than merely
// unlikely.
func (sm *SimulatorManager) unfreezeFleet(scenarioID string) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	delete(sm.fleetFrozenBy, scenarioID)
}

// errFleetFrozen and errDeviceNotFound are the sentinels a refused membership
// change is classified by. Same shape as errCreateBatchInProgress: wrapped
// with %w so the message carries the scenario IDs or the device ID, and
// tested with errors.Is at the REST boundary. Their text is the fixed part of
// the message a client already reads, so wrapping them changed no body.
var (
	errFleetFrozen    = errors.New("fleet membership is frozen")
	errDeviceNotFound = errors.New("not found")
)

// fleetFreezeCheck returns an error naming the freezing scenarios when the
// fleet is frozen, nil otherwise. The error wraps errFleetFrozen. The
// REST layer maps it to 409 on device create, the single delete and
// delete-all (nl6#1104, nl6#1115).
func (sm *SimulatorManager) fleetFreezeCheck() error {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	return sm.fleetFreezeCheckLocked()
}

// fleetFreezeCheckLocked is fleetFreezeCheck for callers already holding
// sm.mu (read or write).
func (sm *SimulatorManager) fleetFreezeCheckLocked() error {
	if len(sm.fleetFrozenBy) == 0 {
		return nil
	}
	holders := make([]string, 0, len(sm.fleetFrozenBy))
	for id := range sm.fleetFrozenBy {
		holders = append(holders, id)
	}
	// By sequence, not bytes: %06d is a minimum width, so past the millionth
	// submit s-1000000 would sort before s-999999 — the same trap
	// compareScenarioID exists to close for the scenario listing. This is the
	// other place multiple scenario IDs are rendered for an operator.
	slices.SortFunc(holders, compareScenarioID)
	return fmt.Errorf("%w by running scenario(s) %s: device create/delete is rejected until they finish",
		errFleetFrozen, strings.Join(holders, ", "))
}

// deleteDeviceHookProbe is a test seam: when set, DeleteDevice's deferred
// hook calls it first, after sm.mu is released and before the hook touches
// anything. A device created at the freed IP can appear exactly there.
var deleteDeviceHookProbe func()

func (sm *SimulatorManager) DeleteDevice(deviceID string) error {
	// Drop the device's optical channels from the shared SD/SF evaluator —
	// but only once the delete has actually COMMITTED. The first cut
	// deregistered up front, so a freeze-rejected delete (scenario running,
	// FR35) permanently silenced a device that stayed alive and serving.
	//
	// Mechanics: deregisterOpticalIP and deregisterOC are set at the commit
	// point below, and this deferred hook runs AFTER the write lock is
	// released (defers are LIFO; the Unlock defer is registered later, so it
	// fires first) — required because deregisterOpticalEngine takes sm.mu
	// itself and Go's RWMutex is not reentrant. The hook removes the old
	// device's ENGINE, not everything at its IP: by the time it runs, the IP
	// is free and a new device may already have enrolled there.
	var deregisterOpticalIP net.IP
	var deregisterOC *OpticalCycler
	// releasedEnds are released by the same deferred hook, because the flush
	// fires traps and syslog, which must not run under sm.mu. The ends are
	// resolved under the lock, though: after the unlock a device created at
	// the freed IP would resolve in place of the one whose link was pruned.
	var releasedEnds []propEnd
	defer func() {
		if deleteDeviceHookProbe != nil {
			deleteDeviceHookProbe()
		}
		sm.deregisterOpticalEngine(deregisterOpticalIP, deregisterOC)
		sm.releaseEnds(releasedEnds)
	}()
	sm.mu.Lock()
	defer sm.mu.Unlock()

	// Freeze check precedes the existence lookup: a frozen fleet rejects
	// the operation categorically (FR35), regardless of the target.
	if err := sm.fleetFreezeCheckLocked(); err != nil {
		return err
	}

	device, exists := sm.devices[deviceID]
	if !exists {
		return fmt.Errorf("device %s %w", deviceID, errDeviceNotFound)
	}

	// Capture TUN interface identity BEFORE Stop runs. device.Stop()
	// nils d.tunIface for non-preallocated interfaces as of the partial-
	// startup cleanup fix; reading device.tunIface after Stop would then
	// miss the bulk-delete for those devices and silently leak the
	// kernel netdev — defeating the purpose of deleting it here.
	var (
		hasTun        bool
		interfaceName string
		preAllocated  bool
	)
	if device.tunIface != nil {
		hasTun = true
		interfaceName = device.tunIface.Name
		preAllocated = device.tunIface.PreAllocated
	}

	// Stop and cleanup device. Errors during teardown are non-fatal
	// (the device is being deleted regardless); ignore intentionally.
	_ = device.Stop()

	var tunErr error
	if hasTun {
		// Pre-allocated interfaces keep their FD open through Stop;
		// close it here before asking netlink to remove the link. For
		// non-preallocated interfaces, Stop already ran destroy() and
		// nilled d.tunIface — we use the captured name / flag instead.
		if preAllocated && device.tunIface != nil {
			device.tunIface.destroy()
		}

		if sm.useNamespace && sm.netNamespace != nil {
			tunErr = deleteDeviceTunInterfacesInNamespace(sm, []string{interfaceName})
		} else {
			tunErr = deleteDeviceTunInterfaces(sm, []string{interfaceName})
		}

		if preAllocated {
			sm.tunPoolMutex.Lock()
			delete(sm.tunInterfacePool, device.IP.String())
			sm.tunPoolMutex.Unlock()
		}
	}

	// Always remove from maps — even if netlink delete failed. The
	// device is already Stop'd, FDs are closed, and leaving it in the
	// maps would create a ghost that reports as a device but is dead.
	// Matches DeleteAllDevices's log-and-continue behaviour. The tun
	// delete error is still surfaced to the caller below.
	delete(sm.devices, deviceID)
	sm.releaseSysNameLocked(device.sysName)
	deregisterOpticalIP = device.IP // committed: safe to drop alarm enrolment
	deregisterOC = device.metricsCycler.OpticalCyclerOf()
	delete(sm.deviceIPs, device.IP.String())
	delete(sm.deviceTypesByIP, device.IP.String())
	delete(sm.devicesByIP, device.IP.String())

	// Prune any topology edges referencing this device so a deleted
	// device leaves no dangling links (which would otherwise surface a
	// stale neighbor row or a malformed `to__` ifAlias on the peer).
	if sm.topology != nil {
		pruned := sm.topology.PruneDevice(device.IP.String())
		if sm.linkPropagationOn() {
			// The device is already gone from devicesByIP, so its own end
			// resolves to no state: it is dead and needs no release.
			releasedEnds = sm.resolveLinkEndsLocked(pruned)
		}
	}

	// Republish DNS zones now the device is gone (debounced; no-op if DNS off).
	sm.markDNSDirty()

	if tunErr != nil {
		return fmt.Errorf("delete TUN interface %s: %w", interfaceName, tunErr)
	}
	return nil
}

// deleteAllTeardownProbe is a test seam: when set, deleteAllDevicesUngated
// calls it after the device.Stop loop and the TUN deletion, the last step
// that touches per-device state. A gate still held there was held for the
// whole teardown, since DeleteAllDevices takes it once before the snapshot.
var deleteAllTeardownProbe func()

// DeleteAllDevices is the REST delete-all. It holds createBatchGate from
// before the freeze check until the teardown returns, the way a create batch
// holds it, and refuses with errCreateBatchInProgress when another holder has
// it. The teardown runs outside sm.mu, and device.Stop removes per-device
// state by IP: pending auto-reverts and the trap, syslog and flap scheduler
// entries. A device created at a freed IP during that window would lose its
// own registrations to the old device's Stop. The gate keeps every create out
// until the teardown is done, and keeps a running batch's IP walk from seeing
// deviceIPs and tunInterfacePool cleared under it.
//
// Shutdown calls deleteAllDevicesUngated instead, so a running batch can
// never block or refuse shutdown.
func (sm *SimulatorManager) DeleteAllDevices() error {
	if !sm.createBatchGate.TryLock() {
		return sm.createBatchRefusal()
	}
	sm.deleteAll.Store(&deleteAllInfo{started: time.Now()})
	defer func() {
		// Clear BEFORE the unlock, the createBatch discipline.
		sm.deleteAll.Store(nil)
		sm.createBatchGate.Unlock()
	}()
	return sm.deleteAllDevicesUngated()
}

// deleteAllDevicesUngated is the delete-all teardown without the gate. Only
// DeleteAllDevices and Shutdown call it.
func (sm *SimulatorManager) deleteAllDevicesUngated() error {
	// Snapshot the device set and clear all registries under the lock, then
	// release it BEFORE the slow per-device teardown. Holding sm.mu across
	// Stop() for every device (each tears down 4 protocol servers + 3
	// exporters + TUN) blocked every reader — /status, /devices, /system-stats
	// — for the whole teardown, so the console froze ("nothing happens") at
	// fabric scale. A second REST delete-all is refused by the gate; for
	// Shutdown, clearing the maps up front still makes a second call
	// idempotent: it snapshots an empty map and tears down nothing.
	sm.mu.Lock()
	// Freeze check (FR35): delete-all is the biggest membership hammer and
	// must respect a running scenario like single-device delete does. The
	// graceful-shutdown path is unaffected in practice: the scenario
	// controller aborts (and unfreezes) before manager.Shutdown runs (D7).
	if err := sm.fleetFreezeCheckLocked(); err != nil {
		sm.mu.Unlock()
		return err
	}
	devices := make([]*DeviceSimulator, 0, len(sm.devices))
	deviceIDs := make([]string, 0, len(sm.devices))
	for deviceID, device := range sm.devices {
		devices = append(devices, device)
		deviceIDs = append(deviceIDs, deviceID)
		// Release per device, never reset: see sysNamesInUse.
		sm.releaseSysNameLocked(device.sysName)
	}
	sm.devices = make(map[string]*DeviceSimulator)
	sm.deviceIPs = make(map[string]struct{})
	sm.deviceTypesByIP = make(map[string]string)
	sm.devicesByIP = make(map[string]*DeviceSimulator)
	sm.tunPoolMutex.Lock()
	sm.tunInterfacePool = make(map[string]*TunInterface)
	sm.tunPoolMutex.Unlock()
	// Every device is gone, so every topology edge is now dangling —
	// drop them all (matches the per-device prune in DeleteDevice).
	// The ends are resolved here, under the lock, and released after it, as
	// DeleteDevice does. Every end is already gone from devicesByIP, so today
	// this stores nothing; it keeps Clear's contract (no peerDown outlives its
	// link) independent of who calls it.
	var releasedEnds []propEnd
	if sm.topology != nil {
		cleared := sm.topology.Clear()
		if sm.linkPropagationOn() {
			releasedEnds = sm.resolveLinkEndsLocked(cleared)
		}
	}
	sm.mu.Unlock()
	sm.releaseEnds(releasedEnds)

	// The fleet reset must also empty the alarm evaluator: DeleteAllDevices
	// bypasses DeleteDevice, and without this every optical channel stayed
	// enrolled forever — evaluated each cycle against a dead cycler, and
	// (via Register's keyed idempotency) shadowing any re-created device on
	// the same IP with the old device's band and start time. It removes each
	// deleted device's ENGINE, not everything at its IP: the IPs are free
	// now, and a device created at one may already have enrolled there.
	for _, device := range devices {
		sm.deregisterOpticalEngine(device.IP, device.metricsCycler.OpticalCyclerOf())
	}

	// Tear down outside the lock. The snapshot is private to this call, so the
	// API stays responsive throughout.
	var errors []string
	var tunInterfaces []string
	for i, device := range devices {
		if err := device.Stop(); err != nil {
			errors = append(errors, fmt.Sprintf("%s: %v", deviceIDs[i], err))
		}
		if device.tunIface != nil {
			// Always close FD on deletion regardless of PreAllocated status
			if device.tunIface.PreAllocated {
				device.tunIface.destroy()
			}
			tunInterfaces = append(tunInterfaces, device.tunIface.Name)
		}
	}

	// Bulk delete TUN interfaces for better performance
	if len(tunInterfaces) > 0 {
		if sm.useNamespace && sm.netNamespace != nil {
			// Delete interfaces in namespace
			if err := sm.bulkDeleteTunInterfacesInNamespace(tunInterfaces); err != nil {
				errors = append(errors, fmt.Sprintf("bulk TUN deletion in namespace: %v", err))
			}
		} else {
			if err := sm.bulkDeleteTunInterfaces(tunInterfaces); err != nil {
				errors = append(errors, fmt.Sprintf("bulk TUN deletion: %v", err))
			}
		}
	}

	if deleteAllTeardownProbe != nil {
		deleteAllTeardownProbe()
	}

	// Republish DNS zones now the fleet is empty (debounced; no-op if DNS off).
	sm.markDNSDirty()

	if len(errors) > 0 {
		return fmt.Errorf("errors deleting devices: %s", strings.Join(errors, ", "))
	}
	return nil
}

// Shutdown cleans up all resources including the network namespace
func (sm *SimulatorManager) Shutdown() error {
	log.Println("Shutting down simulator manager...")
	startTime := time.Now()

	// Stop any pending fidelity auto-revert.
	//
	// NOT because it would "fire into a torn-down manager" — the callback
	// touches only package globals and a log, never manager state — so the
	// placement here is not load-bearing and a later reader should not
	// preserve it as if it were. It is here so a pending timer does not
	// outlive the process's intent.
	//
	// Note this DROPS the revert rather than applying it, leaving the value at
	// whatever the temporary toggle set. Inert today: Shutdown has one caller,
	// the signal handler, which exits immediately afterwards. It becomes a real
	// bug if Shutdown is ever made non-terminal.
	cancelFidelityRevert()

	// D7: abort a running load-test scenario FIRST — before the export
	// subsystems tear down — so the scenario finalizes its report while
	// participant exporters still exist, and the fleet freeze is released.
	// The drain barrier is bounded (drainBarrierTimeout, nl6#567), but the
	// scheduler and ticker joins ahead of it in finish() are not, so this call
	// can still block on a stalled scheduler-driven write. See
	// abortActiveScenario.
	sm.abortActiveScenario()

	// Stop continuous profiling (nl6#635): drops its pending revert and
	// flushes the SDK's last upload, bounded by profilingUploadTimeout.
	// Process-global like fidelity, safe when it was never enabled, and after
	// the scenario abort so that "FIRST" above stays true.
	stopProfiling()

	// Stop the flow ticker goroutine and close every pooled shared socket.
	// Per the per-device-export-config refactor the subsystem is always-on
	// (design §D9); flowStopOnce ensures close(flowStopCh) is idempotent.
	// flowWg.Wait() guarantees the ticker has exited before we close pooled
	// sockets so Tick never races WriteTo against Close. Per-device sockets
	// are closed when each device's flowExporter.Close() runs.
	if sm.flowStopCh != nil {
		sm.flowStopOnce.Do(func() { close(sm.flowStopCh) })
		sm.flowWg.Wait()
	}
	sm.closeFlowConnPool()

	// Stop the trap subsystem (scheduler goroutine + per-device exporters +
	// shared fallback socket). Safe to call when trap export was never started.
	sm.StopTrapExport()

	// Stop the syslog subsystem (same shape as trap). Safe to call when
	// syslog export was never started.
	sm.StopSyslogExport()

	// Stop the gNMI subsystem. Walks every device and gracefully stops
	// its per-device gRPC server. Safe to call when never started.
	sm.StopGnmiSubsystem()

	// Stop the gNMI dial-out subsystem (per-device push exporters: cancel
	// each run loop and close its ClientConn). Safe to call when never started.
	sm.StopGnmiDialout()

	// Stop the YANG-Push exporters. Safe to call when never started.
	sm.StopYangPush()

	// Stop the shared optical SD/SF alarm evaluator alongside its peer
	// subsystems. Without this it is the one goroutine Shutdown leaves
	// running, firing state-driven traps into torn-down exporters.
	sm.mu.RLock()
	oa := sm.opticalAlarms
	sm.mu.RUnlock()
	if oa != nil {
		oa.Stop()
	}

	// Stop the DNS service-discovery subsystem (debounce worker + listeners).
	// Safe to call when never started.
	sm.StopDnsSubsystem()

	// Stop the flap scheduler (state-engine mutator goroutine). Safe to
	// call when never started. Cancels the Run context so the goroutine
	// unwinds even when blocked in `limiter.Wait`.
	sm.StopFlapSubsystem()

	// Cancel every pending REST auto-revert timer (POST .../oper-status
	// with a `duration` field). Without this, in-flight timers would
	// keep their goroutines alive across Shutdown, mutating an
	// effectively-dead state engine.
	sm.cancelAllAutoReverts()

	if sm.useNamespace && sm.netNamespace != nil {
		// Fast path: when using a namespace, deleting it instantly destroys all
		// TUN interfaces inside it. No need to delete them one by one.
		// Just close file descriptors and stop listeners in-process, then nuke the namespace.
		sm.shutdownFast()
	} else {
		// Slow path: no namespace, must delete interfaces individually
		if err := sm.deleteAllDevicesUngated(); err != nil {
			log.Printf("Warning: errors deleting devices during shutdown: %v", err)
		}
		sm.CleanupPreAllocatedInterfaces()
	}

	// Cleanup network namespace (deletes all interfaces inside it)
	if sm.netNamespace != nil {
		if err := sm.netNamespace.Close(); err != nil {
			log.Printf("Warning: failed to close network namespace: %v", err)
		}
		sm.netNamespace = nil
	}

	elapsed := time.Since(startTime)
	log.Printf("Simulator manager shutdown complete in %v", elapsed)
	return nil
}

// shutdownFast stops all device listeners and closes FDs without deleting TUN interfaces.
// The caller is responsible for deleting the namespace, which destroys all interfaces at once.
func (sm *SimulatorManager) shutdownFast() {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	deviceCount := len(sm.devices)
	log.Printf("Fast shutdown: closing %d devices (namespace deletion will clean up TUN interfaces)...", deviceCount)

	// Stop all device services (closes UDP/TCP listeners and TUN FDs)
	for _, device := range sm.devices {
		device.stopListenersOnly()
	}

	// Clear maps. The IP-keyed companion maps are cleared alongside
	// `devices` so that a subsequent Startup cycle starts from a clean
	// slate (previously these were leaked, letting stale IP→slug mappings
	// bleed into the next run and mis-resolving per-type catalogs).
	sm.devices = make(map[string]*DeviceSimulator)
	sm.deviceIPs = make(map[string]struct{})
	sm.deviceTypesByIP = make(map[string]string)
	sm.devicesByIP = make(map[string]*DeviceSimulator)
	sm.sysNamesInUse = nil
	sm.tunPoolMutex.Lock()
	// Close pre-allocated TUN FDs
	for _, tunIface := range sm.tunInterfacePool {
		if tunIface != nil {
			tunIface.destroy()
		}
	}
	sm.tunInterfacePool = make(map[string]*TunInterface)
	sm.tunPoolMutex.Unlock()

	log.Printf("Fast shutdown: all %d device listeners closed", deviceCount)
}

// SetupRoutesForDevices adds host routes to make devices accessible from external machines
func (sm *SimulatorManager) SetupRoutesForDevices(startIP string, count int, netmask string) error {
	if !sm.useNamespace || sm.netNamespace == nil {
		// No namespace, routes not needed (interfaces are in root namespace)
		return nil
	}

	return sm.netNamespace.AddRouteForDevices(startIP, count, netmask)
}

// SetupRoutesFromDevices adds host routes based on actual device IPs rather than
// calculating from startIP + count, ensuring no subnets are missed.
func (sm *SimulatorManager) SetupRoutesFromDevices(netmask string) error {
	if !sm.useNamespace || sm.netNamespace == nil {
		return nil
	}

	// Collect unique networks at the batch prefix — one /16 for the flat
	// management plane, per-/24 for an explicit /24 batch (see ipalloc.go).
	prefix := parsePrefix(netmask)
	sm.mu.RLock()
	subnets := make(map[string]bool)
	for _, device := range sm.devices {
		if cidr := networkCIDR(device.IP, prefix); cidr != "" {
			subnets[cidr] = true
		}
	}
	sm.mu.RUnlock()

	for subnet := range subnets {
		if err := sm.netNamespace.addHostRoute(subnet); err != nil {
			log.Printf("Warning: failed to add route for %s: %v", subnet, err)
		}
	}

	return nil
}

// ensureAllSubnetRoutes adds host routes covering every subnet between startIP
// and currentIP at the batch prefix — a single /16 for the flat management
// plane, or per-/24 for an explicit /24 batch (see ipalloc.go).
func (sm *SimulatorManager) ensureAllSubnetRoutes(startIP net.IP, netmask string) {
	if sm.netNamespace == nil {
		return
	}

	start := startIP.To4()
	if start == nil {
		return
	}

	sm.mu.RLock()
	end := sm.currentIP.To4()
	if end == nil {
		sm.mu.RUnlock()
		return
	}
	endCopy := make(net.IP, 4)
	copy(endCopy, end)
	sm.mu.RUnlock()

	routes := networkRoutesBetween(start, endCopy, parsePrefix(netmask))
	for _, cidr := range routes {
		sm.netNamespace.addHostRoute(cidr)
	}
	log.Printf("ensureAllSubnetRoutes: added %d route(s) covering %s - %s",
		len(routes), start.String(), endCopy.String())
}
