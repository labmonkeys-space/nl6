/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	_ "embed"
	"fmt"
	"strconv"
	"strings"
)

// The kinds of index part, which say how many arcs of an instance the part
// takes. In the extract a kindFixed is spelled with its size, as in fixed6.
const (
	kindInt      = "int"
	kindIPAddr   = "ipaddr"
	kindNetAddr  = "netaddr"
	kindOctets   = "octets"
	kindInetAddr = "inetaddr"
	kindOID      = "oid"
	kindFixed    = "fixed"
)

// IndexPart is one object of an INDEX clause.
type IndexPart struct {
	Name string
	Kind string
	// Fixed is the size of a kindFixed part, and 0 for the other kinds.
	Fixed int
	// Implied says the part has no length arc and takes the rest of the instance.
	Implied bool
	// IfIndex says the part is an ifIndex, or 0 where the MIB allows it.
	IfIndex bool
}

// TableDef is one table, by the OID and the name of its entry. A table that
// augments another one has the index of the table it augments.
type TableDef struct {
	Entry OID
	Name  string
	Index []IndexPart
}

// MIBTables is what the tool knows of the MIBs. IfIndexColumns maps the OID of
// each column that holds an ifIndex to how that is known. Scalars maps the OID
// of each scalar, without its .0, to its name.
type MIBTables struct {
	IfIndexColumns map[string]string
	Scalars        map[string]string
	Tables         []TableDef
}

// ifIndexColumnsTSV is written by extract-ifindex.sh. Its header has the format.
//
//go:embed ifindex_columns.tsv
var ifIndexColumnsTSV string

// LoadMIBTables decodes the embedded MIB extract.
func LoadMIBTables() (*MIBTables, error) {
	return parseMIBTables(ifIndexColumnsTSV)
}

// parseMIBTables is strict. The tool drops every row the extract does not know,
// so a line skipped here would drop a table from a profile.
func parseMIBTables(tsv string) (*MIBTables, error) {
	t := &MIBTables{IfIndexColumns: map[string]string{}, Scalars: map[string]string{}}
	entries := map[string]bool{}
	for i, line := range strings.Split(strings.TrimSuffix(tsv, "\n"), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		if err := t.addLine(line, entries); err != nil {
			return nil, fmt.Errorf("ifindex_columns.tsv line %d: %w", i+1, err)
		}
	}
	for _, s := range []struct {
		name string
		n    int
	}{{"column", len(t.IfIndexColumns)}, {"scalar", len(t.Scalars)}, {"table", len(t.Tables)}} {
		if s.n == 0 {
			return nil, fmt.Errorf("ifindex_columns.tsv has no %s", s.name)
		}
	}
	return t, nil
}

func (t *MIBTables) addLine(line string, entries map[string]bool) error {
	f := strings.Split(line, "\t")
	fields := map[string]int{"column": 4, "scalar": 3, "table": 4}
	if want, ok := fields[f[0]]; !ok || len(f) != want {
		return fmt.Errorf("%q is not a column, scalar or table row", line)
	}
	oid, err := parseCanonicalOID(f[1])
	if err != nil {
		return err
	}
	if f[2] == "" {
		return fmt.Errorf("%s has no name", f[1])
	}
	duplicate := false
	switch f[0] {
	case "column":
		_, duplicate = t.IfIndexColumns[f[1]]
		if err := checkSource(f[3]); err != nil {
			return err
		}
		t.IfIndexColumns[f[1]] = f[3]
	case "scalar":
		_, duplicate = t.Scalars[f[1]]
		t.Scalars[f[1]] = f[2]
	case "table":
		duplicate = entries[f[1]]
		entries[f[1]] = true
		index, err := parseIndex(f[3])
		if err != nil {
			return fmt.Errorf("%s: %w", f[2], err)
		}
		t.Tables = append(t.Tables, TableDef{Entry: oid, Name: f[2], Index: index})
	}
	if duplicate {
		return fmt.Errorf("duplicate %s %s", f[0], f[1])
	}
	return nil
}

func checkSource(s string) error {
	reason, curated := strings.CutPrefix(s, "curated:")
	if s == "tc:InterfaceIndex" || s == "tc:InterfaceIndexOrZero" || curated && reason != "" {
		return nil
	}
	return fmt.Errorf("unknown source %q", s)
}

func parseIndex(s string) ([]IndexPart, error) {
	var index []IndexPart
	for _, spec := range strings.Split(s, ",") {
		p, err := parseIndexPart(spec)
		if err != nil {
			return nil, err
		}
		if len(index) > 0 && index[len(index)-1].Implied {
			return nil, fmt.Errorf("index part %s is implied and is not the last one", index[len(index)-1].Name)
		}
		index = append(index, p)
	}
	return index, nil
}

func parseIndexPart(spec string) (IndexPart, error) {
	f := strings.Split(spec, ":")
	if len(f) < 2 || f[0] == "" {
		return IndexPart{}, fmt.Errorf("index part %q is not name:kind", spec)
	}
	p := IndexPart{Name: f[0], Kind: f[1]}
	switch p.Kind {
	case kindInt, kindIPAddr, kindNetAddr, kindOctets, kindInetAddr, kindOID:
	default:
		size, isFixed := strings.CutPrefix(p.Kind, kindFixed)
		n, err := strconv.Atoi(size)
		if !isFixed || err != nil || n < 1 || n > maxOIDArcs {
			return IndexPart{}, fmt.Errorf("index part %q has an unknown kind", spec)
		}
		p.Kind, p.Fixed = kindFixed, n
	}
	for _, flag := range f[2:] {
		switch flag {
		case "implied":
			p.Implied = true
		case "ifindex":
			p.IfIndex = true
		default:
			return IndexPart{}, fmt.Errorf("index part %q has the unknown flag %q", spec, flag)
		}
	}
	if p.IfIndex && p.Kind != kindInt {
		return IndexPart{}, fmt.Errorf("index part %q is an ifindex and not an int", spec)
	}
	if p.Implied && !p.hasLength() {
		return IndexPart{}, fmt.Errorf("index part %q is implied and its kind has no length to imply", spec)
	}
	return p, nil
}

// TableFor returns the table oid is in, its column arc and its index suffix,
// which is part of oid. An OID that stops at the entry or above it is in no
// table. Where one entry is under another one, the longer entry wins.
func (t *MIBTables) TableFor(oid OID) (def *TableDef, column uint32, suffix OID, ok bool) {
	for i := range t.Tables {
		d := &t.Tables[i]
		if len(oid) > len(d.Entry) && oid.HasPrefix(d.Entry) && (def == nil || len(d.Entry) > len(def.Entry)) {
			def = d
		}
	}
	if def == nil {
		return nil, 0, nil, false
	}
	n := len(def.Entry)
	return def, oid[n], oid[n+1:], true
}

// IsScalar reports whether oid is the one instance of a listed scalar. Ending in
// .0 is not enough: many table instances do too.
func (t *MIBTables) IsScalar(oid OID) bool {
	n := len(oid) - 1
	if n < 0 || oid[n] != 0 {
		return false
	}
	_, ok := t.Scalars[oid[:n].String()]
	return ok
}
