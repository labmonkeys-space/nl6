---
sidebar_label: "LLDP topology"
description: "Define links between simulated devices and serve them as an LLDP-MIB neighbor table that an NMS link-discovery daemon can map."
---

# LLDP topology

nl6 can model **inter-device links** and expose them as a standards-compliant LLDP-MIB (IEEE 802.1AB, OID root `1.0.8802.1.1.2`) neighbor table on every participating device, plus a transparent `ifAlias` link label.
The intended consumer is an NMS's LLDP link-discovery daemon: point it at the simulator and it builds a topology map of the fleet.

## Quick example of a fleet with a topology

### One command: 4 devices, 2 point-to-point links

The simplest fleet: four auto-start devices wired into two point-to-point pairs on `ifIndex 1`.
(Auto-start devices use the default `asr9k` profile; `ifIndex 1` is its management port, which is fine for a link.)
Create `pairs.json`:

```json
{
  "links": [
    { "a": {"ip": "10.0.0.1", "ifindex": 1}, "b": {"ip": "10.0.0.2", "ifindex": 1} },
    { "a": {"ip": "10.0.0.3", "ifindex": 1}, "b": {"ip": "10.0.0.4", "ifindex": 1} }
  ]
}
```

```bash
sudo ./nl6 -auto-start-ip 10.0.0.1 -auto-count 4 -topology-config pairs.json
```

The graph loads at startup; the four devices come up in the background and the links resolve lazily.
Verify:

```bash
snmpwalk -v2c -c public 10.0.0.1 1.0.8802.1.1.2          # local + neighbor (10.0.0.2)
snmpget  -v2c -c public 10.0.0.1 1.3.6.1.2.1.1.5.0       # this device's (random) sysName
snmpget  -v2c -c public 10.0.0.1 1.3.6.1.2.1.31.1.1.1.18.1  # ifAlias = to_<peer-sysName>_<peer-port>
curl -s http://localhost:8080/api/v1/topology/status | jq # {subsystem_active:true, configured_links:2, active_links:2}
```

### A 5-stage Clos fabric over REST

