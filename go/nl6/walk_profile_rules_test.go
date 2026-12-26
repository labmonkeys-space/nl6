/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// walkProfileRulesPath is where go/cmd/walk-profile embeds its snapshot from.
const walkProfileRulesPath = "../cmd/walk-profile/nl6rules.json"

// walkProfileWireNames names the tags oidTypeTable may declare the way a walk
// model names them.
var walkProfileWireNames = map[byte]string{
	ASN1_OCTET_STRING: "OCTET STRING",
	ASN1_OBJECT_ID:    "OBJECT IDENTIFIER",
	ASN1_IPADDRESS:    "IpAddress",
	ASN1_COUNTER32:    "Counter32",
	ASN1_GAUGE32:      "Gauge32",
	ASN1_TIMETICKS:    "TimeTicks",
	ASN1_COUNTER64:    "Counter64",
}

// walkProfileVectorValues are the values that sit on each side of every branch
// of the encoder's type dispatch.
var walkProfileVectorValues = []string{
	"0", "5", "-1", "-2147483648", "-2147483649", "2147483648", "4294967295", "4294967296",
	"18446744073709551615", "18446744073709551616", "9223372036854775807", "9223372036854775808",
	"+5", "05", " 5", "", "abc", "10.0.0.1", "10.0.0.256", "::1", "::ffff:10.0.0.1", ".1.3.6.1",
}

// walkProfileUndeclaredOID is sysServices.0, which oidTypeTable does not type.
const walkProfileUndeclaredOID = ".1.3.6.1.2.1.1.7.0"

// walkProfileTagVectors asks the encoder what it sends for each value at one
// instance of every declared tag and at an undeclared OID. typeTable is sorted.
func walkProfileTagVectors(typeTable []oidTypeEntry) ([]map[string]string, error) {
	if tag := snmpTypeTag(walkProfileUndeclaredOID); tag != 0 {
		return nil, fmt.Errorf("oidTypeTable now types %s, pick another undeclared OID", walkProfileUndeclaredOID)
	}
	var oids []string
	seen := map[byte]bool{}
	for _, e := range typeTable {
		if !seen[e.tag] {
			seen[e.tag] = true
			oids = append(oids, e.prefix+".1")
		}
	}
	oids = append(oids, walkProfileUndeclaredOID)

	// INTEGER is what the encoder answers for an undeclared number. It stays
	// out of walkProfileWireNames so that a row declaring it is still refused.
	names := maps.Clone(walkProfileWireNames)
	names[ASN1_INTEGER] = "INTEGER"

	vectors := make([]map[string]string, 0, len(oids)*len(walkProfileVectorValues))
	for _, oid := range oids {
		for _, value := range walkProfileVectorValues {
			tag := encodeTypedValueAtTag(oid, value, snmpTypeTag(oid))[0]
			name, ok := names[tag]
			if !ok {
				return nil, fmt.Errorf("encoder sends tag 0x%02X for %s = %q, which has no wire name", tag, oid, value)
			}
			vectors = append(vectors, map[string]string{"oid": oid, "value": value, "tag": name})
		}
	}
	return vectors, nil
}

// walkProfileRulesJSON writes the typing and engine rules walk-profile needs,
// read from the tables nl6 itself serves from. The tool cannot import this
// package, so it embeds this text instead.
func walkProfileRulesJSON() ([]byte, error) {
	sorted := func(oids []string) []string {
		slices.SortFunc(oids, compareOIDs)
		return oids
	}

	typeTable := slices.Clone(oidTypeTable)
	slices.SortFunc(typeTable, func(a, b oidTypeEntry) int { return compareOIDs(a.prefix, b.prefix) })
	types := make([]map[string]string, 0, len(typeTable))
	for i, e := range typeTable {
		name, ok := walkProfileWireNames[e.tag]
		if !ok {
			return nil, fmt.Errorf("oidTypeTable %s has tag 0x%02X, which has no wire name", e.prefix, e.tag)
		}
		// The first match wins in nl6, so sorting keeps its meaning only
		// while no prefix covers another. Sorted order puts a cover
		// immediately before what it covers.
		if i > 0 {
			if p := typeTable[i-1].prefix; e.prefix == p || strings.HasPrefix(e.prefix, p+".") {
				return nil, fmt.Errorf("oidTypeTable %s covers %s, so row order matters", p, e.prefix)
			}
		}
		types = append(types, map[string]string{"prefix": e.prefix, "tag": name})
	}

	vectors, err := walkProfileTagVectors(typeTable)
	if err != nil {
		return nil, err
	}

	var cyclers, seeds []string
	for _, c := range ifCyclerColumns {
		oid := c.prefix + strconv.Itoa(c.col)
		cyclers = append(cyclers, oid)
		if c.prefix == ifTablePrefix && (c.col == colIfAdminStatus || c.col == colIfOperStatus) {
			seeds = append(seeds, oid)
		}
	}

	vendor := make(map[string][]string, len(vendorOIDs))
	for file, byOID := range vendorOIDs {
		oids := make([]string, 0, len(byOID))
		for oid := range byOID {
			oids = append(oids, "."+strings.TrimPrefix(oid, "."))
		}
		vendor[strings.TrimSuffix(file, ".json")] = sorted(oids)
	}

	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	// A map, so the encoder sorts the keys.
	if err := enc.Encode(map[string]any{
		"type_table":           types,
		"tag_vectors":          vectors,
		"cycler_columns":       sorted(cyclers),
		"state_seed_columns":   sorted(seeds),
		"vendor_oids":          vendor,
		"live_system_oids":     sorted(slices.Clone(liveSystemOIDs[:])),
		"lldp_root":            lldpRoot,
		"max_resource_ifindex": maxResourceIfIndex,
		"sentinels":            slices.Sorted(slices.Values([]string{valueNoSuchObject, valueEndOfMibView})),
	}); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// The committed snapshot must be what the tables say today, so a change to any
// of them cannot leave walk-profile rendering under the old rules.
func TestWalkProfileRulesSnapshot(t *testing.T) {
	want, err := walkProfileRulesJSON()
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("NL6_UPDATE_WALK_PROFILE_RULES") == "1" {
		if err := os.WriteFile(walkProfileRulesPath, want, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(walkProfileRulesPath)
	if err != nil {
		t.Fatalf("%v\nrun: make gen-walk-profile-rules", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is stale\nrun: make gen-walk-profile-rules", walkProfileRulesPath)
	}
}
