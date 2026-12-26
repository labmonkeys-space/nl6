/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// The reasons a row is dropped for what it is or what it holds.
const (
	ReasonLiveObject       = "served live by nl6"
	ReasonLLDP             = "LLDP subtree, served by the topology"
	ReasonSNMPFramework    = "SNMP framework group"
	ReasonForeignArc       = "foreign enterprise arc"
	ReasonMetricOID        = "served by the metric engine"
	ReasonSentinel         = "value spelled like an SNMP exception"
	ReasonBinaryOctets     = "OCTET STRING is not valid UTF-8"
	ReasonTypeMismatch     = "nl6 would send another type"
	ReasonDeclaredFallback = "value falls back to OCTET STRING on a typed leaf"
)

const (
	enterprisesArc = ".1.3.6.1.4.1"
	// snmpFrameworkArc is snmpFrameworkMIB, which holds snmpEngineID.
	snmpFrameworkArc = ".1.3.6.1.6.3.10"
)

// Dropped is a walk row the profile does not serve, and why.
type Dropped struct {
	OID    string
	Reason string
}

// Row is one entry of the snmp array of a resource part.
type Row struct {
	OID      string `json:"oid"`
	Response string `json:"response"`
}

// Result is a rendered walk. Every row of the walk is in Rows or in Dropped,
// and Notes are what a reader of the profile should know beyond them.
type Result struct {
	Rows    []Row
	Dropped []Dropped
	Notes   []string
}

// Render turns the walk of a model into the rows nl6 serves, and lists each row
// it leaves out under the OID the walk gave it.
func Render(m *Model, r *Rules, t *MIBTables) (*Result, error) {
	slug, ownPEN := m.Prov.Slug, m.Prov.OwnPEN

	// An interface whose ifDescr nl6 cannot serve is left out before the others
	// are numbered. With a number, it would answer counters and no ifDescr.
	leftOut := map[string]string{}
	var numbered []WalkRow
	for _, row := range m.Walk {
		if isInterfaceDescr(row) {
			if _, reason := filterValue(row, slug, ownPEN, r); reason != "" {
				leftOut[row.OID] = reason
				continue
			}
		}
		numbered = append(numbered, row)
	}
	interfaces, overflow := buildIfMap(numbered, r.MaxResourceIfIndex)
	for _, d := range overflow {
		leftOut[d.OID] = d.Reason
	}

	res := &Result{Rows: hcKeys(interfaces)}
	var kept []WalkRow
	for _, row := range m.Walk {
		reason := cmp.Or(leftOut[row.OID], filterName(row, ownPEN, r))
		var served WalkRow
		if reason == "" {
			served, reason = rewriteRow(row, interfaces, t, r)
		}
		var out Row
		if reason == "" {
			out, reason = filterValue(served, slug, ownPEN, r)
		}
		if reason != "" {
			res.Dropped = append(res.Dropped, Dropped{OID: row.OID, Reason: reason})
			continue
		}
		res.Rows = append(res.Rows, out)
		kept = append(kept, served)
	}

	if err := sortByOID(res.Rows, func(row Row) string { return row.OID }); err != nil {
		return nil, err
	}
	for i := 1; i < len(res.Rows); i++ {
		if res.Rows[i].OID == res.Rows[i-1].OID {
			return nil, fmt.Errorf("duplicate output OID %s", res.Rows[i].OID)
		}
	}
	if err := sortByOID(res.Dropped, func(d Dropped) string { return d.OID }); err != nil {
		return nil, err
	}

	for _, d := range res.Dropped {
		if _, ok := leftOut[d.OID]; ok {
			ifIndex := strings.TrimPrefix(d.OID, ifDescrColumn+".")
			res.Notes = append(res.Notes, fmt.Sprintf("interface %s of the walk is left out: %s", ifIndex, d.Reason))
		}
	}
	res.Notes = append(res.Notes, stackNameNotes(res.Rows)...)
	if note := ifNumberNote(res.Rows, interfaces); note != "" {
		res.Notes = append(res.Notes, note)
	}
	res.Notes = append(res.Notes, forcedOperNotes(res.Rows)...)
	res.Notes = append(res.Notes, unrenumberedNotes(kept, t)...)
	if note := engineColumnsNote(m.Walk, interfaces, r); note != "" {
		res.Notes = append(res.Notes, note)
	}
	if note := uptimeNote(res.Rows); note != "" {
		res.Notes = append(res.Notes, note)
	}
	return res, nil
}

// sortByOID sorts items by the number of each arc.
func sortByOID[T any](items []T, oidOf func(T) string) error {
	type keyed struct {
		oid  OID
		item T
	}
	sorted := make([]keyed, len(items))
	for i, item := range items {
		oid, err := ParseOID(oidOf(item))
		if err != nil {
			return err
		}
		sorted[i] = keyed{oid, item}
	}
	slices.SortFunc(sorted, func(a, b keyed) int { return CompareOID(a.oid, b.oid) })
	for i, k := range sorted {
		items[i] = k.item
	}
	return nil
}

// filterName returns the reason to drop a row on its OID alone, or "".
func filterName(row WalkRow, ownPEN string, r *Rules) string {
	switch {
	case slices.Contains(r.LiveSystemOIDs, row.OID):
		return ReasonLiveObject
	case inSubtree(row.OID, r.LLDPRoot):
		return ReasonLLDP
	case inSubtree(row.OID, snmpFrameworkArc):
		return ReasonSNMPFramework
	case isForeignArc(row.OID, ownPEN):
		return ReasonForeignArc
	}
	return ""
}

// filterValue turns a row into its output entry, or returns the reason to drop
// it. The row is already renumbered: nl6 looks up and types the OID it serves.
func filterValue(row WalkRow, slug, ownPEN string, r *Rules) (Row, string) {
	if slices.Contains(r.VendorOIDs[slug], row.OID) {
		return Row{}, ReasonMetricOID
	}
	if row.Type == typeObjectID && isForeignArc(row.Value, ownPEN) {
		return Row{}, ReasonForeignArc
	}
	response := row.Value
	if row.Type == typeOctets {
		text, ok := octetsToResponse(row.Value)
		if !ok {
			return Row{}, ReasonBinaryOctets
		}
		response = text
	}
	if slices.Contains(r.Sentinels, response) {
		return Row{}, ReasonSentinel
	}
	declared, emitted := r.DeclaredTag(row.oid), r.EmittedTag(row.oid, response)
	if declared != "" && emitted != declared {
		return Row{}, ReasonDeclaredFallback
	}
	if emitted != row.Type {
		return Row{}, ReasonTypeMismatch
	}
	return Row{OID: row.OID, Response: response}, ""
}

// inSubtree reports whether oid is root or under it. Both are in canonical
// spelling.
func inSubtree(oid, root string) bool {
	return strings.HasPrefix(oid+".", root+".")
}

// isForeignArc reports whether oid is under the enterprise arc of a vendor
// other than ownPEN. With an empty ownPEN every enterprise arc is foreign.
func isForeignArc(oid, ownPEN string) bool {
	rest, ok := strings.CutPrefix(oid, enterprisesArc+".")
	pen, _, _ := strings.Cut(rest, ".")
	return ok && pen != ownPEN
}
