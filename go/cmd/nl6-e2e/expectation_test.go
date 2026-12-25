/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

var updateGolden = flag.Bool("update-expected-golden", false, "rewrite testdata/expected.golden.json")

func u32(v uint32) *uint32 { return &v }

func rowAt(seq uint64, cause, outcome string) Row {
	return Row{
		Seq: seq, Time: fmt.Sprintf("2026-01-01T00:00:%02d.000Z", seq), Device: "10.42.0.2",
		Protocol: "trap", Collector: "c:162", Cause: cause, Outcome: outcome,
		ID: RowID{Entry: "linkDown"},
	}
}

func resultOf(rows ...Row) *runResult {
	return &runResult{
		Version:   "v1.2.3",
		StartedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		EndedAt:   time.Date(2026, 1, 1, 0, 1, 0, 123_000_000, time.UTC),
		Rows:      rows,
		Snapshot:  json.RawMessage(`{"devices":1}`),
	}
}

func TestBuildExpectedFolds(t *testing.T) {
	rows := []Row{
		rowAt(1, "state-change", "sent"),
		rowAt(2, "on-demand", "sent"),
		rowAt(3, "periodic", "sent"),
		rowAt(4, "background", "sent"),
		rowAt(5, "periodic", "sent"),
		rowAt(6, "state-change", "send-failed"),
		rowAt(7, "on-demand", "send-failed"),
		rowAt(8, "periodic", "send-failed"),
		rowAt(9, "background", "send-failed"),
	}
	exp, err := buildExpected(resultOf(rows...), &TestFile{sha256: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	seqs := func(rs []Row) (s []uint64) {
		for _, r := range rs {
			s = append(s, r.Seq)
		}
		return s
	}
	if got := seqs(exp.Events); !reflect.DeepEqual(got, []uint64{1, 2}) {
		t.Errorf("events = %v", got)
	}
	if got := seqs(exp.NotSent); !reflect.DeepEqual(got, []uint64{6, 7, 8, 9}) {
		t.Errorf("not_sent = %v", got)
	}
	want := []PeriodicCount{
		{Device: "10.42.0.2", Protocol: "trap", Collector: "c:162", Cause: "background", Entry: "linkDown",
			Count: 1, FirstSentAt: "2026-01-01T00:00:04.000Z", LastSentAt: "2026-01-01T00:00:04.000Z"},
		{Device: "10.42.0.2", Protocol: "trap", Collector: "c:162", Cause: "periodic", Entry: "linkDown",
			Count: 2, FirstSentAt: "2026-01-01T00:00:03.000Z", LastSentAt: "2026-01-01T00:00:05.000Z"},
	}
	if !reflect.DeepEqual(exp.Periodic, want) {
		t.Errorf("periodic = %+v\nwant %+v", exp.Periodic, want)
	}
	if exp.Run.NL6Version != "v1.2.3" || exp.Run.StartedAt != "2026-01-01T00:00:00.000Z" ||
		exp.Run.EndedAt != "2026-01-01T00:01:00.123Z" || exp.Run.TestFileSHA256 != "abc" {
		t.Errorf("run = %+v", exp.Run)
	}
}

func TestBuildExpectedPeriodicOrder(t *testing.T) {
	mk := func(seq uint64, dev, proto, coll, cause string, id RowID) Row {
		return Row{Seq: seq, Time: "t", Device: dev, Protocol: proto, Collector: coll, Cause: cause, Outcome: "sent", ID: id}
	}
	rows := []Row{
		mk(1, "10.42.0.10", "trap", "a", "periodic", RowID{Entry: "x"}),
		mk(2, "10.42.0.9", "yang-push", "a", "periodic", RowID{Kind: "push-update", SubscriptionID: u32(11)}),
		mk(3, "10.42.0.9", "yang-push", "a", "periodic", RowID{Kind: "push-update", SubscriptionID: u32(8)}),
		mk(4, "10.42.0.9", "yang-push", "a", "periodic", RowID{Kind: "push-change-update", SubscriptionID: u32(8)}),
		mk(5, "10.42.0.9", "trap", "b", "periodic", RowID{Entry: "x"}),
		mk(6, "10.42.0.9", "trap", "a", "periodic", RowID{Entry: "y"}),
		mk(7, "10.42.0.9", "trap", "a", "periodic", RowID{Entry: "x"}),
		mk(8, "10.42.0.9", "trap", "a", "background", RowID{Entry: "x"}),
		// No subscription ID sorts before subscription 0, whatever the kind.
		mk(9, "10.42.0.9", "yang-push", "a", "periodic", RowID{Kind: "push-change-update", SubscriptionID: u32(0)}),
		mk(10, "10.42.0.9", "yang-push", "a", "periodic", RowID{Kind: "push-update"}),
		// Devices that are no address sort first, by name, before the protocol.
		mk(11, "router-b", "syslog", "a", "periodic", RowID{Entry: "x"}),
		mk(12, "router-a", "trap", "a", "periodic", RowID{Entry: "x"}),
	}
	exp, err := buildExpected(resultOf(rows...), &TestFile{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range exp.Periodic {
		sub := "-"
		if p.SubscriptionID != nil {
			sub = fmt.Sprint(*p.SubscriptionID)
		}
		got = append(got, strings.Join([]string{p.Device, p.Protocol, p.Collector, p.Cause, p.Entry, sub, p.Kind}, "|"))
	}
	want := []string{
		"router-a|trap|a|periodic|x|-|",
		"router-b|syslog|a|periodic|x|-|",
		"10.42.0.9|trap|a|background|x|-|",
		"10.42.0.9|trap|a|periodic|x|-|",
		"10.42.0.9|trap|a|periodic|y|-|",
		"10.42.0.9|trap|b|periodic|x|-|",
		"10.42.0.9|yang-push|a|periodic||-|push-update",
		"10.42.0.9|yang-push|a|periodic||0|push-change-update",
		"10.42.0.9|yang-push|a|periodic||8|push-change-update",
		"10.42.0.9|yang-push|a|periodic||8|push-update",
		"10.42.0.9|yang-push|a|periodic||11|push-update",
		"10.42.0.10|trap|a|periodic|x|-|",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("order:\n got %q\nwant %q", got, want)
	}
}

// The file is in seq order whatever order the rows arrive in: the events, and
// the first and last send of a periodic group.
func TestBuildExpectedOrdersBySeq(t *testing.T) {
	rows := []Row{
		rowAt(5, "periodic", "sent"),
		rowAt(4, "state-change", "sent"),
		rowAt(1, "periodic", "sent"),
		rowAt(2, "on-demand", "sent"),
		rowAt(3, "periodic", "sent"),
		rowAt(7, "on-demand", "send-failed"),
		rowAt(6, "periodic", "send-failed"),
	}
	exp, err := buildExpected(resultOf(rows...), &TestFile{})
	if err != nil {
		t.Fatal(err)
	}
	seqs := func(rows []Row) []uint64 {
		var out []uint64
		for _, r := range rows {
			out = append(out, r.Seq)
		}
		return out
	}
	if got := seqs(exp.Events); !slices.Equal(got, []uint64{2, 4}) {
		t.Errorf("events in seq order %v, want [2 4]", got)
	}
	if got := seqs(exp.NotSent); !slices.Equal(got, []uint64{6, 7}) {
		t.Errorf("not_sent in seq order %v, want [6 7]", got)
	}
	if len(exp.Periodic) != 1 {
		t.Fatalf("periodic = %+v, want one group", exp.Periodic)
	}
	if p := exp.Periodic[0]; p.Count != 3 || p.FirstSentAt != rowAt(1, "", "").Time || p.LastSentAt != rowAt(5, "", "").Time {
		t.Errorf("group = %+v, want 3 sends from the time of seq 1 to that of seq 5", p)
	}
}

func TestBuildExpectedEveryRowAccountedFor(t *testing.T) {
	causes := []string{"state-change", "on-demand", "periodic", "background"}
	outcomes := []string{"sent", "send-failed"}
	var rows []Row
	for i := 0; i < 500; i++ {
		r := rowAt(uint64(i+1), causes[i%4], outcomes[(i/4)%3%2])
		r.Device = fmt.Sprintf("10.42.0.%d", i%7+1)
		rows = append(rows, r)
	}
	exp, err := buildExpected(resultOf(rows...), &TestFile{})
	if err != nil {
		t.Fatal(err)
	}
	n := len(exp.Events) + len(exp.NotSent)
	for _, p := range exp.Periodic {
		n += p.Count
	}
	if n != 500 {
		t.Errorf("accounted for %d rows, want 500", n)
	}
}

func TestBuildExpectedUnknownValueIsAnError(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Row)
		value  string
	}{
		{"outcome", func(r *Row) { r.Outcome = "dropped" }, "dropped"},
		{"cause", func(r *Row) { r.Cause = "replay" }, "replay"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bad := rowAt(42, "periodic", "sent")
			tt.mutate(&bad)
			_, err := buildExpected(resultOf(rowAt(1, "periodic", "sent"), bad), &TestFile{})
			if err == nil {
				t.Fatal("no error")
			}
			if !strings.Contains(err.Error(), "seq 42") || !strings.Contains(err.Error(), tt.value) {
				t.Errorf("error %q names neither seq 42 nor %q", err, tt.value)
			}
		})
	}
}

func TestBuildExpectedEmptyArrays(t *testing.T) {
	exp, err := buildExpected(resultOf(), &TestFile{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := marshalExpected(exp)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"events", "periodic", "not_sent", "scenarios"} {
		if !bytes.Contains(raw, []byte(`"`+k+`": []`)) {
			t.Errorf("%s is not []:\n%s", k, raw)
		}
	}
	if bytes.Contains(raw, []byte("null")) {
		t.Errorf("null in output:\n%s", raw)
	}
}

func TestExpectedGolden(t *testing.T) {
	var rows []Row
	if err := json.Unmarshal(contractData(t, "journal.json"), &struct {
		Rows *[]Row `json:"rows"`
	}{&rows}); err != nil {
		t.Fatal(err)
	}
	tf, err := LoadTestFile("testdata/yang-push-interface-down.yml")
	if err != nil {
		t.Fatal(err)
	}
	res := resultOf(rows...)
	res.Snapshot = contractData(t, "snapshot.json")
	res.Scenarios = []json.RawMessage{json.RawMessage(`{"id":"s1","verdict":"done"}`)}
	exp, err := buildExpected(res, tf)
	if err != nil {
		t.Fatal(err)
	}
	got, err := marshalExpected(exp)
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "expected.golden.json")
	if *updateGolden {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("expected file differs from %s (rerun with -update-expected-golden if intended)\n got:\n%s", golden, got)
	}
}

// schemaProps returns the properties of a schema object node, by name.
func schemaProps(t *testing.T, node map[string]any) map[string]map[string]any {
	t.Helper()
	props, ok := node["properties"].(map[string]any)
	if !ok {
		t.Fatalf("schema node has no properties: %v", node)
	}
	out := map[string]map[string]any{}
	for k, v := range props {
		out[k] = v.(map[string]any)
	}
	return out
}

func jsonTags(t reflect.Type) (all, required []string) {
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("json")
		name, opts, _ := strings.Cut(tag, ",")
		all = append(all, name)
		if !strings.Contains(opts, "omitempty") {
			required = append(required, name)
		}
	}
	return all, required
}

