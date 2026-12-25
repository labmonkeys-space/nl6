/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"context"
	"encoding/json"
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

// fastPolling makes the scenario and batch polls quick for the test.
func fastPolling(t *testing.T) {
	t.Helper()
	old := pollInterval
	pollInterval = 5 * time.Millisecond
	t.Cleanup(func() { pollInterval = old })
}

const scenarioStep = "  - scenario: {protocol: syslog, window: 30s, timeout: 5s}\n"

func TestScenarioStepHappyPath(t *testing.T) {
	fastPolling(t)
	f, c := newFakeNL6(t)
	f.report = `{"summary": {"phase":"stopped"},  "sent": 7}`
	f.statusScript = []string{"running", "running", "stopped"}
	res, runLog, err := runInline(t, c, scenarioStep, runOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Scenarios) != 1 || string(res.Scenarios[0]) != f.report {
		t.Fatalf("scenarios = %q, want the report byte for byte", res.Scenarios)
	}
	log := f.log()
	var scen []string
	for _, l := range log {
		if strings.Contains(l, "/api/v1/scenarios") {
			scen = append(scen, l)
		}
	}
	id := "/api/v1/scenarios/" + fakeScenarioID
	want := []string{
		"POST /api/v1/scenarios", "POST " + id + "/arm", "POST " + id + "/start",
		"GET " + id, "GET " + id, "GET " + id, "GET " + id + "/report",
	}
	if !slices.Equal(scen, want) {
		t.Fatalf("scenario requests:\n got %q\nwant %q", scen, want)
	}
	if slices.Contains(scen, "DELETE "+id) {
		t.Error("a finished scenario with its report attached must be left in nl6")
	}
	if !strings.Contains(runLog, "scenario "+fakeScenarioID+": armed 3 participants, 1 excluded\n") {
		t.Errorf("the log lacks the arm counts:\n%s", runLog)
	}
	assertCleanedUp(t, f)
}

func TestScenarioTimeoutKeyNotSubmitted(t *testing.T) {
	fastPolling(t)
	f, c := newFakeNL6(t)
	f.statusScript = []string{"stopped"}
	if _, _, err := runInline(t, c, scenarioStep, runOptions{}); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(f.body(t, "/api/v1/scenarios")), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["protocol"] != "syslog" || got["window"] != "30s" {
		t.Fatalf("submitted body = %v, want protocol and window only", got)
	}
}

func TestScenarioAborted(t *testing.T) {
	fastPolling(t)
	for _, phase := range []string{"aborted", "canceled"} {
		f, c := newFakeNL6(t)
		f.statusScript = []string{"running", phase}
		res, runLog, err := runInline(t, c, scenarioStep, runOptions{})
		// "ended", not "still canceled 5s after start": the phase is final.
		if err == nil || !strings.Contains(err.Error(), "step 1 (scenario): scenario "+fakeScenarioID+" ended "+phase) {
			t.Fatalf("%s: err = %v", phase, err)
		}
		if res != nil {
			t.Errorf("%s: a failed run returned a result", phase)
		}
		// A terminal scenario keeps its report in nl6 for the developer.
		if log := f.log(); slices.Contains(log, "DELETE /api/v1/scenarios/"+fakeScenarioID) {
			t.Errorf("%s: a terminal scenario was deleted: %q", phase, log)
		}
		want := "scenario " + fakeScenarioID + " ended " + phase + "; its report is at GET /api/v1/scenarios/" + fakeScenarioID + "/report"
		if !strings.Contains(runLog, want) {
			t.Errorf("%s: the log lacks %q:\n%s", phase, want, runLog)
		}
		assertCleanedUp(t, f)
	}
}

func TestScenarioTimeout(t *testing.T) {
	fastPolling(t)
	f, c := newFakeNL6(t)
	_, runLog, err := runInline(t, c, "  - scenario: {protocol: syslog, timeout: 60ms}\n", runOptions{})
	if err == nil || !strings.Contains(err.Error(), "step 1 (scenario): scenario "+fakeScenarioID+": still running 60ms after start") {
		t.Fatalf("err = %v", err)
	}
	log := f.log()
	id := "/api/v1/scenarios/" + fakeScenarioID
	if stop, dev := indexOf(t, log, "POST "+id+"/stop"), indexOf(t, log, "DELETE /api/v1/devices/dev-10.42.0.1"); stop > dev {
		t.Fatalf("want the scenario stopped before the devices are deleted: %q", log)
	}
	if slices.Contains(log, "DELETE "+id) {
		t.Errorf("the stopped scenario was deleted, with its report: %q", log)
	}
	if !strings.Contains(runLog, "scenario "+fakeScenarioID+" ended stopped; its report is at") {
		t.Errorf("the log does not say where the report is:\n%s", runLog)
	}
	assertCleanedUp(t, f)
}

