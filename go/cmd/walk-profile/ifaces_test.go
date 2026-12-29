/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// ifDescrRows gives one ifDescr row per ifIndex, in the order given.
func ifDescrRows(t *testing.T, ifIndexes ...string) []WalkRow {
	t.Helper()
	var rows []WalkRow
	for _, n := range ifIndexes {
		rows = append(rows, walkRow(t, ".1.3.6.1.2.1.2.2.1.2."+n, typeOctets, hexOf("if"+n)))
	}
	return rows
}

func checkIfMap(t *testing.T, m ifMap, want map[uint32]uint32) {
	t.Helper()
	if !maps.Equal(m.old2new, want) {
		t.Errorf("map %v, want %v", m.old2new, want)
	}
}

func TestBuildIfMapDense(t *testing.T) {
	rows := append(ifDescrRows(t, "3", "70000", "12"),
		walkRow(t, ".1.3.6.1.2.1.2.2.1.2.0", typeOctets, ""),      // no interface has ifIndex 0
		walkRow(t, ".1.3.6.1.2.1.2.2.1.2.5.1", typeOctets, ""),    // not an ifTable instance
		walkRow(t, ".1.3.6.1.2.1.2.2.1.2", typeOctets, ""),        // no instance
		walkRow(t, ".1.3.6.1.2.1.2.2.1.7.6", typeInteger, "1"),    // another ifTable column
		walkRow(t, ".1.3.6.1.2.1.2.2.1.20.7", typeCounter32, "1")) // shares the text of the prefix
	m, dropped := buildIfMap(rows, 65535)
	checkIfMap(t, m, map[uint32]uint32{3: 1, 12: 2, 70000: 3})
	if len(dropped) != 0 {
		t.Errorf("dropped %v", dropped)
	}
}

func TestBuildIfMapOverflow(t *testing.T) {
	m, dropped := buildIfMap(ifDescrRows(t, "3", "70000", "12"), 2)
	checkIfMap(t, m, map[uint32]uint32{3: 1, 12: 2})
	want := []Dropped{{OID: ".1.3.6.1.2.1.2.2.1.2.70000", Reason: ReasonIfIndexOverflow}}
	if !slices.Equal(dropped, want) {
		t.Errorf("dropped %v, want %v", dropped, want)
	}

	m, dropped = buildIfMap(ifDescrRows(t, "3", "70000", "12"), 3)
	checkIfMap(t, m, map[uint32]uint32{3: 1, 12: 2, 70000: 3})
	if len(dropped) != 0 {
		t.Errorf("at the limit, dropped %v", dropped)
	}
}

