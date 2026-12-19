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
	"fmt"
	"net"
	"slices"
	"strconv"
	"time"
)

// sixwindPublisher is 6wind_vrouter, modelled on the 6WIND vRouter captured at
// the IETF 127 hackathon. It sends the start burst and the periodic pushes and
// no push-change-update, because no capture of one exists. Every device sends
// publisher id 0, as captured.
var sixwindPublisher = ypPublisher{
	Subs:                sixwindSubs,
	PublisherID:         func(net.IP) uint32 { return 0 },
	Timestamp:           func(t time.Time) string { return t.UTC().Format(sixwindTimestampLayout) },
	FirstSegShortfall:   0,
	SubscriptionStarted: sixwindSubscriptionStarted,
	PushUpdate:          sixwindPushUpdate,
}

// sixwindTimestampLayout is the captured date-and-time form of event-time and
// the observation timestamp: nanoseconds and an explicit +00:00 offset.
const sixwindTimestampLayout = "2006-01-02T15:04:05.000000000+00:00"

// sixwindContentID is the captured yang-library content-id 0x3980436b, which
// the device writes in decimal.
const sixwindContentID = "964707179"

// sixwindSubs lists subscriptions 100 to 104 and 106 as the captured device
// configures them. The periodic ones fire 0 s (101), 4 s (106) and 6 s (103)
// after the anchor-aligned minute, the offsets of the capture's first cycle.
var sixwindSubs = []ypSub{
	{ID: 100, XPath: ypXPathInterface, DampeningCs: ypDampeningCs, SyncAtStart: true, Source: ypSourceInterfaces},
	{ID: 101, XPath: ypXPathStatistics, Periodic: true, PeriodCs: 6000, Anchor: ypAnchor, Source: ypSourceInterfaceStats},
	{ID: 102, XPath: "/ietf-hardware:hardware", DampeningCs: ypDampeningCs, SyncAtStart: true, Source: ypSourceHardware},
	{ID: 103, XPath: "/ietf-hardware:hardware/component/sensor-data", Periodic: true, PeriodCs: 6000, Anchor: ypAnchor,
		Offset: 6 * time.Second, Source: ypSourceSensorData},
	{ID: 104, XPath: "/ietf-alarms:alarms/alarm-list", DampeningCs: ypDampeningCs, SyncAtStart: true, Source: ypSourceAlarms},
	{ID: 106, XPath: "/vrouter:state/vrouter-tracker:tracker/icmp-rtt", Periodic: true, PeriodCs: 6000, Anchor: ypAnchor,
		Offset: 4 * time.Second, Source: ypSourceStatic},
}

// sixwindModuleVersions is the module-version list of each subscription's
// subscription-started, in captured order.
var sixwindModuleVersions = map[uint32][][2]string{
	100: {{"ietf-interfaces", "2018-02-20"}},
	101: {{"ietf-interfaces", "2018-02-20"}},
	102: {{"ietf-hardware", "2018-03-13"}},
	103: {{"ietf-hardware", "2018-03-13"}},
	104: {{"ietf-alarms", "2019-09-11"}},
	106: {{"vrouter-pm", "2023-11-28"}, {"vrouter-tracker", "2023-10-26"}, {"vrouter", "2022-08-01"}},
}

