/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// contractData returns the data member of a fixture pinned by the nl6 tests.
func contractData(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "nl6", "testdata", "e2e-contract", name))
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	return env.Data
}

func generic(t *testing.T, raw []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestClientDecodesContractFixtures is the drift guard: a field the client
// types lack makes the strict decode fail, and a field they drop or reshape
// makes the re-encoded data differ from the fixture.
func TestClientDecodesContractFixtures(t *testing.T) {
	type journalData struct {
		Header JournalHeader `json:"header"`
		Rows   []Row         `json:"rows"`
	}
	type flagsData struct {
		Flags map[string]string `json:"flags"`
	}
	for name, out := range map[string]any{
		"journal.json": &journalData{},
		"flags.json":   &flagsData{},
	} {
		raw := contractData(t, name)
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(out); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		again, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(generic(t, again), generic(t, raw)) {
			t.Errorf("%s: re-encoded data differs\n got: %s\nwant: %s", name, again, raw)
		}
	}
}

// TestClientReadsContractKeys holds the client to read-keys.json, the list of
// keys it reads from the endpoints it decodes in part. Each endpoint answers
// with those keys only, set to values no zero value equals, and the client
// method must return every one of them. A key that nl6 renamed is renamed in
// the list by the nl6 test, and then the client fails here until it follows.
func TestClientReadsContractKeys(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "nl6", "testdata", "e2e-contract", "read-keys.json"))
	if err != nil {
		t.Fatal(err)
	}
	var listed map[string][]string
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	values := map[string]any{
		"version": "v7.7.7", "silent": true, "create_batch_in_progress": true,
		"id": "id-7", "ip": "10.7.7.7", "traps": map[string]any{}, "syslog": map[string]any{}, "yang_push": map[string]any{},
		"created": 7, "requested": 3, "devices_reset": 7, "devices_deferred": 3,
		"participants_armed": 7, "excluded_total": 3, "phase": "phase-7",
	}
	ctx := context.Background()
	// Each check calls the client and reports what it read, by key.
	checks := map[string]struct {
		enveloped, list bool
		read            func(c *Client) (map[string]any, error)
	}{
		"GET /api/v1/version": {read: func(c *Client) (map[string]any, error) {
			v, err := c.Version(ctx)
			return map[string]any{"version": v}, err
		}},
		"GET /api/v1/fidelity": {enveloped: true, read: func(c *Client) (map[string]any, error) {
			v, err := c.Fidelity(ctx)
			return map[string]any{"silent": v}, err
		}},
		"GET /api/v1/status": {enveloped: true, read: func(c *Client) (map[string]any, error) {
			v, err := c.CreateBatchInProgress(ctx)
			return map[string]any{"create_batch_in_progress": v}, err
		}},
		"GET /api/v1/devices": {enveloped: true, list: true, read: func(c *Client) (map[string]any, error) {
			devices, err := c.ListDevices(ctx)
			if err != nil || len(devices) != 1 {
				return nil, fmt.Errorf("devices = %+v, err = %v", devices, err)
			}
			d := devices[0]
			block := func(protocol string) any {
				if d.Exports(protocol) {
					return map[string]any{}
				}
				return nil
			}
			return map[string]any{"id": d.ID, "ip": d.IP, "traps": block("trap"), "syslog": block("syslog"), "yang_push": block("yang-push")}, nil
		}},
		"POST /api/v1/devices": {enveloped: true, read: func(c *Client) (map[string]any, error) {
			// The client returns no value, and names both counts when they
			// differ. Equal counts would pass with neither key read.
			err := c.CreateDevices(ctx, map[string]any{})
			var created, requested int
			if _, scanErr := fmt.Sscanf(fmt.Sprint(err), "POST /api/v1/devices: created %d of %d devices", &created, &requested); scanErr != nil {
				return nil, fmt.Errorf("error = %v, want one that names both counts", err)
			}
			return map[string]any{"created": created, "requested": requested}, nil
		}},
		"POST /api/v1/yangpush/reset": {read: func(c *Client) (map[string]any, error) {
			reset, deferred, err := c.YangPushReset(ctx, "")
			return map[string]any{"devices_reset": reset, "devices_deferred": deferred}, err
		}},
		"POST /api/v1/scenarios": {read: func(c *Client) (map[string]any, error) {
			id, err := c.SubmitScenario(ctx, map[string]any{})
			return map[string]any{"id": id}, err
		}},
		"POST /api/v1/scenarios/{id}/arm": {read: func(c *Client) (map[string]any, error) {
			armed, excluded, err := c.ArmScenario(ctx, "s")
			return map[string]any{"participants_armed": armed, "excluded_total": excluded}, err
		}},
		"GET /api/v1/scenarios/{id}": {read: func(c *Client) (map[string]any, error) {
			phase, err := c.ScenarioStatus(ctx, "s")
			return map[string]any{"phase": phase}, err
		}},
	}
	for endpoint := range checks {
		if _, ok := listed[endpoint]; !ok {
			t.Errorf("read-keys.json does not list %s", endpoint)
		}
	}
	for endpoint, keys := range listed {
		check, ok := checks[endpoint]
		if !ok {
			t.Errorf("read-keys.json lists %s, which this test does not check", endpoint)
			continue
		}
		want := map[string]any{}
		for _, k := range keys {
			v, known := values[k]
			if !known {
				t.Fatalf("%s: no test value for the key %q", endpoint, k)
			}
			want[k] = v
		}
		var answer any = want
		if check.list {
			answer = []any{want}
		}
		if check.enveloped {
			answer = map[string]any{"success": true, "message": "Success", "data": answer}
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(answer)
		}))
		got, err := check.read(NewClient(srv.URL))
		srv.Close()
		if err != nil {
			t.Errorf("%s: %v", endpoint, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the client read %v from an answer of %v", endpoint, got, want)
		}
	}
}

