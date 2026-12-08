/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"fmt"
	"math"
	"net"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// hrStorageVirtualMemoryType is the hrStorageType value of a virtual memory
// row: RAM plus swap, by the net-snmp Linux convention.
const hrStorageVirtualMemoryType = "1.3.6.1.2.1.25.2.1.3"

// hrStorageTypePrefix is the hrStorageType column prefix.
const hrStorageTypePrefix = ".1.3.6.1.2.1.25.2.3.1.2."

// hrStorageType3OID is the hrStorageType column of row 3.
const hrStorageType3OID = hrStorageTypePrefix + "3"

// TestHpeVirtualMemoryIsRamPlusSwap: hpe_proliant_dl380 serves hrStorage row 3
// as its 64 GiB of RAM plus its 2 GiB of swap, in the row's own units of 1024.
// Used is the engine's memory in use plus the 1.5 GiB of swap in use, so it
// moves with row 1 and never exceeds the size. Before the change the row held
// a static 262144000 (250 GiB) and 91750400, unrelated to the 64 GiB the
// profile serves everywhere else.
func TestHpeVirtualMemoryIsRamPlusSwap(t *testing.T) {
	const rf = "hpe_proliant_dl380.json"
	const wantSize = 67108864 + 2097152 // 64 GiB RAM + 2 GiB swap, in KB
	const swapUsedKB = 1572864          // 1.5 GiB
	s := bootedShippedDevice(t, rf, time.Now().Add(-time.Hour), nil)
	if got := s.device.hrVirtualMemoryUnits; got != 1024 {
		t.Fatalf("hrVirtualMemoryUnits = %d, want hrStorageAllocationUnits.3 = 1024", got)
	}
	for p := 0; p < numDataPoints; p++ {
		sz := mustInt(t, rf, s.findResponseAt(hrStorageSize3OID, requestReading{point: p}))
		us := mustInt(t, rf, s.findResponseAt(hrStorageUsed3OID, requestReading{point: p}))
		if sz != wantSize {
			t.Fatalf("point %d: hrStorageSize.3 = %d, want %d", p, sz, wantSize)
		}
		if want := s.device.metricsCycler.memUsed[p] + swapUsedKB; us != want {
			t.Fatalf("point %d: hrStorageUsed.3 = %d, want engine used %d + swap used %d = %d",
				p, us, s.device.metricsCycler.memUsed[p], swapUsedKB, want)
		}
		if us > sz || us < 0 || sz > math.MaxInt32 {
			t.Fatalf("point %d: hrStorageUsed.3 = %d, hrStorageSize.3 = %d, want 0 <= used <= size <= %d",
				p, us, sz, math.MaxInt32)
		}
	}

	// Row 3 follows its own units, not row 1's: with units of 1 KiB both rows
	// show the same numbers as KB, so a mapping back to KB would not show above.
	const mib = 1048576
	s.device.hrVirtualMemoryUnits = mib
	if got, want := mustInt(t, rf, s.findResponseAt(hrStorageSize3OID, requestReading{point: 0})), int64(wantSize*1024/mib); got != want {
		t.Errorf("hrStorageSize.3 = %d with units of 1 MiB, want %d", got, want)
	}
	if got, want := mustInt(t, rf, s.findResponseAt(hrStorageUsed3OID, requestReading{point: 0})),
		(s.device.metricsCycler.memUsed[0]+swapUsedKB)*1024/mib; got != want {
		t.Errorf("hrStorageUsed.3 = %d with units of 1 MiB, want %d", got, want)
	}
	if got := s.device.hrStorageUnits; got != 1024 {
		t.Errorf("hrStorageUnits = %d after setting row 3's units, want row 1's 1024 untouched", got)
	}
}

