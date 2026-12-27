/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"cmp"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The load guards prove that a value can be encoded, not that it sits in the
// right column. These tests hold ospfIfTable (RFC 4750) and bgpPeerTable
// (RFC 4273) to what their MIBs and the rows next to them say about each column.
// Two counters that are both plausible in each other's place are not told apart.

const (
	ospfIfEntryOID  = ".1.3.6.1.2.1.14.7.1."
	ospfNbrEntryOID = ".1.3.6.1.2.1.14.10.1."
	bgpPeerEntryOID = ".1.3.6.1.2.1.15.3.1."
	bgpVersionOID   = ".1.3.6.1.2.1.15.1.0"
	bgpLocalAsOID   = ".1.3.6.1.2.1.15.2.0"
	routingProfiles = 14
	rowsPerProfile  = 2 // interfaces, neighbours and peers of each of those profiles

	// The AS numbers reserved for documentation (RFC 5398) and private use
	// (RFC 6996), which are the ones a profile may use. A counter in an AS column
	// is outside them, unless it happens to fall in this range.
	minProfileAS = 64496
	maxProfileAS = 65534
)

// tableRow names one row of a table of one profile by its index.
type tableRow struct{ profile, index string }

// shippedTableRows gathers the rows of a table by (profile, index), each as a
// map from column number to value. Every row must have exactly the columns named.
func shippedTableRows(t *testing.T, entryOID, columns string) map[tableRow]map[string]string {
	t.Helper()
	rows := map[tableRow]map[string]string{}
	for _, e := range shippedSNMPEntries(t) {
		rest, ok := strings.CutPrefix(e.OID, entryOID)
		if !ok {
			continue
		}
		col, index, _ := strings.Cut(rest, ".")
		k := tableRow{e.Profile, index}
		if rows[k] == nil {
			rows[k] = map[string]string{}
		}
		rows[k][col] = e.Value
	}
	if want := routingProfiles * rowsPerProfile; len(rows) != want {
		t.Fatalf("%s has %d rows, want %d", entryOID, len(rows), want)
	}
	for k, row := range rows {
		cols := slices.SortedFunc(maps.Keys(row), func(a, b string) int {
			return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b))
		})
		if got := strings.Join(cols, " "); got != columns {
			t.Errorf("%s: row %s%s has columns %s, want %s", k.profile, entryOID, k.index, got, columns)
		}
	}
	return rows
}

// onOneLink reports whether two IPv4 addresses are the two hosts of a /30.
func onOneLink(a, b string) bool {
	x, errX := netip.ParseAddr(a)
	y, errY := netip.ParseAddr(b)
	if errX != nil || errY != nil || !x.Is4() || x == y {
		return false
	}
	p, err := x.Prefix(30)
	return err == nil && p.Contains(y)
}

// column reads a numeric column, and reports one that is absent or not a number
// from lo to hi.
func column(t *testing.T, k tableRow, row map[string]string, col, name string, lo, hi int) int {
	t.Helper()
	n, err := strconv.Atoi(row[col])
	if err != nil || n < lo || n > hi {
		t.Errorf("%s: %s.%s = %q, want a number from %d to %d", k.profile, name, k.index, row[col], lo, hi)
	}
	return n
}

func TestShippedOSPFInterfacesMatchTheMIB(t *testing.T) {
	const enabled, down, full = 1, 1, "8"
	neighbours := shippedTableRows(t, ospfNbrEntryOID, "1 3 6")
	for k, row := range shippedTableRows(t, ospfIfEntryOID, "1 2 3 5 6 8 9 10 12") {
		// INDEX { ospfIfIpAddress, ospfAddressLessIf }
		if want := row["1"] + "." + row["2"]; k.index != want {
			t.Errorf("%s: a row of ospfIfTable has index %s, want %s", k.profile, k.index, want)
		}
		for _, c := range []struct{ col, name, def string }{
			{"8", "ospfIfRetransInterval", "5"},
			{"9", "ospfIfHelloInterval", "10"},
			{"10", "ospfIfRtrDeadInterval", "40"},
		} {
			if got := row[c.col]; got != c.def {
				t.Errorf("%s: %s.%s = %q, want the MIB default %s", k.profile, c.name, k.index, got, c.def)
			}
		}
		if a, err := netip.ParseAddr(row["3"]); err != nil || !a.Is4() {
			t.Errorf("%s: ospfIfAreaId.%s = %q, want an area in dotted form", k.profile, k.index, row["3"])
		}
		column(t, k, row, "6", "ospfIfRtrPriority", 0, 255)
		admin := column(t, k, row, "5", "ospfIfAdminStat", 1, 2)
		state := column(t, k, row, "12", "ospfIfState", 1, 7)
		if admin != enabled && state != down {
			t.Errorf("%s: interface %s is disabled in OSPF and its ospfIfState is %d", k.profile, k.index, state)
		}
		adjacent := false
		for n, nbr := range neighbours {
			if n.profile == k.profile && onOneLink(row["1"], nbr["1"]) {
				adjacent = adjacent || nbr["6"] == full
			}
		}
		if adjacent != (state != down) {
			t.Errorf("%s: interface %s has ospfIfState %d, and a full neighbour on its link: %v",
				k.profile, k.index, state, adjacent)
		}
	}
}

