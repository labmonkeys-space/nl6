/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"log"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// IF-MIB enum values for ifOperStatus (RFC 2863). The state engine
// stores these directly so SNMP and gNMI handlers can read without a
// translation table. gNMI maps the int back to OpenConfig identityref
// strings (UP / DOWN / TESTING / UNKNOWN / DORMANT / NOT_PRESENT /
// LOWER_LAYER_DOWN) at encode time.
const (
	OperUp           uint8 = 1
	OperDown         uint8 = 2
	OperTesting      uint8 = 3
	OperUnknown      uint8 = 4
	OperDormant      uint8 = 5
	OperNotPresent   uint8 = 6
	OperLowerLayerDn uint8 = 7
)

// IF-MIB enum values for ifAdminStatus.
const (
	AdminUp      uint8 = 1
	AdminDown    uint8 = 2
	AdminTesting uint8 = 3
)

// StateLeafBits is a bitset naming the leaves that changed in one
// mutation. last-change is implied whenever any other leaf changes —
// no dedicated bit. ON_CHANGE subscribers on `state/last-change`
// match any non-zero StateLeafBits value.
type StateLeafBits uint8

const (
	LeafOperStatus StateLeafBits = 1 << iota
	LeafAdminStatus
)

// StateChange is the event emitted on every successful mutator call.
// Carries the post-mutation slot values plus a bitset naming which
// leaves moved. One mutator call yields one StateChange — both the
// status leaf and `last-change` are folded into a single event.
type StateChange struct {
	IfIndex      int
	Oper         uint8         // current value after mutation
	PrevOper     uint8         // derived oper-status before the mutation
	Admin        uint8         // current value after mutation
	Link         uint8         // link-state at mutation time (normalised)
	PeerDown     bool          // far-end cause at mutation time (link propagation)
	LastChangeNs uint64        // absolute Unix nanos
	Changed      StateLeafBits // which status leaves moved (last-change implied if non-zero)
	At           time.Time
}

// InterfaceState is the per-device interface state engine: oper-status,
// admin-status, and last-change per ifIndex. Reads are lock-free via
// atomic load on a packed uint64 slot table (§D1 of design.md). Writes
// CAS-loop on the same slot so concurrent mutators serialise without a
// mutex.
//
// Listener fan-out (§D3): ON_CHANGE subscribers register a chan
// StateChange via AddListener; mutators call Broadcast after a
// successful CAS; broadcast walks the listener map and pushes
// non-blocking with drop-oldest on per-channel overflow. Counters
// `eventsEmitted` / `eventsDropped` point at the SimulatorManager-owned
// aggregates exposed in /api/v1/gnmi/status. Stored as atomic.Pointer
// so SetCounters is race-free against in-flight Broadcasts.
//
// Slot layout (single atomic.Uint64 per slot, slot = ifIndex - 1):
//
//	bit 63 ─────────────────────────── 0
//	┌─────────────────┬────┬────┬──────┐
//	│  lastChangeNs   │ PD │ AD │ LINK │
//	└─────────────────┴────┴────┴──────┘
//	      58 bits      1 b  2 b   3 b
//
// 58 bits of nanoseconds-since-boot covers ~9.13 years; sufficient for
// any realistic simulator session. The offset is measured with
// sinceBootNs, on the clock sysUpTime.0 uses. Single atomic
// word guarantees a reader never sees a torn (link, admin, peerDown,
// lastChange) tuple.
type InterfaceState struct {
	slots      []atomic.Uint64 // slot = ifIndex - 1; out-of-range ifIndexes return zero values
	maxIfIndex int             // upper bound; slots has length maxIfIndex
	bootTime   time.Time       // the device's boot instant, or construction time for an engine built without one; origin of every stored lastChange offset

	// now is the engine's clock, normalised to time.Now at construction so the
	// mutation path never branches on nil. Same shape as the four other clock
	// seams in this package (flap_scheduler, syslog_scheduler, trap_scheduler,
	// optical_alarm), deliberately: a fifth shape is one more thing to learn.
	//
	// It exists so a test can drive a strictly-increasing clock. In
	// production the offsets are measured with sinceBootNs, which subtracts two
	// time.Time values carrying Go's monotonic reading, so a wall-clock jump on
	// the host moves no stored offset. A test clock built with
	// time.Unix has no monotonic reading, and Sub then falls back to the wall
	// values, which is what such a clock is for.
	//
	// It carries no synchronisation, so assign it only while no other goroutine
	// can reach the engine. Prefer newInterfaceStateWithClock; a test that
	// assigns the field afterwards must do so before starting any goroutine
	// that touches the engine, which is what gives the happens-before edge.
	//
	// Boot and transitions must come from the same clock. A zero or pre-epoch
	// reading no longer breaks the offsets, which are computed on time.Time, but
	// LastChangeNs still wraps as a uint64 for a caller reading it as a Unix
	// timestamp.
	now func() time.Time

	// Listener channels for ON_CHANGE fan-out. Keys are `chan StateChange`,
	// values are unused (sync.Map used as a concurrent set).
	listeners sync.Map

	// Counter pointers owned by SimulatorManager. Stored atomically so a
	// concurrent SetCounters cannot race a Broadcast-side load.
	eventsEmitted atomic.Pointer[uint64]
	eventsDropped atomic.Pointer[uint64]

	// notify is the correlate-state-notifications (Tier C) hook: invoked
	// synchronously on every successful OPER-status transition (after the slot
	// store commits, alongside Broadcast) to fire correlated link traps/syslog
	// for the transitioned ifIndex. Stored as an atomic.Pointer because the
	// flap scheduler is registered BEFORE the trap/syslog exporters attach, so
	// the manager sets this after the engine is already live and mutating; a
	// transition before attach reads nil and is a safe no-op.
	notify atomic.Pointer[func(StateChange)]

	// onOper is the counter cycler's hold hook, invoked from Broadcast for
	// every event whose Changed includes LeafOperStatus, child cascades
	// included. Set once by setOperHook before the engine is published and
	// never written again, so the read takes no lock. Separate from notify,
	// which the manager replaces at exporter attach.
	onOper func(ifIndex int)

	// parent and children record which interfaces are subinterfaces of which
	// (slot = ifIndex - 1; a parent of 0 means top-level). Set once by
	// setParents before the engine is published and never written again, so
	// reads take no lock. Both are nil on a device with no subinterfaces,
	// which is every shipped type but two, and keeps their read path at one
	// atomic load.
	parent   []int
	children [][]int
	// loopback marks softwareLoopback(24) interfaces, which have no physical
	// link either. Set once with the parent table, nil when there are none.
	loopback []bool
	// stacked marks interfaces whose parent came from ifStackTable rather
	// than the <port>.<unit> name rule. They follow their parent like any
	// child, but they are not subinterfaces in OpenConfig's sense, so gNMI
	// keeps listing them as interfaces. Nil when there are none.
	stacked []bool

	// familyMu serialises every mutation of an interface that has a parent
	// or children. A child's derived oper reads its parent's slot, so a
	// per-slot CAS cannot make a parent transition and its cascade atomic
	// against a second writer: two concurrent parent moves could leave a
	// child stamped with the older one (ifLastChange going backwards and a
	// final event disagreeing with the state), and a child move could
	// derive from a parent value that changed before its CAS. Interfaces
	// outside a family never take it. They take outMu, as every mutator that
	// can queue events does.
	familyMu sync.Mutex

	// outMu, outbox and draining order the events of this engine. A mutator
	// holds outMu from before its slot write until its events are appended
	// to outbox, so the queue is in mutation order and the events of one
	// mutation stay adjacent. Mutations of one engine therefore serialise,
	// a parent's cascade included. Deliver broadcasts from the queue outside
	// every lock, one drain at a time (draining). Without this, two callers
	// that broadcast after their mutators returned could deliver in either
	// order, and a consumer that renders from the event ended on the older
	// state.
	//
	// Lock order: the manager's linkPropMu, then outMu, then familyMu.
	// Nothing that holds outMu calls a listener, the notify hook or the
	// counter hold hook, so a slow or stuck consumer never blocks a mutator.
	outMu    sync.Mutex
	outbox   []StateChange
	draining bool
}