func TestRewriteRow(t *testing.T) {
	const (
		ifEntry       = ".1.3.6.1.2.1.2.2.1"
		ifXEntry      = ".1.3.6.1.2.1.31.1.1.1"
		ifStackEntry  = ".1.3.6.1.2.1.31.1.2.1"
		ipAdEntIf     = ".1.3.6.1.2.1.4.20.1.2.10.0.0.1"
		entAlias      = ".1.3.6.1.2.1.47.1.3.2.1.2.1001.0"
		ipAddrPrefix  = ".1.3.6.1.2.1.4.34.1.5.1.4.10.0.0.1"
		prefixOrigin  = ".1.3.6.1.2.1.4.32.1.5"
		ospfNbrState  = ".1.3.6.1.2.1.14.10.1.6.10.0.0.1"
		defaultRouter = ".1.3.6.1.2.1.4.37.1.4.1.4.10.0.0.1"
		sysObjectID   = ".1.3.6.1.2.1.1.2.0"
	)
	rules, tables := testRules(), loadTables(t)
	m, _ := buildIfMap(ifDescrRows(t, "3", "12", "70000"), 65535)

	cases := []struct {
		name, oid, typ, value string
		wantOID, wantValue    string // "" for a field that stays as it is
		reason                string
	}{
		// The OID of the row.
		{name: "ifTable", oid: ifEntry + ".2.70000", typ: typeOctets, value: "6162", wantOID: ifEntry + ".2.3"},
		{name: "ifXTable", oid: ifXEntry + ".1.12", typ: typeOctets, value: "6162", wantOID: ifXEntry + ".1.2"},
		{name: "ifStackTable, both parts", oid: ifStackEntry + ".3.12.3", typ: typeInteger, value: "1", wantOID: ifStackEntry + ".3.2.1"},
		{name: "ifStackTable, nothing above", oid: ifStackEntry + ".3.0.3", typ: typeInteger, value: "1", wantOID: ifStackEntry + ".3.0.1"},
		{name: "ifStackTable, nothing below", oid: ifStackEntry + ".3.3.0", typ: typeInteger, value: "1", wantOID: ifStackEntry + ".3.1.0"},
		{name: "ifIndex after an address", oid: defaultRouter + ".12", typ: typeGauge32, value: "9", wantOID: defaultRouter + ".2"},
		{name: "ospfNbrTable with an address", oid: ospfNbrState + ".0", typ: typeInteger, value: "8"},
		{name: "ospfNbrTable without an address", oid: ospfNbrState + ".12", typ: typeInteger, value: "8", wantOID: ospfNbrState + ".2"},
		{name: "dot3StatsTable zero", oid: ".1.3.6.1.2.1.10.7.2.1.19.0", typ: typeInteger, value: "3"},
		{name: "table with no ifIndex", oid: ".1.3.6.1.2.1.47.1.1.1.1.2.12", typ: typeOctets, value: "6162"},
		{name: "scalar", oid: ".1.3.6.1.2.1.1.1.0", typ: typeOctets, value: "6162"},
		{name: "ifNumber keeps its value", oid: ".1.3.6.1.2.1.2.1.0", typ: typeInteger, value: "12"},
		{name: "ifTable zero", oid: ifEntry + ".2.0", typ: typeOctets, value: "6162", reason: ReasonUnknownIfIndex},
		{name: "ifXTable zero", oid: ifXEntry + ".1.0", typ: typeOctets, value: "6162", reason: ReasonUnknownIfIndex},
		{name: "ifTable outside the set", oid: ifEntry + ".3.99", typ: typeInteger, value: "6", reason: ReasonUnknownIfIndex},
		{name: "ifStackTable, higher outside the set", oid: ifStackEntry + ".3.99.3", typ: typeInteger, value: "1", reason: ReasonUnknownIfIndex},
		{name: "ifStackTable, lower outside the set", oid: ifStackEntry + ".3.3.99", typ: typeInteger, value: "1", reason: ReasonUnknownIfIndex},
		{name: "a new number is not an old one", oid: ifEntry + ".3.1", typ: typeInteger, value: "6", reason: ReasonUnknownIfIndex},
		{name: "ifStackTable, one part", oid: ifStackEntry + ".3.3", typ: typeInteger, value: "1", reason: ReasonBadInstance},
		{name: "column without an instance", oid: ifEntry + ".2", typ: typeOctets, value: "6162", reason: ReasonBadInstance},
		{name: "ifTable, two parts", oid: ifEntry + ".2.3.0", typ: typeOctets, value: "6162", reason: ReasonBadInstance},
		{name: "vendor table", oid: ".1.3.6.1.4.1.9.9.999.1.5", typ: typeInteger, value: "1", reason: ReasonUnknownObject},
		{name: "vendor table row that ends in 0", oid: ".1.3.6.1.4.1.2636.3.1.13.1.8.9.1.0.0", typ: typeGauge32, value: "1", reason: ReasonUnknownObject},
		{name: "scalar with another instance", oid: ".1.3.6.1.2.1.1.1.1", typ: typeOctets, value: "6162", reason: ReasonUnknownObject},

		// The columns nl6 owns.
		{name: "owned", oid: ifEntry + ".10.3", typ: typeCounter32, value: "5", reason: ReasonCyclerOwned},
		{name: "owned, ifXTable", oid: ifXEntry + ".6.3", typ: typeCounter64, value: "5", reason: ReasonCyclerOwned},
		{name: "owned, outside the set", oid: ifEntry + ".10.99", typ: typeCounter32, value: "5", reason: ReasonCyclerOwned},
		{name: "owned, zero", oid: ifEntry + ".10.0", typ: typeCounter32, value: "5", reason: ReasonCyclerOwned},
		{name: "owned, instance that does not decode", oid: ifEntry + ".10.3.4", typ: typeCounter32, value: "5", reason: ReasonCyclerOwned},
		{name: "ifAdminStatus seeds the state", oid: ifEntry + ".7.12", typ: typeInteger, value: "1", wantOID: ifEntry + ".7.2"},
		{name: "ifOperStatus seeds the state", oid: ifEntry + ".8.12", typ: typeInteger, value: "1", wantOID: ifEntry + ".8.2"},
		{name: "ifAdminStatus testing", oid: ifEntry + ".7.12", typ: typeInteger, value: "3", wantOID: ifEntry + ".7.2"},
		{name: "ifAdminStatus above its range", oid: ifEntry + ".7.12", typ: typeInteger, value: "4", reason: ReasonNotAState},
		{name: "ifAdminStatus zero", oid: ifEntry + ".7.12", typ: typeInteger, value: "0", reason: ReasonNotAState},
		{name: "ifAdminStatus as text", oid: ifEntry + ".7.12", typ: typeOctets, value: hexOf("up"), reason: ReasonNotAState},
		{name: "ifAdminStatus octets whose hex reads as a state", oid: ifEntry + ".7.12", typ: typeOctets, value: "01", reason: ReasonNotAState},
		{name: "ifAdminStatus of another number type", oid: ifEntry + ".7.12", typ: typeGauge32, value: "1", reason: ReasonNotAState},
		{name: "ifOperStatus lowerLayerDown", oid: ifEntry + ".8.12", typ: typeInteger, value: "7", wantOID: ifEntry + ".8.2"},
		{name: "ifOperStatus above its range", oid: ifEntry + ".8.12", typ: typeInteger, value: "8", reason: ReasonNotAState},
		{name: "ifOperStatus zero", oid: ifEntry + ".8.12", typ: typeInteger, value: "0", reason: ReasonNotAState},
		{name: "ifOperStatus negative", oid: ifEntry + ".8.12", typ: typeInteger, value: "-1", reason: ReasonNotAState},
		{name: "ifOperStatus as text", oid: ifEntry + ".8.12", typ: typeOctets, value: hexOf("up"), reason: ReasonNotAState},
		{name: "state outside the set", oid: ifEntry + ".8.99", typ: typeInteger, value: "8", reason: ReasonUnknownIfIndex},
		{name: "the same number in another column", oid: ifEntry + ".3.12", typ: typeInteger, value: "135", wantOID: ifEntry + ".3.2"},

		// A value that is an ifIndex.
		{name: "ipAdEntIfIndex", oid: ipAdEntIf, typ: typeInteger, value: "12", wantValue: "2"},
		{name: "ifIndex, OID and value", oid: ifEntry + ".1.70000", typ: typeInteger, value: "70000", wantOID: ifEntry + ".1.3", wantValue: "3"},
		{name: "ifIndex value sent as Gauge32", oid: ipAdEntIf, typ: typeGauge32, value: "12", wantValue: "2"},
		{name: "ifStackHigherLayer zero", oid: ifStackEntry + ".1.0.3", typ: typeInteger, value: "0", wantOID: ifStackEntry + ".1.0.1"},
		{name: "value outside the set", oid: ipAdEntIf, typ: typeInteger, value: "99", reason: ReasonUnknownIfIndex},
		{name: "negative value", oid: ipAdEntIf, typ: typeInteger, value: "-1", reason: ReasonNotIfIndex},
		{name: "value above 32 bits", oid: ipAdEntIf, typ: typeCounter64, value: "4294967299", reason: ReasonNotIfIndex},
		{name: "octets whose hex reads as an ifIndex", oid: ipAdEntIf, typ: typeOctets, value: "12", reason: ReasonNotIfIndex},
		{name: "Opaque whose hex reads as an ifIndex", oid: ipAdEntIf, typ: typeOpaque, value: "12", reason: ReasonNotIfIndex},
		{name: "address in an ifIndex column", oid: ipAdEntIf, typ: typeIPAddress, value: "0.0.0.12", reason: ReasonNotIfIndex},
		{name: "number in another column", oid: ".1.3.6.1.2.1.4.20.1.4.10.0.0.1", typ: typeInteger, value: "12"},

		// A value that points at a row.
		{name: "pointer into ifTable", oid: entAlias, typ: typeObjectID, value: ifEntry + ".1.70000", wantValue: ifEntry + ".1.3"},
		{name: "pointer into ifXTable", oid: entAlias, typ: typeObjectID, value: ifXEntry + ".1.12", wantValue: ifXEntry + ".1.2"},
		{name: "pointer to an owned column", oid: entAlias, typ: typeObjectID, value: ifEntry + ".10.12", wantValue: ifEntry + ".10.2"},
		{name: "pointer into ipAddressPrefixTable", oid: ipAddrPrefix, typ: typeObjectID,
			value: prefixOrigin + ".12.1.4.10.0.0.0.24", wantValue: prefixOrigin + ".2.1.4.10.0.0.0.24"},
		{name: "pointer from a scalar", oid: sysObjectID, typ: typeObjectID, value: ifEntry + ".1.12", wantValue: ifEntry + ".1.2"},
		{name: "pointer outside the set", oid: entAlias, typ: typeObjectID, value: ifEntry + ".1.99", reason: ReasonUnknownIfIndex},
		{name: "pointer to ifIndex zero", oid: entAlias, typ: typeObjectID, value: ifEntry + ".1.0", reason: ReasonUnknownIfIndex},
		{name: "pointer that does not decode", oid: entAlias, typ: typeObjectID, value: ifEntry + ".1.3.4", reason: ReasonBadInstance},
		{name: "null pointer", oid: entAlias, typ: typeObjectID, value: ".0.0"},
		{name: "pointer to a column", oid: entAlias, typ: typeObjectID, value: ifEntry + ".1"},
		{name: "pointer to an entry", oid: entAlias, typ: typeObjectID, value: ifEntry},
		{name: "pointer to a scalar", oid: entAlias, typ: typeObjectID, value: ".1.3.6.1.2.1.1.1.0"},
		{name: "pointer outside the extract", oid: entAlias, typ: typeObjectID, value: ".1.3.6.1.4.1.9.1.1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := walkRow(t, c.oid, c.typ, c.value)
			got, reason := rewriteRow(in, m, tables, rules)
			if reason != c.reason {
				t.Fatalf("reason %q, want %q", reason, c.reason)
			}
			if in.oid.String() != c.oid {
				t.Errorf("the walk row now has the OID %s", in.oid)
			}
			if reason != "" {
				return
			}
			want := walkRow(t, orElse(c.wantOID, c.oid), c.typ, orElse(c.wantValue, c.value))
			if got.OID != want.OID || !slices.Equal(got.oid, want.oid) || got.Type != want.Type || got.Value != want.Value {
				t.Errorf("row %v, want %v", got, want)
			}
		})
	}
}

