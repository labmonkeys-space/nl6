/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func k(proto, ip, coll string) joinKey { return joinKey{proto, ip, coll} }

// TestReconcile_Classification exercises the outer join + tolerance band across
// every status: OK (within tolerance), LOSS, DUP, MISSING, PHANTOM.
func TestReconcile_Classification(t *testing.T) {
	sent := map[joinKey]uint64{
		k("syslog", "10.42.0.1", "c:514"): 1000, // exact → OK
		k("syslog", "10.42.0.2", "c:514"): 1000, // 5% loss → LOSS
		k("syslog", "10.42.0.3", "c:514"): 1000, // within 0.5% → OK
		k("syslog", "10.42.0.4", "c:514"): 1000, // received>sent → DUP
		k("syslog", "10.42.0.5", "c:514"): 500,  // no received row → MISSING
	}
	received := map[joinKey]uint64{
		k("syslog", "10.42.0.1", "c:514"): 1000,
		k("syslog", "10.42.0.2", "c:514"): 950,
		k("syslog", "10.42.0.3", "c:514"): 997, // 0.3% < 0.5% tolerance
		k("syslog", "10.42.0.4", "c:514"): 1100,
		k("syslog", "10.42.0.9", "c:514"): 42, // phantom — not in report
	}
	got := reconcile(sent, received, 0.005, true, false)

	want := map[string]string{
		"10.42.0.1": statusOK,
		"10.42.0.2": statusLoss,
		"10.42.0.3": statusOK,
		"10.42.0.4": statusDup,
		"10.42.0.5": statusMissing,
		"10.42.0.9": statusPhantom,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d results, want %d", len(got), len(want))
	}
	for _, r := range got {
		if w := want[r.SourceIP]; r.Status != w {
			t.Errorf("%s: status=%s, want %s (sent=%d received=%d ratio=%.4f)", r.SourceIP, r.Status, w, r.Sent, r.Received, r.LossRatio)
		}
	}
	// Deterministic ordering (sorted by tuple).
	if got[0].SourceIP != "10.42.0.1" || got[len(got)-1].SourceIP != "10.42.0.9" {
		t.Fatalf("results not sorted by key: first=%s last=%s", got[0].SourceIP, got[len(got)-1].SourceIP)
	}
}

// TestReconcile_ToleranceBoundary: a loss ratio exactly at the tolerance is OK
// (band is inclusive); just past it flips to LOSS.
func TestReconcile_ToleranceBoundary(t *testing.T) {
	sent := map[joinKey]uint64{k("syslog", "10.0.0.1", "c"): 1000}
	// exactly 0.5% loss → OK; 1.0% loss → LOSS
	if got := reconcile(sent, map[joinKey]uint64{k("syslog", "10.0.0.1", "c"): 995}, 0.005, true, false); got[0].Status != statusOK {
		t.Fatalf("ratio == tolerance: status=%s, want OK", got[0].Status)
	}
	if got := reconcile(sent, map[joinKey]uint64{k("syslog", "10.0.0.1", "c"): 990}, 0.005, true, false); got[0].Status != statusLoss {
		t.Fatalf("ratio > tolerance: status=%s, want LOSS", got[0].Status)
	}
}

// TestParseReport_JSON parses the report's JSON contract → sent per key.
func TestParseReport_JSON(t *testing.T) {
	js := `{"summary":{"id":"s-000001"},"counters":[
	  {"protocol":"syslog","source_ip":"10.42.0.1","collector":"c:514","sent":1000,"in_window":900,"drain":100},
	  {"protocol":"syslog","source_ip":"10.42.0.2","collector":"c:514","sent":500,"in_window":500,"drain":0}]}`
	got, err := parseReport([]byte(js))
	if err != nil {
		t.Fatal(err)
	}
	if got[k("syslog", "10.42.0.1", "c:514")] != 1000 || got[k("syslog", "10.42.0.2", "c:514")] != 500 {
		t.Fatalf("parsed sent = %v", got)
	}
}

// TestParseReport_CSV parses the flat CSV projection; sent = in_window + drain.
func TestParseReport_CSV(t *testing.T) {
	csvData := "protocol,source_ip,collector,emitted,in_window,drain,suppressed_pre_window,send_failures,dropped,background_suppressed\n" +
		"syslog,10.42.0.1,c:514,1000,900,100,0,0,0,0\n"
	got, err := parseReport([]byte(csvData))
	if err != nil {
		t.Fatal(err)
	}
	if got[k("syslog", "10.42.0.1", "c:514")] != 1000 {
		t.Fatalf("CSV sent = %v, want 1000 (900+100)", got)
	}
}

