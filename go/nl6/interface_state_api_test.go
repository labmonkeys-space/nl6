/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/mux"
)

// stateAPIFixture stands up a SimulatorManager with one device whose
// metricsCycler is initialised so InterfaceState is populated. Returns
// the router so tests can exercise the HTTP surface end-to-end. The
// global `manager` var is swapped to point at this fixture and restored
// on cleanup.
type stateAPIFixture struct {
	mgr    *SimulatorManager
	device *DeviceSimulator
	router *mux.Router
}

func newStateAPIFixture(t *testing.T) *stateAPIFixture {
	t.Helper()
	return newStateAPIFixtureN(t, 2)
}

// newStateAPIFixtureN is newStateAPIFixture with n interfaces, for tests
// that need more pending auto-reverts than two interfaces can hold.
func newStateAPIFixtureN(t *testing.T, n int) *stateAPIFixture {
	t.Helper()

	device := newStateAPIDevice(t, "test-device", n)

	mgr := &SimulatorManager{
		devices:          map[string]*DeviceSimulator{device.ID: device},
		deviceIPs:        map[string]struct{}{device.IP.String(): {}},
		deviceTypesByIP:  map[string]string{},
		resourcesCache:   map[string]*DeviceResources{},
		tunInterfacePool: map[string]*TunInterface{},
	}
	mgr.indexDeviceByIP(device)

	// Swap the package-level manager so the HTTP handler can reach the
	// fixture. Restored on cleanup so other tests aren't perturbed.
	t.Cleanup(swapGlobalManager(mgr))
	// Registered AFTER the swap cleanup so LIFO ordering drains pending
	// auto-revert goroutines BEFORE `manager` is restored — a fired
	// revert reads that global (invalidateLLDPServedCache), and sleeps
	// in tests give no happens-before edge against the restore (#417).
	t.Cleanup(func() { awaitAutoRevertsOrFail(t, mgr, device.IP.String()) })

	// Wire the state engine counters to the manager aggregates so the
	// /api/v1/gnmi/status integration test in this file can observe
	// state_events_emitted updates.
	if ic := device.metricsCycler.ifCounters.Load(); ic != nil && ic.State() != nil {
		ic.State().SetCounters(&mgr.gnmiStateEventsEmitted, &mgr.gnmiStateEventsDropped)
	}

	return &stateAPIFixture{mgr: mgr, device: device, router: setupRoutes()}
}

// newStateAPIDevice builds the fixture's device at 10.42.0.1 with n
// interfaces, all up, and an initialised interface state engine. It is
// not registered with any manager.
func newStateAPIDevice(t *testing.T, id string, n int) *DeviceSimulator {
	t.Helper()

	speeds := make([]uint64, n)
	for i := range speeds {
		speeds[i] = 1_000_000_000
	}
	res := buildTestResources(t, speeds)
	// Seed initial state values via JSON so the InterfaceState boot
	// value is predictable (all interfaces start UP). The JSON stores
	// IF-MIB integer enum: 1=UP for both ifAdminStatus.<N> at .7 and
	// ifOperStatus.<N> at .8. Tests that need DOWN start with a
	// programmatic SetOperStatus or a REST POST.
	for i := 1; i <= n; i++ {
		res.oidIndex.Store(fmt.Sprintf(".1.3.6.1.2.1.2.2.1.7.%d", i), "1")
		res.oidIndex.Store(fmt.Sprintf(".1.3.6.1.2.1.2.2.1.8.%d", i), "1")
	}

	device := &DeviceSimulator{
		ID:            id,
		IP:            net.IPv4(10, 42, 0, 1),
		metricsCycler: NewMetricsCycler(0, GetDeviceProfile(""), time.Now()),
	}
	device.metricsCycler.InitIfCountersWithScenario(res, 1, IfErrorClean)
	return device
}

var globalManagerSwapLock sync.Mutex

func swapGlobalManager(replacement *SimulatorManager) func() {
	globalManagerSwapLock.Lock()
	prev := manager
	manager = replacement
	return func() {
		manager = prev
		globalManagerSwapLock.Unlock()
	}
}

func TestSetOperStatus_HappyPath202(t *testing.T) {
	f := newStateAPIFixture(t)
	body := strings.NewReader(`{"status":"DOWN"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)

	if rr.Code != http.StatusAccepted {
		t.Fatalf("status: got %d, want 202; body=%s", rr.Code, rr.Body.String())
	}

	// State engine must reflect the mutation.
	ic := f.device.metricsCycler.ifCounters.Load()
	if got := ic.State().OperStatus(1); got != OperDown {
		t.Errorf("OperStatus(1) post-mutation: got %d, want OperDown(2)", got)
	}

	// SNMP path via GetDynamic must agree.
	if got := ic.GetDynamic(".1.3.6.1.2.1.2.2.1.8.1"); got != "2" {
		t.Errorf("SNMP ifOperStatus.1 post-mutation: got %q, want \"2\"", got)
	}

	// state_events_emitted bumped by 1 (one mutation; no listeners so
	// the broadcast Range iterates zero entries — emitted only counts
	// successful sends to listeners. With 0 listeners, emitted stays 0.
	// Add a listener and re-run to verify emitted increments.
	ch := make(chan StateChange, 16)
	ic.State().AddListener(ch)
	body = strings.NewReader(`{"status":"UP"}`)
	req = httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", body)
	rr = httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("revert: got %d, want 202", rr.Code)
	}
	select {
	case ev := <-ch:
		if ev.Oper != OperUp {
			t.Errorf("listener event Oper = %d, want OperUp", ev.Oper)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("listener did not receive event")
	}
	if atomic.LoadUint64(&f.mgr.gnmiStateEventsEmitted) == 0 {
		t.Errorf("gnmiStateEventsEmitted: got 0, want >= 1")
	}
}

func TestSetAdminStatus_HappyPath202(t *testing.T) {
	f := newStateAPIFixture(t)
	body := strings.NewReader(`{"status":"DOWN"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/2/admin-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)

	if rr.Code != http.StatusAccepted {
		t.Fatalf("status: got %d, want 202; body=%s", rr.Code, rr.Body.String())
	}
	ic := f.device.metricsCycler.ifCounters.Load()
	if got := ic.State().AdminStatus(2); got != AdminDown {
		t.Errorf("AdminStatus(2): got %d, want AdminDown(2)", got)
	}
	// oper-status FOLLOWS admin per RFC 2863 since add-snmp-set: the admin
	// POST goes through InterfaceState.ApplyAdminStatus, the same funnel SNMP
	// SET uses. Before that change this test asserted oper was untouched.
	if got := ic.State().OperStatus(2); got != OperDown {
		t.Errorf("OperStatus(2) should follow admin down: got %d, want OperDown", got)
	}
}

func TestSetOperStatus_UnknownDevice404(t *testing.T) {
	f := newStateAPIFixture(t)
	body := strings.NewReader(`{"status":"DOWN"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/192.168.99.99/interfaces/1/oper-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Errorf("status: got %d, want 404; body=%s", rr.Code, rr.Body.String())
	}
}

func TestSetOperStatus_UnknownIfIndex400(t *testing.T) {
	f := newStateAPIFixture(t)
	body := strings.NewReader(`{"status":"DOWN"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/99/oper-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400; body=%s", rr.Code, rr.Body.String())
	}
	// Body should include validIfIndexes for self-service.
	var body400 map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body400); err != nil {
		t.Fatalf("body not JSON: %v", err)
	}
	if _, ok := body400["validIfIndexes"]; !ok {
		t.Errorf("400 body missing validIfIndexes key: %v", body400)
	}
}

func TestSetOperStatus_MalformedBody400(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"missing-status", `{}`},
		{"unknown-field", `{"status":"DOWN","wrong":"foo"}`},
		{"invalid-status", `{"status":"BANANA"}`},
		{"invalid-duration", `{"status":"DOWN","duration":"banana"}`},
		{"negative-duration", `{"status":"DOWN","duration":"-1s"}`},
		{"not-json", `not json`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newStateAPIFixture(t)
			req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", strings.NewReader(tc.body))
			rr := httptest.NewRecorder()
			f.router.ServeHTTP(rr, req)
			if rr.Code != http.StatusBadRequest {
				t.Errorf("status: got %d, want 400; body=%s", rr.Code, rr.Body.String())
			}
		})
	}
}