// Each owned column is reported as owned, except the two that seed the state. It
// reads nl6's own list, since the extract has to know the table of each column.
func TestRewriteRowOwnedColumns(t *testing.T) {
	rules, err := LoadRules()
	if err != nil {
		t.Fatal(err)
	}
	tables := loadTables(t)
	m, _ := buildIfMap(ifDescrRows(t, "3"), 65535)
	for _, column := range rules.CyclerColumns {
		want := ReasonCyclerOwned
		if slices.Contains(rules.StateSeedColumns, column) {
			want = ""
		}
		if _, reason := rewriteRow(walkRow(t, column+".3", typeInteger, "1"), m, tables, rules); reason != want {
			t.Errorf("%s: reason %q, want %q", column, reason, want)
		}
	}
}

func TestHCKeysOnePerInterface(t *testing.T) {
	m, _ := buildIfMap(ifDescrRows(t, "3", "12", "70000"), 65535)
	want := []Row{
		{OID: ".1.3.6.1.2.1.31.1.1.1.6.1", Response: "0"},
		{OID: ".1.3.6.1.2.1.31.1.1.1.6.2", Response: "0"},
		{OID: ".1.3.6.1.2.1.31.1.1.1.6.3", Response: "0"},
	}
	if got := hcKeys(m); !slices.Equal(got, want) {
		t.Errorf("keys %v, want %v", got, want)
	}
}

