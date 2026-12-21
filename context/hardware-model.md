# Hardware model (ietf-hardware)

Engineering record for the reusable `hardware` resource part.
Files: `go/nl6/hardware.go` (types, load validation, engine), `go/nl6/hardware_encode.go` (JSON encoders).
First user: `6wind_vrouter`, whose part is `go/nl6/resources/6wind_vrouter/6wind_vrouter_hardware.json`.

## Shape

A device type may carry a `hardware` resource part.
It lists components in `ietf-hardware` (RFC 8348) terms.
The JSON names are the YANG leaf names, so a captured component pastes in unchanged.
Each component has `name`, `class` (an `iana-hardware:` identity), optional `physical-index`, and static leaves.
Everything is static except two leaves that an nl6 key binds to an engine.

- `nl6-oper-state-ifindex` binds `state/oper-state` to an interface.
  The value is `enabled` while the interface's derived oper status is up and `disabled` otherwise.
- `sensor-data/nl6-metric` binds the sensor value to the metrics curve: `temperature` or `cpu`.
  A sensor also carries static `value-type`, `value-scale`, `value-precision` and `units-display`.

`hardwareAt(dev, t)` resolves every bound leaf for one instant and reads the metrics point once for all sensors, as an SNMP request does.
The interface engine has no read at an instant, so `t` selects only the metrics point and oper state is the current derived one.
A device type without the part gets nil.

Two encoders share the engine.
`encodeHardwareTree` writes the whole `ietf-hardware:hardware` tree.
`encodeSensorData` writes each sensor component as its name and `sensor-data`.
Leaves come in the captured order, empty leaves are left out and the binding keys never appear.
A sensor read on a device with no metrics engine has no value, so it gets no `sensor-data` container, because `value` is mandatory.

## Load validation

The resource decoder is not strict, so a typo would serve an unbound component without a sound.
`validateHardwareInventory` fails the device type at load on the conditions below.
All four loaders call it, the two single-file loaders included, because an operator's single-file resource can carry a `hardware` array too.

- an empty component name,
- a class outside `iana-hardware` or without the `iana-hardware:` prefix,
- `nl6-oper-state-ifindex` naming an ifIndex the SNMP part lacks, or one above `maxResourceIfIndex`, which the interface state engine skips,
- a sensor without `value-type`,
- a sensor without `nl6-metric`, because it would have no value and `value` is mandatory,
- an `nl6-metric` other than `temperature` and `cpu`,
- a component that carries a binding (`nl6-oper-state-ifindex` or `nl6-metric`) and whose name appears more than once in the inventory.
  A binding must name exactly one component.

## Decisions

- An unbound repeated component name is not refused.
  `name` is the list key and RFC 7950 section 7.8.2 requires unique keys, but the captured 6WIND device sends two ports named `network`.
  nl6 keeps them as captured, and the loader logs each repeated name once so that a typo in another type stays visible.
  A repeated name that carries a binding is refused, because the binding would drive two components.
  libyang accepts the data.
  yanglint 6.5.2 with `ietf-hardware@2018-03-13` warns `Duplicate instance of "component"` under data validation and accepts it under `get`.
- The model is a per-type resource part and does not read ENTITY-MIB rows.
  22 profiles carry `entPhysicalTable` rows, and converting them needs a translation of every OID and class.
  Those types would hold two inventories until an ENTITY-MIB loader feeds this model.
  That loader is deferred until a second type needs it.
- Nothing yet feeds gNMI `/components`, ENTITY-MIB or ENTITY-SENSOR-MIB.
  The shape allows it later.
- The 6WIND part is the 132 captured components plus two sensors the capture does not show, `cpu-temperature` and `cpu-usage`.
  Their leaf shapes are nl6's own, because subscription 103 was empty in the capture.
