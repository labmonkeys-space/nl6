/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gnmipb "github.com/openconfig/gnmi/proto/gnmi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func newTestCatalogResolver(t *testing.T) *catalogResolver {
	t.Helper()
	cat, err := parseGnmiCatalog(readTestCatalog(t), "min")
	if err != nil {
		t.Fatal(err)
	}
	return newCatalogResolver(newTestGnmiDevice(t, 2), cat)
}

func pathWithOrigin(t *testing.T, origin, s string) *gnmipb.Path {
	t.Helper()
	p := pathFromString(t, s)
	p.Origin = origin
	return p
}

func TestCatalogResolver_Match(t *testing.T) {
	r := newTestCatalogResolver(t)
	yes := []string{"/interfaces", "/interfaces/interface", "/interfaces/interface[name=*]", "/interfaces/interface[name=TestIf1]/state/oper-status", "/components/component[name=FPC0]/state/temperature/instant"}
	no := []string{"/system", "/interfaces/interface[name=TestIf1]/state/counters/out-octets"}
	for _, s := range yes {
		if !r.Match(pathFromString(t, s)) {
			t.Errorf("%s: want match", s)
		}
	}
	for _, s := range no {
		if r.Match(pathFromString(t, s)) {
			t.Errorf("%s: want no match", s)
		}
	}
}

func TestCatalogResolver_ResolveSubtreeGroupsPerEntry(t *testing.T) {
	r := newTestCatalogResolver(t)
	got, err := r.Resolve(pathFromString(t, "/interfaces/interface/state/counters"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("notifications = %d, want 2 (one per interface)", len(got))
	}
	for _, n := range got {
		if ps := pathToString(n.Prefix); !strings.HasPrefix(ps, "/interfaces/interface[name=TestIf") || n.Prefix.Origin != "openconfig" {
			t.Errorf("prefix = %s origin=%q", ps, n.Prefix.Origin)
		}
		if len(n.Updates) != 1 || pathToString(n.Updates[0].Path) != "/state/counters/in-octets" {
			t.Errorf("updates = %v", n.Updates)
		}
		if _, ok := n.Updates[0].Value.(uint64); !ok {
			t.Errorf("in-octets value %T, want uint64", n.Updates[0].Value)
		}
	}
}

func TestCatalogResolver_KeyNarrowing(t *testing.T) {
	r := newTestCatalogResolver(t)
	got, err := r.Resolve(pathFromString(t, "/interfaces/interface[name=TestIf2]"), time.Now())
	if err != nil || len(got) != 1 || len(got[0].Updates) != 2 {
		t.Fatalf("got %v err %v", got, err)
	}
	_, err = r.Resolve(pathFromString(t, "/interfaces/interface[name=Nope]/state"), time.Now())
	if status.Code(err) != codes.NotFound {
		t.Fatalf("unknown key: %v, want NotFound", err)
	}
	got, err = r.Resolve(pathFromString(t, "/components/component/state/temperature"), time.Now())
	if err != nil || len(got) != 1 || pathToString(got[0].Prefix) != "/components/component[name=FPC0]/state/temperature" {
		t.Fatalf("temperature filter: %v err %v", got, err)
	}
	// Match is shape-only, so Chassis passes it; Resolve applies the
	// temperature filter and finds no entry.
	_, err = r.Resolve(pathFromString(t, "/components/component[name=Chassis]/state/temperature"), time.Now())
	if status.Code(err) != codes.NotFound {
		t.Fatalf("filtered-out component: %v, want NotFound", err)
	}
}

func TestCatalogResolver_Origins(t *testing.T) {
	r := newTestCatalogResolver(t)
	if _, err := r.Resolve(pathWithOrigin(t, "openconfig", "/components"), time.Now()); err != nil {
		t.Fatalf("openconfig origin: %v", err)
	}
	_, err := r.Resolve(pathWithOrigin(t, "cisco", "/components"), time.Now())
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("foreign origin: %v, want InvalidArgument", err)
	}
	if r.Match(pathWithOrigin(t, "testvendor", "/components")) {
		t.Fatal("native origin must not match an openconfig subtree")
	}
}

func TestCatalogResolver_NoCyclerIsUnavailable(t *testing.T) {
	cat, _ := parseGnmiCatalog(readTestCatalog(t), "min")
	r := newCatalogResolver(&DeviceSimulator{ID: "bare"}, cat)
	_, err := r.Resolve(pathFromString(t, "/interfaces"), time.Now())
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("got %v, want Unavailable", err)
	}
}

func TestCatalogResolver_FlatPrefixMode(t *testing.T) {
	src := strings.Replace(string(readTestCatalog(t)), `"prefix": "list-entry"`, `"prefix": "flat"`, 1)
	cat, err := parseGnmiCatalog([]byte(src), "flat")
	if err != nil {
		t.Fatal(err)
	}
	r := newCatalogResolver(newTestGnmiDevice(t, 1), cat)
	got, err := r.Resolve(pathFromString(t, "/interfaces/interface/state/counters"), time.Now())
	if err != nil || len(got) != 1 || got[0].Prefix != nil {
		t.Fatalf("flat: %v err %v", got, err)
	}
	if ps := pathToString(got[0].Updates[0].Path); ps != "/interfaces/interface[name=TestIf1]/state/counters/in-octets" {
		t.Fatalf("flat update path = %s", ps)
	}
}