func TestShippedBGPPeersMatchTheMIB(t *testing.T) {
	const maxInt32 = 1<<31 - 1
	const bgpPort = 179
	for k, row := range shippedTableRows(t, bgpPeerEntryOID, "1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 18 19 20 21 24") {
		// INDEX { bgpPeerRemoteAddr }
		if row["7"] != k.index {
			t.Errorf("%s: bgpPeerRemoteAddr.%s = %q, want the index", k.profile, k.index, row["7"])
		}
		for col, name := range map[string]string{"1": "bgpPeerIdentifier", "5": "bgpPeerLocalAddr"} {
			if a, err := netip.ParseAddr(row[col]); err != nil || !a.Is4() {
				t.Errorf("%s: %s.%s = %q, want an IPv4 address", k.profile, name, k.index, row[col])
			}
		}
		if !onOneLink(row["5"], k.index) {
			t.Errorf("%s: bgpPeerLocalAddr.%s = %q, want the other host of the /30", k.profile, k.index, row["5"])
		}
		// Every peer has an established session: message counts and a session time
		// say so.
		column(t, k, row, "2", "bgpPeerState", 6, 6)
		column(t, k, row, "3", "bgpPeerAdminStatus", 2, 2)
		column(t, k, row, "4", "bgpPeerNegotiatedVersion", 4, 4)
		local := column(t, k, row, "6", "bgpPeerLocalPort", 1, 65535)
		remote := column(t, k, row, "8", "bgpPeerRemotePort", 1, 65535)
		if (local == bgpPort) == (remote == bgpPort) {
			t.Errorf("%s: peer %s has ports %d and %d, want one of them to be %d", k.profile, k.index, local, remote, bgpPort)
		}
		column(t, k, row, "9", "bgpPeerRemoteAs", minProfileAS, maxProfileAS)

		up := column(t, k, row, "16", "bgpPeerFsmEstablishedTime", 1, maxInt32)
		column(t, k, row, "15", "bgpPeerFsmEstablishedTransitions", 1, 100)
		column(t, k, row, "24", "bgpPeerInUpdateElapsedTime", 0, up)

		hold := column(t, k, row, "18", "bgpPeerHoldTime", 3, 65535)
		keepalive := column(t, k, row, "19", "bgpPeerKeepAlive", 1, 21845)
		holdConf := column(t, k, row, "20", "bgpPeerHoldTimeConfigured", 3, 65535)
		keepaliveConf := column(t, k, row, "21", "bgpPeerKeepAliveConfigured", 1, 21845)
		if hold > holdConf || 3*keepalive > hold || 3*keepaliveConf > holdConf {
			t.Errorf("%s: peer %s has hold time %d and keepalive %d, configured %d and %d; a keepalive is at "+
				"most a third of its hold time, and the hold time at most the configured one",
				k.profile, k.index, hold, keepalive, holdConf, keepaliveConf)
			continue
		}

		// A session stays up when a message comes within each hold time. It carries
		// its updates, an OPEN, a keepalive that confirms it, and a keepalive per
		// interval, which RFC 4271 lets a speaker shorten to three quarters.
		for _, c := range []struct{ updates, updatesName, total, totalName string }{
			{"10", "bgpPeerInUpdates", "12", "bgpPeerInTotalMessages"},
			{"11", "bgpPeerOutUpdates", "13", "bgpPeerOutTotalMessages"},
		} {
			updates := column(t, k, row, c.updates, c.updatesName, 0, maxInt32)
			total := column(t, k, row, c.total, c.totalName, 1, maxInt32)
			least := max(updates+1, up/max(hold, 1))
			most := updates + 4*up/(3*max(keepalive, 1)) + 2
			if total < least || total > most {
				t.Errorf("%s: %s.%s = %d, want %d to %d for %d updates and a session of %d s",
					k.profile, c.totalName, k.index, total, least, most, updates, up)
			}
		}

		// Two bytes, both zero on a connection that has seen no error.
		lastError := bgpPeerEntryOID + "14." + k.index
		if got, want := encodeTypedValue(lastError, row["14"]), []byte{ASN1_OCTET_STRING, 2, 0, 0}; !bytes.Equal(got, want) {
			t.Errorf("%s: bgpPeerLastError.%s goes out as % x, want % x", k.profile, k.index, got, want)
		}
	}
}

// bgpVersion is a bit string in which bit i, from the most significant one,
// stands for version i+1. Version 4 alone is 0x10. bgpLocalAs is held to the same
// AS numbers as the peers.
func TestShippedBGPScalarsMatchTheMIB(t *testing.T) {
	seen := 0
	for _, e := range shippedSNMPEntries(t) {
		if e.OID == bgpLocalAsOID {
			row := map[string]string{"2": e.Value}
			column(t, tableRow{e.Profile, "0"}, row, "2", "bgpLocalAs", minProfileAS, maxProfileAS)
		}
		if e.OID != bgpVersionOID {
			continue
		}
		seen++
		if got, want := encodeTypedValue(e.OID, e.Value), []byte{ASN1_OCTET_STRING, 1, 0x10}; !bytes.Equal(got, want) {
			t.Errorf("%s: bgpVersion.0 goes out as % x, want % x", e.Profile, got, want)
		}
	}
	if seen != routingProfiles {
		t.Errorf("%d profiles serve bgpVersion.0, want %d", seen, routingProfiles)
	}
}
