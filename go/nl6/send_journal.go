/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"sync"
	"sync/atomic"
	"time"
)

// sendJournalCapacity is the number of rows the journal keeps. Older rows
// are dropped first.
const sendJournalCapacity = 100_000

// JournalInterface is one interface named by a send.
type JournalInterface struct {
	IfIndex     int    `json:"if_index"`
	IfName      string `json:"if_name"`
	AdminStatus string `json:"admin_status,omitempty"` // IF-MIB name: up, down, testing
	OperStatus  string `json:"oper_status,omitempty"`  // IF-MIB name: up, down, ..., lowerLayerDown
}

// JournalID carries the identity fields of one send. Fields that do not
// apply to the row's protocol are omitted.
type JournalID struct {
	Entry          string             `json:"entry,omitempty"`           // trap, syslog: catalog entry name
	TrapOID        string             `json:"trap_oid,omitempty"`        // trap
	AppName        string             `json:"app_name,omitempty"`        // syslog
	MsgID          string             `json:"msgid,omitempty"`           // syslog
	Facility       *int               `json:"facility,omitempty"`        // syslog
	Severity       *int               `json:"severity,omitempty"`        // syslog
	SubscriptionID *uint32            `json:"subscription_id,omitempty"` // yang-push
	Kind           string             `json:"kind,omitempty"`            // yang-push
	MessageID      *uint32            `json:"message_id,omitempty"`      // yang-push
	Interfaces     []JournalInterface `json:"interfaces,omitempty"`
}

// JournalRow is the record of one send.
type JournalRow struct {
	Seq       uint64    `json:"seq"`    // set by Record
	Time      string    `json:"time"`   // RFC 3339, milliseconds, UTC; set by Record
	Device    string    `json:"device"` // device IPv4
	SysName   string    `json:"sys_name"`
	Protocol  string    `json:"protocol"`  // journalProtoTrap | journalProtoSyslog | journalProtoYangPush
	Collector string    `json:"collector"` // host:port
	Cause     string    `json:"cause"`     // journalCause* constants
	Outcome   string    `json:"outcome"`   // journalSent | journalSendFailed
	ID        JournalID `json:"id"`
}

// JournalHeader describes the journal state alongside a read of its rows.
type JournalHeader struct {
	Recording   bool   `json:"recording"`
	StartedAt   string `json:"started_at,omitempty"` // RFC 3339, milliseconds, UTC, of the last Start
	StartSeq    uint64 `json:"start_seq"`            // seq the first row of the current run gets; 0 before the first Start
	Capacity    int    `json:"capacity"`
	FirstSeq    uint64 `json:"first_seq"`    // seq of the oldest kept row, 0 when empty
	NextSeq     uint64 `json:"next_seq"`     // seq the next row gets
	DroppedRows uint64 `json:"dropped_rows"` // rows lost to overflow since the last Start
}

const (
	journalProtoTrap     = "trap"
	journalProtoSyslog   = "syslog"
	journalProtoYangPush = "yang-push"

	journalCauseStateChange = "state-change"
	journalCauseOnDemand    = "on-demand"
	journalCauseBackground  = "background"
	journalCausePeriodic    = "periodic"

	journalSent       = "sent"
	journalSendFailed = "send-failed"
)

const journalTimeLayout = "2006-01-02T15:04:05.000Z07:00"

// journal is the one send journal of the simulator. It is lost on restart.
var journal = newSendJournal(sendJournalCapacity, time.Now)

// sendJournal is a bounded in-memory record of what the exporters sent.
// One row means one write that reached the kernel or was refused; no payload
// bytes are kept. It records only between Start and Stop, and Stop leaves
// the rows readable. At capacity the oldest row goes and DroppedRows counts
// it. Seq rises for the life of the process, across restarts of recording.
// Safe for concurrent use. A send site checks Recording first, so a journal
// that is off costs one atomic load.
type sendJournal struct {
	capacity  int
	now       func() time.Time
	recording atomic.Bool

	mu        sync.Mutex
	ring      []JournalRow // grows by append up to capacity, then wraps
	head      int          // index of the oldest row once the ring is full
	nextSeq   uint64
	startSeq  uint64
	dropped   uint64
	startedAt string
}

func newSendJournal(capacity int, now func() time.Time) *sendJournal {
	return &sendJournal{capacity: capacity, now: now, nextSeq: 1}
}

// Recording reports whether Record keeps rows.
func (j *sendJournal) Recording() bool { return j.recording.Load() }

// Start clears the rows and dropped_rows and begins a new run. Seq keeps
// rising, and the run's StartSeq is the seq its first row gets. It returns
// the header as Start left it, so NextSeq equals StartSeq.
func (j *sendJournal) Start() JournalHeader {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.ring = nil
	j.head = 0
	j.dropped = 0
	j.startSeq = j.nextSeq
	j.startedAt = j.now().UTC().Format(journalTimeLayout)
	j.recording.Store(true)
	return j.headerLocked()
}

// Stop ends recording and returns the header as Stop left it. The rows stay
// readable.
func (j *sendJournal) Stop() JournalHeader {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recording.Store(false)
	return j.headerLocked()
}

// Header returns the journal header.
func (j *sendJournal) Header() JournalHeader {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.headerLocked()
}