// TestParseReceived_CSV parses a collector's CSV export.
func TestParseReceived_CSV(t *testing.T) {
	csvData := "protocol,source_ip,collector,received\nsyslog,10.42.0.1,c:514,998\n"
	got, err := parseReceived([]byte(csvData))
	if err != nil {
		t.Fatal(err)
	}
	if got[k("syslog", "10.42.0.1", "c:514")] != 998 {
		t.Fatalf("received = %v", got)
	}
}

// TestParseReceived_Prometheus takes the LAST sample of each matrix series,
// keyed by the join labels.
func TestParseReceived_Prometheus(t *testing.T) {
	js := `{"status":"success","data":{"resultType":"matrix","result":[
	  {"metric":{"protocol":"syslog","source_ip":"10.42.0.1","collector":"c:514"},
	   "values":[[1700000000,"10"],[1700000010,"998"]]},
	  {"metric":{"__name__":"noise"},"values":[[1,"1"]]}]}}`
	got, err := parseReceived([]byte(js))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[k("syslog", "10.42.0.1", "c:514")] != 998 {
		t.Fatalf("prometheus received = %v, want {…:998} (last sample, noise skipped)", got)
	}
}

// TestParseReceived_PrometheusWrongType: an instant-vector result (or a
// metric lacking the join labels) fails loudly rather than silently yielding
// an empty received set that would mark every report key MISSING.
func TestParseReceived_PrometheusWrongType(t *testing.T) {
	// Instant vector: series carry `value`, not the range `values`.
	js := `{"data":{"result":[{"metric":{"protocol":"syslog","source_ip":"10.42.0.1","collector":"c"},"value":[1,"5"]}]}}`
	_, err := parseReceived([]byte(js))
	if err == nil || !strings.Contains(err.Error(), "range") {
		t.Fatalf("wrong-type prometheus: err=%v, want a range-query hint", err)
	}
	// An empty result (no series at all) is not an error — nothing received.
	if _, err := parseReceived([]byte(`{"data":{"result":[]}}`)); err != nil {
		t.Fatalf("empty prometheus result should not error: %v", err)
	}
}

// TestRender_Formats smoke-tests the three renderers on one result set.
func TestRender_Formats(t *testing.T) {
	res := reconcile(
		map[joinKey]uint64{k("syslog", "10.0.0.1", "c"): 100},
		map[joinKey]uint64{k("syslog", "10.0.0.1", "c"): 95},
		0.005,
		true, false, // queue drained: a shortfall here IS loss
	)
	if txt := renderText(res, 0.005, true, false); !strings.Contains(txt, "LOSS") || !strings.Contains(txt, "Summary:") {
		t.Fatalf("text render missing LOSS/Summary:\n%s", txt)
	}
	if c := renderCSV(res); !strings.HasPrefix(c, "protocol,source_ip,collector,sent,received,delta,loss_ratio,status") {
		t.Fatalf("csv render header wrong:\n%s", c)
	}
	j, err := renderJSON(res)
	if err != nil || !strings.Contains(j, `"status": "LOSS"`) {
		t.Fatalf("json render: err=%v body=%s", err, j)
	}
}

// TestReconcile_EndToEnd_JSONvsPrometheus joins a JSON report against a
// Prometheus received result — the documented reconciliation path.
func TestReconcile_EndToEnd_JSONvsPrometheus(t *testing.T) {
	report := `{"counters":[{"protocol":"syslog","source_ip":"10.42.0.1","collector":"c:514","sent":1000}]}`
	prom := `{"data":{"result":[{"metric":{"protocol":"syslog","source_ip":"10.42.0.1","collector":"c:514"},"values":[[1,"1000"]]}]}}`
	sent, err := parseReport([]byte(report))
	if err != nil {
		t.Fatal(err)
	}
	recv, err := parseReceived([]byte(prom))
	if err != nil {
		t.Fatal(err)
	}
	got := reconcile(sent, recv, 0.005, true, false)
	if len(got) != 1 || got[0].Status != statusOK || got[0].LossRatio != 0 {
		t.Fatalf("end-to-end: %+v", got)
	}
}

