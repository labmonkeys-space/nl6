//go:build linux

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
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// Network namespace name for all simulated devices
	NETNS_NAME = "nl6sim"
	// Veth pair names for host-namespace connectivity
	VETH_HOST = "veth-sim-host"
	VETH_NS   = "veth-sim-ns"
	// Bridge IP for host side (gateway for namespace)
	VETH_HOST_IP = "10.254.0.1"
	// Namespace side IP
	VETH_NS_IP = "10.254.0.2"
	// Network mask for veth pair
	VETH_NETMASK = "30"
	// iptables comment on the FORWARD ACCEPT rule. It marks the rule as nl6's
	// own, so that only its own copies are deleted.
	FORWARD_RULE_COMMENT = "nl6"
)

// netnsDir is where iproute2 keeps named namespaces. A variable so a test can
// point it at a scratch directory.
var netnsDir = "/var/run/netns"

// runCommand runs one ip or iptables command of namespace setup and teardown.
// A variable so a test can record the commands and fail one of them.
var runCommand = func(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).CombinedOutput()
}

// NetNamespace manages the network namespace for simulated devices
type NetNamespace struct {
	Name      string
	NsFd      int  // File descriptor to the namespace
	OrigNsFd  int  // Original namespace fd to return to
	Active    bool // Whether namespace is active
	VethSetup bool // Whether veth pair is configured
	// UntaggedForwardRule is set when setup inserted the untagged fallback
	// rule, so Close removes that one copy.
	UntaggedForwardRule bool
}

// CreateNetNamespace creates and configures the nl6sim network namespace
func CreateNetNamespace() (*NetNamespace, error) {
	ns := &NetNamespace{
		Name:     NETNS_NAME,
		NsFd:     -1,
		OrigNsFd: -1,
	}

	log.Printf("Creating network namespace '%s' for device isolation...", NETNS_NAME)
	startTime := time.Now()

	// Check if namespace already exists and clean it up. A leftover that
	// cannot be removed is returned as the cause: the add below would only
	// fail with "File exists".
	if namespaceExists(NETNS_NAME) {
		log.Printf("Network namespace '%s' already exists, cleaning up...", NETNS_NAME)
		if err := deleteNetNamespace(NETNS_NAME); err != nil {
			return nil, fmt.Errorf("remove leftover namespace: %w", err)
		}
	}

	// Create the network namespace
	if output, err := runCommand("ip", "netns", "add", NETNS_NAME); err != nil {
		return nil, fmt.Errorf("failed to create namespace: %v, output: %s", err, string(output))
	}

	// Open the namespace file descriptor for later use
	nsPath := fmt.Sprintf("%s/%s", netnsDir, NETNS_NAME)
	fd, err := syscall.Open(nsPath, syscall.O_RDONLY, 0)
	if err != nil {
		// Best-effort cleanup; the open error is what we surface.
		_ = deleteNetNamespace(NETNS_NAME)
		return nil, fmt.Errorf("failed to open namespace fd: %v", err)
	}
	ns.NsFd = fd
	ns.Active = true

	// Bring up loopback inside namespace
	if err := ns.execInNs("ip", "link", "set", "lo", "up"); err != nil {
		log.Printf("Warning: failed to bring up loopback: %v", err)
	}

	// Setup veth pair for connectivity. Without it the collector address
	// VETH_HOST_IP does not exist and every export from the namespace is lost,
	// so a failure here is fatal like a failed namespace. Close only removes
	// the veth once VethSetup is set, so a half-built pair is deleted first.
	if err := ns.setupVethPair(); err != nil {
		_, _ = runCommand("ip", "link", "delete", VETH_HOST)
		_ = ns.Close()
		return nil, fmt.Errorf("set up veth pair: %w", err)
	}
	ns.VethSetup = true

	// Enable IP forwarding so remote machines can reach devices in the namespace
	enableIPForwarding()

	elapsed := time.Since(startTime)
	log.Printf("Network namespace '%s' created in %v", NETNS_NAME, elapsed)

	return ns, nil
}

