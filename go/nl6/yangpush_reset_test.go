/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// ne8000StartKinds is the start burst of the huawei_ne8000 in order.
var ne8000StartKinds = []struct {
	kind string
	sub  uint32
}{
	{ypKindStarted, 6}, {ypKindStarted, 8}, {ypKindStarted, 11}, {ypKindStarted, 12}, {ypKindPush, 11},
}

// readNE8000Burst reads one start burst and checks its order and that its
// message ids count on from firstMsgID.
func readNE8000Burst(t *testing.T, c *ypCollector, firstMsgID uint32) {
	t.Helper()
	for i, want := range ne8000StartKinds {
		m := c.mustNext(t)
		id := firstMsgID + uint32(i)
		if m.Kind != want.kind || m.SubID != want.sub || m.MsgID != id || m.Seq != uint64(id) {
			t.Fatalf("burst message %d = %s id %d msg %d seq %d, want %s id %d msg %d",
				i, m.Kind, m.SubID, m.MsgID, m.Seq, want.kind, want.sub, id)
		}
	}
}

// ypEventually polls cond for up to a second. The collector can hold a message
// before the run goroutine has counted it.
func ypEventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("not reached within 1s: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestYangPushResetRepeatsStartBurst(t *testing.T) {
	dev, _ := newYangPushTestDevice(t)
	c := newYPCollector(t)
	e, fc := startYangPushTest(t, dev, c.addr())
	readNE8000Burst(t, c, 1)
	waitArmed(t, fc)
	if !e.Reset() {
		t.Fatal("Reset() = false for a device that may speak")
	}
	readNE8000Burst(t, c, 6)
	ypEventually(t, "messages_sent == 10", func() bool { return e.messagesSent.Load() == 10 })
	if m, ok := c.next(t, 100*time.Millisecond); ok {
		t.Fatalf("after the reset burst got %s id %d", m.Kind, m.SubID)
	}
}

// Fidelity defers the burst to the first activity after it is lifted.
func TestYangPushResetDeferredUnderFidelity(t *testing.T) {
	withFidelity(t, true)
	dev, _ := newYangPushTestDevice(t)
	c := newYPCollector(t)
	e, fc := startYangPushTest(t, dev, c.addr())
	waitArmed(t, fc)
	if e.Reset() {
		t.Fatal("Reset() = true under fidelity")
	}
	if m, ok := c.next(t, 300*time.Millisecond); ok {
		t.Fatalf("fidelity on, yet the reset sent %s id %d", m.Kind, m.SubID)
	}
	if n := e.messagesSent.Load(); n != 0 {
		t.Fatalf("messages_sent = %d under fidelity", n)
	}
	fidelitySilent.Store(false)
	fc.Advance(time.Minute)
	readNE8000Burst(t, c, 1)
	if m := c.mustNext(t); m.Kind != ypKindPush || m.MsgID != 6 {
		t.Fatalf("after the burst got %s msg %d, want a periodic push-update as message 6", m.Kind, m.MsgID)
	}
}

// Requests made while a burst is in flight collapse into one more burst.
func TestYangPushResetsCoalesce(t *testing.T) {
	s := newYPScen(t, false, phaseRunning)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	hook := func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	s.onWrite.Store(&hook)
	s.e.Reset()
	<-entered
	for range 3 {
		s.e.Reset()
	}
	close(release)
	readNE8000Burst(t, s.c, 6)
	readNE8000Burst(t, s.c, 11)
	if m, ok := s.c.next(t, 300*time.Millisecond); ok {
		t.Fatalf("a third burst started: %s id %d msg %d", m.Kind, m.SubID, m.MsgID)
	}
}

// A reset leaves an open dampening period alone: what it collected still goes
// out when it ends.
func TestYangPushResetKeepsDampeningWindow(t *testing.T) {
	e, fc, c, st, dev, up := ypOnChangeSetup(t)
	ypSetLink(st, up[0], OperDown)
	c.mustNext(t)
	waitArmedN(t, fc, 4)
	ypSetLink(st, up[1], OperDown)
	e.Reset()
	readNE8000Burst(t, c, 7)
	fc.Advance(ypDampening)
	id, entries := ypEditEntries(t, c.mustNext(t).Raw)
	if id != "1" || len(entries) != 1 || entries[0]["name"] != devIfDescr(dev, up[1]) || entries[0]["oper-status"] != "down" {
		t.Fatalf("collected change: patch %q entries %v, want patch 1 with %s down", id, entries, devIfDescr(dev, up[1]))
	}
}

func TestYangPushResetAfterCloseAndBeforeStart(t *testing.T) {
	dev, _ := newYangPushTestDevice(t)
	c := newYPCollector(t)
	e, err := NewYangPushExporter(dev, &DeviceYangPushConfig{Collector: c.addr()}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Reset()
		e.Reset()
		_ = e.Close()
		e.Reset()
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Reset blocked outside a running loop")
	}
}

