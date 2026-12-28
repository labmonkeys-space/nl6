/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
)

func loadTables(t *testing.T) *MIBTables {
	t.Helper()
	tables, err := LoadMIBTables()
	if err != nil {
		t.Fatal(err)
	}
	return tables
}

// tableAt returns the table whose entry is exactly entry.
func tableAt(t *testing.T, tables *MIBTables, entry string) *TableDef {
	t.Helper()
	i := slices.IndexFunc(tables.Tables, func(d TableDef) bool { return d.Entry.String() == entry })
	if i < 0 {
		t.Fatalf("no table at %s", entry)
	}
	return &tables.Tables[i]
}

func TestMIBTablesLoad(t *testing.T) {
	tables := loadTables(t)

	columns := []struct{ oid, name, source string }{
		{".1.3.6.1.2.1.4.20.1.2", "ipAdEntIfIndex", "curated:"},
		{".1.3.6.1.2.1.4.21.1.2", "ipRouteIfIndex", "curated:"},
		{".1.3.6.1.2.1.4.22.1.1", "ipNetToMediaIfIndex", "curated:"},
		{".1.3.6.1.2.1.4.24.2.1.5", "ipForwardIfIndex", "curated:"},
		{".1.3.6.1.2.1.4.24.4.1.5", "ipCidrRouteIfIndex", "curated:"},
		{".1.3.6.1.2.1.3.1.1.1", "atIfIndex", "curated:"},
		{".1.3.6.1.2.1.2.2.1.1", "ifIndex", "tc:InterfaceIndex"},
		{".1.3.6.1.2.1.31.1.2.1.1", "ifStackHigherLayer", "tc:InterfaceIndexOrZero"},
		{".1.3.6.1.2.1.25.3.4.1.1", "hrNetworkIfIndex", "tc:InterfaceIndexOrZero"},
	}
	for _, c := range columns {
		got := tables.IfIndexColumns[c.oid]
		if got != c.source && !(c.source == "curated:" && strings.HasPrefix(got, c.source)) {
			t.Errorf("%s %s has source %q, want %q", c.oid, c.name, got, c.source)
		}
	}
	// The columns whose description names ifIndex and that do not hold one, then
	// ports and zones, whose numbers can equal an ifIndex and are not one.
	for oid, name := range map[string]string{
		".1.3.6.1.2.1.31.1.1.1.18":  "ifAlias",
		".1.3.6.1.2.1.4.34.1.10":    "ipAddressRowStatus",
		".1.3.6.1.2.1.17.1.4.1.3":   "dot1dBasePortCircuit",
		".1.3.6.1.2.1.47.1.3.2.1.1": "entAliasLogicalIndexOrZero",
		".1.3.6.1.2.1.47.1.3.2.1.2": "entAliasMappingIdentifier",
		".1.3.6.1.2.1.17.1.4.1.1":   "dot1dBasePort",
		".1.3.6.1.2.1.17.4.3.1.2":   "dot1dTpFdbPort",
		".1.3.6.1.2.1.4.36.1.2":     "ipv6ScopeZoneIndexLinkLocal",
	} {
		if got, ok := tables.IfIndexColumns[oid]; ok {
			t.Errorf("%s %s is an ifIndex column (%s), want not", oid, name, got)
		}
	}

	ifPart := func(name string) IndexPart { return IndexPart{Name: name, Kind: kindInt, IfIndex: true} }
	intPart := func(name string) IndexPart { return IndexPart{Name: name, Kind: kindInt} }
	ipPart := func(name string) IndexPart { return IndexPart{Name: name, Kind: kindIPAddr} }
	// Every table with an ifIndex part is here, since a wrong clause there gives a
	// wrong renumbering. The rest are one table per kind and per AUGMENTS.
	indexes := []struct {
		table, entry string
		want         []IndexPart
	}{
		{"ifTable", ".1.3.6.1.2.1.2.2.1", []IndexPart{ifPart("ifIndex")}},
		{"ifXTable, which augments ifTable", ".1.3.6.1.2.1.31.1.1.1", []IndexPart{ifPart("ifIndex")}},
		{"ifTestTable, which augments ifTable", ".1.3.6.1.2.1.31.1.3.1", []IndexPart{ifPart("ifIndex")}},
		{"hrSWRunPerfTable, which augments hrSWRunTable", ".1.3.6.1.2.1.25.5.1.1", []IndexPart{intPart("hrSWRunIndex")}},
		{"ifStackTable", ".1.3.6.1.2.1.31.1.2.1", []IndexPart{ifPart("ifStackHigherLayer"), ifPart("ifStackLowerLayer")}},
		{"ifInvStackTable", ".1.3.6.1.2.1.77.1.1.1", []IndexPart{ifPart("ifStackLowerLayer"), ifPart("ifStackHigherLayer")}},
		{"atTable", ".1.3.6.1.2.1.3.1.1", []IndexPart{ifPart("atIfIndex"), {Name: "atNetAddress", Kind: kindNetAddr}}},
		{"ipNetToMediaTable", ".1.3.6.1.2.1.4.22.1", []IndexPart{
			ifPart("ipNetToMediaIfIndex"), ipPart("ipNetToMediaNetAddress")}},
		{"ipDefaultRouterTable", ".1.3.6.1.2.1.4.37.1", []IndexPart{
			intPart("ipDefaultRouterAddressType"),
			{Name: "ipDefaultRouterAddress", Kind: kindInetAddr},
			ifPart("ipDefaultRouterIfIndex")}},
		{"inetCidrRouteTable", ".1.3.6.1.2.1.4.24.7.1", []IndexPart{
			intPart("inetCidrRouteDestType"), {Name: "inetCidrRouteDest", Kind: kindInetAddr},
			intPart("inetCidrRoutePfxLen"), {Name: "inetCidrRoutePolicy", Kind: kindOID},
			intPart("inetCidrRouteNextHopType"), {Name: "inetCidrRouteNextHop", Kind: kindInetAddr}}},
		{"dot3CollTable", ".1.3.6.1.2.1.10.7.5.1", []IndexPart{ifPart("ifIndex"), intPart("dot3CollCount")}},
		{"ifRcvAddressTable", ".1.3.6.1.2.1.31.1.4.1", []IndexPart{
			ifPart("ifIndex"), {Name: "ifRcvAddressAddress", Kind: kindOctets}}},
		{"dot1dTpFdbTable", ".1.3.6.1.2.1.17.4.3.1", []IndexPart{{Name: "dot1dTpFdbAddress", Kind: kindFixed, Fixed: 6}}},
		{"entAliasMappingTable", ".1.3.6.1.2.1.47.1.3.2.1", []IndexPart{
			intPart("entPhysicalIndex"), intPart("entAliasLogicalIndexOrZero")}},
		{"ospfNbrTable", ".1.3.6.1.2.1.14.10.1", []IndexPart{
			ipPart("ospfNbrIpAddr"), ifPart("ospfNbrAddressLessIndex")}},
		{"bgpPeerTable", ".1.3.6.1.2.1.15.3.1", []IndexPart{ipPart("bgpPeerRemoteAddr")}},
		{"hrStorageTable", ".1.3.6.1.2.1.25.2.3.1", []IndexPart{intPart("hrStorageIndex")}},
		{"sysORTable", ".1.3.6.1.2.1.1.9.1", []IndexPart{intPart("sysORIndex")}},
		{"ipv4InterfaceTable", ".1.3.6.1.2.1.4.28.1", []IndexPart{ifPart("ipv4InterfaceIfIndex")}},
		{"ipv6InterfaceTable", ".1.3.6.1.2.1.4.30.1", []IndexPart{ifPart("ipv6InterfaceIfIndex")}},
		{"ipIfStatsTable", ".1.3.6.1.2.1.4.31.3.1", []IndexPart{intPart("ipIfStatsIPVersion"), ifPart("ipIfStatsIfIndex")}},
		{"ipAddressPrefixTable", ".1.3.6.1.2.1.4.32.1", []IndexPart{
			ifPart("ipAddressPrefixIfIndex"), intPart("ipAddressPrefixType"),
			{Name: "ipAddressPrefixPrefix", Kind: kindInetAddr}, intPart("ipAddressPrefixLength")}},
		{"ipNetToPhysicalTable", ".1.3.6.1.2.1.4.35.1", []IndexPart{
			ifPart("ipNetToPhysicalIfIndex"), intPart("ipNetToPhysicalNetAddressType"),
			{Name: "ipNetToPhysicalNetAddress", Kind: kindInetAddr}}},
		{"ipv6ScopeZoneIndexTable", ".1.3.6.1.2.1.4.36.1", []IndexPart{ifPart("ipv6ScopeZoneIndexIfIndex")}},
		{"ipv6RouterAdvertTable", ".1.3.6.1.2.1.4.39.1", []IndexPart{ifPart("ipv6RouterAdvertIfIndex")}},
		{"dot3StatsTable", ".1.3.6.1.2.1.10.7.2.1", []IndexPart{ifPart("dot3StatsIndex")}},
		{"dot3ControlTable", ".1.3.6.1.2.1.10.7.9.1", []IndexPart{ifPart("dot3StatsIndex")}},
		{"dot3PauseTable", ".1.3.6.1.2.1.10.7.10.1", []IndexPart{ifPart("dot3StatsIndex")}},
		{"dot3HCStatsTable", ".1.3.6.1.2.1.10.7.11.1", []IndexPart{ifPart("dot3StatsIndex")}},
		{"ospfIfTable", ".1.3.6.1.2.1.14.7.1", []IndexPart{ipPart("ospfIfIpAddress"), ifPart("ospfAddressLessIf")}},
		{"ospfIfMetricTable", ".1.3.6.1.2.1.14.8.1", []IndexPart{
			ipPart("ospfIfMetricIpAddress"), ifPart("ospfIfMetricAddressLessIf"), intPart("ospfIfMetricTOS")}},
		{"ospfLocalLsdbTable", ".1.3.6.1.2.1.14.17.1", []IndexPart{
			ipPart("ospfLocalLsdbIpAddress"), ifPart("ospfLocalLsdbAddressLessIf"), intPart("ospfLocalLsdbType"),
			ipPart("ospfLocalLsdbLsid"), ipPart("ospfLocalLsdbRouterId")}},
	}
	pinned := map[string]bool{}
	for _, c := range indexes {
		pinned[c.entry] = true
		if got := tableAt(t, tables, c.entry).Index; !slices.Equal(got, c.want) {
			t.Errorf("%s: index %+v, want %+v", c.table, got, c.want)
		}
	}
	for _, def := range tables.Tables {
		if slices.ContainsFunc(def.Index, func(p IndexPart) bool { return p.IfIndex }) && !pinned[def.Entry.String()] {
			t.Errorf("%s has an ifIndex part and its index is not pinned here", def.Name)
		}
	}
}

