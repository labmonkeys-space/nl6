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
	"context"
	"crypto/tls"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/time/rate"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// TUN interface management structures
type TunInterface struct {
	Name         string
	IP           net.IP
	fd           int
	PreAllocated bool // Track if this interface was pre-allocated
	InNamespace  bool // Track if this interface is in a network namespace
}

type SNMPResource struct {
	OID      string `json:"oid"`
	Response string `json:"response"`
}

type SSHResource struct {
	Command  string `json:"command"`
	Response string `json:"response"`
}

type APIResource struct {
	Method   string      `json:"method"`            // HTTP method: GET, POST, PUT, DELETE, PATCH
	Path     string      `json:"path"`              // API endpoint path
	Request  interface{} `json:"request,omitempty"` // Optional request body for POST/PUT
	Response interface{} `json:"response"`          // Response body
}

// OpticalChannel describes one coherent optical channel (OCH) from a
// device's optical inventory, loaded from the `optical` part of an
// optical device type's resource directory.
//
// The channel is keyed by Name — its OpenConfig component name, e.g.
// "OCH-1-1" — and deliberately NOT by ifIndex. An optical channel is not
// an interface: overloading ifIndex would collide with IF-MIB, trip the
// if_counters.go maxResourceIfIndex guards, and misrepresent the model,
// where optical-channel hangs off /components/component rather than
// /interfaces/interface.
type OpticalChannel struct {
	// Name is the OpenConfig component name and the discovery key.
	Name string `json:"name"`
	// LinePort is the chassis line port the channel terminates on,
	// in Ciena's <slot>-<port> form.
	LinePort string `json:"line_port"`
	// FrequencyMHz is the carrier frequency (openconfig frequency is
	// uint64 MHz).
	FrequencyMHz uint64 `json:"frequency_mhz"`
	// OperationalMode is the vendor-defined mode index selecting
	// modulation, baud rate and FEC.
	OperationalMode uint16 `json:"operational_mode"`
	// TargetOutputPowerDBm is the configured launch power.
	TargetOutputPowerDBm float64 `json:"target_output_power_dbm"`
}

type DeviceResources struct {
	SNMP []SNMPResource `json:"snmp"`
	SSH  []SSHResource  `json:"ssh"`
	API  []APIResource  `json:"api,omitempty"` // Optional API endpoints for storage devices
	// Optical is the OCH inventory for optical transport device types.
	// Empty for every packet device type.
	Optical []OpticalChannel `json:"optical,omitempty"`
	// Hardware is the ietf-hardware component inventory, optional per device
	// type (see hardware.go).
	Hardware []HardwareComponent `json:"hardware,omitempty"`

	// Performance optimization indexes (not serialized)
	oidIndex   *sync.Map `json:"-"` // Lock-free OID -> Response mapping for O(1) lookups
	sortedOIDs []string  `json:"-"` // Pre-sorted OID list for GetNext operations
	oidNextMap *sync.Map `json:"-"` // Pre-computed next OID mapping for walks
	// systemGapPreds are the static OIDs whose precomputed successor steps
	// over a live system object (sysUpTime.0, sysName.0, sysLocation.0),
	// none of which is in sortedOIDs. The GETNEXT fast path must not take
	// the precomputed successor of these. At most three entries.
	systemGapPreds []string `json:"-"`
	// stackLayers is the profile's active ifStackTable, read once at load:
	// which interface is stacked on one lower layer and which aggregates
	// several. Immutable after buildResourceIndexes. Zero value: no stacking.
	stackLayers stackLayers `json:"-"`
}

// Device simulator represents a single simulated device
type DeviceSimulator struct {
	ID           string
	IP           net.IP
	SNMPPort     int
	SSHPort      int
	APIPort      int // HTTP API port for storage devices
	tunIface     *TunInterface
	snmpServer   *SNMPServer
	sshServer    *SSHServer
	apiServer    *APIServer // HTTP API server for storage devices
	resources    *DeviceResources
	resourceFile string // Track which resource file was used
	sysLocation  string // Dynamic sysLocation for this device
	sysName      string // Dynamic sysName for this device
	// boot is the device's boot clock, created once by initDeviceCyclers (the
	// helper both creation paths call); the pointer is immutable after
	// publication. sysUpTime.0, the metric, counter, state and optical engines,
	// the trap, syslog and flow exporters, the gNMI catalogue resolver and the
	// USM engines of polls and of traps all hold this one clock.
	// Nil on hand-built test fixtures, which then answer sysUpTime.0 from
	// their resources.
	boot *bootClock
	// hrStorageUnits is hrStorageAllocationUnits.1 as the device's own profile
	// ships it, resolved once by initDeviceCyclers (nl6#1056). The metric
	// engine serves hrStorageSize.1 and hrStorageUsed.1 in these units, so the
	// values agree with the row a collector reads and stay within Integer32.
	// Zero (a hand-built fixture) means 1024, the HOST-RESOURCES KBytes unit.
	hrStorageUnits int64
	// hrVirtualMemoryUnits is hrStorageAllocationUnits.3, the virtual memory
	// row's own units, resolved the same way. The engine serves
	// hrStorageSize.3 and hrStorageUsed.3 in them on a profile with swap.
	hrVirtualMemoryUnits int64
	// now is the request clock: an SNMP request reads it once, for its metric
	// point and for sysUpTime.0 and hrSystemUptime.0; nil means time.Now. A
	// test seam, unsynchronised, so set it before the device is shared. The
	// interface state keeps its own seam (InterfaceState.now).
	now func() time.Time
	// Cached frequently accessed values (lock-free)
	cachedSysName     atomic.Value    // Stores string
	cachedSysLocation atomic.Value    // Stores string
	cachedLocation    atomic.Value    // Stores WorldCity (name + coordinates)
	metricsCycler     *MetricsCycler  // Per-device cycling CPU/memory metrics
	flowExporter      *FlowExporter   // NetFlow/IPFIX exporter (nil if flow export disabled)
	trapExporter      *TrapExporter   // SNMP trap/inform exporter (nil if trap export disabled)
	syslogExporter    *SyslogExporter // UDP syslog exporter (nil if syslog export disabled)
	// ifRevertMu serialises the REST interface mutations that carry or
	// execute an auto-revert: a duration POST from its reservation to
	// arming its timer, and a fired revert around its done CAS and its
	// mutation. Among timed POSTs, the last registrant of a chain therefore
	// also owns the visible state. A plain POST, an SNMP SET or a flap takes
	// no lock and is not serialised with a fired revert. Lock order:
	// ifRevertMu, then sm.mu, then revertMu.
	ifRevertMu sync.Mutex
	// Per-device export configuration (nil = disabled for this device).
	// Set at device creation from either the CLI seed (auto-start path) or
	// the `flow`/`traps`/`syslog` blocks in POST /api/v1/devices. Wiring
	// lands in phases 3–5 of `per-device-export-config`.
	flowConfig   *DeviceFlowConfig
	trapConfig   *DeviceTrapConfig
	syslogConfig *DeviceSyslogConfig
	// gnmiDialoutConfig is the per-device gNMI dial-out (telemetry push)
	// configuration (nil = dial-out disabled; the device serves dial-in
	// only). Set at device creation from the CLI seed (auto-start batch)
	// or the `gnmi_dialout` block in POST /api/v1/devices. Independent of
	// the dial-in gNMI listener, so the fleet can run mixed.
	gnmiDialoutConfig   *DeviceGnmiDialoutConfig
	gnmiDialoutExporter *GnmiDialoutExporter // nil if dial-out disabled
	// yangPushConfig is the per-device YANG-Push over UDP-notif opt-in (nil =
	// no streaming). Only huawei_ne8000 ever holds one.
	yangPushConfig   *DeviceYangPushConfig
	yangPushExporter *YangPushExporter // nil unless streaming; guarded by mu
	// yangPushExporterPtr mirrors yangPushExporter for readers that must not
	// take mu: a NETCONF session, because stopNetconfServer holds mu while it
	// waits for the sessions. Stored wherever yangPushExporter is assigned.
	yangPushExporterPtr atomic.Pointer[YangPushExporter]
	// netconfCallHomeConfig is the per-device NETCONF call-home
	// configuration (nil = no call home), set at creation from the CLI seed
	// or the `netconf_callhome` block in POST /api/v1/devices.
	// netconfCallHome is its running exporter, stopped by stopNetconfServer.
	netconfCallHomeConfig *DeviceNetconfCallHomeConfig
	netconfCallHome       *netconfCallHomeExporter
	// IfErrorScenario controls the ppm bands the per-device counter
	// cycler draws errors and discards from. One of "clean" | "typical"
	// | "degraded" | "failing"; empty defaults to "clean". Set at device
	// creation from either the auto-start ExportSeed or the
	// `if_error_scenario` field in POST /api/v1/devices, and frozen for
	// the lifetime of the device (matches the immutability of other
	// per-device cycler state).
	IfErrorScenario string
	// IfFlapScenario is the per-device link-flap scenario: "clean"
	// (default; no flaps) | "rare" | "typical" | "aggressive". Set at
	// device creation from either the auto-start ExportSeed or the
	// `if_flap_scenario` field in POST /api/v1/devices, and frozen for
	// the lifetime of the device. When non-clean the flap scheduler
	// registers the device's ifIndexes at the end of CreateDevicesWithOptions.
	IfFlapScenario string
	// IfLoadScenario is the per-device interface load band: "idle" |
	// "typical" | "busy" | "saturated" (default). Set at device creation from
	// the auto-start ExportSeed or the `if_load_scenario` field in
	// POST /api/v1/devices, and frozen for the lifetime of the device.
	IfLoadScenario string
	// OpticalScenario controls the steady-state optical health band the
	// per-device optical value engine draws its dial means from:
	// "clean" | "typical" | "degraded" | "failing". Empty is treated as
	// clean. Only meaningful for optical transport device types.
	OpticalScenario string
	netNamespace    *NetNamespace // Network namespace (nil if using root namespace)
	// gNMI per-device gRPC server. Created in startGnmiServer when the
	// gNMI subsystem is enabled (the default). nil means "no listener
	// for this device" — either because the subsystem was disabled at
	// startup or because the device hasn't completed startGnmiServer.
	gnmiServer   *grpc.Server
	gnmiListener net.Listener
	// NETCONF listeners and their sessions. netconfListener is set by
	// startNetconfServer and netconfTLSListener by startNetconfTLSServer,
	// each only when the NETCONF subsystem is enabled and the profile's
	// dialect serves that transport, else nil. Both share netconfSessions.
	netconfListener    net.Listener
	netconfTLSListener net.Listener
	netconfSessions    *netconfSessionRegistry
	running            bool
	mu                 sync.RWMutex
}

