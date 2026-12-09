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
	"strings"
	"testing"
	"time"
)

// nl6#1086 completes the HOST-RESOURCES-MIB rows the shipped profiles already
// serve, by the rules the maintainer set there (TestShippedHostResourcesRowsAreComplete
// in hr_rows_complete_test.go checks them):
//
//	arista_7280r3        hrStorageTable row 1 gains Index, Type (hrStorageRam),
//	                     Descr ("Physical memory", net-snmp's own string) and
//	                     AllocationUnits (1024, the unit the engine already used,
//	                     so Size and Used do not move). hrDeviceTable row 1 is
//	                     added for the processor hrProcessorLoad.1 reports, with
//	                     Descr "x86 CPU": the 7280R3 data sheet gives the CPU
//	                     only as a "High Performance x86 CPU" and, per model,
//	                     "Quad-Core x86" or "Eight-Core x86", with no processor
//	                     model, and the profile's own `show version` says
//	                     "Architecture: i686". New part
//	                     arista_7280r3_snmp_host.json.
//	dell_poweredge_r750  hrStorageTable row 3 ("Virtual Memory") is DELETED: it
//	                     had no Size or Used, and none can be derived.
//	nvidia_dgx_a100      hrStorageTable rows 1 and 2 gain Index and Type
//	                     (hrStorageRam, and hrStorageFixedDisk for the NVMe
//	                     drive, as nvidia_dgx_h100 and nvidia_hgx_h200 type
//	                     theirs).
//	nvidia_* (all three) hrDeviceTable rows 1 to 10 gain Index and Type: the two
//	                     CPUs hrDeviceProcessor, the eight GPUs hrDeviceCoprocessor.
//
// Only what the row itself determines is filled: no size, use or load is
// invented. The second NVIDIA CPU keeps no load.
//
// hrDeviceType becomes typed (OBJECT IDENTIFIER) in oidTypeTable, or its values
// would go out as OCTET STRING. That is this link's typedColumns, and it is why
// two OID names enter the corpus besides the added keys: hrDeviceProcessor and
// hrDeviceCoprocessor.
//
// The added rows are machine-generated: the table below is the difference
// between the (profile, OID) -> value maps of the five profiles read with
// `git show b98ef7e9:` and read from the working tree. The deleted rows were
// read out of git at the parent, and TestHrRowsDeletedValuesMatchTheParentRevision
// pins them against a digest of that read (the nl6#573 lesson).

// hrRowsParentRevision is main at branch time; the digests below were taken
// there and are NOT re-derived from the new tree.
const hrRowsParentRevision = "b98ef7e"

const (
	shippedTagDigestBeforeHrRows         = "204b4de53379dd6c4b403d166497e64f2cb8906d1cfbf17650f315c14e669605"
	shippedOIDEncodingDigestBeforeHrRows = "fa94dfb5a3d9c69baf45deffa7bba6d2a100e332a1bebfc51bf42eada0fdda88"
)

// hrDeviceTypeColumn is the column this link types.
const hrDeviceTypeColumn = ".1.3.6.1.2.1.25.3.2.1.2"

type hrRowsEdit struct{ profile, oid, value string }