// TestHpeVirtualMemoryGetAndWalkAgree: a walk reaches row 3's size and used
// from row 1's and serves the GET's value at the same point.
func TestHpeVirtualMemoryGetAndWalkAgree(t *testing.T) {
	const rf = "hpe_proliant_dl380.json"
	s := bootedShippedDevice(t, rf, time.Now().Add(-time.Hour), nil)
	for _, step := range []struct{ from, want string }{
		{hrStorageSize1OID, hrStorageSize3OID},
		{hrStorageUsed1OID, hrStorageUsed3OID},
	} {
		for _, p := range []int{0, 37, numDataPoints - 1} {
			at := requestReading{point: p}
			oid, val := s.findNextOIDWithServed(step.from, nil, at)
			if oid != step.want {
				t.Fatalf("walk from %s reached %s, want %s", step.from, oid, step.want)
			}
			if get := s.findResponseAt(step.want, at); val != get {
				t.Errorf("point %d: walk of %s = %q, GET = %q", p, step.want, val, get)
			}
		}
	}
}

// TestVirtualMemoryRowIsServedIffTheProfileHasSwap: a shipped profile serves
// hrStorage row 3 from the engine exactly when its DeviceProfile carries swap,
// and then its row 3 is the hrStorageVirtualMemory row. A profile shipping a
// virtual memory row 3 without swap in its profile would serve a size the
// engine cannot back.
func TestVirtualMemoryRowIsServedIffTheProfileHasSwap(t *testing.T) {
	sm := &SimulatorManager{resourcesCache: make(map[string]*DeviceResources)}
	served := 0
	for _, profile := range shippedProfileNames(t) {
		res, err := sm.LoadSpecificResources(profile)
		if err != nil {
			t.Fatalf("LoadSpecificResources(%s): %v", profile, err)
		}
		virtual := false
		res.oidIndex.Range(func(k, v any) bool {
			oid := fmt.Sprint(k)
			if !strings.HasPrefix(oid, hrStorageTypePrefix) {
				return true
			}
			if strings.TrimPrefix(fmt.Sprint(v), ".") != hrStorageVirtualMemoryType {
				return true
			}
			if oid == hrStorageType3OID {
				virtual = true
			} else {
				t.Errorf("%s: ships hrStorageVirtualMemory at %s, not row 3 (%s)", profile, oid, hrStorageType3OID)
			}
			return true
		})
		dp := GetDeviceProfile(profile)
		if dp.SwapKB < 0 || dp.SwapUsedKB < 0 || dp.SwapUsedKB > dp.SwapKB {
			t.Errorf("%s: invalid swap profile SwapKB=%d SwapUsedKB=%d, want 0 <= SwapUsedKB <= SwapKB",
				profile, dp.SwapKB, dp.SwapUsedKB)
		}
		swap := dp.SwapKB > 0
		m := GetMetricOIDs(profile)
		size := m[hrStorageSize3OID] == MetricHrVirtualMemorySize
		used := m[hrStorageUsed3OID] == MetricHrVirtualMemoryUsed
		if size != swap || used != swap {
			t.Errorf("%s: SwapKB > 0 is %v, but hrStorageSize.3 on the engine is %v and hrStorageUsed.3 %v",
				profile, swap, size, used)
		}
		if virtual != swap {
			t.Errorf("%s: SwapKB > 0 is %v, but hrStorageType.3 is hrStorageVirtualMemory is %v", profile, swap, virtual)
		}
		if swap {
			served++
		}
	}
	if served != 1 {
		t.Errorf("%d shipped profiles serve a virtual memory row, want 1 (hpe_proliant_dl380)", served)
	}
}

// The Swap rows of "free -h" and top on a Linux host.
var (
	freeSwap = regexp.MustCompile(`^Swap:\s+([\d.]+)(Ki|Mi|Gi|Ti)\s+([\d.]+)(Ki|Mi|Gi|Ti)\b`)
	topSwap  = regexp.MustCompile(`^MiB Swap:\s*([\d.]+) total,\s*[\d.]+ free,\s*([\d.]+) used`)
)

