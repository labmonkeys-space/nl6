/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
)

// A YANG-Push dialect serves what a collector reads over NETCONF before it
// can decode the pushes: the YANG library, module sources through
// get-schema, and the configured subscriptions. It sends no notifications;
// the subscriptions stream over UDP-notif. The RPC table, the filter
// parsing and the replies are shared here. Each dialect supplies only its
// content.

const (
	ypMonitoringNS = "urn:ietf:params:xml:ns:yang:ietf-netconf-monitoring"
	ypYangPushNS   = "urn:ietf:params:xml:ns:yang:ietf-yang-push"
	ypDatastoresNS = "urn:ietf:params:xml:ns:yang:ietf-datastores"
	ypUDPNotifNS   = "urn:ietf:params:xml:ns:yang:ietf-udp-notif-transport"
	ypReceiversNS  = "urn:ietf:params:xml:ns:yang:ietf-subscribed-notif-receivers"
	// ypReceiverName names the one receiver of every configured
	// subscription and its receiver instance.
	ypReceiverName = "COLLECTOR"
)

// ypNetconfContent is what one YANG-Push dialect serves.
type ypNetconfContent struct {
	// hello lists the server hello capabilities.
	hello []string
	// subtrees are the top-level subtrees a get serves, in the order a get
	// with no filter returns them.
	subtrees []ypSubtree
	// module returns the module get-schema names. An empty revision means
	// the served revision.
	module func(name, revision string) (yangModule, bool)
}

// newYangPushNetconfSession builds a session that serves c over base:1.1
// chunked framing when the client offers it.
func newYangPushNetconfSession(c ypNetconfContent, id uint32, dev *DeviceSimulator, rw io.ReadWriter, reg *netconfSessionRegistry) *netconfSession {
	s := newNetconfSession(id, dev, rw, reg)
	s.hello = func(sessionID uint32) []byte { return netconfHelloWithCaps(sessionID, c.hello) }
	s.rpc = func(r netconfRPC) bool { return s.ypRPC(c, r) }
	return s
}

// ypTextEscaper escapes module source for element text. Quotes and
// whitespace stay literal so the text decodes back to the source byte for
// byte.
var ypTextEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// ypRPC answers one request: get, get-schema, close-session and
// kill-session. Every other RPC, and a get with an XPath filter, answers
// operation-not-supported.
func (s *netconfSession) ypRPC(c ypNetconfContent, r netconfRPC) (done bool) {
	id := r.messageID
	reply := func(b []byte) bool { return s.writeMessage(b) != nil }
	switch {
	case r.op == "get" && r.ns == netconfBaseNS:
		f := parseNetconfGetFilter(r.opXML)
		if f.xpath {
			return reply(netconfErrorReply(id, true, iosxeRPCError{Type: "protocol", Tag: "operation-not-supported"}, ""))
		}
		return reply(netconfDataReply(id, s.ypGetData(c.subtrees, f)))
	case r.op == "get-schema" && r.ns == ypMonitoringNS:
		src, ok := ypGetSchema(r.opXML, c.module)
		if !ok {
			return reply(netconfErrorReply(id, true, iosxeRPCError{Type: "application", Tag: "invalid-value"}, ""))
		}
		var b strings.Builder
		b.WriteString(netconfReplyOpen(id))
		fmt.Fprintf(&b, `<data xmlns="%s">`, ypMonitoringNS)
		_, _ = ypTextEscaper.WriteString(&b, string(src))
		b.WriteString("</data></rpc-reply>")
		return reply([]byte(b.String()))
	case r.op == "close-session" && r.ns == netconfBaseNS:
		_ = s.writeMessage(netconfOKReply(id))
		return true
	case r.op == "kill-session" && r.ns == netconfBaseNS:
		return reply(s.handleKill(r))
	}
	return reply(netconfErrorReply(id, true, iosxeRPCError{Type: "protocol", Tag: "operation-not-supported"}, ""))
}

// ypSubtree is one top-level subtree of a dialect's <data>.
type ypSubtree struct {
	name xml.Name
	// render returns the subtree for session s, once. filters are the
	// filter elements that selected it, in request order, or nil for a get
	// with no filter.
	render func(s *netconfSession, filters [][]byte) []byte
}

// ypGetData answers a get. With no filter it returns every subtree. With a
// subtree filter each top-level filter element selects the subtree of its
// name, in the order the names first appear; an unknown one selects
// nothing. Each subtree is rendered at most once, from every filter element
// of its name, so a reply cannot outgrow the device's data, whatever the
// request repeats.
func (s *netconfSession) ypGetData(subtrees []ypSubtree, f netconfGetFilter) []byte {
	var out []byte
	if !f.filtered {
		for _, t := range subtrees {
			out = append(out, t.render(s, nil)...)
		}
		return out
	}
	for _, n := range f.nodes {
		for _, t := range subtrees {
			if t.name == n.name {
				out = append(out, t.render(s, n.elems)...)
			}
		}
	}
	return out
}

// ypStaticSubtree serves fixed bytes under name.
func ypStaticSubtree(space, local string, data func() []byte) ypSubtree {
	return ypSubtree{xml.Name{Space: space, Local: local}, func(*netconfSession, [][]byte) []byte { return data() }}
}

// ypSplitLibrary splits a get reply that holds <yang-library> followed by
// <modules-state> into the two subtrees. Every library nl6 serves is built
// or embedded at compile time, so one without <modules-state> is a build
// defect and panics.
func ypSplitLibrary(lib []byte) (yangLibrary, modulesState []byte) {
	i := bytes.Index(lib, []byte("<modules-state "))
	if i < 0 {
		panic("yang library: no <modules-state>")
	}
	return lib[:i], lib[i:]
}

