/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The 14 profiles that serve OSPF-MIB (RFC 4750) and BGP4-MIB (RFC 4273) had
// ospfIfTable and bgpPeerTable rows that do not match the MIBs:
//
//   - ospfIfTable had no ospfAddressLessIf in its index, its hello and dead
//     intervals sat one column early, and on ten profiles the second interface was
//     disabled in OSPF with an adjacency on it.
//   - bgpPeerTable had the remote AS in bgpPeerRemoteAddr, and the columns from
//     the remote AS to the message counts, the last error and the timers each
//     held the value of the next one. The message counts were also 12 to 22 times
//     what the session time allows, and one remote port was above 65535.
//   - bgpVersion.0 was the integer 10 in place of a bit string.
//
// snmp_routing_tables_test.go holds the tables to the MIBs. This file records
// what they were.
//
// Both golden digests move: OID names enter and leave the corpus, and the tags of
// bgpPeerRemoteAddr, bgpPeerLastError and bgpVersion change.
//
// The two tables below were generated from
// `git show ce8713f:go/nl6/resources/<type>/<type>_snmp_ospf_bgp.json`, and
// TestRoutingTablesLedgerValuesMatchTheParentRevision pins them against a digest
// of that read.

// routingTablesParentRevision is the revision this change was taken from, and the
// one its two golden digests below were taken at.
const routingTablesParentRevision = "ce8713f"

// The values shippedTagDigest and shippedOIDEncodingDigest held at the parent,
// NOT re-derived from the edited tree.
const (
	shippedTagDigestBeforeRoutingTables         = "4ad272fb4ea13db4de3d3561bb3bd2fdc529d861376cf442a0b9683946045f9c"
	shippedOIDEncodingDigestBeforeRoutingTables = "a04e1250be5aa0d788307af8a73a6ddd63cf52b5208e80d5d6f1dea5bce63b25"
)

// routingTablesValueDigestAtParent is a SHA-256 over the sorted
// "profile\toid\tvalue" lines of every row this change deleted or rewrote, as it
// existed at the parent, computed from the git read above, never from the tables.
const routingTablesValueDigestAtParent = "1d5f73320d0f3b23c83574e612efb3aeebc6e12449c4aeea8da2bfd54a1fa6a8"

const routingTablesLabel = "ospfIfTable and bgpPeerTable held to their MIBs"

// ospfInterfacesBefore is ospfIfAdminStat and ospfIfState of every interface. The
// other columns were the same on all of them.
var ospfInterfacesBefore = []struct{ profile, addr, admin, state string }{
	{"arista_7280r3.json", "10.11.1.1", "1", "5"},
	{"arista_7280r3.json", "10.11.2.1", "2", "6"},
	{"asr9k.json", "10.1.1.1", "1", "5"},
	{"asr9k.json", "10.1.2.1", "2", "6"},
	{"cisco_asr9902.json", "10.1.1.1", "1", "5"},
	{"cisco_asr9902.json", "10.1.2.1", "2", "6"},
	{"cisco_catalyst_9500.json", "10.4.1.1", "1", "5"},
	{"cisco_catalyst_9500.json", "10.4.2.1", "2", "6"},
	{"cisco_crs_x.json", "10.2.1.1", "1", "5"},
	{"cisco_crs_x.json", "10.2.2.1", "2", "6"},
	{"cisco_ios.json", "10.3.1.1", "1", "6"},
	{"cisco_ios.json", "10.3.2.1", "1", "6"},
	{"cisco_nexus_9500.json", "10.10.1.1", "1", "5"},
	{"cisco_nexus_9500.json", "10.10.2.1", "2", "6"},
	{"extreme_vsp4450.json", "10.12.1.1", "1", "5"},
	{"extreme_vsp4450.json", "10.12.2.1", "2", "6"},
	{"huawei_ne8000.json", "10.4.1.1", "1", "5"},
	{"huawei_ne8000.json", "10.4.2.1", "2", "6"},
	{"juniper_mx10004.json", "10.7.1.1", "1", "6"},
	{"juniper_mx10004.json", "10.7.2.1", "1", "6"},
	{"juniper_mx240.json", "10.7.1.1", "1", "6"},
	{"juniper_mx240.json", "10.7.2.1", "1", "6"},
	{"juniper_mx960.json", "10.6.1.1", "1", "5"},
	{"juniper_mx960.json", "10.6.2.1", "2", "6"},
	{"nec_ix3315.json", "10.8.1.1", "1", "6"},
	{"nec_ix3315.json", "10.8.2.1", "1", "6"},
	{"nokia_7750_sr12.json", "10.5.1.1", "1", "5"},
	{"nokia_7750_sr12.json", "10.5.2.1", "2", "6"},
}

