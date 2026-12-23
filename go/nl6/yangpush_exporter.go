/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"context"
	"fmt"
	"net"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// ypTimer is the part of a timer the run loop uses. Tests substitute a fake
// driven by a manual clock.
type ypTimer interface {
	C() <-chan time.Time
	ResetAt(at time.Time)
	Stop()
}

type ypRealTimer struct {
	t     *time.Timer
	clock func() time.Time
}

func (r *ypRealTimer) C() <-chan time.Time  { return r.t.C }
func (r *ypRealTimer) ResetAt(at time.Time) { r.t.Reset(at.Sub(r.clock())) }
func (r *ypRealTimer) Stop()                { r.t.Stop() }

// YangPushExporter streams the subscriptions of one device to a collector
// over UDP-notif, as its type's publisher description says. One goroutine per
// device owns the socket, the periodic timers and the state listener, so the
// message id needs no locking.
//
// The device keeps its own schedule inside a load-test scenario. A scenario
// that claims the device installs scenPart, and gate then decides per message
// whether it is sent and how it is counted. No scenario emitter exists for
// this protocol.
type YangPushExporter struct {
	dev       *DeviceSimulator
	collector string
	segSize   int
	pub       *ypPublisher
	pubID     uint32
	clock     func() time.Time
	newTimer  func() ypTimer
	subs      []ypSub
	conn      net.Conn

	// Run-loop state, touched only by the run goroutine.
	msgID   uint32 // messages sent so far, over all subscriptions
	patchID uint64 // change-updates sent so far; run goroutine only
	started bool
	twins   operTwins // admin events whose oper twin is still to come

	stop chan struct{}
	// reset asks the run loop for the start burst again. One slot, so requests
	// made before the loop reads collapse into one burst.
	reset     chan struct{}
	stopOnce  sync.Once
	startOnce sync.Once
	wg        sync.WaitGroup

	messagesSent       atomic.Uint64
	segmentsSent       atomic.Uint64
	sendFailures       atomic.Uint64
	stateEventsDropped atomic.Uint64
	fidelitySuppressed atomic.Uint64
	countersPersisted  sync.Once

	// scenPart is the scenario participation handle, nil unless a yang-push
	// scenario claimed this device. The controller stores it, the run
	// goroutine loads it once per gate call.
	scenPart atomic.Pointer[scenarioPart]
}

// NewYangPushExporter opens the device's UDP-notif socket: bound to the device
// IP inside its netns and connected to the collector, so the source address is
// the one NetGauze later dials for NETCONF and ICMP port-unreachable surfaces as
// a send failure. A bind failure is an error; there is no shared-socket fallback.
func NewYangPushExporter(dev *DeviceSimulator, cfg *DeviceYangPushConfig, clock func() time.Time) (*YangPushExporter, error) {
	ip4 := dev.IP.To4()
	if ip4 == nil {
		return nil, fmt.Errorf("yang_push: device IP %v is not IPv4", dev.IP)
	}
	pub, ok := ypPublisherFor(dev)
	if !ok {
		return nil, fmt.Errorf("yang_push: device type %q cannot stream YANG-Push (only %s can)", dev.resourceFile, ypPublisherTypes())
	}
	segSize := cfg.SegmentSize
	if segSize == 0 {
		segSize = defaultYangPushSegmentSize
	}
	conn, err := dialYangPush(dev, cfg.Collector)
	if err != nil {
		return nil, fmt.Errorf("yang_push: socket for %s to %s: %w", dev.IP, cfg.Collector, err)
	}
	e := &YangPushExporter{
		dev:       dev,
		collector: cfg.Collector,
		segSize:   segSize,
		pub:       pub,
		pubID:     pub.PublisherID(ip4),
		clock:     clock,
		subs:      pub.Subs,
		conn:      conn,
		twins:     operTwins{},
		stop:      make(chan struct{}),
		reset:     make(chan struct{}, 1),
	}
	e.newTimer = func() ypTimer {
		t := time.NewTimer(time.Hour)
		t.Stop()
		return &ypRealTimer{t: t, clock: clock}
	}
	return e, nil
}

