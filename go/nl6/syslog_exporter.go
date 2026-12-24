/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

// Per-device syslog exporter.
//
// One SyslogExporter per DeviceSimulator owns the device's UDP socket and a
// shared SyslogEncoder. The scheduler calls Fire() to emit a scheduled
// message; the HTTP endpoint also calls Fire() for on-demand sends.
//
// This is intentionally simpler than TrapExporter: UDP syslog is fire-and-
// forget (no INFORM analog), so there is no pending-state map, no ack
// reader goroutine, no retry loop, and no request-id counter. Everything
// happens inline on the Fire() call path.
//
// Design references: design.md §D7 (per-device UDP source), §D8 (encoder
// interface). See specs/syslog-export/spec.md for SHALL requirements.

package main

import (
	"bytes"
	"context"
	"log"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// SyslogStats holds cumulative counters for a SyslogExporter. Fields are
// atomic so they're safe to read concurrently with Fire.
type SyslogStats struct {
	// Sent counts every datagram successfully written to the wire.
	Sent atomic.Uint64
	// SendFailures counts Fire invocations that failed to write (encoder
	// error, UDP write error, closed socket, etc.).
	SendFailures atomic.Uint64
}

// SyslogExporter is owned by one DeviceSimulator. Construct via
// NewSyslogExporter and call SetConn once the per-device UDP socket has
// been bound inside the device's network namespace. Close releases the
// socket and marks the exporter as closing (subsequent Fire calls no-op).
type SyslogExporter struct {
	deviceIP     net.IP
	encoder      SyslogEncoder
	collectorStr string       // canonical "host:port" for status aggregation keying
	format       SyslogFormat // wire format this exporter is emitting

	// countersPersisted ensures SimulatorManager.persistSyslogCounters adds
	// this exporter's counters into the simulator-wide aggregate at most
	// once. Both device.Stop / stopListenersOnly and StopSyslogExport can
	// invoke persistence; the sync.Once makes it race-free without
	// per-callsite locking.
	countersPersisted sync.Once

	// firstEncodeErr gates the resolve and encode failure log to one line per
	// exporter (logFirstEncodeErr), as on the trap exporter.
	firstEncodeErr sync.Once

	// transportKind names the transport for status aggregation. Derived at
	// construction so the status path never type-switches on the transport.
	transportKind SyslogTransportKind

	// transport carries the encoded message to the collector. Everything
	// above it in this type is transport-independent; see syslog_transport.go.
	transport SyslogTransport

	// scenPart is this device's participation handle in the active
	// load-test scenario (nil = not participating; every fire path then
	// behaves exactly as without the scenario subsystem — FR18). Installed
	// at arm, atomically nil-swapped at teardown; fire paths load it ONCE
	// per fire and tolerate nil (architecture D3). It lives on the
	// exporter — the producer site — so the hot path needs no device
	// backref or map lookup.
	scenPart atomic.Pointer[scenarioPart]

	// writeOverride, when non-nil, replaces writeDatagram — the in-memory
	// transport seam for synctest-bubble tests (network I/O is not
	// virtualized inside bubbles). Test-only; nil in production.
	writeOverride func(pdu []byte) error

	// sysName is the device's SNMP sysName.0 value, captured once at
	// construction. Pre-flight 1.2 deferred the catalog-level caching
	// question to PR3 (device lifecycle wiring); for PR2 the value is
	// injected by the caller so the exporter never touches the SNMP stack.
	sysName string

	// model / serial / chassisID are Class 1 device-context fields
	// captured at construction (stable for the device's lifetime).
	// Consumed by `{{.Model}}` / `{{.Serial}}` / `{{.ChassisID}}`
	// templates from the unified vocabulary.
	model     string
	serial    string
	chassisID string

	// ifIndexFn / ifNameFn return template-context values per fire.
	// ifIndexFn may be nil — in that case IfIndex = 0. ifNameFn receives
	// the index returned by ifIndexFn and yields the matching interface
	// name (empty if no mapping exists).
	ifIndexFn       func() int
	ifNameFn        func(ifIndex int) string
	ifAdminStatusFn func(ifIndex int) uint8

	startTime time.Time
	stats     *SyslogStats

	closing atomic.Bool
}

// SyslogExporterOptions bundles per-device exporter configuration.
type SyslogExporterOptions struct {
	DeviceIP     net.IP
	Encoder      SyslogEncoder
	Collector    *net.UDPAddr
	CollectorStr string       // canonical "host:port"; used for status aggregation key
	Format       SyslogFormat // wire format; used for status aggregation key
	SharedConn   *net.UDPConn // fallback; may be nil
	// TransportKind names Transport for status aggregation. Required whenever
	// Transport is set: without it every injected transport reports as the
	// same kind, and a TLS fleet would show up as plaintext.
	TransportKind SyslogTransportKind
	// Transport, when set, is used verbatim and Collector/SharedConn are
	// ignored. Left unset — the case every existing caller takes — a
	// udpTransport is built from them, so the datagram path is unchanged.
	Transport SyslogTransport
	SysName   string // device's sysName.0 value — empty falls back to DeviceIP at encode time
	// Class 1 device-context fields. Constant for the device's lifetime;
	// consumed by `{{.Model}}` / `{{.Serial}}` / `{{.ChassisID}}` in the
	// unified template vocabulary.
	Model     string
	Serial    string
	ChassisID string
	// BootTime is the device's boot instant, which `{{.Uptime}}` counts from
	// (nl6#1031). Zero means the exporter's construction.
	BootTime  time.Time
	IfIndexFn func() int
	IfNameFn  func(ifIndex int) string
	// IfAdminStatusFn returns the IF-MIB admin status of ifIndex (AdminUp
	// or AdminDown); the context spells it up(1) or down(2). If nil every
	// interface reads up(1).
	IfAdminStatusFn func(ifIndex int) uint8
}

// NewSyslogExporter builds a SyslogExporter. The per-device conn is not
// opened here — callers call SetConn once the socket is bound inside the
// device's netns (see openSyslogConnForDevice below).
//
// Panics on invalid options (nil/zero DeviceIP, nil Collector). Matches the
// panic-on-misconfiguration style of NewSyslogScheduler and NewTrapScheduler:
// these are programmer errors at construction time, not runtime faults.
func NewSyslogExporter(opts SyslogExporterOptions) *SyslogExporter {
	if len(opts.DeviceIP) == 0 {
		panic("NewSyslogExporter: DeviceIP required")
	}
	if opts.Collector == nil {
		panic("NewSyslogExporter: Collector required")
	}

	// The datagram path stays the default so every existing caller is
	// unaffected; an explicit Transport is how a non-datagram transport
	// (add-syslog-tcp) is supplied.
	transport := opts.Transport
	kind := opts.TransportKind
	if transport == nil {
		transport = newUDPTransport(opts.DeviceIP, opts.Collector, opts.CollectorStr, opts.SharedConn)
		kind = SyslogTransportUDP
	} else if kind == "" {
		// A caller that injects a transport without naming it would otherwise
		// report an empty transport in status. Default to the plaintext stream
		// kind, which is what every in-tree injector other than TLS uses.
		kind = SyslogTransportTCP
	}
	if opts.Encoder == nil {
		// Default to RFC 5424 so a constructor typo doesn't ship RFC 3164
		// by accident. In practice the manager always passes one explicitly.
		opts.Encoder = &RFC5424Encoder{}
	}
	if opts.IfIndexFn == nil {
		opts.IfIndexFn = func() int { return 0 }
	}
	if opts.IfNameFn == nil {
		opts.IfNameFn = func(int) string { return "" }
	}
	if opts.IfAdminStatusFn == nil {
		opts.IfAdminStatusFn = func(int) uint8 { return AdminUp }
	}
	return &SyslogExporter{
		deviceIP:        append(net.IP(nil), opts.DeviceIP...),
		encoder:         opts.Encoder,
		collectorStr:    opts.CollectorStr,
		format:          opts.Format,
		transport:       transport,
		transportKind:   kind,
		sysName:         opts.SysName,
		model:           opts.Model,
		serial:          opts.Serial,
		chassisID:       opts.ChassisID,
		ifIndexFn:       opts.IfIndexFn,
		ifNameFn:        opts.IfNameFn,
		ifAdminStatusFn: opts.IfAdminStatusFn,
		startTime:       bootOrNow(opts.BootTime),
		stats:           &SyslogStats{},
	}
}

// CollectorString returns the canonical "host:port" string identifying
// this exporter's destination. Used as the (collector, format) key for
// the shared-socket pool and the status-endpoint aggregate.
func (e *SyslogExporter) CollectorString() string { return e.collectorStr }

// Format returns the exporter's wire format (5424 or 3164). Used as the
// (collector, format) key for the status-endpoint aggregate.
func (e *SyslogExporter) Format() SyslogFormat { return e.format }

// TransportKind names this exporter's transport, for status aggregation.
func (e *SyslogExporter) TransportKind() SyslogTransportKind { return e.transportKind }

// SetConn installs the per-device UDP socket. Must be called before the
// exporter is registered with the scheduler if per-device source IPs are
// desired. Passing nil unsets the socket; subsequent Fire calls fall back
// to the shared socket if one was configured.
//
// If a previous conn was installed, it is closed here — callers do not
// need to close it themselves, and forgetting to would leak a file
// descriptor per rebind.
//
// This is DATAGRAM-SPECIFIC and survives the transport seam deliberately: it
// is the two-step construction the manager and the existing tests use (build
// the exporter, then hand it the socket bound inside the device's netns). On
// any other transport it is a no-op, because there is no per-device datagram
// socket to install.
func (e *SyslogExporter) SetConn(c *net.UDPConn) {
	if t, ok := e.transport.(*udpTransport); ok {
		t.setConn(c)
	}
}

// Stats returns a pointer to the exporter's atomic stats. The underlying
// counters are safe to read concurrently; the pointer is stable for the
// exporter's lifetime.
func (e *SyslogExporter) Stats() *SyslogStats { return e.stats }

// Fire emits one syslog message for the given catalog entry. Implements
// syslogFirer for the scheduler. Safe for concurrent calls and safe to
// call on a closing exporter (silently no-ops).
//
// overrides, when non-nil, force specific template field values (used by
// POST /api/v1/devices/{ip}/syslog). Returns an error only on encode or
// write failure; nil return implies a datagram reached the socket's
// send path (UDP transmission beyond that point is fire-and-forget).
func (e *SyslogExporter) Fire(entry *SyslogCatalogEntry, overrides map[string]string) error {
	return e.fireWithSource(entry, overrides, fireOrigin{src: sourceOnDemand}, -1)
}

// FireForInterface emits a syslog message for `entry` pinned to a SPECIFIC
// ifIndex — used by the state-change notify hook so a correlated link message
// names the interface that transitioned. Safe on a closing exporter; bypasses
// the global cap (state-driven link syslog).
func (e *SyslogExporter) FireForInterface(entry *SyslogCatalogEntry, ifIndex int) error {
	return e.fireWithSource(entry, nil, fireOrigin{src: sourceStateDriven, ifIndex: ifIndex}, ifIndex)
}

// FireForStateChange is FireForInterface for the state-change hook: the
// message carries the admin status the event itself reported, not a fresh
// engine read, so an auto-revert or a concurrent SET landing between the
// mutation and the fire cannot make the message contradict its event.
func (e *SyslogExporter) FireForStateChange(entry *SyslogCatalogEntry, evt StateChange) error {
	origin := fireOrigin{src: sourceStateDriven, ifIndex: evt.IfIndex, admin: evt.Admin, oper: evt.Oper}
	return e.fireWithSource(entry, map[string]string{"IfAdminStatus": adminStatusDisplay(evt.Admin)}, origin, evt.IfIndex)
}

// fireBackground is the background-scheduler entry point (wrapped at
// registration in syslog_manager.go) so scheduler-driven fires carry the
// background source flag for the scenario gate.
func (e *SyslogExporter) fireBackground(entry *SyslogCatalogEntry, overrides map[string]string) error {
	return e.fireWithSource(entry, overrides, fireOrigin{src: sourceBackground}, -1)
}

// fireScenario is the scenario-scheduler entry point (scenario_scheduler.go).
func (e *SyslogExporter) fireScenario(entry *SyslogCatalogEntry, overrides map[string]string) error {
	return e.fireWithSource(entry, overrides, fireOrigin{src: sourceScenario}, -1)
}

// fireWithSource is the single fire funnel carrying the scenario gate-check
// idiom (architecture Implementation Patterns — verbatim shape): one atomic
// scenPart load (nil = non-participant, byte-for-byte legacy behavior);
// pre-generation decide() per the source-flag counting matrix; wg.Add-then-
// recheck to close the straggler race against the stop drain barrier;
// bucket classification later uses a FRESH write-return clock read.
// ifIndex is the interface the wire template names; < 0 means "use
// ifIndexFn()". origin feeds the send journal only.
func (e *SyslogExporter) fireWithSource(entry *SyslogCatalogEntry, overrides map[string]string, origin fireOrigin, ifIndex int) (err error) {
	// pprof label at the funnel: shared scheduler and HTTP goroutines, so
	// the label is scoped to the fire.
	withSubsystem(context.Background(), subsystemSyslog, func(context.Context) {
		err = e.fireWithSourceLabelled(entry, overrides, origin, ifIndex)
	})
	return err
}

// fireWithSourceLabelled is fireWithSource's body; see the wrap above.
func (e *SyslogExporter) fireWithSourceLabelled(entry *SyslogCatalogEntry, overrides map[string]string, origin fireOrigin, ifIndex int) error {
	src := origin.src
	if e == nil || entry == nil || e.closing.Load() {
		return nil
	}
	p := e.scenPart.Load() // one load; may be nil; tolerate teardown race
	if p == nil {
		// Teardown straggler: a scenario-source fire can ONLY come from the
		// scenario-owned scheduler, which is registered for participants only,
		// so a nil handle means finalize already nil-swapped it while this fire
		// was in flight (sched.Stop() signals but does not wait for Run to
		// leave a fire). Falling through to the legacy path would put a
		// datagram on the wire that no ledger counted, breaking wire==report
		// exactness (NFR-R1) by exactly the number of stragglers.
		if src == sourceScenario {
			return nil
		}
		// Fidelity mode: a device outside a scenario window stays silent, so
		// only a running scenario's traffic is ever on the wire.
		if fidelityMutesBackground(src) {
			return nil
		}
		if ifIndex < 0 {
			ifIndex = e.ifIndexFn()
		}
		return e.fireWithCtx(entry, e.buildCtx(ifIndex), overrides, nil, origin)
	}
	fireTime := p.now()
	switch p.decide(src, fireTime) {
	case gateSuppressSilent:
		return nil
	case gateSuppressCounted:
		// Emission-suppressed: generated-by-definition (n=1, no render).
		p.ledger.countUnsent(&p.ledger.suppressedPreWindow, 1)
		return nil
	}
	// Admit into the drain barrier. admit() atomically checks the barrier
	// is still open and registers this fire, so it can never race the
	// finalize close (no WaitGroup Add-after-Wait) and subsumes the old
	// post-Add recheck: a fire that arrives after finalize began closing is
	// a straggler → dropped.
	if !p.drain.admit() {
		p.ledger.countUnsent(&p.ledger.dropped, 1)
		return nil
	}
	defer p.drain.leave()
	p.ledger.emitted.Add(1)
	if ifIndex < 0 {
		ifIndex = e.ifIndexFn()
	}
	return e.fireWithCtx(entry, e.buildCtx(ifIndex), overrides, p, origin)
}

// buildCtx assembles the per-fire template context for a given ifIndex.
func (e *SyslogExporter) buildCtx(ifIndex int) SyslogTemplateCtx {
	return SyslogTemplateCtx{
		DeviceIP:      e.deviceIP.String(),
		SysName:       e.sysName,
		IfIndex:       ifIndex,
		IfName:        e.ifNameFn(ifIndex),
		Now:           time.Now().Unix(),
		Uptime:        e.uptimeHundredths(),
		Model:         e.model,
		Serial:        e.serial,
		ChassisID:     e.chassisID,
		NowLocal:      time.Now().Format("2006-01-02 15:04:05"),
		IfAdminStatus: adminStatusDisplay(e.ifAdminStatusFn(ifIndex)),
	}
}

// fireWithCtx is the shared resolve/encode/transmit body of every fire
// path. p is the scenario participation handle (nil = not participating;
// no ledger accounting). Counter discipline: exactly one ledger bucket per
// record outcome, incremented adjacent to the outcome (loss-accounting
// table): write success → in_window/drain by a FRESH write-return clock
// read; resolve/encode/write error → send_failures; closing-drop → dropped.
// Each outcome is journaled once, the closing-drop as send-failed.
func (e *SyslogExporter) fireWithCtx(entry *SyslogCatalogEntry, ctx SyslogTemplateCtx, overrides map[string]string, p *scenarioPart, origin fireOrigin) error {
	// Overrides fill the entry's templates only, so they resolve into a copy:
	// the HOSTNAME fallback below stays the device's. The journal reads the copy.
	rctx := ctx
	resolved, err := entry.resolveWith(&rctx, overrides)
	if err != nil {
		e.stats.SendFailures.Add(1)
		e.journalFire(entry, nil, nil, origin, journalSendFailed)
		if p != nil {
			p.ledger.sendFailures.Add(1)
		}
		return e.logFirstEncodeErr("resolve", entry.Name, err)
	}

	// Hostname fallback per design.md §D5: catalog template (if any) wins,
	// otherwise sysName, otherwise DeviceIP. The catalog-template case has
	// already filled resolved.Hostname inside entry.Resolve.
	if resolved.Hostname == "" {
		if ctx.SysName != "" {
			resolved.Hostname = ctx.SysName
		} else {
			resolved.Hostname = ctx.DeviceIP
		}
	}

	var buf bytes.Buffer
	buf.Grow(e.encoder.MaxMessageSize())
	if err := e.encoder.Encode(&buf, resolved, time.Now()); err != nil {
		e.stats.SendFailures.Add(1)
		e.journalFire(entry, &rctx, &resolved, origin, journalSendFailed)
		if p != nil {
			p.ledger.sendFailures.Add(1)
		}
		return e.logFirstEncodeErr("encode", entry.Name, err)
	}

	if err := e.write(buf.Bytes()); err != nil {
		// Shutdown race: Close may have invalidated the socket we captured
		// before the write. The message was lost, but not because of an
		// actual send failure — attributing it to SendFailures confuses
		// operator dashboards. Silently drop (ledger: `dropped` — the
		// record was generated but never confirmed on the wire, and the
		// scenario ledger must stay exact). The journal still records it as
		// send-failed: the record was not sent.
		if e.closing.Load() {
			e.journalFire(entry, &rctx, &resolved, origin, journalSendFailed)
			if p != nil {
				p.ledger.countAbandonedWrite(1)
			}
			return nil
		}
		e.stats.SendFailures.Add(1)
		e.journalFire(entry, &rctx, &resolved, origin, journalSendFailed)
		if p != nil {
			p.ledger.sendFailures.Add(1)
		}
		return err
	}
	e.stats.Sent.Add(1)
	e.journalFire(entry, &rctx, &resolved, origin, journalSent)
	if p != nil {
		// FRESH write-return read — never the fire-decision timestamp
		// (scenario_boundary.go decision 2).
		p.bucketFor(p.now()).Add(1)
	}
	return nil
}

// journalFire records one fire of entry with its outcome (journalSent or
// journalSendFailed) in the send journal. ctx is the context the templates
// were resolved with and resolved the message as it went to the encoder;
// both are nil when the entry failed to resolve, and then the row names the
// entry only. app_name and msgid are written as the encoder writes them on
// the wire. With the journal off it costs one atomic load and builds
// nothing; a scenario's own fire is never recorded.
func (e *SyslogExporter) journalFire(entry *SyslogCatalogEntry, ctx *SyslogTemplateCtx, resolved *SyslogResolved, origin fireOrigin, outcome string) {
	if !journal.Recording() {
		return
	}
	cause, ok := journalCauseFor(origin.src)
	if !ok {
		return
	}
	row := JournalRow{
		Device:    e.deviceIP.String(),
		SysName:   e.sysName,
		Protocol:  journalProtoSyslog,
		Collector: e.collectorStr,
		Cause:     cause,
		Outcome:   outcome,
		ID:        JournalID{Entry: entry.Name},
	}
	if resolved != nil {
		row.ID.Interfaces = firedInterfaces(entry.usesInterface, ctx.IfIndex, ctx.IfName, origin)
		facility, severity := int(resolved.Facility), int(resolved.Severity)
		// The values the encoder put on the wire, not the resolved ones: a
		// test compares the row with what its collector received.
		row.ID.AppName, row.ID.MsgID = e.encoder.Identity(*resolved)
		row.ID.Facility = &facility
		row.ID.Severity = &severity
	}
	journal.Record(row)
}

// logFirstEncodeErr logs the first resolve or encode failure of the exporter
// and suppresses the rest, distinct ones included. A failure that repeats on
// every fire, such as an entry a long sysName overflows, would otherwise log at
// fire cadence times the number of devices. send_failures still counts every
// failure. It returns err marked as handled, so the scheduler does not log it
// again (SyslogScheduler.fireWithRecover).
func (e *SyslogExporter) logFirstEncodeErr(stage, entry string, err error) error {
	e.firstEncodeErr.Do(func() {
		log.Printf("syslog: %s %s for %s: %v (further resolve and encode errors suppressed for this exporter)",
			stage, entry, e.deviceIP, err)
	})
	return syslogLoggedError{err}
}

// syslogLoggedError is a fire error the exporter has already logged, or has
// suppressed after logging the first. It reads as the error it wraps.
type syslogLoggedError struct{ error }

func (e syslogLoggedError) Unwrap() error { return e.error }

// write sends the encoded PDU, honoring the test-only writeOverride seam
// (in-memory transport for synctest bubbles); production always takes
// writeDatagram.
func (e *SyslogExporter) write(pdu []byte) error {
	if e.writeOverride != nil {
		return e.writeOverride(pdu)
	}
	return e.transport.Send(pdu)
}

// uptimeHundredths returns device uptime in 1/100-second ticks, matching
// SNMP TimeTicks semantics so templates can share `{{.Uptime}}` with the
// trap capability.
func (e *SyslogExporter) uptimeHundredths() uint32 {
	return uptimeTicks(e.startTime, time.Now()) // the polled sysUpTime.0 formula (nl6#1031)
}

// Close marks the exporter as closing and releases the per-device socket.
// Safe for concurrent Close / Fire; idempotent.
func (e *SyslogExporter) Close() error {
	if e == nil {
		return nil
	}
	e.closing.Store(true)
	return e.transport.Close()
}

// errNoSyslogSocket is returned by Fire when neither a per-device nor a
// shared UDP socket is configured.
var errNoSyslogSocket = newSyslogErr("no UDP socket configured for syslog export")

// syslogErr is a typed error so callers can branch on it if needed.
type syslogErr struct{ msg string }

func (e *syslogErr) Error() string { return e.msg }
func newSyslogErr(m string) error  { return &syslogErr{msg: m} }

// openSyslogConnForDevice opens a per-device UDP socket bound to the
// device's IP inside the nl6sim netns. Mirrors openTrapConnForDevice:
// per design.md §D1 each subsystem owns its own socket lifecycle — sharing
// a helper would require subsystem-kind parameters and would still result
// in two sockets at runtime.
//
// Returns nil + logs on failure; the caller decides whether that's fatal
// (it isn't for syslog — fall back to the shared socket per design §D7).
func openSyslogConnForDevice(device *DeviceSimulator) *net.UDPConn {
	if device == nil || device.netNamespace == nil {
		return nil
	}
	addr := &net.UDPAddr{IP: device.IP, Port: 0}
	conn, err := device.netNamespace.ListenUDPInNamespace(addr)
	if err != nil {
		log.Printf("syslog export: device %s per-device bind failed: %v", device.IP, err)
		return nil
	}
	_ = conn.SetWriteBuffer(65536)
	return conn
}
