/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"embed"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// The 6WNOS dialect serves what a YANG-Push collector (NetCalyx) reads over
// NETCONF from a 6wind_vrouter: the captured YANG library and system
// capabilities, the sources of the modules NetCalyx fetched from the real
// device, and the subscriptions the device streams. The captures come from
// the IETF 127 hackathon; resources/6wind_vrouter/README.md records where.

var (
	// sixwindYangLibrary and sixwindSystemCapabilities are the <data>
	// content of the captured get replies, served unchanged.
	//go:embed resources/6wind_vrouter/netconf/get-yang-library.xml
	sixwindYangLibrary []byte
	//go:embed resources/6wind_vrouter/netconf/get-systems-capa.xml
	sixwindSystemCapabilities []byte

	//go:embed resources/6wind_vrouter/yang/*.yang
	sixwindYangFS embed.FS
)

const (
	sixwindSysCapNS      = "urn:ietf:params:xml:ns:yang:ietf-system-capabilities"
	sixwindDistNotifNS   = "urn:ietf:params:xml:ns:yang:ietf-distributed-notif"
	sixwindYangLibCapFmt = "urn:ietf:params:netconf:capability:yang-library:1.1?revision=2019-01-04&content-id="
)

// sixwindYangModules is the embedded module set: the 168 modules of the
// IETF 127 NetCalyx receiver cache and the public iana-if-type, each at the
// revision the library lists.
var sixwindYangModules = sync.OnceValue(func() []yangModule {
	return loadYangModules(sixwindYangFS, "resources/6wind_vrouter/yang")
})

// sixwindContentIDHex is the captured library's content-id as the device
// writes it in the library and the hello. sixwindContentID is the same id in
// decimal, as the pushed subscription-started carries it.
var sixwindContentIDHex, sixwindContentID = sixwindLibraryContentID(sixwindYangLibrary)

// sixwindLibraryContentID reads the hexadecimal content-id of a yang-library
// and returns it as written and in decimal. The library is embedded, so one
// without a readable content-id is a build defect and panics.
func sixwindLibraryContentID(lib []byte) (hex, dec string) {
	m := regexp.MustCompile(`<content-id>0x([0-9a-fA-F]+)</content-id>`).FindSubmatch(lib)
	if m == nil {
		panic("6wind_vrouter yang library: no hexadecimal content-id")
	}
	n, err := strconv.ParseUint(string(m[1]), 16, 32)
	if err != nil {
		panic(fmt.Sprintf("6wind_vrouter yang library content-id: %v", err))
	}
	return "0x" + string(m[1]), strconv.FormatUint(n, 10)
}

// newSixwindNetconfSession builds a session that speaks the 6WNOS dialect
// over base:1.1 chunked framing when the client offers it. The capture holds
// no hello, so the capability list is nl6's own: the two base versions and
// the yang-library capability with the captured content-id.
func newSixwindNetconfSession(id uint32, dev *DeviceSimulator, rw io.ReadWriter, reg *netconfSessionRegistry, _ string) *netconfSession {
	return newYangPushNetconfSession(ypNetconfContent{
		hello: []string{netconfBase10, netconfBase11, sixwindYangLibCapFmt + sixwindContentIDHex},
		data:  (*netconfSession).sixwindGetData,
		module: func(name, revision string) (yangModule, bool) {
			return findYangModule(sixwindYangModules(), name, revision)
		},
	}, id, dev, rw, reg)
}

// sixwindGetData answers a get with a subtree filter, or none. Each top-level
// filter element selects one subtree; an unknown one selects nothing. No
// filter returns the library, the capabilities and the subscriptions, in
// that order.
func (s *netconfSession) sixwindGetData(f netconfGetFilter) []byte {
	lib := sixwindYangLibrary
	if !f.filtered {
		return slices.Concat(lib, sixwindSystemCapabilities, sixwindSubscriptionsXML(s.dev, s.ypExporter(), 0))
	}
	split := bytes.Index(lib, []byte("<modules-state "))
	var out []byte
	for _, n := range f.nodes {
		switch {
		case n.name.Space == yangLibNS && n.name.Local == "yang-library":
			out = append(out, lib[:split]...)
		case n.name.Space == yangLibNS && n.name.Local == "modules-state":
			out = append(out, lib[split:]...)
		case n.name.Space == sixwindSysCapNS && n.name.Local == "system-capabilities":
			out = append(out, sixwindSystemCapabilities...)
		case n.name.Space == netconfRFC8639 && n.name.Local == "subscriptions":
			if id, ok := netconfSubscriptionIDFilter(n.xml); ok {
				out = append(out, sixwindSubscriptionsXML(s.dev, s.ypExporter(), id)...)
			}
		}
	}
	return out
}

