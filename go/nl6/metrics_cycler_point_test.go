/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"testing"
	"time"
)

// atPoint pins a device's request clock half an interval into point k. The clock
// never moves, so every later read is served from point k however long the test
// takes.
func atPoint(d *DeviceSimulator, k int) {
	at := d.metricsCycler.boot.Instant().Add(time.Duration(k)*metricsPointInterval + metricsPointInterval/2)
	d.now = func() time.Time { return at }
}

func TestMetricsPointFollowsElapsedTime(t *testing.T) {
	for _, tc := range []struct {
		elapsed time.Duration
		want    int
	}{
		{-61 * time.Second, 0},
		{0, 0},
		{metricsPointInterval - time.Nanosecond, 0},
		{metricsPointInterval, 1},
		{99 * metricsPointInterval, 99},
		{100 * metricsPointInterval, 0},
		{250*metricsPointInterval + metricsPointInterval/2, 50},
	} {
		if got := metricsPointAt(tc.elapsed); got != tc.want {
			t.Errorf("metricsPointAt(%v) = %d, want %d", tc.elapsed, got, tc.want)
		}
	}
}

// memoryFamily is one unit's set of memory metric types, with the engine's
// total and used at point k in that unit.
type memoryFamily struct {
	name              string
	used, free, total MetricOIDType // 0: the family has no such type
	want              func(mc *MetricsCycler) int64
	usedAt            func(mc *MetricsCycler, k int) int64
}

var memoryFamilies = []memoryFamily{
	{"KB", MetricMemUsed, MetricMemFree, MetricMemTotal,
		func(mc *MetricsCycler) int64 { return mc.memTotal },
		func(mc *MetricsCycler, k int) int64 { return mc.memUsed[k] }},
	{"pool bytes", MetricPoolUsedBytes32, MetricPoolFreeBytes32, MetricPoolTotalBytes32,
		func(mc *MetricsCycler) int64 { return min(mc.memTotal*1024, math.MaxUint32) },
		func(mc *MetricsCycler, k int) int64 { used, _ := mc.PoolBytes32(k); return used }},
	{"Counter64 bytes", MetricMemUsedBytes64, MetricMemFreeBytes64, MetricMemTotalBytes64,
		func(mc *MetricsCycler) int64 { return mc.memTotal * 1024 },
		func(mc *MetricsCycler, k int) int64 { return mc.memUsed[k] * 1024 }},
	{"MB", 0, MetricMemFreeMB, MetricMemTotalMB,
		func(mc *MetricsCycler) int64 { return mc.memTotal / 1024 },
		func(mc *MetricsCycler, k int) int64 { return mc.memUsed[k] / 1024 }},
}

