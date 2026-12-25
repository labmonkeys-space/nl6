//go:build unix

/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"context"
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
