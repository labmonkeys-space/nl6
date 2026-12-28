/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	testAllow = `{"subtrees":[{"oid":".1.3.6.1.2.1","reason":"mib-2"}]}`
	testProv  = `{"slug":"example_router","model":"Example R1","software":"ExampleOS 1",` +
		`"captured":"2026-11-20","own_pen":"99999","tool_version":"v0.42.0",` +
		`"publication_approved_by":"someone","licence":"test"}`
)

func row(oid, typ, value string) string {
	return `{"oid":"` + oid + `","type":"` + typ + `","value":"` + value + `"}`
}

func lines(rows ...string) string { return strings.Join(rows, "\n") + "\n" }

// writeModel writes the three model files into a directory called name.
func writeModel(t *testing.T, name, allow, walk, prov string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for file, content := range map[string]string{"allow.json": allow, "walk.jsonl": walk, "provenance.json": prov} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoadModelRejects(t *testing.T) {
	const a, b = ".1.3.6.1.2.1.1.1.0", ".1.3.6.1.2.1.1.4.0"
	one := func(typ, value string) string { return lines(row(a, typ, value)) }
	good := one("INTEGER", "1")
	cases := []struct {
		name                   string
		dir, allow, walk, prov string
		noRow                  bool
		want                   string
	}{
		{name: "unknown field in walk", walk: lines(`{"oid":"` + a + `","type":"INTEGER","value":"1","x":1}`), want: "unknown field"},
		{name: "unknown field in allow", allow: `{"subtrees":[],"x":1}`, want: "unknown field"},
		{name: "unknown field in provenance", prov: provWith(`"x":1,"slug"`, `"slug"`), want: "unknown field"},
		{name: "two values in allow", allow: testAllow + testAllow, want: "allow.json"},
		{name: "two values in provenance", prov: testProv + "}", want: "provenance.json"},
		{name: "two values on a line", walk: lines(row(a, "INTEGER", "1") + row(b, "INTEGER", "1")), want: "line 1"},
		{name: "blank line", walk: lines(row(a, "INTEGER", "1"), "", row(b, "INTEGER", "1")), want: "line 2"},
		{name: "slug not the directory", dir: "other", want: "slug"},
		{name: "slug with a dot", dir: "bad.slug", prov: provWith(`"bad.slug"`, `"example_router"`), want: "slug"},
		{name: "empty reason", allow: `{"subtrees":[{"oid":".1.3.6.1.2.1","reason":""}]}`, want: "reason"},
		{name: "subtree without dot", allow: `{"subtrees":[{"oid":"1.3.6.1.2.1","reason":"r"}]}`, want: "canonical"},
		{name: "unknown type", walk: one("BITS", "00"), want: "type"},
		{name: "odd hex", walk: one("OCTET STRING", "abc"), want: "hex"},
		{name: "upper hex", walk: one("OCTET STRING", "AB"), want: "hex"},
		{name: "opaque not hex", walk: one("Opaque", "zz"), want: "hex"},
		{name: "integer not decimal", walk: one("INTEGER", "0x1"), want: "INTEGER"},
		{name: "integer signed plus", walk: one("INTEGER", "+1"), want: "INTEGER"},
		{name: "integer above 32 bits", walk: one("INTEGER", "2147483648"), want: "INTEGER"},
		{name: "counter32 negative", walk: one("Counter32", "-1"), want: "Counter32"},
		{name: "gauge32 above 32 bits", walk: one("Gauge32", "4294967296"), want: "Gauge32"},
		{name: "timeticks empty", walk: one("TimeTicks", ""), want: "TimeTicks"},
		{name: "counter64 above 64 bits", walk: one("Counter64", "18446744073709551616"), want: "Counter64"},
		{name: "oid value without dot", walk: one("OBJECT IDENTIFIER", "1.3.6"), want: "OBJECT IDENTIFIER"},
		{name: "oid value not an oid", walk: one("OBJECT IDENTIFIER", ".3.1"), want: "OBJECT IDENTIFIER"},
		{name: "oid value with a leading zero", walk: one("OBJECT IDENTIFIER", ".1.3.6.1.4.01.9"), want: "canonical"},
		{name: "address too short", walk: one("IpAddress", "10.0.1"), want: "IpAddress"},
		{name: "address octet 256", walk: one("IpAddress", "10.0.0.256"), want: "IpAddress"},
		{name: "address v6", walk: one("IpAddress", "::ffff:10.0.0.1"), want: "IpAddress"},
		{name: "unsorted", walk: lines(row(b, "INTEGER", "1"), row(a, "INTEGER", "1")), want: "line 2"},
		{name: "duplicate", walk: lines(row(a, "INTEGER", "1"), row(a, "INTEGER", "1")), want: "line 2"},
		{name: "no leading dot", walk: lines(row(a[1:], "INTEGER", "1")), want: "canonical"},
		{name: "leading zero in arc", walk: lines(row(".1.3.6.1.2.1.01.1.0", "INTEGER", "1")), want: "canonical"},
		{name: "arc above 32 bits", walk: lines(row(".1.3.6.1.2.1.4294967296", "INTEGER", "1")), want: "line 1"},
		{name: "outside the allow list", walk: lines(row(".1.3.6.1.4.1.9.1.0", "INTEGER", "1")), want: "not covered by allow.json"},
		{name: "integer leading zero", walk: one("INTEGER", "007"), want: "canonical"},
		{name: "integer minus zero", walk: one("INTEGER", "-0"), want: "canonical"},
		{name: "counter32 leading zero", walk: one("Counter32", "007"), want: "canonical"},
		{name: "gauge32 plus", walk: one("Gauge32", "+5"), want: "canonical"},
		{name: "timeticks minus zero", walk: one("TimeTicks", "-0"), want: "canonical"},
		{name: "counter64 leading zero", walk: one("Counter64", "007"), want: "canonical"},

		{name: "no row", noRow: true, want: "no row"},
		{name: "whitespace line", walk: lines(row(a, "INTEGER", "1"), " \t\r", row(b, "INTEGER", "1")), want: "line 2: blank line"},
		{name: "reason of spaces", allow: `{"subtrees":[{"oid":".1.3.6.1.2.1","reason":"  "}]}`, want: "reason"},
		{name: "invalid UTF-8", prov: provWith("Example \xff", "Example R1"), want: "UTF-8"},

		{name: "duplicate value", walk: lines(`{"oid":"` + a + `","type":"OCTET STRING","value":"61","value":"62"}`), want: "duplicate"},
		{name: "duplicate oid", walk: lines(`{"oid":"` + b + `","oid":"` + a + `","type":"INTEGER","value":"1"}`), want: "duplicate"},
		{name: "duplicate subtrees", allow: `{"subtrees":[],"subtrees":[{"oid":".1.3.6.1.2.1","reason":"r"}]}`, want: "duplicate"},
		{name: "duplicate own_pen", prov: provWith(`"own_pen":"9","own_pen"`, `"own_pen"`), want: "duplicate"},

		{name: "wrong case value", walk: lines(`{"oid":"` + a + `","type":"OCTET STRING","value":"61","Value":"62"}`), want: "unknown field"},
		{name: "wrong case reason", allow: `{"subtrees":[{"oid":".1.3.6.1.2.1","Reason":"r"}]}`, want: "unknown field"},
		{name: "wrong case slug", prov: provWith(`"Slug"`, `"slug"`), want: "unknown field"},

		{name: "absent oid", walk: lines(`{"type":"INTEGER","value":"1"}`), want: `line 1: missing key "oid"`},
		{name: "absent type", walk: lines(`{"oid":"` + a + `","value":"1"}`), want: `missing key "type"`},
		{name: "absent value", walk: lines(`{"oid":"` + a + `","type":"OCTET STRING"}`), want: `missing key "value"`},
		{name: "null value", walk: lines(`{"oid":"` + a + `","type":"OCTET STRING","value":null}`), want: `missing key "value"`},
		{name: "null row", walk: lines("null"), want: "null"},
		{name: "absent subtrees", allow: `{}`, want: `missing key "subtrees"`},
		{name: "null subtrees", allow: `{"subtrees":null}`, want: `missing key "subtrees"`},
		{name: "null subtree", allow: `{"subtrees":[null]}`, want: "null"},
		{name: "absent reason", allow: `{"subtrees":[{"oid":".1.3.6.1.2.1"}]}`, want: `missing key "reason"`},
		{name: "null subtree oid", allow: `{"subtrees":[{"oid":null,"reason":"r"}]}`, want: `missing key "oid"`},
		{name: "absent own_pen", prov: provWith("", `"own_pen":"99999",`), want: `missing key "own_pen"`},
		{name: "null own_pen", prov: provWith(`"own_pen":null`, `"own_pen":"99999"`), want: `missing key "own_pen"`},
		{name: "absent licence", prov: provWith("", `,"licence":"test"`), want: `missing key "licence"`},

		{name: "empty slug", prov: provWith(`"slug":""`, `"slug":"example_router"`), want: "slug is empty"},
		{name: "empty model", prov: provWith(" ", "Example R1"), want: "model is empty"},
		{name: "empty software", prov: provWith("", "ExampleOS 1"), want: "software is empty"},
		{name: "empty captured", prov: provWith("", "2026-11-20"), want: "captured is empty"},
		{name: "empty tool_version", prov: provWith("", "v0.42.0"), want: "tool_version is empty"},
		{name: "empty approver", prov: provWith(" ", "someone"), want: "publication_approved_by is empty"},
		{name: "empty licence", prov: provWith(`""`, `"test"`), want: "licence is empty"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := writeModel(t, orElse(c.dir, "example_router"), orElse(c.allow, testAllow),
				orElse(c.walk, good), orElse(c.prov, testProv))
			if c.noRow {
				if err := os.WriteFile(filepath.Join(dir, "walk.jsonl"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := LoadModel(dir)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("LoadModel = %v, want an error containing %q", err, c.want)
			}
		})
	}
}

func TestLoadModelOwnPEN(t *testing.T) {
	walk := lines(row(".1.3.6.1.2.1.1.1.0", "INTEGER", "1"))
	for pen, ok := range map[string]bool{
		"": true, "9": true, "4294967295": true,
		"0": false, "09": false, "+9": false, "9 ": false, "x": false, "4294967296": false,
	} {
		prov := strings.Replace(testProv, `"own_pen":"99999"`, `"own_pen":"`+pen+`"`, 1)
		_, err := LoadModel(writeModel(t, "example_router", testAllow, walk, prov))
		if ok && err != nil {
			t.Errorf("own_pen %q: %v", pen, err)
		}
		if !ok && (err == nil || !strings.Contains(err.Error(), "own_pen")) {
			t.Errorf("own_pen %q: LoadModel = %v, want an own_pen error", pen, err)
		}
	}
}

// provWith is testProv with old, which it must hold, replaced by repl.
func provWith(repl, old string) string {
	if !strings.Contains(testProv, old) {
		panic("testProv has no " + old)
	}
	return strings.Replace(testProv, old, repl, 1)
}

func orElse(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// "." has no directory name of its own to hold the slug against.
func TestLoadModelFromInsideTheDirectory(t *testing.T) {
	walk := lines(row(".1.3.6.1.2.1.1.1.0", "INTEGER", "1"))
	t.Chdir(writeModel(t, "example_router", testAllow, walk, testProv))
	if _, err := LoadModel("."); err != nil {
		t.Fatal(err)
	}
}

func TestLoadModelAcceptsMinimal(t *testing.T) {
	walk := lines(
		row(".1.3.6.1.2.1.1.1.0", "OCTET STRING", ""),
		row(".1.3.6.1.2.1.1.2.0", "OBJECT IDENTIFIER", ".1.3.6.1.4.1.99999.1"),
		row(".1.3.6.1.2.1.4.20.1.1.10.0.0.1", "IpAddress", "10.0.0.1"),
	)
	// A trailing separator names the same directory.
	m, err := LoadModel(writeModel(t, "example_router", testAllow, walk, testProv) + string(filepath.Separator))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Walk) != 3 || m.Prov.Slug != "example_router" || m.Prov.OwnPEN != "99999" || len(m.Allow.Subtrees) != 1 {
		t.Fatalf("model = %+v", m)
	}
	if want := (OID{1, 3, 6, 1, 2, 1, 1, 1, 0}); !reflect.DeepEqual(m.Walk[0].oid, want) {
		t.Errorf("Walk[0].oid = %v, want %v", m.Walk[0].oid, want)
	}
}

// A raw capture left next to the walk would be committed with it.
func TestLoadModelRefusesOtherEntries(t *testing.T) {
	walk := lines(row(".1.3.6.1.2.1.1.1.0", "INTEGER", "1"))
	for name, ok := range map[string]bool{
		"raw.txt": false, "raw/": false, "walk.jsonl.bak": false,
		".raw-capture.txt": false, ".raw/": false, ".walk.jsonl.swp": false, ".DS_Store.txt": false,
		".DS_Store": true,
	} {
		dir := writeModel(t, "example_router", testAllow, walk, testProv)
		entry, isDir := strings.CutSuffix(name, "/")
		path := filepath.Join(dir, entry)
		err := os.WriteFile(path, nil, 0o600)
		if isDir {
			err = errors.Join(err, os.Remove(path), os.Mkdir(path, 0o700))
		}
		if err != nil {
			t.Fatal(err)
		}
		_, err = LoadModel(dir)
		if ok && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !ok && (err == nil || !strings.Contains(err.Error(), entry)) {
			t.Errorf("%s: LoadModel = %v, want an error that names it", name, err)
		}
	}
}
