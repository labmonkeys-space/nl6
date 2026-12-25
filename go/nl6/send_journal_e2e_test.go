/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// send_journal_e2e_test.go checks that one interface transition shows the
// same way in the three places a test kit reads: the journal rows of the
// trap, syslog and YANG-Push sends, and the fleet snapshot. It swaps the
// global manager and the journal, so it is not parallel.

// One interface transition is visible in all three places a test kit reads.
func TestJournalEndToEndInterfaceDown(t *testing.T) {
	const idx = 3
	fleet := newJournalE2EFleet(t, idx)
	mgr, fc, ip := fleet.mgr, fleet.fc, fleet.ip

	if w := postJournal(`{"enabled": true}`); w.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/journal = %d: %s", w.Code, w.Body.String())
	}

	// What the REST oper-status handler does for {"status": "DOWN"}.
	if _, err := mgr.mutateInterfaceState(ip, idx, true, OperDown, 0); err != nil {
		t.Fatalf("mutateInterfaceState: %v", err)
	}

	// The trap and syslog rows exist now; the YANG-Push row comes from the
	// exporter's run goroutine.
	rows := pollJournal(t, "", 3)
	if len(rows) != 3 {
		t.Fatalf("journal holds %d rows, want 3: %+v", len(rows), rows)
	}

	byProto := map[string]JournalRow{}
	for i, row := range rows {
		if _, dup := byProto[row.Protocol]; dup {
			t.Fatalf("two %s rows: %+v", row.Protocol, rows)
		}
		byProto[row.Protocol] = row
		if i > 0 && row.Seq <= rows[i-1].Seq {
			t.Errorf("row %d seq %d does not rise after %d", i, row.Seq, rows[i-1].Seq)
		}
		if row.Device != ip || row.Cause != journalCauseStateChange || row.Outcome != journalSent {
			t.Errorf("%s row = device %s cause %s outcome %s, want %s %s %s",
				row.Protocol, row.Device, row.Cause, row.Outcome, ip, journalCauseStateChange, journalSent)
		}
		if len(row.ID.Interfaces) != 1 {
			t.Fatalf("%s row names %d interfaces, want 1: %+v", row.Protocol, len(row.ID.Interfaces), row.ID)
		}
		ifc := row.ID.Interfaces[0]
		if ifc.IfIndex != idx || ifc.OperStatus != "down" {
			t.Errorf("%s row interface = %+v, want if_index %d oper_status down", row.Protocol, ifc, idx)
		}
	}
	for _, p := range []string{journalProtoTrap, journalProtoSyslog, journalProtoYangPush} {
		if _, ok := byProto[p]; !ok {
			t.Fatalf("no %s row: %+v", p, rows)
		}
	}
	if k := byProto[journalProtoYangPush].ID.Kind; k != "push-change-update" {
		t.Errorf("yang-push row kind = %q, want push-change-update", k)
	}
	name := byProto[journalProtoTrap].ID.Interfaces[0].IfName
	if name == "" {
		t.Fatal("trap row has an empty if_name")
	}
	for _, p := range []string{journalProtoSyslog, journalProtoYangPush} {
		if got := byProto[p].ID.Interfaces[0].IfName; got != name {
			t.Errorf("%s row if_name = %q, trap row has %q", p, got, name)
		}
	}

	// Prove nothing else is coming before counting. Advancing the fake clock
	// past the dampening period and to the subscription 8 tick makes the
	// YANG-Push run loop send one periodic push-update. The loop handles its
	// work in order, so once that row exists any late change update or second
	// state-change send would be in the journal too.
	fc.Advance(ypFirstTick)
	all := pollJournal(t, "", 4)
	if len(all) != 4 {
		t.Fatalf("journal holds %d rows after the periodic push, want 4: %+v", len(all), all)
	}
	if p := all[3]; p.Protocol != journalProtoYangPush || p.Cause != journalCausePeriodic || p.ID.Kind != "push-update" {
		t.Fatalf("fourth row = %+v, want the periodic yang-push push-update", p)
	}
	for i := range rows {
		if all[i].Seq != rows[i].Seq {
			t.Fatalf("row %d changed between reads: %+v, then %+v", i, rows[i], all[i])
		}
	}

	// The snapshot shows the same interface down under the same name.
	rr := httptest.NewRecorder()
	fleetSnapshotHandler(rr, httptest.NewRequest(http.MethodGet, "/api/v1/snapshot", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/snapshot = %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Data fleetSnapshot `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	snap := resp.Data
	var found *snapshotInterface
	for _, d := range snap.Devices {
		if d.IP != ip {
			continue
		}
		for i := range d.Interfaces {
			if d.Interfaces[i].IfIndex == idx {
				found = &d.Interfaces[i]
			}
		}
	}
	if found == nil {
		t.Fatalf("snapshot has no if_index %d on %s: %s", idx, ip, rr.Body.String())
	}
	if found.OperStatus != "down" || found.IfName != name {
		t.Errorf("snapshot interface = %+v, want oper_status down and if_name %q", *found, name)
	}

	// Nothing follows the last row.
	last := strconv.FormatUint(all[len(all)-1].Seq, 10)
	if after := pollJournal(t, "?since="+last, 0); len(after) != 0 {
		t.Errorf("GET /api/v1/journal?since=%s returned %d rows, want 0: %+v", last, len(after), after)
	}
}

// journalE2EFleet is one huawei_ne8000 with trap, syslog and YANG-Push
// exporters wired to local sinks, ready for the journal to be switched on.
type journalE2EFleet struct {
	dev *DeviceSimulator
	mgr *SimulatorManager
	fc  *ypFakeClock
	ip  string
}

// newJournalE2EFleet builds the fleet, swaps the global manager and the
// journal for the test, and requires interface idx to be admin and oper up.
func newJournalE2EFleet(t *testing.T, idx int) journalE2EFleet {
	t.Helper()
	swapJournal(t)

	// A huawei_ne8000 device: it has a state engine and streams YANG-Push.
	dev, st := newYangPushTestDevice(t)
	dev.running = true
	dev.sysName = "ne8000-sim"
	ip := dev.IP.String()
	if st.OperStatus(idx) != OperUp || st.AdminStatus(idx) != AdminUp {
		t.Fatalf("interface %d is not admin and oper up", idx)
	}

	mgr := newTestManager()
	mgr.devices[dev.ID] = dev
	mgr.mu.Lock()
	mgr.indexDeviceByIP(dev)
	mgr.mu.Unlock()
	trapCat, err := LoadEmbeddedCatalog()
	if err != nil {
		t.Fatal(err)
	}
	syslogCat, err := LoadEmbeddedSyslogCatalog()
	if err != nil {
		t.Fatal(err)
	}
	mgr.trapCatalog, mgr.syslogCatalog = trapCat, syslogCat
	t.Cleanup(swapGlobalManager(mgr))

	// Trap and syslog exporters to local UDP sinks, built by hand with the
	// production name functions (as startDeviceTrapExporter and the syslog
	// attach pass them).
	trapSink := newMockCollector(t, false)
	t.Cleanup(trapSink.Close)
	tx := NewTrapExporter(TrapExporterOptions{
		DeviceIP:        dev.IP,
		Community:       "public",
		Mode:            TrapModeTrap,
		Collector:       trapSink.addr,
		CollectorStr:    trapSink.addr.String(),
		IfIndexFn:       deviceIfIndexFn(dev),
		IfNameFn:        deviceIfNameFn(dev),
		IfAdminStatusFn: deviceIfAdminStatusFn(dev),
		SysName:         dev.sysName,
	})
	tx.SetConn(openTestUDPConn(t))
	t.Cleanup(func() { _ = tx.Close() })

	syslogSink, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syslogSink.Close() })
	syslogAddr := syslogSink.LocalAddr().(*net.UDPAddr)
	sx := NewSyslogExporter(SyslogExporterOptions{
		DeviceIP:        dev.IP,
		Encoder:         &RFC5424Encoder{},
		Collector:       syslogAddr,
		CollectorStr:    syslogAddr.String(),
		SysName:         dev.sysName,
		IfIndexFn:       deviceIfIndexFn(dev),
		IfNameFn:        deviceIfNameFn(dev),
		IfAdminStatusFn: deviceIfAdminStatusFn(dev),
	})
	sx.SetConn(openTestUDPConn(t))
	t.Cleanup(func() { _ = sx.Close() })

	dev.mu.Lock()
	dev.trapExporter, dev.syslogExporter = tx, sx
	dev.mu.Unlock()
	mgr.wireStateNotify(dev)

	// The YANG-Push exporter sends its start burst before it arms its timers,
	// so once they are armed no start row can land in the journal.
	ypSink := newYPCollector(t)
	_, fc := startYangPushTest(t, dev, ypSink.addr())
	readStart(t, ypSink)
	waitArmed(t, fc)

	return journalE2EFleet{dev: dev, mgr: mgr, fc: fc, ip: ip}
}

// pollJournal reads GET /api/v1/journal with query until it holds at least
// want rows or 3 s pass, and returns the rows of the last read.
func pollJournal(t *testing.T, query string, want int) []JournalRow {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		rows := decodeJournalGet(t, getJournal(query)).Data.Rows
		if len(rows) >= want || time.Now().After(deadline) {
			return rows
		}
		time.Sleep(5 * time.Millisecond)
	}
}
