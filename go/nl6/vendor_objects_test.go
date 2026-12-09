/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bufio"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// objectReading is what a vendor MIB says one object holds.
type objectReading struct {
	meaning string // e.g. used, or none when the object is not what the mapping serves
	unit    string // e.g. kbytes, or "-"
}

// vendorObject is one row of a vendor object TSV under testdata/mibs: what the
// object holds, the SYNTAX its MIB declares, and where its instance sits.
type vendorObject struct {
	objectReading
	syntax   string // the MIB SYNTAX as written, range included, or "-"
	kind     string // scalar | column | column0, or "-" when there is no object
	instance string // the suffix after the object OID, e.g. "0" or "9.1.0.0", or "-"
}

// vendorObjectVocabulary is the words one vendor object TSV may use. A word
// outside it fails the load, so a typo cannot slip past a comparison as a
// mismatch.
type vendorObjectVocabulary struct {
	units, meanings, kinds map[string]bool
}

func words(w ...string) map[string]bool {
	m := make(map[string]bool, len(w))
	for _, x := range w {
		m[x] = true
	}
	return m
}

// wordList spells a vocabulary set for an error message, sorted.
func wordList(m map[string]bool) string {
	out := make([]string, 0, len(m))
	for w := range m {
		out = append(out, w)
	}
	sort.Strings(out)
	return strings.Join(out, "|")
}

