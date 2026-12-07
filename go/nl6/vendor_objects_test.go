/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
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
	kind     string // scalar | column, or "-" when there is no object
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
// fine. kind is "scalar" or "column"; instance is the suffix after the object
// OID. A scalar answers at .0 only. A column answers at a row index, and .0 is
// no row, so a poller walking the table never finds the value.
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
