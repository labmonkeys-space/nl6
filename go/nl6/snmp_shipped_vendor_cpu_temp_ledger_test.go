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

// Every vendor CPU and temperature OID in vendorOIDs is now held to its MIB
// (testdata/mibs/vendor_cpu_temp_objects.tsv, TestVendorCPUTempOIDsMatchTheirMIB),
// and goes out at the tag of that MIB's SYNTAX
// (TestVendorCPUTempObjectsGoOutAtTheirMIBSyntax). The mapping changes are code,
// not corpus. Three profiles' static rows move with them:
//
//	huawei_ne8000     two rows are DELETED. hwEntityStandbyStatus.0 ("67",
//	                  huawei_ne8000_snmp_1.json) is a table column at .0, which
//	                  is no row, and 67 is outside the HwStandbyStatus enum.
//	                  hwEntityVoltageHighThreshold.1 ("21024081NE8K001",
//	                  huawei_ne8000_snmp_25.json) is an Integer32 holding a
//	                  serial string. Neither is moved to the MPU row 5, because
//	                  neither value is one a real MPU row answers.
//	palo_alto_pa3220  hrDeviceTable row 1 is ADDED (Index, Type
//	                  hrDeviceProcessor, Descr "Management Processor", as
//	                  panos_5220 answers), because CPU now comes from
//	                  hrProcessorLoad.1 and TestShippedHostResourcesRowsAreComplete
//	                  requires the device row a load reports on.
//	ibm_power_s922    the same row, Descr "Processor", as the AIX captures aix
//	                  and aix_std answer.
//
// shippedTagDigest moves for the two deleted and six added rows, and for the
// one static row on a newly typed column (vendorCPUTempTypedColumns): the
// juniper_mx10004 jnxOperatingCPU.9.2.0.0 row goes INTEGER to Gauge32.
// shippedOIDEncodingDigest moves because both deleted names leave the corpus:
// no other shipped resource or catalog names them
// (TestVendorCPUTempNamesLeftTheCorpus). The six added rows enter no name: every
// key was already served by arista_7280r3 and the NVIDIA profiles, and the
// hrDeviceProcessor value is already a name.
//
// The deleted values were read out of git at the parent with
// `git show 69c2d5c6:go/nl6/resources/huawei_ne8000/huawei_ne8000_snmp_{1,25}.json`,
// and TestVendorCPUTempDeletedValuesMatchTheParentRevision pins them against a
// digest of that read.

// vendorCPUTempParentRevision is the revision this change was taken from, and
// the one its golden digests below were taken at.
const vendorCPUTempParentRevision = "69c2d5c6"

// The two "before" digests are the values shippedTagDigest and
// shippedOIDEncodingDigest held at the parent, NOT re-derived from the edited
// tree.
const (
	shippedTagDigestBeforeVendorCPUTemp         = "fba250ff871fd3d641f3c72a27588c00b3bb60d8c82d4ba339df5d04fc3d9bc6"
	shippedOIDEncodingDigestBeforeVendorCPUTemp = "72ef836f98b7480cc27f8eee2318209047c47b8a9293b81f42f85ae52d150b15"
)

// vendorCPUTempTypedColumns are the eight columns this change types Gauge32,
// the tag of their MIB syntax (Gauge and Unsigned32 share it). Before it each
// went out as INTEGER, the default branch.
var vendorCPUTempTypedColumns = []oidTypeEntry{
	{".1.3.6.1.4.1.9.9.109.1.1.1.1.5", ASN1_GAUGE32}, // cpmCPUTotal5min
	{".1.3.6.1.4.1.9.9.13.1.3.1.3", ASN1_GAUGE32},    // ciscoEnvMonTemperatureStatusValue
	{".1.3.6.1.4.1.2636.3.1.13.1.8", ASN1_GAUGE32},   // jnxOperatingCPU
	{".1.3.6.1.4.1.12356.101.4.1.3", ASN1_GAUGE32},   // fgSysCpuUsage
	{".1.3.6.1.4.1.6527.3.1.2.1.1.1", ASN1_GAUGE32},  // sgiCpuUsage
	{".1.3.6.1.4.1.2620.1.6.7.2.4", ASN1_GAUGE32},    // procUsage
	{".1.3.6.1.4.1.8741.1.3.1.3", ASN1_GAUGE32},      // sonicCurrentCPUUtil
	{".1.3.6.1.4.1.119.2.3.84.2.5.3", ASN1_GAUGE32},  // picoSchedRtUtl1Min
}

