/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"slices"
	"testing"
)

// GET /api/v1/resources offers exactly the shipped device types. The _common
// directory holds the shared catalogs, and a device cannot be created from it.
func TestResourceListingIsTheShippedDeviceTypes(t *testing.T) {
	var listed []string
	for _, r := range (&SimulatorManager{}).ListAvailableResources() {
		listed = append(listed, r.Filename)
	}
	slices.Sort(listed)
	if want := shippedProfileNames(t); !slices.Equal(listed, want) {
		t.Errorf("listed %d types %v, want the %d shipped ones %v", len(listed), listed, len(want), want)
	}
}
