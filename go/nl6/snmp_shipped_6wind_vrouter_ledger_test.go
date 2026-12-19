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

// The 6wind_vrouter device type ADDED a profile to the shipped corpus. Its
// SNMP part is the system group plus the ifTable and ifXTable rows the
// interface engine is sized from; the profile exists for NETCONF and
// YANG-Push.
//
// An addition edits no existing row, so the ledger is the profile itself:
// the VALUE view deletes every (6wind_vrouter.json, OID) key. No NAME view:
// every OID the profile serves is already served by another profile, and it
// carries no OID-typed value, so shippedOIDEncodingDigest did not move.
//
// The parent is 3534733, the main commit the branch forked from. No
// resource file moved between it and the branch commit before the addition.

// sixwindVrouterParentRevision is the revision the golden digest below was
// taken at. Read by this change's entry in newestFirstReversals.
const sixwindVrouterParentRevision = "3534733"

// sixwindVrouterProfile is the profile this change added.
const sixwindVrouterProfile = "6wind_vrouter.json"

// sixwindVrouterEntriesShipped is the number of distinct (profile, OID) keys
// the profile ships, pinned so the value view cannot delete nothing and pass:
// four system objects, eight ifTable and three ifXTable columns for each of
// 11 interfaces.
const sixwindVrouterEntriesShipped = 4 + 11*8 + 11*3

// shippedTagDigestBefore6windVrouter is the value shippedTagDigest held before
// this change, NOT re-derived from the new tree.
const shippedTagDigestBefore6windVrouter = "552c5eb2f80a98662a62d7dad68dc06b5037a5c722ff408e206efd6efcdf7f62"

// restore6windVrouterAddition removes the added profile from a (profile, OID)
// -> value map, in place. Fatal unless exactly sixwindVrouterEntriesShipped
// keys go.
func restore6windVrouterAddition(t *testing.T, cur map[[2]string]string) {
	t.Helper()
	removed := 0
	for k := range cur {
		if k[0] == sixwindVrouterProfile {
			delete(cur, k)
			removed++
		}
	}
	if removed != sixwindVrouterEntriesShipped {
		t.Fatalf("the 6wind_vrouter value-view reversal removed %d keys, want %d. The profile "+
			"changed without this ledger being updated", removed, sixwindVrouterEntriesShipped)
	}
}

// TestSixwindVrouterAdditionReproducesTheParentCorpus is the before/after pin
// for the TAG digest: remove the profile from today's corpus and the parent's
// value must come back. Any other edit to shipped data fails it.
func TestSixwindVrouterAdditionReproducesTheParentCorpus(t *testing.T) {
	cur := map[[2]string]string{}
	for _, e := range shippedSNMPEntries(t) {
		k := [2]string{e.Profile, e.OID}
		if prev, dup := cur[k]; dup && prev != e.Value {
			t.Fatalf("%s serves %s twice with different values (%q, %q); the reconstruction "+
				"cannot be unambiguous", e.Profile, e.OID, prev, e.Value)
		}
		cur[k] = e.Value
	}

	restoreCorpusValuesTo(t, cur, sixwindVrouterParentRevision)

	// Same line shape and hash as shippedTypedCorpus.
	seen := map[string]struct{}{}
	untyped := columnsTypedAfter(t, sixwindVrouterParentRevision)
	for k, v := range cur {
		enc := encodeTypedValueUntyping(k[1], v, untyped)
		if len(enc) == 0 {
			t.Fatalf("%s %s: encodeTypedValue(%q) emitted nothing", k[0], k[1], v)
		}
		seen[fmt.Sprintf("%s\t%s\t%02X", k[0], k[1], enc[0])] = struct{}{}
	}
	lines := make([]string, 0, len(seen))
	for l := range seen {
		lines = append(lines, l)
	}
	sort.Strings(lines)

	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != shippedTagDigestBefore6windVrouter {
		t.Errorf("reconstructed parent digest = %s, want %s.\n"+
			"Removing 6wind_vrouter no longer gives %s's shipped data back: some other shipped "+
			"row changed without being recorded.", got, shippedTagDigestBefore6windVrouter,
			sixwindVrouterParentRevision)
	}
}