// sixwindSubscriptionStarted encodes the contents of a subscription-started in
// the captured leaf set and order: no transport leaf, the on-change or periodic
// container before the module versions, and the content-id in decimal.
func sixwindSubscriptionStarted(e *YangPushExporter, s ypSub) []byte {
	var b bytes.Buffer
	b.WriteString(`{"ietf-subscribed-notifications:subscription-started":{"id":`)
	b.WriteString(strconv.FormatUint(uint64(s.ID), 10))
	b.WriteString(`,"ietf-yang-push:datastore":"ietf-datastores:operational","ietf-yang-push:datastore-xpath-filter":`)
	ypStr(&b, s.XPath)
	b.WriteString(`,"encoding":"encode-json","ietf-distributed-notif:message-publisher-id":[`)
	b.WriteString(strconv.FormatUint(uint64(e.pubID), 10))
	b.WriteString(`]`)
	if s.Periodic {
		b.WriteString(`,"ietf-yang-push:periodic":{"period":` + strconv.FormatUint(uint64(s.PeriodCs), 10) + `,"anchor-time":`)
		ypStr(&b, s.Anchor.UTC().Format("2006-01-02T15:04:05+00:00"))
		b.WriteString(`}`)
	} else {
		b.WriteString(`,"ietf-yang-push:on-change":{"dampening-period":` + strconv.FormatUint(uint64(s.DampeningCs), 10) +
			`,"sync-on-start":` + strconv.FormatBool(s.SyncAtStart) + `}`)
	}
	b.WriteString(`,"ietf-yang-push-revision:module-version":[`)
	for i, m := range sixwindModuleVersions[s.ID] {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"name":`)
		ypStr(&b, m[0])
		b.WriteString(`,"revision":`)
		ypStr(&b, m[1])
		b.WriteByte('}')
	}
	b.WriteString(`],"ietf-yang-push-revision:yang-library-content-id":"` + sixwindContentID + `"}}`)
	return b.Bytes()
}

// sixwindPushUpdate encodes the contents of a push-update of s read at obs, in
// the captured member order. The device reports current-accounting for every
// push-update, the on-change sync included.
func sixwindPushUpdate(e *YangPushExporter, s ypSub, obs time.Time) []byte {
	var b bytes.Buffer
	b.WriteString(`{"ietf-yang-push:push-update":{"id":`)
	b.WriteString(strconv.FormatUint(uint64(s.ID), 10))
	b.WriteString(`,"datastore-contents":`)
	b.Write(sixwindDatastoreContents(e, s, obs))
	b.WriteString(`,"ietf-distributed-notif:message-publisher-id":`)
	b.WriteString(strconv.FormatUint(uint64(e.pubID), 10))
	b.WriteString(`,"ietf-yp-observation:timestamp":`)
	ypStr(&b, obs.UTC().Format(sixwindTimestampLayout))
	b.WriteString(`,"ietf-yp-observation:point-in-time":"current-accounting"}}`)
	return b.Bytes()
}

// sixwindDatastoreContents reads the subtree s names at obs.
func sixwindDatastoreContents(e *YangPushExporter, s ypSub, obs time.Time) []byte {
	switch s.Source {
	case ypSourceInterfaces, ypSourceInterfaceStats:
		return sixwindInterfaces(e.interfaces(obs), s.Source == ypSourceInterfaceStats)
	case ypSourceHardware:
		return encodeHardwareTree(hardwareAt(e.dev, obs))
	case ypSourceSensorData:
		return encodeSensorData(hardwareAt(e.dev, obs))
	case ypSourceAlarms:
		return sixwindAlarmsPayload(e)
	case ypSourceStatic:
		return sixwindTracker
	}
	panic(fmt.Sprintf("6wind_vrouter subscription %d: no encoder for source %d", s.ID, s.Source))
}

// sixwindInterfaces encodes every interface in ifIndex order: the leaves of the
// captured entry (name, type, enabled, oper-status, if-index, phys-address) or,
// for stats, the name and the statistics container.
func sixwindInterfaces(ifs []ypIface, stats bool) []byte {
	ifs = slices.Clone(ifs)
	slices.SortFunc(ifs, func(a, b ypIface) int { return cmp.Compare(a.IfIndex, b.IfIndex) })
	var b bytes.Buffer
	b.WriteString(`{"ietf-interfaces:interfaces":{"interface":[`)
	for n, i := range ifs {
		if n > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"name":`)
		ypStr(&b, i.Name)
		if stats {
			b.WriteByte(',')
			ypStatistics(&b, i)
		} else {
			b.WriteString(`,"type":`)
			ypStr(&b, i.Type)
			b.WriteString(`,"enabled":` + strconv.FormatBool(i.Enabled) + `,"oper-status":`)
			ypStr(&b, i.Oper)
			b.WriteString(`,"if-index":` + strconv.Itoa(i.IfIndex))
			if i.PhysAddress != "" {
				b.WriteString(`,"phys-address":`)
				ypStr(&b, i.PhysAddress)
			}
		}
		b.WriteByte('}')
	}
	b.WriteString(`]}}`)
	return b.Bytes()
}

