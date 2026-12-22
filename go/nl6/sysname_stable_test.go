/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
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

// All names are reserved before a worker runs, so a failed device can only
// give its own name back.
func TestFailedDeviceMovesNoOtherName(t *testing.T) {
	want := reserveAscending(2000)
	sm := &SimulatorManager{}
	got := make([]string, 2000)
	for i := range got {
		got[i] = sm.reserveSysName("cisco-crs-x", net.IPv4(10, 42, byte(i>>8), byte(i)).To4())
	}
	sm.releaseSysName(got[700])
	if !slices.Equal(got, want) {
		t.Fatal("a released name changed another device's draw")
	}
	if _, held := sm.sysNamesInUse[got[700]]; held {
		t.Fatal("the failed device kept its name")
	}
}
