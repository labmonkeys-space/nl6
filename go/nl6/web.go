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
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
)

// Web handlers for HTTP API endpoints

// createResponseWriteTimeout is the write deadline the create handler re-arms
// once its batch returns (nl6#746). The batch can run for minutes, past the
// server's 30 s WriteTimeout; the re-arm replaces the expired deadline so the
// response is delivered, and still bounds the write so a client that stopped
// reading cannot pin the connection. The body is under 1 KiB, so 10 s is
// generous for any reader that is reading.
const createResponseWriteTimeout = 10 * time.Second

// armCreateResponseDeadline is the re-arm. A var only so a test can observe the
// call, which a well-behaved client never can.
var armCreateResponseDeadline = func(rc *http.ResponseController, deadline time.Time) error {
	return rc.SetWriteDeadline(deadline)
}

var logCreateDeadlineErr sync.Once

// adjustCreateDeadline never fails the request: the batch is worth more than
// the deadline. http.ErrNotSupported is expected from writers with no
// connection (httptest.ResponseRecorder), so only other errors are logged, once.
func adjustCreateDeadline(err error) {
	if err == nil || errors.Is(err, http.ErrNotSupported) {
		return
	}
	logCreateDeadlineErr.Do(func() {
		log.Printf("create devices: cannot adjust the connection deadline, a long batch may lose its response: %v", err)
	})
}

