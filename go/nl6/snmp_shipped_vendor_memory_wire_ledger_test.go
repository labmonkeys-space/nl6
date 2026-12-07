/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import "testing"

// Seven vendor memory objects go out at their MIB syntax. Until this change
// oidTypeTable had no row for them, so every numeric value took the default
// INTEGER branch:
//
//	jnxOperatingBuffer    JUNIPER-MIB                           Gauge32
//	fgSysMemUsage         FORTINET-FORTIGATE-MIB                Gauge32 (0..100)
//	fgSysMemCapacity      FORTINET-FORTIGATE-MIB                Gauge32
//	sgiKbMemoryUsed       TIMETRA-SYSTEM-MIB                    Unsigned32
//	sgiKbMemoryAvailable  TIMETRA-SYSTEM-MIB                    Unsigned32
//	sonicCurrentRAMUtil   SONICWALL-FIREWALL-IP-STATISTICS-MIB  Gauge
//	picoHeapUtil          PICO-SMI                              Gauge
//
// Gauge and Unsigned32 share Gauge32's tag. The syntaxes are the ones recorded
// in testdata/mibs/vendor_memory_objects.tsv, and
// TestVendorMemoryObjectsGoOutAtTheirMIBSyntax checks every memory mapping
// against them through the production serving path.
//
// extreme_vsp4450 now serves CPU, memory and temperature from RAPID-CITY-MIB,
// as VOSS does, so one more column is typed:
//
//	rcVossSystemTemperatureTemperature  RAPID-CITY  Gauge32
//
// No static corpus row sits on it. Its CPU and memory columns are INTEGER and
// Integer32, the default branch, and need no row.
//
// The metric engine serves the mapped instances, so only ONE static corpus
// row sits on a newly typed column: juniper_mx10004 jnxOperatingBuffer.9.2.0.0
// in juniper_mx10004_snmp_chassis.json. Its tag moves INTEGER to Gauge32.
//
// Four vendor memory columns answer at a table row instead of .0, which is no
// row of a table (TestVendorMemoryColumnsAnswerAtATableRow):
//
//	huawei_ne8000  hwEntityMemUsage, hwEntityMemSizeMega  .0 -> .5
//	dlink_dgs3630  agentDRAMutilizationTotalDRAM,
//	               agentDRAMutilization                   .0 -> .1
//
// hwEntityStateTable is indexed by entPhysicalIndex, and the huawei_ne8000
// entPhysicalTable had no MPU, so this change adds one at index 5: eleven rows
// in huawei_ne8000_snmp_13.json, the columns the line-card rows carry. They are
// vendorMemoryWireAddedEntries. D-Link needs no row: the engine serves both
// OIDs.
//
// shippedTagDigest is re-pinned for the typed row and the eleven added rows.
// shippedOIDEncodingDigest stays: every added OID was already the name of a
// row in another profile, and no value is an OID.

// vendorMemoryWireParentRevision is the revision this change was taken from,
// and the one the golden digest below was taken at.
const vendorMemoryWireParentRevision = "ba8b6aa0"

// shippedTagDigestBeforeVendorMemoryWire is the value shippedTagDigest held at
// the parent, NOT re-derived from the edited tree.
const shippedTagDigestBeforeVendorMemoryWire = "0534a46f53be71c810de55559cb1344760312056bc8f45f0b6489776f6513f17"

