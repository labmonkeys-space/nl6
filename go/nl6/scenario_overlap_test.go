/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

// Per-device overlap. Exclusivity lives on each device's exporter for the
// scenario's protocol, not in a submit slot: disjoint scenarios, and scenarios
// of different protocols, run concurrently, two scenarios of one protocol that
// share a device are refused at arm, and an armed scenario holds its fleet
// until it runs, is cancelled, or is deleted.

package main

import (
	"context"
	"encoding/binary"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gnmipb "github.com/openconfig/gnmi/proto/gnmi"
)

// overlapFixture builds n syslog devices at 10.42.0.1..n plus a netflow9
// device at 10.43.0.1, so a test can run two scenarios of DIFFERENT protocols
// concurrently — the capability concurrent scenarios exist for, since
// Scenario.Protocol is a single field and mixed load is otherwise
// inexpressible.
func overlapFixture(t *testing.T, n int) (*SimulatorManager, *FlowExporter) {
	t.Helper()
	sm, _ := scenarioTestManager(t, n)

	flowSM, fe := flowTickerFixture(t)
	dev := flowSM.devicesByIP["10.42.0.1"]
	dev.ID = "device-10.43.0.1"
	dev.IP = net.ParseIP("10.43.0.1").To4()
	sm.devices[dev.ID] = dev
	sm.deviceIPs["10.43.0.1"] = struct{}{}
	sm.devicesByIP["10.43.0.1"] = dev
	sm.flowBufPool.New = flowSM.flowBufPool.New
	return sm, fe
}

func newScenario(t *testing.T, sm *SimulatorManager, id, proto string, participants ...string) *ScenarioController {
	t.Helper()
	c := newScenarioController(sm, time.Now)
	if err := c.Submit(&Scenario{
		Participants: participants,
		Protocol:     proto,
		Rate:         5,
		Window:       time.Minute,
	}, id); err != nil {
		t.Fatal(err)
	}
	// Register as submitScenario does. Overlap discovery reads the registry
	// snapshot, so an unregistered controller is invisible to its peers —
	// which is correct in production (every scenario is registered) but makes
	// a hand-built one silently untestable.
	sm.scenarioMu.Lock()
	if sm.scenarios == nil {
		sm.scenarios = map[string]*ScenarioController{}
	}
	sm.scenarios[id] = c
	sm.refreshScenarioSnapLocked()
	sm.scenarioMu.Unlock()

	t.Cleanup(func() { _, _ = c.Stop() })
	return c
}

// TestScenarioOverlap_DisjointRunConcurrently is the headline capability: two
// scenarios over disjoint devices, on DIFFERENT protocols, live at once. This
// is the first time the syslog scheduler and the flow cadence handoff are
// running against overlapping windows in one process.
func TestScenarioOverlap_DisjointRunConcurrently(t *testing.T) {
	sm, fe := overlapFixture(t, 2)

	syslogScen := newScenario(t, sm, "s-000001", "syslog", "10.42.0.1", "10.42.0.2")
	flowScen := newScenario(t, sm, "s-000002", "netflow9", "10.43.0.1")

	if armed, _, err := syslogScen.Arm(); err != nil || armed != 2 {
		t.Fatalf("syslog arm: armed=%d err=%v", armed, err)
	}
	if armed, _, err := flowScen.Arm(); err != nil || armed != 1 {
		t.Fatalf("flow arm while syslog is armed: armed=%d err=%v", armed, err)
	}
	if err := syslogScen.Start(context.Background()); err != nil {
		t.Fatalf("syslog start: %v", err)
	}
	if err := flowScen.Start(context.Background()); err != nil {
		t.Fatalf("flow start while syslog runs: %v", err)
	}

	// Both are genuinely live and own their own devices.
	if !fe.scenDriven.Load() {
		t.Error("flow participant is not scenario-driven")
	}
	if got := sm.devicesByIP["10.42.0.1"].syslogExporter.scenPart.Load(); got == nil || got.owner != "s-000001" {
		t.Errorf("syslog device is not held by s-000001: %+v", got)
	}
	if got := fe.scenPart.Load(); got == nil || got.owner != "s-000002" {
		t.Errorf("flow device is not held by s-000002: %+v", got)
	}

	// And each reports only its own participants.
	sRes, err := syslogScen.Stop()
	if err != nil {
		t.Fatal(err)
	}
	fRes, err := flowScen.Stop()
	if err != nil {
		t.Fatal(err)
	}
	if len(sRes.PerDevice) != 2 {
		t.Errorf("syslog report covers %d devices, want 2", len(sRes.PerDevice))
	}
	if _, leaked := sRes.PerDevice["10.43.0.1"]; leaked {
		t.Error("syslog report includes the other scenario's device")
	}
	if len(fRes.PerDevice) != 1 {
		t.Errorf("flow report covers %d devices, want 1", len(fRes.PerDevice))
	}
}