// The captured static data, cut from the IETF 127 hackathon capture of a
// 6WIND vRouter (network-analytics/ietf-network-analytics-document-status,
// 127/Hackathon/yangpush-publisher/6wind-6wnos/), used under Apache-2.0:
// the nine service alarms of the subscription 104 push-update and the
// datastore-contents of subscription 106.
var (
	//go:embed yangpush_6wind_data/alarms-service.json
	sixwindServiceAlarmsJSON []byte
	//go:embed yangpush_6wind_data/tracker.json
	sixwindTrackerJSON []byte
)

// sixwindTracker is the captured tracker, sent unchanged in every push.
var sixwindTracker = mustCompactJSON(sixwindTrackerJSON)

// sixwindServiceAlarms is the captured service alarms, compact, and the latest
// last-changed among them.
var sixwindServiceAlarms, sixwindServiceAlarmsChanged = mustServiceAlarms(sixwindServiceAlarmsJSON)

// sixwindAlarmTimeLayout is the captured alarm date-and-time form:
// microseconds and an explicit +00:00 offset.
const sixwindAlarmTimeLayout = "2006-01-02T15:04:05.000000+00:00"

// sixwindAlarmsPayload encodes the alarm-list datastore-contents: the captured
// service alarms, then one link alarm per interface read from the interface
// state, with number-of-alarms and last-changed computed over all of them.
// The interface state has no read at an instant, so the alarms are the
// current state whatever the observation time of the push.
func sixwindAlarmsPayload(e *YangPushExporter) []byte {
	link, linkChanged := sixwindLinkAlarms(e.dev)
	alarms := append(slices.Clone(sixwindServiceAlarms), link...)
	changed := sixwindServiceAlarmsChanged
	if linkChanged.After(changed) {
		changed = linkChanged
	}
	var b bytes.Buffer
	b.WriteString(`{"ietf-alarms:alarms":{"alarm-list":{"number-of-alarms":`)
	b.WriteString(strconv.Itoa(len(alarms)))
	b.WriteString(`,"last-changed":`)
	ypStr(&b, sixwindAlarmTime(changed))
	b.WriteString(`,"alarm":[`)
	b.Write(bytes.Join(alarms, []byte{','}))
	b.WriteString(`]}}}`)
	return b.Bytes()
}

// mustCompactJSON compacts embedded JSON, member order kept. Embedded data is
// fixed at build time, so a bad file is a build defect and panics.
func mustCompactJSON(raw []byte) []byte {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		panic(fmt.Sprintf("6wind_vrouter embedded JSON: %v", err))
	}
	return b.Bytes()
}

// mustServiceAlarms splits the embedded alarm array into compact alarms and
// returns the latest last-changed among them.
func mustServiceAlarms(raw []byte) ([][]byte, time.Time) {
	var alarms []json.RawMessage
	if err := json.Unmarshal(raw, &alarms); err != nil {
		panic(fmt.Sprintf("6wind_vrouter service alarms: %v", err))
	}
	out := make([][]byte, 0, len(alarms))
	var latest time.Time
	for _, a := range alarms {
		var v struct {
			LastChanged time.Time `json:"last-changed"`
		}
		if err := json.Unmarshal(a, &v); err != nil {
			panic(fmt.Sprintf("6wind_vrouter service alarm: %v", err))
		}
		if v.LastChanged.After(latest) {
			latest = v.LastChanged
		}
		out = append(out, mustCompactJSON(a))
	}
	return out, latest
}
