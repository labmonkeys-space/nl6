/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"reflect"
	"runtime"
	"strconv"
	"testing"
	"time"
	"weak"
)

// A profile nobody holds any more is collected, although a device was built
// from it. Anything that keys process-lifetime state by the profile fails
// this: every reload followed by a device creation would then leave the old
// copy on the heap.
func TestLoadedProfileIsCollectableAfterDeviceCreation(t *testing.T) {
	sm := &SimulatorManager{resourcesCache: make(map[string]*DeviceResources)}
	res, err := sm.LoadSpecificResources("asr9k.json")
	if err != nil {
		t.Fatal(err)
	}
	mc := NewMetricsCycler(0, GetDeviceProfile(""), newBootClock(time.Now()))
	mc.InitIfCountersWithScenario(res, 1, IfErrorClean)
	if mc.ifCounters.Load() == nil {
		t.Fatal("asr9k built no interface cycler; the test would prove nothing")
	}
	// sm, res and mc are not used below, so nothing on this stack holds the
	// profile from here on.
	wp := weak.Make(res)
	for i := 0; i < 3 && wp.Value() != nil; i++ {
		runtime.GC()
	}
	if wp.Value() != nil {
		t.Fatal("the profile is still reachable after its cache, its device and the caller dropped it")
	}
}

func TestStackLayersAreBuiltAtLoad(t *testing.T) {
	res := rollupResources(t, []uint64{1e9, 1e9, 2e9}, map[int]string{1: "eth0", 2: "eth1", 3: "be1"}, "3.1", "3.2")
	if !reflect.DeepEqual(res.stackLayers.members[3], []int{1, 2}) {
		t.Errorf("members[3] = %v, want [1 2]", res.stackLayers.members[3])
	}
}

// A profile built by hand, without the index build, has no layers. The cycler
// reads that as "nothing is stacked".
func TestStackLayersZeroValueMeansNoStacking(t *testing.T) {
	res := buildTestResources(t, []uint64{1e9, 1e9})
	mc := NewMetricsCycler(0, GetDeviceProfile(""), newBootClock(time.Now()))
	mc.InitIfCountersWithScenario(res, 1, IfErrorClean)
	ic := mc.ifCounters.Load()
	if ic == nil {
		t.Fatal("no cycler")
	}
	for slot, m := range ic.members {
		if m != nil {
			t.Errorf("slot %d of a profile without layers is an aggregate of %v", slot, m)
		}
	}
}

// The layers are read against the ifIndex set the state engine is sized from,
// so an interface above maxResourceIfIndex, which gets no engine slot, gets no
// parent either.
func TestStackLayersIgnoreIfIndexAboveGuard(t *testing.T) {
	big := strconv.Itoa(maxResourceIfIndex + 1)
	res := rollupResources(t, []uint64{1e9, 1e9}, nil, "2.1")
	res.SNMP = append(res.SNMP,
		SNMPResource{OID: "1.3.6.1.2.1.31.1.1.1.6." + big, Response: "0"},
		SNMPResource{OID: "1.3.6.1.2.1.31.1.2.1.3." + big + ".1", Response: "1"},
	)
	(&SimulatorManager{}).buildResourceIndexes(res)
	if _, ok := res.stackLayers.parents[maxResourceIfIndex+1]; ok {
		t.Error("an ifIndex above the guard got a parent")
	}
	if res.stackLayers.parents[2] != 1 {
		t.Errorf("parents[2] = %d, want 1", res.stackLayers.parents[2])
	}
}
