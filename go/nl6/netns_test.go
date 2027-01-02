//go:build linux

/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

// Linux only because netns.go is. The tests replace the ip and iptables
// commands, so they need neither root nor a real namespace. The one exception runs itself
// in a user namespace of its own.

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// exitStatus is a failed run with an exit status, as *exec.ExitError reports
// it, so the code under test can tell "no match" from a busy lock.
type exitStatus int

func (e exitStatus) Error() string { return "exit status " + strconv.Itoa(int(e)) }
func (e exitStatus) ExitCode() int { return int(e) }

// fakeNetnsCommands points namespace setup at a scratch directory and replaces
// its commands. `ip netns add` and `ip netns delete` create and remove the
// namespace file, and a command that starts with failOn fails. Every
// `iptables -D` fails, as on a host where no rule matches, so a delete loop
// ends. It returns the commands in the order they ran.
func fakeNetnsCommands(t *testing.T, failOn string) *[]string {
	t.Helper()
	originalDir, originalRun := netnsDir, runCommand
	t.Cleanup(func() { netnsDir, runCommand = originalDir, originalRun })

	netnsDir = t.TempDir()
	nsFile := filepath.Join(netnsDir, NETNS_NAME)
	var ran []string
	runCommand = func(name string, args ...string) ([]byte, error) {
		command := name + " " + strings.Join(args, " ")
		ran = append(ran, command)
		if strings.HasPrefix(command, failOn) {
			return []byte("refused"), exitStatus(1)
		}
		if strings.HasPrefix(command, "iptables -w 5 -D ") {
			return []byte("iptables: Bad rule (does a matching rule exist in that chain?)."), exitStatus(iptablesNoMatch)
		}
		switch command {
		case "ip netns add " + NETNS_NAME:
			return nil, os.WriteFile(nsFile, nil, 0o600)
		case "ip netns delete " + NETNS_NAME:
			return nil, os.Remove(nsFile)
		}
		return nil, nil
	}
	return &ran
}

// The two commands nl6 may run on the FORWARD chain, as the fake records them.
const (
	forwardDelete = "iptables -w 5 -D FORWARD -i veth-sim-host -m comment --comment nl6 -j ACCEPT"
	forwardInsert = "iptables -w 5 -I FORWARD 1 -i veth-sim-host -m comment --comment nl6 -j ACCEPT"
)

// fakeForwardChain wraps fakeNetnsCommands and models the tagged copies in the
// FORWARD chain: forwardDelete succeeds while a copy is left and fails after,
// forwardInsert adds one. Any other delete fails, so a wrong delete ends its
// loop and shows in assertOnlyTaggedIptables. It returns the commands and the
// number of copies.
func fakeForwardChain(t *testing.T, tagged int) (ran *[]string, copies *int) {
	t.Helper()
	ran = fakeNetnsCommands(t, "no command fails")
	record := runCommand
	copies = &tagged
	runCommand = func(name string, args ...string) ([]byte, error) {
		output, err := record(name, args...)
		switch name + " " + strings.Join(args, " ") {
		case forwardDelete:
			if *copies > 0 {
				*copies--
				return nil, nil
			}
		case forwardInsert:
			*copies++
		}
		return output, err
	}
	return ran, copies
}

// countCommand counts how often command ran.
func countCommand(ran []string, command string) int {
	n := 0
	for _, c := range ran {
		if c == command {
			n++
		}
	}
	return n
}

// assertOnlyTaggedIptables fails when an iptables command ran without the tag.
// A rule without the tag is not nl6's to delete.
func assertOnlyTaggedIptables(t *testing.T, ran []string) {
	t.Helper()
	seen := 0
	for _, c := range ran {
		if !strings.HasPrefix(c, "iptables ") {
			continue
		}
		seen++
		if !strings.Contains(c, "-m comment --comment nl6") {
			t.Errorf("iptables ran without the tag: %q", c)
		}
	}
	if seen == 0 {
		t.Errorf("no iptables command ran: %q", ran)
	}
}

