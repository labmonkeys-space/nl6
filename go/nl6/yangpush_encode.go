/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// ypSub describes one YANG-Push subscription a simulated device serves.
type ypSub struct {
	ID               uint32
	XPath, FilterRef string
	Periodic         bool
	PeriodCs         uint32
	Anchor           time.Time
	// Offset shifts a periodic subscription's grid past Anchor.
	Offset time.Duration
	// DampeningCs is an on-change subscription's dampening period in
	// centiseconds.
	DampeningCs uint32
	// SyncAtStart sends a sync push-update in the start burst. It says nothing
	// about the sync-on-start leaf on the wire.
	SyncAtStart bool
	Source      ypSource
}

const (
	ypXPathStatistics = "/ietf-interfaces:interfaces/interface/statistics"
	ypXPathInterface  = "/ietf-interfaces:interfaces/interface"
)

// ypDampeningCs is the on-change dampening period in centiseconds, as the
// captured device configures it.
const ypDampeningCs = 500

var ypAnchor = time.Date(2025, 1, 1, 0, 0, 30, 0, time.UTC)

// Indexes into vrpSubs, which lists the subscriptions in announcement order.
const (
	vrpSubPeriodic  = iota // 6
	vrpSubStats            // 8
	vrpSubOnChange         // 11
	vrpSubPeriodic2        // 12
)

// vrpSubs lists the subscriptions a NE8000 model exposes: ids 6, 8, 11 and 12.
// Within a period 8 fires at the anchor, 6 one second later and 12 two
// seconds later. 11 sends its sync push-update in the start burst.
var vrpSubs = []ypSub{
	{ID: 6, XPath: ypXPathInterface, FilterRef: "STATSINTERFACE", Periodic: true, PeriodCs: 6000, Anchor: ypAnchor, Offset: 1 * time.Second, Source: ypSourceInterfaces},
	{ID: 8, XPath: ypXPathStatistics, FilterRef: "STATEINTERFACE2", Periodic: true, PeriodCs: 6000, Anchor: ypAnchor, Source: ypSourceInterfaceStats},
	{ID: 11, XPath: ypXPathInterface, FilterRef: "STATEINTERFACE", DampeningCs: ypDampeningCs, SyncAtStart: true, Source: ypSourceInterfaces},
	{ID: 12, XPath: ypXPathInterface, FilterRef: "STATEINTERFACE", Periodic: true, PeriodCs: 6000, Anchor: ypAnchor, Offset: 2 * time.Second, Source: ypSourceInterfaces},
}

// ypIface holds the ietf-interfaces leaves nl6 serves for one interface.
type ypIface struct {
	Name, Type, Admin, Oper string
	// Description is the ifAlias, LastChange a date-and-time in seconds and
	// PhysAddress six lower-case hex bytes. Each is empty when nl6 has no value.
	Description, LastChange, PhysAddress string
	Enabled                              bool
	IfIndex                              int
	Speed                                uint64
	Stats                                iosxeStats
	InUnknownProtos                      uint32
	// HigherLayerIf and LowerLayerIf name the subinterfaces of a port and the
	// port of a subinterface. Each is empty when there is none.
	HigherLayerIf, LowerLayerIf []string
}

// ypPhysAddress returns v as six lower-case hex bytes joined by colons, or ""
// when v is not a MAC address in that form.
func ypPhysAddress(v string) string {
	if len(v) != 17 {
		return ""
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if i%3 == 2 {
			if c != ':' {
				return ""
			}
			continue
		}
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return ""
		}
	}
	return strings.ToLower(v)
}

// ypIfTypes maps IANA ifType numbers to iana-if-type identities.
var ypIfTypes = map[int]string{
	6:   "ethernetCsmacd",
	23:  "ppp",
	24:  "softwareLoopback",
	53:  "propVirtual",
	131: "tunnel",
	135: "l2vlan",
	136: "l3ipvlan",
	161: "ieee8023adLag",
}

