---
sidebar_label: "Run a scenario"
description: "Run a load-test scenario from submit to report, use fidelity mode and run isolation, reconcile the counts, and fix failed runs."
---

# Run a load-test scenario

The operating guide for the nl6 load-test scenario subsystem: the lifecycle, fidelity mode, run isolation, reconciliation, and troubleshooting.
New to the feature?
Start with the [overview](../reference/loadtest-overview.md).
For copy-pasteable recipes by use case, see the [runbooks](./loadtest-runbooks.md); for endpoints and shapes, the [REST API](../reference/loadtest-api.md) and [report schema](../reference/loadtest-report-schema.md).

Each scenario targets one of the eight push protocols: **syslog**, **SNMP trap/inform**, **NetFlow v5/v9**, **IPFIX**, **sFlow**, **gNMI dial-out**, and **YANG-Push**.
Each protocol opts a device in via its own export config; the scenario gates whichever protocol it targets.
Concurrency limits are in the [submit reference](../reference/loadtest-api.md#post-apiv1scenarios-submit).

## Run a fidelity check

The lifecycle is `submit → arm → start → (window elapses) → stop → report`.
[Runbook 1](./loadtest-runbooks.md#1-check-syslog-fidelity-at-a-fixed-rate-the-baseline) walks it with `curl`, one command per step.

To **reconcile**, sum `in_window + drain` per `counters[]` row and compare to your monitor's received count for the same `(protocol, source_ip, collector)` tuple.
`send_failures` vs `dropped` separates "nl6 could not send" from "nl6 sent but the wire lost it".
See the [report schema](../reference/loadtest-report-schema.md#the-ledger-identity).

**Prefer a browser?** Add `?format=html` for a self-contained page (stat cards, a loss-localization bar chart, and the participant table) you can eyeball or attach to a run report; `?format=csv` gives the flat join-ready projection.
JSON (no `format`) stays the machine source of truth.

## Fidelity mode

**`-fidelity` makes a silent fleet.**
By default every device starts pushing its background telemetry (flow, SNMP traps, syslog, gNMI dial-out, YANG-Push) on its own cadence the moment it comes up.
So a scenario's window is mixed in with steady background noise, and the fleet keeps emitting after the run ends.
Start nl6 with **`-fidelity`** to invert that: the fleet is **silent**, with no autonomous push leaving any device, **except** during a running scenario's `[T0,T1)` window, where only that scenario's gated traffic flows.
Silence before the run, only the scenario during it, silence again after.

Fidelity is also togglable **at runtime**, which is what you want when bracketing a measurement on a fleet you would rather not rebuild.
A restart destroys every REST-created device.
Toggle it with:

```console
curl -sX POST $NL6/api/v1/fidelity -H 'Content-Type: application/json' \
  -d '{"silent": true}'

# or bound it, so it restores itself even if you forget
curl -sX POST $NL6/api/v1/fidelity -H 'Content-Type: application/json' \
  -d '{"silent": true, "duration": "20m"}'

curl -s $NL6/api/v1/fidelity   # value in force, startup flag, pending revert
```

`GET` reports the value in force **and** the startup flag separately: once the value is mutable, `-fidelity` is only a default, and a surface reporting the flag alone would assert something the engine may have stopped honouring.

- Devices still answer **polls** (SNMP / SSH / HTTPS) normally. Fidelity mutes only autonomous *push* telemetry.
- Explicit **on-demand** fires (`POST /api/v1/devices/{ip}/{trap,syslog}`) still go through. They are a deliberate action, not background chatter.
- Fleet-wide, **off by default**. Set at startup with `-fidelity` or toggled at runtime via `POST /api/v1/fidelity`. A `duration` auto-reverts and is capped at 24h.
- It is **the** way to silence a fleet. A per-device `interval` or `tick_interval` is rejected with `400`, because every device fires at the simulator-wide `-syslog-interval`, `-trap-interval` or `-flow-tick-interval` cadence.
- It mutes **autonomous** push. A gNMI **dial-in** subscription is client-initiated (the collector `Subscribe`d), so it keeps streaming. Cancel the subscription if you need the gNMI path quiet too.

The payoff is the cleanest possible measurement environment: a report you can diff against a collector with zero background contamination on either side.
Add `-fidelity` to any launch command in the [runbooks](./loadtest-runbooks.md).

## Isolate a NetFlow v5 run (time window and source IP only)

NetFlow v5 has no in-band field a scenario could tag.
Filter the collector's v5 records to the participant source IPs **and** the window `[T0,T1)` before diffing against the report's `sent`.

## Isolate experiment traffic with run tags

On a **shared collector**, one that also receives background/production telemetry, you must separate this run's traffic from the noise before reconciling.
Each protocol is isolated by its **native lever**; the report's `metadata.run_tags` records the mechanism + value so you know how to filter.
This is *tag-what-exists*: the levers below are already carried by the wire encoders (or, for PEN-dependent ones, degrade cleanly).

The table of levers, one row per protocol, is [Run-tag levers](../reference/loadtest-report-schema.md#run-tag-levers) in the report schema.

- **In every case** the measurement window `[T0,T1)` plus the participant source IPs already narrow the traffic; the per-protocol lever adds a second, in-band discriminator where one exists.
- **PEN-dependent levers degrade gracefully.** Syslog SD-PARAM and the SNMP enterprise varbind need an IANA **Private Enterprise Number**. Without one (`-scenario-pen` unset, the default), `run_tags.mechanism` is `window_source_ip` and `run_tags.degraded` is `true`, and you fall back to window + source-IP isolation, which is always available. Set `-scenario-pen <n>` once your PEN is registered to activate the clean levers; `run_tags.value` then carries the `runId` a receiver keys on.

## Reconcile the report

The instrument's one job is to make loss **measurable**.
The arithmetic:

```
sent       = in_window + drain          (per counters[] row, or summed)
received   = your monitor's count for the same (protocol, source_ip, collector)
loss_ratio = (sent − received) / sent
```

### Reconcile with `nl6-reconcile`

`nl6-reconcile` does the join for you.
It is **read-only**: give it a saved report and your collector's received-counts export, and it outer-joins on `(protocol, source_ip, collector)` and prints `loss_ratio` per key with an in-flight tolerance band.
See [Get nl6-reconcile](#get-nl6-reconcile).

```bash
# Report as JSON (or CSV via ?format=csv); received as a collector CSV export.
curl -sf $NL6/api/v1/scenarios/$ID/report > report.json

nl6-reconcile -report report.json -received collector.csv
# PROTOCOL  SOURCE_IP   COLLECTOR     SENT  RECEIVED  DELTA  LOSS%   STATUS
# syslog    10.42.0.1   10.0.0.9:514  1000  1000      0      0.00%   OK
# syslog    10.42.0.2   10.0.0.9:514  1000  950       50     5.00%   RESIDUAL
#
# Summary: 2 keys | 1 OK | 1 flagged | tolerance 0.50% | sent=2000 received=1950 fleet_residual=2.50%
#
# NOTE: shortfalls above are UNCLASSIFIED (RESIDUAL, or MISSING with no received row).
# Still-queued messages are backlog and resolve themselves; drained-and-missing
# messages are loss and do not. Re-run with -drained once the collector's input
# queue has emptied to classify them.
```

- **Inputs.** `-report` takes the report **JSON** or the flat **CSV** projection (auto-detected). `-received` takes a **CSV** (`protocol,source_ip,collector,received` columns) or a **Prometheus range-query result** (`/api/v1/query_range` JSON, where the last sample of each series is the received count, keyed by its `protocol`/`source_ip`/`collector` labels). Either input may be `-` for stdin.
- **Tolerance.** `-tolerance 0.005` (default 0.5 %) is the in-flight band: `|loss_ratio|` within it is `OK`. Records still on the wire at `T1` cause a tiny delta that is not real loss. Widen it for lossy paths, tighten to `0` for an exact check.
- **Statuses.** `OK` · `RESIDUAL` (received < sent, queue state unknown) · `LOSS` (received < sent **and** you passed `-drained`) · `DUP` (received > sent, meaning duplication) · `MISSING` (in the report, no received row: a join gap, or the 100 % case of the same shortfall ambiguity (`loss_ratio` 1, or 0 when the key sent nothing), so it is unclassified without `-drained` too) · `PHANTOM` (received but not in the report, meaning background noise leaked into your export; see the run-tagging notes to isolate it) · `EMPTY` (sent 0 and received 0, only with `-nonempty`; never a failure on its own).
- **`-drained`: classify the shortfall.** A shortfall measured while the collector's input queue is still draining is **backlog**, and backlog resolves itself. The same shortfall measured after the queue has emptied is **loss**, and loss does not. They have opposite remedies, so `nl6-reconcile` will not guess: it cannot see your collector's queue, and by default reports a shortfall as `RESIDUAL`. Pass `-drained` once the queue has emptied to assert the run is over and get `LOSS`. Reporting a single unclassified residual as loss is the defect this flag exists to prevent. See [Collector ceiling](../explanation/loadtest-collector-ceiling.md).
- **`-nonempty`: fail a run that sent nothing.** Without it, a report where nothing was sent and nothing was received reconciles as `OK` and exits 0, although nothing was measured.
  With `-nonempty`, a row with sent 0 and received 0 carries status `EMPTY`, and the run exits 1 when the report's sent total is zero.
  A single `EMPTY` row in a report that sent something does not fail the run.
  `EMPTY` needs a received row for the key with a count of 0.
  A key with no received row at all is `MISSING` and fails the run, with or without the flag.
  A collector that creates a counter series on its first increment has no series for a counter that never moved, so a zero key from a Prometheus range result is usually `MISSING`.
  A series that is present at 0 gives `EMPTY`.
  Zero rows are legitimate with the `linear`, `sine` and `staged` profiles at a low rate, and with windows shorter than a gNMI sample interval or a flow export tick.
  Without the flag, the CSV and JSON output are unchanged.
- **Output names for pipelines.** Without `-drained` a shortfall row carries status `RESIDUAL` in all three formats: the `STATUS` column in text, the `status` column in CSV and the `status` field in JSON. With `-drained` the same row carries `LOSS`. Match on both values.
- **Summary line.** Only the text format prints it. The fleet figure is labelled `fleet_residual=` without `-drained`, `fleet_loss=` with it, and `fleet_delta=` when the figure is zero or negative. Without `-drained`, a `NOTE:` block follows whenever a row is `RESIDUAL` or `MISSING`. With `-nonempty`, an `| N empty` count follows when a row is `EMPTY`. A final `NOTE:` block follows whenever the sent total is zero, with or without `-nonempty`.
- **Exit code.** `0` when every key is `OK` or `EMPTY`, `1` when any key is flagged, so `nl6-reconcile` drops straight into a CI gate. With `-nonempty` it is also `1` when the sent total is zero. When `-nonempty` is the only reason for the failure, a line on stderr says so, because CSV and JSON carry no `NOTE:`. Use `-format csv|json` for a machine-readable diff.

#### Get nl6-reconcile

`nl6-reconcile` is a small, stateless, **cross-platform** Go CLI.
It runs wherever you diff (your laptop, a CI runner, the monitoring host), not on the Linux-only simulator host.
Three ways to get it:

- **Download a release binary** (recommended). Grab `nl6-reconcile-<os>-<arch>` from the [releases](https://github.com/labmonkeys-space/nl6/releases) for `linux` / `darwin` / `windows` × `amd64` / `arm64`, then `chmod +x` and put it on your `PATH`.
- **`go install`** (any platform with a Go toolchain):

  ```bash
  go install github.com/labmonkeys-space/nl6/go/cmd/nl6-reconcile@latest
  ```

- **From source**: `make reconcile` builds `go/nl6-reconcile`; run it as `./go/nl6-reconcile` or copy it onto your `PATH`.

`nl6-reconcile -version` prints the build version (stamped from the same release tag as the simulator, so a report's `metadata.nl6_version` and the diff tool's version together pin a reconciliation).

To reconcile **by hand** instead:

1. **Join** the report's `counters[]` (or the [CSV projection](../reference/loadtest-report-schema.md#csv-projection)) against your monitor's received-counts export **on `(protocol, source_ip, collector)`**. The report is keyed by exactly that tuple so the join is 1:1.
2. **Per row**, compute `loss_ratio`. `0` = perfect fidelity. A positive ratio localizes to that `source_ip`; a *negative* ratio (received > sent) means **duplication** in the path (retransmits, a misconfigured fan-out).
3. **Loss model.** `sent` is the exact denominator, so any shortfall is real wire or collector loss. The `examples/scenario-syslog-fidelity` "injecting known loss" section shows an injected drop recovered by this arithmetic.

### Diagnose numbers that don't add up

- **`received` < `sent` but the network is fine** → the collector host is dropping datagrams before your monitor counts them. Check the kernel UDP drop counters: `nstat -az | grep -i Udp` or `cat /proc/net/snmp | grep Udp:`. A rising **`UdpRcvbufErrors`** / **`InErrors`** means the receive buffer overflowed under burst. Raise the collector's `SO_RCVBUF` (or `net.core.rmem_max`) and re-run; that loss is on the collector, not the wire.
- **`received` == 0 despite `sent` > 0** → almost always the collector host's **`rp_filter`** dropping `10.42.0.0/16` source IPs (see *Fix an unreachable collector* below), not real loss.
- Always confirm the join tuple matches: a mismatched `collector` column means you are diffing against the wrong receiver.
- **`sent` far below `informational.requested`** → the shared global cap throttled the run, and the shortfall is in `informational.deferred`. Deferred fires were not fired and are not loss. Raise the cap, lower the rate, or accept the throttle.

## Validating a collector against the report

For flow scenarios (`netflow5` / `netflow9` / `ipfix`) the report's [`applications[]`](../reference/loadtest-report-schema.md#applications--fleet-wide-flow-traffic-ground-truth) block is the trusted-sender ground truth for per-application traffic: total `bytes` / `packets` / `records` and `avg_bytes_per_second` per `(l4_proto, dst_port)`.
To validate a collector's per-application view (a "Top Applications" dashboard or equivalent) against it:

1. **Reconcile on totals, not time buckets.** nl6 attributes a flow's bytes at the moment its record hits the wire; collectors **interpolate** each flow's bytes across its `[flowStart, flowEnd]` interval (shipped-profile flow durations run up to 300 s). Per-bucket series will never line up. `sub_window_bytes` is a sanity curve, not a reconciliation target.
2. **Pad the collector-side query window** to `[t0 − max profile flow duration, drain_end + slack]`. The lower pad captures bytes the collector interpolates before `t0`. The upper bound must reach `drain_end`, because `sent` includes `drain` records written at or after `t1`. Add a second or two of slack for collector timestamping and clock skew. Filter by the `counters[].source_ip` set.

   A report carrying `drain_stragglers` has no such bound, because its uncancelled sends land after `drain_end` ([drain barrier](../reference/loadtest-report-schema.md#the-drain-barrier-is-bounded)); re-run it.
3. **Join on `(l4_proto, dst_port, application_id)`, not on names.** Collector classification is user-configurable; `app_hint` and `application_name` are convenience labels only. `application_id` is the wire `applicationId` (IE 95) as an integer and is absent on plain rows, so a mixed NBAR2 and plain fleet reports two rows for one port; sum them if your collector does not separate AVC records from plain ones. Generated source ports sit in the IANA dynamic range (≥ 49152), so a collector rule matching registered ports on either side of the flow cannot reclassify nl6 traffic away from its destination-port application.
4. In **fidelity mode** the fleet is silent outside the window, so the block is the *complete* record of what the trusted sender emitted. Any collector-side surplus is foreign traffic, any deficit is loss or misclassification.

5. **For NBAR2 participants, reconcile the decoded AVC fields on the same totals basis.** Sum the collector's decoded records by `(protocol, destination port, applicationId)` and compare `records`, `octetDeltaCount` and `packetDeltaCount` sums against `applications[]`; then sum by `(applicationId, HTTP host)` and `(applicationId, URI)` and compare against the [`l7_values[]`](../reference/loadtest-report-schema.md#l7_values--layer-7-values-from-nbar2-records) rows. Per field, the `l7_values` total is at most the `applications` total, never necessarily equal, because a record without a host or URI has no `l7_values` row. `make test-interop-ipfix` does exactly this against a real IPFIXcol2 with no tolerance band and is the reference for the method; see [flow export](../reference/flow-export.md#interoperability).

`sflow` scenarios have no `applications` rows: sFlow byte volumes are derived by sampling extrapolation at the collector, which is not comparable to record-byte totals.

## Sync clocks for time localization (chrony/NTP)

Reconciliation totals need no clock agreement.
[Time localization](../reference/loadtest-report-schema.md#loss-localization) does, because you bucket your received records against nl6's `T0`.
If the two hosts disagree on the wall clock, a loss in one bucket appears smeared across its neighbours.

- Run **chrony** (or ntpd) on both the simulator host and every collector host, disciplined to the **same** upstream sources. Confirm with `chronyc tracking`, and keep the estimated offset well under one `sub_window_duration` (a 30 s window → 3 s buckets → sub-second sync is ample; tighten for shorter windows).
- The report's `metadata.t0`/`t1` are the simulator's clock. Bucket your received records against **that** `t0`, not your own start time.
- Fleet totals and `loss_ratio` are unaffected by skew. Only the per-bucket `sub_windows` attribution is. If localization looks smeared but totals reconcile, suspect clock skew before suspecting the pipeline.

## Troubleshoot arm failures

`arm` never fails wholesale for a bad participant.
It lists each one in `excluded[]` as `{device, reason, remediation_hint}`.
Check that list before `start`.
On a large run the list is a sample; read the counts as described under [arm](../reference/loadtest-api.md#post-apiv1scenariosidarm-arm).

| Symptom | Cause | Fix |
|---------|-------|-----|
| `excluded[].reason = "device not found"` | The participant IP is not in the live fleet. | Create the device (`POST /api/v1/devices`) before arming, or remove it from `participants`. |
| `excluded[].reason = "device has no syslog exporter"` | The device exists but syslog export is not enabled on it. | Enable syslog export on the device with the `-syslog-collector` seed flag (auto-start batch) or a per-device `syslog` block in `POST /api/v1/devices`. |
| `excluded[].reason = "device deleted between arm and start"` | The device was deleted in the arm→start gap (before the freeze). | Re-arm after the fleet is stable. |
| `start` → `409 … 0/N participants armed` | Every declared participant was excluded (or, with `participants_cidr` only, no live device matched any prefix, and prefix non-matches are silent, so `excluded[]` can be empty). | Fix the exclusions above, or check the prefixes against the fleet's addressing; you cannot start a scenario with no armed devices. |
| `POST /scenarios` → `400 … has host bits set; the canonical form is …` | A `participants_cidr` entry like `10.42.1.5/16`: a host address where a network was meant. | Use the canonical (masked) prefix from the error message, or a `/32` if one address was intended. |
| `POST /scenarios` → `400 … is covered by …; a nested prefix adds nothing` | One prefix contains another (or repeats it). | Remove the narrower prefix. The wider one already selects every address in it. (An explicit `participants` entry inside a prefix is fine: that is the loud-miss assertion form.) |
| `arm` → `409 selectors resolve to N live devices, exceeding the 100000 participant cap` | The prefix selector matched more of the fleet than a scenario may hold. | Narrow the selector or shrink the fleet, then re-arm; a refused re-arm leaves the previous arm intact. |
| Armed count is lower than the prefix "should" match | Addresses inside a prefix with no live device are silently skipped. A typo'd prefix can half-match without any error. | Declare `expect_participants` so the shortfall is refused instead of measured. Without it, compare `participants_armed` against your expected fleet size by hand. |
| `start` → `409 expected N participants, M armed` | The armed count differs from `expect_participants`. | Read the readiness `expectation_mismatch`; the [arm reference](../reference/loadtest-api.md#post-apiv1scenariosidarm-arm) explains each direction. Fix the selectors, the fleet or the expectation, then re-arm. |
| `POST /scenarios` → `409 too many active scenarios` | 8 scenarios are already non-terminal. | Stop / abort / `DELETE` one first (`GET /api/v1/scenarios` lists them with their phases). |
| `arm` → `409 … participant(s) are claimed by scenario …` | Those devices belong to another non-terminal scenario of the same protocol. A device takes part in at most one scenario per exporter at a time. | Stop or delete the named scenario, or narrow this one's participants. Note an **armed** scenario already holds its fleet, even when it is not running, so cancelling it releases the devices. |
| `start` / `stop` → `409 cannot … in phase …` | Illegal lifecycle transition. | The `409` body names the current phase and the resolving verb; follow the [phase/verb matrix](../reference/loadtest-api.md#phase--verb-matrix). |
| `report` → `409 … available only after stop or abort` | The scenario has not finalized yet. | Stop it (or wait for the window to auto-close at `T1`), then re-request the report. |
| Device create, delete-all or single-device delete → `409`, message `fleet membership is frozen by running scenario(s) …` | Membership is frozen while a scenario runs, so counter deltas can't be corrupted mid-window. | Wait for the scenario to finish, or stop it. |

### Fix an unreachable collector

If the scenario runs but your monitor receives nothing:

- **`report.send_failures` is high** → nl6 itself could not send (socket bind failure, no route). Check the device's configured collector `host:port` and that the simulator container can reach it.
- **`report.sent` is high but the collector received 0** → the datagrams left nl6 but were dropped en route. The usual culprit is the collector host's **reverse-path filter** rejecting UDP with `10.42.0.0/16` source IPs when `-syslog-source-per-device=true` (the default). Relax it (`net.ipv4.conf.*.rp_filter=0` or `2`) or run with `-syslog-source-per-device=false` so datagrams carry the simulator's own source IP.
- Confirm the device's collector matches where your monitor listens (`counters[].collector` in the report).

## Account for heartbeat and silence alerts

**A scenario suppresses its participants' ordinary background cadence on the scenario's protocol for the entire time it is armed and running.** Before `T0`, background fires from armed participants are *generation-suppressed* (`informational.background_suppressed` in the report counts them).
This is intentional, because it keeps the measurement window clean.
It means:

- **Silence-based alerts** (heartbeat monitors, "no syslog in N minutes" detectors) watching a participant **may fire during a scenario** because the device's normal chatter on that protocol is paused. Schedule fidelity checks in a maintenance window, suppress those alerts for the participants, or keep windows short.
- A participant's other protocols are unaffected: a device in a syslog scenario keeps sending its flows, traps, gNMI dial-out and YANG-Push on their usual cadence. Turn on [fidelity mode](#fidelity-mode) to mute them too.
- Non-participant devices are unaffected. Their background cadence continues.

## Choose participant cardinality and rate

A scenario may name up to **100,000 participants**, which is a *bounds* limit, not a throughput promise.
The two dimensions have separate ceilings and the interesting one is usually cardinality:

- **Cardinality is what the instrument measures.** The ledger reconciles on `(protocol, source_ip, collector)`, and the failure modes a fidelity check exists to expose are all per-source: `rp_filter` drops, neighbour-table pressure, collector per-agent state, and node cardinality in the monitoring system. **Rate cannot substitute for distinct source IPs.** 4,300 devices at 7/s loads a collector's throughput about like 30,000 at 1/s, but tells you nothing about whether the pipeline survives 30,000 agents. (Participants are a **set**: a repeated IP is rejected at submit, so cardinality is always the number of entries you sent.)
- **Aggregate rate has its own, lower ceiling.** `syslog` and `snmp-trap` fire inline on a single scheduler goroutine (one datagram per event), so their aggregate throughput is bounded by one core's per-event cost regardless of how the per-device rate and participant count are divided. Flow protocols are far cheaper per record because v9/IPFIX pack many records per datagram.

  **That ceiling has not been measured.** A per-event cost estimate of ~3 to 5 µs puts it somewhere around 200k to 350k events/s per subsystem, but this is an *estimate from code inspection*, not a benchmark.
  Treat it as an order of magnitude, and measure on your own hardware before designing a run that depends on the exact number.

- **Flow protocols have a hard per-device rate ceiling, around 8.1 to 9.2 records/s at the default 5s tick.**
  A flow scenario is paced by sizing the device's flow cache, and the cache cannot exceed `MaxFlows` (256), so the reachable rate is `MaxFlows / residency`: roughly 8.1/s for the GPU-server profile up to 9.2/s for the campus-switch one.
  Residency is `mean-flow-lifetime + half the tick interval`, so **the ceiling falls as the tick lengthens**: at `-flow-tick-interval 60` residency is about 59s and the ceiling roughly 4.3/s, half the figure above.
  Compute it from the formula rather than quoting the number when the tick is not the default.
  The second term is the sweep delay, because expiry is noticed by a poll rather than at the instant a deadline passes.
  A rate above a participant's ceiling **excludes that participant at arm**, with the ceiling in its `excluded` reason, rather than silently under-delivering.
  Fleet throughput scales with participant count; per-device rate does not scale past the cache.
  Flow is not a protocol to drive hard per device.

- **`rate_profile` is not supported for flow protocols** and is refused at submit. Resizing the cache moves the rate with a lag of about one mean flow lifetime (~29s at the shipped defaults, measured at 1.03x), so a ramp shorter than that would be smeared into a shape that is neither the profile requested nor a constant. Use a constant rate for flow, or drive the shape with `syslog`.

- **`rate` does not set the flow tick cadence.** The cadence follows `-flow-tick-interval`, clamped so a short window still gets enough batches to report a rate. Ticking faster makes bigger datagrams, not more records. `rate` sets the cache population, which determines volume.

So high-cardinality runs are best driven at **low per-device rates**: 30,000 participants at `rate: 0.5` is a comfortable 15k events/s, while the same fleet at `rate: 10` asks for 300k/s and will likely be scheduler-bound rather than collector-bound.
That run measures nl6 instead of the system under test.

If a `syslog` or `snmp-trap` run's `sent` total comes in low, check these in order before suspecting the collector:

1. **The arm-time exclusions.** Participants are not existence-checked at submit, so the expected total is `participants_armed × rate × window`, not `participants × rate × window`. Use `participants_armed` (or `excluded_total`), **not** `len(excluded)`, which is capped. Long participant lists make this the most common cause by far.
2. **The scheduler ceiling above**, if the remaining participants × rate is in the hundreds of thousands per second.

This arithmetic applies to `syslog` and `snmp-trap` only, where one scheduled fire is one event.
A flow run lands near its requested rate, not on it, so read `metadata.rate.achieved_per_device` and reconcile `sent` against the collector directly.

## Read the report from a graceful abort

A SIGTERM or SIGINT during a *running* scenario does not discard the run.
Shutdown aborts it through the same finalize pipeline a stop uses.

- The report has `phase: "aborted"` and is served exactly like a `stopped` one, with the same schema and ledger identity.
- `metadata.t1` and `duration` reflect the abort instant, always earlier than the planned `T1`.
- The fleet freeze is released.

Finalize waits for admitted sends with no configurable grace, bounded by one 60 s budget; see [the drain barrier](../reference/loadtest-report-schema.md#the-drain-barrier-is-bounded).
That exceeds `docker stop`'s default 10 s grace, so raise `stop_grace_period` if the report matters.

The report lives in memory, so [fetch it](#fetch-the-report-before-restarting) before the process exits.
SIGKILL, a crash or an OOM produce no report.

## Fetch the report before restarting

**Scenarios do not persist.** The active scenario, its ledger, and its finalized report live entirely in the simulator process's memory.
They do **not** survive a restart:

- Restarting nl6 (or the container) **discards** any active scenario and any finalized-but-not-yet-fetched report. **Fetch the report before restarting.**
- There is no scenario history or store. `GET /api/v1/scenarios/{id}` returns `404` for any ID the current process did not allocate, and IDs (`s-000001`, …) reset on restart.
- On a graceful shutdown (SIGTERM/SIGINT) a *running* scenario is **aborted** first. It finalizes its report (still in-memory) and releases the fleet freeze, so the shutdown is clean, but the report is still lost once the process exits.

Persistence is a deliberate non-goal for this subsystem: a fidelity check is a short, operator-driven experiment whose result is consumed immediately (diffed against a monitor), not an audit log.
Capture the report JSON yourself if you need to keep it.