func createDevicesHandler(w http.ResponseWriter, r *http.Request) {
	var req CreateDevicesRequest
	// 64 KiB cap is generous for the create-devices schema (most
	// requests are well under 1 KiB). DisallowUnknownFields surfaces
	// typo'd JSON keys (e.g. `if_flap_secnario`) as 400 rather than
	// silently dropping them — matches the trap/syslog/interface-state
	// POST conventions.
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		sendErrorResponse(w, "Invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}

	if req.DeviceCount <= 0 {
		sendErrorResponse(w, "Device count must be greater than 0", http.StatusBadRequest)
		return
	}
	// Upper bound: per-count allocations (device IP slices, worker pools)
	// scale with this request-controlled value, so cap it at the simulator's
	// design ceiling instead of letting a single request drive an OOM
	// (CodeQL go/uncontrolled-allocation-size). 100k comfortably covers the
	// 30k+ target fleet and a flat /16 management plane.
	if req.DeviceCount > 100000 {
		sendErrorResponse(w, "Device count must be at most 100000", http.StatusBadRequest)
		return
	}
	// MaxWorkers sizes worker-pool channels: 0 selects the adaptive default;
	// negative would panic make(chan, n) and huge values defeat the pool.
	if req.MaxWorkers < 0 || req.MaxWorkers > 1000 {
		sendErrorResponse(w, "max_workers must be between 0 (auto) and 1000", http.StatusBadRequest)
		return
	}
	// sys_name, location and the coordinates: their shape needs no server
	// state. Whether the name is free is server state, judged in the batch
	// under the create gate (claimSysName), which answers 409.
	if err := validateCreateIdentity(&req); err != nil {
		sendErrorResponse(w, err.Error(), http.StatusBadRequest)
		return
	}

	// The fleet defaults to a flat /16 management plane: an omitted netmask
	// opts into it. Explicit "24" / "8" are still honored by the shared
	// allocation rule (see ipalloc.go nextHost / parsePrefix). Reject any other
	// value rather than silently coercing it — the netmask is passed verbatim to
	// `ip addr add` for the TUN, so an unsupported prefix would otherwise leave
	// the device's on-link mask disagreeing with the allocation/route prefix.
	if req.Netmask == "" {
		req.Netmask = "16"
	}
	switch req.Netmask {
	case "8", "16", "24":
	default:
		sendErrorResponse(w, "netmask must be 8, 16, or 24", http.StatusBadRequest)
		return
	}

	// start_ip is NOT checked here. The checks above are field-SHAPE checks
	// that need no server state; start_ip's verdict (parseStartIP) lives inside
	// the batch, below the create gate, and reaches this handler as a typed
	// error that createDevicesErrorResponse maps to 400 (nl6#942, nl6#943).

	snmpPort := req.SNMPPort
	if snmpPort == 0 {
		snmpPort = DEFAULT_SNMP_PORT
	}
	if snmpPort < 1 || snmpPort > 65535 {
		sendErrorResponse(w, "snmp_port must be between 1 and 65535", http.StatusBadRequest)
		return
	}

	// Reject a privacy-enabled SNMPv3 block with no password here rather
	// than at first encrypted request: the same 400-not-201 reasoning as the
	// TLS ca_pem blocks, since a 201 followed by per-device key-derivation
	// failure gives the operator nothing to act on.
	if err := req.SNMPv3.Validate(); err != nil {
		sendErrorResponse(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Parse and validate per-device export blocks. Each block is
	// optional; missing or nil → export disabled for batch. Validation
	// failures return 400 with the underlying error so the operator
	// can see what went wrong. After phases 4 and 5 each block now
	// drives a real per-device exporter via the always-on subsystem.
	// Validate optional if_error_scenario before constructing the seed
	// so we reject unknown values atomically and don't partially mutate
	// manager state.
	ifErrScenario, err := ParseIfErrorScenario(req.IfErrorScenario)
	if err != nil {
		sendErrorResponse(w, err.Error(), http.StatusBadRequest)
		return
	}
	ifFlapScenario, err := ParseIfFlapScenario(req.IfFlapScenario)
	if err != nil {
		sendErrorResponse(w, err.Error(), http.StatusBadRequest)
		return
	}

	ifLoadScenario, err := ParseIfLoadScenario(req.IfLoadScenario)
	if err != nil {
		sendErrorResponse(w, err.Error(), http.StatusBadRequest)
		return
	}

	opticalScenario, err := ParseOpticalScenario(req.OpticalScenario)
	if err != nil {
		sendErrorResponse(w, err.Error(), http.StatusBadRequest)
		return
	}
	// A non-clean optical band on a request whose every device type carries
	// no OCH inventory is the same stated contradiction as an explicit flow
	// block on a layer-1 platform, so it gets the same 400 rather than a 201
	// that echoes a band back for a device where it does nothing.
	if rf, ok := opticalIncapableRequest(req, opticalScenario); ok {
		sendErrorResponse(w, fmt.Sprintf(
			"device type %q has no optical channels: optical_scenario applies only to coherent optical transport types; remove the \"optical_scenario\" field",
			rf), http.StatusBadRequest)
		return
	}

	// Write admission for this batch (nl6#690). An unknown security level is a
	// 400, never a silent default: the caller who typed it is the one who has
	// to hear that their fleet is not restricted the way they think.
	setAdmission, err := newSetAdmission(req.WriteCommunity, req.SNMPv3)
	if err != nil {
		sendErrorResponse(w, err.Error(), http.StatusBadRequest)
		return
	}

	seed := &ExportSeed{
		Flow:            req.Flow,
		Traps:           req.Traps,
		Syslog:          req.Syslog,
		GnmiDialout:     req.GnmiDialout,
		NetconfCallHome: req.NetconfCallHome,
		YangPush:        req.YangPush,
		IfErrorScenario: ifErrScenario,
		IfFlapScenario:  ifFlapScenario,
		IfLoadScenario:  ifLoadScenario,
		OpticalScenario: opticalScenario,
		SetAdmission:    setAdmission,
	}
	seed.SysName, seed.Location = requestIdentity(&req)
	// Record whether each interval was EXPLICITLY supplied, from the RAW
	// request — ApplyDefaults below stamps the package default over an omitted
	// zero and destroys the distinction permanently. Every downstream surface
	// (the attach logs, the read-back, a re-POST of an exported inventory)
	// depends on this marker to tell "the operator asked for 10s" from "the
	// operator asked for nothing".
	seed.Syslog.markIntervalProvenance()
	seed.Traps.markIntervalProvenance()
	seed.Flow.markIntervalProvenance()

	// Disclose interval settings the engine will not honor, to the caller who
	// set them. The detection already existed in all three managers but was
	// routed to a log, warn-once-per-subsystem-lifecycle, which never reaches
	// an operator driving the simulator over HTTP.
	//
	// The `warnings` channel is retained deliberately even though nothing
	// populates it today: it is the general "your request was accepted, but
	// here is something you should know" surface, and re-adding it later is
	// more churn than leaving it. The interval disclosures that used to fill it
	// became a 400 in nl6#445 — a field the engine cannot honour is refused at
	// the door rather than stored, echoed and ignored.
	//
	// The nil check on `manager` exists for handler-level tests, which
	// deliberately construct none (see web_create_devices_scenario_test.go).
	var exportWarnings []exportWarning
	_ = manager

	// rejectWith fails the request while still handing back any disclosures.
	rejectWith := func(msg string, code int) {
		if len(exportWarnings) == 0 {
			sendErrorResponse(w, msg, code)
			return
		}
		sendErrorResponseWithData(w, msg, code, RejectedRequestData{Warnings: exportWarnings})
	}

	if seed.Flow != nil {
		seed.Flow.ApplyDefaults()
		if err := seed.Flow.Validate(); err != nil {
			rejectWith(err.Error(), http.StatusBadRequest)
			return
		}
		// An explicit flow block on a request whose every device is a type
		// that natively exports no flow records is a contradiction the
		// caller stated on purpose, so reject it rather than silently
		// dropping the config.
		//
		// This has to consider the resolved type set, not just
		// req.ResourceFile: a category-filtered round-robin batch
		// (`{"round_robin":true,"category":"Optical Transport"}`) names no
		// resource file yet resolves to flow-incapable types only, and
		// would otherwise return 201 while every device silently lost its
		// flow config.
		//
		// A *mixed* round-robin batch is deliberately still accepted — the
		// flow-capable devices export and the incapable ones are skipped
		// with a log line, because failing the batch would make a
		// batch-wide flow seed unusable with -round-robin.
		if rf, ok := flowIncapableRequest(req); ok {
			rejectWith(flowIncapableMessage(rf), http.StatusBadRequest)
			return
		}
		// Third sibling of the two capability gates above. Evaluated AFTER
		// the flow gate so a flow-incapable type stays a flow rejection and
		// never mentions NBAR2. Same round-robin semantics: only an entirely
		// incapable type set is refused; a mixed batch is accepted and its
		// incapable devices degrade to plain IPFIX at creation
		// (degradeNbar2IfIncapable).
		if rf, ok := nbar2IncapableRequest(req); ok {
			rejectWith(nbar2IncapableMessage(rf), http.StatusBadRequest)
			return
		}
	}
	if seed.Traps != nil {
		seed.Traps.ApplyDefaults()
		if err := seed.Traps.Validate(); err != nil {
			rejectWith(err.Error(), http.StatusBadRequest)
			return
		}
		// INFORM mode requires per-device UDP source binding so the
		// exporter can demux acks without a global request-id table.
		// Reject the whole batch with 400 here rather than letting
		// each device fail the attach individually (phase 4.6) — atomic
		// batch failure matches the contract for every other validation
		// rule on this endpoint.
		if strings.EqualFold(seed.Traps.Mode, "inform") && !manager.TrapSourcePerDevice() {
			rejectWith("traps: mode=inform requires the simulator-wide -trap-source-per-device flag (default true) to be enabled", http.StatusBadRequest)
			return
		}
	}
	if seed.Syslog != nil {
		seed.Syslog.ApplyDefaults()
		if err := seed.Syslog.Validate(); err != nil {
			rejectWith(err.Error(), http.StatusBadRequest)
			return
		}
	}
	if seed.GnmiDialout != nil {
		seed.GnmiDialout.ApplyDefaults()
		if err := seed.GnmiDialout.Validate(); err != nil {
			rejectWith(err.Error(), http.StatusBadRequest)
			return
		}
	}
	if seed.NetconfCallHome != nil {
		if !manager.netconfSubsystemActive.Load() {
			rejectWith("netconf_callhome: the NETCONF subsystem is off; start the simulator with -netconf-enable", http.StatusBadRequest)
			return
		}
		if err := seed.NetconfCallHome.ValidateFor(req.DeviceCount); err != nil {
			rejectWith(err.Error(), http.StatusBadRequest)
			return
		}
		if rf, ok := netconfCallHomeIncapableRequest(req); ok {
			rejectWith(fmt.Sprintf("netconf_callhome: device type %q has no NETCONF call home; remove the \"netconf_callhome\" block", rf), http.StatusBadRequest)
			return
		}
	}
	if seed.YangPush != nil {
		seed.YangPush.ApplyDefaults()
		if err := seed.YangPush.Validate(); err != nil {
			rejectWith(err.Error(), http.StatusBadRequest)
			return
		}
		if rf, ok := yangPushIncapableRequest(req, manager.defaultResourceKey); ok {
			rejectWith(fmt.Sprintf("yang_push: device type %q cannot stream YANG-Push (only %s can); remove the \"yang_push\" block", rf, ypPublisherTypes()), http.StatusBadRequest)
			return
		}
		if !manager.netconfSubsystemActive.Load() {
			yangPushNetconfOffWarned.Do(func() {
				log.Printf("yang_push: the NETCONF subsystem is off (-netconf-enable); collectors cannot fetch the YANG library or modules over NETCONF, so schema validation will fail")
			})
		}
	}
	// Always route through CreateDevicesWithOptions with pre-allocation on:
	// the former CreateDevices fallback was exactly CreateDevicesWithOptions
	// with preAllocate=true, maxWorkers=0, so this preserves behaviour while
	// giving us the actual created count (req.MaxWorkers is 0 when unset).
	//
	// The batch can run for minutes at fleet scale, past the server's 30 s
	// WriteTimeout, which closed the connection with no response while the
	// batch went on to succeed (nl6#746). Nothing is written during the batch,
	// so an expired deadline costs nothing until the response: re-arming it
	// once the batch returns, above the branch, delivers and bounds both
	// responses. net.Conn documents that a passed deadline can be extended.
	created, err := manager.CreateDevicesWithOptions(req.StartIP, req.DeviceCount, req.Netmask, req.ResourceFile, req.SNMPv3, true, req.MaxWorkers, req.RoundRobin, req.Category, snmpPort, seed)
	adjustCreateDeadline(armCreateResponseDeadline(http.NewResponseController(w), time.Now().Add(createResponseWriteTimeout)))
	if err != nil {
		msg, status := createDevicesErrorResponse(err)
		// The full path goes to the LOG here, and only here (nl6#538). The
		// error type renders twice on purpose — Error() with the resolved
		// path for the operator reading logs, PublicMessage() with the base
		// name for the caller — and sendErrorResponse writes only the HTTP
		// body, so without this line the second rendering was the only one
		// ever emitted and the path reached nobody.
		logCreateDevicesFailure(err, status)
		// "Retry once it finishes" is machine-actionable advice, so say it in a
		// header a client can act on without parsing prose (nl6#565 review R10).
		// A fixed, deliberately short interval: the remaining work is not known
		// to this handler (the running batch's requested count is not its rate),
		// and a poller can read create_batch_in_progress from
		// GET /api/v1/status instead of guessing.
		//
		// Keyed on the batch error, not on the 409: a frozen fleet is also a 409
		// but has no known end, and the missing header is how a client tells
		// the two apart (nl6#1115).
		if errors.Is(err, errCreateBatchInProgress) {
			w.Header().Set("Retry-After", createConflictRetryAfterSeconds)
		}
		sendErrorResponse(w, msg, status)
		return
	}

	// Report the ACTUAL created count, not the requested count — some devices
	// can fail to start under resource pressure at scale, and silently echoing
	// the request made partial failures invisible (a Clos fabric would then
	// reference never-created devices as "unresolved" topology links).
	failed := req.DeviceCount - created
	msg := fmt.Sprintf("Created %d devices starting from %s", created, req.StartIP)
	if failed > 0 {
		msg = fmt.Sprintf("Created %d of %d devices (%d failed to start) starting from %s", created, req.DeviceCount, failed, req.StartIP)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(APIResponse{
		Success: true,
		Message: msg,
		Data:    CreateDevicesResult{Created: created, Requested: req.DeviceCount, Failed: failed, Warnings: exportWarnings},
	})
}

func listDevicesHandler(w http.ResponseWriter, r *http.Request) {
	devices := manager.ListDevices()
	sendDataResponse(w, devices)
}

func listResourcesHandler(w http.ResponseWriter, r *http.Request) {
	resources := manager.ListAvailableResources()
	sendDataResponse(w, resources)
}

func statusHandler(w http.ResponseWriter, r *http.Request) {
	status := manager.GetStatus()
	sendDataResponse(w, status)
}

func systemStatsHandler(w http.ResponseWriter, r *http.Request) {
	stats := GetSystemStats()
	sendDataResponse(w, stats)
}

// versionHandler implements GET /api/v1/version. The version is immutable
// per process, so the response is marked cacheable (private, max-age=3600)
// to cut chatter on page reloads. `private` keeps shared proxies from
// caching one simulator's version across other operators or across a
// binary swap-and-restart inside the TTL. Shape:
//
//	{"version": "v0.5.0"}
func versionHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_ = json.NewEncoder(w).Encode(map[string]string{"version": Version})
}

func flowStatusHandler(w http.ResponseWriter, r *http.Request) {
	status := manager.GetFlowStatus()
	sendDataResponse(w, status)
}

// trapStatusHandler implements GET /api/v1/traps/status. Returns a
// TrapStatus JSON body (shape documented in trap_manager.go).
func trapStatusHandler(w http.ResponseWriter, r *http.Request) {
	manager.WriteTrapStatusJSON(w)
}

// syslogStatusHandler implements GET /api/v1/syslog/status. Returns a
// SyslogStatus JSON body (shape documented in syslog_manager.go).
func syslogStatusHandler(w http.ResponseWriter, r *http.Request) {
	manager.WriteSyslogStatusJSON(w)
}

// fireSyslogHandler implements POST /api/v1/devices/{ip}/syslog. Body:
//
//	{ "name": "interface-down", "templateOverrides": {"IfIndex": "3"} }
//
// Returns 202 Accepted with {} on success. Bypasses the global rate
// limiter (pre-flight 1.4): on-demand fires are for test-harness use and
// should not compete with scheduled traffic for tokens.
// Status code mapping:
//   - 503 when syslog export is not enabled
//   - 404 when the device IP is unknown
//   - 400 when the catalog entry name is unknown or JSON is malformed
func fireSyslogHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	ip := vars["ip"]

	var req struct {
		Name              string            `json:"name"`
		TemplateOverrides map[string]string `json:"templateOverrides"`
	}
	// Bound the request body so a malicious or misconfigured client can't
	// force an unbounded allocation on the admin-plane HTTP surface.
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	// Reject unknown field names so typo'd override keys (e.g.
	// `tempalteOverrides`) surface as a 400 instead of being silently
	// dropped and producing confusing "overrides didn't apply" debugging.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		sendErrorResponse(w, "Invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.Name == "" {
		sendErrorResponse(w, "name is required", http.StatusBadRequest)
		return
	}

	if err := manager.FireSyslogOnDevice(ip, req.Name, req.TemplateOverrides); err != nil {
		var entryErr *SyslogEntryNotFoundError
		switch {
		case errors.Is(err, ErrSyslogExportDisabled):
			sendErrorResponse(w, err.Error(), http.StatusServiceUnavailable)
		case errors.Is(err, ErrSyslogCatalogUnavailable):
			// Pathological manager state — see trap handler for rationale.
			sendErrorResponse(w, err.Error(), http.StatusInternalServerError)
		case errors.Is(err, ErrSyslogDeviceNotFound):
			sendErrorResponse(w, err.Error(), http.StatusNotFound)
		case errors.As(err, &entryErr):
			// Enriched 400: the device's resolved catalog and its
			// entries list so operators can self-service.
			// FireSyslogOnDevice always wraps unknown-entry failures
			// in *SyslogEntryNotFoundError, so this arm handles every
			// ErrSyslogEntryNotFound case.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error":            entryErr.Error(),
				"catalog":          entryErr.Catalog,
				"availableEntries": entryErr.Entries,
			})
		default:
			sendErrorResponse(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write([]byte("{}"))
}

// fireTrapHandler implements POST /api/v1/devices/{ip}/trap. Body:
//
//	{ "name": "linkDown", "varbindOverrides": {"IfIndex": "3"} }
//
// Returns 202 Accepted with {"requestId": N} on success.
// Status code mapping:
//   - 503 when trap export is not enabled
//   - 404 when the device IP is unknown
//   - 400 when the catalog entry name is unknown
func fireTrapHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	ip := vars["ip"]

	var req struct {
		Name             string            `json:"name"`
		VarbindOverrides map[string]string `json:"varbindOverrides"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		sendErrorResponse(w, "Invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.Name == "" {
		sendErrorResponse(w, "name is required", http.StatusBadRequest)
		return
	}

	reqID, err := manager.FireTrapOnDevice(ip, req.Name, req.VarbindOverrides)
	if err != nil {
		var entryErr *TrapEntryNotFoundError
		switch {
		case errors.Is(err, ErrTrapExportDisabled):
			sendErrorResponse(w, err.Error(), http.StatusServiceUnavailable)
		case errors.Is(err, ErrTrapCatalogUnavailable):
			// Pathological manager state — client retrying later
			// won't help. Map to 500 rather than 503.
			sendErrorResponse(w, err.Error(), http.StatusInternalServerError)
		case errors.Is(err, ErrTrapDeviceNotFound):
			sendErrorResponse(w, err.Error(), http.StatusNotFound)
		case errors.As(err, &entryErr):
			// 400 with available entries so operators can self-service
			// when they target the wrong catalog (e.g., Cisco entry
			// name on a Juniper device). FireTrapOnDevice always wraps
			// ErrTrapEntryNotFound in *TrapEntryNotFoundError, so this
			// arm handles every unknown-entry case.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error":            entryErr.Error(),
				"catalog":          entryErr.Catalog,
				"availableEntries": entryErr.Entries,
			})
		default:
			sendErrorResponse(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]uint32{"requestId": reqID})
}

func deleteDeviceHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	deviceID := vars["id"]

	err := manager.DeleteDevice(deviceID)
	if err != nil {
		message, status := deleteDeviceErrorResponse(err)
		sendErrorResponse(w, message, status)
		return
	}

	sendSuccessResponse(w, fmt.Sprintf("Device %s deleted", deviceID))
}

func deleteAllDevicesHandler(w http.ResponseWriter, r *http.Request) {
	err := manager.DeleteAllDevices()
	if err != nil {
		message, status := deleteDeviceErrorResponse(err)
		// Another holder of the device-creation gate is transient, so say
		// when to retry. Keyed on the gate error, not on the 409, as in the
		// create handler: a frozen fleet is also a 409 and has no known end.
		if errors.Is(err, errCreateBatchInProgress) {
			w.Header().Set("Retry-After", createConflictRetryAfterSeconds)
		}
		sendErrorResponse(w, message, status)
		return
	}

	sendSuccessResponse(w, "All devices deleted")
}

func exportDevicesCSVHandler(w http.ResponseWriter, r *http.Request) {
	devices := manager.ListDevices()

	// Set headers for CSV download
	filename := fmt.Sprintf("devices_%s.csv", time.Now().Format("2006-01-02_15-04-05"))
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))

	// Create CSV writer
	writer := csv.NewWriter(w)
	defer writer.Flush()

	// Write CSV headers. "Resource File" is appended at the end so any
	// downstream consumer that indexes columns positionally
	// (`awk -F,`, spreadsheet macros) keeps working — inserting mid-row
	// would silently shift every column to its right.
	headers := []string{"Device ID", "IP Address", "Interface", "SNMP Port", "SSH Port", "Status", "Resource File"}
	if err := writer.Write(headers); err != nil {
		http.Error(w, "Failed to write CSV headers", http.StatusInternalServerError)
		return
	}

	// Write device data
	for _, device := range devices {
		status := "Stopped"
		if device.Running {
			status = "Running"
		}

		interfaceName := device.Interface
		if interfaceName == "" {
			interfaceName = "N/A"
		}

		// Auto-start devices (CLI -auto-start-ip path) carry an empty
		// resource_file — substitute N/A to match the Interface
		// column's convention and avoid an indistinguishable-from-error
		// empty cell mid-row.
		resourceFile := device.ResourceFile
		if resourceFile == "" {
			resourceFile = "N/A"
		}

		record := []string{
			device.ID,
			device.IP,
			interfaceName,
			fmt.Sprintf("%d", device.SNMPPort),
			fmt.Sprintf("%d", device.SSHPort),
			status,
			resourceFile,
		}

		if err := writer.Write(record); err != nil {
			http.Error(w, "Failed to write CSV record", http.StatusInternalServerError)
			return
		}
	}
}

func generateRouteScriptHandler(w http.ResponseWriter, r *http.Request) {
	devices := manager.ListDevices()

	// Set headers for script download
	filename := fmt.Sprintf("add_simulator_routes_%s.sh", time.Now().Format("2006-01-02_15-04-05"))
	w.Header().Set("Content-Type", "application/x-sh")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))

	// Generate bash script content
	script := generateRouteScript(devices)
	w.Write([]byte(script))
}

// Helper functions for API responses
func sendSuccessResponse(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(APIResponse{
		Success: true,
		Message: message,
	})
}

func sendDataResponse(w http.ResponseWriter, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(APIResponse{
		Success: true,
		Message: "Success",
		Data:    data,
	})
}

func sendErrorResponse(w http.ResponseWriter, message string, statusCode int) {
	sendErrorResponseWithData(w, message, statusCode, nil)
}

// sendErrorResponseWithData is sendErrorResponse plus a payload, for the case
// where a rejected request still carries information the caller needs.
//
// APIResponse already had a Data field; error responses simply never set it, so
// this changes no envelope shape and existing error bodies stay byte-identical
// (a nil Data is dropped by omitempty). Its one use today is attaching interval
// disclosures to a 400, so a caller learns in ONE round trip both that their
// request was invalid and that one of their fields would have been inert
// anyway.
func sendErrorResponseWithData(w http.ResponseWriter, message string, statusCode int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	json.NewEncoder(w).Encode(APIResponse{
		Success: false,
		Message: message,
		Data:    data,
	})
}

// decodeSwitchRequest decodes the body of a small switch request (at most
// 4 KiB) into v and reports whether it succeeded. An unknown key, a second
// object after the first, malformed JSON or an over-long body is answered
// with a 400 here, and the caller returns.
func decodeSwitchRequest(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	dec := json.NewDecoder(r.Body)
	// A typo'd key is a 400, not a silently dropped field.
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		sendErrorResponse(w, "Invalid JSON: "+err.Error(), http.StatusBadRequest)
		return false
	}
	// A strict decoder must not then silently drop a whole second object:
	// `{"silent":true}{"silent":false}` applied only the first and returned 200.
	if dec.More() {
		sendErrorResponse(w, "Invalid JSON: unexpected content after the request object",
			http.StatusBadRequest)
		return false
	}
	return true
}

// Web UI handler - serves the index.html from web directory
func webUIHandler(w http.ResponseWriter, r *http.Request) {
	http.ServeFile(w, r, "web/index.html")
}

// Setup REST API routes
func setupRoutes() *mux.Router {
	router := mux.NewRouter()

	// Web UI
	router.HandleFunc("/", webUIHandler).Methods("GET")
	router.HandleFunc("/ui", webUIHandler).Methods("GET")

	// Static web assets (CSS, JS)
	router.PathPrefix("/web/").Handler(http.StripPrefix("/web/", http.FileServer(http.Dir("web"))))

	// API routes
	api := router.PathPrefix("/api/v1").Subrouter()
	api.HandleFunc("/fidelity", fidelityStatusHandler).Methods("GET")
	api.HandleFunc("/fidelity", fidelityToggleHandler).Methods("POST")
	api.HandleFunc("/journal", journalGetHandler).Methods("GET")
	api.HandleFunc("/journal", journalToggleHandler).Methods("POST")
	api.HandleFunc("/snapshot", fleetSnapshotHandler).Methods("GET")
	api.HandleFunc("/flags", startupFlagsHandler).Methods("GET")
	// Continuous profiling gate: same shape as /fidelity.
	api.HandleFunc("/profiling", profilingStatusHandler).Methods("GET")
	api.HandleFunc("/profiling", profilingToggleHandler).Methods("POST")
	api.HandleFunc("/devices", createDevicesHandler).Methods("POST")
	api.HandleFunc("/devices", listDevicesHandler).Methods("GET")
	api.HandleFunc("/devices/export", exportDevicesCSVHandler).Methods("GET")
	api.HandleFunc("/devices/routes", generateRouteScriptHandler).Methods("GET")
	api.HandleFunc("/devices/{id}", deleteDeviceHandler).Methods("DELETE")
	api.HandleFunc("/devices", deleteAllDevicesHandler).Methods("DELETE")
	api.HandleFunc("/resources", listResourcesHandler).Methods("GET")
	// Evicts cached device profiles so the next creation re-reads them; never
	// mutates what a running device serves (nl6#519).
	api.HandleFunc("/resources/reload", reloadResourcesHandler).Methods("POST")
	api.HandleFunc("/status", statusHandler).Methods("GET")
	api.HandleFunc("/system-stats", systemStatsHandler).Methods("GET")
	api.HandleFunc("/version", versionHandler).Methods("GET")
	api.HandleFunc("/flows/status", flowStatusHandler).Methods("GET")
	api.HandleFunc("/traps/status", trapStatusHandler).Methods("GET")
	api.HandleFunc("/devices/{ip}/trap", fireTrapHandler).Methods("POST")
	api.HandleFunc("/syslog/status", syslogStatusHandler).Methods("GET")
	api.HandleFunc("/devices/{ip}/syslog", fireSyslogHandler).Methods("POST")
	api.HandleFunc("/gnmi/status", gnmiStatusHandler).Methods("GET")
	api.HandleFunc("/gnmi/dialout/status", gnmiDialoutStatusHandler).Methods("GET")
	api.HandleFunc("/yangpush/status", yangPushStatusHandler).Methods("GET")
	api.HandleFunc("/yangpush/reset", yangPushResetHandler).Methods("POST")
	api.HandleFunc("/netconf/status", netconfStatusHandler).Methods("GET")
	api.HandleFunc("/netconf/callhome/status", netconfCallHomeStatusHandler).Methods("GET")
	api.HandleFunc("/netconf/tls", netconfTLSGetHandler).Methods("GET")
	api.HandleFunc("/netconf/tls", netconfTLSPutHandler).Methods("PUT")
	api.HandleFunc("/tls/ca", tlsCAHandler).Methods("GET")
	api.HandleFunc("/dns/status", dnsStatusHandler).Methods("GET")
	api.HandleFunc("/prometheus/sd", prometheusSDHandler).Methods("GET")
	api.HandleFunc("/devices/{ip}/interfaces/{ifIndex}/oper-status", setOperStatusHandler).Methods("POST")
	// On-demand optical degradation (#334): drive one channel across the FEC
	// threshold, optionally for a bounded window.
	api.HandleFunc("/devices/{ip}/optical/{component}/degrade", degradeOpticalHandler).Methods("POST")
	api.HandleFunc("/devices/{ip}/optical", opticalStatusHandler).Methods("GET")
	api.HandleFunc("/devices/{ip}/interfaces/{ifIndex}/admin-status", setAdminStatusHandler).Methods("POST")
	api.HandleFunc("/topology", createTopologyHandler).Methods("POST")
	api.HandleFunc("/topology", listTopologyHandler).Methods("GET")
	api.HandleFunc("/topology", deleteTopologyHandler).Methods("DELETE")
	api.HandleFunc("/topology/status", topologyStatusHandler).Methods("GET")
	api.HandleFunc("/topology/graph", topologyGraphHandler).Methods("GET")

	// Load-test scenario control surface (epic 1).
	api.HandleFunc("/scenarios", createScenarioHandler).Methods("POST")
	api.HandleFunc("/scenarios", listScenariosHandler).Methods("GET")
	api.HandleFunc("/scenarios/{id}/arm", armScenarioHandler).Methods("POST")
	api.HandleFunc("/scenarios/{id}/start", startScenarioHandler).Methods("POST")
	api.HandleFunc("/scenarios/{id}/stop", stopScenarioHandler).Methods("POST")
	api.HandleFunc("/scenarios/{id}/report", scenarioReportHandler).Methods("GET")
	api.HandleFunc("/scenarios/{id}/metrics", scenarioMetricsHandler).Methods("GET")
	api.HandleFunc("/scenarios/{id}", scenarioStatusHandler).Methods("GET")
	api.HandleFunc("/scenarios/{id}", deleteScenarioHandler).Methods("DELETE")

	// The gated pprof surface, on the ROOT router so Grafana Alloy's default
	// scrape paths resolve. Every path under it answers 503 while profiling
	// is off (nl6#635); see profiling.go.
	router.PathPrefix(profilingPprofPath).Handler(newPprofHandler())
	// Without the trailing slash the prefix does not match and the path fell
	// through to a plain 404, which reads as "no such surface" rather than
	// "gated". Redirect onto the gated prefix instead.
	router.Path(strings.TrimSuffix(profilingPprofPath, "/")).Handler(
		http.RedirectHandler(profilingPprofPath, http.StatusMovedPermanently))

	// Health check
	router.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	}).Methods("GET")

	return router
}

// createDevicesErrorResponse maps a CreateDevicesWithOptions failure to the
// body and status the device-creation endpoint answers with.
//
// Every CLASSIFIED resource fault is caller data that is wrong, so all of them
// take the same 400 as opticalIncapableRequest and flowIncapableRequest, not a
// 500 (nl6#538). That covers the ABSENT kind too: resource_file is a
// caller-controlled field, and naming a device type that does not exist is an
// unsatisfiable request, not server state. The two sentinels still differ
// elsewhere — round-robin skips a not-found type and fails on an invalid one —
// which is why they are two and not one.
//
// A 400 body is rendered by PublicMessage: base name only, every path-shaped
// token in the message base-named too, control characters and bidi formatting
// runes stripped, length capped. NOTE the limit — non-disclosure holds for the
// classified branch ALONE. The 500 branch below returns err.Error() verbatim,
// and several unclassified loader errors (a failed os.Open, a failed ReadDir)
// embed the full path; those are server-side faults, and the caller who caused
// one is not the caller who reads it.
//
// The path is not lost by rendering publicly: the handler logs the full err
// before calling this.
//
// This is a function rather than an inline branch so a test can drive the
// mapping directly; the handler is separately pinned end to end by
// TestCreateDevicesHandlerRejectsBadResourceFile.
// logCreateDevicesFailure emits the operator-facing half of a rejection: the
// full, unredacted error, which for a classified resource fault is the only
// place the resolved path appears.
func logCreateDevicesFailure(err error, status int) {
	log.Printf("create devices: rejected with %d: %v", status, err)
}

// createConflictRetryAfterSeconds is the Retry-After value on the 409 a
// concurrent creation batch gets. Seconds, per RFC 9110 §10.2.3.
const createConflictRetryAfterSeconds = "5"

func createDevicesErrorResponse(err error) (string, int) {
	// The concurrency refusal comes first, and it is neither of the other two
	// answers (nl6#565): a second concurrent batch is not caller data that is
	// wrong (400) and not a server fault (500) — it is a transient conflict the
	// caller fixes by retrying, so 409. errors.Is and not errors.As, because the
	// sentinel is wrapped with %w to carry the in-progress batch's numbers.
	//
	// The message is returned verbatim: it is composed from a constant and two
	// integers, so it embeds no path and the nl6#538 non-disclosure limit does
	// not apply to it.
	if errors.Is(err, errCreateBatchInProgress) {
		return err.Error(), http.StatusConflict
	}
	// A frozen fleet is a state conflict too, the same 409 the single and the
	// bulk delete answer (nl6#1104, nl6#1115). Unlike the batch it has no known
	// end, so the handler sends no Retry-After for it: a client tells the two
	// 409s apart by that header. The gate is judged before the freeze, so a
	// batch in flight always wins and the caller gets the retryable answer.
	if errors.Is(err, errFleetFrozen) {
		return err.Error(), http.StatusConflict
	}
	// A caller-given sys_name a live device holds, or a device already
	// running at the address under another name: a conflict with server
	// state, without Retry-After because waiting does not end it. The message
	// names the held sys_name, which is how a client tells this 409 from the
	// frozen fleet's.
	var nameConflict *sysNameConflictError
	if errors.As(err, &nameConflict) {
		return err.Error(), http.StatusConflict
	}
	// Every caller-data refusal the batch produces (resourceFileError,
	// startIPError) carries a PublicMessage rendering that is safe for an HTTP
	// body, so ONE interface arm maps them all to 400: a new caller-data error
	// type gets its 400 by implementing PublicMessage, with no arm to forget
	// (the nl6#940 failure mode, where a plain error here read as a 500). After
	// the 409 arm because the gate is judged before any caller-data check, so a
	// 409 never carries one of these.
	var perr interface {
		error
		PublicMessage() string
	}
	if errors.As(err, &perr) {
		return perr.PublicMessage(), http.StatusBadRequest
	}
	return err.Error(), http.StatusInternalServerError
}

// deleteDeviceErrorResponse maps a DeleteDevice or DeleteAllDevices error to
// the message and the status the single and the bulk delete answer with.
// DeleteAllDevices never returns errDeviceNotFound, so delete-all answers 409
// for a frozen fleet or a held device-creation gate and 500 for anything else.
// Only DeleteAllDevices takes the gate, so only delete-all can see
// errCreateBatchInProgress.
//
// The default is 500, not 404: an error nobody classified is a server fault.
// The handler used to answer 404 for every error, which told a client that an
// existing device was missing when the fleet was frozen or the TUN teardown
// failed. With 500 as the default, a new DeleteDevice error cannot repeat that.
//
// A frozen fleet is a state conflict the caller resolves by waiting for the
// scenario or stopping it, so 409. It carries no Retry-After, because the
// freeze has no known end. A held gate is transient, so the delete-all handler
// adds Retry-After for that 409 alone.
//
// The message is returned verbatim, as the handler always did, so no response
// body changed with the status.
func deleteDeviceErrorResponse(err error) (string, int) {
	switch {
	case errors.Is(err, errCreateBatchInProgress):
		return err.Error(), http.StatusConflict
	case errors.Is(err, errFleetFrozen):
		return err.Error(), http.StatusConflict
	case errors.Is(err, errDeviceNotFound):
		return err.Error(), http.StatusNotFound
	default:
		return err.Error(), http.StatusInternalServerError
	}
}
