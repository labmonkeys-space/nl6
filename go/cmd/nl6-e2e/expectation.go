/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
)

// expectedSchemaVersion is the version of the expected file's format. It is
// the schema_version member and matches expected.schema.json.
const expectedSchemaVersion = "1.0.0"

// expectedSchema is the JSON Schema of the expected file, printed by
// "nl6-e2e schema".
//
//go:embed expected.schema.json
var expectedSchema []byte

// Expected is the expected file: what a correct monitoring application must
// have received during the run. It is the run's journal folded into sections
// by what a collector can assert on each.
type Expected struct {
	SchemaVersion string      `json:"schema_version"`
	Run           ExpectedRun `json:"run"`
	// Events are the sends one cause produced, so each must arrive once:
	// cause state-change or on-demand, outcome sent, in seq order.
	Events []Row `json:"events"`
	// Periodic counts the sends a timer produced, so only a count can be
	// asserted: cause periodic or background, outcome sent.
	Periodic []PeriodicCount `json:"periodic"`
	// NotSent are the sends that failed on the wire, whatever their cause.
	NotSent []Row `json:"not_sent"`
	// State is the fleet snapshot taken at the end of the run.
	State json.RawMessage `json:"state"`
	// Scenarios are the load-test reports of the run's scenario steps.
	Scenarios []json.RawMessage `json:"scenarios"`
}

// ExpectedRun identifies the run. Times are RFC 3339 in UTC with millisecond
// precision, the form of a journal row's time.
type ExpectedRun struct {
	NL6Version     string `json:"nl6_version"`
	StartedAt      string `json:"started_at"`
	EndedAt        string `json:"ended_at"`
	TestFileSHA256 string `json:"test_file_sha256"`
}

// PeriodicCount is one group of periodic or background sends: the rows that
// share device, protocol, collector, cause and identity. The identity is the
// entry for trap and syslog, and the subscription ID and kind for yang-push.
// FirstSentAt and LastSentAt are the journal time of the group's first and
// last row in seq order, copied as written.
type PeriodicCount struct {
	Device         string  `json:"device"`
	Protocol       string  `json:"protocol"`
	Collector      string  `json:"collector"`
	Cause          string  `json:"cause"`
	Entry          string  `json:"entry,omitempty"`
	SubscriptionID *uint32 `json:"subscription_id,omitempty"`
	Kind           string  `json:"kind,omitempty"`
	Count          int     `json:"count"`
	FirstSentAt    string  `json:"first_sent_at"`
	LastSentAt     string  `json:"last_sent_at"`
}

// expectedTimeFormat is RFC 3339 in UTC with milliseconds.
const expectedTimeFormat = "2006-01-02T15:04:05.000Z"

// periodicKey is what makes two rows one periodic group.
type periodicKey struct {
	device, protocol, collector, cause, entry, kind string
	subscriptionID                                  uint32
	hasSubscriptionID                               bool
}

func keyOf(r Row) periodicKey {
	k := periodicKey{device: r.Device, protocol: r.Protocol, collector: r.Collector,
		cause: r.Cause, entry: r.ID.Entry, kind: r.ID.Kind}
	if r.ID.SubscriptionID != nil {
		k.subscriptionID, k.hasSubscriptionID = *r.ID.SubscriptionID, true
	}
	return k
}

// comparePeriodic orders groups by device as a numeric IPv4 address, then
// protocol, collector, cause, entry, subscription ID numerically and kind. It
// is a total order, so the file is byte-identical for the same rows.
func comparePeriodic(a, b periodicKey) int {
	ipA, _ := netip.ParseAddr(a.device)
	ipB, _ := netip.ParseAddr(b.device)
	return cmp.Or(
		ipA.Compare(ipB),
		cmp.Compare(a.device, b.device), // only differs for an address that does not parse
		cmp.Compare(a.protocol, b.protocol),
		cmp.Compare(a.collector, b.collector),
		cmp.Compare(a.cause, b.cause),
		cmp.Compare(a.entry, b.entry),
		cmp.Compare(boolInt(a.hasSubscriptionID), boolInt(b.hasSubscriptionID)),
		cmp.Compare(a.subscriptionID, b.subscriptionID),
		cmp.Compare(a.kind, b.kind),
	)
}