// TestReconcile_ShortfallIsResidualUntilDrainIsAsserted is the whole point of
// design D2c: a shortfall measured while the collector's queue may still be
// draining is BACKLOG, which resolves itself, and calling it LOSS sends an
// operator chasing a network fault that isn't there. The tool cannot see the
// queue, so it must not guess.
func TestReconcile_ShortfallIsResidualUntilDrainIsAsserted(t *testing.T) {
	sent := map[joinKey]uint64{k("syslog", "10.42.0.1", "c:514"): 159500}
	recv := map[joinKey]uint64{k("syslog", "10.42.0.1", "c:514"): 40586}

	undrained := reconcile(sent, recv, 0.005, false, false)
	if undrained[0].Status != statusResidual {
		t.Errorf("without -drained: got %q, want %q — an unclassified shortfall must not be called loss",
			undrained[0].Status, statusResidual)
	}

	drained := reconcile(sent, recv, 0.005, true, false)
	if drained[0].Status != statusLoss {
		t.Errorf("with -drained: got %q, want %q", drained[0].Status, statusLoss)
	}

	// Both remain failures — an unresolved residual is not a pass.
	for _, r := range append(undrained, drained...) {
		if r.Status == statusOK {
			t.Error("a beyond-tolerance shortfall must never reconcile as OK")
		}
	}
}

// TestRenderText_DoesNotLabelUndrainedShortfallAsLoss guards the summary line,
// which is where the original harness defect lived: one figure merging backlog
// and loss.
func TestRenderText_DoesNotLabelUndrainedShortfallAsLoss(t *testing.T) {
	res := reconcile(
		map[joinKey]uint64{k("syslog", "10.42.0.1", "c:514"): 159500},
		map[joinKey]uint64{k("syslog", "10.42.0.1", "c:514"): 40586},
		0.005, false, false,
	)
	txt := renderText(res, 0.005, false, false)
	if strings.Contains(txt, "fleet_loss") {
		t.Errorf("undrained summary reports fleet_loss, merging backlog and loss:\n%s", txt)
	}
	if !strings.Contains(txt, "fleet_residual") {
		t.Errorf("undrained summary should report fleet_residual:\n%s", txt)
	}
	if !strings.Contains(txt, "-drained") {
		t.Errorf("undrained output should tell the operator how to classify the residual:\n%s", txt)
	}
}

// TestRenderText_NoteOnlyWhenSomethingIsUnclassified: a run whose only flagged
// rows are PHANTOM or DUP has nothing a queue drain would change. Telling that
// operator to re-run with -drained sends them to wait on an event that cannot
// affect the result.
func TestRenderText_NoteOnlyWhenSomethingIsUnclassified(t *testing.T) {
	// PHANTOM only: received traffic with no report row.
	res := reconcile(
		map[joinKey]uint64{},
		map[joinKey]uint64{k("syslog", "10.42.0.9", "c:514"): 500},
		0.005, false, false,
	)
	if res[0].Status != statusPhantom {
		t.Fatalf("fixture: got %q, want PHANTOM", res[0].Status)
	}
	if txt := renderText(res, 0.005, false, false); strings.Contains(txt, "-drained") {
		t.Errorf("PHANTOM-only run advises -drained, which cannot change it:\n%s", txt)
	}

	// DUP only: received exceeds sent; a drain cannot reduce it.
	dup := reconcile(
		map[joinKey]uint64{k("syslog", "10.42.0.1", "c:514"): 100},
		map[joinKey]uint64{k("syslog", "10.42.0.1", "c:514"): 130},
		0.005, false, false,
	)
	if dup[0].Status != statusDup {
		t.Fatalf("fixture: got %q, want DUP", dup[0].Status)
	}
	if txt := renderText(dup, 0.005, false, false); strings.Contains(txt, "-drained") {
		t.Errorf("DUP-only run advises -drained:\n%s", txt)
	}
}

// TestRenderText_FleetLabelMatchesTheNumber: "residual" names a positive
// shortfall. A clean run has no residual, and a duplication-heavy run has a
// NEGATIVE one, which is not a thing.
func TestRenderText_FleetLabelMatchesTheNumber(t *testing.T) {
	clean := reconcile(
		map[joinKey]uint64{k("syslog", "10.42.0.1", "c:514"): 1000},
		map[joinKey]uint64{k("syslog", "10.42.0.1", "c:514"): 1000},
		0.005, false, false,
	)
	if txt := renderText(clean, 0.005, false, false); strings.Contains(txt, "fleet_residual") {
		t.Errorf("a fully reconciled run reports a residual of zero as a residual:\n%s", txt)
	}

	dup := reconcile(
		map[joinKey]uint64{k("syslog", "10.42.0.1", "c:514"): 100},
		map[joinKey]uint64{k("syslog", "10.42.0.1", "c:514"): 130},
		0.005, false, false,
	)
	if txt := renderText(dup, 0.005, false, false); strings.Contains(txt, "fleet_residual=-") {
		t.Errorf("duplication rendered as a negative residual:\n%s", txt)
	}
}

