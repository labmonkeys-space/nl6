/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

// yangpush_journal_test.go pins the rows the YANG-Push exporter writes to the
// send journal: one per message, once the segment writes returned. These
// tests swap the package-level journal, so none of them is parallel.

// ypStartedJournal installs a fresh recording journal large enough for a
// start burst and several pushes, and restores the package journal after the
// test.
func ypStartedJournal(t *testing.T) *sendJournal {
	t.Helper()
	prev := journal
	journal = newSendJournal(1000, time.Now)
	t.Cleanup(func() { journal = prev })
	journal.Start()
	return journal
}

// waitJournalRows polls the journal until it holds at least n rows and
// returns them. The run goroutine records a row after the write returns, so
// a received datagram does not mean its row exists yet.
func waitJournalRows(t *testing.T, n int) []JournalRow {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		rows, _ := journal.Rows(0, 1000)
		if len(rows) >= n {
			return rows
		}
		if time.Now().After(deadline) {
			t.Fatalf("journal holds %d rows after 3s, want %d: %+v", len(rows), n, rows)
		}
		time.Sleep(time.Millisecond)
	}
}

// checkYPRow checks the fields every YANG-Push row of the exporter carries.
func checkYPRow(t *testing.T, row JournalRow, e *YangPushExporter, outcome string) {
	t.Helper()
	if row.Device != e.dev.IP.String() || row.SysName != gnmiDeviceSysName(e.dev) ||
		row.Protocol != journalProtoYangPush || row.Collector != e.collector || row.Outcome != outcome {
		t.Errorf("row = %+v, want device %s, sys_name %s, protocol %s, collector %s, outcome %s",
			row, e.dev.IP, gnmiDeviceSysName(e.dev), journalProtoYangPush, e.collector, outcome)
	}
	if row.ID.SubscriptionID == nil || row.ID.MessageID == nil {
		t.Fatalf("row %+v lacks subscription_id or message_id", row)
	}
}

func TestYangPushJournalStartBurst(t *testing.T) {
	ypStartedJournal(t)
	dev, _ := newYangPushTestDevice(t)
	c := newYPCollector(t)
	e, _ := startYangPushTest(t, dev, c.addr())
	msgs := readStart(t, c)
	rows := waitJournalRows(t, len(msgs))
	if len(rows) != len(msgs) {
		t.Fatalf("journal holds %d rows, want %d", len(rows), len(msgs))
	}
	for i, s := range vrpSubs {
		row := rows[i]
		checkYPRow(t, row, e, journalSent)
		if row.ID.Kind != "subscription-started" || row.Cause != journalCausePeriodic || *row.ID.SubscriptionID != s.ID {
			t.Errorf("row %d = kind %s cause %s sub %d, want subscription-started periodic %d",
				i, row.ID.Kind, row.Cause, *row.ID.SubscriptionID, s.ID)
		}
	}
	for i, row := range rows {
		if *row.ID.MessageID != uint32(i+1) || *row.ID.MessageID != msgs[i].MsgID {
			t.Errorf("row %d message_id %d, want %d as on the wire", i, *row.ID.MessageID, msgs[i].MsgID)
		}
	}
	if last := rows[len(rows)-1]; last.ID.Kind != "push-update" || *last.ID.SubscriptionID != vrpSubs[vrpSubOnChange].ID {
		t.Errorf("last start row = kind %s sub %d, want the sync push-update of %d",
			last.ID.Kind, *last.ID.SubscriptionID, vrpSubs[vrpSubOnChange].ID)
	}
}

// A periodic push of more than 50 interfaces is two messages and two rows.
func TestYangPushJournalPagedUpdate(t *testing.T) {
	ypStartedJournal(t)
	dev, _ := newYangPushTestDeviceN(t, 96)
	c := newYPCollector(t)
	e, fc := startYangPushTest(t, dev, c.addr())
	readStart(t, c)
	waitArmed(t, fc)
	fc.Advance(ypFirstTick)       // subscription 8, one message
	fc.Advance(time.Second)       // subscription 6, two pages
	rows := waitJournalRows(t, 8) // five start rows first
	if len(rows) != 8 {
		t.Fatalf("journal holds %d rows, want 8", len(rows))
	}
	sub6 := vrpSubs[vrpSubPeriodic].ID
	for i, row := range rows[6:] {
		checkYPRow(t, row, e, journalSent)
		if row.ID.Kind != "push-update" || row.Cause != journalCausePeriodic || *row.ID.SubscriptionID != sub6 ||
			*row.ID.MessageID != uint32(7+i) {
			t.Errorf("page %d row = kind %s cause %s sub %d message %d, want push-update periodic %d message %d",
				i, row.ID.Kind, row.Cause, *row.ID.SubscriptionID, *row.ID.MessageID, sub6, 7+i)
		}
	}
}

