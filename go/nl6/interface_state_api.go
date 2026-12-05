/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/mux"
)

// ErrIfStateDeviceNotFound is returned when the REST handler cannot
// resolve the {ip} path component to a known device.
var ErrIfStateDeviceNotFound = errors.New("device not found")

// ErrIfStateRevertCapExceeded is returned when a duration POST on a key
// with no pending revert would push the device past
// `maxRevertTimersPerDevice` pending keys. The handler maps this to 429,
// and nothing has been changed when it is returned.
var ErrIfStateRevertCapExceeded = errors.New("auto-revert timer capacity exceeded for this device")

// maxRevertTimersPerDevice bounds the number of pending auto-revert keys
// (ifIndex, leaf) a single device can hold; a supersede on a pending key
// takes no new slot. Realistic test harness usage stays well under 10; the
// 100 ceiling is generous but caps a misbehaving client that POSTs
// duration=24h thousands of times.
const maxRevertTimersPerDevice = 100

// maxIfIndexREST caps the `ifIndex` path component accepted by the
// REST handlers. The state engine also bounds via `maxIfIndex`, but
// validating early avoids allocating the sorted "valid" list for
// obviously-bogus values like MaxInt.
const maxIfIndexREST = 65535

// ErrIfStateIfIndexInvalid is returned when the {ifIndex} path component
// is not present in the device's known interface set. The error carries
// the valid ifIndex list so the HTTP layer can include it in the body.
type ErrIfStateIfIndexInvalid struct {
	IfIndex int
	Valid   []int
}

func (e *ErrIfStateIfIndexInvalid) Error() string {
	return fmt.Sprintf("ifIndex %d not present on device", e.IfIndex)
}

// maxRevertAfter caps the auto-revert duration accepted by the REST
// handler. 24 h is the longest realistic test-harness scenario;
// values above this would let a misbehaving caller pin a goroutine
// for years.
const maxRevertAfter = 24 * time.Hour

// stateChangeRequest is the body shape for both POST handlers. The
// `Duration` field, when non-empty, schedules an auto-revert.
type stateChangeRequest struct {
	Status   string `json:"status"`
	Duration string `json:"duration,omitempty"`
}

// parseStateChangeRequest decodes and validates the body. Unknown JSON
// fields are rejected (typo'd `Durration` or `state` surface as 400).
// Returns the desired uint8 status value and an optional auto-revert
// duration (zero if none). The 4 KiB body cap is enforced via
// `MaxBytesReader(w, ...)` so over-limit requests can disable
// keep-alive on the response.
func parseStateChangeRequest(w http.ResponseWriter, r *http.Request, isOper bool) (uint8, time.Duration, error) {
	var req stateChangeRequest
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var mbErr *http.MaxBytesError
		if errors.As(err, &mbErr) {
			return 0, 0, fmt.Errorf("payload too large (max 4 KiB)")
		}
		// Empty body and `{}` both indicate the operator forgot the
		// required `status` field; surface that rather than the raw
		// JSON parser error.
		if errors.Is(err, io.EOF) {
			return 0, 0, errors.New("status is required (\"UP\", \"DOWN\", or \"TESTING\")")
		}
		return 0, 0, fmt.Errorf("invalid JSON: %w", err)
	}
	// Reject bodies with trailing tokens (e.g. `{"status":"UP"} EXTRA`).
	if dec.More() {
		return 0, 0, errors.New("invalid JSON: trailing data after first object")
	}
	normalized := strings.ToUpper(strings.TrimSpace(req.Status))
	if normalized == "" {
		return 0, 0, errors.New("status is required (\"UP\", \"DOWN\", or \"TESTING\")")
	}
	var target uint8
	switch normalized {
	case "UP":
		if isOper {
			target = OperUp
		} else {
			target = AdminUp
		}
	case "DOWN":
		if isOper {
			target = OperDown
		} else {
			target = AdminDown
		}
	case "TESTING":
		if isOper {
			target = OperTesting
		} else {
			target = AdminTesting
		}
	default:
		return 0, 0, fmt.Errorf("invalid status %q (accepted: UP, DOWN, TESTING)", req.Status)
	}
	var revertAfter time.Duration
	if req.Duration != "" {
		d, err := time.ParseDuration(req.Duration)
		if err != nil {
			return 0, 0, fmt.Errorf("invalid duration %q: %w", req.Duration, err)
		}
		if d <= 0 {
			return 0, 0, fmt.Errorf("duration must be positive, got %s", req.Duration)
		}
		if d > maxRevertAfter {
			return 0, 0, fmt.Errorf("duration %s exceeds maximum %s; auto-revert is bounded to prevent goroutine leaks", req.Duration, maxRevertAfter)
		}
		revertAfter = d
	}
	return target, revertAfter, nil
}