// waitRevertsDone blocks until every auto-revert goroutine for ip has
// exited, WITHOUT cancelling pending timers (unlike
// awaitAutoRevertsForDevice): tests use it to let a scheduled revert
// fire naturally and then assert on its complete effects — including
// ones with no observable event (a snapshot revert that no-ops) and
// counter increments that Broadcast performs AFTER the listener send.
// The atomic counter load is the happens-before edge; the sleep is
// only backoff, not synchronisation.
func waitRevertsDone(t *testing.T, mgr *SimulatorManager, ip string) {
	t.Helper()
	counter := mgr.revertCounterFor(ip)
	deadline := time.Now().Add(5 * time.Second)
	for counter.Load() > 0 {
		if time.Now().After(deadline) {
			t.Fatal("auto-revert goroutines did not exit within 5s")
		}
		time.Sleep(time.Millisecond)
	}
}

// awaitAutoRevertsOrFail runs awaitAutoRevertsForDevice and fails the test,
// naming ip and the revert goroutines still counted, if it has not returned
// within 5s. The drain cancels every pending timer first, so on a correct
// build it waits only for fires already in flight; a goroutine it cannot
// reach, such as a superseded timer nobody cancelled, would otherwise hang
// until the package timeout with no assertion message.
func awaitAutoRevertsOrFail(t *testing.T, mgr *SimulatorManager, ip string) {
	t.Helper()
	done := make(chan struct{})
	go func() { mgr.awaitAutoRevertsForDevice(ip); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("awaitAutoRevertsForDevice(%s) still waiting after 5s: %d revert goroutine(s) counted",
			ip, mgr.revertCounterFor(ip).Load())
	}
}

func TestSetOperStatus_DurationAutoReverts(t *testing.T) {
	f := newStateAPIFixture(t)
	// Listener so Broadcast counts; otherwise state_events_emitted is
	// unaffected (sync.Map.Range over zero listeners is the no-op path).
	ic := f.device.metricsCycler.ifCounters.Load()
	ch := make(chan StateChange, 16)
	ic.State().AddListener(ch)
	defer ic.State().RemoveListener(ch)
	f.mgr.gnmiSubsystemActive.Store(true)
	beforeEmitted := f.mgr.GetGnmiStatus().StateEventsEmitted

	body := strings.NewReader(`{"status":"DOWN","duration":"100ms"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status: got %d, want 202", rr.Code)
	}
	// Immediately after: DOWN.
	if got := ic.State().OperStatus(1); got != OperDown {
		t.Errorf("immediate post-POST: got %d, want OperDown", got)
	}
	// Await both broadcasts — the immediate DOWN, then the auto-revert
	// UP. A channel receive is a real happens-before edge with the
	// revert goroutine; the previous poll-with-sleep was not.
	for _, want := range []uint8{OperDown, OperUp} {
		select {
		case ev := <-ch:
			if ev.Oper != want {
				t.Fatalf("listener event Oper = %d, want %d", ev.Oper, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for Oper=%d event", want)
		}
	}
	if got := ic.State().OperStatus(1); got != OperUp {
		t.Fatalf("after revert event: OperStatus(1) = %d, want OperUp", got)
	}
	// Broadcast bumps state_events_emitted AFTER the listener send, so
	// receiving the event does not yet order the counter — wait for the
	// revert goroutine's exit before asserting the delta of exactly 2.
	waitRevertsDone(t, f.mgr, "10.42.0.1")
	afterEmitted := f.mgr.GetGnmiStatus().StateEventsEmitted
	if afterEmitted-beforeEmitted != 2 {
		t.Errorf("state_events_emitted: got delta %d, want 2 (one for DOWN, one for auto-revert UP)", afterEmitted-beforeEmitted)
	}
}

func TestGnmiStatus_IncludesStateEventCounters(t *testing.T) {
	f := newStateAPIFixture(t)
	// Mark gNMI subsystem active so listeners count is meaningful (the
	// handler short-circuits to 0 when inactive).
	f.mgr.gnmiSubsystemActive.Store(true)

	// Drive a state change so emitted increments. Need a listener so
	// the broadcast actually fans out and bumps the counter.
	ic := f.device.metricsCycler.ifCounters.Load()
	ch := make(chan StateChange, 16)
	ic.State().AddListener(ch)
	body := strings.NewReader(`{"status":"DOWN"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST failed: %d %s", rr.Code, rr.Body.String())
	}
	<-ch // drain

	req = httptest.NewRequest("GET", "/api/v1/gnmi/status", nil)
	rr = httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("gnmi/status GET: got %d", rr.Code)
	}
	var st GnmiStatus
	if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if st.StateEventsEmitted < 1 {
		t.Errorf("state_events_emitted: got %d, want >= 1", st.StateEventsEmitted)
	}
	if st.StateEventsDropped != 0 {
		t.Errorf("state_events_dropped: got %d, want 0", st.StateEventsDropped)
	}
}

