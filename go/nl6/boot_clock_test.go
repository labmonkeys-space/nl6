/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"net"
	"strconv"
	"testing"
	"time"
)

// TestV3TrapEngineTimeCountsFromTheDeviceBoot attaches a v3 trap exporter to a
// device that booted an hour ago: its notification engine reports the device's
// age, not the exporter's.
func TestV3TrapEngineTimeCountsFromTheDeviceBoot(t *testing.T) {
	sm := newTestSimulatorManager()
	if err := sm.StartTrapSubsystem(TrapSubsystemConfig{
		PDUBudget:             maxTrapPDU,
		SNMPVersion:           TrapSNMPv3,
		SNMPv3:                v3TrapTestConfig(SNMPV3_AUTH_SHA1, SNMPV3_PRIV_NONE),
		SourcePerDevice:       false,
		MeanSchedulerInterval: time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sm.StopTrapExport)
	device := setupTestDeviceForAttach(t, sm, "dev-v3-boot", net.IPv4(127, 0, 0, 6))
	device.boot = newBootClock(time.Now().Add(-time.Hour))
	device.trapConfig = &DeviceTrapConfig{
		Collector: "127.0.0.1:16299", Mode: "trap", Community: "public",
		Interval: jsonDuration(time.Second), InformTimeout: jsonDuration(200 * time.Millisecond),
	}
	if err := sm.startDeviceTrapExporter(device); err != nil {
		t.Fatalf("startDeviceTrapExporter: %v", err)
	}
	enc, ok := device.trapExporter.encoder.(*SNMPv3TrapEncoder)
	if !ok {
		t.Fatalf("encoder is a %T, want *SNMPv3TrapEncoder", device.trapExporter.encoder)
	}
	if got := enc.engine.usmState().engineTimeSeconds(); got < 3600 || got > 3660 {
		t.Errorf("trap engine time = %d s on a device booted an hour ago, want about 3600", got)
	}
}

// uptimeFlowEncoder is the NetFlow v9 encoder, keeping the SysUptime of the
// last packet.
type uptimeFlowEncoder struct {
	NetFlow9Encoder
	uptimeMs uint32
}

func (e *uptimeFlowEncoder) EncodePacket(domainID, seqNo, uptimeMs uint32,
	records []FlowRecord, includeTemplate bool, buf []byte) (int, error) {
	e.uptimeMs = uptimeMs
	return e.NetFlow9Encoder.EncodePacket(domainID, seqNo, uptimeMs, records, includeTemplate, buf)
}

// TestEveryClockFollowsTheBootInstant moves the boot instant of a live device
// and reads the device's age on every surface that serves one. A surface that
// copied the instant keeps the old age.
func TestEveryClockFollowsTheBootInstant(t *testing.T) {
	sm := newTestSimulatorManager()
	if err := sm.StartTrapSubsystem(TrapSubsystemConfig{
		PDUBudget:             maxTrapPDU,
		SNMPVersion:           TrapSNMPv3,
		SNMPv3:                v3TrapTestConfig(SNMPV3_AUTH_SHA1, SNMPV3_PRIV_NONE),
		SourcePerDevice:       false,
		MeanSchedulerInterval: time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sm.StopTrapExport)
	if err := sm.StartSyslogSubsystem(SyslogSubsystemConfig{
		SourcePerDevice: false, MeanSchedulerInterval: time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sm.StopSyslogExport)

	start := time.Now()
	s := bootedShippedDevice(t, "asr9k.json", start.Add(-time.Hour), nil)
	device := s.device
	s.v3Config = &SNMPv3Config{Enabled: true, EngineID: "800000090300AABBCCDD", Username: "u", Password: "password1"}
	device.trapConfig = &DeviceTrapConfig{
		Collector: "127.0.0.1:16298", Mode: "trap", Community: "public",
		Interval: jsonDuration(time.Second), InformTimeout: jsonDuration(200 * time.Millisecond),
	}
	if err := sm.startDeviceTrapExporter(device); err != nil {
		t.Fatalf("startDeviceTrapExporter: %v", err)
	}
	device.syslogConfig = &DeviceSyslogConfig{
		Collector: "127.0.0.1:16516", Format: "5424", Interval: jsonDuration(time.Second),
	}
	if err := sm.startDeviceSyslogExporter(device); err != nil {
		t.Fatalf("startDeviceSyslogExporter: %v", err)
	}
	trapEngine := device.trapExporter.encoder.(*SNMPv3TrapEncoder).engine
	flowEnc := &uptimeFlowEncoder{}
	sink, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	// A template interval of 1 ns makes every tick send a packet.
	flow := NewFlowExporter(device, GetFlowProfile("asr9k.json"),
		30*time.Second, 15*time.Second, time.Nanosecond,
		sink.LocalAddr().String(), sink.LocalAddr().(*net.UDPAddr),
		"netflow9", flowEnc, 0)
	resolver := newCatalogResolver(device, nil)
	bare := newCatalogResolver(&DeviceSimulator{boot: device.boot}, nil)
	ic := device.metricsCycler.ifCounters.Load()
	idx := ic.sortedIfIndexes[0] // an interface that is up, so its counters move

	opticalDevice := bootedShippedDevice(t, "ciena_waveserver5.json", start.Add(-time.Hour), nil).device
	optical := opticalDevice.metricsCycler.optical.Load()

	sinceNs := func(ns uint64) float64 { return time.Since(time.Unix(0, int64(ns))).Seconds() }
	ages := []struct {
		name string
		age  func() float64
	}{
		{"polled sysUpTime.0", func() float64 {
			ticks, err := strconv.Atoi(s.findResponse(sysUpTimeOID))
			if err != nil {
				t.Fatalf("sysUpTime.0: %v", err)
			}
			return float64(ticks) / 100
		}},
		{"metric point", func() float64 { // whole minutes
			return float64(device.metricsCycler.pointAt(time.Now())) * metricsPointInterval.Seconds()
		}},
		{"interface state last-change", func() float64 { return sinceNs(ic.State().LastChangeNs(idx)) }},
		{"trap sysUpTime.0", func() float64 { return float64(device.trapExporter.uptimeHundredths()) / 100 }},
		{"syslog uptime", func() float64 { return float64(device.syslogExporter.uptimeHundredths()) / 100 }},
		{"flow SysUptime", func() float64 {
			flow.Tick(time.Now(), sink, testPool())
			return float64(flowEnc.uptimeMs) / 1000
		}},
		{"SNMPv3 poll engine time", func() float64 { return float64(s.usmState().engineTimeSeconds()) }},
		{"SNMPv3 trap engine time", func() float64 { return float64(trapEngine.usmState().engineTimeSeconds()) }},
		{"gNMI catalogue epoch", func() float64 { return time.Since(resolver.epoch()).Seconds() }},
		{"gNMI catalogue epoch without counters", func() float64 { return time.Since(bare.epoch()).Seconds() }},
		{"optical engine", func() float64 { return time.Since(optical.StartTime()).Seconds() }},
	}
	hcIn := hcInOIDPrefix + strconv.Itoa(idx)
	check := func(when string, want float64) {
		t.Helper()
		for _, a := range ages {
			if got := a.age(); got < want-1 || got > want+30 {
				t.Errorf("%s: %s reads an age of %.1f s, want about %.0f", when, a.name, got, want)
			}
		}
		// The counters serve no age: bracket the value between two ages.
		octets := func(v string) uint64 {
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				t.Fatalf("ifHCInOctets.%d: %v", idx, err)
			}
			return n
		}
		v, l, h := octets(ic.GetDynamic(hcIn)), octets(ic.GetDynamicAt(hcIn, want-1)), octets(ic.GetDynamicAt(hcIn, want+30))
		if l >= h || v < l || v > h {
			t.Errorf("%s: ifHCInOctets.%d = %d, want within [%d, %d], its values around age %.0f s", when, idx, v, l, h, want)
		}
	}

	check("before", 3600)
	moved := start.Add(-10 * time.Minute)
	device.boot.at.Store(&moved)
	opticalDevice.boot.at.Store(&moved)
	check("after moving the boot instant", 600)
}
