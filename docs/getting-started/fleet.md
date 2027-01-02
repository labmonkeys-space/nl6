---
sidebar_label: "Fleet inventory"
description: "Export a running fleet to a JSON file with scripts/fleet.sh and replay it into another simulator to move or snapshot a topology."
---

# Manage fleet inventory

A *fleet* is the set of devices a running nl6 simulator hosts.
The [`scripts/fleet.sh`](https://github.com/labmonkeys-space/nl6/blob/main/scripts/fleet.sh) helper captures a fleet to a JSON file (`export`) and replays it into another simulator (`import`).
Use it to move an interesting test topology between hosts, snapshot a long-running scale lab before a redeploy, or ship a reproducible inventory alongside a bug report.

For the underlying REST surface see [Web API](../reference/web-api.md).

## Prerequisites

- A running nl6 simulator with its REST API reachable (default `:8080`).
- `curl` and `jq` on the host running `fleet.sh`.

## Export a fleet

Capture the current device inventory from a running simulator:

```bash
scripts/fleet.sh export http://sim-a:8080 nl6-inventory.json
```

Expected output (from `scripts/fleet.sh`), with `<version>` and `<N>` filled in by your simulator:

```
Probing nl6 version at http://sim-a:8080 ... {"version":"<version>"}
Fetching device inventory ... <N> devices written to nl6-inventory.json
```

The output is the raw `GET /api/v1/devices` response.
It holds one entry per device with its `ip`, `resource_file`, `snmp_port`, `sys_name`, `location` with its coordinates, any configured `flow`, `traps`, `syslog` and `gnmi_dialout` blocks, and any `if_error_scenario`, `if_flap_scenario`, `if_load_scenario` and `optical_scenario` set at creation.
Import carries all of these to the target simulator, so each device keeps its name and location, drawn or given.
Server-assigned and read-only fields (`id`, `interface`, `running`, `ssh_port`, `device_type` and `effective_intervals`) stay in the file for reference and are dropped on import.
Import does not carry `snmpv3` or `write_community`, because the device listing never returns them.
Set them again on the target simulator if the fleet uses them.

Import stops at the first device the target refuses.
Three cases are refused on another simulator:

- A `flow`, `traps`, `syslog` or `gnmi_dialout` collector whose host does not resolve on the target.
- A `gnmi_dialout` block whose `tls.ca_pem` is over 64 KiB. A CA bundle loaded with `-gnmi-dialout-tls-ca` can be that large, while a create request is capped at 64 KiB.
- A `sys_name` a device on the target already holds, answered `409`. Names are unique within one simulator, so import into an empty target, or drop the names to draw new ones: `jq 'del(.data[].sys_name)'`.

To import a fleet whose dial-out blocks are refused, drop them first:

```bash
jq 'del(.data[].gnmi_dialout)' nl6-inventory.json > nl6-inventory-no-dialout.json
```

If the file argument is omitted, `nl6-inventory.json` in the current directory is used.

## Import a fleet

Replay an inventory file against another simulator:

```bash
scripts/fleet.sh import http://sim-b:8080 nl6-inventory.json --netmask 16
```

Expected output (from `scripts/fleet.sh`) for a file written by `export`, with `<N>` as the device count:

```
Importing <N> entries (shape: get-response) to http://sim-b:8080/api/v1/devices
Done. <N> entries imported.
```

`--netmask` is a **prefix length** and defaults to `16`, the flat `10.42.0.0/16` management plane the fleet now uses.
`POST /api/v1/devices` accepts only `8`, `16`, or `24` (a dotted mask like `255.255.0.0` is rejected with `400`), and the `GET` response does not echo a netmask, so import supplies one.

**Dotted netmask in an inventory file.** A batch-manifest file (`[{start_ip,...}]`) is posted verbatim, so `--netmask` does **not** apply to it.
An entry carrying its own dotted `netmask` field (e.g. from an older export) is rejected with `400`.
Regenerate the export, or rewrite the field to a prefix length (`16`).

Import auto-detects the file shape:

| File shape                              | Behavior                                                                 |
|-----------------------------------------|--------------------------------------------------------------------------|
| `{data:[{ip,...},...]}` (export output) | One POST per device, preserving per-device `flow` / `traps` / `syslog`   |
| `[{start_ip, device_count,...},...]`    | One POST per batch, for compact range manifests like `inventory/devices.example.json` |

## Copy a fleet to another simulator

```bash
# Snapshot the source
scripts/fleet.sh export http://sim-a:8080 my-fleet.json

# Replay against a fresh target
scripts/fleet.sh import http://sim-b:8080 my-fleet.json
```

A 58-device sample lives at [`inventory/nl6-inventory.json`](https://github.com/labmonkeys-space/nl6/blob/main/inventory/nl6-inventory.json).
Drop it into any empty simulator to populate a heterogeneous fleet spanning many of the 32 device types nl6 ships with.

## Behavior and limits

- **Fail-fast, except on a retryable 409.** The first failed POST aborts the run, so a partial import is obvious. The one exception is a `409 Conflict` that carries `Retry-After`, which means another creation batch holds the simulator's one-batch-at-a-time gate, not that anything is wrong with the request: `import` waits and retries that entry (`RETRY_409_LIMIT`, default 60 attempts; `RETRY_409_DELAY`, default 5s, for 5 minutes in total). Aborting there would be worse than waiting, because it is reachable on a normal boot: with `-auto-start-ip` the startup batch holds the gate while the container is already healthy, which is exactly when `compose up` runs this import. Raise `RETRY_409_LIMIT` if your startup batch takes longer than five minutes. An export replayed onto such a target stops at the first address the startup batch already created: that device drew another name than the one in the file, so the entry is a `409`. Import into a target without `-auto-start-ip` for those addresses, or drop the names first with `jq 'del(.data[].sys_name)'`. A `409` without `Retry-After` means a running load-test scenario has frozen the fleet, or the target refuses the entry's `sys_name`. Neither ends by waiting, so `import` fails at once and prints the message, which names the scenario or the held name. A duplicate IP is **not** a 409 while the entry's `sys_name` matches the device already at that address: the simulator absorbs it as a success. Under another `sys_name` it is a `409`.
- **Sequential POSTs.** Each device or batch is POSTed in series, no parallelism. For very large fleets prefer the batch-manifest shape. One POST can create many devices via `device_count`.
- **Server-assigned fields dropped.** `id`, `interface`, and `running` are produced by the simulator at device-attach time and are not part of the POST surface.
