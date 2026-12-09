/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"strconv"
	"testing"
	"time"
)

// TestVSP4450ServesRAPIDCITYMetrics: a booted extreme_vsp4450 answers CPU,
// memory and temperature from RAPID-CITY-MIB, as real VOSS devices do, at
// slot 1 and sensor 1 and at each object's MIB syntax. Used plus free is the
// engine's total in KB.
func TestVSP4450ServesRAPIDCITYMetrics(t *testing.T) {
	const (
		cpu  = ".1.3.6.1.4.1.2272.1.85.10.1.1.3.1"   // rcKhiSlotCpu5MinAve, INTEGER (0..100)
		used = ".1.3.6.1.4.1.2272.1.85.10.1.1.6.1"   // rcKhiSlotMemUsed, Integer32 KB
		free = ".1.3.6.1.4.1.2272.1.85.10.1.1.7.1"   // rcKhiSlotMemFree, Integer32 KB
		temp = ".1.3.6.1.4.1.2272.1.101.1.1.2.1.3.1" // rcVossSystemTemperatureTemperature, Gauge32
	)
	s := bootedShippedDevice(t, "extreme_vsp4450.json", time.Now().Add(-time.Hour), nil)
	// One metric point for every read, so used and free cannot straddle a minute.
	at := s.device.bootTime.Add(30 * time.Minute)
	s.device.metricsCycler.now = func() time.Time { return at }

	values := map[string]int64{}
	for _, tc := range []struct {
		oid string
		tag byte
	}{
		{cpu, ASN1_INTEGER}, {used, ASN1_INTEGER}, {free, ASN1_INTEGER}, {temp, ASN1_GAUGE32},
	} {
		v := s.findResponse(tc.oid)
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Errorf("GET %s = %q, want a number from the metric engine", tc.oid, v)
			continue
		}
		values[tc.oid] = n
		if enc := encodeTypedValue(tc.oid, v); len(enc) == 0 || enc[0] != tc.tag {
			t.Errorf("GET %s = %q goes on the wire as % X, want tag 0x%02X", tc.oid, v, enc, tc.tag)
		}
	}
	if total := s.device.metricsCycler.memTotal; values[used]+values[free] != total {
		t.Errorf("rcKhiSlotMemUsed %d + rcKhiSlotMemFree %d = %d, want the engine's total %d KB",
			values[used], values[free], values[used]+values[free], total)
	}
	for _, retired := range []string{
		".1.3.6.1.4.1.1916.1.32.1.4.1.5.1", // EXOS CPU
		".1.3.6.1.4.1.1916.1.32.2.2.1.2.1", // extremeMemoryMonitorSystemTotal
		".1.3.6.1.4.1.1916.1.32.2.2.1.3.1", // extremeMemoryMonitorSystemFree
		".1.3.6.1.4.1.1916.1.1.1.8.0",      // extremeCurrentTemperature
	} {
		if got := s.findResponse(retired); got != valueNoSuchObject {
			t.Errorf("GET retired EXOS OID %s = %q, want %q", retired, got, valueNoSuchObject)
		}
	}
}