A realistic example is the minimal 5-stage Clos from [containerlab's `min-5clos`](https://containerlab.dev/lab-examples/min-5clos/).
It has two superspines, two pods of two spines + two leaves each, and a client on a leaf in each pod.
Twelve devices, eighteen links, with a sensible device type per tier:

| Tier | Device type | Nodes | IPs | Ports used |
|------|-------------|-------|-----|------------|
| Superspine | `cisco_crs_x` (144-port core) | 2 | `10.0.0.1` to `10.0.0.2` | 1 to 4 (to the 4 spines) |
| Spine | `arista_7280r3` | 4 | `10.0.1.1` to `10.0.1.4` | 1 to 2 up (superspines), 3 to 4 down (leaves) |
| Leaf | `cisco_catalyst_9500` | 4 | `10.0.2.1` to `10.0.2.4` | 1 to 2 up (spines); 3 to a client on leaf1 / leaf3 |
| Client | `linux_server` | 2 | `10.0.3.1` to `10.0.3.2` | 1 (to its leaf) |

```
          superspine1 (10.0.0.1)        superspine2 (10.0.0.2)
            /     |       |    \           /    |      |     \
       spine1  spine2  spine3  spine4  ...full mesh superspine↔spine...
        (10.0.1.1) (.2)   (.3)   (.4)
        /  \      /  \     |  \     |  \
     leaf1 leaf2 ...      leaf3 leaf4
    (10.0.2.1)(.2)      (10.0.2.3)(.4)
       |                    |
     client1 (10.0.3.1)   client2 (10.0.3.2)
```

Boot the server and create the four tiers:

```bash
sudo ./nl6        # subsystems are always-on; no topology flag needed

curl -X POST http://localhost:8080/api/v1/devices -H 'Content-Type: application/json' \
  -d '{"start_ip":"10.0.0.1","device_count":2,"netmask":"16","resource_file":"cisco_crs_x.json"}'        # superspines
curl -X POST http://localhost:8080/api/v1/devices -H 'Content-Type: application/json' \
  -d '{"start_ip":"10.0.1.1","device_count":4,"netmask":"16","resource_file":"arista_7280r3.json"}'      # spines
curl -X POST http://localhost:8080/api/v1/devices -H 'Content-Type: application/json' \
  -d '{"start_ip":"10.0.2.1","device_count":4,"netmask":"16","resource_file":"cisco_catalyst_9500.json"}' # leaves
curl -X POST http://localhost:8080/api/v1/devices -H 'Content-Type: application/json' \
  -d '{"start_ip":"10.0.3.1","device_count":2,"netmask":"16","resource_file":"linux_server.json"}'        # clients
```

Wire the fabric.
Save it as `clos.json` and POST it:

```json
{ "links": [
  { "a": {"ip":"10.0.0.1","ifindex":1}, "b": {"ip":"10.0.1.1","ifindex":1} },
  { "a": {"ip":"10.0.0.1","ifindex":2}, "b": {"ip":"10.0.1.2","ifindex":1} },
  { "a": {"ip":"10.0.0.1","ifindex":3}, "b": {"ip":"10.0.1.3","ifindex":1} },
  { "a": {"ip":"10.0.0.1","ifindex":4}, "b": {"ip":"10.0.1.4","ifindex":1} },
  { "a": {"ip":"10.0.0.2","ifindex":1}, "b": {"ip":"10.0.1.1","ifindex":2} },
  { "a": {"ip":"10.0.0.2","ifindex":2}, "b": {"ip":"10.0.1.2","ifindex":2} },
  { "a": {"ip":"10.0.0.2","ifindex":3}, "b": {"ip":"10.0.1.3","ifindex":2} },
  { "a": {"ip":"10.0.0.2","ifindex":4}, "b": {"ip":"10.0.1.4","ifindex":2} },
  { "a": {"ip":"10.0.1.1","ifindex":3}, "b": {"ip":"10.0.2.1","ifindex":1} },
  { "a": {"ip":"10.0.1.1","ifindex":4}, "b": {"ip":"10.0.2.2","ifindex":1} },
  { "a": {"ip":"10.0.1.2","ifindex":3}, "b": {"ip":"10.0.2.1","ifindex":2} },
  { "a": {"ip":"10.0.1.2","ifindex":4}, "b": {"ip":"10.0.2.2","ifindex":2} },
  { "a": {"ip":"10.0.1.3","ifindex":3}, "b": {"ip":"10.0.2.3","ifindex":1} },
  { "a": {"ip":"10.0.1.3","ifindex":4}, "b": {"ip":"10.0.2.4","ifindex":1} },
  { "a": {"ip":"10.0.1.4","ifindex":3}, "b": {"ip":"10.0.2.3","ifindex":2} },
  { "a": {"ip":"10.0.1.4","ifindex":4}, "b": {"ip":"10.0.2.4","ifindex":2} },
  { "a": {"ip":"10.0.2.1","ifindex":3}, "b": {"ip":"10.0.3.1","ifindex":1} },
  { "a": {"ip":"10.0.2.3","ifindex":3}, "b": {"ip":"10.0.3.2","ifindex":1} }
] }
```

```bash
curl -X POST http://localhost:8080/api/v1/topology \
  -H 'Content-Type: application/json' --data @clos.json
```

Now each tier shows its fabric neighbors.
A spine (`10.0.1.1`) has **4** neighbors, two superspines (ports 1 to 2) and two leaves (ports 3 to 4).
A leaf (`10.0.2.1`) has **3**, two spines and its client:

```bash
snmpwalk -v2c -c public 10.0.1.1 1.0.8802.1.1.2.1.4      # spine: 4 lldpRem rows
snmpwalk -v2c -c public 10.0.2.1 1.0.8802.1.1.2.1.4      # leaf:  3 lldpRem rows
curl -s http://localhost:8080/api/v1/topology/status | jq # configured_links:18, active_links:18
```

Each device's `sysName` is drawn at creation, unless the create request gives one.
A drawn name is lower case and ends with the type slug, such as `spine-router-07-cisco-catalyst-9500`.
The `ifAlias` labels (`to_<peer-sysName>_<peer-port>`) and the `lldpRemSysName` values therefore name the far end of every fabric link.
Read a device's own name with `snmpget … 1.3.6.1.2.1.1.5.0`.

### Watch a link go down

Take one end of the spine1↔leaf1 link down and its neighbor rows disappear on **both** sides, while the `ifAlias` (configured intent) stays:

```bash
# leaf1 (10.0.2.1) port 1 faces spine1 (10.0.1.1) port 3
curl -X POST http://localhost:8080/api/v1/devices/10.0.2.1/interfaces/1/oper-status \
  -H 'Content-Type: application/json' -d '{"status":"DOWN"}'

curl -s http://localhost:8080/api/v1/topology/status | jq '.active_links'   # now 17
snmpwalk -v2c -c public 10.0.1.1 1.0.8802.1.1.2.1.4 | wc -l                  # spine1: one fewer neighbor
snmpget  -v2c -c public 10.0.2.1 1.3.6.1.2.1.31.1.1.1.18.1                   # leaf1 ifAlias unchanged
```

**Walk anchor.** LLDP lives at `1.0.8802.*`, which sorts *before* the mib-2 tree.
A walk rooted at `1.3.6.1` never reaches it.
Anchor at `1.0.8802` (and point your NMS's LLDP discovery at the LLDP root).

## Model

A link is a single **undirected** edge between two endpoints, each an `(deviceIP, ifIndex)` pair.
The graph is simulator-wide and owned by the manager.
It is the single source of truth, and each device derives its own LLDP local-system data, local-port table, and remote (neighbor) table from the edges touching it.

- **One link per local port** (point-to-point). A second link on a port that is already used is rejected.
- **Lazy resolution.** A link is validated *syntactically* at add time (no self-loop, no duplicate, one link per port). Device existence and ifIndex ownership are resolved later, when SNMP is served. So a link may reference a device that hasn't been created yet (e.g. an auto-start batch still spinning up). The edge stays inert until both ends resolve.
- **Edges are pruned** automatically when a referenced device is deleted.

## Configuration

### Startup file

```bash
sudo ./nl6 -topology-config links.json
```

```json
{
  "links": [
    { "a": {"ip": "10.0.0.1", "ifindex": 1}, "b": {"ip": "10.0.0.2", "ifindex": 2} },
    { "a": {"ip": "10.0.0.2", "ifindex": 3}, "b": {"ip": "10.0.0.3", "ifindex": 1} }
  ]
}
```

Syntactic validation failures are fatal at startup.
Unknown JSON fields are rejected.

### Runtime REST

| Method & path | Body | Result |
|---|---|---|
| `POST /api/v1/topology` | `{"links":[{"a":{...},"b":{...}}]}` | `201`; all-or-nothing (a rejected link rolls back the batch) |
| `GET /api/v1/topology` | none | `200` `{"links":[…]}` |
| `DELETE /api/v1/topology` | `{"a":{...},"b":{...}}` | `204`, or `404` if the link is absent |
| `GET /api/v1/topology/status` | none | `200` `{"subsystem_active", "configured_links", "active_links", "link_propagation"}` |
| `GET /api/v1/topology/graph` | none | `200` `{"nodes":[…], "edges":[…]}`, viz-ready, with live per-link state |

`active_links` counts links whose both endpoints are resolvable and operationally up.
Those are the links currently producing a neighbor row.
The difference between `configured_links` and `active_links` is your down-link count.
`link_propagation` is `true` when the simulator started with `-topology-link-propagation` (see [Link propagation](#link-propagation)), so a benchmark or interop report can state the setting from an API read and attribute the far end's `linkDown` traps and syslog messages to it rather than to the system under test.

### Graph endpoint

`GET /api/v1/topology/graph` returns the topology as a single viz-ready object.
It joins the link graph with device identity and live per-link state, so a client renders from one fetch:

```jsonc
{
  "nodes": [
    { "ip": "10.0.0.1", "sysName": "core1", "type": "Cisco CRS-X", "degree": 4 },
    { "ip": "10.0.0.9", "degree": 1, "missing": true }   // dangling endpoint, no live device
  ],
  "edges": [
    { "a": {"ip":"10.0.0.1","ifindex":1,"ifName":"Hu0/1"},
      "b": {"ip":"10.0.0.2","ifindex":2,"ifName":"Eth1"},
      "active": true },
    { "a": {…}, "b": {…}, "active": false, "downEnd": "b" }   // downEnd: "a" | "b" | "both"
  ]
}
```

The graph is **edge-driven**.
Nodes are the distinct endpoints of configured links (a link-less device does not appear); a link endpoint with no live device is flagged `missing: true`.
`active` uses the same liveness rule as `/topology/status`; `downEnd` is omitted when the edge is active.
`downEnd` names the end or ends that are not up.
With [link propagation](#link-propagation), an end held down only because its partner is silent is not named: one shut port reads `"a"`, and `"both"` means two independent faults.
This is the data source for the web-console visualization, and is handy on its own for reconciling a deployed topology against intent (`missing` nodes + inactive edges surface dangling links automatically).

## What is served

Per device with at least one configured link:

| OID | Value |
|---|---|
| `lldpLocChassisIdSubtype.0` (`…1.3.1.0`) | `4` (macAddress) |
| `lldpLocChassisId.0` (`…1.3.2.0`) | 6-byte MAC `02:42:<ipv4>` |
| `lldpLocSysName.0` (`…1.3.3.0`) | device `sysName` |
| `lldpLocSysDesc.0` (`…1.3.4.0`) | device `sysDescr` |
| `lldpLocPortTable` (`…1.3.7.1.{2,3,4}.<ifIndex>`) | port id subtype `5`, `lldpLocPortId`/`Desc` = `ifDescr` |
| `lldpRemTable` (`…1.4.1.1.{4..10}.0.<localPort>.1`) | the peer's chassis id, port id, sysName, sysDesc |
| `ifAlias` (`1.3.6.1.2.1.31.1.1.1.18.<ifIndex>`) | `to_<peerSysName>_<peerIfDescr>`, at most 64 octets |

The neighbor row index is `{lldpRemTimeMark=0, lldpRemLocalPortNum=ifIndex, lldpRemIndex=1}`.

**Stitching.** `lldpRemChassisId`/`lldpRemPortId` on one device are derived from the peer's own canonical sources (the `02:42:<ipv4>` chassis MAC and the peer's `ifDescr`).
These are identical to what the peer advertises in its local data, so Enlinkd matches the two half-links.

## Liveness vs. intent

- **`lldpRemTable` rows are oper-status-aware.** A neighbor row is served only while both endpoints are operationally up. Take either port down (flap scenario, or `POST .../oper-status DOWN`) and the row disappears on both sides; bring it back up and the row returns. A device type with no interface-state engine is treated as up. Because the two ends live on different devices, the both-sides property is eventually-consistent.
- **`ifAlias` reflects configured intent** and is present regardless of oper-status. So `ifXTable` shows what *should* be connected and the LLDP table shows what is *actually up*. Diff the two to find down links.

An `ifAlias` is emitted only for a link whose peer is resolvable; an unresolvable peer yields no label (never a malformed `to__`), leaving any static `ifAlias` in place.

**The label is at most 64 octets**, the `DisplayString (SIZE(0..64))` limit IF-MIB sets for `ifAlias`.
A longer label keeps the peer port whole and loses the end of the peer name.
A peer named `secondary-nyc-firewall-cisco-catalyst-9500` on port `TwentyFiveGigE1/0/10` is served as `to_secondary-nyc-firewall-cisco-catalyst-95_TwentyFiveGigE1/0/10`.
The whole name is in `lldpRemSysName`, which allows 255 octets.
A peer port name of 60 octets or more leaves no room for the peer name, so that port gets no label and any static `ifAlias` stays in place.
No shipped profile has a port name that long.

## Link propagation

By default a link goes down on the end you take down and nowhere else: the neighbor rows disappear on both sides, but the far end keeps `ifOperStatus` `up(1)` and raises nothing.
Start the simulator with `-topology-link-propagation` and the far end loses link too, as the far end of a pulled cable or a shut port does on point-to-point Ethernet.

What propagates is what the near end **transmits**: admin `up` and its own link `up`.
Any other state (admin `down` or `testing`, a link that is `down`, `testing`, `dormant` or anything but `up`) does not transmit.
Shut the port, `POST .../oper-status DOWN`, or let the flap scheduler down it, and the far end goes `down(2)` with its own `ifLastChange`, `linkDown` trap and syslog message, gNMI ON_CHANGE update, NETCONF and YANG-Push notification where enabled, and counter hold.
Bring the near end back and the far end comes back with the matching `linkUp`.

The far end's fault is a **separate cause**, not a copy of the near end's link:

- **Faults compose.** A fault on each end keeps the link down until both clear. Each end's flap schedule, REST POST and auto-revert keep owning that end's own link.
- **It is masked like the link.** On a far end that is itself shut, the cause is stored and fires nothing; `no shutdown` then leaves the port down while its partner is silent.
- **It never comes back.** A port held down by its partner still transmits, so nothing propagates back to the end that caused it.
- **The REST body says so.** Every `POST .../oper-status` or `admin-status` on a held port answers `"peer_down": true`. An `oper-status` POST that leaves the link `UP` also answers `"masked": true` and `"masked_by": "peer"`: that link is not what collectors see until the partner transmits. A port that is shut as well answers `"masked_by": "admin"`, because the engine applies admin before the peer (see [`masked_by`](interface-state.md#rest-control-plane)).

The graph follows its lifecycle. Adding a link whose near end is already down holds the far end down at once, and so does creating a device a configured link was waiting for. Removing a link, or deleting the device on one end, releases the survivor.
A link end that names a device that does not exist yet, or an `ifIndex` its device does not have, holds nothing and takes nothing; a device type with no interface-state engine counts as transmitting.

**Link physical ports; units follow through their parent.** LLDP and CDP run on the physical port, untagged, so a dot1q subinterface has no neighbour of its own and a collector's topology shows the physical pair and nothing between the units.
nl6 models the same: a link joins two physical ports, and when one goes down its partner is held and every subinterface on both sides reads `lowerLayerDown(7)` through `ifStackTable`, as on a cable pulled between two routers.
A VLAN carried across a switch cloud is the other real case, and there a parent shutdown changes nothing on the far router until a routing protocol notices; no propagation is the correct model.
A link whose end is a subinterface matches neither case. It is accepted, works on the unit's own admin and link, and logs one warning per end at resync; the unit's parent outage does not travel through it.

**At startup.** With `-topology-config`, a device's links take effect when the later of the two devices is published, as if both boxes had booted together.
An end whose partner does not transmit at that moment (a port seeded `down` by its resource file or by `-if-scenario`) goes `down(2)` and its subinterfaces read `lowerLayerDown(7)`, with no `linkDown` trap, syslog message or ON_CHANGE update, held counters, and `ifLastChange` kept on every one of them.
On the newly published device that means `down(2)` from the first poll with `ifLastChange` at boot.
On a partner that already existed, polls before the publication read `up(1)` and `ifLastChange` stays wherever it was.
The first later change on either end is a normal transition.

**Volume.** `-if-flap-global-cap` bounds scheduler fires, not transitions. With propagation one fire on a linked port moves both ends, so a linked port counts twice against what the cap admits, and a linked fleet can see up to twice the link traps and syslog messages it saw without the flag.
A propagated transition takes no `-if-flap-global-cap` token of its own, because waiting on the cap would pull the two ends apart in time; and, like every state-change trap, its link trap bypasses `-trap-global-cap`.

## Walking it

LLDP lives at `1.0.8802.1.1.2`, which sorts **before** the standard mib-2 tree.
A walk anchored at `1.3.6.1` will never reach it.
Anchor at the LLDP root:

```bash
snmpwalk -v2c -c public 10.0.0.1 1.0.8802.1.1.2
snmpget  -v2c -c public 10.0.0.1 1.3.6.1.2.1.31.1.1.1.18.1   # ifAlias link label
```

## Visualization (web console)

When a topology is deployed, the web console (`http://<host>:8080/`) shows an **Inter-device topology** panel.
It is gated on `configured_links > 0`, so no topology means no panel.
It renders `GET /api/v1/topology/graph` with a locally-vendored sigma.js + graphology stack (no CDN; works in the `nl6sim` namespace / airgapped).

- **Live liveness.** Edges are **green** when up, **red** when down; nodes are labeled by `sysName` (type + degree on hover), and dangling endpoints render grey. The view refreshes on the console's poll cadence. It **recolors in place** on a state change and only re-runs the layout when the graph *structure* changes, so nodes don't jump every tick.
- **Two layouts.** *Tiered* (the default) places devices in horizontal fabric bands ranked by device model, so a Clos fabric reads top-down; *Force* is a deterministic, seeded Fruchterman-Reingold layout. A Force/Tiered toggle in the topology panel switches between them.
- **Click-to-flap.** Click an edge to toggle the link (down one end; click again to restore). The edge thickens on hover so it's an easy target. Click a node to **fail the device** (downs all its links) after a confirm dialog. Both reuse `POST .../oper-status`; the canvas refreshes immediately after. With link propagation the far end goes down too, and the restore click brings both back.
- **Scale guard.** Above 500 nodes / 2000 links the panel shows a summary (device/link/active counts) with a *render anyway* control instead of drawing the graph.

## Out of scope

Capability bitmaps (`lldpRemSysCapSupported`/`Enabled`), `lldpStatistics` / `lldpConfiguration`, gNMI/openconfig-lldp, multi-neighbor (shared-segment) ports, and operator-supplied custom alias text.
The visualization is poll-driven (no SSE push) and does not persist layout positions.
