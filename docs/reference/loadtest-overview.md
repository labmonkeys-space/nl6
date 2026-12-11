---
sidebar_label: "Scenario overview"
description: "What a load-test scenario is, how it measures telemetry fidelity against your monitor, and which protocols and limits it covers."
---

# Load-test scenarios

The load-test scenario subsystem is a **telemetry-fidelity instrument**.
You arm a bounded experiment over a set of simulated devices, run it for a fixed window, and get back an exact, machine-readable [report](./loadtest-report-schema.md) of what nl6 **sent**.
Diff that sent-ledger against what your monitor **received** and any delta localizes missed *or* duplicated telemetry.
That is fidelity in both directions.

nl6 owns the ground truth: its send count is exact and, with a fixed `seed`, reproducible.
So the report is the **authority**.
A shortfall is real wire/collector loss, not measurement noise.

## The idea

```mermaid
flowchart LR
    arm["<b>arm</b><br/>connect, hold the data<br/><small>no scenario records yet<br/>(measurement pre-roll)</small>"]
    run["<b>run [T0,T1)</b><br/>gated push only<br/><small>exactly what nl6 emits,<br/>counted at send</small>"]
    stop["<b>stop</b><br/>finalize report<br/><small>immutable sent-ledger<br/>you diff vs received</small>"]
    arm --> run --> stop
```

- **Bounded window.** A scenario suppresses its participants' background telemetry on its protocol, emits only during `[T0,T1)`, then finalizes an immutable report.
  Their other protocols keep their cadence unless [fidelity mode](../ops/loadtest-scenarios.md#fidelity-mode) mutes them.
- **A sent-ledger, not a guess.** Every record is counted at the send site into exactly one bucket (`in_window` / `drain` / `send_failures` / `dropped` / `suppressed_pre_window`); `sent = in_window + drain` is the reconciliation denominator.
- **Eight protocols, one shape.**
  Any one of **syslog · SNMP trap/inform · NetFlow v5/v9 · IPFIX · sFlow · gNMI dial-out · YANG-Push**.
  Each device opts in via its own export config; the scenario gates whichever protocol it targets.
- **Localize, don't just total.** The report splits in-window sends into equal time sub-windows (loss localization) and tags each run per protocol so you can isolate it on a shared collector.

## Where to go next

| Page | What it covers |
|------|----------------|
| [REST API](./loadtest-api.md) | Every endpoint, request/response shape, and error code. |
| [Scenarios](../ops/loadtest-scenarios.md) | The operating guide: lifecycle, fidelity mode, run tagging, reconciliation, troubleshooting. |
| [Runbooks](../ops/loadtest-runbooks.md) | Copy-pasteable worked recipes, one per use case. |
| [Report schema](./loadtest-report-schema.md) | Every field, the ledger identity, loss localization, and the semver policy. |
| [Collector ceiling](../explanation/loadtest-collector-ceiling.md) | Method for measuring what a collector actually accepts, and not mistaking a drain rate for a capacity. |

New to it?
Walk the [lifecycle](../ops/loadtest-scenarios.md#run-a-fidelity-check), then pick a matching [runbook](../ops/loadtest-runbooks.md).
There is a runnable end-to-end example under `examples/scenario-syslog-fidelity/`.
It holds a compose stack (nl6 + a counting collector) and a `run.sh` that reproduces a documented known result.

## Limits

- **Concurrency.** Up to 8 scenarios run at once, each device in at most one per exporter (syslog, traps, flow, gNMI dial-out, YANG-Push); see the [submit reference](./loadtest-api.md#post-apiv1scenarios-submit).
- **In-memory only.** [Fetch the report before restarting](../ops/loadtest-scenarios.md#fetch-the-report-before-restarting).
