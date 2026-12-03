/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

// Delete-all holds createBatchGate from before its freeze check until its
// teardown returns. Device.Stop removes per-device state by IP (auto-reverts,
// trap, syslog and flap schedulers), so a device created at a freed IP while
// teardown runs would lose its own registrations. The gate keeps every create
// out for that time.

// newDeleteAllGateTestManager is newFreezeTestManager with the status values
// GetStatus type-asserts, so a test can read the status.
func newDeleteAllGateTestManager() *SimulatorManager {
	sm := newFreezeTestManager()
	sm.isPreAllocating.Store(false)
	sm.isCreatingDevices.Store(false)
	sm.deviceCreateProgress.Store(0)
	sm.deviceCreateTotal.Store(0)
	return sm
}

func withDeleteAllTeardownProbe(t *testing.T, probe func()) {
	t.Helper()
	prev := deleteAllTeardownProbe
	deleteAllTeardownProbe = probe
	t.Cleanup(func() { deleteAllTeardownProbe = prev })
}

func assertDeleteAllRefusal(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, errCreateBatchInProgress) {
		t.Errorf("%s during delete-all teardown = %v, want errCreateBatchInProgress", what, err)
		return
	}
	if !strings.Contains(err.Error(), "delete-all") || strings.Contains(err.Error(), "batch #") {
		t.Errorf("%s refusal %q does not name the delete-all holding the gate", what, err)
	}
}

func TestDeleteAllHoldsTheGateThroughTeardown(t *testing.T) {
	silenceCreateGateLogs(t)
	sm := newDeleteAllGateTestManager()
	addDeleteTestDevice(sm, "device-10.42.0.7", net.IPv4(10, 42, 0, 7), "")

	var fired bool
	withDeleteAllTeardownProbe(t, func() {
		if fired {
			t.Error("the teardown probe fired twice: a second delete-all ran its teardown")
			return
		}
		fired = true
		release, err := sm.tryEnterCreateBatch(1)
		if err == nil {
			release()
		}
		assertDeleteAllRefusal(t, "a create", err)
		assertDeleteAllRefusal(t, "a second delete-all", sm.DeleteAllDevices())
		_, err = sm.ReloadResources("")
		assertDeleteAllRefusal(t, "a profile reload", err)

		st := sm.GetStatus()
		if !st.DeleteAllInProgress {
			t.Error("delete_all_in_progress = false during teardown, want true")
		}
		if st.CreateBatchInProgress || st.ResourceReloadInProgress {
			t.Errorf("status names another holder during delete-all: batch=%v reload=%v",
				st.CreateBatchInProgress, st.ResourceReloadInProgress)
		}
	})

	if err := sm.DeleteAllDevices(); err != nil {
		t.Fatalf("DeleteAllDevices: %v", err)
	}
	if !fired {
		t.Fatal("the teardown probe never fired")
	}
	if held, err := gateIsHeld(sm); err != nil {
		t.Fatal(err)
	} else if held {
		t.Error("the gate is still held after delete-all returned")
	}
	if sm.GetStatus().DeleteAllInProgress {
		t.Error("delete_all_in_progress = true after delete-all returned")
	}
	if len(sm.devices) != 0 {
		t.Errorf("%d devices left after delete-all, want 0", len(sm.devices))
	}
}

func TestDeleteAllDuringABatchIsRefused(t *testing.T) {
	silenceCreateGateLogs(t)
	sm := newDeleteAllGateTestManager()
	addDeleteTestDevice(sm, "device-10.42.0.7", net.IPv4(10, 42, 0, 7), "")
	withDeleteAllTeardownProbe(t, func() { t.Error("teardown ran while a batch held the gate") })
	hold, err := sm.tryEnterCreateBatch(5)
	if err != nil {
		t.Fatalf("tryEnterCreateBatch: %v", err)
	}
	defer hold()

	err = sm.DeleteAllDevices()
	if !errors.Is(err, errCreateBatchInProgress) || !strings.Contains(err.Error(), "batch #") {
		t.Errorf("DeleteAllDevices during a batch = %v, want the refusal naming the batch", err)
	}
	if _, ok := sm.devices["device-10.42.0.7"]; !ok {
		t.Error("a refused delete-all removed the device")
	}
	if sm.GetStatus().DeleteAllInProgress {
		t.Error("a refused delete-all left delete_all_in_progress set")
	}
}