// revertKey identifies a pending auto-revert timer in
// `SimulatorManager.revertTimers`. Two duration POSTs on the same
// (ip, ifIndex, leaf) collide on the same key; reserveAutoRevert lets the
// second supersede the first under revertMu.
type revertKey struct {
	ip      string
	ifIndex int
	isOper  bool
}

// revertTimer wraps the cancellable timer for one pending auto-revert.
// `stop` is closed (idempotently via `closeOnce`) by `device.Stop()`,
// `manager.Shutdown()`, or a superseding duration POST. `done` is set
// by the goroutine right after winning the timer-vs-cancel select so
// that cancellers arriving in the cancel-after-fire window can detect
// the race and skip their own close, while the goroutine — if its CAS
// loses — bails before mutating a dead state.
// `finished` is closed as the LAST statement of the goroutine's defer
// (after the counter decrement and map self-removal), so awaiting it
// means the goroutine has fully exited on every path — cancelled,
// fired, CAS-loss bail, or panic-recovered (#417). Consumed by
// awaitAutoRevertsForDevice.
type revertTimer struct {
	timer     *time.Timer
	stop      chan struct{}
	closeOnce sync.Once
	done      atomic.Bool
	finished  chan struct{}
	delay     time.Duration // armed by runAutoRevert, after the mutation
	// revertTo is the value the revert restores. A timer that supersedes
	// another inherits it, so a chain of timed POSTs ends where it began.
	// Only the POST that starts a chain snapshots the slot.
	revertTo uint8
	// owner is the state engine the timer reverts. A supersede inherits
	// only from a timer of the same engine: revertTimers is keyed by IP,
	// so a device recreated at the IP can find a deleted device's entry
	// before the sweep reaches it.
	owner *InterfaceState
}

// closeStop is the only safe way to close rt.stop. Concurrent callers
// (device.Stop racing manager.Shutdown, or a second POST racing
// either) used to panic on double-close.
func (rt *revertTimer) closeStop() {
	rt.closeOnce.Do(func() { close(rt.stop) })
}

// mutateInterfaceState is the shared body of the oper-status / admin-status
// handlers. `isOper` selects the leaf; everything else (device lookup,
// ifIndex resolution, mutation, broadcast, auto-revert) is identical.
//
// Auto-revert semantics (post review): the goroutine SNAPSHOTS the
// pre-mutation slot value at POST time and reverts to that value
// after `revertAfter` elapses. This captures user intent precisely
// ("after the duration, put it back to whatever it was") and avoids
// the surprises that the original flip-to-opposite design had:
//   - POST DOWN duration=5s on already-DOWN slot now stays DOWN
//   - POST TESTING duration=30s reverts to the actual prior value
//   - A subsequent duration POST on the same leaf cancels the first
//     (registered in `sm.revertTimers` keyed by (ip, ifIndex, isOper))
//     and inherits its destination: a chain of timed POSTs restores the
//     value from before the chain began. Only the POST that starts a
//     chain snapshots; the chain ends when its revert runs
//
// Lifetime: timers are tracked in `sm.revertTimers`; `device.Stop()`
// cancels per-device entries; `manager.Shutdown()` cancels all. The
// 24h max revertAfter (parseStateChangeRequest) bounds the worst case.
// On-demand HTTP fires bypass the flap scheduler's global cap, matching
// trap/syslog convention for test-harness use.
// stateChangeOutcome is the 202 body. It exists because the oper-status POST
// can now be ACCEPTED AND MASKED: on an admin-down interface the link moves and
// the observable oper-status does not. A 202 with an empty body whose read-back
// does not move is indistinguishable from the accepted-echoed-ignored family
// (nl6#445), so the response states the outcome rather than leaving the caller
// to infer it from a later read that shows nothing.
type stateChangeOutcome struct {
	// Link is the stored physical-layer state after the request.
	Link string `json:"link"`
	// OperStatus is what SNMP, gNMI and REST will now report.
	OperStatus string `json:"oper_status"`
	// AdminStatus is the administrative state doing the masking, if any.
	AdminStatus string `json:"admin_status"`
	// Masked is true when the request was applied to the link but the
	// observable oper-status did not move, because admin is down or testing.
	//
	// It is the mutator's verdict, not a comparison of the reported link and
	// oper-status: those can be equal while the request was still masked (a
	// POST of DOWN on an admin-down interface whose link was up moves the link
	// and fires nothing, yet leaves both reading DOWN).
	//
	// It is also true while PeerDown holds an up link down: the link the
	// caller holds is not what collectors see until the far end transmits.
	Masked bool `json:"masked"`
	// PeerDown is true while the far end of this port's topology link is not
	// transmitting (-topology-link-propagation), which holds oper-status down
	// whatever the link reads. Always false without the flag.
	PeerDown bool `json:"peer_down"`
	// MaskedBy names the cause when Masked is true: "admin", "peer" or
	// "parent". It is the first clause of deriveChildOper that fired, in that
	// function's order (admin, then peer, then parent), so it is always the
	// cause behind the reported OperStatus and never a second rule of its
	// own: a shut port that is also held reads "admin", and a unit whose
	// parent is shut while its partner is silent reads "peer", because the
	// engine returned down(2) before it reached the parent clause. Absent
	// when Masked is false.
	MaskedBy string `json:"masked_by,omitempty"`
}