func vendorCPUTempTypedColumnPrefixes() []string {
	out := make([]string, len(vendorCPUTempTypedColumns))
	for i, c := range vendorCPUTempTypedColumns {
		out[i] = c.prefix
	}
	return out
}

// TestVendorCPUTempTypedColumnsMatchTheTypeTable: the ledger's columns are the
// production table's rows, with the same tag.
func TestVendorCPUTempTypedColumnsMatchTheTypeTable(t *testing.T) {
	for _, c := range vendorCPUTempTypedColumns {
		if got := snmpTypeTag(c.prefix); got != c.tag {
			t.Errorf("oidTypeTable types %s as 0x%02X, the ledger says 0x%02X", c.prefix, got, c.tag)
		}
	}
}

// TestVendorCPUTempTypedStaticRowsGoOutAtTheirTag: every static corpus row on a
// newly typed column encodes at the column's tag. There is exactly one.
func TestVendorCPUTempTypedStaticRowsGoOutAtTheirTag(t *testing.T) {
	got := 0
	for _, e := range shippedSNMPEntries(t) {
		for _, c := range vendorCPUTempTypedColumns {
			if !inColumns(e.OID, []string{c.prefix}) {
				continue
			}
			got++
			if enc := encodeTypedValue(e.OID, e.Value); len(enc) < 2 || enc[0] != c.tag {
				t.Errorf("%s %s = %q encodes as % X, want tag 0x%02X", e.Profile, e.OID, e.Value, enc, c.tag)
			}
		}
	}
	if got != 1 {
		t.Errorf("found %d static rows on the newly typed columns, want 1 (juniper_mx10004 jnxOperatingCPU.9.2.0.0)", got)
	}
}

// vendorCPUTempDeletedEntries are the two huawei_ne8000 rows this change
// removed, with their values at the parent.
var vendorCPUTempDeletedEntries = []profileRowEdit{
	{op: editDel, oid: ".1.3.6.1.4.1.2011.5.25.31.1.1.1.1.3.0", before: "67"},
	{op: editDel, oid: ".1.3.6.1.4.1.2011.5.25.31.1.1.1.1.15.1", before: "21024081NE8K001"},
}

// vendorCPUTempDeletedValueDigestAtParent is a SHA-256 over the sorted
// "profile\toid\tvalue" lines of the two deleted rows, computed from the git
// read above, never from the table.
const vendorCPUTempDeletedValueDigestAtParent = "5070e88cc51766bba66e9774091caec04da6d8ab013baf5d2bf5f7c076d4a01e"

// hrDeviceProcessorRow is the hrDeviceTable row 1 this change added to a
// profile, with the processor's description.
func hrDeviceProcessorRow(descr string) []profileRowEdit {
	return []profileRowEdit{
		{op: editAdd, oid: ".1.3.6.1.2.1.25.3.2.1.1.1", after: "1"},
		{op: editAdd, oid: ".1.3.6.1.2.1.25.3.2.1.2.1", after: "1.3.6.1.2.1.25.3.1.3"},
		{op: editAdd, oid: ".1.3.6.1.2.1.25.3.2.1.3.1", after: descr},
	}
}