// ypSubscriptionsSubtree serves <subscriptions> through view, which renders
// the subscriptions selected reports true for. A filter element may select
// one subscription through <subscription><id>; several elements select the
// union of their subscriptions.
func ypSubscriptionsSubtree(view func(dev *DeviceSimulator, e *YangPushExporter, selected func(id uint32) bool) []byte) ypSubtree {
	return ypSubtree{xml.Name{Space: netconfRFC8639, Local: "subscriptions"}, func(s *netconfSession, filters [][]byte) []byte {
		all := filters == nil
		ids := map[uint32]bool{}
		for _, f := range filters {
			if id, ok := netconfSubscriptionIDFilter(f); ok {
				all = all || id == 0
				ids[id] = true
			}
		}
		return view(s.dev, s.ypExporter(), func(id uint32) bool { return all || ids[id] })
	}}
}

// netconfDataReply wraps data in <data>, or sends <data/> when it is empty.
func netconfDataReply(id string, data []byte) []byte {
	if len(data) == 0 {
		return []byte(netconfReplyOpen(id) + "<data/></rpc-reply>")
	}
	return []byte(netconfReplyOpen(id) + "<data>" + string(data) + "</data></rpc-reply>")
}

// ypGetSchema returns the source a get-schema names, looked up with module.
// The format, when given, must be yang; no version means the served
// revision.
func ypGetSchema(op []byte, module func(name, revision string) (yangModule, bool)) ([]byte, bool) {
	name, _ := netconfChildText(op, "identifier")
	version, _ := netconfChildText(op, "version")
	if f, ok := netconfChildText(op, "format"); ok && f[strings.LastIndex(f, ":")+1:] != "yang" {
		return nil, false
	}
	m, ok := module(name, version)
	return m.Source, ok && name != ""
}

// netconfFilterNode is the top-level elements of a subtree filter that share
// one name, in request order.
type netconfFilterNode struct {
	name  xml.Name
	elems [][]byte
}

// netconfGetFilter is the filter of a get: its top-level elements grouped by
// name, in the order the names first appear, whether the get has a filter at
// all, and whether that filter is an XPath filter.
type netconfGetFilter struct {
	nodes    []netconfFilterNode
	filtered bool
	xpath    bool
}

// parseNetconfGetFilter reads the <filter> child of a get.
func parseNetconfGetFilter(op []byte) netconfGetFilter {
	var f netconfGetFilter
	node := map[xml.Name]int{}
	dec := xml.NewDecoder(bytes.NewReader(op))
	depth := 0
	inFilter := false
	for {
		start := dec.InputOffset()
		tok, err := dec.Token()
		if err != nil {
			return f
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth == 2 && t.Name.Local == "filter" {
				inFilter, f.filtered = true, true
				for _, a := range t.Attr {
					if a.Name.Local == "type" && a.Value == "xpath" {
						f.xpath = true
					}
				}
			}
			if depth == 3 && inFilter {
				if dec.Skip() != nil {
					return f
				}
				depth--
				i, ok := node[t.Name]
				if !ok {
					i = len(f.nodes)
					node[t.Name] = i
					f.nodes = append(f.nodes, netconfFilterNode{name: t.Name})
				}
				f.nodes[i].elems = append(f.nodes[i].elems, op[start:dec.InputOffset()])
			}
		case xml.EndElement:
			depth--
			if depth == 1 {
				inFilter = false
			}
		}
	}
}

// netconfSubscriptionIDFilter returns the subscription id a subscriptions
// filter node selects, through <subscription><id>. An absent or empty <id>
// selects every subscription and returns 0. ok is false for an id that is
// not a positive 32-bit number, which selects nothing.
func netconfSubscriptionIDFilter(node []byte) (id uint32, ok bool) {
	dec := xml.NewDecoder(bytes.NewReader(node))
	var path []string
	for {
		tok, err := dec.Token()
		if err != nil {
			return 0, true
		}
		switch t := tok.(type) {
		case xml.StartElement:
			path = append(path, t.Name.Local)
			if strings.Join(path, "/") == "subscriptions/subscription/id" {
				var v string
				if dec.DecodeElement(&v, &t) != nil {
					return 0, true
				}
				v = strings.TrimSpace(v)
				if v == "" {
					return 0, true
				}
				n, err := strconv.ParseUint(v, 10, 32)
				if err != nil || n == 0 {
					return 0, false
				}
				return uint32(n), true
			}
		case xml.EndElement:
			path = path[:len(path)-1]
		}
	}
}

// ypExporter returns the device's YANG-Push exporter, or nil when it has
// none. It reads the atomic mirror, never d.mu: stopNetconfServer holds d.mu
// while it waits for the sessions.
func (s *netconfSession) ypExporter() *YangPushExporter {
	if s.dev == nil {
		return nil
	}
	return s.dev.yangPushExporterPtr.Load()
}

// ypReceiverInstancesXML renders the one receiver instance, ypReceiverName,
// with e's collector address and segment size.
func ypReceiverInstancesXML(b *strings.Builder, e *YangPushExporter) {
	host, port, err := net.SplitHostPort(e.collector)
	if err != nil {
		host, port = e.collector, ""
	}
	fmt.Fprintf(b, `<receiver-instances xmlns="%s"><receiver-instance><name>%s</name><udp-notif-receiver xmlns="%s"><remote-address>%s</remote-address><remote-port>%s</remote-port><enable-segmentation>true</enable-segmentation><max-segment-size>%d</max-segment-size></udp-notif-receiver></receiver-instance></receiver-instances>`,
		ypReceiversNS, ypReceiverName, ypUDPNotifNS, netconfEscape(host), netconfEscape(port), e.segSize)
}