// bgpPeersBefore is what columns .7, .9 to .12 and .14 of every peer held, named
// by what the values are and not by the column they sat in. established is
// bgpPeerFsmEstablishedTime, which this change leaves alone and takes the message
// counts from.
var bgpPeersBefore = []struct {
	profile, peer, as, inUpdates, outUpdates, inTotal, outTotal, transitions string
	established                                                              int
}{
	{"arista_7280r3.json", "10.11.1.2", "65011", "9567", "7123", "423560", "423445", "2", 1036800},
	{"arista_7280r3.json", "10.11.2.2", "65011", "8923", "6234", "387210", "387100", "3", 950400},
	{"asr9k.json", "10.1.1.2", "65001", "15234", "10482", "672410", "672305", "2", 1382400},
	{"asr9k.json", "10.1.2.2", "65001", "11876", "9341", "584920", "584815", "3", 1296000},
	{"cisco_asr9902.json", "10.1.1.2", "65001", "15234", "10482", "672410", "672305", "2", 1382400},
	{"cisco_asr9902.json", "10.1.2.2", "65001", "11876", "9341", "584920", "584815", "3", 1296000},
	{"cisco_catalyst_9500.json", "10.4.1.2", "65004", "12456", "8923", "541230", "541118", "2", 1209600},
	{"cisco_catalyst_9500.json", "10.4.2.2", "65004", "10234", "7891", "498760", "498650", "3", 1123200},
	{"cisco_crs_x.json", "10.2.1.2", "65001", "18432", "12876", "742310", "742198", "1", 1468800},
	{"cisco_crs_x.json", "10.2.2.2", "65002", "14567", "11234", "698450", "698312", "2", 1209600},
	{"cisco_ios.json", "10.3.1.2", "65001", "4521", "3872", "312450", "312380", "3", 1036800},
	{"cisco_ios.json", "10.3.2.2", "65003", "3987", "3456", "289120", "289045", "2", 950400},
	{"cisco_nexus_9500.json", "10.10.1.2", "65010", "21456", "15678", "892340", "892210", "2", 1555200},
	{"cisco_nexus_9500.json", "10.10.2.2", "65010", "18734", "13245", "756430", "756310", "3", 1468800},
	{"extreme_vsp4450.json", "10.12.1.2", "65012", "5678", "4123", "267890", "267780", "2", 864000},
	{"extreme_vsp4450.json", "10.12.2.2", "65012", "4891", "3567", "234560", "234450", "3", 777600},
	{"huawei_ne8000.json", "10.4.1.2", "65002", "16823", "11456", "691240", "691130", "1", 1555200},
	{"huawei_ne8000.json", "10.4.2.2", "65001", "13245", "9876", "623480", "623370", "2", 1382400},
	{"juniper_mx10004.json", "10.7.1.2", "65001", "5234", "4567", "345670", "345590", "2", 1123200},
	{"juniper_mx10004.json", "10.7.2.2", "65003", "4123", "3789", "298760", "298680", "3", 864000},
	{"juniper_mx240.json", "10.7.1.2", "65001", "5234", "4567", "345670", "345590", "2", 1123200},
	{"juniper_mx240.json", "10.7.2.2", "65003", "4123", "3789", "298760", "298680", "3", 864000},
	{"juniper_mx960.json", "10.6.1.2", "65001", "17654", "12345", "718920", "718810", "1", 1512000},
	{"juniper_mx960.json", "10.6.2.2", "65001", "15432", "11234", "682340", "682230", "2", 1296000},
	{"nec_ix3315.json", "10.8.1.2", "65002", "3456", "2987", "256780", "256710", "2", 1036800},
	{"nec_ix3315.json", "10.8.2.2", "65002", "2876", "2543", "234560", "234490", "1", 950400},
	{"nokia_7750_sr12.json", "10.5.1.2", "65001", "14231", "10543", "654320", "654210", "2", 1425600},
	{"nokia_7750_sr12.json", "10.5.2.2", "65002", "12876", "9654", "612340", "612230", "1", 1339200},
}

