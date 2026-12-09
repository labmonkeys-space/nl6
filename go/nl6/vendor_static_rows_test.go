/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// shippedRowsByProfile returns every profile's static SNMP rows, profile -> OID -> value.
func shippedRowsByProfile(t *testing.T, entries []shippedSNMPEntry) map[string]map[string]string {
	t.Helper()
	byProfile := map[string]map[string]string{}
	for _, e := range entries {
		rows := byProfile[e.Profile]
		if rows == nil {
			rows = map[string]string{}
			byProfile[e.Profile] = rows
		}
		rows[e.OID] = e.Value
	}
	return byProfile
}

// shippedProfileRows returns one profile's static SNMP rows, OID -> value.
func shippedProfileRows(t *testing.T, profile string) map[string]string {
	t.Helper()
	rows := shippedRowsByProfile(t, shippedSNMPEntries(t))[profile]
	if len(rows) == 0 {
		t.Fatalf("%s ships no SNMP rows", profile)
	}
	return rows
}

// TestVSP4450AnswersVOSSIdentityNotEXOS: a VSP 4450 runs VOSS, so it answers
// its chassis serial and software version from RAPID-CITY-MIB under PEN 2272
// (rcChasSerialNumber.0, rcSysVersion.0). The OIDs and syntax match the
// LibreNMS VOSS captures (voss_xa1440), and the values are modelled to agree
// with the profile's own SSH output. No
// VOSS capture answers any ExtremeXOS object under 1916.1, so the profile
// serves none. sysObjectID and entPhysicalVendorType carry 1916.2 identities
// as VALUES, which this test does not look at.
func TestVSP4450AnswersVOSSIdentityNotEXOS(t *testing.T) {
	rows := shippedProfileRows(t, "extreme_vsp4450.json")

	const (
		rcChasSerialNumber = ".1.3.6.1.4.1.2272.1.4.2.0"
		rcSysVersion       = ".1.3.6.1.4.1.2272.1.1.7.0"
	)
	// The serial is the one the profile already shipped, under the EXOS name.
	if got, want := rows[rcChasSerialNumber], "EX-VSP4450-001"; got != want {
		t.Errorf("rcChasSerialNumber.0 = %q, want %q", got, want)
	}
	// The release is the one sysDescr names.
	if got := rows[rcSysVersion]; !strings.HasPrefix(got, "8.10.1.0") {
		t.Errorf("rcSysVersion.0 = %q, want the 8.10.1.0 release sysDescr names", got)
	}
	// Both are DisplayStrings, so they go out as OCTET STRING. The MIB caps
	// the serial at 16 characters and the version at 80.
	for oid, limit := range map[string]int{rcChasSerialNumber: 16, rcSysVersion: 80} {
		v, ok := rows[oid]
		if !ok {
			continue // reported above
		}
		if enc := encodeTypedValue(oid, v); len(enc) < 2 || enc[0] != ASN1_OCTET_STRING {
			t.Errorf("%s = %q encodes as % X, want OCTET STRING", oid, v, enc)
		}
		if len(v) > limit {
			t.Errorf("%s = %q is %d characters, the MIB allows %d", oid, v, len(v), limit)
		}
	}
	for oid, v := range rows {
		if strings.HasPrefix(oid, ".1.3.6.1.4.1.1916.1.") {
			t.Errorf("serves ExtremeXOS object %s = %q, which no VOSS device answers", oid, v)
		}
	}
}

