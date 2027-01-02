/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
)

// HardwareComponent is one entry of a device type's `hardware` resource part,
// in ietf-hardware (RFC 8348) terms. The JSON names are the YANG leaf names,
// so a component captured from a real device pastes in unchanged. Everything
// is static except two leaves that an nl6 binding key ties to an engine:
// NL6OperStateIfIndex drives state/oper-state from the interface state, and
// SensorData.NL6Metric drives the sensor value from the metrics curve.
type HardwareComponent struct {
	Name          string `json:"name"`
	Class         string `json:"class"`
	PhysicalIndex int    `json:"physical-index,omitempty"`
	Description   string `json:"description,omitempty"`
	HardwareRev   string `json:"hardware-rev,omitempty"`
	SoftwareRev   string `json:"software-rev,omitempty"`
	SerialNum     string `json:"serial-num,omitempty"`
	ModelName     string `json:"model-name,omitempty"`

	State      *HardwareState      `json:"state,omitempty"`
	SensorData *HardwareSensorData `json:"sensor-data,omitempty"`

	// NL6OperStateIfIndex, when set, binds oper-state to that interface:
	// up reads enabled, any other oper status reads disabled.
	NL6OperStateIfIndex int `json:"nl6-oper-state-ifindex,omitempty"`
}

// HardwareState is the ietf-hardware `state` container.
type HardwareState struct {
	OperState  string `json:"oper-state,omitempty"`
	UsageState string `json:"usage-state,omitempty"`
}

// HardwareSensorData is the ietf-hardware `sensor-data` container, minus the
// value, which is resolved at read time (see hardwareReading).
type HardwareSensorData struct {
	ValueType      string `json:"value-type"`
	ValueScale     string `json:"value-scale,omitempty"`
	ValuePrecision int    `json:"value-precision,omitempty"`
	UnitsDisplay   string `json:"units-display,omitempty"`

	// NL6Metric binds the sensor value to the device's metrics curve:
	// "temperature" or "cpu".
	NL6Metric string `json:"nl6-metric,omitempty"`
}

// hardwareReading is a component with its bound leaves resolved for one
// instant. OperState and SensorValue are empty when the component binds
// neither, so the static leaves of Component stay authoritative. SensorValue
// is also empty on a device with no metrics engine.
type hardwareReading struct {
	HardwareComponent
	OperState      string
	SensorValue    string
	ValueTimestamp time.Time
}

// hardwareClasses are the identities of iana-hardware that RFC 8348 uses as
// the component class.
var hardwareClasses = map[string]struct{}{
	"unknown": {}, "chassis": {}, "backplane": {}, "container": {},
	"power-supply": {}, "fan": {}, "sensor": {}, "module": {}, "port": {},
	"stack": {}, "cpu": {}, "energy-object": {}, "battery": {}, "storage-drive": {},
}

