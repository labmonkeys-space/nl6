/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	_ "embed"
	"encoding/xml"
	"fmt"
	"regexp"
	"strings"
)

const (
	netconfBaseNS  = "urn:ietf:params:xml:ns:netconf:base:1.0"
	netconfBase10  = "urn:ietf:params:netconf:base:1.0"
	netconfBase11  = "urn:ietf:params:netconf:base:1.1"
	netconfDraftNS = "urn:ietf:params:xml:ns:yang:ietf-event-notifications"
	netconfRFC8639 = "urn:ietf:params:xml:ns:yang:ietf-subscribed-notifications"
)

//go:embed resources/cisco_catalyst_9500/netconf/hello-caps.txt
var netconfHelloCapsFile string

// netconfHelloCapabilities is the hello recorded from a Catalyst 9300, in the
// order of the recorded file, which is sorted and not the order on the wire.
// It is not the list of what nl6 serves: an operation nl6 does not serve
// answers operation-not-supported. The recording has no line for
// Cisco-IOS-XE-interfaces-oper, which nl6 does serve.
var netconfHelloCapabilities = netconfRecordedCap.FindAllString(netconfHelloCapsFile, -1)

// netconfRecordedCap matches one capability of the recording, which holds one
// per line. IOS XE wraps notification:1.1 in line breaks and indentation. They
// are part of the match, because a client that does not trim a capability
// fails on them.
var netconfRecordedCap = regexp.MustCompile(`(\n +)?\S+(\n +)?`)

// netconfEscape escapes s for element text or an attribute value.
func netconfEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// netconfTextEscaper escapes element text and leaves quotes and line breaks
// literal, where netconfEscape writes &#34; and &#xA;. Both are equivalent XML.
// An error-message keeps its quotes as in the decoded captures, and a
// capability keeps its line breaks as IOS XE sends them.
var netconfTextEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// netconfServerHello renders the server hello for a session.
func netconfServerHello(sessionID uint32) []byte {
	return netconfHelloWithCaps(sessionID, netconfHelloCapabilities)
}

// netconfHelloWithCaps renders a server hello with the given capabilities.
func netconfHelloWithCaps(sessionID uint32, caps []string) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	fmt.Fprintf(&b, `<hello xmlns="%s"><capabilities>`, netconfBaseNS)
	for _, c := range caps {
		fmt.Fprintf(&b, "<capability>%s</capability>", netconfTextEscaper.Replace(c))
	}
	fmt.Fprintf(&b, "</capabilities><session-id>%d</session-id></hello>", sessionID)
	return []byte(b.String())
}
