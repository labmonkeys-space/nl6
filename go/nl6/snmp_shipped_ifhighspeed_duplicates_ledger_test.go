/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Five profiles listed 111 ifHighSpeed rows twice, with the same value, in two
// parts. A profile that lists one OID twice is now refused at load, so one copy
// of each pair is deleted: the one outside <profile>_snmp_ifxtable.json, which
// holds the rest of the ifXTable row.
//
//	cisco_nexus_9500   25 rows in _snmp_2.json, 39 in _snmp_3.json
//	juniper_mx960      32 rows in _snmp_3.json
//	nvidia_dgx_a100, nvidia_dgx_h100, nvidia_hgx_h200
//	                   5 rows each in _snmp_system.json
//
// Both corpus digests collapse repeated rows before they hash, so neither moves
// and this link reverses nothing. The test below is what records the edit.

// ifHighSpeedDuplicatesParentRevision is main at branch time.
const ifHighSpeedDuplicatesParentRevision = "9cddf8b"

const ifHighSpeedColumnPrefix = ".1.3.6.1.2.1.31.1.1.1.15."

// ifHighSpeedDuplicatesDigestAtParent is a SHA-256 over the sorted
// "profile\toid\tvalue" lines of the 111 deleted copies, read with
// `git show 9cddf8be:` from the six parts above, never from this tree.
const ifHighSpeedDuplicatesDigestAtParent = "9bf2ba18529343e0f061d03a43b11454367b30357d200428f3397a3b82970349"

// TestIfHighSpeedDuplicatesKeepTheirValues requires the copies that stay to
// carry what the deleted ones carried: each OID once, in the ifXTable part,
// with the parent's value.
func TestIfHighSpeedDuplicatesKeepTheirValues(t *testing.T) {
	// The ifIndex range listed twice. juniper_mx960 has other rows, listed once.
	profiles := map[string]struct{ first, last int }{
		"cisco_nexus_9500.json": {1, 64},
		"juniper_mx960.json":    {49, 80},
		"nvidia_dgx_a100.json":  {1, 5},
		"nvidia_dgx_h100.json":  {1, 5},
		"nvidia_hgx_h200.json":  {1, 5},
	}
	got := map[string]int{}
	var lines []string
	for _, e := range shippedSNMPEntries(t) {
		r, ok := profiles[e.Profile]
		index, isRow := strings.CutPrefix(e.OID, ifHighSpeedColumnPrefix)
		if !ok || !isRow {
			continue
		}
		if n, err := strconv.Atoi(index); err != nil || n < r.first || n > r.last {
			continue
		}
		if !strings.HasSuffix(e.Part, "_snmp_ifxtable.json") {
			t.Errorf("%s: %s sits outside the ifXTable part", e.Part, e.OID)
		}
		got[e.Profile]++
		lines = append(lines, e.Profile+"\t"+e.OID+"\t"+e.Value+"\n")
	}
	for p, r := range profiles {
		if want := r.last - r.first + 1; got[p] != want {
			t.Errorf("%s has %d of these ifHighSpeed rows, want %d", p, got[p], want)
		}
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "")))
	if d := hex.EncodeToString(sum[:]); d != ifHighSpeedDuplicatesDigestAtParent {
		t.Errorf("ifHighSpeed digest = %s, want %s: a served value moved with the deletion", d, ifHighSpeedDuplicatesDigestAtParent)
	}
}
