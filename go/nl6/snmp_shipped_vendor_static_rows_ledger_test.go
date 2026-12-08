/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"testing"
)

// This change moves vendor static rows that answered at an object or
// instance no real device of the modelled platform answers. It deletes them,
// replaces them with the object the platform does answer, or completes the
// table row an engine reading sits on. vendorStaticRowsEdits holds one edit
// list per profile, and every list reverses against the same parent.
//
// Per profile:
//
//	extreme_vsp4450  the three ExtremeXOS rows 1916.1.1.1.{1,2,4}.0 are
//	                 DELETED. A VSP 4450 runs VOSS, and no LibreNMS VOSS
//	                 capture answers any 1916.1 object. VOSS answers its
//	                 serial and version from RAPID-CITY-MIB instead, so
//	                 rcChasSerialNumber.0 (the serial the EXOS row carried)
//	                 and rcSysVersion.0 (the release and build date the SSH
//	                 output shows, in the VOSS string form) are ADDED.
//
// shippedTagDigest and shippedOIDEncodingDigest are re-pinned for the whole
// change. Each removed or added OID name is listed below, and the name view
// is fatal if one of them is still shipped or missing.
//
// Every before value is read out of git at the parent, with
// `git show 002fe61c:go/nl6/resources/<profile>/<part>.json`, never retyped.
// vendorStaticRowsBeforeValueDigestAtParent is re-derived from that read
// whenever an edit list gains or loses a deleted or rewritten row.

// vendorStaticRowsParentRevision is the revision this change was taken from,
// and the one its golden digests below were taken at.
const vendorStaticRowsParentRevision = "002fe61c"

// The two "before" digests are the values shippedTagDigest and
// shippedOIDEncodingDigest held at the parent, NOT re-derived from the edited
// tree.
const (
	shippedTagDigestBeforeVendorStaticRows         = "c45e2d4fdba90d8c785af3d72a53306aa7366445d4060e4ca2da6a0bbb9efead"
	shippedOIDEncodingDigestBeforeVendorStaticRows = "a2693c99c6d683cbb3814a301c89cdf60a4c8140e48d4146d0b2032b8566d00e"
)

// vendorStaticRowsEdits are this change's row edits, per profile, with every
// before value as the parent shipped it.
var vendorStaticRowsEdits = map[string][]profileRowEdit{
	"extreme_vsp4450.json": {
		{op: editDel, oid: ".1.3.6.1.4.1.1916.1.1.1.1.0", before: "EX-VSP4450-001"},
		{op: editDel, oid: ".1.3.6.1.4.1.1916.1.1.1.2.0", before: "22"},
		{op: editDel, oid: ".1.3.6.1.4.1.1916.1.1.1.4.0", before: "38"},
		{op: editAdd, oid: ".1.3.6.1.4.1.2272.1.4.2.0", after: "EX-VSP4450-001"},                                           // rcChasSerialNumber
		{op: editAdd, oid: ".1.3.6.1.4.1.2272.1.1.7.0", after: "8.10.1.0_B011 (GA) build on Thu Oct 20 12:00:00 EDT 2022"}, // rcSysVersion
	},
}

// vendorStaticRowsBeforeValueDigestAtParent is a SHA-256 over the sorted
// "profile\toid\tbefore" lines of every deleted and rewritten row, computed
// from the git read above, never from the table.
const vendorStaticRowsBeforeValueDigestAtParent = "d43a53ea5c5ef7b5954e0afdaf5fab571c4f58a1ae2f4faadbe8e7c3be92a449"

// restoreVendorStaticRows reverses this change against a (profile, OID) ->
// value map. Fatal on any row not as recorded.
func restoreVendorStaticRows(t *testing.T, cur map[[2]string]string) {
	t.Helper()
	for profile, edits := range vendorStaticRowsEdits {
		reverseProfileEdits(t, cur, profile, profile+" vendor static rows", edits)
	}
}

// The OID names this change took out of the corpus and brought into it, in the
// undotted spelling collectShippedOIDs gathers.
var (
	vendorStaticRowsRemovedOIDNames = []string{
		"1.3.6.1.4.1.1916.1.1.1.1.0",
		"1.3.6.1.4.1.1916.1.1.1.2.0",
		"1.3.6.1.4.1.1916.1.1.1.4.0",
	}
	vendorStaticRowsAddedOIDNames = []string{
		"1.3.6.1.4.1.2272.1.1.7.0",
		"1.3.6.1.4.1.2272.1.4.2.0",
	}
)

// vendorStaticRowsOIDNamesBefore is the name-view counterpart of
// restoreVendorStaticRows.
func vendorStaticRowsOIDNamesBefore(t *testing.T, names []string) []string {
	t.Helper()
	return reverseOIDNameEdits(t, names, "vendor static rows",
		vendorStaticRowsAddedOIDNames, vendorStaticRowsRemovedOIDNames)
}

func TestVendorStaticRowsReproduceTheParentCorpus(t *testing.T) {
	got := corpusTagDigestAt(t, corpusValuesAt(t, vendorStaticRowsParentRevision), vendorStaticRowsParentRevision)
	if got != shippedTagDigestBeforeVendorStaticRows {
		t.Errorf("reversing the vendor static rows change gives tag digest %s, want %s: another "+
			"shipped row changed without being recorded", got, shippedTagDigestBeforeVendorStaticRows)
	}
}

func TestVendorStaticRowsRePinIsOnlyTheEdit(t *testing.T) {
	restored := restoreCorpusOIDNamesTo(t, collectShippedOIDs(t), vendorStaticRowsParentRevision)
	if got := corpusOIDNameDigest(restored); got != shippedOIDEncodingDigestBeforeVendorStaticRows {
		t.Errorf("restoring the vendor static rows names gives digest %s, want %s: the re-pin "+
			"is NOT the edit alone", got, shippedOIDEncodingDigestBeforeVendorStaticRows)
	}
}

// TestVendorStaticRowsBeforeValuesMatchTheParentRevision pins the recorded old
// values against the tree at the parent. The tag digest cannot see a wrong
// value of the right kind. If this fails after an edit to the table, the table
// is wrong: the parent revision cannot change.
func TestVendorStaticRowsBeforeValuesMatchTheParentRevision(t *testing.T) {
	var lines []string
	for profile, edits := range vendorStaticRowsEdits {
		for _, e := range edits {
			if e.op != editAdd {
				lines = append(lines, fmt.Sprintf("%s\t%s\t%s", profile, e.oid, e.before))
			}
		}
	}
	sort.Strings(lines)
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != vendorStaticRowsBeforeValueDigestAtParent {
		t.Errorf("before-value digest = %s, want %s (%d rows): the recorded rows no longer match what %s shipped",
			got, vendorStaticRowsBeforeValueDigestAtParent, len(lines), vendorStaticRowsParentRevision)
	}
}
