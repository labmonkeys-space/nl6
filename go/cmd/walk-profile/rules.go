/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	_ "embed"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// rulesJSON is a snapshot of nl6's own tables. A test in go/nl6 fails when it
// falls behind them; `make gen-walk-profile-rules` writes it again.
//
//go:embed nl6rules.json
var rulesJSON []byte

// TypeEntry is the wire type nl6 declares for an OID prefix.
type TypeEntry struct {
	Prefix string `json:"prefix"`
	Tag    string `json:"tag"`
}

// TagVector is the type nl6's encoder answers for one value at one OID. The
// vectors hold EmittedTag to the encoder.
type TagVector struct {
	OID   string `json:"oid"`
	Value string `json:"value"`
	Tag   string `json:"tag"`
}

// Rules is what nl6 decides about an OID, as far as rendering needs it.
type Rules struct {
	TypeTable          []TypeEntry         `json:"type_table"`
	CyclerColumns      []string            `json:"cycler_columns"`
	StateSeedColumns   []string            `json:"state_seed_columns"`
	VendorOIDs         map[string][]string `json:"vendor_oids"`
	LiveSystemOIDs     []string            `json:"live_system_oids"`
	LLDPRoot           string              `json:"lldp_root"`
	MaxResourceIfIndex int                 `json:"max_resource_ifindex"`
	Sentinels          []string            `json:"sentinels"`
	TagVectors         []TagVector         `json:"tag_vectors"`
}

// LoadRules decodes the embedded snapshot.
func LoadRules() (*Rules, error) {
	var r Rules
	if err := decodeStrict(rulesJSON, &r); err != nil {
		return nil, fmt.Errorf("nl6rules.json: %w", err)
	}
	return &r, nil
}

// DeclaredTag is the type nl6 declares for oid, or "" when no prefix covers it.
func (r *Rules) DeclaredTag(oid OID) string {
	s := oid.String()
	for _, e := range r.TypeTable {
		if s == e.Prefix || strings.HasPrefix(s, e.Prefix+".") {
			return e.Tag
		}
	}
	return ""
}

// EmittedTag is the type nl6 puts on the wire for value at oid. It mirrors
// encodeTypedValueAtTag in go/nl6: a value the declared type cannot carry goes
// out as OCTET STRING, and an undeclared value is INTEGER when it reads as one.
// The sentinel values are not data and are not judged here.
func (r *Rules) EmittedTag(oid OID, value string) string {
	switch tag := r.DeclaredTag(oid); tag {
	case typeOctets, typeObjectID:
		return tag
	case typeIPAddress:
		if net.ParseIP(value).To4() != nil {
			return tag
		}
	case typeCounter32, typeGauge32, typeTimeTicks:
		if _, err := strconv.ParseUint(value, 10, 32); err == nil {
			return tag
		}
		// nl6 sends a negative 32-bit number wrapped, at the declared type.
		if _, err := strconv.ParseInt(value, 10, 32); err == nil {
			return tag
		}
	case typeCounter64:
		if _, err := strconv.ParseUint(value, 10, 64); err == nil {
			return tag
		}
	default:
		if _, err := strconv.Atoi(value); err == nil {
			return typeInteger
		}
	}
	return typeOctets
}