// sixwindSubscriptionsXML renders e's subscriptions, only the one with id
// when id is not 0, in the leaf set and order of the captured configuration,
// then the receiver instance naming the collector. The subscriptions are the
// publisher's, so this view and the pushed subscription-started agree. The
// captured per-receiver event counters and the source VRF are not sent: nl6
// counts neither per subscription nor models the sending VRF. Nil when
// nothing matches.
func sixwindSubscriptionsXML(dev *DeviceSimulator, e *YangPushExporter, id uint32) []byte {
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
		xpath, xmlns := sixwindXPathXML(sub.XPath)
		fmt.Fprintf(&b, `<subscription><id>%d</id>`, sub.ID)
		fmt.Fprintf(&b, `<datastore xmlns="%s" xmlns:ds="%s">ds:operational</datastore>`, ypYangPushNS, ypDatastoresNS)
		fmt.Fprintf(&b, `<datastore-xpath-filter xmlns="%s"%s>%s</datastore-xpath-filter>`, ypYangPushNS, xmlns, netconfEscape(xpath))
		b.WriteString(`<encoding>encode-json</encoding>`)
		if dev != nil && dev.IP != nil {
			fmt.Fprintf(&b, `<source-address>%s</source-address>`, dev.IP)
		}
		b.WriteString(`<configured-subscription-state>valid</configured-subscription-state>`)
		fmt.Fprintf(&b, `<receivers><receiver><name>%s</name><state>active</state><receiver-instance-ref xmlns="%s">%s</receiver-instance-ref></receiver></receivers>`,
			ypReceiverName, ypReceiversNS, ypReceiverName)
		fmt.Fprintf(&b, `<message-publisher-id xmlns="%s">%d</message-publisher-id>`, sixwindDistNotifNS, e.pubID)
		if sub.Periodic {
			fmt.Fprintf(&b, `<periodic xmlns="%s"><period>%d</period><anchor-time>%s</anchor-time></periodic>`,
				ypYangPushNS, sub.PeriodCs, sub.Anchor.UTC().Format("2006-01-02T15:04:05Z"))
		} else {
			fmt.Fprintf(&b, `<on-change xmlns="%s"><dampening-period>%d</dampening-period><sync-on-start>%t</sync-on-start></on-change>`,
				ypYangPushNS, sub.DampeningCs, sub.SyncAtStart)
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

// sixwindXPathXML rewrites a JSON-style XPath, where a step names its module
// only when it changes, into the XML form the device writes: every step
// carries its module's prefix. It also returns the xmlns declarations of
// those prefixes, in order of first use, for the element that holds the
// XPath. Prefixes and namespaces come from the embedded modules.
func sixwindXPathXML(p string) (xpath, xmlns string) {
	steps := strings.Split(strings.TrimPrefix(p, "/"), "/")
	var decl strings.Builder
	declared := map[string]bool{}
	var prefix string
	for i, st := range steps {
		if mod, name, ok := strings.Cut(st, ":"); ok {
			m, found := findYangModule(sixwindYangModules(), mod, "")
			if !found {
				panic(fmt.Sprintf("6wind_vrouter XPath %s: module %s is not embedded", p, mod))
			}
			prefix, st = m.Prefix, name
			if !declared[prefix] {
				declared[prefix] = true
				fmt.Fprintf(&decl, ` xmlns:%s="%s"`, prefix, m.Namespace)
			}
		}
		steps[i] = prefix + ":" + st
	}
	return "/" + strings.Join(steps, "/"), decl.String()
}