// TestScenarioOverlap_RefusedAtArm: a device held by another scenario refuses
// the whole arm, names the holder and the contended device, and leaves both the
// holder and our own previous state untouched.
func TestScenarioOverlap_RefusedAtArm(t *testing.T) {
	sm, _ := overlapFixture(t, 3)
	holder := newScenario(t, sm, "s-000001", "syslog", "10.42.0.1", "10.42.0.2")
	if _, _, err := holder.Arm(); err != nil {
		t.Fatal(err)
	}

	// Overlaps on .2 only.
	intruder := newScenario(t, sm, "s-000002", "syslog", "10.42.0.2", "10.42.0.3")
	_, _, err := intruder.Arm()
	if err == nil {
		t.Fatal("arm over a claimed device should be refused")
	}
	for _, want := range []string{"s-000001", "10.42.0.2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal should name %q: %v", want, err)
		}
	}

	// The holder is unaffected...
	if got := sm.devicesByIP["10.42.0.2"].syslogExporter.scenPart.Load(); got == nil || got.owner != "s-000001" {
		t.Errorf("holder lost its claim to a refused arm: %+v", got)
	}
	// ...and the refused scenario claimed NOTHING, not even the free device it
	// could have taken. The refusal precedes every mutation.
	if got := sm.devicesByIP["10.42.0.3"].syslogExporter.scenPart.Load(); got != nil {
		t.Errorf("refused arm claimed a device anyway: %+v", got)
	}
	if got := intruder.Phase(); got != phaseSubmitted {
		t.Errorf("phase after refused arm = %s, want submitted", got)
	}
}

// TestScenarioOverlap_ArmedHoldsItsFleet pins the deliberate deviation from
// FR38's letter (design D3): FR38 says a RUNNING scenario claims devices, but
// the claim is taken at arm — where the handle is installed — so an armed
// scenario reserves its fleet. Cancelling releases it.
func TestScenarioOverlap_ArmedHoldsItsFleet(t *testing.T) {
	sm, _ := overlapFixture(t, 1)
	first := newScenario(t, sm, "s-000001", "syslog", "10.42.0.1")
	if _, _, err := first.Arm(); err != nil {
		t.Fatal(err)
	}
	if got := first.Phase(); got != phaseArmed {
		t.Fatalf("phase = %s, want armed (not running)", got)
	}

	second := newScenario(t, sm, "s-000002", "syslog", "10.42.0.1")
	if _, _, err := second.Arm(); err == nil {
		t.Fatal("an armed-but-not-running scenario must still hold its devices")
	}

	// Cancel is the escape hatch the deviation relies on.
	if err := first.Cancel(); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if armed, _, err := second.Arm(); err != nil || armed != 1 {
		t.Fatalf("arm after the holder cancelled: armed=%d err=%v", armed, err)
	}
}

// TestScenarioOverlap_ReArmKeepsOwnDevices: the claim must not conflict with
// itself. A re-arm replaces its own handles rather than colliding with them.
func TestScenarioOverlap_ReArmKeepsOwnDevices(t *testing.T) {
	sm, _ := overlapFixture(t, 2)
	c := newScenario(t, sm, "s-000001", "syslog", "10.42.0.1", "10.42.0.2")
	if _, _, err := c.Arm(); err != nil {
		t.Fatal(err)
	}
	firstPart := sm.devicesByIP["10.42.0.1"].syslogExporter.scenPart.Load()

	if armed, _, err := c.Arm(); err != nil || armed != 2 {
		t.Fatalf("re-arm: armed=%d err=%v", armed, err)
	}
	got := sm.devicesByIP["10.42.0.1"].syslogExporter.scenPart.Load()
	if got == nil || got.owner != "s-000001" {
		t.Fatalf("re-arm lost its own claim: %+v", got)
	}
	if got == firstPart {
		t.Error("re-arm reused the old handle; each arm installs a fresh part")
	}
}

// TestScenarioOverlap_StopReleasesClaims: a finished scenario's devices become
// claimable, which is what makes back-to-back runs over the same fleet work.
func TestScenarioOverlap_StopReleasesClaims(t *testing.T) {
	sm, _ := overlapFixture(t, 1)
	first := newScenario(t, sm, "s-000001", "syslog", "10.42.0.1")
	if _, _, err := first.Arm(); err != nil {
		t.Fatal(err)
	}
	if err := first.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Stop(); err != nil {
		t.Fatal(err)
	}
	if got := sm.devicesByIP["10.42.0.1"].syslogExporter.scenPart.Load(); got != nil {
		t.Fatalf("claim survived the run: %+v", got)
	}

	second := newScenario(t, sm, "s-000002", "syslog", "10.42.0.1")
	if armed, _, err := second.Arm(); err != nil || armed != 1 {
		t.Fatalf("arm after the holder finished: armed=%d err=%v", armed, err)
	}
}

