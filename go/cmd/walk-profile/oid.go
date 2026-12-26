/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// maxOIDArcs is the SMI limit on the length of an object identifier.
const maxOIDArcs = 128

// OID is an object identifier as its arcs.
type OID []uint32

// ParseOID reads a dotted OID, with or without the leading dot. It refuses what
// nl6's loader refuses in a key, which is what its encoder cannot put on the
// wire: fewer than two arcs, an arc past 32 bits, and a first pair of arcs that
// does not fit the shared first sub-identifier. It also refuses signed arcs and
// more than 128 arcs.
func ParseOID(s string) (OID, error) {
	parts := strings.Split(strings.TrimPrefix(s, "."), ".")
	if len(parts) < 2 {
		return nil, fmt.Errorf("OID %q: needs at least two arcs", s)
	}
	if len(parts) > maxOIDArcs {
		return nil, fmt.Errorf("OID %q: more than %d arcs", s, maxOIDArcs)
	}
	o := make(OID, len(parts))
	for i, p := range parts {
		// ParseUint takes plain decimal digits only: no sign, no space, not empty.
		v, err := strconv.ParseUint(p, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("OID %q: arc %q is not a number from 0 to 4294967295", s, p)
		}
		o[i] = uint32(v)
	}
	if err := checkArcPair(o[0], o[1]); err != nil {
		return nil, fmt.Errorf("OID %q: %w", s, err)
	}
	return o, nil
}

// checkArcPair applies the X.690 rule that the first two arcs share one
// sub-identifier, 40*first+second, which must itself fit 32 bits.
func checkArcPair(first, second uint32) error {
	switch {
	case first > 2:
		return errors.New("the first arc is above 2")
	case first < 2 && second > 39:
		return errors.New("the second arc is above 39 under a first arc of 0 or 1")
	case uint64(first)*40+uint64(second) > 1<<32-1:
		return errors.New("the first two arcs do not fit one sub-identifier")
	}
	return nil
}

// String writes the OID with its leading dot, the form nl6's resources use.
func (o OID) String() string {
	var b strings.Builder
	for _, a := range o {
		b.WriteByte('.')
		b.WriteString(strconv.FormatUint(uint64(a), 10))
	}
	return b.String()
}

// CompareOID orders two OIDs arc by arc as numbers, a prefix first.
func CompareOID(a, b OID) int {
	return cmp.Compare(slices.Compare(a, b), 0)
}

// HasPrefix reports whether p is o or an ancestor of o.
func (o OID) HasPrefix(p OID) bool {
	return len(o) >= len(p) && slices.Equal(o[:len(p)], p)
}
