/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// The reasons a row is dropped for its instance or an interface it names.
const (
	ReasonIfIndexOverflow = "beyond maxResourceIfIndex after renumbering"
	ReasonUnknownObject   = "object unknown to the MIB extract"
	ReasonBadInstance     = "instance does not decode through the table's INDEX"
	ReasonUnknownIfIndex  = "references an ifIndex outside the interface set"
	ReasonNotIfIndex      = "value is not an ifIndex"
	ReasonNotAState       = "value is not a state of the column"
	ReasonCyclerOwned     = "column owned by the interface engine"
)

const (
	ifNumberInstance    = ".1.3.6.1.2.1.2.1.0"
	ifEntryOID          = ".1.3.6.1.2.1.2.2.1"
	ifDescrColumn       = ifEntryOID + ".2"
	ifAdminStatusColumn = ifEntryOID + ".7"
	ifOperStatusColumn  = ifEntryOID + ".8"
	ifXEntryOID         = ".1.3.6.1.2.1.31.1.1.1"
	ifNameColumn        = ifXEntryOID + ".1"
	ifHCInOctetsColumn  = ifXEntryOID + ".6"
	ifStackStatusColumn = ".1.3.6.1.2.1.31.1.2.1.3"
)

// ifStackActive is the RowStatus of a row in use.
const ifStackActive = "1"

// The values ifAdminStatus and ifOperStatus share, and that ifAdminStatus
// forces on ifOperStatus.
const (
	ifStatusDown    = "2"
	ifStatusTesting = "3"
)

// The last values of ifAdminStatus, testing, and of ifOperStatus,
// lowerLayerDown. The first one is up(1) for both.
const (
	maxAdminStatus = 3
	maxOperStatus  = 7
)

// hrSystemUptimeInstance is the row that makes nl6 serve the object. nl6 never
// answers its value.
const hrSystemUptimeInstance = ".1.3.6.1.2.1.25.1.1.0"

// The lengths of an InetAddress with a zone index: an IPv4 or an IPv6 address
// and four octets.
const (
	ipv4ZoneOctets = 8
	ipv6ZoneOctets = 20
)

// ifMap is the interface set: the ifIndex of each interface in the walk, and
// its number in the profile.
type ifMap struct {
	old2new map[uint32]uint32
}

// buildIfMap numbers the interfaces that have an ifDescr row from 1, in ifIndex
// order. nl6 ignores an ifIndex above limit, so the interfaces numbered past it
// are left out of the set and their ifDescr rows returned as dropped.
func buildIfMap(rows []WalkRow, limit int) (ifMap, []Dropped) {
	var descr []WalkRow
	for _, row := range rows {
		if isInterfaceDescr(row) {
			descr = append(descr, row)
		}
	}
	slices.SortFunc(descr, func(a, b WalkRow) int { return CompareOID(a.oid, b.oid) })

	m := ifMap{old2new: map[uint32]uint32{}}
	var dropped []Dropped
	for i, row := range descr {
		if i >= limit {
			dropped = append(dropped, Dropped{OID: row.OID, Reason: ReasonIfIndexOverflow})
			continue
		}
		m.old2new[row.oid[len(row.oid)-1]] = uint32(i + 1)
	}
	return m, dropped
}

// isInterfaceDescr reports whether row is the ifDescr of an interface. No
// interface has ifIndex 0.
func isInterfaceDescr(row WalkRow) bool {
	n := len(row.oid) - 1
	return row.oid[n] != 0 && row.oid[:n].String() == ifDescrColumn
}

// lookup returns the new number of an ifIndex. Zero means no interface and
// stays zero.
func (m ifMap) lookup(ifIndex uint32) (uint32, bool) {
	if ifIndex == 0 {
		return 0, true
	}
	n, ok := m.old2new[ifIndex]
	return n, ok
}

// rewriteRow renumbers every ifIndex a row holds, in its OID and in its value,
// or returns the reason to drop the row. It drops a row whose index it cannot
// read, since an ifIndex in there would keep its old number.
func rewriteRow(row WalkRow, m ifMap, t *MIBTables, r *Rules) (WalkRow, string) {
	column := ""
	if !t.IsScalar(row.oid) {
		def, _, suffix, ok := t.TableFor(row.oid)
		if !ok {
			return WalkRow{}, ReasonUnknownObject
		}
		column = row.oid[:len(row.oid)-len(suffix)].String()
		if slices.Contains(r.CyclerColumns, column) && !slices.Contains(r.StateSeedColumns, column) {
			return WalkRow{}, ReasonCyclerOwned
		}
		oid, reason := m.renumber(row.oid, def, suffix)
		if reason != "" {
			return WalkRow{}, reason
		}
		if !isState(column, row) {
			return WalkRow{}, ReasonNotAState
		}
		row.OID, row.oid = oid.String(), oid
	}
	value, reason := m.rewriteValue(row, column, t)
	if reason != "" {
		return WalkRow{}, reason
	}
	row.Value = value
	return row, ""
}