// TestReconcile_MissingIsUnclassifiedToo: MISSING is the 100% shortfall. A
// low-rate device whose messages are all still queued produces no received row
// at all, so treating MISSING as settled total loss is the same mislabel this
// change exists to prevent, just at the extreme.
func TestReconcile_MissingIsUnclassifiedToo(t *testing.T) {
	res := reconcile(
		map[joinKey]uint64{k("syslog", "10.42.0.1", "c:514"): 40},
		map[joinKey]uint64{},
		0.005, false, false,
	)
	if res[0].Status != statusMissing {
		t.Fatalf("fixture: got %q, want MISSING", res[0].Status)
	}
	txt := renderText(res, 0.005, false, false)
	if !strings.Contains(txt, "-drained") {
		t.Errorf("MISSING without a drain assertion is unclassified and must say so:\n%s", txt)
	}
}

// TestReconcile_YangPush: the tool joins on strings, so a yang-push report and
// a received CSV reconcile without a protocol-specific code path.
func TestReconcile_YangPush(t *testing.T) {
	report := `{"counters":[
		{"protocol":"yang-push","source_ip":"10.42.0.1","collector":"netcalyx:10003","sent":12},
		{"protocol":"yang-push","source_ip":"10.42.0.2","collector":"netcalyx:10003","sent":12},
		{"protocol":"yang-push","source_ip":"10.42.0.3","collector":"netcalyx:10003","sent":12}]}`
	received := "protocol,source_ip,collector,received\n" +
		"yang-push,10.42.0.1,netcalyx:10003,12\n" +
		"yang-push,10.42.0.2,netcalyx:10003,9\n"
	sent, err := parseReport([]byte(report))
	if err != nil {
		t.Fatal(err)
	}
	recv, err := parseReceived([]byte(received))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"10.42.0.1": statusOK, "10.42.0.2": statusLoss, "10.42.0.3": statusMissing}
	got := reconcile(sent, recv, 0.005, true, false)
	if len(got) != len(want) {
		t.Fatalf("got %d results, want %d: %+v", len(got), len(want), got)
	}
	for _, r := range got {
		if r.Protocol != "yang-push" || r.Status != want[r.SourceIP] {
			t.Errorf("%s %s: status %s, want %s", r.Protocol, r.SourceIP, r.Status, want[r.SourceIP])
		}
	}
	// Without the drain assertion a shortfall is not called loss.
	for _, r := range reconcile(sent, recv, 0.005, false, false) {
		if r.SourceIP == "10.42.0.2" && r.Status != statusResidual {
			t.Errorf("shortfall without -drained: status %s, want %s", r.Status, statusResidual)
		}
	}
}

// Inputs shared by the nl6#1053 tests: one key that sent nothing and received
// nothing, as the report JSON, as its CSV projection, and as a received CSV.
const (
	allZeroReportJSON  = `{"counters":[{"protocol":"syslog","source_ip":"10.42.0.1","collector":"c:514","sent":0}]}`
	allZeroReportCSV   = "protocol,source_ip,collector,in_window,drain\nsyslog,10.42.0.1,c:514,0,0\n"
	allZeroReceivedCSV = "protocol,source_ip,collector,received\nsyslog,10.42.0.1,c:514,0\n"
)

// allZeroInputs parses the all-zero report in both report formats.
func allZeroInputs(t *testing.T) map[string][2]map[joinKey]uint64 {
	t.Helper()
	out := map[string][2]map[joinKey]uint64{}
	for name, rep := range map[string]string{"json": allZeroReportJSON, "csv": allZeroReportCSV} {
		sent, err := parseReport([]byte(rep))
		if err != nil {
			t.Fatalf("%s: parseReport: %v", name, err)
		}
		recv, err := parseReceived([]byte(allZeroReceivedCSV))
		if err != nil {
			t.Fatalf("%s: parseReceived: %v", name, err)
		}
		out[name] = [2]map[joinKey]uint64{sent, recv}
	}
	return out
}

// TestDefaultOutput_AllZeroIsByteIdentical pins the default CSV and JSON bytes
// of an all-zero reconcile to the release before nl6#1053: pipelines match on
// these, so -nonempty must stay opt-in.
func TestDefaultOutput_AllZeroIsByteIdentical(t *testing.T) {
	const wantCSV = "protocol,source_ip,collector,sent,received,delta,loss_ratio,status\nsyslog,10.42.0.1,c:514,0,0,0,0,OK\n"
	const wantJSON = "[\n  {\n    \"protocol\": \"syslog\",\n    \"source_ip\": \"10.42.0.1\",\n    \"collector\": \"c:514\",\n    \"sent\": 0,\n    \"received\": 0,\n    \"delta\": 0,\n    \"loss_ratio\": 0,\n    \"status\": \"OK\"\n  }\n]\n"
	for name, in := range allZeroInputs(t) {
		res := reconcile(in[0], in[1], 0.005, false, false)
		if got := renderCSV(res); got != wantCSV {
			t.Errorf("%s report: CSV changed:\n%q", name, got)
		}
		got, err := renderJSON(res)
		if err != nil {
			t.Fatal(err)
		}
		if got != wantJSON {
			t.Errorf("%s report: JSON changed:\n%q", name, got)
		}
	}
}

