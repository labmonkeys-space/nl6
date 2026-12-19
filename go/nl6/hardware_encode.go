/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"strconv"
)

// hardwareTimestampLayout is the value-timestamp form. The capture holds no
// sensor data, so it reuses the 6WIND observation timestamp form: nanoseconds
// and an explicit +00:00 offset.
const hardwareTimestampLayout = "2006-01-02T15:04:05.000000000+00:00"

// encodeHardwareTree encodes readings as an ietf-hardware `hardware` tree, in
// the order given, ready to sit under a push-update's datastore-contents.
// Leaves come in the captured order and empty leaves are left out. The nl6
// binding keys never appear. A reading carries oper-state from its binding
// when it has one, else from its static state. A sensor read on a device
// with no metrics engine has no value, so it gets no sensor-data container,
// because value is mandatory.
func encodeHardwareTree(rs []hardwareReading) []byte {
	return encodeHardware(rs, false)
}

// encodeSensorData encodes only the sensor components of rs, each as its name
// and sensor-data, for a periodic subscription on the sensor-data subtree.
// The result has no component when none of rs is a sensor.
func encodeSensorData(rs []hardwareReading) []byte {
	return encodeHardware(rs, true)
}

func encodeHardware(rs []hardwareReading, sensorsOnly bool) []byte {
	var b bytes.Buffer
	b.WriteString(`{"ietf-hardware:hardware":{"component":[`)
	n := 0
	for i := range rs {
		r := &rs[i]
		hasSensor := r.SensorData != nil && r.SensorValue != ""
		if sensorsOnly && !hasSensor {
			continue
		}
		if n > 0 {
			b.WriteByte(',')
		}
		n++
		writeHardwareComponent(&b, r, sensorsOnly, hasSensor)
	}
	b.WriteString(`]}}`)
	return b.Bytes()
}

func writeHardwareComponent(b *bytes.Buffer, r *hardwareReading, sensorsOnly, hasSensor bool) {
	b.WriteString(`{"name":`)
	ypStr(b, r.Name)
	if !sensorsOnly {
		leaf := func(name, v string) {
			if v != "" {
				b.WriteString(`,"` + name + `":`)
				ypStr(b, v)
			}
		}
		leaf("class", r.Class)
		if r.PhysicalIndex != 0 {
			b.WriteString(`,"physical-index":` + strconv.Itoa(r.PhysicalIndex))
		}
		leaf("description", r.Description)
		leaf("hardware-rev", r.HardwareRev)
		leaf("software-rev", r.SoftwareRev)
		leaf("serial-num", r.SerialNum)
		leaf("model-name", r.ModelName)
		writeHardwareState(b, r)
	}
	if hasSensor {
		writeHardwareSensorData(b, r)
	}
	b.WriteByte('}')
}

func writeHardwareState(b *bytes.Buffer, r *hardwareReading) {
	oper, usage := r.OperState, ""
	if r.State != nil {
		usage = r.State.UsageState
		if oper == "" {
			oper = r.State.OperState
		}
	}
	if oper == "" && usage == "" {
		return
	}
	b.WriteString(`,"state":{`)
	if oper != "" {
		b.WriteString(`"oper-state":`)
		ypStr(b, oper)
	}
	if usage != "" {
		if oper != "" {
			b.WriteByte(',')
		}
		b.WriteString(`"usage-state":`)
		ypStr(b, usage)
	}
	b.WriteByte('}')
}

// writeHardwareSensorData writes sensor-data. SensorValue is a decimal
// integer string from the metrics cycler, so it is written as a JSON number.
func writeHardwareSensorData(b *bytes.Buffer, r *hardwareReading) {
	s := r.SensorData
	b.WriteString(`,"sensor-data":{"value":` + r.SensorValue + `,"value-type":`)
	ypStr(b, s.ValueType)
	if s.ValueScale != "" {
		b.WriteString(`,"value-scale":`)
		ypStr(b, s.ValueScale)
	}
	if s.ValuePrecision != 0 {
		b.WriteString(`,"value-precision":` + strconv.Itoa(s.ValuePrecision))
	}
	b.WriteString(`,"oper-status":"ok"`)
	if s.UnitsDisplay != "" {
		b.WriteString(`,"units-display":`)
		ypStr(b, s.UnitsDisplay)
	}
	b.WriteString(`,"value-timestamp":`)
	ypStr(b, r.ValueTimestamp.UTC().Format(hardwareTimestampLayout))
	b.WriteByte('}')
}