func sameSet(t *testing.T, what string, got []string, want []string) {
	t.Helper()
	g, w := map[string]bool{}, map[string]bool{}
	for _, s := range got {
		g[s] = true
	}
	for _, s := range want {
		w[s] = true
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("%s: schema has %v, Go type has %v", what, got, want)
	}
}

func TestSchemaMatchesTypes(t *testing.T) {
	schema := schemaDoc(t)
	keys := func(m map[string]map[string]any) (s []string) {
		for k := range m {
			s = append(s, k)
		}
		return s
	}
	strs := func(v any) (s []string) {
		list, _ := v.([]any)
		for _, e := range list {
			s = append(s, e.(string))
		}
		return s
	}
	check := func(what string, node map[string]any, typ reflect.Type) map[string]map[string]any {
		all, req := jsonTags(typ)
		props := schemaProps(t, node)
		sameSet(t, what+" properties", keys(props), all)
		sameSet(t, what+" required", strs(node["required"]), req)
		// Open, so a file of a later minor version, with a member this
		// schema does not name, still validates.
		if _, set := node["additionalProperties"]; set {
			t.Errorf("%s: additionalProperties is set, want the object open", what)
		}
		return props
	}
	defs := schema["$defs"].(map[string]any)
	def := func(name string) map[string]any { return defs[name].(map[string]any) }

	top := check("Expected", schema, reflect.TypeOf(Expected{}))
	check("run", top["run"], reflect.TypeOf(ExpectedRun{}))
	rowProps := check("row", def("row"), reflect.TypeOf(Row{}))
	idProps := check("id", def("id"), reflect.TypeOf(RowID{}))
	check("interface", idProps["interfaces"]["items"].(map[string]any), reflect.TypeOf(RowInterface{}))
	check("periodic", def("periodic"), reflect.TypeOf(PeriodicCount{}))

	if rowProps["id"]["$ref"] != "#/$defs/id" {
		t.Errorf("row.id is %v", rowProps["id"])
	}
	for _, k := range []string{"events", "not_sent"} {
		if top[k]["items"].(map[string]any)["$ref"] != "#/$defs/row" {
			t.Errorf("%s items is %v", k, top[k]["items"])
		}
	}
	if top["periodic"]["items"].(map[string]any)["$ref"] != "#/$defs/periodic" {
		t.Errorf("periodic items is %v", top["periodic"]["items"])
	}
	if top["state"]["type"] != "object" || top["scenarios"]["items"].(map[string]any)["type"] != "object" {
		t.Errorf("state and scenarios[] must be open objects")
	}
	for _, v := range []map[string]any{top["state"], top["scenarios"]["items"].(map[string]any)} {
		if v["additionalProperties"] == false {
			t.Errorf("open object is closed: %v", v)
		}
	}
	if schema["$schema"] != "https://json-schema.org/draft/2020-12/schema" ||
		schema["$id"] != "https://nl6.eu/schemas/e2e-expected-1.json" {
		t.Errorf("$schema %v, $id %v", schema["$schema"], schema["$id"])
	}
}