// Pins every row, so that no change to the extract goes in unread. The comments
// are left out: a rerun on another day changes the date and nothing else.
func TestTSVRowsArePinned(t *testing.T) {
	const want = "059e73689b40ef7d9e0e04bd619f6c7078a9cf42495ae411d13799b60dd52d2b"
	sum := sha256.New()
	for line := range strings.Lines(ifIndexColumnsTSV) {
		if !strings.HasPrefix(line, "#") {
			sum.Write([]byte(line))
		}
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != want {
		t.Errorf("the rows of ifindex_columns.tsv have SHA-256 %s, want %s: review the diff of the extract against the MIBs before you update this sum", got, want)
	}
}

func TestIsScalar(t *testing.T) {
	tables := loadTables(t)
	cases := []struct {
		oid, name string
		want      bool
	}{
		{".1.3.6.1.2.1.1.1.0", "sysDescr.0", true},
		{".1.3.6.1.2.1.2.1.0", "ifNumber.0", true},
		{".1.3.6.1.2.1.14.1.1.0", "ospfRouterId.0", true},
		{".1.3.6.1.2.1.6.10.0", "tcpInSegs.0", true},
		{".1.3.6.1.2.1.2.2.1.2.0", "ifDescr.0", false},
		{".1.3.6.1.2.1.47.1.3.2.1.2.1001.0", "entAliasMappingIdentifier.1001.0", false},
		{".1.3.6.1.2.1.14.10.1.6.10.0.0.1.0", "ospfNbrState.10.0.0.1.0", false},
		{".1.3.6.1.2.1.1.1", "sysDescr", false},
		{".1.3.6.1.2.1.1.1.1", "sysDescr.1", false},
		{".1.3.6.1.2.1.1.1.0.0", "sysDescr.0.0", false},
		{".1.3.6.1.4.1.9.2.1.8.0", "a vendor scalar", false},
	}
	for _, c := range cases {
		if got := tables.IsScalar(mustOID(t, c.oid)); got != c.want {
			t.Errorf("IsScalar(%s, %s) = %v, want %v", c.oid, c.name, got, c.want)
		}
	}
	if tables.IsScalar(nil) {
		t.Error("IsScalar(nil) = true, want false")
	}
}

// The loader refuses an unknown kind and a duplicate. This test checks what one
// line cannot show: how the rows fit together.
func TestTSVHasOnlyKnownKinds(t *testing.T) {
	tables := loadTables(t)
	for name, n := range map[string][2]int{
		"columns": {len(tables.IfIndexColumns), 26},
		"scalars": {len(tables.Scalars), 187},
		"tables":  {len(tables.Tables), 77},
	} {
		if n[0] != n[1] {
			t.Errorf("%d %s, want %d: a regenerated extract that changes a count needs a look at what changed", n[0], name, n[1])
		}
	}

	columnNames := map[string]bool{}
	for _, line := range strings.Split(ifIndexColumnsTSV, "\n") {
		f := strings.Split(line, "\t")
		switch f[0] {
		case "column":
			columnNames[f[2]] = true
			if _, column, suffix, ok := tables.TableFor(mustOID(t, f[1])); !ok || column == 0 || len(suffix) != 0 {
				t.Errorf("column %s %s is not a column of a known table", f[1], f[2])
			}
		case "scalar":
			if def, _, _, ok := tables.TableFor(mustOID(t, f[1])); ok {
				t.Errorf("scalar %s %s sits under the table entry %s", f[1], f[2], def.Name)
			}
		}
	}
	for _, def := range tables.Tables {
		if len(def.Index) == 0 {
			t.Errorf("%s has no index part", def.Name)
		}
		for _, p := range def.Index {
			if p.IfIndex != columnNames[p.Name] {
				t.Errorf("%s: part %s has ifindex %v, but it is an ifIndex column: %v", def.Name, p.Name, p.IfIndex, columnNames[p.Name])
			}
		}
		for _, other := range tables.Tables {
			if len(other.Entry) > len(def.Entry) && other.Entry.HasPrefix(def.Entry) {
				t.Errorf("table entry %s sits under %s", other.Name, def.Name)
			}
		}
	}
}

func TestParseMIBTablesRefuses(t *testing.T) {
	const valid = "# comment\n" +
		"column\t.1.3.1.1.1\tc\ttc:InterfaceIndex\n" +
		"scalar\t.1.3.2\ts\n" +
		"table\t.1.3.1.1\te\tc:int:ifindex,n:octets:implied\n"
	if _, err := parseMIBTables(valid); err != nil {
		t.Fatalf("the valid extract is refused: %v", err)
	}
	cases := []struct{ name, tsv, want string }{
		{"empty file", "", "line 1"},
		{"comments only", "# comment\n", "no column"},
		{"no column", "scalar\t.1.3.2\ts\ntable\t.1.3.1.1\te\tc:int\n", "no column"},
		{"no scalar", "column\t.1.3.1.1.1\tc\ttc:InterfaceIndex\ntable\t.1.3.1.1\te\tc:int\n", "no scalar"},
		{"no table", "column\t.1.3.1.1.1\tc\ttc:InterfaceIndex\nscalar\t.1.3.2\ts\n", "no table"},
		{"unknown record", valid + "row\t.1.3.3\tx\n", "line 5"},
		{"blank line inside", valid + "\nscalar\t.1.3.3\tx\n", "line 5"},
		{"missing field", valid + "scalar\t.1.3.3\n", "line 5"},
		{"extra field", valid + "scalar\t.1.3.3\tx\ty\n", "line 5"},
		{"empty name", valid + "scalar\t.1.3.3\t\n", "name"},
		{"bad OID", valid + "scalar\t.1.3.x\tx\n", "line 5"},
		{"OID without its leading dot", valid + "scalar\t1.3.3\tx\n", "canonical"},
		{"duplicate column", valid + "column\t.1.3.1.1.1\tc\ttc:InterfaceIndex\n", "duplicate"},
		{"duplicate scalar", valid + "scalar\t.1.3.2\tx\n", "duplicate"},
		{"duplicate table", valid + "table\t.1.3.1.1\tx\tc:int\n", "duplicate"},
		{"other convention", valid + "column\t.1.3.1.1.2\tx\ttc:PhysicalIndex\n", "source"},
		{"curated without a reason", valid + "column\t.1.3.1.1.2\tx\tcurated:\n", "source"},
		{"no index", valid + "table\t.1.3.4.1\tx\t\n", "index part"},
		{"part without a kind", valid + "table\t.1.3.4.1\tx\ta\n", "index part"},
		{"unknown kind", valid + "table\t.1.3.4.1\tx\ta:counter\n", "kind"},
		{"fixed without a size", valid + "table\t.1.3.4.1\tx\ta:fixed\n", "kind"},
		{"fixed of size zero", valid + "table\t.1.3.4.1\tx\ta:fixed0\n", "kind"},
		{"fixed past an OID", valid + "table\t.1.3.4.1\tx\ta:fixed129\n", "kind"},
		{"unknown flag", valid + "table\t.1.3.4.1\tx\ta:int:zero\n", "flag"},
		{"ifindex on a string", valid + "table\t.1.3.4.1\tx\ta:octets:ifindex\n", "ifindex"},
		{"implied on an integer", valid + "table\t.1.3.4.1\tx\ta:int:implied\n", "implied"},
		{"implied before the last part", valid + "table\t.1.3.4.1\tx\ta:octets:implied,b:int\n", "implied"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := parseMIBTables(c.tsv)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got error %v, want one that contains %q", err, c.want)
			}
		})
	}
}