// maskedBy is the cause deriveChildOper applied to a masked snapshot, in the
// derivation's own order. Callers pass only a snapshot whose move is masked.
func maskedBy(post StateSnapshot) string {
	switch {
	case post.Admin != AdminUp:
		return "admin"
	case post.PeerDown && post.Link == OperUp:
		return "peer"
	default:
		return "parent"
	}
}

// ifStatusName renders an IF-MIB status enum for the REST surface. Unknown
// values render numerically rather than being coerced, so a bug is visible.
func ifStatusName(v uint8) string {
	switch v {
	case OperUp:
		return "UP"
	case OperDown:
		return "DOWN"
	case OperTesting:
		return "TESTING"
	case OperUnknown:
		return "UNKNOWN"
	case OperDormant:
		return "DORMANT"
	case OperNotPresent:
		return "NOT_PRESENT"
	case OperLowerLayerDn:
		return "LOWER_LAYER_DOWN"
	}
	return strconv.Itoa(int(v))
}

// ifStateLookupProbe is nil in production and set only by a test. It runs
// in mutateInterfaceState right after the device lookup, so a test can
// delete the device between the lookup and the auto-revert reservation.
var ifStateLookupProbe func()

// ifStateReserveProbe is nil in production and set only by a test. It runs
// inside the sm.mu read lock, after the device check passed and before the
// reservation, so a test can start a delete while the section is held.
var ifStateReserveProbe func()

// ifStateMutateProbe is nil in production and set only by a test. It runs
// in mutateInterfaceState after a successful reservation and before the
// snapshot, so a test can hold one timed POST there while another arrives.
var ifStateMutateProbe func()

// autoRevertFireProbe is nil in production and set only by a test. It runs
// in the revert goroutine after its timer fired and before it takes the
// device lock, so a test can land a POST between the fire and the revert.
var autoRevertFireProbe func()