// dialYangPush opens the connected UDP socket bound to the device IP, inside
// the device's netns when it has one (without: tests, -no-namespace). The
// source address is what NetGauze dials for NETCONF, so a failed bind is an
// error and there is no unbound fallback.
func dialYangPush(dev *DeviceSimulator, collector string) (net.Conn, error) {
	local := &net.UDPAddr{IP: dev.IP}
	if dev.netNamespace != nil {
		ctx, cancel := context.WithTimeout(context.Background(), deviceDialTimeout)
		defer cancel()
		return dev.netNamespace.DialContextInNamespace(ctx, "udp4", collector, local)
	}
	raddr, err := net.ResolveUDPAddr("udp4", collector)
	if err != nil {
		return nil, err
	}
	return net.DialUDP("udp4", local, raddr)
}

// ypClearSocketError discards the error pending on a connected socket. The
// kernel reports an ICMP port-unreachable on the NEXT write, which is then not
// sent, so a stale one costs a message that had a listener. A conn that is not
// a socket (a test wrapper) has none.
func ypClearSocketError(c net.Conn) {
	sc, ok := c.(syscall.Conn)
	if !ok {
		return
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return
	}
	// Reading SO_ERROR clears it. There is nothing to do about a failure.
	_ = rc.Control(func(fd uintptr) {
		_, _ = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_ERROR)
	})
}

// Subscriptions lists the subscriptions this device serves, for the NETCONF
// subscriptions answer.
func (e *YangPushExporter) Subscriptions() []ypSub {
	out := make([]ypSub, len(e.subs))
	copy(out, e.subs)
	return out
}

// Start launches the run goroutine. Calling it twice is a no-op.
func (e *YangPushExporter) Start() {
	e.startOnce.Do(func() {
		e.wg.Add(1)
		go e.run()
	})
}

// Close stops the run goroutine, waits for an in-flight send to finish and
// closes the socket. Idempotent and safe for concurrent callers.
func (e *YangPushExporter) Close() error {
	if e == nil {
		return nil
	}
	var err error
	e.stopOnce.Do(func() {
		e.startOnce.Do(func() {}) // a later Start must not launch the loop
		close(e.stop)
		e.wg.Wait()
		if e.conn != nil {
			err = e.conn.Close()
		}
	})
	return err
}

// Reset makes the device send its start burst again, as a publisher does when
// a configured receiver is reset (RFC 8639): for a collector that was not
// listening when the device first announced. It reports whether the device may
// speak now. If not, the burst goes out at the device's next unmuted activity.
// It never blocks and is safe from any goroutine, before Start and after Close.
func (e *YangPushExporter) Reset() bool {
	select {
	case e.reset <- struct{}{}:
	default:
	}
	return e.speaks(e.clock())
}

func (e *YangPushExporter) cycler() *IfCounterCycler {
	if e.dev.metricsCycler == nil {
		return nil
	}
	return e.dev.metricsCycler.ifCounters.Load()
}

