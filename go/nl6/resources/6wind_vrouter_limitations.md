# 6WIND vRouter YANG-Push Limitations

The `6wind_vrouter` profile streams YANG-Push over UDP-notif when a device opts in with the `yang_push` block.
It serves NETCONF over SSH when you start nl6 with `-netconf-enable`.
It models what the IETF 127 hackathon capture of a 6WIND vRouter shows.
No product release is named.
This page says where the simulation ends.
See the [YANG-Push reference](../../../docs/reference/yang-push-udp-notif.md) for the wire behavior.

## Scope

The profile covers NETCONF and YANG-Push.
It does not model flow export, although the real device exports IPFIX.
SNMP answers the system group and `ifTable` and `ifXTable` only.
The interface engine takes its interfaces from those rows, so they exist for that reason and not as a feature.

## A state change sends nothing

No capture of a `push-change-update` exists, so nl6 sends none.
The on-change subscriptions 100, 102 and 104 send only their `subscription-started` and one sync `push-update` at start.
Taking an interface down pushes nothing.
A collector that needs the new state has to poll SNMP.

## Subscriptions served

Served: 100, 101, 102, 103, 104 and 106.
Subscription 105 (LLDP, invalid on the real device) and subscriptions 300 to 304 are left out.
The capture does not show 300 to 304.

## One socket, one publisher id

A device sends every subscription from one UDP socket and so one source port.
The capture shows six.
The `message-publisher-id` is 0 on every device, as captured.
A collector cannot tell devices apart by publisher id.
Isolate them by source address.
The message ids start at 1 and count without the gaps the capture shows.

## Hardware tree

Subscription 102 sends 134 components.
132 are the captured ones, with the captured order and bytes: 128 `cpu`, three `port` and one `storage-drive`.
Two are nl6's own and the capture does not show them: the sensors `cpu-temperature` and `cpu-usage`.
Subscription 103 was empty in the capture, so the sensor leaf shapes are nl6's own.
The value of `cpu-temperature` follows the device temperature curve.
The value of `cpu-usage` follows the CPU curve.
The port `ens224` reports `oper-state` `enabled` while its interface is up and `disabled` otherwise.
Every other component is static.
Subscription 103 pushes the two sensors every 60 s and does not drift by about 2 s a minute, as the capture does.

### Hint: two ports named `network`

The hardware tree holds two `port` components that are both named `network`.
The real device sends them that way, and nl6 keeps them as captured.
`name` is the list key of `ietf-hardware`, and RFC 7950 section 7.8.2 requires unique keys, so the data is invalid.
libyang accepts it.
Under data validation it warns `Duplicate instance of "component"`.
A collector that keys components by name sees one overwrite the other.
A strict validator may refuse the whole push.

## Interfaces

The device has 11 interfaces: `lo0`, `Loopback-A9`, `Loppback-A9` (the misspelling is as captured), `ens160`, `ens192`, `ens224`, `vlan-582` to `vlan-585` and `vlan-589`.
Every name comes from the capture.
The ifIndex order, speeds and MAC addresses are nl6's own.
The `ens224` interface appears in the capture only as a hardware port.
Its VRF `main` is assumed.

The capture shows one entry, `Loopback-A9-main`, which suggests the device appends the VRF to the name.
nl6 does not model that.
It sends the plain interface name.

Subscription 100 sends the leaves of the captured entry for all 11 interfaces: `name`, `type`, `enabled`, `oper-status`, `if-index` and `phys-address`.

Subscription 101 sends the `statistics` container of every interface.
The capture shows names only, so the statistics reuse the shape the NE8000 sends.
The `discontinuity-time` leaf is written with `Z` and every other 6WIND instant with `+00:00`.

### Hint: interface types need a module that nothing imports

Every interface in subscription 100 carries `type` as an `iana-if-type` identity, such as `iana-if-type:ethernetCsmacd`.
The YANG library lists `iana-if-type@2014-05-08` as implemented, as the real device's library does.
`get-schema` serves it.
Its source is the public IANA module of RFC 7224, because the NetCalyx receiver did not fetch it from the real device.
No other module imports it, and the `subscription-started` of subscription 100 names only `ietf-interfaces`.
A collector that loads only the named modules and their imports does not load it, and then cannot map the `iana-if-type` prefix.
A collector that loads the whole library can.

## Alarms

Subscription 104 sends 20 alarms.
The nine `vrouter-alarm:service-alarm` entries are static captured data.
One `vrouter-alarm:link-alarm` per interface is derived from the interface state, 11 in all.
The `ens224` alarm has no captured counterpart.
A link alarm is raised while the interface is configured up and is not up.
Otherwise it is cleared, and it keeps severity `major`, as a captured cleared alarm does.
Each alarm carries one `status-change` entry, the latest.
`last-raised`, `last-changed` and that entry all carry the instant of the interface's last state change.
So a cleared link alarm reports the instant it cleared as `last-raised`.
A captured cleared alarm keeps the earlier instant it was raised and lists both changes.
nl6 keeps one instant per interface, so the time an alarm stayed raised cannot be read from a cleared link alarm.

A raised alarm reads "The <name> <kind> is down when configured up in <location>."
The captured text "up when configured down" cannot occur, because the state engine derives oper down when admin is down.
An interface configured down reads "down as configured".

`number-of-alarms` and `last-changed` of the list are computed over all 20 alarms.

## Subscription 106 is static

The tracker `daisy-ce` is the captured one.
It reports loss 100 and RTT 0 in every push.
nl6 has no RTT engine.

## NETCONF

The dialect serves `get`, `get-schema`, `close-session` and `kill-session` over SSH.
Every other RPC, such as `establish-subscription` or `edit-config`, gets `operation-not-supported`.
An XPath filter on `get` gets the same refusal.
NETCONF sends no notifications, because the subscriptions stream over UDP-notif.
A collector cannot create, change or delete subscriptions.

The capture holds no hello.
The hello lists base 1.0, base 1.1 and `yang-library:1.1` with the captured content-id.
That set is nl6's own.
It omits `ietf-netconf-monitoring`, although `get-schema` is served.

The YANG library and the system capabilities are the captured replies, served unchanged.
The library has 392 module entries for 205 distinct modules.
nl6 holds the source of 169 of those modules.
168 are the ones a NetCalyx receiver fetched from the real device, and one is the public `iana-if-type`.
`get-schema` answers the other 36 with `invalid-value`.

The `get` view of the subscriptions differs from the capture.
It omits `source-vrf`, the per-receiver event counters, `<streams>` and the second receiver instance.
It names the receiver `COLLECTOR`.

## Fidelity, scenarios and an unreachable collector

`-fidelity` mutes all six subscriptions.
The `subscription-started` notifications wait for the first unmuted activity.
A load-test scenario with protocol `yang-push` gates the device's own schedule, as on the NE8000.
The scenario rate is ignored.
The run-tag note tells a receiver to isolate devices by source address, because every device sends publisher id 0.

A collector that is down is not an error.
The socket is connected, so the device sees ICMP port-unreachable and counts `send_failures`.
