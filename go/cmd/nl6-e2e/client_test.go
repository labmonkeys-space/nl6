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
