/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// sixwindAlarm is the decoded form of one alarm of the alarm-list.
type sixwindAlarm struct {
	Resource    string `json:"resource"`
	TypeID      string `json:"alarm-type-id"`
	Qualifier   string `json:"alarm-type-qualifier"`
	TimeCreated string `json:"time-created"`
	IsCleared   bool   `json:"is-cleared"`
	LastRaised  string `json:"last-raised"`
	LastChanged string `json:"last-changed"`
	Severity    string `json:"perceived-severity"`
	Text        string `json:"alarm-text"`
	Status      []struct {
		Time     string `json:"time"`
		Severity string `json:"perceived-severity"`
		Text     string `json:"alarm-text"`
	} `json:"status-change"`
}

// sixwindAlarmList decodes the alarm-list that dev would send at obs.
func sixwindAlarmList(t *testing.T, dev *DeviceSimulator) (n int, changed string, alarms []sixwindAlarm) {
	t.Helper()
	e := &YangPushExporter{dev: dev}
	var v struct {
		Alarms struct {
			List struct {
				N       int            `json:"number-of-alarms"`
				Changed string         `json:"last-changed"`
				Alarm   []sixwindAlarm `json:"alarm"`
			} `json:"alarm-list"`
		} `json:"ietf-alarms:alarms"`
	}
	if err := json.Unmarshal(sixwindAlarmsPayload(e), &v); err != nil {
		t.Fatalf("alarm payload: %v", err)
	}
	return v.Alarms.List.N, v.Alarms.List.Changed, v.Alarms.List.Alarm
}

func sixwindLinkAlarmOf(t *testing.T, dev *DeviceSimulator, name string) sixwindAlarm {
	t.Helper()
	_, _, alarms := sixwindAlarmList(t, dev)
	for _, a := range alarms {
		if a.TypeID == "vrouter-alarm:link-alarm" && strings.Contains(a.Resource, `[name="`+name+`"]`) {
			return a
		}
	}
	t.Fatalf("no link alarm for %s", name)
	return sixwindAlarm{}
}

func TestSixwindLinkAlarmCleared(t *testing.T) {
	dev, st := newSixwindTestDevice(t)
	a := sixwindLinkAlarmOf(t, dev, "ens192")
	changed := time.Unix(0, int64(st.Snapshot(sixwindIfIndex(t, dev, "ens192")).LastChangeNs)).UTC().Format(sixwindAlarmTimeLayout)
	text := "The ens192 physical is up as configured in vrf main."
	if a.Resource != `/vrf[name="main"]/interface/physical[name="ens192"]/enabled` {
		t.Errorf("resource = %s", a.Resource)
	}
	if a.Qualifier != "physical" || !a.IsCleared || a.Severity != "major" || a.Text != text {
		t.Errorf("alarm = %+v", a)
	}
	if len(a.Status) != 1 || a.Status[0].Time != changed || a.Status[0].Severity != "cleared" || a.Status[0].Text != text {
		t.Errorf("status-change = %+v, want one cleared entry at %s", a.Status, changed)
	}
}

func TestSixwindLinkAlarmRaised(t *testing.T) {
	dev, st := newSixwindTestDevice(t)
	ypSetLink(st, sixwindIfIndex(t, dev, "vlan-589"), OperDown)
	ypSetLink(st, sixwindIfIndex(t, dev, "ens224"), OperDown)
	a := sixwindLinkAlarmOf(t, dev, "vlan-589")
	text := "The vlan-589 vlan is down when configured up in vrf main l3vrf A9."
	if !strings.HasPrefix(a.Resource, `/vrf[name="main"]/l3vrf[name="A9"]`) {
		t.Errorf("resource = %s", a.Resource)
	}
	if a.IsCleared || a.Severity != "major" || a.Text != text {
		t.Errorf("alarm = %+v", a)
	}
	if len(a.Status) != 1 || a.Status[0].Severity != "major" || a.Status[0].Text != text {
		t.Errorf("status-change = %+v, want one major entry", a.Status)
	}
	hw := string(encodeHardwareTree(hardwareAt(dev, time.Now())))
	i := strings.Index(hw, `"ens224"`)
	if i < 0 || !strings.Contains(hw[i:i+300], `"oper-state":"disabled"`) {
		t.Errorf("102 does not show ens224 disabled: %.400s", hw[max(i, 0):])
	}
}

func TestSixwindLinkAlarmAdminDown(t *testing.T) {
	dev, st := newSixwindTestDevice(t)
	st.ApplyAdminStatus(sixwindIfIndex(t, dev, "ens160"), AdminDown)
	a := sixwindLinkAlarmOf(t, dev, "ens160")
	if !a.IsCleared || a.Text != "The ens160 physical is down as configured in vrf MGMT-VRF." {
		t.Errorf("alarm = %+v", a)
	}
}

func TestSixwindAlarmList(t *testing.T) {
	dev, st := newSixwindTestDevice(t)
	dev.boot = newBootClock(time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC))
	ypSetLink(st, sixwindIfIndex(t, dev, "vlan-583"), OperDown)
	n, changed, alarms := sixwindAlarmList(t, dev)
	if n != 20 || len(alarms) != 20 {
		t.Fatalf("number-of-alarms = %d, alarms = %d, want 20", n, len(alarms))
	}
	var latest string
	for _, a := range alarms {
		if a.LastChanged > latest {
			latest = a.LastChanged
		}
	}
	if changed != latest {
		t.Errorf("list last-changed = %s, want the latest %s", changed, latest)
	}
	idx := sixwindIfIndex(t, dev, "vlan-583")
	last := time.Unix(0, int64(st.Snapshot(idx).LastChangeNs)).UTC().Format(sixwindAlarmTimeLayout)
	a := sixwindLinkAlarmOf(t, dev, "vlan-583")
	if a.TimeCreated != dev.boot.Instant().Format(sixwindAlarmTimeLayout) || a.LastRaised != last || a.LastChanged != last {
		t.Errorf("instants = %s %s %s, want boot and %s", a.TimeCreated, a.LastRaised, a.LastChanged, last)
	}
}