func TestNoInterfacesNoKeys(t *testing.T) {
	m, dropped := buildIfMap([]WalkRow{
		walkRow(t, ".1.3.6.1.2.1.1.1.0", typeOctets, "6162"),
		walkRow(t, ".1.3.6.1.2.1.31.1.1.1.6.1", typeCounter64, "5"),
	}, 65535)
	checkIfMap(t, m, nil)
	if keys := hcKeys(m); len(keys) != 0 || len(dropped) != 0 {
		t.Errorf("keys %v and dropped %v, want none", keys, dropped)
	}
}

// Zero means no interface. It stays zero where the MIB allows it, even with an
// interface set that holds nothing.
func TestZeroIfIndexStaysZero(t *testing.T) {
	rules, tables := testRules(), loadTables(t)
	for _, set := range [][]string{nil, {"3"}} {
		m, _ := buildIfMap(ifDescrRows(t, set...), 65535)
		for _, r := range []WalkRow{
			walkRow(t, ".1.3.6.1.2.1.31.1.2.1.3.0.0", typeInteger, "1"),
			walkRow(t, ".1.3.6.1.2.1.4.24.7.1.7.1.4.10.0.0.0.8.2.0.0.1.4.10.0.0.1", typeInteger, "0"),
		} {
			got, reason := rewriteRow(r, m, tables, rules)
			if reason != "" || got.OID != r.OID || got.Value != r.Value {
				t.Errorf("set %v: %v becomes %v, reason %q", set, r, got, reason)
			}
		}
	}
}