func (e *YangPushExporter) run() {
	defer e.wg.Done()
	// The on-change subscription, when the type sends change-updates.
	var onChange ypSub
	listens := false
	if e.pub.ChangeUpdate != nil {
		if i := slices.IndexFunc(e.subs, func(s ypSub) bool { return !s.Periodic }); i >= 0 {
			onChange, listens = e.subs[i], true
		}
	}
	// Register before the sync-on-start snapshot, as gNMI ON_CHANGE does, so a
	// transition racing the snapshot is not lost.
	var sc chan StateChange
	if st := e.cycler().State(); st != nil && listens {
		sc = make(chan StateChange, onChangeBufferDepth)
		// A full listener drops its oldest event, counted here, so the latest
		// transition always goes out.
		st.AddListenerCounting(sc, &e.stateEventsDropped)
		defer st.RemoveListener(sc)
	}
	// Send and count the start messages before arming any timer. Tests wait
	// for the timers to be armed and then read the counters, so this order
	// is what makes those reads complete.
	e.ensureStarted()

	// One timer per periodic subscription, in Subs order.
	type periodicTimer struct {
		sub   ypSub
		timer ypTimer
		next  time.Time
	}
	var periodics []*periodicTimer
	for _, s := range e.subs {
		if !s.Periodic {
			continue
		}
		p := &periodicTimer{sub: s, timer: e.newTimer(), next: ypNextFire(s, e.clock())}
		defer p.timer.Stop()
		p.timer.ResetAt(p.next)
		periodics = append(periodics, p)
	}
	fire := func(p *periodicTimer) {
		obs := p.next
		e.ensureStarted()
		e.emitAll(e.clock(), ypSend{sub: p.sub.ID, kind: ypKindPushUpdate, cause: journalCausePeriodic},
			func() [][]byte { return e.pub.PushUpdate(e, p.sub, obs) })
		p.next = ypNextFire(p.sub, later(obs, e.clock()))
		p.timer.ResetAt(p.next)
	}

	// On-change dampening (RFC 8641): after a change-update, further changes
	// are collected for the dampening period and go out as one update when it
	// ends. A type without change-updates arms no dampening timer.
	var dampC <-chan time.Time
	var damp ypTimer
	if listens {
		damp = e.newTimer()
		defer damp.Stop()
		dampC = damp.C()
	}
	dampening := time.Duration(onChange.DampeningCs) * 10 * time.Millisecond
	inWindow := false
	pending := map[int]struct{}{}
	openWindow := func() {
		inWindow = true
		damp.ResetAt(e.clock().Add(dampening))
	}

	// The number of periodic timers differs per type, so the loop selects
	// with reflect.Select. Cases 0 to 3 are fixed, one per periodic timer
	// follows. A nil channel never fires.
	const (
		caseStop = iota
		caseEvent
		caseDamp
		caseReset
		casePeriodic
	)
	cases := []reflect.SelectCase{
		caseStop:  {Dir: reflect.SelectRecv, Chan: reflect.ValueOf(e.stop)},
		caseEvent: {Dir: reflect.SelectRecv, Chan: reflect.ValueOf(sc)},
		caseDamp:  {Dir: reflect.SelectRecv, Chan: reflect.ValueOf(dampC)},
		caseReset: {Dir: reflect.SelectRecv, Chan: reflect.ValueOf(e.reset)},
	}
	for _, p := range periodics {
		cases = append(cases, reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(p.timer.C())})
	}

	for {
		chosen, recv, _ := reflect.Select(cases)
		switch chosen {
		case caseStop:
			return
		case caseEvent:
			evt := recv.Interface().(StateChange)
			if e.twins.twin(evt) {
				continue
			}
			e.ensureStarted()
			if inWindow {
				if !e.gateEvent(e.clock()) {
					continue
				}
				pending[evt.IfIndex] = struct{}{}
				continue
			}
			evts := []StateChange{evt}
			s := ypSend{sub: onChange.ID, kind: ypKindChangeUpdate, cause: journalCauseStateChange,
				ifaces: func() []JournalInterface { return e.journalInterfaces(evts) }}
			if e.emit(e.clock(), s, func() []byte { return e.pub.ChangeUpdate(e, onChange, evts, evt.At) }) {
				openWindow()
			}
		case caseDamp:
			// Take what is already queued, so a change that raced the timer
			// belongs to this period and not to the next.
			for n := len(sc); n > 0; n-- {
				select {
				case evt := <-sc:
					if e.twins.twin(evt) {
						continue
					}
					if !e.gateEvent(e.clock()) {
						continue
					}
					pending[evt.IfIndex] = struct{}{}
				default:
				}
			}
			inWindow = false
			if len(pending) == 0 {
				continue
			}
			idxs := make([]int, 0, len(pending))
			for idx := range pending {
				idxs = append(idxs, idx)
			}
			sort.Ints(idxs)
			clear(pending)
			obs := e.clock()
			// Read once, so the row names the states the message carries.
			evts := e.currentStates(idxs, obs)
			s := ypSend{sub: onChange.ID, kind: ypKindChangeUpdate, cause: journalCauseStateChange,
				ifaces: func() []JournalInterface { return e.journalInterfaces(evts) }}
			if e.emit(obs, s, func() []byte { return e.pub.ChangeUpdate(e, onChange, evts, obs) }) {
				openWindow()
			}
		case caseReset:
			// The error of the last push to a dead collector port is still
			// pending and would refuse the first message of this burst.
			ypClearSocketError(e.conn)
			e.started = false
			e.ensureStarted()
		default:
			fire(periodics[chosen-casePeriodic])
		}
	}
}

