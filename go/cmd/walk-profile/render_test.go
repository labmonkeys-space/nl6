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

const (
	oidSysDescr    = ".1.3.6.1.2.1.1.1.0"
	oidSysUpTime   = ".1.3.6.1.2.1.1.3.0"
	oidSysServices = ".1.3.6.1.2.1.1.7.0"
	oidIfNumber    = ".1.3.6.1.2.1.2.1.0"
	oidIfDescr     = ".1.3.6.1.2.1.2.2.1.2."
	oidIfMtu       = ".1.3.6.1.2.1.2.2.1.4."
	oidIfInOctets  = ".1.3.6.1.2.1.2.2.1.10."
	oidIpAdEntIf   = ".1.3.6.1.2.1.4.20.1.2."
	oidIfName      = ".1.3.6.1.2.1.31.1.1.1.1."
	oidIfHCIn      = ".1.3.6.1.2.1.31.1.1.1.6."
	oidIfAlias     = ".1.3.6.1.2.1.31.1.1.1.18."
	oidIfStack     = ".1.3.6.1.2.1.31.1.2.1.3."
)

// testModel is a model of the slug example_router and the PEN 9. It keeps the
// rows in the order given, which LoadModel would refuse when it is not sorted.
func testModel(rows ...WalkRow) *Model {
	return &Model{Walk: rows, Prov: Provenance{Slug: "example_router", OwnPEN: "9"}}
}

func render(t *testing.T, r *Rules, rows ...WalkRow) *Result {
	t.Helper()
	res, err := Render(testModel(rows...), r, loadTables(t))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// instances returns what follows prefix in the output OIDs that have it.
func instances(rows []Row, prefix string) []string {
	var out []string
	for _, row := range rows {
		if n, ok := strings.CutPrefix(row.OID, prefix); ok {
			out = append(out, n)
		}
	}
	return out
}

func checkEqual[T comparable](t *testing.T, what string, got, want []T) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n got %+q\nwant %+q", what, any(got), any(want))
	}
}

func TestRenderSortsAndDedups(t *testing.T) {
	t.Run("sorted", func(t *testing.T) {
		res := render(t, testRules(),
			walkRow(t, oidIfAlias+"30", typeOctets, hexOf("up")),
			walkRow(t, oidIfName+"30", typeOctets, hexOf("b")),
			walkRow(t, oidIpAdEntIf+"10.0.0.10", typeInteger, "4"),
			walkRow(t, oidIpAdEntIf+"10.0.0.9", typeInteger, "30"),
			walkRow(t, oidIfInOctets+"30", typeCounter32, "1"),
			walkRow(t, oidIfInOctets+"4", typeCounter32, "1"),
			walkRow(t, oidIfDescr+"30", typeOctets, hexOf("b")),
			walkRow(t, oidIfDescr+"4", typeOctets, hexOf("a")),
			walkRow(t, oidSysUpTime, typeTimeTicks, "1"),
			walkRow(t, oidSysDescr, typeOctets, hexOf("x")))
		checkEqual(t, "rows", res.Rows, []Row{
			{oidSysDescr, "x"},
			{oidIfDescr + "1", "a"}, {oidIfDescr + "2", "b"},
			{oidIpAdEntIf + "10.0.0.9", "2"}, {oidIpAdEntIf + "10.0.0.10", "1"},
			{oidIfName + "2", "b"},
			{oidIfHCIn + "1", "0"}, {oidIfHCIn + "2", "0"},
			{oidIfAlias + "2", "up"},
		})
		checkEqual(t, "dropped", res.Dropped, []Dropped{
			{oidSysUpTime, ReasonLiveObject},
			{oidIfInOctets + "4", ReasonCyclerOwned}, {oidIfInOctets + "30", ReasonCyclerOwned},
		})
	})

	// A walk row can also meet a key the tool adds, if the rules stop owning
	// the column.
	noOwned := testRules()
	noOwned.CyclerColumns = nil
	for name, c := range map[string]struct {
		rules *Rules
		rows  []WalkRow
		oid   string
	}{
		"two walk rows": {testRules(), []WalkRow{
			walkRow(t, oidIfDescr+"4", typeOctets, hexOf("a")),
			walkRow(t, oidIfMtu+"4", typeInteger, "1500"),
			walkRow(t, oidIfMtu+"4", typeInteger, "9000"),
		}, oidIfMtu + "1"},
		"a walk row and an added key": {noOwned, []WalkRow{
			walkRow(t, oidIfDescr+"4", typeOctets, hexOf("a")),
			walkRow(t, oidIfHCIn+"4", typeCounter64, "5"),
		}, oidIfHCIn + "1"},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := Render(testModel(c.rows...), c.rules, loadTables(t))
			if err == nil || !strings.Contains(err.Error(), "duplicate") || !strings.Contains(err.Error(), c.oid) {
				t.Errorf("Render = %+v, %v, want an error with duplicate and %s", res, err, c.oid)
			}
		})
	}
}