// NewInterfaceState builds an engine for `maxIfIndex` interfaces. Slot
// indices are 1-based externally (matching ifIndex) and 0-based
// internally (slot = ifIndex - 1). Pass nil for counter pointers if the
// caller does not need aggregates (tests). Panics on `maxIfIndex < 1` —
// a zero-sized engine permanently no-ops every getter/setter and is
// always a caller bug.
func NewInterfaceState(maxIfIndex int, emitted, dropped *uint64) *InterfaceState {
	return newInterfaceStateWithClock(maxIfIndex, emitted, dropped, nil)
}

// newInterfaceStateWithClock is NewInterfaceState against an injectable clock;
// nil means time.Now and is what every production caller gets (nl6#575).
//
// The clock is taken HERE as well as at the setters, and that is the whole
// point rather than an incidental extra. bootTime is the origin every stored
// lastChange offset is measured from, so an engine whose boot time came from
// the real clock and whose transitions come from an injected one subtracts a
// real timestamp from a fake one: the result is a garbage offset, or 0 when the
// fake clock reads earlier.
func newInterfaceStateWithClock(maxIfIndex int, emitted, dropped *uint64, clock func() time.Time) *InterfaceState {
	if maxIfIndex < 1 {
		panic("newInterfaceStateWithClock: maxIfIndex must be ≥ 1")
	}
	if clock == nil {
		clock = time.Now
	}
	s := &InterfaceState{
		slots:      make([]atomic.Uint64, maxIfIndex),
		maxIfIndex: maxIfIndex,
		now:        clock,
	}
	s.bootTime = s.now()
	if emitted != nil {
		s.eventsEmitted.Store(emitted)
	}
	if dropped != nil {
		s.eventsDropped.Store(dropped)
	}
	return s
}

// newInterfaceStateBootedAt is NewInterfaceState with the boot origin set to
// the device's boot instant instead of the engine's construction, so
// ifLastChange and sysUpTime.0 count from the same instant (nl6#1031). The
// engine reads the real clock, so boot must come from the real clock too, which
// keeps the rule above; initDeviceCyclers stamps it with time.Now(). A test that
// injects a clock builds its engine with newInterfaceStateWithClock instead.
func newInterfaceStateBootedAt(maxIfIndex int, emitted, dropped *uint64, boot time.Time) *InterfaceState {
	s := newInterfaceStateWithClock(maxIfIndex, emitted, dropped, nil)
	s.bootTime = boot
	return s
}

// Seed initialises a slot with the given LINK state and admin-status and
// lastChangeNs=0. The observable oper-status follows from deriveOper, so a
// seed of (link=up, admin=down) reads as oper down while preserving that the
// cable is good — which is what makes "unshut the port and see it come back"
// work under `-if-scenario 1`.
//
// Rejects out-of-range enum values (0 or > OperLowerLayerDn for link, 0 or >
// AdminTesting for admin) — the JSON-validation layer in
// `InitIfCountersWithScenario` already filters these, so Seed's rejection
// is defense-in-depth. Reader-safe via atomic.Store; callers must still
// ensure publication ordering before exposing the engine to consumers.
//
// A seed is NOT a transition: it stamps lastChangeNs = 0 and broadcasts
// nothing, so a fleet does not report a transition per interface at boot and
// fires no Tier C link telemetry for state that never changed.
func (s *InterfaceState) Seed(ifIndex int, link, admin uint8) {
	slot := ifIndex - 1
	if slot < 0 || slot >= s.maxIfIndex {
		log.Printf("interface_state: Seed rejected: ifIndex %d out of range [1..%d]", ifIndex, s.maxIfIndex)
		return
	}
	if link < OperUp || link > OperLowerLayerDn {
		log.Printf("interface_state: Seed rejected: ifIndex %d link=%d outside IF-MIB range [%d..%d]", ifIndex, link, OperUp, OperLowerLayerDn)
		return
	}
	if admin < AdminUp || admin > AdminTesting {
		log.Printf("interface_state: Seed rejected: ifIndex %d admin=%d outside IF-MIB range [%d..%d]", ifIndex, admin, AdminUp, AdminTesting)
		return
	}
	s.slots[slot].Store(packState(link, admin, false, 0))
}

// setParents records each subinterface's parent ifIndex (see
// subinterfaceParents). It MUST be called before the engine is reachable by
// any other goroutine; the tables carry no synchronisation. Out-of-range
// entries are ignored.
func (s *InterfaceState) setParents(parents map[int]int) {
	if len(parents) == 0 {
		return
	}
	s.parent = make([]int, s.maxIfIndex)
	s.children = make([][]int, s.maxIfIndex)
	kids := make([]int, 0, len(parents))
	for c := range parents {
		kids = append(kids, c)
	}
	sort.Ints(kids) // deterministic event order on a cascade
	for _, c := range kids {
		p := parents[c]
		if c < 1 || c > s.maxIfIndex || p < 1 || p > s.maxIfIndex {
			continue
		}
		s.parent[c-1] = p
		s.children[p-1] = append(s.children[p-1], c)
	}
}

// Parent returns the ifIndex of ifIndex's parent interface, or 0 when ifIndex
// is a top-level interface or out of range. Safe on a nil engine.
func (s *InterfaceState) Parent(ifIndex int) int {
	if s == nil || s.parent == nil || ifIndex < 1 || ifIndex > s.maxIfIndex {
		return 0
	}
	return s.parent[ifIndex-1]
}

