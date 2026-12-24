/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/json"
	"math"
	"sync"
	"testing"
	"time"
)

func fixedJournalClock() time.Time {
	return time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
}

func testJournal() *sendJournal { return newSendJournal(4, fixedJournalClock) }

func journalSeqs(rows []JournalRow) []uint64 {
	out := make([]uint64, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Seq)
	}
	return out
}

func requireSeqs(t *testing.T, rows []JournalRow, want ...uint64) {
	t.Helper()
	got := journalSeqs(rows)
	if len(got) != len(want) {
		t.Fatalf("seqs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("seqs = %v, want %v", got, want)
		}
	}
}

func recordN(j *sendJournal, n int) {
	for i := 0; i < n; i++ {
		j.Record(JournalRow{Device: "10.42.0.1"})
	}
}

func TestJournalOffRecordsNothing(t *testing.T) {
	j := testJournal()
	recordN(j, 3)
	rows, h := j.Rows(0, 10)
	if len(rows) != 0 || h.NextSeq != 1 || h.Recording {
		t.Fatalf("rows=%d header=%+v", len(rows), h)
	}
}

func TestJournalStampsSeqAndTime(t *testing.T) {
	j := testJournal()
	j.Start()
	recordN(j, 3)
	rows, _ := j.Rows(0, 10)
	requireSeqs(t, rows, 1, 2, 3)
	for _, r := range rows {
		if r.Time != "2026-12-23T10:00:00.000Z" {
			t.Fatalf("time = %q", r.Time)
		}
	}
}

func TestJournalRowsSince(t *testing.T) {
	j := testJournal()
	j.Start()
	recordN(j, 3)
	rows, _ := j.Rows(2, 10)
	requireSeqs(t, rows, 3)
}

func TestJournalRowsLimit(t *testing.T) {
	j := testJournal()
	j.Start()
	recordN(j, 3)
	rows, _ := j.Rows(0, 2)
	requireSeqs(t, rows, 1, 2)
}

func TestJournalOverflowDropsOldest(t *testing.T) {
	j := testJournal()
	j.Start()
	recordN(j, 6)
	rows, h := j.Rows(0, 10)
	requireSeqs(t, rows, 3, 4, 5, 6)
	if h.DroppedRows != 2 || h.FirstSeq != 3 || h.NextSeq != 7 || h.Capacity != 4 || !h.Recording {
		t.Fatalf("header = %+v", h)
	}
}

func TestJournalSinceOlderThanRing(t *testing.T) {
	j := testJournal()
	j.Start()
	recordN(j, 6)
	rows, _ := j.Rows(1, 10)
	requireSeqs(t, rows, 3, 4, 5, 6)
}

func TestJournalSinceBeyondNewest(t *testing.T) {
	j := testJournal()
	j.Start()
	recordN(j, 3)
	for _, since := range []uint64{3, 4, math.MaxUint64} {
		rows, _ := j.Rows(since, 10)
		if rows == nil || len(rows) != 0 {
			t.Fatalf("since %d: rows = %v", since, rows)
		}
	}
}

func TestJournalRestartClearsButSeqRises(t *testing.T) {
	j := testJournal()
	j.Start()
	recordN(j, 2)
	j.Start()
	recordN(j, 1)
	rows, h := j.Rows(0, 10)
	requireSeqs(t, rows, 3)
	if h.DroppedRows != 0 {
		t.Fatalf("dropped = %d", h.DroppedRows)
	}
}

func TestJournalStopKeepsRows(t *testing.T) {
	j := testJournal()
	j.Start()
	recordN(j, 2)
	j.Stop()
	recordN(j, 1)
	rows, h := j.Rows(0, 10)
	requireSeqs(t, rows, 1, 2)
	if h.Recording || j.Recording() {
		t.Fatal("still recording after Stop")
	}
}

func TestJournalRowsNeverNil(t *testing.T) {
	j := testJournal()
	rows, _ := j.Rows(0, 10)
	b, err := json.Marshal(rows)
	if err != nil || string(b) != "[]" {
		t.Fatalf("got %s, %v", b, err)
	}
}

