---
sidebar_label: "YANG-Push over UDP-notif"
description: "How huawei_ne8000 and 6wind_vrouter devices stream YANG-Push over UDP-notif to a collector, the subscriptions they serve, and the NETCONF login a collector uses to fetch the YANG library."
---

# YANG-Push over UDP-notif

A `huawei_ne8000` or `6wind_vrouter` device can stream telemetry to a collector as YANG-Push over UDP-notif.
`huawei_ne8000` models Huawei VRP R025C00 and sends interface data.
`6wind_vrouter` models the 6WIND vRouter of the IETF 127 hackathon capture and sends interface, hardware, alarm and tracker data.
The sections below describe `huawei_ne8000`.
The [6wind_vrouter section](#6wind_vrouter) lists what differs.
The transport is UDP-notif version 1 with JSON, as draft-ietf-netconf-udp-notif defines it.
The subscriptions follow RFC 8641.
Opt in per device.
Devices of other types never stream.

NetCalyx v0.4.0 is the collector nl6 is checked against.
[nl6 in the NMOP YANG-Push test chain](../explanation/nmop-test-chain.md) shows the chain behind the collector and what a run through it shows.
The collector learns the schema by logging in to the device over NETCONF, so NETCONF must be on too.

```mermaid
%%{init: {'flowchart': {'rankSpacing': 160}}}%%
flowchart LR
    device["device"]
    collector["collector"]
    device send_notif@-->|"UDP-notif (JSON, segmented)"| collector
    collector ask_netconf@-->|"NETCONF over SSH<br/>(YANG library, get-schema, get)"| device
    class device device
    class collector stack
```

## Enable it

NETCONF needs `-netconf-enable`.
A collector such as NetCalyx logs in with a key, so also pass an `authorized_keys` file.

```bash
sudo ./nl6 -netconf-enable -netconf-authorized-keys ~/.ssh/authorized_keys
```

`-netconf-authorized-keys` lets those keys log in as `simadmin` on every NETCONF SSH listener and on call home.
The password login stays.
Key options in the file are ignored.
nl6 reads the file at startup even without `-netconf-enable`.
See [NETCONF](netconf.md#flags) for the flags.
A `yang_push` block sent while `-netconf-enable` is off is accepted, with one warning in the log per process.
The collector then cannot fetch the YANG library or the modules.
A collector must be an IPv4 address or a hostname.
An IPv6 literal gets `400`, the same as `-yang-push-collector`.

Then opt devices in.

```bash
curl -X POST http://localhost:8080/api/v1/devices \
  -H 'Content-Type: application/json' \
  -d '{
    "start_ip": "10.42.0.1",
    "device_count": 3,
    "resource_file": "huawei_ne8000.json",
    "yang_push": { "collector": "10.254.0.1:10000" }
  }'
```

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `collector` | string | required | UDP target as `host:port`. |
| `segment_size` | int | `1436` | Maximum UDP-notif segment size in bytes, `512` to `65507`. It counts the whole UDP payload including the 16-byte header. |

A request whose devices cannot stream is rejected with `400`.
A mixed round-robin batch is accepted, and the other types are skipped with one log line per profile per process.

The auto-start batch takes the seed flag `-yang-push-collector host:port`.
It applies only with `-auto-start-ip`.
See [CLI flags](cli-flags.md).

Each device sends from a UDP socket connected to the collector and bound to the device IP.
A failed bind fails the opt-in for that device, with no fallback to another source address.
The connection lets the device see ICMP port-unreachable when no collector listens.

## What a device sends

Four subscriptions start when the device starts.
Subscriptions 6, 11 and 12 carry the IDs, filter references, periods and dampening period of the IETF 127 capture of a real NE8000.
Subscription 8 is the statistics subscription of the IETF 125 capture.

| ID | Mode | Subtree | Filter reference |
|----|------|---------|------------------|
| 6 | periodic, 60 s, +1 s | `/ietf-interfaces:interfaces/interface` | `STATSINTERFACE` |
| 8 | periodic, 60 s | `/ietf-interfaces:interfaces/interface/statistics` | `STATEINTERFACE2` |
| 11 | on-change, dampening 5 s | `/ietf-interfaces:interfaces/interface` | `STATEINTERFACE` |
| 12 | periodic, 60 s, +2 s | `/ietf-interfaces:interfaces/interface` | `STATEINTERFACE` |

The periodic subscriptions anchor at `2025-01-01T00:00:30Z` and announce period 6000 (60 s).
Subscription 8 sends at the anchor, 6 one second later and 12 two seconds later.
Subscription 12 sends what subscription 6 sends.
Every device fires at the same wall-clock second.
A large fleet therefore produces one synchronized burst a minute on the host and on the collector.
nl6 gives every device the same anchor, so the whole fleet bursts together.
A real fleet does only if every device is configured with one anchor.

**Setting the host clock back pauses the periodic updates.**
The devices send no `push-update` for the three periodic subscriptions (IDs 6, 8 and 12) for about as long as the clock went back.
If the clock goes back 5 minutes, the collector receives no periodic update for about 5 minutes.
The subscriptions stay active, and the updates start again on their own.
The on-change subscription (ID 11) is not affected.
Setting the clock forward loses no update. The next one goes out late, by at most the size of the jump, and the one after is back on the anchor.

A periodic `push-update` of subscription 6 or 12 holds at most 50 interface entries, as the router sends it.
A device with more interfaces sends further `push-update` messages for the same period.
Each is a complete notification with the next message ID and the same observation `timestamp`.
The shipped profile has 96 interfaces, so subscriptions 6 and 12 each send 50 and then 46.
Subscription 8 is not paged.
Every interface list is in ascending `if-index` order.
A port with subinterfaces carries `higher-layer-if`, and a subinterface carries `lower-layer-if`, in subscriptions 6, 11 and 12.
The shipped profile has no subinterface, so it sends neither.

Subscription 11 sends a `push-update` once at start with the entry of every interface, in one message.
Its `point-in-time` is `initial-state`.
After that it sends a `push-change-update` when `oper-status` or `admin-status` of an interface changes, with `point-in-time` `state-changed`.
The update holds one YANG Patch edit per interface, and the value of an edit is the whole interface entry.
Subscriptions 6, 8 and 12 use `current-accounting`.
Take an interface down with [the interface state API](interface-state.md) when no dampening period is open and the change arrives within a second.
Further changes in the next 5 seconds arrive together when those 5 seconds end.

The start of each subscription sends a `subscription-started` notification first.
The message ID and the envelope `sequence-number` are the same number.
It is one counter per device over all its subscriptions and starts at 1.
The start burst is the four `subscription-started` notifications, in the order 6, 8, 11 and 12, then the sync `push-update` of 11, so they are 1 to 5.

Every message is JSON in the VRP envelope `ietf-yp-notification:envelope`.
It carries `event-time`, `hostname` (the device sysName), `sequence-number` and `contents`.
A statistics push for a whole device is larger than one datagram.
nl6 splits it at `segment_size` using the UDP-notif segment option, and the last segment has the low bit set.
The first segment of a message is shorter than the rest by 10 minus the number of decimal digits of its message ID, as on a real NE8000.
At `segment_size` 1436 it is 1427 bytes for message ID 5, 1428 for ID 48 and 1430 for ID 2446.

The device IPv4 address as a big-endian unsigned integer is both the header observation domain ID and the `message-publisher-id` in the payload.
`10.42.0.1` is `170524673`.

## What a collector can fetch

NETCONF over SSH on `-netconf-port` serves the VRP dialect.
A collector can read the YANG library, the module list, and the modules with `get-schema`.
The library is derived from the one the IETF 127 router serves, content-id `2338653103`.
Every module entry of the router's library is served.
A `deviation` or `augmented-by` reference to a module nl6 holds no source for is cut.
A collector that walks these references, such as NetCalyx v0.4.0, aborts the whole fetch on the first module it cannot get.
In `yang-library` 20 of 834 references stay, and in `modules-state` 20 of 835.
NetCalyx v0.4.0 fetched this library from all three devices of the interop run of 23 December 2026.
The content-id is nl6's own, `157030466`, a hash of the served library.
Collectors cache a library by content-id, and the served library is not the router's.
`content-id`, `module-set-id`, the NETCONF hello and `yang-library-content-id` in every `subscription-started` carry it as a decimal string.
The library lists about 1100 modules and submodules, most of them `huawei-*`.
`get-schema` serves the 38 modules nl6 embeds, each at the revision the library lists.
Every other listed module, and a listed module at another revision, answers `invalid-value`.
The embedded modules include the Huawei deviations the library lists for `ietf-interfaces`, `ietf-ip`, `ietf-yang-push` and `ietf-yang-push-revision`.

`get` returns the four subscriptions and their filters.
The filters are answered by reference, each once: `STATSINTERFACE`, `STATEINTERFACE2` and `STATEINTERFACE`.
The dialect serves only `get`, `get-schema`, `close-session` and `kill-session`.
A `get` on one subscription by ID also returns its `receiver-instances`.
An unknown ID returns an empty `<data/>`, and NetCalyx reports that as a parse error.

## 6wind_vrouter

A `6wind_vrouter` device opts in the same way, with `"resource_file": "6wind_vrouter.json"` and a `yang_push` block.
The wire follows a capture, and the [limitations](https://github.com/labmonkeys-space/nl6/blob/main/go/nl6/resources/6wind_vrouter_limitations.md) list every shape the capture does not show.

Six subscriptions start when the device starts.

| ID | Mode | Subtree | Payload |
|----|------|---------|---------|
| 100 | on-change, dampening 5 s, sync on start | `/ietf-interfaces:interfaces/interface` | all 11 interfaces, with the leaves of the captured entry |
| 101 | periodic, 60 s | `/ietf-interfaces:interfaces/interface/statistics` | every interface with its statistics |
| 102 | on-change, dampening 5 s, sync on start | `/ietf-hardware:hardware` | 134 components |
| 103 | periodic, 60 s, +6 s | `/ietf-hardware:hardware/component/sensor-data` | the two sensors `cpu-temperature` and `cpu-usage` |
| 104 | on-change, dampening 5 s, sync on start | `/ietf-alarms:alarms/alarm-list` | nine captured service alarms and one link alarm per interface |
| 106 | periodic, 60 s, +4 s | `/vrouter:state/vrouter-tracker:tracker/icmp-rtt` | the captured tracker |

The periodic subscriptions anchor at `2025-01-01T00:00:30Z`.
At start the device sends the six `subscription-started` notifications, then the sync `push-update` of 100, 102 and 104, in id order.
The on-change subscriptions send nothing after that, because no capture shows a `push-change-update`.
The link alarms and the `oper-state` of the port `ens224` follow the interface state at the instant of the push.

The envelope differs from the NE8000 as the capture does.

- `event-time` and the observation `timestamp` have nanoseconds and the offset `+00:00`.
- `message-publisher-id` is 0 on every device.
  A collector tells devices apart by source address.
- The first segment is as long as the others, 1436 bytes of UDP payload.
- `subscription-started` carries no `transport` leaf, and the `yang-library-content-id` is a decimal string.
- A `push-update` has `point-in-time` `current-accounting`, the sync included.
- The message id and the `sequence-number` are one counter per device that starts at 1.

NETCONF over SSH on `-netconf-port` serves `get`, `get-schema`, `close-session` and `kill-session`.
A `get` returns the captured YANG library (392 module entries, 205 distinct modules), the captured system capabilities and the subscriptions.
`get-schema` serves the 169 modules whose source nl6 holds and answers `invalid-value` for the other 36.

## Status

`GET /api/v1/yangpush/status`:

```json
{
  "subsystem_active": true,
  "devices_exporting": 3,
  "collectors": [
    {
      "collector": "10.254.0.1:10000",
      "devices": 3,
      "messages_sent": 27,
      "segments_sent": 61,
      "send_failures": 0,
      "state_events_dropped": 0,
      "fidelity_suppressed": 0
    }
  ]
}
```

| Field | Meaning |
|-------|---------|
| `messages_sent` | UDP-notif messages, each one a notification. |
| `segments_sent` | Datagrams. It is above `messages_sent` when anything was segmented. |
| `send_failures` | Datagrams the socket refused. |
| `state_events_dropped` | Interface events lost because the exporter fell behind. Its queue drops the oldest, so the latest transition still goes out. |
| `fidelity_suppressed` | Messages muted by `-fidelity`. |

The same drops also count in `state_events_dropped` of `GET /api/v1/gnmi/status`, which gNMI and NETCONF share.

## Reset

A device announces its subscriptions once, in its start burst: one `subscription-started` per subscription, then the sync `push-update` of each on-change subscription.
UDP-notif has no delivery signal, so a collector that starts after the device never gets that burst.
`POST /api/v1/yangpush/reset` makes the devices send it again.
Call it once the collector listens.

```sh
# Every device that streams to one collector
curl -X POST http://localhost:8080/api/v1/yangpush/reset -d '{"collector": "10.254.0.1:10000"}'

# Every streaming device
curl -X POST http://localhost:8080/api/v1/yangpush/reset
```

```json
{
  "collector": "10.254.0.1:10000",
  "devices_reset": 3,
  "devices_deferred": 0
}
```

| Field | Meaning |
|-------|---------|
| `collector` | The collector named in the request, empty when none was. |
| `devices_reset` | Devices asked to send their start burst again. |
| `devices_deferred` | Those among them that may not send now. Their burst goes out at their next unmuted activity. |

- `collector` must equal the address the device was configured with, as the status rows show it.
  A collector no device streams to answers `200` with `devices_reset` 0.
- Only no body, or an object without `collector`, means every streaming device.
  An unknown key, any byte after the object, a body that is not an object, or a `collector` that is `null`, empty or not a string answers `400`.
  A typo or an empty variable never resets the whole fleet.
- The burst is 5 messages on a `huawei_ne8000` and 9 on a `6wind_vrouter`.
  The message id counts on, so the collector sees no sequence restart.
- The call returns before the bursts are sent.
  Every device it reaches sends at the same instant.
  A collector with a small receive buffer can lose segments of a large fleet.
  Reset one collector at a time to split the load.
- `-fidelity` defers the burst, and so does a scenario that claimed the device and whose window is not open.
  To get the burst on a muted fleet, lift fidelity with `POST /api/v1/fidelity` first.
- A reset inside a running scenario window adds its messages to that run, and the report counts them.

The call models the `reset` action of a configured receiver in RFC 8639.
NETCONF does not serve that action.

## Fidelity

`-fidelity` mutes all four subscriptions.
The `subscription-started` notification waits for the first unmuted activity.
A device inside a scenario window is not muted.

## Load-test scenarios

A [load-test scenario](loadtest-overview.md) with protocol **`yang-push`** counts the messages of each participant, so `nl6-reconcile` can compare them per device with what a collector received.

```json
{"participants_cidr": ["10.42.0.0/24"], "protocol": "yang-push", "rate": 1, "window": "5m"}
```

The device keeps its own schedule.
The scenario starts no emitter and does not change what a device sends.
It decides only when the device may send.

| Device state | Behaviour |
| --- | --- |
| Armed, before `T0` | Silent. Each suppressed message and each dropped state change counts `background_suppressed`. |
| Inside `[T0,T1)` | Sends as usual. Each message counts once. |
| After `T1`, until the scenario releases it | Silent. |
| Not a participant | Unchanged, with and without `-fidelity`. |

- **One record is one message** of any kind: `subscription-started`, `push-update` or `push-change-update`.
- **`rate` is required and ignored.** No `nl6_scenario_target_rate` gauge is published.
- **A device that has not announced its subscriptions** does so at its first activity inside the window.
  Those four `subscription-started` and the sync `push-update` count as five records.
  If the window ends before all five went out, the device sends all five again once it may speak.
  A device that announced before it was claimed does not announce again.
- **A state change outside the window is dropped.** It is not sent later, so no update inside the window reports an old state.
  Two cases at the edges follow from the 5 second dampening period.
  A change collected in the last seconds before the device was claimed can go out inside the window, with the state at that moment, and it counts.
  A change collected inside the window is dropped when its dampening period ends after `T1`.
  The next periodic update carries the state.
- **Message IDs have no gap.** A suppressed message consumes no ID.
- **A device without a `yang_push` block** is excluded at arm with the reason `device has no yang-push exporter`.

A window of N minutes holds N or N minus 1 periods per periodic subscription, plus five messages for a device that announces inside the window.
A period is one message on subscription 8 and one message per 50 interfaces on subscriptions 6 and 12, two on the shipped profile.
Each of those messages is one record and passes the window on its own.
A window shorter than a minute can hold no periodic message.
The scenario is accepted and the row then shows zero `emitted`.

The report row has the key `(yang-push, <device IP>, <collector host:port>)`.
On the received side, count the messages of a device whose envelope `event-time` is in `[T0,T1)`, with `T0` and `T1` as the report states them.
Both have millisecond precision, and the device sends nothing in the last partial millisecond before `T1`, so the two sides select the same messages.

## What is not modelled

nl6 follows a real NE8000 on VRP R025C00.
These differences are deliberate.

- Subscription 8 is an IETF 125 shape that the IETF 127 router does not send.
  nl6 keeps it so a collector gets an interface counter stream.
- The offsets of 6 and 12 are fixed at 1 s and 2 s. The router's vary.
- The four `subscription-started` go out in one burst. The router sends two, about 4.5 s apart.
- Subscription 11 differs from the capture in four ways: the sync `push-update` is not delayed by 5 seconds, it lists interfaces in `if-index` order where the router sorts them by name, `patch-id` is a counter, and changes inside a dampening period are collected into one update.
  The capture holds one change-update and cannot confirm the last two.
- Subscription 11 sends an empty `description` on interfaces without one, as the router does.
  The deviation module the library lists allows 1 to 242 characters, so the update fails validation as data, on the router as on nl6.
- The captured messages name library `2300156437`. nl6 announces `157030466`, its own content-id for the library it serves.
- The shipped profile has no subinterface, so a default device sends no `higher-layer-if` or `lower-layer-if`.
- Every interface appears in subscription 8. The real device sent statistics for a subset.
- A `get` on a subscription by ID returns `receiver-instances`, which strict subtree filtering would not.
- Hostnames, addresses and interface names are synthetic.

See the [limitations](https://github.com/labmonkeys-space/nl6/blob/main/go/nl6/resources/huawei_ne8000_limitations.md) for the full list.

## Test it against NetCalyx

`make test-interop-yangpush` runs three devices of each type against a real NetCalyx v0.4.0 and Redpanda in Docker, on a Linux host.
The gate requires NetCalyx to validate the messages with libyang and find none invalid.
It checks the YANG library fetch, the Kafka output for subscriptions 6, 8, 11 and 12 of each `huawei_ne8000`, segmentation, and an interface going down.
The stack is in `examples/netcalyx/`.