func (sm *SimulatorManager) mutateInterfaceState(ip string, ifIndex int, isOper bool, target uint8, revertAfter time.Duration) (stateChangeOutcome, error) {
	// Use the manager's IP-keyed device lookup (existing helper) rather
	// than a linear scan over `sm.devices`. At 30k devices the linear
	// scan was O(N) per request with a string allocation per entry.
	device := sm.FindDeviceByIP(ip)
	if device == nil {
		return stateChangeOutcome{}, ErrIfStateDeviceNotFound
	}
	if ifStateLookupProbe != nil {
		ifStateLookupProbe()
	}
	sm.mu.RLock()
	mc := device.metricsCycler
	sm.mu.RUnlock()
	if mc == nil {
		return stateChangeOutcome{}, fmt.Errorf("device %s has no metrics cycler", ip)
	}
	ic := mc.ifCounters.Load()
	if ic == nil || ic.State() == nil {
		return stateChangeOutcome{}, fmt.Errorf("device %s has no interface state engine", ip)
	}
	state := ic.State()

	// Validate ifIndex against the known set. The state engine itself
	// would no-op on out-of-range slots, but a polite 400 with the
	// valid list is the contract.
	known := ic.IfIndices()
	if !containsInt(known, ifIndex) {
		valid := append([]int(nil), known...)
		sort.Ints(valid)
		return stateChangeOutcome{}, &ErrIfStateIfIndexInvalid{IfIndex: ifIndex, Valid: valid}
	}

	// Reserve the auto-revert slot BEFORE the snapshot and the mutation.
	// A cap refusal must leave the device untouched: checked
	// after the mutation, a 429 had already moved the interface and
	// broadcast the transition (trap, syslog, gNMI, far end), and no revert
	// was registered. Reserving here also cancels a superseded timer before
	// it can fire between this POST's mutation and its registration and
	// restore a stale snapshot. The goroutine runAutoRevert starts releases
	// the reservation. No error return follows this point, and Deliver
	// recovers every broadcast panic. A panic that unwinds past runAutoRevert
	// anyway (the state engine, the far-end resync) is caught by the deferred
	// abandonAutoRevert, so it cannot hold the slot.
	var revert *revertTimer
	var inherited bool
	revertK := revertKey{ip: ip, ifIndex: ifIndex, isOper: isOper}
	if revertAfter > 0 {
		// Check the device and reserve under one sm.mu read lock. A delete
		// between the lookup above and the reservation has already swept
		// this IP's reverts. Reserving anyway leaves an entry that outlives
		// the device and holds a slot of any device recreated at the IP, or
		// supersedes, and so cancels, a revert the recreated device holds on
		// the same key. The read lock excludes DeleteDevice, which sweeps
		// and unindexes under the write lock. DeleteAllDevices unindexes
		// under it and sweeps later, so a passing check leaves the entry for
		// that sweep. Lock order is device.ifRevertMu, then sm.mu, then
		// revertMu, as in DeleteDevice for the last two; no revertMu section
		// takes sm.mu and neither takes ifRevertMu.
		//
		// ifRevertMu is held to the end of this function, across the
		// snapshot, the mutation and arming the timer, so a concurrent timed
		// POST on this device waits and registers after this one. Holding
		// it past the mutation, through arming, is not required (a POST
		// that superseded in that gap finds revertTo already written and
		// the goroutine exits on the closed stop); it keeps one deferred
		// unlock. Its defer is registered before abandonAutoRevert's, so it
		// unlocks last.
		device.ifRevertMu.Lock()
		defer device.ifRevertMu.Unlock()
		var err error
		sm.mu.RLock()
		if sm.devicesByIP[ip] != device {
			err = ErrIfStateDeviceNotFound
		} else {
			if ifStateReserveProbe != nil {
				ifStateReserveProbe()
			}
			revert, inherited, err = sm.reserveAutoRevert(revertK, revertAfter, state)
		}
		sm.mu.RUnlock()
		if err != nil {
			return stateChangeOutcome{}, err
		}
		defer func() {
			if revert != nil {
				sm.abandonAutoRevert(revertK, revert)
			}
		}()
		if ifStateMutateProbe != nil {
			ifStateMutateProbe()
		}
	}

	// Snapshot the pre-mutation tuple atomically. Using the
	// Snapshot API rather than two sequential accessor calls
	// prevents the flap scheduler from flipping the slot between
	// our reads.
	snap := state.Snapshot(ifIndex)
	var preSnap uint8
	if isOper {
		// THE LINK, NOT THE DERIVED OPER. The auto-revert restores this value,
		// and oper is a function of (admin, link): reverting to the derived
		// value would write the mask into the link, so a masked POST's revert
		// would destroy the pre-POST link state instead of restoring it
		// (nl6#694).
		preSnap = snap.Link
	} else {
		preSnap = snap.Admin
	}
	// Only the POST that starts a chain sets the destination. A supersede
	// inherited it in reserveAutoRevert, so the chain ends where it began.
	// Written under revertMu, where a later supersede reads it.
	if revert != nil && !inherited {
		sm.revertMu.Lock()
		revert.revertTo = preSnap
		sm.revertMu.Unlock()
	}

	// The oper-status endpoint sets the LINK; the observable oper-status
	// follows by derivation and may be masked by admin. Admin goes through the
	// engine's funnel, which queues one event per leaf that moved, admin
	// first, and leaves the delivery to us.
	//
	// publishStateChanges delivers and then resyncs the far end of a topology
	// link. A masked link move returns no events but still runs it: the move
	// changes what this port transmits even when it changes nothing it shows.
	if isOper {
		if res, evts := state.SetLinkState(ifIndex, target); res != LinkUnchanged {
			sm.publishStateChanges(ip, state, ifIndex, evts)
		}
	} else {
		sm.publishStateChanges(ip, state, ifIndex, state.ApplyAdminStatus(ifIndex, target))
	}

	// Read the post-mutation tuple from ONE Load so the reported link,
	// oper and admin cannot disagree with each other. It may already
	// reflect a concurrent flap; that is the true current state, which is
	// what the caller asked to be told.
	post := state.Snapshot(ifIndex)
	outcome := stateChangeOutcome{
		Link:        ifStatusName(post.Link),
		OperStatus:  ifStatusName(post.Oper),
		AdminStatus: ifStatusName(post.Admin),
		// MASKED IS A PROPERTY OF THE INTERFACE, NOT OF THIS REQUEST'S
		// OUTCOME. Two tempting definitions are both wrong, each in a case the
		// other gets right:
		//
		//   - `res == LinkMovedMasked` misses an already-at-target request.
		//     Admin down, link already up, POST UP: nothing is stored, nothing
		//     fires, and the read still shows DOWN — the caller must be told.
		//   - `post.Oper != post.Link` misses a move whose values coincide.
		//     Admin down, link up, POST DOWN: the link moves, nothing fires,
		//     and oper == link == DOWN — which reads as "applied normally".
		//
		// What the caller actually needs to know is whether the link they now
		// hold is authoritative for what collectors see. It is not, for as long
		// as admin is down or testing: no link trap, no syslog and no ON_CHANGE
		// will fire from this leaf, and `ifLastChange` will not move, whatever
		// the link does. That is exactly `admin != up`.
		//
		// A subinterface under a parent that is not up is masked the same
		// way while its link is up: it reads lowerLayerDown(7) whatever this
		// request did. deriveOper ignores the parent, so the two derivations
		// differ exactly then.
		//
		// A port held down by its topology partner is masked the same way:
		// deriveOper without the peerDown cause reads up while Oper reads down.
		Masked:   isOper && (post.Admin != AdminUp || post.Oper != deriveOper(post.Admin, post.Link, false)),
		PeerDown: post.PeerDown,
	}
	if outcome.Masked {
		outcome.MaskedBy = maskedBy(post)
	}

	if revert != nil {
		sm.runAutoRevert(revertK, revert, state, &device.ifRevertMu)
		revert = nil // the goroutine owns it now; the deferred guard has nothing to undo
	}
	return outcome, nil
}