// SNMPv3 USM (User-based Security Model) configuration
type SNMPv3Config struct {
	Enabled      bool   `json:"enabled"`
	EngineID     string `json:"engine_id"`
	Username     string `json:"username"`
	Password     string `json:"password"`
	AuthProtocol int    `json:"auth_protocol"` // 0=none, 1=MD5, 2=SHA1
	PrivProtocol int    `json:"priv_protocol"` // 0=none, 1=DES, 2=AES128
	PrivPassword string `json:"priv_password"` // Can be same as auth password

	// SetMinSecurityLevel is the lowest security level a v3 SetRequest may
	// carry: "none" (noAuthNoPriv), "auth" (authNoPriv) or "priv" (authPriv).
	// Empty means authNoPriv (nl6#690). It sits on the v3 block because it is
	// a v3 concept; the v1/v2c half of write admission is the write community,
	// which is not. Validated at the boundary — fatal at startup, 400 at the
	// REST handler — never silently defaulted, because an accepted-and-ignored
	// security knob is the nl6#445 family with a worse consequence.
	SetMinSecurityLevel string `json:"set_min_security_level,omitempty"`
}

// SNMPv3 message structures
type SNMPv3Message struct {
	Version        int
	GlobalData     SNMPv3GlobalData
	SecurityParams SNMPv3SecurityParams
	ScopedPDU      []byte // Can be encrypted
}

type SNMPv3GlobalData struct {
	MsgID            int
	MsgMaxSize       int
	MsgFlags         byte
	MsgSecurityModel int
}

type SNMPv3SecurityParams struct {
	AuthoritativeEngineID    string
	AuthoritativeEngineBoots int
	AuthoritativeEngineTime  int
	UserName                 string
	AuthParams               []byte
	PrivParams               []byte
}

type SNMPServer struct {
	device   *DeviceSimulator
	listener *net.UDPConn
	// running is written by Stop and read by the read loop on its own
	// goroutine, so it is atomic (a plain bool here was a data race the race
	// detector reported the first time a test drove Start and Stop).
	running  atomic.Bool
	v3Config *SNMPv3Config

	// usm holds the RFC 3414 material derived once per server (nl6#624): the
	// engine ID octets that go on the wire and into localization, the localized
	// auth and privacy keys, and the instant engine time counts from.
	usm usmServerState

	// lldpServedCache memoises this device's sorted LLDP served-OID set
	// (see lldpServedOIDs). The set is rebuilt only when the topology
	// generation changes — i.e. on a topology mutation, an oper-status
	// transition, or device creation — so the steady-state GETBULK walk hot
	// path skips the per-request build + sort entirely.
	lldpServedCache atomic.Pointer[lldpServedSnapshot]

	// firstSkipAbort gates the log line for a v1 Counter64 skip loop that
	// ended on a safety bound (see logFirstSkipAbort).
	firstSkipAbort sync.Once

	// firstMalformedList gates the log line for a discarded datagram whose
	// varbind list is not a valid ASN.1 encoding (see logFirstMalformedList).
	firstMalformedList sync.Once

	// firstRulesBug gates the log line for a varbindResponseRules value that
	// cannot have come from one of its three constructors (see
	// logFirstRulesBug). Its own gate: it reports a call-site defect, not
	// anything about the datagram, so sharing a gate with a manager-provoked
	// fault would let whichever arrived first hide the other for the device's
	// lifetime.
	firstRulesBug sync.Once

	// firstMalformedV3 gates the log line for a discarded SNMPv3 request whose
	// scoped PDU does not parse (see logFirstMalformedV3).
	firstMalformedV3 sync.Once

	// firstNonAdvance gates the log line for a walk successor, on a GETNEXT
	// or a GETBULK, that does not advance past the OID it was asked about
	// (see logFirstNonAdvance).
	firstNonAdvance sync.Once

	// firstMalformedV3List gates the log line for a discarded SNMPv3 GET,
	// GETNEXT or GETBULK whose variable-bindings list is not a valid ASN.1
	// encoding (see logFirstMalformedV3List).
	//
	// Its OWN gate, not firstMalformedV3's. That one covers a scoped PDU whose
	// first binding or PDU type is bad; this one covers a LATER binding in a
	// well-formed-looking list. Sharing a sync.Once means whichever fault a
	// device saw first silences the other for the life of the process, and the
	// two have different causes and different fixes. The v1/v2c side already
	// keeps them apart (logFirstMalformedList).
	firstMalformedV3List sync.Once

	// firstMalformedSet gates the log line for a discarded SetRequest whose
	// variable-bindings list is not a valid ASN.1 encoding, at any version
	// (see logFirstMalformedSet). Its own gate for the reason stated above:
	// a SET's list is the first one whose VALUES are decoded, so it has faults
	// the GET-family gates never see.
	firstMalformedSet sync.Once

	// firstRefusedSet gates the log line for a v1/v2c SetRequest discarded
	// because its community did not match the device's write community (see
	// logFirstRefusedSet). Its own gate, like every sibling above: the
	// condition is attacker-controlled and an ungated line is a log-flood
	// primitive at 30k devices, and sharing a gate with the malformed-SET
	// line would let whichever arrived first hide the other for the life of
	// the device — a refused write and an unparseable one have different
	// causes and different fixes.
	firstRefusedSet sync.Once

	// setAdmission decides whether a SetRequest is admitted at all: the
	// v1/v2c write community and the minimum v3 security level (nl6#690).
	// Both refuse by default, so a device constructed without one — every
	// test that builds an SNMPServer literal — admits no SET. That is the
	// intended default and not an oversight: writes are opt-in.
	setAdmission setAdmissionConfig
}

// setAdmissionConfig is the per-device write-admission policy (nl6#690).
//
// Read-only after the device is constructed and shared across the SNMP
// goroutines without a lock, exactly as v3Config is.
type setAdmissionConfig struct {
	// WriteCommunity admits a v1/v2c SetRequest whose community equals it.
	// Empty means NO v1/v2c SET is ever admitted, which is the default and
	// needs no separate disable flag: the empty string is not a community a
	// manager can send in a way that matches (see admitSetV2c).
	WriteCommunity string

	// MinSecurityLevel is the lowest v3 security level a SetRequest may carry.
	// The zero value is securityLevelUnset, which effectiveMinSecurityLevel
	// reads as authNoPriv — so a device built without an explicit policy
	// refuses a noAuthNoPriv write rather than admitting one. The permissive
	// level has to be asked for by name.
	MinSecurityLevel snmpSecurityLevel
}

