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
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// defaultSNMPv3Auth is what -snmpv3-auth means when it is absent or
// unrecognised. SHA-1 is the strongest authentication protocol nl6 implements.
// MD5 is broken, so it is only ever an explicit choice.
const defaultSNMPv3Auth = "sha1"

// parseAuthProtocol converts string to authentication protocol constant.
//
// LENIENT BY DECISION: an unknown -snmpv3-auth logs and falls back to
// defaultSNMPv3Auth. The accepted spellings live in parseUSMAuthProtocol
// (trap_v3.go), which is the strict form the -trap-snmpv3-* flags use directly;
// this is the same table with a different failure policy, not a second one.
func parseAuthProtocol(proto string) int {
	p, err := parseUSMAuthProtocol(proto)
	if err != nil {
		log.Printf("Unknown auth protocol '%s', using %s", proto, defaultSNMPv3Auth)
		p, _ = parseUSMAuthProtocol(defaultSNMPv3Auth)
	}
	return p
}

// parsePrivProtocol converts string to privacy protocol constant. Lenient, for
// the same reason as parseAuthProtocol; parseUSMPrivProtocol is the table.
func parsePrivProtocol(proto string) int {
	p, err := parseUSMPrivProtocol(proto)
	if err != nil {
		log.Printf("Unknown privacy protocol '%s', using none", proto)
		return SNMPV3_PRIV_NONE
	}
	return p
}

// setupSignalHandler sets up graceful shutdown on SIGINT/SIGTERM
func setupSignalHandler() {
	// Survive a dropped controlling terminal. A long device-creation run
	// (e.g. a k=32 Clos build) saturates the host enough that an interactive
	// SSH session can drop; the resulting SIGHUP would otherwise terminate a
	// foreground `make run`, killing the simulator mid-build and freezing the
	// wizard. Ignoring SIGHUP keeps it running (reparented to init) so creation
	// completes and the fleet is intact on reconnect. SIGPIPE is ignored too so
	// log writes to the now-closed terminal's stdout/stderr (fd 1/2) don't kill
	// it either — Go already ignores SIGPIPE for network fds, this extends that
	// to the terminal. Ctrl-C (SIGINT) and SIGTERM still shut down gracefully.
	signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE)

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		sig := <-sigChan
		log.Printf("\nReceived signal %v, shutting down gracefully...", sig)

		// Cleanup manager (deletes devices, cleans up namespace)
		if manager != nil {
			if err := manager.Shutdown(); err != nil {
				log.Printf("Error during shutdown: %v", err)
			}
		}

		log.Println("Shutdown complete")
		os.Exit(0)
	}()
}

// namespaceFailureHint follows the error when the nl6sim namespace cannot be
// created. It names every requirement, not only AppArmor: a container without
// CAP_SYS_ADMIN fails the same way and would not be helped by security_opt alone.
const namespaceFailureHint = `The simulator needs root, CAP_NET_ADMIN, CAP_SYS_ADMIN and /dev/net/tun.
On bare metal, run it with sudo.
In Docker, give the simulator service cap_add: [NET_ADMIN, SYS_ADMIN], devices: ["/dev/net/tun"] and security_opt: ["apparmor=unconfined"] (docker run: --cap-add=NET_ADMIN --cap-add=SYS_ADMIN --device=/dev/net/tun --security-opt apparmor=unconfined).
In Kubernetes, run the container with privileged: true, or add the capabilities and appArmorProfile: {type: Unconfined}.
To run without namespace isolation on purpose, pass -no-namespace.`

// namespaceUnsupportedHint replaces namespaceFailureHint where the namespace
// can never be created, so the advice about capabilities does not apply.
const namespaceUnsupportedHint = `Pass -no-namespace to run without namespace isolation on this platform.`