// TestHpeSwapMatchesItsCLI: the swap total and used the profile adds to row 3
// are the ones its CLI prints, in free -h and in top.
func TestHpeSwapMatchesItsCLI(t *testing.T) {
	const rf = "hpe_proliant_dl380.json"
	dp := GetDeviceProfile(rf)
	wantTotal, wantUsed := dp.SwapKB*bytesPerKB, dp.SwapUsedKB*bytesPerKB
	bytesIn := func(num string, unit float64) int64 {
		v, _ := bytesOf(num, unit, false)
		return v.bytes
	}
	seen := 0
	for _, r := range shippedSSHResources(t)[rf] {
		for _, line := range strings.Split(r.Response, "\n") {
			var total, used int64
			if m := freeSwap.FindStringSubmatch(line); m != nil {
				total, used = bytesIn(m[1], freeUnit[m[2]]), bytesIn(m[3], freeUnit[m[4]])
			} else if m := topSwap.FindStringSubmatch(line); m != nil {
				total, used = bytesIn(m[1], bytesPerMB), bytesIn(m[2], bytesPerMB)
			} else {
				continue
			}
			seen++
			if total != wantTotal || used != wantUsed {
				t.Errorf("%s %q: swap total %d used %d bytes, want SwapKB %d and SwapUsedKB %d in bytes (%d, %d)",
					r.Command, line, total, used, dp.SwapKB, dp.SwapUsedKB, wantTotal, wantUsed)
			}
		}
	}
	if seen != 2 {
		t.Errorf("read %d swap lines from the %s CLI, want 2 (free -h and top)", seen, rf)
	}
}

// TestVirtualMemoryUnitsComeFromRowThree drives the real wiring: a device whose
// row 1 and row 3 ship DIFFERENT hrStorageAllocationUnits goes through
// initDeviceCyclers, and each row serves in its own units. The shipped HPE
// profile has 1024 on both rows, so it cannot tell row 3 resolved from row 1.
func TestVirtualMemoryUnitsComeFromRowThree(t *testing.T) {
	const rf = "hpe_proliant_dl380.json"
	const mib = 1048576
	device := &DeviceSimulator{
		ID:           "units-" + rf,
		IP:           net.IPv4(10, 42, 0, 1),
		resourceFile: rf,
		bootTime:     time.Now().Add(-time.Hour),
		resources: guardIndexed(
			[2]string{hrStorageAllocUnits1OID, "1024"},
			[2]string{hrStorageAllocUnits3OID, strconv.Itoa(mib)},
		),
	}
	initDeviceCyclers(device)
	if device.hrStorageUnits != 1024 || device.hrVirtualMemoryUnits != mib {
		t.Fatalf("hrStorageUnits = %d, hrVirtualMemoryUnits = %d, want row 1's 1024 and row 3's %d",
			device.hrStorageUnits, device.hrVirtualMemoryUnits, mib)
	}
	s := &SNMPServer{device: device}
	size := device.metricsCycler.memTotal + device.metricsCycler.swapKB
	if got, want := mustInt(t, rf, s.findResponseAt(hrStorageSize3OID, requestReading{point: 0})), size*1024/mib; got != want {
		t.Errorf("hrStorageSize.3 = %d, want %d KB in row 3's units of %d = %d", got, size, mib, want)
	}
	used := device.metricsCycler.memUsed[0] + device.metricsCycler.swapUsedKB
	if got, want := mustInt(t, rf, s.findResponseAt(hrStorageUsed3OID, requestReading{point: 0})), used*1024/mib; got != want {
		t.Errorf("hrStorageUsed.3 = %d, want %d KB in row 3's units of %d = %d", got, used, mib, want)
	}
	if got, want := mustInt(t, rf, s.findResponseAt(hrStorageSize1OID, requestReading{point: 0})), device.metricsCycler.memTotal; got != want {
		t.Errorf("hrStorageSize.1 = %d, want %d in row 1's units of 1024", got, want)
	}
}
