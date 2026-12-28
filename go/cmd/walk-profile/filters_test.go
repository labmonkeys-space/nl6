/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/hex"
	"testing"
)

// walkRow builds a row as LoadModel leaves it, with its OID parsed.
func walkRow(t *testing.T, oid, typ, value string) WalkRow {
	t.Helper()
	r := WalkRow{OID: oid, Type: typ, Value: value}
	if err := r.validate(); err != nil {
		t.Fatal(err)
	}
	return r
}

// testRules returns rules made for the tests, with a few types and four engine
// columns. Which objects nl6 types can change, and these tests are about what the
// tool does with a type and not about nl6's list.
func testRules() *Rules {
	return &Rules{
		TypeTable: []TypeEntry{
			{Prefix: ".1.3.6.1.2.1.1.2", Tag: typeObjectID},
			{Prefix: ".1.3.6.1.2.1.1.3", Tag: typeTimeTicks},
			{Prefix: ".1.3.6.1.2.1.2.2.1.5", Tag: typeGauge32},
			{Prefix: ".1.3.6.1.2.1.2.2.1.10", Tag: typeCounter32},
			{Prefix: ".1.3.6.1.2.1.4.20.1.1", Tag: typeIPAddress},
			{Prefix: ".1.3.6.1.2.1.25.1.1", Tag: typeTimeTicks},
			{Prefix: ".1.3.6.1.2.1.31.1.1.1.6", Tag: typeCounter64},
			{Prefix: ".1.3.6.1.2.1.31.1.1.1.18", Tag: typeOctets},
		},
		CyclerColumns: []string{
			".1.3.6.1.2.1.2.2.1.7", ".1.3.6.1.2.1.2.2.1.8", ".1.3.6.1.2.1.2.2.1.10", ".1.3.6.1.2.1.31.1.1.1.6",
		},
		StateSeedColumns:   []string{".1.3.6.1.2.1.2.2.1.7", ".1.3.6.1.2.1.2.2.1.8"},
		LiveSystemOIDs:     []string{".1.3.6.1.2.1.1.3.0", ".1.3.6.1.2.1.1.5.0", ".1.3.6.1.2.1.1.6.0"},
		LLDPRoot:           ".1.0.8802.1.1.2",
		MaxResourceIfIndex: 65535,
		Sentinels:          []string{"endOfMibView", "noSuchObject"},
	}
}

func hexOf(s string) string { return hex.EncodeToString([]byte(s)) }

func TestFilterName(t *testing.T) {
	rules := testRules()
	cases := []struct{ name, oid, ownPEN, want string }{
		{"sysUpTime", ".1.3.6.1.2.1.1.3.0", "9", ReasonLiveObject},
		{"sysName", ".1.3.6.1.2.1.1.5.0", "9", ReasonLiveObject},
		{"sysLocation", ".1.3.6.1.2.1.1.6.0", "9", ReasonLiveObject},
		{"sysDescr", ".1.3.6.1.2.1.1.1.0", "9", ""},
		{"lldpRemSysName", ".1.0.8802.1.1.2.1.4.1.1.9.1.2.3", "9", ReasonLLDP},
		{"the LLDP root itself", ".1.0.8802.1.1.2", "9", ReasonLLDP},
		{"next to the LLDP root", ".1.0.8802.1.1.20.1", "9", ""},
		{"snmpEngineID", ".1.3.6.1.6.3.10.2.1.1.0", "9", ReasonSNMPFramework},
		{"next to the framework group", ".1.3.6.1.6.3.100.1.0", "9", ""},
		{"another vendor", ".1.3.6.1.4.1.2636.1", "9", ReasonForeignArc},
		{"a PEN that starts with the own one", ".1.3.6.1.4.1.99.1", "9", ReasonForeignArc},
		{"a PEN the own one starts with", ".1.3.6.1.4.1.9.1", "99", ReasonForeignArc},
		{"own vendor", ".1.3.6.1.4.1.9.9.1", "9", ""},
		{"no own PEN", ".1.3.6.1.4.1.9.9.1", "", ReasonForeignArc},
		{"no own PEN, standard object", ".1.3.6.1.2.1.2.2.1.2.1", "", ""},
		{"next to the enterprises arc", ".1.3.6.1.4.10.2636.1", "9", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := filterName(walkRow(t, c.oid, typeInteger, "1"), c.ownPEN, rules); got != c.want {
				t.Errorf("filterName(%s) = %q, want %q", c.oid, got, c.want)
			}
		})
	}
}

