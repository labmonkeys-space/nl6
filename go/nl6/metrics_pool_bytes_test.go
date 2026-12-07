/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"math"
	"strconv"
	"testing"
	"time"
)

// TestPoolBytesKeepTheEngineRatio: a byte pool is the device's memory capped at
// the Gauge32 ceiling, and it splits into used and free at the engine's ratio,
// so its utilization percent is the one HOST-RESOURCES-MIB shows. The profiles
// are synthetic, one above the cap and one below, so a change to a shipped
// profile's size cannot move this test.
func TestPoolBytesKeepTheEngineRatio(t *testing.T) {
	for _, tc := range []struct {
		name     string
		kb       int64
		wantPool int64
	}{
		{"16 GiB, capped", 16 * 1024 * 1024, math.MaxUint32},
		{"2 GiB, whole", 2 * 1024 * 1024, 2 * 1024 * 1024 * 1024},
	} {
		profile := DeviceProfile{
			CPUBaseMin: 10, CPUBaseMax: 40, CPUSpike: 10,
			MemTotalKB: tc.kb,
			MemBaseMin: 1, MemBaseMax: 99, MemVariance: 30,
			TempBaseMin: 30, TempBaseMax: 50, TempSpike: 5,
		}
		c := NewMetricsCycler(42, profile, time.Unix(0, 0))
		for p := 0; p < numDataPoints; p++ {
			used, free := c.PoolBytes32(p)
			if used < 0 || used > math.MaxUint32 || free < 0 || free > math.MaxUint32 {
				t.Fatalf("%s point %d: used %d, free %d, want both in 0..%d", tc.name, p, used, free, uint32(math.MaxUint32))
			}
			if used+free != tc.wantPool {
				t.Fatalf("%s point %d: used %d + free %d = %d, want the pool %d", tc.name, p, used, free, used+free, tc.wantPool)
			}
			wantPct, err := strconv.ParseInt(c.GetMemUsedPercent(p), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			if pct := used * 100 / (used + free); pct < wantPct-1 || pct > wantPct+1 {
				t.Errorf("%s point %d: pool is %d%% used, the engine %d%%", tc.name, p, pct, wantPct)
			}
		}
	}
}