// Children returns the subinterface ifIndexes of ifIndex in ascending order,
// or nil when it has none, is out of range or the engine is nil. The caller
// owns the returned slice.
func (s *InterfaceState) Children(ifIndex int) []int {
	if s == nil || s.children == nil || ifIndex < 1 || ifIndex > s.maxIfIndex {
		return nil
	}
	return slices.Clone(s.children[ifIndex-1])
}

// lockFamily takes familyMu when slot belongs to a parent/child family and
// returns the matching unlock; for every other slot it takes nothing.
func (s *InterfaceState) lockFamily(slot int) func() {
	if s.parent == nil || (s.parent[slot] == 0 && len(s.children[slot]) == 0) {
		return func() {}
	}
	s.familyMu.Lock()
	return s.familyMu.Unlock
}

// setOperHook installs the counter cycler's oper hook. Same publication
// rule as setParents.
func (s *InterfaceState) setOperHook(fn func(ifIndex int)) {
	s.onOper = fn
}

// setLoopbacks records the softwareLoopback interfaces. Same publication
// rule as setParents.
func (s *InterfaceState) setLoopbacks(set map[int]bool) {
	if len(set) == 0 {
		return
	}
	s.loopback = make([]bool, s.maxIfIndex)
	for idx := range set {
		if idx >= 1 && idx <= s.maxIfIndex {
			s.loopback[idx-1] = true
		}
	}
}

// setStacked records which children got their parent from ifStackTable.
// Same publication rule as setParents.
func (s *InterfaceState) setStacked(set map[int]bool) {
	if len(set) == 0 {
		return
	}
	s.stacked = make([]bool, s.maxIfIndex)
	for idx := range set {
		if idx >= 1 && idx <= s.maxIfIndex {
			s.stacked[idx-1] = true
		}
	}
}

// NamedSubinterface reports whether ifIndex is a subinterface by the
// <port>.<unit> name rule: one the gNMI catalogue serves under its parent's
// subinterfaces, which the legacy resolver therefore keeps out of its
// interface list. A child stacked by ifStackTable is not one. Safe on a nil
// engine.
func (s *InterfaceState) NamedSubinterface(ifIndex int) bool {
	if s.Parent(ifIndex) == 0 {
		return false
	}
	return s.stacked == nil || !s.stacked[ifIndex-1]
}

// Linkless reports whether ifIndex has no physical link of its own: a
// subinterface, which moves only with its parent, or a softwareLoopback,
// which does not go down. The flap scheduler schedules neither. Safe on a nil
// engine.
func (s *InterfaceState) Linkless(ifIndex int) bool {
	if s.Parent(ifIndex) != 0 {
		return true
	}
	return s != nil && s.loopback != nil && ifIndex >= 1 && ifIndex <= s.maxIfIndex && s.loopback[ifIndex-1]
}

// parentOper is the derived oper-status of slot's parent, or up(1) for a
// top-level interface so deriveChildOper reduces to deriveOper. Parents are
// top-level by construction (setParents is fed one level), so this does not
// recurse.
func (s *InterfaceState) parentOper(slot int) uint8 {
	if s.parent == nil || s.parent[slot] == 0 {
		return OperUp
	}
	link, admin, peerDown, _ := unpackState(s.slots[s.parent[slot]-1].Load())
	link, admin = normaliseSlot(link, admin)
	return deriveOper(admin, link, peerDown)
}

// StateSnapshot is the atomic (oper, admin, lastChange) tuple
// returned by `Snapshot`. All three fields reflect the same
// `slots[slot].Load()` so they cannot tear relative to each other —
// unlike sequential calls to OperStatus / AdminStatus / LastChangeNs.
// `Found` distinguishes an out-of-range or unseeded slot from a real
// one; consumers wanting "real interface vs ghost" should branch on
// it rather than inferring from defaulted enum values.
type StateSnapshot struct {
	// Oper is DERIVED from Admin and Link (see deriveOper). It is not stored.
	Oper uint8
	// Link is the stored physical-layer reading. Callers that must restore or
	// compare what was actually stored — notably the REST oper-status
	// auto-revert — MUST use this, never Oper: reverting to a derived value
	// writes the mask into the link and destroys the pre-mutation state.
	Link  uint8
	Admin uint8
	// PeerDown is the stored far-end cause: the other end of this port's
	// topology link is not transmitting. Always false without
	// -topology-link-propagation.
	PeerDown     bool
	LastChangeNs uint64
	Found        bool
}

// Transmits reports whether the port is sending a signal its link partner
// can see: admin up AND its own link up. PeerDown is deliberately left out.
// It is what the far end receives from THIS port that matters, and a port held
// down only because its partner is silent still transmits; counting the bit
// here would make a propagated transition propagate back and latch both ends
// down.
func (snap StateSnapshot) Transmits() bool {
	return snap.Found && snap.Admin == AdminUp && snap.Link == OperUp
}

// Snapshot atomically reads the (oper, admin, lastChange) tuple for
// ifIndex from a single `slots[slot].Load()`. Returns
// `(StateSnapshot{}, false)` for out-of-range ifIndex. For an
// in-range but unseeded slot, returns `(StateSnapshot{Oper:
// OperUnknown, Admin: AdminUp, LastChangeNs: the boot instant, Found:
// true})` — same defaults as the individual accessors. Callers that
// need a consistent point-in-time view (e.g. auto-revert pre-state
// capture, gNMI ON_CHANGE initial snapshot, cross-leaf consistency
// tests) MUST use this rather than three separate accessor calls.
//
// A subinterface's Oper also reads its parent's slot, a second load, so it can
// pair this slot with a parent state one transition older or newer. Link,
// Admin and LastChangeNs still come from the one load.
func (s *InterfaceState) Snapshot(ifIndex int) StateSnapshot {
	slot := ifIndex - 1
	if slot < 0 || slot >= s.maxIfIndex {
		return StateSnapshot{}
	}
	link, admin, peerDown, rel := unpackState(s.slots[slot].Load())
	link, admin = normaliseSlot(link, admin)
	return StateSnapshot{
		Oper:         deriveChildOper(admin, link, peerDown, s.parentOper(slot)),
		Link:         link,
		Admin:        admin,
		PeerDown:     peerDown,
		LastChangeNs: lastChangeAbs(s.bootTimeNs(), rel),
		Found:        true,
	}
}

// LinkState returns the stored physical-layer reading for ifIndex, which is
// what the flap scheduler and the REST oper-status endpoint mutate. Returns
// OperUnknown for an out-of-range or unseeded slot, matching OperStatus.
//
// This is NOT what SNMP, gNMI or REST report: they report OperStatus, which
// masks the link under admin-down. A caller wanting the observable value wants
// OperStatus.
func (s *InterfaceState) LinkState(ifIndex int) uint8 {
	slot := ifIndex - 1
	if slot < 0 || slot >= s.maxIfIndex {
		return OperUnknown
	}
	link, _, _, _ := unpackState(s.slots[slot].Load())
	if link == 0 {
		return OperUnknown
	}
	return link
}

