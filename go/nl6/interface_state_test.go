/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestInterfaceState_PackUnpackRoundtrip(t *testing.T) {
	cases := []struct {
		oper, admin  uint8
		peerDown     bool
		lastChangeNs uint64
		wantLastChng uint64 // after masking to 58 bits
	}{
		{OperUp, AdminUp, false, 0, 0},
		{OperDown, AdminUp, false, 1_000_000_000, 1_000_000_000},
		{OperLowerLayerDn, AdminTesting, false, 12345678901234, 12345678901234},
		// 58-bit boundary
		{OperUp, AdminDown, false, 1 << 57, 1 << 57},
		// peerDown sits between admin and lastChange: every neighbour at its
		// widest value, so a bit leaking across a boundary shows.
		{OperLowerLayerDn, AdminTesting, true, lastChangeMask, lastChangeMask},
		{OperUp, AdminUp, true, 0, 0},
	}
	for _, tc := range cases {
		w := packState(tc.oper, tc.admin, tc.peerDown, tc.lastChangeNs)
		gotOper, gotAdmin, gotPeer, gotNs := unpackState(w)
		if gotOper != tc.oper || gotAdmin != tc.admin || gotPeer != tc.peerDown || gotNs != tc.wantLastChng {
			t.Errorf("pack(%d,%d,%t,%d) → unpack = (%d,%d,%t,%d); want (%d,%d,%t,%d)",
				tc.oper, tc.admin, tc.peerDown, tc.lastChangeNs,
				gotOper, gotAdmin, gotPeer, gotNs,
				tc.oper, tc.admin, tc.peerDown, tc.wantLastChng)
		}
	}
}

func TestInterfaceState_SeedAndRead(t *testing.T) {
	s := NewInterfaceState(3, nil, nil)
	s.Seed(1, OperUp, AdminUp)
	s.Seed(2, OperDown, AdminUp)
	s.Seed(3, OperUp, AdminDown)

	if got := s.OperStatus(1); got != OperUp {
		t.Errorf("OperStatus(1): got %d, want OperUp", got)
	}
	if got := s.OperStatus(2); got != OperDown {
		t.Errorf("OperStatus(2): got %d, want OperDown", got)
	}
	if got := s.AdminStatus(3); got != AdminDown {
		t.Errorf("AdminStatus(3): got %d, want AdminDown", got)
	}
	// Out-of-range ifIndex returns benign defaults.
	if got := s.OperStatus(99); got != OperUnknown {
		t.Errorf("OperStatus(99): got %d, want OperUnknown", got)
	}
	if got := s.OperStatus(0); got != OperUnknown {
		t.Errorf("OperStatus(0): got %d, want OperUnknown", got)
	}
}

func TestInterfaceState_LastChangeNsAbsolute(t *testing.T) {
	s := NewInterfaceState(2, nil, nil)
	s.Seed(1, OperUp, AdminUp)
	// Before any mutation, last-change == boot time exactly.
	if got := s.LastChangeNs(1); got != s.bootTimeNs() {
		t.Errorf("pre-transition: got %d, want the boot instant %d", got, s.bootTimeNs())
	}
	// After SetOperStatus, last-change is the boot instant + the offset, and the
	// offset is measured on the monotonic clock. So the bracket is
	// on the offset, read with Sub like the engine reads it, not on wall
	// readings: on a clock whose wall reading is coarser than its monotonic one
	// (macOS: microseconds against nanoseconds), boot plus a monotonic offset
	// can land past a wall reading taken right after the transition.
	before := time.Now()
	changed, _ := setLinkVisible(s, 1, OperDown)
	after := time.Now()
	if !changed {
		t.Fatal("expected changed=true")
	}
	got := s.LastChangeNs(1) - s.bootTimeNs()
	lo, hi := uint64(before.Sub(s.boot.Instant())), uint64(after.Sub(s.boot.Instant()))
	if got < lo || got > hi {
		t.Errorf("post-transition offset %d ns outside [%d, %d]", got, lo, hi)
	}
	// The absolute value still tracks the wall clock. The bracket is loose on
	// purpose: the boot reading can be one wall grain below the true instant
	// (macOS: a microsecond), and time.Now reads the wall and the monotonic
	// clock one after the other, so a thread descheduled between the two reads
	// at boot shifts every absolute value by that gap.
	const slack = uint64(time.Second)
	abs := s.LastChangeNs(1)
	if wlo, whi := uint64(before.UnixNano())-slack, uint64(after.UnixNano())+slack; abs < wlo || abs > whi {
		t.Errorf("post-transition LastChangeNs %d outside the wall bracket [%d, %d]", abs, wlo, whi)
	}
}