// setupVethPair creates a veth pair connecting host to namespace
func (ns *NetNamespace) setupVethPair() error {
	// Delete existing veth if present
	_, _ = runCommand("ip", "link", "delete", VETH_HOST)

	// Create veth pair
	if output, err := runCommand("ip", "link", "add", VETH_HOST, "type", "veth", "peer", "name", VETH_NS); err != nil {
		return fmt.Errorf("failed to create veth pair: %v, output: %s", err, string(output))
	}

	// Move one end to namespace
	if output, err := runCommand("ip", "link", "set", VETH_NS, "netns", NETNS_NAME); err != nil {
		_, _ = runCommand("ip", "link", "delete", VETH_HOST)
		return fmt.Errorf("failed to move veth to namespace: %v, output: %s", err, string(output))
	}

	// Configure host side
	if output, err := runCommand("ip", "addr", "add", fmt.Sprintf("%s/%s", VETH_HOST_IP, VETH_NETMASK), "dev", VETH_HOST); err != nil {
		return fmt.Errorf("failed to configure host veth IP: %v, output: %s", err, string(output))
	}

	if output, err := runCommand("ip", "link", "set", VETH_HOST, "up"); err != nil {
		return fmt.Errorf("failed to bring up host veth: %v, output: %s", err, string(output))
	}

	// Configure namespace side
	if err := ns.execInNs("ip", "addr", "add", fmt.Sprintf("%s/%s", VETH_NS_IP, VETH_NETMASK), "dev", VETH_NS); err != nil {
		return fmt.Errorf("failed to configure ns veth IP: %v", err)
	}

	if err := ns.execInNs("ip", "link", "set", VETH_NS, "up"); err != nil {
		return fmt.Errorf("failed to bring up ns veth: %v", err)
	}

	// Set default route in namespace to go through veth. Without it nothing
	// leaves the namespace for an off-host collector, so this is fatal like
	// the steps above.
	if err := ns.execInNs("ip", "route", "add", "default", "via", VETH_HOST_IP); err != nil {
		return fmt.Errorf("failed to add default route in namespace: %v", err)
	}

	// Allow forwarding of traffic originating in the namespace. Hosts with
	// Docker installed (common) default the FORWARD chain policy to drop, so
	// the kernel silently drops packets leaving the ns on their way to any
	// non-local destination — notably the flow collector when per-device
	// source IP mode is enabled. The rule is harmless on ACCEPT-policy hosts.
	ns.addForwardAcceptRule()

	log.Printf("Veth pair configured: %s (%s) <-> %s (%s)", VETH_HOST, VETH_HOST_IP, VETH_NS, VETH_NS_IP)

	return nil
}

// forwardAcceptRule is the FORWARD ACCEPT rule without its chain: traffic
// arriving on the host side of the veth pair, tagged with FORWARD_RULE_COMMENT.
var forwardAcceptRule = []string{"-i", VETH_HOST, "-m", "comment", "--comment", FORWARD_RULE_COMMENT, "-j", "ACCEPT"}

// untaggedForwardAcceptRule is the fallback for hosts where the comment match
// cannot be loaded, for example legacy iptables in a rootless container.
var untaggedForwardAcceptRule = []string{"-i", VETH_HOST, "-j", "ACCEPT"}

// iptablesWait makes iptables wait up to 5 seconds for the xtables lock. Without
// it a call fails at once while Docker or kube-proxy holds the lock, and the
// delete loop would read that failure as "no copy left".
var iptablesWait = []string{"-w", "5"}

// iptables exit statuses, measured with iptables 1.8.13: -C and -D exit 1 when
// no rule matches on both backends. A match library that cannot be loaded,
// such as a missing comment match, exits 2. Exit 4 is a resource problem: on
// legacy a lock still busy after -w, and on nf_tables a match the kernel lacks.
// iptables-nft never takes the xtables lock.
const (
	iptablesNoMatch          = 1
	iptablesMatchUnavailable = 2
	iptablesResourceProblem  = 4
)

// xtablesLockBusyMessage starts the line legacy iptables prints when the lock
// stays busy, with or without -w. It tells a busy lock from the other causes of
// exit 4.
const xtablesLockBusyMessage = "Another app is currently holding the xtables lock"