// A delete-all during a profile reload is refused with the reload's message
// and deletes nothing.
func TestDeleteAllDuringAReloadIsRefused(t *testing.T) {
	silenceCreateGateLogs(t)
	sm := newDeleteAllGateTestManager()
	addDeleteTestDevice(sm, "device-10.42.0.7", net.IPv4(10, 42, 0, 7), "")
	withDeleteAllTeardownProbe(t, func() { t.Error("teardown ran while a reload held the gate") })
	sm.createBatchGate.Lock()
	sm.resourceReload.Store(&resourceReloadInfo{started: time.Now()})
	defer func() {
		sm.resourceReload.Store(nil)
		sm.createBatchGate.Unlock()
	}()

	err := sm.DeleteAllDevices()
	if !errors.Is(err, errCreateBatchInProgress) || !strings.Contains(err.Error(), "reload") {
		t.Errorf("DeleteAllDevices during a reload = %v, want the refusal naming the reload", err)
	}
	if _, ok := sm.devices["device-10.42.0.7"]; !ok {
		t.Error("a refused delete-all removed the device")
	}
}

// The gate is judged before the freeze, as on the create path.
func TestDeleteAllOnFrozenFleetDuringABatchGetsTheBatchRefusal(t *testing.T) {
	silenceCreateGateLogs(t)
	sm := newDeleteAllGateTestManager()
	mustFreeze(t, sm, "s-000001")
	hold, err := sm.tryEnterCreateBatch(5)
	if err != nil {
		t.Fatalf("tryEnterCreateBatch: %v", err)
	}
	defer hold()

	err = sm.DeleteAllDevices()
	if !errors.Is(err, errCreateBatchInProgress) || errors.Is(err, errFleetFrozen) {
		t.Errorf("DeleteAllDevices = %v, want the batch refusal, not the freeze", err)
	}
}

func TestDeleteAllFrozenFleetReleasesTheGate(t *testing.T) {
	silenceCreateGateLogs(t)
	sm := newDeleteAllGateTestManager()
	mustFreeze(t, sm, "s-000001")

	if err := sm.DeleteAllDevices(); !errors.Is(err, errFleetFrozen) {
		t.Fatalf("DeleteAllDevices on a frozen fleet = %v, want errFleetFrozen", err)
	}
	if held, err := gateIsHeld(sm); err != nil {
		t.Fatal(err)
	} else if held {
		t.Error("a freeze-refused delete-all left the gate held")
	}
	if sm.GetStatus().DeleteAllInProgress {
		t.Error("a freeze-refused delete-all left delete_all_in_progress set")
	}
}

// Shutdown's slow path runs the teardown without the gate, so a batch that
// holds it cannot block shutdown.
func TestShutdownTearsDownWhileTheGateIsHeld(t *testing.T) {
	silenceCreateGateLogs(t)
	sm, err := NewSimulatorManagerWithOptions(false)
	if err != nil {
		t.Fatal(err)
	}
	hold, err := sm.tryEnterCreateBatch(1)
	if err != nil {
		t.Fatalf("tryEnterCreateBatch: %v", err)
	}
	defer hold()
	sm.mu.Lock()
	addDeleteTestDevice(sm, "device-10.42.0.7", net.IPv4(10, 42, 0, 7), "")
	sm.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- sm.Shutdown() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown did not return within 5s while a batch held the gate")
	}
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	if len(sm.devices) != 0 {
		t.Errorf("%d devices left after Shutdown, want 0", len(sm.devices))
	}
}
