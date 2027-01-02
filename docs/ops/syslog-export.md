---
sidebar_label: "Export syslog"
description: "Send RFC 5424 or RFC 3164 syslog from simulated devices to a collector over UDP, TCP or TLS, and tune the rate and catalog."
---

# Export syslog

nl6 can emit syslog messages in either **RFC 5424** (the modern structured format with `[SD-PARAM]` blocks) or **RFC 3164** (the legacy BSD format most network gear still defaults to) from every simulated device to a single collector such as `rsyslog`, `syslog-ng`, or an NMS syslog daemon.
Each device uses its own IP as the source address by default, so collectors that key on source-IP → node mapping attribute messages correctly without extra work.

UDP is the default transport.
TCP and TLS are covered in [Send syslog over TCP or TLS](#send-syslog-over-tcp-or-tls).

This page is the operator-facing setup guide.
For the CLI flags see [CLI flags → UDP syslog export](../reference/cli-flags.md#udp-syslog-export-flags); for wire format, catalog JSON, and HTTP endpoints see [Syslog export reference](../reference/syslog-export.md).

## Enable syslog export

The feature is off by default.
Pass `-syslog-collector <host:port>` to enable it; the other flags have sensible defaults for modern collectors.

```bash
# 100 devices, RFC 5424, one message every ~10s per device (Poisson-distributed)
sudo ./nl6 -auto-start-ip 10.0.0.1 -auto-count 100 \
  -syslog-collector 192.168.1.10:514

# Legacy BSD format (required by some older collectors + network gear that still
# auto-detects based on leading '<PRI>Mmm DD' shape)
sudo ./nl6 -auto-start-ip 10.0.0.1 -auto-count 100 \
  -syslog-collector 192.168.1.10:514 \
  -syslog-format 3164

# Tighter interval + global rate cap (≤ 500 messages/s across all devices)
sudo ./nl6 -auto-start-ip 10.0.0.1 -auto-count 1000 \
  -syslog-collector 192.168.1.10:514 \
  -syslog-interval 1s -syslog-global-cap 500

# Custom catalog (overrides universal + disables per-type overlays)
sudo ./nl6 -auto-start-ip 10.0.0.1 -auto-count 100 \
  -syslog-collector 192.168.1.10:514 \
  -syslog-catalog /etc/nl6/my-syslog.json
```

## 5424 vs 3164

The format is per device: `-syslog-format` seeds the auto-start batch and a REST `syslog.format` sets it per device.
The shared-socket pool is keyed by `(collector, format)`, so 5424 and 3164 never interleave on one socket.

| Aspect | RFC 5424 (`-syslog-format 5424`, default) | RFC 3164 (`-syslog-format 3164`) |
|--------|-------------------------------------------|----------------------------------|
| Timestamp | ISO 8601 with fractional seconds (`2026-04-21T13:30:45.123Z`) | BSD-style (`Apr 21 13:30:45`) |
| HOSTNAME | Explicit field | Explicit field |
| APP-NAME / TAG | `APP-NAME` required; `PROCID` and `MSGID` distinct | Single `TAG` only, no structured MSGID |
| Structured data | `[key="value" ...]` SD-PARAM blocks | Not supported. `structuredData` in catalog entries is dropped |
| Max message size | 1400 bytes (enforced at load time via dry-render) | Same |
| Year in timestamp | Included | Absent (RFC 3164 omits the year) |

Choose 5424 for new deployments and anything that consumes structured data.
Choose 3164 for downstream testing against legacy collectors or when the message sink auto-detects format from the leading characters.

## Send syslog over TCP or TLS

`-syslog-transport tcp` (RFC 6587) and `-syslog-transport tls` (RFC 5425) switch the auto-start batch to one connection per device.
A REST-created device sets `syslog.transport` in its `syslog` block.

```bash
# TCP, octet-counting framing (the default)
sudo ./nl6 -auto-start-ip 10.0.0.1 -auto-count 100 \
  -syslog-collector 192.168.1.10:514 -syslog-transport tcp

# TCP with LF framing, for collectors that speak only non-transparent framing
sudo ./nl6 -auto-start-ip 10.0.0.1 -auto-count 100 \
  -syslog-collector 192.168.1.10:514 -syslog-transport tcp \
  -syslog-framing non-transparent

# TLS, verifying the collector against a CA file
sudo ./nl6 -auto-start-ip 10.0.0.1 -auto-count 100 \
  -syslog-collector 192.168.1.10:6514 -syslog-transport tls \
  -syslog-tls-ca /etc/ssl/certs/collector-ca.pem
```

- `-syslog-framing` is rejected under `udp` and accepts only `octet-counting` under `tls`.
- Without `-syslog-tls-ca`, the collector is verified against the host's root store. `-syslog-tls-insecure` skips verification, for development only.
- Under `tls` a bare collector hostname defaults to port 6514 instead of 514. Give the collector an explicit port if you do not want the port to move with the transport.
- A REST `syslog.tls.ca_pem` carries the CA inline, never as a path.

Before you point a fleet at a stream collector:

- **One connection per device.** A collector accepting 30,000 concurrent connections from 30,000 source addresses is a different proposition from receiving datagrams. File-descriptor and accept-backlog limits are usually what bites first.
- **TLS adds handshake cost per reconnect.** A collector that bounces makes the fleet renegotiate, not only reconnect.
- **OpenNMS's classic Syslogd is UDP-only.** `syslogd-configuration.xml` has no transport attribute. Terminate TCP or TLS in rsyslog or syslog-ng and relay onward.
- **`rp_filter`** on the collector host applies to TCP connections as it does to datagrams. See [Prerequisites](flow-export.md#prerequisites-for-per-device-source-ip).

The transport rules, framing and connection handling are in [Syslog reference → TCP transport](../reference/syslog-export.md#tcp-transport-rfc-6587) and [TLS](../reference/syslog-export.md#tls-rfc-5425).

## Per-device source IP binding

`-syslog-source-per-device=true` (the default) binds a UDP socket per device inside the `nl6sim` network namespace so the UDP source address on the wire matches the simulated device's IP.
The rest of this section applies to `udp`.
Under `tcp` and `tls` each device dials its own connection from inside the namespace, and there is no shared-socket fallback.
See [TCP refuses where UDP degrades](../reference/syslog-export.md#tcp-refuses-where-udp-degrades).

Under `udp`, per-device bind failures are **non-fatal**.
Unlike trap export's INFORM mode, syslog has no ack path that depends on symmetric source IPs.
When a bind fails:

1. The simulator logs a warning naming the device IP and the bind error.
2. That device's exporter falls back to the shared simulator-process UDP socket.
3. The collector sees the simulator host's IP as the source for that device's messages (breaks source-IP → node mapping for the affected device only).

Setting `-syslog-source-per-device=false` skips per-device binding entirely.
Every device's messages arrive with the simulator host's IP as the source.
Use this if the collector side doesn't care about source IP (e.g., it keys on `HOSTNAME` field or `structuredData` instead).
Under `tcp` and `tls` this setting makes every attach fail, because a stream transport has no shared socket to fall back to.

## Rate cap and scheduling

Per-device firing follows a **Poisson process** with mean `-syslog-interval` (default 10s).
This is the same design as trap export, for the same reason.
Naïve periodic scheduling causes synchronised-burst artefacts that don't reflect real-world syslog traffic shapes.

`-syslog-global-cap <rate>` adds a hard ceiling across all devices.
Sizing guidance:

- **Steady-state estimate:** `devices / syslog_interval_seconds`. 30,000 devices at `-syslog-interval 10s` ≈ 3000 msg/s average.
- **Under-cap deliberately** to leave headroom for on-demand HTTP-API fires you inject for fault injection. On-demand fires **bypass the global cap** (test-harness use case).
- `-syslog-global-cap 0` (the default) means unlimited.

To silence the fleet's scheduled syslog without changing its configuration, start with `-fidelity` or toggle it with `POST /api/v1/fidelity`.
Do not stretch `-syslog-interval` for this.
On-demand fires still go through.
See [Fidelity mode](loadtest-scenarios.md#fidelity-mode).

## Prerequisites inherited from flow / trap export

Per-device source IP binding reuses the flow-export namespace plumbing, so the same [prerequisites](flow-export.md#prerequisites-for-per-device-source-ip) apply: the `FORWARD` rule, a route to the collector from the namespace, and a relaxed `rp_filter` on the collector host.

## Run a smoke test

The simplest end-to-end check uses `netcat` (or `socat`) as a trivial UDP sink:

```bash
# In one terminal: dump every received datagram to stdout
nc -ul 514 | sed -u 's/^/recv: /'

# In another terminal: point the simulator at it
sudo ./nl6 -auto-start-ip 127.0.0.1 -auto-count 5 \
  -syslog-collector 127.0.0.1:514 -syslog-interval 2s
```

You should see lines arriving every few seconds.
Only the untagged universal entries are scheduled: `auth-success` (weight 20), `auth-failure` (20) and `config-change` (10).
The others carry a `role` and never fire from the scheduler.
`interface-up` / `interface-down` fire on an interface oper-status transition.
To see them, add `-if-flap-scenario typical` or `POST /api/v1/devices/{ip}/interfaces/{ifIndex}/oper-status`.
`system-restart` is sent only when you ask for it by name.

For vendor-flavoured content (e.g., Cisco `%LINK-3-UPDOWN:` or Juniper `MIB2D_IFD_IFL_ENCAPS_MISMATCH:`), select a device type with a per-type overlay.
See [Syslog reference → Per-type catalogs](../reference/syslog-export.md#per-type-catalog-overlays).
Shipped overlays: `cisco_ios` (8 entries), `cisco_asr9902` (5), `juniper_mx240` (7), `juniper_mx10004` (7) and `ciena_waveserver5` (4 role-tagged optical pre-FEC alarms).

If you need a specific message on demand:

```bash
# Fire a named catalog entry immediately via the HTTP API
curl -X POST http://localhost:8080/api/v1/devices/127.0.0.1/syslog \
  -H "Content-Type: application/json" \
  -d '{"name":"interface-down","templateOverrides":{"IfIndex":"3"}}'
```

Expected output (HTTP `202 Accepted`, from `fireSyslogHandler` in `go/nl6/web.go`):

```json
{}
```

See [Syslog export reference → Fire a syslog message on demand](../reference/syslog-export.md#fire-a-syslog-message-on-demand) for the full request / response shape.

## Troubleshooting

| Symptom | Likely cause | Fix |
|---------|--------------|-----|
| `subsystem_active: true` with `collectors: []` in `/api/v1/syslog/status` | No device has a `syslog` block | Pass `-syslog-collector` for the auto-start batch, or add a `syslog` block to the REST request |
| `subsystem_active: true`, `sent` is 0 | Scheduler idle (no devices yet) | Wait for device creation to finish |
| Messages sent but collector sees nothing | FORWARD rule missing or `rp_filter` blocking | See [Flow export → Flow troubleshooting](flow-export.md#flow-troubleshooting). The netns diagnostic steps apply verbatim |
| Source IP on the wire is the host, not the device (`udp`) | Per-device bind failed for that device (non-fatal under `udp`) | Check simulator logs for `per-device bind failed`; expected when run without netns (`-no-namespace`) |
| Collector parser chokes on the message format | Collector and simulator disagree on 5424 vs 3164 | Match `-syslog-format` to the collector's expected form |
| `structuredData` missing from emitted messages | Running `-syslog-format 3164`. RFC 3164 doesn't support SD | Switch to 5424 or accept the loss |
| `send_failures` climbing on a `udp` row | Collector unreachable or firewalled | Verify the collector listens on UDP/514; check firewall rules |
| `send_failures` climbing on a `tcp` or `tls` row | The device has no connection, so every fire fails until the reconnect loop succeeds | Verify the collector listens on TCP/514 (`tcp`) or TCP/6514 (`tls`). Under `tls`, check that the collector's certificate verifies against `-syslog-tls-ca` or `tls.ca_pem` |
| No `syslog` config on a `tcp` or `tls` device, log says `requires -syslog-source-per-device` | Started with `-syslog-source-per-device=false` | Remove the flag. A stream transport has no shared-socket fallback |
| Catalog load fails at startup naming a `resources/<slug>/syslog.json` | Malformed per-type JSON or a reserved template field | See [Syslog reference → Per-type catalogs](../reference/syslog-export.md#per-type-catalog-overlays) for the schema and vocabulary |

For generic bring-up failures (TUN module missing, `sudo` required, port conflicts) see [Troubleshooting](troubleshooting.md).

## Related

- [Syslog export reference](../reference/syslog-export.md) for wire format, catalog JSON, HTTP endpoints and per-type catalog overlays
- [CLI flags → UDP syslog export](../reference/cli-flags.md#udp-syslog-export-flags)
- [SNMP trap export how-to](snmp-traps.md), the sibling feature that shares the overlay loader and template vocabulary
- [Flow export how-to](flow-export.md), which shares the `nl6sim` namespace plumbing
- [Syslog export reference → Fire a syslog message on demand](../reference/syslog-export.md#fire-a-syslog-message-on-demand)
