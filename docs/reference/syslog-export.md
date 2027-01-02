---
sidebar_label: "Syslog export"
description: "The RFC 5424 and RFC 3164 wire formats, the UDP, TCP and TLS transports, the catalog JSON schema, the endpoints and the status JSON."
---

# Syslog export

nl6 emits syslog messages in either **RFC 5424** (modern, structured) or **RFC 3164** (legacy BSD) format, over UDP, TCP (RFC 6587) or TLS (RFC 5425).
Format and transport are per device.
For enabling the feature, CLI flags, and troubleshooting see [Syslog export how-to](../ops/syslog-export.md) and [CLI flags → UDP syslog export](cli-flags.md#udp-syslog-export-flags).

## Architecture

- **One central scheduler** fires every device at Poisson-drawn times, the same design as [trap export](snmp-traps.md#architecture).
- **Each device** owns its transport and stats. `SysName`, `Model`, `Serial` and `ChassisID` are captured when the device's exporter is built and stay stable for the device's lifetime.
- **Each fire** produces one message, sent as one datagram or one framed stream record.
- **The universal catalog** is compiled in from `resources/_common/syslog.json`. `-syslog-catalog <path>` replaces the entire catalog surface (universal + per-type overlays) with a single JSON file.
- **Per-type catalog overlays** load from `resources/<slug>/syslog.json` when present. Each device of type `<slug>` fires from the merged catalog (universal + per-type). See [Per-type catalog overlays](#per-type-catalog-overlays).
- **The global rate limiter** (`-syslog-global-cap`) gates scheduled fires. On-demand fires via the HTTP endpoint **bypass** the cap. They're for fault injection, not load shaping.

## Scope

UDP is the default transport.
TCP (RFC 6587) and TLS (RFC 5425) are documented under [TCP transport](#tcp-transport-rfc-6587) below.
A TCP or TLS device owns one connection and has no shared-socket fallback.

## RFC 5424 wire format

```
<PRI>1 TIMESTAMP HOSTNAME APP-NAME PROCID MSGID [SD-PARAM]* MSG
```

| Field | Source | Example |
|-------|--------|---------|
| `<PRI>` | `facility * 8 + severity` | `<187>` (local7.debug) |
| Version | Always `1` | `1` |
| `TIMESTAMP` | ISO 8601 UTC with fractional seconds | `2026-04-21T13:30:45.123Z` |
| `HOSTNAME` | Catalog `hostname` template → `sysName.0` → `DeviceIP` | `rtr-dc-01` |
| `APP-NAME` | Catalog entry's `appName` (required) | `IFMGR` |
| `PROCID` | Always `NILVALUE` (`-`) | `-` |
| `MSGID` | Catalog entry's `msgId` (optional; NILVALUE if omitted) | `LINKDOWN` |
| `[SD-PARAM]` | One structured-data element with the constant SD-ID `meta@32473`, carrying every key of the catalog's `structuredData` map; NILVALUE when the map is empty | `[meta@32473 ifIndex="3" ifName="ge-0/0/3"]` |
| `MSG` | Catalog entry's `template` rendered | `Interface ge-0/0/3 changed state to down` |

All header tokens pass through sanitisation per RFC 5424 §6: spaces become hyphens, non-ASCII bytes become `_`, lengths are capped.
The dry-render check at catalog load rejects any entry whose worst-case expansion exceeds 1400 bytes.
That check sizes `{{.SysName}}` at 64 octets.
A `sys_name` given when the device is created may hold 255, and in an SD-PARAM value each `"`, `\` or `]` it holds takes two octets, so an entry of a custom catalog can load and still overflow for such a device.
That device then sends no message for the entry: every fire counts in `send_failures` on `GET /api/v1/syslog/status`, and the failure is logged once per device.
Every shipped catalog fits the longest name.

### Structured-data grammar

Each key in the catalog's `structuredData` map becomes one SD-PARAM inside a single `[meta@32473 ...]` element.
The SD-ID is the constant `meta@32473` (RFC 5612's documentation PEN), not the entry's `appName`.
Keys must match the RFC 5424 §6.3.3 SD-NAME grammar (PRINTUSASCII, no space / `=` / `]` / `"`, 1..32 chars).
Values are rendered through the standard template vocabulary.
SD-PARAM value escapes (`"` → `\"`, `\` → `\\`, `]` → `\]`) are applied automatically.

## RFC 3164 wire format

```
<PRI>TIMESTAMP HOSTNAME TAG: MSG
```

| Field | Source | Example |
|-------|--------|---------|
| `<PRI>` | Same computation as 5424 | `<187>` |
| `TIMESTAMP` | BSD-style, no year | `Apr 21 13:30:45` |
| `HOSTNAME` | Same derivation chain as 5424 | `rtr-dc-01` |
| `TAG` | Catalog entry's `appName`, sanitised and truncated to 32 characters (RFC 3164 §5.3). No `[pid]` is emitted | `IFMGR` |
| `MSG` | Catalog entry's `template` rendered | `Interface ge-0/0/3 changed state to down` |

RFC 3164 has **no structured-data support**; the catalog's `structuredData` and `msgId` fields are silently dropped for this format.
If a catalog entry depends on structured data for correlation, stay on 5424.

## PRI calculation

Per RFC 5424 §6.2.1 (shared by both formats):

```
PRI = facility * 8 + severity
```

Range 0..191. No leading zeros on the wire.

| Facility name | Value |
|---------------|-------|
| `kern` | 0 |
| `user` | 1 |
| `mail` | 2 |
| `daemon` | 3 |
| `auth` | 4 |
| `syslog` | 5 |
| `lpr` | 6 |
| `news` | 7 |
| `uucp` | 8 |
| `cron` | 9 |
| `authpriv` | 10 |
| `ftp` | 11 |
| `local0`..`local7` | 16..23 |

| Severity name | Value | Aliases |
|---------------|-------|---------|
| `emerg` | 0 | |
| `alert` | 1 | |
| `crit` | 2 | |
| `err` | 3 | `error` |
| `warning` | 4 | `warn` |
| `notice` | 5 | |
| `info` | 6 | |
| `debug` | 7 | |

The catalog loader accepts either the canonical name or the integer value; out-of-range integers or unknown names are rejected.

## HOSTNAME derivation

Resolved at fire time, in priority order:

1. **Catalog `hostname` template.** If the entry defines a non-empty `hostname` field, render it through the template vocabulary and use the result.
2. **Device's `sysName.0`.** Captured at device construction from the SNMP OID table. Used when the catalog entry has no `hostname` template and the device's sysName is non-empty.
3. **Device's IPv4.** Dotted-quad fallback when sysName is also empty.

Whatever branch fires, the result is passed through hostname sanitisation: spaces → hyphens (mandated by both RFCs), non-ASCII and control chars → `_`.

## Catalog JSON schema

The embedded universal catalog at `go/nl6/resources/_common/syslog.json` is the authoritative example:

```json
{
  "entries": [
    {
      "name": "interface-down",
      "weight": 40,
      "facility": "local7",
      "severity": "error",
      "appName": "IFMGR",
      "msgId": "LINKDOWN",
      "structuredData": {
        "ifIndex": "{{.IfIndex}}",
        "ifName": "{{.IfName}}"
      },
      "template": "Interface {{.IfName}} (ifIndex={{.IfIndex}}) changed state to down"
    }
  ]
}
```

Top-level:

| Field | Type | Required | Meaning |
|-------|------|----------|---------|
| `entries` | array | yes | List of catalog entries. Must contain at least one. |
| `extends` | bool | no (default `true`) | **Per-type overlays only.** Controls whether the per-type catalog merges on top of the universal (`true`) or fully replaces it for devices of that type (`false`). Ignored on the universal catalog itself. |
| `comment` | string | no | Free text for the catalog author. Ignored by the loader. Any other unknown top-level key fails catalog load. |

Per-entry:

| Field | Type | Required | Meaning |
|-------|------|----------|---------|
| `name` | string | yes | Unique within the catalog. Used by the HTTP fire-on-demand endpoint and for log attribution. |
| `weight` | integer | no (default `1`) | Relative weight for weighted-random selection. `0` or omitted is coerced to `1`; a negative value fails catalog load. To keep an entry out of scheduled firing, give it a `role`. |
| `role` | string | no | Tags the entry as the report of a device event. Allowed: `link-down`, `link-up`, `optical-sd-raise`, `optical-sd-clear`, `optical-sf-raise`, `optical-sf-clear`, `cold-start`, `warm-start`, `restart`. Unknown values fail catalog load, and the error lists the allowed roles. A role-tagged entry is excluded from the scheduler's weighted pick. The link roles fire on an interface oper-status transition, the optical roles on an optical alarm raise or clear. Nothing fires the last three by itself: see [Restart roles](snmp-traps.md#restart-roles). Empty means untagged, scheduler-driven. |
| `facility` | string or integer | yes | Canonical name (`kern`..`local7`) or integer 0..23. |
| `severity` | string or integer | yes | Canonical name (`emerg`..`debug`) or integer 0..7. |
| `appName` | string | yes | RFC 5424 APP-NAME / RFC 3164 TAG. 1..48 ASCII chars; sanitised at render time. |
| `msgId` | string | no | RFC 5424 MSGID. Dropped in 3164. |
| `hostname` | string | no | HOSTNAME override template. Empty means use the default derivation (sysName → DeviceIP). |
| `structuredData` | object | no | Map of SD-NAME → value-template. Keys must be RFC 5424 §6.3.3 SD-NAME compliant. Dropped entirely in 3164. |
| `template` | string | yes | MSG body template. |

### Universal catalog (embedded default)

Ships six generic entries matching common network-device semantics:

| Name | Facility.Severity | APP-NAME | MSGID | Weight | Role |
|------|-------------------|----------|-------|--------|------|
| `interface-up` | `local7.notice` | `IFMGR` | `LINKUP` | 40 | `link-up` |
| `interface-down` | `local7.error` | `IFMGR` | `LINKDOWN` | 40 | `link-down` |
| `auth-success` | `authpriv.info` | `sshd` | `LOGIN` | 20 | _(none)_ |
| `auth-failure` | `authpriv.warning` | `sshd` | `FAIL` | 20 | _(none)_ |
| `config-change` | `local7.notice` | `SYSMGR` | `CONFIG` | 10 | _(none)_ |
| `system-restart` | `local7.warning` | `SYSMGR` | `RESTART` | 5 | `restart` |

The scheduler draws from the three entries without a role, so the scheduled weight is 50.
A `syslog` [load-test scenario](loadtest-overview.md) draws from the same entries.

`interface-up` and `interface-down` fire on an interface oper-status transition: a flap scenario (`-if-flap-scenario`), a REST `oper-status` or `admin-status` POST, or an SNMP SET of `ifAdminStatus`.
`system-restart` is sent only through the [on-demand endpoint](#fire-a-syslog-message-on-demand).

### Template vocabulary

Both the `template` body, `hostname` override, and every value in `structuredData` are evaluated as Go `text/template` strings per fire.
The vocabulary is **unified with the trap subsystem**.
The same twelve fields work on both sides:

| Field | Evaluation |
|-------|-----------|
| `{{.IfIndex}}` | ifIndex of the state change or of an `IfIndex` override, else one drawn at random from the device's simulated interface set at fire time |
| `{{.IfName}}` | `ifDescr.<IfIndex>` live lookup from the device's SNMP OID table; falls back to synthesised `GigabitEthernet0/<N>` on miss |
| `{{.Uptime}}` | Device uptime in 1/100-second ticks, the value a polled `sysUpTime.0` reads at that instant |
| `{{.Now}}` | Unix epoch seconds |
| `{{.DeviceIP}}` | Dotted-quad IPv4 of the device |
| `{{.SysName}}` | Device's `sysName.0` value (captured at construction) |
| `{{.Model}}` | Human-readable model string derived from device-type slug (e.g., `cisco_ios` → `Cisco IOS`) |
| `{{.Serial}}` | Deterministic `SN` + 8-hex-digit serial synthesised from the device's IPv4 |
| `{{.ChassisID}}` | Deterministic locally-administered MAC-style chassis ID synthesised from the device's IPv4 (`02:42:xx:xx:xx:xx`) |
| `{{.NowLocal}}` | Fire time as local `2006-01-02 15:04:05` |
| `{{.Detail}}` | Per-fire free-form measurement suffix. Empty unless the firing site supplies it (the optical alarms carry the triggering OSNR this way) |
| `{{.IfAdminStatus}}` | Admin status of `IfIndex` read from the interface state engine at fire time. Syslog spells it `up(1)` or `down(2)` as an SNMP display renders `ifAdminStatus`; a trap renders the IF-MIB integer `1` or `2` so it can fill a typed `ifAdminStatus` varbind. A state-driven link fire carries the admin value of its event. Up on a device without an engine |

References to any other field are rejected at catalog load.
Class 2 random-per-fire fields (`PeerIP`, `User`, `SourceIP`, `RuleName`, `NeighborRouterID`) are explicitly unsupported.
Syslog entries that semantically require them (sshd auth, BGP/OSPF events, firewall rules) are shipped bland or not at all.

## Per-type catalog overlays

Devices can ship vendor-flavoured syslog content via per-type JSON files at `resources/<slug>/syslog.json`.
When a per-type file exists, the simulator merges it with the universal catalog using **name-based overlay semantics**:

1. Entries whose names are unique to the per-type file are **added**.
2. Entries whose names match a universal entry **override** the universal entry for devices of that type.
3. Universal entries with no matching per-type name **carry through**.

Set `"extends": false` at the top of the per-type file for a pure replacement (no universal entries carry through for that type).
The default is `"extends": true`.

### Shipped vendor catalogs

| Slug | Count | Notable entries |
|------|-------|-----------------|
| `cisco_ios` | 8 Cisco-format entries (merged total 14) | `cisco-link-updown-up/down` (`%LINK-3-UPDOWN:`), `cisco-lineproto-updown-up/down` (`%LINEPROTO-5-UPDOWN:`), `cisco-sys-config` (`%SYS-5-CONFIG_I:`), `cisco-snmp-coldstart` (role `cold-start`), `cisco-sys-restart` (role `restart`; uses `{{.Model}}` / `{{.Serial}}` / `{{.ChassisID}}`), `cisco-envmon-temp-ok` |
| `cisco_asr9902` | 5 IOS XR-format entries (merged total 11) | `xr-link-updown-up/down` (`%PKT_INFRA-LINK-3-UPDOWN :`), `xr-lineproto-updown-up/down` (`%PKT_INFRA-LINEPROTO-5-UPDOWN :`), `xr-config-commit` (`%MGBL-CONFIG-6-DB_COMMIT :`) |
| `juniper_mx240` | 7 Junos-format entries (merged total 13) | `juniper-snmp-link-up/down` (`SNMP_TRAP_LINK_*`), `juniper-mib2d-encaps-mismatch` (`MIB2D_IFD_IFL_ENCAPS_MISMATCH`), `juniper-chassisd-temp-critical` (`CHASSISD_FRU_TEMP_CRITICAL`), `juniper-chassisd-eeprom-fail` (uses `{{.ChassisID}}` / `{{.Serial}}`), `juniper-license-expired`, `juniper-ui-commit-complete` |
| `juniper_mx10004` | 7 Junos-format entries (merged total 13) | The same seven entry names as `juniper_mx240`. |
| `ciena_waveserver5` | 4 optical entries (merged total 10) | `optical-prefec-sd-raise` / `-clear`, `optical-prefec-sf-raise` / `-clear`. Fired by the optical pre-FEC threshold evaluator; not scheduled. |

Message bodies match the vendor's canonical shape verbatim so collector-side pattern matchers tuned for Cisco / Juniper strings fire correctly.
Every other type falls back to the universal catalog.
That includes the other Cisco types (`asr9k`, `cisco_catalyst_9500`, `cisco_crs_x`, `cisco_nexus_9500`), `juniper_mx960`, `arista_7280r3`, `linux_server` and `palo_alto_pa3220`.
Their realistic content depends on Class 2 random fields, which are not supported.

## Starting syslog export

Starting export, per-device source IPs and TCP or TLS collector setup are covered in the [syslog export how-to](../ops/syslog-export.md#enable-syslog-export).
The per-device `syslog` block of `POST /api/v1/devices` is in [Web API → Per-device export blocks](web-api.md#per-device-export-blocks).

## TCP transport (RFC 6587)

Syslog is UDP by default.
Setting `-syslog-transport tcp`, or a per-device `"transport": "tcp"`, carries the same messages over a per-device TCP connection instead.
The message bytes do not change; only the framing differs.

### Framing

| framing | shape | when |
|---|---|---|
| `octet-counting` (default) | `<byteCount> SP <msg>` | RFC 6587 §3.4.1. What rsyslog emits, and unambiguous for any payload. |
| `non-transparent` | `<msg> LF` | RFC 6587 §3.4.2. Some Cisco platforms speak only this. |

Setting `framing` while the transport is `udp` is **rejected**, not ignored.
The CLI equivalent, `-syslog-framing`, seeds the auto-start batch and is rejected at startup under `udp` in the same way.

### TCP refuses where UDP degrades

Under UDP a device that cannot bind its own socket falls back to a shared one, losing source-address attribution and nothing else.
TCP has no shared connection, because one stream carries no field to tell devices apart.

| Rule | Behaviour |
|---|---|
| Connections | One per device, never shared, dialled from inside the device's network namespace so the source address is the device's own. |
| `-syslog-source-per-device=false` | A TCP or TLS attach **fails**. |
| Attach | Succeeds once the reconnect loop is running. The collector does not need to be up. |
| Reconnect | Capped backoff. The backoff resets only after a connection has survived long enough to count as working, so a collector that accepts and immediately closes is not re-dialled every second. |
| Keepalives | On, so a collector that dies without closing (host crash, partition) is detected on an idle connection. |
| Send buffer | Capped per connection rather than auto-tuned, so a stalled collector is noticed in seconds. |
| Stalled write | Dropped after a short bound and the connection replaced. A write never blocks the scheduler. |

### What `sent` means under TCP

`GET /api/v1/syslog/status` rows carry a `transport` field, so TCP and UDP devices sending the same format to the same collector do not merge into one row.
On the datagram path `sent` approximates "on the wire".
**On TCP it means "handed to the kernel"**, and under load those differ by however deep the send buffer is.

### TLS (RFC 5425)

`transport: "tls"` carries the same stream inside a TLS session.
Every TCP rule above applies.
Three things differ:

| | |
|---|---|
| **framing** | only octet-counting is accepted. An empty framing defaults to it. RFC 5425 §4.3.1 mandates it, so any other framing is rejected with 400 at configuration rather than overridden. |
| **default port** | **6514** where the other transports use 514 (RFC 5425 §4.1). |
| **verification** | the collector's certificate is verified. TLS 1.2 is the floor and is not configurable. |

**A bare hostname changes port when you change transport.**
`"collector": "logs.example"` means `logs.example:514` under `udp` and `tcp`, and `logs.example:6514` under `tls`.
Give the collector an explicit port if you do not want that.

#### What is verified, and by whom

nl6 is the **client** here.
It verifies the *collector* and presents no certificate of its own.
The shared certificate the HTTPS API and gNMI dial-in present is not used on this path.

| field | effect |
|---|---|
| `tls.ca_pem` | PEM bundle used to verify the collector, **inline**. Capped at 64 KiB. |
| *(omitted)* | verify against the host's root store |
| `tls.insecure_skip_verify` | disable verification (development only). The CLI seed equivalent is `-syslog-tls-insecure`. |
| `tls.mtls` | **not implemented**, rejected at configuration rather than ignored |

The REST field takes inline PEM, never a file path.
On the command line `-syslog-tls-ca` names a file, read once at startup.
Whatever the source, **only `CERTIFICATE` blocks are kept**; a private key in the bundle is discarded, because `GET /api/v1/devices` echoes this config.

With no `ca_pem` and no explicit `insecure_skip_verify`, a collector the host does not trust fails to connect.

TLS adds record buffers per connection on top of the capped socket buffer, so size a TLS fleet above the plaintext per-device cost.

### Collector-side caveats

Collector sizing, `rp_filter` and the relay pattern for collectors without TCP are in [Send syslog over TCP or TLS](../ops/syslog-export.md#send-syslog-over-tcp-or-tls).

## HTTP endpoints

### Fire a syslog message on demand

`POST /api/v1/devices/{ip}/syslog` fires one message for the named device immediately, bypassing the Poisson scheduler and the global rate cap.
Body:

```json
{
  "name": "interface-down",
  "templateOverrides": {
    "IfIndex": "7",
    "IfName": "GigabitEthernet0/7"
  }
}
```

`name` is required and must match an entry in the **device's resolved catalog** (per-type overlay if present, universal otherwise).
`templateOverrides` is optional.
Supplied keys pin the corresponding template field for this fire only.
An `IfIndex` override above 0 also picks the interface that `IfName` and `IfAdminStatus` describe, unless they are overridden too.
Only the twelve fields of the [template vocabulary](#template-vocabulary) are accepted.

Responses:

| Status | Body | When |
|--------|------|------|
| `202 Accepted` | `{}` | Success; the message was emitted. |
| `400 Bad Request` | `{"error": "...", "catalog": "<slug>", "availableEntries": [...]}` | Unknown catalog entry for the device. The body names the catalog the device resolved to and lists its entries. |
| `404 Not Found` | error JSON | Unknown device IP. |
| `503 Service Unavailable` | error JSON | The syslog subsystem has not started **or** the target device has no syslog config (i.e. it was created without a `syslog` block and didn't inherit the CLI seed). |
| `500 Internal Server Error` | error JSON | Internal error; report it as a bug. |

On-demand fires **do not** consume global rate-cap tokens.

### Syslog export status

`GET /api/v1/syslog/status` returns a current snapshot of the syslog subsystem.

**Response shape** (array-of-collectors aggregated by `(collector, format, transport)`):

```json
{
  "subsystem_active": true,
  "collectors": [
    {
      "collector":     "192.168.1.10:514",
      "format":        "5424",
      "transport":     "udp",
      "devices":       50,
      "sent":          18240,
      "send_failures": 3
    },
    {
      "collector":     "192.168.1.10:514",
      "format":        "3164",
      "transport":     "udp",
      "devices":       20,
      "sent":          6130,
      "send_failures": 0
    }
  ],
  "devices_exporting": 70,
  "rate_limiter_tokens_available": 380,
  "catalogs_by_type": {
    "_universal":    {"entries": 6,  "source": "embedded"},
    "cisco_ios":     {"entries": 14, "source": "file:resources/cisco_ios/syslog.json"},
    "juniper_mx240": {"entries": 13, "source": "file:resources/juniper_mx240/syslog.json"}
  }
}
```

Fields:

| Field | Meaning |
|-------|---------|
| `subsystem_active` | `true` whenever the HTTP server is answering. Branch on it, or on `len(collectors) > 0` to learn whether any device has opted in. |
| `collectors[]` | One record per `(collector, format, transport)` tuple that ever had a device. |
| `collectors[].collector` | Target `host:port` (canonicalised). |
| `collectors[].format` | `"5424"` or `"3164"`. |
| `collectors[].transport` | `"udp"`, `"tcp"` or `"tls"`. |
| `collectors[].devices` | Count of LIVE devices emitting to this tuple. `0` means no live device but the aggregate remembers prior fires until process exit. |
| `collectors[].sent` | Cumulative wire emissions across all devices (live + deleted) for this tuple. |
| `collectors[].send_failures` | Fires that did not reach the transport, on every transport: a resolve or encode error, a refused write, or a `tcp` or `tls` device with no connection. |
| `devices_exporting` | Total count of LIVE devices with a `SyslogExporter` across all tuples. |
| `rate_limiter_tokens_available` | Present only when `-syslog-global-cap` is set; instantaneous snapshot, not synchronised with concurrent waits. |
| `catalogs_by_type` | Map of `<slug>` → `{entries, source}` showing the merged-catalog state. `_universal` key is always present when the subsystem is running. `source` is `"embedded"`, `"file:<path>"`, or `"override:<path>"` when `-syslog-catalog` was supplied. |

## CLI flags

Documented with types, defaults, and purposes at [CLI flags → UDP syslog export](cli-flags.md#udp-syslog-export-flags).

## Related

- [Syslog export how-to](../ops/syslog-export.md) for enabling, per-device source binding, and the smoke test
- [SNMP trap reference](snmp-traps.md) for the sibling feature, with the unified template vocabulary and catalog overlay semantics
- [Web API](web-api.md) for the control-plane REST surface
