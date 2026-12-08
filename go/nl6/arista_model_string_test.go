/*
 * Copyright The nl6 Authors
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

// aristaModel captures, in group 1, the whole token that holds the 7280CR3
// model, in any case and with whatever prefix it carries. Capturing the prefix
// lets the comparison refuse a wrong one ("DSC-", "X") instead of reading the
// bare spelling. The token starts after a non-word character or a raw JSON
// escape (\n, \r, \t), and ends before a sentence period.
var aristaModel = regexp.MustCompile(`(?i)(?:^|[^\w\\-]|\\[nrt])([\w-]*7280CR3-32P4(?:[\w-]|\.\w)*)`)

// aristaModelTokenOK reports whether token is one of the two spellings the
// profile ships, "DCS-7280CR3-32P4" or "7280CR3-32P4", plus wantSuffix.
// The comparison is exact and case-sensitive.
func aristaModelTokenOK(token, wantSuffix string) bool {
	return token == "DCS-7280CR3-32P4"+wantSuffix || token == "7280CR3-32P4"+wantSuffix
}

// aristaModelToken returns the first model token in line, or "".
func aristaModelToken(line string) string {
	if m := aristaModel.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	return ""
}

func TestAristaModelTokenOK(t *testing.T) {
	cases := []struct {
		token, suffix string
		ok            bool
	}{
		{"DCS-7280CR3-32P4-M", "-M", true},
		{"7280CR3-32P4-M", "-M", true},
		{"DCS-7280CR3-32P4", "", true},
		{"7280CR3-32P4", "", true},
		{"DCS-7280CR3-32P4-M2", "-M", false},
		{"DCS-7280CR3-32P4-m", "-M", false},
		{"7280CR3-32P4", "-M", false},
		{"DCS-7280CR3-32P4-M", "", false},
		{"dcs-7280cr3-32p4-M", "-M", false},
		{"DCS-7280CR3-32P4-M.2", "-M", false},
		{"DSC-7280CR3-32P4-M", "-M", false},
		{"X7280CR3-32P4", "", false},
	}
	for _, c := range cases {
		// Run the token through the regex inside a line, as the file scan does.
		line := `"sysDescr": "Arista ` + c.token + `, EOS"`
		token := aristaModelToken(line)
		if token != c.token {
			t.Errorf("line with %q: aristaModel reads the token %q", c.token, token)
		}
		got := aristaModelTokenOK(token, c.suffix)
		if got != c.ok {
			t.Errorf("line with %q, suffix %q: accepted = %v, want %v", c.token, c.suffix, got, c.ok)
		}
	}
	// Where a token ends and starts inside a raw resource line.
	for line, want := range map[string]string{
		"Hardware: DCS-7280CR3-32P4-M.":  "DCS-7280CR3-32P4-M",
		`"Arista\nDCS-7280CR3-32P4-M\n"`: "DCS-7280CR3-32P4-M",
	} {
		if got := aristaModelToken(line); got != want {
			t.Errorf("aristaModel reads %q from %q, want %q", got, line, want)
		}
	}
	for _, other := range []string{"AR-7280CR3-001", "ARISTA-7280CR3-CHASSIS-01", "7280"} {
		if aristaModel.MatchString(other) {
			t.Errorf("aristaModel matches %q, which does not name the model", other)
		}
	}
}

// TestAristaModelStringIsOneSpelling holds every SNMP row and SSH response of
// arista_7280r3 that names the model to one spelling. The "-M" suffix is the
// expandable-memory SKU: the string carries it exactly when the profile serves
// 64 GiB, so the model and the memory size cannot disagree.
func TestAristaModelStringIsOneSpelling(t *testing.T) {
	wantSuffix := ""
	if deviceProfileMap["arista_7280r3.json"].MemTotalKB == 64*GiB {
		wantSuffix = "-M"
	}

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
			for _, m := range aristaModel.FindAllStringSubmatch(line, -1) {
				got := m[1]
				seen++
				if !aristaModelTokenOK(got, wantSuffix) {
					t.Errorf("%s names the model %q, want %q or %q for MemTotalKB %d",
						part, got, "DCS-7280CR3-32P4"+wantSuffix, "7280CR3-32P4"+wantSuffix,
						deviceProfileMap["arista_7280r3.json"].MemTotalKB)
				}
			}
		}
	}
	if seen == 0 {
		t.Error("no row names the model, so the test checks nothing")
	}
}