// restoreVendorCPUTempRows reverses this change against a (profile, OID) ->
// value map: it restores the two Huawei rows and deletes the six hrDevice rows.
// Fatal on any row not as recorded.
func restoreVendorCPUTempRows(t *testing.T, cur map[[2]string]string) {
	t.Helper()
	reverseProfileEdits(t, cur, "huawei_ne8000.json", "huawei_ne8000 hwEntityStateEntry rows", vendorCPUTempDeletedEntries)
	reverseProfileEdits(t, cur, "palo_alto_pa3220.json", "palo_alto_pa3220 hrDevice row 1", hrDeviceProcessorRow("Management Processor"))
	reverseProfileEdits(t, cur, "ibm_power_s922.json", "ibm_power_s922 hrDevice row 1", hrDeviceProcessorRow("Processor"))
}

// vendorCPUTempVanishedOIDNames are the OID names this change removed from the
// corpus entirely, in the undotted spelling collectShippedOIDs gathers.
var vendorCPUTempVanishedOIDNames = []string{
	"1.3.6.1.4.1.2011.5.25.31.1.1.1.1.15.1",
	"1.3.6.1.4.1.2011.5.25.31.1.1.1.1.3.0",
}

// vendorCPUTempOIDNamesBefore is the name-view counterpart of
// restoreVendorCPUTempRows.
func vendorCPUTempOIDNamesBefore(t *testing.T, names []string) []string {
	t.Helper()
	return appendVanishedOIDNames(t, "vendor CPU and temperature objects", names, vendorCPUTempVanishedOIDNames)
}

func TestVendorCPUTempReproducesTheParentCorpus(t *testing.T) {
	got := corpusTagDigestAt(t, corpusValuesAt(t, vendorCPUTempParentRevision), vendorCPUTempParentRevision)
	if got != shippedTagDigestBeforeVendorCPUTemp {
		t.Errorf("reversing the vendor CPU and temperature change gives tag digest %s, want %s: another "+
			"shipped row changed without being recorded", got, shippedTagDigestBeforeVendorCPUTemp)
	}
}

func TestVendorCPUTempRePinIsOnlyTheEdit(t *testing.T) {
	restored := restoreCorpusOIDNamesTo(t, collectShippedOIDs(t), vendorCPUTempParentRevision)
	if got := corpusOIDNameDigest(restored); got != shippedOIDEncodingDigestBeforeVendorCPUTemp {
		t.Errorf("restoring the vendor CPU and temperature names gives digest %s, want %s: the re-pin "+
			"is NOT the edit alone", got, shippedOIDEncodingDigestBeforeVendorCPUTemp)
	}
}

// TestVendorCPUTempDeletedValuesMatchTheParentRevision pins the recorded old
// values against the tree at the parent. If it fails after an edit to the
// table, the table is wrong: the parent revision cannot change.
func TestVendorCPUTempDeletedValuesMatchTheParentRevision(t *testing.T) {
	var lines []string
	for _, d := range vendorCPUTempDeletedEntries {
		lines = append(lines, fmt.Sprintf("%s\t%s\t%s", "huawei_ne8000.json", d.oid, d.before))
	}
	sort.Strings(lines)
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != vendorCPUTempDeletedValueDigestAtParent {
		t.Errorf("deleted-row digest = %s, want %s (%d rows): the recorded rows no longer match what %s shipped",
			got, vendorCPUTempDeletedValueDigestAtParent, len(lines), vendorCPUTempParentRevision)
	}
}

// TestVendorCPUTempNamesLeftTheCorpus makes "the names vanished entirely" a
// measurement.
func TestVendorCPUTempNamesLeftTheCorpus(t *testing.T) {
	shipped := map[string]struct{}{}
	for _, o := range collectShippedOIDs(t) {
		shipped[strings.TrimPrefix(o, ".")] = struct{}{}
	}
	for _, o := range vendorCPUTempVanishedOIDNames {
		if _, ok := shipped[o]; ok {
			t.Errorf("%s is named by a shipped resource or catalog again", o)
		}
	}
}
