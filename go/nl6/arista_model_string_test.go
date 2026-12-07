/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// aristaModel matches the 7280CR3 model name with its optional memory suffix.
var aristaModel = regexp.MustCompile(`DCS-7280CR3-32P4(-[A-Z]+)?`)

// TestAristaModelStringIsOneSpelling holds every SNMP row and SSH response of
// arista_7280r3 that names the model to one spelling. The "-M" suffix is the
// expandable-memory SKU: the string carries it exactly when the profile serves
// 64 GiB, so the model and the memory size cannot disagree.
func TestAristaModelStringIsOneSpelling(t *testing.T) {
	wantSuffix := ""
	if deviceProfileMap["arista_7280r3.json"].MemTotalKB == 64*GiB {
		wantSuffix = "-M"
	}
	want := "DCS-7280CR3-32P4" + wantSuffix

	parts, err := filepath.Glob("resources/arista_7280r3/*.json")
	if err != nil || len(parts) == 0 {
		t.Fatalf("no arista_7280r3 resource parts found: %v", err)
	}
	seen := 0
	for _, part := range parts {
		raw, err := os.ReadFile(part)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			for _, got := range aristaModel.FindAllString(line, -1) {
				seen++
				if got != want {
					t.Errorf("%s names the model %q, want %q for MemTotalKB %d",
						part, got, want, deviceProfileMap["arista_7280r3.json"].MemTotalKB)
				}
			}
		}
	}
	if seen == 0 {
		t.Error("no row names the model, so the test checks nothing")
	}
}