// TestCiscoXRAndNXOSTemperatureComesFromEntitySensor: NX-OS and IOS XR do not
// implement CISCO-ENVMON-MIB (Cisco's MIB support lists, and the LibreNMS
// captures nxos_n9k-c93180yc-fx3 and iosxr_asr9001 answer no 9.9.13 object).
// They report temperature in CISCO-ENTITY-SENSOR-MIB, so the engine serves
// entSensorValue at a temperature sensor's entPhysicalIndex, and the profile
// ships the type, scale, precision and status a collector reads beside it.
func TestCiscoXRAndNXOSTemperatureComesFromEntitySensor(t *testing.T) {
	const (
		entSensorEntry      = ".1.3.6.1.4.1.9.9.91.1.1.1.1."
		ciscoEnvMon         = ".1.3.6.1.4.1.9.9.13."
		entPhysicalClass    = ".1.3.6.1.2.1.47.1.1.1.1.5."
		entPhysicalContains = ".1.3.6.1.2.1.47.1.1.1.1.4."
		entPhysicalName     = ".1.3.6.1.2.1.47.1.1.1.1.7."
	)
	// The sensor's entPhysicalIndex, its entPhysicalClass and the row it is
	// contained in. The XR profiles carry the sensor on a module row (9); the
	// Nexus has a sensor row (8) of its own under the chassis. name is the
	// entPhysicalName the profile must agree on with its own SSH output, or ""
	// where the test does not pin it. The Nexus "show environment" lists
	// module 1, sensor "CPU Die".
	sensors := map[string]struct{ index, class, containedIn, name string }{
		"asr9k.json":            {"2", "9", "1", ""},  // "RSP Slot 0" in the chassis
		"cisco_asr9902.json":    {"10", "9", "2", ""}, // "0/RP0" in its slot
		"cisco_crs_x.json":      {"2", "9", "1", ""},  // "Line Card 0" in the chassis
		"cisco_nexus_9500.json": {"2", "8", "1", "Module 1 CPU Die"},
	}
	byProfile := shippedRowsByProfile(t, shippedSNMPEntries(t))
	for profile, want := range sensors {
		s := want.index
		t.Run(profile, func(t *testing.T) {
			if got := vendorOIDs[profile][entSensorEntry+"4."+s]; got != MetricTemperature {
				t.Errorf("entSensorValue.%s maps to metric %d, want MetricTemperature", s, got)
			}
			for oid := range vendorOIDs[profile] {
				if strings.HasPrefix(oid, ciscoEnvMon) {
					t.Errorf("maps CISCO-ENVMON-MIB object %s, which the platform does not implement", oid)
				}
			}

			rows := byProfile[profile]
			if len(rows) == 0 {
				t.Fatalf("%s ships no SNMP rows", profile)
			}
			// celsius(8), units(9), precision 0, ok(1): the reading is whole degrees.
			for col, want := range map[string]string{"1": "8", "2": "9", "3": "0", "5": "1"} {
				if got, ok := rows[entSensorEntry+col+"."+s]; !ok || got != want {
					t.Errorf("entSensorEntry column %s at %s = %q (shipped %v), want %q", col, s, got, ok, want)
				}
			}
			if c := rows[entPhysicalClass+s]; c != want.class {
				t.Errorf("entPhysicalClass.%s = %q, want %s", s, c, want.class)
			}
			if c, ok := rows[entPhysicalContains+s]; c != want.containedIn {
				t.Errorf("entPhysicalContainedIn.%s = %q (shipped %v), want %s", s, c, ok, want.containedIn)
			}
			if want.name != "" {
				if got := rows[entPhysicalName+s]; got != want.name {
					t.Errorf("entPhysicalName.%s = %q, want %q as the SSH output lists it", s, got, want.name)
				}
			}
			for oid, v := range rows {
				if strings.HasPrefix(oid, ciscoEnvMon) {
					t.Errorf("ships CISCO-ENVMON-MIB row %s = %q, which the platform does not implement", oid, v)
				}
			}

			// On a booted device the engine answers entSensorValue as an
			// INTEGER, and a walk of the row reaches it after the precision.
			srv := deviceForProfileWithMetrics(t, profile)
			value := entSensorEntry + "4." + s
			got := srv.findResponse(value)
			if enc := encodeTypedValue(value, got); isSNMPExceptionValue(got) || len(enc) < 2 || enc[0] != ASN1_INTEGER {
				t.Errorf("GET entSensorValue.%s = %q encodes as % X, want an INTEGER reading", s, got, enc)
			}
			if next, _ := srv.findNextOIDWithServed(entSensorEntry+"3."+s, srv.lldpServedOIDs(), srv.readRequest()); next != value {
				t.Errorf("GETNEXT entSensorPrecision.%s reaches %s, want entSensorValue.%s", s, next, s)
			}
		})
	}
}