// revertCounterFor returns the per-device atomic counter of in-flight
// auto-revert goroutines, creating it on first use. It is the drain
// barrier of awaitAutoRevertsForDevice, not the cap: the cap counts
// pending keys, the length of the device's inner revertTimers map.
func (sm *SimulatorManager) revertCounterFor(ip string) *atomic.Int64 {
	if v, ok := sm.revertTimerCounts.Load(ip); ok {
		return v.(*atomic.Int64)
	}
	c := new(atomic.Int64)
	actual, _ := sm.revertTimerCounts.LoadOrStore(ip, c)
	return actual.(*atomic.Int64)
}

// reserveAutoRevert claims the pending-revert slot for key, under
// revertMu, and returns the new timer for runAutoRevert to start once the
// POST's mutation is done. Three outcomes, each one critical section:
//
//   - key already pending: a supersede. The old timer is cancelled
//     (timer.Stop, done, closeStop) and replaced; the pending count does
//     not change, so a supersede is never refused. The new timer inherits
//     the old one's revertTo unless the old one already fired or belongs
//     to another state engine (a deleted device at the same IP), and the
//     bool result reports the inheritance so the caller does not
//     snapshot over it.
//   - key not pending and the device already holds maxRevertTimersPerDevice
//     keys: ErrIfStateRevertCapExceeded (429). NOTHING was touched: no
//     timer was created and none was cancelled.
//   - otherwise the new entry goes in and the count rises by one.
//
// The timer is created here, STOPPED, because a sweep can reach a reserved
// entry before runAutoRevert and calls rt.timer.Stop() under the lock, so a
// timer assigned later would race it. runAutoRevert arms it under the lock,
// so the delay counts from the mutation and not from the reservation: a
// slow broadcast must not eat the window the caller asked for.
//
// Cancellation correctness. Three races used to be possible: (i) a second
// POST's cancel could not stop a goroutine already past its select; (ii)
// `device.Stop()` could not prevent a mid-fire mutation on a torn-down
// state engine; (iii) concurrent cancellers could double-close `rt.stop`
// and panic. The `done atomic.Bool` plus `closeOnce sync.Once` close all
// three windows: the goroutine CAS's `done` true the instant it picks the
// timer-fire branch. If a canceller has set `done` first, the goroutine
// bails without mutating. Cancellers always go through `rt.closeStop()`,
// which is idempotent. A canceller reaching an entry whose goroutine has
// not started yet is covered the same way: the goroutine finds `stop`
// closed and exits.
func (sm *SimulatorManager) reserveAutoRevert(key revertKey, delay time.Duration, owner *InterfaceState) (*revertTimer, bool, error) {
	sm.revertMu.Lock()
	defer sm.revertMu.Unlock()
	pending := sm.revertTimers[key.ip]
	old, superseding := pending[key]
	if !superseding && len(pending) >= maxRevertTimersPerDevice {
		return nil, false, ErrIfStateRevertCapExceeded
	}
	oldDone := superseding && old.done.Load()
	if superseding {
		// The `done` store pre-empts a goroutine already past its select
		// (timer fired, CAS not yet run). Without it the superseded
		// goroutine wins its CAS and stomps the state this POST is about to
		// set with a stale revert.
		cancelRevertLocked(old)
	}
	if pending == nil {
		if sm.revertTimers == nil {
			sm.revertTimers = make(map[string]map[revertKey]*revertTimer)
		}
		pending = make(map[revertKey]*revertTimer)
		sm.revertTimers[key.ip] = pending
	}
	rt := &revertTimer{
		stop:     make(chan struct{}),
		timer:    time.NewTimer(delay),
		finished: make(chan struct{}),
		delay:    delay,
		owner:    owner,
	}
	rt.timer.Stop() // armed by runAutoRevert
	// Inherit only from a timer whose revert has not run. A timer that
	// fired and still waits for ifRevertMu has not run (done is false),
	// so this POST joins its chain and the goroutine then loses its CAS.
	// A revert that ran releases its entry after it unlocks ifRevertMu,
	// so a POST in that gap finds a spent entry (done set) whose chain
	// is over: the slot may have moved since, through a flap or a plain
	// POST, and must be snapshotted. oldDone was read before
	// cancelRevertLocked set done.
	// Nor from another device's timer left on this IP.
	inherited := superseding && !oldDone && old.owner == owner
	if inherited {
		rt.revertTo = old.revertTo
	}
	pending[key] = rt
	sm.revertCounterFor(key.ip).Add(1)
	return rt, inherited, nil
}