// ypInWindow reports whether a claimed device may send at now. It is the
// scenario gate, closed one step earlier at the end: the report states T1
// truncated to milliseconds. The envelope event-time has milliseconds on the
// NE8000 and nanoseconds on the 6WIND, and either way a message in the last
// partial millisecond before T1 would carry an event-time at or after the
// reported T1. A receiver that selects [T0,T1) by event-time would not
// count it, and the run would show a loss that did not happen.
//
// It also has a lower bound, which the scenario gate lacks. A caller reads the
// clock before it loads the gate, so Start can publish the window in between.
// A message with an event-time before the reported T0 is refused.
//
// An early stop cannot be handled here, because the message is already sent.
// finishLabelled reports a T1 that covers it.
func ypInWindow(part *scenarioPart, now time.Time) bool {
	if part.decide(sourceScenario, now) != gateProceed {
		return false
	}
	gs := part.gate.Load()
	if gs == nil {
		return false
	}
	ms := now.Truncate(time.Millisecond)
	return !ms.Before(gs.t0.Truncate(time.Millisecond)) && ms.Before(gs.t1.Truncate(time.Millisecond))
}

// speaks reports whether the device may send at now, without counting. A
// device no scenario claimed speaks unless fidelity mutes it. A claimed device
// speaks inside the scenario window only.
func (e *YangPushExporter) speaks(now time.Time) bool {
	if part := e.scenPart.Load(); part != nil {
		return ypInWindow(part, now)
	}
	return !fidelityMutesBackground(sourceBackground)
}

// gate decides whether one message goes out at now, and counts it. When ok,
// the caller sends the message and reports the result through done. A refused
// message is not sent and takes no message id. It counts as suppressed or
// dropped, never as emitted or sent. emit builds a message only after its
// gate lets it out. emitAll builds all pages of a push once the first is let
// out, so a later page the gate refuses was built but is not sent.
//
// For a claimed device it follows the gNMI dial-out gate for the decision and
// syslog for the write: the drain admit is held across all segments, and the
// ledger bucket is chosen when the last write returned.
func (e *YangPushExporter) gate(now time.Time) (ok bool, done func(sent bool)) {
	part := e.scenPart.Load()
	if part == nil {
		if fidelityMutesBackground(sourceBackground) {
			e.fidelitySuppressed.Add(1)
			return false, nil
		}
		return true, func(bool) {}
	}
	if !ypInWindow(part, now) {
		part.ledger.backgroundSuppressed.Add(1)
		return false, nil
	}
	if !part.drain.admit() {
		part.ledger.countUnsent(&part.ledger.dropped, 1)
		return false, nil
	}
	part.ledger.emitted.Add(1)
	return true, func(sent bool) {
		if sent {
			part.bucketFor(part.now()).Add(1)
		} else {
			part.ledger.sendFailures.Add(1)
		}
		part.drain.leave()
	}
}

// gateEvent decides whether a state change is collected for the dampening
// period. A change that arrives while the device is silent is dropped, so it
// cannot go out later with an old state.
func (e *YangPushExporter) gateEvent(now time.Time) bool {
	part := e.scenPart.Load()
	if part == nil {
		if fidelityMutesBackground(sourceBackground) {
			e.fidelitySuppressed.Add(1)
			return false
		}
		return true
	}
	if !ypInWindow(part, now) {
		part.ledger.backgroundSuppressed.Add(1)
		return false
	}
	return true
}

