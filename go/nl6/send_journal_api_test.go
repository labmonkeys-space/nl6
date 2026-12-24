/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// swapJournal installs a fresh journal for one test and restores the
// package journal afterwards. Tests using it must not run in parallel.
func swapJournal(t *testing.T) *sendJournal {
	t.Helper()
	prev := journal
	journal = newSendJournal(8, time.Now)
	t.Cleanup(func() { journal = prev })
	return journal
}

func postJournal(body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/journal", strings.NewReader(body))
	w := httptest.NewRecorder()
	journalToggleHandler(w, r)
	return w
}

func getJournal(query string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/journal"+query, nil)
	w := httptest.NewRecorder()
	journalGetHandler(w, r)
	return w
}

type journalGetBody struct {
	Data struct {
		Header JournalHeader `json:"header"`
		Rows   []JournalRow  `json:"rows"`
	} `json:"data"`
}

func decodeJournalGet(t *testing.T, w *httptest.ResponseRecorder) journalGetBody {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
	var b journalGetBody
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestJournalToggleStartsAndStops(t *testing.T) {
	swapJournal(t)
	for _, want := range []bool{true, false} {
		body := `{"enabled":false}`
		if want {
			body = `{"enabled":true}`
		}
		w := postJournal(body)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body.String())
		}
		var resp struct {
			Data JournalHeader `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Data.Recording != want || journal.Recording() != want {
			t.Errorf("recording = %v (journal %v), want %v", resp.Data.Recording, journal.Recording(), want)
		}
	}
}

func TestJournalToggleRejectsUnknownField(t *testing.T) {
	swapJournal(t)
	if w := postJournal(`{"enable":true}`); w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

func TestJournalToggleRejectsMissingField(t *testing.T) {
	swapJournal(t)
	w := postJournal(`{}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
	if !strings.Contains(w.Body.String(), "enabled is required") {
		t.Errorf("body %q lacks \"enabled is required\"", w.Body.String())
	}
}

func TestJournalToggleRejectsTrailingObject(t *testing.T) {
	j := swapJournal(t)
	if w := postJournal(`{"enabled":true}{"enabled":false}`); w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
	if j.Recording() {
		t.Error("a rejected request started the journal")
	}
}

func TestJournalGetReturnsRowsSince(t *testing.T) {
	j := swapJournal(t)
	j.Start()
	for i := 0; i < 3; i++ {
		j.Record(JournalRow{Device: "10.0.0.1"})
	}
	b := decodeJournalGet(t, getJournal("?since=1"))
	if len(b.Data.Rows) != 2 || b.Data.Rows[0].Seq != 2 || b.Data.Rows[1].Seq != 3 {
		t.Errorf("rows = %+v, want seq 2,3", b.Data.Rows)
	}
	if b.Data.Header.NextSeq != 4 {
		t.Errorf("next_seq = %d, want 4", b.Data.Header.NextSeq)
	}
}

func TestJournalGetRejectsBadSince(t *testing.T) {
	swapJournal(t)
	for _, q := range []string{"?since=abc", "?since=-1"} {
		if w := getJournal(q); w.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", q, w.Code)
		}
	}
}

func TestJournalGetRejectsBadLimit(t *testing.T) {
	swapJournal(t)
	for _, q := range []string{"?limit=0", "?limit=x"} {
		if w := getJournal(q); w.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", q, w.Code)
		}
	}
}

func TestJournalGetCapsLimit(t *testing.T) {
	j := newSendJournal(journalMaxLimit+5, time.Now)
	prev := journal
	journal = j
	t.Cleanup(func() { journal = prev })
	j.Start()
	for i := 0; i < journalMaxLimit+5; i++ {
		j.Record(JournalRow{})
	}
	b := decodeJournalGet(t, getJournal("?limit=999999"))
	if len(b.Data.Rows) != journalMaxLimit {
		t.Errorf("rows = %d, want %d", len(b.Data.Rows), journalMaxLimit)
	}
}

func TestJournalGetEmptyIsArray(t *testing.T) {
	swapJournal(t)
	w := getJournal("")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"rows":[]`) {
		t.Errorf("body %s lacks \"rows\":[]", w.Body.String())
	}
}

// The start response is the header of the Start itself: a row recorded
// between the start and a later read cannot shift the baseline it gives.
func TestJournalToggleAnswersTheStartHeader(t *testing.T) {
	j := swapJournal(t)
	j.Start()
	recordN(j, 2)
	w := postJournal(`{"enabled":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Success bool          `json:"success"`
		Data    JournalHeader `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Success || resp.Data.StartSeq != 3 || resp.Data.NextSeq != resp.Data.StartSeq {
		t.Fatalf("response = %s, want success with start_seq 3 == next_seq", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"start_seq":3`) {
		t.Fatalf("body %s lacks \"start_seq\":3", w.Body.String())
	}
}
