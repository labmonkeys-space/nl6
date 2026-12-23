---
sidebar_label: "NMOP test chain"
description: "Where nl6 sits in the IETF NMOP YANG-Push message broker test chain, which captures its simulated Huawei NE8000 follows, and what a run through NetCalyx, Kafka and a schema registry shows today."
---

# nl6 in the NMOP YANG-Push test chain

nl6 is a live YANG-Push publisher for the message broker chain of [draft-ietf-nmop-yang-message-broker-integration](https://datatracker.ietf.org/doc/draft-ietf-nmop-yang-message-broker-integration/).
It takes the place of the packet capture replay used in the IETF hackathon tests.
The publisher is a simulated Huawei NE8000 whose messages follow published captures of a real router.

This page is for readers who know the draft and have not used nl6.
The flags and the API are on the [YANG-Push reference page](../reference/yang-push-udp-notif.md).

## Components

```mermaid
flowchart TB
    nl6["nl6<br/><small>simulated NE8000</small>"]
    receiver["YANG-Push receiver"]
    producer["message broker producer"]
    kafka["Kafka + YANG schema registry"]
    consumer["message broker consumer"]
    tsdb["time series database"]
    nl6 send_notif@-->|UDP-notif| receiver
    receiver ask_yanglib@-->|"NETCONF: YANG library"| nl6
    receiver --> producer --> kafka --> consumer --> tsdb
    class nl6 nl6
    class receiver,producer,kafka,consumer,tsdb stack
```

| Role in the draft | In the tested chain | Talks to |
| --- | --- | --- |
| YANG-Push publisher | nl6, device type `huawei_ne8000` | Receiver over UDP-notif, draft-ietf-netconf-udp-notif |
| YANG-Push receiver | NetCalyx v0.4.0 | Publisher over NETCONF for the YANG library, the modules and the subscriptions |
| Message broker producer | NetCalyx v0.4.0 | Kafka and the schema registry |
| YANG schema registry | Confluent Schema Registry with `yang-schema-registry-plugin` v0.0.5 | Producer and consumer |
| Message broker consumer | A libyang 6.4.13 consumer that validates by Schema ID | Kafka, the schema registry and ClickHouse |

nl6 is only the publisher.
Everything downstream of it is the software under test.

## What nl6 changes compared with a capture replay

| Capture replay | nl6 |
| --- | --- |
| The same messages on every run | Interface counters move between push-updates |
| Events are the ones in the capture | An API call takes an interface down and triggers an on-change update |
| The receiver needs a prepared YANG cache | The receiver logs in over NETCONF and fetches the YANG library and the modules from the device |
| One router | A fleet, with the device count as a parameter |
| Bytes from a real router | Bytes built by nl6 from a model of that router |

The last row is the cost.
A replay is the router.
nl6 is a model of it, and the next section says how close the model is.

## What the simulated router sends

Each device starts four subscriptions on `ietf-interfaces`.

| ID | Mode | Filter |
| --- | --- | --- |
| 6 | periodic, 60 s | `/ietf-interfaces:interfaces/interface` |
| 8 | periodic, 60 s | `/ietf-interfaces:interfaces/interface/statistics` |
| 11 | on-change, dampening 5 s | `/ietf-interfaces:interfaces/interface` |
| 12 | periodic, 60 s | `/ietf-interfaces:interfaces/interface` |

Subscriptions 6, 11 and 12 carry the IDs of the IETF 127 router, so a message from nl6 can be matched to the capture by subscription ID.
A periodic update of 6 or 12 holds at most 50 interfaces, and further interfaces go out in further messages of the same period, as on the router.

The behaviour on the wire follows captures in [network-analytics/ietf-network-analytics-document-status](https://github.com/network-analytics/ietf-network-analytics-document-status).

| Behaviour | Capture |
| --- | --- |
| The router's YANG library (`2338653103`): every module entry, without references to modules nl6 has no source for | IETF 127, `yangpush-publisher/huawei-vrp-ip/nc-get-reply` |
| Subscriptions 6 and 12: IDs, filter references, periods, anchor, paging at 50 entries | IETF 127 packet capture, `yangpush-publisher/huawei-vrp-ip` |
| Subscription 8: `subscription-started` and push-update leaves | IETF 125, `yangpush-publisher/huawei-vrp-ip` |
| Subscription 11: `subscription-started`, the sync push-update, the YANG Patch target and value of a `push-change-update` | IETF 127, `mb-alive-test-result` |
| First segment size by message ID length | IETF 125 and the IETF 127 packet capture |
| One message counter per publisher for the UDP-notif message ID and the envelope `sequence-number`, starting at 1 | IETF 127 packet capture, all 2446 messages |
| `subscription-started` with `module-version` and `yang-library-content-id` | IETF 125 and IETF 127 |

nl6 differs from the captures in these points:

- Subscription 8 streams statistics.
  The IETF 127 router has no such subscription.
- The offsets of subscriptions 6 and 12 are fixed, and all four `subscription-started` go out in one burst.
- The sync push-update of subscription 11 follows `subscription-started` at once.
  The router sends it 5 seconds later.
- The sync push-update of subscription 11 lists interfaces in `if-index` order.
  The router sorts them by name.
- The shipped profile has no subinterface, so `higher-layer-if` and `lower-layer-if` do not appear.
- `patch-id` is a counter per device.
  The capture holds one change-update and cannot confirm that.
- Changes inside a dampening period are collected into one update, as RFC 8641 describes.
  The capture cannot confirm that either.
- The captured messages name library `2300156437`.
  nl6 announces `157030466`, its own content-id for the library it serves.
- The library keeps every module entry of the router's, but cuts each `deviation` and `augmented-by` reference to a module nl6 has no source for.
  A collector that walks those references aborts on the first module it cannot fetch.
  In `yang-library` 20 of 834 references stay, and in `modules-state` 20 of 835.
  NetCalyx v0.4.0 fetched this library from all three devices of the interop run of 23 December 2026.
- `get-schema` serves only the 38 modules nl6 embeds and answers `invalid-value` for the rest of the library.
- Every interface appears in subscription 8.
  The router sent statistics for a subset.
- The values are simulated.
  Interface names, counters, addresses and descriptions come from the nl6 device profile.

The [limitations file](https://github.com/labmonkeys-space/nl6/blob/main/go/nl6/resources/huawei_ne8000_limitations.md) has the full list.

## Run the chain

[yang-push-clickhouse-e2e](https://github.com/labmonkeys-space/yang-push-clickhouse-e2e) holds the whole chain as one Compose stack.
Its README has the steps.
It needs a Linux Docker engine, starts three devices by default and ends with a count of the messages at four points in the chain.

The stack pins the nl6 release v0.40.2.
That release has subscriptions 8, 9 and 10, its own YANG library and one message counter per subscription.
Set `NL6_IMAGE` to a build of nl6 `main` to get the behaviour on this page.

## What a run shows today

Result of 18 November 2026 with an earlier build of nl6, three devices, about three minutes of traffic.
That build had subscriptions 8, 9 and 10, with 10 shaped like the router's subscription 11, and its own YANG library.

| Point in the chain | Messages |
| --- | --- |
| Sent by nl6 | 32 |
| Decoded by the receiver | 32 |
| Produced to Kafka | 32 |
| Stored by the consumer | 32 |
| Valid at the consumer | 18 |

No message is lost.
The 14 invalid messages fail strict validation at the consumer for two reasons, and the captured router sends both shapes too.

1. **An identity module is not in the registered schema.**
   Interface entries carry `type` values such as `iana-if-type:ethernetCsmacd`.
   `subscription-started` names only `ietf-interfaces` in `module-version`.
   `iana-if-type` is not reachable from it through imports, augments, deviations or features, which is the dependency rule of section 4.3 of revision 13 of the draft.
   The consumer validates by Schema ID, as section 4.7 describes, and cannot resolve the identity.
2. **The YANG Patch value of an on-change update is not rooted at a top-level node.**
   The router writes the value as `{"interface":[...]}` for the target `/ietf-interfaces:interfaces/interface[name=...]`.
   libyang rejects it with `Node "interface" not found`.

The first finding was measured with a changed device.
When the device names `iana-if-type` in `module-version`, the consumer validates every interface push-update.
A receiver with strict validation still dropped them, because that build listed the module as import-only and the receiver kept that marking.
The library nl6 serves now lists `iana-if-type` as implemented.
Receiver and consumer then validated against different contexts built from the same library.

The receiver in this chain runs with `anydata_strict_validation` off.
That is why it forwards all 32 messages.

## What nl6 does not cover

- Only `ietf-interfaces`.
  The IETF 127 capture also has hardware, LLDP, alarm and Huawei native subscriptions.
- Four fixed subscriptions per device.
  A subscription cannot be configured over NETCONF, and the dialect serves only `get`, `get-schema`, `close-session` and `kill-session`.
- One vendor.
  Only `huawei_ne8000` streams YANG-Push.
- JSON over UDP-notif only.
- No loss ratio per device.
  The chain compares totals.
  Reconciliation per device needs YANG-Push as a load-test protocol, which nl6 does not have yet.

## Related pages

- [YANG-Push over UDP-notif](../reference/yang-push-udp-notif.md): flags, API, message details and the interop gate.
- [NETCONF](../reference/netconf.md): what a receiver can fetch.
- [Interface state API](../reference/interface-state.md): how to trigger an on-change update.