// TestScenarioOverlap_ClaimPrimitives pins the CAS semantics the whole design
// rests on. Tested here rather than by staging an arm-vs-arm interleaving:
// the race window is between the pre-check and the install, which cannot be
// forced without a seam, and the primitive is what actually decides the
// outcome (same reasoning as TestScenarioFlowTicker_StopJoinsTicker: assert the
// contract, not the symptom).
func TestScenarioOverlap_ClaimPrimitives(t *testing.T) {
	var slot atomic.Pointer[scenarioPart]
	mine := &scenarioPart{owner: "s-000001"}
	mineAgain := &scenarioPart{owner: "s-000001"}
	theirs := &scenarioPart{owner: "s-000002"}

	if ok, holder := claimScenPart(&slot, mine); !ok || holder != "" {
		t.Fatalf("claiming a free slot: ok=%v holder=%q", ok, holder)
	}
	// mine → mine: a re-arm must re-claim its own device, with a fresh handle.
	if ok, _ := claimScenPart(&slot, mineAgain); !ok {
		t.Fatal("a scenario must be able to re-claim its own device")
	}
	if slot.Load() != mineAgain {
		t.Error("re-claim did not install the new handle")
	}
	// foreign → refused, and named.
	ok, holder := claimScenPart(&slot, theirs)
	if ok {
		t.Fatal("claimed a device held by another scenario")
	}
	if holder != "s-000001" {
		t.Errorf("holder = %q, want s-000001", holder)
	}
	if slot.Load() != mineAgain {
		t.Error("a refused claim modified the slot")
	}

	// Release is ownership-checked: the loser's teardown must not free the
	// winner's claim. This is what keeps the arm→start prune safe under
	// overlap, since it detaches devices it is dropping.
	releaseScenPart(&slot, "s-000002")
	if slot.Load() != mineAgain {
		t.Error("a foreign release cleared the owner's claim")
	}
	releaseScenPart(&slot, "s-000001")
	if slot.Load() != nil {
		t.Error("the owner could not release its own claim")
	}
	releaseScenPart(&slot, "s-000001") // idempotent on an empty slot
}

// TestScenarioOverlap_LostRaceBecomesExclusion covers the CAS fallback inside
// installScenPart, which is what a lost race reaches. The arm-time pre-check
// cannot be atomic with the install (ArmReadiness holds c.mu, and
// submit/delete take scenarioMu before c.mu, so taking it there would invert
// the lock order), so a claim landing in that window must degrade to an honest
// excluded row rather than silently stealing the device.
func TestScenarioOverlap_LostRaceBecomesExclusion(t *testing.T) {
	sm, _ := overlapFixture(t, 1)
	c := newScenario(t, sm, "s-000002", "syslog", "10.42.0.1")

	dev := sm.devicesByIP["10.42.0.1"]
	winner := &scenarioPart{owner: "s-000001"}
	dev.syslogExporter.scenPart.Store(winner)

	ok, reason, hint := c.installScenPart(dev, &scenarioPart{owner: "s-000002"})
	if ok {
		t.Fatal("install succeeded against a device held by another scenario")
	}
	for _, want := range []string{"s-000001"} {
		if !strings.Contains(reason, want) {
			t.Errorf("exclusion reason should name the holder: %q", reason)
		}
		if !strings.Contains(hint, want) {
			t.Errorf("remediation hint should name the holder: %q", hint)
		}
	}
	if dev.syslogExporter.scenPart.Load() != winner {
		t.Error("the lost race stole the device from its owner")
	}
}

// TestScenarioOverlap_FreezeSurvivesPeerStop is the regression for the freeze
// bug this change would otherwise have introduced: the fleet freeze was a
// single scenario ID, so with concurrency the FIRST scenario to finish unfroze
// the fleet while its peers were still running — re-opening the arm/start
// membership TOCTOU the freeze exists to close.
func TestScenarioOverlap_FreezeSurvivesPeerStop(t *testing.T) {
	sm, _ := overlapFixture(t, 2)
	first := newScenario(t, sm, "s-000001", "syslog", "10.42.0.1")
	second := newScenario(t, sm, "s-000002", "syslog", "10.42.0.2")

	for _, c := range []*ScenarioController{first, second} {
		if _, _, err := c.Arm(); err != nil {
			t.Fatal(err)
		}
		if err := c.Start(context.Background()); err != nil {
			t.Fatalf("%s start: %v", c.id, err)
		}
	}
	if err := sm.fleetFreezeCheck(); err == nil {
		t.Fatal("fleet should be frozen while scenarios run")
	}

	if _, err := first.Stop(); err != nil {
		t.Fatal(err)
	}
	// The surviving scenario still holds the freeze.
	err := sm.fleetFreezeCheck()
	if err == nil {
		t.Fatal("a peer stopping unfroze the fleet while another scenario was still running")
	}
	if !strings.Contains(err.Error(), "s-000002") {
		t.Errorf("freeze should now name only the surviving holder: %v", err)
	}
	if strings.Contains(err.Error(), "s-000001") {
		t.Errorf("a stopped scenario is still named as a freeze holder: %v", err)
	}

	if _, err := second.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := sm.fleetFreezeCheck(); err != nil {
		t.Errorf("freeze outlived its last holder: %v", err)
	}
}