func TestStackNameNotes(t *testing.T) {
	const (
		descr  = ".1.3.6.1.2.1.2.2.1.2."
		name   = ".1.3.6.1.2.1.31.1.1.1.1."
		status = ".1.3.6.1.2.1.31.1.2.1.3."
	)
	rows := []Row{
		{descr + "1", "ge-0/0/0"}, {descr + "2", "ge-0/0/0.0"}, {descr + "3", "ae0"},
		{descr + "4", "ge-0/0/0.01"}, {descr + "5", "ge-0/0/01"}, {descr + "6", "ge-0/0/0.x"},
		{descr + "7", "Vlan interface"}, {descr + "8", "Port 1"}, {descr + "9", "xge-0/0/0.1"},
		{descr + "11", ".5"},
		{descr + "12", "ge-0/0/0.4294967295"}, {descr + "13", "ge-0/0/0.4294967296"},
		{name + "7", "Gi1.100"}, {name + "8", "Gi1"},
	}
	cases := []struct {
		name  string
		stack Row
		note  bool
	}{
		{"subinterface", Row{status + "2.1", "1"}, false},
		{"subinterface by ifName alone", Row{status + "7.8", "1"}, true},
		{"aggregate", Row{status + "3.1", "1"}, true},
		{"the lower layer is the subinterface", Row{status + "1.2", "1"}, true},
		{"unit with a leading zero", Row{status + "4.1", "1"}, true},
		{"no dot", Row{status + "5.1", "1"}, true},
		{"largest unit", Row{status + "12.1", "1"}, false},
		{"unit above 32 bits", Row{status + "13.1", "1"}, true},
		{"unit that is no number", Row{status + "6.1", "1"}, true},
		{"parent name inside another", Row{status + "9.1", "1"}, true},
		{"higher layer without a name", Row{status + "10.1", "1"}, true},
		{"lower layer without a name", Row{status + "2.10", "1"}, true},
		{"unit of a lower layer without a name", Row{status + "11.10", "1"}, true},
		{"nothing above", Row{status + "0.1", "1"}, false},
		{"nothing below", Row{status + "3.0", "1"}, false},
		{"not active", Row{status + "3.1", "2"}, false},
		{"another column", Row{".1.3.6.1.2.1.31.1.2.1.1.3.1", "1"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			notes := stackNameNotes(append(slices.Clone(rows), c.stack))
			if (len(notes) == 1) != c.note || len(notes) > 1 {
				t.Errorf("notes %q, want one: %v", notes, c.note)
			}
		})
	}

	// The names may come after the stack rows, and a note stays on one line.
	got := stackNameNotes([]Row{
		{status + "2.1", "1"}, {status + "3.1", "1"},
		{descr + "1", "a\n\tb"}, {descr + "2", "c"}, {descr + "3", "d"},
	})
	want := []string{
		`ifStackTable puts ifIndex 2 of the profile ("c") over ifIndex 1 ("a\n\tb"), and the name is not <parent>.<n>`,
		`ifStackTable puts ifIndex 3 of the profile ("d") over ifIndex 1 ("a\n\tb"), and the name is not <parent>.<n>`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("notes %q, want %q", got, want)
	}

	// nl6 serves an empty ifDescr, and the note then shows the ifName.
	checkEqual(t, "notes", stackNameNotes([]Row{
		{descr + "1", ""}, {descr + "2", ""}, {name + "1", "Gi1"}, {name + "2", "Gi1.100"}, {status + "2.1", "1"},
	}), []string{`ifStackTable puts ifIndex 2 of the profile ("Gi1.100") over ifIndex 1 ("Gi1"), and the name is not <parent>.<n>`})
}