// An interface whose ifDescr nl6 cannot serve takes no number, and no row that
// names it is served.
func TestRenderInterfaceSetsAgree(t *testing.T) {
	res := render(t, testRules(),
		walkRow(t, oidIfDescr+"5", typeOctets, "3432"),
		walkRow(t, oidIfDescr+"7", typeOctets, "ff"),
		walkRow(t, oidIfDescr+"9", typeOctets, hexOf("eth0")),
		walkRow(t, oidIfDescr+"10", typeOctets, hexOf("noSuchObject")),
		walkRow(t, oidIfMtu+"7", typeInteger, "1500"),
		walkRow(t, oidIpAdEntIf+"10.0.0.1", typeInteger, "5"),
		walkRow(t, oidIpAdEntIf+"10.0.0.2", typeInteger, "9"))
	checkEqual(t, "rows", res.Rows, []Row{
		{oidIfDescr + "1", "eth0"}, {oidIpAdEntIf + "10.0.0.2", "1"}, {oidIfHCIn + "1", "0"},
	})
	checkEqual(t, "ifDescr set against the key set", instances(res.Rows, oidIfDescr), instances(res.Rows, oidIfHCIn))
	checkEqual(t, "dropped", res.Dropped, []Dropped{
		{oidIfDescr + "5", ReasonTypeMismatch},
		{oidIfDescr + "7", ReasonBinaryOctets},
		{oidIfDescr + "10", ReasonSentinel},
		{oidIfMtu + "7", ReasonUnknownIfIndex},
		{oidIpAdEntIf + "10.0.0.1", ReasonUnknownIfIndex},
	})
	checkEqual(t, "notes", res.Notes, []string{
		"interface 5 of the walk is left out: " + ReasonTypeMismatch,
		"interface 7 of the walk is left out: " + ReasonBinaryOctets,
		"interface 10 of the walk is left out: " + ReasonSentinel,
		"nl6 answers interface columns of its own where the walk has no row: " +
			".1.3.6.1.2.1.2.2.1.7 (1 interface), .1.3.6.1.2.1.2.2.1.8 (1 interface), " +
			".1.3.6.1.2.1.2.2.1.10 (1 interface), .1.3.6.1.2.1.31.1.1.1.6 (1 interface)",
	})
}

// An ifDescr row that names no interface gives no note about one.
func TestRenderIfDescrOfNoInterface(t *testing.T) {
	res := render(t, testRules(),
		walkRow(t, oidIfDescr+"0", typeOctets, "ff"),
		walkRow(t, oidIfDescr+"5.1", typeOctets, "ff"))
	checkEqual(t, "rows", res.Rows, nil)
	checkEqual(t, "dropped", res.Dropped, []Dropped{
		{oidIfDescr + "0", ReasonUnknownIfIndex}, {oidIfDescr + "5.1", ReasonBadInstance},
	})
	checkEqual(t, "notes", res.Notes, nil)
}

