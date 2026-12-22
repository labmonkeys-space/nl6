/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"net"
	"slices"
	"strings"
	"testing"
)

// reserveAscending reserves n names on a fresh manager, in ascending IP order.
func reserveAscending(n int) []string {
	sm := &SimulatorManager{}
	names := make([]string, n)
	for i := range names {
		names[i] = sm.reserveSysName("cisco-crs-x", net.IPv4(10, 42, byte(i>>8), byte(i)).To4())
	}
	return names
}

// 30,000 devices of one type redraw about a third of the time, so this
// covers the redraws too.
func TestDrawnNamesReproduceAcrossManagers(t *testing.T) {
	if a, b := reserveAscending(30000), reserveAscending(30000); !slices.Equal(a, b) {
		t.Fatal("two fresh managers drew different names for the same IPs")
	}
}

func TestGrownBatchKeepsExistingNames(t *testing.T) {
	if small, large := reserveAscending(2000), reserveAscending(3000); !slices.Equal(small, large[:2000]) {
		t.Fatal("growing the batch changed the name of an existing device")
	}
}

// A name another device holds, here a caller-given one, forces a redraw. The
// redraw is the next draw of the same per-device stream, so it reproduces.
func TestHeldFirstDrawRedrawsFromTheStream(t *testing.T) {
	ip := net.IPv4(10, 42, 0, 1).To4()
	first := (&SimulatorManager{}).reserveSysName("x", ip)
	redraw := func() string {
		sm := &SimulatorManager{}
		if err := sm.claimSysName(first, net.IPv4(10, 42, 9, 9).To4()); err != nil {
			t.Fatal(err)
		}
		return sm.reserveSysName("x", ip)
	}
	a, b := redraw(), redraw()
	if a == first || a != b {
		t.Fatalf("redraws %q and %q, want equal and not the held %q", a, b, first)
	}
}

func TestDrawnNameIgnoresIPForm(t *testing.T) {
	a := (&SimulatorManager{}).reserveSysName("x", net.IPv4(10, 42, 0, 1))
	b := (&SimulatorManager{}).reserveSysName("x", net.IPv4(10, 42, 0, 1).To4())
	if a != b {
		t.Fatalf("16-byte form drew %q, 4-byte form %q", a, b)
	}
}

func TestDrawnLocationIsAFunctionOfTheIP(t *testing.T) {
	ip := net.IPv4(10, 42, 0, 1).To4()
	_, want := (&SimulatorManager{}).reserveDeviceIdentity(nil, "x", ip)
	// A held first draw forces a name redraw, which must not move the location.
	sm := &SimulatorManager{}
	first := (&SimulatorManager{}).reserveSysName("x", ip)
	if err := sm.claimSysName(first, net.IPv4(10, 42, 9, 9).To4()); err != nil {
		t.Fatal(err)
	}
	if _, got := sm.reserveDeviceIdentity(nil, "x", ip); got != want {
		t.Fatalf("location %+v, want %+v", got, want)
	}
	// One IP must not pin the whole fleet to one city.
	cities := map[string]struct{}{}
	for i := 0; i < 64; i++ {
		_, loc := (&SimulatorManager{}).reserveDeviceIdentity(nil, "x", net.IPv4(10, 42, 1, byte(i)).To4())
		cities[loc.Name] = struct{}{}
	}
	if len(worldCities) > 64 && len(cities) < 8 {
		t.Fatalf("64 IPs drew only %d cities", len(cities))
	}
}

func TestWorldCitiesAreSortedAtLoad(t *testing.T) {
	saved := worldCities
	t.Cleanup(func() { worldCities = saved })
	worldCities = nil
	if err := loadWorldCities(); err != nil {
		t.Fatal(err)
	}
	if !slices.IsSortedFunc(worldCities, func(a, b WorldCity) int { return strings.Compare(a.Name, b.Name) }) {
		t.Fatal("worldCities is not sorted by name, so a seeded index picks a different city per process")
	}
}

// batchOf reserves a batch of n devices from 10.42.0.1 on sm.
func batchOf(sm *SimulatorManager, n int, resourceFiles ...string) []batchIdentity {
	sm.currentIP = net.IPv4(10, 42, 0, 1).To4()
	return sm.reserveBatchIdentities(nil, n, 16, resourceFiles)
}

// A batch draws its names in ascending IP order: device i sees the names of
// the devices below it and of no other. 3,000 devices of two types collide
// often enough that any other order gives other names.
func TestBatchReservesInAscendingIPOrder(t *testing.T) {
	batch := batchOf(&SimulatorManager{}, 3000, "cisco_crs_x.json", "asr9k.json")
	if len(batch) != 3000 {
		t.Fatalf("batch of %d, want 3000", len(batch))
	}
	oneByOne := &SimulatorManager{}
	for i, d := range batch {
		if i > 0 && bytes.Compare(batch[i-1].ip, d.ip) >= 0 {
			t.Fatalf("address %d is %s after %s, want ascending", i, d.ip, batch[i-1].ip)
		}
		slug := []string{"cisco-crs-x", "asr9k"}[i%2]
		if want := oneByOne.reserveSysName(slug, d.ip); d.sysName != want {
			t.Fatalf("device %d at %s is %q, want %q, the name it draws after the devices below it", i, d.ip, d.sysName, want)
		}
	}
}

func TestGrownBatchKeepsExistingIdentities(t *testing.T) {
	small := batchOf(&SimulatorManager{}, 2000, "asr9k.json")
	large := batchOf(&SimulatorManager{}, 3000, "asr9k.json")
	for i, d := range small {
		if d.sysName != large[i].sysName || d.location != large[i].location {
			t.Fatalf("device %d at %s changed from %q in %q to %q in %q when the batch grew",
				i, d.ip, d.sysName, d.location.Name, large[i].sysName, large[i].location.Name)
		}
	}
}

// Every name of the batch is held when the reservation returns, before a
// device is created. A device that then fails can only give its own name
// back, so it cannot change the draw of another device.
func TestBatchHoldsEveryNameBeforeADeviceIsCreated(t *testing.T) {
	sm := &SimulatorManager{}
	batch := batchOf(sm, 2000, "asr9k.json")
	if len(sm.sysNamesInUse) != len(batch) {
		t.Fatalf("%d names held for %d devices", len(sm.sysNamesInUse), len(batch))
	}
	for _, d := range batch {
		if _, held := sm.sysNamesInUse[d.sysName]; !held {
			t.Fatalf("%q of %s is not held", d.sysName, d.ip)
		}
	}
}

// A device already running at an address of the batch stays as it is: the
// batch reserves nothing for it, and the other devices draw as if it were not
// part of the batch.
func TestBatchReservesNothingForARunningDevice(t *testing.T) {
	sm := &SimulatorManager{deviceIPs: map[string]struct{}{"10.42.0.2": {}}}
	batch := batchOf(sm, 3, "asr9k.json")
	if !batch[1].running || batch[1].sysName != "" {
		t.Fatalf("the running device got %+v, want running and no name", batch[1])
	}
	if batch[0].running || batch[2].running {
		t.Fatal("a free address was reported as running")
	}
	if len(sm.sysNamesInUse) != 2 {
		t.Fatalf("%d names held, want 2", len(sm.sysNamesInUse))
	}
}
