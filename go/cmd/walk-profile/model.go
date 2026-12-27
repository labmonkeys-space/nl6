/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bufio"
	"bytes"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The wire type names a walk row may carry.
const (
	typeInteger   = "INTEGER"
	typeOctets    = "OCTET STRING"
	typeObjectID  = "OBJECT IDENTIFIER"
	typeIPAddress = "IpAddress"
	typeCounter32 = "Counter32"
	typeGauge32   = "Gauge32"
	typeTimeTicks = "TimeTicks"
	typeCounter64 = "Counter64"
	typeOpaque    = "Opaque"
)

// The files of a model directory.
const (
	allowFile      = "allow.json"
	provenanceFile = "provenance.json"
	walkFile       = "walk.jsonl"
)

var (
	// slugPattern is what nl6 accepts as a resource directory name.
	slugPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	hexPattern  = regexp.MustCompile(`^([0-9a-f]{2})*$`)
)

// Subtree is one part of the MIB tree the walk may carry, and why.
type Subtree struct {
	OID    string `json:"oid"`
	Reason string `json:"reason"`
}

// Allow is allow.json.
type Allow struct {
	Subtrees []Subtree `json:"subtrees"`
}

// Provenance is provenance.json: where the walk comes from and on what terms.
type Provenance struct {
	Slug                  string `json:"slug"`
	Model                 string `json:"model"`
	Software              string `json:"software"`
	Captured              string `json:"captured"`
	OwnPEN                string `json:"own_pen"`
	ToolVersion           string `json:"tool_version"`
	PublicationApprovedBy string `json:"publication_approved_by"`
	Licence               string `json:"licence"`
}

// WalkRow is one line of walk.jsonl. Validate fills oid.
type WalkRow struct {
	OID   string `json:"oid"`
	Type  string `json:"type"`
	Value string `json:"value"`
	oid   OID
}

// Model is a model directory, decoded.
type Model struct {
	Dir   string
	Allow Allow
	Walk  []WalkRow
	Prov  Provenance
}

// LoadModel reads and validates the three files of a model directory. Decoding
// is strict and every key is required, so a key that is misspelled, repeated or
// left out is an error rather than an empty value the device never sent.
func LoadModel(dir string) (*Model, error) {
	if err := refuseOtherEntries(dir); err != nil {
		return nil, err
	}
	m := &Model{Dir: dir}
	if err := readJSON(filepath.Join(dir, allowFile), &m.Allow); err != nil {
		return nil, err
	}
	if err := readJSON(filepath.Join(dir, provenanceFile), &m.Prov); err != nil {
		return nil, err
	}
	walk, err := readWalk(filepath.Join(dir, walkFile))
	if err != nil {
		return nil, err
	}
	m.Walk = walk
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return m, nil
}

// refuseOtherEntries refuses a directory that holds anything besides the three
// files, so that a raw capture is not committed next to the walk. Only .DS_Store
// is left alone: macOS writes it by itself and .gitignore keeps it out.
func refuseOtherEntries(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		switch name := e.Name(); {
		case name == allowFile, name == provenanceFile, name == walkFile, name == ".DS_Store":
		default:
			return fmt.Errorf("%s is not one of %s, %s and %s, and a model holds nothing else", name, allowFile, provenanceFile, walkFile)
		}
	}
	return nil
}

// decodeStrict decodes exactly one JSON value into v. Member names match their
// case exactly, and an unknown or repeated name, invalid UTF-8 and trailing
// data are refused.
func decodeStrict(b []byte, v any) error {
	err := json.Unmarshal(b, v, json.RejectUnknownMembers(true))
	if errors.Is(err, json.ErrUnknownName) {
		return fmt.Errorf("unknown field: %w", err)
	}
	return err
}

// decodeComplete is decodeStrict that also requires every key of v's type. The
// decoder alone leaves an absent or null member at its zero value.
func decodeComplete(b []byte, v any) error {
	if err := decodeStrict(b, v); err != nil {
		return err
	}
	var raw any
	if err := decodeStrict(b, &raw); err != nil {
		return err
	}
	return requireKeys(reflect.TypeOf(v).Elem(), raw)
}

// requireKeys checks that raw, the generic decoding of a value of type t, holds
// something other than null for every JSON key of t.
func requireKeys(t reflect.Type, raw any) error {
	if raw == nil {
		return errors.New("null in place of a value")
	}
	switch t.Kind() {
	case reflect.Slice:
		items, _ := raw.([]any)
		for _, item := range items {
			if err := requireKeys(t.Elem(), item); err != nil {
				return err
			}
		}
	case reflect.Struct:
		object, _ := raw.(map[string]any)
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if object[key] == nil {
				return fmt.Errorf("missing key %q", key)
			}
			if err := requireKeys(f.Type, object[key]); err != nil {
				return err
			}
		}
	}
	return nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := decodeComplete(b, v); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return nil
}

// readWalk decodes one row per line. A blank line is refused, so the line
// number of a row is its index plus one.
func readWalk(path string) (rows []WalkRow, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	r := bufio.NewReader(f)
	for line := 1; ; line++ {
		b, readErr := r.ReadBytes('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, readErr
		}
		if len(b) == 0 {
			return rows, nil
		}
		if len(bytes.TrimSpace(b)) == 0 {
			return nil, fmt.Errorf("walk.jsonl line %d: blank line", line)
		}
		var row WalkRow
		if err := decodeComplete(b, &row); err != nil {
			return nil, fmt.Errorf("walk.jsonl line %d: %w", line, err)
		}
		rows = append(rows, row)
	}
}