// iptablesExitStatus returns the exit status of a failed iptables run, or -1
// when iptables did not run to an exit, for example when it is not installed.
func iptablesExitStatus(err error) int {
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

// iptablesLockBusy reports whether a failed iptables run gave up on the xtables
// lock.
func iptablesLockBusy(err error, output []byte) bool {
	return iptablesExitStatus(err) == iptablesResourceProblem &&
		strings.Contains(string(output), xtablesLockBusyMessage)
}

// maxForwardRuleDeletes bounds the delete loop. An iptables that reports
// success without deleting anything would otherwise hang start and stop.
const maxForwardRuleDeletes = 100

// addForwardAcceptRule inserts the tagged FORWARD ACCEPT rule. It first removes
// the copies an unclean exit left behind, so the chain holds one tagged copy.
// The exception is a busy lock that ends the delete loop but frees up before the
// insert: the chain then holds a second copy until the next stop or start.
// Best-effort: logs on failure but does not abort veth setup, since many
// deployments don't need the rule (no forwarded egress from the ns).
func (ns *NetNamespace) addForwardAcceptRule() {
	ns.deleteTaggedForwardRules()
	args := slices.Concat(iptablesWait, []string{"-I", "FORWARD", "1"}, forwardAcceptRule)
	output, err := runCommand("iptables", args...)
	if err == nil {
		log.Printf("Installed FORWARD ACCEPT rule for %s (enables per-device egress from namespace)", VETH_HOST)
		return
	}
	switch {
	case iptablesExitStatus(err) == -1:
		// An untagged insert cannot succeed either.
		log.Printf("Warning: failed to install FORWARD ACCEPT rule for %s (iptables missing?): %v", VETH_HOST, err)
		return
	case iptablesLockBusy(err, output):
		// The comment match is not the problem, so an untagged rule would
		// only be a copy that the next start cannot delete.
		log.Printf("Warning: failed to install FORWARD ACCEPT rule for %s (xtables lock busy): %v, output: %s",
			VETH_HOST, err, string(output))
		return
	}
	log.Printf("Warning: failed to install tagged FORWARD ACCEPT rule for %s (comment match missing?): %v, output: %s",
		VETH_HOST, err, string(output))
	ns.addUntaggedForwardAcceptRule()
}

// addUntaggedForwardAcceptRule inserts the rule without the tag, but only when
// no untagged copy exists yet. The check keeps the chain at one untagged copy across
// restarts, because nl6 cannot tell its own untagged rule from an operator's.
func (ns *NetNamespace) addUntaggedForwardAcceptRule() {
	check := slices.Concat(iptablesWait, []string{"-C", "FORWARD"}, untaggedForwardAcceptRule)
	output, err := runCommand("iptables", check...)
	if err == nil {
		log.Printf("Untagged FORWARD ACCEPT rule for %s already present; leaving it in place", VETH_HOST)
		return
	}
	if iptablesExitStatus(err) != iptablesNoMatch {
		// Only "no match" proves the rule is absent. Inserting on any other
		// failure, such as a busy lock, could add a second copy.
		log.Printf("Warning: cannot check for an untagged FORWARD ACCEPT rule for %s, not installing one: %v, output: %s",
			VETH_HOST, err, string(output))
		return
	}
	args := slices.Concat(iptablesWait, []string{"-I", "FORWARD", "1"}, untaggedForwardAcceptRule)
	if output, err := runCommand("iptables", args...); err != nil {
		log.Printf("Warning: failed to install untagged FORWARD ACCEPT rule for %s: %v, output: %s",
			VETH_HOST, err, string(output))
		return
	}
	ns.UntaggedForwardRule = true
	log.Printf("Installed untagged FORWARD ACCEPT rule for %s (comment match unavailable)", VETH_HOST)
}

// deleteTaggedForwardRules deletes every tagged copy of the FORWARD ACCEPT rule,
// until iptables reports that none is left. Safe to call when the rule is
// absent. Any other failure, such as a busy lock, ends the loop with a warning,
// because copies may be left. A rule without the tag is never touched: it may be one an operator
// added.
func (ns *NetNamespace) deleteTaggedForwardRules() {
	args := slices.Concat(iptablesWait, []string{"-D", "FORWARD"}, forwardAcceptRule)
	for range maxForwardRuleDeletes {
		output, err := runCommand("iptables", args...)
		if err == nil {
			continue
		}
		switch iptablesExitStatus(err) {
		case iptablesNoMatch:
		case -1:
			log.Printf("Warning: cannot delete tagged FORWARD ACCEPT rules for %s (iptables missing?): %v", VETH_HOST, err)
		case iptablesMatchUnavailable:
			// No run can add a tagged copy here. One is left only if an
			// earlier run had the comment match.
			log.Printf("Warning: cannot delete tagged FORWARD ACCEPT rules for %s (comment match missing?): %v, output: %s",
				VETH_HOST, err, string(output))
		default:
			log.Printf("Warning: failed to delete tagged FORWARD ACCEPT rules for %s, copies may be left: %v, output: %s",
				VETH_HOST, err, string(output))
		}
		return
	}
	log.Printf("Warning: stopped deleting FORWARD ACCEPT rules for %s after %d deletes; iptables still reports a match",
		VETH_HOST, maxForwardRuleDeletes)
}

// AddRouteToNamespace adds a route on the host to reach IPs inside the namespace
func (ns *NetNamespace) AddRouteToNamespace(network string, netmask string) error {
	// Add route: traffic to the simulated network goes through the namespace veth
	cidr := fmt.Sprintf("%s/%s", network, netmask)
	cmd := exec.Command("ip", "route", "add", cidr, "via", VETH_NS_IP)
	output, err := cmd.CombinedOutput()
	if err != nil {
		// Check if route already exists
		if strings.Contains(string(output), "File exists") {
			return nil // Route already exists, that's fine
		}
		return fmt.Errorf("failed to add route to %s: %v, output: %s", cidr, err, string(output))
	}
	log.Printf("Added host route: %s via %s", cidr, VETH_NS_IP)
	return nil
}

// execInNs executes a command inside the network namespace
func (ns *NetNamespace) execInNs(name string, args ...string) error {
	fullArgs := append([]string{"netns", "exec", ns.Name, name}, args...)
	output, err := runCommand("ip", fullArgs...)
	if err != nil {
		return fmt.Errorf("command failed: %v, output: %s", err, string(output))
	}
	return nil
}

// ExecInNsOutput executes a command inside the namespace and returns output
func (ns *NetNamespace) ExecInNsOutput(name string, args ...string) ([]byte, error) {
	fullArgs := append([]string{"netns", "exec", ns.Name, name}, args...)
	cmd := exec.Command("ip", fullArgs...)
	return cmd.CombinedOutput()
}

// openThreadNetns opens the network namespace of the calling thread, for a
// switch to come back to. The caller holds runtime.LockOSThread.
//
// It is not /proc/self/ns/net, which is the namespace of the MAIN thread. A
// dial can hold the main thread in the device namespace for seconds, and a
// thread that takes that for its own is left there.
func openThreadNetns() (int, error) {
	return syscall.Open("/proc/thread-self/ns/net", syscall.O_RDONLY, 0)
}

// EnterNamespace switches the current goroutine to the network namespace
// IMPORTANT: Must call LeaveNamespace() when done, and goroutine must be locked to OS thread
func (ns *NetNamespace) EnterNamespace() error {
	if ns.NsFd < 0 {
		return fmt.Errorf("namespace not initialized")
	}

	// Lock goroutine to OS thread - required for namespace operations
	runtime.LockOSThread()

	// Save original namespace
	origFd, err := openThreadNetns()
	if err != nil {
		runtime.UnlockOSThread()
		return fmt.Errorf("failed to open original namespace: %v", err)
	}
	ns.OrigNsFd = origFd

	// Switch to the new namespace
	if err := unix.Setns(ns.NsFd, syscall.CLONE_NEWNET); err != nil {
		syscall.Close(origFd)
		ns.OrigNsFd = -1
		runtime.UnlockOSThread()
		return fmt.Errorf("failed to enter namespace: %v", err)
	}

	return nil
}

// LeaveNamespace returns to the original network namespace
func (ns *NetNamespace) LeaveNamespace() error {
	if ns.OrigNsFd < 0 {
		runtime.UnlockOSThread()
		return nil
	}

	// Switch back to original namespace
	err := unix.Setns(ns.OrigNsFd, syscall.CLONE_NEWNET)
	syscall.Close(ns.OrigNsFd)
	ns.OrigNsFd = -1

	// Unlock from OS thread
	runtime.UnlockOSThread()

	if err != nil {
		return fmt.Errorf("failed to leave namespace: %v", err)
	}
	return nil
}

// Close cleans up the network namespace
func (ns *NetNamespace) Close() error {
	if !ns.Active {
		return nil
	}

	log.Printf("Cleaning up network namespace '%s'...", ns.Name)

	// Close namespace fd
	if ns.NsFd >= 0 {
		syscall.Close(ns.NsFd)
		ns.NsFd = -1
	}

	// Delete veth pair (deleting one end deletes both)
	if ns.VethSetup {
		ns.deleteTaggedForwardRules()
		if ns.UntaggedForwardRule {
			_, _ = runCommand("iptables", slices.Concat(iptablesWait, []string{"-D", "FORWARD"}, untaggedForwardAcceptRule)...)
			ns.UntaggedForwardRule = false
		}
		_, _ = runCommand("ip", "link", "delete", VETH_HOST)
		ns.VethSetup = false
	}

	// Delete the namespace
	if err := deleteNetNamespace(ns.Name); err != nil {
		return err
	}

	ns.Active = false
	log.Printf("Network namespace '%s' cleaned up", ns.Name)
	return nil
}

// namespaceExists checks if a network namespace exists
func namespaceExists(name string) bool {
	nsPath := fmt.Sprintf("%s/%s", netnsDir, name)
	_, err := os.Stat(nsPath)
	return err == nil
}

// deleteNetNamespace deletes a network namespace
func deleteNetNamespace(name string) error {
	output, err := runCommand("ip", "netns", "delete", name)
	if err != nil {
		// Namespace might already be gone
		if strings.Contains(string(output), "No such file") {
			return nil
		}
		return fmt.Errorf("failed to delete namespace: %v, output: %s", err, string(output))
	}
	return nil
}

// ListNamespaceInterfaces lists all interfaces in the namespace
func (ns *NetNamespace) ListNamespaceInterfaces() ([]string, error) {
	output, err := ns.ExecInNsOutput("ip", "-o", "link", "show")
	if err != nil {
		return nil, err
	}

	var interfaces []string
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		if line == "" {
			continue
		}
		// Format: "1: lo: <LOOPBACK,UP,LOWER_UP> ..."
		parts := strings.SplitN(line, ":", 3)
		if len(parts) >= 2 {
			ifName := strings.TrimSpace(parts[1])
			interfaces = append(interfaces, ifName)
		}
	}
	return interfaces, nil
}

