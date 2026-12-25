/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

// The nl6-e2e runner decodes the journal, snapshot and flags endpoints into
// its own types. These fixtures are the bytes of those three responses from a
// real fleet, with the volatile fields fixed, so the runner's drift test
// fails when a field changes here. Regenerate them with
//
//	go test ./nl6/ -run TestE2EContractFixtures -update-e2e-contract

var updateE2EContract = flag.Bool("update-e2e-contract", false, "rewrite testdata/e2e-contract")

const contractTime = "2026-01-01T00:00:00.000Z"

// TestE2EContractFixtures drives one interface down on the journal fleet and
// compares the three read endpoints with testdata/e2e-contract.
func TestE2EContractFixtures(t *testing.T) {
	const idx = 3
	fleet := newJournalE2EFleet(t, idx)
	if w := postJournal(`{"enabled": true}`); w.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/journal = %d: %s", w.Code, w.Body.String())
	}
	if _, err := fleet.mgr.mutateInterfaceState(fleet.ip, idx, true, OperDown, 0); err != nil {
		t.Fatalf("mutateInterfaceState: %v", err)
	}
	// The change sends trap, syslog and push-change-update; the periodic
	// push-update proves the run loop is done with the change.
	pollJournal(t, "", 3)
	fleet.fc.Advance(ypFirstTick)
	if rows := pollJournal(t, "", 4); len(rows) != 4 {
		t.Fatalf("journal holds %d rows, want 4", len(rows))
	}

	// The real flag set holds no reported flag in a test binary, so serve a
	// populated one: the fixture then pins real key and value shapes.
	fs := flag.NewFlagSet("contract", flag.ContinueOnError)
	fs.Int("port", 8080, "")
	fs.String("trap-collector", "", "")
	fs.Bool("fidelity", false, "")
	fs.Duration("trap-interval", 30*time.Second, "")
	fs.String("trap-community", "secret", "") // a secret flag must stay out
	prevFlags := flag.CommandLine
	flag.CommandLine = fs
	t.Cleanup(func() { flag.CommandLine = prevFlags })

	journalW := getJournal("")
	snapW := httptest.NewRecorder()
	fleetSnapshotHandler(snapW, httptest.NewRequest(http.MethodGet, "/api/v1/snapshot", nil))
	flagsW := httptest.NewRecorder()
	startupFlagsHandler(flagsW, httptest.NewRequest(http.MethodGet, "/api/v1/flags", nil))

	fixtures := map[string][]byte{
		"journal.json":  normaliseContract(t, journalW, true),
		"snapshot.json": normaliseContract(t, snapW, false),
		"flags.json":    normaliseContract(t, flagsW, false),
	}
	dir := filepath.Join("testdata", "e2e-contract")
	for name, got := range fixtures {
		path := filepath.Join(dir, name)
		if *updateE2EContract {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%v (run with -update-e2e-contract)", err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from the endpoint output; run with -update-e2e-contract and review the diff\n got: %s\nwant: %s", name, got, want)
		}
	}
}