// isState reports whether a row of ifAdminStatus or ifOperStatus holds a state of
// its column. nl6 seeds an interface from these rows, and takes a number out of
// range or a text for up(1). It is true for every other column.
func isState(column string, row WalkRow) bool {
	last := 0
	switch column {
	case ifAdminStatusColumn:
		last = maxAdminStatus
	case ifOperStatusColumn:
		last = maxOperStatus
	default:
		return true
	}
	v, err := strconv.Atoi(row.Value)
	return row.Type == typeInteger && err == nil && v >= 1 && v <= last
}

// rewriteValue returns the value of a row with its ifIndex renumbered, where
// column holds one or the value points at a table row. A pointer to anything
// else names no interface the extract knows of and is kept.
func (m ifMap) rewriteValue(row WalkRow, column string, t *MIBTables) (value, reason string) {
	if _, ok := t.IfIndexColumns[column]; ok {
		return m.renumberValue(row)
	}
	if row.Type != typeObjectID {
		return row.Value, ""
	}
	// Validate has parsed the value once, so this does not fail on a loaded row.
	target, err := ParseOID(row.Value)
	if err != nil {
		return "", ReasonBadInstance
	}
	def, _, suffix, ok := t.TableFor(target)
	if !ok || len(suffix) == 0 {
		return row.Value, ""
	}
	target, reason = m.renumber(target, def, suffix)
	if reason != "" {
		return "", reason
	}
	return target.String(), ""
}

// renumberValue returns the new number of the ifIndex a row has as its value.
// Octets are refused by type, because their hex can read as a number.
func (m ifMap) renumberValue(row WalkRow) (value, reason string) {
	v, err := strconv.ParseUint(row.Value, 10, 32)
	if err != nil || row.Type == typeOctets || row.Type == typeOpaque {
		return "", ReasonNotIfIndex
	}
	n, ok := m.lookup(uint32(v))
	if !ok {
		return "", ReasonUnknownIfIndex
	}
	return strconv.FormatUint(uint64(n), 10), ""
}

// renumber returns oid, an instance in the table def, with the ifIndexes of its
// index suffix renumbered.
func (m ifMap) renumber(oid OID, def *TableDef, suffix OID) (OID, string) {
	parts, err := DecodeIndex(def, suffix)
	if err != nil {
		return nil, ReasonBadInstance
	}
	entry := def.Entry.String()
	isInterface := entry == ifEntryOID || entry == ifXEntryOID
	for i, p := range def.Index {
		if !p.IfIndex {
			continue
		}
		n, ok := m.lookup(parts[i][0])
		if !ok || n == 0 && isInterface {
			return nil, ReasonUnknownIfIndex
		}
		parts[i][0] = n
	}
	return slices.Concat(oid[:len(oid)-len(suffix)], EncodeIndex(def, parts)), ""
}

// hcKeys returns one ifHCInOctets row per interface. nl6 takes its interface set
// from these keys and never serves their value.
func hcKeys(m ifMap) []Row {
	rows := make([]Row, 0, len(m.old2new))
	for i := range len(m.old2new) {
		rows = append(rows, Row{OID: ifHCInOctetsColumn + "." + strconv.Itoa(i+1), Response: "0"})
	}
	return rows
}

// stackNameNotes returns a note for each active ifStackTable row whose higher
// layer is not named <parent>.<n> after its lower layer in ifDescr. nl6 looks for
// a subinterface's parent there before it reads the stack, and never in ifName.
func stackNameNotes(rows []Row) []string {
	descr, name := map[string]string{}, map[string]string{}
	for _, row := range rows {
		if n, ok := strings.CutPrefix(row.OID, ifDescrColumn+"."); ok {
			descr[n] = row.Response
		}
		if n, ok := strings.CutPrefix(row.OID, ifNameColumn+"."); ok {
			name[n] = row.Response
		}
	}
	var notes []string
	for _, row := range rows {
		index, ok := strings.CutPrefix(row.OID, ifStackStatusColumn+".")
		if !ok || row.Response != ifStackActive {
			continue
		}
		higher, lower, _ := strings.Cut(index, ".")
		if higher == "0" || lower == "0" || isSubinterfaceName(descr[higher], descr[lower]) {
			continue
		}
		// The ifName is shown for an ifDescr that is empty, which nl6 can serve.
		notes = append(notes, fmt.Sprintf("ifStackTable puts ifIndex %s of the profile (%q) over ifIndex %s (%q), and the name is not <parent>.<n>",
			higher, cmp.Or(descr[higher], name[higher]), lower, cmp.Or(descr[lower], name[lower])))
	}
	return notes
}

// isSubinterfaceName reports whether name is parent, a dot and a unit number in
// canonical spelling, which is how nl6 reads a subinterface.
func isSubinterfaceName(name, parent string) bool {
	unit, ok := strings.CutPrefix(name, parent+".")
	return ok && parent != "" && isCanonicalUint(unit, 32)
}