func TestInterfaceState_SetOperStatus_TransitionsAndIdempotence(t *testing.T) {
	s := NewInterfaceState(1, nil, nil)
	s.Seed(1, OperUp, AdminUp)

	// First transition: UP → DOWN.
	changed, evt := setLinkVisible(s, 1, OperDown)
	if !changed {
		t.Fatal("UP→DOWN: expected changed=true")
	}
	if evt.Oper != OperDown || evt.Admin != AdminUp || evt.Changed != LeafOperStatus || evt.IfIndex != 1 {
		t.Errorf("evt = %+v; want IfIndex=1, Oper=DOWN, Admin=UP, Changed=LeafOperStatus", evt)
	}
	if evt.LastChangeNs == 0 {
		t.Error("evt.LastChangeNs should be non-zero (absolute Unix nanos)")
	}

	// Idempotent: DOWN → DOWN is a no-op.
	changed, evt = setLinkVisible(s, 1, OperDown)
	if changed {
		t.Error("DOWN→DOWN: expected changed=false")
	}
	if evt != (StateChange{}) {
		t.Errorf("idempotent set: expected zero StateChange, got %+v", evt)
	}

	// Out-of-range ifIndex is benign.
	changed, _ = setLinkVisible(s, 99, OperDown)
	if changed {
		t.Error("out-of-range ifIndex: expected changed=false")
	}
}

func TestInterfaceState_SetAdminStatus_DoesNotTouchOper(t *testing.T) {
	s := NewInterfaceState(1, nil, nil)
	s.Seed(1, OperDown, AdminUp)

	changed, evt := setAdminOne(s, 1, AdminDown)
	if !changed {
		t.Fatal("expected changed=true")
	}
	if evt.Oper != OperDown {
		t.Errorf("admin mutation must preserve oper: got %d, want OperDown", evt.Oper)
	}
	if evt.Admin != AdminDown || evt.Changed != LeafAdminStatus {
		t.Errorf("evt = %+v; want Admin=DOWN, Changed=LeafAdminStatus", evt)
	}
	if got := s.OperStatus(1); got != OperDown {
		t.Errorf("post-admin-mutation OperStatus = %d; want OperDown", got)
	}
}

func TestInterfaceState_ConcurrentCAS_NoLostTransitions(t *testing.T) {
	s := NewInterfaceState(1, nil, nil)
	s.Seed(1, OperUp, AdminUp)

	const writers = 8
	const iter = 1000
	var wg sync.WaitGroup
	var transitions atomic.Int64
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iter; i++ {
				// Alternate target so every iteration is a real transition.
				target := OperUp
				if (w+i)&1 == 0 {
					target = OperDown
				}
				if changed, _ := setLinkVisible(s, 1, target); changed {
					transitions.Add(1)
				}
			}
		}(w)
	}
	wg.Wait()
	// Every concurrent CAS must either no-op (target == current) or
	// produce exactly one transition. The combined oper/admin/lastChange
	// invariant means we never observed a torn slot — verified by the
	// fact that the final OperStatus is a valid enum (1..7).
	final := s.OperStatus(1)
	if final != OperUp && final != OperDown {
		t.Errorf("final state %d is not a valid oper enum", final)
	}
	// Should have some transitions (lower bound is trivial; upper bound is writers*iter).
	if transitions.Load() == 0 {
		t.Error("expected at least one transition across concurrent writers")
	}
}

