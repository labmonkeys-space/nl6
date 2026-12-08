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
//	asr9k, cisco_asr9902, cisco_crs_x, cisco_nexus_9500
//	                 NX-OS and IOS XR do not implement CISCO-ENVMON-MIB, so the
//	                 engine's temperature moves to entSensorValue at a sensor's
//	                 entPhysicalIndex. entSensorType celsius(8), entSensorScale
//	                 units(9), entSensorPrecision 0 and entSensorStatus ok(1)
//	                 are ADDED at that index: 2 (asr9k "RSP Slot 0", crs_x
//	                 "Line Card 0", nexus) or 10 (asr9902 "0/RP0").
//	cisco_nexus_9500 had no entPhysical row to carry them, so the class-8
//	                 sensor row 2, "Module 1 CPU Die" (the first sensor its
//	                 show environment lists), contained in the chassis, is
//	                 ADDED. The ENVMON fan and supply descriptions "Fan 1" and
//	                 "Power Supply 1" are DELETED from nexus and crs_x.
//	nokia_7750_sr12  tmnxHwTable's INDEX is { tmnxChassisIndex, tmnxHwIndex },
//	                 so the one-part tmnxHwSerialNumber.1 = "47" named no row.
//	                 It is DELETED, and tmnxHwSerialNumber.1.134217729, the
//	                 row the engine's tmnxHwTemperature reads, is ADDED with
//	                 the chassis serial the profile's show output and
//	                 6527.3.1.2.1.1.5.1 carry. Real TiMOS answers serials at
//	                 two-part instances (timos.snmprec).
//	check_point_15600
//	                 2620.1.6.7.8.1.0 is tempertureSensorTable.0, a table node
//	                 and no instance. It is DELETED. No engine reading sits in
//	                 that table, so the profile now serves none of it.
//	hpe_proliant_dl380
//	                 cpqHeTemperatureTable is indexed by chassis and sensor,
//	                 and the engine reads cpqHeTemperatureCelsius.0.1, as real
//	                 iLO answers at chassis 0. The chassis-1 rows are DELETED:
//	                 cpqHeTemperatureLocale.1.3 = 51 lies outside the locale
//	                 enum (1..13), and cpqHeTemperatureCelsius.1.3 = 78 was a
//	                 frozen second reading. cpqHeTemperatureLocale.0.1 =
//	                 ambient(11) is ADDED beside the engine's reading, the
//	                 value hpe-ilo_4.snmprec answers at that row.
//	dell_poweredge_r750
//	                 temperatureProbeType.1.1 = AmbientESM(3) and
//	                 temperatureProbeLocationName.1.1 = "CPU1 Temp" are ADDED
//	                 beside the engine's temperatureProbeReading.1.1, as
//	                 drac_r650 answers row 1.1.
//
// A corpus-wide walk of these four tables found no other static row at a
// wrong number of index parts, so no further row is deleted.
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
	"asr9k.json":         entSensorCelsiusRow("2"),
	"cisco_asr9902.json": entSensorCelsiusRow("10"),
	"cisco_crs_x.json": append(entSensorCelsiusRow("2"),
		profileRowEdit{op: editDel, oid: ".1.3.6.1.4.1.9.9.13.1.4.1.2.1", before: "Fan 1"},          // ciscoEnvMonFanStatusDescr
		profileRowEdit{op: editDel, oid: ".1.3.6.1.4.1.9.9.13.1.5.1.2.1", before: "Power Supply 1"}, // ciscoEnvMonSupplyStatusDescr
	),
	"cisco_nexus_9500.json": append(entSensorCelsiusRow("2"),
		profileRowEdit{op: editDel, oid: ".1.3.6.1.4.1.9.9.13.1.4.1.2.1", before: "Fan 1"},
		profileRowEdit{op: editDel, oid: ".1.3.6.1.4.1.9.9.13.1.5.1.2.1", before: "Power Supply 1"},
		profileRowEdit{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.2.2", after: "Module 1 CPU Die temperature sensor"},
		profileRowEdit{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.3.2", after: "1.3.6.1.4.1.9.12.3.1.8.29"}, // the vendor type nxos_n9k-c93180yc-fx3 answers for its module sensors
		profileRowEdit{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.4.2", after: "1"},
		profileRowEdit{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.5.2", after: "8"},
		profileRowEdit{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.6.2", after: "1"},
		profileRowEdit{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.7.2", after: "Module 1 CPU Die"},
		profileRowEdit{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.9.2", after: ""},
		profileRowEdit{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.12.2", after: "Cisco Systems, Inc."},
		profileRowEdit{op: editAdd, oid: ".1.3.6.1.2.1.47.1.1.1.1.13.2", after: ""},
	),
	"nokia_7750_sr12.json": {
		{op: editDel, oid: ".1.3.6.1.4.1.6527.3.1.2.2.1.8.1.5.1", before: "47"},
		{op: editAdd, oid: ".1.3.6.1.4.1.6527.3.1.2.2.1.8.1.5.1.134217729", after: "NK-7750-001"}, // tmnxHwSerialNumber
	},
	"check_point_15600.json": {
		{op: editDel, oid: ".1.3.6.1.4.1.2620.1.6.7.8.1.0", before: "0"}, // tempertureSensorTable.0
	},
	"hpe_proliant_dl380.json": {
		{op: editDel, oid: ".1.3.6.1.4.1.232.6.2.6.8.1.3.1.3", before: "51"},
		{op: editDel, oid: ".1.3.6.1.4.1.232.6.2.6.8.1.4.1.3", before: "78"},
		{op: editAdd, oid: ".1.3.6.1.4.1.232.6.2.6.8.1.3.0.1", after: "11"}, // cpqHeTemperatureLocale ambient
	},
	"dell_poweredge_r750.json": {
		{op: editAdd, oid: ".1.3.6.1.4.1.674.10892.5.4.700.20.1.7.1.1", after: "3"},         // temperatureProbeType AmbientESM
		{op: editAdd, oid: ".1.3.6.1.4.1.674.10892.5.4.700.20.1.8.1.1", after: "CPU1 Temp"}, // temperatureProbeLocationName
	},
}

// entSensorCelsiusRow is the static part of a CISCO-ENTITY-SENSOR-MIB
// temperature row at entPhysicalIndex s: whole degrees Celsius, status ok. The
// engine serves entSensorValue beside it.
func entSensorCelsiusRow(s string) []profileRowEdit {
	return []profileRowEdit{
		{op: editAdd, oid: ".1.3.6.1.4.1.9.9.91.1.1.1.1.1." + s, after: "8"}, // entSensorType celsius
		{op: editAdd, oid: ".1.3.6.1.4.1.9.9.91.1.1.1.1.2." + s, after: "9"}, // entSensorScale units
		{op: editAdd, oid: ".1.3.6.1.4.1.9.9.91.1.1.1.1.3." + s, after: "0"}, // entSensorPrecision
		{op: editAdd, oid: ".1.3.6.1.4.1.9.9.91.1.1.1.1.5." + s, after: "1"}, // entSensorStatus ok
	}
}

// vendorStaticRowsBeforeValueDigestAtParent is a SHA-256 over the sorted
// "profile\toid\tbefore" lines of every deleted and rewritten row, computed
// from the git read above, never from the table.
const vendorStaticRowsBeforeValueDigestAtParent = "14cb79944067472de477c4e02995b004db0b79df04e497696a6e38b14194c41d"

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
		"1.3.6.1.4.1.232.6.2.6.8.1.3.1.3",
		"1.3.6.1.4.1.232.6.2.6.8.1.4.1.3",
		"1.3.6.1.4.1.2620.1.6.7.8.1.0",
		"1.3.6.1.4.1.6527.3.1.2.2.1.8.1.5.1",
	}
	vendorStaticRowsAddedOIDNames = []string{
		"1.3.6.1.4.1.2272.1.1.7.0",
		"1.3.6.1.4.1.2272.1.4.2.0",
		// The entSensor columns at the sensor indexes 2 and 10, which no
		// profile served before.
		"1.3.6.1.4.1.9.9.91.1.1.1.1.1.10",
		"1.3.6.1.4.1.9.9.91.1.1.1.1.1.2",
		"1.3.6.1.4.1.9.9.91.1.1.1.1.2.10",
		"1.3.6.1.4.1.9.9.91.1.1.1.1.2.2",
		"1.3.6.1.4.1.9.9.91.1.1.1.1.3.10",
		"1.3.6.1.4.1.9.9.91.1.1.1.1.3.2",
		"1.3.6.1.4.1.9.9.91.1.1.1.1.5.10",
		"1.3.6.1.4.1.9.9.91.1.1.1.1.5.2",
		// The Nexus sensor row: no profile served entPhysicalVendorType.2 or
		// entPhysicalParentRelPos.2 before, nor the vendor type value.
		"1.3.6.1.2.1.47.1.1.1.1.3.2",
		"1.3.6.1.2.1.47.1.1.1.1.6.2",
		"1.3.6.1.4.1.9.12.3.1.8.29",
		// The four rows moved to or added at their MIB index.
		"1.3.6.1.4.1.232.6.2.6.8.1.3.0.1",
		"1.3.6.1.4.1.6527.3.1.2.2.1.8.1.5.1.134217729",
		"1.3.6.1.4.1.674.10892.5.4.700.20.1.7.1.1",
		"1.3.6.1.4.1.674.10892.5.4.700.20.1.8.1.1",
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
