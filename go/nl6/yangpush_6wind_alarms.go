/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

// sixwindInterface places one interface in the vRouter's VRF tree: its kind
// (physical, vlan or loopback), its VRF and, when it sits under an l3vrf, that
// l3vrf. The 6WIND link alarms name an interface by this path.
type sixwindInterface struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	VRF   string `json:"vrf"`
	L3VRF string `json:"l3vrf"`
}

//go:embed yangpush_6wind_data/interfaces.json
var sixwindInterfacesJSON []byte

// sixwindInterfaceTable is the interface table, one entry per interface of the
// device type, in alarm order.
var sixwindInterfaceTable = mustSixwindInterfaces(sixwindInterfacesJSON)

func mustSixwindInterfaces(raw []byte) []sixwindInterface {
	var out []sixwindInterface
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("6wind_vrouter interface table: %v", err))
	}
	return out
}

// resource is the alarm resource path of the interface's enabled leaf.
func (i sixwindInterface) resource() string {
	return i.vrfPath() + "/interface/" + i.Kind + `[name="` + i.Name + `"]/enabled`
}

func (i sixwindInterface) vrfPath() string {
	p := `/vrf[name="` + i.VRF + `"]`
	if i.L3VRF != "" {
		p += `/l3vrf[name="` + i.L3VRF + `"]`
	}
	return p
}

// location is the place an alarm text names: "vrf main" or "vrf main l3vrf A9".
func (i sixwindInterface) location() string {
	if i.L3VRF != "" {
		return "vrf " + i.VRF + " l3vrf " + i.L3VRF
	}
	return "vrf " + i.VRF
}

// sixwindLinkAlarms returns one link alarm per interface of the table that dev
// has, each a compact JSON object, and the latest last-changed among them. An
// alarm is raised while the interface is configured up and is not up, and
// cleared otherwise. It carries one status-change entry, the latest.
func sixwindLinkAlarms(dev *DeviceSimulator) ([][]byte, time.Time) {
	if dev.metricsCycler == nil {
		return nil, time.Time{}
	}
	ic := dev.metricsCycler.ifCounters.Load()
	if ic == nil || ic.State() == nil {
		return nil, time.Time{}
	}
	byName := map[string]int{}
	for _, idx := range ic.IfIndices() {
		byName[devIfDescr(dev, idx)] = idx
	}
	var alarms [][]byte
	var latest time.Time
	for _, ifc := range sixwindInterfaceTable {
		idx, ok := byName[ifc.Name]
		if !ok {
			continue
		}
		snap := ic.State().Snapshot(idx)
		changed := time.Unix(0, int64(snap.LastChangeNs))
		if changed.After(latest) {
			latest = changed
		}
		alarms = append(alarms, sixwindLinkAlarm(ifc, snap, dev.boot.Instant(), changed))
	}
	return alarms, latest
}

// sixwindLinkAlarm encodes one alarm in the captured member order. A cleared
// alarm keeps severity major, as captured.
func sixwindLinkAlarm(ifc sixwindInterface, snap StateSnapshot, boot, changed time.Time) []byte {
	adminUp := snap.Admin == AdminUp
	raised := adminUp && snap.Oper != OperUp
	state := "up"
	if snap.Oper != OperUp {
		state = "down"
	}
	text := fmt.Sprintf("The %s %s is %s as configured in %s.", ifc.Name, ifc.Kind, state, ifc.location())
	statusSeverity := "cleared"
	if raised {
		text = fmt.Sprintf("The %s %s is down when configured up in %s.", ifc.Name, ifc.Kind, ifc.location())
		statusSeverity = "major"
	}
	at := sixwindAlarmTime(changed)
	var b bytes.Buffer
	b.WriteString(`{"resource":`)
	ypStr(&b, ifc.resource())
	b.WriteString(`,"alarm-type-id":"vrouter-alarm:link-alarm","alarm-type-qualifier":`)
	ypStr(&b, ifc.Kind)
	b.WriteString(`,"time-created":"` + sixwindAlarmTime(boot) + `","is-cleared":`)
	b.WriteString(strconv.FormatBool(!raised))
	b.WriteString(`,"last-raised":"` + at + `","last-changed":"` + at + `","perceived-severity":"major","alarm-text":`)
	ypStr(&b, text)
	b.WriteString(`,"status-change":[{"time":"` + at + `","perceived-severity":"` + statusSeverity + `","alarm-text":`)
	ypStr(&b, text)
	b.WriteString(`}]}`)
	return b.Bytes()
}

// sixwindAlarmTime formats t in the captured alarm date-and-time form.
func sixwindAlarmTime(t time.Time) string {
	return t.UTC().Format(sixwindAlarmTimeLayout)
}