// When the phase cannot be read, cleanup still tries to stop and delete the
// scenario, because a running one would keep the fleet frozen.
func TestScenarioCleanupWithoutStatus(t *testing.T) {
	fastPolling(t)
	f, c := newFakeNL6(t)
	f.statusFails = true
	_, _, err := runInline(t, c, scenarioStep, runOptions{})
	if err == nil || !strings.Contains(err.Error(), "step 1 (scenario)") {
		t.Fatalf("err = %v", err)
	}
	log := f.log()
	id := "/api/v1/scenarios/" + fakeScenarioID
	stop, del, dev := indexOf(t, log, "POST "+id+"/stop"), indexOf(t, log, "DELETE "+id), indexOf(t, log, "DELETE /api/v1/devices/dev-10.42.0.1")
	if !(stop < del && del < dev) {
		t.Fatalf("want stop, delete scenario, delete devices: %q", log)
	}
	assertCleanedUp(t, f)
}

func TestScenarioArmRefused(t *testing.T) {
	f, c := newFakeNL6(t)
	f.armConflict = "cannot arm: a scenario is active"
	_, _, err := runInline(t, c, scenarioStep, runOptions{})
	if err == nil || !strings.Contains(err.Error(), "step 1 (scenario)") || !strings.Contains(err.Error(), "cannot arm: a scenario is active") {
		t.Fatalf("err = %v", err)
	}
	log := f.log()
	if slices.Contains(log, "POST /api/v1/scenarios/"+fakeScenarioID+"/start") {
		t.Errorf("started a scenario that did not arm: %q", log)
	}
	indexOf(t, log, "DELETE /api/v1/scenarios/"+fakeScenarioID)
	assertCleanedUp(t, f)
}

// A scenario that armed and did not start freezes nothing, but it stays
// registered, so cleanup deletes it. It cannot be stopped: it never ran.
func TestScenarioStartRefusedDeletesArmed(t *testing.T) {
	f, c := newFakeNL6(t)
	f.startConflict = "cannot start: the fleet is frozen"
	_, _, err := runInline(t, c, scenarioStep, runOptions{})
	if err == nil || !strings.Contains(err.Error(), "step 1 (scenario)") || !strings.Contains(err.Error(), "cannot start: the fleet is frozen") {
		t.Fatalf("err = %v", err)
	}
	log := f.log()
	id := "/api/v1/scenarios/" + fakeScenarioID
	indexOf(t, log, "DELETE "+id)
	if slices.Contains(log, "POST "+id+"/stop") {
		t.Errorf("stopped a scenario that never ran: %q", log)
	}
	assertCleanedUp(t, f)
}

// An interrupt while the scenario runs is an interrupt, not a scenario
// timeout, and cleanup stops the scenario so the fleet can be deleted.
func TestScenarioInterrupted(t *testing.T) {
	fastPolling(t)
	f, c := newFakeNL6(t)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	_, err := execute(ctx, c, loadInline(t, fleetOf3+scenarioStep), runOptions{}, io.Discard)
	if !errors.Is(err, context.Canceled) || strings.Contains(fmt.Sprint(err), "after start") {
		t.Fatalf("err = %v, want the interrupt and no timeout text", err)
	}
	indexOf(t, f.log(), "POST /api/v1/scenarios/"+fakeScenarioID+"/stop")
	assertCleanedUp(t, f)
}

func TestScenarioInvalidTimeoutIsALoadError(t *testing.T) {
	for _, bad := range []string{"soon", "-5s", "0s", "12"} {
		_, err := loadInlineErr(t, fleetOf3+"  - scenario: {protocol: syslog, timeout: "+bad+"}\n")
		if err == nil || !strings.Contains(err.Error(), "steps[0].scenario.timeout") {
			t.Errorf("timeout %q: err = %v", bad, err)
		}
	}
}

func loadInlineErr(t *testing.T, yml string) (*TestFile, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "test.yml")
	if err := os.WriteFile(p, []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	return LoadTestFile(p)
}
