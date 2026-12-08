/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"strings"
	"testing"
)

// shippedProfileRows returns one profile's static SNMP rows, OID -> value.
func shippedProfileRows(t *testing.T, profile string) map[string]string {
	t.Helper()
	rows := map[string]string{}
	for _, e := range shippedSNMPEntries(t) {
		if e.Profile == profile {
			rows[e.OID] = e.Value
		}
	}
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

			rows := shippedProfileRows(t, profile)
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