// lldpServedSnapshot is an immutable (gen, served) pair stored under
// SNMPServer.lldpServedCache. served is sorted ascending by compareOIDs and
// must never be mutated after store — it is shared across SNMP goroutines.
type lldpServedSnapshot struct {
	gen    uint64
	served []kvOID
}

type SSHServer struct {
	device   *DeviceSimulator
	listener net.Listener
	config   *ssh.ServerConfig
	// running is written by Start and Stop and read by the accept loop on
	// its own goroutine, so it is atomic, the same shape as SNMPServer.running.
	running atomic.Bool
	signer  ssh.Signer // SSH host key signer
}

type APIServer struct {
	device        *DeviceSimulator
	listener      net.Listener
	server        apiHTTPServer
	running       bool
	sharedTLSCert *tls.Certificate // Shared TLS cert from SimulatorManager
}

// Manager for all simulated devices
type SimulatorManager struct {
	devices map[string]*DeviceSimulator
	// deviceIPs tracks IPs currently bound to a device so that duplicate
	// detection stays robust against changes to the device-ID format. Without
	// it, two concurrent calls that target the same IP with different
	// resource files would both pass the `sm.devices[deviceID]` lookup (the
	// IDs differ by slug) and race to bind the same TUN and SNMP/SSH ports.
	deviceIPs map[string]struct{}
	// deviceTypesByIP maps device IP → type slug. Populated in AddDevice /
	// per-device construction paths so the trap and syslog `CatalogFor(ip)`
	// hot paths can resolve device type in O(1). Kept in sync with `devices`
	// and `deviceIPs`; entries are removed on device deletion.
	deviceTypesByIP map[string]string
	// devicesByIP maps device IP → *DeviceSimulator so FindDeviceByIP is an
	// O(1) map read instead of an O(N) linear scan over `devices`. The LLDP
	// walk hot path resolves a peer device per link per walk step, so the
	// linear scan turned a single GETBULK walk into O(steps × N) work. Kept
	// in sync with `devices` / `deviceIPs` / `deviceTypesByIP`: written when a
	// device is added to `devices`, removed on deletion. Guarded by sm.mu.
	devicesByIP map[string]*DeviceSimulator
	// sysNamesInUse holds every sysName reserved by a live device, so no two
	// live devices serve the same name (nl6#743: a random draw collided 68
	// times in 2,000 devices). Guarded by sm.mu; see reserveSysName. A name
	// is reserved BEFORE the device reaches `devices`, so an in-flight
	// parallel worker holds its name here and nowhere else. That is why
	// DeleteAllDevices releases per deleted device and never resets the map:
	// Shutdown runs the same teardown ungated, beside a batch that may still
	// be running, and a reset would free names the batch has reserved but not
	// yet published. Lazily created, so a
	// directly constructed manager needs no initialisation.
	sysNamesInUse map[string]struct{}
	// topology is the simulator-wide inter-device link graph (LLDP
	// topology). Owns its own mutex; safe to call under or outside sm.mu.
	// Populated from -topology-config at startup and the
	// POST/DELETE /api/v1/topology endpoints at runtime; pruned on
	// DeleteDevice. nil only in tests that construct the manager directly.
	topology *Topology
	// linkPropagation is -topology-link-propagation (nl6#1023): the far end of
	// a topology link loses link while the near end does not transmit. Set
	// once at startup. See link_propagation.go.
	linkPropagation atomic.Bool
	// linkPropMu serialises every peerDown resync: the topology lookup, the
	// near end's read and the far end's write happen under it, so the last
	// resync to run sees the newest state and a link removal's release cannot
	// be overtaken by a resync that read the link before it went. Lock order:
	// linkPropMu, then the topology's mutex and a device's familyMu. sm.mu is
	// never taken under it (the ends are resolved before), so a DeleteDevice
	// holding sm.mu across a teardown delays the resyncs that resolve an end
	// meanwhile, never one already holding linkPropMu and everyone queued on
	// it. It is never held across Broadcast either.
	linkPropMu sync.Mutex
	// subifEndWarned holds every linkEndpoint that resolved to a subinterface
	// and has been warned about once (nl6#1028). Zero value ready.
	subifEndWarned sync.Map
	// currentIP and nextTunIndex are the two allocation counters of the
	// device-creation path and are BOTH guarded by sm.mu (nl6#556).
	//
	// They advance together and must be observed together: nextTunIndex names
	// TUN interfaces, currentIP addresses them, so a reader that sees one
	// advanced against a stale other is reading a half-updated pair.
	// PreAllocateTunInterfaces therefore commits its whole slice of both in a
	// single critical section (reservePreAllocBatch) BEFORE its workers start,
	// and passes the reserved index base into the workers rather than letting
	// them read the field. What excludes two concurrent batches from each other
	// is createBatchGate below — NOT isCreatingDevices, which is a status flag
	// and not a mutex.
	//
	// Only nextTunIndex is genuinely RESERVED by a batch. currentIP remains a
	// SHARED CURSOR: CreateDevicesWithOptions rewinds it to the batch start
	// after pre-allocation (the devices must land on the addresses the pool was
	// created with), so two OVERLAPPING batches would still hand out overlapping
	// device IPs. nl6#565 closes that by refusing the overlap instead of making
	// the cursor a reservation: createBatchGate admits one batch at a time, held
	// across the reservation AND the IP walk, and a second concurrent
	// POST /api/v1/devices is answered 409 Conflict.
	currentIP    net.IP
	nextTunIndex int
	// deviceResources is the set loaded at startup by loadDefaultResources. It
	// is NOT compiled-in: it is resources/asr9k/ read from disk (nl6#519
	// corrected the docs that said otherwise). Since nl6#519 a create with no
	// resource_file resolves THROUGH resourcesCache under defaultResourceKey,
	// so a reload covers the default profile; this field is read by
	// resolveCreateResources only when defaultResourceKey is empty, which is
	// the createDefaultResources fallback (compiled-in constants written when
	// no asr9k directory or file exists) — the one default that stays out of
	// the cache.
	deviceResources    *DeviceResources
	defaultResourceKey string
	// resourcesCache is read and written by LoadSpecificResources, which runs
	// on the net/http handler goroutine via resolveCreateResources — two
	// concurrent POST /api/v1/devices naming different device types are a
	// concurrent map write, and the runtime answers that with throw(), which
	// recover() cannot catch: it kills the process, not the request (nl6#555).
	//
	// CANONICAL LOCKING RULE for this field. resourcesCacheMu is held around
	// the map operations ONLY, in cachedResources, publishResources and
	// evictResources (the third sibling, nl6#519), all of which defer the
	// unlock. It is never held across os.Stat, os.ReadDir, os.Open,
	// json.Decode, checkSingleDocument, validateSNMPResourceValues,
	// validateOpticalInventory or buildResourceIndexes. ReloadResources reads
	// the key set under it and evicts under it, and does its own os.Stat and
	// its device walk OUTSIDE it.
	//
	// Not for throughput: a round-robin batch already loads its types in a
	// sequential loop in resolveCreateResources, and each type loads once per
	// process lifetime, so there is no parallel batch to preserve. The reason
	// is the principle — a cold-path lock has no business covering filesystem
	// work, and holding one across an operation that can block on I/O (a slow
	// or hung mount) would stall every other device creation behind it.
	//
	// The consequence is that two goroutines can both miss and both load the
	// same type: harmless, at the cost of one redundant load. publishResources
	// re-checks under the write lock so only one built set is retained.
	//
	// An RWMutex beside the field (the house pattern) rather than a sync.Map
	// because this is a cold path — once per device type, then a hit — where
	// sync.Map's advantages do not apply, and because the cache size is
	// asserted with len(), which sync.Map cannot answer without a Range. Not
	// sm.mu, the fleet lock: this keeps filesystem-adjacent work off the lock
	// that device creation, listing and status all contend. LoadSpecificResources
	// takes no other lock, so there is no lock ordering to violate — a future
	// caller that holds sm.mu across it would create one.
	resourcesCacheMu sync.RWMutex
	resourcesCache   map[string]*DeviceResources // Cache for loaded resource files
	sharedSSHSigner  ssh.Signer                  // Shared SSH host key for all devices
	sharedTLSCert    *tls.Certificate            // Shared TLS certificate for all API servers
	sharedTLSCAPEM   []byte                      // PEM of the CA that signed sharedTLSCert (public)

	// Network namespace for device isolation (prevents systemd-networkd overhead)
	netNamespace *NetNamespace // Network namespace for all simulated devices
	useNamespace bool          // Whether to use network namespace isolation

	// TUN interface pre-allocation settings.
	//
	// tunPoolSize and maxWorkers are guarded by sm.mu, like the two allocation
	// counters above — and are last-writer-wins across concurrent batches:
	// locking makes them race-free, not correct. tunInterfacePool is guarded by
	// tunPoolMutex — its ENTRIES and the map value itself, since a mutex that
	// guards a map's contents does not guard replacing the map. Lock order
	// where both are needed is sm.mu → tunPoolMutex (shutdownFast establishes
	// it), so the pool lock is never held while taking sm.mu.
	tunPoolSize      int                      // Size of the pre-allocated pool (0 = no pre-allocation)
	maxWorkers       int                      // Maximum parallel workers for interface creation
	tunInterfacePool map[string]*TunInterface // Pool of pre-allocated interfaces indexed by IP
	tunPoolMutex     sync.RWMutex             // Mutex for interface pool access

	// Status tracking for pre-allocation and device creation
	isPreAllocating atomic.Value // bool - true when pre-allocation is in progress
	// preAllocProgress is an Add-ONLY atomic counter (not atomic.Value): the
	// pre-allocation workers increment it concurrently, and a load-then-store
	// on an atomic.Value loses updates. preAllocProgressBase is the baseline a
	// batch publishes at its start, so status can report batch-relative
	// progress without any batch storing a zero over a concurrent batch's live
	// count. See beginPreAllocProgress / bumpPreAllocProgress.
	//
	// atomic.Int64 also removes the .Load().(int) type assertion GetStatus used
	// to do, which panicked on a directly-constructed manager that never stored
	// the field — several test files construct one that way.
	preAllocProgress     atomic.Int64
	preAllocProgressBase atomic.Int64
	// createBatchGate is THE MUTEX of the device-creation path; isCreatingDevices
	// right below is THE STATUS FLAG. The two have been confused once already
	// (nl6#556 reported it, nl6#565 fixes it), so which is which is stated here
	// and at both fields.
	//
	// createBatch is the running batch's identity, published by
	// tryEnterCreateBatch BEFORE the holder proceeds and cleared by its release
	// func BEFORE the unlock. It is what a refusal reports, and what
	// GET /api/v1/status reports as create_batch_in_progress. It exists because
	// deviceCreateTotal / deviceCreateProgress are stored INSIDE the batch and
	// never reset, so a refusal that read them could state the PREVIOUS batch's
	// numbers — or zero, on the first batch — as fact, in a message whose whole
	// justification is being actionable (nl6#565 review R7).
	//
	// Exactly one device-creation batch runs at a time: CreateDevicesWithOptions
	// TryLocks this at entry and refuses with errCreateBatchInProgress — 409
	// Conflict at the REST boundary — rather than queueing behind it. It is held
	// for the WHOLE batch, the pre-allocation reservation AND the IP walk that
	// consumes currentIP, because currentIP is a shared cursor the batch rewinds
	// (see the currentIP comment above); gating only the reservation leaves the
	// walk unprotected, which is the nl6#565 defect itself.
	//
	// Never check-then-set isCreatingDevices in its place: it is published AFTER
	// entry, so two batches can both observe false. The gate sits ABOVE the
	// freeze check and does not reorder the FR35/FR38 interlock.
	// SCOPE, stated because the docs claimed more than this once: the gate
	// excludes one BATCH from another batch, from a profile RELOAD, which
	// borrows it for its evict and publishes resourceReload below,
	// and from a DELETE-ALL, which holds it for its teardown and publishes
	// deleteAll below. It does NOT exclude a batch from the paths that mutate
	// the same state outside it — a previous batch's DETACHED pre-allocation
	// stragglers (prealloc.go's 5-minute timeout returns while its workers keep
	// writing tunInterfacePool), and Shutdown / CleanupPreAllocatedInterfaces,
	// which run the delete-all teardown ungated. See the CLAUDE.md paragraph.
	createBatchGate sync.Mutex
	createBatchSeq  atomic.Int64
	createBatch     atomic.Pointer[createBatchInfo]
	// resourceReload is the SECOND kind of holder of createBatchGate (nl6#519):
	// a profile reload borrows the gate for its evict and is not a batch, so
	// it publishes here rather than in createBatch — a create refused during a
	// reload must be told a reload holds the gate, not that a "0-device batch"
	// is running, and GET /api/v1/status reports it as
	// resource_reload_in_progress. Same discipline as createBatch: stored
	// after the TryLock, cleared before the Unlock.
	resourceReload atomic.Pointer[resourceReloadInfo]
	// deleteAll is the THIRD holder of createBatchGate: DeleteAllDevices holds
	// the gate for its whole teardown, because device.Stop removes per-device
	// state by IP and would reach a device created at a freed IP meanwhile.
	// GET /api/v1/status reports it as delete_all_in_progress. Same discipline
	// as createBatch: stored after the TryLock, cleared before the Unlock.
	deleteAll            atomic.Pointer[deleteAllInfo]
	isCreatingDevices    atomic.Value // bool - STATUS FLAG (UI + freeze interlock), never an exclusion primitive; see createBatchGate
	deviceCreateProgress atomic.Value // int - number of devices created so far
	deviceCreateTotal    atomic.Value // int - total number of devices to create

	// Flow export state. Per the per-device-export-config refactor, each
	// device owns its collector/protocol/timeouts on its `flowConfig`
	// field. The manager retains:
	//   - a pool of shared UDP sockets keyed by (collector, protocol) for
	//     the fallback path when `flowSourcePerDevice=false`;
	//   - simulator-wide concerns: buf pool, ticker goroutine, global tick
	//     interval, global template interval (design §D5), and stat
	//     counters aggregated across all devices.
	flowConns sync.Map // key: flowConnKey, value: *net.UDPConn (shared-socket fallback pool)
	// flowAggregates holds monotonic per-(collector,protocol) counters
	// that survive device deletion (review decision D1.b). Per-exporter
	// counters are added here on device Stop; GetFlowStatus merges these
	// with live-exporter counters to emit cumulative totals.
	flowAggregates   sync.Map // key: flowConnKey, value: *flowCollectorAggregate
	flowBufPool      sync.Pool
	flowTickInterval time.Duration
	// flowTickerPeriod is the cadence the running ticker actually LATCHED,
	// which is not always flowTickInterval. startFlowTicker runs from the
	// constructor, so the latched value is what runs; reporting the
	// flag-parsing path and only mutates the field — the ticker is never
	// restarted. Reporting flowTickInterval as "effective" would therefore
	// state a cadence nothing runs at. Written once, before the ticker
	// goroutine starts; read concurrently by the device read-back.
	flowTickerPeriod atomic.Int64
	// flowTickSync forces the ticker to sweep every device on one firing
	// (the fleet-wide burst); construction-time only, like flowTickInterval.
	// flowTickerSlots is the slot count the running ticker LATCHED, reported
	// by status the same way flowTickerPeriod is. See flow_tick_phase.go.
	flowTickSync         bool
	flowTickerSlots      atomic.Int64
	flowTemplateInterval time.Duration
	flowSourcePerDevice  bool // bind per-device UDP socket in nl6sim ns so src IP = device IP

	// fleetFrozenBy is the SET of load-test scenarios currently freezing fleet
	// membership (empty = not frozen). While non-empty, device create/delete is
	// rejected so a scenario's T0→T1 counter deltas can never be corrupted by
	// mid-window membership changes (FR35/FR38).
	//
	// A set, not one ID: several scenarios can run at once, and with a single
	// slot the first to finish would unfreeze the fleet for all of them,
	// silently re-opening the very TOCTOU the freeze closes.
	// The freeze lifts when the LAST holder releases.
	//
	// Guarded by sm.mu; mutated only via freezeFleet/unfreezeFleet. freezeFleet
	// refuses while isCreatingDevices is set, and creation batches publish
	// isCreatingDevices BEFORE their freeze check, so a batch and a freeze can
	// never both proceed.
	fleetFrozenBy map[string]struct{}

	// scenarios registers every load-test scenario by ID, keyed s-%06d.
	// Guarded by scenarioMu; scenarioSeq is the monotonic source of that ID
	// (D2/D5).
	//
	// The registry holds many, and the ADMISSION POLICY decides how many may
	// be live: submitScenario's only admission limit is scenarioMaxConcurrent
	// non-terminal scenarios. Which scenario may use a device is decided at
	// arm, one claim per exporter of the device. Neither rule lives in this
	// structure, so either can change without touching it.
	scenarioMu  sync.Mutex
	scenarios   map[string]*ScenarioController
	scenarioSeq uint64
	// scenarioSnap mirrors the registry for LOCK-FREE iteration, republished
	// under scenarioMu whenever the registry changes. It exists so a running
	// scenario can look up its concurrent peers while holding its own c.mu:
	// taking scenarioMu there would invert the scenarioMu → c.mu order that
	// submitScenario and deleteScenario establish.
	scenarioSnap atomic.Pointer[[]*ScenarioController]
	// scenarioPEN is the IANA Private Enterprise Number used to form
	// PEN-dependent run tags (syslog SD-PARAM `nl6@<PEN>`, SNMP enterprise
	// varbind). 0 = unset → those levers degrade to window + source-IP
	// isolation (FR37). Set once at startup via -scenario-pen; read-only after.
	scenarioPEN uint32

	flowStopCh         chan struct{}  // closed by Shutdown to stop the ticker goroutine
	flowStopOnce       sync.Once      // ensures flowStopCh is closed exactly once
	flowWg             sync.WaitGroup // tracks the ticker goroutine; Wait before tearing down pool
	flowFirstAttachLog sync.Once      // emits a single "flow export active" line on first per-device attach (review fix P4)

	// Simulator-wide "last template send" stamp — aggregated from
	// per-exporter ticks and surfaced via GetFlowStatus.
	// Per-exporter packet/byte/record counters live on the FlowExporter
	// itself and are aggregated at GetFlowStatus read time.
	flowStatLastTmpl atomic.Int64 // unix milliseconds of the most recent template transmission

	// SNMP trap export state. Per the per-device-export-config refactor,
	// each device owns its own collector/mode/community/interval/inform-*
	// settings on `trapConfig`. The manager retains the subsystem-level
	// concerns: catalog, scheduler, shared limiter, and shared-socket
	// pool for the per-device-binding fallback path.
	//
	// trapCatalogsByType is the per-device-type overlay map populated at
	// startup. Key `_universal` holds the universal catalog; other keys
	// are device-type slugs (e.g., "cisco_ios"). `trapCatalog` remains
	// as a legacy alias for the fallback.
	trapCatalog        *Catalog
	trapCatalogsByType map[string]*Catalog
	// gnmiCatalogsByType maps a device-type slug to its gNMI catalogue
	// (embedded, overridden by resources/<slug>/gnmi.json, or replaced
	// for every type by -gnmi-catalog). One object per type; devices
	// hold a pointer. nil map = no device serves catalogue paths.
	gnmiCatalogsByType map[string]*gnmiCatalog
	trapScheduler      atomic.Pointer[TrapScheduler] // lock-free read so device.Stop can deregister without taking sm.mu
	trapEncoder        TrapEncoder
	trapSNMPVersion    TrapSNMPVersion
	// trapV3Config carries the -trap-snmpv3-* USM settings, read at attach
	// time only when trapSNMPVersion is TrapSNMPv3 (nl6#98). It holds no engine
	// ID: each device derives its own from its address, so the identity cannot
	// be shared across the fleet.
	trapV3Config        TrapV3Config
	trapLimiter         *rate.Limiter // shared global cap (nil = unlimited)
	trapConns           sync.Map      // key: string collector, value: *net.UDPConn (shared-socket fallback pool, TRAP mode only)
	trapAggregates      sync.Map      // key: trapAggKey, value: *trapCollectorAggregate — monotonic counters surviving device delete
	trapFirstAttachLog  atomic.Bool   // CAS-gated so the "trap export active" line fires once per lifecycle; race-free reset on Stop
	trapGlobalCap       int
	trapSourcePerDevice bool
	trapCatalogPath     string // "" when using embedded catalog

	// UDP syslog export state. Per the per-device-export-config refactor,
	// each device owns its own collector/format/interval on `syslogConfig`.
	// The manager retains subsystem-level concerns: catalog, scheduler,
	// shared limiter, and shared-socket pool for the fallback path.
	//
	// nbar2CatalogsByType mirrors trapCatalogsByType for the NBAR2
	// application catalog (nbar2_catalog.go): `_universal` plus per-type
	// slugs. Each value is finalised and immutable, and carries the ONE
	// IPFIXAVCEncoder every device of that type shares. nbar2CatalogPath is
	// the -nbar2-catalog override, kept for the status endpoint's source
	// label. Nil until StartNbar2Catalogs runs.
	nbar2CatalogsByType map[string]*nbar2Catalog
	nbar2CatalogPath    string

	// syslogCatalogsByType mirrors trapCatalogsByType for the syslog side.
	syslogCatalog         *SyslogCatalog
	syslogCatalogsByType  map[string]*SyslogCatalog
	syslogScheduler       atomic.Pointer[SyslogScheduler] // lock-free read so device.Stop can deregister without taking sm.mu
	syslogEncodersByFmt   map[SyslogFormat]SyslogEncoder  // one encoder per format; lazily populated
	syslogLimiter         *rate.Limiter                   // independent of trap's limiter (design.md §D9)
	syslogConns           sync.Map                        // key: syslogConnKey, value: *net.UDPConn (shared-socket fallback pool)
	syslogAggregates      sync.Map                        // key: syslogConnKey, value: *syslogCollectorAggregate — monotonic counters surviving device delete
	syslogFirstAttachLog  atomic.Bool                     // CAS-gated so the "syslog export active" line fires once per lifecycle; race-free reset on Stop
	syslogGlobalCap       int
	syslogSourcePerDevice bool
	syslogCatalogPath     string // "" when using embedded catalog

	// gNMI subsystem state. Per design.md, the per-device gRPC servers
	// own their own listeners; the manager retains only the
	// subsystem-wide knobs (port, disabled flag) plus the aggregate
	// counters surfaced by GET /api/v1/gnmi/status. All counters are
	// accessed via sync/atomic.
	gnmiPort                int
	gnmiSubsystemDisabled   atomic.Bool // -gnmi-disable; lock-free read on every device start (P6)
	gnmiSubsystemActive     atomic.Bool
	gnmiActiveSubscriptions int64  // atomic; live ONCE + STREAM streams (P16)
	gnmiUpdatesSent         uint64 // atomic; cumulative SubscribeResponse.update entries
	gnmiUpdatesDropped      uint64 // atomic; oldest-drop overflow events (§D8)
	// gnmiTLSDisabled is the subsystem-wide dial-in transport mode
	// (-gnmi-tls=false). Read at attach by startGnmiServer, written once
	// by StartGnmiSubsystem, same lifetime as gnmiPort.
	//
	// Stored INVERTED against the flag so the zero value is TLS.
	// startGnmiServer does not require StartGnmiSubsystem to have run —
	// device.go gates only on `manager != nil &&
	// !gnmiSubsystemDisabled` — so a `gnmiTLSEnabled bool` would make a
	// manager built without that call serve plaintext gRPC where it
	// previously served TLS. A security-relevant knob must fail closed.
	gnmiTLSDisabled bool
	// gnmiTLSHandshakeFailures counts connections that were ACCEPTED and
	// whose TLS handshake then failed, incremented from the credentials
	// seam (gnmiHandshakeCountingCreds). Before nl6#663 it counted
	// Accept errors, which cannot report a handshake: gRPC runs the
	// handshake after Accept returns, so this read 0 in every scenario
	// its own documentation described. Always 0 under -gnmi-tls=false,
	// where no handshake is performed.
	gnmiTLSHandshakeFailures uint64 // atomic
	// gnmiListenerAcceptFailures counts Accept errors other than
	// net.ErrClosed — a listener fault (fd exhaustion at 30k listeners
	// is the realistic one), not a client one. This is the signal that
	// previously occupied gnmiTLSHandshakeFailures; it is kept under a
	// name that describes it rather than deleted (nl6#663).
	gnmiListenerAcceptFailures uint64 // atomic
	// gnmiFirstHandshakeErrOnce gates the failed-handshake log line to
	// one line per process. One misconfigured collector produces one
	// failure per device per retry, so an ungated line is fleet-sized
	// (nl6#663 reported 132 attempts in four minutes against 11k
	// devices). Same trade-off as trap_exporter.go's logFirstEncodeErr:
	// the counter above moves on every occurrence, only the log is gated.
	gnmiFirstHandshakeErrOnce sync.Once
	// gnmiBaseCreds is the shared server TLS credential the per-device
	// counting wrapper delegates to, built once (see gnmiServerCredsFor).
	gnmiBaseCreds          credentials.TransportCredentials
	gnmiBaseCredsOnce      sync.Once
	gnmiStateEventsEmitted uint64 // atomic; cumulative state-change events fanned out to ON_CHANGE subs
	gnmiStateEventsDropped uint64 // atomic; per-channel oldest-drop overflow

	// NETCONF notification counters (atomic). Sent counts pushes written to
	// a session. Dropped counts pushes a slow session lost to its oldest-drop
	// send queue.
	netconfNotificationsSent    uint64
	netconfNotificationsDropped uint64
	// netconfPort and netconfSubsystemActive are set once by
	// StartNetconfSubsystem. The subsystem is off by default.
	netconfPort            int
	netconfSubsystemActive atomic.Bool
	// netconfAuthorizedKeys holds the -netconf-authorized-keys keys in
	// marshalled wire form, accepted for USERNAME on every NETCONF SSH
	// listener. Set once by StartNetconfSubsystem, read-only after.
	netconfAuthorizedKeys [][]byte

	// NETCONF over TLS. netconfTLSIdentity is the fleet-wide client identity
	// table, never nil after StartNetconfSubsystem and replaced whole by PUT
	// /api/v1/netconf/tls. netconfTLSPort is set once at startup.
	// netconfTLSHandshakeFailures counts failed handshakes (atomic) and the
	// Once logs the first error only.
	netconfTLSIdentity              atomic.Pointer[NetconfTLSIdentity]
	netconfTLSPort                  int
	netconfTLSHandshakeFailures     uint64
	netconfTLSFirstHandshakeErrOnce sync.Once

	// gNMI dial-out subsystem state. Each dial-out device owns its own
	// grpc.ClientConn + Publish stream on its gnmiDialoutExporter (no
	// shared connection pool — a single ClientConn caps at ~100 concurrent
	// HTTP/2 streams). The manager retains only an active flag and the
	// per-(collector,flavor) monotonic aggregates that survive device
	// deletion, mirroring the flow/trap/syslog status pattern.
	gnmiDialoutSubsystemActive atomic.Bool
	gnmiDialoutAggregates      sync.Map // key: gnmiDialoutKey, value: *gnmiDialoutAggregate
	// YANG-Push subsystem state: an active flag and per-collector counters
	// that survive device deletion.
	yangPushSubsystemActive atomic.Bool
	yangPushAggregates      sync.Map // key: collector string, value: *yangPushAggregate
	// netconfCallHomeAggregates keeps per-client call-home counters across
	// device deletion. Key: client address, value: *netconfCallHomeAggregate.
	netconfCallHomeAggregates sync.Map

	// DNS service-discovery subsystem. The server (dns_server.go) reads the
	// live device map through the manager's zoneDataProvider implementation, so
	// there is no per-device DNS state — only the shared SOA serial, a dirty
	// flag, and the debounce worker plumbing. Off by default; Stop is
	// shutdown-only, matching the trap/syslog/gNMI Stop semantics.
	dnsServer          *dnsServer
	dnsSubsystemActive atomic.Bool
	dnsDirty           atomic.Bool
	dnsWake            chan struct{} // buffered(1) debounce signal
	dnsStopCh          chan struct{}
	dnsWg              sync.WaitGroup
	dnsDebounce        time.Duration
	dnsCtx             context.Context // cancelled by Stop to abort in-flight NOTIFY
	dnsCancel          context.CancelFunc
	dnsSerial          atomic.Uint32 // shared SOA serial (all zones advance in lockstep)
	dnsSerialMu        sync.Mutex    // serialises the serial read-modify-write
	dnsZoneBumps       uint64        // atomic; serial-bump events (one per coalesced burst)
	dnsNotifiesSent    uint64        // atomic; NOTIFY messages sent (per zone × secondary)
	dnsNotifyErrors    uint64        // atomic; NOTIFY send failures

	// Flap subsystem state (interface state engine driver). Shared
	// scheduler, same lock-free atomic.Pointer pattern as trap/syslog
	// so the per-device DeleteDevice path can Deregister without
	// re-entering sm.mu. Scenario opt-in is per device (auto-start
	// batch via -if-flap-scenario; REST devices via if_flap_scenario
	// on the POST body).
	//
	// `flapRunCancel` is the cancel func paired with the context the
	// scheduler's Run goroutine receives. StopFlapSubsystem invokes it
	// so any blocking `rate.Limiter.Wait(ctx)` inside Run unblocks
	// immediately — without it, Stop's close-on-stopCh wouldn't reach
	// the goroutine until the next token grant. Lifetime is bound by
	// sm.mu: written under Lock in Start, cleared under Lock in Stop.
	flapScheduler  atomic.Pointer[FlapScheduler]
	flapGlobalCap  int
	flapDefaultIfs IfFlapScenario // auto-start seed only; REST devices default to clean
	flapRunCancel  context.CancelFunc

	// revertTimers tracks pending REST auto-revert timers (POST
	// .../oper-status or .../admin-status with a `duration` field), one
	// inner map per device IP, keyed by `revertKey{ip, ifIndex, isOper}` so a
	// second duration POST on the same leaf supersedes the first. The inner
	// map's length is the device's pending count, which
	// `maxRevertTimersPerDevice` caps, so a supersede takes no new slot. An
	// inner map that empties is deleted; the outer map is nil until the
	// first reservation. `device.Stop()` cancels every entry for the device
	// IP; `manager.Shutdown()` cancels all. Bypasses the flap scheduler's
	// global cap, as trap and syslog on-demand HTTP fires do. It is a
	// test-harness feature and competes for no rate limit.
	//
	// LOCK RULE: every read or write of revertTimers happens under revertMu,
	// and revertMu is never held across a state mutation, a broadcast or a
	// wait on a timer's `finished`.
	revertMu     sync.Mutex
	revertTimers map[string]map[revertKey]*revertTimer

	// opticalAlarms is the shared SD/SF threshold evaluator (#347), started
	// unconditionally at subsystem-start (nil only before that point and in
	// tests). Guarded by sm.mu: written once at start, read from
	// device-creation goroutines via RegisterOpticalDevice.
	opticalAlarms *OpticalAlarmEvaluator

	// revertTimerCounts is the per-device atomic counter of in-flight
	// auto-revert goroutines (string IP → *atomic.Int64), incremented at
	// reservation and decremented in the goroutine's defer, or by
	// abandonAutoRevert when no goroutine was started. It is the drain
	// barrier of awaitAutoRevertsForDevice for goroutines whose entry a
	// supersede replaced; it does NOT gate the cap, which counts pending
	// keys (the device's inner revertTimers map). Live entries linger
	// across device delete because cleanup runs in the goroutine; this is
	// fine because they zero out and stop growing.
	revertTimerCounts sync.Map // string IP → *atomic.Int64

	mu sync.RWMutex
}

