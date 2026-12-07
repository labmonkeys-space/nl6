/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"testing"
)

// hpe_proliant_dl380 shipped static hrStorageSize.3 and hrStorageUsed.3 rows
// of 262144000 and 91750400 in units of 1024 on its hrStorageVirtualMemory
// row: 250 GiB of virtual memory on a host whose profile serves 64 GiB of RAM
// and whose CLI prints 2 GiB of swap.
//
// The profile now maps both OIDs to MetricHrVirtualMemorySize and
// MetricHrVirtualMemoryUsed, and the engine serves RAM plus swap in row 3's
// own units: 69206016 for the size, the engine's used plus 1572864 for used.
// A static row on an engine-owned OID is dead data, so
// TestNoShippedStaticRowShadowsAMetricOID requires the two rows deleted. DO NOT
// restore them with a "better" number: the engine answers both OIDs on GET and
// on a walk.
//
// Both golden digests move: two (profile, OID, tag) triples go, and no other
// shipped resource or catalog names either OID, so both names leave the corpus.
// TestHpeVirtualMemoryNamesLeftTheCorpus measures it.
//
// The old values were read out of git at the parent with
// `git show ba8b6aa:go/nl6/resources/hpe_proliant_dl380/hpe_proliant_dl380_snmp_6.json`,
// and TestHpeVirtualMemoryLedgerValuesMatchTheParentRevision pins the table
// against a digest of that read.

// hpeVirtualMemoryParentRevision is the revision this change was taken from,
// and the one its two golden digests below were taken at.
const hpeVirtualMemoryParentRevision = "ba8b6aa"

// The two "before" digests are the values shippedTagDigest and
// shippedOIDEncodingDigest held at the parent, NOT re-derived from the edited
// tree.
const (
	shippedTagDigestBeforeHpeVirtualMemory         = "0534a46f53be71c810de55559cb1344760312056bc8f45f0b6489776f6513f17"
	shippedOIDEncodingDigestBeforeHpeVirtualMemory = "72ef836f98b7480cc27f8eee2318209047c47b8a9293b81f42f85ae52d150b15"
)

// hpeVirtualMemoryDeletedEntries are the two rows this change removed, read
// out of git at the parent.
var hpeVirtualMemoryDeletedEntries = []struct{ profile, oid, oldValue string }{
	{"hpe_proliant_dl380.json", hrStorageSize3OID, "262144000"},
	{"hpe_proliant_dl380.json", hrStorageUsed3OID, "91750400"},
}

// hpeVirtualMemoryValueDigestAtParent is a SHA-256 over the sorted
// "profile\toid\toldValue" lines of the two rows as they existed at the
// parent, computed from the git read above, never from the table.
const hpeVirtualMemoryValueDigestAtParent = "a6c097648b872ff50e22d49c27bb0d22c4d748878457a111b4874d3c031b1d19"

// restoreHpeVirtualMemoryRows reverses this change against a (profile, OID)
// -> value map. Fatal on any row that still ships.
func restoreHpeVirtualMemoryRows(t *testing.T, cur map[[2]string]string) {
	t.Helper()
	for _, d := range hpeVirtualMemoryDeletedEntries {
		reverseProfileEdits(t, cur, d.profile, "hpe_proliant_dl380 hrStorage row 3",
			[]profileRowEdit{{op: editDel, oid: d.oid, before: d.oldValue}})
	}
}

// hpeVirtualMemoryVanishedOIDNames are the OID names this change removed from
// the corpus entirely, in the undotted spelling collectShippedOIDs gathers.
var hpeVirtualMemoryVanishedOIDNames = []string{
	strings.TrimPrefix(hrStorageSize3OID, "."),
	strings.TrimPrefix(hrStorageUsed3OID, "."),
}

// hpeVirtualMemoryOIDNamesBefore is the name-view counterpart of
// restoreHpeVirtualMemoryRows.
func hpeVirtualMemoryOIDNamesBefore(t *testing.T, names []string) []string {
	t.Helper()
	return appendVanishedOIDNames(t, "hpe_proliant_dl380 hrStorage row 3", names, hpeVirtualMemoryVanishedOIDNames)
}

func TestHpeVirtualMemoryDeletionReproducesTheParentCorpus(t *testing.T) {
	got := corpusTagDigestAt(t, corpusValuesAt(t, hpeVirtualMemoryParentRevision), hpeVirtualMemoryParentRevision)
	if got != shippedTagDigestBeforeHpeVirtualMemory {
		t.Errorf("reversing the hpe_proliant_dl380 hrStorage row 3 deletion gives tag digest %s, want %s: "+
			"another shipped row changed without being recorded", got, shippedTagDigestBeforeHpeVirtualMemory)
	}
}

func TestHpeVirtualMemoryRePinIsOnlyTheDeletion(t *testing.T) {
	restored := restoreCorpusOIDNamesTo(t, collectShippedOIDs(t), hpeVirtualMemoryParentRevision)
	if got := corpusOIDNameDigest(restored); got != shippedOIDEncodingDigestBeforeHpeVirtualMemory {
		t.Errorf("restoring the hpe_proliant_dl380 hrStorage row 3 names gives digest %s, want %s: the re-pin "+
			"is NOT the deletion alone", got, shippedOIDEncodingDigestBeforeHpeVirtualMemory)
	}
}

// TestHpeVirtualMemoryLedgerValuesMatchTheParentRevision pins the recorded old
// values against the tree at the parent. If it fails after an edit to the
// table, the table is wrong: the parent revision cannot change.
func TestHpeVirtualMemoryLedgerValuesMatchTheParentRevision(t *testing.T) {
	var lines []string
	for _, d := range hpeVirtualMemoryDeletedEntries {
		lines = append(lines, fmt.Sprintf("%s\t%s\t%s", d.profile, d.oid, d.oldValue))
	}
	sort.Strings(lines)
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != hpeVirtualMemoryValueDigestAtParent {
		t.Errorf("ledger value digest = %s, want %s (%d rows): the recorded rows no longer match what %s shipped",
			got, hpeVirtualMemoryValueDigestAtParent, len(lines), hpeVirtualMemoryParentRevision)
	}
}

// TestHpeVirtualMemoryNamesLeftTheCorpus makes "the names vanished entirely"
// a measurement.
func TestHpeVirtualMemoryNamesLeftTheCorpus(t *testing.T) {
	shipped := map[string]struct{}{}
	for _, o := range collectShippedOIDs(t) {
		shipped[strings.TrimPrefix(o, ".")] = struct{}{}
	}
	for _, o := range hpeVirtualMemoryVanishedOIDNames {
		if _, ok := shipped[o]; ok {
			t.Errorf("%s is named by a shipped resource or catalog again", o)
		}
	}
}