// validateHardwareInventory fails loudly when the `hardware` part names a
// class outside iana-hardware, binds an interface the device type does not
// have, binds an unknown metric, carries a sensor-data without a value-type
// or without an nl6-metric, or binds a component whose name is repeated. The
// resource decoder is not strict, so without this a typo'd key would silently
// serve an unbound component.
//
// An unbound repeated name is allowed: ietf-hardware keys components by name,
// but captures of real devices repeat one, and each repeated name is logged
// once. A binding must name exactly one component. A device type with no
// `hardware` part is valid.
func validateHardwareInventory(resourceFile string, r *DeviceResources) error {
	if r == nil || len(r.Hardware) == 0 {
		return nil
	}
	ifIndexes := resourceIfIndexes(r)
	count := make(map[string]int, len(r.Hardware))
	for _, c := range r.Hardware {
		count[c.Name]++
	}
	// Collected in resource order and logged only once the inventory is
	// accepted, so a refused load reports its error and nothing else.
	var repeated []string
	for i, c := range r.Hardware {
		if c.Name == "" {
			return invalidResource(resourceFile, "hardware component at index %d has an empty name", i)
		}
		bound := c.NL6OperStateIfIndex != 0 || (c.SensorData != nil && c.SensorData.NL6Metric != "")
		if count[c.Name] > 1 {
			if bound {
				return invalidResource(resourceFile, "hardware component %q carries an nl6 binding but its name is repeated "+
					"in the inventory; a binding must name exactly one component", c.Name)
			}
			if !slices.Contains(repeated, c.Name) {
				repeated = append(repeated, c.Name)
			}
		}
		class, ok := strings.CutPrefix(c.Class, "iana-hardware:")
		if _, known := hardwareClasses[class]; !ok || !known {
			return invalidResource(resourceFile, "hardware component %q: class %q is not an iana-hardware identity "+
				"(expected the iana-hardware: prefix and an RFC 8348 class such as chassis or port)", c.Name, c.Class)
		}
		if c.NL6OperStateIfIndex != 0 {
			if _, ok := ifIndexes[c.NL6OperStateIfIndex]; !ok {
				return invalidResource(resourceFile, "hardware component %q: nl6-oper-state-ifindex %d is not an interface of this device type",
					c.Name, c.NL6OperStateIfIndex)
			}
		}
		if s := c.SensorData; s != nil {
			if s.ValueType == "" {
				return invalidResource(resourceFile, "hardware component %q: sensor-data has no value-type", c.Name)
			}
			switch s.NL6Metric {
			case "":
				return invalidResource(resourceFile, "hardware component %q: sensor-data has no nl6-metric, "+
					"so it has no value to serve (expected temperature or cpu)", c.Name)
			case "temperature", "cpu":
			default:
				return invalidResource(resourceFile, "hardware component %q: nl6-metric %q is unknown (expected temperature or cpu)",
					c.Name, s.NL6Metric)
			}
		}
	}
	for _, name := range repeated {
		log.Printf("hardware: %s: component name %q is repeated", resourceFile, name)
	}
	return nil
}

// resourceIfIndexes is the set of ifIndex values the interface state engine
// is sized from: those the SNMP part carries an ifXTable HC in-octets row
// for, up to maxResourceIfIndex.
func resourceIfIndexes(r *DeviceResources) map[int]struct{} {
	set := make(map[int]struct{})
	for _, e := range r.SNMP {
		oid := normaliseResourceOID(e.OID)
		if rest, ok := strings.CutPrefix(oid, hcInOIDPrefix); ok {
			if idx, err := strconv.Atoi(rest); err == nil && idx > 0 && idx <= maxResourceIfIndex {
				set[idx] = struct{}{}
			}
		}
	}
	return set
}

// hardwareAt resolves the device's hardware inventory for instant t, in
// resource order; nil when the device type has no `hardware` part. The
// metrics point is read once and shared by every sensor, as an SNMP request
// does. Oper state is the interface engine's current derived oper status:
// the engine has no read at an instant, so t only selects the metrics point.
func hardwareAt(dev *DeviceSimulator, t time.Time) []hardwareReading {
	if dev == nil || dev.resources == nil || len(dev.resources.Hardware) == 0 {
		return nil
	}
	mc := dev.metricsCycler
	var p int
	var state *InterfaceState
	if mc != nil {
		p = metricsPointAt(t.Sub(mc.boot.Instant()))
		state = mc.ifCounters.Load().State()
	}
	out := make([]hardwareReading, 0, len(dev.resources.Hardware))
	for _, c := range dev.resources.Hardware {
		r := hardwareReading{HardwareComponent: c}
		if c.NL6OperStateIfIndex != 0 && state != nil {
			r.OperState = "disabled"
			if state.OperStatus(c.NL6OperStateIfIndex) == OperUp {
				r.OperState = "enabled"
			}
		}
		if s := c.SensorData; s != nil && mc != nil {
			switch s.NL6Metric {
			case "temperature":
				r.SensorValue = mc.GetTemperature(p)
			case "cpu":
				r.SensorValue = mc.GetCPUPercent(p)
			}
			if r.SensorValue != "" {
				r.ValueTimestamp = t
			}
		}
		out = append(out, r)
	}
	return out
}
