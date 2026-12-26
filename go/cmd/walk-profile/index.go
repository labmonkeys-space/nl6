/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

// netAddrInternet is the arc in front of the address in a kindNetAddr part. RFC
// 1212 section 4.1.6 puts the kind of address there, and 1 is an IpAddress.
const netAddrInternet = 1

// hasLength reports whether the kind is of variable size, and so has a length
// arc in front of it unless it is implied.
func (p IndexPart) hasLength() bool {
	return p.Kind == kindOctets || p.Kind == kindInetAddr || p.Kind == kindOID
}

// DecodeIndex splits an instance into the parts of the table's INDEX, by the
// rules of RFC 2578 section 7.7. A part holds the arcs of its value: the length
// arc of a variable-size part is left out, and the leading 1 of a netaddr is
// kept. The parts are copies, so a caller may renumber one in place.
//
// It refuses what no agent can mean: a suffix that is too short or too long, an
// arc above 255 in an address or a string, a netaddr of another kind than
// an IpAddress, and an implied part with no arc. Every suffix it accepts comes back
// unchanged from EncodeIndex.
func DecodeIndex(def *TableDef, suffix OID) ([]OID, error) {
	parts := make([]OID, 0, len(def.Index))
	rest := suffix
	for _, p := range def.Index {
		n, err := p.arcs(rest)
		if err != nil {
			return nil, fmt.Errorf("%s instance %s: %s: %w", def.Name, suffix, p.Name, err)
		}
		if p.hasLength() && !p.Implied {
			rest = rest[1:]
		}
		value := slices.Clone(rest[:n])
		if err := p.check(value); err != nil {
			return nil, fmt.Errorf("%s instance %s: %s: %w", def.Name, suffix, p.Name, err)
		}
		parts = append(parts, value)
		rest = rest[n:]
	}
	if len(rest) > 0 {
		return nil, fmt.Errorf("%s instance %s: %d arcs left after the index", def.Name, suffix, len(rest))
	}
	return parts, nil
}

// EncodeIndex is the inverse of DecodeIndex. It takes one part per index part.
func EncodeIndex(def *TableDef, parts []OID) OID {
	var suffix OID
	for i, p := range def.Index {
		if p.hasLength() && !p.Implied {
			suffix = append(suffix, uint32(len(parts[i])))
		}
		suffix = append(suffix, parts[i]...)
	}
	return suffix
}

// arcs returns how many arcs the value of the part takes at the start of rest,
// without its length arc, once it has checked that rest holds them.
func (p IndexPart) arcs(rest OID) (int, error) {
	var n int
	switch {
	case p.Implied:
		if len(rest) == 0 {
			return 0, errors.New("an implied part cannot be empty")
		}
		return len(rest), nil
	case p.hasLength():
		if len(rest) == 0 {
			return 0, errors.New("the length is missing")
		}
		// Bounded first, so that no length can wrap where int has 32 bits.
		length := rest[0]
		if length > math.MaxInt32 || int(length) > len(rest)-1 {
			return 0, fmt.Errorf("length %d and only %d arcs left", length, len(rest)-1)
		}
		return int(length), nil
	case p.Kind == kindInt:
		n = 1
	case p.Kind == kindIPAddr:
		n = 4
	case p.Kind == kindNetAddr:
		n = 5
	case p.Kind == kindFixed:
		n = p.Fixed
	default:
		return 0, fmt.Errorf("unknown kind %q", p.Kind)
	}
	if len(rest) < n {
		return 0, fmt.Errorf("needs %d arcs and has %d", n, len(rest))
	}
	return n, nil
}

// check refuses a value whose arcs are not those of its kind. An integer and an
// OBJECT IDENTIFIER take any arc, every other kind is made of octets.
func (p IndexPart) check(value OID) error {
	if p.Kind == kindInt || p.Kind == kindOID {
		return nil
	}
	if p.Kind == kindNetAddr && value[0] != netAddrInternet {
		return fmt.Errorf("address kind %d is not %d, an IpAddress", value[0], netAddrInternet)
	}
	for _, a := range value {
		if a > 255 {
			return fmt.Errorf("arc %d is not an octet", a)
		}
	}
	return nil
}
