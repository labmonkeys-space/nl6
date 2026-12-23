# YANG-Push fixtures for huawei_ne8000

`subscription-started-8`, `subscription-started-6`, `push-update-8` and `push-update-6` derive from the NMOP hackathon capture of a Huawei VRP device.
Source: `network-analytics/ietf-network-analytics-document-status`, `125/Hackathon/yangpush-publisher/huawei-vrp-ip/yp-notifications/`.
`subscription-started-6` and `push-update-6` keep that shape and carry the ID 6 of the periodic interface subscription in the IETF 127 packet capture.

The capture repository has no licence.
The fixtures derived from it may be redistributed under the Apache License 2.0.

Anonymisation:
- The JSON is compact, with the capture key order kept.
- The hostname is `ne8000-sim-1`.
- Each push-update is trimmed to two interfaces, renamed `GigabitEthernet0/1/0` and `GigabitEthernet0/1/1`.
- Subscription 6 uses synthetic `description`, `last-change`, `phys-address`, if-index and speed values.
  The addresses come from the documentation range 00:00:5E:00:53:00/24.
- The event time and observation time are fixed test values.
- `yang-library-content-id` holds `157030466`, nl6's own content-id for the library it serves, not the router's.
- The `sequence-number` values are fixed test inputs of the encoder.
  A running device counts all its messages with one counter from 1, as the IETF 127 capture does.

`subscription-started-11`, `push-update-11` and `push-change-update-11` derive from the IETF 127 capture of a Huawei VRP router.
Source: the same repository, `127/Hackathon/mb-alive-test-result/netcalyx/netcalyx-yangpush-receiver/`, files `yp-s11-subscription-started.json`, `yp-s11-push-update.json` and `yp-s11-push-change-update.json`.
The same anonymisation applies, and the subscription ID is the captured 11.
`push-update-11` is the sync update with two whole interface entries.
`push-change-update-11` is one merge edit for one interface.
Its `higher-layer-if` leaf-list is dropped, and its `phys-address` is upper case as captured.
The second entry of `push-update-11` has an empty `description`, as 82 of the 86 captured entries do.

`subscription-started-12` and `push-update-12` are the encoder output for subscription 12, which differs from subscription 6 in its ID only.

`push-update-6-layers`, `push-update-11-layers` and `push-change-update-11-layers` are encoder output for a port `100GE0/1/2` with one subinterface `100GE0/1/2.23`.
The port carries `higher-layer-if` and the subinterface `lower-layer-if`.
The leaf-lists sit where the captures put them: after `speed` in a periodic push-update, and between `phys-address` and `speed` in the on-change sync and change updates.
`push-change-update-11-layers` holds two edits, one for the port and one for the subinterface.

`segments-8.hex` holds the segment headers and lengths of `8-yp-subscripton.pcap`.
The captured publisher id is replaced with the documentation address 192.0.2.13 (0xC000020D).
Segment numbers, flags and lengths are unchanged.
The message ID is 1, one digit long, so the first segment is 1427 bytes.
That size belongs to a one-digit ID.
The shortfall is 10 minus the number of digits of the ID, so a longer ID gets a longer first segment.

The JSON fixtures use publisher id 3221225997 (192.0.2.13, 0xC000020D) instead of the captured value.