// A veth pair that cannot be completed must fail namespace setup and leave
// neither the veth nor the namespace behind. The default route is one of the
// steps: without it nothing leaves the namespace for an off-host collector.
func TestCreateNetNamespaceCleansUpWhenVethSetupFails(t *testing.T) {
	for _, failOn := range []string{
		"ip link add " + VETH_HOST,
		"ip link set " + VETH_NS + " netns " + NETNS_NAME,
		"ip addr add " + VETH_HOST_IP,
		"ip link set " + VETH_HOST + " up",
		"ip netns exec " + NETNS_NAME + " ip addr add " + VETH_NS_IP,
		"ip netns exec " + NETNS_NAME + " ip link set " + VETH_NS + " up",
		"ip netns exec " + NETNS_NAME + " ip route add default",
	} {
		t.Run(failOn, func(t *testing.T) {
			ran := fakeNetnsCommands(t, failOn)

			ns, err := CreateNetNamespace()
			if err == nil {
				t.Fatal("expected an error when veth setup fails")
			}
			if ns != nil {
				t.Fatalf("expected no namespace, got %+v", ns)
			}

			failedAt := slices.IndexFunc(*ran, func(c string) bool { return strings.HasPrefix(c, failOn) })
			if failedAt < 0 {
				t.Fatalf("%q never ran: %q", failOn, *ran)
			}
			cleanup := (*ran)[failedAt+1:]
			for _, want := range []string{"ip link delete " + VETH_HOST, "ip netns delete " + NETNS_NAME} {
				if !slices.Contains(cleanup, want) {
					t.Errorf("cleanup did not run %q: %q", want, cleanup)
				}
			}
			if namespaceExists(NETNS_NAME) {
				t.Error("the namespace is still present after the failure")
			}
		})
	}
}