func TestTableForLongestMatch(t *testing.T) {
	tables := loadTables(t)
	def, column, suffix, ok := tables.TableFor(mustOID(t, ".1.3.6.1.2.1.31.1.1.1.6.5"))
	if !ok || def.Name != "ifXEntry" || column != 6 || !slices.Equal(suffix, OID{5}) {
		t.Errorf("ifHCInOctets.5 resolves to %+v column %d suffix %v ok %v", def, column, suffix, ok)
	}

	// No shipped entry sits under another one, so the rule needs its own tables.
	// Both orders, so that neither the first nor the last match can pass.
	short := TableDef{Entry: OID{1, 3, 1}, Name: "short"}
	long := TableDef{Entry: OID{1, 3, 1, 7, 1}, Name: "long"}
	for _, order := range [][]TableDef{{short, long}, {long, short}} {
		nested := &MIBTables{Tables: order}
		for oid, want := range map[string]string{
			".1.3.1.7.1.2.9": "long",
			".1.3.1.7.1":     "short",
			".1.3.1.8.1":     "short",
		} {
			if def, _, _, ok := nested.TableFor(mustOID(t, oid)); !ok || def.Name != want {
				t.Errorf("%s resolves to %+v, want %s", oid, def, want)
			}
		}
	}
}

func TestTableForNoTable(t *testing.T) {
	tables := loadTables(t)
	for _, oid := range []string{
		".1.3.6.1.2.1.2.2.1",        // the entry itself, which has no column arc
		".1.3.6.1.2.1.2.2",          // above the entry
		".1.3.6.1.2.1.2.1.0",        // a scalar
		".1.3.6.1.2.1.2.2.10.1.5",   // shares the digits of the entry, not its arc
		".1.3.6.1.4.1.9.9.13.1.3.1", // a vendor table
	} {
		if def, _, _, ok := tables.TableFor(mustOID(t, oid)); ok || def != nil {
			t.Errorf("%s resolves to %+v, want no table", oid, def)
		}
	}
	if _, column, suffix, ok := tables.TableFor(mustOID(t, ".1.3.6.1.2.1.2.2.1.2")); !ok || column != 2 || len(suffix) != 0 {
		t.Errorf("a bare column gives column %d suffix %v ok %v, want 2, empty, true", column, suffix, ok)
	}
}
