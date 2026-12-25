//go:build unix

/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

var printedPID = regexp.MustCompile(`(?m)^  \| (\d+)$`)

// printedPIDs returns the PIDs a command printed with echo $!, one per line,
// and kills each that survives a failed test, by PID.
func printedPIDs(t *testing.T, log string, want int) []int {
	t.Helper()
	var pids []int
	for _, m := range printedPID.FindAllStringSubmatch(log, -1) {
		pid, _ := strconv.Atoi(m[1])
		pids = append(pids, pid)
	}
	t.Cleanup(func() {
		if t.Failed() {
			for _, pid := range pids {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	if len(pids) != want {
		t.Fatalf("want %d PIDs in the output, got %v:\n%s", want, pids, log)
	}
	return pids
}

// survived reports whether pid is still there two seconds from now. A killed
// process stays visible to a check by PID until its new parent has reaped it,
// a moment after the check by group that runCommand uses calls the group
// empty. Asking once, right after runCommand returns, fails in that moment.
func survived(pid int) bool {
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if syscall.Kill(pid, 0) != nil {
			return false
		}
	}
	return true
}

func TestRunStepTimeoutKillsGroup(t *testing.T) {
	f, c := newFakeNL6(t)
	start := time.Now()
	_, log, err := runInline(t, c, "  - run: {command: \"sleep 60 & echo $!; sleep 60 & echo $!; wait\", timeout: 500ms}\n", runOptions{})
	if err == nil || !strings.Contains(err.Error(), "step 1 (run)") || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
	if took := time.Since(start); took > 7*time.Second {
		t.Errorf("step failed after %v, want within 7 s", took)
	}
	for _, pid := range printedPIDs(t, log, 2) {
		if survived(pid) {
			t.Errorf("sleep %d of the step survived", pid)
		}
	}
	assertCleanedUp(t, f)
}

// A child that ignores SIGTERM outlives the shell; the group still gets
// SIGKILL once the grace has passed.
func TestRunCommandKillsChildIgnoringTerm(t *testing.T) {
	defer func(g time.Duration) { killGrace = g }(killGrace)
	killGrace = 300 * time.Millisecond
	var out bytes.Buffer
	start := time.Now()
	err := runCommand(context.Background(), t.TempDir(),
		`sh -c 'trap "" TERM; exec sleep 77' >/dev/null 2>&1 & echo $!; sleep 66`, 300*time.Millisecond, &out)
	pid := printedPIDs(t, out.String(), 1)[0]
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
	if survived(pid) {
		t.Fatalf("the child %d that ignores SIGTERM survived", pid)
	}
	if took := time.Since(start); took < 600*time.Millisecond {
		t.Errorf("returned after %v, before the kill grace passed", took)
	}
}

func TestRunCommandReportsProcessesLeftRunning(t *testing.T) {
	var out bytes.Buffer
	err := runCommand(context.Background(), t.TempDir(), `sleep 30 >/dev/null 2>&1 & echo $!`, 5*time.Second, &out)
	pid := printedPIDs(t, out.String(), 1)[0]
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "left processes running") {
		t.Errorf("no note about the background child:\n%s", out.String())
	}
}

// A failed command is reported the same way, so its children are not left
// behind in silence.
func TestRunCommandReportsProcessesLeftRunningAfterFailure(t *testing.T) {
	var out bytes.Buffer
	err := runCommand(context.Background(), t.TempDir(), `sleep 30 >/dev/null 2>&1 & echo $!; exit 3`, 5*time.Second, &out)
	pid := printedPIDs(t, out.String(), 1)[0]
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err == nil || !strings.Contains(err.Error(), "code 3") {
		t.Fatalf("err = %v, want exit code 3", err)
	}
	if !strings.Contains(out.String(), "left processes running") {
		t.Errorf("no note about the background child:\n%s", out.String())
	}
}

func TestLinePrefixerFlushesLongLine(t *testing.T) {
	var out bytes.Buffer
	p := &linePrefixer{w: &out, prefix: "  | "}
	_, _ = p.Write(bytes.Repeat([]byte("x"), maxPartialLine))
	if out.Len() == 0 || len(p.partial) != 0 {
		t.Fatalf("a %d byte line without newline was held: wrote %d, held %d", maxPartialLine, out.Len(), len(p.partial))
	}
}

// A process in uninterruptible sleep outlives SIGKILL. The runner gives up
// on it after a bounded wait, says so, and returns.
func TestRunCommandGivesUpOnUnkillableGroup(t *testing.T) {
	defer func(g time.Duration, alive func(int) bool) { killGrace, groupAlive = g, alive }(killGrace, groupAlive)
	killGrace = 100 * time.Millisecond
	groupAlive = func(int) bool { return true }
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- runCommand(context.Background(), t.TempDir(), "sleep 30", 100*time.Millisecond, &out) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("err = %v", err)
		}
		if !regexp.MustCompile(`process group \d+ still has processes`).MatchString(out.String()) {
			t.Errorf("no note about the group:\n%s", out.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runCommand did not return for a group that survives SIGKILL")
	}
}

// Output that does not end in a newline is still written, as a line.
func TestRunCommandWritesOutputWithoutNewline(t *testing.T) {
	var out bytes.Buffer
	if err := runCommand(context.Background(), t.TempDir(), "printf abc", 5*time.Second, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "  | abc\n" {
		t.Errorf("out = %q", out.String())
	}
}

// Exit code 1 is reported as a code, like every other.
func TestRunCommandExitCodeOne(t *testing.T) {
	err := runCommand(context.Background(), t.TempDir(), "exit 1", 5*time.Second, io.Discard)
	if err == nil || err.Error() != "command exited with code 1" {
		t.Fatalf("err = %v", err)
	}
}

// A command that ends on SIGTERM is not made to wait for the kill grace.
func TestRunCommandStopsOnTerm(t *testing.T) {
	start := time.Now()
	err := runCommand(context.Background(), t.TempDir(), `trap 'exit 0' TERM; sleep 30 & wait`, 200*time.Millisecond, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "timed out after 200ms") {
		t.Fatalf("err = %v", err)
	}
	if took := time.Since(start); took > killGrace-time.Second {
		t.Errorf("returned after %v: the command was not asked to stop before the kill", took)
	}
}

// An interrupt of the run stops the command the same way a timeout does.
func TestRunCommandStopsOnInterrupt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	var out bytes.Buffer
	start := time.Now()
	err := runCommand(ctx, t.TempDir(), "sleep 30 & echo $!; wait", time.Minute, &out)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if took := time.Since(start); took > killGrace-time.Second {
		t.Errorf("returned after %v", took)
	}
	if pid := printedPIDs(t, out.String(), 1)[0]; survived(pid) {
		t.Errorf("sleep %d survived the interrupt", pid)
	}
}

// A background child that keeps the command's stdout open does not hold the
// step: the shell exited 0, so the step passes once the output grace is over.
func TestRunCommandPassesWhenAChildHoldsItsOutput(t *testing.T) {
	var out bytes.Buffer
	start := time.Now()
	err := runCommand(context.Background(), t.TempDir(), "sleep 8 & echo $!", time.Minute, &out)
	pid := printedPIDs(t, out.String(), 1)[0]
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err != nil {
		t.Fatalf("err = %v, want the step to pass", err)
	}
	if took := time.Since(start); took < outputGrace || took > outputGrace+3*time.Second {
		t.Errorf("returned after %v, want about the output grace of %v", took, outputGrace)
	}
}