// TestScenarioOverlap_MismatchedFlowProtocolIsNotAConflict: a device whose flow
// exporter speaks a different protocol could never participate here, so a peer's
// claim on it must not refuse this whole arm. Without this it would be one
// excluded row; with a peer's claim it was refusing everything.
func TestScenarioOverlap_MismatchedFlowProtocolIsNotAConflict(t *testing.T) {
	sm, fe := overlapFixture(t, 1)
	// fe speaks netflow9 and is claimed by a peer.
	fe.scenPart.Store(&scenarioPart{owner: "s-000009"})

	// An ipfix scenario naming the same device plus a usable one.
	c := newScenarioController(sm, time.Now)
	if err := c.Submit(&Scenario{
		Participants: []string{"10.43.0.1"},
		Protocol:     "ipfix",
		Rate:         5,
		Window:       time.Minute,
	}, "s-000002"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = c.Stop() })

	armed, excluded, err := c.Arm()
	if err != nil {
		t.Fatalf("a peer's claim on a DIFFERENT protocol must not refuse the arm: %v", err)
	}
	if armed != 0 || len(excluded) != 1 {
		t.Fatalf("armed=%d excluded=%d, want 0/1", armed, len(excluded))
	}
	if !strings.Contains(excluded[0].Reason, "ipfix") {
		t.Errorf("exclusion should be the ordinary wrong-protocol one, not a conflict: %q", excluded[0].Reason)
	}
	// The peer's claim is untouched.
	if got := fe.scenPart.Load(); got == nil || got.owner != "s-000009" {
		t.Errorf("peer claim disturbed: %+v", got)
	}
}

// TestScenarioOverlap_ForeignDetachKeepsScenDriven: scenDriven is derived state
// owned by the claim holder. A scenario that failed to claim a device must not
// clear it, or the fleet ticker resumes that device WHILE the holder's scenario
// ticker still drives it — both tick, double-counting into the holder's ledger.
func TestScenarioOverlap_ForeignDetachKeepsScenDriven(t *testing.T) {
	sm, fe := overlapFixture(t, 1)
	holder := newScenario(t, sm, "s-000001", "netflow9", "10.43.0.1")
	if _, _, err := holder.Arm(); err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !fe.scenDriven.Load() {
		t.Fatal("precondition: the holder's participant should be scenario-driven")
	}

	// A different scenario tears down the same device (the arm→start prune path
	// calls detachScenPart on devices it drops).
	other := newScenario(t, sm, "s-000002", "netflow9", "10.43.0.1")
	other.detachScenPart(sm.devicesByIP["10.43.0.1"])

	if got := fe.scenPart.Load(); got == nil || got.owner != "s-000001" {
		t.Errorf("foreign detach released the holder's claim: %+v", got)
	}
	if !fe.scenDriven.Load() {
		t.Error("foreign detach handed the holder's device back to the fleet ticker; " +
			"both tickers would now drive it")
	}
}

// capFixture gives the manager a syslog rate ceiling, which is what makes the
// disclosure appear at all.
func capFixture(t *testing.T, n, capPerSec int) *SimulatorManager {
	t.Helper()
	sm, _ := overlapFixture(t, n)
	sm.syslogGlobalCap = capPerSec
	return sm
}

// TestScenarioOverlap_SharedCapDisclosed: two same-protocol runs under a cap
// draw from one token bucket, so neither measured what it would have measured
// alone. Each report names the other.
func TestScenarioOverlap_SharedCapDisclosed(t *testing.T) {
	sm := capFixture(t, 2, 5000)
	first := newScenario(t, sm, "s-000001", "syslog", "10.42.0.1")
	second := newScenario(t, sm, "s-000002", "syslog", "10.42.0.2")

	for _, c := range []*ScenarioController{first, second} {
		if _, _, err := c.Arm(); err != nil {
			t.Fatal(err)
		}
		if err := c.Start(context.Background()); err != nil {
			t.Fatalf("%s start: %v", c.id, err)
		}
	}
	if _, err := first.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Stop(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		c    *ScenarioController
		peer string
	}{
		{first, "s-000002"}, {second, "s-000001"},
	} {
		rep := buildScenarioReport(sm, tc.c)
		if rep == nil {
			t.Fatalf("%s produced no report", tc.c.id)
		}
		rc := rep.Summary.Metadata.RateCap
		if rc == nil {
			t.Fatalf("%s: a capped run must disclose its cap", tc.c.id)
		}
		if rc.PerSecond != 5000 {
			t.Errorf("%s: cap = %d, want 5000", tc.c.id, rc.PerSecond)
		}
		if len(rc.SharedWith) != 1 || rc.SharedWith[0] != tc.peer {
			t.Errorf("%s: shared_with = %v, want [%s]", tc.c.id, rc.SharedWith, tc.peer)
		}
	}
}

// TestScenarioOverlap_SoloRunUnderCapDisclosesEmpty: the cap is still disclosed
// when nothing overlapped, with an explicit empty list — "I had the bucket to
// myself" is a different claim from "nobody checked".
func TestScenarioOverlap_SoloRunUnderCapDisclosesEmpty(t *testing.T) {
	sm := capFixture(t, 1, 250)
	c := newScenario(t, sm, "s-000001", "syslog", "10.42.0.1")
	if _, _, err := c.Arm(); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stop(); err != nil {
		t.Fatal(err)
	}

	rc := buildScenarioReport(sm, c).Summary.Metadata.RateCap
	if rc == nil || rc.PerSecond != 250 {
		t.Fatalf("solo capped run should still disclose the cap: %+v", rc)
	}
	if rc.SharedWith == nil {
		t.Error("shared_with should be an explicit empty list, not null")
	}
	if len(rc.SharedWith) != 0 {
		t.Errorf("shared_with = %v, want empty", rc.SharedWith)
	}
}

