/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"reflect"
	"testing"
)

func TestRulesLoad(t *testing.T) {
	r, err := LoadRules()
	if err != nil {
		t.Fatal(err)
	}
	if r.MaxResourceIfIndex != 65535 {
		t.Errorf("MaxResourceIfIndex = %d", r.MaxResourceIfIndex)
	}
	if r.LLDPRoot != ".1.0.8802.1.1.2" {
		t.Errorf("LLDPRoot = %q", r.LLDPRoot)
	}
	want := []string{".1.3.6.1.2.1.2.2.1.7", ".1.3.6.1.2.1.2.2.1.8"}
	if !reflect.DeepEqual(r.StateSeedColumns, want) {
		t.Errorf("StateSeedColumns = %v, want %v", r.StateSeedColumns, want)
	}
}

func TestEmittedTag(t *testing.T) {
	r := testRules()
	const (
		ifInOctets    = ".1.3.6.1.2.1.2.2.1.10.1"
		ifSpeed       = ".1.3.6.1.2.1.2.2.1.5.1"
		sysUpTime     = ".1.3.6.1.2.1.1.3.0"
		ifHCInOctets  = ".1.3.6.1.2.1.31.1.1.1.6.1"
		ifAlias       = ".1.3.6.1.2.1.31.1.1.1.18.1"
		sysObjectID   = ".1.3.6.1.2.1.1.2.0"
		sysServices   = ".1.3.6.1.2.1.1.7.0"
		ipAdEntryAddr = ".1.3.6.1.2.1.4.20.1.1.10.0.0.1"
	)
	cases := []struct{ oid, value, want string }{
		{ifInOctets, "5", "Counter32"},
		{ifInOctets, "-1", "Counter32"},
		{ifInOctets, "4294967295", "Counter32"},
		{ifInOctets, "4294967296", "OCTET STRING"},
		{ifInOctets, "x", "OCTET STRING"},
		{ifSpeed, "5", "Gauge32"},
		{ifSpeed, "-2147483649", "OCTET STRING"},
		{sysUpTime, "5", "TimeTicks"},
		{ifHCInOctets, "18446744073709551615", "Counter64"},
		{ifHCInOctets, "-1", "OCTET STRING"},
		{ifAlias, "42", "OCTET STRING"},
		{sysObjectID, ".1.3.6.1.4.1.9", "OBJECT IDENTIFIER"},
		{sysServices, "72", "INTEGER"},
		{sysServices, "-72", "INTEGER"},
		{sysServices, "abc", "OCTET STRING"},
		{sysServices, "18446744073709551615", "OCTET STRING"},
		{ipAdEntryAddr, "10.0.0.1", "IpAddress"},
		{ipAdEntryAddr, "v6", "OCTET STRING"},
		{ipAdEntryAddr, "2001:db8::1", "OCTET STRING"},
	}
	for _, c := range cases {
		if got := r.EmittedTag(mustOID(t, c.oid), c.value); got != c.want {
			t.Errorf("EmittedTag(%s, %q) = %q, want %q", c.oid, c.value, got, c.want)
		}
	}
}

// The vectors hold what nl6's own encoder answers, so this fails when
// EmittedTag and the encoder part ways.
func TestEmittedTagMatchesNL6(t *testing.T) {
	r, err := LoadRules()
	if err != nil {
		t.Fatal(err)
	}
	if len(r.TagVectors) == 0 {
		t.Fatal("no tag vector")
	}
	seen := map[string]bool{}
	for _, v := range r.TagVectors {
		seen[v.Tag] = true
		if got := r.EmittedTag(mustOID(t, v.OID), v.Value); got != v.Tag {
			t.Errorf("EmittedTag(%s, %q) = %q, nl6 sends %q", v.OID, v.Value, got, v.Tag)
		}
	}
	for _, typ := range []string{typeInteger, typeOctets, typeObjectID, typeIPAddress,
		typeCounter32, typeGauge32, typeTimeTicks, typeCounter64} {
		if !seen[typ] {
			t.Errorf("no vector has tag %s", typ)
		}
	}
}

func TestDeclaredTagArcBoundary(t *testing.T) {
	r := &Rules{TypeTable: []TypeEntry{{Prefix: ".1.3.6.1.2.1.2.2.1.10", Tag: "Counter32"}}}
	cases := []struct{ oid, want string }{
		{".1.3.6.1.2.1.2.2.1.10", "Counter32"},
		{".1.3.6.1.2.1.2.2.1.10.1", "Counter32"},
		{".1.3.6.1.2.1.2.2.1.100.1", ""},
		{".1.3.6.1.2.1.2.2.1", ""},
	}
	for _, c := range cases {
		if got := r.DeclaredTag(mustOID(t, c.oid)); got != c.want {
			t.Errorf("DeclaredTag(%s) = %q, want %q", c.oid, got, c.want)
		}
	}
}