// OperStatus returns the current oper-status enum value for ifIndex — DERIVED
// from the stored (admin, link) pair per deriveOper, never stored. Returns
// OperUnknown if ifIndex is out of range or the slot is uninitialised. Single
// atomic load, no allocation, exactly as before the derivation landed. For
// consistent multi-leaf reads see `Snapshot`.
func (s *InterfaceState) OperStatus(ifIndex int) uint8 {
	slot := ifIndex - 1
	if slot < 0 || slot >= s.maxIfIndex {
		return OperUnknown
	}
	link, admin, peerDown, _ := unpackState(s.slots[slot].Load())
	link, admin = normaliseSlot(link, admin)
	return deriveChildOper(admin, link, peerDown, s.parentOper(slot))
}

// AdminStatus returns the current admin-status enum value for ifIndex.
// Returns AdminUp for out-of-range ifIndex OR uninitialised slot —
// asymmetric vs OperStatus's OperUnknown sentinel because IF-MIB has no
// `adminUnknown` enum value. Callers needing to distinguish "unseeded"
// from "explicitly AdminUp" should consult IfIndices() upstream.
func (s *InterfaceState) AdminStatus(ifIndex int) uint8 {
	slot := ifIndex - 1
	if slot < 0 || slot >= s.maxIfIndex {
		return AdminUp
	}
	_, admin, _, _ := unpackState(s.slots[slot].Load())
	if admin == 0 {
		return AdminUp
	}
	return admin
}

// LastChangeNs returns the absolute Unix nanosecond timestamp of the
// most recent transition on ifIndex (oper or admin): the boot instant's
// wall reading plus the stored offset. Returns the boot instant (the
// device's on an engine built by `newInterfaceStateBootedAt`, which is
// every production device, and the construction time
// otherwise) if no transition has occurred. Returns 0 if ifIndex is out
// of range. gNMI and NETCONF read this value; the SNMP layer reads the
// offset itself (lastChangeSinceBootNs).
//
// The offset is monotonic, the boot reading is wall time. After a host
// clock jump of J the value is therefore off by J against a timestamp
// read from the wall clock at the same moment, such as a gNMI
// Notification.Timestamp or a NETCONF eventTime.
func (s *InterfaceState) LastChangeNs(ifIndex int) uint64 {
	slot := ifIndex - 1
	if slot < 0 || slot >= s.maxIfIndex {
		return 0
	}
	_, _, _, rel := unpackState(s.slots[slot].Load())
	return lastChangeAbs(s.bootTimeNs(), rel)
}

// lastChangeSinceBootNs returns the stored offset of the most recent
// transition on ifIndex, in nanoseconds since the boot instant, or 0 for an
// interface that never transitioned or is out of range. This is what
// ifLastChange serves, so it agrees with sysUpTime.0 by construction: both
// are measured on the monotonic clock from the same instant.
func (s *InterfaceState) lastChangeSinceBootNs(ifIndex int) uint64 {
	slot := ifIndex - 1
	if slot < 0 || slot >= s.maxIfIndex {
		return 0
	}
	_, _, _, rel := unpackState(s.slots[slot].Load())
	return rel
}

// LinkMutation is the outcome of a SetLinkState call. Three outcomes, because
// the `bool` this replaced conflated two of them: the flap scheduler could not
// tell "the slot was already at the target" from "the move is masked by
// admin-down", so its no-op log line named both possibilities and its comment
// claimed a suppression that did not exist anywhere in the code (nl6#694).
type LinkMutation uint8

const (
	// LinkUnchanged: nothing was stored. Out-of-range ifIndex, out-of-range
	// enum, or the link was already at the requested value.
	LinkUnchanged LinkMutation = iota
	// LinkMovedMasked: the link value WAS stored, but the derived oper-status
	// did not move because admin is down(2) or testing(3). No lastChange
	// stamp, no event, no notify hook — the device is masking a real change,
	// exactly as hardware does. Not an anomaly and not worth a log line: at
	// `-if-flap-scenario aggressive` on a shut fleet that is one line per fire
	// per interface.
	LinkMovedMasked
	// LinkMovedVisible: the link value was stored and the derived oper-status
	// moved. lastChange is stamped, the returned StateChange is queued on the
	// engine and the caller calls Deliver.
	LinkMovedVisible
)

// SetLinkState atomically updates the LINK state on ifIndex — the
// physical-layer reading, not the observable oper-status, which is derived.
//
// This replaced SetOperStatus in nl6#694. A caller wanting "make this interface
// go down" still calls this; what changed is that the effect is masked while
// admin is down(2) or testing(3), and the outcome says so rather than the
// caller having to re-read admin (a second read, at a different instant, whose
// verdict could disagree with what was stored).
//
// On LinkMovedVisible the returned events are queued on the engine, in order,
// and the caller is responsible for calling Deliver. It never broadcasts them
// itself. The first is ifIndex's own; any after it belong to subinterfaces
// whose derived oper-status moved with it (cascadeChildren).
//
// `s.now()` and `sinceBootNs` are sampled INSIDE the CAS loop so that
// retries on contention record the timestamp of the winning CAS, not
// the timestamp at function entry — this preserves the monotonic
// ordering of LastChangeNs across concurrent transitions on the same
// ifIndex.
//
// The clock is `s.now()` rather than `time.Now()` directly since nl6#575,
// and the placement above is unchanged by that: the seam exposes WHICH clock is
// read, never WHERE it is read. Moving the sample out of the loop would be a
// behaviour change wearing a refactor's clothes.
func (s *InterfaceState) SetLinkState(ifIndex int, newLink uint8) (_ LinkMutation, queued []StateChange) {
	slot := ifIndex - 1
	if slot < 0 || slot >= s.maxIfIndex {
		return LinkUnchanged, nil
	}
	if newLink < OperUp || newLink > OperLowerLayerDn {
		return LinkUnchanged, nil
	}
	defer s.lockOutbox(&queued)()
	defer s.lockFamily(slot)()
	for {
		cur := s.slots[slot].Load()
		curLink, curAdmin, curPeerDown, curRel := unpackState(cur)
		curLink, curAdmin = normaliseSlot(curLink, curAdmin)
		if curLink == newLink {
			return LinkUnchanged, nil
		}

		// The transition that matters is the DERIVED one. RFC 2863 defines
		// ifLastChange as the time the interface entered its current
		// OPERATIONAL state, so a link flap on a shut port must not stamp it.
		// A subinterface under a parent that is not up is masked the same
		// way: its own link moves beneath lowerLayerDown(7), and so is a port
		// whose topology partner is silent: its link moves beneath peerDown.
		pOper := s.parentOper(slot)
		wasOper := deriveChildOper(curAdmin, curLink, curPeerDown, pOper)
		nowOper := deriveChildOper(curAdmin, newLink, curPeerDown, pOper)
		if wasOper == nowOper {
			// Masked: store the link, carry lastChange forward untouched.
			if s.slots[slot].CompareAndSwap(cur, packState(newLink, curAdmin, curPeerDown, curRel)) {
				return LinkMovedMasked, nil
			}
			continue
		}

		nowAbs := s.now()
		relNs := sinceBootNs(s.bootTime, nowAbs)
		if s.slots[slot].CompareAndSwap(cur, packState(newLink, curAdmin, curPeerDown, relNs)) {
			// An oper transition changes which lldpRemTable rows are live on
			// both ends of the link, so invalidate cached LLDP served-OID
			// sets. Only a VISIBLE transition can move a row — a masked flap
			// changes no LLDP row, so invalidating on it would be pure cost at
			// fleet scale.
			invalidateLLDPServedCache()
			evts := []StateChange{{
				IfIndex:      ifIndex,
				Oper:         nowOper,
				PrevOper:     wasOper,
				Admin:        curAdmin,
				Link:         newLink,
				PeerDown:     curPeerDown,
				LastChangeNs: lastChangeAbs(s.bootTimeNs(), relNs),
				Changed:      LeafOperStatus,
				At:           nowAbs,
			}}
			return LinkMovedVisible, append(evts, s.cascadeChildren(slot, wasOper, nowOper, nowAbs, relNs)...)
		}
	}
}