// TestReconcile_NonemptyMarksZeroRowsEmpty: -nonempty turns only the
// sent-0/received-0 row into EMPTY; sent 0 with received above 0 stays DUP,
// and -drained does not touch it (drain classifies shortfalls only).
func TestReconcile_NonemptyMarksZeroRowsEmpty(t *testing.T) {
	sent := map[joinKey]uint64{
		k("syslog", "10.42.0.1", "c"): 0,
		k("syslog", "10.42.0.2", "c"): 0,
		k("syslog", "10.42.0.3", "c"): 100,
	}
	recv := map[joinKey]uint64{
		k("syslog", "10.42.0.1", "c"): 0,
		k("syslog", "10.42.0.2", "c"): 5,
		k("syslog", "10.42.0.3", "c"): 100,
	}
	for _, drained := range []bool{false, true} {
		for nonempty, want := range map[bool][]string{
			false: {statusOK, statusDup, statusOK},
			true:  {statusEmpty, statusDup, statusOK},
		} {
			got := reconcile(sent, recv, 0.005, drained, nonempty)
			for i, r := range got {
				if r.Status != want[i] {
					t.Errorf("drained=%v nonempty=%v %s: got %s, want %s", drained, nonempty, r.SourceIP, r.Status, want[i])
				}
			}
		}
	}
}

// TestExitCode: EMPTY rows never fail a run on their own; -nonempty fails a
// run whose sent total is zero, including a report with no rows at all.
func TestExitCode(t *testing.T) {
	zero := []result{{Sent: 0, Received: 0, Status: statusOK}}
	zeroEmpty := []result{{Sent: 0, Received: 0, Status: statusEmpty}}
	mixed := []result{{Sent: 0, Status: statusEmpty}, {Sent: 100, Received: 100, Status: statusOK}}
	allOK := []result{{Sent: 100, Received: 100, Status: statusOK}}
	dup := []result{{Sent: 100, Received: 200, Status: statusDup}}
	cases := []struct {
		name     string
		res      []result
		nonempty bool
		want     int
	}{
		{"all-zero default", zero, false, 0},
		{"all-zero nonempty", zeroEmpty, true, 1},
		{"no rows default", nil, false, 0},
		{"no rows nonempty", nil, true, 1},
		{"one EMPTY row in a good report", mixed, true, 0},
		{"all OK default", allOK, false, 0},
		{"all OK nonempty", allOK, true, 0},
		{"DUP default", dup, false, 1},
		{"DUP nonempty", dup, true, 1},
		// A full shortfall inside a wide tolerance is OK; the zero-total check must
		// read the sent column, not the received one.
		{"sent 100 received 0 OK nonempty", []result{{Sent: 100, Received: 0, Status: statusOK}}, true, 0},
	}
	for _, c := range cases {
		if got := exitCode(c.res, c.nonempty); got != c.want {
			t.Errorf("%s: exitCode = %d, want %d", c.name, got, c.want)
		}
	}
}

// TestNonempty_AllZeroReportIsEmptyAndFails runs both report formats through
// parse, reconcile and the machine-readable renderers with -nonempty.
func TestNonempty_AllZeroReportIsEmptyAndFails(t *testing.T) {
	for name, in := range allZeroInputs(t) {
		res := reconcile(in[0], in[1], 0.005, false, true)
		if csvOut := renderCSV(res); !strings.HasSuffix(csvOut, ",EMPTY\n") {
			t.Errorf("%s report: CSV row not EMPTY:\n%s", name, csvOut)
		}
		jsonOut, err := renderJSON(res)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(jsonOut, `"status": "EMPTY"`) {
			t.Errorf("%s report: JSON row not EMPTY:\n%s", name, jsonOut)
		}
		if got := exitCode(res, true); got != 1 {
			t.Errorf("%s report: exitCode = %d, want 1", name, got)
		}
	}
}

// lastNote returns the last "\nNOTE:" block of a text rendering, or "".
func lastNote(txt string) string {
	i := strings.LastIndex(txt, "\nNOTE:")
	if i < 0 {
		return ""
	}
	return txt[i:]
}