// routingTablesEdits lists the edits of each profile.
func routingTablesEdits(t *testing.T) map[string][]profileRowEdit {
	t.Helper()
	edits := map[string][]profileRowEdit{}
	for _, i := range ospfInterfacesBefore {
		row := func(col, index string) string { return ospfIfEntryOID + col + "." + index }
		for _, c := range []struct{ col, before, after string }{
			{"1", i.addr, i.addr}, {"2", "0", "0"}, {"3", "0.0.0.0", "0.0.0.0"}, {"5", i.admin, "1"},
			{"6", "1", "1"}, {"8", "10", "5"}, {"9", "40", "10"}, {"12", i.state, i.state},
		} {
			edits[i.profile] = append(edits[i.profile],
				profileRowEdit{op: editDel, oid: row(c.col, i.addr), before: c.before},
				profileRowEdit{op: editAdd, oid: row(c.col, i.addr+".0"), after: c.after})
		}
		edits[i.profile] = append(edits[i.profile], profileRowEdit{op: editAdd, oid: row("10", i.addr+".0"), after: "40"})
	}
	for _, p := range bgpPeersBefore {
		row := func(col string) string { return bgpPeerEntryOID + col + "." + p.peer }
		// The updates, a keepalive per 60 s and one OPEN.
		total := func(updates string) string {
			n, err := strconv.Atoi(updates)
			if err != nil {
				t.Fatal(err)
			}
			return strconv.Itoa(n + p.established/60 + 1)
		}
		edits[p.profile] = append(edits[p.profile],
			profileRowEdit{op: editChg, oid: row("7"), before: p.as, after: p.peer},
			profileRowEdit{op: editChg, oid: row("9"), before: p.inUpdates, after: p.as},
			profileRowEdit{op: editChg, oid: row("10"), before: p.outUpdates, after: p.inUpdates},
			profileRowEdit{op: editChg, oid: row("11"), before: p.inTotal, after: p.outUpdates},
			profileRowEdit{op: editChg, oid: row("12"), before: p.outTotal, after: total(p.inUpdates)},
			profileRowEdit{op: editAdd, oid: row("13"), after: total(p.outUpdates)},
			profileRowEdit{op: editChg, oid: row("14"), before: p.transitions, after: "\x00\x00"},
			profileRowEdit{op: editAdd, oid: row("15"), after: p.transitions},
			profileRowEdit{op: editAdd, oid: row("18"), after: "180"},
			profileRowEdit{op: editChg, oid: row("19"), before: "180", after: "60"},
			profileRowEdit{op: editChg, oid: row("20"), before: "60", after: "180"},
			profileRowEdit{op: editAdd, oid: row("21"), after: "60"})
	}
	for profile := range edits {
		edits[profile] = append(edits[profile], profileRowEdit{op: editChg, oid: bgpVersionOID, before: "10", after: "\x10"})
	}
	const nexus = "cisco_nexus_9500.json"
	edits[nexus] = append(edits[nexus],
		profileRowEdit{op: editChg, oid: bgpPeerEntryOID + "8.10.10.1.2", before: "67234", after: "57234"})
	return edits
}

// restoreRoutingTables reverses this change against a (profile, OID) -> value
// map. Fatal on any row not in the state the change left it in.
func restoreRoutingTables(t *testing.T, cur map[[2]string]string) {
	t.Helper()
	for profile, edits := range routingTablesEdits(t) {
		reverseProfileEdits(t, cur, profile, routingTablesLabel, edits)
	}
}

// routingTablesOIDNamesBefore is the name-view counterpart of
// restoreRoutingTables.
func routingTablesOIDNamesBefore(t *testing.T, names []string) []string {
	t.Helper()
	moved := map[profileEditOp][]string{}
	for _, edits := range routingTablesEdits(t) {
		for _, e := range edits {
			moved[e.op] = append(moved[e.op], strings.TrimPrefix(e.oid, "."))
		}
	}
	for op := range moved { // two profiles can name the same row
		slices.Sort(moved[op])
		moved[op] = slices.Compact(moved[op])
	}
	return reverseOIDNameEdits(t, names, routingTablesLabel, moved[editAdd], moved[editDel])
}

func TestRoutingTablesReproduceTheParentCorpus(t *testing.T) {
	got := corpusTagDigestAt(t, corpusValuesAt(t, routingTablesParentRevision), routingTablesParentRevision)
	if got != shippedTagDigestBeforeRoutingTables {
		t.Errorf("reversing the ospfIfTable and bgpPeerTable change gives tag digest %s, want %s: "+
			"another shipped row changed without being recorded", got, shippedTagDigestBeforeRoutingTables)
	}
}

func TestRoutingTablesRePinIsOnlyTheEdit(t *testing.T) {
	restored := restoreCorpusOIDNamesTo(t, collectShippedOIDs(t), routingTablesParentRevision)
	if got := corpusOIDNameDigest(restored); got != shippedOIDEncodingDigestBeforeRoutingTables {
		t.Errorf("restoring the ospfIfTable and bgpPeerTable names gives digest %s, want %s: the re-pin is "+
			"NOT this change alone", got, shippedOIDEncodingDigestBeforeRoutingTables)
	}
}

// TestRoutingTablesLedgerValuesMatchTheParentRevision pins the recorded old
// values against the tree at the parent. If it fails after an edit to the tables,
// the tables are wrong: the parent revision cannot change.
func TestRoutingTablesLedgerValuesMatchTheParentRevision(t *testing.T) {
	var lines []string
	for profile, edits := range routingTablesEdits(t) {
		for _, e := range edits {
			if e.op != editAdd {
				lines = append(lines, fmt.Sprintf("%s\t%s\t%s\n", profile, e.oid, e.before))
			}
		}
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "")))
	if got := hex.EncodeToString(sum[:]); got != routingTablesValueDigestAtParent {
		t.Errorf("ledger value digest = %s, want %s (%d rows): the recorded rows no longer match what %s shipped",
			got, routingTablesValueDigestAtParent, len(lines), routingTablesParentRevision)
	}
}