func TestIfNumberNote(t *testing.T) {
	const ifNumber = ".1.3.6.1.2.1.2.1.0"
	m, _ := buildIfMap(ifDescrRows(t, "3", "12"), 65535)
	if note := ifNumberNote([]Row{{ifNumber, "2"}}, m); note != "" {
		t.Errorf("same number: note %q", note)
	}
	if note := ifNumberNote([]Row{{".1.3.6.1.2.1.1.7.0", "72"}}, m); note != "" {
		t.Errorf("not served: note %q", note)
	}
	note := ifNumberNote([]Row{{".1.3.6.1.2.1.1.7.0", "2"}, {ifNumber, "30"}}, m)
	if !strings.Contains(note, `"30"`) || !strings.Contains(note, "2 interfaces") {
		t.Errorf("note %q does not give both numbers", note)
	}
}

// nl6 answers the ifOperStatus that ifAdminStatus forces, whatever the walk has.
func TestForcedOperNotes(t *testing.T) {
	const admin, oper = ".1.3.6.1.2.1.2.2.1.7.", ".1.3.6.1.2.1.2.2.1.8."
	got := forcedOperNotes([]Row{
		{admin + "1", "2"}, {admin + "2", "2"}, {admin + "3", "3"}, {admin + "4", "3"},
		{admin + "5", "1"}, {admin + "6", "2"}, {admin + "10", "2"}, {admin + "11", "4"},
		{oper + "1", "1"}, {oper + "2", "2"}, {oper + "3", "2"}, {oper + "4", "3"},
		{oper + "5", "2"}, {oper + "7", "2"}, {oper + "10", "7"}, {oper + "11", "1"},
	})
	checkEqual(t, "notes", got, []string{
		`ifOperStatus.1 of the profile is "1" and nl6 answers "2", because ifAdminStatus.1 is "2"`,
		`ifOperStatus.3 of the profile is "2" and nl6 answers "3", because ifAdminStatus.3 is "3"`,
		`ifOperStatus.10 of the profile is "7" and nl6 answers "2", because ifAdminStatus.10 is "2"`,
	})
}