func TestSetOperStatus_TESTINGStatusAccepted(t *testing.T) {
	f := newStateAPIFixture(t)
	body := strings.NewReader(`{"status":"TESTING"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status: got %d, want 202; body=%s", rr.Code, rr.Body.String())
	}
	ic := f.device.metricsCycler.ifCounters.Load()
	if got := ic.State().OperStatus(1); got != OperTesting {
		t.Errorf("OperStatus: got %d, want OperTesting(3)", got)
	}
}

// TestSetAdminStatus_SNMPCrossProtocol covers the spec scenario
// "Admin-status POST round-trips through SNMP" — assert SNMP
// ifAdminStatus.<N> returns the new value AND ifLastChange.<N> updates.
func TestSetAdminStatus_SNMPCrossProtocol(t *testing.T) {
	f := newStateAPIFixture(t)
	// Sleep past 1 TimeTick so ifLastChange will register a non-zero
	// value after the mutation. This is a WALL-CLOCK requirement
	// (TimeTicks tick at 10ms granularity — there is no event to wait
	// on), not a goroutine await; -race slowdown only widens the margin.
	// Kept per the race-testing spec's commented-sleep rule.
	time.Sleep(25 * time.Millisecond)
	body := strings.NewReader(`{"status":"DOWN"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/2/admin-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status: got %d, want 202", rr.Code)
	}
	ic := f.device.metricsCycler.ifCounters.Load()
	// SNMP ifAdminStatus.<N> at .7.<N>.
	if got := ic.GetDynamic(".1.3.6.1.2.1.2.2.1.7.2"); got != "2" {
		t.Errorf("SNMP ifAdminStatus.2: got %q, want \"2\" (DOWN)", got)
	}
	// SNMP ifLastChange.<N> at .9.<N> must now be > 0 (a real transition).
	if got := ic.GetDynamic(".1.3.6.1.2.1.2.2.1.9.2"); got == "0" {
		t.Errorf("SNMP ifLastChange.2: got \"0\", want non-zero (real transition happened)")
	}
}

// TestSetOperStatus_NoMetricsCycler503 covers the spec scenario gap
// "device exists but no state engine returns 503". Pre-patch this was
// uncovered.
func TestSetOperStatus_NoMetricsCycler503(t *testing.T) {
	// Build a fixture with a device that has NO metricsCycler.
	device := &DeviceSimulator{
		ID: "no-cycler-device",
		IP: net.IPv4(10, 42, 99, 1),
		// metricsCycler intentionally nil
	}
	mgr := &SimulatorManager{
		devices:          map[string]*DeviceSimulator{device.ID: device},
		deviceIPs:        map[string]struct{}{device.IP.String(): {}},
		deviceTypesByIP:  map[string]string{},
		resourcesCache:   map[string]*DeviceResources{},
		tunInterfacePool: map[string]*TunInterface{},
	}
	mgr.indexDeviceByIP(device)
	t.Cleanup(swapGlobalManager(mgr))
	router := setupRoutes()

	body := strings.NewReader(`{"status":"DOWN"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.99.1/interfaces/1/oper-status", body)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("status: got %d, want 503; body=%s", rr.Code, rr.Body.String())
	}
}

// TestSetOperStatus_DurationCapped covers the new maxRevertAfter bound.
// Duration > 24h must reject with 400.
func TestSetOperStatus_DurationCapped(t *testing.T) {
	f := newStateAPIFixture(t)
	body := strings.NewReader(`{"status":"DOWN","duration":"25h"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("status: got %d, want 400 for duration > 24h", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "maximum") {
		t.Errorf("error body should mention max: got %s", rr.Body.String())
	}
}

// TestSetOperStatus_DurationSnapshotsPreState verifies the new
// snapshot-based revert semantics: POST DOWN duration=100ms on an
// already-DOWN slot stays DOWN after the timer fires (no spurious flip
// to UP, which the old flip-to-opposite design would have produced).
func TestSetOperStatus_DurationSnapshotsPreState(t *testing.T) {
	f := newStateAPIFixture(t)
	ic := f.device.metricsCycler.ifCounters.Load()

	// Pre-state: flip ifIndex 1 to DOWN manually so the next POST
	// is an idempotent no-op at the immediate step.
	state := ic.State()
	setLinkVisible(state, 1, OperDown)

	// POST DOWN with duration: revert should keep it DOWN (snapshot).
	body := strings.NewReader(`{"status":"DOWN","duration":"100ms"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST: %d %s", rr.Code, rr.Body.String())
	}
	// The snapshot revert is a DOWN→DOWN no-op: no Broadcast, so there
	// is no event to wait on. Await the revert goroutine's natural exit
	// instead (must not use awaitAutoRevertsForDevice here — that would
	// CANCEL the pending revert and pass this test vacuously).
	waitRevertsDone(t, f.mgr, "10.42.0.1")
	if got := state.OperStatus(1); got != OperDown {
		t.Errorf("snapshot revert: got %d, want OperDown (pre-state was DOWN; revert must NOT flip to UP)", got)
	}
}

// TestSetOperStatus_DurationCancelsPriorTimer covers the
// duplicate-POST-cancels-prior contract.
func TestSetOperStatus_DurationCancelsPriorTimer(t *testing.T) {
	f := newStateAPIFixture(t)
	ic := f.device.metricsCycler.ifCounters.Load()
	ch := make(chan StateChange, 16)
	ic.State().AddListener(ch)
	defer ic.State().RemoveListener(ch)

	// First POST: DOWN with 1s duration (would revert to UP — but is
	// always cancelled by POST #2 and never awaited, so the width is
	// free). The wide window keeps the 50ms scheduling gap below safe
	// even under race-detector/CI-runner stalls; at 200ms a >150ms
	// stall let the first revert fire UP and break the event sequence.
	body := strings.NewReader(`{"status":"DOWN","duration":"1s"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("first POST: %d", rr.Code)
	}
	first := revertTimerFor(f.mgr, revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: true})
	if first == nil {
		t.Fatal("first POST registered no revert")
	}
	// Second POST 50ms later: TESTING with 200ms duration. Should
	// cancel the first revert AND register a new one that inherits its
	// destination, the value before the chain = OperUp.
	//
	// This sleep is a SCHEDULING GAP, not an await: POST #2 must land
	// inside POST #1's 1s revert window (a relative-ordering margin;
	// there is no event to wait on). Kept per the race-testing spec's
	// commented-sleep rule.
	time.Sleep(50 * time.Millisecond)
	body = strings.NewReader(`{"status":"TESTING","duration":"200ms"}`)
	req = httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", body)
	rr = httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("second POST: %d", rr.Code)
	}
	// The first revert restores the same value the second one does, so
	// the event values cannot show a failed cancellation. Its timer can.
	if !first.done.Load() {
		t.Error("first revert not cancelled by the second POST")
	}
	// Await the deterministic event sequence: DOWN (POST #1), TESTING
	// (POST #2), then the second revert's UP (the value before the
	// chain). Receiving the final UP is the happens-before edge with the
	// surviving revert goroutine.
	for _, want := range []uint8{OperDown, OperTesting, OperUp} {
		select {
		case ev := <-ch:
			if ev.Oper != want {
				t.Fatalf("listener event Oper = %d, want %d", ev.Oper, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for Oper=%d event", want)
		}
	}
	if got := ic.State().OperStatus(1); got != OperUp {
		t.Errorf("after second-POST revert: got %d, want OperUp (the value before the chain)", got)
	}
}

// TestSetOperStatus_EndpointAvailableUnderAggressiveScenario covers the
// "endpoint available regardless of -if-flap-scenario" requirement.
func TestSetOperStatus_EndpointAvailableUnderAggressiveScenario(t *testing.T) {
	f := newStateAPIFixture(t)
	// Set the device's flap scenario to aggressive (post-creation
	// mutation; production normally sets this at AddDevice time).
	f.device.IfFlapScenario = string(IfFlapAggressive)

	body := strings.NewReader(`{"status":"DOWN"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Errorf("endpoint should work under aggressive scenario: got %d", rr.Code)
	}
}

// TestCancelAutoRevertsForDevice covers the device-lifecycle hook —
// pending revert timers are cancelled when the device is being torn
// down.
func TestCancelAutoRevertsForDevice(t *testing.T) {
	f := newStateAPIFixture(t)
	body := strings.NewReader(`{"status":"DOWN","duration":"1h"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST: %d", rr.Code)
	}
	// Verify timer is registered.
	count := revertEntries(f.mgr)
	if count != 1 {
		t.Errorf("revertTimers entries: got %d, want 1", count)
	}
	rt := revertTimerFor(f.mgr, revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: true})
	// Cancel as device.Stop would.
	f.mgr.cancelAutoRevertsForDevice("10.42.0.1")
	// `done` pre-empts a goroutine already past its select; without it a
	// fire racing the teardown mutates an orphaned state engine.
	if !rt.done.Load() {
		t.Error("cancelled timer's done is false: a fire past its select still mutates")
	}
	count = revertEntries(f.mgr)
	if count != 0 {
		t.Errorf("revertTimers entries after cancel: got %d, want 0", count)
	}
	// The cancel frees the slots at once, so a device recreated at the same
	// IP starts with its full cap.
	if n := revertPendingFor(f.mgr, "10.42.0.1"); n != 0 {
		t.Errorf("pending reverts after cancel: got %d, want 0", n)
	}
}

// TestAwaitAutoReverts_BlocksUntilFireCompletes pins the #417 drain
// contract: awaitAutoRevertsForDevice must not return while a fired
// revert goroutine is still executing (blocked in the notify hook),
// and must return once it exits. Channel-synchronised, no ordering
// sleeps.
func TestAwaitAutoReverts_BlocksUntilFireCompletes(t *testing.T) {
	f := newStateAPIFixture(t)
	ic := f.device.metricsCycler.ifCounters.Load()
	state := ic.State()

	// The hook fires for the initial POST mutation (call 1) and the
	// revert (call 2); only the revert must block.
	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	state.SetNotify(func(StateChange) {
		if calls.Add(1) == 2 {
			close(entered)
			<-release
		}
	})

	body := strings.NewReader(`{"status":"DOWN","duration":"20ms"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST: %d %s", rr.Code, rr.Body.String())
	}

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("revert never reached the notify hook")
	}

	drained := make(chan struct{})
	go func() {
		f.mgr.awaitAutoRevertsForDevice("10.42.0.1")
		close(drained)
	}()

	// Positive-hold: with the revert goroutine blocked in the hook, the
	// drain must not have returned.
	select {
	case <-drained:
		t.Fatal("drain returned while the revert goroutine was still executing")
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	select {
	case <-drained:
	case <-time.After(5 * time.Second):
		t.Fatal("drain did not return after the revert goroutine exited")
	}
}

// TestAwaitAutoReverts_EmptyReturnsImmediately covers the no-pending
// case, including a pending timer for a DIFFERENT device (key mismatch
// must not be claimed or awaited).
func TestAwaitAutoReverts_EmptyReturnsImmediately(t *testing.T) {
	f := newStateAPIFixture(t)

	// Nothing pending at all.
	done := make(chan struct{})
	go func() {
		f.mgr.awaitAutoRevertsForDevice("10.42.0.1")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("drain blocked with no pending timers")
	}

	// A pending 1h timer for the fixture device must not block a drain
	// for a different IP.
	body := strings.NewReader(`{"status":"DOWN","duration":"1h"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST: %d", rr.Code)
	}
	done = make(chan struct{})
	go func() {
		f.mgr.awaitAutoRevertsForDevice("10.42.0.99")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("drain for a different device blocked on the fixture device's timer")
	}
	// The fixture cleanup drains the real pending timer.
}

// TestAutoRevertChain_PostWaitsForInFlightFire pins that a timed POST on a
// device waits while a fired revert on it is mid-broadcast, and then starts
// a fresh chain from the restored value. Before the device lock the POST
// superseded the entry of a goroutine already past its CAS, which only the
// drain's per-device counter barrier could still see. That state no longer
// arises: the goroutine holds ifRevertMu from its CAS to its mutation's end.
func TestAutoRevertChain_PostWaitsForInFlightFire(t *testing.T) {
	f := newStateAPIFixture(t)
	state := f.device.metricsCycler.ifCounters.Load().State()
	key := revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: true}

	// Block ONLY the revert-to-UP fire; DOWN transitions pass so the
	// POST handlers are never blocked by their own initial mutation.
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	state.SetNotify(func(evt StateChange) {
		if evt.Oper == OperUp {
			once.Do(func() { close(entered) })
			<-release
		}
	})

	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	// Registered after the fixture's drain, so it runs first on a failure
	// path and the drain does not wait on a hook that is never released.
	t.Cleanup(unblock)

	mustPostState(t, f, "oper-status", 1, `{"status":"DOWN","duration":"20ms"}`)
	first := revertTimerFor(f.mgr, key)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("revert never reached the notify hook")
	}

	second := postStateAsync(f, "oper-status", 1, `{"status":"DOWN","duration":"1h"}`)
	// Positive hold: the POST must wait for the fire that holds the lock.
	select {
	case rr := <-second:
		t.Fatalf("POST returned %d while a fired revert was mid-broadcast", rr.Code)
	case <-time.After(100 * time.Millisecond):
	}

	unblock()
	select {
	case rr := <-second:
		if rr.Code != http.StatusAccepted {
			t.Fatalf("POST after the fire: got %d, want 202; body=%s", rr.Code, rr.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("POST never ran after the fire completed")
	}
	<-first.finished

	if got := state.Snapshot(1).Link; got != OperDown {
		t.Errorf("link: got %d, want down (the POST after the fire)", got)
	}
	if got := revertToFor(t, f.mgr, key); got != OperUp {
		t.Errorf("revert target: got %d, want up (the value the fire restored)", got)
	}
}

// TestAwaitAutoReverts_CancelledPathSignalsExit pins that the cancelled
// branch (no mutation, no broadcast) also closes `finished`: draining a
// long-duration pending revert returns promptly instead of waiting out
// the timer.
func TestAwaitAutoReverts_CancelledPathSignalsExit(t *testing.T) {
	f := newStateAPIFixture(t)
	body := strings.NewReader(`{"status":"DOWN","duration":"1h"}`)
	req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/1/oper-status", body)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST: %d", rr.Code)
	}
	done := make(chan struct{})
	go func() {
		f.mgr.awaitAutoRevertsForDevice("10.42.0.1")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("drain did not return promptly on the cancelled path")
	}
	// Claimed entry was removed by the drain.
	count := revertEntries(f.mgr)
	if count != 0 {
		t.Errorf("revertTimers entries after drain: got %d, want 0", count)
	}
}

// ── per-device auto-revert cap ────────────────────────────────────────────

// revertEntries, revertPendingFor and revertTimerFor are the only test
// reads of the revert registry, so its representation lives in one place.
func revertEntries(mgr *SimulatorManager) int {
	mgr.revertMu.Lock()
	defer mgr.revertMu.Unlock()
	n := 0
	for _, pending := range mgr.revertTimers {
		n += len(pending)
	}
	return n
}

func revertPendingFor(mgr *SimulatorManager, ip string) int {
	mgr.revertMu.Lock()
	defer mgr.revertMu.Unlock()
	return len(mgr.revertTimers[ip])
}

func revertTimerFor(mgr *SimulatorManager, key revertKey) *revertTimer {
	mgr.revertMu.Lock()
	defer mgr.revertMu.Unlock()
	return mgr.revertTimers[key.ip][key]
}

func postState(t *testing.T, f *stateAPIFixture, leaf string, ifIndex int, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", fmt.Sprintf("/api/v1/devices/10.42.0.1/interfaces/%d/%s", ifIndex, leaf), strings.NewReader(body))
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	return rr
}

// fillReverts registers a 1h auto-revert on every ifIndex in [from, to]
// of the given leaf.
func fillReverts(t *testing.T, f *stateAPIFixture, leaf string, from, to int) {
	t.Helper()
	for i := from; i <= to; i++ {
		if rr := postState(t, f, leaf, i, `{"status":"DOWN","duration":"1h"}`); rr.Code != http.StatusAccepted {
			t.Fatalf("fill %s ifIndex %d: got %d, want 202; body=%s", leaf, i, rr.Code, rr.Body.String())
		}
	}
}

// TestAutoRevertCap_RefusalChangesNothing pins that a 429 is checked
// BEFORE the mutation: the interface does not move and no listener hears
// anything. Checking the cap after the mutation broadcast a refused change
// and left it in place with no revert.
func TestAutoRevertCap_RefusalChangesNothing(t *testing.T) {
	for _, leaf := range []string{"oper-status", "admin-status"} {
		t.Run(leaf, func(t *testing.T) {
			f := newStateAPIFixtureN(t, 101)
			fillReverts(t, f, leaf, 1, 100)
			state := f.device.metricsCycler.ifCounters.Load().State()
			ch := make(chan StateChange, 16)
			state.AddListener(ch)
			defer state.RemoveListener(ch)

			rr := postState(t, f, leaf, 101, `{"status":"DOWN","duration":"30s"}`)
			if rr.Code != http.StatusTooManyRequests {
				t.Fatalf("status: got %d, want 429; body=%s", rr.Code, rr.Body.String())
			}
			if got := rr.Header().Get("Retry-After"); got != "" {
				t.Errorf("Retry-After: got %q, want none", got)
			}
			snap := state.Snapshot(101)
			if snap.Link != OperUp || snap.Admin != AdminUp || snap.Oper != OperUp {
				t.Errorf("ifIndex 101 after 429: link=%d admin=%d oper=%d, want all up", snap.Link, snap.Admin, snap.Oper)
			}
			// Broadcast is synchronous with the handler, so anything it sent
			// is already in the channel.
			if n := len(ch); n != 0 {
				t.Errorf("listener received %d events for a refused request, want 0", n)
			}
			if n := revertEntries(f.mgr); n != 100 {
				t.Errorf("revert entries: got %d, want 100", n)
			}
			if n := revertPendingFor(f.mgr, "10.42.0.1"); n != 100 {
				t.Errorf("pending reverts: got %d, want 100", n)
			}
		})
	}
}

// TestAutoRevertCap_SupersedeAtCapIsAccepted pins that replacing a pending
// revert takes no new slot, and that the replaced timer can no longer fire.
func TestAutoRevertCap_SupersedeAtCapIsAccepted(t *testing.T) {
	f := newStateAPIFixtureN(t, 100)
	if rr := postState(t, f, "oper-status", 1, `{"status":"DOWN","duration":"1h"}`); rr.Code != http.StatusAccepted {
		t.Fatalf("first POST: got %d", rr.Code)
	}
	key := revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: true}
	old := revertTimerFor(f.mgr, key)
	if old == nil {
		t.Fatal("first POST registered no revert")
	}
	fillReverts(t, f, "oper-status", 2, 100)

	rr := postState(t, f, "oper-status", 1, `{"status":"TESTING","duration":"1h"}`)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("supersede at cap: got %d, want 202; body=%s", rr.Code, rr.Body.String())
	}
	if !old.done.Load() {
		t.Error("superseded timer not cancelled: it can still fire and restore its stale snapshot")
	}
	if revertTimerFor(f.mgr, key) == old {
		t.Error("registry still holds the superseded timer")
	}
	if got := f.device.metricsCycler.ifCounters.Load().State().Snapshot(1).Link; got != OperTesting {
		t.Errorf("link after supersede: got %d, want testing", got)
	}
	if n := revertPendingFor(f.mgr, "10.42.0.1"); n != 100 {
		t.Errorf("pending reverts: got %d, want 100", n)
	}
	if got := revertToFor(t, f.mgr, key); got != OperUp {
		t.Errorf("revert target after supersede at cap: got %d, want up (pre-chain)", got)
	}
}

// TestAutoRevertCap_CountsBothLeaves pins that oper and admin reverts share
// one cap per device.
func TestAutoRevertCap_CountsBothLeaves(t *testing.T) {
	f := newStateAPIFixtureN(t, 51)
	fillReverts(t, f, "oper-status", 1, 50)
	fillReverts(t, f, "admin-status", 1, 50)
	if rr := postState(t, f, "oper-status", 51, `{"status":"DOWN","duration":"1h"}`); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("101st revert: got %d, want 429", rr.Code)
	}
}