// TestScenarioOverlap_UncappedRunDisclosesNothing: flow protocols have no
// limiter, so there is no bucket to share and no field to emit.
func TestScenarioOverlap_UncappedRunDisclosesNothing(t *testing.T) {
	sm := capFixture(t, 1, 5000) // syslog cap set, but this run is netflow9
	c := newScenario(t, sm, "s-000001", "netflow9", "10.43.0.1")
	if _, _, err := c.Arm(); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stop(); err != nil {
		t.Fatal(err)
	}

	if rc := buildScenarioReport(sm, c).Summary.Metadata.RateCap; rc != nil {
		t.Errorf("an unrate-limited protocol must disclose no cap: %+v", rc)
	}
}

// TestScenarioOverlap_DeletedPeerStillDisclosed is why overlaps are recorded as
// they BEGIN rather than reconstructed at finalize: a peer can be stopped and
// deleted before this scenario finishes, and the disclosure must still name it.
func TestScenarioOverlap_DeletedPeerStillDisclosed(t *testing.T) {
	sm := capFixture(t, 2, 5000)
	old := manager
	manager = sm
	t.Cleanup(func() { manager = old })

	// Registered, so the peer is discoverable at start and deletable after.
	peer, peerID, err := sm.submitScenario(&Scenario{
		Participants: []string{"10.42.0.1"}, Protocol: "syslog", Rate: 5, Window: time.Minute,
	}, "sha")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := peer.Arm(); err != nil {
		t.Fatal(err)
	}
	if err := peer.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	subject := newScenario(t, sm, "s-000099", "syslog", "10.42.0.2")
	if _, _, err := subject.Arm(); err != nil {
		t.Fatal(err)
	}
	if err := subject.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	// The peer finishes and is deleted entirely, before the subject finalizes.
	if _, err := peer.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := sm.deleteScenario(peerID); err != nil {
		t.Fatalf("delete peer: %v", err)
	}
	if _, err := sm.scenarioByID(peerID); err == nil {
		t.Fatal("precondition: the peer should be gone from the registry")
	}

	if _, err := subject.Stop(); err != nil {
		t.Fatal(err)
	}
	rc := buildScenarioReport(sm, subject).Summary.Metadata.RateCap
	if rc == nil {
		t.Fatal("no cap disclosure")
	}
	if len(rc.SharedWith) != 1 || rc.SharedWith[0] != peerID {
		t.Errorf("shared_with = %v, want [%s] — a peer deleted before finalize must still be named",
			rc.SharedWith, peerID)
	}
}

// TestScenarioOverlap_TrapCapNotDisclosed: having a cap configured is not the
// same as a scenario's emission passing through it. -trap-global-cap governs
// the fleet TrapScheduler's background firing; the scenario trap path takes no
// token (the exporter's own limiter is consumed only for INFORM retries). So
// disclosing it would tell an operator the run was throttled and contended when
// it was neither — a false statement in the artifact this exists to make
// trustworthy, which is worse than saying nothing.
func TestScenarioOverlap_TrapCapNotDisclosed(t *testing.T) {
	sm := capFixture(t, 1, 5000)
	sm.trapGlobalCap = 5000 // configured, but scenario traps never consume it

	if got := sm.effectiveRateCap("snmp-trap"); got != 0 {
		t.Errorf("snmp-trap cap = %d, want 0: scenario traps do not pass through the limiter", got)
	}
	if got := sm.effectiveRateCap("syslog"); got != 5000 {
		t.Errorf("syslog cap = %d, want 5000: its scenario scheduler shares the fleet limiter", got)
	}
	for _, p := range []string{"netflow9", "ipfix", "sflow", "netflow5", "gnmi-dialout", "yang-push"} {
		if got := sm.effectiveRateCap(p); got != 0 {
			t.Errorf("%s cap = %d, want 0 (no limiter for this protocol)", p, got)
		}
	}
}

// TestScenarioOverlap_CapSnapshotAtStart: a report outlives its run — it stays
// fetchable while retained — and the subsystem can be stopped or reconfigured
// in between. Reading the cap at report time would let a capped run report no
// cap at all, which the schema reads as "this protocol has no ceiling": not
// merely vague, but wrong.
func TestScenarioOverlap_CapSnapshotAtStart(t *testing.T) {
	sm := capFixture(t, 1, 5000)
	c := newScenario(t, sm, "s-000001", "syslog", "10.42.0.1")
	if _, _, err := c.Arm(); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stop(); err != nil {
		t.Fatal(err)
	}

	// The subsystem is torn down after the run, as StopSyslogExport does.
	sm.mu.Lock()
	sm.syslogGlobalCap = 0
	sm.mu.Unlock()

	rc := buildScenarioReport(sm, c).Summary.Metadata.RateCap
	if rc == nil {
		t.Fatal("the cap in force at start was lost when the subsystem was torn down")
	}
	if rc.PerSecond != 5000 {
		t.Errorf("cap = %d, want the 5000 in force when the run began", rc.PerSecond)
	}
}

