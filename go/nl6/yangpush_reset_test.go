/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"net"
	"sync"
	"testing"
	"time"
)

// ne8000StartKinds is the start burst of the huawei_ne8000 in order.
var ne8000StartKinds = []struct {
	kind string
	sub  uint32
}{
	{ypKindStarted, 8}, {ypKindStarted, 9}, {ypKindStarted, 10}, {ypKindPush, 10},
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
	readNE8000Burst(t, c, 5)
	ypEventually(t, "messages_sent == 8", func() bool { return e.messagesSent.Load() == 8 })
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
	if m := c.mustNext(t); m.Kind != ypKindPush || m.MsgID != 5 {
		t.Fatalf("after the burst got %s msg %d, want a periodic push-update as message 5", m.Kind, m.MsgID)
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
	readNE8000Burst(t, s.c, 5)
	readNE8000Burst(t, s.c, 9)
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
	waitArmedN(t, fc, 3)
	ypSetLink(st, up[1], OperDown)
	e.Reset()
	readNE8000Burst(t, c, 6)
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
	ypEventually(t, "in_window == 5", func() bool { return s.led.inWindow.Load() == 5 })
	ypLedgerIdentity(t, s.led)
}

// A reset inside the window sends the burst at once, counted in the ledger.
func TestYangPushScenarioResetInWindow(t *testing.T) {
	s := newYPScen(t, false, phaseRunning)
	s.e.scenPart.Store(s.part)
	if !s.e.Reset() {
		t.Fatal("Reset() = false inside the window")
	}
	readNE8000Burst(t, s.c, 5)
	ypEventually(t, "in_window == 4", func() bool { return s.led.inWindow.Load() == 4 })
	if em := s.led.emitted.Load(); em != 4 {
		t.Errorf("emitted %d, want 4", em)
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