// releaseAutoRevert removes key's entry and gives its slot back, but only
// if the entry is still rt: a superseded goroutine must neither remove its
// successor nor free the slot its successor holds.
func (sm *SimulatorManager) releaseAutoRevert(key revertKey, rt *revertTimer) {
	sm.revertMu.Lock()
	defer sm.revertMu.Unlock()
	sm.releaseRevertLocked(key, rt)
}

// releaseRevertLocked deletes key's entry if it is still rt, and drops the
// device's inner map once it is empty. Caller holds revertMu.
func (sm *SimulatorManager) releaseRevertLocked(key revertKey, rt *revertTimer) {
	pending := sm.revertTimers[key.ip]
	if pending[key] != rt {
		return
	}
	delete(pending, key)
	if len(pending) == 0 {
		delete(sm.revertTimers, key.ip)
	}
}

// abandonAutoRevert undoes a reservation whose goroutine never started,
// because a panic unwound mutateInterfaceState between reserveAutoRevert
// and runAutoRevert. It does what that goroutine's defer would have done:
// free the slot if the entry is still rt, drop the drain counter, and close
// `finished` for a drain that already claimed the entry.
func (sm *SimulatorManager) abandonAutoRevert(key revertKey, rt *revertTimer) {
	sm.revertMu.Lock()
	cancelRevertLocked(rt)
	sm.releaseRevertLocked(key, rt)
	sm.revertMu.Unlock()
	sm.revertCounterFor(key.ip).Add(-1)
	close(rt.finished)
}

// runAutoRevert starts the goroutine for a timer reserveAutoRevert
// returned. It reverts the leaf to rt.revertTo when the timer fires, unless a
// canceller got there first. serial is the device's ifRevertMu. The
// goroutine takes it after the timer fires and BEFORE its done CAS: a CAS
// won outside the lock would let a POST that holds the lock supersede this
// timer and then be overwritten by its stale revert.
func (sm *SimulatorManager) runAutoRevert(key revertKey, rt *revertTimer, state *InterfaceState, serial *sync.Mutex) {
	ip, ifIndex, isOper, revertTo := key.ip, key.ifIndex, key.isOper, rt.revertTo
	counter := sm.revertCounterFor(ip)
	// Arm the timer now that the mutation is out. A sweep may already have
	// cancelled this entry (done set under the same lock); the check skips
	// arming a timer nobody acts on. Arming it anyway would be harmless: the
	// goroutine finds `stop` closed, or loses its CAS on `done`.
	sm.revertMu.Lock()
	if !rt.done.Load() {
		rt.timer.Reset(rt.delay)
	}
	sm.revertMu.Unlock()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("interface_state: auto-revert goroutine panic (recovered): %v (ip=%s ifIndex=%d)", r, ip, ifIndex)
			}
			counter.Add(-1)
			sm.releaseAutoRevert(key, rt)
			// LAST: any state read this goroutine performed (notably the
			// global `manager` inside invalidateLLDPServedCache) precedes
			// this close in program order. A waiter on `finished` is
			// therefore ordered after it, and so is a drain whose locked
			// sweep found the entry already released (#417).
			close(rt.finished)
		}()
		select {
		case <-rt.stop:
			// Cancelled by device.Stop, manager.Shutdown, or a
			// subsequent duration POST. No mutation, no broadcast.
			rt.done.Store(true)
			return
		case <-rt.timer.C:
		}
		if autoRevertFireProbe != nil {
			autoRevertFireProbe()
		}
		// Unlocks before the deferred release and close(finished) above.
		serial.Lock()
		defer serial.Unlock()
		// CAS-style "this goroutine wins". If a canceller arrived in
		// the cancel-after-fire window and set `done` first, the
		// mutation is no longer authoritative — bail.
		if !rt.done.CompareAndSwap(false, true) {
			return
		}
		// The admin revert goes through the same funnel as the POST did, so
		// oper follows the RESTORED admin value rather than staying where the
		// cascade (or a flap in between) left it.
		if isOper {
			// revertTo is the LINK value captured at POST time (see
			// mutateInterfaceState), so this restores what was found rather
			// than what was observable.
			if res, evts := state.SetLinkState(ifIndex, revertTo); res != LinkUnchanged {
				sm.publishStateChanges(ip, state, ifIndex, evts)
			}
		} else {
			sm.publishStateChanges(ip, state, ifIndex, state.ApplyAdminStatus(ifIndex, revertTo))
		}
	}()
}