func TestCatalogResolver_AllLeafPathsAndModels(t *testing.T) {
	r := newTestCatalogResolver(t)
	paths := r.AllLeafPaths()
	sort.Strings(paths)
	want := []string{
		"/components/component[name=*]/state/serial-no",
		"/components/component[name=*]/state/temperature/instant",
		"/interfaces/interface[name=*]/state/counters/in-octets",
		"/interfaces/interface[name=*]/state/oper-status",
	}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Fatalf("leaf paths = %v", paths)
	}
	if m := r.Models(); len(m) != 1 || m[0].Name != "openconfig-interfaces" || m[0].Version != "3.11.1" {
		t.Fatalf("models = %v", m)
	}
}

func TestCatalogResolver_IfIndexFromCycler(t *testing.T) {
	d := newTestGnmiDevice(t, 2)
	cat, err := parseGnmiCatalog(readTestCatalog(t), "min")
	if err != nil {
		t.Fatal(err)
	}
	r := newCatalogResolver(d, cat)
	ic := d.metricsCycler.ifCounters.Load()
	now := ic.boot.Instant().Add(5 * time.Second)
	got, err := r.Resolve(pathFromString(t, "/interfaces/interface/state/counters"), now)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %v err %v", got, err)
	}
	vals := map[string]uint64{}
	for _, n := range got {
		vals[pathToString(n.Prefix)] = n.Updates[0].Value.(uint64)
	}
	for idx, name := range map[int]string{1: "TestIf1", 2: "TestIf2"} {
		want := ic.GetDynamicAt(ifXTablePrefix+"6."+strconv.Itoa(idx), 5)
		if v := strconv.FormatUint(vals["/interfaces/interface[name="+name+"]"], 10); v != want {
			t.Errorf("%s in-octets = %s, want %s (ifIndex %d)", name, v, want, idx)
		}
	}
	if len(vals) == 2 && vals["/interfaces/interface[name=TestIf1]"] == vals["/interfaces/interface[name=TestIf2]"] {
		t.Error("both interfaces returned the same value")
	}
}

func TestCatalogResolver_IfIndexNotFirstKeySource(t *testing.T) {
	src := string(readTestCatalog(t))
	old := `"path": "/interfaces/interface[name=*]",
      "origin": "openconfig",
      "keys": [{"source": "interfaces"}],`
	if !strings.Contains(src, old) {
		t.Fatal("fixture changed")
	}
	src = strings.Replace(src, old, `"path": "/grp/g[id=*]/interfaces/interface[name=*]",
      "origin": "openconfig",
      "keys": [{"source": "static", "names": ["g1"]}, {"source": "interfaces"}],`, 1)
	cat, err := parseGnmiCatalog([]byte(src), "order")
	if err != nil {
		t.Fatal(err)
	}
	r := newCatalogResolver(newTestGnmiDevice(t, 2), cat)
	got, err := r.Resolve(pathFromString(t, "/grp/g/interfaces/interface/state/counters"), time.Now())
	if err != nil || len(got) != 2 {
		t.Fatalf("got %v err %v", got, err)
	}
	for _, n := range got {
		if len(n.Updates) != 1 {
			t.Fatalf("interface leaf missing (ifIndex 0?): %v", n.Updates)
		}
	}
}

func TestParseGnmiCatalog_TwoInterfacesKeySources(t *testing.T) {
	src := string(readTestCatalog(t))
	old := `"path": "/interfaces/interface[name=*]",
      "origin": "openconfig",
      "keys": [{"source": "interfaces"}],`
	src = strings.Replace(src, old, `"path": "/a/x[id=*]/interface[name=*]",
      "origin": "openconfig",
      "keys": [{"source": "interfaces"}, {"source": "interfaces"}],`, 1)
	_, err := parseGnmiCatalog([]byte(src), "dup")
	if err == nil || !strings.Contains(err.Error(), "at most one interfaces key source") {
		t.Fatalf("err = %v", err)
	}
}

// keyPositionCatalog puts the neighbour and component key sources after
// static keys, the way the BGP subtree does.
const keyPositionCatalog = `{
  "vendor": "testvendor",
  "notification": {"origin": "openconfig", "prefix": "list-entry", "encodings": ["PROTO"], "extension": "none"},
  "components": [{"name": "FPC0", "type": "LINECARD", "serial_no": "SN000002"}],
  "neighbors": [{"address": "203.0.113.1", "peer_as": 64496, "local_as": 64500, "state": "ESTABLISHED"}],
  "subtrees": [
    {
      "path": "/network-instances/network-instance[name=*]/protocols/protocol[identifier=*][name=*]/bgp/neighbors/neighbor[neighbor-address=*]",
      "origin": "openconfig",
      "keys": [{"source": "static", "names": ["DEFAULT"]}, {"source": "static", "names": ["BGP"]}, {"source": "static", "names": ["DEFAULT"]}, {"source": "neighbors"}],
      "leaves": [
        {"name": "state/neighbor-address", "type": "union", "gen": "neighbor:address"},
        {"name": "state/peer-as", "type": "uint32", "gen": "neighbor:peer_as"},
        {"name": "state/session-state", "type": "string", "gen": "neighbor:state"}
      ]
    },
    {
      "path": "/slots/slot[id=*]/component[name=*]",
      "origin": "openconfig",
      "keys": [{"source": "static", "names": ["0"]}, {"source": "components"}],
      "leaves": [{"name": "serial-no", "type": "string", "gen": "inventory:serial_no"}]
    }
  ]
}`

