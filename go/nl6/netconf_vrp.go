/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"sync"
)

// The VRP dialect serves what a YANG-Push collector (NetGauze, NetCalyx)
// reads over NETCONF from a huawei_ne8000: the YANG library derived from the
// router's, the embedded modules through get-schema, and the configured
// subscriptions and their filters.

const (
	vrpInterfacesNS  = "urn:ietf:params:xml:ns:yang:ietf-interfaces"
	vrpMonitoringCap = ypMonitoringNS + "?module=ietf-netconf-monitoring&revision=2010-10-04"
)

// newVrpNetconfSession builds a session that speaks the VRP dialect over
// base:1.1 chunked framing when the client offers it.
func newVrpNetconfSession(id uint32, dev *DeviceSimulator, rw io.ReadWriter, reg *netconfSessionRegistry, _ string) *netconfSession {
	return newYangPushNetconfSession(ypNetconfContent{
		hello:    vrpHelloCaps(),
		subtrees: vrpSubtrees,
		module:   vrpYangModule,
	}, id, dev, rw, reg)
}

// vrpHelloCaps lists only what the dialect serves.
func vrpHelloCaps() []string {
	return []string{
		netconfBase10,
		netconfBase11,
		"urn:ietf:params:netconf:capability:yang-library:1.1?revision=2019-01-04&content-id=" + vrpContentID(),
		vrpMonitoringCap,
	}
}

// vrpLibraryParts returns the two subtrees of the served library.
var vrpLibraryParts = sync.OnceValues(func() (yangLibrary, modulesState []byte) {
	lib, _ := vrpServedLibrary()
	return ypSplitLibrary(lib)
})

// vrpSubtrees is what a VRP get serves: the library, the filters and the
// subscriptions.
var vrpSubtrees = []ypSubtree{
	ypStaticSubtree(yangLibNS, "yang-library", func() []byte { yl, _ := vrpLibraryParts(); return yl }),
	ypStaticSubtree(yangLibNS, "modules-state", func() []byte { _, ms := vrpLibraryParts(); return ms }),
	{xml.Name{Space: netconfRFC8639, Local: "filters"}, func(s *netconfSession, _ [][]byte) []byte { return vrpFiltersXML(s.ypExporter()) }},
	ypSubscriptionsSubtree(vrpSubscriptionsXML),
}

// vrpXPathXML rewrites a JSON-style ietf-interfaces XPath
// (/ietf-interfaces:interfaces/interface) with the if: prefix on every step,
// as the device's XML filter carries it.
func vrpXPathXML(p string) string {
	steps := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, st := range steps {
		steps[i] = "if:" + strings.TrimPrefix(st, "ietf-interfaces:")
	}
	return "/" + strings.Join(steps, "/")
}

// vrpFiltersXML renders the selection filters of e's subscriptions, each
// FilterRef once, in the order the subscriptions first name it. The if:
// prefix is declared on the element that uses it, because NetGauze parses
// the copied <filters> subtree on its own.
func vrpFiltersXML(e *YangPushExporter) []byte {
	if e == nil {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<filters xmlns="%s">`, netconfRFC8639)
	seen := map[string]bool{}
	for _, sub := range e.Subscriptions() {
		if seen[sub.FilterRef] {
			continue
		}
		seen[sub.FilterRef] = true
		fmt.Fprintf(&b, `<selection-filter xmlns="%s"><filter-id>%s</filter-id><datastore-xpath-filter xmlns:if="%s">%s</datastore-xpath-filter></selection-filter>`,
			ypYangPushNS, netconfEscape(sub.FilterRef), vrpInterfacesNS, netconfEscape(vrpXPathXML(sub.XPath)))
	}
	b.WriteString("</filters>")
	return []byte(b.String())
}

// vrpSubscriptionsXML renders the subscriptions of e that selected reports
// true for, in the shape of the captured VRP configuration, then the
// receiver instance naming the collector. Nil when nothing matches.
func vrpSubscriptionsXML(dev *DeviceSimulator, e *YangPushExporter, selected func(id uint32) bool) []byte {
	if e == nil {
		return nil
	}
	var b strings.Builder
	matched := false
	for _, sub := range e.Subscriptions() {
		if !selected(sub.ID) {
			continue
		}
		if !matched {
			fmt.Fprintf(&b, `<subscriptions xmlns="%s">`, netconfRFC8639)
			matched = true
		}
		fmt.Fprintf(&b, `<subscription><id>%d</id>`, sub.ID)
		fmt.Fprintf(&b, `<datastore xmlns="%s" xmlns:ds="%s">ds:operational</datastore>`, ypYangPushNS, ypDatastoresNS)
		fmt.Fprintf(&b, `<selection-filter-ref xmlns="%s">%s</selection-filter-ref>`, ypYangPushNS, netconfEscape(sub.FilterRef))
		b.WriteString(`<dscp>0</dscp>`)
		fmt.Fprintf(&b, `<transport xmlns:unt="%s">unt:udp-notif</transport>`, ypUDPNotifNS)
		b.WriteString(`<encoding>encode-json</encoding>`)
		if dev != nil && dev.IP != nil {
			fmt.Fprintf(&b, `<source-address>%s</source-address>`, dev.IP)
		}
		fmt.Fprintf(&b, `<receivers><receiver><name>%s</name><receiver-instance-ref xmlns="%s">%s</receiver-instance-ref></receiver></receivers>`,
			ypReceiverName, ypReceiversNS, ypReceiverName)
		if sub.Periodic {
			fmt.Fprintf(&b, `<periodic xmlns="%s"><period>%d</period><anchor-time>%s</anchor-time></periodic>`,
				ypYangPushNS, sub.PeriodCs, sub.Anchor.UTC().Format("2006-01-02T15:04:05Z"))
		} else {
			fmt.Fprintf(&b, `<on-change xmlns="%s"><dampening-period>%d</dampening-period></on-change>`, ypYangPushNS, sub.DampeningCs)
		}
		b.WriteString(`</subscription>`)
	}
	if !matched {
		return nil
	}
	ypReceiverInstancesXML(&b, e)
	b.WriteString(`</subscriptions>`)
	return []byte(b.String())
}