func TestJournalCauseFor(t *testing.T) {
	cases := map[fireSource]string{
		sourceBackground:  "background",
		sourceStateDriven: "state-change",
		sourceOnDemand:    "on-demand",
	}
	for src, want := range cases {
		got, ok := journalCauseFor(src)
		if !ok || got != want {
			t.Fatalf("source %d: got %q ok=%v, want %q", src, got, ok, want)
		}
	}
	if _, ok := journalCauseFor(sourceScenario); ok {
		t.Fatal("sourceScenario must not be journaled")
	}
}

func TestIfMIBStatusLabel(t *testing.T) {
	cases := map[uint8]string{0: "", 1: "up", 2: "down", 3: "testing", 4: "unknown", 5: "dormant", 6: "notPresent", 7: "lowerLayerDown", 8: ""}
	for v, want := range cases {
		if got := ifMIBStatusLabel(v); got != want {
			t.Fatalf("%d: got %q, want %q", v, got, want)
		}
	}
}

func checkUniqueSeqs(t *testing.T, j *sendJournal) {
	t.Helper()
	rows, _ := j.Rows(0, 100)
	seen := map[uint64]bool{}
	for _, r := range rows {
		if seen[r.Seq] {
			t.Errorf("duplicate seq %d", r.Seq)
		}
		seen[r.Seq] = true
	}
}

func TestJournalConcurrentRecordAndStart(t *testing.T) {
	j := newSendJournal(64, fixedJournalClock)
	j.Start()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				j.Record(JournalRow{Device: "10.42.0.1"})
			}
		}()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			j.Start()
			checkUniqueSeqs(t, j)
			j.Stop()
			checkUniqueSeqs(t, j)
			j.Start()
		}
	}()
	wg.Wait()
	<-done
	j.Start()
	recordN(j, 10)
	rows, _ := j.Rows(0, 100)
	seen := map[uint64]bool{}
	for _, r := range rows {
		if seen[r.Seq] {
			t.Fatalf("duplicate seq %d", r.Seq)
		}
		seen[r.Seq] = true
	}
}

func BenchmarkJournalOff(b *testing.B) {
	j := testJournal()
	row := JournalRow{Device: "10.42.0.1"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if j.Recording() {
			j.Record(row)
		}
	}
}

// start_seq marks a run: it is the seq the run's first row gets, so a reader
// sees another client's restart as a changed start_seq.
func TestJournalStartSeqMarksEachRun(t *testing.T) {
	j := testJournal()
	if h := j.Header(); h.StartSeq != 0 || h.StartedAt != "" {
		t.Fatalf("before the first Start: start_seq %d, started_at %q, want 0 and none", h.StartSeq, h.StartedAt)
	}
	first := j.Start()
	if first.StartSeq != 1 || first.NextSeq != first.StartSeq || !first.Recording {
		t.Fatalf("first Start header = %+v, want start_seq 1 == next_seq, recording", first)
	}
	recordN(j, 2)
	second := j.Start()
	if second.StartSeq != 3 || second.NextSeq != second.StartSeq {
		t.Fatalf("second Start header = %+v, want start_seq 3 == next_seq", second)
	}
	recordN(j, 1)
	rows, h := j.Rows(0, 10)
	requireSeqs(t, rows, 3)
	if h.StartSeq != 3 || h != j.Header() {
		t.Fatalf("Rows header = %+v, Header() = %+v, want start_seq 3 in both", h, j.Header())
	}
	if want := "2026-12-23T10:00:00.000Z"; h.StartedAt != want {
		t.Fatalf("started_at = %q, want %q (milliseconds, as a row's time)", h.StartedAt, want)
	}
	stopped := j.Stop()
	if stopped.Recording || stopped.StartSeq != 3 || stopped.NextSeq != 4 {
		t.Fatalf("Stop header = %+v, want not recording, start_seq 3, next_seq 4", stopped)
	}
}