// Every shipped profile that serves two memory objects of one unit must answer
// them from one point, consistently with each other and with the engine,
// whichever is read first. Each read used to advance one shared cursor, so the
// second read came from the next point and the pair never summed to the total.
// Read through findResponse, so a swapped case or a wrong
// multiplier in getMetricValue fails here.
//
// used must be the engine's used, and used + free the total, exactly. Where a
// profile serves no used object (HPE's MB pair) total - free must be the
// engine's used, within the one unit two round-downs can lose.
func TestMemoryUsedPlusFreeIsTotalOnEveryShippedProfile(t *testing.T) {
	profiles := make([]string, 0, len(vendorOIDs))
	for rf := range vendorOIDs {
		profiles = append(profiles, rf)
	}
	sort.Strings(profiles)

	for _, fam := range memoryFamilies {
		checked := 0
		for _, rf := range profiles {
			oidOf := map[MetricOIDType]string{}
			for oid, typ := range GetMetricOIDs(rf) {
				if typ != 0 && (typ == fam.used || typ == fam.free || typ == fam.total) {
					oidOf[typ] = oid
				}
			}
			if len(oidOf) < 2 {
				continue
			}
			checked++

			srv := deviceForProfileWithMetrics(t, rf)
			mc := srv.device.metricsCycler
			want := fam.want(mc)
			for _, k := range []int{0, 37, 99} {
				atPoint(srv.device, k)
				// Two read orders, so a value served from a moved point shows.
				for _, order := range [][]MetricOIDType{
					{fam.used, fam.free, fam.total},
					{fam.total, fam.free, fam.used},
				} {
					got := map[MetricOIDType]int64{}
					for _, typ := range order {
						oid, ok := oidOf[typ]
						if !ok {
							continue
						}
						v, err := strconv.ParseInt(srv.findResponse(oid), 10, 64)
						if err != nil {
							t.Fatalf("%s %s: %s: %v", rf, fam.name, oid, err)
						}
						got[typ] = v
					}
					total, hasTotal := got[fam.total]
					if hasTotal && total != want {
						t.Errorf("%s %s at point %d: total %d, want %d", rf, fam.name, k, total, want)
					}
					used, hasUsed := got[fam.used]
					free := got[fam.free]
					engineUsed := fam.usedAt(mc, k)
					switch {
					case hasUsed && used != engineUsed:
						t.Errorf("%s %s at point %d: used %d, want the engine's %d", rf, fam.name, k, used, engineUsed)
					case hasUsed && used+free != want:
						t.Errorf("%s %s at point %d: used %d + free %d = %d, want the total %d",
							rf, fam.name, k, used, free, used+free, want)
					case !hasUsed:
						if d := total - free - engineUsed; d < 0 || d > 1 {
							t.Errorf("%s %s at point %d: total %d - free %d = %d, want the engine's %d within 1",
								rf, fam.name, k, total, free, total-free, engineUsed)
						}
					}
				}
			}
		}
		if checked == 0 {
			t.Errorf("no shipped profile serves two %s memory objects, so this family checked nothing", fam.name)
		}
		t.Logf("%s: %d profiles", fam.name, checked)
	}
}

// A byte count above 2^31-1 must go on the wire at its MIB's type, not as an
// out-of-range INTEGER: ciscoMemoryPoolFree as Gauge32 and Check Point's
// memFreeReal64 as Counter64. The device is given 16 GiB at 1 GiB used, so
// both values pass 2^31-1 whatever the shipped profile's size.
func TestVendorMemoryBytesGoOnTheWireAtTheirMIBType(t *testing.T) {
	const sixteenGiBKB = 16 * 1024 * 1024
	for _, tc := range []struct {
		rf      string
		typ     MetricOIDType
		wantTag byte
	}{
		{"cisco_ios.json", MetricPoolFreeBytes32, ASN1_GAUGE32},
		{"check_point_15600.json", MetricMemFreeBytes64, ASN1_COUNTER64},
	} {
		srv := deviceForProfileWithMetrics(t, tc.rf)
		mc := srv.device.metricsCycler
		mc.memTotal = sixteenGiBKB
		mc.memUsed[0] = 1024 * 1024
		atPoint(srv.device, 0)

		oid := metricOIDOf(t, tc.rf, tc.typ)
		value := srv.findResponse(oid)
		want, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			t.Fatalf("%s %s = %q: %v", tc.rf, oid, value, err)
		}
		if want <= math.MaxInt32 {
			t.Fatalf("fixture: %s %s = %d does not pass 2^31-1", tc.rf, oid, want)
		}
		enc := encodeTypedValue(oid, value)
		if enc[0] != tc.wantTag {
			t.Errorf("%s %s goes on the wire with tag 0x%02X (%s), want 0x%02X (%s)",
				tc.rf, oid, enc[0], snmpTypeName(enc[0]), tc.wantTag, snmpTypeName(tc.wantTag))
			continue
		}
		var got uint64
		for _, b := range enc[2 : 2+int(enc[1])] {
			got = got<<8 | uint64(b)
		}
		if got != want {
			t.Errorf("%s %s decodes to %d, want %d", tc.rf, oid, got, want)
		}
	}
}

