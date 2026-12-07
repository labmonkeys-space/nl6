/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import "testing"

// nonPowerOfTwoSizes lists the profiles whose memory size is not an exact
// power of two, each with the data-sheet reason. Every other profile serves a
// power of two, so a typo in a size shows up here.
var nonPowerOfTwoSizes = map[string]string{
	"cisco_crs_x.json":    "Cisco CRS PRP: CRS-16-PRP-6G, the base PRP the CRS-X requires, carries three 2GB DDR3 DIMMs, for a total of 6GB",
	"dell_emc_unity.json": "Dell Unity Hardware Information Guide: Unity 400 memory per SP is 48 GB (three 16 GB DIMMs)",
}

// TestEveryShippedProfileHasItsOwnMemoryEntry holds every shipped type to an
// entry of its own in deviceProfileMap, so none falls back to the edge-router
// profile's memory by accident, and holds each size to a power of two unless
// a data sheet says otherwise.
func TestEveryShippedProfileHasItsOwnMemoryEntry(t *testing.T) {
	for _, name := range shippedProfileNames(t) {
		p, ok := deviceProfileMap[name]
		if !ok {
			t.Errorf("%s has no deviceProfileMap entry, so it serves the edge-router memory size", name)
			continue
		}
		kb := p.MemTotalKB
		if _, listed := nonPowerOfTwoSizes[name]; listed {
			if kb > 0 && kb&(kb-1) == 0 {
				t.Errorf("%s MemTotalKB %d is a power of two but is listed in nonPowerOfTwoSizes", name, kb)
			}
			continue
		}
		if kb <= 0 || kb&(kb-1) != 0 {
			t.Errorf("%s MemTotalKB %d is not a power of two and not listed in nonPowerOfTwoSizes", name, kb)
		}
	}
	for name := range nonPowerOfTwoSizes {
		if _, ok := deviceProfileMap[name]; !ok {
			t.Errorf("nonPowerOfTwoSizes lists %s, which has no deviceProfileMap entry", name)
		}
	}
}

// TestCustomProfileKeepsTheEdgeRouterDefault pins the fallback for an
// operator-supplied resource file: it keeps the category default, because
// memory size is not declared in resource files.
func TestCustomProfileKeepsTheEdgeRouterDefault(t *testing.T) {
	if got, want := GetDeviceProfile("my_custom.json").MemTotalKB, profileEdgeRouter.MemTotalKB; got != want {
		t.Errorf("custom profile MemTotalKB = %d, want the edge-router default %d", got, want)
	}
}