// TestRenderText_ZeroTotalNote: a zero sent total ends the text output with a
// NOTE. Without -nonempty it names the flag and the possible future default;
// with it, it says why the run fails.
func TestRenderText_ZeroTotalNote(t *testing.T) {
	for name, in := range allZeroInputs(t) {
		def := lastNote(renderText(reconcile(in[0], in[1], 0.005, false, false), 0.005, false, false))
		if !strings.HasPrefix(def, "\nNOTE: nothing was sent") || !strings.Contains(def, "-nonempty") || !strings.Contains(def, "later release") {
			t.Errorf("%s report, default: NOTE missing or wrong:\n%s", name, def)
		}
		on := lastNote(renderText(reconcile(in[0], in[1], 0.005, false, true), 0.005, false, true))
		if !strings.HasPrefix(on, "\nNOTE: nothing was sent") || !strings.Contains(on, "-nonempty is set") || strings.Contains(on, "later release") {
			t.Errorf("%s report, -nonempty: NOTE missing or wrong:\n%s", name, on)
		}
	}
}

// TestRenderText_NoZeroNoteWhenSomethingWasSent: a normal report gets no NOTE.
func TestRenderText_NoZeroNoteWhenSomethingWasSent(t *testing.T) {
	sent := map[joinKey]uint64{k("syslog", "10.42.0.1", "c"): 100}
	for _, nonempty := range []bool{false, true} {
		txt := renderText(reconcile(sent, sent, 0.005, false, nonempty), 0.005, false, nonempty)
		if strings.Contains(txt, "nothing was sent") {
			t.Errorf("nonempty=%v: zero NOTE on a report that sent 100:\n%s", nonempty, txt)
		}
	}
}

// TestRenderText_EmptyCount: an EMPTY row is neither OK nor flagged; the
// summary counts it separately, and only when there is one.
func TestRenderText_EmptyCount(t *testing.T) {
	sent := map[joinKey]uint64{k("syslog", "10.42.0.1", "c"): 0, k("syslog", "10.42.0.2", "c"): 100}
	recv := map[joinKey]uint64{k("syslog", "10.42.0.1", "c"): 0, k("syslog", "10.42.0.2", "c"): 100}
	txt := renderText(reconcile(sent, recv, 0.005, false, true), 0.005, false, true)
	if !strings.Contains(txt, "| 1 OK | 0 flagged |") || !strings.Contains(txt, "| 1 empty") {
		t.Errorf("summary does not count the EMPTY row apart:\n%s", txt)
	}
	txt = renderText(reconcile(sent, recv, 0.005, false, false), 0.005, false, false)
	if strings.Contains(txt, "empty") {
		t.Errorf("summary mentions empty without an EMPTY row:\n%s", txt)
	}
}

// TestRenderText_ZeroNoteEdgeCases: the zero NOTE follows the sent total, not
// the row statuses, and comes after the UNCLASSIFIED NOTE when both apply.
func TestRenderText_ZeroNoteEdgeCases(t *testing.T) {
	key := k("syslog", "10.42.0.1", "c")
	cases := map[string][]result{
		"missing": reconcile(map[joinKey]uint64{key: 0}, nil, 0.005, false, false),
		"dup":     reconcile(map[joinKey]uint64{key: 0}, map[joinKey]uint64{key: 7}, 0.005, false, false),
		"phantom": reconcile(nil, map[joinKey]uint64{key: 7}, 0.005, false, false),
		"no rows": nil,
	}
	for name, res := range cases {
		txt := renderText(res, 0.005, false, false)
		if !strings.HasPrefix(lastNote(txt), "\nNOTE: nothing was sent") {
			t.Errorf("%s: zero NOTE missing or not last:\n%s", name, txt)
		}
		if name == "missing" && !strings.Contains(txt, "UNCLASSIFIED") {
			t.Errorf("missing: UNCLASSIFIED NOTE gone:\n%s", txt)
		}
	}
}

// TestRenderText_ZeroNoteDoesNotMisattributeAFailure: when a zero-total run
// already fails on a flagged row (DUP, MISSING, PHANTOM), the zero NOTE must
// neither suggest -nonempty to make it fail nor blame -nonempty for the failure.
func TestRenderText_ZeroNoteDoesNotMisattributeAFailure(t *testing.T) {
	key := k("syslog", "10.42.0.1", "c")
	for _, nonempty := range []bool{false, true} {
		cases := map[string][]result{
			"dup":     reconcile(map[joinKey]uint64{key: 0}, map[joinKey]uint64{key: 7}, 0.005, false, nonempty),
			"missing": reconcile(map[joinKey]uint64{key: 0}, nil, 0.005, false, nonempty),
			"phantom": reconcile(nil, map[joinKey]uint64{key: 7}, 0.005, false, nonempty),
		}
		for name, res := range cases {
			note := lastNote(renderText(res, 0.005, false, nonempty))
			if !strings.HasPrefix(note, "\nNOTE: nothing was sent") {
				t.Errorf("nonempty=%v %s: zero NOTE missing:\n%s", nonempty, name, note)
			}
			if strings.Contains(note, "Pass -nonempty") || strings.Contains(note, "because -nonempty") {
				t.Errorf("nonempty=%v %s: NOTE misattributes a failure that does not depend on -nonempty:\n%s", nonempty, name, note)
			}
		}
	}
}