// AddRouteForDevices adds host routes to reach simulated device IPs through the namespace
// This is called automatically when devices are created to ensure external reachability
func (ns *NetNamespace) AddRouteForDevices(startIP string, count int, netmask string) error {
	if !ns.VethSetup {
		return fmt.Errorf("veth not configured, cannot add routes")
	}

	// Calculate the network ranges that need routes
	// For simplicity, we add routes for each /24 subnet that contains devices
	networks := calculateNetworkRanges(startIP, count, netmask)

	for _, network := range networks {
		if err := ns.addHostRoute(network); err != nil {
			log.Printf("Warning: failed to add route for %s: %v", network, err)
		}
	}

	return nil
}

// addHostRoute adds a single route on the host to reach a network through the namespace
func (ns *NetNamespace) addHostRoute(cidr string) error {
	cmd := exec.Command("ip", "route", "replace", cidr, "via", VETH_NS_IP)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to add route: %v, output: %s", err, string(output))
	}
	return nil
}

// calculateNetworkRanges determines which network ranges need routes based on device IPs
func calculateNetworkRanges(startIP string, count int, netmask string) []string {
	ip := net.ParseIP(startIP)
	if ip == nil {
		return nil
	}
	ip = ip.To4()
	if ip == nil {
		return nil
	}

	// Track unique networks at the batch's prefix (a single /16 for the flat
	// management plane). Walk the device IPs with the shared nextHost rule so the
	// span matches what the device creator actually assigns. See ipalloc.go.
	prefix := parsePrefix(netmask)
	networks := make(map[string]bool)
	currentIP := make(net.IP, 4)
	copy(currentIP, ip)

	for i := 0; i < count; i++ {
		networks[networkCIDR(currentIP, prefix)] = true
		currentIP = nextHost(currentIP, prefix)
	}

	// Convert map to slice
	result := make([]string, 0, len(networks))
	for network := range networks {
		result = append(result, network)
	}

	return result
}