// TestE2EContractReadKeys pins the endpoints the runner decodes only a few
// fields of. testdata/e2e-contract/read-keys.json lists, for each of them,
// the keys the runner reads, and every key must be in what nl6 answers. The
// runner's own test holds its client to the same list, so a renamed field
// fails here first and in the runner once the list follows.
//
// The answers come from the handlers where a test can call them. The status,
// the device list and the create and reset answers are the value the handler
// encodes, with the optional members set: a test manager cannot report a
// status, and creating a device needs a TUN interface.
func TestE2EContractReadKeys(t *testing.T) {
	router := scenarioAPIManager(t, 1)
	get := func(method, path, body string) []byte {
		w := doReq(t, router, method, path, body)
		if w.Code/100 != 2 {
			t.Fatalf("%s %s = %d: %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	// data unwraps the {"success","message","data"} envelope.
	data := func(body []byte) []byte {
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(body, &env); err != nil || env.Data == nil {
			t.Fatalf("no envelope with data in %s (%v)", body, err)
		}
		return env.Data
	}
	encode := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	submitted := get(http.MethodPost, "/api/v1/scenarios", validScenarioBody)
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(submitted, &created); err != nil || created.ID == "" {
		t.Fatalf("POST /api/v1/scenarios: the answer has no \"id\", which the nl6-e2e runner reads: %s", submitted)
	}
	scenario := created.ID
	answers := map[string][]byte{
		"GET /api/v1/version":  get(http.MethodGet, "/api/v1/version", ""),
		"GET /api/v1/fidelity": data(get(http.MethodGet, "/api/v1/fidelity", "")),
		"GET /api/v1/status":   encode(ManagerStatus{}),
		"GET /api/v1/devices": encode(DeviceInfo{
			Traps: &DeviceTrapConfig{}, Syslog: &DeviceSyslogConfig{}, YangPush: &DeviceYangPushConfig{},
		}),
		"POST /api/v1/devices":            encode(CreateDevicesResult{}),
		"POST /api/v1/yangpush/reset":     encode(YangPushResetResult{}),
		"POST /api/v1/scenarios":          submitted,
		"POST /api/v1/scenarios/{id}/arm": get(http.MethodPost, "/api/v1/scenarios/"+scenario+"/arm", ""),
		"GET /api/v1/scenarios/{id}":      get(http.MethodGet, "/api/v1/scenarios/"+scenario, ""),
	}

	raw, err := os.ReadFile(filepath.Join("testdata", "e2e-contract", "read-keys.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string][]string
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	for endpoint := range answers {
		if _, listed := want[endpoint]; !listed {
			t.Errorf("read-keys.json does not list %s", endpoint)
		}
	}
	for endpoint, keys := range want {
		body, ok := answers[endpoint]
		if !ok {
			t.Errorf("read-keys.json lists %s, which this test has no answer for", endpoint)
			continue
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(body, &got); err != nil {
			t.Errorf("%s: the answer is not an object: %s", endpoint, body)
			continue
		}
		for _, k := range keys {
			if _, ok := got[k]; !ok {
				t.Errorf("%s: the answer has no %q, which the nl6-e2e runner reads: %s", endpoint, k, body)
			}
		}
	}
}

// normaliseContract returns the pretty-printed response body with time
// fields fixed, sequence numbers and message IDs rebased so the first is 1,
// and collector ports set to 0. journal selects the journal's rebasing.
func normaliseContract(t *testing.T, w *httptest.ResponseRecorder, journal bool) []byte {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var env map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	data, ok := env["data"].(map[string]any)
	if !ok {
		t.Fatalf("response has no data object: %s", w.Body.String())
	}
	if _, ok := data["taken_at"]; ok {
		data["taken_at"] = contractTime
	}
	if journal {
		normaliseJournal(t, data)
	}
	out, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(out, '\n')
}

// normaliseJournal fixes the volatile fields of a journal body. The trap and
// syslog rows come from the notify call and the YANG-Push row from the
// exporter's own goroutine, so their relative seq varies from run to run.
// Rows are therefore ordered by (protocol, kind) and renumbered from 1: the
// fixture pins every row's content, not the race between exporters.
func normaliseJournal(t *testing.T, data map[string]any) {
	t.Helper()
	header, ok := data["header"].(map[string]any)
	rowsAny, ok2 := data["rows"].([]any)
	if !ok || !ok2 || len(rowsAny) == 0 {
		t.Fatalf("journal data has no header or rows: %v", data)
	}
	rows := make([]map[string]any, len(rowsAny))
	for i, r := range rowsAny {
		row, ok := r.(map[string]any)
		if !ok {
			t.Fatalf("row %d is not an object", i)
		}
		rows[i] = row
	}
	sortKey := func(r map[string]any) string {
		id, _ := r["id"].(map[string]any)
		kind, _ := id["kind"].(string)
		proto, _ := r["protocol"].(string)
		return proto + "/" + kind
	}
	sort.SliceStable(rows, func(i, j int) bool { return sortKey(rows[i]) < sortKey(rows[j]) })

	// message_id is a per-device counter: rebase to the lowest one seen.
	var msgBase float64
	seen := false
	for _, row := range rows {
		id, _ := row["id"].(map[string]any)
		if m, ok := id["message_id"].(float64); ok && (!seen || m-1 < msgBase) {
			msgBase, seen = m-1, true
		}
	}
	seqBase := header["start_seq"].(float64) - 1
	for _, k := range []string{"start_seq", "first_seq", "next_seq"} {
		header[k] = header[k].(float64) - seqBase
	}
	header["started_at"] = contractTime
	out := make([]any, len(rows))
	for i, row := range rows {
		row["time"] = contractTime
		row["seq"] = float64(i + 1)
		host, _, err := net.SplitHostPort(row["collector"].(string))
		if err != nil {
			t.Fatalf("collector %v: %v", row["collector"], err)
		}
		row["collector"] = net.JoinHostPort(host, "0")
		if id, _ := row["id"].(map[string]any); id != nil {
			if m, ok := id["message_id"].(float64); ok {
				id["message_id"] = m - msgBase
			}
		}
		out[i] = row
	}
	data["rows"] = out
}