// TestScenarioOverlap_EmittingSpansTheDrain pins the predicate peer discovery
// uses. finalize publishes the terminal phase BEFORE the drain barrier, so a
// peer mid-drain is no longer "running" while its admitted fires still spend
// shared tokens — a scenario starting in that grace is genuinely contended.
func TestScenarioOverlap_EmittingSpansTheDrain(t *testing.T) {
	sm := capFixture(t, 1, 5000)
	c := newScenario(t, sm, "s-000001", "syslog", "10.42.0.1")

	if c.emitting.Load() {
		t.Error("a submitted scenario should not count as emitting")
	}
	if _, _, err := c.Arm(); err != nil {
		t.Fatal(err)
	}
	if c.emitting.Load() {
		t.Error("an armed scenario emits nothing until it starts")
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !c.emitting.Load() {
		t.Error("a running scenario must count as contention for a starting peer")
	}
	if _, err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	if c.emitting.Load() {
		t.Error("emitting outlived the drain barrier")
	}
}

// TestScenarioOverlap_OtherProtocolsKeepTheirCadence: a scenario claims the
// exporter of its own protocol and no other. A syslog participant's trap
// exporter stays unclaimed, so its background traps reach the collector, and
// only fidelity mode mutes them. The load-test docs state this, so a gate that
// grew to cover every exporter of a participant would make them wrong.
func TestScenarioOverlap_OtherProtocolsKeepTheirCadence(t *testing.T) {
	keepFidelity(t)

	sm, _ := scenarioTestManager(t, 1)
	cat, err := LoadEmbeddedCatalog()
	if err != nil {
		t.Fatal(err)
	}
	mc := newMockCollector(t, false)
	defer mc.Close()
	te := newScenarioTrapExporter(t, TrapModeTrap, mc.addr)
	defer te.Close()
	sm.devicesByIP["10.42.0.1"].trapExporter = te
	entry := cat.ByName["linkDown"]

	runningScenario(t, sm, "s-000001", "syslog", "10.42.0.1")
	if got := te.scenPart.Load(); got != nil {
		t.Fatalf("a syslog scenario claimed the participant's trap exporter: %+v", got)
	}

	// Fidelity decides at fire time, so the first fire is dropped and the
	// second goes out. A fire returns the request-id it sent, 0 when dropped.
	fidelitySilent.Store(true)
	muted := te.fireBackground(entry, nil)
	fidelitySilent.Store(false)
	sent := te.fireBackground(entry, nil)
	if muted != 0 {
		t.Errorf("the background trap fired with fidelity on was sent as request-id %d", muted)
	}
	if sent == 0 {
		t.Fatal("the background trap fired with fidelity off was dropped")
	}

	// A sentinel fired after both: once it has arrived, a leaked first fire,
	// sent before it on the same socket, has had its chance to arrive too.
	sentinel := te.fireBackground(entry, nil)
	if sentinel == 0 {
		t.Fatal("the sentinel trap was dropped")
	}
	waitFor(t, 5*time.Second, func() bool { return slices.Contains(mc.receivedIDs(), sentinel) })
	got := mc.receivedIDs()
	slices.Sort(got)
	want := []uint32{sent, sentinel}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("collector received request-ids %v, want %v (the trap fired with fidelity off and the sentinel)", got, want)
	}
}

// keepFidelity restores fidelity mode when the test ends.
func keepFidelity(t *testing.T) {
	t.Helper()
	restore := fidelitySilent.Load()
	t.Cleanup(func() { fidelitySilent.Store(restore) })
}

