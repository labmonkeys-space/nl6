# Interface state engine

Engineering record for `interface_state.go`, `link_propagation.go`, `interface_hierarchy.go`, `if_state.go` and `interface_state_api.go`.
Moved from CLAUDE.md so the auto-loaded file stays under its size limit.
Read this before changing any of these areas.
Each section states the rule first, then the defect that produced it, then the mistake that is easy to reintroduce.

The counter side (dials, hold, roll-up, clock) is in `context/if-counters.md`.
The user-facing reference is `docs/reference/interface-state.md`.

## Contents

| Section | Issue | One-line rule |
| --- | --- | --- |
| [Oper status is derived](#oper-status-is-derived-never-stored) | nl6#694 | `deriveOper(admin, link, peerDown)` is the only place RFC 2863's rule is written |
| [Mutators and events](#mutators-and-events) | nl6#694 | Events, `lastChange` and Tier C fire on the derived transition only |
| [Link propagation](#link-propagation-across-the-topology-graph) | nl6#1023, nl6#1029 | The far end holds a `peerDown` cause bit; what propagates is `Transmits`, never the bit |
| [Subinterfaces](#subinterfaces-follow-their-parent) | nl6#842, nl6#843 | A child reads `lowerLayerDown(7)` while its parent is not up |
| [Scenario seed](#-if-scenario-is-a-seed) | nl6#692 | The scenario seeds once at init; there is no read-time override |
| [REST auto-revert](#rest-auto-revert) | nl6#1137 | `duration` reverts the slot, keyed per leaf, capped at 24h and 100 pending keys per device; the slot is reserved before the mutation, under `sm.mu` with a device identity check, so a delete cannot orphan it |

## Oper status is derived, never stored

**Rule:** `oper-status` is a pure function of the slot.
`deriveOper(admin, link, peerDown)` is the single place RFC 2863's rule is written, and the rule is asymmetric.

| Admin | Effect on oper |
| --- | --- |
| `down(2)`, `testing(3)` | Forces oper to the admin value |
| `up(1)` | Releases oper to the link, held `down(2)` while `peerDown` is set |

**Storage:** `IfCounterCycler` owns one `InterfaceState` per device.
Each ifIndex has a packed `atomic.Uint64` slot.

| Bits | Field | Note |
| --- | --- | --- |
| 3 | link | The bits that held oper before nl6#694 |
| 2 | admin | IF-MIB uses values 1..3, so 2 bits suffice |
| 1 | `peerDown` | Split off the admin field by nl6#1023 |
| 58 | `lastChange` | Monotonic ns since the boot instant (`sinceBootNs`), untouched by both splits |

**Served columns:** `ifAdminStatus.<N>` (`.7`), `ifOperStatus.<N>` (`.8`) and `ifLastChange.<N>` (`.9`) are claimed by the cycler.
`GetDynamicAt` reads them from the engine, so SNMP and gNMI agree byte for byte at the same instant.
Cross-protocol consistency in Tier B: SNMP, gNMI Get and gNMI Subscribe ON_CHANGE all see the same value at the same instant.

**Why no fourth field for oper:** it would cost about 8 years of `lastChange` range and create a second source of truth for a pure function of the other two.
nl6#1023 split the admin field for `peerDown` for the same reason.

## Mutators and events

**Rule:** every event, `lastChange` stamp and Tier C notification keys on the derived transition.
A masked link move stamps nothing and fires nothing.

| Mutator | Moves | Returns | Callers |
| --- | --- | --- | --- |
| **`SetLinkState`** | link | `(LinkMutation, []StateChange)` | Flap scheduler, REST `oper-status` POST and its auto-revert |
| **`ApplyAdminStatus`** | admin, one CAS, no cascade | `[]StateChange` | REST `admin-status` POST and its auto-revert, SNMP SET of `ifAdminStatus.<N>` (`snmp_set.go`) |
| **`SetPeerDown`** | `peerDown` | `[]StateChange` | `resyncLinks` without `seed` |
| **`SeedPeerDown`** | `peerDown`, silently | `[]int` | `resyncLinks` with `seed` |

`SetAdminStatus` is unexported as `setAdminLeaf`, so `ApplyAdminStatus` is the only admin door.
Admin-up over a down link returns one event and does not raise oper.

**`LinkMutation` is three-way** (`LinkUnchanged`, `LinkMovedMasked`, `LinkMovedVisible`).
The `bool` it replaced conflated "already at target" with "suppressed".
That is why the flap scheduler's no-op log once named two causes, one of which described a guard that did not exist.

**Broadcast path:**

1. The slot store commits and the mutator queues its events on the engine's outbox, both under `outMu`.
   `Deliver` then takes one event at a time from the outbox and runs the steps below for it, outside every lock.
2. The counter-hold hook (`if_counter_hold.go`) reconciles every dial-derived column against the derived oper.
   Columns hold while oper is not `up(1)`, through a per-slot immutable ledger applied at the one `heldDeltasAt` read in `GetDynamicAt`, with a seqlock and two instant clamps that keep polls monotonic. Details in `context/if-counters.md`.
3. `Broadcast` sends a `StateChange` to every registered ON_CHANGE Subscribe listener through a per-stream depth-16 channel, drop-oldest on overflow.
   It drops a zero-`Changed` event rather than fanning out an update for ifIndex 0.
4. The Tier C hook fires, oper-only, gated on `LeafOperStatus`.

**Tier C (`correlate-state-notifications`):** an oper transition fires correlated link traps and syslog for that ifIndex.
`InterfaceState.SetNotify` installs an `atomic.Pointer[func(StateChange)]` hook.
The manager wires it at trap and syslog attach time (`wireStateNotify`) to call `FireForInterface(entry, ifIndex)` on the role-matched catalog entries (`EntriesByRole`, vendor wins per role).
The closure snapshots the exporters under `device.mu.RLock` and fires outside the lock; a closing guard handles teardown.
All mutation sources are covered because they share the single `Broadcast` funnel.

**Events leave an engine in mutation order (`interface_state_outbox.go`).**
`SetLinkState`, `ApplyAdminStatus` and `SetPeerDown` hold `outMu` from before their slot write until their events are appended to the outbox.
`Deliver` broadcasts from the outbox, one drain per engine at a time.
A caller that finds a drain running returns at once, and that drain sends its events.
A caller sends at most the events that were queued when it started.
A goroutine of the engine takes the drain over for the rest, without a gap.

- Events of one engine arrive in mutation order, and the events of one mutation stay adjacent.
- Engines are not ordered against each other.
- Production code never calls `Broadcast` for a mutator's events. It calls `Deliver`.
- The lock order is `linkPropMu`, `outMu`, `familyMu`. Nothing that holds `outMu` calls a listener, the Tier C hook or the counter-hold hook.
- Under a race a caller can return before its own events are out. A REST or SNMP SET reply can then precede its trap.
- The outbox has no cap, because a cap would drop a real change. It grows only while a drain is blocked.
- A shared caller, such as the flap scheduler's one goroutine, never keeps draining for producers that keep mutating.
- A panic in the Tier C hook does not stop the drain and reaches no caller. It is logged, and the events behind it are sent. The caller can sit on the SNMP UDP handler, which has no `recover()`, and the event can be one another producer queued.
- A hook that ends its goroutine, as `t.Fatal` does in a test, ends that drain. The next `Deliver` sends what is still queued.
- Every mutator that can queue events serialises on `outMu`, a parent's cascade included. `Seed` and `SeedPeerDown` queue nothing and do not take it.
- The counter hold runs when a drain reaches the oper event. Under a race a poll right after a REST or SNMP SET reply can read counters that still advance on a port reported down.
- A test that races producers calls `waitDelivered` before it reads its listener, because the last events can still be on the engine's goroutine.
- `SeedPeerDown` is silent and queues nothing.

Before this, each caller broadcast its mutator's events after the mutator returned, with no lock held.
Two producers on one interface could deliver in either order, and a consumer that renders from the event ended on the older state.

Two alternatives were rejected.
A lock held from the mutation to the end of the broadcast would make a resync take the far end's lock under `linkPropMu`, and a device in teardown would stall every propagation.
Dropping older events in the consumers would lose a real change.
Link telemetry volume rides real state changes (`-if-flap-scenario` or REST), and state-driven fires bypass the Poisson global cap on initial transmit.

**Flap scheduler (`flap_scheduler.go`):** one shared min-heap goroutine drives Poisson-distributed flaps per (device, ifIndex), the same shape as `trap_scheduler.go`.
It needs no admin guard.
An admin-down interface is protected by the derivation, so a masked flap moves real state that surfaces when the port is unshut.
Masked flaps are deliberately not logged: at `aggressive` on a shut fleet that is about 30k lines per minute describing the feature working.

**`POST .../oper-status` is breaking:** it sets the link and answers 202 with `{link, oper_status, admin_status, masked, masked_by, peer_down}`.
Under admin-down its effect is masked, not refused, because a 409 would make the contract depend on another leaf.
`masked_by` (nl6#1025) names the cause, present only while `masked` is true: `admin`, `peer` or `parent`, the first clause of `deriveChildOper` that fired, in that function's order. The REST layer adds no rule of its own; a consumer reads the field instead of re-deriving the cause from `peer_down` and `admin_status`.

**Counter roll-up (`if_counter_rollup.go`):** a child with one lower layer serves a hashed share of its parent's served delta.
An aggregate with two or more `ifStackTable` lower layers (from `readStackLayers`) serves the sum of its members', composed inside the same bracket.
The child's packet profile and bases are inherited so the bound is exact per column.
xr-chassis `bundle_members` renders the stack rows.

**Do not reintroduce:**

- A cascade in `ApplyAdminStatus`. Oper is derived; the single CAS is the contract.
- An auto-revert that snapshots the derived oper. It must snapshot `Snapshot().Link`, or a masked POST's revert writes the mask into the link.
- A log line for masked flaps.

## Link propagation across the topology graph

**Rule:** with **`-topology-link-propagation`** (off by default), the far end of a topology link goes down while the near end does not transmit.
The far end's fault is a cause, not a copy.
Its slot carries the `peerDown` bit and `deriveOper` holds an up link `down(2)` under admin up.
The far end's own link is never written.

**What propagates is `StateSnapshot.Transmits`:** admin up and own link up.
Never `peerDown`.
Counting the bit latched a link down: A shut, B held, B's echo stored beneath A's shutdown as `LinkMovedMasked`, both down after `no shutdown`.
Reproduced on 4d873b6.

**Why a cause bit and not a link copy:** a fault on each end composes, and each end's flap schedule, REST POST and auto-revert keep owning their own link.
Copying the near end's link let one end's up fire cut the other's outage short.

**`SetPeerDown` has `SetLinkState`'s contract:** events only on a derived transition (stamping `lastChange`, cascading to subinterfaces), masked beneath admin down or an own fault, a no-op on the same value.

**`publishStateChanges` (`link_propagation.go`) is the one post-mutation helper at every mutation site.**
It calls `Deliver` on the engine and then resyncs the far end.
Sites: the flap scheduler through `FlapSchedulerOptions.Publish`, REST `oper-status` and `admin-status` and their auto-reverts, SNMP SET.
It runs after a masked link move too, because a masked move fires nothing but changes what the port transmits.

**Every call is a resync**, in this order:

1. Resolve both ends to their engines. Resolution reads `sm.mu`, which `DeleteDevice` holds across a teardown.
2. Under `linkPropMu`: re-check the link, read the near end, write the far end. The last resync sees the newest state, and a link removal's release cannot be overtaken.
3. `Deliver` on the far end after the lock, because the Tier C hook takes the far device's `mu`.
   The far end's events were queued by `SetPeerDown` under the lock, so they still leave in mutation order.

**Lifecycle:**

| Event | Action | Visible? |
| --- | --- | --- |
| `AddTopologyLinks` | `resyncLinks(links, false)` | Yes |
| Device publication, both creation paths, beside `invalidateLLDPServedCache` | `resyncDeviceLinks`, which calls `resyncLinks(links, true)` | No, see below |
| Any mutation through `publishStateChanges` | Resync of the moved port's links | Yes |
| `RemoveTopologyLink` | Release | Yes |
| `PruneDevice` in `DeleteDevice`, `Clear` in `DeleteAllDevices` | Ends resolved under `sm.mu`, released after it | Yes |

**Release after a delete:** the delete resolves the pruned ends under `sm.mu` and releases them after the unlock, because the flush fires traps and syslog.
Resolved under the lock, each end names the device that held the pruned link, never a device created at the freed IP after the unlock.
The release also skips an end whose port has a link again (`releaseEnds` checks `PeerOf` under `linkPropMu`).
A link added to the freed port in that window was resynced under the same mutex, so its hold is already right.
A device recreated at the freed IP is protected by both: it holds a port only through a new link, and the skip leaves that port alone.
The skip is the one that keeps a relinked port's hold, so the lock does not make it redundant.
The optical alarm evaluator follows the same rule: a delete deregisters the deleted device's engine (`DeregisterEngine`), never every entry at its IP.

**Silent seed at publication (nl6#1029):** with **`-topology-config`**, a port seeded down holds its partner from the moment the later of the two devices is published.
`SeedPeerDown` sets the bit and the counter hold with no event and no `lastChange` stamp, on both ends.
That includes the existing partner's port, which was up only because its neighbour did not exist yet.
Every other path stays visible.

**Edge cases:**

- A missing device, or an `ifIndex` its device does not have, holds nothing and takes nothing.
- A seed never clears a bit in practice. A port carries one link (`AddLinks` rejects a second), a fresh engine holds no bit, and a pruned partner was released visibly by `PruneDevice` first. The symmetric write stays because the same-value no-op is what makes a resync idempotent.
- A device type with no engine transmits.
- `Transmits` reads the port's own admin and link only, so a subinterface end does not propagate its parent's outage. Decided in nl6#1028 and documented: link physical ports, units follow through their parent (LLDP runs on the physical port; a parent fault reaches the far side through the physical link). A subinterface end logs one warning per end at resync (`warnSubinterfaceEnd`).
- `StateChange.PeerDown` lets the IOS XE NETCONF dialect treat a held port as carrier-less (`iosxeSuppress`).
- The REST body reports `peer_down`. On an `oper-status` POST, `masked` is true while the bit holds an up link down, and `masked_by` is `peer` unless admin is also down (then `admin`: the engine returns on admin first).
- `downEnd` in the graph names only ends down by their own admin or link.

**Do not reintroduce:**

- Propagating `peerDown` instead of `Transmits`.
- Writing the far end's link.
- Broadcasting under `linkPropMu`.
- Broadcasting a mutator's events from the caller. Use `Deliver`.

## Subinterfaces follow their parent

**Rule:** `deriveChildOper` wraps `deriveOper`.
A child that would be up reads `lowerLayerDown(7)` while its parent is not up.
Its own forced state wins.
The child's stored link and admin are never written.

**Parent sources**, in order:

| Source | Rule | Where |
| --- | --- | --- |
| Name | `<parent>.<canonical uint32>` via `splitSubinterfaceName` (`interface_hierarchy.go`) | Catalogue `subinterfaces` key, engine parent table, legacy resolver |
| `ifStackTable` | `stackedParents`, `ifStackStatus.<higher>.<lower>` = `active(1)` | Only where the name rule gives none; how Nokia's `toWAN` follows `port 1/1/1` |

The engine's parent table (`setParents`) is built in `InitIfCountersWithScenario` before publish, immutable, one level.
The stack is cached per `*DeviceResources`.
Hierarchy warnings log once per process, since the hierarchy is rebuilt per device.

**Cascade:** a parent's visible transition CAS-stamps each moved child's `lastChange` and returns the child's event after the parent's.
That is why `SetLinkState` returns `(LinkMutation, []StateChange)`, and all of them are queued and delivered.
It is what gives the unit its ON_CHANGE update from every mutation source.

**Traps:** `linkRoleFor` fires no trap for `up(1)` to `lowerLayerDown(7)` in either direction.
RFC 2863 keys both traps on `down(2)`, so a port bounce sends its unit no unpaired `linkUp`.
Events carry `PrevOper` for consumers that need the pair.

**Locking:** mutations inside a family hold `familyMu`.
A child's oper reads its parent's slot.
Per-slot CAS alone let a stale cascade stamp a child with an older parent transition (`ifLastChange` went backwards), and let a child move derive from a parent that changed before its CAS.
Interfaces outside a family never take the lock.

**Who sees a child:**

| Consumer | Behaviour |
| --- | --- |
| gNMI | Hides only `NamedSubinterface`s, served under their port's `subinterfaces`; a stacked child stays an interface |
| `FlapScheduler.Register` | Skips `Linkless` interfaces: children and `softwareLoopback(24)` |
| Legacy `pathResolver` | Skips children on `*`, answers `NotFound` for a child name, drops child events in `changedUpdatesForPath`; this is why dial-out lists what dial-in lists |

## `-if-scenario` is a seed

**Rule:** **`-if-scenario`** is applied once per device at init.
There is no read-time override (nl6#692).

`scenarioSeed` (`if_state.go`) overlays the scenario on the JSON `.7`/`.8` rows inside `InitIfCountersWithScenario`'s seed loop, through `Seed`.
Not through the mutators: they stamp `lastChange` and broadcast, so a fleet would report a transition per interface at boot and fire Tier C link telemetry for state that never changed.
The flag is validated at startup (`IfStateConfig.validate`), fatal after `-help` and `-version`.

**Scenario 1 seeds admin only and preserves the link (nl6#694).**
Writing the link down too would model 30,000 severed cables rather than 30,000 shut ports, so unshutting a port would leave it dead.
It had to write oper as well while a cascade existed.

**Scenario 2 is the identity.**
The default fleet's wire output is unchanged except at the 18 `cisco_nexus_9500` interfaces (ifIndex 33-40, 51-60) whose JSON ships `ifAdminStatus = 2` with `ifOperStatus = 1`.
The derivation serves those `2`.
The rows are not edited: read as a link seed, `ifOperStatus = 1` on a shut port means the cable is good.

**The defect (nl6#692):** `findResponse` asked the cycler before `getIfStateOverride`.
The cycler has served `.7`/`.8`/`.9` from the engine since v0.8.0, so the override was dead on every engine-backed device and was never wired into GETNEXT or GETBULK.
The flag had done nothing for 22 releases while `cli-flags.md` documented four working scenarios.
The issue reported the inverse of the defect; the probe is what caught it.

**Measurement:** `TestShippedServedStateDigest` and `TestServedStateDigestMovedOnlyAtTheNexusRows` (`if_served_state_digest_test.go`).
nl6#694 had to build them because `shippedTagDigest` and `shippedOIDEncodingDigest` read resource files, not served values.
Neither could witness a change to `.7`/`.8`/`.9`, so nl6#693's "byte-identical" acceptance line named a measurement nothing implemented.

**Do not reintroduce:** a read-time override.
It shadows a SET and a REST POST, which is what nl6#692 was filed for, and re-splits GET from the walk.

## REST auto-revert

**Rule:** `POST .../oper-status` and `POST .../admin-status` accept an optional `duration` field.

```json
{"status":"DOWN","duration":"30s"}
```

| Behaviour | Detail |
| --- | --- |
| Snapshot | The handler snapshots the pre-mutation slot value at POST time; for `oper-status` that is `Snapshot().Link`, never the derived oper |
| Timer key | `SimulatorManager.revertTimers`, one inner map per device IP keyed by `(ip, ifIndex, isOper)`; a later duration POST on the same leaf cancels the first, takes its slot and inherits its `revertTo`, so a chain restores the value from before it began (nl6#1160); only the POST that starts a chain snapshots |
| Serialisation | `DeviceSimulator.ifRevertMu`, held by a duration POST from reservation to arming its timer, and by the revert goroutine around its `done` CAS and mutation (the CAS inside the lock, or a fired timer restores after the POST that superseded it); lock order `ifRevertMu`, then `sm.mu`, then `revertMu`; plain POSTs take no lock |
| Cancellation | `device.Stop()` cancels per-device timers, `manager.Shutdown()` cancels all |
| Duration cap | 24h (`maxRevertAfter`); over cap returns 400 |
| Pending cap | 100 pending keys per device, both leaves counted (`maxRevertTimersPerDevice`, the length of the device's inner map, under `revertMu`); a new key over the cap returns 429 with no `Retry-After`; a supersede is never refused |
| Rate limit | On-demand HTTP fires bypass the flap scheduler's `-if-flap-global-cap`, matching the trap and syslog convention for test-harness use |

**The chain rule is NOT the fidelity and profiling rule (nl6#1160).** Both of those (`fidelity_api.go`, `profiling.go`) keep the restore target only on a same-direction supersede and end the chain on an untimed toggle. The interface leaves do neither: every timed supersede inherits, in any direction, and a plain POST leaves the chain alone. Two reasons. These leaves have three values, so "same direction" has no meaning: the issue's own case, `DOWN` then `TESTING`, must return to the state before both, which a direction rule would treat as a new chain restoring `DOWN`. And a plain POST does not cancel a pending revert here (it never did), so letting it end the chain would leave a timer restoring a value nobody chose. The cost is the fidelity "peek" case: `DOWN` for 1h then `UP` for 2min restores the pre-chain value after 2min, and nothing stays pending to finish the hour.

**Why the lock is per device, and what it costs (nl6#1160).** `ifRevertMu` spans `publishStateChanges`, so the trap, syslog, gNMI and NETCONF fan-out and the far-end resync run under it, in the POST and in a fired revert. Timed POSTs and reverts on different interfaces of one device therefore queue behind the slowest broadcast; before, a slow notify hook stalled one goroutine. A per-`(ifIndex, leaf)` lock would avoid that, but it needs a map with its own lifetime and cleanup, while a field on `DeviceSimulator` dies with the device and gives a recreated device a fresh lock. The wait stays per device: listener fan-out (gNMI ON_CHANGE, NETCONF) is a non-blocking oldest-drop send, syslog TCP and TLS writes carry a deadline, and traps and UDP syslog are single datagram writes. No path takes `ifRevertMu` while holding `sm.mu`, `revertMu` or `device.mu`, and `device.Stop()` never takes it. Holding the lock through arming the timer, rather than only through the mutation, is for one deferred unlock, not for correctness.

**Reserve before you mutate (nl6#1137):** `mutateInterfaceState` reserves the slot with `reserveAutoRevert` after validation and before the snapshot and the mutation, and starts the goroutine with `runAutoRevert` after it.
The cap used to be checked after the mutation had been broadcast.
A 429 then left the interface moved, the trap, syslog, gNMI update and far-end transition sent, and no revert registered.
Reserving first also cancels a superseded timer before it can fire between the new POST's mutation and its registration.

Every read or write of `revertTimers` happens under `revertMu`.
The map is per device, so a device sweep touches that device's entries only.
The lock is never held across a mutation, a broadcast or a wait on `finished`, so it never meets `device.mu`.
The goroutine counter (`revertTimerCounts`) is a separate number: it is the drain barrier of `awaitAutoRevertsForDevice` for goroutines whose entry a supersede replaced.
A panic that unwinds `mutateInterfaceState` between the reservation and `runAutoRevert` is caught by a deferred `abandonAutoRevert`, which frees the slot, drops the counter and closes `finished`. No test reaches that call site: no seam makes the state engine panic, so `TestAbandonAutoRevert_FreesTheReservation` drives the helper directly, and a guard that never calls it passes every test.

**Check the device and reserve under `sm.mu` (nl6#1153):** the handler looks the device up, validates, and only then reserves.
A delete in between ran its sweep (`device.Stop()` → `cancelAutoRevertsForDevice`) before the entry existed.
The entry then outlived the device, held a slot of any device recreated at the IP for up to 24h, and fired on the dead state engine under an IP that now belongs to another device.
Worse, when the recreated device already held a revert on the same key, the stale reservation counted as a supersede and cancelled that live revert.
So the handler takes `sm.mu.RLock`, checks that `devicesByIP[ip]` is still the device it looked up, reserves, and releases the lock; a mismatch answers 404 before anything is touched.
The read lock excludes `DeleteDevice`, which sweeps and unindexes under the write lock.
`DeleteAllDevices` unindexes under the write lock and sweeps later, outside it, so a passing check leaves the entry for that sweep.
When a sweep cancels the entry after the check, `runAutoRevert` arms no timer and the goroutine exits on the closed `stop`.
The POST may still move the dying device's state once; a POST without a duration does the same.
Lock order is `sm.mu` then `revertMu`, the order `DeleteDevice` already takes, and no `revertMu` section takes `sm.mu`.
A recheck after the reservation was tried first and is not enough: by then a supersede has already cancelled the live timer.
`ifStateLookupProbe`, nil in production, stands a test between the lookup and the reservation.
`TestAutoRevert_DeleteBetweenLookupAndReserveLeavesNothing` (delete and recreate, both leaves), `TestAutoRevert_DeleteAllBetweenLookupAndReserveLeavesNothing` and `TestAutoRevert_StalePostDoesNotSupersedeLiveRevert` (both leaves) each failed 20 of 20 runs with the identity check removed.
Their device is marked running because `Stop` returns before the sweep on a hand-built device that is neither running nor serving.

**Do not reintroduce:**

- A cap check after the mutation. It broadcasts a change the caller is told was refused.
- Reserving without checking the device under the same `sm.mu` read lock. A delete between the lookup and the reservation leaves an orphan the sweep never saw, or a supersede that cancels the recreated device's revert.
- A cap that counts goroutines. It refuses a supersede, and merging it with the drain counter breaks the barrier for superseded goroutines.
