/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/binary"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ypSource names the data a subscription reads. The zero value is no
// source, so a subscription that forgets to name one is caught by a test
// rather than encoding another subtree.
type ypSource int

const (
	ypSourceNone           ypSource = iota
	ypSourceInterfaceStats          // ietf-interfaces statistics containers
	ypSourceInterfaces              // ietf-interfaces entries
	ypSourceHardware                // the whole ietf-hardware tree
	ypSourceSensorData              // the sensor-data of every ietf-hardware sensor
	ypSourceAlarms                  // the ietf-alarms alarm list
	ypSourceStatic                  // captured data the type sends unchanged
)

// ypPublisher describes how one device type streams YANG-Push: what it
// subscribes to and every vendor decision on the wire. The exporter runs the
// schedule and the gate; the description decides the bytes.
type ypPublisher struct {
	// Subs lists the subscriptions in the order the device announces them.
	Subs []ypSub
	// PublisherID is the UDP-notif observation domain id and the
	// message-publisher-id leaf for a device with IPv4 address ip4.
	PublisherID func(ip4 net.IP) uint32
	// Timestamp formats the envelope event-time.
	Timestamp func(time.Time) string
	// FirstSegShortfall is how many bytes the first segment of a segmented
	// message with this ID stays below the segment size.
	FirstSegShortfall func(messageID uint32) int

	// Each encoder returns the whole contents object of one notification.
	SubscriptionStarted func(e *YangPushExporter, s ypSub) []byte
	// PushUpdate reads the device at obs and returns the contents object of
	// each message of the push, in sending order. Most pushes are one
	// message, and there is always at least one.
	PushUpdate func(e *YangPushExporter, s ypSub, obs time.Time) [][]byte
	// InterfacePageSize is the most interface entries one periodic
	// ietf-interfaces push-update carries; a longer list goes out as further
	// messages with the same observation timestamp. 0 means no limit. Only a
	// publisher whose PushUpdate pages reads it; today that is the NE 8000.
	InterfacePageSize int
	// ChangeUpdate renders one edit per event: the interface as read at now,
	// with the status leaves and last-change taken from its event. It drives
	// only the first on-change subscription, and only interface state changes
	// reach it. Nil means the type sends no push-change-update: the exporter
	// listens to no state change, and a state change sends nothing.
	ChangeUpdate func(e *YangPushExporter, s ypSub, evts []StateChange, now time.Time) []byte
}

// vrpPublisher is huawei_ne8000, modelled on VRP R025C00.
var vrpPublisher = ypPublisher{
	Subs:              vrpSubs,
	PublisherID:       func(ip4 net.IP) uint32 { return binary.BigEndian.Uint32(ip4.To4()) },
	Timestamp:         ypMillis,
	FirstSegShortfall: vrpFirstSegShortfall,
	SubscriptionStarted: func(e *YangPushExporter, s ypSub) []byte {
		return encodeSubscriptionStarted(s, e.pubID)
	},
	PushUpdate: func(e *YangPushExporter, s ypSub, obs time.Time) [][]byte {
		size := 0
		if s.Periodic && s.Source == ypSourceInterfaces {
			size = e.pub.InterfacePageSize
		}
		var msgs [][]byte
		for _, page := range ypPages(e.interfaces(obs), size) {
			msgs = append(msgs, encodePushUpdate(s, obs, e.pubID, page))
		}
		return msgs
	},
	// The IETF 127 router cuts a periodic interface push-update after 50
	// entries: its 86 interfaces go out as 50 and 36.
	InterfacePageSize: 50,
	ChangeUpdate: func(e *YangPushExporter, s ypSub, evts []StateChange, now time.Time) []byte {
		ifcs := make([]ypIface, 0, len(evts))
		for _, evt := range evts {
			row := e.row(evt.IfIndex, now)
			row.Admin = iosxeAdminStatus(evt.Admin)
			row.Oper = iosxeOperStatus(evt.Admin, evt.Oper)
			row.LastChange = iosxeTimestamp(time.Unix(0, int64(evt.LastChangeNs)))
			ifcs = append(ifcs, e.entry(row))
		}
		return encodePushChangeUpdate(s, now, e.pubID, e.nextPatchID(), ifcs)
	},
}

// ypPages splits ifs into pages of at most size entries, in order. There is
// always at least one page: an empty list is one empty page, and size 0 means
// one page for the whole list.
func ypPages(ifs []ypIface, size int) [][]ypIface {
	if size <= 0 || len(ifs) <= size {
		return [][]ypIface{ifs}
	}
	return slices.Collect(slices.Chunk(ifs, size))
}

// vrpFirstSegShortfall is 10 minus the decimal digits of the message ID. The
// captured VRP device sizes its first segment that far below the later ones
// (1427 for ID 5, 1430 for ID 2446, 1436 for a ten-digit ID; max-segment-size
// 1436 is the whole UDP payload including the header). The cause is unknown,
// the captures pin it.
func vrpFirstSegShortfall(messageID uint32) int {
	return 10 - len(strconv.FormatUint(uint64(messageID), 10))
}

// ypPublishers is the CAPABLE set, keyed by resource directory name.
var ypPublishers = map[string]*ypPublisher{
	"huawei_ne8000": &vrpPublisher,
	"6wind_vrouter": &sixwindPublisher,
}

// ypPublisherFor returns the publisher description of dev's type.
func ypPublisherFor(dev *DeviceSimulator) (*ypPublisher, bool) {
	p, ok := ypPublishers[resourceDirName(dev.resourceFile)]
	return p, ok
}

// ypPublisherTypes names the types that stream, sorted and comma-separated,
// for messages.
func ypPublisherTypes() string {
	names := make([]string, 0, len(ypPublishers))
	for name := range ypPublishers {
		names = append(names, name)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}