// schemaDoc returns the embedded schema, decoded.
func schemaDoc(t *testing.T) map[string]any {
	t.Helper()
	var schema map[string]any
	if err := json.Unmarshal(expectedSchema, &schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

// The file says expectedSchemaVersion, so the schema must accept it, and
// the major version must be the one the schema URL names.
func TestSchemaVersionMatchesConstant(t *testing.T) {
	schema := schemaDoc(t)
	props := schemaProps(t, schema)
	pattern, _ := props["schema_version"]["pattern"].(string)
	re, err := regexp.Compile(pattern)
	if pattern == "" || err != nil {
		t.Fatalf("schema_version has no usable pattern: %q %v", pattern, err)
	}
	if !re.MatchString(expectedSchemaVersion) {
		t.Errorf("schema_version pattern %q rejects %q", pattern, expectedSchemaVersion)
	}
	for _, later := range []string{"1.1.0", "1.12.3"} {
		if !re.MatchString(later) {
			t.Errorf("schema_version pattern %q rejects the later minor version %q", pattern, later)
		}
	}
	major, _, _ := strings.Cut(expectedSchemaVersion, ".")
	if id, _ := schema["$id"].(string); !strings.HasSuffix(id, "/e2e-expected-"+major+".json") {
		t.Errorf("$id %q does not name major version %s", id, major)
	}
	if re.MatchString(fmt.Sprintf("%d.0.0", mustAtoi(t, major)+1)) {
		t.Errorf("schema_version pattern %q accepts the next major version", pattern)
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// The enums of cause and outcome are the values buildExpected knows: each
// combination folds without error, and the periodic causes are the ones
// that land in periodic.
func TestSchemaEnumsMatchFolding(t *testing.T) {
	defs := schemaDoc(t)["$defs"].(map[string]any)
	enum := func(def, prop string) []string {
		p := schemaProps(t, defs[def].(map[string]any))[prop]
		var out []string
		list, _ := p["enum"].([]any)
		for _, v := range list {
			out = append(out, v.(string))
		}
		return out
	}
	causes, outcomes := enum("row", "cause"), enum("row", "outcome")
	sameSet(t, "row.cause enum", causes, []string{"state-change", "on-demand", "periodic", "background"})
	sameSet(t, "row.outcome enum", outcomes, []string{"sent", "send-failed"})
	var rows []Row
	for _, c := range causes {
		for _, o := range outcomes {
			rows = append(rows, rowAt(uint64(len(rows)+1), c, o))
		}
	}
	exp, err := buildExpected(resultOf(rows...), &TestFile{})
	if err != nil {
		t.Fatalf("a value the schema allows does not fold: %v", err)
	}
	var periodic []string
	for _, p := range exp.Periodic {
		periodic = append(periodic, p.Cause)
	}
	sameSet(t, "periodic.cause enum", enum("periodic", "cause"), periodic)
}

func TestSchemaSubcommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"schema"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	var s map[string]any
	if err := json.Unmarshal(out.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if s["$schema"] == nil || s["$id"] == nil {
		t.Errorf("schema lacks $schema or $id")
	}
}

func TestRunWritesExpected(t *testing.T) {
	f, c := newFakeNL6(t)
	f.flags["netconf-authorized-keys"] = "/keys/id_ed25519.pub"
	f.onPost["/api/v1/devices"] = []Row{yangRow("10.42.0.1")}
	steps := filepath.Join(t.TempDir(), "t.yml")
	if err := os.WriteFile(steps, []byte(fleetOf3+"  - settle: 10ms\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(t.TempDir(), "expected.json")
	var out, errb bytes.Buffer
	if code := run([]string{"run", steps, "--nl6", c.baseURL, "--out", outPath}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr:\n%s", code, errb.String())
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	var exp Expected
	if err := json.Unmarshal(raw, &exp); err != nil {
		t.Fatal(err)
	}
	if exp.SchemaVersion != expectedSchemaVersion || exp.Run.NL6Version != "v9.9.9" || len(exp.Periodic) != 1 {
		t.Errorf("decoded %+v", exp)
	}
	if !bytes.HasSuffix(raw, []byte("}\n")) || !bytes.Contains(raw, []byte("\n  \"run\"")) {
		t.Errorf("not two-space indented with a trailing newline:\n%s", raw)
	}
	if !strings.Contains(out.String(), outPath) {
		t.Errorf("summary %q does not name %s", out.String(), outPath)
	}
	entries, _ := os.ReadDir(filepath.Dir(outPath))
	if len(entries) != 1 {
		t.Errorf("leftover files in the target directory: %v", entries)
	}
}

func TestFailedRunWritesNothing(t *testing.T) {
	f, c := newFakeNL6(t)
	f.flags["netconf-authorized-keys"] = "/keys/id_ed25519.pub"
	f.flags["netconf-enable"] = "false"
	steps := filepath.Join(t.TempDir(), "t.yml")
	if err := os.WriteFile(steps, []byte(fleetOf3+"  - settle: 10ms\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	outPath := filepath.Join(dir, "expected.json")
	var out, errb bytes.Buffer
	if code := run([]string{"run", steps, "--nl6", c.baseURL, "--out", outPath}, &out, &errb); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if _, err := os.Stat(outPath); !os.IsNotExist(err) {
		t.Errorf("a failed run left %s (%v)", outPath, err)
	}
	if err := os.WriteFile(outPath, []byte("earlier\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"run", steps, "--nl6", c.baseURL, "--out", outPath}, &out, &errb); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if got, _ := os.ReadFile(outPath); string(got) != "earlier\n" {
		t.Errorf("an earlier file changed: %q", got)
	}
}

func TestWriteFileAtomicRemovesTempOnError(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sub", "expected.json")
	if err := writeFileAtomic(target, []byte("x")); err == nil {
		t.Fatal("no error for a missing directory")
	}
	// A directory in the way makes the rename fail after the temp file exists.
	blocked := filepath.Join(dir, "blocked")
	if err := os.MkdirAll(filepath.Join(blocked, "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(blocked, []byte("x")); err == nil {
		t.Fatal("no error when the target is a directory")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "blocked" {
		t.Errorf("temp file left behind: %v", entries)
	}
}

// state and every scenario report are JSON objects in the schema, so a
// null or empty body from nl6 fails the run here, with a message that says
// which one.
func TestBuildExpectedRefusesNonObjects(t *testing.T) {
	for _, tt := range []struct {
		name string
		mut  func(*runResult)
		want string
	}{
		{"null snapshot", func(r *runResult) { r.Snapshot = json.RawMessage("null") }, "the fleet snapshot"},
		{"empty snapshot", func(r *runResult) { r.Snapshot = nil }, "the fleet snapshot"},
		{"empty report", func(r *runResult) { r.Scenarios = []json.RawMessage{json.RawMessage(`{}`), json.RawMessage(" ")} }, "scenario report 2"},
		{"null report", func(r *runResult) { r.Scenarios = []json.RawMessage{json.RawMessage("null")} }, "scenario report 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res := resultOf()
			tt.mut(res)
			_, err := buildExpected(res, &TestFile{})
			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "not a JSON object") {
				t.Fatalf("err = %v", err)
			}
		})
	}
	res := resultOf()
	res.Snapshot = json.RawMessage(" \n{\"devices\":[]}")
	if _, err := buildExpected(res, &TestFile{}); err != nil {
		t.Fatalf("an object with leading space: %v", err)
	}
}

// The file is read by tests, not browsers, so <, > and & stay as written.
func TestMarshalExpectedKeepsHTMLCharacters(t *testing.T) {
	r := rowAt(1, "on-demand", "sent")
	r.ID.Entry = "a<b>&c"
	exp, err := buildExpected(resultOf(r), &TestFile{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := marshalExpected(exp)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`"entry": "a<b>&c"`)) {
		t.Errorf("entry escaped:\n%s", raw)
	}
}