// ensureStarted sends a subscription-started notification per subscription,
// then the sync push-update of each SyncAtStart subscription. This start burst
// goes out at the first moment the device may speak (fidelity off, or inside
// the window of the scenario that claimed it) and again after a Reset. Each
// message is gated and counted on its own. If the gate refuses one, the rest
// is not sent and the whole burst is sent again at the device's next
// activity.
func (e *YangPushExporter) ensureStarted() {
	now := e.clock()
	if e.started || !e.speaks(now) {
		return
	}
	for _, s := range e.subs {
		if !e.emit(now, ypSend{sub: s.ID, kind: ypKindSubscriptionStarted, cause: journalCausePeriodic},
			func() []byte { return e.pub.SubscriptionStarted(e, s) }) {
			return
		}
	}
	for _, s := range e.subs {
		if !s.SyncAtStart {
			continue
		}
		if !e.emitAll(now, ypSend{sub: s.ID, kind: ypKindPushUpdate, cause: journalCausePeriodic},
			func() [][]byte { return e.pub.PushUpdate(e, s, now) }) {
			return
		}
	}
	e.started = true
}

// ypSend describes one push for the send journal.
type ypSend struct {
	sub    uint32                    // subscription id
	kind   string                    // ypKindSubscriptionStarted | ypKindPushUpdate | ypKindChangeUpdate
	cause  string                    // journalCausePeriodic | journalCauseStateChange
	ifaces func() []JournalInterface // nil unless kind is ypKindChangeUpdate; called only while recording
}

// The notification kinds a journal row names.
const (
	ypKindSubscriptionStarted = "subscription-started"
	ypKindPushUpdate          = "push-update"
	ypKindChangeUpdate        = "push-change-update"
)

// emit sends one push if the gate lets it out, and reports whether it was
// let out. The contents are built only then.
func (e *YangPushExporter) emit(eventTime time.Time, s ypSend, contents func() []byte) bool {
	ok, done := e.gate(eventTime)
	if !ok {
		return false
	}
	done(e.send(eventTime, s, contents()))
	return true
}

// emitAll sends the messages of one push, each gated and counted on its own,
// and reports whether every one was let out. It stops at the first refusal:
// the rest of the push is not sent. messages runs only after the first message
// passes the gate, and must return at least one message.
func (e *YangPushExporter) emitAll(eventTime time.Time, s ypSend, messages func() [][]byte) bool {
	ok, done := e.gate(eventTime)
	if !ok {
		return false
	}
	for i, contents := range messages() {
		if i > 0 {
			if ok, done = e.gate(eventTime); !ok {
				return false
			}
		}
		done(e.send(eventTime, s, contents))
	}
	return true
}

// send frames one message and reports whether every
// segment was written. Message id and envelope sequence-number are the same
// counter. It is one counter per device over all its subscriptions and starts
// at 1, as in the IETF 127 capture. The IETF 125 capture counted per
// subscription from 0. A failed segment aborts the rest of the message; the id
// stays consumed. While the journal records, the message is one row, sent or
// send-failed, named by s.
func (e *YangPushExporter) send(eventTime time.Time, s ypSend, contents []byte) bool {
	e.msgID++
	id := e.msgID
	sysName := gnmiDeviceSysName(e.dev)
	payload := encodeEnvelope(e.pub.Timestamp(eventTime), sysName, uint64(id), contents)
	sent := true
	for _, seg := range udpNotifFrame(e.pubID, id, payload, e.segSize, e.pub.FirstSegShortfall(id)) {
		if _, err := e.conn.Write(seg); err != nil {
			e.sendFailures.Add(1)
			sent = false
			break
		}
		e.segmentsSent.Add(1)
	}
	if sent {
		e.messagesSent.Add(1)
	}
	if journal.Recording() {
		outcome := journalSendFailed
		if sent {
			outcome = journalSent
		}
		// Copies, so only a recorded send moves them to the heap.
		sub, msgID := s.sub, id
		row := JournalRow{
			Device:    e.dev.IP.String(),
			SysName:   sysName,
			Protocol:  journalProtoYangPush,
			Collector: e.collector,
			Cause:     s.cause,
			Outcome:   outcome,
			ID:        JournalID{SubscriptionID: &sub, Kind: s.kind, MessageID: &msgID},
		}
		if s.ifaces != nil {
			row.ID.Interfaces = s.ifaces()
		}
		journal.Record(row)
	}
	return sent
}