// setAdminLeaf atomically updates admin-status on ifIndex and reports the
// events the single CAS implies: the admin leaf whenever it moved, and the
// derived oper-status whenever the move changed it.
//
// UNEXPORTED DELIBERATELY. ApplyAdminStatus is the funnel, and the funnel's
// whole value is that SNMP SET, the REST POST and the auto-revert are
// indistinguishable to every observer. An exported second door let a caller
// move admin without that guarantee; before nl6#684 exactly that happened and
// an admin-down over REST fired no link trap.
//
// ONE CAS, not two. With oper derived there is nothing to store for it, and a
// second CAS would open a window in which a concurrent link mutation is
// attributed to the admin change.
func (s *InterfaceState) setAdminLeaf(ifIndex int, newVal uint8) (queued []StateChange) {
	slot := ifIndex - 1
	if slot < 0 || slot >= s.maxIfIndex {
		return nil
	}
	if newVal < AdminUp || newVal > AdminTesting {
		return nil
	}
	defer s.lockOutbox(&queued)()
	defer s.lockFamily(slot)()
	for {
		cur := s.slots[slot].Load()
		curLink, curAdmin, curPeerDown, curRel := unpackState(cur)
		curLink, curAdmin = normaliseSlot(curLink, curAdmin)
		if curAdmin == newVal {
			return nil
		}

		pOper := s.parentOper(slot)
		wasOper := deriveChildOper(curAdmin, curLink, curPeerDown, pOper)
		nowOper := deriveChildOper(newVal, curLink, curPeerDown, pOper)
		operMoved := wasOper != nowOper

		// lastChange keys on the DERIVED transition, so an admin change that
		// leaves the operational state where it was (admin up -> down over an
		// already-down link) does not stamp it.
		relNs, nowAbs := curRel, s.now()
		if operMoved {
			relNs = sinceBootNs(s.bootTime, nowAbs)
		}
		if !s.slots[slot].CompareAndSwap(cur, packState(curLink, newVal, curPeerDown, relNs)) {
			continue
		}

		evts := []StateChange{{
			IfIndex:      ifIndex,
			Oper:         nowOper,
			PrevOper:     wasOper,
			Admin:        newVal,
			Link:         curLink,
			PeerDown:     curPeerDown,
			LastChangeNs: lastChangeAbs(s.bootTimeNs(), relNs),
			Changed:      LeafAdminStatus,
			At:           nowAbs,
		}}
		if operMoved {
			invalidateLLDPServedCache()
			evts = append(evts, StateChange{
				IfIndex:      ifIndex,
				Oper:         nowOper,
				PrevOper:     wasOper,
				Admin:        newVal,
				Link:         curLink,
				PeerDown:     curPeerDown,
				LastChangeNs: lastChangeAbs(s.bootTimeNs(), relNs),
				Changed:      LeafOperStatus,
				At:           nowAbs,
			})
			evts = append(evts, s.cascadeChildren(slot, wasOper, nowOper, nowAbs, relNs)...)
		}
		return evts
	}
}

// SetPeerDown atomically stores the far-end cause on ifIndex: down means the
// other end of this port's topology link is not transmitting. The manager is
// the only caller (linkPropagation); the engine knows nothing of the graph.
//
// Same contract as SetLinkState, minus the three-way outcome nobody here needs:
// the returned events (the port's own, then any subinterface that moved with
// it) are non-empty exactly when the DERIVED oper-status moved. They are queued
// on the engine in that order and the caller delivers them. A bit stored
// beneath admin down, or beneath a link that is already down, moves nothing
// observable, stamps no lastChange and returns nil, exactly like a masked link
// move. Storing the same value again is a no-op, which is what makes the
// manager's resync idempotent.
func (s *InterfaceState) SetPeerDown(ifIndex int, down bool) (queued []StateChange) {
	slot := ifIndex - 1
	if slot < 0 || slot >= s.maxIfIndex {
		return nil
	}
	defer s.lockOutbox(&queued)()
	defer s.lockFamily(slot)()
	for {
		cur := s.slots[slot].Load()
		curLink, curAdmin, curPeerDown, curRel := unpackState(cur)
		curLink, curAdmin = normaliseSlot(curLink, curAdmin)
		if curPeerDown == down {
			return nil
		}

		pOper := s.parentOper(slot)
		wasOper := deriveChildOper(curAdmin, curLink, curPeerDown, pOper)
		nowOper := deriveChildOper(curAdmin, curLink, down, pOper)
		if wasOper == nowOper {
			if s.slots[slot].CompareAndSwap(cur, packState(curLink, curAdmin, down, curRel)) {
				return nil
			}
			continue
		}

		nowAbs := s.now()
		relNs := sinceBootNs(s.bootTime, nowAbs)
		if s.slots[slot].CompareAndSwap(cur, packState(curLink, curAdmin, down, relNs)) {
			invalidateLLDPServedCache()
			evts := []StateChange{{
				IfIndex:      ifIndex,
				Oper:         nowOper,
				PrevOper:     wasOper,
				Admin:        curAdmin,
				Link:         curLink,
				PeerDown:     down,
				LastChangeNs: lastChangeAbs(s.bootTimeNs(), relNs),
				Changed:      LeafOperStatus,
				At:           nowAbs,
			}}
			return append(evts, s.cascadeChildren(slot, wasOper, nowOper, nowAbs, relNs)...)
		}
	}
}