// isObject reports whether raw holds a JSON object, by its first byte.
func isObject(raw json.RawMessage) bool {
	return bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{"))
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// buildExpected folds the rows of a run into the expected file. It is pure.
//
// The rules, for a row with outcome o and cause c:
//
//	o = send-failed                     -> not_sent
//	o = sent, c = state-change/on-demand -> events
//	o = sent, c = periodic/background    -> periodic (grouped)
//
// Every row lands in exactly one section. A row with any other outcome or
// cause is an error that names its seq, never a dropped row, because a file
// that silently misses sends is a failure of the tool.
func buildExpected(r *runResult, tf *TestFile) (Expected, error) {
	e := Expected{
		SchemaVersion: expectedSchemaVersion,
		Run: ExpectedRun{
			NL6Version:     r.Version,
			StartedAt:      r.StartedAt.UTC().Format(expectedTimeFormat),
			EndedAt:        r.EndedAt.UTC().Format(expectedTimeFormat),
			TestFileSHA256: tf.sha256,
		},
		Events:    []Row{},
		Periodic:  []PeriodicCount{},
		NotSent:   []Row{},
		State:     r.Snapshot,
		Scenarios: r.Scenarios,
	}
	if e.Scenarios == nil {
		e.Scenarios = []json.RawMessage{}
	}
	// The schema makes both objects. A null or empty body from nl6 would
	// otherwise fail at marshal, or pass as null, with no word of which.
	if !isObject(e.State) {
		return Expected{}, errors.New("the fleet snapshot is not a JSON object")
	}
	for i, rep := range e.Scenarios {
		if !isObject(rep) {
			return Expected{}, fmt.Errorf("scenario report %d is not a JSON object", i+1)
		}
	}
	groups := map[periodicKey]*PeriodicCount{}
	for _, row := range slices.SortedStableFunc(slices.Values(r.Rows), func(a, b Row) int { return cmp.Compare(a.Seq, b.Seq) }) {
		isEvent, isPeriodic := false, false
		switch row.Cause {
		case "state-change", "on-demand":
			isEvent = true
		case "periodic", "background":
			isPeriodic = true
		default:
			return Expected{}, fmt.Errorf("journal row seq %d has cause %q, which nl6-e2e does not know", row.Seq, row.Cause)
		}
		switch row.Outcome {
		case "send-failed":
			e.NotSent = append(e.NotSent, row)
		case "sent":
			if isEvent {
				e.Events = append(e.Events, row)
			}
			if isPeriodic {
				k := keyOf(row)
				if g := groups[k]; g != nil {
					g.Count++
					g.LastSentAt = row.Time
				} else {
					groups[k] = &PeriodicCount{Device: row.Device, Protocol: row.Protocol, Collector: row.Collector,
						Cause: row.Cause, Entry: row.ID.Entry, SubscriptionID: row.ID.SubscriptionID, Kind: row.ID.Kind,
						Count: 1, FirstSentAt: row.Time, LastSentAt: row.Time}
				}
			}
		default:
			return Expected{}, fmt.Errorf("journal row seq %d has outcome %q, which nl6-e2e does not know", row.Seq, row.Outcome)
		}
	}
	for _, k := range slices.SortedFunc(maps.Keys(groups), comparePeriodic) {
		e.Periodic = append(e.Periodic, *groups[k])
	}
	return e, nil
}

// marshalExpected encodes the file with two-space indentation and a trailing
// newline. <, > and & stay as written, because no browser reads the file.
func marshalExpected(e Expected) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(e); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeExpected builds the expected file of a run and writes it to path.
func writeExpected(path string, r *runResult, tf *TestFile) error {
	e, err := buildExpected(r, tf)
	if err != nil {
		return err
	}
	data, err := marshalExpected(e)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, data)
}

// checkWritable reports whether the file at path can be written: path is no
// directory, and a file can be created next to it, which it tries. So a bad
// path fails before a run.
func checkWritable(path string) error {
	if fi, err := os.Stat(path); err == nil && fi.IsDir() {
		return errors.New("it is a directory")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".expected-*.tmp")
	if err != nil {
		return err
	}
	_ = f.Close()
	return os.Remove(f.Name())
}

// writeFileAtomic writes data to a temporary file in path's directory and
// renames it over path, so a reader sees the old file or the new one and a
// failure leaves nothing behind.
func writeFileAtomic(path string, data []byte) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".expected-*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	if _, err = f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Chmod(f.Name(), 0o644); err != nil { // #nosec G302 -- expected.json is read by the team's test, often as another user; it holds no credentials
		return err
	}
	return os.Rename(f.Name(), path)
}