// Reading a metric OID must not move the curve: a second collector, or a GETNEXT
// that evaluates a metric OID as a candidate without returning it, used to
// advance the cursor every other reader shares.
func TestMetricReadsDoNotAdvanceTheCurve(t *testing.T) {
	const rf = "cisco_ios.json"
	srv := deviceForProfileWithMetrics(t, rf)
	mc := srv.device.metricsCycler
	var cpuOID, tempOID string
	for oid, typ := range GetMetricOIDs(rf) {
		switch typ {
		case MetricCPUPercent:
			cpuOID = oid
		case MetricTemperature:
			tempOID = oid
		}
	}
	if cpuOID == "" || tempOID == "" {
		t.Fatalf("%s maps no CPU or no temperature OID", rf)
	}

	const k = 42
	atPoint(srv.device, k)
	wantCPU, wantTemp := fmt.Sprint(mc.cpuPoints[k]), fmt.Sprint(mc.tempPoints[k])
	for i := 0; i < 10; i++ {
		if got := srv.findResponse(cpuOID); got != wantCPU {
			t.Fatalf("read %d of %s = %s, want %s (point %d)", i, cpuOID, got, wantCPU, k)
		}
		if got := srv.findResponse(tempOID); got != wantTemp {
			t.Fatalf("read %d of %s = %s, want %s (point %d)", i, tempOID, got, wantTemp, k)
		}
	}
}

// The curves of one GPU are derived from one another point by point (power from
// utilization, temperature correlated with it, the clocks from it), so every
// OID of a GPU must be answered from one point, however unevenly they are read.
// Each metric used to have its own cursor, and reading utilization twice made
// power answer from a different point than utilization.
func TestGPUMetricsOfOneGPUAnswerFromOnePoint(t *testing.T) {
	const rf = "nvidia_dgx_h100.json"
	srv := gpuDeviceForProfile(t, rf)
	mc := srv.device.metricsCycler
	const k = 63
	atPoint(srv.device, k)

	g := mc.gpuMetrics[0]
	want := map[int]int64{
		5:  int64(g.gpuUtil[k]),
		6:  g.gpuMemUsed[k],
		8:  int64(g.gpuTemp[k]),
		9:  int64(g.gpuPower[k]),
		10: int64(g.gpuFanSpeed[k]),
		11: int64(g.gpuClockSM[k]),
		12: int64(g.gpuClockMem[k]),
	}
	// Utilization is read three times before the others, the uneven reading a
	// collector polling it more often produces.
	for _, metric := range []int{5, 5, 5, 9, 8, 11, 12, 10, 6} {
		oid := fmt.Sprintf("%s.%d.0", nvidiaGPUMetricPrefix, metric)
		if got := srv.findResponse(oid); got != fmt.Sprint(want[metric]) {
			t.Errorf("%s = %s, want %d (point %d of GPU 0)", oid, got, want[metric], k)
		}
	}
}

// TestNewMetricsCyclerBootsNowForANilClock: a nil boot clock falls back to
// now, the rule the counter and optical engines follow through orNow. With
// the nil kept, the served point would be computed from year 1 and every read
// would land on the same frozen point. A given clock is kept as is.
func TestNewMetricsCyclerBootsNowForANilClock(t *testing.T) {
	profile := GetDeviceProfile("")
	before := time.Now()
	mc := NewMetricsCycler(0, profile, nil)
	after := time.Now()
	if mc.boot.Instant().Before(before) || mc.boot.Instant().After(after) {
		t.Errorf("boot instant = %v for a nil boot clock, want now, within [%v, %v]", mc.boot.Instant(), before, after)
	}

	boot := time.Now().Add(-time.Hour)
	if got := NewMetricsCycler(0, profile, newBootClock(boot)).boot.Instant(); !got.Equal(boot) {
		t.Errorf("boot instant = %v, want the given boot instant %v", got, boot)
	}
}