// SeedPeerDown is SetPeerDown for device publication (nl6#1029): it stores
// the far-end cause and moves the derived oper-status of the port and its
// subinterfaces, but a seed is NOT a transition. No StateChange is returned
// or broadcast, so no trap, syslog, ON_CHANGE or Tier C notify fires, and
// lastChange is left where it was, on the port and on its children: a box
// published next to a dead neighbour never saw the link come up. Because
// Broadcast is not reached, the counter-hold hook is called here, after the
// family lock is released, for every ifIndex whose derived oper moved. It
// returns those ifIndexes (the port first, then its moved children), or nil
// when nothing moved: the same value, or a change masked beneath admin down
// or an own fault, which stores the bit and nothing else.
func (s *InterfaceState) SeedPeerDown(ifIndex int, down bool) []int {
	moved := s.seedPeerDownLocked(ifIndex, down)
	if s.onOper != nil {
		for _, idx := range moved {
			s.onOper(idx)
		}
	}
	return moved
}

func (s *InterfaceState) seedPeerDownLocked(ifIndex int, down bool) []int {
	slot := ifIndex - 1
	if slot < 0 || slot >= s.maxIfIndex {
		return nil
	}
	defer s.lockFamily(slot)()
	for {
		cur := s.slots[slot].Load()
		curLink, curAdmin, curPeerDown, curRel := unpackState(cur)
		curLink, curAdmin = normaliseSlot(curLink, curAdmin)
		if curPeerDown == down {
			return nil
		}
		if !s.slots[slot].CompareAndSwap(cur, packState(curLink, curAdmin, down, curRel)) {
			continue
		}
		pOper := s.parentOper(slot)
		wasOper := deriveChildOper(curAdmin, curLink, curPeerDown, pOper)
		nowOper := deriveChildOper(curAdmin, curLink, down, pOper)
		if wasOper == nowOper {
			return nil
		}
		invalidateLLDPServedCache()
		return append([]int{ifIndex}, s.seedChildren(slot, wasOper, nowOper)...)
	}
}

// seedChildren is cascadeChildren for a seed: each subinterface whose derived
// oper-status moved with its parent is reported by ifIndex, with its own
// lastChange untouched. Nothing is written to the child's slot, because its
// derived oper is a function of the parent's and it stores no parent bit;
// the walk exists to name the children whose counters must now hold.
//
// The caller holds familyMu, so neither the parent nor any child can move
// during the walk.
func (s *InterfaceState) seedChildren(slot int, wasParent, nowParent uint8) []int {
	if s.children == nil {
		return nil
	}
	var out []int
	for _, c := range s.children[slot] {
		link, admin, peerDown, _ := unpackState(s.slots[c-1].Load())
		link, admin = normaliseSlot(link, admin)
		if deriveChildOper(admin, link, peerDown, wasParent) != deriveChildOper(admin, link, peerDown, nowParent) {
			out = append(out, c)
		}
	}
	return out
}

// cascadeChildren is the other half of a parent's visible oper transition from
// wasParent to nowParent: each subinterface whose derived oper-status moved with
// it gets its lastChange stamped with the parent's transition time and an oper
// event. Only lastChange is written; the child's stored link and admin are
// untouched, so a parent bounce can neither repair nor damage them.
//
// The caller holds familyMu, so neither the parent nor any child can move
// between the parent's CAS and this walk.
func (s *InterfaceState) cascadeChildren(slot int, wasParent, nowParent uint8, at time.Time, relNs uint64) []StateChange {
	if s.children == nil {
		return nil
	}
	var out []StateChange
	for _, c := range s.children[slot] {
		cs := c - 1
		for {
			cur := s.slots[cs].Load()
			link, admin, peerDown, _ := unpackState(cur)
			link, admin = normaliseSlot(link, admin)
			was := deriveChildOper(admin, link, peerDown, wasParent)
			now := deriveChildOper(admin, link, peerDown, nowParent)
			if was == now {
				break
			}
			if s.slots[cs].CompareAndSwap(cur, packState(link, admin, peerDown, relNs)) {
				out = append(out, StateChange{
					IfIndex:      c,
					Oper:         now,
					PrevOper:     was,
					Admin:        admin,
					Link:         link,
					PeerDown:     peerDown,
					LastChangeNs: lastChangeAbs(s.bootTimeNs(), relNs),
					Changed:      LeafOperStatus,
					At:           at,
				})
				break
			}
		}
	}
	return out
}

// deriveOper is THE rule, and the only place it is written. Every accessor
// routes through it; no read site computes oper-status by other means.
//
// RFC 2863's ifOperStatus DESCRIPTION, from the extract checked in at
// testdata/rfc/rfc2863-if-status-objects.txt rather than recalled:
//
//	"If ifAdminStatus is down(2) then ifOperStatus should be down(2).  If
//	 ifAdminStatus is changed to up(1) then ifOperStatus should change to
//	 up(1) if the interface is ready to transmit and receive network
//	 traffic; [...] it should remain in the down(2) state if and only if
//	 there is a fault that prevents it from going to the up(1) state"
//
// THE RULE IS ASYMMETRIC AND THE ASYMMETRY IS THE WHOLE MODEL. admin-down
// FORCES oper-down. admin-up FORCES NOTHING: it releases oper to the physical
// layer, which may still be faulted. The predecessor of this function
// (adminCascadeOper, nl6#684) was a total function of admin alone — it modelled
// the first half and inverted the second, which is why an admin bounce used to
// repair a simulated cable pull (nl6#694).
//
// testing(3) is forced likewise: the MIB defines it as "no operational packets
// can be passed", which is a property of the device's intent, not the cable.
//
// `link` carries the physical-layer reading and may be any ifOperStatus enum
// value. This function never assigns lowerLayerDown(7) itself (deriving it from
// the LLDP peer graph is deliberately out of scope), but it stores and derives
// it through unchanged if something else sets it. The one place the engine
// does assign it is a subinterface whose parent is not up (deriveChildOper).
//
// `peerDown` is the second physical-layer cause: the far end of a topology
// link is not transmitting (-topology-link-propagation). It is a fault in the
// RFC's sense, so it holds an up link down(2) under admin up and, like the
// link, is masked by admin down or testing. A link that is already not up
// keeps its own value: the port's own reading is the more specific one.
func deriveOper(admin, link uint8, peerDown bool) uint8 {
	switch admin {
	case AdminDown:
		return OperDown
	case AdminTesting:
		return OperTesting
	}
	if peerDown && link == OperUp {
		return OperDown
	}
	return link
}

// deriveChildOper is deriveOper with the parent clause RFC 2863 names
// lowerLayerDown(7) for: an interface that would be up by its own admin and
// link reads lowerLayerDown while the interface beneath it is not up. Anything
// the interface's own slot forces (admin down, a down link) wins, so a shut
// unit reads down(2) whatever its port does. For a top-level interface
// parentOper is up(1) and this is exactly deriveOper.
func deriveChildOper(admin, link uint8, peerDown bool, parentOper uint8) uint8 {
	oper := deriveOper(admin, link, peerDown)
	if oper == OperUp && parentOper != OperUp {
		return OperLowerLayerDn
	}
	return oper
}

