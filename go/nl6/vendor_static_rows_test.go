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
