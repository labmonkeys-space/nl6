/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestHrStorageSizeAndUsedFitTheirUnits pins nl6#1056's units change on every
// shipped profile whose metric map serves hrStorageSize.1 or hrStorageUsed.1:
// at every point of the curve both fit Integer32 (0..2147483647), used never
// exceeds size, and size and used are the profile's memory expressed in the
// profile's own hrStorageAllocationUnits.1. Before the change the engine served
// KB whatever the row said, so nvidia_dgx_h100 and nvidia_hgx_h200 answered a
// GET of hrStorageSize.1 with 2147483648, one over Integer32, in units of
// 1 MiB: 2 PiB. Each profile is then given units of 1 MiB, which pins the two
// OIDs to their own metric types on the profiles that ship units of 1024.
func TestHrStorageSizeAndUsedFitTheirUnits(t *testing.T) {
	boot := time.Now().Add(-time.Hour)
	wantSize := map[string]int64{
		// hrStorageSize.1 as the row a collector reads describes it.
		"nvidia_dgx_a100.json":     2097152,   // 2 TiB in units of 1048576, the DGX A100 640GB
		"nvidia_dgx_h100.json":     2097152,   // 2 TiB in units of 1048576
		"nvidia_hgx_h200.json":     2097152,   // 2 TiB in units of 1048576
		"dell_poweredge_r750.json": 134217728, // 128 GiB in units of 1024, the CLI's free -h 125Gi as a power of two
		"arista_7280r3.json":       67108864,  // 64 GiB in units of 1024, the 7280R3 data sheet's -M "expn mem" option
		"hpe_proliant_dl380.json":  67108864,  // 64 GiB in units of 1024, the CLI's free -h 64Gi
	}
	checked := 0
	for _, profile := range shippedProfileNames(t) {
		m := GetMetricOIDs(profile)
		_, size := m[hrStorageSize1OID]
		_, used := m[hrStorageUsed1OID]
		if !size && !used {
			continue
		}
		checked++
		s := bootedShippedDevice(t, profile, boot, nil)
		units := s.device.hrStorageUnits
		dp := GetDeviceProfile(profile)
		if got, want := mustInt(t, profile, s.findResponseAt(hrStorageSize1OID, readingAtPoint(s, 0))), dp.MemTotalKB*1024/units; got != want {
			t.Errorf("%s hrStorageSize.1 = %d, want MemTotalKB %d in units of %d = %d", profile, got, dp.MemTotalKB, units, want)
		}
		if want, ok := wantSize[profile]; !ok {
			t.Errorf("%s serves hrStorageSize.1 from the engine but has no expected value here", profile)
		} else if got := mustInt(t, profile, s.findResponseAt(hrStorageSize1OID, readingAtPoint(s, 0))); got != want {
			t.Errorf("%s hrStorageSize.1 = %d, want %d", profile, got, want)
		}
		for p := 0; p < numDataPoints; p++ {
			sz := mustInt(t, profile, s.findResponseAt(hrStorageSize1OID, readingAtPoint(s, p)))
			us := mustInt(t, profile, s.findResponseAt(hrStorageUsed1OID, readingAtPoint(s, p)))
			if sz < 0 || sz > math.MaxInt32 || us < 0 || us > math.MaxInt32 {
				t.Fatalf("%s point %d: hrStorageSize.1 = %d, hrStorageUsed.1 = %d, want both in 0..%d", profile, p, sz, us, math.MaxInt32)
			}
			if us > sz {
				t.Fatalf("%s point %d: hrStorageUsed.1 = %d exceeds hrStorageSize.1 = %d", profile, p, us, sz)
			}
			// The exact value: MemTotalKB is a multiple of the units on every
			// profile here, so only used shows a conversion that divides first.
			if kb := s.device.metricsCycler.memUsed[p]; us != kb*1024/units {
				t.Fatalf("%s point %d: hrStorageUsed.1 = %d, want %d KB in units of %d = %d", profile, p, us, kb, units, kb*1024/units)
			}
		}
		// Both values follow other units too. With units of 1024, KB and units
		// are the same number, so an OID mapped back to MetricMemTotal or
		// MetricMemUsed would not show above on arista_7280r3,
		// dell_poweredge_r750 or hpe_proliant_dl380, the profiles that ship
		// units of 1024. None has a second profile sharing its map.
		const mib = 1048576
		s.device.hrStorageUnits = mib
		if got, want := mustInt(t, profile, s.findResponseAt(hrStorageSize1OID, readingAtPoint(s, 0))), dp.MemTotalKB*1024/mib; got != want {
			t.Errorf("%s hrStorageSize.1 = %d with units of 1 MiB, want %d", profile, got, want)
		}
		if got, want := mustInt(t, profile, s.findResponseAt(hrStorageUsed1OID, readingAtPoint(s, 0))), s.device.metricsCycler.memUsed[0]*1024/mib; got != want {
			t.Errorf("%s hrStorageUsed.1 = %d with units of 1 MiB, want %d", profile, got, want)
		}
	}
	if checked != len(wantSize) {
		t.Errorf("checked %d profiles that serve hrStorage row 1 from the engine, want %d", checked, len(wantSize))
	}
}

// hrStorageRamType is the hrStorageType value of a physical memory row.
const hrStorageRamType = "1.3.6.1.2.1.25.2.1.2"