// TestCatalyst9500ServesBothENVMONTemperatureColumns: IOS-XE answers the
// deprecated ciscoEnvMonTemperatureStatusValue (Gauge32) and its successor
// ciscoEnvMonTemperatureStatusValueRev1 (Integer32) at the same row with the
// same reading, as the LibreNMS capture iosxe_c9500h-svl does. Classic IOS
// 15.2 (2960-X) answers only the deprecated column, because the evidence for
// Rev1 is IOS-XE only, so cisco_ios maps .3.<idx> and no .7.<idx>.
func TestCatalyst9500ServesBothENVMONTemperatureColumns(t *testing.T) {
	const (
		profile = "cisco_catalyst_9500.json"
		value   = ".1.3.6.1.4.1.9.9.13.1.3.1.3.1" // ciscoEnvMonTemperatureStatusValue.1
		rev1    = ".1.3.6.1.4.1.9.9.13.1.3.1.7.1" // ciscoEnvMonTemperatureStatusValueRev1.1
	)
	for _, oid := range []string{value, rev1} {
		if got := vendorOIDs[profile][oid]; got != MetricTemperature {
			t.Errorf("%s maps to metric %d, want MetricTemperature", oid, got)
		}
	}

	var iosMapsDeprecated bool
	for oid := range vendorOIDs["cisco_ios.json"] {
		iosMapsDeprecated = iosMapsDeprecated || strings.HasPrefix(oid, ".1.3.6.1.4.1.9.9.13.1.3.1.3.")
		if strings.HasPrefix(oid, ".1.3.6.1.4.1.9.9.13.1.3.1.7.") {
			t.Errorf("cisco_ios maps %s, a Rev1 column no classic IOS capture answers", oid)
		}
	}
	if !iosMapsDeprecated {
		t.Errorf("cisco_ios maps no ciscoEnvMonTemperatureStatusValue (.1.3.6.1.4.1.9.9.13.1.3.1.3.<idx>) OID")
	}

	srv := deviceForProfileWithMetrics(t, profile)
	at := srv.readRequest()
	got3, got7 := srv.findResponseAt(value, at), srv.findResponseAt(rev1, at)
	if got3 != got7 {
		t.Errorf("GET at one instant: .3.1 = %q, .7.1 = %q, want the same reading", got3, got7)
	}
	for oid, tag := range map[string]byte{value: ASN1_GAUGE32, rev1: ASN1_INTEGER} {
		v := srv.findResponseAt(oid, at)
		if enc := encodeTypedValue(oid, v); len(enc) < 2 || enc[0] != tag {
			t.Errorf("%s = %q encodes as % X, want tag 0x%02X", oid, v, enc, tag)
		}
	}
}

