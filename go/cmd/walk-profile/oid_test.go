/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseOID(t *testing.T) {
	for _, s := range []string{".1.3.6.1", "1.3.6.1"} {
		got, err := ParseOID(s)
		if err != nil || !reflect.DeepEqual(got, OID{1, 3, 6, 1}) {
			t.Errorf("ParseOID(%q) = %v, %v", s, got, err)
		}
	}
	bad := []string{
		"", ".", ".1..3", ".1.3.", "..1.3", ".1.a", ".1.4294967296", ".1.3.4294967296", ".1",
		".3.1", ".0.40", ".1.40", ".2.4294967216", ".1.+3", ".1.-0", ".1. 3",
		".1.3" + strings.Repeat(".1", 127), // 129 arcs
	}
	for _, s := range bad {
		if got, err := ParseOID(s); err == nil {
			t.Errorf("ParseOID(%q) = %v, want an error", s, got)
		}
	}
	good := []string{
		".0.0", ".0.39", ".1.39", ".2.40", ".2.4294967215", ".1.3.4294967295",
		".1.3" + strings.Repeat(".1", 126), // 128 arcs
	}
	for _, s := range good {
		if _, err := ParseOID(s); err != nil {
			t.Errorf("ParseOID(%q): %v", s, err)
		}
	}
	if s := (OID{1, 3}).String(); s != ".1.3" {
		t.Errorf("String() = %q, want .1.3", s)
	}
}

func mustOID(t *testing.T, s string) OID {
	t.Helper()
	o, err := ParseOID(s)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestCompareOID(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{".1.3.6.1.2.1.2", ".1.3.6.1.2.1.10", -1},
		{".1.3.6.1.2.1.10", ".1.3.6.1.2.1.2", 1},
		{".1.3", ".1.3.0", -1},
		{".1.3.0", ".1.3", 1},
		{".1.3.6", ".1.3.6", 0},
	}
	for _, c := range cases {
		if got := CompareOID(mustOID(t, c.a), mustOID(t, c.b)); got != c.want {
			t.Errorf("CompareOID(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestHasPrefixOnArcBoundary(t *testing.T) {
	o := mustOID(t, ".1.3.6.1.2.1.10.5")
	cases := []struct {
		p    string
		want bool
	}{
		{".1.3.6.1.2.1.10", true},
		{".1.3.6.1.2.1.10.5", true},
		{".1.3.6.1.2.1.1", false},
		{".1.3.6.1.2.1.10.5.0", false},
	}
	for _, c := range cases {
		if got := o.HasPrefix(mustOID(t, c.p)); got != c.want {
			t.Errorf("HasPrefix(%s) = %v, want %v", c.p, got, c.want)
		}
	}
}
