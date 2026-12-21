---
sidebar_label: "Resource files"
description: "The JSON layout of a device-type profile, how nl6 loads and merges its SNMP, SSH, REST, optical and hardware sections, and how to reload one."
---

# Resource files

A device type ships as a directory under `go/nl6/resources/<slug>/` holding one or more JSON files, or as a legacy single file `go/nl6/resources/<slug>.json`.
The directory wins when both exist.
`resources.go` loads and caches a device type the first time a device of that type is created (the startup default, `asr9k`, at startup), merging the `snmp`, `ssh`, and (optionally) `api`, `optical` and `hardware` sections of every `*.json` file in its directory.
The JSON files live in 32 device-type directories, plus 3 shared catalogs under `_common/`.

**Editing a profile on a running simulator.** A cached profile is not re-read on its own.
`POST /api/v1/resources/reload` evicts the cache so the next device creation reads the file as it is now; devices already created keep the set they were built from until they are recreated.
Trap and syslog catalogs (`traps.json`, `syslog.json`) are not covered and still need a restart.
See [Web API → Reload device profiles](web-api.md#reload-device-profiles).

OIDs in the `snmp` section may be written with or without a leading dot.
The loader normalises them to the net-snmp convention (`.1.3.6.1…`) at startup.
An arc written with a leading zero is read as its number: `.1.3.6.1.2.1.31.1.1.1.18.03` is `ifAlias.3`.
An OID listed in more than one entry, in one file or across the files of a profile, is served once.
A GET and a walk serve the same one of those entries, and which one is not specified, so give each OID a single entry.

## JSON schema

Each file is a JSON object with up to five top-level keys: `snmp`, `ssh`, `api`, `optical` and `hardware`.
The example shows the first three:

```json
{
  "snmp": [
    {
      "oid": ".1.3.6.1.2.1.1.1.0",
      "response": "Cisco IOS Software, Router Version 15.1"
    }
  ],
  "ssh": [
    {
      "command": "show version",
      "response": "Cisco IOS Software, Router Version 15.1\nDevice Simulator v1.0"
    }
  ],
  "api": [
    {
      "method": "GET",
      "path": "/api/v1/system",
      "response": "{\"name\": \"device-01\", \"status\": \"healthy\"}"
    }
  ]
}
```

An `api` entry has `method`, `path`, `response` and an optional `request` (an example body for a POST/PUT entry; documentation only, nothing reads it when serving).
There is no `status` field.

The `api` section is optional and used primarily for storage device simulation.
See [Device types → Storage systems](device-types.md#storage-systems).

The `optical` section is the OCH inventory of an optical transport type.
Each entry has `name`, `line_port`, `frequency_mhz`, `operational_mode` and `target_output_power_dbm`.
Only `ciena_waveserver5` ships one, in `ciena_waveserver5_optical.json`.
See [Optical telemetry](optical-telemetry.md).

The `hardware` section is the component inventory of a device type, in `ietf-hardware` (RFC 8348) terms.
Each entry is one component, and its keys are the YANG leaf names: `name`, `class` (an `iana-hardware:` identity such as `iana-hardware:port`), and the optional `physical-index`, `description`, `hardware-rev`, `software-rev`, `serial-num`, `model-name`, `state` (`oper-state`, `usage-state`) and `sensor-data` (`value-type`, `value-scale`, `value-precision`, `units-display`).
A component captured from a real device pastes in unchanged.
Two nl6 keys bind a leaf to an engine and never appear on the wire:

- `nl6-oper-state-ifindex` binds `state/oper-state` to an interface: `enabled` while its oper status is up, `disabled` otherwise.
- `sensor-data/nl6-metric` binds the sensor value to the device's metrics curve: `temperature` or `cpu`.

Every other leaf is static.
The load fails on an empty `name`, a `class` outside `iana-hardware` or without its prefix, an `nl6-oper-state-ifindex` the device type has no interface for, a `sensor-data` without `value-type` or without `nl6-metric`, an unknown `nl6-metric`, and a bound component whose `name` appears more than once.
An unbound repeated `name` loads and is logged once.
Only `6wind_vrouter` ships one, in `6wind_vrouter_hardware.json`, and YANG-Push subscriptions 102 and 103 serve it.

### Junos CLI outputs agree with each other

On a Junos profile, `show configuration`, `show interfaces terse` and `show route instance detail` describe one device, and a corpus test keeps them that way.
Every unit one of them lists is configured, a port carrying a unit above 0 is VLAN-tagged with a `vlan-id` on each unit above 0 (the shipped profiles give unit 0 `vlan-id 1` as well), and every VRF in the detail output is a `routing-instances` stanza with the same interface, route distinguisher, import and export policies and `router-id`.
The VRF units are configured `family inet;` with no address.
An address would belong in `ipAddrTable` as well, and the shipped profiles serve one row there per unit the CLI addresses, so the VRFs' Router IDs are explicit `router-id` statements rather than interface addresses.
Only the MX10004's `show interfaces terse` is generated from its chassis model; `show configuration` is hand-written on all three and the test, not a generator, holds them together.

## Directory layout

Each device type directory is split by concern so the files stay small and reviewable.
The loader is directory-based: any `*.json` file inside is merged, so split files however you like.
A single `<slug>.json` beside the directories is still accepted and goes through the same load rules.

The shipped `asr9k` directory:

```
go/nl6/resources/asr9k/
├── asr9k_snmp_1_1.json … asr9k_snmp_1_7.json   # MIB-II system group, ifTable
├── asr9k_snmp_2_1.json, asr9k_snmp_2_2.json      # ifXTable
├── asr9k_snmp_3_1.json … asr9k_snmp_3_7.json   # ENTITY-MIB
├── asr9k_snmp_4.json, asr9k_snmp_5.json          # ENTITY-MIB
├── asr9k_snmp_6.json                             # ipRouteTable
├── asr9k_snmp_hcif.json                          # ifXTable high-capacity counters
├── asr9k_snmp_ospf_bgp.json                      # OSPF-MIB and BGP4-MIB
├── asr9k_ssh_1.json                              # SSH command/response
└── asr9k_ssh_vrf.json                            # SSH command/response for VRFs
```

Storage and GPU server types add a part carrying `api` entries for their REST responses.

Browse [`go/nl6/resources/asr9k/`](https://github.com/labmonkeys-space/nl6/tree/main/go/nl6/resources/asr9k) for a representative example.

## Unknown keys are ignored

The resource decoder is not strict, so a key it does not recognise is dropped silently.
That is a hazard for a typo'd `snmp` array.
An optical part with a wrong key loads as an empty one, which is why optical inventory has its own load-time check.
It is also useful: a top-level `"_comment"` string carries a note next to the data it is about, since JSON has no comments.
26 shipped parts carry one today.
19 of them carry the marker `UNAUDITED-ARC(<pen>)`, which labels a vendor enterprise subtree nobody has checked against its MIB; a part serving a vendor arc must be audited, carry that marker, or be excluded by name, and a test fails otherwise.
Such a key changes nothing that loads, and that is pinned, so if the decoder is ever made strict the profiles relying on it fail with an explanation rather than one by one.

## Load-time validation

The `response` of an entry in the `snmp` array must not be exactly `noSuchObject` or `endOfMibView`.
Those two strings are the internal sentinels for the RFC 3416 exceptions, so a value equal to one of them would go on the wire as an exception rather than as a string.
A file containing one is rejected when it is loaded, with the file, the OID and the value named in the error.

The match is exact, so `noSuchObject seen` and `NoSuchObject` are ordinary data.
There is no escaping form.
If you actually want an OID to answer `noSuchObject`, omit the entry: an absent OID already answers with that exception.

The rule covers the `snmp` array only.
`ssh`, `api` and `optical` entries are not checked, because they never reach the SNMP encoder.
Values on typed leaves carry a second requirement, described under [Typed values](#typed-values) below.

Where the rejection surfaces matters:

- Resource files are also loaded on REST device creation, so a bad file is a failed API call in the middle of a run, not only a refusal at startup. It answers **HTTP 400**. The body names the file's base name; for a fault attributable to one entry it also names the OID, with the value when the value is at fault, and for repeated keys it names the files that repeat them, up to three pairs, with the number of repeated entries and the first key of each pair, and says how many pairs it leaves out. A parse failure, a `null` document, an empty directory, an optical-inventory mismatch and a rejected file name have no single entry to name, so they carry neither.
- The 400 body never contains a directory path, neither in the file name nor inside an interpolated cause such as a failed read. Control characters and bidi formatting runes in it are stripped and its length capped. The full path is written to the **server log** instead, so it is not lost. That guarantee covers the classified rejections above only. Faults the loader does not classify, such as a file it cannot open or a directory it cannot list, still answer 500 with the raw error, and some of those embed the full path.
- In a device-type directory each JSON part is validated separately, so the error names the part that is wrong rather than the directory. Repeated keys are the exception: they are compared across all the parts, after the last one is read.
- A rejection is never downgraded to a log line. At startup an invalid default resource file is fatal: the simulator exits rather than serving a substituted profile. In round-robin device creation an invalid device type fails the whole call rather than being skipped, because skipping it silently changes the mix of device types you asked for. So does any other failure to load one, such as an unreadable file. That is not evidence the device type is not shipped.
- A file that is **absent** is a different kind of fault. Round-robin still skips a device type that is not shipped, with a warning, and the other types still load. Over REST an absent file is also a 400: `resource_file` is your field, and naming a device type that does not exist is a request that cannot be satisfied, not a server fault. A round-robin batch in which **every** requested type is absent gets that same 400, not a 500.
- At startup, a missing `resources/asr9k.json` is **not** a fallback to `cisco_ios`. The simulator writes a synthesised default profile of about 30 compiled-in OIDs to that path and serves it. The `cisco_ios` fallback runs only when that file cannot be written, for example into a read-only `resources/` directory.
- A file containing the literal `null`, a file whose JSON does not parse, a file with data trailing the JSON document, a single file with no resource entries at all, and a device-type directory that has no JSON part **or whose parts hold no entries between them** are treated as invalid content and take the same route. The directory rule is a property of the merged set, not of the file count: a directory whose only part is `{}` produces a device type that answers no OID at all, which is exactly what the single-file rule refuses. A `null` or otherwise empty **part** inside a directory that has entries elsewhere is fine: a part legitimately carries only some sections.
- A failed load never replaces the resource set already in memory, not even partially.
- A `category` that matches no device type is rejected with a 400. It used to fall through and build the batch from **every** device type in the fleet.

### Behaviour change

Eight file or request shapes that previously loaded are now refused.
They are fatal at startup and a `400` at REST.
If you have hand-written resource files or scripts, check for these before upgrading:

| Shape | Previously | Now |
|-------|-----------|-----|
| A single file with no entries (`{}`, or only empty arrays) | Loaded; every device answered no OID | Invalid content |
| A device-type directory whose parts hold no entries between them | Loaded and cached the same way | Invalid content |
| Anything after the first JSON document in a file | The trailing bytes were ignored silently | Invalid content |
| A device-type directory that cannot be stat'd (permissions) | Treated as absent, so round-robin skipped it | Invalid content |
| A `round_robin` request with a `category` matching nothing | Loaded every device type instead | `400` |
| A value that does not encode at its leaf's declared type (a non-numeric `Counter32`, an unparseable `IpAddress`, a `Counter64` with a sign, a numeric value with surrounding whitespace or units) | Served as an OCTET STRING, and a collector typing the OID per its MIB dropped the metric on every poll | Invalid content |
| An `snmp` key the encoder does not serve as written: an arc with a sign or whitespace, an empty or non-digit arc, an arc past `4294967295`, a single arc, or an illegal first pair | Named on the wire by the degenerate OID `06 00`, or, for a signed arc, by another key's OID, so a GETBULK named one OID twice and a walk skipped one | Invalid content |
| One `snmp` key listed twice in a profile, in one file or in two parts of a directory, even with the same value | Loaded; a device served one of the two values, and editing an unrelated entry could switch which one | Invalid content |

The last row also refuses a copy of `cisco_nexus_9500`, `juniper_mx960`, `nvidia_dgx_a100`, `nvidia_dgx_h100` or `nvidia_hgx_h200` taken from a release before v0.41.0, because those profiles shipped with repeated `ifHighSpeed` entries.
A `round_robin` request that includes such a copy fails as a whole.
Replace the copy with the current profile: an older copy can break other rules in this table too.

Five rules are enforced on `snmp` entries at load, two on the key and three on the value, and they cover resource files only.
[SNMP data validation](snmp-data-validation.md) lists the rules, what they do not cover, and the vendor arc audit in one place.
The typed-class rule is the most likely of them to break a hand-written file: nl6's own shipped set carried 45 violations of it, and it is fatal at startup and a `400` over REST.
The `optical` part of an optical transport type has its own load-time check, which fails the load when the OCH inventory is missing, malformed, or disagrees with the type's channel count.
See [SNMP reference → Resource values are validated at load](../explanation/snmp-data-fidelity.md#resource-values-are-validated-at-load) for the canonical description of all five, including what each covers and what stays uncovered.

| Rule | What it refuses |
|---|---|
| OID key | a key the encoder does not put on the wire as written, such as `1.3.6.1.2.1.1.5.+5` |
| Repeated key | a key the profile already lists, in the same file or in another part. `1.3.6.1.2.1.1.4.0`, `.1.3.6.1.2.1.1.4.0` and `1.3.6.1.2.1.1.04.0` are one key |
| Sentinel | a response exactly equal to `noSuchObject` or `endOfMibView` |
| OID-typed value | a value on an `OBJECT IDENTIFIER` leaf that the encoder cannot represent |
| Typed class | a value on a `Counter32`, `Gauge32`, `TimeTicks`, `Counter64` or `IpAddress` leaf that does not encode at that type |

Every rule but the repeated key is decided by calling the SNMP encoder and looking at what it emits, so the loader cannot drift from the wire.

### Typed values

A leaf the encoder's type table types must carry a value that type can hold, or the file is rejected with the file, the OID, the declared type and the value named.
One shipped example: a `freeMem` entry carrying the device's own name was served as an OCTET STRING, and a collector typing that OID per its MIB (OpenNMS does, as a gauge) logged a conversion error on every poll of every device.

- `Counter32`, `Gauge32`, `TimeTicks`: an unsigned decimal that fits 32 bits. A negative loads with a warning (the encoder wrap-casts, so `-1` is served as `4294967295` under the declared tag), but anything the encoder cannot parse does not.
- `Counter64`: an unsigned decimal that fits 64 bits. `-1` is **refused** here, unlike the 32-bit types, because that branch of the encoder has no signed fallback.
- `IpAddress`: a dotted-quad IPv4 address. `1`, `host`, `10.0.0.256` and `::1` are all refused.
- No surrounding whitespace, no units, no hex, no fractions: `strconv` does not trim or interpret, so `" 42"` and `"42 packets"` would go on the wire as strings.

A leaf the table does **not** type is not checked, because its default encoding (INTEGER for a number, OCTET STRING for anything else) is legitimate either way.
One bound still applies to it: an untyped numeric value must fit `Integer32`, since that is what RFC 2578 makes an SMI INTEGER, and a value outside it is legal BER that no manager can represent.
That is asserted over the shipped set rather than at load.
`sysName` and `sysLocation` are served from elsewhere and are not checked here.
`sysLocation` is filtered once at load, where the city dataset is assembled, so a sentinel-valued row never reaches a device.
`sysName` is generated, but it does carry the operator's `resource_file` slug; it cannot compose to a sentinel because every pattern embeds `-` and the result is lower-cased while both sentinels are camelCase.
A value that encodes cleanly but names an object the MIB does not define there is still accepted, and so is a well-formed key that is not a legal instance of its table.
These rules check encodability, not faithfulness to the MIB.

Two whole classes of wrong data therefore load without a word, and both were swept by hand rather than by a rule:

- **An OID with the wrong number of instance sub-identifiers**, meaning a bare table column (too few) or an over-specified instance (too many). Neither is a legal varbind name. A hand audit deleted 61 such entries: 57 bare columns, four of which were the only `hrStorageTable` row their profile had (those profiles now model no storage, which is the intended outcome rather than a gap to fill), plus 4 over-specified `ciscoImageString` instances. Deciding which of a prefix/extension pair is the legal one needs the table's INDEX arity, so it needs the MIB. The guards flag candidates, not verdicts. See [SNMP data fidelity → Bare column OIDs](../explanation/snmp-data-fidelity.md#bare-column-oids).
- **A value of the wrong semantic kind on a real vendor OID, or a whole vendor subtree on the wrong vendor's device.** A hand audit found 8 of 11 Palo Alto enterprise OIDs wrong or invalid in `palo_alto_pa3220`, all passing every rule, and twelve profiles that are not Palo Alto devices serving that subtree as well. Five vendor arcs have been audited this way; fourteen have not. See [SNMP data fidelity → Semantic faithfulness](../explanation/snmp-data-fidelity.md#semantic-faithfulness).

**A static entry on an OID the cycler serves is dead, not authoritative.**
`findResponse` consults the dynamic cyclers before the static map, so an entry on any `ifTable`/`ifXTable` column in `ifCyclerColumns` is unreachable.
Writing one is a silent no-op, and reading a profile's JSON to learn what a device answers will mislead you.
2064 such rows were deleted for exactly that reason.
The two exceptions are `ifAdminStatus` (`.7`) and `ifOperStatus` (`.8`), whose static rows *seed* the interface-state engine and are load-bearing.
The same holds for an OID the metric engine serves, such as a CPU, memory or temperature object: a GET and a walk both answer from the engine, and the shipped profiles carry no static row on one.
A `hrSystemUptime.0` row (`1.3.6.1.2.1.25.1.1.0`) is different again: it is a marker that makes the device serve the object, live from its boot instant.
Its value is never served, but it is still checked as a TimeTicks when the file loads, so write a number such as `0`.

An OID key, and the value of an OID-typed leaf such as `sysObjectID`, must also be a well-formed OID: first arc `0`-`2`, second arc at most `39` when the first is `0` or `1`, every arc and the combined value `40*first + second` at most `4294967295`, and every component a number.
The **value** of an OID-typed leaf is checked when the file is loaded and a bad one is rejected.
Whether a value qualifies is decided by asking the encoder itself, so the loader and the wire cannot disagree about what an OID is.
Which leaves count as OID-typed is bounded by the encoder's type table, which today lists `sysObjectID`, `entPhysicalVendorType`, `hrStorageType` and `hrDeviceType`.
A resource file whose `entPhysicalVendorType`, `hrStorageType` or `hrDeviceType` value is not an OID is refused at load.
A non-OID value on any other OBJECT IDENTIFIER leaf still loads and is served as an OCTET STRING.
An OID **key** is checked too, before its value, and a malformed one is refused at load. It must be the OID the encoder puts on the wire: every arc plain decimal digits, with no sign and no whitespace.
A key with a leading zero, such as `1.3.6.1.2.1.2.2.1.2.03`, still loads, because the loader first gives it its canonical spelling `.3`.
Earlier releases loaded a malformed key. Most went out as the degenerate encoding `06 00`, and a signed arc such as `+5` went out as `5`, the OID of another key.
See [SNMP reference → The first OID sub-identifier is a varint](snmp.md#the-first-oid-sub-identifier-is-a-varint).

## Round-robin and category selection

The REST API's [`/api/v1/devices`](web-api.md#create-devices) endpoint supports `round_robin: true` (spread device creation across the round-robin list) and `category: "<name>"` (restrict to a single category).
The round-robin list holds 29 of the 32 types.
It leaves out `cisco_asr9902`, `juniper_mx10004` and `6wind_vrouter`, so a round-robin batch never creates them.
`category` accepts exactly five strings: `Network Devices`, `GPU Servers`, `Storage`, `Servers`, `Optical Transport`.
Anything else matches no device type and is rejected with 400. The catalog of categories and per-category device lists lives in [Device types](device-types.md).

## Dynamic values

Not every OID is static.
The following are computed at query time regardless of what the resource files contain:

- **CPU, memory, temperature.** These cycle through a 100-point sine-wave pattern per device. See [SNMP reference → Dynamic metrics](snmp.md#dynamic-cpu--memory--temperature-metrics).
- **Dynamic IF-MIB counters.** Every per-interface counter in `ifTable` and `ifXTable` (octets, HC packets, Counter32 shadows, errors, discards) is computed analytically from the octet sine wave, phase-offset per interface. See [SNMP reference → Dynamic IF-MIB counters](snmp.md#dynamic-if-mib-counters).
- **Interface state.** The `ifAdminStatus` / `ifOperStatus` rows seed the state engine at device creation, overlaid by [`-if-scenario`](cli-flags.md#interface-state-scenarios); from then on the engine owns the value and the rows are not read again.
- **GPU metrics.** Per-GPU utilization, VRAM, temp, power, fan, clocks. See [GPU simulation](gpu/index.md).