// TestAutoRevertCap_ConcurrentSameKeyTakesOneSlot pins that racing POSTs on
// one new key are supersedes of each other, not one slot each.
func TestAutoRevertCap_ConcurrentSameKeyTakesOneSlot(t *testing.T) {
	f := newStateAPIFixtureN(t, 100)
	fillReverts(t, f, "oper-status", 1, 99)

	const racers = 8
	start := make(chan struct{})
	codes := make([]int, racers)
	var wg sync.WaitGroup
	for i := range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequest("POST", "/api/v1/devices/10.42.0.1/interfaces/100/oper-status", strings.NewReader(`{"status":"DOWN","duration":"1h"}`))
			rr := httptest.NewRecorder()
			f.router.ServeHTTP(rr, req)
			codes[i] = rr.Code
		}()
	}
	close(start)
	wg.Wait()
	for i, c := range codes {
		if c != http.StatusAccepted {
			t.Errorf("racer %d: got %d, want 202", i, c)
		}
	}
	if n := revertPendingFor(f.mgr, "10.42.0.1"); n != 100 {
		t.Errorf("pending reverts: got %d, want 100", n)
	}
	if n := revertEntries(f.mgr); n != 100 {
		t.Errorf("revert entries: got %d, want 100", n)
	}
}

// TestCancelAllAutoReverts_FreesEverySlot pins that the shutdown sweep
// cancels every pending revert and frees its slot at once, on every device.
func TestCancelAllAutoReverts_FreesEverySlot(t *testing.T) {
	f := newStateAPIFixtureN(t, 3)
	fillReverts(t, f, "oper-status", 1, 3)
	fillReverts(t, f, "admin-status", 1, 2)
	rt := revertTimerFor(f.mgr, revertKey{ip: "10.42.0.1", ifIndex: 2, isOper: false})
	// A reservation with no goroutine: nothing but the sweep can free it,
	// so a sweep that keeps the map fails here every run.
	if _, _, err := f.mgr.reserveAutoRevert(revertKey{ip: "10.42.0.99", ifIndex: 1, isOper: true}, time.Hour, nil); err != nil {
		t.Fatalf("reserve: %v", err)
	}

	f.mgr.cancelAllAutoReverts()

	if n := revertEntries(f.mgr); n != 0 {
		t.Errorf("revert entries after shutdown sweep: got %d, want 0", n)
	}
	if n := revertPendingFor(f.mgr, "10.42.0.1"); n != 0 {
		t.Errorf("pending reverts after shutdown sweep: got %d, want 0", n)
	}
	if !rt.done.Load() {
		t.Error("shutdown sweep left a timer's done false: a fire past its select still mutates")
	}
}