// vendorMetricTypedColumns are the columns this change types, with the tag each
// one must go out as.
var vendorMetricTypedColumns = []oidTypeEntry{
	{".1.3.6.1.4.1.2636.3.1.13.1.11", ASN1_GAUGE32},     // jnxOperatingBuffer
	{".1.3.6.1.4.1.12356.101.4.1.4", ASN1_GAUGE32},      // fgSysMemUsage
	{".1.3.6.1.4.1.12356.101.4.1.5", ASN1_GAUGE32},      // fgSysMemCapacity
	{".1.3.6.1.4.1.6527.3.1.2.1.1.9", ASN1_GAUGE32},     // sgiKbMemoryUsed
	{".1.3.6.1.4.1.6527.3.1.2.1.1.10", ASN1_GAUGE32},    // sgiKbMemoryAvailable
	{".1.3.6.1.4.1.8741.1.3.1.4", ASN1_GAUGE32},         // sonicCurrentRAMUtil
	{".1.3.6.1.4.1.119.2.3.84.2.6.2", ASN1_GAUGE32},     // picoHeapUtil
	{".1.3.6.1.4.1.2272.1.101.1.1.2.1.3", ASN1_GAUGE32}, // rcVossSystemTemperatureTemperature
}

func vendorMetricTypedColumnPrefixes() []string {
	out := make([]string, len(vendorMetricTypedColumns))
	for i, c := range vendorMetricTypedColumns {
		out[i] = c.prefix
	}
	return out
}

// vendorMemoryWireAddedEntries are the huawei_ne8000 MPU rows this change
// added, at entPhysicalIndex 5. Deleting them must give the parent's tag
// digest, so a row the parent already shipped fails
// TestVendorMemoryWireReproducesTheParentCorpus.
var vendorMemoryWireAddedEntries = []profileRowEdit{
	{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.1.5", after: "5"},
	{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.2.5", after: "Main Processing Unit"},
	{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.4.5", after: "1"},
	{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.5.5", after: "9"},
	{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.7.5", after: "MPU"},
	{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.8.5", after: "V1.0"},
	{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.9.5", after: "1.0.0"},
	{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.10.5", after: "1.0.0"},
	{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.11.5", after: "SN-MPU-005"},
	{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.12.5", after: "Huawei Technologies Co., Ltd."},
	{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.13.5", after: "NE8000-X8-MPU"},
}

// restoreVendorMemoryWireRows reverses this change against a (profile, OID) ->
// value map: it deletes the MPU rows. Fatal on any row not as added.
func restoreVendorMemoryWireRows(t *testing.T, cur map[[2]string]string) {
	t.Helper()
	reverseProfileEdits(t, cur, "huawei_ne8000.json", "huawei_ne8000 MPU entPhysical row", vendorMemoryWireAddedEntries)
}

// TestVendorMemoryTypedColumnsMatchTheTypeTable: the ledger's columns are the
// production table's rows, with the same tag.
func TestVendorMemoryTypedColumnsMatchTheTypeTable(t *testing.T) {
	for _, c := range vendorMetricTypedColumns {
		if got := snmpTypeTag(c.prefix); got != c.tag {
			t.Errorf("oidTypeTable types %s as 0x%02X, the ledger says 0x%02X", c.prefix, got, c.tag)
		}
	}
}

// TestVendorMemoryTypedStaticRowsGoOutAtTheirTag: every static corpus row on a
// newly typed column encodes at the column's tag. There is exactly one.
func TestVendorMemoryTypedStaticRowsGoOutAtTheirTag(t *testing.T) {
	got := 0
	for _, e := range shippedSNMPEntries(t) {
		for _, c := range vendorMetricTypedColumns {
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
		t.Errorf("found %d static rows on the newly typed columns, want 1 (juniper_mx10004 jnxOperatingBuffer.9.2.0.0)", got)
	}
}

// TestVendorMemoryWireReproducesTheParentCorpus: reversing this change gives
// the tag digest the parent shipped.
func TestVendorMemoryWireReproducesTheParentCorpus(t *testing.T) {
	got := corpusTagDigestAt(t, corpusValuesAt(t, vendorMemoryWireParentRevision), vendorMemoryWireParentRevision)
	if got != shippedTagDigestBeforeVendorMemoryWire {
		t.Errorf("reversing the vendor memory change gives tag digest %s, want %s", got, shippedTagDigestBeforeVendorMemoryWire)
	}
}
