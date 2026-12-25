/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fleetOf3 is the head of a test file that creates three YANG-Push devices.
const fleetOf3 = `version: 1
nl6: {flags: [-netconf-enable]}
fleet:
  devices:
    - start_ip: 10.42.0.1
      device_count: 3
      resource_file: huawei_ne8000.json
      yang_push: {collector: 10.254.0.1:10100}
steps:
`

func runInline(t *testing.T, c *Client, steps string, opts runOptions) (res *runResult, log string, err error) {
	t.Helper()
	var buf bytes.Buffer
	res, err = execute(context.Background(), c, loadInline(t, fleetOf3+steps), opts, &buf)
	return res, buf.String(), err
}

// indexOf returns the position of the first entry equal to want, failing the
// test when there is none.
func indexOf(t *testing.T, log []string, want string) int {
	t.Helper()
	i := slices.Index(log, want)
	if i < 0 {
		t.Fatalf("no %q in request log %q", want, log)
	}
	return i
}

func assertCleanedUp(t *testing.T, f *fakeNL6) {
	t.Helper()
	log := f.log()
	if !slices.Contains(log, "journal stop") {
		t.Errorf("journal not stopped: %q", log)
	}
	if ips := f.deviceIPs(); len(ips) != 0 {
		t.Errorf("devices left behind: %v", ips)
	}
}

func TestRunHappyPath(t *testing.T) {
	f, c := newFakeNL6(t)
	f.flags["netconf-authorized-keys"] = "/keys/id_ed25519.pub"
	var started []Row
	for _, ip := range []string{"10.42.0.1", "10.42.0.2", "10.42.0.3"} {
		for range 3 {
			started = append(started, Row{Device: ip, Protocol: "yang-push", Outcome: "sent", ID: RowID{Kind: "subscription-started"}})
		}
	}
	f.onPost["/api/v1/devices"] = started
	f.onPost["/api/v1/devices/10.42.0.1/interfaces/3/oper-status"] = []Row{
		{Device: "10.42.0.1", Protocol: "yang-push", Outcome: "sent", ID: RowID{Kind: "push-change-update"}},
	}
	tf := loadInline(t, `version: 1
nl6:
  flags: [-netconf-enable]
  authorized_keys: keys/id_ed25519.pub
fleet:
  devices:
    - start_ip: 10.42.0.1
      device_count: 3
      resource_file: huawei_ne8000.json
      yang_push: {collector: 10.254.0.1:10100}
  links:
    - a: {ip: 10.42.0.1, ifindex: 3}
      b: {ip: 10.42.0.2, ifindex: 3}
steps:
  - run: "true"
  - wait:
      sent: {protocol: yang-push, kind: subscription-started, count: 3, each_device: true}
      timeout: 5s
  - interface: {device: 10.42.0.1, ifindex: 3, oper: down}
  - wait:
      sent: {protocol: yang-push, kind: push-change-update, device: 10.42.0.1, count: 1}
      timeout: 5s
  - settle: 50ms
`)
	var logBuf bytes.Buffer
	res, err := execute(context.Background(), c, tf, runOptions{}, &logBuf)
	if err != nil {
		t.Fatalf("execute: %v\n%s", err, logBuf.String())
	}

	log := f.log()
	if indexOf(t, log, "journal start") > indexOf(t, log, "POST /api/v1/devices") {
		t.Errorf("journal started after the first device POST: %q", log)
	}
	if indexOf(t, log, "POST /api/v1/devices") > indexOf(t, log, "POST /api/v1/topology") {
		t.Errorf("links posted before the devices: %q", log)
	}
	if indexOf(t, log, "GET /api/v1/snapshot") > indexOf(t, log, "journal stop") {
		t.Errorf("snapshot after journal stop: %q", log)
	}
	tail := log[len(log)-3:]
	for i, ip := range []string{"10.42.0.1", "10.42.0.2", "10.42.0.3"} {
		if tail[i] != "DELETE /api/v1/devices/dev-"+ip {
			t.Errorf("the device deletes are not last: %q", log)
			break
		}
	}
	if got := f.body(t, "/api/v1/devices/10.42.0.1/interfaces/3/oper-status"); got != `{"status":"DOWN"}` {
		t.Errorf("interface body = %s", got)
	}
	if got := f.body(t, "/api/v1/topology"); got != `{"links":[{"a":{"ifindex":3,"ip":"10.42.0.1"},"b":{"ifindex":3,"ip":"10.42.0.2"}}]}` {
		t.Errorf("topology body = %s", got)
	}

	f.journal.mu.Lock()
	want := slices.Clone(f.journal.rows)
	f.journal.mu.Unlock()
	if len(want) != 10 || !slices.EqualFunc(res.Rows, want, func(a, b Row) bool { return a.Seq == b.Seq && a.ID.Kind == b.ID.Kind }) {
		t.Errorf("rows = %+v, want %+v", res.Rows, want)
	}
	if res.Version != "v9.9.9" || string(res.Snapshot) != `{"devices":3}` {
		t.Errorf("version %q snapshot %s", res.Version, res.Snapshot)
	}
	if !res.StartedAt.Before(res.EndedAt) {
		t.Errorf("started %v ended %v", res.StartedAt, res.EndedAt)
	}
	for _, line := range []string{"step 1 (run)", "step 5 (settle)"} {
		if strings.Count(logBuf.String(), line) != 2 {
			t.Errorf("log should hold a start and an end line for %s:\n%s", line, logBuf.String())
		}
	}
}

