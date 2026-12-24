/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"errors"
	"net"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// syslog_journal_test.go pins the rows the syslog exporter writes to the
// send journal: one per fire, at the point the write outcome is known.
// These tests swap the package-level journal, so none of them is parallel.

const syslogJournalCollector = "10.0.0.9:514"

// newJournalSyslogExporter is newSinkExporter with the collector string set,
// as the manager sets it, and a sink that counts the writes it accepts.
func newJournalSyslogExporter(t *testing.T) (*SyslogExporter, *atomic.Int64) {
	t.Helper()
	var writes atomic.Int64
	e := newSinkExporter(t, net.IPv4(127, 0, 0, 1), func([]byte) error {
		writes.Add(1)
		return nil
	})
	e.collectorStr = syslogJournalCollector
	return e, &writes
}

func embeddedSyslogEntry(t *testing.T, name string) *SyslogCatalogEntry {
	t.Helper()
	cat, err := LoadEmbeddedSyslogCatalog()
	if err != nil {
		t.Fatal(err)
	}
	entry := cat.ByName[name]
	if entry == nil {
		t.Fatalf("embedded syslog catalog has no %q", name)
	}
	return entry
}

func TestSyslogJournalStateChangeRow(t *testing.T) {
	e, _ := newJournalSyslogExporter(t)
	j := startedJournal(t)
	entry := embeddedSyslogEntry(t, "interface-down")

	if err := e.FireForStateChange(entry, StateChange{IfIndex: 3, Admin: AdminUp, Oper: OperDown}); err != nil {
		t.Fatal(err)
	}
	row := onlyRow(t, j)
	want := JournalRow{
		Seq: row.Seq, Time: row.Time,
		Device:    "127.0.0.1",
		SysName:   "dev",
		Protocol:  journalProtoSyslog,
		Collector: syslogJournalCollector,
		Cause:     journalCauseStateChange,
		Outcome:   journalSent,
		ID: JournalID{
			Entry:      "interface-down",
			AppName:    entry.AppName,
			MsgID:      entry.MsgID,
			Facility:   intPtr(int(entry.Facility)),
			Severity:   intPtr(int(entry.Severity)),
			Interfaces: []JournalInterface{{IfIndex: 3, IfName: "GigabitEthernet0/3", AdminStatus: "up", OperStatus: "down"}},
		},
	}
	if !reflect.DeepEqual(row, want) {
		t.Fatalf("row = %+v\nwant  %+v", row, want)
	}
	if row.ID.AppName != "IFMGR" || row.ID.MsgID != "LINKDOWN" {
		t.Fatalf("app_name, msgid = %q, %q, want IFMGR, LINKDOWN", row.ID.AppName, row.ID.MsgID)
	}
}

func TestSyslogJournalBackgroundRow(t *testing.T) {
	e, _ := newJournalSyslogExporter(t)
	j := startedJournal(t)

	if err := e.fireBackground(embeddedSyslogEntry(t, "config-change"), nil); err != nil {
		t.Fatal(err)
	}
	row := onlyRow(t, j)
	if row.Cause != journalCauseBackground || row.Outcome != journalSent {
		t.Fatalf("cause, outcome = %q, %q, want %q, %q", row.Cause, row.Outcome, journalCauseBackground, journalSent)
	}
	if row.ID.Entry != "config-change" || row.ID.Interfaces != nil {
		t.Fatalf("id = %+v, want entry config-change and no interfaces", row.ID)
	}
}

func TestSyslogJournalOnDemandRow(t *testing.T) {
	e, _ := newJournalSyslogExporter(t)
	j := startedJournal(t)

	// FireSyslogOnDevice, behind POST /api/v1/devices/{ip}/syslog, calls Fire.
	if err := e.Fire(embeddedSyslogEntry(t, "auth-failure"), nil); err != nil {
		t.Fatal(err)
	}
	row := onlyRow(t, j)
	if row.Cause != journalCauseOnDemand || row.Outcome != journalSent {
		t.Fatalf("cause, outcome = %q, %q, want %q, %q", row.Cause, row.Outcome, journalCauseOnDemand, journalSent)
	}
	if row.ID.Entry != "auth-failure" || row.ID.Facility == nil || row.ID.Severity == nil {
		t.Fatalf("id = %+v, want entry auth-failure with facility and severity", row.ID)
	}
}

func TestSyslogJournalSendFailedRow(t *testing.T) {
	e := newSinkExporter(t, net.IPv4(127, 0, 0, 1), func([]byte) error { return errors.New("refused") })
	j := startedJournal(t)

	if err := e.Fire(embeddedSyslogEntry(t, "auth-failure"), nil); err == nil {
		t.Fatal("Fire succeeded with a refusing sink")
	}
	if row := onlyRow(t, j); row.Outcome != journalSendFailed || row.Cause != journalCauseOnDemand {
		t.Fatalf("outcome, cause = %q, %q, want %q, %q", row.Outcome, row.Cause, journalSendFailed, journalCauseOnDemand)
	}
}