// TestAbandonAutoRevert_FreesTheReservation pins what the deferred guard in
// mutateInterfaceState does when a panic unwinds between reserveAutoRevert
// and runAutoRevert: the slot, the drain counter and `finished` all come
// back as if the goroutine had run and exited. No seam makes the state
// engine panic, so this drives the helper the guard calls.
func TestAbandonAutoRevert_FreesTheReservation(t *testing.T) {
	sm := &SimulatorManager{}
	key := revertKey{ip: "10.42.0.9", ifIndex: 1, isOper: true}
	rt, _, err := sm.reserveAutoRevert(key, time.Hour, nil)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}

	sm.abandonAutoRevert(key, rt)

	if n := revertPendingFor(sm, key.ip); n != 0 {
		t.Errorf("pending reverts after abandon: got %d, want 0", n)
	}
	if _, ok := sm.revertTimers[key.ip]; ok {
		t.Error("abandon left the device's empty inner map in revertTimers")
	}
	if n := sm.revertCounterFor(key.ip).Load(); n != 0 {
		t.Errorf("drain counter after abandon: got %d, want 0", n)
	}
	select {
	case <-rt.finished:
	default:
		t.Error("finished not closed: a drain that claimed the entry would wait for ever")
	}
	if !rt.done.Load() {
		t.Error("abandoned timer's done is false")
	}
	awaitAutoRevertsOrFail(t, sm, key.ip)
}

// TestAutoRevertCap_FiredRevertFreesSlot pins that a revert which fires
// gives its slot back.
func TestAutoRevertCap_FiredRevertFreesSlot(t *testing.T) {
	f := newStateAPIFixtureN(t, 101)
	state := f.device.metricsCycler.ifCounters.Load().State()
	ch := make(chan StateChange, 256)
	state.AddListener(ch)
	defer state.RemoveListener(ch)

	if rr := postState(t, f, "oper-status", 1, `{"status":"DOWN","duration":"20ms"}`); rr.Code != http.StatusAccepted {
		t.Fatalf("short POST: got %d", rr.Code)
	}
	fillReverts(t, f, "oper-status", 2, 100)

	timeout := time.After(5 * time.Second)
	for fired := false; !fired; {
		select {
		case ev := <-ch:
			fired = ev.IfIndex == 1 && ev.Oper == OperUp
		case <-timeout:
			t.Fatal("ifIndex 1 revert never fired")
		}
	}
	// The slot is released in the goroutine's defer, after the broadcast.
	deadline := time.Now().Add(5 * time.Second)
	for revertPendingFor(f.mgr, "10.42.0.1") != 99 {
		if time.Now().After(deadline) {
			t.Fatalf("pending reverts after fire: got %d, want 99", revertPendingFor(f.mgr, "10.42.0.1"))
		}
		time.Sleep(time.Millisecond)
	}
	if rr := postState(t, f, "oper-status", 101, `{"status":"DOWN","duration":"1h"}`); rr.Code != http.StatusAccepted {
		t.Fatalf("new key after a fire: got %d, want 202", rr.Code)
	}
}

// TestAutoRevert_DurationCountsFromTheMutation pins that the revert delay
// starts once the POST has applied and broadcast its change, not at the
// reservation before it: a slow broadcast must not eat the window the
// caller asked for.
func TestAutoRevert_DurationCountsFromTheMutation(t *testing.T) {
	f := newStateAPIFixture(t)
	state := f.device.metricsCycler.ifCounters.Load().State()
	const window = 100 * time.Millisecond
	var once sync.Once
	// broadcastDone is stamped when the POST's broadcast ends. runAutoRevert
	// arms the timer after that, so this instant is never later than the
	// arming. An instant taken after the POST returns is later, and made the
	// bound below fail by that gap.
	broadcastDone := make(chan time.Time, 1)
	state.SetNotify(func(evt StateChange) {
		if evt.Oper == OperDown {
			// The POST's own broadcast outlasts the whole window.
			once.Do(func() {
				time.Sleep(2 * window)
				broadcastDone <- time.Now()
			})
		}
	})
	defer state.SetNotify(nil)
	ch := make(chan StateChange, 16)
	state.AddListener(ch)
	defer state.RemoveListener(ch)

	if rr := postState(t, f, "oper-status", 1, `{"status":"DOWN","duration":"100ms"}`); rr.Code != http.StatusAccepted {
		t.Fatalf("POST: got %d", rr.Code)
	}
	var start time.Time
	select {
	case start = <-broadcastDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the POST's broadcast never reached the notify hook")
	}
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Oper != OperUp {
				continue
			}
			// A timer never fires early, so the lower bound is exact.
			if held := time.Since(start); held < window {
				t.Fatalf("link held down %v after the POST's broadcast, want at least %v", held, window)
			}
			return
		case <-timeout:
			t.Fatal("revert never fired")
		}
	}
}

// ── delete between lookup and reservation ─────────────────────────────────

// standAtIfStateLookup installs ifStateLookupProbe for one test. The first
// POST that reaches the probe signals reached and blocks until release
// closes. Later POSTs pass straight through.
func standAtIfStateLookup(t *testing.T) (reached <-chan struct{}, release chan<- struct{}) {
	t.Helper()
	return standAtProbe(t, &ifStateLookupProbe)
}

// standAtProbe installs probe for one test, with the behaviour described
// at standAtIfStateLookup.
func standAtProbe(t *testing.T, probe *func()) (reached <-chan struct{}, release chan<- struct{}) {
	t.Helper()
	r := make(chan struct{})
	rel := make(chan struct{})
	var first atomic.Bool
	prev := *probe
	*probe = func() {
		if first.CompareAndSwap(false, true) {
			close(r)
			<-rel
		}
	}
	t.Cleanup(func() { *probe = prev })
	return r, rel
}