// loadVendorObjects reads testdata/mibs/<file>, keyed by instance OID. It fails
// on a malformed row or a word outside vocab.
func loadVendorObjects(t *testing.T, file string, vocab vendorObjectVocabulary) map[string]vendorObject {
	t.Helper()
	path := filepath.Join("testdata", "mibs", file)
	f, err := os.Open(path) // #nosec G304 -- test-only, fixed repo path
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()

	rows := map[string]vendorObject{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		c := strings.Split(line, "\t")
		if len(c) != 9 {
			t.Fatalf("%s: malformed row %q (want 9 tab-separated columns)", path, line)
		}
		oid, name, syntax, unit, meaning, kind, instance := c[0], c[1], c[3], c[4], c[5], c[7], c[8]
		if kind != "-" && !vocab.kinds[kind] {
			t.Fatalf("%s: %s has kind %q, not one of %s|-", path, oid, kind, wordList(vocab.kinds))
		}
		if (kind == "-") != (name == "-") || (instance == "-") != (name == "-") {
			t.Fatalf("%s: %s has name %q, kind %q and instance %q: all three are '-' or none is",
				path, oid, name, kind, instance)
		}
		if instance != "-" && !strings.HasSuffix(oid, "."+instance) {
			t.Fatalf("%s: %s says instance %s, which the OID does not end in", path, oid, instance)
		}
		if !vocab.meanings[meaning] {
			t.Fatalf("%s: %s has meaning %q, not one of %s", path, oid, meaning, wordList(vocab.meanings))
		}
		if unit == "-" && meaning != "none" {
			t.Fatalf("%s: %s means %s but has no unit", path, oid, meaning)
		}
		if unit != "-" && !vocab.units[unit] {
			t.Fatalf("%s: %s has unit %q, not one of %s", path, oid, unit, wordList(vocab.units))
		}
		if _, dup := rows[oid]; dup {
			t.Fatalf("%s: %s appears twice", path, oid)
		}
		rows[oid] = vendorObject{objectReading{meaning: meaning, unit: unit}, syntax, kind, instance}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return rows
}

// instanceProblem says what is wrong with where oid sits, or "" when it is
// fine. kind is "scalar", "column" or "column0"; instance is the suffix after
// the object OID. A scalar answers at .0 only. A column answers at a row
// index, and .0 is no row, so a poller walking the table never finds the
// value. A column0 is a column whose INDEX range starts at 0, so .0 is a row.
func instanceProblem(oid, kind, instance string) string {
	switch {
	case !strings.HasSuffix(oid, "."+instance):
		return "the TSV says instance " + instance + ", which the OID does not end in"
	case kind == "scalar" && instance != "0":
		return "a scalar at instance " + instance + "; a scalar answers at .0 only"
	case kind == "column" && instance == "0":
		return "a table column served at .0, which is no row. Map it to the row a real device answers"
	}
	return ""
}

// syntaxTags maps the base word of a MIB SYNTAX to the tag a value of that
// syntax goes on the wire with.
var syntaxTags = map[string]byte{
	"INTEGER":    ASN1_INTEGER,
	"Integer32":  ASN1_INTEGER,
	"Unsigned32": ASN1_GAUGE32,
	"Gauge32":    ASN1_GAUGE32,
	"Gauge":      ASN1_GAUGE32,
	"Counter64":  ASN1_COUNTER64,
}

// syntaxTag returns the wire tag of a MIB SYNTAX as written, range included,
// such as "Gauge32 (0..100)" or "INTEGER (-500..500)". ok is false when the
// base word is not in syntaxTags.
func syntaxTag(syntax string) (tag byte, ok bool) {
	word, _, _ := strings.Cut(syntax, " ")
	tag, ok = syntaxTags[word]
	return tag, ok
}

// requireWireTagsMatchMIBSyntax serves every vendor OID whose metric type is a
// key of served through the production path, and requires the tag of the SYNTAX
// recorded for it in mib. A missing or wrong oidTypeTable row fails here. An
// OID with no mib row is skipped: the test that reads the same TSV names it.
func requireWireTagsMatchMIBSyntax(t *testing.T, mib map[string]vendorObject, served map[MetricOIDType]objectReading) {
	t.Helper()
	profiles := make([]string, 0, len(vendorOIDs))
	for rf := range vendorOIDs {
		profiles = append(profiles, rf)
	}
	sort.Strings(profiles)

	checked := 0
	for _, rf := range profiles {
		var srv *SNMPServer
		for oid, typ := range vendorOIDs[rf] {
			if _, ok := served[typ]; !ok {
				continue
			}
			obj, ok := mib[oid]
			if !ok {
				continue
			}
			want, known := syntaxTag(obj.syntax)
			if !known {
				t.Errorf("%s %s has MIB syntax %q, whose base word has no tag in syntaxTags",
					rf, oid, obj.syntax)
				continue
			}
			if srv == nil {
				srv = deviceForProfileWithMetrics(t, rf)
			}
			value := srv.findResponse(oid)
			enc := encodeTypedValue(oid, value)
			word, _, _ := strings.Cut(obj.syntax, " ")
			if len(enc) == 0 || enc[0] != want {
				t.Errorf("%s %s (%s) = %q goes on the wire as % X, want tag 0x%02X (%s)",
					rf, oid, obj.syntax, value, enc, want, word)
			}
			if want == ASN1_INTEGER {
				if _, err := strconv.ParseInt(value, 10, 32); err != nil {
					t.Errorf("%s %s (%s) = %q does not fit Integer32: %v", rf, oid, obj.syntax, value, err)
				}
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("no vendor OID maps to a metric of this kind, so this test checked nothing")
	}
}

// unauditedVendorMetrics lists every metric type mapped in vendorOIDs
// that no vendor MIB audit owns, with the reason. memoryMetricServes and
// cpuTempMetricServes own the rest.
var unauditedVendorMetrics = map[MetricOIDType]string{
	MetricHrStorageSize:       "HOST-RESOURCES-MIB, held by TestHrStorageSizeAndUsedFitTheirUnits",
	MetricHrStorageUsed:       "HOST-RESOURCES-MIB, held by TestHrStorageSizeAndUsedFitTheirUnits",
	MetricHrMemorySize:        "HOST-RESOURCES-MIB hrMemorySize.0, held by its own tests",
	MetricHrVirtualMemorySize: "HOST-RESOURCES-MIB, held by TestHpeVirtualMemoryIsRamPlusSwap",
	MetricHrVirtualMemoryUsed: "HOST-RESOURCES-MIB, held by TestHpeVirtualMemoryIsRamPlusSwap",
	MetricGPUUtil:             "GPU object under nl6's invented NVIDIA arc, no MIB defines it",
	MetricGPUMemUsed:          "GPU object under nl6's invented NVIDIA arc, no MIB defines it",
	MetricGPUMemTotal:         "GPU object under nl6's invented NVIDIA arc, no MIB defines it",
	MetricGPUTemp:             "GPU object under nl6's invented NVIDIA arc, no MIB defines it",
	MetricGPUPower:            "GPU object under nl6's invented NVIDIA arc, no MIB defines it",
	MetricGPUFanSpeed:         "GPU object under nl6's invented NVIDIA arc, no MIB defines it",
	MetricGPUClockSM:          "GPU object under nl6's invented NVIDIA arc, no MIB defines it",
	MetricGPUClockMem:         "GPU object under nl6's invented NVIDIA arc, no MIB defines it",
}

// TestEveryVendorMetricTypeHasOneAuditOwner: every metric type mapped in
// vendorOIDs is owned by exactly one of memoryMetricServes, cpuTempMetricServes
// or unauditedVendorMetrics. An unowned type would skip every MIB audit,
// and a type with two owners would be held to two meanings.
func TestEveryVendorMetricTypeHasOneAuditOwner(t *testing.T) {
	used := map[MetricOIDType]string{}
	for rf, oids := range vendorOIDs {
		for oid, typ := range oids {
			used[typ] = rf + " " + oid
		}
	}
	if len(used) == 0 {
		t.Fatal("vendorOIDs maps no metric type, so this test checked nothing")
	}
	for typ, example := range used {
		var owners []string
		if _, ok := memoryMetricServes[typ]; ok {
			owners = append(owners, "memoryMetricServes")
		}
		if _, ok := cpuTempMetricServes[typ]; ok {
			owners = append(owners, "cpuTempMetricServes")
		}
		if _, ok := unauditedVendorMetrics[typ]; ok {
			owners = append(owners, "unauditedVendorMetrics")
		}
		if len(owners) != 1 {
			t.Errorf("metric type %d (%s) has %d audit owners %v, want exactly one. Add it to "+
				"memoryMetricServes, cpuTempMetricServes or unauditedVendorMetrics",
				typ, example, len(owners), owners)
		}
	}
}

func TestInstanceProblem(t *testing.T) {
	cases := []struct {
		name, oid, kind, instance string
		wantProblem               bool
	}{
		{"scalar at 0", ".1.2.3.0", "scalar", "0", false},
		{"scalar at 1", ".1.2.3.1", "scalar", "1", true},
		{"column at 0", ".1.2.3.0", "column", "0", true},
		{"column at 1", ".1.2.3.1", "column", "1", false},
		{"column0 at 0", ".1.2.3.0", "column0", "0", false},
		{"suffix mismatch", ".1.2.3.5", "column", "1", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := instanceProblem(c.oid, c.kind, c.instance)
			if (got != "") != c.wantProblem {
				t.Errorf("instanceProblem(%q, %q, %q) = %q, want a problem: %v",
					c.oid, c.kind, c.instance, got, c.wantProblem)
			}
		})
	}
}