// A leftover namespace that cannot be removed is the cause to report. Going on
// to `ip netns add` would hide it behind "File exists".
func TestCreateNetNamespaceReportsLeftoverNamespaceItCannotRemove(t *testing.T) {
	ran := fakeNetnsCommands(t, "ip netns delete "+NETNS_NAME)
	if err := os.WriteFile(filepath.Join(netnsDir, NETNS_NAME), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := CreateNetNamespace()
	if err == nil {
		t.Fatal("expected an error when the leftover namespace cannot be removed")
	}
	if !strings.Contains(err.Error(), "remove leftover namespace") {
		t.Fatalf("error %q does not name the leftover namespace", err)
	}
	if slices.Contains(*ran, "ip netns add "+NETNS_NAME) {
		t.Fatalf("namespace creation was still attempted: %q", *ran)
	}
}

// Setup removes every tagged copy an earlier exit left, then inserts one.
func TestSetupVethPairLeavesOneTaggedForwardRule(t *testing.T) {
	for _, leftover := range []int{0, 1, 3} {
		t.Run(strconv.Itoa(leftover), func(t *testing.T) {
			ran, copies := fakeForwardChain(t, leftover)
			ns := &NetNamespace{Name: NETNS_NAME, NsFd: -1, OrigNsFd: -1}
			if err := ns.setupVethPair(); err != nil {
				t.Fatal(err)
			}
			if *copies != 1 {
				t.Errorf("tagged copies = %d, want 1", *copies)
			}
			if n := countCommand(*ran, forwardInsert); n != 1 {
				t.Errorf("inserts = %d, want 1: %q", n, *ran)
			}
			if n := countCommand(*ran, forwardDelete); n != leftover+1 {
				t.Errorf("deletes = %d, want %d: %q", n, leftover+1, *ran)
			}
			if last := (*ran)[len(*ran)-1]; last != forwardInsert {
				t.Errorf("last command = %q, want the insert", last)
			}
			assertOnlyTaggedIptables(t, *ran)
		})
	}
}

// A clean stop removes every tagged copy, not one.
func TestCloseRemovesEveryTaggedForwardRule(t *testing.T) {
	ran, copies := fakeForwardChain(t, 2)
	if err := os.WriteFile(filepath.Join(netnsDir, NETNS_NAME), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ns := &NetNamespace{Name: NETNS_NAME, NsFd: -1, OrigNsFd: -1, Active: true, VethSetup: true}
	if err := ns.Close(); err != nil {
		t.Fatal(err)
	}
	if *copies != 0 {
		t.Errorf("tagged copies = %d, want 0", *copies)
	}
	assertOnlyTaggedIptables(t, *ran)
}

// The rule is best-effort: iptables that fails every time ends the delete
// loop at once and does not fail setup.
func TestSetupVethPairSurvivesFailingIptables(t *testing.T) {
	ran := fakeNetnsCommands(t, "iptables")
	ns := &NetNamespace{Name: NETNS_NAME, NsFd: -1, OrigNsFd: -1}
	if err := ns.setupVethPair(); err != nil {
		t.Fatalf("setup failed on an iptables error: %v", err)
	}
	if n := countCommand(*ran, forwardDelete); n != 1 {
		t.Errorf("deletes = %d, want 1: %q", n, *ran)
	}
}

// The untagged fallback commands, as the fake records them.
const (
	untaggedCheck  = "iptables -w 5 -C FORWARD -i veth-sim-host -j ACCEPT"
	untaggedInsert = "iptables -w 5 -I FORWARD 1 -i veth-sim-host -j ACCEPT"
	untaggedDelete = "iptables -w 5 -D FORWARD -i veth-sim-host -j ACCEPT"
)

// fakeNoCommentMatch wraps fakeNetnsCommands for a host without the comment
// match: every tagged command fails, and the chain holds untagged copies.
func fakeNoCommentMatch(t *testing.T, untagged int) (ran *[]string, copies *int) {
	t.Helper()
	ran = fakeNetnsCommands(t, "no command fails")
	record := runCommand
	copies = &untagged
	runCommand = func(name string, args ...string) ([]byte, error) {
		output, err := record(name, args...)
		switch command := name + " " + strings.Join(args, " "); {
		case strings.Contains(command, "-m comment"):
			return []byte("iptables v1.8.13 (legacy): Couldn't load match `comment':No such file or directory"), exitStatus(2)
		case command == untaggedCheck && *copies == 0:
			return []byte("iptables: Bad rule (does a matching rule exist in that chain?)."), exitStatus(iptablesNoMatch)
		case command == untaggedInsert:
			*copies++
		case command == untaggedDelete && *copies > 0:
			*copies--
			return nil, nil
		}
		return output, err
	}
	return ran, copies
}

// Without the comment match, setup falls back to one untagged rule and Close
// removes it again.
func TestForwardRuleFallsBackToUntaggedWithoutCommentMatch(t *testing.T) {
	ran, copies := fakeNoCommentMatch(t, 0)
	ns := &NetNamespace{Name: NETNS_NAME, NsFd: -1, OrigNsFd: -1}
	if err := ns.setupVethPair(); err != nil {
		t.Fatal(err)
	}
	if *copies != 1 {
		t.Fatalf("untagged copies after setup = %d, want 1: %q", *copies, *ran)
	}
	if err := os.WriteFile(filepath.Join(netnsDir, NETNS_NAME), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ns.Active, ns.VethSetup = true, true
	if err := ns.Close(); err != nil {
		t.Fatal(err)
	}
	if *copies != 0 {
		t.Errorf("untagged copies after close = %d, want 0: %q", *copies, *ran)
	}
}

// An untagged copy that is already present stays the only one, and Close
// leaves it alone: nl6 cannot tell it from an operator's rule.
func TestForwardRuleFallbackKeepsOneUntaggedCopy(t *testing.T) {
	ran, copies := fakeNoCommentMatch(t, 1)
	ns := &NetNamespace{Name: NETNS_NAME, NsFd: -1, OrigNsFd: -1}
	if err := ns.setupVethPair(); err != nil {
		t.Fatal(err)
	}
	if n := countCommand(*ran, untaggedInsert); n != 0 {
		t.Errorf("untagged inserts = %d, want 0: %q", n, *ran)
	}
	if err := os.WriteFile(filepath.Join(netnsDir, NETNS_NAME), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ns.Active, ns.VethSetup = true, true
	if err := ns.Close(); err != nil {
		t.Fatal(err)
	}
	if *copies != 1 {
		t.Errorf("untagged copies = %d, want 1: %q", *copies, *ran)
	}
}

// An iptables that reports every delete as a success must not hang setup.
func TestSetupVethPairBoundsTheDeleteLoop(t *testing.T) {
	ran := fakeNetnsCommands(t, "no command fails")
	record := runCommand
	runCommand = func(name string, args ...string) ([]byte, error) {
		output, err := record(name, args...)
		if name+" "+strings.Join(args, " ") == forwardDelete {
			return nil, nil
		}
		return output, err
	}
	ns := &NetNamespace{Name: NETNS_NAME, NsFd: -1, OrigNsFd: -1}
	if err := ns.setupVethPair(); err != nil {
		t.Fatal(err)
	}
	if n := countCommand(*ran, forwardDelete); n != maxForwardRuleDeletes {
		t.Errorf("deletes = %d, want %d", n, maxForwardRuleDeletes)
	}
	if n := countCommand(*ran, forwardInsert); n != 1 {
		t.Errorf("inserts = %d, want 1", n)
	}
}

// lockBusyOn makes command fail as iptables does when the xtables lock is still
// held after -w.
func lockBusyOn(command string) {
	record := runCommand
	runCommand = func(name string, args ...string) ([]byte, error) {
		output, err := record(name, args...)
		if name+" "+strings.Join(args, " ") == command {
			return []byte("Another app is currently holding the xtables lock. Stopped waiting after 5s."), exitStatus(iptablesResourceProblem)
		}
		return output, err
	}
}

// A busy lock on the tagged insert says nothing about the comment match, so
// setup must not fall back to an untagged rule the next start cannot delete.
func TestForwardRuleLockBusyOnInsertSkipsUntaggedFallback(t *testing.T) {
	ran, _ := fakeForwardChain(t, 0)
	lockBusyOn(forwardInsert)
	ns := &NetNamespace{Name: NETNS_NAME, NsFd: -1, OrigNsFd: -1}
	logged := captureLog(t, func() {
		if err := ns.setupVethPair(); err != nil {
			t.Fatal(err)
		}
	})
	assertOnlyTaggedIptables(t, *ran)
	if ns.UntaggedForwardRule {
		t.Error("UntaggedForwardRule is set after a busy lock")
	}
	if !strings.Contains(logged, "xtables lock busy") {
		t.Errorf("no lock warning logged: %q", logged)
	}
}

// iptables-nft never takes the xtables lock and exits 4 when the kernel lacks a
// match, for example xt_comment. Without the lock message that exit status is a
// missing comment match, so setup falls back to the untagged rule.
func TestForwardRuleExit4WithoutLockMessageFallsBackToUntagged(t *testing.T) {
	ran, copies := fakeNoCommentMatch(t, 0)
	record := runCommand
	runCommand = func(name string, args ...string) ([]byte, error) {
		output, err := record(name, args...)
		if strings.Contains(name+" "+strings.Join(args, " "), "-m comment") {
			return []byte("iptables v1.8.13 (nf_tables): RULE_INSERT failed (No such file or directory): rule in chain FORWARD"), exitStatus(iptablesResourceProblem)
		}
		return output, err
	}
	ns := &NetNamespace{Name: NETNS_NAME, NsFd: -1, OrigNsFd: -1}
	logged := captureLog(t, func() {
		if err := ns.setupVethPair(); err != nil {
			t.Fatal(err)
		}
	})
	if *copies != 1 || !ns.UntaggedForwardRule {
		t.Errorf("untagged copies = %d, UntaggedForwardRule = %v; want 1, true: %q", *copies, ns.UntaggedForwardRule, *ran)
	}
	if strings.Contains(logged, "xtables lock busy") {
		t.Errorf("exit 4 without the lock message logged as a busy lock: %q", logged)
	}
}

// Without an iptables binary nothing can be installed or deleted. The log names
// that cause, and setup does not try the untagged fallback.
func TestForwardRuleWithoutIptablesNamesTheCause(t *testing.T) {
	ran := fakeNetnsCommands(t, "no command fails")
	record := runCommand
	runCommand = func(name string, args ...string) ([]byte, error) {
		if name == "iptables" {
			_, _ = record(name, args...)
			return nil, exec.ErrNotFound
		}
		return record(name, args...)
	}
	ns := &NetNamespace{Name: NETNS_NAME, NsFd: -1, OrigNsFd: -1}
	logged := captureLog(t, func() {
		if err := ns.setupVethPair(); err != nil {
			t.Fatal(err)
		}
	})
	if n := countCommand(*ran, untaggedCheck); n != 0 {
		t.Errorf("untagged checks = %d, want 0: %q", n, *ran)
	}
	if !strings.Contains(logged, "iptables missing?") {
		t.Errorf("missing iptables not named: %q", logged)
	}
	for _, wrong := range []string{"comment match missing?", "copies may be left"} {
		if strings.Contains(logged, wrong) {
			t.Errorf("logged %q without iptables: %q", wrong, logged)
		}
	}
}

// Only "no match" from iptables -C proves the untagged rule is absent. A busy
// lock must not lead to an insert, which could add a second copy.
func TestForwardRuleFallbackSkipsInsertWhenCheckFails(t *testing.T) {
	ran, copies := fakeNoCommentMatch(t, 0)
	lockBusyOn(untaggedCheck)
	ns := &NetNamespace{Name: NETNS_NAME, NsFd: -1, OrigNsFd: -1}
	logged := captureLog(t, func() {
		if err := ns.setupVethPair(); err != nil {
			t.Fatal(err)
		}
	})
	if n := countCommand(*ran, untaggedInsert); n != 0 {
		t.Errorf("untagged inserts = %d, want 0: %q", n, *ran)
	}
	if *copies != 0 || ns.UntaggedForwardRule {
		t.Errorf("untagged copies = %d, UntaggedForwardRule = %v; want 0, false", *copies, ns.UntaggedForwardRule)
	}
	if !strings.Contains(logged, "cannot check for an untagged FORWARD ACCEPT rule") {
		t.Errorf("no check warning logged: %q", logged)
	}
}

// A busy lock ends the delete loop with copies possibly left, so it is logged.
// Running out of matches ends it quietly.
func TestDeleteTaggedForwardRulesWarnsOnlyWhenNotDone(t *testing.T) {
	t.Run("lock busy", func(t *testing.T) {
		ran, _ := fakeForwardChain(t, 2)
		lockBusyOn(forwardDelete)
		logged := captureLog(t, (&NetNamespace{}).deleteTaggedForwardRules)
		if n := countCommand(*ran, forwardDelete); n != 1 {
			t.Errorf("deletes = %d, want 1: %q", n, *ran)
		}
		if !strings.Contains(logged, "copies may be left") {
			t.Errorf("no warning logged: %q", logged)
		}
	})
	t.Run("comment match missing", func(t *testing.T) {
		fakeNoCommentMatch(t, 0)
		logged := captureLog(t, (&NetNamespace{}).deleteTaggedForwardRules)
		if !strings.Contains(logged, "comment match missing?") {
			t.Errorf("missing comment match not named: %q", logged)
		}
		if strings.Contains(logged, "copies may be left") {
			t.Errorf("logged copies left where none can have been added: %q", logged)
		}
	})
	t.Run("no match", func(t *testing.T) {
		_, copies := fakeForwardChain(t, 2)
		logged := captureLog(t, (&NetNamespace{}).deleteTaggedForwardRules)
		if *copies != 0 {
			t.Errorf("tagged copies = %d, want 0", *copies)
		}
		if logged != "" {
			t.Errorf("logged on a clean finish: %q", logged)
		}
	})
}

// netnsChildEnv marks the process that TestNamespaceSwitchReturnsToItsOwn starts.
const netnsChildEnv = "NL6_TEST_NETNS_CHILD"

// netnsChildDevice is the second namespace that the main thread of that
// process holds.
var netnsChildDevice struct {
	fd  int
	err error
}

// Go runs init on the main thread, and the lock keeps the main goroutine there,
// so the test function runs on another thread. Do not look for the main thread
// from a test: it can be parked in the network poller until the test timeout,
// and a loop that locks goroutines meanwhile creates threads without limit.
func init() {
	if os.Getenv(netnsChildEnv) == "" {
		return
	}
	runtime.LockOSThread()
	d := &netnsChildDevice
	if d.err = unix.Unshare(unix.CLONE_NEWNET); d.err == nil {
		d.fd, d.err = unix.Open("/proc/thread-self/ns/net", unix.O_RDONLY|unix.O_CLOEXEC, 0)
	}
}

// A dial can hold the main thread in the device namespace for seconds. A thread
// that enters the namespace meanwhile must come back to where it was, not to
// where the main thread is: left behind, it runs whatever Go puts on it next in
// the device namespace, such as the ip command that adds a host route.
func TestNamespaceSwitchReturnsToItsOwn(t *testing.T) {
	if os.Getenv(netnsChildEnv) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout=30s")
		cmd.Env = append(os.Environ(), netnsChildEnv+"=1")
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
			UidMappings: []syscall.SysProcIDMap{{HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{HostID: os.Getgid(), Size: 1}},
		}
		out, err := cmd.CombinedOutput()
		switch {
		case cmd.ProcessState == nil && slices.ContainsFunc(
			[]error{syscall.EPERM, syscall.EACCES, syscall.ENOSPC, syscall.EINVAL, syscall.ENOSYS},
			func(refusal error) bool { return errors.Is(err, refusal) }):
			t.Skipf("this host allows no user namespace: %v", err)
		case err != nil:
			t.Fatalf("%v\n%s", err, out)
		case strings.Contains(string(out), "--- SKIP"):
			t.Skipf("%s", out)
		case !strings.Contains(string(out), "--- PASS"):
			t.Fatalf("the child ran no test\n%s", out)
		}
		return
	}

	threadNetns := func() string {
		link, err := os.Readlink("/proc/thread-self/ns/net")
		if err != nil {
			t.Error(err)
		}
		return link
	}

	if netnsChildDevice.err != nil {
		t.Skipf("this host allows no network namespace: %v", netnsChildDevice.err)
	}
	ns := &NetNamespace{Name: NETNS_NAME, NsFd: netnsChildDevice.fd, OrigNsFd: -1}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	home := threadNetns()
	if mainNetns, _ := os.Readlink("/proc/self/ns/net"); mainNetns == home {
		t.Fatal("the main thread is not in the other namespace")
	}
	for _, c := range []struct {
		name string
		run  func() error
	}{
		{"UDP listener", func() error {
			c, err := ns.ListenUDPInNamespace(&net.UDPAddr{IP: net.IPv4zero})
			if err == nil {
				_ = c.Close()
			}
			return err
		}},
		{"TCP listener", func() error {
			l, err := ns.ListenTCPInNamespace("tcp4", "0.0.0.0:0")
			if err == nil {
				_ = l.Close()
			}
			return err
		}},
		{"TCP dial", func() error {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if c, err := ns.DialContextInNamespace(ctx, "tcp", "192.0.2.1:9", nil); err == nil {
				_ = c.Close()
				return fmt.Errorf("a namespace without a route reached %s", c.RemoteAddr())
			}
			return nil
		}},
		{"enter and leave", func() error {
			if err := ns.EnterNamespace(); err != nil {
				return err
			}
			if threadNetns() == home {
				t.Error("EnterNamespace did not enter")
			}
			return ns.LeaveNamespace()
		}},
	} {
		if err := c.run(); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if got := threadNetns(); got != home {
			t.Fatalf("after a %s the thread is in %s, want its own %s", c.name, got, home)
		}
	}
}

// The test above skips where user namespaces are off, and it cannot reach the
// TUN code. This one keeps every namespace switch on openThreadNetns.
func TestNamespaceSwitchesSaveTheThreadsNamespace(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			if strings.Contains(line, "self/ns/net\"") {
				found = append(found, fmt.Sprintf("%s:%d %s", name, i+1, strings.TrimSpace(line)))
			}
		}
	}
	if len(found) != 1 || !strings.Contains(found[0], `"/proc/thread-self/ns/net"`) {
		t.Errorf("namespace paths opened at\n%s\nwant openThreadNetns alone, on /proc/thread-self", strings.Join(found, "\n"))
	}
}