// runFiles writes report and received to temp files and drives the command
// through run, returning its exit code, stdout and stderr.
func runFiles(t *testing.T, report, received string, flags ...string) (int, string, string) {
	t.Helper()
	dir := t.TempDir()
	rp, cp := filepath.Join(dir, "report"), filepath.Join(dir, "received")
	if err := os.WriteFile(rp, []byte(report), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cp, []byte(received), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	args := append([]string{"-report", rp, "-received", cp}, flags...)
	code := run(args, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

const headerOnlyReceivedCSV = "protocol,source_ip,collector,received\n"

// TestRun_NonemptyFlagWiring drives the command end to end: the flag is off by
// default, reaches reconcile (EMPTY on the wire) and reaches the exit decision.
func TestRun_NonemptyFlagWiring(t *testing.T) {
	for name, rep := range map[string]string{"json": allZeroReportJSON, "csv": allZeroReportCSV} {
		code, out, _ := runFiles(t, rep, allZeroReceivedCSV, "-format", "csv")
		if code != 0 || !strings.HasSuffix(out, ",OK\n") {
			t.Errorf("%s report, default: exit %d, output %q; want exit 0 and an OK row", name, code, out)
		}
		code, out, _ = runFiles(t, rep, allZeroReceivedCSV, "-format", "csv", "-nonempty")
		if code != 1 || !strings.HasSuffix(out, ",EMPTY\n") {
			t.Errorf("%s report, -nonempty: exit %d, output %q; want exit 1 and an EMPTY row", name, code, out)
		}
		if _, out, _ = runFiles(t, rep, allZeroReceivedCSV, "-nonempty"); !strings.Contains(out, "-nonempty is set") {
			t.Errorf("%s report, -nonempty text: NOTE does not say the flag is set:\n%s", name, out)
		}
	}
}

// TestRun_EmptyReportInputs: a report with no counters, as JSON and as a
// header-only CSV, has a sent total of zero.
func TestRun_EmptyReportInputs(t *testing.T) {
	reports := map[string]string{
		"json": `{"counters":[]}`,
		"csv":  "protocol,source_ip,collector,in_window,drain\n",
	}
	for name, rep := range reports {
		if code, _, _ := runFiles(t, rep, headerOnlyReceivedCSV); code != 0 {
			t.Errorf("%s empty report, default: exit %d, want 0", name, code)
		}
		if code, _, _ := runFiles(t, rep, headerOnlyReceivedCSV, "-nonempty"); code != 1 {
			t.Errorf("%s empty report, -nonempty: exit %d, want 1", name, code)
		}
	}
}

// TestRun_FlaggedRowsAtZeroTotalFailEitherWay: DUP and PHANTOM rows fail a
// zero-total run with and without -nonempty.
func TestRun_FlaggedRowsAtZeroTotalFailEitherWay(t *testing.T) {
	dupRecv := "protocol,source_ip,collector,received\nsyslog,10.42.0.1,c:514,7\n"
	cases := map[string][2]string{
		"dup":     {allZeroReportJSON, dupRecv},
		"phantom": {`{"counters":[]}`, dupRecv},
	}
	for name, in := range cases {
		for _, flags := range [][]string{nil, {"-nonempty"}} {
			if code, _, _ := runFiles(t, in[0], in[1], flags...); code != 1 {
				t.Errorf("%s %v: exit %d, want 1", name, flags, code)
			}
		}
	}
}

// TestRun_NonemptyStderrReason: csv and json carry no NOTE, so a run that
// fails only because -nonempty saw nothing sent says why on stderr. Stdout
// stays byte-stable, and no reason is printed when -nonempty is not the cause.
func TestRun_NonemptyStderrReason(t *testing.T) {
	for _, format := range []string{"json", "csv", "text"} {
		code, out, errOut := runFiles(t, `{"counters":[]}`, headerOnlyReceivedCSV, "-nonempty", "-format", format)
		if code != 1 || !strings.Contains(errOut, "nothing was sent") || !strings.Contains(errOut, "-nonempty") {
			t.Errorf("%s: exit %d, stderr %q; want exit 1 and a reason naming -nonempty", format, code, errOut)
		}
		if format == "json" && out != "[]\n" {
			t.Errorf("json: stdout %q, want %q", out, "[]\n")
		}
	}
	if _, _, errOut := runFiles(t, `{"counters":[]}`, headerOnlyReceivedCSV, "-format", "json"); errOut != "" {
		t.Errorf("default: stderr %q, want empty", errOut)
	}
	dupRecv := "protocol,source_ip,collector,received\nsyslog,10.42.0.1,c:514,7\n"
	if _, _, errOut := runFiles(t, allZeroReportJSON, dupRecv, "-nonempty", "-format", "json"); errOut != "" {
		t.Errorf("flagged DUP row: stderr %q, want empty (the DUP fails the run, not -nonempty)", errOut)
	}
}

// TestRun_DashReadsInjectedStdin: '-' reads the stdin handed to run, not
// os.Stdin. The received count of 100 can only come from that reader.
func TestRun_DashReadsInjectedStdin(t *testing.T) {
	rp := filepath.Join(t.TempDir(), "report")
	report := `{"counters":[{"protocol":"syslog","source_ip":"10.42.0.1","collector":"c:514","sent":100}]}`
	if err := os.WriteFile(rp, []byte(report), 0o600); err != nil {
		t.Fatal(err)
	}
	received := "protocol,source_ip,collector,received\nsyslog,10.42.0.1,c:514,100\n"
	var stdout, stderr bytes.Buffer
	code := run([]string{"-report", rp, "-received", "-", "-format", "csv"}, strings.NewReader(received), &stdout, &stderr)
	if code != 0 || !strings.HasSuffix(stdout.String(), ",100,100,0,0,OK\n") {
		t.Errorf("exit %d, stdout %q, stderr %q; want exit 0 and the row read from stdin", code, stdout.String(), stderr.String())
	}
}

// TestRun_HelpExitsZero: -h prints the usage on stderr and exits 0, while an
// unknown flag exits 2.
func TestRun_HelpExitsZero(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-h"}, strings.NewReader(""), &stdout, &stderr); code != 0 || !strings.Contains(stderr.String(), "-nonempty") {
		t.Errorf("-h: exit %d, stderr %q; want exit 0 and the usage", code, stderr.String())
	}
	if code := run([]string{"-no-such-flag"}, strings.NewReader(""), &stdout, &stderr); code != 2 {
		t.Errorf("unknown flag: exit %d, want 2", code)
	}
}

// TestReconcile_MissingWithZeroSentHasZeroRatio: a MISSING key that sent
// nothing has no baseline, so its loss_ratio is 0 as the LossRatio field
// documents, not 1. The row stays MISSING. A MISSING key that
// sent something still reads total loss.
func TestReconcile_MissingWithZeroSentHasZeroRatio(t *testing.T) {
	key := k("syslog", "10.42.0.1", "c:514")
	for _, nonempty := range []bool{false, true} {
		res := reconcile(map[joinKey]uint64{key: 0}, nil, 0.005, false, nonempty)
		if len(res) != 1 || res[0].Status != statusMissing || res[0].LossRatio != 0 {
			t.Fatalf("nonempty=%v: got %+v, want one MISSING row with loss_ratio 0", nonempty, res)
		}
		const wantCSV = "protocol,source_ip,collector,sent,received,delta,loss_ratio,status\nsyslog,10.42.0.1,c:514,0,0,0,0,MISSING\n"
		if got := renderCSV(res); got != wantCSV {
			t.Errorf("nonempty=%v: CSV\n got %q\nwant %q", nonempty, got, wantCSV)
		}
		js, err := renderJSON(res)
		if err != nil {
			t.Fatalf("nonempty=%v: renderJSON: %v", nonempty, err)
		}
		if !strings.Contains(js, "\"loss_ratio\": 0,") || !strings.Contains(js, "\"status\": \"MISSING\"") {
			t.Errorf("nonempty=%v: JSON lacks loss_ratio 0 on the MISSING row:\n%s", nonempty, js)
		}
		// Check the row's own LOSS% column: the summary line prints a
		// fleet_delta=0.00% that would satisfy a whole-text match.
		txt := renderText(res, 0.005, false, nonempty)
		var rowLoss string
		for _, line := range strings.Split(txt, "\n") {
			if f := strings.Fields(line); len(f) == 8 && f[0] == "syslog" {
				rowLoss = f[6]
			}
		}
		if rowLoss != "0.00%" {
			t.Errorf("nonempty=%v: MISSING row LOSS%% = %q, want 0.00%%:\n%s", nonempty, rowLoss, txt)
		}
	}
	res := reconcile(map[joinKey]uint64{key: 5}, nil, 0.005, false, false)
	if len(res) != 1 || res[0].Status != statusMissing || res[0].LossRatio != 1 {
		t.Errorf("sent 5, no received row: got %+v, want MISSING with loss_ratio 1", res)
	}
}
