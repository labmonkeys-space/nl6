/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"
)

func TestEncodeHardwareTreeCaptured(t *testing.T) {
	const cpuModel = "Intel(R) Xeon(R) Gold 6238 CPU @ 2.10GHz"
	const nic = "VMXNET3 Ethernet Controller"
	state := func(oper, usage string) *HardwareState { return &HardwareState{OperState: oper, UsageState: usage} }
	comps := []HardwareComponent{
		{Name: "cpu:0", Class: "iana-hardware:cpu", PhysicalIndex: 1, Description: "CPU", HardwareRev: "6.85.7",
			ModelName: cpuModel, State: state("enabled", "active")},
		{Name: "disk", Class: "iana-hardware:storage-drive", Description: "ATA Disk", SerialNum: "00000000000000000001",
			ModelName: "VMware Virtual I", State: state("enabled", "active")},
		{Name: "ens224", Class: "iana-hardware:port", Description: "Ethernet interface", SoftwareRev: "vmxnet3 1.7.0.0-k-NAPI",
			ModelName: nic, State: state("enabled", "")},
		{Name: "network", Class: "iana-hardware:port", Description: "Ethernet controller", ModelName: nic, State: state("enabled", "")},
		{Name: "network", Class: "iana-hardware:port", Description: "Ethernet controller", ModelName: nic, State: state("enabled", "")},
	}
	rs := make([]hardwareReading, len(comps))
	for i, c := range comps {
		rs[i] = hardwareReading{HardwareComponent: c}
	}
	want, err := os.ReadFile("testdata/hardware/tree-captured.json")
	if err != nil {
		t.Fatal(err)
	}
	if got := encodeHardwareTree(rs); !bytes.Equal(got, want) {
		t.Fatalf("tree differs from capture\n got: %s\nwant: %s", got, want)
	}
}

func TestEncodeSensorData(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	rs := []hardwareReading{
		{HardwareComponent: HardwareComponent{Name: "temp:cpu", Class: "iana-hardware:sensor", Description: "ignored",
			SensorData: &HardwareSensorData{ValueType: "celsius", ValueScale: "units", UnitsDisplay: "C"}},
			SensorValue: "42", ValueTimestamp: ts},
		// A component with no sensor is left out.
		{HardwareComponent: HardwareComponent{Name: "disk", Class: "iana-hardware:storage-drive"}},
		{HardwareComponent: HardwareComponent{Name: "load:cpu", Class: "iana-hardware:sensor",
			SensorData: &HardwareSensorData{ValueType: "other", ValueScale: "units"}},
			SensorValue: "17", ValueTimestamp: ts},
		{HardwareComponent: HardwareComponent{Name: "temp:board", Class: "iana-hardware:sensor",
			SensorData: &HardwareSensorData{ValueType: "celsius", ValueScale: "units", ValuePrecision: 2}},
			SensorValue: "4250", ValueTimestamp: ts},
	}
	want, err := os.ReadFile("testdata/hardware/sensor-data.json")
	if err != nil {
		t.Fatal(err)
	}
	if got := encodeSensorData(rs); !bytes.Equal(got, want) {
		t.Fatalf("sensor data differs\n got: %s\nwant: %s", got, want)
	}
}

// A state that holds only usage-state is written, and carries no oper-state.
func TestEncodeHardwareTreeUsageStateOnly(t *testing.T) {
	rs := []hardwareReading{{HardwareComponent: HardwareComponent{Name: "d", Class: "iana-hardware:storage-drive",
		State: &HardwareState{UsageState: "active"}}}}
	got := string(encodeHardwareTree(rs))
	if !strings.Contains(got, `"state":{"usage-state":"active"}`) {
		t.Fatalf("usage-state alone is not written: %s", got)
	}
}

func TestEncodeHardwareTreeBoundState(t *testing.T) {
	// A bound oper-state replaces the static one. A sensor read without a
	// metrics engine has no value and gets no sensor-data. The nl6 binding
	// keys never reach the wire.
	rs := []hardwareReading{{
		HardwareComponent: HardwareComponent{Name: "p", Class: "iana-hardware:port", NL6OperStateIfIndex: 3,
			State:      &HardwareState{OperState: "enabled", UsageState: "active"},
			SensorData: &HardwareSensorData{ValueType: "other", NL6Metric: "cpu"}},
		OperState: "disabled",
	}}
	want := `{"ietf-hardware:hardware":{"component":[{"name":"p","class":"iana-hardware:port","state":{"oper-state":"disabled","usage-state":"active"}}]}}`
	if got := encodeHardwareTree(rs); string(got) != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}