func ypTypeIdentity(ifType int) string {
	if id, ok := ypIfTypes[ifType]; ok {
		return "iana-if-type:" + id
	}
	return "iana-if-type:other"
}

var ypAdminStatus = map[string]string{
	"if-state-up":      "up",
	"if-state-down":    "down",
	"if-state-test":    "testing",
	"if-state-unknown": "unknown",
}

var ypOperStatus = map[string]string{
	"if-oper-state-ready":   "up",
	"if-oper-state-no-pass": "down",
	// The IOS XE string folds IF-MIB down(2) and lowerLayerDown(7) together.
	// The captured NE8000 reports admin up / oper down for a dead link and
	// never lower-layer-down, so it maps to down.
	"if-oper-state-lower-layer-down": "down",
	"if-oper-state-test":             "testing",
	"if-oper-state-unknown":          "unknown",
	"if-oper-state-dormant":          "dormant",
	"if-oper-state-not-present":      "not-present",
}

// ypIfaceFrom converts an IOS XE row into ietf-interfaces values.
func ypIfaceFrom(row iosxeRow, ifType int, inUnknownProtos uint32, description string) ypIface {
	admin, ok := ypAdminStatus[row.Admin]
	if !ok {
		admin = "unknown"
	}
	oper, ok := ypOperStatus[row.Oper]
	if !ok {
		oper = "unknown"
	}
	stats := row.Stats
	if t, err := time.Parse("2006-01-02T15:04:05.000000+00:00", stats.DiscontinuityTime); err == nil {
		stats.DiscontinuityTime = t.UTC().Format("2006-01-02T15:04:05Z")
	}
	lastChange := ""
	if t, err := time.Parse("2006-01-02T15:04:05.000000+00:00", row.LastChange); err == nil {
		lastChange = ypSeconds(t)
	}
	return ypIface{
		Name:            row.Name,
		Description:     description,
		LastChange:      lastChange,
		PhysAddress:     ypPhysAddress(row.PhysAddress),
		Type:            ypTypeIdentity(ifType),
		Admin:           admin,
		Oper:            oper,
		Enabled:         admin != "down",
		IfIndex:         row.IfIndex,
		Speed:           row.Speed,
		Stats:           stats,
		InUnknownProtos: inUnknownProtos,
	}
}