// cancelRevertLocked cancels rt so its goroutine exits without mutating:
// the timer is stopped, `done` pre-empts a goroutine already past its
// select (its CAS then fails and it skips SetLinkState / ApplyAdminStatus),
// and closeStop wakes one still waiting. Caller holds revertMu.
func cancelRevertLocked(rt *revertTimer) {
	rt.timer.Stop()
	rt.done.Store(true)
	rt.closeStop()
}

// cancelAutoRevertsForDevice cancels every pending auto-revert timer
// for the given device IP. Called from `device.Stop()` so a deleted
// device's pending timers don't fire on an orphaned state engine.
// Each entry is cancelled and removed under revertMu, so its slot is free
// at once; a goroutine already past its select either (a) sees the CAS
// loss and bails without mutating, or (b) ran to completion before cancel
// reached it and already released its entry. The per-device goroutine
// counter is decremented by the goroutine on exit.
//
// Deliberately NON-BLOCKING: the fired path takes device.mu.RLock via
// the Broadcast notify hook, so awaiting exit here would be a deadlock
// shape for device teardown. A caller that needs "cancelled AND
// exited" (test teardown) uses awaitAutoRevertsForDevice instead.
func (sm *SimulatorManager) cancelAutoRevertsForDevice(ip string) {
	sm.revertMu.Lock()
	defer sm.revertMu.Unlock()
	for _, rt := range sm.revertTimers[ip] {
		cancelRevertLocked(rt)
	}
	delete(sm.revertTimers, ip)
}

// awaitAutoRevertsForDevice cancels every pending auto-revert timer for
// the given device IP and BLOCKS until every goroutine it claimed has
// exited — "cancel means exited" (#417). For quiescent callers only
// (test teardown before restoring swapped process-global state): no
// concurrent duration POST for the same device may race the sweep.
// NOT for device.Stop() — see cancelAutoRevertsForDevice.
//
// The sweep CLAIMS entries under revertMu. Exactly one party removes each
// entry: this drain or the goroutine's deferred releaseAutoRevert. If
// the drain wins it awaits that timer's `finished` (closed last in the
// goroutine's defer, so the wait means fully exited). If the goroutine
// won, the entry's absence is itself the ordering proof: the goroutine's
// last shared read precedes its locked release in program order, and the
// mutex orders the drain's locked sweep after that release. A goroutine
// whose entry was REPLACED by a superseding POST is reachable through
// neither route. The per-device counter barrier at the end covers it.
// Either way, everything every goroutine read is ordered before this
// function returns. The lock is released before any wait.
func (sm *SimulatorManager) awaitAutoRevertsForDevice(ip string) {
	var claimed []*revertTimer
	sm.revertMu.Lock()
	for _, rt := range sm.revertTimers[ip] {
		cancelRevertLocked(rt)
		claimed = append(claimed, rt)
	}
	delete(sm.revertTimers, ip)
	sm.revertMu.Unlock()
	for _, rt := range claimed {
		<-rt.finished
	}
	// The map cannot cover a goroutine whose entry was replaced by a
	// superseding POST, because its revertTimer is unreachable from the sweep.
	// The per-device counter can: every goroutine decrements it in its
	// defer, after its last read of process-global state, and an atomic
	// Load observing zero is ordered after those decrements. Under the
	// quiescent contract the counter only drains, so this terminates as
	// soon as the last superseded goroutine exits. Such a goroutine was
	// cancelled while it waited, in its select or queued on ifRevertMu
	// after its timer fired, so it loses its CAS and mutates nothing. A
	// fired revert that won its CAS holds ifRevertMu until its mutation is
	// done, so no POST replaces its entry mid-fire.
	counter := sm.revertCounterFor(ip)
	for counter.Load() > 0 {
		time.Sleep(200 * time.Microsecond)
	}
}

