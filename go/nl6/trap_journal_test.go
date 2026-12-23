/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

// trap_journal_test.go pins the rows the trap exporter writes to the send
// journal: one per origination, at the point the write outcome is known.
// These tests swap the package-level journal, so none of them is parallel.

// newJournalTrapExporter is newScenarioTrapExporter with the collector string
// set, as startDeviceTrapExporter sets it, so the row's collector is checked.
func newJournalTrapExporter(t *testing.T, mode TrapMode, mc *mockCollector) *TrapExporter {
	t.Helper()
	e := newScenarioTrapExporter(t, mode, mc.addr)
	e.collectorStr = mc.addr.String()
	t.Cleanup(func() { _ = e.Close() })
	return e
}

// startedJournal installs a fresh recording journal for the test.
func startedJournal(t *testing.T) *sendJournal {
	t.Helper()
	j := swapJournal(t)
	j.Start()
	return j
}

// onlyRow returns the journal's single row, failing when there is not
// exactly one.
func onlyRow(t *testing.T, j *sendJournal) JournalRow {
	t.Helper()
	rows, _ := j.Rows(0, 100)
	if len(rows) != 1 {
		t.Fatalf("journal holds %d rows, want 1: %+v", len(rows), rows)
	}
	return rows[0]
}

func TestTrapJournalOnDemandRow(t *testing.T) {
	cat, _ := LoadEmbeddedCatalog()
	mc := newMockCollector(t, false)
	defer mc.Close()
	e := newJournalTrapExporter(t, TrapModeTrap, mc)
	j := startedJournal(t)

	// fireTrapForDevice, behind POST /api/v1/devices/{ip}/trap, calls Fire.
	if e.Fire(cat.ByName["linkDown"], nil) == 0 {
		t.Fatal("Fire returned 0")
	}
	row := onlyRow(t, j)
	want := JournalRow{
		Seq: row.Seq, Time: row.Time,
		Device:    "127.0.0.1",
		Protocol:  journalProtoTrap,
		Collector: mc.addr.String(),
		Cause:     journalCauseOnDemand,
		Outcome:   journalSent,
		ID:        JournalID{Entry: "linkDown", TrapOID: "1.3.6.1.6.3.1.1.5.3"},
	}
	if !reflect.DeepEqual(row, want) {
		t.Fatalf("row = %+v\nwant  %+v", row, want)
	}
}

func TestTrapJournalStateChangeRow(t *testing.T) {
	cat, _ := LoadEmbeddedCatalog()
	mc := newMockCollector(t, false)
	defer mc.Close()
	e := newJournalTrapExporter(t, TrapModeTrap, mc)
	j := startedJournal(t)

	e.FireForStateChange(cat.ByName["linkDown"], StateChange{IfIndex: 3, Admin: AdminUp, Oper: OperDown})
	row := onlyRow(t, j)
	if row.Cause != journalCauseStateChange || row.Outcome != journalSent {
		t.Fatalf("cause, outcome = %q, %q, want %q, %q", row.Cause, row.Outcome, journalCauseStateChange, journalSent)
	}
	if row.ID.TrapOID != "1.3.6.1.6.3.1.1.5.3" {
		t.Fatalf("trap_oid = %q", row.ID.TrapOID)
	}
	want := []JournalInterface{{IfIndex: 3, IfName: "Gi0/3", AdminStatus: "up", OperStatus: "down"}}
	if !reflect.DeepEqual(row.ID.Interfaces, want) {
		t.Fatalf("interfaces = %+v, want %+v", row.ID.Interfaces, want)
	}
}

func TestTrapJournalBackgroundRow(t *testing.T) {
	cat, _ := LoadEmbeddedCatalog()
	mc := newMockCollector(t, false)
	defer mc.Close()
	e := newJournalTrapExporter(t, TrapModeTrap, mc)
	j := startedJournal(t)

	e.fireBackground(cat.ByName["coldStart"], nil)
	row := onlyRow(t, j)
	if row.Cause != journalCauseBackground || row.Outcome != journalSent {
		t.Fatalf("cause, outcome = %q, %q, want %q, %q", row.Cause, row.Outcome, journalCauseBackground, journalSent)
	}
	if row.ID.Entry != "coldStart" || row.ID.Interfaces != nil {
		t.Fatalf("id = %+v, want entry coldStart and no interfaces", row.ID)
	}
}