// ApplyAdminStatus is THE funnel for every source that changes admin-status:
// the REST admin-status POST, its auto-revert, and SNMP SET (add-snmp-set). It
// returns the StateChange for each leaf that moved, admin first.
//
// The returned events are queued on the engine and the caller delivers them
// with Deliver (the mutators never broadcast, by the engine's existing design),
// so an ON_CHANGE listener sees admin then oper and the Tier C notify hook
// fires once, on the oper event, exactly as it does for the flap scheduler.
//
// IT NO LONGER CASCADES, and that is the point of nl6#694. It writes the admin
// leaf; oper follows by derivation, asymmetrically (see deriveOper). Three
// observable consequences, each of which a reviewer should look for:
//
//   - admin up(1) over a DOWN link returns ONE event, for the admin leaf. It
//     does not raise oper, so an admin bounce no longer repairs a simulated
//     cable pull. This is the defect nl6#694 was filed on.
//   - admin down(2) over an already-down link likewise returns ONE event, and
//     does NOT stamp ifLastChange: the operational state did not change, and
//     RFC 2863 defines that leaf as the time the interface entered its current
//     operational state.
//   - the predecessor applied the cascade EVEN WHEN admin was already at
//     target, to put back an oper the flap scheduler had raised on a shut
//     port. That repair is now structural — the flap scheduler mutates the
//     link, and admin-down masks it — so there is nothing to put back.
//
// An out-of-range ifIndex or a target outside AdminUp..AdminTesting returns
// nil, matching the mutators' zero return.
func (s *InterfaceState) ApplyAdminStatus(ifIndex int, target uint8) []StateChange {
	return s.setAdminLeaf(ifIndex, target)
}

// AddListener registers a channel for state-change events. The channel
// should be buffered (depth onChangeBufferDepth = 16 per §D8); unbuffered
// channels will hit the drop-oldest slow path on every event and lose
// data statistically.
//
// **API protocol:** callers MUST call RemoveListener before closing the
// channel; the Broadcast loop uses non-blocking sends that will panic
// on send-to-closed-channel. Broadcast does have a defer-recover for
// defense-in-depth, but relying on it is a bug.
//
// **Snapshot caveat:** AddListener does NOT emit a current-state
// snapshot. Subscribers that need the current value at registration
// time must call OperStatus/AdminStatus/LastChangeNs separately —
// ideally before AddListener so they observe a consistent prefix. The
// ON_CHANGE Subscribe handler in `gnmi_subscribe_onchange.go` does
// exactly this via `resolver.Resolve` before its AddListener call.
func (s *InterfaceState) AddListener(ch chan StateChange) {
	s.AddListenerCounting(ch, nil)
}

// AddListenerCounting is AddListener that also counts this listener's
// drop-oldest losses in drops (nil: none), next to the engine-wide counter.
func (s *InterfaceState) AddListenerCounting(ch chan StateChange, drops *atomic.Uint64) {
	if ch == nil {
		log.Printf("interface_state: AddListener rejected: nil channel")
		return
	}
	if cap(ch) == 0 {
		log.Printf("interface_state: AddListener rejected: unbuffered channel (every event would hit drop-oldest slow path)")
		return
	}
	s.listeners.Store(ch, drops)
}

// RemoveListener deregisters a channel. Safe to call from any
// goroutine. Idempotent for unknown channels.
func (s *InterfaceState) RemoveListener(ch chan StateChange) {
	s.listeners.Delete(ch)
}

// SetCounters wires the per-engine atomic counter pointers to the
// simulator-wide aggregates. Called by SimulatorManager once per
// device construction; safe to call multiple times at runtime — the
// pointer field is `atomic.Pointer[uint64]` so the swap is race-free
// against in-flight Broadcasts. Nil pointers disable per-event
// accounting (used by tests).
func (s *InterfaceState) SetCounters(emitted, dropped *uint64) {
	s.eventsEmitted.Store(emitted)
	s.eventsDropped.Store(dropped)
}

// SetNotify wires (fn != nil) or clears (fn == nil) the Tier C state-change
// hook invoked on oper transitions by Broadcast. Stored atomically: the manager
// sets it at trap/syslog attach time (after the flap scheduler is already
// registered) and clears it on teardown before the exporters close. Safe to
// call while the engine is live and mutating.
func (s *InterfaceState) SetNotify(fn func(StateChange)) {
	if fn == nil {
		s.notify.Store(nil)
		return
	}
	s.notify.Store(&fn)
}

// Broadcast fans evt out to every registered listener with non-blocking
// drop-oldest semantics. Increments eventsEmitted per successful send,
// eventsDropped per drop.
//
// **Multi-producer notes:** production code reaches Broadcast through
// Deliver only, which runs one drain per engine at a time and sends the
// events in mutation order. Two mutation sources racing on one device
// (REST + flap scheduler) therefore never run Broadcast concurrently.
// A test may still call it directly, from several goroutines: the
// drain/retry sequences can then interleave, and drop accounting is
// approximate, correct to within ±1 per contended event.
//
// **Subscriber protocol violation:** Each per-listener send is wrapped
// in its own defer-recover so that a misbehaving consumer who closes
// its channel without calling RemoveListener first cannot abort the
// Range walk. The recover logs the panic and continues to the next
// listener — i.e. one bad subscriber never silences the rest. Callers
// that repeatedly trigger this should be audited.
func (s *InterfaceState) Broadcast(evt StateChange) {
	// An event naming no leaf describes nothing, and the zero StateChange
	// carries IfIndex 0 — a gNMI subscriber handed one would encode an update
	// for an interface that does not exist. The mutators return it on every
	// non-transition, including the LinkMovedMasked outcome, so a caller that
	// broadcasts unconditionally is a mistake this must absorb rather than
	// propagate. Production callers already gate on the outcome; this makes
	// the gate an invariant of the API instead of a convention.
	if evt.Changed == 0 {
		return
	}
	// The counter hold first, before any subscriber can act on the event: a
	// listener that receives this update and immediately reads counters
	// must find them held. The window between the slot CAS and this call is
	// the one that remains, and it is not covered by the listener path. It
	// lasts until a drain reaches the event. Under a race that is another
	// producer's drain, so a poll right after a REST or SNMP SET reply can
	// still read counters that advance on a port reported down.
	if evt.Changed&LeafOperStatus != 0 && s.onOper != nil {
		s.onOper(evt.IfIndex)
	}
	s.listeners.Range(func(key, val any) bool {
		ch, ok := key.(chan StateChange)
		if !ok {
			return true
		}
		drops, _ := val.(*atomic.Uint64)
		dropped := func() {
			s.incDropped()
			if drops != nil {
				drops.Add(1)
			}
		}
		// Per-listener recover so one panicking subscriber does not
		// abort the Range walk for every other subscriber.
		defer func() {
			if r := recover(); r != nil {
				log.Printf("interface_state: Broadcast panic recovered for listener: %v (likely send-to-closed-channel; subscriber must RemoveListener before closing)", r)
			}
		}()
		// Fast path: non-blocking send.
		select {
		case ch <- evt:
			s.incEmitted()
			return true
		default:
		}
		// Slow path: drop oldest, then retry once. If retry still
		// fails (another producer raced us), count as drop and move
		// on — we never block the mutator.
		select {
		case <-ch:
			dropped()
		default:
		}
		select {
		case ch <- evt:
			s.incEmitted()
		default:
			dropped()
		}
		return true
	})

	// Tier C (correlate-state-notifications): after the gNMI listener fan-out,
	// fire correlated link telemetry for OPER transitions. Gated on
	// LeafOperStatus so admin-only changes never fire link traps/syslog. The
	// hook is nil until the manager wires it at exporter-attach time.
	if evt.Changed&LeafOperStatus != 0 {
		if fn := s.notify.Load(); fn != nil {
			(*fn)(evt)
		}
	}
}

