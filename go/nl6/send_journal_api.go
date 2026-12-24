/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/json"
	"net/http"
	"strconv"
)

// journalMaxLimit is the most rows one GET /api/v1/journal returns, and the
// default when limit is omitted.
const journalMaxLimit = 10_000

// journalToggleHandler implements POST /api/v1/journal. The body is
// {"enabled": true|false}: true clears the rows and starts recording, false
// stops recording and keeps the rows readable. It answers the header the
// switch itself left, so a client takes its baseline from it without a race.
func journalToggleHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// A pointer so a missing key is told from false.
		Enabled *bool `json:"enabled"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		sendErrorResponse(w, "Invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if dec.More() {
		sendErrorResponse(w, "Invalid JSON: unexpected content after the request object",
			http.StatusBadRequest)
		return
	}
	if req.Enabled == nil {
		sendErrorResponse(w, "enabled is required", http.StatusBadRequest)
		return
	}
	if *req.Enabled {
		sendDataResponse(w, journal.Start())
	} else {
		sendDataResponse(w, journal.Stop())
	}
}

// journalGetHandler implements GET /api/v1/journal?since=<seq>&limit=<n>.
// It answers the rows with seq greater than since (default 0), oldest first,
// at most limit of them (default and cap 10000), with the journal header.
func journalGetHandler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var since uint64
	if s := q.Get("since"); s != "" {
		v, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			sendErrorResponse(w, "since must be a non-negative integer", http.StatusBadRequest)
			return
		}
		since = v
	}
	limit := journalMaxLimit
	if s := q.Get("limit"); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil || v < 1 {
			sendErrorResponse(w, "limit must be a positive integer", http.StatusBadRequest)
			return
		}
		limit = min(v, journalMaxLimit)
	}
	rows, header := journal.Rows(since, limit)
	sendDataResponse(w, struct {
		Header JournalHeader `json:"header"`
		Rows   []JournalRow  `json:"rows"`
	}{header, rows})
}