// cancelAllAutoReverts cancels every pending timer. Called from
// `manager.Shutdown()`. Same correctness story as
// `cancelAutoRevertsForDevice`.
func (sm *SimulatorManager) cancelAllAutoReverts() {
	sm.revertMu.Lock()
	count := 0
	for _, pending := range sm.revertTimers {
		for _, rt := range pending {
			cancelRevertLocked(rt)
			count++
		}
	}
	sm.revertTimers = nil
	sm.revertMu.Unlock()
	if count > 0 {
		log.Printf("interface_state: cancelled %d pending auto-revert timers on shutdown", count)
	}
}

func containsInt(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// setOperStatusHandler implements POST /api/v1/devices/{ip}/interfaces/{ifIndex}/oper-status.
// Body: {"status":"UP"|"DOWN"|"TESTING", "duration":"<go-duration>"?}.
//
// IT SETS THE LINK STATE. ifOperStatus is derived from (admin, link), so on an
// interface whose admin-status is down or testing the request is ACCEPTED and
// MASKED: the link moves, the observable oper-status does not, and raising
// admin later surfaces the stored link with no further request. The 202 body
// reports `masked: true` for that case — a caller must never have to infer a
// masked effect from a read that shows nothing.
//
// Masking rather than refusing (409) is deliberate: the caller is simulating a
// cable and the device is the thing masking it, so refusing would make this
// endpoint's contract depend on another leaf and would remove a legitimate
// harness sequence (stage a fault, then unshut the port).
//
// The path keeps the name `oper-status` — the leaf a caller is trying to move,
// not the leaf it writes. A rename to `link-state` is deferred until the link
// value gains a read surface; see the change's design notes.
//
// Returns 202 Accepted with a stateChangeOutcome on success. 404 for unknown
// device, 400 for unknown ifIndex / malformed body / unsupported status,
// 429 for a `duration` POST on a new (ifIndex, leaf) when the device already
// holds maxRevertTimersPerDevice pending reverts (nothing is applied),
// 503 if the state engine is not initialised for this device.
func setOperStatusHandler(w http.ResponseWriter, r *http.Request) {
	handleSetInterfaceStatus(w, r, true)
}

// setAdminStatusHandler implements POST /api/v1/devices/{ip}/interfaces/{ifIndex}/admin-status.
// Same shape and semantics as the oper-status handler; mutates admin-status.
func setAdminStatusHandler(w http.ResponseWriter, r *http.Request) {
	handleSetInterfaceStatus(w, r, false)
}

func handleSetInterfaceStatus(w http.ResponseWriter, r *http.Request, isOper bool) {
	vars := mux.Vars(r)
	ip := vars["ip"]
	ifIndex, err := strconv.Atoi(vars["ifIndex"])
	if err != nil || ifIndex <= 0 || ifIndex > maxIfIndexREST {
		sendErrorResponse(w, fmt.Sprintf("invalid ifIndex %q (must be in [1, %d])", vars["ifIndex"], maxIfIndexREST), http.StatusBadRequest)
		return
	}

	target, revertAfter, err := parseStateChangeRequest(w, r, isOper)
	if err != nil {
		// Distinguish payload-too-large (413) from generic 400.
		if strings.Contains(err.Error(), "payload too large") {
			sendErrorResponse(w, err.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		sendErrorResponse(w, err.Error(), http.StatusBadRequest)
		return
	}

	outcome, err := manager.mutateInterfaceState(ip, ifIndex, isOper, target, revertAfter)
	if err != nil {
		var idxErr *ErrIfStateIfIndexInvalid
		switch {
		case errors.Is(err, ErrIfStateDeviceNotFound):
			sendErrorResponse(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, ErrIfStateRevertCapExceeded):
			sendErrorResponse(w, err.Error(), http.StatusTooManyRequests)
		case errors.As(err, &idxErr):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":          idxErr.Error(),
				"validIfIndexes": idxErr.Valid,
			})
		default:
			sendErrorResponse(w, err.Error(), http.StatusServiceUnavailable)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(outcome)
}