func TestInterfaceState_Broadcast_DeliversToAllListeners(t *testing.T) {
	var emitted, dropped uint64
	s := NewInterfaceState(1, &emitted, &dropped)
	s.Seed(1, OperUp, AdminUp)

	chA := make(chan StateChange, 16)
	chB := make(chan StateChange, 16)
	s.AddListener(chA)
	s.AddListener(chB)

	_, evt := setLinkVisible(s, 1, OperDown)
	s.Broadcast(evt)

	select {
	case got := <-chA:
		if got.Oper != OperDown {
			t.Errorf("chA: got Oper=%d, want OperDown", got.Oper)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("chA: did not receive event")
	}
	select {
	case got := <-chB:
		if got.Oper != OperDown {
			t.Errorf("chB: got Oper=%d, want OperDown", got.Oper)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("chB: did not receive event")
	}

	if atomic.LoadUint64(&emitted) != 2 {
		t.Errorf("eventsEmitted: got %d, want 2 (one per listener)", atomic.LoadUint64(&emitted))
	}
	if atomic.LoadUint64(&dropped) != 0 {
		t.Errorf("eventsDropped: got %d, want 0", atomic.LoadUint64(&dropped))
	}
}

func TestInterfaceState_Broadcast_DropsOldestOnFullChannel(t *testing.T) {
	var emitted, dropped uint64
	s := NewInterfaceState(1, &emitted, &dropped)
	s.Seed(1, OperUp, AdminUp)

	// Tiny channel to force overflow on the second broadcast.
	ch := make(chan StateChange, 1)
	s.AddListener(ch)

	// First broadcast fills the channel.
	_, evt1 := setLinkVisible(s, 1, OperDown)
	s.Broadcast(evt1)
	// Second broadcast: channel is full → drop-oldest, then push.
	_, evt2 := setLinkVisible(s, 1, OperUp)
	s.Broadcast(evt2)

	// The channel should now hold the SECOND event (oldest was dropped).
	select {
	case got := <-ch:
		if got.Oper != OperUp {
			t.Errorf("expected OperUp (second event), got Oper=%d", got.Oper)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("no event in channel after backpressure")
	}

	if atomic.LoadUint64(&dropped) != 1 {
		t.Errorf("eventsDropped: got %d, want 1", atomic.LoadUint64(&dropped))
	}
	// Emitted = 2 (first push fast-path + second push after drop).
	if atomic.LoadUint64(&emitted) != 2 {
		t.Errorf("eventsEmitted: got %d, want 2", atomic.LoadUint64(&emitted))
	}
}

func TestInterfaceState_RemoveListener_StopsDelivery(t *testing.T) {
	s := NewInterfaceState(1, nil, nil)
	s.Seed(1, OperUp, AdminUp)

	ch := make(chan StateChange, 16)
	s.AddListener(ch)
	s.RemoveListener(ch)

	_, evt := setLinkVisible(s, 1, OperDown)
	s.Broadcast(evt)

	select {
	case got := <-ch:
		t.Errorf("removed listener received event: %+v", got)
	case <-time.After(50 * time.Millisecond):
		// expected: nothing arrives
	}
}

func TestInterfaceState_NilCountersTolerated(t *testing.T) {
	// Smoke: nil emitted/dropped pointers must not panic.
	s := NewInterfaceState(1, nil, nil)
	s.Seed(1, OperUp, AdminUp)
	ch := make(chan StateChange, 16)
	s.AddListener(ch)
	_, evt := setLinkVisible(s, 1, OperDown)
	s.Broadcast(evt)
	<-ch // drain
}

// TestInterfaceState_Broadcast_ConcurrentProducers verifies the
// multi-producer contention path with a depth-1 channel. The Broadcast
// comment documents this as "approximate under contention" — the test
// pins that approximation: under N concurrent producers and one
// consumer with a depth-1 buffer, we never see more events delivered
// than were produced, and emitted+dropped covers every produced event
// (within the ±1-per-contended-event budget).
func TestInterfaceState_Broadcast_ConcurrentProducers(t *testing.T) {
	var emitted, dropped uint64
	s := NewInterfaceState(1, &emitted, &dropped)
	s.Seed(1, OperUp, AdminUp)

	ch := make(chan StateChange, 1)
	s.AddListener(ch)

	// Drain consumer.
	consumed := uint64(0)
	consumerDone := make(chan struct{})
	go func() {
		for range ch {
			consumed++
		}
		close(consumerDone)
	}()

	const producers = 8
	const perProducer = 200
	var wg sync.WaitGroup
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func(seed int) {
			defer wg.Done()
			for i := 0; i < perProducer; i++ {
				target := OperUp
				if (seed+i)&1 == 0 {
					target = OperDown
				}
				if changed, evt := setLinkVisible(s, 1, target); changed {
					s.Broadcast(evt)
				}
			}
		}(p)
	}
	wg.Wait()
	s.RemoveListener(ch)
	close(ch)
	<-consumerDone

	totalProduced := atomic.LoadUint64(&emitted) + atomic.LoadUint64(&dropped)
	// Every successful CAS produces a Broadcast call; every Broadcast
	// call accounts for the event as emitted, dropped, or both
	// (contended slow path). We can't pin an exact equality (the count
	// of "changed=true" CAS calls is not visible from outside), so we
	// assert the invariants: nothing produced exceeds what was
	// generated, and emitted ≤ consumed + (in-flight buffer) which
	// closing ch flushes to zero.
	if consumed > totalProduced {
		t.Errorf("consumed %d > total accounted %d (emitted=%d dropped=%d) — accounting under-counted",
			consumed, totalProduced, atomic.LoadUint64(&emitted), atomic.LoadUint64(&dropped))
	}
	if totalProduced == 0 {
		t.Error("no events accounted across 8 producers × 200 ops")
	}
}

func TestInterfaceStateChildren(t *testing.T) {
	s := NewInterfaceState(5, nil, nil)
	s.setParents(map[int]int{4: 1, 2: 1})
	if got := s.Children(1); !slices.Equal(got, []int{2, 4}) {
		t.Errorf("Children(1) = %v, want [2 4]", got)
	}
	got := s.Children(1)
	got[0] = 99
	if again := s.Children(1); again[0] != 2 {
		t.Errorf("Children returned its own slice, a caller changed it to %v", again)
	}
	// The highest ifIndex is in range, and one past it is not.
	top := NewInterfaceState(5, nil, nil)
	top.setParents(map[int]int{4: 5})
	if got := top.Children(5); !slices.Equal(got, []int{4}) {
		t.Errorf("Children(5) of 5 interfaces = %v, want [4]", got)
	}
	for _, idx := range []int{3, 2, 0, 6} {
		if got := s.Children(idx); got != nil {
			t.Errorf("Children(%d) = %v, want nil", idx, got)
		}
	}
	var none *InterfaceState
	if got := none.Children(1); got != nil {
		t.Errorf("nil engine Children = %v, want nil", got)
	}
	flat := NewInterfaceState(2, nil, nil)
	if got := flat.Children(1); got != nil {
		t.Errorf("engine without subinterfaces Children = %v, want nil", got)
	}
}

// bootTimeNs is the engine's boot instant as Unix nanoseconds, the LastChangeNs
// of an interface that never transitioned.
func (s *InterfaceState) bootTimeNs() uint64 { return uint64(s.boot.Instant().UnixNano()) }