func TestRunFlagMismatch(t *testing.T) {
	f, c := newFakeNL6(t)
	f.flags["netconf-enable"] = "false"
	_, _, err := runInline(t, c, "  - settle: 10ms\n", runOptions{})
	if err == nil || !strings.Contains(err.Error(), "-netconf-enable") {
		t.Fatalf("err = %v", err)
	}
	if slices.Contains(f.log(), "journal start") {
		t.Errorf("journal started before preflight passed: %q", f.log())
	}
}

func TestRunSecretFlagRequired(t *testing.T) {
	_, c := newFakeNL6(t)
	tf := loadInline(t, strings.Replace(fleetOf3, "[-netconf-enable]", "[-netconf-enable, -trap-community=x]", 1)+"  - settle: 10ms\n")
	_, err := execute(context.Background(), c, tf, runOptions{}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "nl6 does not report -trap-community") ||
		!strings.Contains(err.Error(), "a test file cannot require it") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunSilentFleet(t *testing.T) {
	f, c := newFakeNL6(t)
	f.silent = true
	_, _, err := runInline(t, c, "  - settle: 10ms\n", runOptions{})
	if err == nil || !strings.Contains(err.Error(), "the fleet is silent") {
		t.Fatalf("err = %v", err)
	}
	if slices.Contains(f.log(), "journal start") {
		t.Errorf("journal started: %q", f.log())
	}

	// A test file that starts nl6 with -fidelity expects the silence.
	f.flags["fidelity"] = "true"
	for _, flag := range []string{"-fidelity", "-fidelity=1"} {
		tf := loadInline(t, strings.Replace(fleetOf3, "[-netconf-enable]", "[-netconf-enable, "+flag+"]", 1)+"  - settle: 10ms\n")
		if _, err := execute(context.Background(), c, tf, runOptions{}, io.Discard); err != nil {
			t.Fatalf("with %s: %v", flag, err)
		}
	}
}

func TestRunRefusesNonEmptyFleet(t *testing.T) {
	f, c := newFakeNL6(t)
	f.addDevice("10.9.0.1")
	_, _, err := runInline(t, c, "  - settle: 10ms\n", runOptions{})
	if err == nil || !strings.Contains(err.Error(), "--reuse") {
		t.Fatalf("err = %v", err)
	}
	if slices.Contains(f.log(), "journal start") {
		t.Errorf("journal started: %q", f.log())
	}
}

func TestRunReuse(t *testing.T) {
	f, c := newFakeNL6(t)
	f.addDevice("10.9.0.1")
	if _, log, err := runInline(t, c, "  - settle: 10ms\n", runOptions{Reuse: true}); err != nil {
		t.Fatalf("execute: %v\n%s", err, log)
	}
	if ips := f.deviceIPs(); !slices.Equal(ips, []string{"10.9.0.1"}) {
		t.Errorf("fleet after cleanup = %v, want only the pre-existing device", ips)
	}
}

// A batch that nl6 is still creating at preflight, such as the auto-start
// one, adds devices that are not the run's. The run waits for it, so cleanup
// leaves them.
func TestRunWaitsForBatchBeforeReadingFleet(t *testing.T) {
	fastPolling(t)
	f, c := newFakeNL6(t)
	f.mu.Lock()
	f.batchInProgress = true
	f.mu.Unlock()
	time.AfterFunc(100*time.Millisecond, func() {
		f.addDevice("10.9.0.1")
		f.mu.Lock()
		f.batchInProgress = false
		f.mu.Unlock()
	})
	// The settle outlasts the batch, so a run that did not wait would see the
	// device appear and delete it.
	_, log, err := runInline(t, c, "  - settle: 300ms\n", runOptions{Reuse: true})
	if err != nil {
		t.Fatalf("execute: %v\n%s", err, log)
	}
	if ips := f.deviceIPs(); !slices.Equal(ips, []string{"10.9.0.1"}) {
		t.Errorf("fleet after cleanup = %v, want the device of the other batch", ips)
	}
	if !strings.Contains(log, "waiting for it before the fleet is read") {
		t.Errorf("the log does not say the run waited:\n%s", log)
	}
}

func TestRunCreateRetriesOn409(t *testing.T) {
	f, c := newFakeNL6(t)
	f.busyCreates = 1
	start := time.Now()
	if _, log, err := runInline(t, c, "  - settle: 10ms\n", runOptions{}); err != nil {
		t.Fatalf("execute: %v\n%s", err, log)
	}
	if took := time.Since(start); took < time.Second {
		t.Errorf("run took %v, want at least the 1 s Retry-After", took)
	}
	if n := strings.Count(strings.Join(f.log(), "\n"), "POST /api/v1/devices\n"); n != 2 {
		t.Errorf("device POSTs = %d, want 2: %q", n, f.log())
	}
}

func TestRunCreate409WithoutRetryAfterFails(t *testing.T) {
	f, c := newFakeNL6(t)
	f.conflict = "the fleet is frozen by a running scenario"
	start := time.Now()
	_, _, err := runInline(t, c, "  - settle: 10ms\n", runOptions{})
	if err == nil || !strings.Contains(err.Error(), "the fleet is frozen by a running scenario") {
		t.Fatalf("err = %v", err)
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Errorf("took %v, want an immediate failure", took)
	}
}

func TestRunStepNonZeroExit(t *testing.T) {
	f, c := newFakeNL6(t)
	_, log, err := runInline(t, c, "  - run: \"echo hello; exit 3\"\n", runOptions{})
	if err == nil || !strings.Contains(err.Error(), "step 1 (run)") || !strings.Contains(err.Error(), "code 3") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(log, "  | hello\n") {
		t.Errorf("command output not passed through with the prefix:\n%s", log)
	}
	assertCleanedUp(t, f)
}

func TestRunStepWorkingDirectory(t *testing.T) {
	_, c := newFakeNL6(t)
	tf := loadInline(t, fleetOf3+"  - run: pwd\n")
	var log bytes.Buffer
	if _, err := execute(context.Background(), c, tf, runOptions{}, &log); err != nil {
		t.Fatal(err)
	}
	// pwd may print the directory with its symlinks resolved (macOS /var).
	dir, _ := filepath.EvalSymlinks(tf.dir)
	if !strings.Contains(log.String(), "  | "+dir+"\n") && !strings.Contains(log.String(), "  | "+tf.dir+"\n") {
		t.Errorf("command did not run in %s:\n%s", tf.dir, log.String())
	}
}

const failingWait = `  - wait:
      sent: {protocol: trap, count: 1}
      timeout: 300ms
`

func TestRunCleansUpAfterFailedWait(t *testing.T) {
	f, c := newFakeNL6(t)
	_, _, err := runInline(t, c, failingWait, runOptions{})
	if err == nil || !strings.Contains(err.Error(), "step 1 (wait)") || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
	assertCleanedUp(t, f)
}

func TestRunKeepLeavesDevices(t *testing.T) {
	f, c := newFakeNL6(t)
	_, log, err := runInline(t, c, failingWait, runOptions{Keep: true})
	if err == nil {
		t.Fatal("the wait should fail")
	}
	if !slices.Contains(f.log(), "journal stop") {
		t.Errorf("journal not stopped: %q", f.log())
	}
	if n := len(f.deviceIPs()); n != 3 {
		t.Errorf("%d devices left, want 3 with --keep", n)
	}
	if !strings.Contains(log, "--keep") {
		t.Errorf("the log does not say the devices were kept:\n%s", log)
	}
}

func TestRunInterruptCleansUp(t *testing.T) {
	f, c := newFakeNL6(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err := execute(ctx, c, loadInline(t, fleetOf3+"  - settle: 30s\n"), runOptions{}, io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("settle was not cancelled: %v", took)
	}
	assertCleanedUp(t, f)
}

func TestRunMarkBeforeAction(t *testing.T) {
	f, c := newFakeNL6(t)
	f.onPost["/api/v1/devices/10.42.0.1/interfaces/3/oper-status"] = []Row{trapRow("10.42.0.1")}
	_, log, err := runInline(t, c, `  - interface: {device: 10.42.0.1, ifindex: 3, oper: down, duration: 30s}
  - wait:
      sent: {protocol: trap, count: 1}
      timeout: 2s
`, runOptions{})
	if err != nil {
		t.Fatalf("execute: %v\n%s", err, log)
	}
	if got := f.body(t, "/api/v1/devices/10.42.0.1/interfaces/3/oper-status"); got != `{"duration":"30s","status":"DOWN"}` {
		t.Errorf("body = %s", got)
	}
}

// A second action moves the mark past the rows of the first, so a wait
// after it does not count them.
func TestRunMarkMovesPerAction(t *testing.T) {
	f, c := newFakeNL6(t)
	f.onPost["/api/v1/devices/10.42.0.1/interfaces/3/admin-status"] = []Row{trapRow("10.42.0.1")}
	_, _, err := runInline(t, c, `  - interface: {device: 10.42.0.1, ifindex: 3, admin: down}
  - interface: {device: 10.42.0.1, ifindex: 3, admin: up}
  - wait:
      sent: {protocol: trap, count: 2}
      timeout: 300ms
`, runOptions{})
	if err == nil || !strings.Contains(err.Error(), "step 3 (wait)") || !strings.Contains(err.Error(), "saw 1 of 2") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunFireSteps(t *testing.T) {
	f, c := newFakeNL6(t)
	_, log, err := runInline(t, c, `  - trap: {device: 10.42.0.2, name: linkDown, overrides: {IfIndex: "3"}}
  - syslog: {device: 10.42.0.3, name: interface-down, overrides: {IfName: "eth9"}}
  - yangpush-reset: {collector: 10.254.0.1:10100}
  - yangpush-reset:
`, runOptions{})
	if err != nil {
		t.Fatalf("execute: %v\n%s", err, log)
	}
	for path, want := range map[string]string{
		"/api/v1/devices/10.42.0.2/trap":   `{"name":"linkDown","varbindOverrides":{"IfIndex":"3"}}`,
		"/api/v1/devices/10.42.0.3/syslog": `{"name":"interface-down","templateOverrides":{"IfName":"eth9"}}`,
		"/api/v1/yangpush/reset":           `{"collector":"10.254.0.1:10100"}`,
	} {
		if got := f.body(t, path); got != want {
			t.Errorf("%s body = %s, want %s", path, got, want)
		}
	}
	f.mu.Lock()
	last := ""
	for _, r := range f.requests {
		if r.Path == "/api/v1/yangpush/reset" {
			last = r.Body
		}
	}
	f.mu.Unlock()
	if last != "" {
		t.Errorf("a reset without a collector sent body %q, want none", last)
	}
}

func TestRunCleanupFailure(t *testing.T) {
	f, c := newFakeNL6(t)
	f.failDeletes = true
	_, _, err := runInline(t, c, "  - settle: 10ms\n", runOptions{})
	if err == nil || !strings.Contains(err.Error(), "cleanup") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("a cleanup failure after a good run must fail it: %v", err)
	}

	f, c = newFakeNL6(t)
	f.failDeletes = true
	_, _, err = runInline(t, c, failingWait, runOptions{})
	msg := fmt.Sprint(err)
	run, clean := strings.Index(msg, "step 1 (wait)"), strings.Index(msg, "cleanup")
	if run < 0 || clean < 0 || run > clean {
		t.Fatalf("want the step error first, then the cleanup error: %v", err)
	}
}

// The cleanup budget does not cover the device deletes, so a fleet that takes
// longer to delete than the budget is still deleted.
func TestRunCleanupDeletesPastBudget(t *testing.T) {
	defer func(d time.Duration) { cleanupBudget = d }(cleanupBudget)
	cleanupBudget = 150 * time.Millisecond
	f, c := newFakeNL6(t)
	f.deleteDelay = 100 * time.Millisecond // three devices: twice the budget
	if _, log, err := runInline(t, c, "  - settle: 10ms\n", runOptions{}); err != nil {
		t.Fatalf("execute: %v\n%s", err, log)
	}
	assertCleanedUp(t, f)
}

// A delete that nl6 does not answer within the request timeout ends the
// deletes, and the devices that are left are reported as one count.
func TestRunCleanupStopsAtStuckDelete(t *testing.T) {
	defer func(d time.Duration) { requestTimeout = d }(requestTimeout)
	requestTimeout = 100 * time.Millisecond
	f, c := newFakeNL6(t)
	f.deleteDelay = 300 * time.Millisecond
	_, _, err := runInline(t, c, "  - settle: 10ms\n", runOptions{})
	msg := fmt.Sprint(err)
	if !strings.Contains(msg, "cleanup: nl6 did not answer a device delete within 100ms: 3 devices of this run remain") {
		t.Fatalf("err = %v", err)
	}
	if n := strings.Count(msg, "DELETE /api/v1/devices/"); n != 0 {
		t.Errorf("%d failed DELETEs reported next to the count:\n%s", n, msg)
	}
}

// nl6 answers a device POST when the whole batch is done, which takes
// minutes on a large fleet, so the POST must outlive the per-request timeout.
func TestRunCreateOutlivesRequestTimeout(t *testing.T) {
	defer func(d time.Duration) { requestTimeout = d }(requestTimeout)
	requestTimeout = 100 * time.Millisecond
	f, c := newFakeNL6(t)
	f.createDelay = 300 * time.Millisecond
	if _, log, err := runInline(t, c, "  - settle: 10ms\n", runOptions{}); err != nil {
		t.Fatalf("execute: %v\n%s", err, log)
	}
	assertCleanedUp(t, f)
}

// An interrupt during creation abandons the POST, but nl6 finishes the
// batch. Cleanup waits for it, so its devices are deleted too.
func TestRunCleanupWaitsForAbandonedBatch(t *testing.T) {
	fastPolling(t)
	f, c := newFakeNL6(t)
	f.createDelay = 400 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	_, err := execute(ctx, c, loadInline(t, fleetOf3+"  - settle: 10ms\n"), runOptions{}, io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	f.creates.Wait()
	assertCleanedUp(t, f)
}

func TestRunCleanupBatchStillRunning(t *testing.T) {
	fastPolling(t)
	defer func(d time.Duration) { cleanupBudget = d }(cleanupBudget)
	cleanupBudget = 200 * time.Millisecond
	f, c := newFakeNL6(t)
	f.createDelay = time.Second
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err := execute(ctx, c, loadInline(t, fleetOf3+"  - settle: 10ms\n"), runOptions{}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "cleanup: nl6 is still creating a device batch: devices of this run will remain") {
		t.Fatalf("err = %v", err)
	}
	f.creates.Wait()
}

// Another client that stops the journal leaves start_seq and dropped_rows
// alone, and the run must still fail rather than write a short file.
func TestRunFailsWhenJournalStopped(t *testing.T) {
	f, c := newFakeNL6(t)
	time.AfterFunc(100*time.Millisecond, f.journal.stop)
	_, _, err := runInline(t, c, "  - settle: 300ms\n", runOptions{})
	if !errors.Is(err, errJournalStopped) {
		t.Fatalf("err = %v", err)
	}
	assertCleanedUp(t, f)
}

func TestSameFlagValue(t *testing.T) {
	for _, tt := range []struct {
		got, want string
		same      bool
	}{
		{"1m0s", "1m", true},
		{"5s", "5000ms", true},
		{"6s", "5s", false},
		{"30s", "30", true},
		{"30s", "31", false},
		{"1m0s", "60", true},
		{"true", "true", true},
		{"true", "1", true},
		{"false", "true", false},
		{"10.0.0.1:162", "10.0.0.1:162", true},
		{"10.0.0.1:162", "10.0.0.2:162", false},
	} {
		if got := sameFlagValue(tt.got, tt.want); got != tt.same {
			t.Errorf("sameFlagValue(%q, %q) = %v, want %v", tt.got, tt.want, got, tt.same)
		}
	}
}

// nl6 reports a flag as its Value.String(), so -syslog-interval=1m comes
// back as 1m0s, and a file written the way nl6-e2e flags prints it must pass.
func TestRunFlagReportedInCanonicalForm(t *testing.T) {
	f, c := newFakeNL6(t)
	f.flags["syslog-interval"] = "1m0s"
	tf := loadInline(t, strings.Replace(fleetOf3, "[-netconf-enable]", "[-netconf-enable, -syslog-interval=1m]", 1)+"  - settle: 10ms\n")
	if _, err := execute(context.Background(), c, tf, runOptions{}, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestRunUnreachableNL6(t *testing.T) {
	tf := loadInline(t, fleetOf3+"  - settle: 10ms\n")
	_, err := execute(context.Background(), NewClient("http://127.0.0.1:1"), tf, runOptions{}, io.Discard)
	if err == nil || !strings.HasPrefix(err.Error(), "cannot reach nl6 at http://127.0.0.1:1 (--nl6): GET /api/v1/version: ") {
		t.Fatalf("err = %v", err)
	}
}

// A reset that names a collector no device streams to resets nothing, and
// the log says so before the next wait times out.
func TestRunLogsResetCounts(t *testing.T) {
	f, c := newFakeNL6(t)
	_, log, err := runInline(t, c, "  - yangpush-reset: {collector: 10.254.0.1:10100}\n  - yangpush-reset: {collector: 10.9.9.9:1}\n", runOptions{})
	if err != nil {
		t.Fatalf("execute: %v\n%s", err, log)
	}
	for _, want := range []string{"yangpush-reset: 3 devices reset, 0 deferred\n", "yangpush-reset: 0 devices reset, 0 deferred\n"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
	assertCleanedUp(t, f)
}

// A before_fleet command has run when the first device is created, and the
// journal is already recording then.
func TestRunBeforeFleetRunsBeforeTheFirstDevice(t *testing.T) {
	f, c := newFakeNL6(t)
	tf := loadInline(t, strings.Replace(fleetOf3, "fleet:\n", "before_fleet:\n  - run: touch started\nfleet:\n", 1)+"  - settle: 1ms\n")
	started := false
	f.onCreate = func() {
		_, err := os.Stat(filepath.Join(tf.dir, "started"))
		started = err == nil
	}
	var log bytes.Buffer
	if _, err := execute(context.Background(), c, tf, runOptions{}, &log); err != nil {
		t.Fatalf("execute: %v\n%s", err, log.String())
	}
	if !started {
		t.Error("the before_fleet command had not run when the first device was created")
	}
	if !strings.Contains(log.String(), "before_fleet 1 (run): done") {
		t.Errorf("no progress line for the command:\n%s", log.String())
	}
	if requests := f.log(); indexOf(t, requests, "journal start") > indexOf(t, requests, "POST /api/v1/devices") {
		t.Errorf("the journal opened after the fleet: %q", requests)
	}
}

// A before_fleet command that fails ends the run before any device exists,
// and cleanup still stops the journal.
func TestRunBeforeFleetFailureCreatesNoDevice(t *testing.T) {
	f, c := newFakeNL6(t)
	tf := loadInline(t, strings.Replace(fleetOf3, "fleet:\n", "before_fleet:\n  - run: exit 4\nfleet:\n", 1)+"  - settle: 1ms\n")
	_, err := execute(context.Background(), c, tf, runOptions{}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "before_fleet 1 (run): command exited with code 4") {
		t.Fatalf("err = %v, want the before_fleet command named", err)
	}
	requests := f.log()
	if slices.Contains(requests, "POST /api/v1/devices") {
		t.Errorf("a device was created after the failure: %q", requests)
	}
	indexOf(t, requests, "journal stop")
}

// nl6 answers 200 for a batch of which some devices did not start. The run
// must not go on with a fleet that is smaller than the file says.
func TestRunShortBatchFails(t *testing.T) {
	f, c := newFakeNL6(t)
	f.shortBatch = 1
	_, _, err := runInline(t, c, "  - settle: 10ms\n", runOptions{})
	if err == nil || !strings.Contains(err.Error(), "fleet.devices[0]: POST /api/v1/devices: created 2 of 3 devices") {
		t.Fatalf("err = %v", err)
	}
	assertCleanedUp(t, f)
}

// authorized_keys requires the flag to be set to anything. nl6 reports an
// unset path flag as the empty string.
func TestRunAuthorizedKeysMustBeSet(t *testing.T) {
	f, c := newFakeNL6(t)
	f.flags["netconf-authorized-keys"] = ""
	head := strings.Replace(fleetOf3, "[-netconf-enable]}", "[-netconf-enable], authorized_keys: k.pub}", 1)
	_, err := execute(context.Background(), c, loadInline(t, head+"  - settle: 10ms\n"), runOptions{}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "-netconf-authorized-keys: nl6 has it unset, the test file requires it set") {
		t.Fatalf("err = %v", err)
	}
	f.flags["netconf-authorized-keys"] = "/keys/k.pub"
	if _, err := execute(context.Background(), c, loadInline(t, head+"  - settle: 10ms\n"), runOptions{}, io.Discard); err != nil {
		t.Fatalf("with the flag set: %v", err)
	}
}

// each_device asks every device that exports the protocol, and no other: a
// device without a yang_push block never sends, and must not hold the wait.
func TestRunEachDeviceCountsExportersOnly(t *testing.T) {
	f, c := newFakeNL6(t)
	f.onPost["/api/v1/devices"] = []Row{yangRow("10.42.0.1"), yangRow("10.42.0.2"), yangRow("10.42.0.3")}
	tf := loadInline(t, `version: 1
nl6: {flags: [-netconf-enable]}
fleet:
  devices:
    - start_ip: 10.42.0.1
      device_count: 3
      yang_push: {collector: 10.254.0.1:10100}
    - start_ip: 10.42.0.9
      device_count: 1
steps:
  - wait:
      sent: {protocol: yang-push, each_device: true}
      timeout: 300ms
`)
	if _, err := execute(context.Background(), c, tf, runOptions{}, io.Discard); err != nil {
		t.Fatalf("the device that exports nothing held the wait: %v", err)
	}
}

// An interrupt while preflight waits for another batch ends the run as an
// interrupt, before the journal is opened.
func TestRunInterruptedWhileWaitingForBatch(t *testing.T) {
	fastPolling(t)
	f, c := newFakeNL6(t)
	f.mu.Lock()
	f.batchInProgress = true
	f.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	var log bytes.Buffer
	_, err := execute(ctx, c, loadInline(t, fleetOf3+"  - settle: 10ms\n"), runOptions{}, &log)
	if !errors.Is(err, context.Canceled) || strings.Contains(fmt.Sprint(err), "still creating") {
		t.Fatalf("err = %v, want the interrupt alone", err)
	}
	if !strings.Contains(log.String(), "nl6 is creating a device batch, waiting") {
		t.Errorf("the log does not say what the run waited for:\n%s", log.String())
	}
	if slices.Contains(f.log(), "journal start") {
		t.Errorf("the journal was opened: %q", f.log())
	}
}
