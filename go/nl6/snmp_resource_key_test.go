/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/asn1"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// malformedResourceKeys are keys the encoder cannot serve as written. The
// first two go on the wire as a DIFFERENT OID that another key can also name,
// the harmful case: two keys, one wire OID, and a walk index that sorts them
// by one reading while findNextOIDWithServed checks them by another. The rest
// go out as the degenerate encoding 06 00.
var malformedResourceKeys = []struct{ key, why string }{
	{"1.3.6.1.2.1.1.5.+5", "a signed arc, served as .5"},
	{"+1.3.6.1.2.1.1.5.0", "a signed first arc, served as 1"},
	{"1.3.6.1.2.1.1.5.-5", "a negative arc"},
	{"1.3.6.1.2.1..1.5.0", "an empty arc"},
	{"1.3.6.1.2.1.1.5.", "a trailing dot"},
	{"1.3.6.1.2.1.1.x.0", "a non-digit arc"},
	{"1.3.6.1.2.1.1.5. 0", "an arc with a space"},
	{"1.3.6.1.2.1.1.5.0 ", "trailing whitespace"},
	{"1.3.6.1.2.1.1.5.4294967296", "an arc past 4294967295"},
	{"1", "a single arc"},
	{"", "an empty key"},
	{"3.1.2", "a first arc above 2"},
	{"1.40.1", "a second arc above 39 under the first arc 1"},
	{"2.4294967216", "a second arc above 4294967215 under the first arc 2"},
	{"1.3.6.1.2.1.1.5.0\t", "a trailing tab"},
	{"1.3.6.1.2.1.1.5.\u0665", "a non-ASCII digit (ARABIC-INDIC DIGIT FIVE)"},
}

// wellFormedResourceKeys must keep loading. The leading-zero spelling is
// legitimate since nl6#1090: normaliseResourceOID gives it its canonical form
// before anything else reads it.
var wellFormedResourceKeys = []string{
	"1.3.6.1.2.1.1.5.0",
	".1.3.6.1.2.1.1.5.0",
	"1.3.6.1.2.1.1.5.05",
	"1.3.6.1.2.1.2.2.1.2.0007",
	"1.3.6.1.4.1.9.9.4294967295",
	"2.999.1",
	"0.39",
	"2.4294967215",
}

// TestValidateSNMPResourceValues_KeyMustBeServedAsWritten refuses a key whose
// wire OID is not the key, naming the file and the key as written, and keeps
// every well-formed spelling loading.
func TestValidateSNMPResourceValues_KeyMustBeServedAsWritten(t *testing.T) {
	for _, tc := range malformedResourceKeys {
		res := guardResources([2]string{tc.key, "value"})
		err := validateSNMPResourceValues("operator_snmp.json", res)
		if err == nil {
			t.Errorf("key %q (%s) loaded, want it refused", tc.key, tc.why)
			continue
		}
		for _, want := range []string{"operator_snmp.json", fmt.Sprintf("%q", tc.key), "key"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("key %q: error %q does not mention %s", tc.key, err, want)
			}
		}
	}
	for _, key := range wellFormedResourceKeys {
		res := guardResources([2]string{key, "value"})
		if err := validateSNMPResourceValues("operator_snmp.json", res); err != nil {
			t.Errorf("key %q is well formed, want it loaded, got %v", key, err)
		}
	}

	// The message names the route the key would take: another key's OID for a
	// signed arc, the degenerate 06 00 for the rest.
	for key, want := range map[string]string{
		"1.3.6.1.2.1.1.5.+5": "it would go out as the OID .1.3.6.1.2.1.1.5.5, which another key can also name",
		"1.3.6.1.2.1.1.x.0":  "it would go out as the degenerate encoding 06 00",
	} {
		err := validateSNMPResourceValues("operator_snmp.json", guardResources([2]string{key, "value"}))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("key %q: error %v does not say %q", key, err, want)
		}
	}

	// The key is checked before any value: a malformed key whose value is
	// also a sentinel is reported as a key.
	err := validateSNMPResourceValues("operator_snmp.json",
		guardResources([2]string{"1.3.6.1.2.1.1.5.+5", valueNoSuchObject}))
	if err == nil || !strings.Contains(err.Error(), "OID key") || strings.Contains(err.Error(), "sentinel") {
		t.Errorf("malformed key with a sentinel value: error %v, want the key error, not the sentinel one", err)
	}
}