// TestHrStorageSizeClampsAtTheInteger32Range drives the clamp on both sides of
// the boundary. hrStorageSize.1 and hrStorageUsed.1 are Integer32
// (0..2147483647). A device whose resources carry no hrStorageAllocationUnits.1
// row counts in units of 1024, so a 2 TiB host would report 2147483648, one
// over the range. Neither value is ever above 2147483647 or changed below it.
// Both objects are driven, so the test still holds if one of them stops
// sharing the other's conversion.
func TestHrStorageSizeClampsAtTheInteger32Range(t *testing.T) {
	const profile = "nvidia_dgx_h100.json"
	s := bootedShippedDevice(t, profile, time.Now().Add(-time.Hour), nil)
	s.device.hrStorageUnits = defaultHrStorageUnits // what a device without the row resolves
	for _, tc := range []struct{ kb, want int64 }{
		{math.MaxInt32 - 1, math.MaxInt32 - 1},
		{math.MaxInt32, math.MaxInt32},
		{math.MaxInt32 + 1, math.MaxInt32},
		{4 * 1024 * 1024 * 1024, math.MaxInt32},
	} {
		s.device.metricsCycler.memTotal = tc.kb
		s.device.metricsCycler.memUsed[0] = tc.kb
		if got := mustInt(t, profile, s.findResponseAt(hrStorageSize1OID, readingAtPoint(s, 0))); got != tc.want {
			t.Errorf("MemTotalKB %d: hrStorageSize.1 = %d, want %d", tc.kb, got, tc.want)
		}
		if got := mustInt(t, profile, s.findResponseAt(hrStorageUsed1OID, readingAtPoint(s, 0))); got != tc.want {
			t.Errorf("memUsed %d KB: hrStorageUsed.1 = %d, want %d", tc.kb, got, tc.want)
		}
	}
}

// TestEveryShippedRamRowIsServedByTheEngine: a shipped profile whose
// hrStorageTable row 1 is hrStorageRam serves that row's size and used from
// the engine, so it reports the profile's memory and no second number. A row 1
// left static answered with whatever the resource file held, which is how
// hpe_proliant_dl380 served 125 GiB next to its 64 GiB.
func TestEveryShippedRamRowIsServedByTheEngine(t *testing.T) {
	sm := &SimulatorManager{resourcesCache: make(map[string]*DeviceResources)}
	ramRows := 0
	for _, profile := range shippedProfileNames(t) {
		res, err := sm.LoadSpecificResources(profile)
		if err != nil {
			t.Fatalf("LoadSpecificResources(%s): %v", profile, err)
		}
		v, ok := res.oidIndex.Load(".1.3.6.1.2.1.25.2.3.1.2.1") // hrStorageType.1
		if !ok || strings.TrimPrefix(fmt.Sprint(v), ".") != hrStorageRamType {
			continue
		}
		ramRows++
		m := GetMetricOIDs(profile)
		if m[hrStorageSize1OID] != MetricHrStorageSize {
			t.Errorf("%s: hrStorageType.1 is hrStorageRam but hrStorageSize.1 is not served by the engine", profile)
		}
		if m[hrStorageUsed1OID] != MetricHrStorageUsed {
			t.Errorf("%s: hrStorageType.1 is hrStorageRam but hrStorageUsed.1 is not served by the engine", profile)
		}
	}
	if ramRows < 6 {
		t.Errorf("found %d shipped profiles with an hrStorageRam row 1, want at least 6: the check is not looking where it should", ramRows)
	}
}

// TestVendorMemoryOIDsStayInKB: the conversion applies to hrStorageSize.1 and
// hrStorageUsed.1 only. A vendor OID of type MetricMemTotal keeps serving
// KB, here fortinet_fortigate_600e's fgSysMemCapacity. The device is given
// units of 1 MiB, so a conversion applied to the vendor OID would show. No
// shipped profile maps both a KB vendor total and hrStorage row 1, so the
// units' own effect is TestHrStorageSizeAndUsedFitTheirUnits' to show.
func TestVendorMemoryOIDsStayInKB(t *testing.T) {
	const rf = "fortinet_fortigate_600e.json"
	const memTotalOID = ".1.3.6.1.4.1.12356.101.4.1.5.0" // fgSysMemCapacity
	if GetMetricOIDs(rf)[memTotalOID] != MetricMemTotal {
		t.Fatalf("fixture: %s is not MetricMemTotal on %s", memTotalOID, rf)
	}
	s := bootedShippedDevice(t, rf, time.Now().Add(-time.Hour), nil)
	s.device.hrStorageUnits = 1048576
	kb := GetDeviceProfile(rf).MemTotalKB
	if got := mustInt(t, rf, s.findResponseAt(memTotalOID, readingAtPoint(s, 0))); got != kb {
		t.Errorf("fgSysMemCapacity = %d, want %d KB whatever hrStorageAllocationUnits.1 says", got, kb)
	}
}

// TestHrStorageAllocationUnitsFallsBackTo1024: a profile without the row, or
// with a value that is not a positive integer, gets the KBytes unit.
func TestHrStorageAllocationUnitsFallsBackTo1024(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  *DeviceResources
		want int64
	}{
		{"no resources", nil, 1024},
		{"no row", guardIndexed(), 1024},
		{"zero", guardIndexed([2]string{hrStorageAllocUnits1OID, "0"}), 1024},
		{"prose", guardIndexed([2]string{hrStorageAllocUnits1OID, "1 KiB"}), 1024},
		{"the row", guardIndexed([2]string{hrStorageAllocUnits1OID, "1048576"}), 1048576},
		{"another row's units", guardIndexed([2]string{hrStorageAllocUnits3OID, "1048576"}), 1024},
	} {
		if got := hrStorageAllocationUnits(tc.res, hrStorageAllocUnits1OID); got != tc.want {
			t.Errorf("%s: units = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func guardIndexed(pairs ...[2]string) *DeviceResources {
	res := guardResources(pairs...)
	sm := &SimulatorManager{}
	sm.buildResourceIndexes(res)
	return res
}

func mustInt(t *testing.T, profile, v string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil {
		t.Fatalf("%s: %q is not an integer: %v", profile, v, err)
	}
	return n
}