// enableIPForwarding enables IPv4 forwarding and configures the host
// so remote machines can reach devices inside the namespace
func enableIPForwarding() {
	// Enable IP forwarding
	cmd := exec.Command("sysctl", "-w", "net.ipv4.ip_forward=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		log.Printf("Warning: failed to enable IP forwarding: %v, output: %s", err, string(output))
	} else {
		log.Printf("IP forwarding enabled")
	}

	// Disable reverse path filtering on the veth interface and all
	// so the kernel doesn't drop response packets from the namespace
	for _, iface := range []string{"all", VETH_HOST} {
		cmd = exec.Command("sysctl", "-w", fmt.Sprintf("net.ipv4.conf.%s.rp_filter=0", iface))
		if output, err := cmd.CombinedOutput(); err != nil {
			log.Printf("Warning: failed to disable rp_filter on %s: %v, output: %s", iface, err, string(output))
		}
	}

	// Allow forwarding on the veth interface
	cmd = exec.Command("sysctl", "-w", fmt.Sprintf("net.ipv4.conf.%s.forwarding=1", VETH_HOST))
	if output, err := cmd.CombinedOutput(); err != nil {
		log.Printf("Warning: failed to enable forwarding on %s: %v, output: %s", VETH_HOST, err, string(output))
	}
}