// TestKeyRuleAgreesWithEncodingASN1 is the anti-drift check for the key rule.
// The guard accepts a key exactly when the encoder serves it as written, and
// "as written" is decided here by Go's encoding/asn1 rather than by nl6's own
// decoder, so the two cannot agree on a wrong answer.
func TestKeyRuleAgreesWithEncodingASN1(t *testing.T) {
	keys := append([]string(nil), wellFormedResourceKeys...)
	for _, tc := range malformedResourceKeys {
		keys = append(keys, tc.key)
	}
	// encoding/asn1 refuses a sub-identifier wider than its int bound, so it
	// cannot read back these two, whose wire carries 4294967295.
	unreadable := map[string]bool{"1.3.6.1.4.1.9.9.4294967295": true, "2.4294967215": true}
	checked := 0
	for _, key := range keys {
		guardAccepts := validateSNMPResourceValues("probe.json", guardResources([2]string{key, "value"})) == nil
		canonical := normaliseResourceOID(key)
		wire := encodeOID(canonical)
		if bytes.Equal(wire, []byte{ASN1_OID, 0x00}) {
			if guardAccepts {
				t.Errorf("key %q goes out as 06 00, but the guard accepts it", key)
			}
			checked++
			continue
		}
		var ref asn1.ObjectIdentifier
		if _, err := asn1.Unmarshal(wire, &ref); err != nil {
			// encoding/asn1 refuses an arc wider than its int bound, as
			// TestOIDEncodingMatchesEncodingASN1 records. Such a key is in the
			// table above for the guard, not for this comparison.
			if !unreadable[key] {
				t.Errorf("encoding/asn1 cannot read the encoding of %q (%v)", key, err)
			}
			continue
		}
		if servedAsWritten := "."+ref.String() == canonical; guardAccepts != servedAsWritten {
			t.Errorf("key %q goes out as .%s; guard accepts=%v, but served as written=%v",
				key, ref.String(), guardAccepts, servedAsWritten)
		}
		checked++
	}
	if checked != len(keys)-len(unreadable) {
		t.Errorf("compared %d of %d keys against encoding/asn1, want all but the %d it cannot read", checked, len(keys), len(unreadable))
	}
}

// TestSignedArcProfileIsRefusedAtLoad is the profile that showed the bug: three
// rows in sysDescr and sysName, one with a signed arc. Before the fix it
// loaded, a v2c GETBULK named .1.3.6.1.2.1.1.5.5 twice and a walk never
// reached sysName.0. It must now fail to load, naming the part and the key.
func TestSignedArcProfileIsRefusedAtLoad(t *testing.T) {
	const slug = "zzsignedarc"
	t.Chdir(t.TempDir())
	dir := filepath.Join("resources", slug)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	part := slug + "_snmp_000.json"
	rows := `{"snmp":[` +
		`{"oid":".1.3.6.1.2.1.1.1.0","response":"descr"},` +
		`{"oid":".1.3.6.1.2.1.1.5.+5","response":"v1"},` +
		`{"oid":".1.3.6.1.2.1.1.5.5","response":"v2"}]}`
	if err := os.WriteFile(filepath.Join(dir, part), []byte(rows), 0o644); err != nil {
		t.Fatal(err)
	}
	sm := &SimulatorManager{resourcesCache: make(map[string]*DeviceResources)}
	res, err := sm.LoadSpecificResources(slug + ".json")
	if err == nil {
		t.Fatalf("the signed-arc profile loaded (%d entries), want it refused", snmpCount(res))
	}
	for _, want := range []string{part, `".1.3.6.1.2.1.1.5.+5"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %s", err, want)
		}
	}
}