func TestUnrenumberedNotes(t *testing.T) {
	const (
		route     = ".1.3.6.1.2.1.4.24.7.1.8.1.4.10.0.0.0.8."
		nextHop   = ".1.4.10.0.0.1"
		neighbour = ".1.3.6.1.2.1.4.35.1.7.1."
		prefix    = ".1.3.6.1.2.1.4.32.1.5.1."
		pointer   = ".1.3.6.1.2.1.4.34.1.5.1.4.10.0.0."
		v6        = ".254.128.0.0.0.0.0.0.0.0.0.0.0.0.0.1"
		oidNote   = "an OBJECT IDENTIFIER index part is not renumbered and may hold an old ifIndex (rows: "
		zoneNote  = "the zone of an address in an index is not renumbered and may hold an old ifIndex (rows: "
	)
	integer := func(oid string) WalkRow { return walkRow(t, oid, typeInteger, "1") }
	pointTo := func(last, target string) WalkRow { return walkRow(t, pointer+last, typeObjectID, target) }
	cases := []struct {
		name string
		rows []WalkRow
		want []string
	}{
		{"null policy", []WalkRow{integer(route + "2.0.0" + nextHop)}, nil},
		{"empty policy", []WalkRow{integer(route + "0" + nextHop)}, nil},
		{"policy", []WalkRow{integer(route + "3.0.0.7" + nextHop)},
			[]string{oidNote + "1, first of the profile: " + route + "3.0.0.7" + nextHop + ")"}},
		{"policy of two arcs", []WalkRow{integer(route + "2.0.7" + nextHop)},
			[]string{oidNote + "1, first of the profile: " + route + "2.0.7" + nextHop + ")"}},
		{"addresses without a zone", []WalkRow{integer(neighbour + "1.4.10.0.0.1"), integer(neighbour + "2.16" + v6), integer(neighbour + "0.0")}, nil},
		{"IPv4 zone", []WalkRow{integer(neighbour + "3.8.10.0.0.1.0.0.0.7")},
			[]string{zoneNote + "1, first of the profile: " + neighbour + "3.8.10.0.0.1.0.0.0.7)"}},
		{"IPv6 zone", []WalkRow{integer(neighbour + "4.20" + v6 + ".0.0.0.7")},
			[]string{zoneNote + "1, first of the profile: " + neighbour + "4.20" + v6 + ".0.0.0.7)"}},
		{"octets of another kind", []WalkRow{integer(".1.3.6.1.2.1.4.20.1.4.10.0.0.1"), integer(".1.3.6.1.2.1.1.7.0")}, nil},
		{"pointer", []WalkRow{pointTo("1", route+"3.0.0.7"+nextHop), pointTo("2", prefix+"3.8.10.0.0.0.0.0.0.7.24")},
			[]string{oidNote + "1, first of the profile: " + pointer + "1)", zoneNote + "1, first of the profile: " + pointer + "2)"}},
		{"pointer from a row with a policy", []WalkRow{walkRow(t, route+"3.0.0.7"+nextHop, typeObjectID, prefix+"1.4.10.0.0.0.24")},
			[]string{oidNote + "1, first of the profile: " + route + "3.0.0.7" + nextHop + ")"}},
		{"pointer from a row with a zone", []WalkRow{walkRow(t, neighbour+"3.8.10.0.0.1.0.0.0.7", typeObjectID, prefix+"1.4.10.0.0.0.24")},
			[]string{zoneNote + "1, first of the profile: " + neighbour + "3.8.10.0.0.1.0.0.0.7)"}},
		{"zone before an address without one", []WalkRow{integer(".1.3.6.1.2.1.6.19.1.7.3.8.10.0.0.1.0.0.0.7.22.1.4.10.0.0.2.99")},
			[]string{zoneNote + "1, first of the profile: .1.3.6.1.2.1.6.19.1.7.3.8.10.0.0.1.0.0.0.7.22.1.4.10.0.0.2.99)"}},
		{"pointer to no instance", []WalkRow{pointTo("1", ".0.0"), pointTo("2", ".1.3.6.1.2.1.4.24.7.1.8"), pointTo("3", ".1.3.6.1.2.1.1.1.0")}, nil},
		{"text that reads as a pointer", []WalkRow{{OID: pointer + "1", oid: integer(pointer + "1").oid, Type: typeOctets, Value: route + "3.0.0.7" + nextHop}}, nil},

		// The count is of rows, and the first one is by OID and not by place.
		{"several", []WalkRow{
			integer(route + "3.0.0.10" + nextHop), integer(route + "3.0.0.9" + nextHop),
			integer(route + "3.0.0.9.3.8.10.0.0.1.0.0.0.7"),
			integer(".1.3.6.1.2.1.6.19.1.7.3.8.10.0.0.1.0.0.0.7.22.3.8.10.0.0.2.0.0.0.7.99"),
		}, []string{oidNote + "3, first of the profile: " + route + "3.0.0.9" + nextHop + ")",
			zoneNote + "2, first of the profile: " + route + "3.0.0.9.3.8.10.0.0.1.0.0.0.7)"}},
	}
	tables := loadTables(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			checkEqual(t, "notes", unrenumberedNotes(c.rows, tables), c.want)
		})
	}

	// No table of the extract has two OBJECT IDENTIFIER parts, or a string that
	// is not an address and has the length of one with a zone.
	other := &MIBTables{Tables: []TableDef{{Entry: OID{1, 3, 6, 1, 9}, Name: "testEntry", Index: []IndexPart{
		{Name: "a", Kind: kindOID}, {Name: "b", Kind: kindOID}, {Name: "c", Kind: kindOctets},
	}}}}
	const two = ".1.3.6.1.9.1.3.0.0.7.2.0.0.8.1.2.3.4.5.6.7.8"
	checkEqual(t, "notes", unrenumberedNotes([]WalkRow{integer(two)}, other), []string{oidNote + "1, first of the profile: " + two + ")"})
}