// Each walk row is served once or dropped once, under the OID the walk gave it.
func TestRenderAccountsForEveryRow(t *testing.T) {
	rules := testRules()
	rules.MaxResourceIfIndex = 2
	cases := []struct {
		row            WalkRow
		served, reason string
	}{
		{row: walkRow(t, oidSysDescr, typeOctets, hexOf("x")), served: oidSysDescr},
		{row: walkRow(t, oidSysUpTime, typeTimeTicks, "1"), reason: ReasonLiveObject},
		{row: walkRow(t, oidSysServices, typeGauge32, "7"), reason: ReasonTypeMismatch},
		{row: walkRow(t, oidIfDescr+"2", typeOctets, "ff"), reason: ReasonBinaryOctets},
		{row: walkRow(t, oidIfDescr+"3", typeOctets, hexOf("a")), served: oidIfDescr + "1"},
		{row: walkRow(t, oidIfDescr+"12", typeOctets, hexOf("b")), served: oidIfDescr + "2"},
		{row: walkRow(t, oidIfDescr+"40", typeOctets, hexOf("c")), reason: ReasonIfIndexOverflow},
		{row: walkRow(t, oidIfDescr+"70000", typeOctets, hexOf("d")), reason: ReasonIfIndexOverflow},
		{row: walkRow(t, oidIfMtu+"12", typeInteger, "1500"), served: oidIfMtu + "2"},
		{row: walkRow(t, oidIfMtu+"40", typeInteger, "1500"), reason: ReasonUnknownIfIndex},
		{row: walkRow(t, oidIfInOctets+"3", typeCounter32, "5"), reason: ReasonCyclerOwned},
		{row: walkRow(t, oidIpAdEntIf+"10.0.0.1", typeInteger, "70000"), reason: ReasonUnknownIfIndex},
		{row: walkRow(t, oidIfHCIn+"3", typeCounter64, "5"), reason: ReasonCyclerOwned},
		{row: walkRow(t, ".1.3.6.1.4.1.9.9.999.1.5", typeInteger, "5"), reason: ReasonUnknownObject},
		{row: walkRow(t, ".1.3.6.1.4.1.2636.1.5", typeInteger, "5"), reason: ReasonForeignArc},
	}
	var walk []WalkRow
	wantServed := map[string]int{oidIfHCIn + "1": 1, oidIfHCIn + "2": 1}
	var wantDropped []Dropped
	for _, c := range cases {
		walk = append(walk, c.row)
		if c.reason == "" {
			wantServed[c.served]++
		} else {
			wantDropped = append(wantDropped, Dropped{OID: c.row.OID, Reason: c.reason})
		}
	}
	res := render(t, rules, walk...)
	served := map[string]int{}
	for _, row := range res.Rows {
		served[row.OID]++
	}
	if !maps.Equal(served, wantServed) {
		t.Errorf("served %v, want %v", served, wantServed)
	}
	checkEqual(t, "dropped", res.Dropped, wantDropped)
	if got := len(res.Rows) - len(instances(res.Rows, oidIfHCIn)) + len(res.Dropped); got != len(walk) {
		t.Errorf("%d rows accounted for, want %d", got, len(walk))
	}
	checkEqual(t, "notes", res.Notes, []string{
		"interface 2 of the walk is left out: " + ReasonBinaryOctets,
		"interface 40 of the walk is left out: " + ReasonIfIndexOverflow,
		"interface 70000 of the walk is left out: " + ReasonIfIndexOverflow,
		// The two dropped counter rows of interface 3 are rows the device sent.
		"nl6 answers interface columns of its own where the walk has no row: " +
			".1.3.6.1.2.1.2.2.1.7 (2 interfaces), .1.3.6.1.2.1.2.2.1.8 (2 interfaces), " +
			".1.3.6.1.2.1.2.2.1.10 (1 interface), .1.3.6.1.2.1.31.1.1.1.6 (1 interface)",
	})
}