func ypMillis(t time.Time) string  { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
func ypSeconds(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// ypStr writes s as a JSON string without HTML escaping.
func ypStr(b *bytes.Buffer, s string) {
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	b.Write(bytes.TrimRight(tmp.Bytes(), "\n"))
}

func ypU64Str(b *bytes.Buffer, v uint64) {
	b.WriteByte('"')
	b.WriteString(strconv.FormatUint(v, 10))
	b.WriteByte('"')
}

// encodeEnvelope wraps contents in the ietf-yp-notification envelope.
// eventTime is already formatted, because the precision differs per vendor.
func encodeEnvelope(eventTime, hostname string, seq uint64, contents []byte) []byte {
	var b bytes.Buffer
	b.WriteString(`{"ietf-yp-notification:envelope":{"event-time":"`)
	b.WriteString(eventTime)
	b.WriteString(`","hostname":`)
	ypStr(&b, hostname)
	b.WriteString(`,"sequence-number":`)
	b.WriteString(strconv.FormatUint(seq, 10))
	b.WriteString(`,"contents":`)
	b.Write(contents)
	b.WriteString("}}")
	return b.Bytes()
}

// encodeSubscriptionStarted renders the envelope contents for a started subscription.
func encodeSubscriptionStarted(s ypSub, publisherID uint32) []byte {
	var b bytes.Buffer
	b.WriteString(`{"ietf-subscribed-notifications:subscription-started":{"id":`)
	b.WriteString(strconv.FormatUint(uint64(s.ID), 10))
	b.WriteString(`,"ietf-yang-push:datastore":"ietf-datastores:operational","ietf-yang-push:datastore-xpath-filter":`)
	ypStr(&b, s.XPath)
	b.WriteString(`,"transport":"ietf-udp-notif-transport:udp-notif","encoding":"encode-json","ietf-distributed-notif:message-publisher-id":[`)
	b.WriteString(strconv.FormatUint(uint64(publisherID), 10))
	b.WriteString(`],"ietf-yang-push-revision:module-version":[{"name":"ietf-interfaces","revision":`)
	rev := ""
	if m, ok := vrpYangModule("ietf-interfaces", ""); ok {
		rev = m.Revision
	}
	ypStr(&b, rev)
	b.WriteString(`}],"ietf-yang-push-revision:yang-library-content-id":`)
	ypStr(&b, vrpContentID())
	if s.Periodic {
		b.WriteString(`,"ietf-yang-push:periodic":{"period":`)
		b.WriteString(strconv.FormatUint(uint64(s.PeriodCs), 10))
		b.WriteString(`,"anchor-time":"`)
		b.WriteString(ypSeconds(s.Anchor))
		b.WriteString(`"}`)
	} else {
		b.WriteString(`,"ietf-yang-push:on-change":{"dampening-period":` + strconv.FormatUint(uint64(s.DampeningCs), 10) + `}`)
	}
	b.WriteString("}}")
	return b.Bytes()
}

// ypObservation writes the id and the ietf-yp-observation leaves. pit is the
// point-in-time enum: current-accounting for periodic pushes, initial-state for
// the on-change sync push-update and state-changed for push-change-update.
func ypObservation(b *bytes.Buffer, s ypSub, obs time.Time, publisherID uint32, pit string) {
	b.WriteString(`"id":`)
	b.WriteString(strconv.FormatUint(uint64(s.ID), 10))
	b.WriteString(`,"ietf-yp-observation:timestamp":"`)
	b.WriteString(ypMillis(obs))
	b.WriteString(`","ietf-yp-observation:point-in-time":"` + pit + `","ietf-distributed-notif:message-publisher-id":`)
	b.WriteString(strconv.FormatUint(uint64(publisherID), 10))
}

func ypStatistics(b *bytes.Buffer, i ypIface) {
	st := i.Stats
	b.WriteString(`"statistics":{"discontinuity-time":"`)
	b.WriteString(st.DiscontinuityTime)
	b.WriteByte('"')
	u64 := func(k string, v uint64) {
		b.WriteString(`,"` + k + `":`)
		ypU64Str(b, v)
	}
	u32 := func(k string, v uint64) {
		b.WriteString(`,"` + k + `":` + strconv.FormatUint(v&0xffffffff, 10)) // Counter32 wraps
	}
	u64("in-octets", st.InOctets)
	u64("in-unicast-pkts", st.InUnicastPkts)
	u64("in-broadcast-pkts", st.InBroadcastPkts)
	u64("in-multicast-pkts", st.InMulticastPkts)
	u32("in-discards", st.InDiscards)
	u32("in-errors", st.InErrors)
	u32("in-unknown-protos", uint64(i.InUnknownProtos))
	u64("out-octets", st.OutOctets)
	u64("out-unicast-pkts", st.OutUnicastPkts)
	u64("out-broadcast-pkts", st.OutBroadcastPkts)
	u64("out-multicast-pkts", st.OutMulticastPkts)
	u32("out-discards", st.OutDiscards)
	u32("out-errors", st.OutErrors)
	b.WriteByte('}')
}

// ypEntryLeaves writes the leaves of one interface entry after its name, in the
// order a VRP device sends them. onChange selects what the two captures
// differ in: the on-change subscription (IETF 127) writes description on
// every entry, empty or not, and the periodic one (IETF 125) leaves an empty
// description out. upperPhys writes phys-address in upper case, as the device
// does in a periodic push-update (IETF 125 and 127) and in a
// push-change-update. Only the on-change sync push-update has it in lower
// case.
func ypEntryLeaves(b *bytes.Buffer, i ypIface, onChange, upperPhys bool) {
	layers := func() {
		ypNameList(b, "higher-layer-if", i.HigherLayerIf)
		ypNameList(b, "lower-layer-if", i.LowerLayerIf)
	}
	if i.Description != "" || onChange {
		b.WriteString(`,"description":`)
		ypStr(b, i.Description)
	}
	b.WriteString(`,"type":`)
	ypStr(b, i.Type)
	b.WriteString(`,"enabled":` + strconv.FormatBool(i.Enabled))
	b.WriteString(`,"link-up-down-trap-enable":"enabled","admin-status":`)
	ypStr(b, i.Admin)
	b.WriteString(`,"oper-status":`)
	ypStr(b, i.Oper)
	if i.LastChange != "" {
		b.WriteString(`,"last-change":`)
		ypStr(b, i.LastChange)
	}
	b.WriteString(`,"if-index":` + strconv.Itoa(i.IfIndex))
	if i.PhysAddress != "" {
		phys := i.PhysAddress
		if upperPhys {
			phys = strings.ToUpper(phys)
		}
		b.WriteString(`,"phys-address":`)
		ypStr(b, phys)
	}
	// The on-change subscription writes the layer leaves before speed, the
	// periodic ones after it.
	if onChange {
		layers()
	}
	if i.Speed > 0 {
		b.WriteString(`,"speed":`)
		ypU64Str(b, i.Speed)
	}
	if !onChange {
		layers()
	}
}

// ypNameList writes a leaf-list of interface names, or nothing for none.
func ypNameList(b *bytes.Buffer, leaf string, names []string) {
	if len(names) == 0 {
		return
	}
	b.WriteString(`,"` + leaf + `":[`)
	for n, name := range names {
		if n > 0 {
			b.WriteByte(',')
		}
		ypStr(b, name)
	}
	b.WriteByte(']')
}

// encodePushUpdate renders a push-update for subscription s. A periodic
// subscription reports current-accounting; the on-change subscription's sync
// snapshot reports initial-state.
func encodePushUpdate(s ypSub, obs time.Time, publisherID uint32, ifs []ypIface) []byte {
	var b bytes.Buffer
	b.WriteString(`{"ietf-yang-push:push-update":{`)
	pit := "current-accounting"
	if !s.Periodic {
		pit = "initial-state"
	}
	ypObservation(&b, s, obs, publisherID, pit)
	b.WriteString(`,"datastore-contents":{"ietf-interfaces:interfaces":{"interface":[`)
	for n, i := range ifs {
		if n > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"name":`)
		ypStr(&b, i.Name)
		switch {
		case s.Source == ypSourceInterfaceStats:
			b.WriteByte(',')
			ypStatistics(&b, i)
		default:
			ypEntryLeaves(&b, i, !s.Periodic, s.Periodic)
		}
		b.WriteByte('}')
	}
	b.WriteString("]}}}}")
	return b.Bytes()
}

// encodePushChangeUpdate renders an on-change push-change-update with one
// merge edit per interface in ifcs. Target and value follow the captured VRP
// device: the list key is written into the target as it is, and the value is
// the whole entry under "interface" without a module prefix.
func encodePushChangeUpdate(s ypSub, obs time.Time, publisherID uint32, patchID uint64, ifcs []ypIface) []byte {
	var b bytes.Buffer
	b.WriteString(`{"ietf-yang-push:push-change-update":{`)
	ypObservation(&b, s, obs, publisherID, "state-changed")
	b.WriteString(`,"datastore-changes":{"yang-patch":{"patch-id":"` + strconv.FormatUint(patchID, 10) + `","edit":[`)
	for n, ifc := range ifcs {
		if n > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"edit-id":"edit` + strconv.Itoa(n+1) + `","operation":"merge","target":`)
		ypStr(&b, "/ietf-interfaces:interfaces/interface[name="+ifc.Name+"]")
		b.WriteString(`,"value":{"interface":[{"name":`)
		ypStr(&b, ifc.Name)
		ypEntryLeaves(&b, ifc, true, true)
		b.WriteString("}]}}")
	}
	b.WriteString("]}}}}")
	return b.Bytes()
}