// postStateAsync serves one POST on its own goroutine and hands back the
// recorder once the handler has returned.
func postStateAsync(f *stateAPIFixture, leaf string, ifIndex int, body string) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest("POST", fmt.Sprintf("/api/v1/devices/10.42.0.1/interfaces/%d/%s", ifIndex, leaf), strings.NewReader(body))
		rr := httptest.NewRecorder()
		f.router.ServeHTTP(rr, req)
		done <- rr
	}()
	return done
}

func assertAllUp(t *testing.T, state *InterfaceState, ifIndex int) {
	t.Helper()
	snap := state.Snapshot(ifIndex)
	if snap.Link != OperUp || snap.Admin != AdminUp || snap.Oper != OperUp {
		t.Errorf("deleted device ifIndex %d: link=%d admin=%d oper=%d, want all up", ifIndex, snap.Link, snap.Admin, snap.Oper)
	}
}

// TestAutoRevert_DeleteBetweenLookupAndReserveLeavesNothing pins that a
// duration POST whose device is deleted and recreated between the lookup
// and the reservation answers 404 and leaves no pending revert. Without
// the recheck the reservation landed after the delete's sweep, so the
// recreated device started one slot short and the orphan later fired on
// the deleted device's state engine.
func TestAutoRevert_DeleteBetweenLookupAndReserveLeavesNothing(t *testing.T) {
	for _, leaf := range []string{"oper-status", "admin-status"} {
		t.Run(leaf, func(t *testing.T) {
			f := newStateAPIFixtureN(t, 100)
			old := f.device
			// Stop returns early on a hand-built device that is not running
			// and has no servers, and would then never run the sweep.
			old.running = true
			oldState := old.metricsCycler.ifCounters.Load().State()

			reached, release := standAtIfStateLookup(t)
			done := postStateAsync(f, leaf, 1, `{"status":"DOWN","duration":"24h"}`)
			<-reached

			if err := f.mgr.DeleteDevice(old.ID); err != nil {
				t.Fatalf("DeleteDevice: %v", err)
			}
			nd := newStateAPIDevice(t, "test-device-2", 100)
			f.mgr.mu.Lock()
			f.mgr.devices[nd.ID] = nd
			f.mgr.deviceIPs[nd.IP.String()] = struct{}{}
			f.mgr.indexDeviceByIP(nd)
			f.mgr.mu.Unlock()

			close(release)
			rr := <-done

			if rr.Code != http.StatusNotFound {
				t.Fatalf("POST racing the delete: got %d, want 404; body=%s", rr.Code, rr.Body.String())
			}
			if n := revertPendingFor(f.mgr, "10.42.0.1"); n != 0 {
				t.Errorf("pending reverts on the recreated device: got %d, want 0", n)
			}
			assertAllUp(t, oldState, 1)

			fillReverts(t, f, leaf, 1, 100)
			if n := revertPendingFor(f.mgr, "10.42.0.1"); n != 100 {
				t.Errorf("pending reverts after filling the recreated device: got %d, want 100", n)
			}
		})
	}
}

// TestAutoRevert_DeleteWaitsForCheckAndReserve pins the sm.mu read lock
// around the device check and the reservation. A DeleteDevice that starts
// after the check passed waits until the reservation is made, and its
// sweep then removes it. Without the lock the delete ran in between, and
// the reservation landed after the sweep and outlived the device.
func TestAutoRevert_DeleteWaitsForCheckAndReserve(t *testing.T) {
	f := newStateAPIFixtureN(t, 100)
	old := f.device
	// Stop returns early on a hand-built device that is not running.
	old.running = true

	reached, release := standAtProbe(t, &ifStateReserveProbe)
	done := postStateAsync(f, "oper-status", 1, `{"status":"DOWN","duration":"24h"}`)
	<-reached

	deleted := make(chan error, 1)
	go func() { deleted <- f.mgr.DeleteDevice(old.ID) }()
	early := false
	select {
	case <-deleted:
		early = true
		t.Error("DeleteDevice returned while a POST held the check-and-reserve section")
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	select {
	case rr := <-done:
		if rr.Code != http.StatusAccepted {
			t.Errorf("POST that passed the check: got %d, want 202; body=%s", rr.Code, rr.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("POST did not return after release")
	}
	if !early {
		select {
		case err := <-deleted:
			if err != nil {
				t.Fatalf("DeleteDevice: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("DeleteDevice did not return after the POST released the lock")
		}
	}

	if n := revertPendingFor(f.mgr, "10.42.0.1"); n != 0 {
		t.Errorf("pending reverts after the delete: got %d, want 0", n)
	}
}

// TestAutoRevert_DeleteAllBetweenLookupAndReserveLeavesNothing is the same
// race against DeleteAllDevices, which unindexes under sm.mu and sweeps
// later, outside it.
func TestAutoRevert_DeleteAllBetweenLookupAndReserveLeavesNothing(t *testing.T) {
	f := newStateAPIFixtureN(t, 2)
	old := f.device
	old.running = true
	oldState := old.metricsCycler.ifCounters.Load().State()

	reached, release := standAtIfStateLookup(t)
	done := postStateAsync(f, "oper-status", 1, `{"status":"DOWN","duration":"24h"}`)
	<-reached

	if err := f.mgr.DeleteAllDevices(); err != nil {
		t.Fatalf("DeleteAllDevices: %v", err)
	}

	close(release)
	rr := <-done

	if rr.Code != http.StatusNotFound {
		t.Fatalf("POST racing the delete: got %d, want 404; body=%s", rr.Code, rr.Body.String())
	}
	if n := revertPendingFor(f.mgr, "10.42.0.1"); n != 0 {
		t.Errorf("pending reverts after DeleteAllDevices: got %d, want 0", n)
	}
	assertAllUp(t, oldState, 1)
}

// TestAutoRevert_StalePostDoesNotSupersedeLiveRevert pins that a POST
// whose device was deleted while it stood between the lookup and the
// reservation cannot replace a revert the recreated device already holds
// on the same key. A reservation before the identity check cancelled the
// live timer as a supersede and only then answered 404, leaving the
// recreated device moved with no revert pending.
func TestAutoRevert_StalePostDoesNotSupersedeLiveRevert(t *testing.T) {
	for _, leaf := range []string{"oper-status", "admin-status"} {
		t.Run(leaf, func(t *testing.T) {
			f := newStateAPIFixtureN(t, 2)
			old := f.device
			old.running = true
			oldState := old.metricsCycler.ifCounters.Load().State()

			reached, release := standAtIfStateLookup(t)
			done := postStateAsync(f, leaf, 1, `{"status":"DOWN","duration":"24h"}`)
			<-reached

			if err := f.mgr.DeleteDevice(old.ID); err != nil {
				t.Fatalf("DeleteDevice: %v", err)
			}
			nd := newStateAPIDevice(t, "test-device-2", 2)
			f.mgr.mu.Lock()
			f.mgr.devices[nd.ID] = nd
			f.mgr.deviceIPs[nd.IP.String()] = struct{}{}
			f.mgr.indexDeviceByIP(nd)
			f.mgr.mu.Unlock()

			if rr := postState(t, f, leaf, 1, `{"status":"DOWN","duration":"24h"}`); rr.Code != http.StatusAccepted {
				t.Fatalf("POST on the recreated device: got %d, want 202; body=%s", rr.Code, rr.Body.String())
			}
			key := revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: leaf == "oper-status"}
			live := revertTimerFor(f.mgr, key)

			close(release)
			rr := <-done

			if rr.Code != http.StatusNotFound {
				t.Errorf("stale POST: got %d, want 404; body=%s", rr.Code, rr.Body.String())
			}
			if got := revertTimerFor(f.mgr, key); got != live {
				t.Errorf("live revert entry replaced by the stale POST")
			}
			if live.done.Load() {
				t.Errorf("live revert timer cancelled by the stale POST")
			}
			if n := revertPendingFor(f.mgr, "10.42.0.1"); n != 1 {
				t.Errorf("pending reverts on the recreated device: got %d, want 1", n)
			}
			assertAllUp(t, oldState, 1)
		})
	}
}

// chainLeafUp returns the up value of a leaf, so a chain test can run
// against both endpoints.
func chainLeafUp(leaf string) uint8 {
	if leaf == "oper-status" {
		return OperUp
	}
	return AdminUp
}

// mustPostState fails the test unless the POST answers 202.
func mustPostState(t *testing.T, f *stateAPIFixture, leaf string, ifIndex int, body string) {
	t.Helper()
	if rr := postState(t, f, leaf, ifIndex, body); rr.Code != http.StatusAccepted {
		t.Fatalf("POST %s %s: got %d, want 202; body=%s", leaf, body, rr.Code, rr.Body.String())
	}
}

// revertToFor reads the restore target of key's pending revert, failing
// the test when none is pending.
func revertToFor(t *testing.T, mgr *SimulatorManager, key revertKey) uint8 {
	t.Helper()
	mgr.revertMu.Lock()
	defer mgr.revertMu.Unlock()
	rt := mgr.revertTimers[key.ip][key]
	if rt == nil {
		t.Fatalf("no pending revert for %+v", key)
	}
	return rt.revertTo
}

// awaitOperEvent receives listener events until one carries want.
func awaitOperEvent(t *testing.T, ch <-chan StateChange, want uint8) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Oper == want {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for Oper=%d event", want)
		}
	}
}

// TestAutoRevertChain_SupersedeInheritsTarget pins that a timed POST which
// supersedes a pending revert restores the value from before the chain,
// not the value the first POST set.
func TestAutoRevertChain_SupersedeInheritsTarget(t *testing.T) {
	for _, leaf := range []string{"oper-status", "admin-status"} {
		t.Run(leaf, func(t *testing.T) {
			f := newStateAPIFixture(t)
			mustPostState(t, f, leaf, 1, `{"status":"DOWN","duration":"1h"}`)
			mustPostState(t, f, leaf, 1, `{"status":"TESTING","duration":"1h"}`)
			key := revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: leaf == "oper-status"}
			if got, want := revertToFor(t, f.mgr, key), chainLeafUp(leaf); got != want {
				t.Errorf("revert target: got %d, want %d (pre-chain)", got, want)
			}
		})
	}
}

// TestAutoRevertChain_OppositeDirectionInherits pins that a supersede in
// the opposite direction keeps the chain's destination too.
func TestAutoRevertChain_OppositeDirectionInherits(t *testing.T) {
	for _, leaf := range []string{"oper-status", "admin-status"} {
		t.Run(leaf, func(t *testing.T) {
			f := newStateAPIFixture(t)
			mustPostState(t, f, leaf, 1, `{"status":"DOWN","duration":"1h"}`)
			mustPostState(t, f, leaf, 1, `{"status":"UP","duration":"1h"}`)
			key := revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: leaf == "oper-status"}
			if got, want := revertToFor(t, f.mgr, key), chainLeafUp(leaf); got != want {
				t.Errorf("revert target: got %d, want %d (pre-chain)", got, want)
			}
		})
	}
}