func TestSyslogJournalResolveFailureRow(t *testing.T) {
	e, writes := newJournalSyslogExporter(t)
	j := startedJournal(t)

	// An IfIndex override that does not parse fails the resolve.
	if err := e.Fire(embeddedSyslogEntry(t, "interface-down"), map[string]string{"IfIndex": "bogus"}); err == nil {
		t.Fatal("Fire succeeded with an unparsable IfIndex override")
	}
	if writes.Load() != 0 {
		t.Fatalf("sink received %d writes, want 0", writes.Load())
	}
	row := onlyRow(t, j)
	want := JournalID{Entry: "interface-down"}
	if row.Outcome != journalSendFailed || !reflect.DeepEqual(row.ID, want) {
		t.Fatalf("outcome, id = %q, %+v, want %q, %+v", row.Outcome, row.ID, journalSendFailed, want)
	}
}

func TestSyslogJournalOffWritesNothing(t *testing.T) {
	e, writes := newJournalSyslogExporter(t)
	j := startedJournal(t)
	j.Stop()

	entry := embeddedSyslogEntry(t, "interface-down")
	if err := e.FireForStateChange(entry, StateChange{IfIndex: 3, Admin: AdminUp, Oper: OperDown}); err != nil {
		t.Fatal(err)
	}
	if err := e.Fire(entry, nil); err != nil {
		t.Fatal(err)
	}
	if rows, _ := j.Rows(0, 100); len(rows) != 0 {
		t.Fatalf("stopped journal holds %d rows, want 0", len(rows))
	}
	if writes.Load() != 2 {
		t.Fatalf("sink received %d writes, want 2", writes.Load())
	}
	// A row that names an interface allocates. With the journal off the
	// record step must build none, so it allocates nothing.
	ctx := e.buildCtx(3)
	resolved, err := entry.Resolve(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	origin := fireOrigin{src: sourceStateDriven, ifIndex: 3, admin: AdminUp, oper: OperDown}
	if n := testing.AllocsPerRun(100, func() { e.journalFire(entry, &ctx, &resolved, origin, journalSent) }); n != 0 {
		t.Fatalf("journalFire allocated %v times per call with the journal off, want 0", n)
	}
}

func TestSyslogJournalScenarioSourceWritesNothing(t *testing.T) {
	e, writes := newJournalSyslogExporter(t)
	j := startedJournal(t)

	gate := &atomic.Pointer[gateState]{}
	now := time.Now()
	gate.Store(&gateState{phase: phaseRunning, t0: now.Add(-time.Minute), t1: now.Add(time.Hour)})
	e.scenPart.Store(&scenarioPart{gate: gate, ledger: &ledgerEntry{}, drain: &drainGate{}, now: time.Now})

	if err := e.fireScenario(embeddedSyslogEntry(t, "config-change"), nil); err != nil {
		t.Fatal(err)
	}
	if writes.Load() != 1 {
		t.Fatalf("sink received %d writes, want the scenario fire on the wire", writes.Load())
	}
	if rows, _ := j.Rows(0, 100); len(rows) != 0 {
		t.Fatalf("scenario fire wrote %d rows, want 0", len(rows))
	}
}

// syslogWireIdentity returns APP-NAME and MSGID (5424) or TAG and "" (3164)
// as they appear in the datagram pdu.
func syslogWireIdentity(t *testing.T, pdu []byte, format SyslogFormat) (appName, msgID string) {
	t.Helper()
	f := strings.Fields(string(pdu))
	if format == SyslogFormat3164 {
		// <PRI>Mmm DD HH:MM:SS HOSTNAME TAG: MSG
		if len(f) < 5 {
			t.Fatalf("3164 datagram %q has too few fields", pdu)
		}
		return strings.TrimSuffix(f[4], ":"), ""
	}
	// <PRI>1 TIMESTAMP HOSTNAME APP-NAME PROCID MSGID ...
	if len(f) < 6 {
		t.Fatalf("5424 datagram %q has too few fields", pdu)
	}
	return f[3], f[5]
}

// uncleanSyslogEntry is an embedded entry with an appName the encoders
// rewrite: a space, a framing delimiter and more than 32 characters.
func uncleanSyslogEntry(t *testing.T) *SyslogCatalogEntry {
	t.Helper()
	entry := *embeddedSyslogEntry(t, "auth-failure")
	entry.AppName = "auth daemon<x>with-a-name-longer-than-the-tag-allows"
	entry.MsgID = "LOGIN FAIL"
	return &entry
}

func TestSyslogJournal3164RowHasNoMsgID(t *testing.T) {
	e, _ := newJournalSyslogExporter(t)
	e.encoder = &RFC3164Encoder{}
	j := startedJournal(t)

	if err := e.Fire(embeddedSyslogEntry(t, "interface-down"), nil); err != nil {
		t.Fatal(err)
	}
	if row := onlyRow(t, j); row.ID.MsgID != "" || row.ID.AppName != "IFMGR" {
		t.Fatalf("app_name, msgid = %q, %q, want IFMGR and none (3164 has no MSGID)", row.ID.AppName, row.ID.MsgID)
	}
}

func TestSyslogJournalRowCarriesWireIdentity(t *testing.T) {
	for _, format := range []SyslogFormat{SyslogFormat5424, SyslogFormat3164} {
		t.Run(string(format), func(t *testing.T) {
			var pdu []byte
			e := newSinkExporter(t, net.IPv4(127, 0, 0, 1), func(b []byte) error {
				pdu = append([]byte(nil), b...)
				return nil
			})
			enc, err := NewSyslogEncoder(format)
			if err != nil {
				t.Fatal(err)
			}
			e.encoder = enc
			j := startedJournal(t)

			if err := e.Fire(uncleanSyslogEntry(t), nil); err != nil {
				t.Fatal(err)
			}
			wantApp, wantMsgID := syslogWireIdentity(t, pdu, format)
			row := onlyRow(t, j)
			if row.ID.AppName != wantApp || row.ID.MsgID != wantMsgID {
				t.Fatalf("app_name, msgid = %q, %q, want the wire's %q, %q",
					row.ID.AppName, row.ID.MsgID, wantApp, wantMsgID)
			}
		})
	}
}

// wireSyslogExporter is a syslog exporter whose IfIndexFn draws 5, then 9,
// then 5 again, with a sink that keeps every datagram.
func wireSyslogExporter(t *testing.T) (*SyslogExporter, *[]string) {
	t.Helper()
	var pdus []string
	var draws atomic.Int64
	e := newSinkExporter(t, net.IPv4(127, 0, 0, 1), func(b []byte) error {
		pdus = append(pdus, string(b))
		return nil
	})
	e.collectorStr = syslogJournalCollector
	e.ifIndexFn = func() int { return []int{5, 9}[draws.Add(1)%2] }
	e.ifNameFn = func(i int) string { return "GigabitEthernet0/" + strconv.Itoa(i) }
	return e, &pdus
}

// syslogInterfaceOnWire returns the name and ifIndex an interface-down
// message carries: "Interface <name> (ifIndex=<N>) changed state to down".
func syslogInterfaceOnWire(t *testing.T, pdu string) JournalInterface {
	t.Helper()
	_, msg, ok := strings.Cut(pdu, "] Interface ")
	if !ok {
		t.Fatalf("datagram %q carries no interface-down message", pdu)
	}
	name, rest, _ := strings.Cut(msg, " (ifIndex=")
	num, _, _ := strings.Cut(rest, ")")
	idx, err := strconv.Atoi(num)
	if err != nil {
		t.Fatalf("datagram %q: ifIndex %q: %v", pdu, num, err)
	}
	return JournalInterface{IfIndex: idx, IfName: name}
}

// An on-demand fire with no override names the interface the exporter drew,
// as the message on the wire does.
func TestSyslogJournalOnDemandNamesTheDrawnInterface(t *testing.T) {
	e, pdus := wireSyslogExporter(t)
	j := startedJournal(t)
	entry := embeddedSyslogEntry(t, "interface-down")

	for range 2 {
		if err := e.Fire(entry, nil); err != nil {
			t.Fatal(err)
		}
	}
	rows, _ := j.Rows(0, 10)
	if len(rows) != 2 || len(*pdus) != 2 {
		t.Fatalf("journal holds %d rows and the sink %d datagrams, want 2 and 2", len(rows), len(*pdus))
	}
	for i, row := range rows {
		want := []JournalInterface{syslogInterfaceOnWire(t, (*pdus)[i])}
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

// The row names the interface the overrides put in the message.
func TestSyslogJournalOverrideNamesTheOverriddenInterface(t *testing.T) {
	e, pdus := wireSyslogExporter(t)
	j := startedJournal(t)

	if err := e.Fire(embeddedSyslogEntry(t, "interface-down"), map[string]string{"IfIndex": "11", "IfName": "xe-0/0/11"}); err != nil {
		t.Fatal(err)
	}
	want := []JournalInterface{{IfIndex: 11, IfName: "xe-0/0/11"}}
	if wire := syslogInterfaceOnWire(t, (*pdus)[0]); wire != want[0] {
		t.Fatalf("wire interface = %+v, want %+v", wire, want[0])
	}
	if got := onlyRow(t, j).ID.Interfaces; !reflect.DeepEqual(got, want) {
		t.Fatalf("interfaces = %+v, want %+v", got, want)
	}
}

// An entry whose templates use no interface names none.
func TestSyslogJournalNoInterfaceRow(t *testing.T) {
	e, _ := wireSyslogExporter(t)
	j := startedJournal(t)

	if err := e.Fire(embeddedSyslogEntry(t, "auth-failure"), nil); err != nil {
		t.Fatal(err)
	}
	if row := onlyRow(t, j); row.ID.Interfaces != nil {
		t.Fatalf("interfaces = %+v, want none", row.ID.Interfaces)
	}
}

// A write that fails while the exporter closes is dropped, not counted as a
// send failure, and Fire reports no error. The journal still writes one
// send-failed row: the message was not sent.
func TestSyslogJournalClosingDropRow(t *testing.T) {
	var e *SyslogExporter
	e = newSinkExporter(t, net.IPv4(127, 0, 0, 1), func([]byte) error {
		e.closing.Store(true) // Close began while the write was in flight
		return errors.New("use of closed network connection")
	})
	j := startedJournal(t)

	if err := e.Fire(embeddedSyslogEntry(t, "auth-failure"), nil); err != nil {
		t.Fatalf("Fire = %v, want nil for a closing-drop", err)
	}
	if row := onlyRow(t, j); row.Outcome != journalSendFailed || row.ID.Entry != "auth-failure" {
		t.Fatalf("outcome, entry = %q, %q, want %q, auth-failure", row.Outcome, row.ID.Entry, journalSendFailed)
	}
	if got := e.Stats().SendFailures.Load(); got != 0 {
		t.Fatalf("send_failures = %d, want 0 for a closing-drop", got)
	}
}

// failingSyslogEncoder is the RFC 5424 encoder whose Encode always fails.
type failingSyslogEncoder struct{ RFC5424Encoder }

func (*failingSyslogEncoder) Encode(*bytes.Buffer, SyslogResolved, time.Time) error {
	return errors.New("encode refused")
}

// An encode failure writes one send-failed row that keeps the identity of
// the resolved message.
func TestSyslogJournalEncodeFailureRow(t *testing.T) {
	e, writes := newJournalSyslogExporter(t)
	e.encoder = &failingSyslogEncoder{}
	j := startedJournal(t)
	entry := embeddedSyslogEntry(t, "interface-down")

	if err := e.Fire(entry, nil); err == nil {
		t.Fatal("Fire succeeded with a failing encoder")
	}
	if writes.Load() != 0 {
		t.Fatalf("sink received %d writes, want 0", writes.Load())
	}
	row := onlyRow(t, j)
	want := JournalID{
		Entry:      "interface-down",
		AppName:    "IFMGR",
		MsgID:      "LINKDOWN",
		Facility:   intPtr(int(entry.Facility)),
		Severity:   intPtr(int(entry.Severity)),
		Interfaces: []JournalInterface{{IfIndex: 3, IfName: "GigabitEthernet0/3"}},
	}
	if row.Outcome != journalSendFailed || !reflect.DeepEqual(row.ID, want) {
		t.Fatalf("outcome, id = %q, %+v\nwant %q, %+v", row.Outcome, row.ID, journalSendFailed, want)
	}
}

// A SysName override fills the entry's templates only. An entry without a
// hostname template keeps the device's real sysName as HOSTNAME.
func TestSyslogSysNameOverrideStaysOffTheHostname(t *testing.T) {
	cat, err := parseSyslogCatalog([]byte(`{"entries":[{"name":"probe","facility":"local7","severity":"notice",
		"appName":"PROBE","template":"from {{.SysName}}"}]}`), "<test>")
	if err != nil {
		t.Fatal(err)
	}
	var pdu string
	e := newSinkExporter(t, net.IPv4(127, 0, 0, 1), func(b []byte) error {
		pdu = string(b)
		return nil
	})
	startedJournal(t)
	if err := e.Fire(cat.ByName["probe"], map[string]string{"SysName": "override-name"}); err != nil {
		t.Fatal(err)
	}
	// <PRI>1 TIMESTAMP HOSTNAME APP-NAME PROCID MSGID SD MSG
	f := strings.Fields(pdu)
	if len(f) < 3 || f[2] != "dev" {
		t.Errorf("datagram %q: HOSTNAME is not the real sysName dev", pdu)
	}
	if !strings.HasSuffix(pdu, "from override-name") {
		t.Errorf("datagram %q: body does not carry the override", pdu)
	}
}
