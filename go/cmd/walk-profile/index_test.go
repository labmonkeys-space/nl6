/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

func equalParts(a, b []OID) bool {
	return slices.EqualFunc(a, b, func(x, y OID) bool { return slices.Equal(x, y) })
}

func TestDecodeEncodeRoundTrip(t *testing.T) {
	tables := loadTables(t)
	const huge = math.MaxUint32
	implied := func(kind string) *TableDef {
		return &TableDef{Name: "implied " + kind, Index: []IndexPart{
			{Name: "a", Kind: kindInt}, {Name: "b", Kind: kind, Implied: true}}}
	}
	const (
		ifTable         = ".1.3.6.1.2.1.2.2.1"
		ifStackTable    = ".1.3.6.1.2.1.31.1.2.1"
		ipAddrTable     = ".1.3.6.1.2.1.4.20.1"
		ipDefaultRouter = ".1.3.6.1.2.1.4.37.1"
		atTable         = ".1.3.6.1.2.1.3.1.1"
		ifRcvAddress    = ".1.3.6.1.2.1.31.1.4.1"
		dot1dStatic     = ".1.3.6.1.2.1.17.5.1.1"
		inetCidrRoute   = ".1.3.6.1.2.1.4.24.7.1"
	)
	cases := []struct {
		name   string
		entry  string
		def    *TableDef
		suffix OID
		want   []OID // nil: the suffix does not decode
	}{
		{name: "int", entry: ifTable, suffix: OID{5}, want: []OID{{5}}},
		{name: "int at the top of its range", entry: ifTable, suffix: OID{huge}, want: []OID{{huge}}},
		{name: "int zero", entry: ifTable, suffix: OID{0}, want: []OID{{0}}},
		{name: "two ints", entry: ifStackTable, suffix: OID{3, 7}, want: []OID{{3}, {7}}},
		{name: "ipaddr", entry: ipAddrTable, suffix: OID{10, 0, 0, 1}, want: []OID{{10, 0, 0, 1}}},
		{name: "inetaddr then ifIndex", entry: ipDefaultRouter,
			suffix: OID{1, 4, 10, 0, 0, 1, 9}, want: []OID{{1}, {10, 0, 0, 1}, {9}}},
		{name: "inetaddr of an IPv6 address", entry: ipDefaultRouter,
			suffix: OID{2, 16, 254, 128, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 9},
			want:   []OID{{2}, {254, 128, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}, {9}}},
		{name: "inetaddr of length zero", entry: ipDefaultRouter, suffix: OID{0, 0, 9}, want: []OID{{0}, {}, {9}}},
		{name: "netaddr", entry: atTable, suffix: OID{5, 1, 10, 0, 0, 1}, want: []OID{{5}, {1, 10, 0, 0, 1}}},
		{name: "octets", entry: ifRcvAddress,
			suffix: OID{5, 6, 0, 26, 43, 60, 0, 18}, want: []OID{{5}, {0, 26, 43, 60, 0, 18}}},
		{name: "octets of length zero", entry: ifRcvAddress, suffix: OID{5, 0}, want: []OID{{5}, {}}},
		{name: "fixed6 has no length", entry: dot1dStatic,
			suffix: OID{0, 26, 43, 60, 0, 255, 3}, want: []OID{{0, 26, 43, 60, 0, 255}, {3}}},
		{name: "oid between two inetaddr", entry: inetCidrRoute,
			suffix: OID{1, 4, 10, 0, 0, 0, 8, 3, 1, 3, 70000, 1, 4, 10, 0, 0, 1},
			want:   []OID{{1}, {10, 0, 0, 0}, {8}, {1, 3, 70000}, {1}, {10, 0, 0, 1}}},
		{name: "implied octets", def: implied(kindOctets), suffix: OID{4, 2, 97, 98}, want: []OID{{4}, {2, 97, 98}}},
		{name: "implied oid", def: implied(kindOID), suffix: OID{4, 1, 3, 70000}, want: []OID{{4}, {1, 3, 70000}}},

		{name: "empty suffix", entry: ifTable, suffix: OID{}},
		{name: "nil suffix", entry: ifTable},
		{name: "leftover arc after an int", entry: ifTable, suffix: OID{5, 0}},
		{name: "second int missing", entry: ifStackTable, suffix: OID{3}},
		{name: "ipaddr of three arcs", entry: ipAddrTable, suffix: OID{10, 0, 0}},
		{name: "ipaddr with a leftover arc", entry: ipAddrTable, suffix: OID{10, 0, 0, 1, 0}},
		{name: "ipaddr arc above 255", entry: ipAddrTable, suffix: OID{10, 0, 0, 256}},
		{name: "netaddr of another kind of address", entry: atTable, suffix: OID{5, 2, 10, 0, 0, 1}},
		{name: "netaddr without its kind arc", entry: atTable, suffix: OID{5, 10, 0, 0, 1}},
		{name: "netaddr arc above 255", entry: atTable, suffix: OID{5, 1, 10, 0, 256, 1}},
		{name: "fixed6 of five arcs", entry: dot1dStatic, suffix: OID{0, 26, 43, 60, 0}},
		{name: "fixed6 arc above 255", entry: dot1dStatic, suffix: OID{0, 26, 43, 60, 0, 256, 3}},
		{name: "octets without a length", entry: ifRcvAddress, suffix: OID{5}},
		{name: "octets length past the rest", entry: ifRcvAddress, suffix: OID{5, 6, 0, 26, 43, 60, 0}},
		{name: "octets length one past the rest", entry: ifRcvAddress, suffix: OID{5, 1}},
		{name: "octets length huge", entry: ifRcvAddress, suffix: OID{5, huge, 1}},
		{name: "octets with a leftover arc", entry: ifRcvAddress, suffix: OID{5, 1, 0, 26}},
		{name: "octets arc above 255", entry: ifRcvAddress, suffix: OID{5, 1, 256}},
		{name: "inetaddr arc above 255", entry: ipDefaultRouter, suffix: OID{1, 4, 10, 0, 0, 256, 9}},
		{name: "inetaddr that leaves no ifIndex", entry: ipDefaultRouter, suffix: OID{1, 4, 10, 0, 0, 1}},
		{name: "oid length huge", entry: inetCidrRoute, suffix: OID{1, 0, 8, huge, 1, 3}},
		{name: "implied octets of length zero", def: implied(kindOctets), suffix: OID{4}},
		{name: "implied octets arc above 255", def: implied(kindOctets), suffix: OID{4, 97, 256}},
		{name: "kind the decoder does not know", def: &TableDef{Index: []IndexPart{{Name: "a", Kind: "counter"}}}, suffix: OID{1}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			def := c.def
			if def == nil {
				def = tableAt(t, tables, c.entry)
			}
			parts, err := DecodeIndex(def, c.suffix)
			if c.want == nil {
				if err == nil {
					t.Fatalf("%v decodes to %v, want an error", c.suffix, parts)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !equalParts(parts, c.want) {
				t.Errorf("%v decodes to %v, want %v", c.suffix, parts, c.want)
			}
			if got := EncodeIndex(def, parts); !slices.Equal(got, c.suffix) {
				t.Errorf("%v encodes to %v, want %v", parts, got, c.suffix)
			}
		})
	}
}

// A renumbered part must not reach the walk row the suffix came from, nor the
// part next to it.
func TestDecodeIndexPartsAreCopies(t *testing.T) {
	def := tableAt(t, loadTables(t), ".1.3.6.1.2.1.31.1.2.1")
	suffix := OID{3, 7}
	parts, err := DecodeIndex(def, suffix)
	if err != nil {
		t.Fatal(err)
	}
	parts[0][0] = 1
	_ = append(parts[0], 99)
	if !slices.Equal(suffix, OID{3, 7}) || !equalParts(parts, []OID{{1}, {7}}) {
		t.Errorf("after a write to the first part, suffix is %v and parts are %v", suffix, parts)
	}
}

// allDefs is every table of the extract, and the implied kinds none of them has.
func allDefs(t *testing.T) []TableDef {
	t.Helper()
	defs := slices.Clone(loadTables(t).Tables)
	for _, kind := range []string{kindOctets, kindInetAddr, kindOID} {
		defs = append(defs, TableDef{Name: "implied " + kind, Index: []IndexPart{
			{Name: "a", Kind: kindInt}, {Name: "b", Kind: kind, Implied: true}}})
	}
	return defs
}

// randomPart draws a valid value of the part, and the arcs an agent writes for
// it. The arcs are built here and not by EncodeIndex, so that a mistake made on
// both sides of the codec still shows. A variable-size value is empty when empty
// is set and the part may be.
func randomPart(t *testing.T, rng *rand.Rand, p IndexPart, empty bool) (value, arcs OID) {
	t.Helper()
	octets := func(n int) OID {
		o := make(OID, n)
		for i := range o {
			o[i] = uint32(rng.IntN(256))
		}
		return o
	}
	size := 1 + rng.IntN(20)
	if empty && !p.Implied {
		size = 0
	}
	switch p.Kind {
	case kindInt:
		value = OID{rng.Uint32()}
	case kindIPAddr:
		value = octets(4)
	case kindNetAddr:
		value = append(OID{1}, octets(4)...)
	case kindFixed:
		value = octets(p.Fixed)
	case kindOctets, kindInetAddr:
		value = octets(size)
	case kindOID:
		value = make(OID, size)
		for i := range value {
			value[i] = rng.Uint32()
		}
	default:
		t.Fatalf("no random value for kind %q", p.Kind)
	}
	switch p.Kind {
	case kindOctets, kindInetAddr, kindOID:
		if !p.Implied {
			return value, append(OID{uint32(len(value))}, value...)
		}
	}
	return value, value
}

// Every table decodes the instances it can have into the values they were built
// from. The first draw has every variable-size part empty where that is allowed.
func TestDecodeIndexEveryTable(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for _, def := range allDefs(t) {
		for draw := range 50 {
			var want []OID
			var suffix OID
			for _, p := range def.Index {
				value, arcs := randomPart(t, rng, p, draw == 0 || rng.IntN(5) == 0)
				want = append(want, value)
				suffix = append(suffix, arcs...)
			}
			parts, err := DecodeIndex(&def, suffix)
			if err != nil {
				t.Fatal(err)
			}
			if !equalParts(parts, want) {
				t.Fatalf("%s: %v decodes to %v, want %v", def.Name, suffix, parts, want)
			}
			if got := EncodeIndex(&def, parts); !slices.Equal(got, suffix) {
				t.Fatalf("%s: %v encodes to %v, want %v", def.Name, parts, got, suffix)
			}
			if _, err := DecodeIndex(&def, suffix[:len(suffix)-1]); err == nil && !def.Index[len(def.Index)-1].Implied {
				t.Fatalf("%s: %v decodes without its last arc", def.Name, suffix)
			}
		}
	}
}

// Whatever the walk holds, a suffix fails to decode or comes back arc for arc,
// and never panics. Most of these suffixes are refused, the valid ones are in
// TestDecodeIndexEveryTable.
func TestDecodeIndexAnySuffix(t *testing.T) {
	defs := allDefs(t)
	rng := rand.New(rand.NewPCG(1, 2))
	arcs := []uint32{0, 1, 1, 2, 3, 4, 4, 6, 10, 255, 256, 70000, math.MaxInt32, math.MaxUint32}
	for i := range defs {
		def := &defs[i]
		for range 5000 {
			suffix := make(OID, rng.IntN(24))
			for j := range suffix {
				suffix[j] = arcs[rng.IntN(len(arcs))]
			}
			parts, err := DecodeIndex(def, suffix)
			if err != nil {
				continue
			}
			if len(parts) != len(def.Index) {
				t.Fatalf("%s: %v decodes to %d parts, want %d", def.Name, suffix, len(parts), len(def.Index))
			}
			if got := EncodeIndex(def, parts); !slices.Equal(got, suffix) {
				t.Fatalf("%s: %v decodes to %v, which encodes to %v", def.Name, suffix, parts, got)
			}
		}
	}
}