// RemoveRouteForDevices removes host routes when devices are deleted
func (ns *NetNamespace) RemoveRouteForDevices(startIP string, count int, netmask string) {
	networks := calculateNetworkRanges(startIP, count, netmask)
	for _, network := range networks {
		cmd := exec.Command("ip", "route", "delete", network)
		cmd.Run() // Ignore errors
	}
}

// ListenUDPInNamespace creates a UDP listener inside the network namespace.
// The returned *net.UDPConn remains valid in the host namespace because
// file descriptors survive namespace switches.
func (ns *NetNamespace) ListenUDPInNamespace(addr *net.UDPAddr) (*net.UDPConn, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Save original namespace
	origFd, err := openThreadNetns()
	if err != nil {
		return nil, fmt.Errorf("failed to save original namespace: %v", err)
	}
	defer syscall.Close(origFd)

	// Enter namespace
	if err := unix.Setns(ns.NsFd, syscall.CLONE_NEWNET); err != nil {
		return nil, fmt.Errorf("failed to enter namespace: %v", err)
	}

	// Create listener inside namespace
	conn, listenErr := net.ListenUDP("udp", addr)

	// Return to original namespace (must happen regardless)
	if err := unix.Setns(origFd, syscall.CLONE_NEWNET); err != nil {
		if conn != nil {
			conn.Close()
		}
		return nil, fmt.Errorf("failed to return to original namespace: %v", err)
	}

	// Shrink kernel socket buffers — callers (e.g. SNMP server) may further
	// override this, but set a sane default here so no UDP socket in the
	// namespace inherits the system-wide rmem_default (often 4MB).
	if conn != nil {
		conn.SetReadBuffer(snmpSocketBufSize)
		conn.SetWriteBuffer(snmpSocketBufSize)
	}

	return conn, listenErr
}

// tcpListenSocketBufSize is the kernel socket buffer size for TCP listeners.
// SSH/API sessions are interactive with small payloads; 32KB is sufficient.
// Without this, each listener inherits net.core.rmem_default (often 4MB),
// and 35K listeners × 4MB = 140GB of potential kernel buffer memory.
const tcpListenSocketBufSize = 32768