// A claimed device sends the burst inside the window only.
func TestYangPushScenarioResetBeforeWindow(t *testing.T) {
	s := newYPScen(t, true, phaseArmed)
	if s.e.Reset() {
		t.Fatal("Reset() = true before the window")
	}
	s.quiet(t)
	if em := s.led.emitted.Load(); em != 0 {
		t.Fatalf("emitted %d before the window", em)
	}
	s.setPhase(phaseRunning)
	s.tick(t, ypFirstTick)
	readNE8000Burst(t, s.c, 1)
	if m := s.c.mustNext(t); m.Kind != ypKindPush || m.SubID != 8 {
		t.Fatalf("after the burst got %s id %d, want push-update 8", m.Kind, m.SubID)
	}
	ypEventually(t, "in_window == 6", func() bool { return s.led.inWindow.Load() == 6 })
	ypLedgerIdentity(t, s.led)
}

// A reset inside the window sends the burst at once, counted in the ledger.
func TestYangPushScenarioResetInWindow(t *testing.T) {
	s := newYPScen(t, false, phaseRunning)
	s.e.scenPart.Store(s.part)
	if !s.e.Reset() {
		t.Fatal("Reset() = false inside the window")
	}
	readNE8000Burst(t, s.c, 6)
	ypEventually(t, "in_window == 5", func() bool { return s.led.inWindow.Load() == 5 })
	if em := s.led.emitted.Load(); em != 5 {
		t.Errorf("emitted %d, want 5", em)
	}
	ypLedgerIdentity(t, s.led)
}

func TestSixwindResetRepeatsStartBurst(t *testing.T) {
	dev, _ := newSixwindTestDevice(t)
	c := newYPCollector(t)
	e, fc := startSixwindTest(t, dev, c.addr(), defaultYangPushSegmentSize)
	readSixwindStart(t, c)
	waitArmedN(t, fc, sixwindPeriodicTimers)
	e.Reset()
	again := readSixwindStart(t, c)
	if want := uint32(len(sixwindStartKinds) + 1); again[0].MsgID != want {
		t.Fatalf("first message of the reset burst has id %d, want %d", again[0].MsgID, want)
	}
}

// newYPCollectorAt listens on a given loopback address, for a collector that
// starts after the device.
func newYPCollectorAt(t *testing.T, addr string) *ypCollector {
	t.Helper()
	ua, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenUDP("udp", ua)
	if err != nil {
		t.Fatalf("collector listen on %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &ypCollector{conn: conn}
}

// The socket is connected, so the ICMP port-unreachable for the last push to a
// dead port stays pending and would fail the next write. A reset must not lose
// its first subscription-started to that stale error.
func TestYangPushResetAfterDeadPort(t *testing.T) {
	dev, _ := newYangPushTestDevice(t)
	dead, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	addr := dead.LocalAddr().String()
	_ = dead.Close()
	e, fc := startYangPushTest(t, dev, addr)
	waitArmed(t, fc)
	// The run loop is idle. Leave an error pending as a push to the dead port
	// does. A refused write shows that ICMP errors arrive (macOS rate-limits
	// them after a burst) and consumes the one that was pending. The write
	// after it is sent, and its own error is pending 100 ms later.
	pending := false
	for n, refused := 0, false; !pending; n++ {
		if n == 50 {
			t.Fatal("the dead port never refused a write")
		}
		_, err := e.conn.Write([]byte{0})
		pending = refused && err == nil
		refused = refused || err != nil
		time.Sleep(100 * time.Millisecond)
	}

	c := newYPCollectorAt(t, addr)
	failures := e.sendFailures.Load()
	e.Reset()
	for i, want := range ne8000StartKinds {
		if m := c.mustNext(t); m.Kind != want.kind || m.SubID != want.sub {
			t.Fatalf("burst message %d = %s id %d, want %s id %d", i, m.Kind, m.SubID, want.kind, want.sub)
		}
	}
	if n := e.sendFailures.Load(); n != failures {
		t.Errorf("send_failures moved from %d to %d during the reset burst", failures, n)
	}
}

// ypResetFleet is two devices that stream to two collectors, registered with
// a manager installed as the global one.
type ypResetFleet struct {
	a, b *ypCollector
}

func newYPResetFleet(t *testing.T) *ypResetFleet {
	t.Helper()
	sm := &SimulatorManager{devices: map[string]*DeviceSimulator{}}
	sm.yangPushSubsystemActive.Store(true)
	prev := manager
	manager = sm
	t.Cleanup(func() { manager = prev })
	f := &ypResetFleet{a: newYPCollector(t), b: newYPCollector(t)}
	for name, c := range map[string]*ypCollector{"a": f.a, "b": f.b} {
		dev, _ := newYangPushTestDevice(t)
		e, fc := startYangPushTest(t, dev, c.addr())
		readNE8000Burst(t, c, 1)
		waitArmed(t, fc)
		dev.yangPushExporter = e
		dev.yangPushExporterPtr.Store(e)
		sm.devices[name] = dev
	}
	return f
}

func postYangPushReset(t *testing.T, body string) (int, YangPushResetResult) {
	t.Helper()
	w := httptest.NewRecorder()
	yangPushResetHandler(w, httptest.NewRequest(http.MethodPost, "/api/v1/yangpush/reset", strings.NewReader(body)))
	var res YangPushResetResult
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
			t.Fatalf("response is not a reset result: %v\n%s", err, w.Body.String())
		}
	}
	return w.Code, res
}