func TestTrapJournalSendFailedRow(t *testing.T) {
	cat, _ := LoadEmbeddedCatalog()
	mc := newMockCollector(t, false)
	defer mc.Close()
	// No per-device and no shared socket, so every write is refused.
	e := NewTrapExporter(TrapExporterOptions{
		DeviceIP:     []byte{127, 0, 0, 1},
		Mode:         TrapModeTrap,
		Collector:    mc.addr,
		CollectorStr: mc.addr.String(),
	})
	defer e.Close()
	j := startedJournal(t)

	if e.Fire(cat.ByName["linkDown"], nil) != 0 {
		t.Fatal("Fire succeeded with no socket")
	}
	if row := onlyRow(t, j); row.Outcome != journalSendFailed || row.Cause != journalCauseOnDemand {
		t.Fatalf("outcome, cause = %q, %q, want %q, %q", row.Outcome, row.Cause, journalSendFailed, journalCauseOnDemand)
	}
}

func TestTrapJournalOffWritesNothing(t *testing.T) {
	cat, _ := LoadEmbeddedCatalog()
	mc := newMockCollector(t, false)
	defer mc.Close()
	e := newJournalTrapExporter(t, TrapModeTrap, mc)
	j := startedJournal(t)
	j.Stop()

	e.Fire(cat.ByName["linkDown"], nil)
	e.FireForStateChange(cat.ByName["linkDown"], StateChange{IfIndex: 3, Admin: AdminUp, Oper: OperDown})
	if rows, _ := j.Rows(0, 100); len(rows) != 0 {
		t.Fatalf("stopped journal holds %d rows, want 0", len(rows))
	}
}

func TestTrapJournalFidelityWritesNothing(t *testing.T) {
	restore := fidelitySilent.Load()
	t.Cleanup(func() { fidelitySilent.Store(restore) })
	cat, _ := LoadEmbeddedCatalog()
	mc := newMockCollector(t, false)
	defer mc.Close()
	e := newJournalTrapExporter(t, TrapModeTrap, mc)
	j := startedJournal(t)

	fidelitySilent.Store(true)
	e.fireBackground(cat.ByName["coldStart"], nil)
	if rows, _ := j.Rows(0, 100); len(rows) != 0 {
		t.Fatalf("muted background fire wrote %d rows, want 0", len(rows))
	}
}

func TestTrapJournalScenarioWindow(t *testing.T) {
	cat, _ := LoadEmbeddedCatalog()
	mc := newMockCollector(t, false)
	defer mc.Close()
	e := newJournalTrapExporter(t, TrapModeTrap, mc)
	j := startedJournal(t)
	entry := cat.ByName["linkDown"]
	evt := StateChange{IfIndex: 3, Admin: AdminUp, Oper: OperDown}

	gate := &atomic.Pointer[gateState]{}
	e.scenPart.Store(&scenarioPart{gate: gate, ledger: &ledgerEntry{}, drain: &drainGate{}, now: time.Now})

	gate.Store(&gateState{phase: phaseArmed})
	e.FireForStateChange(entry, evt)
	if rows, _ := j.Rows(0, 100); len(rows) != 0 {
		t.Fatalf("pre-window state change wrote %d rows, want 0", len(rows))
	}

	now := time.Now()
	gate.Store(&gateState{phase: phaseRunning, t0: now.Add(-time.Minute), t1: now.Add(time.Hour)})
	e.FireForStateChange(entry, evt)
	e.fireScenario(entry, nil)
	if row := onlyRow(t, j); row.Cause != journalCauseStateChange {
		t.Fatalf("in-window row cause = %q, want %q", row.Cause, journalCauseStateChange)
	}
}

func TestTrapJournalInformRetransmitOneRow(t *testing.T) {
	cat, _ := LoadEmbeddedCatalog()
	mc := newMockCollector(t, false) // never acks
	defer mc.Close()
	e := NewTrapExporter(TrapExporterOptions{
		DeviceIP:      []byte{127, 0, 0, 1},
		Mode:          TrapModeInform,
		Collector:     mc.addr,
		CollectorStr:  mc.addr.String(),
		InformTimeout: 40 * time.Millisecond,
		InformRetries: 1,
	})
	e.SetConn(openTestUDPConn(t))
	j := startedJournal(t)
	e.StartBackgroundLoops(t.Context())
	defer e.Close()

	if e.Fire(cat.ByName["linkDown"], nil) == 0 {
		t.Fatal("Fire returned 0")
	}
	deadline := time.Now().Add(2 * time.Second)
	for mc.received.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := mc.received.Load(); got < 2 {
		t.Fatalf("collector received %d PDUs, want the origination and a retransmission", got)
	}
	if row := onlyRow(t, j); row.Outcome != journalSent {
		t.Fatalf("outcome = %q, want %q", row.Outcome, journalSent)
	}
}