// journalInterfaces names the interfaces of a change-update for its journal
// row: each with the name the message carries and the IF-MIB labels of the
// state it carries.
func (e *YangPushExporter) journalInterfaces(evts []StateChange) []JournalInterface {
	out := make([]JournalInterface, 0, len(evts))
	for _, evt := range evts {
		out = append(out, JournalInterface{
			IfIndex:     evt.IfIndex,
			IfName:      devIfDescr(e.dev, evt.IfIndex),
			AdminStatus: ifMIBStatusLabel(evt.Admin),
			OperStatus:  ifMIBStatusLabel(evt.Oper),
		})
	}
	return out
}

// row reads the ietf-interfaces source values of one interface at obs.
func (e *YangPushExporter) row(idx int, obs time.Time) iosxeRow {
	return buildIosxeRow(e.dev, e.cycler(), idx, obs)
}

// entry converts a row into the leaves nl6 serves for that interface.
func (e *YangPushExporter) entry(row iosxeRow) ypIface {
	unknown, _ := strconv.ParseUint(lookupIfColumn(e.dev, ifTablePrefix+"15.", row.IfIndex), 10, 32)
	// The whole topology link label, which SNMP serves cut to 64 octets as
	// ifAlias, else the ifAlias in the device profile.
	alias := e.linkAlias(row.IfIndex)
	if alias == "" {
		alias = lookupIfColumn(e.dev, ifAliasPrefix, row.IfIndex)
	}
	ifc := ypIfaceFrom(row, lookupIfType(e.dev, row.IfIndex), uint32(unknown), alias)
	st := e.cycler().State()
	if parent := st.Parent(row.IfIndex); parent != 0 {
		ifc.LowerLayerIf = []string{devIfDescr(e.dev, parent)}
	}
	for _, child := range st.Children(row.IfIndex) {
		ifc.HigherLayerIf = append(ifc.HigherLayerIf, devIfDescr(e.dev, child))
	}
	return ifc
}

// linkAlias is the whole topology link label of the port, or "" without a
// resolvable link, for the run goroutine. DeleteDevice holds the
// manager write lock while Close waits for this goroutine, so the peer lookup
// must not block on that lock. It polls for the lock and gives up when the
// exporter stops.
func (e *YangPushExporter) linkAlias(ifIndex int) string {
	mgr := lldpManager()
	if mgr == nil {
		return ""
	}
	name, port, ok := linkPeer(mgr, e.dev, ifIndex, func(ip string) *DeviceSimulator {
		for !mgr.mu.TryRLock() {
			select {
			case <-e.stop:
				return nil
			default:
				time.Sleep(time.Millisecond)
			}
		}
		defer mgr.mu.RUnlock()
		return mgr.devicesByIP[ip]
	})
	if !ok {
		return ""
	}
	return linkLabel(name, port)
}

// interfaces reads every interface at obs, in ascending ifIndex order.
func (e *YangPushExporter) interfaces(obs time.Time) []ypIface {
	idxs := e.cycler().SortedIfIndices()
	out := make([]ypIface, 0, len(idxs))
	for _, idx := range idxs {
		out = append(out, e.entry(e.row(idx, obs)))
	}
	return out
}

// currentStates returns the state of each interface in idxs as an event at
// now, the form ChangeUpdate takes for the update that ends a dampening
// period. An index the state engine does not hold is left out.
func (e *YangPushExporter) currentStates(idxs []int, now time.Time) []StateChange {
	st := e.cycler().State()
	evts := make([]StateChange, 0, len(idxs))
	for _, idx := range idxs {
		snap := st.Snapshot(idx)
		if !snap.Found {
			continue
		}
		evts = append(evts, StateChange{IfIndex: idx, Admin: snap.Admin, Oper: snap.Oper, LastChangeNs: snap.LastChangeNs, At: now})
	}
	return evts
}

// nextPatchID numbers the change-updates of this device from 0. Only the run
// goroutine calls it.
func (e *YangPushExporter) nextPatchID() uint64 {
	id := e.patchID
	e.patchID++
	return id
}

// ypNextFire is the first instant strictly after t on subscription s's grid
// (anchor + offset + k*period).
func ypNextFire(s ypSub, t time.Time) time.Time {
	base := s.Anchor.Add(s.Offset)
	period := time.Duration(s.PeriodCs) * 10 * time.Millisecond
	if t.Before(base) {
		return base
	}
	return base.Add((t.Sub(base)/period + 1) * period)
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
