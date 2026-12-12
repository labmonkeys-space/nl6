/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"testing"
	"time"
)

// BenchmarkGetNextWalkCatalyst9500 measures a full GETNEXT walk of a booted
// cisco_catalyst_9500, one request per step, as snmpwalk drives it. Each step
// takes its own reading, so the cost of reading the clock per request shows
// here.
func BenchmarkGetNextWalkCatalyst9500(b *testing.B) {
	s := bootedShippedDevice(b, "cisco_catalyst_9500.json", time.Now().Add(-2*time.Hour), nil)
	served := s.lldpServedOIDs()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		steps := 0
		for cur := ".1"; ; steps++ {
			oids, vals := s.getNextBindingsForRequest([]string{cur}, served, snmpVersion2c, newCounter64SkipBudget())
			if vals[0] == valueEndOfMibView {
				break
			}
			cur = oids[0]
		}
		// A broken fixture must not report a fast, empty walk.
		if steps < 1000 {
			b.Fatalf("the walk visited %d OIDs, want at least 1000", steps)
		}
	}
}
