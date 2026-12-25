/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeJournal is an nl6 journal endpoint the test appends rows to. Rows get
// consecutive seqs from startSeq, as the real journal assigns them. Like nl6
// it records only between a start and a stop, and a stop keeps the rows.
type fakeJournal struct {
	mu        sync.Mutex
	startSeq  uint64
	recording bool
	dropped   uint64
	// dropAfterGets makes the journal report dropped rows once it has answered
	// this many reads; 0 means never.
	dropAfterGets int
	gets          int
	rows          []Row
}

func newFakeJournal(t *testing.T, startSeq uint64) (*fakeJournal, *Client) {
	t.Helper()
	f := &fakeJournal{startSeq: startSeq}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, NewClient(srv.URL)
}

func (f *fakeJournal) add(rows ...Row) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.recording {
		return
	}
	for _, r := range rows {
		r.Seq = f.startSeq + uint64(len(f.rows))
		f.rows = append(f.rows, r)
	}
}

func (f *fakeJournal) restart(startSeq uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startSeq = startSeq
	f.rows = nil
}

// stop stops recording, as POST /api/v1/journal {"enabled": false} from
// another client does.
func (f *fakeJournal) stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recording = false
}

func (f *fakeJournal) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodGet {
		f.gets++
		if f.dropAfterGets > 0 && f.gets > f.dropAfterGets {
			f.dropped = 4
		}
	} else {
		var req struct {
			Enabled bool `json:"enabled"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.recording = req.Enabled
	}
	h := JournalHeader{
		Recording: f.recording, StartSeq: f.startSeq, Capacity: 100000, FirstSeq: f.startSeq,
		NextSeq: f.startSeq + uint64(len(f.rows)), DroppedRows: f.dropped,
	}
	data := map[string]any{"header": h}
	if r.Method == http.MethodGet {
		since, _ := strconv.ParseUint(r.URL.Query().Get("since"), 10, 64)
		limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
		if err != nil || limit > 10000 {
			limit = 10000 // the default and the cap of nl6
		}
		out := []Row{}
		for _, row := range f.rows {
			if row.Seq > since && len(out) < limit {
				out = append(out, row)
			}
		}
		data["rows"] = out
	} else {
		data = map[string]any{"recording": h.Recording, "start_seq": h.StartSeq, "next_seq": h.NextSeq}
	}
	json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data})
}

func trapRow(device string) Row {
	return Row{Device: device, Protocol: "trap", Outcome: "sent", ID: RowID{Entry: "linkDown"}}
}

func yangRow(device string) Row {
	return Row{Device: device, Protocol: "yang-push", Cause: "periodic", Outcome: "sent", ID: RowID{Kind: "push-update"}}
}

// subRow is a push-update of one subscription.
func subRow(id uint32) Row {
	r := yangRow("10.0.0.1")
	r.ID.SubscriptionID = &id
	return r
}

func newView(t *testing.T, f *fakeJournal, c *Client) *journalView {
	t.Helper()
	j, err := openJournal(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	j.poll = 5 * time.Millisecond
	return j
}

func TestMatch(t *testing.T) {
	failed := trapRow("10.0.0.1")
	failed.Outcome = "send-failed"
	tests := []struct {
		name string
		m    Match
		r    Row
		want bool
	}{
		{"protocol mismatch", Match{Protocol: "syslog"}, trapRow("10.0.0.1"), false},
		{"protocol match", Match{Protocol: "trap"}, trapRow("10.0.0.1"), true},
		{"kind match", Match{Protocol: "yang-push", Kind: "push-update"}, yangRow("10.0.0.1"), true},
		{"kind mismatch", Match{Protocol: "yang-push", Kind: "push-change-update"}, yangRow("10.0.0.1"), false},
		{"entry match", Match{Protocol: "trap", Entry: "linkDown"}, trapRow("10.0.0.1"), true},
		{"entry mismatch", Match{Protocol: "trap", Entry: "linkUp"}, trapRow("10.0.0.1"), false},
		{"subscription match", Match{Protocol: "yang-push", SubscriptionID: u32(8)}, subRow(8), true},
		{"subscription mismatch", Match{Protocol: "yang-push", SubscriptionID: u32(8)}, subRow(6), false},
		{"subscription wanted, row has none", Match{Protocol: "yang-push", SubscriptionID: u32(8)}, yangRow("10.0.0.1"), false},
		{"device match", Match{Protocol: "trap", Device: "10.0.0.1"}, trapRow("10.0.0.1"), true},
		{"device mismatch", Match{Protocol: "trap", Device: "10.0.0.2"}, trapRow("10.0.0.1"), false},
		{"send-failed without attempted", Match{Protocol: "trap"}, failed, false},
		{"send-failed with attempted", Match{Protocol: "trap", Attempted: true}, failed, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.m.matches(tt.r); got != tt.want {
				t.Fatalf("matches = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestWaitCountsFromTheMark(t *testing.T) {
	f, c := newFakeJournal(t, 50)
	j := newView(t, f, c)
	ctx := context.Background()
	f.add(trapRow("10.0.0.1"), trapRow("10.0.0.1"))
	if err := j.Mark(ctx); err != nil {
		t.Fatal(err)
	}
	f.add(trapRow("10.0.0.1"))
	one := Match{Protocol: "trap", Count: 1}
	for i := 0; i < 2; i++ {
		if err := j.Wait(ctx, one, nil, time.Second); err != nil {
			t.Fatalf("wait %d: %v", i+1, err)
		}
	}
	err := j.Wait(ctx, Match{Protocol: "trap", Count: 2}, nil, 30*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "saw 1 of 2") {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitsAfterOneActionShareTheMark(t *testing.T) {
	f, c := newFakeJournal(t, 1)
	j := newView(t, f, c)
	ctx := context.Background()
	if err := j.Mark(ctx); err != nil {
		t.Fatal(err)
	}
	f.add(trapRow("10.0.0.1"), Row{Device: "10.0.0.1", Protocol: "syslog", Outcome: "sent"})
	for _, proto := range []string{"trap", "syslog"} {
		if err := j.Wait(ctx, Match{Protocol: proto, Count: 1}, nil, time.Second); err != nil {
			t.Fatalf("%s: %v", proto, err)
		}
	}
}

func TestWaitTimeoutKeepsIntegrityError(t *testing.T) {
	f, c := newFakeJournal(t, 1)
	j := newView(t, f, c)
	f.dropAfterGets = 1 // the read for the timeout message is the second
	err := j.Wait(context.Background(), Match{Protocol: "trap", Count: 1}, nil, 0)
	if !errors.Is(err, errJournalDropped) {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitFirstReadsFromStartSeqMinusOne(t *testing.T) {
	f, c := newFakeJournal(t, 7)
	j := newView(t, f, c)
	f.add(trapRow("10.0.0.1"))
	if err := j.Wait(context.Background(), Match{Protocol: "trap", Count: 1}, nil, time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestWaitEachDevice(t *testing.T) {
	f, c := newFakeJournal(t, 1)
	j := newView(t, f, c)
	ctx := context.Background()
	exporters := []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}
	m := Match{Protocol: "yang-push", Count: 1, EachDevice: true}
	f.add(yangRow("10.0.0.1"), yangRow("10.0.0.2"))
	err := j.Wait(ctx, m, exporters, 50*time.Millisecond)
	if err == nil {
		t.Fatal("wait passed with a device silent")
	}
	if !strings.Contains(err.Error(), "10.0.0.3") || strings.Contains(err.Error(), "device 10.0.0.1") {
		t.Fatalf("error should name only the missing device: %v", err)
	}
	f.add(yangRow("10.0.0.3"))
	if err := j.Wait(ctx, m, exporters, time.Second); err != nil {
		t.Fatalf("second wait: %v", err)
	}
}

func TestWaitEachDeviceNoExporters(t *testing.T) {
	f, c := newFakeJournal(t, 1)
	j := newView(t, f, c)
	start := time.Now()
	err := j.Wait(context.Background(), Match{Protocol: "yang-push", Count: 1, EachDevice: true}, nil, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "no device exports yang-push") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("did not fail at once")
	}
}

func TestWaitAcrossPages(t *testing.T) {
	f, c := newFakeJournal(t, 1)
	j := newView(t, f, c)
	rows := make([]Row, 12000)
	for i := range rows {
		rows[i] = trapRow("10.0.0.1")
	}
	f.add(rows...)
	if err := j.Wait(context.Background(), Match{Protocol: "trap", Count: 12000}, nil, 5*time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestWaitTimeoutMessage(t *testing.T) {
	f, c := newFakeJournal(t, 1)
	j := newView(t, f, c)
	f.add(trapRow("10.0.0.1"))
	for i := 0; i < 6; i++ {
		f.add(Row{Device: "10.0.0.9", Protocol: "syslog", Outcome: "sent", ID: RowID{Entry: "other" + strconv.Itoa(i)}})
	}
	err := j.Wait(context.Background(), Match{Protocol: "trap", Entry: "linkDown", Count: 3}, nil, 30*time.Millisecond)
	if err == nil {
		t.Fatal("expected a timeout")
	}
	msg := err.Error()
	for _, want := range []string{"trap", "linkDown", "saw 1 of 3", "other5", "other1"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "other0") {
		t.Errorf("message holds more than the last five rows:\n%s", msg)
	}
	if got := strings.Count(msg, "seq="); got != 5 {
		t.Errorf("want 5 row lines, got %d:\n%s", got, msg)
	}
}

func TestWaitJournalRestarted(t *testing.T) {
	f, c := newFakeJournal(t, 1)
	j := newView(t, f, c)
	go func() {
		time.Sleep(20 * time.Millisecond)
		f.restart(500)
	}()
	err := j.Wait(context.Background(), Match{Protocol: "trap", Count: 1}, nil, 5*time.Second)
	if !errors.Is(err, errJournalRestarted) {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitJournalStopped(t *testing.T) {
	f, c := newFakeJournal(t, 1)
	j := newView(t, f, c)
	go func() {
		time.Sleep(20 * time.Millisecond)
		f.stop()
	}()
	err := j.Wait(context.Background(), Match{Protocol: "trap", Count: 1}, nil, 5*time.Second)
	if !errors.Is(err, errJournalStopped) {
		t.Fatalf("err = %v", err)
	}
	if _, err := j.All(context.Background()); !errors.Is(err, errJournalStopped) {
		t.Fatalf("All must apply the same rule: %v", err)
	}
}

func TestWaitJournalDropped(t *testing.T) {
	f, c := newFakeJournal(t, 1)
	j := newView(t, f, c)
	f.mu.Lock()
	f.dropped = 4
	f.mu.Unlock()
	err := j.Wait(context.Background(), Match{Protocol: "trap", Count: 1}, nil, 5*time.Second)
	if !errors.Is(err, errJournalDropped) ||
		!strings.Contains(err.Error(), "the journal dropped rows: 4 rows were overwritten; the journal keeps 100000 rows and the run recorded more") {
		t.Fatalf("err = %v", err)
	}
	if _, err := j.All(context.Background()); !errors.Is(err, errJournalDropped) {
		t.Fatalf("All must apply the same rule: %v", err)
	}
}

func TestWaitStopsOnCancel(t *testing.T) {
	f, c := newFakeJournal(t, 1)
	j := newView(t, f, c)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	err := j.Wait(ctx, Match{Protocol: "trap", Count: 1}, nil, 5*time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

// A wait on one subscription that times out shows the subscription of the
// rows it lists, so the reader sees why they did not count.
func TestWaitTimeoutMessageNamesSubscription(t *testing.T) {
	f, c := newFakeJournal(t, 1)
	j := newView(t, f, c)
	f.add(subRow(6), yangRow("10.0.0.1"))
	err := j.Wait(context.Background(), Match{Protocol: "yang-push", SubscriptionID: u32(8)}, nil, 30*time.Millisecond)
	if err == nil {
		t.Fatal("expected a timeout")
	}
	msg := err.Error()
	if !strings.Contains(msg, `kind="push-update" subscription_id=6 outcome=sent`) {
		t.Errorf("the row of subscription 6 does not name it:\n%s", msg)
	}
	if !strings.Contains(msg, `kind="push-update" outcome=sent`) {
		t.Errorf("the row without a subscription is not printed as before:\n%s", msg)
	}
}

// With each_device every exporter must reach the count, not one row each.
func TestWaitEachDeviceCount(t *testing.T) {
	f, c := newFakeJournal(t, 1)
	j := newView(t, f, c)
	exporters := []string{"10.0.0.1", "10.0.0.2"}
	m := Match{Protocol: "yang-push", Count: 3, EachDevice: true}
	f.add(yangRow("10.0.0.1"), yangRow("10.0.0.1"), yangRow("10.0.0.1"), yangRow("10.0.0.2"), yangRow("10.0.0.2"))
	err := j.Wait(context.Background(), m, exporters, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "device 10.0.0.2: saw 2 of 3") || strings.Contains(err.Error(), "device 10.0.0.1") {
		t.Fatalf("err = %v, want only device 10.0.0.2 short by one", err)
	}
	f.add(yangRow("10.0.0.2"))
	if err := j.Wait(context.Background(), m, exporters, time.Second); err != nil {
		t.Fatalf("with three rows each: %v", err)
	}
}