func main() {
	// Define command-line flags
	var (
		autoStartIP     = flag.String("auto-start-ip", "", "Auto-create devices starting from this IP address (e.g., 192.168.100.1)")
		autoCount       = flag.Int("auto-count", 0, "Number of devices to auto-create (requires -auto-start-ip)")
		autoNetmask     = flag.String("auto-netmask", "16", "Netmask for auto-created devices: the fleet is a flat /16 management plane (default: 16)")
		snmpv3EngineID  = flag.String("snmpv3-engine-id", "", "Enable SNMPv3 with specified engine ID (e.g., 800000090300AABBCCDD)")
		snmpv3AuthProto = flag.String("snmpv3-auth", defaultSNMPv3Auth, "SNMPv3 authentication protocol: none, md5, sha1. RFC 3414 USM, verified against net-snmp (nl6#624). Also selects the hash used to localize the privacy key")
		snmpv3PrivProto = flag.String("snmpv3-priv", "none", "SNMPv3 privacy protocol: none, des, aes128 (default: none)")
		//nolint:lll // one line per flag, matching every sibling
		snmpWriteCommunity = flag.String("snmp-write-community", "", "SNMPv2c/v1 community required to WRITE (SetRequest). Empty (the default) admits NO v1/v2c SET: writes are opt-in since nl6#690, because a SET mutates state, fires link traps and syslog and is visible to gNMI. A SET whose community does not match is DISCARDED, which is what real hardware does and what snmpset reports as a timeout; the reason is named once per device in the log. Reads are unaffected — nl6 checks no community on a poll, at any version, deliberately. Seeds the auto-start batch; REST-created devices set write_community on the create body")
		snmpSetMinSecLevel = flag.String("snmp-set-min-security-level", "auth", "Lowest SNMPv3 security level a SetRequest may carry: none (noAuthNoPriv), auth (authNoPriv, the default) or priv (authPriv). A SET below it is refused with a usmStatsUnsupportedSecLevels Report (RFC 3414 §3.2 step 5), the same Report a PRIV request to a no-priv device receives. On a fleet run with -snmpv3-auth none no request can reach the default, so no v3 SET is admitted; the startup log says so. Reads are unaffected. Seeds the auto-start batch; REST-created devices set snmpv3.set_min_security_level")
		port               = flag.String("port", "8080", "Server port (default: 8080)")
		snmpPort           = flag.Int("snmp-port", DEFAULT_SNMP_PORT, "UDP port for SNMP listener on each device (default: 161)")
		noNamespace        = flag.Bool("no-namespace", false, "Disable network namespace isolation (use root namespace)")
		datagramMTU        = flag.Int("datagram-mtu", defaultLinkMTU, "Assumed MTU of the egress path to collectors, in bytes (default: 1500). Sizes flow export datagrams, SNMP trap notifications and SNMP responses (GETBULK truncates to it; GET and GETNEXT answer tooBig). Lowering it far enough disables shipped optical trap entries, which are named in the startup log. Lower it when the path to the collector is not standard Ethernet. A Docker overlay or VXLAN network is typically 1450, tunnels lower; otherwise full-size flow datagrams are IP-fragmented. This is an assumption about a path nl6 does not control, not a property of nl6's own interfaces.")
		showHelp           = flag.Bool("help", false, "Show this help message")
		showVersion        = flag.Bool("version", false, "Print the simulator version string and exit")
		ifScenario         = flag.Int("if-scenario", 2, "Interface state scenario: 1=all-shutdown, 2=all-normal (default), 3=all-failure, 4=pct-failure")
		ifFailurePct       = flag.Int("if-failure-pct", 10, "Percentage of interfaces with oper-down (used with -if-scenario 4, 0–100)")
		opticalScenario    = flag.String("optical-scenario", "clean", "Per-device optical health band for the auto-start batch (optical transport device types only): clean | typical | degraded | failing. REST-created devices default to clean regardless; they opt in via optical_scenario in the POST body.")
		ifErrorScenario    = flag.String("if-error-scenario", "clean", "Per-device IF-MIB error/discard counter scenario for the auto-start batch: clean | typical | degraded | failing. REST-created devices default to clean regardless; they opt in via if_error_scenario in the POST body.")
		ifFlapScenario     = flag.String("if-flap-scenario", "clean", "Per-device link-flap scenario for the auto-start batch: clean (default, no flaps) | rare (~6h mean) | typical (~15min) | aggressive (~1min). REST-created devices default to clean; opt in via if_flap_scenario in the POST body.")
		ifLoadScenario     = flag.String("if-load-scenario", "saturated", "Per-device interface load band for the auto-start batch, as a share of ifSpeed: idle (1-10%) | typical (10-40%) | busy (40-70%) | saturated (default, 60-100%). REST-created devices default to saturated regardless; they opt in via if_load_scenario in the POST body.")
		ifFlapGlobalCap    = flag.Int("if-flap-global-cap", 0, "Simulator-wide tps ceiling for flap events (0 = unlimited)")

		// Flow export flags
		flowCollector = flag.String("flow-collector", "", "NetFlow/IPFIX collector address (host:port, e.g. 192.168.1.100:2055); disables flow export when empty")
		flowProtocol  = flag.String("flow-protocol", "netflow9", "Flow export protocol: netflow9 (default), ipfix, netflow5, sflow (alias sflow5). Under netflow5, -flow-template-interval is accepted but has no effect (v5 has no template mechanism). Under sflow, -flow-template-interval is accepted but has no effect (sFlow records are self-describing); flow-samples carry a synthetic sampling_rate of 10 × FlowProfile.ConcurrentFlows — see CLAUDE.md and README.md for caveats")
		// -flow-tick-interval, -flow-active-timeout, -flow-inactive-timeout and
		// -flow-template-interval: seconds or a duration string (nl6#723).
		flowDurations        = registerFlowDurationFlags(flag.CommandLine)
		flowSubAgentID       = flag.Uint("flow-sub-agent-id", 0, "[seed] sFlow sub_agent_id emitted by every auto-start device (default: 0). Applies to the whole -auto-start batch; use the per-device REST flow.sub_agent_id field for per-group values. Ignored by non-sFlow protocols")
		flowOptionIfaceTable = flag.String("flow-option-interface-table", "", "[seed] Emit v9/IPFIX interface option records for every auto-start device: if-scoped (ifIndex in the scope, fields 82+83) or system-scoped (system scope, ifIndex as option field, field 83 only). Empty = off (default). Requires -flow-protocol netflow9 or ipfix; use the per-device REST flow.options_interface_table field for per-group shapes")
		flowTickSync         = flag.Bool("flow-tick-sync", false, "[global] Sweep every device's flow cache on the same ticker firing, so the whole fleet exports in one burst per -flow-tick-interval (the restart-storm pattern). Default false: each device keeps the tick cadence but is swept at its own phase within the period, so the collector sees a near-flat arrival rate as it would from a real fleet. Reported as tick_synchronized on GET /api/v1/flows/status")
		flowSourcePerDevice  = flag.Bool("flow-source-per-device", true, "Bind a per-device UDP socket inside the nl6sim namespace so flow packets use the device's IP as the source address (default: true). Requires the nl6sim ns to have a route to the collector; set to false to use a single shared socket from the host namespace")
		flowNbar2            = flag.Bool("flow-nbar2", false, "[seed] Emit Cisco AVC (NBAR2) IPFIX records (template 258) and the RFC 6759 application table (259) from every NBAR2-capable auto-start device (cisco_ios, cisco_catalyst_9500); incapable devices in a mixed batch keep their flow block and emit plain IPFIX. Requires -flow-protocol ipfix and -flow-collector; fatal at startup otherwise. Per-device via REST flow.nbar2")
		nbar2CatalogPath     = flag.String("nbar2-catalog", "", "[global] Path to a JSON NBAR2 application catalog; replaces the embedded universal catalog AND every per-type overlay (resources/<type>/nbar2.json) when set. Read once at startup")

		// SNMP trap / INFORM export flags. See CLAUDE.md "SNMP Trap export" for detail.
		trapCollector   = flag.String("trap-collector", "", "SNMP trap collector address (host:port, e.g. 10.0.0.50:162); enables trap export when non-empty")
		trapMode        = flag.String("trap-mode", "trap", "SNMP notification mode: trap (default, fire-and-forget) or inform (acknowledged)")
		trapInterval    = flag.Duration("trap-interval", 30*time.Second, "Simulator-wide mean firing interval (Poisson-distributed); default 30s")
		trapGlobalCap   = flag.Int("trap-global-cap", 0, "Simulator-wide tps ceiling for trap fires + retries (0 = unlimited)")
		trapCatalog     = flag.String("trap-catalog", "", "Path to a JSON trap catalog; overrides the embedded universal 5-trap catalog when set")
		gnmiCatalog     = flag.String("gnmi-catalog", "", "Path to a JSON gNMI path catalogue; replaces the catalogue of every device type that carries one (resources/<type>/gnmi.json) when set; types without a catalogue keep none")
		trapCommunity   = flag.String("trap-community", "public", "SNMPv2c community string for trap/INFORM PDUs")
		trapSNMPVersion = flag.String("trap-snmp-version", "v2c", "SNMP notification wire format: v2c (default), v1 (RFC 1157 Trap-PDU) or v3 (RFC 3414 USM). One per fleet; neither v1 nor v3 can serve -trap-mode inform")
		// -trap-snmpv3-* is the USM surface for notifications, and it is
		// SEPARATE from -snmpv3-* by design (nl6#98). The poll flags configure
		// the device's polling engine, whose engine ID is fleet-wide; a trap is
		// sent by the device as its OWN authoritative engine, with an ID derived
		// from its address. Sharing one flag set would tie the two identities
		// together and make a change to either re-identify the other.
		trapV3User          = flag.String("trap-snmpv3-user", "", "USM user name for SNMPv3 notifications (required when -trap-snmp-version=v3)")
		trapV3Auth          = flag.String("trap-snmpv3-auth", "none", "USM authentication protocol for SNMPv3 notifications: none (default), md5, sha1. Also selects the hash that localizes the privacy key")
		trapV3Priv          = flag.String("trap-snmpv3-priv", "none", "USM privacy protocol for SNMPv3 notifications: none (default), des, aes128. Requires an authentication protocol")
		trapV3Password      = flag.String("trap-snmpv3-password", "", "USM authentication password for SNMPv3 notifications")
		trapV3PrivPass      = flag.String("trap-snmpv3-priv-password", "", "USM privacy password for SNMPv3 notifications (empty = reuse -trap-snmpv3-password)")
		trapSourcePerDevice = flag.Bool("trap-source-per-device", true, "Bind a per-device UDP socket in the nl6sim ns so trap packets use the device IP as source (required in -trap-mode inform)")
		trapInformTimeout   = flag.Duration("trap-inform-timeout", 5*time.Second, "Per-retry timeout in INFORM mode (default 5s)")
		trapInformRetries   = flag.Int("trap-inform-retries", 2, "Maximum retransmissions per INFORM before declaring it failed (default 2)")

		// UDP syslog export flags. See CLAUDE.md "Syslog export" for detail.
		syslogCollector       = flag.String("syslog-collector", "", "UDP syslog collector address (host:port, e.g. 10.0.0.50:514); enables syslog export when non-empty")
		syslogFormat          = flag.String("syslog-format", "5424", "Syslog wire format: 5424 (default, structured RFC 5424) or 3164 (BSD RFC 3164)")
		syslogTransport       = flag.String("syslog-transport", "udp", "Syslog transport for the auto-start batch: udp (default), tcp (RFC 6587), or tls (RFC 5425, port 6514 by default)")
		syslogTLSCA           = flag.String("syslog-tls-ca", "", "PEM CA bundle used to verify the syslog collector when -syslog-transport=tls (empty = system roots). Read once at startup; per-device REST config carries the PEM inline instead of a path")
		syslogTLSInsecure     = flag.Bool("syslog-tls-insecure", false, "Skip verification of the syslog collector's certificate (development only)")
		syslogFraming         = flag.String("syslog-framing", "", "RFC 6587 framing when -syslog-transport=tcp: octet-counting (default) or non-transparent (LF-terminated). Rejected under udp; tls requires octet-counting, the default")
		syslogInterval        = flag.Duration("syslog-interval", 10*time.Second, "Simulator-wide mean firing interval (Poisson-distributed); default 10s")
		syslogGlobalCap       = flag.Int("syslog-global-cap", 0, "Simulator-wide rate ceiling for syslog fires (0 = unlimited)")
		syslogCatalog         = flag.String("syslog-catalog", "", "Path to a JSON syslog catalog; overrides the embedded universal 6-entry catalog when set")
		syslogSourcePerDevice = flag.Bool("syslog-source-per-device", true, "Bind a per-device UDP socket in the nl6sim ns so syslog packets use the device IP as source (default true). Under udp a bind failure falls back to the shared socket with a warning. tcp and tls need it: false fails their attach")

		// gNMI flags. See CLAUDE.md "gNMI target" for detail.
		gnmiPort    = flag.Int("gnmi-port", gnmiDefaultPort, "TCP port for the per-device gNMI dial-in listener, which serves TLS unless -gnmi-tls=false (default: 9339)")
		gnmiDisable = flag.Bool("gnmi-disable", false, "Disable the gNMI subsystem; no device listens on the gNMI port. Default: false (subsystem on, TLS)")
		gnmiTLS     = flag.Bool("gnmi-tls", true, "Serve gNMI dial-in over TLS with the simulator's shared self-signed cert (default: true; clients need --skip-verify). -gnmi-tls=false serves plaintext gRPC instead, for clients that dial without TLS")

		// NETCONF over SSH (IOS XE dialect). Off by default; when enabled,
		// only cisco_catalyst_9500 devices listen.
		netconfEnable = flag.Bool("netconf-enable", false, "Enable the NETCONF subsystem: cisco_catalyst_9500, huawei_ne8000 and 6wind_vrouter over SSH on -netconf-port, juniper_mx10004 over SSH on -netconf-port and over TLS on -netconf-tls-port (default: false)")
		netconfPort   = flag.Int("netconf-port", netconfDefaultPort, "TCP port for the per-device NETCONF over SSH listener (default: 830)")

		// NETCONF over TLS client identity. [global]: one table for the whole fleet.
		netconfTLSPort            = flag.Int("netconf-tls-port", netconfTLSDefaultPort, "[global] TCP port for the per-device NETCONF over TLS listener (default: 6513)")
		netconfTLSClientCA        = flag.String("netconf-tls-client-ca", "", "[global] PEM file with the CA that must have signed NETCONF TLS client certificates; requires -netconf-enable. Also settable via PUT /api/v1/netconf/tls")
		netconfTLSDefUser         = flag.String("netconf-tls-default-username", "", "[global] NETCONF user for a client certificate missing from the identity table (empty = refuse it); requires -netconf-enable")
		netconfTLSIdents          repeatedStringFlag
		netconfAuthorizedKeysFile = flag.String("netconf-authorized-keys", "", "[global] OpenSSH authorized_keys file whose keys log in as simadmin on every NETCONF SSH listener, next to the password (empty = password only)")

		// NETCONF call home. [seed]: applies only to the auto-start batch;
		// REST-created devices opt in with a `netconf_callhome` block.
		yangPushCollector       = flag.String("yang-push-collector", "", "[seed] YANG-Push over UDP-notif collector host:port that auto-started "+ypPublisherTypes()+" devices stream to (empty = off)")
		netconfCallHomeClient   = flag.String("netconf-callhome-client", "", "[seed] NETCONF client host:port that auto-started juniper_mx10004 devices dial (call home over SSH, Junos outbound-ssh framing); requires -netconf-enable (empty = off)")
		netconfCallHomeDeviceID = flag.String("netconf-callhome-device-id", "", "[seed] DEVICE-ID the call-home preamble carries (empty = each device's sysName); requires -netconf-callhome-client")

		// gNMI dial-out (telemetry push) flags. [seed] flags apply ONLY to the
		// auto-start batch; REST-created devices opt in via a per-device
		// `gnmi_dialout` block. Dial-out is independent of dial-in; a device
		// can do either or both. See CLAUDE.md "gNMI dial-out".
		gnmiMode            = flag.String("gnmi-mode", "dial-in", "[seed] gNMI mode for the auto-start batch: dial-in (default; serve gNMI) | dial-out (also push telemetry to -gnmi-dialout-collector)")
		gnmiDialoutColl     = flag.String("gnmi-dialout-collector", "", "[seed] gNMI dial-out collector address (host:port); required when -gnmi-mode=dial-out")
		gnmiDialoutFlavor   = flag.String("gnmi-dialout-flavor", "gnmireverse", "[seed] gNMI dial-out wire flavor: gnmireverse (Arista)")
		gnmiDialoutEncoding = flag.String("gnmi-dialout-encoding", "json_ietf", "[seed] gNMI dial-out value encoding: json_ietf (default) | proto")
		gnmiDialoutMode     = flag.String("gnmi-dialout-sub-mode", "sample", "[seed] gNMI dial-out subscription mode: sample (default) | on-change")
		gnmiDialoutInterval = flag.Duration("gnmi-dialout-interval", 10*time.Second, "[seed] gNMI dial-out SAMPLE cadence (clamped to a 1s floor)")
		gnmiDialoutTLS      = flag.Bool("gnmi-dialout-tls", true, "[seed] Use TLS to the dial-out collector (default true; false = plaintext, Arista -collector_tls=false parity)")
		gnmiDialoutTLSSkip  = flag.Bool("gnmi-dialout-tls-insecure", false, "[seed] Skip dial-out collector certificate verification (dev only)")
		gnmiDialoutTLSCA    = flag.String("gnmi-dialout-tls-ca", "", "[seed] PEM CA bundle file to verify the dial-out collector against (empty = system roots)")
		gnmiDialoutMTLS     = flag.Bool("gnmi-dialout-mtls", false, "[seed] Present the shared TLS certificate as a client cert for mutual TLS to the dial-out collector")

		// DNS service-discovery flags. nl6 acts as a hidden DNS primary; a
		// CoreDNS secondary transfers the zones. Off by default. See CLAUDE.md
		// "DNS service discovery".
		dnsEnable      = flag.Bool("dns-enable", false, "Enable the DNS service-discovery server (hidden primary for a CoreDNS secondary). Default: false")
		dnsDomain      = flag.String("dns-domain", "nl6.local", "Forward DNS zone apex for device names (<device-name>.<domain>)")
		dnsListen      = flag.String("dns-listen", ":5353", "Bind address (host:port) for the DNS server, in the container's default netns (default: :5353)")
		dnsReverseZone = flag.String("dns-reverse-zone", "42.10.in-addr.arpa", "Comma-separated in-addr.arpa reverse zone(s) served authoritatively (default matches the flat 10.42.0.0/16 plane)")
		dnsNotify      = flag.String("dns-notify", "", "Comma-separated secondary NOTIFY targets (host:port, e.g. coredns:53); empty disables NOTIFY")
		dnsDebounce    = flag.Duration("dns-debounce", time.Second, "Quiescence window to coalesce a burst of device changes into one zone update + NOTIFY (default: 1s)")

		// Topology flag. Loads an inter-device LLDP link graph at startup.
		// Validation is syntactic only; device existence / ifIndex
		// ownership resolve lazily at SNMP-serve time, so the file may
		// reference auto-start devices not yet created. See CLAUDE.md
		// "LLDP topology".
		topologyConfig = flag.String("topology-config", "", "Path to a JSON inter-device link graph ({\"links\":[{\"a\":{\"ip\",\"ifindex\"},\"b\":{\"ip\",\"ifindex\"}}]}); enables LLDP topology when set")
		// Off by default: turning it on changes what an existing lab sees
		// (the far end of a downed link goes down too, with its own traps).
		// See link_propagation.go (nl6#1023).
		topologyLinkPropagation = flag.Bool("topology-link-propagation", false, "Take the far end of a topology link down while the near end does not transmit (anything but admin up with link up), with its own ifOperStatus transition, traps and syslog")

		// scenarioPEN forms PEN-dependent load-test run tags (syslog SD-PARAM,
		// SNMP enterprise varbind). 0 = unset → those levers degrade to
		// window + source-IP isolation, recorded in the report's run_tags.
		scenarioPEN = flag.Uint("scenario-pen", 0, "IANA Private Enterprise Number for PEN-dependent scenario run tags (0 = unset; syslog/SNMP levers degrade to window+source-IP)")

		// fidelity keeps the fleet silent (no autonomous flow/trap/syslog/gNMI
		// dial-out push) except during a running load-test scenario window, so
		// the measurement window is clean. Devices still answer polls.
		fidelity = flag.Bool("fidelity", false, "Fidelity mode: keep the fleet silent (no autonomous flow/trap/syslog/gNMI-dial-out push) except during a load-test scenario window")

		// Continuous profiling (nl6#635). OFF by default: with no
		// -profiling-pyroscope and no POST /api/v1/profiling, no profiler
		// runs and /debug/pprof/ answers 503. The address is the one
		// REST-settable value; basic-auth and the tenant are flag-only
		// because GET /api/v1/profiling echoes what REST can set.
		profilingPyroscope   = flag.String("profiling-pyroscope", "", "Pyroscope push URL (http://host:4040). Starts continuous profiling at boot and opens /debug/pprof/; empty = off (togglable at runtime via POST /api/v1/profiling)")
		profilingForceGCFlag = flag.Bool("profiling-force-gc", profilingForceGCDefault, "Force a runtime.GC() before each heap snapshot the profiler uploads when no GC ran in the interval (SDK default). Default set from BenchmarkForcedGCOnFleetHeap; see docs/ops/profiling.md")
		profilingBasicAuth   = flag.String("profiling-pyroscope-basic-auth", "", "HTTP basic auth for the Pyroscope push as user:pass (flag-only: never echoed by the API)")
		profilingTenant      = flag.String("profiling-pyroscope-tenant", "", "Pyroscope tenant ID (X-Scope-OrgID) for the push (flag-only)")
	)

	flag.Var(&netconfTLSIdents, "netconf-tls-client-identity", "[global] Repeatable fingerprint=username entry of the NETCONF TLS client identity table (SHA-256, with or without the 04: prefix); requires -netconf-enable")
	flag.Parse()

	// `-version` prints the baked-in Version and exits before any
	// simulator setup runs (no flag dependencies, no TUN, no netns, no
	// port binds). Lets `./nl6 -version` work without root and
	// without touching system state.
	if *showVersion {
		fmt.Println(Version)
		return
	}

	// Apply interface state scenario
	ifStateConfig = &IfStateConfig{
		Scenario:   *ifScenario,
		FailurePct: *ifFailurePct,
	}

	// Show help if requested
	if *showHelp {
		fmt.Println("nl6 — network device simulator with TUN/TAP support")
		fmt.Println()
		fmt.Println("Usage:")
		fmt.Printf("  %s [options]\n", os.Args[0])
		fmt.Println()
		fmt.Println("Options:")
		flag.PrintDefaults()
		fmt.Println()
		fmt.Println("Network Namespace Isolation:")
		fmt.Println("  By default, devices are created in a dedicated network namespace ('nl6sim')")
		fmt.Println("  to prevent systemd-networkd from consuming excessive CPU/memory with many devices.")
		fmt.Println("  External machines can still access devices via static routes to this host.")
		fmt.Println("  Use -no-namespace to disable this (not recommended for 1000+ devices).")
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Printf("  %s                                                    # Start server only\n", os.Args[0])
		fmt.Printf("  %s -auto-start-ip 192.168.100.1 -auto-count 5       # Auto-create 5 devices\n", os.Args[0])
		fmt.Printf("  %s -auto-start-ip 10.10.10.1 -auto-count 3 -port 9090  # Custom API port\n", os.Args[0])
		fmt.Printf("  %s -auto-start-ip 10.10.10.1 -auto-count 3 -snmp-port 1161  # Non-privileged SNMP port\n", os.Args[0])
		fmt.Printf("  %s -auto-start-ip 192.168.100.1 -auto-count 30000      # 30K devices (uses namespace)\n", os.Args[0])
		fmt.Printf("  %s -auto-start-ip 192.168.100.1 -auto-count 100 -no-namespace  # Disable namespace\n", os.Args[0])
		fmt.Printf("  %s -auto-start-ip 192.168.100.1 -auto-count 2 \\      # SNMPv3 with MD5 auth\n", os.Args[0])
		fmt.Printf("    -snmpv3-engine-id 800000090300AABBCCDD    # noAuthNoPriv / authNoPriv / authPriv (nl6#624)\n")
		fmt.Println()
		return
	}

	// Set the egress-path MTU before anything derives a datagram budget from
	// it. Fails loudly here rather than as silent per-emission errors later.
	//
	// Placed AFTER the -help and -version branches so `-help` still prints
	// usage even when paired with a bad -datagram-mtu. Nothing between those
	// branches and here derives a budget, so the ordering is safe.
	if err := SetLinkMTU(*datagramMTU); err != nil {
		log.Fatalf("Invalid -datagram-mtu: %v", err)
	}

	// Same slot, same reason: the interface-state scenario is applied once
	// per device at engine construction, so an unknown value would otherwise
	// be accepted, echoed by nothing and silently ignored (nl6#692). Fatal
	// here, after -help/-version and before any device exists.
	if err := ifStateConfig.validate(); err != nil {
		log.Fatalf("Invalid interface-state scenario: %v", err)
	}

	// Same slot again: the SET minimum security level is read once per device
	// at construction, so an unknown value would be accepted and ignored — and
	// this one is a SECURITY knob, where accepted-and-ignored means an operator
	// believes writes are restricted while they are not (nl6#690). The write
	// community needs no validation: any string is a legal community, and the
	// empty one means "no v1/v2c write", which is the default.
	setAdmissionSeed, err := newSetAdmission(*snmpWriteCommunity, &SNMPv3Config{SetMinSecurityLevel: *snmpSetMinSecLevel})
	if err != nil {
		log.Fatalf("Invalid -snmp-set-min-security-level: %v", err)
	}
	// State the policy on EVERY boot, because a refused SET is a TIMEOUT at the
	// manager and without this line an operator whose snmpset stopped working
	// has nothing to read that names the cause.
	//
	// It describes the AUTO-START BATCH and says so, because REST-created
	// devices do NOT inherit it: createDevicesHandler builds their admission
	// from the request body alone, which is the same opt-in-explicit contract
	// the export blocks and the scenario fields follow. A line that read as
	// fleet-wide would tell an operator who boots with -snmp-write-community
	// and imports devices over REST that writes are permitted, while every
	// imported device refused them — which is the exact class of mistake this
	// change exists to prevent, arriving by a different door.
	//
	// Described against the v3 FLAGS rather than the batch's config, which is
	// built later in the auto-start goroutine: the UNREACHABLE case is the one
	// worth saying out loud and these flags decide it.
	log.Printf("SNMP write admission (auto-start batch; REST-created devices use the create body, not these flags) — %s",
		setAdmissionSeed.describe(&SNMPv3Config{
			Enabled:      *snmpv3EngineID != "",
			AuthProtocol: parseAuthProtocol(*snmpv3AuthProto),
			PrivProtocol: parsePrivProtocol(*snmpv3PrivProto),
		}))

	// Validate the profiling flags in the same slot, for the same reason:
	// fatal here, before any TUN, namespace or subsystem exists, and after
	// -help / -version so those still work with a bad flag.
	if *profilingPyroscope != "" {
		if err := validateProfilingAddress(*profilingPyroscope); err != nil {
			log.Fatalf("profiling: -profiling-pyroscope %v", err)
		}
		// The SDK would honour this variable over the flag, silently. Fatal
		// ONLY when the flag is set: a process that never profiles must not be
		// stopped by an unrelated tool's environment (a runtime push refuses
		// it at start instead).
		if err := validateProfilingEnvironment(os.LookupEnv); err != nil {
			log.Fatalf("profiling: %v", err)
		}
	}
	// -flow-nbar2 with the default -flow-protocol (netflow9) is the same
	// contradiction the REST validator refuses with a 400, but at startup
	// there is no 400 to return, so it is fatal here: after -help and
	// -version, before any subsystem. A batch that silently ran without
	// NBAR2 would be the accepted-echoed-ignored failure (nl6#445). The
	// precedent is -syslog-framing under udp.
	if err := validateNbar2Seed(*flowNbar2, *flowCollector, *flowProtocol, defaultResourceFile); err != nil {
		log.Fatalf("flow export: %v", err)
	}

	if *profilingBasicAuth != "" || *profilingTenant != "" {
		// Credentials are bound to the flag's address, so without the flag
		// they would be accepted and then withheld from every push forever.
		if *profilingPyroscope == "" {
			log.Fatalf("profiling: -profiling-pyroscope-basic-auth/-profiling-pyroscope-tenant require " +
				"-profiling-pyroscope; they are bound to its address")
		}
	}
	if *profilingBasicAuth != "" {
		user, pass, err := parseProfilingBasicAuth(*profilingBasicAuth)
		if err != nil {
			log.Fatalf("profiling: %v", err)
		}
		profilingBasicAuthUser, profilingBasicAuthPassword = user, pass
	}
	profilingTenantID = *profilingTenant
	profilingForceGC = *profilingForceGCFlag

	log.Printf("simulator %s starting (pid=%d)", Version, os.Getpid())

	// Check if running as root
	if os.Geteuid() != 0 {
		log.Println("WARNING: Not running as root. TUN/TAP interface creation will fail.")
		log.Println("Please run with: sudo ./nl6")
	}

	// Initialize manager with namespace support (unless disabled)
	useNamespace := !*noNamespace
	var managerErr error
	manager, managerErr = NewSimulatorManagerWithOptions(useNamespace,
		WithFlowTickInterval(flowDurations.Tick.Duration()),
		WithFlowTickSync(*flowTickSync))
	if managerErr != nil {
		hint := namespaceFailureHint
		if runtime.GOOS != "linux" {
			hint = namespaceUnsupportedHint
		}
		log.Fatalf("%s\n%s", strings.TrimSpace(managerErr.Error()), hint)
	}
	manager.scenarioPEN = uint32(*scenarioPEN) // 0 = unset (PEN-dependent run tags degrade)
	fidelitySilent.Store(*fidelity)
	// Remember what the flag said, so GET /api/v1/fidelity can report the
	// startup default alongside the value in force. Once the value is mutable
	// the flag is a default rather than a fact, and reporting only the flag
	// would be the nl6#445 defect in a new place.
	fidelityStartupFlag.Store(*fidelity)
	if *fidelity {
		log.Printf("[fidelity] fleet silent — no autonomous push telemetry until a scenario runs (-fidelity)")
	}
	// Record the startup flag (so GET /api/v1/profiling can report the
	// default beside the value in force) and start the push when set. A
	// Pyroscope that is down at boot is logged, not fatal: the address was
	// validated above and the pull surface serves regardless.
	startProfilingFromFlag(*profilingPyroscope)

	// Load the inter-device LLDP topology graph if configured. Syntactic
	// validation failures are fatal; missing devices are NOT (lazy
	// resolution at serve time covers the auto-start goroutine race).
	if *topologyConfig != "" {
		if err := manager.topology.LoadFromFile(*topologyConfig); err != nil {
			log.Fatalf("topology: %v", err)
		}
		log.Printf("topology: loaded %d link(s) from %s", manager.topology.Count(), *topologyConfig)
	}
	// Before any device exists: each device resyncs its links when it is
	// published, so the startup file needs no resync of its own.
	manager.SetLinkPropagation(*topologyLinkPropagation)
	if *topologyLinkPropagation {
		log.Printf("topology: link propagation on: the far end of a link goes down while the near end does not transmit (-topology-link-propagation)")
	}

	// Setup signal handler for graceful shutdown
	setupSignalHandler()

	// Load world cities from CSV file
	if err := loadWorldCities(); err != nil {
		log.Printf("Warning: failed to load world cities: %v", err)
	}

	// Load default resources - look for asr9k first, then fallback to cisco_ios
	if err := loadDefaultResources(manager); err != nil {
		log.Fatalf("%v", err)
	}

	// Configure simulator-wide flow parameters. Per-device fields (collector,
	// protocol, timeouts) live on DeviceFlowConfig; `tick_interval`,
	// `template_interval`, and `source_per_device` remain global per
	// design §D5. Always applied so operators can tune the ticker cadence
	// even when no CLI-seed flow export is configured.
	manager.SetFlowSourcePerDevice(*flowSourcePerDevice)
	manager.SetFlowTemplateInterval(flowDurations.Template.Duration())

	// Build the CLI-seed flow config for the auto-start batch. Phase 3 of
	// per-device-export-config: flags seed auto-start devices only;
	// REST-created devices must opt in via POST /api/v1/devices.
	var flowSeed *DeviceFlowConfig
	if *flowCollector != "" {
		// flag.Uint is platform-width; reject values that would silently
		// truncate in the uint32 narrowing below.
		if *flowSubAgentID > math.MaxUint32 {
			log.Fatalf("flow export: -flow-sub-agent-id must fit in uint32 (max %d), got %d", uint32(math.MaxUint32), *flowSubAgentID)
		}
		flowSeed = &DeviceFlowConfig{
			Collector:       *flowCollector,
			Protocol:        *flowProtocol,
			TickInterval:    jsonDuration(flowDurations.Tick.Duration()),
			ActiveTimeout:   jsonDuration(flowDurations.Active.Duration()),
			InactiveTimeout: jsonDuration(flowDurations.Inactive.Duration()),
			SubAgentID:      uint32(*flowSubAgentID),
			// Protocol compatibility (netflow9/ipfix only) is enforced by
			// the Validate call below — an incompatible seed is a startup fatal.
			OptionsInterfaceTable: *flowOptionIfaceTable,
			// Already validated fatally above (validateNbar2Seed); carried on
			// the same struct both creation paths read, so the per-device
			// capability degradation applies to the batch exactly as to REST.
			Nbar2: *flowNbar2,
		}
		flowSeed.ApplyDefaults()
		if err := flowSeed.Validate(); err != nil {
			log.Fatalf("flow export: invalid -flow-* CLI seed: %v", err)
		}
	}

	// Start the SNMP trap subsystem unconditionally so REST-created
	// devices can opt in to traps even when no CLI seed is provided.
	// Phase 4 of per-device-export-config: simulator-wide knobs
	// (catalog, global cap, per-device-source, scheduler mean interval)
	// live on the manager; per-device knobs (collector, mode, community,
	// interval, inform-*) live on each DeviceTrapConfig.
	trapVersion, err := ParseTrapSNMPVersion(*trapSNMPVersion)
	if err != nil {
		log.Fatalf("trap export: %v", err)
	}
	// RFC 1157 has no acknowledged notification, so this pair is unsatisfiable
	// rather than degradable (nl6#97). Refused here so it fails at startup like
	// every other bad flag pair, not per fire.
	if err := trapVersionModeConflict(trapVersion, *trapMode); err != nil {
		log.Fatalf("trap export: %v", err)
	}
	// STRICT, unlike the -snmpv3-* poll flags: a typo'd protocol here would
	// silently produce a fleet whose notifications no collector can verify
	// (nl6#98). Parsed unconditionally so a -trap-snmpv3-auth typo is reported
	// even when the operator also forgot -trap-snmp-version=v3.
	trapV3AuthProto, err := parseUSMAuthProtocol(*trapV3Auth)
	if err != nil {
		log.Fatalf("trap export: -trap-snmpv3-auth: %v", err)
	}
	trapV3PrivProto, err := parseUSMPrivProtocol(*trapV3Priv)
	if err != nil {
		log.Fatalf("trap export: -trap-snmpv3-priv: %v", err)
	}
	trapV3Settings := TrapV3Config{
		UserName:     *trapV3User,
		AuthProtocol: trapV3AuthProto,
		PrivProtocol: trapV3PrivProto,
		Password:     *trapV3Password,
		PrivPassword: *trapV3PrivPass,
	}
	// A flag that is set and never read is the nl6#445 family. `-trap-snmpv3-*`
	// without `-trap-snmp-version=v3` yields a PLAINTEXT fleet, which is a
	// security surprise rather than a no-op, so it is said out loud.
	//
	// `flag.Visit` reports what the operator actually TYPED, so a community left
	// at its default does not draw a warning under v3 while an explicitly-passed
	// `-trap-community public` does.
	communitySet := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "trap-community" {
			communitySet = true
		}
	})
	warnTrapVersionFlagsIgnored(trapVersion, trapV3Settings, *trapCommunity, communitySet, log.Printf)
	if err := manager.LoadGnmiCatalogs(*gnmiCatalog, trapCatalogResourceDir); err != nil {
		log.Fatalf("gNMI catalog: %v", err)
	}
	if err := manager.StartTrapSubsystem(TrapSubsystemConfig{
		CatalogPath:           *trapCatalog,
		SNMPVersion:           trapVersion,
		SNMPv3:                trapV3Settings,
		GlobalCap:             *trapGlobalCap,
		SourcePerDevice:       *trapSourcePerDevice,
		MeanSchedulerInterval: *trapInterval,
		// Passed explicitly rather than read inside the loader. SetLinkMTU has
		// already applied -datagram-mtu above, so maxTrapPDU is final here.
		PDUBudget: maxTrapPDU,
	}); err != nil {
		log.Fatalf("Failed to initialize trap subsystem: %v", err)
	}

	// Start the flap subsystem unconditionally so REST-created devices
	// can opt in to flap scenarios even when no CLI seed is provided.
	// The CLI flag -if-flap-scenario seeds only the auto-start batch;
	// REST devices default to clean and must opt in via if_flap_scenario.
	// Use ParseIfFlapScenario (case-insensitive + trim) so operators can
	// pass e.g. "Aggressive" without a fatal exit; canonicalises to
	// lowercase before reaching StartFlapSubsystem.
	flapScenarioCanon, err := ParseIfFlapScenario(*ifFlapScenario)
	if err != nil {
		log.Fatalf("flap subsystem: %v", err)
	}
	if *ifFlapGlobalCap < 0 {
		log.Fatalf("flap subsystem: -if-flap-global-cap must be non-negative, got %d", *ifFlapGlobalCap)
	}
	if err := manager.StartFlapSubsystem(FlapSubsystemConfig{
		GlobalCap:       *ifFlapGlobalCap,
		DefaultScenario: flapScenarioCanon,
	}); err != nil {
		log.Fatalf("Failed to initialize flap subsystem: %v", err)
	}

	// Build the CLI-seed trap config for the auto-start batch. Mirrors
	// the flow-seed pattern: flags seed auto-start devices only;
	// REST-created devices must opt in via POST /api/v1/devices.
	var trapSeed *DeviceTrapConfig
	if *trapCollector != "" {
		// Validate trap mode up front so a bad -trap-mode fails startup.
		if _, err := ParseTrapMode(*trapMode); err != nil {
			log.Fatalf("trap export: invalid -trap-mode: %v", err)
		}
		trapSeed = &DeviceTrapConfig{
			Collector:     *trapCollector,
			Mode:          *trapMode,
			Community:     *trapCommunity,
			Interval:      jsonDuration(*trapInterval),
			InformTimeout: jsonDuration(*trapInformTimeout),
			InformRetries: *trapInformRetries,
		}
		trapSeed.ApplyDefaults()
		if err := trapSeed.Validate(); err != nil {
			log.Fatalf("trap export: invalid -trap-* CLI seed: %v", err)
		}
	}

	// Start the UDP syslog subsystem unconditionally so REST-created
	// devices can opt in to syslog even when no CLI seed is provided.
	// Phase 5 of per-device-export-config: simulator-wide knobs
	// (catalog, global cap, per-device-source, scheduler mean interval)
	// live on the manager; per-device knobs (collector, format,
	// interval) live on each DeviceSyslogConfig.
	if err := manager.StartSyslogSubsystem(SyslogSubsystemConfig{
		CatalogPath:           *syslogCatalog,
		GlobalCap:             *syslogGlobalCap,
		SourcePerDevice:       *syslogSourcePerDevice,
		MeanSchedulerInterval: *syslogInterval,
	}); err != nil {
		log.Fatalf("Failed to initialize syslog subsystem: %v", err)
	}

	// Load the NBAR2 application catalogs beside the trap and syslog
	// catalogs, unconditionally, so a REST-created device can opt in with
	// flow.nbar2 without a CLI seed. The payload budget is passed explicitly
	// after SetLinkMTU has run, the trap loader's rule, so the dry render
	// can never silently size against the default MTU. The IPv6 budget is
	// the SMALLER family budget (flowPayloadBudget), so an entry that passes
	// load fits an empty datagram to every collector, not only an IPv4 one.
	if err := manager.StartNbar2Catalogs(Nbar2CatalogConfig{
		CatalogPath:   *nbar2CatalogPath,
		PayloadBudget: maxFlowPayloadIPv6,
	}); err != nil {
		log.Fatalf("Failed to load NBAR2 catalogs: %v", err)
	}

	// Start the gNMI subsystem. Always-on per-device when not disabled
	// (design.md §D2): every device created from this point onward
	// binds a gRPC listener on -gnmi-port, TLS by default and plaintext
	// under -gnmi-tls=false. The opt-out is the subsystem-wide
	// -gnmi-disable flag.
	if err := manager.StartGnmiSubsystem(GnmiSubsystemConfig{
		Port:        *gnmiPort,
		Disabled:    *gnmiDisable,
		TLSDisabled: !*gnmiTLS,
	}); err != nil {
		log.Fatalf("Failed to initialize gNMI subsystem: %v", err)
	}

	netconfTLSID, err := buildNetconfTLSIdentity(*netconfEnable, *netconfTLSClientCA, netconfTLSIdents, *netconfTLSDefUser)
	if err != nil {
		log.Fatalf("netconf: %v", err)
	}
	if *netconfEnable && (netconfTLSID == nil || netconfTLSID.CAPEM == "") {
		log.Printf("NETCONF TLS: no client CA configured, every TLS handshake will be refused until one is set with -netconf-tls-client-ca or PUT /api/v1/netconf/tls")
	}

	var netconfAuthorizedKeys [][]byte
	if *netconfAuthorizedKeysFile != "" {
		if netconfAuthorizedKeys, err = loadNetconfAuthorizedKeys(*netconfAuthorizedKeysFile); err != nil {
			log.Fatalf("-netconf-authorized-keys: %v", err)
		}
	}

	// Start the NETCONF subsystem before any device exists, so every
	// catalyst 9500 created from here on binds -netconf-port.
	if err := manager.StartNetconfSubsystem(NetconfSubsystemConfig{
		Enabled:        *netconfEnable,
		Port:           *netconfPort,
		TLSPort:        *netconfTLSPort,
		TLSIdentity:    netconfTLSID,
		AuthorizedKeys: netconfAuthorizedKeys,
	}); err != nil {
		log.Fatalf("Failed to initialize NETCONF subsystem: %v", err)
	}
	netconfCallHomeSeed, err := netconfCallHomeSeedFromFlags(*netconfCallHomeClient, *netconfCallHomeDeviceID, *netconfEnable, *autoCount)
	if err != nil {
		log.Fatalf("NETCONF call home: %v", err)
	}
	if netconfCallHomeSeed != nil && *autoStartIP == "" {
		log.Println("WARNING: -netconf-callhome-client seeds only the auto-start batch, and -auto-start-ip is empty. No device will call home; use the netconf_callhome block of POST /api/v1/devices.")
	}

	var yangPushSeed *DeviceYangPushConfig
	if *yangPushCollector != "" {
		yangPushSeed = &DeviceYangPushConfig{Collector: *yangPushCollector}
		yangPushSeed.ApplyDefaults()
		if err := yangPushSeed.Validate(); err != nil {
			log.Fatalf("-yang-push-collector: %v", err)
		}
		if !*netconfEnable {
			log.Println("WARNING: -yang-push-collector without -netconf-enable: collectors cannot fetch the YANG library or modules over NETCONF, so schema validation will fail.")
		}
		if *autoStartIP == "" {
			log.Println("WARNING: -yang-push-collector seeds only the auto-start batch, and -auto-start-ip is empty. No device will stream; use the yang_push block of POST /api/v1/devices.")
		}
	}

	// Start the optical SD/SF alarm evaluator unconditionally, before any
	// device exists, so optical devices created later (auto-start batch or
	// REST) are enrolled as they come up. Enrolment happens in the device
	// creation path, not here.
	manager.StartOpticalAlarmSubsystem(context.Background())

	// Start the gNMI dial-out subsystem unconditionally so REST-created
	// devices can opt in even without a CLI seed. Per-device exporters push
	// telemetry to a collector; independent of the dial-in listener.
	if err := manager.StartGnmiDialoutSubsystem(); err != nil {
		log.Fatalf("Failed to initialize gNMI dial-out subsystem: %v", err)
	}
	// YANG-Push likewise, so REST-created huawei_ne8000 devices can opt in.
	if err := manager.StartYangPushSubsystem(); err != nil {
		log.Fatalf("Failed to initialize YANG-Push subsystem: %v", err)
	}

	// Build the CLI-seed dial-out config for the auto-start batch. Mirrors
	// the flow/trap/syslog seed pattern: flags seed auto-start devices only;
	// REST-created devices opt in via POST /api/v1/devices. Enabled only when
	// -gnmi-mode=dial-out.
	var gnmiDialoutSeed *DeviceGnmiDialoutConfig
	switch strings.ToLower(strings.TrimSpace(*gnmiMode)) {
	case "", "dial-in":
		// dial-in only; no seed. The dial-out TLS flags apply to nothing here,
		// so refuse them rather than parsing them into silence — an operator
		// who passes -gnmi-dialout-tls-ca in dial-in mode gets no CA, no
		// warning, and a collector that fails to verify for no visible reason.
		if *gnmiDialoutTLSCA != "" || *gnmiDialoutTLSSkip || *gnmiDialoutMTLS {
			log.Fatalf("gnmi dial-out: -gnmi-dialout-tls-ca / -gnmi-dialout-tls-insecure / " +
				"-gnmi-dialout-mtls require -gnmi-mode=dial-out")
		}
	case "dial-out":
		if *gnmiDialoutColl == "" {
			log.Fatalf("gnmi dial-out: -gnmi-mode=dial-out requires -gnmi-dialout-collector")
		}
		// Read the CA once, here, from a path the OPERATOR named on the
		// command line. The per-device config carries PEM inline so no HTTP
		// request can name a file for the simulator to open.
		var gnmiDialoutCAPEM string
		// Gated on TLS being ON. Reading first meant `-gnmi-dialout-tls=false
		// -gnmi-dialout-tls-ca=/x` opened the file, then failed validation with
		// a message about ca_pem the operator never typed. The syslog seed
		// refuses its flag before reading; match that.
		if *gnmiDialoutTLSCA != "" && !*gnmiDialoutTLS {
			log.Fatalf("gnmi dial-out: -gnmi-dialout-tls-ca requires -gnmi-dialout-tls")
		}
		if *gnmiDialoutTLSCA != "" {
			pem, err := loadTLSCAFile(*gnmiDialoutTLSCA, "-gnmi-dialout-tls-ca")
			if err != nil {
				log.Fatalf("gnmi dial-out: %v", err)
			}
			gnmiDialoutCAPEM = pem
		}
		gnmiDialoutSeed = &DeviceGnmiDialoutConfig{
			Collector:      *gnmiDialoutColl,
			Flavor:         *gnmiDialoutFlavor,
			Encoding:       *gnmiDialoutEncoding,
			Mode:           *gnmiDialoutMode,
			SampleInterval: jsonDuration(*gnmiDialoutInterval),
			TLS: &DialoutTLSConfig{
				Enabled:            *gnmiDialoutTLS,
				InsecureSkipVerify: *gnmiDialoutTLSSkip,
				CAPEM:              gnmiDialoutCAPEM,
				MTLS:               *gnmiDialoutMTLS,
			},
		}
		gnmiDialoutSeed.ApplyDefaults()
		if err := gnmiDialoutSeed.Validate(); err != nil {
			log.Fatalf("gnmi dial-out: invalid -gnmi-dialout-* CLI seed: %v", err)
		}
	default:
		log.Fatalf("gnmi dial-out: invalid -gnmi-mode %q (valid: dial-in, dial-out)", *gnmiMode)
	}

	// Start the DNS service-discovery subsystem (hidden primary). Off unless
	// -dns-enable is set. Validate the domain and reverse zones up front so a
	// misconfiguration fails fast with a clear message rather than silently
	// serving a broken zone.
	if *dnsEnable {
		if err := validateDNSDomain(*dnsDomain); err != nil {
			log.Fatalf("Invalid -dns-domain: %v", err)
		}
		reverseZones := splitCommaList(*dnsReverseZone)
		for _, z := range reverseZones {
			if _, ok := parseReverseZone(z); !ok {
				log.Fatalf("Invalid -dns-reverse-zone %q (expected an in-addr.arpa zone, e.g. 42.10.in-addr.arpa)", z)
			}
		}
		if err := manager.StartDnsSubsystem(DnsSubsystemConfig{
			Enabled:      true,
			Domain:       *dnsDomain,
			ReverseZones: reverseZones,
			Listen:       *dnsListen,
			Secondaries:  splitCommaList(*dnsNotify),
			Debounce:     *dnsDebounce,
		}); err != nil {
			log.Fatalf("Failed to start DNS subsystem: %v", err)
		}
	}

	// Build the CLI-seed syslog config for the auto-start batch. Mirrors
	// the flow-seed and trap-seed patterns. `DeviceSyslogConfig.Validate`
	// canonicalises Format via ParseSyslogFormat, so a malformed
	// -syslog-format surfaces here, as does an unknown -syslog-transport or a
	// -syslog-framing set while the transport is udp (framing is a stream
	// concept, and accepting it silently would be the nl6#445 failure mode:
	// a setting echoed back that nothing reads).
	var syslogSeed *DeviceSyslogConfig
	if *syslogCollector != "" {
		syslogSeed = &DeviceSyslogConfig{
			Collector: *syslogCollector,
			Format:    *syslogFormat,
			Interval:  jsonDuration(*syslogInterval),
			Transport: *syslogTransport,
			Framing:   *syslogFraming,
		}
		if *syslogTransport == string(SyslogTransportTLS) {
			tlsCfg := &SyslogTLSConfig{InsecureSkipVerify: *syslogTLSInsecure}
			if *syslogTLSCA != "" {
				pem, err := loadTLSCAFile(*syslogTLSCA, "-syslog-tls-ca")
				if err != nil {
					log.Fatalf("syslog export: %v", err)
				}
				tlsCfg.CAPEM = pem
			}
			syslogSeed.TLS = tlsCfg
		} else if *syslogTLSCA != "" || *syslogTLSInsecure {
			log.Fatalf("syslog export: -syslog-tls-ca / -syslog-tls-insecure require -syslog-transport=tls")
		}
		syslogSeed.ApplyDefaults()
		if err := syslogSeed.Validate(); err != nil {
			log.Fatalf("syslog export: invalid -syslog-* CLI seed: %v", err)
		}
	}

	// Validate -if-error-scenario for the auto-start batch. Invalid
	// scenarios fail fast so operators don't accidentally run with an
	// unintended default.
	autoStartScenario, err := ParseIfErrorScenario(*ifErrorScenario)
	if err != nil {
		log.Fatalf("if_error_scenario: %v", err)
	}

	// Same fail-fast treatment for the interface load band.
	autoStartLoadScenario, err := ParseIfLoadScenario(*ifLoadScenario)
	if err != nil {
		log.Fatalf("if_load_scenario: %v", err)
	}

	// Same fail-fast treatment for the optical health band.
	autoStartOpticalScenario, err := ParseOpticalScenario(*opticalScenario)
	if err != nil {
		log.Fatalf("optical_scenario: %v", err)
	}

	// Reuse the already-canonicalised flap scenario from StartFlapSubsystem
	// above so we don't double-validate / disagree across two call sites.
	autoStartFlapScenario := flapScenarioCanon

	// Validate auto-creation parameters
	// Fail fast on a bad -auto-start-ip. The batch repeats this check, but it
	// runs in a background goroutine, so a refusal there leaves a healthy
	// process with an empty fleet and one log line an orchestrator never sees.
	// Same predicate as the REST path, so IPv6 is refused here too (nl6#942).
	if *autoStartIP != "" {
		if _, err := parseStartIP(*autoStartIP); err != nil {
			log.Fatalf("-auto-start-ip: %v", err)
		}
	}
	if *autoStartIP != "" && *autoCount <= 0 {
		log.Println("WARNING: -auto-start-ip provided but -auto-count is 0 or negative. No devices will be auto-created.")
	} else if *autoStartIP == "" && *autoCount > 0 {
		log.Println("WARNING: -auto-count provided but -auto-start-ip is empty. No devices will be auto-created.")
	}

	// Setup REST API first
	router := setupRoutes()

	// Start API server in background
	apiPort := ":" + *port
	log.Printf("nl6 — network device simulator starting on port %s", apiPort)
	log.Println()
	log.Println("Web UI:")
	log.Printf("  http://localhost%s/", apiPort)
	log.Printf("  http://localhost%s/ui", apiPort)
	log.Println()

	// Start web server in background. Use http.Server with explicit
	// timeouts (gosec G114) rather than the bare ListenAndServe.
	// POST /api/v1/devices outlasts 30s at fleet scale and re-arms its
	// own deadline after the batch (nl6#746), so this value stays the
	// bound for every other route. It also caps net/http/pprof's
	// seconds=N, which docs/reference/web-api.md states.
	go func() {
		srv := &http.Server{
			Addr:              apiPort,
			Handler:           router,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       120 * time.Second,
		}
		log.Fatal(srv.ListenAndServe())
	}()

	// Give web server a moment to start
	time.Sleep(100 * time.Millisecond)
	log.Printf("Web UI is now available at http://localhost%s/ui", apiPort)
	log.Println()

	// Auto-create devices in background if requested
	if *autoStartIP != "" && *autoCount > 0 {
		go func() {
			log.Printf("Starting background device creation: %d devices from %s/%s", *autoCount, *autoStartIP, *autoNetmask)

			// Create SNMPv3 configuration if engine ID is provided
			var v3Config *SNMPv3Config
			if *snmpv3EngineID != "" {
				authProto := parseAuthProtocol(*snmpv3AuthProto)
				privProto := parsePrivProtocol(*snmpv3PrivProto)

				v3Config = &SNMPv3Config{
					Enabled:      true,
					EngineID:     *snmpv3EngineID,
					Username:     USERNAME, // Use same as SSH
					Password:     PASSWORD, // Use same as SSH
					AuthProtocol: authProto,
					PrivProtocol: privProto,
					PrivPassword: PASSWORD, // Use same password for privacy
				}
				log.Printf("SNMPv3 enabled with engine ID: %s, auth: %s, priv: %s",
					*snmpv3EngineID, *snmpv3AuthProto, *snmpv3PrivProto)
			}

			err := manager.CreateDevices(*autoStartIP, *autoCount, *autoNetmask, "", v3Config, false, "", *snmpPort, &ExportSeed{Flow: flowSeed, Traps: trapSeed, Syslog: syslogSeed, GnmiDialout: gnmiDialoutSeed, NetconfCallHome: netconfCallHomeSeed, YangPush: yangPushSeed, IfErrorScenario: autoStartScenario, IfFlapScenario: autoStartFlapScenario, IfLoadScenario: autoStartLoadScenario, OpticalScenario: autoStartOpticalScenario, SetAdmission: setAdmissionSeed})
			if err != nil {
				log.Printf("Failed to auto-create devices: %v", err)
			} else {
				log.Printf("Successfully auto-created %d devices", *autoCount)
			}
		}()
	}

	// Print API documentation
	log.Println("API Endpoints:")
	log.Println("  POST   /api/v1/devices           - Create devices")
	log.Println("  GET    /api/v1/devices           - List devices")
	log.Println("  GET    /api/v1/devices/export    - Export devices to CSV")
	log.Println("  GET    /api/v1/devices/routes    - Download route configuration script")
	log.Println("  DELETE /api/v1/devices/{id}      - Delete device")
	log.Println("  DELETE /api/v1/devices           - Delete all devices")
	log.Println("  GET    /health                   - Health check")
	log.Println()
	log.Println("Example curl commands:")
	log.Printf(`  curl -X POST http://localhost%s/api/v1/devices -H "Content-Type: application/json" -d '{"start_ip":"192.168.100.1","device_count":3,"netmask":"16"}'`, apiPort)
	log.Println()
	log.Printf(`  curl http://localhost%s/api/v1/devices`, apiPort)
	log.Println()
	log.Printf(`  curl http://localhost%s/api/v1/devices/export -o devices.csv`, apiPort)
	log.Println()
	log.Printf(`  curl http://localhost%s/api/v1/devices/routes -o add_routes.sh`, apiPort)
	log.Println()
	log.Println()
	log.Println("SNMPv3 + SSH Examples:")
	log.Println("  Create devices with SNMPv3 support:")
	log.Printf("    sudo ./nl6 -auto-start-ip 192.168.100.1 -auto-count 2 \\")
	log.Println()
	log.Printf("      -snmpv3-engine-id 800000090300AABBCCDD -snmpv3-auth sha1")
	log.Println()
	log.Println()
	log.Printf("  Or via REST API with SNMPv3:")
	log.Printf(`    curl -X POST http://localhost%s/api/v1/devices \`, apiPort)
	log.Println()
	log.Printf(`      -H "Content-Type: application/json" \`)
	log.Println()
	log.Printf(`      -d '{"start_ip":"192.168.100.1","device_count":1,"netmask":"16",`)
	log.Println()
	log.Printf(`           "snmpv3":{"enabled":true,"engine_id":"800000090300AABBCCDD",`)
	log.Println()
	log.Printf(`           "username":"simadmin","password":"simadmin","auth_protocol":1,"priv_protocol":0}}'`)
	log.Println()
	log.Println()
	log.Println("Connection Examples:")
	log.Println("  SSH (same credentials for all devices):")
	log.Println("    ssh simadmin@<device-ip>")
	log.Println("    Password: simadmin")
	log.Println()
	log.Println("  SNMP v2c (traditional):")
	log.Println("    snmpwalk -v2c -c public <device-ip> 1.3.6.1.2.1.1.1.0")
	log.Println()
	log.Println("  SNMPv3 (when enabled):")
	log.Println("    # SHA-1 auth, no privacy (the default):")
	log.Println("    snmpwalk -v3 -u simadmin -A simadmin -a SHA -l authNoPriv <device-ip> 1.3.6.1.2.1.1.1.0")
	log.Println()
	log.Println("    # SHA-1 auth + AES-128 privacy (-snmpv3-priv aes128):")
	log.Println("    snmpwalk -v3 -u simadmin -A simadmin -X simadmin -a SHA -x AES -l authPriv <device-ip> 1.3.6.1.2.1.1.1.0")
	log.Println()
	log.Println("Additional Tips:")
	log.Println("  - Open the Web UI in your browser for easy management")
	log.Println("  - All devices use same credentials: simadmin/simadmin")
	log.Println("  - SNMPv2c community: public")
	log.Println("  - Check TUN interfaces: ip addr show | grep sim")
	log.Println("  - Test script available: ./test_snmpv3.sh")

	// Keep the main thread alive
	select {}
}