// headerLocked builds the header; j.mu must be held.
func (j *sendJournal) headerLocked() JournalHeader {
	h := JournalHeader{
		Recording:   j.recording.Load(),
		StartedAt:   j.startedAt,
		StartSeq:    j.startSeq,
		Capacity:    j.capacity,
		NextSeq:     j.nextSeq,
		DroppedRows: j.dropped,
	}
	if n := len(j.ring); n > 0 {
		h.FirstSeq = j.nextSeq - uint64(n)
	}
	return h
}

// Record appends row, stamping Seq and Time. It does nothing when the
// journal is not recording.
func (j *sendJournal) Record(row JournalRow) {
	j.mu.Lock()
	defer j.mu.Unlock()
	// Checked under the lock so a row racing Stop is dropped and one
	// racing Start lands in the new run.
	if !j.recording.Load() {
		return
	}
	row.Seq = j.nextSeq
	j.nextSeq++
	row.Time = j.now().UTC().Format(journalTimeLayout)
	if len(j.ring) < j.capacity {
		j.ring = append(j.ring, row)
		return
	}
	j.ring[j.head] = row
	j.head = (j.head + 1) % j.capacity
	j.dropped++
}

// Rows returns the rows with Seq greater than since, oldest first, at most
// limit of them, with the journal header. A limit of zero or less returns no
// rows. The slice is never nil.
func (j *sendJournal) Rows(since uint64, limit int) ([]JournalRow, JournalHeader) {
	j.mu.Lock()
	defer j.mu.Unlock()
	n := len(j.ring)
	h := j.headerLocked()
	out := []JournalRow{}
	if n == 0 {
		return out, h
	}
	// Compare in uint64 so a huge since cannot overflow the int conversion.
	if since >= j.nextSeq-1 {
		return out, h
	}
	skip := 0
	if since >= h.FirstSeq {
		skip = int(since - h.FirstSeq + 1)
	}
	for i := skip; i < n && len(out) < limit; i++ {
		out = append(out, j.ring[(j.head+i)%n])
	}
	return out, h
}

// fireOrigin says why a fire happens and, for an interface event, which
// interface the event names and the state it reported. The fire funnels
// read src for the gate and ifIndex to pin the interface the templates name;
// the send journal reads all of it. It holds plain values, so building one
// allocates nothing and looks nothing up.
type fireOrigin struct {
	src     fireSource
	ifIndex int   // interface the event names; 0 when the fire carries no interface event
	admin   uint8 // admin status the event reported; 0 when the fire carries no event
	oper    uint8 // oper status the event reported; 0 when the fire carries no event
}

// interfaceFor returns the interface the templates describe: the one the event
// names, else the one an IfIndex override names, else the one draw picks. parse
// is the reader the resolve step uses for that override, so the two agree on
// the index. An override it refuses, or one below 1, names no interface: draw
// picks one, and the resolve step reports the refusal.
func (o fireOrigin) interfaceFor(overrides map[string]string, parse func(s, name string) (int, error), draw func() int) int {
	if o.ifIndex > 0 {
		return o.ifIndex
	}
	if v, ok := overrides["IfIndex"]; ok {
		if n, err := parse(v, "IfIndex"); err == nil && n > 0 {
			return n
		}
	}
	return draw()
}

// newJournalInterface returns the row element for interface ifIndex named
// ifName. admin and oper are IF-MIB status values; 0 leaves the status out.
func newJournalInterface(ifIndex int, ifName string, admin, oper uint8) JournalInterface {
	return JournalInterface{
		IfIndex:     ifIndex,
		IfName:      ifName,
		AdminStatus: ifMIBStatusLabel(admin),
		OperStatus:  ifMIBStatusLabel(oper),
	}
}

// firedInterfaces returns the interfaces element of a trap or syslog row:
// the interface (ifIndex, ifName) the message was resolved with, when the
// entry's templates use an interface (usesInterface) or the fire carries an
// interface event. It returns nil otherwise, and for an ifIndex below 1,
// which names no interface (an optical alarm pins it to 0). The statuses
// are the ones the event reported, so a fire without an event has none.
func firedInterfaces(usesInterface bool, ifIndex int, ifName string, origin fireOrigin) []JournalInterface {
	if ifIndex <= 0 || (!usesInterface && origin.ifIndex <= 0) {
		return nil
	}
	return []JournalInterface{newJournalInterface(ifIndex, ifName, origin.admin, origin.oper)}
}

// journalCauseFor maps a fire source to a cause. ok is false for
// sourceScenario, whose sends are never journaled.
func journalCauseFor(src fireSource) (cause string, ok bool) {
	switch src {
	case sourceBackground:
		return journalCauseBackground, true
	case sourceStateDriven:
		return journalCauseStateChange, true
	case sourceOnDemand:
		return journalCauseOnDemand, true
	}
	return "", false
}

// ifMIBStatusLabel returns the label IF-MIB gives an admin or oper status
// value (1 up, 2 down, 3 testing, 4 unknown, 5 dormant, 6 notPresent,
// 7 lowerLayerDown) and "" for any other value.
func ifMIBStatusLabel(v uint8) string {
	switch v {
	case 1:
		return "up"
	case 2:
		return "down"
	case 3:
		return "testing"
	case 4:
		return "unknown"
	case 5:
		return "dormant"
	case 6:
		return "notPresent"
	case 7:
		return "lowerLayerDown"
	}
	return ""
}