// A row with several reasons is reported under the first step that refuses it,
// and the value step reads the number the row is served under.
func TestRenderStepOrder(t *testing.T) {
	rules := testRules()
	rules.VendorOIDs = map[string][]string{"example_router": {oidIfMtu + "1"}}
	res := render(t, rules,
		walkRow(t, oidIfDescr+"7", typeOctets, hexOf("a")),
		walkRow(t, oidIfMtu+"7", typeInteger, "1500"),
		walkRow(t, oidIfMtu+"9", typeOctets, "ff"),
		walkRow(t, oidIfInOctets+"7", typeOctets, "ff"),
		walkRow(t, ".1.3.6.1.4.1.2636.1.5", typeOctets, "ff"))
	checkEqual(t, "dropped", res.Dropped, []Dropped{
		{oidIfMtu + "7", ReasonMetricOID},
		{oidIfMtu + "9", ReasonUnknownIfIndex},
		{oidIfInOctets + "7", ReasonCyclerOwned},
		{".1.3.6.1.4.1.2636.1.5", ReasonForeignArc},
	})
}

func TestRenderNoInterfaces(t *testing.T) {
	res := render(t, testRules(),
		walkRow(t, oidSysDescr, typeOctets, hexOf("x")),
		walkRow(t, oidIfHCIn+"1", typeCounter64, "5"))
	checkEqual(t, "rows", res.Rows, []Row{{oidSysDescr, "x"}})
}

func TestRenderNotesOrder(t *testing.T) {
	const (
		stateColumns = ".1.3.6.1.2.1.2.2.1."
		neighbour    = ".1.3.6.1.2.1.4.35.1.7."
		zoned        = ".3.8.10.0.0.1.0.0.0.6"
		route        = ".1.3.6.1.2.1.4.24.7.1.8.1.4.10.0.0.0.8.3.0.0.6.1.4.10.0.0.1"
	)
	res := render(t, testRules(),
		walkRow(t, oidIfNumber, typeInteger, "3"),
		walkRow(t, oidIfDescr+"5", typeOctets, hexOf("eth0")),
		walkRow(t, oidIfDescr+"6", typeOctets, hexOf("bond0")),
		walkRow(t, oidIfDescr+"7", typeOctets, "ff"),
		walkRow(t, stateColumns+"7.6", typeInteger, "2"),
		walkRow(t, stateColumns+"8.6", typeInteger, "1"),
		walkRow(t, route, typeInteger, "3"),
		walkRow(t, neighbour+"6"+zoned, typeInteger, "1"),
		walkRow(t, neighbour+"7"+zoned, typeInteger, "1"), // dropped, so in no note
		walkRow(t, ".1.3.6.1.2.1.25.1.1.0", typeTimeTicks, "5"),
		walkRow(t, oidIfStack+"6.5", typeInteger, "1"))
	checkEqual(t, "notes", res.Notes, []string{
		"interface 7 of the walk is left out: " + ReasonBinaryOctets,
		`ifStackTable puts ifIndex 2 of the profile ("bond0") over ifIndex 1 ("eth0"), and the name is not <parent>.<n>`,
		`ifNumber.0 is "3" and the profile has 2 interfaces`,
		`ifOperStatus.2 of the profile is "1" and nl6 answers "2", because ifAdminStatus.2 is "2"`,
		"an OBJECT IDENTIFIER index part is not renumbered and may hold an old ifIndex (rows: 1, first of the profile: " + route + ")",
		"the zone of an address in an index is not renumbered and may hold an old ifIndex (rows: 1, first of the profile: " + neighbour + "2" + zoned + ")",
		"nl6 answers interface columns of its own where the walk has no row: " +
			".1.3.6.1.2.1.2.2.1.7 (1 interface), .1.3.6.1.2.1.2.2.1.8 (1 interface), " +
			".1.3.6.1.2.1.2.2.1.10 (2 interfaces), .1.3.6.1.2.1.31.1.1.1.6 (2 interfaces)",
		`hrSystemUptime.0 is "5" and nl6 answers the uptime of the simulated device`,
	})
}

// A row that is dropped is not answered at all, so it gets no note.
func TestRenderDroppedUptimeHasNoNote(t *testing.T) {
	res := render(t, testRules(), walkRow(t, ".1.3.6.1.2.1.25.1.1.0", typeInteger, "5"))
	checkEqual(t, "dropped", res.Dropped, []Dropped{{".1.3.6.1.2.1.25.1.1.0", ReasonTypeMismatch}})
	checkEqual(t, "notes", res.Notes, nil)
}