func TestCatalogResolver_NeighborAndComponentKeyPosition(t *testing.T) {
	cat, err := parseGnmiCatalog([]byte(keyPositionCatalog), "keypos")
	if err != nil {
		t.Fatal(err)
	}
	r := newCatalogResolver(newTestGnmiDevice(t, 1), cat)
	got, err := r.Resolve(pathFromString(t, "/network-instances"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d notifications, want 1", len(got))
	}
	vals := map[string]any{}
	for _, u := range got[0].Updates {
		vals[pathToString(u.Path)] = u.Value
	}
	want := map[string]any{
		"/state/neighbor-address": "203.0.113.1",
		"/state/peer-as":          uint32(64496),
		"/state/session-state":    "ESTABLISHED",
	}
	for p, w := range want {
		if vals[p] != w {
			t.Errorf("%s = %v, want %v", p, vals[p], w)
		}
	}
	got, err = r.Resolve(pathFromString(t, "/slots"), time.Now())
	if err != nil || len(got) != 1 || len(got[0].Updates) != 1 || got[0].Updates[0].Value != "SN000002" {
		t.Fatalf("component behind a static key: %v %v", got, err)
	}
}

func TestCatalogResolver_AliasServesWholeSubtree(t *testing.T) {
	data := strings.Replace(string(readTestCatalog(t)), `"keys": [{"source": "components", "filter": "temperature"}]`,
		`"aliases": ["/testvendor/temps/"], "keys": [{"source": "components", "filter": "temperature"}]`, 1)
	data = strings.Replace(data, `"origin": "openconfig",
      "aliases"`, `"origin": "testvendor",
      "aliases"`, 1)
	cat, err := parseGnmiCatalog([]byte(data), "alias")
	if err != nil {
		t.Fatal(err)
	}
	r := newCatalogResolver(newTestGnmiDevice(t, 1), cat)
	for _, origin := range []string{"", "testvendor"} {
		p := pathFromString(t, "/testvendor/temps")
		p.Origin = origin
		if !r.Match(p) {
			t.Fatalf("origin %q: alias not matched", origin)
		}
		got, err := r.Resolve(p, time.Now())
		if err != nil {
			t.Fatalf("origin %q: %v", origin, err)
		}
		if len(got) != 1 || pathToString(got[0].Prefix) != "/components/component[name=FPC0]/state/temperature" || got[0].Prefix.GetOrigin() != "testvendor" || len(got[0].Updates) != 1 {
			t.Fatalf("origin %q: got %v", origin, got)
		}
	}
	p := pathFromString(t, "/testvendor/temps")
	p.Origin = "openconfig"
	if r.Match(p) {
		t.Error("alias matched under another origin")
	}
	if r.Match(pathFromString(t, "/testvendor/temps/instant")) {
		t.Error("a path below an alias must not match")
	}
}

// TestCatalogResolver_AliasLeavesScopeTheAlias: a subtree with
// alias_leaves renders only that scope under its alias, while a direct
// path still reaches every leaf (the MX10004 subinterface counters
// sensor, nl6#787).
func TestCatalogResolver_AliasLeavesScopeTheAlias(t *testing.T) {
	data := strings.Replace(string(readTestCatalog(t)), `"keys": [{"source": "interfaces"}]`,
		`"aliases": ["/testvendor/ifcounters/"], "alias_leaves": ["state/counters"], "keys": [{"source": "interfaces"}]`, 1)
	cat, err := parseGnmiCatalog([]byte(data), "alias-leaves")
	if err != nil {
		t.Fatal(err)
	}
	r := newCatalogResolver(newTestGnmiDevice(t, 1), cat)
	leafNames := func(p *gnmipb.Path) map[string]bool {
		t.Helper()
		got, err := r.Resolve(p, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]bool{}
		for _, n := range got {
			for _, u := range n.Updates {
				names[pathToString(u.Path)] = true
			}
		}
		return names
	}
	if got := leafNames(pathFromString(t, "/testvendor/ifcounters")); len(got) != 1 || !got["/state/counters/in-octets"] {
		t.Fatalf("alias rendered %v, want only state/counters/in-octets", got)
	}
	if got := leafNames(pathFromString(t, "/interfaces/interface/state")); !got["/state/oper-status"] {
		t.Fatalf("direct path lost the out-of-scope leaf: %v", got)
	}
}

// TestCatalogResolver_AliasOnlySubtree: an alias_only subtree answers
// its alias and nothing else, so a path that covers its leaves does not
// pull it in (the MX10004 transceiver oper-status shape, nl6#790).
func TestCatalogResolver_AliasOnlySubtree(t *testing.T) {
	data := strings.Replace(string(readTestCatalog(t)), `"keys": [{"source": "components"}]`,
		`"aliases": ["/testvendor/serials/"], "alias_only": true, "keys": [{"source": "components"}]`, 1)
	cat, err := parseGnmiCatalog([]byte(data), "alias-only")
	if err != nil {
		t.Fatal(err)
	}
	r := newCatalogResolver(newTestGnmiDevice(t, 1), cat)
	got, err := r.Resolve(pathFromString(t, "/testvendor/serials"), time.Now())
	if err != nil || len(got) != 2 {
		t.Fatalf("alias: %d notifications, err %v; want one per component", len(got), err)
	}
	if got, err := r.Resolve(pathFromString(t, "/testvendor/serials[name=*]"), time.Now()); err != nil || len(got) != 2 {
		t.Fatalf("alias with an explicit wildcard key: %d notifications, err %v", len(got), err)
	}
	if r.Match(pathFromString(t, "/components/component/state/serial-no")) {
		t.Fatal("path coverage reached an alias_only subtree")
	}
	got, err = r.Resolve(pathFromString(t, "/components/component"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range got {
		for _, u := range n.Updates {
			if pathToString(u.Path) == "/state/serial-no" {
				t.Fatalf("path resolution rendered the alias_only leaf under %s", pathToString(n.Prefix))
			}
		}
	}
}

// TestCatalogResolver_PrefixOrigin: under aliased_origin_prefix
// "empty" an aliased request origin renders an empty prefix origin, or
// its own spelling on an echo_origin subtree; without the field the
// canonical origin stays, so other catalogues are unchanged (nl6#788).
func TestCatalogResolver_PrefixOrigin(t *testing.T) {
	origins := func(t *testing.T, data, reqOrigin string) map[string]string {
		t.Helper()
		cat, err := parseGnmiCatalog([]byte(data), "prefix-origin")
		if err != nil {
			t.Fatal(err)
		}
		got, err := newCatalogResolver(newTestGnmiDevice(t, 1), cat).Resolve(pathWithOrigin(t, reqOrigin, "/components/component"), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, n := range got {
			out[pathToString(n.Prefix)] = n.Prefix.GetOrigin()
		}
		return out
	}
	base := strings.Replace(string(readTestCatalog(t)), `"prefix": "list-entry"`, `"origin_aliases": {"oc-platform": "openconfig"}, "prefix": "list-entry"`, 1)
	for p, o := range origins(t, base, "oc-platform") {
		if o != "openconfig" {
			t.Errorf("default: %s origin %q, want openconfig", p, o)
		}
	}
	empty := strings.Replace(strings.Replace(base, `"prefix": "list-entry"`, `"aliased_origin_prefix": "empty", "prefix": "list-entry"`, 1),
		`"keys": [{"source": "components"}]`, `"echo_origin": true, "keys": [{"source": "components"}]`, 1)
	for _, tc := range []struct{ req, entry, temp string }{
		{"oc-platform", "oc-platform", ""},
		{"", "openconfig", "openconfig"},
		{"openconfig", "openconfig", "openconfig"},
	} {
		got := origins(t, empty, tc.req)
		if got["/components/component[name=FPC0]"] != tc.entry || got["/components/component[name=FPC0]/state/temperature"] != tc.temp {
			t.Errorf("request origin %q: %v, want entry %q and temperature %q", tc.req, got, tc.entry, tc.temp)
		}
	}
}

// TestCatalogResolver_AliasSharedByTwoSubtrees: one sensor alias on
// two same-path subtrees with disjoint keys resolves to both (the two
// directions of the MX10004 fabric sensor, nl6#767).
func TestCatalogResolver_AliasSharedByTwoSubtrees(t *testing.T) {
	data := strings.Replace(string(twoSubtreeCatalog("testvendor", `[{"source": "static", "names": ["Chassis"]}]`, "testvendor", `[{"source": "static", "names": ["FPC0"]}]`)),
		`"keys"`, `"aliases": ["/testvendor/parts/"], "keys"`, -1)
	cat, err := parseGnmiCatalog([]byte(data), "shared-alias")
	if err != nil {
		t.Fatal(err)
	}
	r := newCatalogResolver(newTestGnmiDevice(t, 1), cat)
	for _, origin := range []string{"", "testvendor"} {
		p := pathFromString(t, "/testvendor/parts")
		p.Origin = origin
		if len(r.aliasSubtrees(p)) != 2 || !r.Match(p) {
			t.Fatalf("origin %q: alias resolves to %d subtrees, want 2", origin, len(r.aliasSubtrees(p)))
		}
		got, err := r.Resolve(p, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		prefixes := map[string]bool{}
		for _, n := range got {
			prefixes[pathToString(n.Prefix)] = true
		}
		if len(got) != 2 || !prefixes["/components/component[name=Chassis]"] || !prefixes["/components/component[name=FPC0]"] {
			t.Fatalf("origin %q: got prefixes %v", origin, prefixes)
		}
	}
}

// TestCatalogResolver_LeafFilter: a filtered leaf rides inside the
// matching components' notifications and is absent from the rest, so
// one subtree serves every component with one notification each.
func TestCatalogResolver_LeafFilter(t *testing.T) {
	cat, err := parseGnmiCatalog([]byte(`{
  "comment": "leaf filter", "vendor": "testvendor",
  "notification": {"origin": "openconfig", "native_origin": "", "prefix": "list-entry", "encodings": ["PROTO"], "extension": "none"},
  "models": [], "neighbors": [],
  "components": [
    {"name": "Chassis", "type": "CHASSIS", "parent": "", "part_no": "C", "description": "c", "serial_no": "1", "temperature": false},
    {"name": "FPC0", "type": "LINECARD", "parent": "Chassis", "part_no": "L", "description": "l", "serial_no": "2", "temperature": true},
    {"name": "FPC1", "type": "LINECARD", "parent": "Chassis", "part_no": "L", "description": "l", "serial_no": "3", "temperature": false},
    {"name": "RE0", "type": "CONTROLLER_CARD", "parent": "Chassis", "part_no": "R", "description": "r", "serial_no": "4", "temperature": true},
    {"name": "Fan 0", "type": "FAN", "parent": "Chassis", "part_no": "F", "description": "f", "serial_no": "5", "temperature": false}
  ],
  "subtrees": [{"path": "/components/component[name=*]", "origin": "openconfig", "keys": [{"source": "components"}],
    "leaves": [
      {"name": "state/serial-no", "type": "string", "gen": "inventory:serial_no"},
      {"name": "state/temperature/instant", "type": "uint64", "gen": "const:40", "filter": "temperature"},
      {"name": "state/fan-speed", "type": "uint32", "gen": "const:3000", "filter": "FAN"}
    ]}]
}`), "filter.json")
	if err != nil {
		t.Fatal(err)
	}
	r := newCatalogResolver(newTestGnmiDevice(t, 1), cat)
	got, err := r.Resolve(pathFromString(t, "/components"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Fatalf("notifications = %d, want 5 (one per component)", len(got))
	}
	want := map[string]string{"Chassis": "serial-no", "FPC0": "serial-no,temperature", "FPC1": "serial-no", "RE0": "serial-no,temperature", "Fan 0": "serial-no,fan-speed"}
	for _, n := range got {
		name := n.Prefix.Elem[1].Key["name"]
		var leaves []string
		for _, u := range n.Updates {
			el := u.Path.Elem
			leaves = append(leaves, el[len(el)-1].Name)
			if el[len(el)-1].Name == "instant" {
				leaves[len(leaves)-1] = "temperature"
			}
		}
		if got := strings.Join(leaves, ","); got != want[name] {
			t.Errorf("%s: leaves %q, want %q", name, got, want[name])
		}
	}
}

// TestCatalogResolver_SerialPerDevice: two MX10004 devices at different
// addresses report different component serials, and one device's
// components differ among themselves (nl6#769).
func TestCatalogResolver_SerialPerDevice(t *testing.T) {
	cats, err := loadEmbeddedGnmiCatalogs()
	if err != nil {
		t.Fatal(err)
	}
	serial := func(ip, component string) string {
		dev := newTestGnmiDevice(t, 1)
		dev.IP = net.ParseIP(ip)
		r := newCatalogResolver(dev, cats["juniper_mx10004"])
		got, err := r.Resolve(pathFromString(t, "/components/component[name="+component+"]/state/serial-no"), time.Now())
		if err != nil || len(got) != 1 || len(got[0].Updates) != 1 {
			t.Fatalf("%s %s: %v %v", ip, component, err, got)
		}
		return got[0].Updates[0].Value.(string)
	}
	a, b := serial("10.42.1.7", "FPC0"), serial("10.42.1.8", "FPC0")
	if a == b || !strings.HasPrefix(a, "NL6FPC") {
		t.Fatalf("two devices: %s vs %s", a, b)
	}
	if m0, m1 := serial("10.42.1.7", "FPC0:MEZZ0"), serial("10.42.1.7", "FPC0:MEZZ1"); m0 == m1 {
		t.Fatalf("two components of one device share %s", m0)
	}
}

// TestCatalogResolver_DecimalWireForm: a catalogue that declares
// decimal_encoding: decimal_val gets gNMI's Decimal64 message at the
// leaf's fraction-digits under PROTO; the default keeps double_val; a
// leaf's own decimal_encoding wins over the notification's (nl6#790).
func TestCatalogResolver_DecimalWireForm(t *testing.T) {
	mk := func(notif string, leafExtra ...string) *catalogResolver {
		cat, err := parseGnmiCatalog([]byte(`{
  "comment": "decimal", "vendor": "testvendor",
  "notification": {"origin": "openconfig", "native_origin": "", "prefix": "list-entry", "encodings": ["PROTO"], "extension": "none"`+notif+`},
  "models": [], "neighbors": [],
  "components": [{"name": "FPC0", "type": "LINECARD", "parent": "", "part_no": "L", "description": "l", "serial_no": "1", "temperature": true}],
  "subtrees": [{"path": "/components/component[name=*]", "origin": "openconfig", "keys": [{"source": "components"}],
    "leaves": [{"name": "state/temperature/instant", "type": "decimal64", "digits": 1, "gen": "const:38.25"`+strings.Join(leafExtra, "")+`}]}]
}`), "dec.json")
		if err != nil {
			t.Fatal(err)
		}
		return newCatalogResolver(newTestGnmiDevice(t, 1), cat)
	}
	encodeOne := func(r *catalogResolver) *gnmipb.TypedValue {
		got, err := r.Resolve(pathFromString(t, "/components"), time.Now())
		if err != nil || len(got) != 1 {
			t.Fatalf("%v %v", err, got)
		}
		ups, err := encodeUpdates(got[0].Updates, gnmipb.Encoding_PROTO)
		if err != nil || len(ups) != 1 {
			t.Fatalf("%v %v", err, ups)
		}
		return ups[0].GetVal()
	}
	if tv := encodeOne(mk(``)); tv.GetDoubleVal() != 38.2 { // rounded to digits, half-to-even (nl6#812)
		t.Fatalf("default form: %v", tv)
	}
	tv := encodeOne(mk(`, "decimal_encoding": "decimal_val"`))
	if d := tv.GetDecimalVal(); d == nil || d.GetPrecision() != 1 || d.GetDigits() != 382 { //nolint:staticcheck // gNMI deprecates Decimal64; Junos still sends it (nl6#772) (half-to-even, as the JSON forms round)
		t.Fatalf("decimal_val form: %v", tv)
	}
	if tv := encodeOne(mk(`, "decimal_encoding": "decimal_val"`, `, "decimal_encoding": "double"`)); tv.GetDoubleVal() != 38.2 {
		t.Fatalf("leaf double override: %v", tv)
	}
	if tv := encodeOne(mk(``, `, "decimal_encoding": "decimal_val"`)); tv.GetDecimalVal() == nil { //nolint:staticcheck // gNMI deprecates Decimal64; Junos still sends it (nl6#772)
		t.Fatalf("leaf decimal_val override: %v", tv)
	}
}

// TestCatalogResolver_ValidConstantsServeAsBefore: the load-time cast of a
// constant refuses only what the resolver would have skipped; a fitting
// constant loads and serves its value unchanged.
func TestCatalogResolver_ValidConstantsServeAsBefore(t *testing.T) {
	cat, err := parseGnmiCatalog([]byte(`{
  "comment": "consts", "vendor": "testvendor",
  "notification": {"origin": "openconfig", "native_origin": "", "prefix": "list-entry", "encodings": ["PROTO"], "extension": "none"},
  "models": [], "neighbors": [],
  "components": [{"name": "FPC0", "type": "LINECARD", "parent": "", "part_no": "L", "description": "l", "serial_no": "1", "temperature": false}],
  "subtrees": [{"path": "/components/component[name=*]", "origin": "openconfig", "keys": [{"source": "components"}],
    "leaves": [
      {"name": "state/allocated-power", "type": "uint64", "gen": "const:7"},
      {"name": "state/removable", "type": "boolean", "gen": "const:true"},
      {"name": "state/description", "type": "string", "gen": "const:ok"},
      {"name": "state/oper-status", "type": "enumeration", "enum": ["UP", "DOWN"], "gen": "const:UP"}
    ]}]
}`), "consts.json")
	if err != nil {
		t.Fatal(err)
	}
	r := newCatalogResolver(newTestGnmiDevice(t, 1), cat)
	got, err := r.Resolve(pathFromString(t, "/components"), time.Now())
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", err, got)
	}
	ups, err := encodeUpdates(got[0].Updates, gnmipb.Encoding_PROTO)
	if err != nil || len(ups) != 4 {
		t.Fatalf("%v %v", err, ups)
	}
	if v, ok := ups[0].GetVal().GetValue().(*gnmipb.TypedValue_UintVal); !ok || v.UintVal != 7 {
		t.Fatalf("uint64 const:7 = %v", ups[0].GetVal())
	}
	if v, ok := ups[1].GetVal().GetValue().(*gnmipb.TypedValue_BoolVal); !ok || !v.BoolVal {
		t.Fatalf("boolean const:true = %v", ups[1].GetVal())
	}
	if v, ok := ups[2].GetVal().GetValue().(*gnmipb.TypedValue_StringVal); !ok || v.StringVal != "ok" {
		t.Fatalf("string const:ok = %v", ups[2].GetVal())
	}
	if v, ok := ups[3].GetVal().GetValue().(*gnmipb.TypedValue_StringVal); !ok || v.StringVal != "UP" {
		t.Fatalf("enumeration const:UP = %v", ups[3].GetVal())
	}
}

// TestCatalogResolver_AlwaysLeaf: an always-leaf rides along whenever
// another leaf of its entry is covered, and never on its own.
func TestCatalogResolver_AlwaysLeaf(t *testing.T) {
	cat, err := parseGnmiCatalog([]byte(`{
  "comment": "always", "vendor": "testvendor",
  "notification": {"origin": "openconfig", "native_origin": "", "prefix": "list-entry", "encodings": ["PROTO"], "extension": "none"},
  "models": [], "neighbors": [],
  "components": [{"name": "FPC0", "type": "LINECARD", "parent": "", "part_no": "L", "description": "l", "serial_no": "1", "temperature": false}],
  "subtrees": [{"path": "/components/component[name=*]", "origin": "openconfig", "keys": [{"source": "components"}],
    "leaves": [
      {"name": "name", "type": "string", "gen": "key:0", "always": true},
      {"name": "state/serial-no", "type": "string", "gen": "inventory:serial_no"},
      {"name": "state/description", "type": "string", "gen": "inventory:description"}
    ]}]
}`), "always.json")
	if err != nil {
		t.Fatal(err)
	}
	r := newCatalogResolver(newTestGnmiDevice(t, 1), cat)
	leaves := func(path string) []string {
		got, err := r.Resolve(pathFromString(t, path), time.Now())
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var out []string
		for _, u := range got[0].Updates {
			out = append(out, pathToString(u.Path))
		}
		sort.Strings(out)
		return out
	}
	if got := leaves("/components/component/state/serial-no"); strings.Join(got, ",") != "/name,/state/serial-no" {
		t.Fatalf("covered sibling: %v", got)
	}
	if got := leaves("/components/component/name"); strings.Join(got, ",") != "/name" {
		t.Fatalf("always-leaf alone: %v", got)
	}
	if _, err := r.Resolve(pathFromString(t, "/components/component/nothing"), time.Now()); status.Code(err) != codes.NotFound {
		t.Fatalf("uncovered entry must not render the always-leaf: %v", err)
	}
}

// newNamedIfDevice is a device whose IF-MIB rows carry the given ifDescr
// and ifType, ifIndex 1.. in order.
func newNamedIfDevice(t *testing.T, ifs [][2]string) *DeviceSimulator {
	t.Helper()
	res := &DeviceResources{oidIndex: &sync.Map{}}
	for i, f := range ifs {
		ix := strconv.Itoa(i + 1)
		res.oidIndex.Store(".1.3.6.1.2.1.31.1.1.1.15."+ix, "1000")
		res.oidIndex.Store(".1.3.6.1.2.1.31.1.1.1.6."+ix, "0")
		res.oidIndex.Store(".1.3.6.1.2.1.31.1.1.1.10."+ix, "0")
		res.oidIndex.Store(".1.3.6.1.2.1.2.2.1.2."+ix, f[0])
		res.oidIndex.Store(".1.3.6.1.2.1.2.2.1.3."+ix, f[1])
	}
	mc := &MetricsCycler{}
	mc.InitIfCounters(res, 1)
	return &DeviceSimulator{ID: "named", IP: net.IPv4(10, 42, 0, 2), resources: res, metricsCycler: mc}
}

const subifCatalog = `{
  "vendor": "testvendor",
  "notification": {"origin": "openconfig", "prefix": "list-entry", "encodings": ["PROTO"], "extension": "none"},
  "subtrees": [
    {"path": "/interfaces/interface[name=*]/state", "origin": "openconfig", "keys": [{"source": "interfaces", "filter": "iftype:6,161"}],
     "leaves": [{"name": "counters/in-octets", "type": "uint64", "gen": "ifcounter:ifHCInOctets"}]},
    {"path": "/interfaces/interface[name=*]/subinterfaces/subinterface[index=*]", "origin": "openconfig", "keys": [{"source": "interfaces", "filter": "iftype:6"}, {"source": "subinterfaces"}],
     "leaves": [{"name": "state/counters/in-octets", "type": "uint64", "gen": "ifcounter:ifHCInOctets"}]}
  ]
}`

var subifDeviceIfs = [][2]string{
	{"Hu0", "6"}, {"Hu0.100", "135"}, {"Hu0.200", "135"}, {"BE1", "161"},
	{"BE1.300", "135"}, {"Lo0", "24"}, {"Hu1", "6"}, {"Hu1.x", "135"},
}

// The iftype filter keeps the interfaces whose ifType row it lists, so
// loopbacks and subinterface rows stay out of the interface list.
func TestCatalogResolver_InterfacesIfTypeFilter(t *testing.T) {
	cat, err := parseGnmiCatalog([]byte(subifCatalog), "subif.json")
	if err != nil {
		t.Fatal(err)
	}
	r := newCatalogResolver(newNamedIfDevice(t, subifDeviceIfs), cat)
	got, err := r.Resolve(pathFromString(t, "/interfaces/interface/state/counters"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, n := range got {
		names = append(names, n.Prefix.GetElem()[1].GetKey()["name"])
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "BE1,Hu0,Hu1" {
		t.Fatalf("interfaces %v, want BE1,Hu0,Hu1", names)
	}
}

// The name terms select interfaces by ifDescr: `!name:` drops a row an
// ifType term would keep (the management port is ethernetCsmacd like a
// line-card port) and `name:` keeps only the rows named, whatever their
// ifType. Each listed entry still carries its own row's ifIndex.
func TestCatalogResolver_InterfacesNameFilter(t *testing.T) {
	for _, tc := range []struct {
		filter, want string
	}{
		{"iftype:6 !name:Hu0", "Hu1"},
		{"!name:Hu0,BE1", "Hu0.100,Hu0.200,BE1.300,Hu1,Hu1.x,Lo0"},
		{"name:Hu0,Lo0", "Hu0,Lo0"},
		{"iftype:6 name:Hu0,Lo0", "Hu0"},
		{"name:Hu0 !name:Lo0", "Hu0"},
		{"name:Hu9", ""},
	} {
		t.Run(tc.filter, func(t *testing.T) {
			data := strings.Replace(subifCatalog, `"filter": "iftype:6,161"`, `"filter": "`+tc.filter+`"`, 1)
			cat, err := parseGnmiCatalog([]byte(data), "named.json")
			if err != nil {
				t.Fatal(err)
			}
			d := newNamedIfDevice(t, subifDeviceIfs)
			ic := d.metricsCycler.ifCounters.Load()
			r := newCatalogResolver(d, cat)
			got, err := r.Resolve(pathFromString(t, "/interfaces/interface/state/counters"), ic.boot.Instant().Add(5*time.Second))
			if tc.want == "" {
				// No interface admitted: the path matches no entry.
				if status.Code(err) != codes.NotFound {
					t.Fatalf("err = %v, want NotFound", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, n := range got {
				name := n.Prefix.GetElem()[1].GetKey()["name"]
				names = append(names, name)
				idx := slices.IndexFunc(subifDeviceIfs, func(r [2]string) bool { return r[0] == name }) + 1
				if w := ic.GetDynamicAt(ifXTablePrefix+"6."+strconv.Itoa(idx), 5); strconv.FormatUint(n.Updates[0].Value.(uint64), 10) != w {
					t.Errorf("%s in-octets %v, want ifIndex %d's %s", name, n.Updates[0].Value, idx, w)
				}
			}
			sort.Strings(names)
			want := strings.Split(tc.want, ",")
			sort.Strings(want)
			if strings.Join(names, ",") != strings.Join(want, ",") {
				t.Fatalf("filter %q listed %v, want %v", tc.filter, names, want)
			}
		})
	}
}

// The subinterfaces key source yields, per parent, the index of every
// "<parent>.<n>" IF-MIB row, and the entry reads that row's counters. A
// parent without such rows yields no entry; nothing synthesizes an index.
func TestCatalogResolver_SubinterfacesKeySource(t *testing.T) {
	cat, err := parseGnmiCatalog([]byte(subifCatalog), "subif.json")
	if err != nil {
		t.Fatal(err)
	}
	d := newNamedIfDevice(t, subifDeviceIfs)
	r := newCatalogResolver(d, cat)
	ic := d.metricsCycler.ifCounters.Load()
	got, err := r.Resolve(pathFromString(t, "/interfaces/interface/subinterfaces/subinterface/state/counters"), ic.boot.Instant().Add(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	vals := map[string]string{}
	for _, n := range got {
		vals[pathToString(n.Prefix)] = strconv.FormatUint(n.Updates[0].Value.(uint64), 10)
	}
	want := map[string]int{
		"/interfaces/interface[name=Hu0]/subinterfaces/subinterface[index=100]": 2,
		"/interfaces/interface[name=Hu0]/subinterfaces/subinterface[index=200]": 3,
	}
	if len(vals) != len(want) {
		t.Fatalf("entries %v, want %v", vals, want)
	}
	for p, idx := range want {
		if w := ic.GetDynamicAt(ifXTablePrefix+"6."+strconv.Itoa(idx), 5); vals[p] != w {
			t.Errorf("%s in-octets %s, want ifIndex %d's %s", p, vals[p], idx, w)
		}
	}
}

// Index 0 is a real unit (Junos numbers its default unit 0 on every port),
// so a "<parent>.0" row answers as IF-MIB serves it. The index is a uint32,
// as OpenConfig types it, written canonically: a sign, a leading zero, an
// out-of-range number or a non-number is not a subinterface.
func TestCatalogResolver_SubinterfacesKeySourceIndexZero(t *testing.T) {
	cat, err := parseGnmiCatalog([]byte(subifCatalog), "subif.json")
	if err != nil {
		t.Fatal(err)
	}
	d := newNamedIfDevice(t, [][2]string{
		{"ge0", "6"}, {"ge0.0", "135"}, {"ge0.-1", "135"}, {"ge0.+5", "135"},
		{"ge0.4294967296", "135"}, {"ge0.7", "135"}, {"ge0.4294967295", "135"},
		{"ge0.00", "135"}, {"ge0.007", "135"},
	})
	r := newCatalogResolver(d, cat)
	ic := d.metricsCycler.ifCounters.Load()
	got, err := r.Resolve(pathFromString(t, "/interfaces/interface/subinterfaces/subinterface/state/counters"), ic.boot.Instant().Add(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	vals := map[string]string{}
	for _, n := range got {
		vals[pathToString(n.Prefix)] = strconv.FormatUint(n.Updates[0].Value.(uint64), 10)
	}
	want := map[string]int{
		"/interfaces/interface[name=ge0]/subinterfaces/subinterface[index=0]":          2,
		"/interfaces/interface[name=ge0]/subinterfaces/subinterface[index=7]":          6,
		"/interfaces/interface[name=ge0]/subinterfaces/subinterface[index=4294967295]": 7,
	}
	if len(vals) != len(want) {
		t.Fatalf("entries %v, want %v", vals, want)
	}
	for p, idx := range want {
		if w := ic.GetDynamicAt(ifXTablePrefix+"6."+strconv.Itoa(idx), 5); vals[p] != w {
			t.Errorf("%s in-octets %s, want ifIndex %d's %s", p, vals[p], idx, w)
		}
	}
	// A direct Get of unit 0 resolves too.
	one, err := r.Resolve(pathFromString(t, "/interfaces/interface[name=ge0]/subinterfaces/subinterface[index=0]/state/counters/in-octets"), ic.boot.Instant().Add(5*time.Second))
	if err != nil || len(one) != 1 {
		t.Fatalf("Get index 0: %d notifications, %v; want 1", len(one), err)
	}
}