// runningScenario submits, arms and starts a scenario of proto on one device.
func runningScenario(t *testing.T, sm *SimulatorManager, id, proto, participant string) {
	t.Helper()
	scen := newScenario(t, sm, id, proto, participant)
	if armed, _, err := scen.Arm(); err != nil || armed != 1 {
		t.Fatalf("%s arm: armed=%d err=%v", proto, armed, err)
	}
	if err := scen.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// testSyslogExporter is a syslog exporter for ip, for a syslog scenario to
// claim. It writes nowhere, so the scenario's own messages stay off the
// network.
func testSyslogExporter(ip net.IP) *SyslogExporter {
	exp := NewSyslogExporter(SyslogExporterOptions{
		DeviceIP:  ip,
		Encoder:   &RFC5424Encoder{},
		Collector: &net.UDPAddr{IP: net.IPv4(10, 0, 0, 9), Port: 514},
		SysName:   "dev",
		IfIndexFn: func() int { return 3 },
		IfNameFn:  func(int) string { return "Gi0/3" },
	})
	exp.writeOverride = func([]byte) error { return nil }
	return exp
}

// The syslog side of TestScenarioOverlap_OtherProtocolsKeepTheirCadence: a
// trap scenario leaves the participant's syslog exporter unclaimed, so only
// fidelity mode mutes its background messages. The test fires through the
// background scheduler's adapter, and the exporter writes synchronously, so
// the write count after each fire is final.
func TestScenarioOverlap_SyslogKeepsItsCadenceUnderATrapScenario(t *testing.T) {
	keepFidelity(t)

	sm, _ := scenarioTestManager(t, 1)
	mc := newMockCollector(t, false)
	defer mc.Close()
	te := newScenarioTrapExporter(t, TrapModeTrap, mc.addr)
	defer te.Close()
	dev := sm.devicesByIP["10.42.0.1"]
	dev.trapExporter = te
	se := dev.syslogExporter
	var writes atomic.Int64
	se.writeOverride = func([]byte) error { writes.Add(1); return nil }
	entry := sm.syslogCatalog.Entries[0]

	runningScenario(t, sm, "s-000001", "snmp-trap", "10.42.0.1")
	if got := se.scenPart.Load(); got != nil {
		t.Fatalf("a trap scenario claimed the participant's syslog exporter: %+v", got)
	}

	fidelitySilent.Store(true)
	if err := (backgroundSyslogFirer{se}).Fire(entry, nil); err != nil {
		t.Fatal(err)
	}
	if n := writes.Load(); n != 0 {
		t.Errorf("the background message fired with fidelity on was written (%d writes)", n)
	}
	fidelitySilent.Store(false)
	if err := (backgroundSyslogFirer{se}).Fire(entry, nil); err != nil {
		t.Fatal(err)
	}
	if n := writes.Load(); n != 1 {
		t.Fatalf("%d writes after the message fired with fidelity off, want 1", n)
	}
}

// The flow side: a syslog scenario leaves the participant's flow exporter
// unclaimed, so only fidelity mode mutes a tick. NetFlow v9 numbers every
// export packet in its header (RFC 3954 §5.1), so the exporter's counter and
// the numbers the collector saw show whether the muted tick sent anything.
func TestScenarioOverlap_FlowKeepsItsCadenceUnderASyslogScenario(t *testing.T) {
	keepFidelity(t)

	sm, fe := overlapFixture(t, 1)
	dev := sm.devicesByIP["10.43.0.1"]
	dev.syslogExporter = testSyslogExporter(dev.IP)
	ln, pkts := testUDPListener(t)
	fe.collectorAddr = ln.LocalAddr().(*net.UDPAddr)
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	runningScenario(t, sm, "s-000001", "syslog", "10.43.0.1")
	if got := fe.scenPart.Load(); got != nil {
		t.Fatalf("a syslog scenario claimed the participant's flow exporter: %+v", got)
	}

	tick := func(now time.Time, flows int) FlowTickStats {
		injectExpiredFlows(fe, flows, now)
		return fe.Tick(now, conn, testPool())
	}
	now := time.Now()
	fidelitySilent.Store(true)
	if st := tick(now, 3); st != (FlowTickStats{}) {
		t.Errorf("the tick with fidelity on reported %+v, want nothing sent", st)
	}
	fidelitySilent.Store(false)
	sent := tick(now.Add(time.Second), 3)
	if sent.RecordsSent != 3 {
		t.Fatalf("the tick with fidelity off sent %d records, want 3", sent.RecordsSent)
	}
	// The exporter's packet counter shows whether the muted tick sent
	// anything. A sentinel tick follows, so the collector check waits on an
	// arrival: once its last packet is in, a packet of the muted tick, sent
	// before it on the same socket, has had its chance to arrive too.
	sentinel := tick(now.Add(2*time.Second), 1)
	if sentinel.RecordsSent != 1 {
		t.Fatalf("the sentinel tick sent %d records, want 1", sentinel.RecordsSent)
	}
	packets := sent.PacketsSent + sentinel.PacketsSent
	if uint64(fe.seqNo) != packets {
		t.Fatalf("the exporter numbered %d packets, the two ticks with fidelity off sent %d", fe.seqNo, packets)
	}
	var seen []uint32
	deadline := time.After(5 * time.Second)
	for !slices.Contains(seen, fe.seqNo-1) {
		select {
		case p := <-pkts:
			seen = append(seen, binary.BigEndian.Uint32(p[12:16]))
		case <-deadline:
			t.Fatalf("the sentinel packet %d did not arrive; saw %v", fe.seqNo-1, seen)
		}
	}
	if uint64(len(seen)) != packets {
		t.Fatalf("collector received packets %v, want the %d the ticks with fidelity off sent", seen, packets)
	}
}

// The gNMI dial-out side: a syslog scenario leaves the participant's dial-out
// exporter unclaimed, so only fidelity mode mutes a push. pushSnapshot hands
// each notification it lets through to the Publish stream's queue, so the
// queue holds all of them.
func TestScenarioOverlap_GnmiDialoutKeepsItsCadenceUnderASyslogScenario(t *testing.T) {
	keepFidelity(t)

	sm, _ := scenarioTestManager(t, 1)
	syslogDev := sm.devicesByIP["10.42.0.1"]
	dev := newTestGnmiDevice(t, 2)
	dev.ID, dev.IP, dev.syslogExporter = syslogDev.ID, syslogDev.IP, syslogDev.syslogExporter
	sm.devices[dev.ID] = dev
	sm.devicesByIP["10.42.0.1"] = dev
	e := newTestDialoutExporter(t, dev, "127.0.0.1:0", "sample",
		[]string{"/interfaces/interface[name=*]/state/oper-status"})
	dev.gnmiDialoutExporter = e

	runningScenario(t, sm, "s-000001", "syslog", "10.42.0.1")
	if got := e.scenPart.Load(); got != nil {
		t.Fatalf("a syslog scenario claimed the participant's dial-out exporter: %+v", got)
	}

	queue := make(chan *gnmipb.SubscribeResponse, 4)
	fidelitySilent.Store(true)
	e.pushSnapshot(context.Background(), queue)
	if n := len(queue); n != 0 {
		t.Errorf("the push with fidelity on queued %d notifications", n)
	}
	fidelitySilent.Store(false)
	e.pushSnapshot(context.Background(), queue)
	if n := len(queue); n != 1 {
		t.Fatalf("%d notifications queued after the push with fidelity off, want 1", n)
	}
}

// The YANG-Push side: a syslog scenario leaves the participant's YANG-Push
// exporter unclaimed, so only fidelity mode mutes its periodic push. A refused
// message consumes no message ID, so if the muted tick sent anything, the
// messages that follow would not number from 1.
func TestScenarioOverlap_YangPushKeepsItsCadenceUnderASyslogScenario(t *testing.T) {
	keepFidelity(t)
	fidelitySilent.Store(true)

	sm, _ := scenarioTestManager(t, 0)
	dev, _ := newYangPushTestDevice(t)
	dev.syslogExporter = testSyslogExporter(dev.IP)
	ip := dev.IP.String()
	sm.devices[dev.ID] = dev
	sm.deviceIPs[ip] = struct{}{}
	sm.devicesByIP[ip] = dev
	c := newYPCollector(t)
	e, fc := startYangPushTest(t, dev, c.addr())
	dev.yangPushExporter = e
	dev.yangPushExporterPtr.Store(e)
	waitArmed(t, fc)

	runningScenario(t, sm, "s-000001", "syslog", ip)
	if got := e.scenPart.Load(); got != nil {
		t.Fatalf("a syslog scenario claimed the participant's YANG-Push exporter: %+v", got)
	}

	fc.Advance(ypFirstTick) // the subscription 8 push, muted
	waitArmed(t, fc)
	if m, ok := c.next(t, 50*time.Millisecond); ok {
		t.Fatalf("fidelity on, yet received %s id %d msg %d", m.Kind, m.SubID, m.MsgID)
	}
	if e.fidelitySuppressed.Load() == 0 {
		t.Fatal("the push with fidelity on was not counted in fidelity_suppressed")
	}

	fidelitySilent.Store(false)
	fc.Advance(time.Second) // the subscription 6 push, after the announcement
	waitArmed(t, fc)
	want := []struct {
		kind string
		sub  uint32
	}{
		{"ietf-subscribed-notifications:subscription-started", 6},
		{"ietf-subscribed-notifications:subscription-started", 8},
		{"ietf-subscribed-notifications:subscription-started", 11},
		{"ietf-subscribed-notifications:subscription-started", 12},
		{"ietf-yang-push:push-update", 11},
		{"ietf-yang-push:push-update", 6},
	}
	for i, w := range want {
		m := c.mustNext(t)
		if m.Kind != w.kind || m.SubID != w.sub || m.MsgID != uint32(i+1) {
			t.Fatalf("message %d = %s id %d msg %d, want %s id %d msg %d", i, m.Kind, m.SubID, m.MsgID, w.kind, w.sub, i+1)
		}
	}
}

// TestScenarioOverlap_SameDeviceDifferentProtocols: exclusivity is per device
// AND protocol. A trap scenario arms on a device that a running syslog
// scenario holds, while a second syslog scenario on it is refused and names
// the holder.
func TestScenarioOverlap_SameDeviceDifferentProtocols(t *testing.T) {
	sm, _ := scenarioTestManager(t, 1)
	mc := newMockCollector(t, false)
	defer mc.Close()
	te := newScenarioTrapExporter(t, TrapModeTrap, mc.addr)
	defer te.Close()
	dev := sm.devicesByIP["10.42.0.1"]
	dev.trapExporter = te

	syslogScen := newScenario(t, sm, "s-000001", "syslog", "10.42.0.1")
	if armed, _, err := syslogScen.Arm(); err != nil || armed != 1 {
		t.Fatalf("syslog arm: armed=%d err=%v", armed, err)
	}
	if err := syslogScen.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	trapScen := newScenario(t, sm, "s-000002", "snmp-trap", "10.42.0.1")
	if armed, excluded, err := trapScen.Arm(); err != nil || armed != 1 || len(excluded) != 0 {
		t.Fatalf("trap arm on a device a syslog scenario holds: armed=%d excluded=%v err=%v", armed, excluded, err)
	}
	if got := te.scenPart.Load(); got == nil || got.owner != "s-000002" {
		t.Errorf("trap exporter is not held by s-000002: %+v", got)
	}
	if got := dev.syslogExporter.scenPart.Load(); got == nil || got.owner != "s-000001" {
		t.Errorf("syslog exporter is not held by s-000001: %+v", got)
	}

	second := newScenario(t, sm, "s-000003", "syslog", "10.42.0.1")
	armed, _, err := second.Arm()
	if err == nil || armed != 0 {
		t.Fatalf("a second syslog scenario on the same device armed: armed=%d err=%v", armed, err)
	}
	if !strings.Contains(err.Error(), "s-000001") {
		t.Errorf("refusal should name the holder s-000001: %v", err)
	}
}