// loadDefaultResources loads the startup default resource set: asr9k, falling
// back to cisco_ios.
//
// The fallback is for an ABSENT asr9k only (nl6#538). A file that exists but
// whose content is invalid is FATAL: substituting the cisco_ios profile there
// would serve every device a device type nobody asked for, which no collector
// can detect, and would bury the one log line that says which file to fix. An
// error that is neither (an unreadable file, a directory that cannot be
// listed) is fatal for the same reason — it is not evidence that the type is
// simply not shipped.
//
// It returns the error rather than calling log.Fatalf itself so the decision
// is reachable from a test; main turns a non-nil return into log.Fatalf.
//
// THE DEFAULT GOES THROUGH THE CACHE (nl6#519). asr9k is loaded with
// LoadSpecificResources under the key "asr9k.json", the same key a REST create
// naming it explicitly uses, and defaultResourceKey records it so a create with
// no resource_file resolves through the cache too. That is what lets
// POST /api/v1/resources/reload cover the profile the whole -auto-start-ip
// fleet serves from. Only the ABSENT arm stays outside the cache: when neither
// resources/asr9k/ nor resources/asr9k.json exists, LoadResources synthesises
// the compiled-in default file and publishes sm.deviceResources directly, and
// the cisco_ios arm behind it is reached only when that write fails.
func loadDefaultResources(sm *SimulatorManager) error {
	res, err := sm.LoadSpecificResources(defaultResourceFile)
	if err == nil {
		sm.deviceResources = res
		sm.defaultResourceKey = defaultResourceFile
		return nil
	}
	if !errors.Is(err, errResourceNotFound) {
		return fmt.Errorf("failed to load ASR9K resources: %w", err)
	}

	// Absent: synthesise the compiled-in default. LoadResources' single-file
	// arm writes resources/asr9k.json and publishes sm.deviceResources; it
	// caches nothing, and defaultResourceKey stays empty so creates read
	// sm.deviceResources directly.
	err = sm.LoadResources("resources/" + defaultResourceFile)
	if err == nil {
		return nil
	}
	if !errors.Is(err, errResourceNotFound) {
		return fmt.Errorf("failed to load ASR9K resources: %w", err)
	}
	log.Printf("Failed to load ASR9K resources: %v", err)
	log.Println("Trying to load default Cisco IOS resources...")
	res, err = sm.LoadSpecificResources(fallbackResourceFile)
	if err != nil {
		return fmt.Errorf("failed to load any resources: %w", err)
	}
	sm.deviceResources = res
	sm.defaultResourceKey = fallbackResourceFile
	return nil
}

// defaultResourceFile is the cache key of the startup default profile, and
// fallbackResourceFile the one tried when it is absent and cannot be
// synthesised. Both are keys in the LoadSpecificResources spelling.
const (
	defaultResourceFile  = "asr9k.json"
	fallbackResourceFile = "cisco_ios.json"
)