// ifNumberNote returns a note when the profile serves an ifNumber.0 that is not
// the size of the interface set, or "".
func ifNumberNote(rows []Row, m ifMap) string {
	i := slices.IndexFunc(rows, func(row Row) bool { return row.OID == ifNumberInstance })
	if i < 0 || rows[i].Response == strconv.Itoa(len(m.old2new)) {
		return ""
	}
	return fmt.Sprintf("ifNumber.0 is %q and the profile has %d interfaces", rows[i].Response, len(m.old2new))
}

// engineColumnsNote returns a note that lists the engine columns the walk has no
// row on for some interfaces of the set, or "". nl6 answers each of those columns
// for every interface. A row of the walk counts whether it was kept or dropped.
func engineColumnsNote(walk []WalkRow, m ifMap, r *Rules) string {
	sent := make(map[string]bool, len(walk))
	for _, row := range walk {
		sent[row.OID] = true
	}
	var columns []string
	for _, column := range r.CyclerColumns {
		lacking := 0
		for ifIndex := range m.old2new {
			if !sent[column+"."+strconv.FormatUint(uint64(ifIndex), 10)] {
				lacking++
			}
		}
		switch lacking {
		case 0:
		case 1:
			columns = append(columns, column+" (1 interface)")
		default:
			columns = append(columns, fmt.Sprintf("%s (%d interfaces)", column, lacking))
		}
	}
	if len(columns) == 0 {
		return ""
	}
	return "nl6 answers interface columns of its own where the walk has no row: " + strings.Join(columns, ", ")
}

// uptimeNote returns a note when the profile serves hrSystemUptime.0, or "".
func uptimeNote(rows []Row) string {
	i := slices.IndexFunc(rows, func(row Row) bool { return row.OID == hrSystemUptimeInstance })
	if i < 0 {
		return ""
	}
	return fmt.Sprintf("hrSystemUptime.0 is %q and nl6 answers the uptime of the simulated device", rows[i].Response)
}

// forcedOperNotes returns a note for each interface whose ifOperStatus nl6 does
// not answer as captured: ifAdminStatus down or testing forces the same value on
// it.
func forcedOperNotes(rows []Row) []string {
	admin := map[string]string{}
	for _, row := range rows {
		if n, ok := strings.CutPrefix(row.OID, ifAdminStatusColumn+"."); ok {
			admin[n] = row.Response
		}
	}
	var notes []string
	for _, row := range rows {
		n, ok := strings.CutPrefix(row.OID, ifOperStatusColumn+".")
		forced := admin[n]
		if !ok || forced != ifStatusDown && forced != ifStatusTesting || row.Response == forced {
			continue
		}
		notes = append(notes, fmt.Sprintf("ifOperStatus.%s of the profile is %q and nl6 answers %q, because ifAdminStatus.%s is %q",
			n, row.Response, forced, n, forced))
	}
	return notes
}

// unrenumberedNotes returns one note per kind of index part that can hold an
// ifIndex the MIB does not name as one, for the rows that have such a part in
// their OID or in the row they point at. rewriteRow keeps the number in it.
func unrenumberedNotes(rows []WalkRow, t *MIBTables) []string {
	var policies, zones partCount
	for _, row := range rows {
		policy, zone := t.unrenumberedParts(row.oid)
		if row.Type == typeObjectID {
			// Validate has parsed the value. No OID is in no table.
			target, _ := ParseOID(row.Value)
			p, z := t.unrenumberedParts(target)
			policy, zone = policy || p, zone || z
		}
		if policy {
			policies.add(row.oid)
		}
		if zone {
			zones.add(row.oid)
		}
	}
	return slices.Concat(
		policies.note("an OBJECT IDENTIFIER index part"),
		zones.note("the zone of an address in an index"))
}

// unrenumberedParts reports whether the index of oid has an OBJECT IDENTIFIER
// part that holds a number, which leaves out the null .0.0, and whether it has
// an address with a zone.
func (t *MIBTables) unrenumberedParts(oid OID) (policy, zone bool) {
	def, _, suffix, ok := t.TableFor(oid)
	if !ok {
		return false, false
	}
	// A pointer to a whole column has no index to decode.
	parts, err := DecodeIndex(def, suffix)
	if err != nil {
		return false, false
	}
	for i, p := range def.Index {
		switch n := len(parts[i]); p.Kind {
		case kindOID:
			policy = policy || n > 0 && !slices.Equal(parts[i], OID{0, 0})
		case kindInetAddr:
			zone = zone || n == ipv4ZoneOctets || n == ipv6ZoneOctets
		}
	}
	return policy, zone
}

// partCount counts rows and keeps the lowest OID among them.
type partCount struct {
	rows  int
	first OID
}

func (c *partCount) add(oid OID) {
	if c.rows == 0 || CompareOID(oid, c.first) < 0 {
		c.first = oid
	}
	c.rows++
}

func (c *partCount) note(part string) []string {
	if c.rows == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%s is not renumbered and may hold an old ifIndex (rows: %d, first of the profile: %s)", part, c.rows, c.first)}
}
