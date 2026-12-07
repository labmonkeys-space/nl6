/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
)

// nvidia_dgx_a100 serves 8x A100-SXM4-80GB, so it is the DGX A100 640GB, which
// ships with 2 TB of system memory (NVIDIA DGX A100 user guide). Its profile
// moves from 1 TiB to 2 TiB, and at 2 TiB hrStorageSize.1 no longer fits
// Integer32 in units of 1024 (2147483648, one over). So the profile's
// hrStorageAllocationUnits.1 is raised to 1 MiB, the units nvidia_dgx_h100 and
// nvidia_hgx_h200 already ship. The engine serves hrStorageSize.1 and
// hrStorageUsed.1 in the row's own units, so both follow the row.
//
// One value changes and no tag moves: the column is untyped in oidTypeTable,
// so 1024 and 1048576 both go out as INTEGER. shippedTagDigest stays as it
// was, and TestDgxA100UnitsReproduceTheParentCorpus pins that. The value is not
// an OID, so no name enters or leaves the corpus and shippedOIDEncodingDigest
// does not move either.
//
// The old value was read out of git at the parent with
// `git show fcb8463:go/nl6/resources/nvidia_dgx_a100/nvidia_dgx_a100_snmp_host.json`,
// and TestDgxA100UnitsLedgerValueMatchesTheParentRevision pins the table
// against a digest of that read.

// dgxA100UnitsParentRevision is the merge base of this change. No resource file
// moved between it and the change.
const dgxA100UnitsParentRevision = "fcb8463"

// shippedTagDigestBeforeDgxA100Units is shippedTagDigest at the parent. It
// equals today's, because no tag moved.
const shippedTagDigestBeforeDgxA100Units = "a85414a9a5c67bddf9a1a9b925eb1f18f5fd5fe17b49e1b646f3040944c6111d"

// dgxA100UnitsEdit is the one row this change rewrote.
var dgxA100UnitsEdit = struct{ profile, oid, before, after string }{
	"nvidia_dgx_a100.json", hrStorageAllocUnits1OID, "1024", "1048576",
}

// dgxA100UnitsValueDigestAtParent is a SHA-256 over the line
// "profile\toid\tvalue\n" of the row at the parent, computed from the git read
// above, never from the table.
const dgxA100UnitsValueDigestAtParent = "fac005ad7b5aad1bc2ef18661192dc833a7cf2d24587d323e1ee3343eb0e3773"

// restoreDgxA100Units reverses this change against a (profile, OID) -> value map.
func restoreDgxA100Units(t *testing.T, cur map[[2]string]string) {
	t.Helper()
	e := dgxA100UnitsEdit
	reverseProfileEdits(t, cur, e.profile, "nvidia_dgx_a100 hrStorageAllocationUnits.1",
		[]profileRowEdit{{op: editChg, oid: e.oid, before: e.before, after: e.after}})
}

func TestDgxA100UnitsReproduceTheParentCorpus(t *testing.T) {
	got := corpusTagDigestAt(t, corpusValuesAt(t, dgxA100UnitsParentRevision), dgxA100UnitsParentRevision)
	if got != shippedTagDigestBeforeDgxA100Units {
		t.Errorf("reversing the nvidia_dgx_a100 units change gives tag digest %s, want %s: another "+
			"shipped row changed without being recorded", got, shippedTagDigestBeforeDgxA100Units)
	}
}

// TestDgxA100UnitsLedgerValueMatchesTheParentRevision pins the recorded old
// value against the tree at the parent. If it fails after an edit to the
// table, the table is wrong: the parent revision cannot change.
func TestDgxA100UnitsLedgerValueMatchesTheParentRevision(t *testing.T) {
	e := dgxA100UnitsEdit
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\t%s\t%s\n", e.profile, e.oid, e.before)
	if got := hex.EncodeToString(h.Sum(nil)); got != dgxA100UnitsValueDigestAtParent {
		t.Errorf("recorded old value digest = %s, want %s: the table no longer matches what %s shipped",
			got, dgxA100UnitsValueDigestAtParent, dgxA100UnitsParentRevision)
	}
}