// ListenTCPInNamespace creates a TCP listener inside the network namespace.
// The returned net.Listener remains valid in the host namespace.
func (ns *NetNamespace) ListenTCPInNamespace(network, address string) (net.Listener, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Save original namespace
	origFd, err := openThreadNetns()
	if err != nil {
		return nil, fmt.Errorf("failed to save original namespace: %v", err)
	}
	defer syscall.Close(origFd)

	// Enter namespace — use ListenConfig with Control to set socket buffer
	// sizes before the socket enters the listen state
	lc := net.ListenConfig{
		Control: setSocketBufferSize,
	}
	if err := unix.Setns(ns.NsFd, syscall.CLONE_NEWNET); err != nil {
		return nil, fmt.Errorf("failed to enter namespace: %v", err)
	}

	// Create listener inside namespace with reduced buffer sizes
	listener, listenErr := lc.Listen(context.Background(), network, address)

	// Return to original namespace (must happen regardless)
	if err := unix.Setns(origFd, syscall.CLONE_NEWNET); err != nil {
		if listener != nil {
			listener.Close()
		}
		return nil, fmt.Errorf("failed to return to original namespace: %v", err)
	}

	return listener, listenErr
}

// DialContextInNamespace dials a TCP connection from inside the network
// namespace, so the outbound connection's source IP is chosen from the
// namespace's routing table. When localAddr is non-nil it pins the source
// address (used by gNMI dial-out to make src IP = device IP). The returned
// net.Conn remains valid in the host namespace because the socket fd
// survives the namespace switch — same principle as ListenUDPInNamespace.
//
// Used as the transport dialer for the per-device gNMI dial-out gRPC
// client; gRPC invokes it on its own goroutine, so LockOSThread here is
// self-contained and safe.
func (ns *NetNamespace) DialContextInNamespace(ctx context.Context, network, address string, localAddr net.Addr) (net.Conn, error) {
	// Resolve the collector in the HOST netns BEFORE entering the sim netns:
	// the sim netns has no resolver / no return path for DNS, so an in-ns
	// lookup would hang. Resolving per-dial (not pinned at attach) also means
	// DNS failover is picked up on every reconnect. The gRPC target stays the
	// hostname (only the socket connects to the resolved IP), so TLS
	// ServerName verification still uses the hostname. The lookup is
	// ctx-bounded so a slow resolver can't hold a dial slot indefinitely; an
	// IP literal short-circuits without a DNS query.
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("split %q: %w", address, err)
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", host, err)
	}
	// Pick the first IPv4 address — NOT ips[0]. RFC 6724 ordering puts AAAA
	// records first on dual-stack hosts, but the sim netns is IPv4-only and
	// the caller pins an IPv4 LocalAddr, so a v6 pick would fail every dial
	// ("mismatched local address type" / no v6 route) forever.
	var v4 net.IP
	for _, ia := range ips {
		if ip4 := ia.IP.To4(); ip4 != nil {
			v4 = ip4
			break
		}
	}
	if v4 == nil {
		return nil, fmt.Errorf("resolve %q: no IPv4 address among %d records (sim netns is IPv4-only)", host, len(ips))
	}
	dialAddr := net.JoinHostPort(v4.String(), port)

	runtime.LockOSThread()

	origFd, err := openThreadNetns()
	if err != nil {
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("failed to save original namespace: %v", err)
	}
	defer syscall.Close(origFd)

	if err := unix.Setns(ns.NsFd, syscall.CLONE_NEWNET); err != nil {
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("failed to enter namespace: %v", err)
	}

	d := net.Dialer{LocalAddr: localAddr}
	conn, dialErr := d.DialContext(ctx, network, dialAddr)

	// Return to the original namespace. If the restore fails, the thread is
	// still bound to the sim netns — do NOT UnlockOSThread (that would return
	// a tainted thread to the scheduler, where it would run unrelated
	// goroutines in the wrong namespace). Leaving it locked lets the runtime
	// retire the thread when this (transient dialer) goroutine exits.
	if err := unix.Setns(origFd, syscall.CLONE_NEWNET); err != nil {
		if conn != nil {
			conn.Close()
		}
		return nil, fmt.Errorf("failed to return to original namespace: %v", err)
	}

	runtime.UnlockOSThread()
	return conn, dialErr
}

// setSocketBufferSize is a Control function for net.ListenConfig that reduces
// kernel send/receive buffers on TCP listener sockets before they start listening.
func setSocketBufferSize(network, address string, c syscall.RawConn) error {
	return c.Control(func(fd uintptr) {
		syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, tcpListenSocketBufSize)
		syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF, tcpListenSocketBufSize)
	})
}
