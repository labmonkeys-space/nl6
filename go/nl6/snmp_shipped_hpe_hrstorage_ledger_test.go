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

// hpe_proliant_dl380 shipped static hrStorageSize.1 and hrStorageUsed.1 rows
// of 131072000 and 78643200 in units of 1024 on its hrStorageRam row: 125 GiB,
// while cpqHoPhysicalMemorySize served the profile's 64 GiB from the engine and
// the CLI said 64Gi. One box answered with two memory sizes.
//
// The profile now maps both OIDs to MetricHrStorageSize and
// MetricHrStorageUsed, as dell_poweredge_r750 does, so the engine serves them
// in the row's own units. A static row on an engine-owned OID is dead data, so
// TestNoShippedStaticRowShadowsAMetricOID requires the two rows deleted. DO NOT
// restore them with a "better" number: the engine answers both OIDs on GET and
// on a walk.
//
// Both golden digests move: two (profile, OID, tag) triples go, and no other
// shipped resource or catalog names either OID, so both names leave the corpus.
// TestHpeHrStorageNamesLeftTheCorpus measures it.
//
// The old values were read out of git at the parent with
// `git show 4a2c6bc:go/nl6/resources/hpe_proliant_dl380/hpe_proliant_dl380_snmp_6.json`,
// and TestHpeHrStorageLedgerValuesMatchTheParentRevision pins the table
// against a digest of that read.

// hpeHrStorageParentRevision is the revision this change was taken from, and
// the one its two golden digests below were taken at.
const hpeHrStorageParentRevision = "4a2c6bc"

// The two "before" digests are the values shippedTagDigest and
// shippedOIDEncodingDigest held at the parent, NOT re-derived from the edited
// tree.
const (
	shippedTagDigestBeforeHpeHrStorage         = "a85414a9a5c67bddf9a1a9b925eb1f18f5fd5fe17b49e1b646f3040944c6111d"
	shippedOIDEncodingDigestBeforeHpeHrStorage = "efa0e6357821b8c8843d7904a7a4ea8ae9f53fa5889ef19742d1ee0351a3ebff"
)

// hpeHrStorageDeletedEntries are the two rows this change removed, read out of
// git at the parent.
var hpeHrStorageDeletedEntries = []struct{ profile, oid, oldValue string }{
	{"hpe_proliant_dl380.json", hrStorageSize1OID, "131072000"},
	{"hpe_proliant_dl380.json", hrStorageUsed1OID, "78643200"},
}

// hpeHrStorageValueDigestAtParent is a SHA-256 over the sorted
// "profile\toid\toldValue" lines of the two rows as they existed at the
// parent, computed from the git read above, never from the table.
const hpeHrStorageValueDigestAtParent = "da177f116b667d87d66f0cf258dd461c68a3de8b9f553a3f01181c44dcc1f111"

// restoreHpeHrStorageRows reverses this change against a (profile, OID) ->
// value map. Fatal on any row that still ships.
func restoreHpeHrStorageRows(t *testing.T, cur map[[2]string]string) {
	t.Helper()
	for _, d := range hpeHrStorageDeletedEntries {
		reverseProfileEdits(t, cur, d.profile, "hpe_proliant_dl380 hrStorage row 1",
			[]profileRowEdit{{op: editDel, oid: d.oid, before: d.oldValue}})
	}
}

// hpeHrStorageVanishedOIDNames are the OID names this change removed from the
// corpus entirely, in the undotted spelling collectShippedOIDs gathers.
var hpeHrStorageVanishedOIDNames = []string{
	strings.TrimPrefix(hrStorageSize1OID, "."),
	strings.TrimPrefix(hrStorageUsed1OID, "."),
}

// hpeHrStorageOIDNamesBefore is the name-view counterpart of
// restoreHpeHrStorageRows.
func hpeHrStorageOIDNamesBefore(t *testing.T, names []string) []string {
	t.Helper()
	return appendVanishedOIDNames(t, "hpe_proliant_dl380 hrStorage row 1", names, hpeHrStorageVanishedOIDNames)
}

func TestHpeHrStorageDeletionReproducesTheParentCorpus(t *testing.T) {
	got := corpusTagDigestAt(t, corpusValuesAt(t, hpeHrStorageParentRevision), hpeHrStorageParentRevision)
	if got != shippedTagDigestBeforeHpeHrStorage {
		t.Errorf("reversing the hpe_proliant_dl380 hrStorage deletion gives tag digest %s, want %s: "+
			"another shipped row changed without being recorded", got, shippedTagDigestBeforeHpeHrStorage)
	}
}

func TestHpeHrStorageRePinIsOnlyTheDeletion(t *testing.T) {
	restored := restoreCorpusOIDNamesTo(t, collectShippedOIDs(t), hpeHrStorageParentRevision)
	if got := corpusOIDNameDigest(restored); got != shippedOIDEncodingDigestBeforeHpeHrStorage {
		t.Errorf("restoring the hpe_proliant_dl380 hrStorage names gives digest %s, want %s: the re-pin "+
			"is NOT the deletion alone", got, shippedOIDEncodingDigestBeforeHpeHrStorage)
	}
}

// TestHpeHrStorageLedgerValuesMatchTheParentRevision pins the recorded old
// values against the tree at the parent. If it fails after an edit to the
// table, the table is wrong: the parent revision cannot change.
func TestHpeHrStorageLedgerValuesMatchTheParentRevision(t *testing.T) {
	var lines []string
	for _, d := range hpeHrStorageDeletedEntries {
		lines = append(lines, fmt.Sprintf("%s\t%s\t%s", d.profile, d.oid, d.oldValue))
	}
	sort.Strings(lines)
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != hpeHrStorageValueDigestAtParent {
		t.Errorf("ledger value digest = %s, want %s (%d rows): the recorded rows no longer match what %s shipped",
			got, hpeHrStorageValueDigestAtParent, len(lines), hpeHrStorageParentRevision)
	}
}

// TestHpeHrStorageNamesLeftTheCorpus makes "the names vanished entirely" a
// measurement.
func TestHpeHrStorageNamesLeftTheCorpus(t *testing.T) {
	shipped := map[string]struct{}{}
	for _, o := range collectShippedOIDs(t) {
		shipped[strings.TrimPrefix(o, ".")] = struct{}{}
	}
	for _, o := range hpeHrStorageVanishedOIDNames {
		if _, ok := shipped[o]; ok {
			t.Errorf("%s is named by a shipped resource or catalog again", o)
		}
	}
}
