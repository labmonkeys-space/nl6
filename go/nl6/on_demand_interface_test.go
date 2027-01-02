/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// onDemandDownIf is the only interface of the exporters below that is admin
// down. The exporters never draw it, so a message that calls it up took the
// status of another interface.
const onDemandDownIf = 11

func onDemandAdmin(ifIndex int) uint8 {
	if ifIndex == onDemandDownIf {
		return AdminDown
	}
	return AdminUp
}

// inWindowPart is the handle of a device in a scenario window, where a fire
// takes another branch of the funnel than outside one.
func inWindowPart() *scenarioPart {
	gate := &atomic.Pointer[gateState]{}
	now := time.Now()
	gate.Store(&gateState{phase: phaseRunning, t0: now.Add(-time.Minute), t1: now.Add(time.Hour)})
	return &scenarioPart{gate: gate, ledger: &ledgerEntry{}, drain: &drainGate{}, now: time.Now}
}

// An on-demand trap with an IfIndex override describes that interface in
// every interface field, and an explicit override of a field still wins.
func TestTrapOnDemandOverrideDescribesThatInterface(t *testing.T) {
	cat, err := parseCatalog([]byte(`{"traps":[{"name":"probe","snmpTrapOID":"1.3.6.1.6.3.1.1.5.3","varbinds":[
		{"oid":"1.3.6.1.2.1.2.2.1.1.{{.IfIndex}}","type":"integer","value":"{{.IfIndex}}"},
		{"oid":"1.3.6.1.2.1.2.2.1.7.{{.IfIndex}}","type":"integer","value":"{{.IfAdminStatus}}"},
		{"oid":"1.3.6.1.2.1.2.2.1.2.{{.IfIndex}}","type":"octet-string","value":"{{.IfName}}"}]}]}`), "<test>")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		overrides map[string]string
		part      *scenarioPart
		admin     int
		ifName    string
	}{
		{"ifIndex alone", map[string]string{"IfIndex": "11"}, nil, 2, "Gi0/11"},
		{"in a scenario window", map[string]string{"IfIndex": "11"}, inWindowPart(), 2, "Gi0/11"},
		{"explicit name wins", map[string]string{"IfIndex": "11", "IfName": "xe-0/0/11"}, nil, 2, "xe-0/0/11"},
		{"explicit status wins", map[string]string{"IfIndex": "11", "IfAdminStatus": "1"}, nil, 1, "Gi0/11"},
		// The trap override parser reads the leading digits.
		{"trailing text", map[string]string{"IfIndex": "11x"}, nil, 2, "Gi0/11"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, sink := wireTrapExporter(t)
			e.ifAdminStatusFn = onDemandAdmin
			e.scenPart.Store(tc.part)
			if e.Fire(cat.ByName["probe"], tc.overrides) == 0 {
				t.Fatal("Fire returned 0")
			}
			buf := make([]byte, 2048)
			_ = sink.SetReadDeadline(time.Now().Add(2 * time.Second))
			n, err := sink.Read(buf)
			if err != nil {
				t.Fatal(err)
			}
			vbs := decodeV2cNotification(t, buf[:n]).Varbinds[2:]
			got := fmt.Sprintf("%s=%d %s=%s", vbs[1].OID, vbs[1].RawValue[0], vbs[2].OID, vbs[2].RawValue)
			want := fmt.Sprintf(".1.3.6.1.2.1.2.2.1.7.11=%d .1.3.6.1.2.1.2.2.1.2.11=%s", tc.admin, tc.ifName)
			if got != want {
				t.Errorf("wire carries %s\nwant         %s", got, want)
			}
		})
	}
	// The interface of an event wins over an override.
	if got := (fireOrigin{ifIndex: 5}).interfaceFor(map[string]string{"IfIndex": "11"}, parseIntField, nil); got != 5 {
		t.Errorf("the templates describe interface %d, want 5, the one of the event", got)
	}
	// An override that names no interface leaves the draw in place.
	for _, v := range []string{"0", "-3", "abc"} {
		if got := (fireOrigin{}).interfaceFor(map[string]string{"IfIndex": v}, parseIntField, func() int { return 7 }); got != 7 {
			t.Errorf("IfIndex %q: the templates describe interface %d, want the drawn 7", v, got)
		}
	}
}

// The syslog counterpart.
func TestSyslogOnDemandOverrideDescribesThatInterface(t *testing.T) {
	cat, err := parseSyslogCatalog([]byte(`{"entries":[{"name":"probe","facility":"local7","severity":"notice",
		"appName":"PROBE","template":"probe {{.IfIndex}} {{.IfName}} {{.IfAdminStatus}}"}]}`), "<test>")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		overrides map[string]string
		part      *scenarioPart
		want      string
	}{
		{"ifIndex alone", map[string]string{"IfIndex": "11"}, nil, "probe 11 GigabitEthernet0/11 down(2)"},
		{"in a scenario window", map[string]string{"IfIndex": "11"}, inWindowPart(), "probe 11 GigabitEthernet0/11 down(2)"},
		{"explicit name wins", map[string]string{"IfIndex": "11", "IfName": "xe-0/0/11"}, nil, "probe 11 xe-0/0/11 down(2)"},
		{"explicit status wins", map[string]string{"IfIndex": "11", "IfAdminStatus": "up(1)"}, nil, "probe 11 GigabitEthernet0/11 up(1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, pdus := wireSyslogExporter(t)
			j := startedJournal(t)
			e.ifAdminStatusFn = onDemandAdmin
			e.scenPart.Store(tc.part)
			if err := e.Fire(cat.ByName["probe"], tc.overrides); err != nil {
				t.Fatal(err)
			}
			if pdu := (*pdus)[0]; !strings.HasSuffix(pdu, " "+tc.want) {
				t.Errorf("datagram %q does not end with %q", pdu, tc.want)
			}
			want := []JournalInterface{{IfIndex: 11, IfName: strings.Fields(tc.want)[2]}}
			if got := onlyRow(t, j).ID.Interfaces; !reflect.DeepEqual(got, want) {
				t.Errorf("journal row lists %+v, want %+v", got, want)
			}
		})
	}
}