// Resource file info for API
type ResourceInfo struct {
	Filename string `json:"filename"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Category string `json:"category"`
}

// API request/response structures
type CreateDevicesRequest struct {
	StartIP      string        `json:"start_ip"`
	DeviceCount  int           `json:"device_count"`
	Netmask      string        `json:"netmask"`
	ResourceFile string        `json:"resource_file,omitempty"` // Optional resource file selection
	RoundRobin   bool          `json:"round_robin,omitempty"`   // Optional: cycle through device types
	Category     string        `json:"category,omitempty"`      // Optional: filter round robin to a category
	SNMPv3       *SNMPv3Config `json:"snmpv3,omitempty"`
	PreAllocate  bool          `json:"pre_allocate,omitempty"` // Optional: explicitly enable/disable pre-allocation
	MaxWorkers   int           `json:"max_workers,omitempty"`  // Optional: max workers for pre-allocation
	SNMPPort     int           `json:"snmp_port,omitempty"`    // Optional: UDP port for SNMP listener (default: 161)
	// Per-device export configuration. A nil block disables that export
	// type for the batch. Wiring lands in phases 3–5 of
	// `per-device-export-config`; phase 2 only parses and validates.
	Flow        *DeviceFlowConfig        `json:"flow,omitempty"`
	Traps       *DeviceTrapConfig        `json:"traps,omitempty"`
	Syslog      *DeviceSyslogConfig      `json:"syslog,omitempty"`
	GnmiDialout *DeviceGnmiDialoutConfig `json:"gnmi_dialout,omitempty"`
	// NetconfCallHome opts the created devices into NETCONF call home.
	NetconfCallHome *DeviceNetconfCallHomeConfig `json:"netconf_callhome,omitempty"`
	// YangPush opts huawei_ne8000 devices into YANG-Push over UDP-notif.
	YangPush *DeviceYangPushConfig `json:"yang_push,omitempty"`

	// IfErrorScenario selects the per-device error / discard counter
	// scenario: "clean" | "typical" | "degraded" | "failing". Empty
	// defaults to "clean" (NOT to the simulator's CLI seed — REST
	// bodies opt in explicitly, mirroring the per-device-export-config
	// pattern). Validated at handler time; unknown values reject the
	// batch with 400.
	IfErrorScenario string `json:"if_error_scenario,omitempty"`

	// IfFlapScenario selects the per-device link-flap scenario:
	// "clean" (default; no flaps) | "rare" | "typical" | "aggressive".
	// Empty maps to "clean". Same opt-in-explicit semantics as
	// if_error_scenario: REST bodies do NOT inherit the CLI seed.
	IfFlapScenario string `json:"if_flap_scenario,omitempty"`
	// IfLoadScenario selects the per-device interface load band: "idle" |
	// "typical" | "busy" | "saturated". Empty maps to "saturated", never to
	// the CLI seed. An unknown value rejects the batch with 400.
	IfLoadScenario string `json:"if_load_scenario,omitempty"`
	// OpticalScenario selects the per-device optical health band for
	// optical transport device types: clean (default) | typical |
	// degraded | failing. Omitting the field yields clean even when the
	// auto-start seed flag says otherwise — the established REST opt-in
	// contract.
	OpticalScenario string `json:"optical_scenario,omitempty"`

	// WriteCommunity is the SNMPv1/v2c community this batch's devices require
	// on a SetRequest (nl6#690). Omitted or empty means the batch admits no
	// v1/v2c SET, which is the default everywhere — writes are opt-in. It is
	// top-level rather than inside `snmpv3` because a community is not a v3
	// concept; the v3 half is `snmpv3.set_min_security_level`.
	//
	// WRITE-ONLY. It must never appear in a response: GET /api/v1/devices and
	// the CSV export build their own view structs and this field is not on
	// them, which is the property TestWriteCommunityIsNeverEchoed pins. This
	// repo has echoed a credential once already — `gnmi_dialout` is returned
	// unredacted, which is why `ca_pem` had to be scrubbed of private-key
	// blocks at both entry points.
	WriteCommunity string `json:"write_community,omitempty"`

	// SysName is the device's sysName.0, served as written and wherever the
	// device's name goes (Prometheus SD, DNS, syslog HOSTNAME, LLDP, the
	// SysName template field, gNMI, NETCONF, YANG-Push). Omitted or empty
	// draws a random name. Unique among live devices: a held name is a 409.
	// Location is its sysLocation.0, and Latitude and Longitude its optional
	// coordinates, given as a pair and only with Location. The four fields
	// describe one device, so they need device_count 1; validateCreateIdentity
	// holds the rules. GET /api/v1/devices reports them under the same names,
	// so a device read back posts again unchanged.
	SysName   string   `json:"sys_name,omitempty"`
	Location  string   `json:"location,omitempty"`
	Latitude  *float64 `json:"latitude,omitempty"`
	Longitude *float64 `json:"longitude,omitempty"`
}

// RoundRobinDeviceTypes defines all 29 device flavors for round robin creation.
//
// Assignment is `deviceIndex % len(list)` (see CreateDevicesWithOptions),
// so the list is ORDER- AND LENGTH-SENSITIVE. New entries are appended
// rather than inserted, which preserves the type of every device position
// below the old length — but be clear about the limit: growing the list
// necessarily changes the mapping for positions at or above the old
// length (with 28 entries device #29 drew index 0; with 29 it draws index
// 28). Re-provisioning a fleet captured before a type was added will not
// reproduce the same type per IP beyond that point.
var RoundRobinDeviceTypes = []string{
	// Network Devices
	"cisco_catalyst_9500.json",
	"juniper_mx240.json",
	"asr9k.json",
	"palo_alto_pa3220.json",
	"fortinet_fortigate_600e.json",
	"juniper_mx960.json",
	"cisco_nexus_9500.json",
	"huawei_ne8000.json",
	"nec_ix3315.json",
	"arista_7280r3.json",
	"check_point_15600.json",
	"cisco_crs_x.json",
	"cisco_ios.json",
	"extreme_vsp4450.json",
	"nokia_7750_sr12.json",
	"sonicwall_nsa6700.json",
	"dlink_dgs3630.json",
	// Servers
	"dell_poweredge_r750.json",
	"hpe_proliant_dl380.json",
	"ibm_power_s922.json",
	"linux_server.json",
	// GPU Servers
	"nvidia_dgx_a100.json",
	"nvidia_dgx_h100.json",
	"nvidia_hgx_h200.json",
	// Storage
	"netapp_ontap.json",
	"pure_storage_flasharray.json",
	"dell_emc_unity.json",
	"aws_s3_storage.json",
	// Optical Transport (appended — see the index note above)
	"ciena_waveserver5.json",
}

type DeviceInfo struct {
	ID        string `json:"id"`
	IP        string `json:"ip"`
	Interface string `json:"interface,omitempty"`
	SNMPPort  int    `json:"snmp_port"`
	SSHPort   int    `json:"ssh_port"`
	Running   bool   `json:"running"`
	// ResourceFile is the canonical device identifier (e.g.
	// "asr9k.json") accepted by POST /api/v1/devices. Emitted so GET
	// responses can be replayed against POST without the consumer
	// having to reverse-derive the filename from `device_type` (which
	// is a many-to-one display label).
	ResourceFile string `json:"resource_file,omitempty"`
	DeviceType   string `json:"device_type,omitempty"`
	// SysName is the device's sysName.0, drawn or given at creation, and the
	// field POST accepts under the same name.
	SysName string `json:"sys_name,omitempty"`
	// Per-device export configuration echoed for GET /api/v1/devices
	// consumers. Fields are omitted from JSON when nil. Populated from
	// the device's runtime state in phases 3–5.
	//
	// These are the stored config structs verbatim, so a GET block remains a
	// valid POST block and a read-modify-write client (including the repo's own
	// scripts/fleet.sh import) keeps working. The cadence actually in effect is
	// reported SEPARATELY in EffectiveIntervals — nesting it here made the
	// blocks un-POSTable under DisallowUnknownFields. See
	// export_interval_disclosure.go.
	Flow            *DeviceFlowConfig            `json:"flow,omitempty"`
	Traps           *DeviceTrapConfig            `json:"traps,omitempty"`
	Syslog          *DeviceSyslogConfig          `json:"syslog,omitempty"`
	GnmiDialout     *DeviceGnmiDialoutConfig     `json:"gnmi_dialout,omitempty"`
	NetconfCallHome *DeviceNetconfCallHomeConfig `json:"netconf_callhome,omitempty"`
	YangPush        *DeviceYangPushConfig        `json:"yang_push,omitempty"`
	// EffectiveIntervals reports the scheduler cadences actually in force
	// (-flow-tick-interval, -trap-interval, -syslog-interval) for the
	// subsystems this device participates in. Present only when the device
	// has at least one export config. The per-device interval fields on the
	// blocks above are rejected with 400 by Validate (nl6#445), so nothing a
	// caller sets there can disagree with what is reported here; the field
	// exists so the cadence is readable from the device at all.
	EffectiveIntervals *effectiveIntervals `json:"effective_intervals,omitempty"`
	// IfErrorScenario surfaces the per-device counter scenario set at
	// creation time. Omitted from JSON when "" so clean-default devices
	// don't clutter GET responses.
	IfErrorScenario string `json:"if_error_scenario,omitempty"`
	// IfFlapScenario surfaces the per-device link-flap scenario set at
	// creation time. Omitted when clean-default for the same reason.
	IfFlapScenario string `json:"if_flap_scenario,omitempty"`
	// IfLoadScenario surfaces the per-device interface load band set at
	// creation time. Omitted when saturated, the default.
	IfLoadScenario string `json:"if_load_scenario,omitempty"`
	// OpticalScenario surfaces the per-device optical health band set at
	// creation time. Omitted when clean-default, matching the two
	// interface scenarios above.
	OpticalScenario string `json:"optical_scenario,omitempty"`
	// Location is the device's assigned world-city string (the same value
	// served as sysLocation.0), previously reachable only via SNMP. Omitted
	// when empty.
	Location string `json:"location,omitempty"`
	// Latitude / Longitude are the coordinates of the assigned location.
	// Pointers so an unresolved location omits them entirely rather than
	// reporting a misleading 0.0 (a legitimate point); always emitted as a
	// pair (both nil or both set).
	Latitude  *float64 `json:"latitude,omitempty"`
	Longitude *float64 `json:"longitude,omitempty"`
}

type APIResponse struct {
	Success bool        `json:"success"`
	Message string      `json:"message"`
	Data    interface{} `json:"data,omitempty"`
}

// CreateDevicesResult is the `data` payload of a successful POST /api/v1/devices.
// `Created` is the number of devices that actually started; `Requested` is the
// batch size; `Failed` = Requested - Created. Created can be less than Requested
// when devices fail to start under resource pressure at scale — clients should
// reconcile against Requested rather than assume the whole batch came up.
type CreateDevicesResult struct {
	Created   int `json:"created"`
	Requested int `json:"requested"`
	Failed    int `json:"failed"`
	// Warnings disclose settings that were accepted and stored but are not
	// honored by the engine — today the three interval knobs. Additive and
	// omitted when empty, so existing clients are unaffected; the point is
	// that the caller who set the value is the one who hears about it,
	// rather than a container log they will never read.
	Warnings []exportWarning `json:"warnings,omitempty"`
}

// RejectedRequestData is the payload on a 400 that still carries disclosures.
//
// Deliberately NOT CreateDevicesResult: that type's contract is created /
// requested / failed, and a rejection would report "N requested, 0 created,
// 0 failed" for a batch that was never attempted — a client computing
// failed = requested - created reads that as a silent total loss.
type RejectedRequestData struct {
	Warnings []exportWarning `json:"warnings,omitempty"`
}

type ManagerStatus struct {
	// CreateBatchInProgress is THE GATE (nl6#565): true exactly while a batch
	// holds createBatchGate, so it is the signal to poll before retrying a
	// create that was answered 409. IsCreatingDevices below is NOT the same
	// thing — it is published after the gate is taken and cleared before it is
	// released, so it is a proxy that can read false while the gate is held.
	// CreateBatchRequested is that batch's requested device count, 0 when idle.
	//
	// ResourceReloadInProgress is the OTHER holder of the same gate: a
	// profile reload borrows it for its evict. DeleteAllInProgress is the
	// third: a delete-all holds it for its teardown. A holder publishes its
	// flag just after taking the gate and clears it just before releasing it,
	// so the gate can be held for an instant with all three false. A 409'd
	// client polls all three and retries; at worst it gets one more 409.
	CreateBatchInProgress    bool `json:"create_batch_in_progress"`
	CreateBatchRequested     int  `json:"create_batch_requested"`
	ResourceReloadInProgress bool `json:"resource_reload_in_progress"`
	DeleteAllInProgress      bool `json:"delete_all_in_progress"`
	IsPreAllocating          bool `json:"is_pre_allocating"`
	PreAllocProgress         int  `json:"pre_alloc_progress"`
	PreAllocTotal            int  `json:"pre_alloc_total"`
	IsCreatingDevices        bool `json:"is_creating_devices"`
	DeviceCreateProgress     int  `json:"device_create_progress"`
	DeviceCreateTotal        int  `json:"device_create_total"`
	TotalDevices             int  `json:"total_devices"`
	RunningDevices           int  `json:"running_devices"`
}

// FlowStatus is the JSON body returned by GET /api/v1/flows/status.
//
// BREAKING (per-device-export-config phase 3): the response shape is now
// an array-of-collectors aggregated across devices. The legacy scalar
// `enabled`/`protocol`/`collector`/`total_*` fields were removed — clients
// detect "feature off" via `len(collectors) == 0`.
type FlowStatus struct {
	Collectors       []FlowCollectorStatus `json:"collectors"`
	DevicesExporting int                   `json:"devices_exporting"`
	LastTemplateSend string                `json:"last_template_send,omitempty"`
	// TickSynchronized is true when the running ticker sweeps every device
	// on one firing (-flow-tick-sync, or a period at or under the sub-period
	// floor); false when devices are spread over TickPhaseSlots slots. Read
	// from the latched slot count, so it describes what runs.
	TickSynchronized bool `json:"tick_synchronized"`
	TickPhaseSlots   int  `json:"tick_phase_slots"`
	// Nbar2CatalogsByType reports the resolved NBAR2 application catalogs
	// (`_universal` plus per-type slugs) with entry counts, how many the
	// load-time dry render disabled, and where each came from. Absent when
	// no catalog loaded. NBAR2 is a flow option rather than a subsystem of
	// its own, which is why it reports here and not on an endpoint of its own.
	Nbar2CatalogsByType map[string]CatalogSourceInfo `json:"nbar2_catalogs_by_type,omitempty"`
}

// FlowCollectorStatus is one aggregate record in FlowStatus.Collectors.
// Devices with the same (collector, protocol) tuple collapse into one
// record; counters are cumulative since simulator start across every
// device that has ever exported under that tuple.
type FlowCollectorStatus struct {
	Collector   string `json:"collector"`
	Protocol    string `json:"protocol"`
	Devices     int    `json:"devices"`
	SentPackets uint64 `json:"sent_packets"`
	// SendFailures counts datagrams the kernel refused. sent_packets therefore
	// means "reached the kernel", matching syslog's status shape. Additive in
	// nl6#491; before it, failures were counted as sends and a down collector
	// was invisible here.
	SendFailures uint64 `json:"send_failures"`
	SentBytes    uint64 `json:"sent_bytes"`
	SentRecords  uint64 `json:"sent_records"`
}

// ExportSeed carries the optional per-device export configs handed to
// `CreateDevices` / `CreateDevicesWithOptions`. A non-nil field seeds
// every device in the batch with a copy of the referenced config.
// nil fields mean "no export of this type for this batch".
type ExportSeed struct {
	Flow            *DeviceFlowConfig
	Traps           *DeviceTrapConfig
	Syslog          *DeviceSyslogConfig
	GnmiDialout     *DeviceGnmiDialoutConfig
	NetconfCallHome *DeviceNetconfCallHomeConfig
	YangPush        *DeviceYangPushConfig
	// IfErrorScenario is the per-device counter scenario for every
	// device created from this seed. Empty string = "clean" default.
	// Despite its home in ExportSeed, this is not an export concept —
	// the seed struct is the natural carrier for "per-device defaults
	// for this batch" and lives alongside the export blocks to keep
	// one plumbing channel instead of several parallel ones.
	IfErrorScenario IfErrorScenario
	// IfFlapScenario is the per-device link-flap scenario for every
	// device created from this seed. Same semantics as IfErrorScenario:
	// non-empty value seeds the device; empty = "clean" no-flap default.
	IfFlapScenario IfFlapScenario
	// IfLoadScenario is the per-device interface load band for every device
	// created from this seed. Empty = "saturated".
	IfLoadScenario IfLoadScenario
	// OpticalScenario is the per-device optical health band for every
	// device created from this seed. Same semantics as IfErrorScenario:
	// it applies to the auto-start batch only, and a REST request that
	// omits the field gets clean.
	OpticalScenario OpticalScenario
	// SetAdmission is the write-admission policy for every device created
	// from this seed (nl6#690): the v1/v2c write community and the minimum
	// v3 SET security level. It rides here for the reason stated on
	// IfErrorScenario above — one plumbing channel rather than a twelfth
	// positional parameter on CreateDevicesWithOptions and its four
	// downstream signatures.
	//
	// The ZERO VALUE refuses every SET, so a nil seed — every test that
	// passes one, and any future caller that forgets — gets the safe answer
	// rather than nl6#684's permissive one.
	SetAdmission setAdmissionConfig
	// SysName and Location are the caller's identity for the one device of a
	// REST batch (validateCreateIdentity). The batch claims SysName before it
	// commits any resource (claimSysName), and both creation paths read the
	// two through reserveDeviceIdentity. Empty and nil are drawn from the
	// device IP, as the auto-start batch always does.
	SysName  string
	Location *WorldCity
}

// setAdmissionOf reads the write-admission policy from a seed that may be nil.
// A nil seed means no policy was stated, and no policy means no write: the
// zero setAdmissionConfig has an empty write community and an unset minimum
// that resolves to authNoPriv.
func setAdmissionOf(seed *ExportSeed) setAdmissionConfig {
	if seed == nil {
		return setAdmissionConfig{}
	}
	return seed.SetAdmission
}

// flowConnKey identifies a shared-socket pool entry. One pooled
// *net.UDPConn exists per unique (collector, protocol) tuple when
// `flowSourcePerDevice=false`.
type flowConnKey struct {
	collector string
	protocol  string
}