func TestYangPushJournalChangeUpdate(t *testing.T) {
	e, _, c, st, dev, _ := ypOnChangeSetup(t)
	const idx = 3
	if st.OperStatus(idx) != OperUp || st.AdminStatus(idx) != AdminUp {
		t.Fatalf("interface %d is not admin and oper up", idx)
	}
	ypStartedJournal(t)
	ypSetLink(st, idx, OperDown)
	m := c.mustNext(t)
	rows := waitJournalRows(t, 1)
	if len(rows) != 1 {
		t.Fatalf("journal holds %d rows, want 1: %+v", len(rows), rows)
	}
	row := rows[0]
	checkYPRow(t, row, e, journalSent)
	if row.ID.Kind != "push-change-update" || row.Cause != journalCauseStateChange ||
		*row.ID.SubscriptionID != vrpSubs[vrpSubOnChange].ID || *row.ID.MessageID != m.MsgID {
		t.Errorf("row = kind %s cause %s sub %d message %d, want push-change-update state-change %d message %d",
			row.ID.Kind, row.Cause, *row.ID.SubscriptionID, *row.ID.MessageID, vrpSubs[vrpSubOnChange].ID, m.MsgID)
	}
	want := []JournalInterface{{IfIndex: idx, IfName: devIfDescr(dev, idx), AdminStatus: "up", OperStatus: "down"}}
	if !reflect.DeepEqual(row.ID.Interfaces, want) {
		t.Errorf("interfaces = %+v, want %+v", row.ID.Interfaces, want)
	}
	// The row names the interface as the message does.
	if _, entries := ypEditEntries(t, m.Raw); len(entries) != 1 || entries[0]["name"] != want[0].IfName {
		t.Errorf("message entries %v, want one entry named %s", entries, want[0].IfName)
	}
}

// The update that ends a dampening period lists every interface it carries,
// with the state the message carries.
func TestYangPushJournalDampenedUpdate(t *testing.T) {
	_, fc, c, st, dev, up := ypOnChangeSetup(t)
	ypStartedJournal(t)
	ypSetLink(st, up[0], OperDown)
	c.mustNext(t)
	waitArmedN(t, fc, 4)
	ypSetLink(st, up[0], OperUp)
	ypSetLink(st, up[1], OperDown)
	fc.Advance(ypDampening)
	m := c.mustNext(t)
	rows := waitJournalRows(t, 2)
	if len(rows) != 2 {
		t.Fatalf("journal holds %d rows, want 2: %+v", len(rows), rows)
	}
	row := rows[1]
	if row.ID.Kind != "push-change-update" || row.Cause != journalCauseStateChange || *row.ID.MessageID != m.MsgID {
		t.Errorf("row = kind %s cause %s message %d, want push-change-update state-change message %d",
			row.ID.Kind, row.Cause, *row.ID.MessageID, m.MsgID)
	}
	want := []JournalInterface{
		{IfIndex: up[0], IfName: devIfDescr(dev, up[0]), AdminStatus: "up", OperStatus: "up"},
		{IfIndex: up[1], IfName: devIfDescr(dev, up[1]), AdminStatus: "up", OperStatus: "down"},
	}
	if !reflect.DeepEqual(row.ID.Interfaces, want) {
		t.Errorf("interfaces = %+v, want %+v", row.ID.Interfaces, want)
	}
	_, entries := ypEditEntries(t, m.Raw)
	if len(entries) != 2 || entries[0]["oper-status"] != "up" || entries[1]["oper-status"] != "down" {
		t.Errorf("message entries %v, want up then down", entries)
	}
}

