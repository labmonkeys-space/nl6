# YANG-Push over UDP-notif (huawei_ne8000, 6wind_vrouter)

Engineering record for the YANG-Push exporter.
Files: `go/nl6/yangpush_*.go`, the VRP NETCONF dialect in `go/nl6/netconf_vrp.go`, the 6WNOS dialect in `go/nl6/netconf_6wnos.go`.
Operator reference: `docs/reference/yang-push-udp-notif.md`.
Limitations: `go/nl6/resources/huawei_ne8000_limitations.md` and `go/nl6/resources/6wind_vrouter_limitations.md`.
The sections below record `huawei_ne8000` unless a heading says otherwise. The 6WIND record is the section [6wind_vrouter](#6wind_vrouter).
Interop gate: `make test-interop-yangpush`, `examples/netcalyx/`, `go/nl6/yangpush_interop_test.go`.

## Sources

- Captures from `network-analytics/ietf-network-analytics-document-status`.
  - `125/Hackathon/yangpush-publisher/huawei-vrp-ip` holds the wire, the payloads and the subscription config of the statistics subscription 8.
  - `127/Hackathon/yangpush-publisher/huawei-vrp-ip` holds three snapshots of one router, taken at different times. They do not agree.
    - The JSON samples `yp-notifications/yp-s*.json` (10 September 2026) hold one message per kind and subscription. Subscription 12 announces period 360000 there.
    - The pcap `yp-notifications/yp-notifications.pcap` (18 September 2026) holds 2446 messages over 4943 s from 16 subscriptions. Subscription 12 announces period 6000.
    - The NETCONF replies `nc-get-reply/` (after 2 November 2026) hold library `2338653103` and 41 subscriptions, with other IDs above 12.
  - Which snapshot is the reference for what:
    - the pcap for the subscription set, the periods, the timing and the message count per period;
    - the JSON samples for message shapes where they agree with the pcap;
    - `nc-get-reply/get-yang-library.xml` for the YANG library;
    - `nc-get-reply/get-sp-subscription.xml` for the filter references only.
  - `127/Hackathon/mb-alive-test-result/netcalyx/netcalyx-yangpush-receiver` holds the same router's subscription 11 (`yp-s11-subscription-started.json`, `yp-s11-push-update.json`, `yp-s11-push-change-update.json`) and the receiver cache with the deviation module.
  - `123/Hackathon/ipf-zbl1243-r-daisy-21_huawei_vrp_ne_20250717_141629` is where most embedded module sources came from, before nl6 served the IETF 127 library.
  - `go/nl6/resources/huawei_ne8000/README.md` names the origin of every embedded file.
- The capture repo has no licence.
  The derived fixtures may be redistributed under the Apache License 2.0.
  They are test data and do not ship in the binary.
- Fixtures are anonymised.
  The hostname is `ne8000-sim-1`, interface names are synthetic and the publisher ID is `192.0.2.13` (`0xC000020D`).
- The referee is NetCalyx v0.4.0 (`network-analytics/NetCalyx`, tag `v0.4.0`, commit `90e364e`), the Swisscom fork of NetGauze that the IETF NMOP test chain runs, since 2026-11-10.
  Until then it was NetGauze v0.13.0, behaviour read at commit `e13b74f`. The VRP dialect was written against NetGauze's parsers; NetCalyx inherits them.
- Vendor survey.
  Among nl6 types, only Huawei VRP R025C00 and later and Cisco IOS XR 25.3.1 and later ship YANG-Push over UDP-notif.
  Catalyst 9500 and Junos MX do not.
  Cisco IOS XR is the planned next profile.

## Wire behaviour copied from the device

- UDP-notif version 1, JSON, segmentation at `max-segment-size` 1436.
  That size counts the whole UDP payload, including the 16-byte header.
- The first segment of a segmented message is short by 10 minus the number of decimal digits of its message ID (`vrpFirstSegShortfall`).
  At segment size 1436 it is 1427 bytes for a one-digit ID, 1428 for two digits, 1429 for three and 1430 for four.
  Every later segment but the last is 1436.
  The IETF 127 pcap shows 1428 for 32 messages, 1429 for 421 and 1430 for 694.
  The IETF 125 capture has one-digit IDs and 1427, so the one rule explains both captures.
  An earlier version copied a fixed 9-byte shortfall from IETF 125.
  That matched one-digit IDs only, and a comparison of segment sizes against the IETF 127 pcap showed it.
  The cause on the router is unknown.
  6WIND has no shortfall.
  A test with a one-digit message ID cannot tell the two rules apart; `TestVrpFirstSegShortfall` checks IDs of one, two, three, four and ten digits.
- The publisher ID is the device IPv4 address as a big-endian uint32.
  It is the header observation domain and the payload `message-publisher-id`.
  The capture value `16843789` is `0x0101040D`, which is `1.1.4.13`.
- The message ID and the envelope `sequence-number` are one counter per publisher over all its subscriptions.
  It starts at 1 and steps by 1, as in all 2446 messages of the IETF 127 capture.
  The IETF 125 capture counted per subscription from 0. nl6 follows the newer capture.
- Four subscriptions, announced in the order 6, 8, 11, 12 (`vrpSubs`).
  The router announces its own in ID order too.

  | ID | Filter reference | Subtree | Mode | Offset after the anchor | Shape from |
  | --- | --- | --- | --- | --- | --- |
  | 6 | `STATSINTERFACE` | `/ietf-interfaces:interfaces/interface` | periodic, 60 s | 1 s | IETF 127 pcap |
  | 8 | `STATEINTERFACE2` | `/ietf-interfaces:interfaces/interface/statistics` | periodic, 60 s | 0 s | IETF 125 |
  | 11 | `STATEINTERFACE` | `/ietf-interfaces:interfaces/interface` | on-change, `dampening-period` 500 | none | IETF 127 |
  | 12 | `STATEINTERFACE` | `/ietf-interfaces:interfaces/interface` | periodic, 60 s | 2 s | IETF 127 pcap |

  The periodic subscriptions announce period 6000 and anchor `2025-01-01T00:00:30Z`, as the pcap does.
  Subscription 12 sends what subscription 6 sends.
  The two differ in ID and filter reference.
  The filters are by reference, answered through `get` on `filters`, which lists each filter once.
  The filter references come from `nc-get-reply/get-sp-subscription.xml`.
- The start burst is the four `subscription-started`, then the sync `push-update` of 11: five messages.
- `subscription-started` of 6, 11 and 12 names one module in `module-version`: `ietf-interfaces@2018-02-20`.
- A periodic `ietf-interfaces` push-update (6 and 12) holds at most 50 interface entries (`ypPublisher.InterfacePageSize`).
  Further entries go out as further push-updates of the same period, with consecutive message IDs and the same observation `timestamp` and `point-in-time`.
  In the pcap, subscription 6 sends its 86 interfaces as 50 and 36 in each of 82 periods, and 12 does the same.
  The shipped profile has 96 interfaces, so 6 and 12 each send 50 and 46.
  The sync `push-update` of 11 is one message with every entry, as captured.
  Subscription 8 is not paged, because no capture shows statistics paging.
  Each page passes the scenario gate on its own (`emitAll`) and is one message for the ledger and `messages_sent`.
  A page refused after the first was encoded but is not sent, takes no message ID and is not counted as sent.
  The rest of that period is dropped, and the next period starts with page one.
- Every interface list is in ascending `if-index` order (`IfCounterCycler.SortedIfIndices`), as in the router's periodic updates.
  The pages cut that list after entry 50.
  The order used to come from `IfIndices`, which is built from a map and differs per device.
  Do not read the interfaces from `IfIndices` again: page two would no longer continue where page one ended.
- A link-down interface reports `oper-status` `down`.
  The capture has 49 interfaces admin up and oper down, and none `lower-layer-down`.
- Subscription 11's `on-change` container carries `dampening-period` 500 and no `sync-on-start` leaf.
  The sync `push-update` carries every interface entry with `point-in-time` `initial-state`.
- A `push-change-update` carries one YANG Patch edit per interface.
  The target is `/ietf-interfaces:interfaces/interface[name=<name>]` with the name as it is.
  The value is the whole entry under `interface`, without a module prefix.
  `point-in-time` is `state-changed`.
- An interface entry has the leaves `name`, `description`, `type`, `enabled`, `link-up-down-trap-enable`, `admin-status`, `oper-status`, `last-change`, `if-index`, `phys-address` and `speed`, in that order, for subscriptions 6, 11 and 12.
  `description` is the whole topology link label, else the `ifAlias` in the device profile.
  SNMP serves the same label cut to the 64 octets IF-MIB allows, and the leaf here carries it whole.
  The served Huawei deviation limits `description` to 1..242 characters and `name`, the `ifDescr`, to 1..63.
  nl6 does not cut either, so a long topology link label or `ifDescr` breaks the served schema.
  Subscription 11 writes it on every entry, empty or not, as the IETF 127 capture does.
  Subscriptions 6 and 12 leave an empty `description` out, as the IETF 125 capture and the IETF 127 samples of 6 do.
  `phys-address` is upper case in a periodic `push-update` and in a `push-change-update`, and lower case in the sync `push-update` of 11, as captured.
- `higher-layer-if` lists the subinterfaces of a port, and `lower-layer-if` names the port of a subinterface.
  Both come from the interface state engine (`InterfaceState.Parent` and `Children`), so the leaves and the subinterface state cannot disagree.
  In the sync and the change-updates of 11 the leaf sits between `phys-address` and `speed`.
  In a periodic push-update of 6 and 12 it is the last leaf, after `speed`.
  Both positions are as captured, on `100GE0/1/2` and `100GE0/1/2.23`.
  Statistics carry neither.
  The shipped profile has no subinterface, so a default device sends neither leaf; the `-layers` fixtures cover them.
- The YANG library is derived from the router's own.
  `resources/huawei_ne8000/netconf/get-yang-library.xml` holds the `<data>` content of the captured `get-yang-library` reply, byte for byte.
  It has two module sets, `config-module` and `state-module`, and `modules-state`.
  `servedYangLibrary` derives the served library from it once, at first use.
  Every `module` and `import-only-module` entry of the router's library is served as captured.
  A `deviation` or `augmented-by` reference stays only when nl6 embeds the module it names at the revision the library lists.
  The line of every other reference is cut, in both parts.
  In `yang-library`, 20 of 834 references stay and 814 are cut.
  In `modules-state`, 20 of 835 stay and 815 are cut.
  `TestVrpServedLibraryReferencesAreServed` logs these counts.
- A collector that walks references aborts on the first module it cannot fetch.
  NetCalyx v0.4.0 fetches the library, then walks the imports, `deviation` and `augmented-by` references from the subscribed module, recursively, with one `get-schema` per module.
  On the first `invalid-value` it drops the whole fetch for the device.
  Against the library served unchanged, a one-device run fetched `ietf-interfaces`, `ietf-subscribed-notifications`, `ietf-yang-types`, `huawei-ietf-interfaces-deviations-NE8000-F1A`, `ietf-network-instance` and `ietf-ip`.
  It then stopped at `ieee802-dot1ax-linkagg@2025-09-30`, which has no source.
  With that module present it went on to `ietf-inet-types`, `ietf-netconf-acm` and `ietf-restconf`, and stopped at `huawei-ietf-subscribed-notifications-deviations-NE8000-F1A@2025-02-24`.
  The full closure of the captured library is 544 modules, most of them Huawei native.
  So never serve the captured library unchanged, and never keep a reference to a module without a source.
  No IEEE module is embedded: the `augmented-by` reference to `ieee802-dot1ax-linkagg` is cut like any other.
  `TestVrpReferenceWalkStaysInsideSources` repeats the walk over the served library and fails on the first module `get-schema` cannot answer.
  Against the captured library the same walk trips on `ieee802-dot1ax-linkagg`, which `TestVrpReferenceWalkTripsOnCapturedLibrary` pins.
- The content-id is nl6's own, `157030466`.
  It is the FNV-32a hash of the served library with the `content-id` and `module-set-id` values empty, in decimal as the router writes its own.
  Collectors cache a library by content-id.
  The served library is not the router's, so the router's `2338653103` would name another library.
  `content-id`, `module-set-id`, the hello capability and `yang-library-content-id` in every `subscription-started` carry it.
  It changes when the captured library or the set of kept references changes.
- nl6 used to build its own library from 34 modules of the IETF 123 capture.
  That library needed features and `augmented-by` rows added by hand.
  The router's library lists all of them itself.
- `get-schema` answers only from an embedded source at the exact revision the library lists.
  38 modules are embedded, listed with their origin in `go/nl6/resources/huawei_ne8000/README.md`.
  A Huawei deviation the library lists for an embedded module that a push uses is embedded when a source at the exact listed revision exists and every module it imports is embedded.
  Four are: those of `ietf-interfaces`, `ietf-ip`, `ietf-yang-push` and `ietf-yang-push-revision`, all from the NetCalyx receiver cache of the IETF 127 ALIVE test.
  The others are out.
  The deviation of `ietf-subscribed-notifications` imports Huawei native modules nl6 has no source for.
  The cache holds the deviations of `ietf-distributed-notif` and `ietf-udp-notif-transport` only at another revision than the library lists.
  The deviations of modules no push uses, such as `ietf-keystore`, are out as well.
  The test-only reduced library lists all four, so libyang applies them when the fixtures are validated.
  Every other module the library lists answers `invalid-value`, and so does a listed name at a revision the library does not list.
  `TestVrpEmbeddedModulesAreListed` fails when an embedded file is not listed at its revision.
  Never rename a source to a revision the library lists to make a module available: the text would claim a revision it does not have.
- `ietf-yang-push-revision` is served at `2025-08-29`, the revision the library lists.
  Its payload keys `module-version` by `name`, which only 2025-08-29 defines (2024-12-17 used `module-name`).
  NetCalyx v0.4.0 bundles `2025-12-07` under `assets/yang/`. Whether that revision keeps the `name` key is not yet checked.
- The library lists `ietf-interfaces` with the deviation `huawei-ietf-interfaces-deviations-NE8000-F1A`, and nl6 embeds it at `2026-02-24`, from the NetCalyx receiver cache of the IETF 127 ALIVE test.
  It replaces the type of `interface/description` with `string { length "1..242"; }`.
  The router's own sync update of 11 writes `"description":""` on 82 of 86 entries, so the captured message breaks the router's deviation.
  nl6 writes an empty `description` the same way.
  yanglint accepts the message as a notification (`-t notif`) and rejects its `datastore-contents` as data (`-t data`) with `Unsatisfied length`.
  `TestVrpDeviationRejectsEmptyDescription` pins that error on `push-update-11` and `push-update-11-layers`.
  It fails on any error line that does not name the path of a `description` leaf, because a `name` longer than 63 characters prints the same `Unsatisfied length`.
  nl6 reproduces the router, flaw included: do not drop the module or fill in a `description` to make the error go away.
- `TestYangPushPayloadsValidateWithYanglint` validates every fixture with `-t notif` against a test-only reduction of the served library (`ypLibraryForSources`).
  The reduction is one module set with the embedded modules.
  libyang reads only the first module set of a library, and the router splits its schema over two.
  It also leaves out `ietf-yang-library-augmentedby`, because libyang 6.5 holds that module built in at `2026-08-26` and refuses a library that lists it at another revision.
  The reduction exists in the test only, never in what nl6 serves.
- `-t notif` takes `datastore-contents` as anydata, so it does not check the interface entries against `ietf-interfaces`.
  `TestYangPushDatastoreContentsValidateAsData` validates the `datastore-contents` of `push-update-6`, `push-update-12`, `push-update-8` and `push-update-6-layers` with `-t data` and fails on any error line.
  No test checks a `push-change-update` edit as data.
- `ietf-netconf-monitoring` is served because the library lists it.

## Where nl6 goes beyond the captures

- Subscription 8 is an IETF 125 shape that the IETF 127 router does not send.
  Neither the pcap nor the `get` reply uses ID 8.
  It is kept so collectors still get an interface counter stream.
- The offsets are fixed at 1 s for 6 and 2 s for 12.
  The router fires 6 about 1.2 s after the anchor and 12 between 0.5 and 8 s after 6, and its period on 12 varies between 52 and 66 s.
- `subscription-started` goes out in one burst.
  The router sends two: subscriptions 1 to 7, then 11 to 19 about 4.5 s later.
- The sync `push-update` of 11 goes out right after `subscription-started`.
  The captured router sends it 5 seconds later.
- The sync `push-update` of 11 is in ascending `if-index` order.
  The router sorts it by name as text.
  A YANG list keyed by name carries no meaning in its order.
- `patch-id` counts the change-updates of a device from 0.
  The capture has one change-update, with `patch-id` 2.
- Dampening follows RFC 8641.
  The first change goes out at once.
  Changes in the next 5 seconds are collected and sent as one update when the period ends, one edit per interface in ifIndex order, each with the entry as it is then.
  The capture has one change-update and cannot confirm this.
- An admin change that also moves oper-status broadcasts two events, one per leaf.
  Subscription 11 sends the whole entry on the first and drops the second through `operTwins`.
  The check is kept per interface and holds every pending instant, at most 4.
  That dates from the time producers broadcast after the mutator returned and two admin changes could interleave their events.
  A twin now follows its admin event directly, so the list matters only when drop-oldest ate an event.
  A forgotten instant costs one extra update with correct state.
  Whole pairs can no longer arrive in swapped order, because events leave the engine in mutation order.
- Both captured message shapes fail strict validation in the NMOP chain, on the real router as on nl6.
  The Interop record section names the two causes.
- Every interface appears in subscription 8.
  The device sent statistics for a subset.
- The captured messages name library `2300156437`, and nl6 announces `157030466`, its own content-id for the library it serves.
- The shipped profile has no subinterface, so a default device sends no `higher-layer-if` or `lower-layer-if`.
  The captured router sends one of each.
- A `get` on a subscription by ID also returns `receiver-instances`.
  Strict subtree filtering would not.
  An unknown ID returns an empty `<data/>`, and NetCalyx reports that as a parse error.
- Scenario participation gates the device's own schedule, as gNMI dial-out does.
  There is no scenario emitter, and the scenario rate is ignored.

## Operational decisions

- Opt-in per device through the REST `yang_push` block, `collector` and `segment_size` (default 1436, 512 to 65507).
  The seed flag is `-yang-push-collector`.
  Only `huawei_ne8000` streams.
  An all-incapable request gets `400`.
  A mixed batch skips the others with one log line per profile per process.
- NetCalyx needs NETCONF, so `-netconf-enable` is required.
  `-netconf-authorized-keys <authorized_keys file>` enables key login for `simadmin` on every NETCONF SSH listener and on call home.
  Password login stays.
  Key options in the file are ignored.
  The file is read even without `-netconf-enable`.
  A `yang_push` block accepted while `-netconf-enable` is off logs one warning per process.
  An IPv6 collector gets `400`.
- The socket is a connected UDP socket bound to the device IP.
  Connecting is what lets the device see ICMP port-unreachable.
  A failed bind fails the opt-in for that device, with no fallback.
- `-fidelity` mutes all four subscriptions through `fidelityMutesBackground(sourceBackground)`.
  `subscription-started` is deferred until the first unmuted activity.
- Receiver reset: `POST /api/v1/yangpush/reset` makes every device that streams to a collector send its start burst again.
  The device announces once and UDP-notif has no delivery signal, so a collector that starts later never gets `subscription-started` or the sync `push-update`.
  It is an operator action and not a retry after a failed write.
  A write fails only after an ICMP port-unreachable came back, and a host that is down or filtered returns none.
  A retry would also change the output of a device nobody asked.
  The call models the `reset` action of a configured receiver in RFC 8639, which NETCONF does not serve here.
  `Reset()` signals the run loop through a one-slot channel, so requests made while a burst is in flight collapse into one more burst.
  The loop clears `started` and calls the unchanged `ensureStarted`.
  The message ID and the patch ID count on, and an open dampening period keeps what it collected.
- A reset clears the pending socket error first (`ypClearSocketError`, a read of `SO_ERROR`).
  The socket is connected, so the ICMP error for the last push to a dead port stays pending and refuses the NEXT write, which is then not sent.
  Without the clear the first `subscription-started` of the burst was lost in the main case: collector process down on a live host, then started.
  Each refused write consumes the pending error, so whether one is pending depends on how many segments went out before.
  A test that only ticks the periodic pushes against a dead port therefore passes without the clear; `TestYangPushResetAfterDeadPort` sets the state up with paced writes.
  macOS rate-limits those ICMP errors after a burst.
- A reset is not an on-demand fire and does not pass `-fidelity`.
  The burst announces a stream, and a device that announces and then stays silent misleads the collector.
  The response counts the deferred devices in `devices_deferred`.
  A device claimed by a scenario sends the burst inside the window only, through `gate`, so the ledger counts it.
- A reset is not paced: every device it reaches sends at the same instant, as a boot batch does.
- Only an absent body or an absent `collector` key means "all".
  `collector` is kept raw, so a `null` is told apart from an absent key: a client that serialises an empty variable sends `null`, and a pointer field read that as absent and reset the fleet.
  A misspelled key, a `null` or empty value, a body that is not an object and any byte after the object are a `400`.
  The body is read as one raw value and a second read must hit the end of the input, because `Decoder.More` reports nothing for a stray `}` or `]`.
- A reset that arrives while a device starts, or during a burst, yields one more burst right after it.
  The exporter is published before its run loop starts, and the request stays in the one-slot channel.
  The collector then sees two start bursts back to back, which is harmless.
- NetCalyx v0.4.0 does not depend on the reset for the subscriptions.
  It buffers a `push-update` for a subscription it does not know and reads that subscription over NETCONF by its id, so it recovers on the first periodic push.
  That comes from its source at the `v0.4.0` tag, not from a run.
  Without a reset it misses only the sync `push-update` of the on-change subscriptions.
- Verified against NetCalyx v0.4.0 with devices first, then NetCalyx, then the reset: NetCalyx validates the sync `push-update` that follows `subscription-started` at once.
  NetGauze v0.13.0 skipped validation of exactly that message at boot.
  So nl6 sends the sync `push-update` with no delay after `subscription-started`.
  The Interop record section has the run.
- A `yang-push` scenario installs `scenPart` on the exporter.
  `gate` then decides per message: `backgroundSuppressed` outside the window, else `emitted` and one of `inWindow`, `drain`, `sendFailures` or `dropped`.
  One record is one message.
  The drain admit is held across all segments and the bucket is chosen after the last write, as syslog does.
  A refused message is not built, so it consumes no message ID.
  The exception is a page after the first of a paged push: the push is encoded whole, but a refused page is not sent and takes no message ID.
  The two dampening collection sites use `gateEvent`: a state change outside the window is dropped and counts `backgroundSuppressed`.
  `ensureStarted` sets `started` only when the first announcement passes the gate.
  `ypInWindow` closes the gate at the millisecond of T1, because the report and the envelope `event-time` both have millisecond precision.
- Status is `GET /api/v1/yangpush/status` with `messages_sent`, `segments_sent`, `send_failures`, `state_events_dropped` and `fidelity_suppressed`.
  `state_events_dropped` counts the exporter's own listener channel, which drops the oldest (`AddListenerCounting`).
  The same drops also count in the shared gNMI `state_events_dropped`.
  There is no second queue: an earlier one hid every drop that happened while the exporter was busy sending.
- Load profile.
  Every device fires subscription 8 at the same wall-clock anchor, 6 one second later and 12 two seconds later.
  6 and 12 send two messages each on the shipped profile, so a device sends five messages in those two seconds.
  A large fleet produces a synchronized burst each minute on the host and the collector.
  nl6 gives every device the captured anchor, so the fleet bursts together.
  A real fleet does only if every device is configured with one anchor.
  nl6 does not jitter it.
- Known limitation, not fixed: when the host clock is set back, the devices send no `push-update` for the three periodic subscriptions (IDs 6, 8 and 12) for about as long as the clock went back.
  Example: the clock goes back 5 minutes, and the collector receives no periodic update for about 5 minutes.
  The subscriptions stay active. nl6 sends no `subscription-terminated` or `subscription-suspended`, and the updates start again on their own.
  - What happens.
    The update that was already scheduled still goes out on time.
    After that, nl6 waits until the clock is past the time of the last update it sent.
    The on-change subscription (ID 11) is not affected. It has no schedule and sends a `push-change-update` when an interface changes state, so those updates keep arriving the whole time.
  - Why.
    `periodic` in `yangpush_exporter.go` picks the next send time with `later(obs, e.clock())`.
    After the clock goes back, the old send time is the later of the two, so the next send is planned one period after it.
    `ResetAt` then sleeps until the clock reaches that time.
  - A clock set forward loses no update.
    The update already scheduled goes out late, by at most the size of the jump, and the next one is back on schedule.
    This comes from reading the code and was not measured.

## 6wind_vrouter

The second publisher, modelled on the 6WIND vRouter of the IETF 127 hackathon.
Files: `yangpush_6wind.go` (subscriptions and encoders), `yangpush_6wind_alarms.go` (link alarms), `netconf_6wnos.go` (NETCONF dialect), `hardware*.go` (the [hardware model](hardware-model.md)).
Data: `go/nl6/resources/6wind_vrouter/` and `go/nl6/yangpush_6wind_data/`.
Fixtures: `go/nl6/testdata/yangpush/6wind/`, whose README says which messages are captured and which nl6 generated.

### Publisher description

Every per-type decision of the exporter lives in one `ypPublisher` value, picked by device type in `yangpush_publisher.go`.
It holds the subscriptions, the publisher id, the timestamp format, the first-segment shortfall, the interface page size and the three encoders of `contents`: `subscription-started`, `push-update` and `push-change-update`.
The 6WIND publisher has no `push-change-update` encoder.
`huawei_ne8000` keeps its constants there.
The 6WIND publisher has no page size and no shortfall.
The NETCONF dialect side is shared in `netconf_yangpush.go`: the RPC table, the filter parser, `get-schema` and the receiver-instances view.
A dialect supplies its hello, its `get` data and its module lookup.

### Sources

- Captures from `network-analytics/ietf-network-analytics-document-status`, directory `127/Hackathon/yangpush-publisher/6wind-6wnos/`: `get-yang-library.xml` (392 module entries for 205 distinct modules, content-id `0x3980436b`), `get-systems-capa.xml` (315 `on-change-supported` entries), `get-yp-subscription.xml` (12 subscriptions) and `yp-notifications.pcap` (60 packets, 27 notifications in 360 s).
- 168 module sources from the NetCalyx receiver cache in `127/Hackathon/mb-bns-test-result/netcalyx/netcalyx-yangpush-receiver/`.
- `iana-if-type@2014-05-08` from the public repository `YangModels/yang`, the RFC 7224 revision, under the IETF Trust Simplified BSD License.
  The IETF 125 archive is not used, because it lacks 49 of the library's 205 modules at the listed revision.
- The captures may be redistributed under the Apache License 2.0.
- `resources/6wind_vrouter/README.md` and the fixture README name the exact files.

### Wire behaviour copied from the device

- Envelope `ietf-yp-notification:envelope` with `event-time` and the observation `timestamp` in nanoseconds with `+00:00`.
- `message-publisher-id` is 0, as captured, on every device.
- UDP-notif header of 12 bytes unsegmented and 16 bytes segmented.
  Every segment, the first included, is 1436 bytes of UDP payload.
  The NE8000 first-segment shortfall is 0 here.
- `subscription-started` carries no `transport` leaf and the content-id as a decimal string (`964707179`).
  The on-change container carries `sync-on-start`.
- A `push-update` orders its members `id`, `datastore-contents`, publisher id, `timestamp`, `point-in-time`.
  `point-in-time` is `current-accounting` for every push-update, the sync included.
- The start burst is the six `subscription-started`, then the sync `push-update` of 100, 102 and 104 in id order.
  The periodic subscriptions fire every 60 s from the anchor `2025-01-01T00:00:30Z`, with offsets 101 +0 s, 106 +4 s and 103 +6 s, the first cycle of the capture.
- The hardware tree is the captured 102 payload.
  The captured device repeats the component name `network`, and the tree keeps it.

### Where nl6 goes beyond the captures

- Subscription 100 sends the leaf set of the one captured entry for all 11 interfaces.
- Subscription 101 reuses the NE8000 statistics shape, because the capture shows names only.
  `discontinuity-time` carries `Z` and every other 6WIND instant `+00:00`.
- The hardware tree has two sensors the capture does not show.
  See [the hardware model](hardware-model.md).
- One `link-alarm` per interface is derived from the interface state.
  The alarm resource path comes from a private table, `yangpush_6wind_data/interfaces.json`, because no general resource part carries a VRF.
  Raised means admin up and oper not up.
  A cleared alarm keeps severity `major`, as a captured one does.
  The history is the one latest `status-change`.
  The `ens224` alarm has no captured counterpart, and its VRF is assumed.
  The captured text "up when configured down" is unreachable, because oper is derived down when admin is down.
  The nine service alarms and the tracker of 106 are the captured data, unchanged.
- The NETCONF hello is nl6's own, because the capture holds none.
  It omits `ietf-netconf-monitoring` although `get-schema` is served.
- The subscription view of `get` omits `source-vrf`, the per-receiver counters, `<streams>` and the second receiver instance, and names the receiver `COLLECTOR`.
- Message ids start at 1 and count without the gaps of the capture.

### Decisions

- No `push-change-update`, because no capture shows one.
  A state change sends nothing.
- Subscriptions 105 (LLDP, invalid on the device) and 300 to 304 (not in the pcap) are not served.
- One socket per device, so one source port.
  The capture shows six.
- Drift of 103 is not modelled.
- The 36 library modules without a source answer `get-schema` with `invalid-value`.
- `iana-if-type` is the one embedded module that the cache does not hold.
  The real device's library lists it as implemented, and every interface `type` in subscription 100 is one of its identities.
  Without its source, yanglint 6.5.2 reports `Invalid identityref "iana-if-type:..." value - unable to map prefix to YANG schema` once per interface and still exits 0.
  `TestSixwindPayloadsValidateWithYanglint` validates every subscription's `datastore-contents` as data and fails on any `libyang err` line, so it fails when that source goes missing.
  Nothing imports the module and the `subscription-started` of 100 names only `ietf-interfaces`.
  A collector that loads only the named modules and their imports, as NetCalyx does for the NE8000, still cannot map the prefix.
- A `yang-push` scenario works as for the NE8000.
  The run-tag note tells receivers to isolate devices by source address, because the publisher id is 0.
  The window edge and the early-stop `T1` are still rounded to milliseconds, as for the NE8000, although 6WIND event-times carry nanoseconds.
- Flow export is not modelled and the type is in `flowIncapableTypes`.

### Interop

`make test-interop-yangpush` runs three `6wind_vrouter` devices next to the three NE8000 ones and passed with them on 2026-12-21.
NetCalyx recorded subscriptions 100, 101, 102, 103, 104 and 106 from every device, and each 102 record held all 134 components.
The Interop record section has the run.
The unit gate is `TestSixwindGolden`, which matches each message to its fixture by subscription id after normalising the instants and engine values.

## Interop gate

`make test-interop-yangpush` (Linux only) does the following.

1. Builds NetCalyx v0.4.0 from its release `.deb` (`examples/netcalyx/Dockerfile`, base and `.deb` pinned by digest) and starts it with Redpanda on the host network (`examples/netcalyx/compose.yml`).
2. Generates a throwaway ed25519 key.
   NetCalyx uses the private key and nl6 gets the public key through `-netconf-authorized-keys`.
3. Starts nl6 and creates three `huawei_ne8000` and three `6wind_vrouter` devices with a `yang_push` block.
   The collector address is `10.254.0.1:10000`, the host end of the nl6sim veth.
4. Waits 150 s, then asserts the following.
   - NetCalyx logged `YANG Library fetched from device` for each device.
   - NetCalyx's own counters, read through an OpenTelemetry Collector (OTLP gRPC in on 4317, Prometheus text out on 8889), show 0 for `netcalyx_yang_push_validation_dropped` (summed over its `reason` label), `netcalyx_yang_push_validation_yang_context_failed`, `netcalyx_yang_push_validation_yang_context_empty`, `netcalyx_collector_yang_push_caching_device_fetch_response_failed`, `netcalyx_udp_notif_decoder_malformed` and `netcalyx_udp_notif_reassembly_max_segments_exceeded`, and more than 0 for `netcalyx_collector_yang_push_caching_device_fetch_response_succeeded`, `netcalyx_yang_push_validation_yang_context_loaded` and `netcalyx_yang_push_validation_validated`.
   - The Kafka JSON topic holds messages for subscriptions 6, 8, 11 and 12 from each NE8000 device, and for 100, 101, 102, 103, 104 and 106 from each 6WIND device.
     The largest 6WIND subscription 102 record holds all 134 components.
     `validated` above 0 passes on the NE8000 devices alone, so it says nothing about 6WIND validation.
   - A subscription 8 Kafka record has a payload above 1436 bytes, which only reassembly can deliver.
     nl6's `segments_sent` above `messages_sent` and `send_failures` 0 (summed over collectors) are a secondary check.
   - An interface taken down through the REST API produces a subscription 11 message with `oper-status` `down` within 10 s.

The collector config is NetCalyx's `config_udpnotif_telemetry.yaml` with the Kafka JSON endpoint, `netconf.username: simadmin` and the generated key.
NetCalyx v0.4.0 renamed `telemetry.id` to `telemetry.service_name`, the log targets to `netcalyx_collector` and `netcalyx_yang_push`, and the metric prefix to `netcalyx.`.
The counter names are from NetCalyx v0.4.0 (`crates/yang-push/src/validation/stats.rs`, `crates/udp-notif-service/src/actor.rs`, `crates/collector/src/yang_push/`).
Unlike NetGauze v0.13.0, NetCalyx increments a real `validation.validated` counter, so the test no longer derives it from `sent` minus `skipped`.
Redpanda has a healthcheck and NetCalyx waits for it.

## Interop record

The two runs of 22 and 23 December used the current NE8000 subscription set (6, 8, 11 and 12) and the derived YANG library.
Every older run below used the earlier set: 8 statistics, 9 periodic interface and 10 on-change, with nl6's own YANG library.

Both runs below were on a throwaway Debian 13 guest (kernel 6.12.115, amd64, 8 cores, 16 GB; Docker 26.1.5, Go 1.27.5) against NetCalyx 0.4.0 from its release `.deb`.

`make test-interop-yangpush` failed for the NE8000 on 2026-12-22, with the captured library served unchanged, a state that was never released.
NetCalyx validated 45 of 45 messages and skipped none, all of them from the three 6WIND devices.
nl6 reported `messages_sent=90 segments_sent=636 send_failures=0`.
NetCalyx never logged `YANG Library fetched from device` for an NE8000, and inside the gate's 150 s it logged no error either.
A one-device run watched for ten minutes showed why.
Each fetch attempt took 3 to 4.5 minutes and ended with `network fetcher failed to fetch yang library from device` and an `invalid-value` RpcReply.
The cause is the reference walk in "Where nl6 goes beyond the captures": one module without a source aborts the whole fetch, and the full closure is 544 modules.
`TestVrpReferenceWalkStaysInsideSources` now catches this without a collector.

`make test-interop-yangpush` passed on 2026-12-23 with the derived library.
Result: `--- PASS: TestYangPushInterop (162.60s)`.
NetCalyx validated 96 of 96 messages and skipped none.
nl6 reported `messages_sent=96 segments_sent=642 send_failures=0` and 6 reassembled subscription 8 records.
NetCalyx logged `YANG Library fetched from device` 30 times, 12 of them for the three NE8000 devices, one per subscription and device.
The on-change check passed: a subscription 11 message with `oper-status` `down` arrived within 10 s.
The subscription 11 sync update, with its empty `description`, was not dropped.
It passed NetCalyx's validation as the gate configures it, although the embedded deviation module limits `description` to 1..242.
The only warnings were the known 6WIND ones: the canonical form of the subscription 106 target xpath, and the SSH close.
Not measured: the `get-schema` calls per device and the fetch time.

`make test-interop-yangpush` passed on 2026-12-21 on a Debian 13 guest (Proxmox, 8 vCPU, 16 GB; Docker 26.1.5, Compose 2.26.1, Go 1.27.5) against NetCalyx v0.4.0 and Redpanda v26.3.2, `main` at `d1155e41`.
It was the first run with three `huawei_ne8000` and three `6wind_vrouter` devices.
Result: `--- PASS: TestYangPushInterop (162.52s)`.
NetCalyx validated 81 of 81 messages and skipped none.
nl6 reported `messages_sent=84 segments_sent=675 send_failures=0`.

The late-collector run followed on the same host, by hand, with the same six devices:

- Devices first, with nothing listening on UDP 10000, for 150 s.
  nl6 counted 55 `send_failures`.
- NetCalyx started, for 150 s.
  It received only the periodic subscriptions: 8 and 9 from each NE8000, and 101, 103 and 106 from each 6WIND device.
  It found each subscription over NETCONF after a cache miss and validated all 30 records.
  It received no `subscription-started` and nothing for subscriptions 10, 100, 102 or 104.
- `POST /api/v1/yangpush/reset` with no body answered `devices_reset` 6 and `devices_deferred` 0.
  Within 20 s NetCalyx recorded 27 `subscription-started`, 3 per NE8000 and 6 per 6WIND device, and the sync push-updates.
  Subscription 10 arrived from all three NE8000 devices with `initial-state`.
  Subscriptions 100, 102 and 104 arrived from all three 6WIND devices, each 102 record with 134 components.
- `validation.validated` equalled `validation.received` at every reading: 30 before the reset, 84 after 20 s and 114 after 150 s.
  NetCalyx exported no `skipped` and no `dropped` series.
- NetCalyx held the records of a subscription it did not know yet for about 6 s, while it fetched the YANG library for it.
  It lost none.

`make test-interop-yangpush` passed on 2026-11-10 on an Ubuntu 26.04 guest (Proxmox, 8 vCPU, 16 GB; Docker 29.1.3, Compose 2.40.3, Go 1.27.3) against NetCalyx v0.4.0 and Redpanda v26.2.6, branch `netcalyx-referee` at `764acf1e`.
Result: `--- PASS: TestYangPushInterop (157.46s)`.
NetCalyx fetched the YANG library from all three devices (32 schemas each), built a context, validated 24 of 24 messages and skipped none.
Kafka held subscriptions 8, 9 and 10 for every device, 9 reassembled subscription 8 records, and the on-change `down` within 5 s.
nl6 reported `messages_sent=27 segments_sent=372 send_failures=0`.

The same day, three runs with `anydata_strict_validation: true` failed and produced two findings. Both apply to the captured NE8000 as much as to nl6:

- NetCalyx seeds the library load from subscription-started's `module-version` (only `ietf-interfaces`, as the NE sends it) plus transitive imports.
  `iana-if-type` is imported by nothing, so libyang never sees it and rejects `iana-if-type:ethernetCsmacd` in every subscription 9 and subscription 10 update. nl6 then served `iana-if-type@2017-01-19` as import-only, which the NE library listed and nl6 had missed; serving it, and even listing it as implemented, does not make NetCalyx load it.
- NetCalyx parses the whole payload with libyang `ANYDATA_STRICT`.
  Before the IETF 127 capture landed, subscription 10's RFC 8072 patch value `{"ietf-interfaces:interface":[...]}` failed with `Node "interface" not found in the "ietf-interfaces" module`.
  With the captured unprefixed value `{"interface":[...]}`, it fails with `Node "interface" not found in the "ietf-yang-push" module`.

The gate therefore runs with strict anydata validation off, which is what NetGauze v0.13.0 checked. A follow-up issue, running the interop gate with strict anydata validation on, holds the options.

The last NetGauze run, for comparison: `make test-interop-yangpush` passed on 2026-11-05 on an Ubuntu 26.04 VM (Docker 2.40 compose, Go 1.27.3) against NetGauze v0.13.0, Redpanda v25.3.1 and yanglint 3.13.6.
Result: `--- PASS: TestYangPushInterop (157.41s)`.
NetGauze fetched the YANG library from all three devices, built a YANG context from it and validated 27 of 30 messages with no invalid one.
It skipped validation for 3 messages, one per device: the subscription 10 sync push-update, which arrives before NetGauze has built the context.
Kafka held subscriptions 8, 9 and 10 for every device, 9 reassembled subscription 8 records, and the on-change `down` within 5 s.
nl6 reported `messages_sent=30 segments_sent=411 send_failures=0`.
`TestYangPushPayloadsValidateWithYanglint` passes with yanglint 3.13.6.

What the NetGauze runs taught, now built into the stack and test (kept for NetCalyx unless a run shows otherwise):

- The collector does not create its `cache_location`. The image creates `/tmp/netcalyx-udpnotif-cache`.
- The collector listens on `[::]`, so Kafka `export-address` and the metric `network_peer_address` read `::ffff:10.42.0.x`. The test strips the prefix.
- NetGauze v0.13.0 declared `validation.success`, `validation.messages.decode.success` and `validation.malformed` but never incremented them, so the test derived validated messages from `sent` minus `skipped`. NetCalyx v0.4.0 counts `validation.validated` and the test reads it directly.
- The collector puts the subscription target, which can hold `}`, in a metric label. The test does not parse labels.
- `rpk topic consume` on v25.3.1 has no `--timeout`. The test reads with `--offset :end`.
- libyang needs `<modules-state>` in the library file, because `module-set-id` is mandatory.
- The NE sends `module-version` keyed by `name`, which only `ietf-yang-push-revision@2025-08-29` defines.

## Not yet proven

- The netns `DialContextInNamespace` path is not covered by the interop run.