// TestAutoRevertChain_SequentialEndsAtPreChainState pins the issue's
// sequence run back to back: the interface ends up, not stuck at the first
// POST's DOWN.
func TestAutoRevertChain_SequentialEndsAtPreChainState(t *testing.T) {
	f := newStateAPIFixture(t)
	state := f.device.metricsCycler.ifCounters.Load().State()
	ch := make(chan StateChange, 16)
	state.AddListener(ch)
	defer state.RemoveListener(ch)

	mustPostState(t, f, "oper-status", 1, `{"status":"DOWN","duration":"1h"}`)
	mustPostState(t, f, "oper-status", 1, `{"status":"TESTING","duration":"100ms"}`)
	awaitOperEvent(t, ch, OperUp)
	// The event is delivered inside the revert's broadcast. The goroutine
	// releases its entry only after that, so wait for the release.
	awaitRevertReleased(t, f.mgr, revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: true})

	if got := state.Snapshot(1).Link; got != OperUp {
		t.Errorf("link after the chain ended: got %d, want up", got)
	}
	if n := revertPendingFor(f.mgr, "10.42.0.1"); n != 0 {
		t.Errorf("pending reverts after the chain ended: got %d, want 0", n)
	}
}

// awaitRevertReleased waits until key has no pending entry. A fired
// goroutine releases its entry after its broadcast.
func awaitRevertReleased(t *testing.T, mgr *SimulatorManager, key revertKey) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for revertTimerFor(mgr, key) != nil {
		if time.Now().After(deadline) {
			t.Fatalf("revert for %+v never released its entry", key)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestAutoRevertChain_FiredChainStartsFresh pins that a chain ends when its
// timer fires: the next timed POST snapshots the slot as it then is.
func TestAutoRevertChain_FiredChainStartsFresh(t *testing.T) {
	f := newStateAPIFixture(t)
	state := f.device.metricsCycler.ifCounters.Load().State()
	ch := make(chan StateChange, 16)
	state.AddListener(ch)
	defer state.RemoveListener(ch)
	key := revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: true}

	mustPostState(t, f, "oper-status", 1, `{"status":"DOWN","duration":"100ms"}`)
	awaitOperEvent(t, ch, OperUp)
	awaitRevertReleased(t, f.mgr, key)

	mustPostState(t, f, "oper-status", 1, `{"status":"DOWN"}`)
	mustPostState(t, f, "oper-status", 1, `{"status":"TESTING","duration":"1h"}`)
	if got := revertToFor(t, f.mgr, key); got != OperDown {
		t.Errorf("revert target of a new chain: got %d, want down (the slot when it started)", got)
	}
}

// TestAutoRevertChain_PlainPostDoesNotResetTarget pins that a POST without
// duration inside a chain leaves the chain's destination alone.
func TestAutoRevertChain_PlainPostDoesNotResetTarget(t *testing.T) {
	for _, leaf := range []string{"oper-status", "admin-status"} {
		t.Run(leaf, func(t *testing.T) {
			f := newStateAPIFixture(t)
			mustPostState(t, f, leaf, 1, `{"status":"DOWN","duration":"1h"}`)
			mustPostState(t, f, leaf, 1, `{"status":"TESTING"}`)
			mustPostState(t, f, leaf, 1, `{"status":"DOWN","duration":"1h"}`)
			key := revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: leaf == "oper-status"}
			if got, want := revertToFor(t, f.mgr, key), chainLeafUp(leaf); got != want {
				t.Errorf("revert target: got %d, want %d (pre-chain)", got, want)
			}
		})
	}
}

// TestAutoRevertChain_LeavesChainIndependently pins that the oper and admin
// chains of one ifIndex do not share a destination.
func TestAutoRevertChain_LeavesChainIndependently(t *testing.T) {
	f := newStateAPIFixture(t)
	mustPostState(t, f, "oper-status", 1, `{"status":"DOWN","duration":"1h"}`)
	mustPostState(t, f, "admin-status", 1, `{"status":"DOWN","duration":"1h"}`)
	mustPostState(t, f, "oper-status", 1, `{"status":"UP","duration":"1h"}`)
	if got := revertToFor(t, f.mgr, revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: true}); got != OperUp {
		t.Errorf("oper revert target: got %d, want up", got)
	}
	if got := revertToFor(t, f.mgr, revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: false}); got != AdminUp {
		t.Errorf("admin revert target: got %d, want up", got)
	}
}

// TestAutoRevertChain_ConcurrentLastRegistrantOwnsState forces the issue's
// interleaving: A has reserved and not yet mutated when B arrives. B must
// wait for A, so the visible state and the pending timer are both B's.
// Without the device lock B mutates while A is held, A's DOWN lands last,
// and only B's 10s timer exists to end it.
func TestAutoRevertChain_ConcurrentLastRegistrantOwnsState(t *testing.T) {
	f := newStateAPIFixture(t)
	state := f.device.metricsCycler.ifCounters.Load().State()
	key := revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: true}

	reached, release := standAtProbe(t, &ifStateMutateProbe)
	a := postStateAsync(f, "oper-status", 1, `{"status":"DOWN","duration":"1h"}`)
	<-reached
	b := postStateAsync(f, "oper-status", 1, `{"status":"TESTING","duration":"10s"}`)
	// A SCHEDULING GAP, not an await: there is no event for "B is
	// blocked on the lock". Without the lock B completes inside it.
	time.Sleep(50 * time.Millisecond)
	close(release)
	for name, ch := range map[string]<-chan *httptest.ResponseRecorder{"A": a, "B": b} {
		if rr := <-ch; rr.Code != http.StatusAccepted {
			t.Fatalf("POST %s: got %d, want 202; body=%s", name, rr.Code, rr.Body.String())
		}
	}

	if got := state.Snapshot(1).Link; got != OperTesting {
		t.Errorf("link: got %d, want testing (the last registrant's)", got)
	}
	rt := revertTimerFor(f.mgr, key)
	if rt == nil {
		t.Fatal("no pending revert")
	}
	if rt.delay != 10*time.Second {
		t.Errorf("pending revert delay: got %v, want 10s (the last registrant's)", rt.delay)
	}
	if got := revertToFor(t, f.mgr, key); got != OperUp {
		t.Errorf("revert target: got %d, want up (pre-chain)", got)
	}
}