func TestEngineColumnsNote(t *testing.T) {
	const (
		admin, oper = ".1.3.6.1.2.1.2.2.1.7", ".1.3.6.1.2.1.2.2.1.8"
		in, hcIn    = ".1.3.6.1.2.1.2.2.1.10", ".1.3.6.1.2.1.31.1.1.1.6"
		head        = "nl6 answers interface columns of its own where the walk has no row: "
	)
	rows := func(columns []string, ifIndexes ...string) []WalkRow {
		var out []WalkRow
		for _, c := range columns {
			for _, n := range ifIndexes {
				out = append(out, walkRow(t, c+"."+n, typeInteger, "1"))
			}
		}
		return out
	}
	every := []string{admin, oper, in, hcIn}
	set := []string{"3", "12", "70000"}
	cases := []struct {
		name string
		walk []WalkRow
		set  []string
		want string
	}{
		{"every row", rows(every, set...), set, ""},
		{"no interface", nil, nil, ""},
		{"no row", nil, set, head + admin + " (3 interfaces), " + oper + " (3 interfaces), " + in + " (3 interfaces), " + hcIn + " (3 interfaces)"},
		{"some rows", append(rows([]string{hcIn, admin}, set...), rows([]string{in}, "12", "70000")...), set,
			head + oper + " (3 interfaces), " + in + " (1 interface)"},
		{"a number of the profile and an interface outside the set", append(rows(every[:3], set...), rows([]string{hcIn}, "1", "2", "9")...), set,
			head + hcIn + " (3 interfaces)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, _ := buildIfMap(ifDescrRows(t, c.set...), 65535)
			if got := engineColumnsNote(c.walk, m, testRules()); got != c.want {
				t.Errorf("note\n%q, want\n%q", got, c.want)
			}
		})
	}
}