func TestYangPushResetEndpoint(t *testing.T) {
	const a, b = 1, 2
	for _, tc := range []struct {
		name   string
		body   func(f *ypResetFleet) string
		status int
		reset  int
		bursts int // bit set of the collectors that get a burst
	}{
		{"no body", func(*ypResetFleet) string { return "" }, 200, 2, a | b},
		{"empty object", func(*ypResetFleet) string { return `{}` }, 200, 2, a | b},
		{"null collector", func(*ypResetFleet) string { return `{"collector": null}` }, 400, 0, 0},
		{"null body", func(*ypResetFleet) string { return `null` }, 400, 0, 0},
		{"array body", func(*ypResetFleet) string { return `[]` }, 400, 0, 0},
		{"number collector", func(*ypResetFleet) string { return `{"collector": 7}` }, 400, 0, 0},
		{"duplicate key ending in null", func(f *ypResetFleet) string { return `{"collector": "` + f.a.addr() + `", "collector": null}` }, 400, 0, 0},
		{"stray closing brace", func(f *ypResetFleet) string { return `{"collector": "` + f.a.addr() + `"}}` }, 400, 0, 0},
		{"stray closing bracket", func(*ypResetFleet) string { return `{} ]` }, 400, 0, 0},
		{"trailing whitespace", func(f *ypResetFleet) string { return `{"collector": "` + f.a.addr() + `"}` + "\n " }, 200, 1, a},
		{"one collector", func(f *ypResetFleet) string { return `{"collector": "` + f.a.addr() + `"}` }, 200, 1, a},
		{"unknown collector", func(*ypResetFleet) string { return `{"collector": "192.0.2.9:1"}` }, 200, 0, 0},
		{"empty collector", func(*ypResetFleet) string { return `{"collector": ""}` }, 400, 0, 0},
		{"misspelled key", func(f *ypResetFleet) string { return `{"colector": "` + f.a.addr() + `"}` }, 400, 0, 0},
		{"trailing object", func(f *ypResetFleet) string { return `{"collector": "` + f.a.addr() + `"} {}` }, 400, 0, 0},
		{"not JSON", func(*ypResetFleet) string { return `not json` }, 400, 0, 0},
		{"oversized", func(*ypResetFleet) string { return `{"collector": "` + strings.Repeat("x", 5<<10) + `"}` }, 413, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newYPResetFleet(t)
			body := tc.body(f)
			code, res := postYangPushReset(t, body)
			if code != tc.status {
				t.Fatalf("status %d, want %d", code, tc.status)
			}
			if code == http.StatusOK {
				var req struct{ Collector *string }
				_ = json.Unmarshal([]byte(body), &req)
				want := YangPushResetResult{DevicesReset: tc.reset}
				if req.Collector != nil {
					want.Collector = *req.Collector
				}
				if res != want {
					t.Errorf("result %+v, want %+v", res, want)
				}
			}
			for bit, c := range map[int]*ypCollector{a: f.a, b: f.b} {
				if tc.bursts&bit != 0 {
					readNE8000Burst(t, c, 6)
				} else if m, ok := c.next(t, 200*time.Millisecond); ok {
					t.Errorf("collector %d got %s id %d, want silence", bit, m.Kind, m.SubID)
				}
			}
		})
	}
}

func TestYangPushResetEndpointDeferred(t *testing.T) {
	withFidelity(t, true)
	sm := &SimulatorManager{devices: map[string]*DeviceSimulator{}}
	prev := manager
	manager = sm
	t.Cleanup(func() { manager = prev })
	dev, _ := newYangPushTestDevice(t)
	c := newYPCollector(t)
	e, fc := startYangPushTest(t, dev, c.addr())
	waitArmed(t, fc)
	dev.yangPushExporter = e
	sm.devices["d"] = dev
	code, res := postYangPushReset(t, "")
	if want := (YangPushResetResult{DevicesReset: 1, DevicesDeferred: 1}); code != http.StatusOK || res != want {
		t.Fatalf("status %d result %+v, want 200 %+v", code, res, want)
	}
	if m, ok := c.next(t, 200*time.Millisecond); ok {
		t.Fatalf("fidelity on, yet the reset sent %s id %d", m.Kind, m.SubID)
	}
}