func TestFilterValue(t *testing.T) {
	const (
		slug         = "example_router"
		metricOID    = ".1.3.6.1.2.1.25.3.3.1.2.1"
		sysDescr     = ".1.3.6.1.2.1.1.1.0"
		sysObjectID  = ".1.3.6.1.2.1.1.2.0"
		sysServices  = ".1.3.6.1.2.1.1.7.0"
		ifDescr      = ".1.3.6.1.2.1.2.2.1.2.1"
		ifSpeed      = ".1.3.6.1.2.1.2.2.1.5.1"
		ifInOctets   = ".1.3.6.1.2.1.2.2.1.10.1"
		ifHCInOctets = ".1.3.6.1.2.1.31.1.1.1.6.1"
		ifAlias      = ".1.3.6.1.2.1.31.1.1.1.18.1"
		ipAdEntAddr  = ".1.3.6.1.2.1.4.20.1.1.10.0.0.1"
		hrUptime     = ".1.3.6.1.2.1.25.1.1.0"
		ciscoOID     = ".1.3.6.1.4.1.9.1.1"
		juniperOID   = ".1.3.6.1.4.1.2636.1.1"
	)
	rules := testRules()
	rules.VendorOIDs = map[string][]string{slug: {metricOID}, "another_router": {sysServices}}

	cases := []struct {
		name, oid, typ, value string
		ownPEN                string
		reason                string
		response              string // when reason is ""
	}{
		{name: "metric OID", oid: metricOID, typ: typeInteger, value: "5", reason: ReasonMetricOID},
		{name: "metric OID of another profile", oid: sysServices, typ: typeInteger, value: "5", response: "5"},
		{name: "foreign arc in a value", oid: sysObjectID, typ: typeObjectID, value: juniperOID, reason: ReasonForeignArc},
		{name: "arc boundary in a value", oid: sysObjectID, typ: typeObjectID, value: ".1.3.6.1.4.1.99.1", reason: ReasonForeignArc},
		{name: "any arc in a value without an own PEN", oid: sysObjectID, typ: typeObjectID, value: ciscoOID, ownPEN: "none", reason: ReasonForeignArc},
		{name: "own arc in a value", oid: sysObjectID, typ: typeObjectID, value: ciscoOID, response: ciscoOID},
		{name: "text that reads as a foreign OID", oid: sysDescr, typ: typeOctets, value: hexOf(juniperOID), response: juniperOID},
		{name: "invalid UTF-8", oid: sysDescr, typ: typeOctets, value: "c3", reason: ReasonBinaryOctets},
		{name: "NUL", oid: sysDescr, typ: typeOctets, value: "00", response: "\x00"},
		{name: "bytes that are UTF-8", oid: sysDescr, typ: typeOctets, value: "001a2b3c0012", response: "\x00\x1a\x2b\x3c\x00\x12"},
		{name: "empty string", oid: sysDescr, typ: typeOctets, value: "", response: ""},
		{name: "text with its spaces", oid: sysDescr, typ: typeOctets, value: hexOf(" é\r\n"), response: " é\r\n"},
		{name: "noSuchObject", oid: sysDescr, typ: typeOctets, value: hexOf("noSuchObject"), reason: ReasonSentinel},
		{name: "endOfMibView", oid: ifAlias, typ: typeOctets, value: hexOf("endOfMibView"), reason: ReasonSentinel},
		{name: "text that holds a sentinel", oid: sysDescr, typ: typeOctets, value: hexOf("noSuchObject seen"), response: "noSuchObject seen"},
		{name: "text on a counter", oid: ifInOctets, typ: typeOctets, value: hexOf("abc"), reason: ReasonDeclaredFallback},
		{name: "Gauge32 nl6 does not type", oid: sysServices, typ: typeGauge32, value: "7", reason: ReasonTypeMismatch},
		{name: "numeric text nl6 does not type", oid: ifDescr, typ: typeOctets, value: hexOf("42"), reason: ReasonTypeMismatch},
		{name: "numeric text on a declared string", oid: ifAlias, typ: typeOctets, value: hexOf("42"), response: "42"},
		{name: "number on a declared string", oid: ifAlias, typ: typeInteger, value: "42", reason: ReasonTypeMismatch},
		{name: "INTEGER on a gauge", oid: ifSpeed, typ: typeInteger, value: "-1", reason: ReasonTypeMismatch},
		{name: "address nl6 does not type", oid: sysServices, typ: typeIPAddress, value: "10.0.0.1", reason: ReasonTypeMismatch},
		{name: "address", oid: ipAdEntAddr, typ: typeIPAddress, value: "10.0.0.1", response: "10.0.0.1"},
		{name: "OID nl6 does not type", oid: sysServices, typ: typeObjectID, value: ".0.0", reason: ReasonTypeMismatch},
		{name: "Opaque", oid: sysServices, typ: typeOpaque, value: "9f78", reason: ReasonTypeMismatch},
		{name: "Opaque on a declared string", oid: ifAlias, typ: typeOpaque, value: "ff", reason: ReasonTypeMismatch},
		{name: "Counter64", oid: ifHCInOctets, typ: typeCounter64, value: "5", response: "5"},
		{name: "negative INTEGER", oid: sysServices, typ: typeInteger, value: "-5", response: "-5"},
		{name: "hrSystemUptime marks a served object", oid: hrUptime, typ: typeTimeTicks, value: "5", response: "5"},

		// A row with two reasons gives the first one in the order of the checks.
		{name: "metric before foreign", oid: metricOID, typ: typeObjectID, value: juniperOID, reason: ReasonMetricOID},
		{name: "metric before binary", oid: metricOID, typ: typeOctets, value: "ff", reason: ReasonMetricOID},
		{name: "metric before sentinel", oid: metricOID, typ: typeOctets, value: hexOf("noSuchObject"), reason: ReasonMetricOID},
		{name: "metric before mismatch", oid: metricOID, typ: typeGauge32, value: "5", reason: ReasonMetricOID},
		{name: "foreign before fallback", oid: ifInOctets, typ: typeObjectID, value: juniperOID, reason: ReasonForeignArc},
		{name: "foreign before mismatch", oid: sysServices, typ: typeObjectID, value: juniperOID, reason: ReasonForeignArc},
		{name: "binary before fallback", oid: ifInOctets, typ: typeOctets, value: "ff", reason: ReasonBinaryOctets},
		{name: "sentinel before fallback", oid: ifInOctets, typ: typeOctets, value: hexOf("noSuchObject"), reason: ReasonSentinel},
		{name: "fallback before mismatch", oid: ifInOctets, typ: typeCounter64, value: "4294967296", reason: ReasonDeclaredFallback},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ownPEN := "9"
			if c.ownPEN == "none" {
				ownPEN = ""
			}
			got, reason := filterValue(walkRow(t, c.oid, c.typ, c.value), slug, ownPEN, rules)
			if reason != c.reason {
				t.Fatalf("reason %q, want %q", reason, c.reason)
			}
			var want Row
			if c.reason == "" {
				want = Row{OID: c.oid, Response: c.response}
			}
			if got != want {
				t.Errorf("row %+q, want %+q", got, want)
			}
		})
	}
}

// The metric OIDs are those of the profile the row is rendered for.
func TestFilterValueMetricOIDPerSlug(t *testing.T) {
	rules := testRules()
	row := walkRow(t, ".1.3.6.1.2.1.25.3.3.1.2.1", typeInteger, "5")
	rules.VendorOIDs = map[string][]string{"arista_7280r3": {row.OID}}
	for slug, want := range map[string]string{"arista_7280r3": ReasonMetricOID, "example_router": ""} {
		if _, reason := filterValue(row, slug, "9", rules); reason != want {
			t.Errorf("%s: reason %q, want %q", slug, reason, want)
		}
	}
}

func TestOctetsToResponse(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"", "", true},
		{"616263", "abc", true},
		{"00", "\x00", true},
		{"c3a9", "é", true},
		{"efbfbd", "\uFFFD", true},
		{"c3", "", false},
		{"61ff", "", false},
		{"eda080", "", false}, // a surrogate half
		{"6", "", false},
		{"zz", "", false},
	}
	for _, c := range cases {
		if got, ok := octetsToResponse(c.in); got != c.want || ok != c.ok {
			t.Errorf("octetsToResponse(%q) = %q, %v, want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}