// TestVendorTableRowsSitAtTheirMIBIndex: a varbind name in a table is an
// instance, the entry OID, a column and exactly as many sub-identifiers as the
// entry's INDEX clause. The arity of each table below is read from its MIB at
// the LibreNMS revision the TSVs cite. The check is corpus-wide, because
// legality is a property of the OID, not of the profile that ships it.
//
// Each of these profiles models one sensor of the table, and the engine serves
// its reading. A static row describes that sensor, so it sits at the engine's
// instance. A static row at another instance would be half a row whose reading
// nobody serves, or a frozen second reading.
func TestVendorTableRowsSitAtTheirMIBIndex(t *testing.T) {
	tables := []struct {
		name  string
		table string // the table OID; its entry is table.1
		arity int    // sub-identifiers in the entry's INDEX clause
	}{
		// INDEX { tmnxChassisIndex, tmnxHwIndex }
		{"TIMETRA-CHASSIS-MIB tmnxHwTable", ".1.3.6.1.4.1.6527.3.1.2.2.1.8", 2},
		// INDEX { tempertureSensorIndex }, Integer32 (0..100), so 0 is a row.
		{"CHECKPOINT-MIB tempertureSensorTable", ".1.3.6.1.4.1.2620.1.6.7.8.1", 1},
		// INDEX { cpqHeTemperatureChassis, cpqHeTemperatureIndex }
		{"CPQHLTH-MIB cpqHeTemperatureTable", ".1.3.6.1.4.1.232.6.2.6.8", 2},
		// INDEX { temperatureProbechassisIndex, temperatureProbeIndex }
		{"IDRAC-MIB-SMIv2 temperatureProbeTable", ".1.3.6.1.4.1.674.10892.5.4.700.20", 2},
	}

	// instance returns the index part of oid under entry, or ok false when
	// oid is no instance of the entry: not under it, a bare column, or a
	// column with the wrong number of index parts.
	instance := func(oid, entry string, arity int) (string, bool) {
		rest, under := strings.CutPrefix(oid, entry+".")
		if !under {
			return "", false
		}
		_, idx, _ := strings.Cut(rest, ".")
		if idx == "" || len(strings.Split(idx, ".")) != arity {
			return "", false
		}
		return idx, true
	}

	t.Run("instance_arity_controls", func(t *testing.T) {
		const (
			tmnxTable = ".1.3.6.1.4.1.6527.3.1.2.2.1.8"
			tmnxEntry = tmnxTable + ".1"
			cpTable   = ".1.3.6.1.4.1.2620.1.6.7.8.1"
			cpEntry   = cpTable + ".1"
		)
		cases := []struct {
			name, oid, entry string
			arity            int
			wantIdx          string
			wantOK           bool
		}{
			{"bare table node", cpTable, cpEntry, 1, "", false},
			{"table node with .0", cpTable + ".0", cpEntry, 1, "", false},
			{"bare column", tmnxEntry + ".5", tmnxEntry, 2, "", false},
			{"under-indexed arity 2", tmnxEntry + ".5.1", tmnxEntry, 2, "", false},
			{"over-indexed arity 2", tmnxEntry + ".5.1.134217729.0", tmnxEntry, 2, "", false},
			{"valid arity 2", tmnxEntry + ".5.1.134217729", tmnxEntry, 2, "1.134217729", true},
			{"valid arity 1 at 0", cpEntry + ".3.0", cpEntry, 1, "0", true},
			{"valid arity 1 at 1", cpEntry + ".3.1", cpEntry, 1, "1", true},
		}
		for _, tc := range cases {
			gotIdx, gotOK := instance(tc.oid, tc.entry, tc.arity)
			if gotOK != tc.wantOK || gotIdx != tc.wantIdx {
				t.Errorf("%s: instance(%q, %q, %d) = (%q, %v), want (%q, %v)",
					tc.name, tc.oid, tc.entry, tc.arity, gotIdx, gotOK, tc.wantIdx, tc.wantOK)
			}
		}
	})

	entries := shippedSNMPEntries(t)
	byProfile := shippedRowsByProfile(t, entries)
	for _, tb := range tables {
		entry := tb.table + ".1"
		// The instances the engine reads, per profile.
		engine := map[string]map[string]bool{}
		for profile, oids := range vendorOIDs {
			for oid := range oids {
				if idx, ok := instance(oid, entry, tb.arity); ok {
					if engine[profile] == nil {
						engine[profile] = map[string]bool{}
					}
					engine[profile][idx] = true
				}
			}
		}
		for _, e := range entries {
			if e.OID != tb.table && !strings.HasPrefix(e.OID, tb.table+".") {
				continue
			}
			idx, ok := instance(e.OID, entry, tb.arity)
			if !ok {
				t.Errorf("%s ships %s = %q, which is no instance of %s (its INDEX has %d sub-identifiers)",
					e.Profile, e.OID, e.Value, tb.name, tb.arity)
				continue
			}
			if engine[e.Profile] != nil && !engine[e.Profile][idx] {
				t.Errorf("%s ships %s = %q at instance %s of %s, but the engine reads the sensor at instances %v",
					e.Profile, e.OID, e.Value, idx, tb.name, slices.Sorted(maps.Keys(engine[e.Profile])))
			}
		}
	}

	// The rows that complete the engine's sensor row. tag is the type a
	// collector expects from the MIB.
	want := []struct {
		profile, oid, value string
		tag                 byte
	}{
		// tmnxHwSerialNumber, SnmpAdminString: the chassis serial that
		// the profile's show system information output and
		// 6527.3.1.2.1.1.5.1 carry.
		{"nokia_7750_sr12.json", ".1.3.6.1.4.1.6527.3.1.2.2.1.8.1.5.1.134217729", "NK-7750-001", ASN1_OCTET_STRING},
		// cpqHeTemperatureLocale ambient(11), as on real iLO at chassis 0.
		{"hpe_proliant_dl380.json", ".1.3.6.1.4.1.232.6.2.6.8.1.3.0.1", "11", ASN1_INTEGER},
		// temperatureProbeType temperatureProbeTypeIsAmbientESM(3) and
		// temperatureProbeLocationName, as drac_r650 answers row 1.1.
		{"dell_poweredge_r750.json", ".1.3.6.1.4.1.674.10892.5.4.700.20.1.7.1.1", "3", ASN1_INTEGER},
		{"dell_poweredge_r750.json", ".1.3.6.1.4.1.674.10892.5.4.700.20.1.8.1.1", "CPU1 Temp", ASN1_OCTET_STRING},
	}
	for _, w := range want {
		got, ok := byProfile[w.profile][w.oid]
		if !ok || got != w.value {
			t.Errorf("%s %s = %q (shipped %v), want %q", w.profile, w.oid, got, ok, w.value)
			continue
		}
		if enc := encodeTypedValue(w.oid, got); len(enc) < 2 || enc[0] != w.tag {
			t.Errorf("%s %s = %q encodes as % X, want tag 0x%02X", w.profile, w.oid, got, enc, w.tag)
		}
	}
}
