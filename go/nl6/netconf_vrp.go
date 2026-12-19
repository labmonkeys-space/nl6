/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"fmt"
	"io"
	"strings"
)

// The VRP dialect serves what a YANG-Push collector (NetGauze) reads over
// NETCONF from a huawei_ne8000: the YANG library, every module through
// get-schema, and the configured subscriptions and their filters.

const (
	vrpInterfacesNS  = "urn:ietf:params:xml:ns:yang:ietf-interfaces"
	vrpMonitoringCap = ypMonitoringNS + "?module=ietf-netconf-monitoring&revision=2010-10-04"
)

// newVrpNetconfSession builds a session that speaks the VRP dialect over
// base:1.1 chunked framing when the client offers it.
func newVrpNetconfSession(id uint32, dev *DeviceSimulator, rw io.ReadWriter, reg *netconfSessionRegistry, _ string) *netconfSession {
	return newYangPushNetconfSession(ypNetconfContent{
		hello:  vrpHelloCaps(),
		data:   (*netconfSession).vrpGetData,
		module: vrpYangModule,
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

// vrpGetData answers a get with a subtree filter, or none. Each top-level
// filter element selects one subtree; an unknown one selects nothing. No
// filter returns everything.
func (s *netconfSession) vrpGetData(f netconfGetFilter) []byte {
	lib := vrpYangLibraryXML()
	split := bytes.Index(lib, []byte("<modules-state "))
	if !f.filtered {
		e := s.ypExporter()
		out := append([]byte(nil), lib...)
		out = append(out, vrpFiltersXML(e)...)
		return append(out, vrpSubscriptionsXML(s.dev, e, 0)...)
	}
	var out []byte
	for _, n := range f.nodes {
		switch {
		case n.name.Space == yangLibNS && n.name.Local == "yang-library":
			out = append(out, lib[:split]...)
		case n.name.Space == yangLibNS && n.name.Local == "modules-state":
			out = append(out, lib[split:]...)
		case n.name.Space == netconfRFC8639 && n.name.Local == "filters":
			out = append(out, vrpFiltersXML(s.ypExporter())...)
		case n.name.Space == netconfRFC8639 && n.name.Local == "subscriptions":
			if id, ok := netconfSubscriptionIDFilter(n.xml); ok {
				out = append(out, vrpSubscriptionsXML(s.dev, s.ypExporter(), id)...)
			}
		}
	}
	return out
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

// vrpFiltersXML renders the selection filters of e's subscriptions. The if:
// prefix is declared on the element that uses it, because NetGauze parses
// the copied <filters> subtree on its own.
func vrpFiltersXML(e *YangPushExporter) []byte {
	if e == nil {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<filters xmlns="%s">`, netconfRFC8639)
	for _, sub := range e.Subscriptions() {
		fmt.Fprintf(&b, `<selection-filter xmlns="%s"><filter-id>%s</filter-id><datastore-xpath-filter xmlns:if="%s">%s</datastore-xpath-filter></selection-filter>`,
			ypYangPushNS, netconfEscape(sub.FilterRef), vrpInterfacesNS, netconfEscape(vrpXPathXML(sub.XPath)))
	}
	b.WriteString("</filters>")
	return []byte(b.String())
}

// vrpSubscriptionsXML renders e's subscriptions, only the one with id when
// id is not 0, in the shape of the captured VRP configuration, then the
// receiver instance naming the collector. Nil when nothing matches.
func vrpSubscriptionsXML(dev *DeviceSimulator, e *YangPushExporter, id uint32) []byte {
	if e == nil {
		return nil
	}
	var b strings.Builder
	matched := false
	for _, sub := range e.Subscriptions() {
		if id != 0 && sub.ID != id {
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