// Validate checks the model and parses the OID of every row.
func (m *Model) Validate() error {
	abs, err := filepath.Abs(m.Dir)
	if err != nil {
		return err
	}
	if err := m.Prov.checkFilled(); err != nil {
		return fmt.Errorf("provenance.json: %w", err)
	}
	if !slugPattern.MatchString(m.Prov.Slug) {
		return fmt.Errorf("provenance.json: slug %q does not match %s", m.Prov.Slug, slugPattern)
	}
	if m.Prov.Slug != filepath.Base(abs) {
		return fmt.Errorf("provenance.json: slug %q is not the directory name %q", m.Prov.Slug, filepath.Base(abs))
	}
	if err := checkPEN(m.Prov.OwnPEN); err != nil {
		return fmt.Errorf("provenance.json: %w", err)
	}
	allowed, err := m.Allow.prefixes()
	if err != nil {
		return fmt.Errorf("allow.json: %w", err)
	}
	if len(m.Walk) == 0 {
		return errors.New("walk.jsonl: no row")
	}
	for i := range m.Walk {
		row := &m.Walk[i]
		if err := row.validate(); err != nil {
			return fmt.Errorf("walk.jsonl line %d: %w", i+1, err)
		}
		if i > 0 {
			switch c := CompareOID(m.Walk[i-1].oid, row.oid); {
			case c == 0:
				return fmt.Errorf("walk.jsonl line %d: duplicate OID %s", i+1, row.OID)
			case c > 0:
				return fmt.Errorf("walk.jsonl line %d: OID %s is not sorted after %s", i+1, row.OID, m.Walk[i-1].OID)
			}
		}
		if !slices.ContainsFunc(allowed, row.oid.HasPrefix) {
			return fmt.Errorf("walk.jsonl line %d: OID %s is not covered by allow.json", i+1, row.OID)
		}
	}
	return nil
}

// checkFilled refuses a blank field. Only own_pen may be empty.
func (p Provenance) checkFilled() error {
	for _, f := range []struct{ key, value string }{
		{"slug", p.Slug},
		{"model", p.Model},
		{"software", p.Software},
		{"captured", p.Captured},
		{"tool_version", p.ToolVersion},
		{"publication_approved_by", p.PublicationApprovedBy},
		{"licence", p.Licence},
	} {
		if strings.TrimSpace(f.value) == "" {
			return fmt.Errorf("%s is empty", f.key)
		}
	}
	return nil
}

// checkPEN accepts an empty own_pen, for a device that serves no enterprise
// arc, or a number in the one spelling an OID arc has. Any other text would
// match no arc, and the device's own vendor rows would count as foreign.
func checkPEN(s string) error {
	if s == "" {
		return nil
	}
	if s == "0" || !isCanonicalUint(s, 32) {
		return fmt.Errorf("own_pen %q: want empty or a number from 1 to 4294967295", s)
	}
	return nil
}

func (a Allow) prefixes() ([]OID, error) {
	out := make([]OID, 0, len(a.Subtrees))
	for _, s := range a.Subtrees {
		o, err := parseCanonicalOID(s.OID)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(s.Reason) == "" {
			return nil, fmt.Errorf("subtree %s has no reason", s.OID)
		}
		out = append(out, o)
	}
	return out, nil
}

// parseCanonicalOID accepts only the spelling OID.String writes, so that one
// object has one spelling.
func parseCanonicalOID(s string) (OID, error) {
	o, err := ParseOID(s)
	if err != nil {
		return nil, err
	}
	if o.String() != s {
		return nil, fmt.Errorf("OID %q is not in canonical spelling %q", s, o.String())
	}
	return o, nil
}

func (r *WalkRow) validate() error {
	o, err := parseCanonicalOID(r.OID)
	if err != nil {
		return err
	}
	r.oid = o
	return checkValue(r.Type, r.Value)
}

// isCanonicalUint reports whether s is an unsigned number of that many bits in
// its one spelling: no sign, no leading zero.
func isCanonicalUint(s string, bits int) bool {
	v, err := strconv.ParseUint(s, 10, bits)
	return err == nil && strconv.FormatUint(v, 10) == s
}

func checkValue(typ, value string) error {
	bad := func(want string) error {
		return fmt.Errorf("%s value %q: want %s", typ, value, want)
	}
	switch typ {
	case typeInteger:
		if v, err := strconv.ParseInt(value, 10, 32); err != nil || strconv.FormatInt(v, 10) != value {
			return bad("a signed 32-bit decimal in canonical spelling")
		}
	case typeCounter32, typeGauge32, typeTimeTicks:
		if !isCanonicalUint(value, 32) {
			return bad("an unsigned 32-bit decimal in canonical spelling")
		}
	case typeCounter64:
		if !isCanonicalUint(value, 64) {
			return bad("an unsigned 64-bit decimal in canonical spelling")
		}
	case typeOctets, typeOpaque:
		if !hexPattern.MatchString(value) {
			return bad("lower-case hex of even length")
		}
	case typeObjectID:
		// A value is spelled like a key, so one object has one spelling.
		if _, err := parseCanonicalOID(value); err != nil {
			return fmt.Errorf("%s value: %w", typ, err)
		}
	case typeIPAddress:
		// ParseAddr refuses a leading zero in an octet, as nl6's encoder does.
		if a, err := netip.ParseAddr(value); err != nil || !a.Is4() {
			return bad("a dotted IPv4 address")
		}
	default:
		return fmt.Errorf("unknown type %q", typ)
	}
	return nil
}