// hrRowsAddedEntries are the 71 rows this change added.
var hrRowsAddedEntries = []hrRowsEdit{
	{"arista_7280r3.json", ".1.3.6.1.2.1.25.2.3.1.1.1", "1"},
	{"arista_7280r3.json", ".1.3.6.1.2.1.25.2.3.1.2.1", "1.3.6.1.2.1.25.2.1.2"},
	{"arista_7280r3.json", ".1.3.6.1.2.1.25.2.3.1.3.1", "Physical memory"},
	{"arista_7280r3.json", ".1.3.6.1.2.1.25.2.3.1.4.1", "1024"},
	{"arista_7280r3.json", ".1.3.6.1.2.1.25.3.2.1.1.1", "1"},
	{"arista_7280r3.json", ".1.3.6.1.2.1.25.3.2.1.2.1", "1.3.6.1.2.1.25.3.1.3"},
	{"arista_7280r3.json", ".1.3.6.1.2.1.25.3.2.1.3.1", "x86 CPU"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.2.3.1.1.1", "1"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.2.3.1.1.2", "2"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.2.3.1.2.1", "1.3.6.1.2.1.25.2.1.2"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.2.3.1.2.2", "1.3.6.1.2.1.25.2.1.4"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.1.1", "1"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.1.10", "10"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.1.2", "2"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.1.3", "3"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.1.4", "4"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.1.5", "5"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.1.6", "6"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.1.7", "7"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.1.8", "8"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.1.9", "9"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.2.1", "1.3.6.1.2.1.25.3.1.3"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.2.10", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.2.2", "1.3.6.1.2.1.25.3.1.3"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.2.3", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.2.4", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.2.5", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.2.6", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.2.7", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.2.8", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_a100.json", ".1.3.6.1.2.1.25.3.2.1.2.9", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.1.1", "1"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.1.10", "10"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.1.2", "2"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.1.3", "3"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.1.4", "4"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.1.5", "5"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.1.6", "6"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.1.7", "7"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.1.8", "8"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.1.9", "9"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.2.1", "1.3.6.1.2.1.25.3.1.3"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.2.10", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.2.2", "1.3.6.1.2.1.25.3.1.3"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.2.3", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.2.4", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.2.5", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.2.6", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.2.7", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.2.8", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_dgx_h100.json", ".1.3.6.1.2.1.25.3.2.1.2.9", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.1.1", "1"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.1.10", "10"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.1.2", "2"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.1.3", "3"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.1.4", "4"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.1.5", "5"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.1.6", "6"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.1.7", "7"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.1.8", "8"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.1.9", "9"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.2.1", "1.3.6.1.2.1.25.3.1.3"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.2.10", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.2.2", "1.3.6.1.2.1.25.3.1.3"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.2.3", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.2.4", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.2.5", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.2.6", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.2.7", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.2.8", "1.3.6.1.2.1.25.3.1.12"},
	{"nvidia_hgx_h200.json", ".1.3.6.1.2.1.25.3.2.1.2.9", "1.3.6.1.2.1.25.3.1.12"},
}

// hrRowsDeletedEntries are the four rows of dell_poweredge_r750's
// hrStorageTable row 3, with their values at the parent.
var hrRowsDeletedEntries = []hrRowsEdit{
	{"dell_poweredge_r750.json", ".1.3.6.1.2.1.25.2.3.1.1.3", "3"},
	{"dell_poweredge_r750.json", ".1.3.6.1.2.1.25.2.3.1.2.3", "1.3.6.1.2.1.25.2.1.3"},
	{"dell_poweredge_r750.json", ".1.3.6.1.2.1.25.2.3.1.3.3", "Virtual Memory"},
	{"dell_poweredge_r750.json", ".1.3.6.1.2.1.25.2.3.1.4.3", "1024"},
}

// hrRowsDeletedValueDigestAtParent is a SHA-256 over the sorted
// "profile\toid\tvalue" lines of the four deleted rows, computed from
// `git show b98ef7e9:go/nl6/resources/dell_poweredge_r750/dell_poweredge_r750_snmp_6.json`,
// never from the table above.
const hrRowsDeletedValueDigestAtParent = "84f344e081076e1447563efbd26cc71da568ed9fbfdaa1e8a0d8e49aa94fe4b6"

// restoreHrRows reverses this change against a (profile, OID) -> value map.
func restoreHrRows(t *testing.T, cur map[[2]string]string) {
	t.Helper()
	byProfile := map[string][]profileRowEdit{}
	var order []string
	add := func(profile string, e profileRowEdit) {
		if _, ok := byProfile[profile]; !ok {
			order = append(order, profile)
		}
		byProfile[profile] = append(byProfile[profile], e)
	}
	for _, e := range hrRowsAddedEntries {
		add(e.profile, profileRowEdit{op: editAdd, oid: e.oid, after: e.value})
	}
	for _, e := range hrRowsDeletedEntries {
		add(e.profile, profileRowEdit{op: editDel, oid: e.oid, before: e.value})
	}
	for _, p := range order {
		reverseProfileEdits(t, cur, p, "nl6#1086 HOST-RESOURCES rows", byProfile[p])
	}
}

// hrRowsAddedOIDNames are the names that entered the corpus with this change,
// measured as the tree's names minus the parent tree's (6512 against 6490,
// nothing removed): the hrDeviceIndex and hrDeviceType keys of rows 1 to 10,
// which no profile served before, and the two hrDeviceType values, which are
// OID names once the column is typed. The other added keys were already names,
// served by another profile. A literal on purpose, like hostResTypedColumnNames.
var hrRowsAddedOIDNames = []string{
	"1.3.6.1.2.1.25.3.1.12",
	"1.3.6.1.2.1.25.3.1.3",
	"1.3.6.1.2.1.25.3.2.1.1.1",
	"1.3.6.1.2.1.25.3.2.1.1.10",
	"1.3.6.1.2.1.25.3.2.1.1.2",
	"1.3.6.1.2.1.25.3.2.1.1.3",
	"1.3.6.1.2.1.25.3.2.1.1.4",
	"1.3.6.1.2.1.25.3.2.1.1.5",
	"1.3.6.1.2.1.25.3.2.1.1.6",
	"1.3.6.1.2.1.25.3.2.1.1.7",
	"1.3.6.1.2.1.25.3.2.1.1.8",
	"1.3.6.1.2.1.25.3.2.1.1.9",
	"1.3.6.1.2.1.25.3.2.1.2.1",
	"1.3.6.1.2.1.25.3.2.1.2.10",
	"1.3.6.1.2.1.25.3.2.1.2.2",
	"1.3.6.1.2.1.25.3.2.1.2.3",
	"1.3.6.1.2.1.25.3.2.1.2.4",
	"1.3.6.1.2.1.25.3.2.1.2.5",
	"1.3.6.1.2.1.25.3.2.1.2.6",
	"1.3.6.1.2.1.25.3.2.1.2.7",
	"1.3.6.1.2.1.25.3.2.1.2.8",
	"1.3.6.1.2.1.25.3.2.1.2.9",
}

// hrRowsNamesBefore reverses the OID-name view.
func hrRowsNamesBefore(t *testing.T, names []string) []string {
	t.Helper()
	return reverseOIDNameEdits(t, names, "nl6#1086 HOST-RESOURCES rows", hrRowsAddedOIDNames, nil)
}

func TestHrRowsReproduceTheParentCorpus(t *testing.T) {
	got := corpusTagDigestAt(t, corpusValuesAt(t, hrRowsParentRevision), hrRowsParentRevision)
	if got != shippedTagDigestBeforeHrRows {
		t.Errorf("reversing nl6#1086 gives tag digest %s, want %s: another shipped row changed "+
			"without being recorded", got, shippedTagDigestBeforeHrRows)
	}
}

func TestHrRowsRePinIsOnlyTheEdit(t *testing.T) {
	restored := restoreCorpusOIDNamesTo(t, collectShippedOIDs(t), hrRowsParentRevision)
	if got := corpusOIDNameDigest(restored); got != shippedOIDEncodingDigestBeforeHrRows {
		t.Errorf("reversing nl6#1086 gives OID-name digest %s, want %s: the re-pin is NOT the edit alone",
			got, shippedOIDEncodingDigestBeforeHrRows)
	}
}

// TestHrRowsDeletedValuesMatchTheParentRevision pins the recorded old values
// against the tree at the parent. If it fails after an edit to the table, the
// table is wrong: the parent revision cannot change.
func TestHrRowsDeletedValuesMatchTheParentRevision(t *testing.T) {
	var lines []string
	for _, d := range hrRowsDeletedEntries {
		lines = append(lines, fmt.Sprintf("%s\t%s\t%s", d.profile, d.oid, d.value))
	}
	sort.Strings(lines)
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != hrRowsDeletedValueDigestAtParent {
		t.Errorf("deleted-row digest = %s, want %s (%d rows): the recorded rows no longer match what %s shipped",
			got, hrRowsDeletedValueDigestAtParent, len(lines), hrRowsParentRevision)
	}
	if len(hrRowsAddedEntries) != 71 || len(hrRowsDeletedEntries) != 4 {
		t.Errorf("ledger has %d added and %d deleted rows, want 71 and 4", len(hrRowsAddedEntries), len(hrRowsDeletedEntries))
	}
}

// TestHrDeviceTypeGoesOutAsAnOID checks both serving paths, as
// TestHostResourcesColumnsGoOutAtTheirMIBType does for the nl6#1057 columns: a
// GET of every shipped hrDeviceType row and every hrDeviceType instance a walk
// reaches must encode as an OBJECT IDENTIFIER. Both counts are the 31 rows
// this change serves.
func TestHrDeviceTypeGoesOutAsAnOID(t *testing.T) {
	boot := time.Now().Add(-time.Hour)
	devices := map[string]*SNMPServer{}
	device := func(profile string) *SNMPServer {
		if s, ok := devices[profile]; ok {
			return s
		}
		s := bootedShippedDevice(t, profile, boot, nil)
		devices[profile] = s
		return s
	}
	got := 0
	for _, e := range shippedSNMPEntries(t) {
		if !inColumns(e.OID, []string{hrDeviceTypeColumn}) {
			continue
		}
		got++
		v := device(e.Profile).findResponse(e.OID)
		if enc := encodeTypedValue(e.OID, v); len(enc) < 2 || enc[0] != ASN1_OBJECT_ID {
			t.Errorf("%s GET %s = %q encodes as % X, want an OBJECT IDENTIFIER", e.Profile, e.OID, v, enc)
		}
	}
	walked := 0
	for _, profile := range shippedProfileNames(t) {
		s := device(profile)
		cur := hrDeviceTypeColumn
		for i := 0; i < 1000; i++ {
			oid, val := s.findNextOID(cur)
			if !strings.HasPrefix(oid, hrDeviceTypeColumn+".") {
				break
			}
			cur = oid
			walked++
			if enc := encodeTypedValue(oid, val); len(enc) < 2 || enc[0] != ASN1_OBJECT_ID {
				t.Errorf("%s walk %s = %q encodes as % X, want an OBJECT IDENTIFIER", profile, oid, val, enc)
			}
		}
	}
	// 31 at this change, plus the palo_alto_pa3220 and ibm_power_s922 processor
	// rows the vendor CPU and temperature audit added.
	if got != 33 || walked != 33 {
		t.Errorf("checked %d GET instances and %d walked instances of hrDeviceType, want 33 each", got, walked)
	}
}