func (s *InterfaceState) incEmitted() {
	if p := s.eventsEmitted.Load(); p != nil {
		atomic.AddUint64(p, 1)
	}
}

func (s *InterfaceState) incDropped() {
	if p := s.eventsDropped.Load(); p != nil {
		atomic.AddUint64(p, 1)
	}
}

// Packing internals.
//
// Slot layout (LSB-first):
//
//	[0..2]  link state    (3 bits, max 7 — the IF-MIB ifOperStatus enum, 1..7)
//	[3..4]  admin-status  (2 bits, max 3: the IF-MIB ifAdminStatus enum, 1..3)
//	[5]     peerDown      (1 bit: the far end of a topology link is not transmitting)
//	[6..63] lastChangeNs  (58 bits, max ~9.13 years)
//
// The low three bits held oper-status until nl6#694. They hold the LINK state
// now and oper-status is derived (see deriveOper) — same three bits, same word,
// same single-Load read, layout guard untouched. Adding a fourth field would
// have cost lastChange 3 of its 58 bits (~9.13 years down to ~1.14) AND created
// a second source of truth for a value that is a pure function of the other
// two, which is the bug class nl6#694 exists to remove.
//
// peerDown came from splitting the admin field, whose third bit no IF-MIB value
// used, so lastChange keeps all 58 bits. It is a CAUSE, not a copy of the far
// end's state: the port's own link and the far end's transmit state are stored
// apart and the derivation combines them, so two faults on one link compose
// instead of the later write erasing the earlier one.
const (
	_linkWidth     = 3
	_adminWidth    = 2
	_peerDownWidth = 1
	_lastChWidth   = 58

	adminStatusShift = _linkWidth
	peerDownShift    = _linkWidth + _adminWidth
	lastChangeShift  = _linkWidth + _adminWidth + _peerDownWidth

	// Masks derived from widths so any change to a width
	// automatically resizes the corresponding mask — fixes the
	// previous independent-constant drift hazard surfaced in chunk A
	// review.
	linkStateMask   uint64 = (1 << _linkWidth) - 1
	adminStatusMask uint64 = (1 << _adminWidth) - 1
	peerDownMask    uint64 = (1 << _peerDownWidth) - 1
	lastChangeMask  uint64 = (1 << _lastChWidth) - 1

	// _layoutGuard is a compile-time guard that the four field
	// widths fit in a uint64 with the documented packing
	// (linkWidth + adminWidth + peerDownWidth + lastChWidth == 64). If any
	// width changes without rebalancing the others, the array index goes
	// negative and the package fails to compile.
	_layoutGuard = 64 - _linkWidth - _adminWidth - _peerDownWidth - _lastChWidth
)

// The admin field holds every ifAdminStatus value. A width that cannot hold
// AdminTesting fails to compile here (the constant subtraction overflows)
// rather than truncating testing(3) to a different enum on the first store.
// A wider field compiles; it only costs lastChange bits, which _layoutGuard
// already accounts for.
var _ = [adminStatusMask - uint64(AdminTesting)]struct{}{}

var _ = [1]struct{}{}[_layoutGuard] // compile error if layout invariant breaks

// sinceBootNs is the offset every mutator stores: the time from boot to now,
// in nanoseconds, masked to the slot's 58 bits. It is THE expression the
// polled sysUpTime.0 uses (uptimeTicks), now.Sub(boot), so ifLastChange agrees
// with sysUpTime.0 by construction. Both operands carry Go's monotonic reading
// in production, so a host clock jump (an NTP step, a suspend, a VM pause or
// snapshot) moves no offset. The mutators must call this and never
// read UnixNano themselves; TestInterfaceStateMutatorsMeasureOffsetsOnTheMonotonicClock
// pins that.
//
// A negative delta is only possible with a test clock stepping backwards. It
// clamps to 0, as uptimeTicks does, which reads as "in this state since boot".
// Equal readings (a coarse clock) give 0 too, which means the same.
func sinceBootNs(boot, now time.Time) uint64 {
	d := now.Sub(boot)
	if d < 0 {
		return 0
	}
	return uint64(d) & lastChangeMask
}

// bootTimeNs is the boot instant as Unix nanoseconds, the origin LastChangeNs
// adds a stored offset to.
func (s *InterfaceState) bootTimeNs() uint64 {
	return uint64(s.bootTime.UnixNano())
}

// lastChangeAbs reconstructs the absolute Unix-nanosecond timestamp from a
// stored offset. Used by every mutator for StateChange.LastChangeNs and by
// LastChangeNs and Snapshot, so the three reconstructions cannot drift.
func lastChangeAbs(bootNs, relNs uint64) uint64 {
	return bootNs + relNs
}

func packState(link, admin uint8, peerDown bool, lastChangeNs uint64) uint64 {
	var pd uint64
	if peerDown {
		pd = 1
	}
	return uint64(link)&linkStateMask |
		(uint64(admin)&adminStatusMask)<<adminStatusShift |
		(pd&peerDownMask)<<peerDownShift |
		((lastChangeNs & lastChangeMask) << lastChangeShift)
}

func unpackState(w uint64) (link, admin uint8, peerDown bool, lastChangeNs uint64) {
	link = uint8(w & linkStateMask)
	admin = uint8((w >> adminStatusShift) & adminStatusMask)
	peerDown = (w>>peerDownShift)&peerDownMask != 0
	lastChangeNs = (w >> lastChangeShift) & lastChangeMask
	return
}

// normaliseSlot applies the defaults an unseeded slot reads as, so every
// accessor and every mutator agrees on what a zero word means. Extracted
// because three call sites open-coded it and a fourth (the derivation) would
// have made a divergence invisible.
func normaliseSlot(link, admin uint8) (uint8, uint8) {
	if link == 0 {
		link = OperUnknown
	}
	if admin == 0 {
		admin = AdminUp
	}
	return link, admin
}
