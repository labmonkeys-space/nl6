/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"net"
	"reflect"
	"strconv"
	"strings"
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
		ID: JournalID{
			Entry:      "linkDown",
			TrapOID:    "1.3.6.1.6.3.1.1.5.3",
			Interfaces: []JournalInterface{{IfIndex: 3, IfName: "Gi0/3"}},
		},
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

	entry := cat.ByName["linkDown"]
	e.Fire(entry, nil)
	e.FireForStateChange(entry, StateChange{IfIndex: 3, Admin: AdminUp, Oper: OperDown})
	if rows, _ := j.Rows(0, 100); len(rows) != 0 {
		t.Fatalf("stopped journal holds %d rows, want 0", len(rows))
	}
	// A row that names an interface allocates. With the journal off the
	// record step must build none, so it allocates nothing.
	ctx := e.buildCtx(3, entry.pre)
	origin := fireOrigin{src: sourceStateDriven, ifIndex: 3, admin: AdminUp, oper: OperDown}
	if n := testing.AllocsPerRun(100, func() { e.journalFire(entry, &ctx, origin, journalSent) }); n != 0 {
		t.Fatalf("journalFire allocated %v times per call with the journal off, want 0", n)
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
	led := &ledgerEntry{}
	e.scenPart.Store(&scenarioPart{gate: gate, ledger: led, drain: &drainGate{}, now: time.Now})

	gate.Store(&gateState{phase: phaseArmed})
	e.FireForStateChange(entry, evt)
	if got := led.suppressedPreWindow.Load(); got != 1 {
		t.Fatalf("suppressed_pre_window = %d, want the pre-window state change counted", got)
	}
	if rows, _ := j.Rows(0, 100); len(rows) != 0 {
		t.Fatalf("pre-window state change wrote %d rows, want 0", len(rows))
	}

	now := time.Now()
	gate.Store(&gateState{phase: phaseRunning, t0: now.Add(-time.Minute), t1: now.Add(time.Hour)})
	e.FireForStateChange(entry, evt)
	e.fireScenario(entry, nil)
	if got := e.Stats().Sent.Load(); got != 2 {
		t.Fatalf("sent = %d, want the in-window state change and the scenario fire on the wire", got)
	}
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

// wireTrapExporter is a trap exporter whose IfIndexFn draws 5, then 9, then
// 5 again, and a raw socket that receives what it sends.
func wireTrapExporter(t *testing.T) (*TrapExporter, *net.UDPConn) {
	t.Helper()
	sink, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	var draws atomic.Int64
	e := NewTrapExporter(TrapExporterOptions{
		DeviceIP:  net.IPv4(127, 0, 0, 1),
		Community: "public",
		Mode:      TrapModeTrap,
		Collector: sink.LocalAddr().(*net.UDPAddr),
		IfIndexFn: func() int { return []int{5, 9}[draws.Add(1)%2] },
		IfNameFn:  func(i int) string { return "Gi0/" + strconv.Itoa(i) },
	})
	e.SetConn(openTestUDPConn(t))
	t.Cleanup(func() { _ = e.Close() })
	return e, sink
}

// trapIfIndexOnWire reads one datagram from sink and returns the ifIndex of
// its first body varbind, the last arc of ifIndex.<N>.
func trapIfIndexOnWire(t *testing.T, sink *net.UDPConn) int {
	t.Helper()
	buf := make([]byte, 2048)
	_ = sink.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := sink.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	dec := decodeV2cNotification(t, buf[:n])
	oid := dec.Varbinds[2].OID
	idx, err := strconv.Atoi(oid[strings.LastIndex(oid, ".")+1:])
	if err != nil || !strings.HasPrefix(oid, ".1.3.6.1.2.1.2.2.1.1.") {
		t.Fatalf("first body varbind %s is not ifIndex.<N>", oid)
	}
	return idx
}

// An on-demand fire with no override names the interface the exporter drew,
// which only the datagram and the row know.
func TestTrapJournalOnDemandNamesTheDrawnInterface(t *testing.T) {
	cat, _ := LoadEmbeddedCatalog()
	e, sink := wireTrapExporter(t)
	j := startedJournal(t)

	for range 2 {
		if e.Fire(cat.ByName["linkDown"], nil) == 0 {
			t.Fatal("Fire returned 0")
		}
	}
	rows, _ := j.Rows(0, 10)
	if len(rows) != 2 {
		t.Fatalf("journal holds %d rows, want 2", len(rows))
	}
	for i, row := range rows {
		idx := trapIfIndexOnWire(t, sink)
		want := []JournalInterface{{IfIndex: idx, IfName: "Gi0/" + strconv.Itoa(idx)}}
		if !reflect.DeepEqual(row.ID.Interfaces, want) {
			t.Errorf("row %d interfaces = %+v, want the wire's %+v", i, row.ID.Interfaces, want)
		}
	}
	if t.Failed() {
		return
	}
	if rows[0].ID.Interfaces[0].IfIndex == rows[1].ID.Interfaces[0].IfIndex {
		t.Fatal("both fires named one interface; the test does not see the draw")
	}
}

// An IfIndex override is the interface the message names, and the row says
// what the templates said.
func TestTrapJournalOverrideNamesTheOverriddenInterface(t *testing.T) {
	cat, _ := LoadEmbeddedCatalog()
	e, sink := wireTrapExporter(t)
	j := startedJournal(t)

	if e.Fire(cat.ByName["linkDown"], map[string]string{"IfIndex": "11"}) == 0 {
		t.Fatal("Fire returned 0")
	}
	if idx := trapIfIndexOnWire(t, sink); idx != 11 {
		t.Fatalf("wire ifIndex = %d, want the override 11", idx)
	}
	want := []JournalInterface{{IfIndex: 11, IfName: "Gi0/11"}}
	if got := onlyRow(t, j).ID.Interfaces; !reflect.DeepEqual(got, want) {
		t.Fatalf("interfaces = %+v, want %+v", got, want)
	}
}

// An entry whose templates use no interface names none, whatever the
// overrides say, and neither does a fire that pins IfIndex to 0, as an optical
// alarm does.
func TestTrapJournalNoInterfaceRows(t *testing.T) {
	cat, _ := LoadEmbeddedCatalog()
	e, _ := wireTrapExporter(t)
	j := startedJournal(t)

	e.Fire(cat.ByName["coldStart"], nil)
	e.Fire(cat.ByName["coldStart"], map[string]string{"IfIndex": "11"})
	e.fireWithSource(cat.ByName["linkDown"], map[string]string{"IfIndex": "0"}, fireOrigin{src: sourceStateDriven})
	rows, _ := j.Rows(0, 10)
	if len(rows) != 3 {
		t.Fatalf("journal holds %d rows, want 3", len(rows))
	}
	for _, row := range rows {
		if row.Outcome != journalSent || row.ID.Interfaces != nil {
			t.Errorf("row %s = outcome %s interfaces %+v, want sent and no interfaces", row.ID.Entry, row.Outcome, row.ID.Interfaces)
		}
	}
}

// Each failure branch of fireWithCtx writes exactly one send-failed row.
func TestTrapJournalResolveFailureRow(t *testing.T) {
	cat, _ := LoadEmbeddedCatalog()
	mc := newMockCollector(t, false)
	defer mc.Close()
	e := newJournalTrapExporter(t, TrapModeTrap, mc)
	j := startedJournal(t)

	// An IfIndex override that does not parse fails the resolve.
	if e.Fire(cat.ByName["linkDown"], map[string]string{"IfIndex": "bogus"}) != 0 {
		t.Fatal("Fire succeeded with an unparsable IfIndex override")
	}
	row := onlyRow(t, j)
	want := JournalID{Entry: "linkDown", TrapOID: "1.3.6.1.6.3.1.1.5.3"}
	if row.Outcome != journalSendFailed || !reflect.DeepEqual(row.ID, want) {
		t.Fatalf("outcome, id = %q, %+v, want %q, %+v", row.Outcome, row.ID, journalSendFailed, want)
	}
	if e.Stats().SendFailures.Load() != 1 || e.Stats().Sent.Load() != 0 {
		t.Fatalf("send_failures, sent = %d, %d, want 1, 0", e.Stats().SendFailures.Load(), e.Stats().Sent.Load())
	}
}

func TestTrapJournalEncodeFailureRow(t *testing.T) {
	cat, _ := LoadEmbeddedCatalog()
	mc := newMockCollector(t, false)
	defer mc.Close()
	e := newJournalTrapExporter(t, TrapModeTrap, mc)
	j := startedJournal(t)

	// A negative IfIndex resolves, but ifIndex.-1 is no OID the encoder can
	// write.
	if e.Fire(cat.ByName["linkDown"], map[string]string{"IfIndex": "-1"}) != 0 {
		t.Fatal("Fire succeeded with an unencodable varbind OID")
	}
	if row := onlyRow(t, j); row.Outcome != journalSendFailed || row.ID.Entry != "linkDown" {
		t.Fatalf("outcome, entry = %q, %q, want %q, linkDown", row.Outcome, row.ID.Entry, journalSendFailed)
	}
	if e.Stats().SendFailures.Load() != 1 || mc.received.Load() != 0 {
		t.Fatalf("send_failures = %d, collector received %d, want 1 and 0", e.Stats().SendFailures.Load(), mc.received.Load())
	}
}

// An Uptime override fills the entry's templates only. The sysUpTime.0
// header the encoder prepends carries the device's real uptime, on the fast
// path and on the reference encoder path.
func TestTrapUptimeOverrideStaysOffTheHeader(t *testing.T) {
	cat, err := parseCatalog([]byte(`{"traps":[{"name":"uptimeProbe","snmpTrapOID":"1.3.6.1.4.1.99999.0.1",
		"varbinds":[{"oid":"1.3.6.1.4.1.99999.1","type":"integer","value":"{{.Uptime}}"}]}]}`), "<test>")
	if err != nil {
		t.Fatal(err)
	}
	const override = 987654
	for _, path := range []string{"fast", "reference"} {
		t.Run(path, func(t *testing.T) {
			e, sink := wireTrapExporter(t)
			if path == "reference" {
				e.fastEnc = nil
			}
			startedJournal(t)
			if e.Fire(cat.ByName["uptimeProbe"], map[string]string{"Uptime": strconv.Itoa(override)}) == 0 {
				t.Fatal("Fire returned 0")
			}
			buf := make([]byte, 2048)
			_ = sink.SetReadDeadline(time.Now().Add(2 * time.Second))
			n, err := sink.Read(buf)
			if err != nil {
				t.Fatal(err)
			}
			real := e.uptimeHundredths()
			dec := decodeV2cNotification(t, buf[:n])
			if hdr := parseUintBE(dec.Varbinds[0].RawValue); hdr == override || hdr > uint64(real) {
				t.Errorf("sysUpTime.0 = %d, want the real uptime (at most %d), not the override", hdr, real)
			}
			if body := parseUintBE(dec.Varbinds[2].RawValue); body != override {
				t.Errorf("body varbind = %d, want the override %d", body, override)
			}
		})
	}
}