// journalServer serves total rows, at most pageCap per read whatever limit
// the client asks for, as nl6 caps a read at its own maximum.
func journalServer(t *testing.T, total, pageCap int, requests *int) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*requests++
		since, _ := strconv.Atoi(r.URL.Query().Get("since"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit == 0 || limit > pageCap {
			limit = pageCap
		}
		var rows []Row
		for seq := since + 1; seq <= total && len(rows) < limit; seq++ {
			rows = append(rows, Row{Seq: uint64(seq)})
		}
		json.NewEncoder(w).Encode(map[string]any{"success": true, "message": "Success", "data": map[string]any{
			"header": JournalHeader{NextSeq: uint64(total) + 1},
			"rows":   rows,
		}})
	}))
	t.Cleanup(srv.Close)
	return NewClient(srv.URL)
}

func TestClientJournalSincePages(t *testing.T) {
	var requests int
	c := journalServer(t, 25000, 10000, &requests)
	header, rows, err := c.JournalSince(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 25000 || requests != 3 {
		t.Fatalf("got %d rows in %d requests, want 25000 in 3", len(rows), requests)
	}
	for i, r := range rows {
		if r.Seq != uint64(i+1) {
			t.Fatalf("row %d has seq %d", i, r.Seq)
		}
	}
	if header.NextSeq != 25001 {
		t.Errorf("header next_seq = %d, want 25001", header.NextSeq)
	}
}

// A server whose page cap is below what the client asks for still gives
// every row: paging ends on the header, not on a short page.
func TestClientJournalSinceSmallerServerCap(t *testing.T) {
	var requests int
	c := journalServer(t, 25000, 4000, &requests)
	_, rows, err := c.JournalSince(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 25000 || requests != 7 {
		t.Fatalf("got %d rows in %d requests, want 25000 in 7", len(rows), requests)
	}
}

func TestClientErrorCarriesMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprint(w, `{"success":false,"message":"simulator manager not started"}`)
	}))
	defer srv.Close()
	_, err := NewClient(srv.URL).Flags(context.Background())
	if err == nil || !strings.Contains(err.Error(), "/api/v1/flags") || !strings.Contains(err.Error(), "simulator manager not started") {
		t.Fatalf("error = %v, want the path and the message", err)
	}
}

// nl6 can refuse inside a 200 answer. The envelope says so, and the client
// must not read the missing data as a zero value.
func TestClientRefusalInsideA200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"success":false,"message":"fidelity is not available"}`)
	}))
	defer srv.Close()
	_, err := NewClient(srv.URL).Fidelity(context.Background())
	if err == nil || err.Error() != "GET /api/v1/fidelity: fidelity is not available" {
		t.Fatalf("error = %v", err)
	}
}

func TestClientNonJSONError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprint(w, "<html>Bad Gateway</html>")
	}))
	defer srv.Close()
	_, err := NewClient(srv.URL).Snapshot(context.Background())
	if err == nil || !strings.Contains(err.Error(), "502") || !strings.Contains(err.Error(), "/api/v1/snapshot") {
		t.Fatalf("error = %v, want the status and the path", err)
	}
}

// TestClientSnapshotReturnsFixtureData serves the pinned snapshot fixture and
// requires Snapshot to hand back its data member untouched, since the runner
// copies it into expected.json.
func TestClientSnapshotReturnsFixtureData(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "nl6", "testdata", "e2e-contract", "snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(raw)
	}))
	defer srv.Close()
	got, err := NewClient(srv.URL).Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := contractData(t, "snapshot.json"); !bytes.Equal(got, want) {
		t.Errorf("Snapshot data differs from the fixture's data member")
	}
}