// TestAutoRevertChain_FireDuringPostDoesNotRestoreAfterIt pins that a
// timer which fires while a POST holds the device lock neither reverts
// during that POST nor restores after it. The POST is parked inside the
// lock at ifStateReserveProbe when the timer fires. A goroutine that skips
// the lock reverts while the POST is parked; one that runs its done CAS
// before taking the lock wins the CAS, waits, and restores after the POST.
func TestAutoRevertChain_FireDuringPostDoesNotRestoreAfterIt(t *testing.T) {
	f := newStateAPIFixture(t)
	state := f.device.metricsCycler.ifCounters.Load().State()
	key := revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: true}

	fired, releaseFire := standAtProbe(t, &autoRevertFireProbe)
	mustPostState(t, f, "oper-status", 1, `{"status":"DOWN","duration":"30ms"}`)
	first := revertTimerFor(f.mgr, key)
	if first == nil {
		t.Fatal("first POST registered no revert")
	}

	parked, releasePost := standAtProbe(t, &ifStateReserveProbe)
	b := postStateAsync(f, "oper-status", 1, `{"status":"TESTING","duration":"1h"}`)
	<-parked
	<-fired
	close(releaseFire)
	// A SCHEDULING GAP, not an await: there is no event for "the fired
	// goroutine is blocked on the lock". A goroutine that skips the lock
	// reverts inside it.
	time.Sleep(50 * time.Millisecond)
	if got := state.Snapshot(1).Link; got != OperDown {
		t.Errorf("link while the POST holds the lock: got %d, want down (the revert ran under a held lock)", got)
	}

	close(releasePost)
	if rr := <-b; rr.Code != http.StatusAccepted {
		t.Fatalf("second POST: got %d, want 202; body=%s", rr.Code, rr.Body.String())
	}
	<-first.finished

	if got := state.Snapshot(1).Link; got != OperTesting {
		t.Errorf("link: got %d, want testing (the fired revert must not restore after the POST)", got)
	}
	if got := revertToFor(t, f.mgr, key); got != OperUp {
		t.Errorf("revert target: got %d, want up (pre-chain)", got)
	}
}

// TestAutoRevertChain_SpentEntryStartsFreshChain pins that a timed POST
// which finds a FIRED entry still in the registry starts a fresh chain.
// A fired goroutine releases its entry after it unlocks ifRevertMu, so a
// POST in that gap finds an entry whose done is set. Inheriting from it
// would restore the fired destination even though a flap or a plain POST
// may have moved the slot since.
func TestAutoRevertChain_SpentEntryStartsFreshChain(t *testing.T) {
	sm := &SimulatorManager{}
	key := revertKey{ip: "10.42.0.9", ifIndex: 1, isOper: true}
	spent, _, err := sm.reserveAutoRevert(key, time.Hour, nil)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	sm.revertMu.Lock()
	spent.revertTo = OperUp
	sm.revertMu.Unlock()
	// The fire won its CAS; its entry is not yet released.
	spent.done.Store(true)

	rt, superseded, err := sm.reserveAutoRevert(key, time.Hour, nil)
	if err != nil {
		t.Fatalf("second reserve: %v", err)
	}
	if superseded {
		t.Error("a spent entry reported as a supersede, so the POST would not snapshot")
	}
	sm.revertMu.Lock()
	got := rt.revertTo
	sm.revertMu.Unlock()
	if got != 0 {
		t.Errorf("revert target inherited from a spent entry: got %d, want unset", got)
	}
	if n := revertPendingFor(sm, key.ip); n != 1 {
		t.Errorf("pending reverts: got %d, want 1 (the spent entry is replaced, not added to)", n)
	}
	sm.abandonAutoRevert(key, rt)
	sm.revertCounterFor(key.ip).Add(-1) // the spent entry's goroutine never ran
}

// TestAutoRevertChain_RecreatedDeviceDoesNotInherit pins that a device
// recreated at an IP starts its own chain even when the deleted device's
// entry is still in the registry. DeleteAllDevices unindexes every device
// under sm.mu and sweeps their reverts later, one device at a time, so a
// device created at the IP in between finds the old entry on its key.
func TestAutoRevertChain_RecreatedDeviceDoesNotInherit(t *testing.T) {
	f := newStateAPIFixture(t)
	old := f.device
	mustPostState(t, f, "oper-status", 1, `{"status":"TESTING"}`)
	mustPostState(t, f, "oper-status", 1, `{"status":"DOWN","duration":"1h"}`)
	key := revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: true}
	stale := revertTimerFor(f.mgr, key)
	if stale == nil {
		t.Fatal("old device registered no revert")
	}

	// The DeleteAllDevices window: the old device is unindexed, its revert
	// not yet swept, and a new device is published at the same IP.
	nd := newStateAPIDevice(t, "test-device-2", 2)
	f.mgr.mu.Lock()
	delete(f.mgr.devices, old.ID)
	f.mgr.devices[nd.ID] = nd
	f.mgr.indexDeviceByIP(nd)
	f.mgr.mu.Unlock()
	if ic := nd.metricsCycler.ifCounters.Load(); ic != nil && ic.State() != nil {
		ic.State().SetCounters(&f.mgr.gnmiStateEventsEmitted, &f.mgr.gnmiStateEventsDropped)
	}

	mustPostState(t, f, "oper-status", 1, `{"status":"DOWN","duration":"1h"}`)
	if got := revertToFor(t, f.mgr, key); got != OperUp {
		t.Errorf("recreated device's revert target: got %d, want up (its own slot), not the deleted device's testing", got)
	}
	if !stale.done.Load() {
		t.Error("the deleted device's revert is still live")
	}
}

// TestAwaitAutoReverts_SupersededGoroutineIsAwaited pins the drain's
// per-device counter barrier. A revert goroutine whose timer fired is
// parked before it takes ifRevertMu, and a superseding POST then replaces
// its entry. The sweep cannot reach it, so only the counter keeps the
// drain from returning before it exits.
func TestAwaitAutoReverts_SupersededGoroutineIsAwaited(t *testing.T) {
	f := newStateAPIFixture(t)
	key := revertKey{ip: "10.42.0.1", ifIndex: 1, isOper: true}

	fired, releaseFire := standAtProbe(t, &autoRevertFireProbe)
	var once sync.Once
	unpark := func() { once.Do(func() { close(releaseFire) }) }
	// Registered after the fixture's drain, so it runs first on a failure
	// path and the drain does not wait on a goroutine that is never released.
	t.Cleanup(unpark)

	mustPostState(t, f, "oper-status", 1, `{"status":"DOWN","duration":"20ms"}`)
	first := revertTimerFor(f.mgr, key)
	<-fired
	mustPostState(t, f, "oper-status", 1, `{"status":"TESTING","duration":"1h"}`)
	if revertTimerFor(f.mgr, key) == first {
		t.Fatal("the superseding POST did not replace the parked goroutine's entry")
	}

	drained := make(chan struct{})
	go func() {
		f.mgr.awaitAutoRevertsForDevice("10.42.0.1")
		close(drained)
	}()
	// Positive hold: the parked goroutine has not exited.
	select {
	case <-drained:
		t.Fatal("drain returned while a superseded revert goroutine was still running")
	case <-time.After(100 * time.Millisecond):
	}

	unpark()
	select {
	case <-drained:
	case <-time.After(5 * time.Second):
		t.Fatal("drain did not return after the superseded goroutine exited")
	}
	select {
	case <-first.finished:
	default:
		t.Error("drain returned before the superseded goroutine finished")
	}
}