// A message whose write fails is one send-failed row that keeps the id the
// message consumed.
func TestYangPushJournalSendFailed(t *testing.T) {
	ypStartedJournal(t)
	dev, _ := newYangPushTestDevice(t)
	c := newYPCollector(t)
	fc := &ypFakeClock{now: ypTestStart()}
	e, err := NewYangPushExporter(dev, &DeviceYangPushConfig{Collector: c.addr(), SegmentSize: defaultYangPushSegmentSize}, fc.Now)
	if err != nil {
		t.Fatal(err)
	}
	e.newTimer = fc.NewTimer
	t.Cleanup(func() { _ = e.Close() })
	_ = e.conn.Close() // every write now fails
	e.Start()
	rows := waitJournalRows(t, 5)
	if e.sendFailures.Load() == 0 {
		t.Fatal("send_failures = 0 with the socket closed")
	}
	for i, row := range rows {
		checkYPRow(t, row, e, journalSendFailed)
		if *row.ID.MessageID != uint32(i+1) {
			t.Errorf("row %d message_id %d, want %d", i, *row.ID.MessageID, i+1)
		}
	}
}

func TestYangPushJournalFidelityWritesNothing(t *testing.T) {
	withFidelity(t, true)
	j := ypStartedJournal(t)
	dev, st := newYangPushTestDevice(t)
	c := newYPCollector(t)
	e, fc := startYangPushTest(t, dev, c.addr())
	waitArmed(t, fc)
	fc.Advance(time.Minute)
	waitArmed(t, fc)
	before := e.fidelitySuppressed.Load()
	if before == 0 {
		t.Fatal("fidelity_suppressed = 0 after the periodic pushes")
	}
	ypSetLink(st, 3, OperDown)
	deadline := time.Now().Add(3 * time.Second)
	for e.fidelitySuppressed.Load() == before {
		if time.Now().After(deadline) {
			t.Fatal("fidelity_suppressed did not grow for the muted change")
		}
		time.Sleep(time.Millisecond)
	}
	if rows, _ := j.Rows(0, 1000); len(rows) != 0 {
		t.Fatalf("fidelity on, yet the journal holds %+v", rows)
	}
}

// The 6WIND type sends no push-change-update, so a state change writes no
// row; the periodic pushes after it do.
func TestYangPushJournal6WindNoChangeRow(t *testing.T) {
	ypStartedJournal(t)
	dev, st := newSixwindTestDevice(t)
	c := newYPCollector(t)
	_, fc := startSixwindTest(t, dev, c.addr(), defaultYangPushSegmentSize)
	readSixwindStart(t, c)
	waitArmedN(t, fc, sixwindPeriodicTimers)
	ens192 := sixwindIfIndex(t, dev, "ens192")
	ypSetLink(st, ens192, OperDown)
	if st.OperStatus(ens192) != OperDown {
		t.Fatal("ens192 did not go down")
	}
	fc.Advance(time.Minute)
	n := len(sixwindStartKinds) + 3
	rows := waitJournalRows(t, n)
	if len(rows) != n {
		t.Fatalf("journal holds %d rows, want %d", len(rows), n)
	}
	for _, row := range rows {
		if row.ID.Kind == "push-change-update" {
			t.Fatalf("6WIND wrote a change row: %+v", row)
		}
	}
	for _, row := range rows[len(sixwindStartKinds):] {
		if row.ID.Kind != "push-update" || !slices.Contains([]uint32{101, 103, 106}, *row.ID.SubscriptionID) {
			t.Errorf("row after the change = kind %s sub %d, want a periodic push-update", row.ID.Kind, *row.ID.SubscriptionID)
		}
	}
}

// With the journal off a send builds no row, so it never calls ifaces.
func TestYangPushJournalOffSkipsInterfaces(t *testing.T) {
	prev := journal
	journal = newSendJournal(8, time.Now)
	t.Cleanup(func() { journal = prev })
	dev, _ := newYangPushTestDevice(t)
	c := newYPCollector(t)
	e, err := NewYangPushExporter(dev, &DeviceYangPushConfig{Collector: c.addr(), SegmentSize: defaultYangPushSegmentSize}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	calls := 0
	s := ypSend{sub: 11, kind: "push-change-update", cause: journalCauseStateChange,
		ifaces: func() []JournalInterface { calls++; return nil }}
	if !e.send(time.Now(), s, []byte(`{}`)) {
		t.Fatal("send failed")
	}
	c.mustNext(t)
	if calls != 0 {
		t.Fatalf("ifaces called %d times with the journal off", calls)
	}
	journal.Start()
	if !e.send(time.Now(), s, []byte(`{}`)) {
		t.Fatal("send failed")
	}
	if rows, _ := journal.Rows(0, 8); calls != 1 || len(rows) != 1 {
		t.Fatalf("journal on: ifaces called %d times, %d rows; want 1 and 1", calls, len(rows))
	}
}
