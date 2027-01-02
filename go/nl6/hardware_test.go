/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// hardwareDevice is a cisco_ios device with its metrics and interface engines
// and the given hardware inventory.
func hardwareDevice(t *testing.T, hw []HardwareComponent) *DeviceSimulator {
	t.Helper()
	srv := deviceForProfileWithMetrics(t, "cisco_ios.json")
	srv.device.resources.Hardware = hw
	return srv.device
}

func hwPort(name string, ifIndex int) HardwareComponent {
	return HardwareComponent{
		Name: name, Class: "iana-hardware:port", NL6OperStateIfIndex: ifIndex,
		State: &HardwareState{OperState: "enabled"},
	}
}

func hwSensor(name, metric string) HardwareComponent {
	return HardwareComponent{
		Name: name, Class: "iana-hardware:sensor",
		SensorData: &HardwareSensorData{ValueType: "celsius", NL6Metric: metric},
	}
}

func TestHardwareLoadRejects(t *testing.T) {
	dev := hardwareDevice(t, nil)
	dev.resources.SNMP = append(dev.resources.SNMP,
		SNMPResource{OID: hcInOIDPrefix + strconv.Itoa(maxResourceIfIndex+1), Response: "0"})
	for _, tc := range []struct {
		name string
		c    HardwareComponent
	}{
		{"noprefix", HardwareComponent{Name: "noprefix", Class: "port"}},
		{"badclass", HardwareComponent{Name: "badclass", Class: "iana-hardware:widget"}},
		{"noifindex", HardwareComponent{Name: "noifindex", Class: "iana-hardware:port", NL6OperStateIfIndex: 99}},
		{"fan", hwSensor("fan", "fan")},
		{"notype", HardwareComponent{Name: "notype", Class: "iana-hardware:sensor", SensorData: &HardwareSensorData{}}},
		// A sensor with no metric binding has no value to serve, and value is
		// mandatory, so it would load and never reach the wire.
		{"nometric", hwSensor("nometric", "")},
		// The SNMP part has a row for this ifIndex, but the interface state
		// engine skips an index this large, so nothing would drive the binding.
		{"hugeifindex", hwPort("hugeifindex", maxResourceIfIndex+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dev.resources.Hardware = []HardwareComponent{tc.c}
			err := validateHardwareInventory("cisco_ios.json", dev.resources)
			if err == nil || !strings.Contains(err.Error(), tc.c.Name) {
				t.Fatalf("err = %v, want an error naming %q", err, tc.c.Name)
			}
		})
	}
}

// An empty name has nothing to quote, so the error names the index.
func TestHardwareLoadRejectsEmptyName(t *testing.T) {
	dev := hardwareDevice(t, []HardwareComponent{
		{Name: "chassis", Class: "iana-hardware:chassis"},
		{Class: "iana-hardware:port"},
	})
	err := validateHardwareInventory("cisco_ios.json", dev.resources)
	if err == nil || !strings.Contains(err.Error(), "index 1") {
		t.Fatalf("err = %v, want an error naming index 1", err)
	}
}

func TestHardwareLoadAllowsRepeatedName(t *testing.T) {
	dev := hardwareDevice(t, nil)
	dev.resources.Hardware = []HardwareComponent{
		{Name: "network", Class: "iana-hardware:container"},
		{Name: "network", Class: "iana-hardware:container"},
		hwPort("port-1", 1),
	}
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	if err := validateHardwareInventory("cisco_ios.json", dev.resources); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if n := strings.Count(buf.String(), `"network"`); n != 1 {
		t.Fatalf("log names network %d times, want 1:\n%s", n, buf.String())
	}
}

// TestHardwareLoadRejectsRepeatedBoundName pins that a binding names one
// component: a bound component whose name is repeated anywhere in the
// inventory fails the load, whichever copy carries the binding.
func TestHardwareLoadRejectsRepeatedBoundName(t *testing.T) {
	dev := hardwareDevice(t, nil)
	for _, tc := range []struct {
		name string
		hw   []HardwareComponent
	}{
		{"two bound ports", []HardwareComponent{hwPort("eth0", 1), hwPort("eth0", 2)}},
		{"bound port then unbound", []HardwareComponent{hwPort("eth0", 1), {Name: "eth0", Class: "iana-hardware:port"}}},
		{"unbound then bound sensor", []HardwareComponent{{Name: "eth0", Class: "iana-hardware:port"}, hwSensor("eth0", "cpu")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dev.resources.Hardware = tc.hw
			var buf bytes.Buffer
			prev := log.Writer()
			log.SetOutput(&buf)
			defer log.SetOutput(prev)
			err := validateHardwareInventory("cisco_ios.json", dev.resources)
			if err == nil || !strings.Contains(err.Error(), `"eth0"`) || !strings.Contains(err.Error(), "repeated") {
				t.Fatalf("err = %v, want an error naming the repeated bound component eth0", err)
			}
			if buf.Len() != 0 {
				t.Errorf("a refused inventory logged a warning:\n%s", buf.String())
			}
		})
	}
}

func TestHardwareAtBindings(t *testing.T) {
	dev := hardwareDevice(t, []HardwareComponent{
		hwPort("down", 3), hwPort("up", 1),
		{Name: "static", Class: "iana-hardware:port", State: &HardwareState{OperState: "testing"}},
		hwSensor("temp", "temperature"), hwSensor("cpu", "cpu"),
	})
	st := dev.metricsCycler.ifCounters.Load().State()
	if res, _ := st.SetLinkState(3, OperDown); res != LinkMovedVisible {
		t.Fatalf("SetLinkState(3, down) = %v", res)
	}
	at := dev.metricsCycler.boot.Instant().Add(5*metricsPointInterval + time.Second)
	got := hardwareAt(dev, at)
	if len(got) != 5 {
		t.Fatalf("got %d readings, want 5", len(got))
	}
	for i, want := range []string{"disabled", "enabled", "", "", ""} {
		if got[i].OperState != want {
			t.Errorf("%s OperState = %q, want %q", got[i].Name, got[i].OperState, want)
		}
	}
	if got[2].State.OperState != "testing" {
		t.Errorf("unbound port lost its static oper-state: %+v", got[2].State)
	}
	p := metricsPointAt(at.Sub(dev.metricsCycler.boot.Instant()))
	if want := dev.metricsCycler.GetTemperature(p); got[3].SensorValue != want {
		t.Errorf("temperature = %q, want %q", got[3].SensorValue, want)
	}
	if want := dev.metricsCycler.GetCPUPercent(p); got[4].SensorValue != want {
		t.Errorf("cpu = %q, want %q", got[4].SensorValue, want)
	}
	if !got[3].ValueTimestamp.Equal(at) || !got[4].ValueTimestamp.Equal(at) {
		t.Errorf("ValueTimestamp = %v, %v; want %v", got[3].ValueTimestamp, got[4].ValueTimestamp, at)
	}
	if hardwareAt(hardwareDevice(t, nil), at) != nil {
		t.Error("a device type with no hardware part must read nil")
	}
}

// Both sensors of one call come from the point of t, whatever the device's
// request clock does meanwhile.
func TestHardwareAtReadsOnePoint(t *testing.T) {
	dev := hardwareDevice(t, []HardwareComponent{hwSensor("temp", "temperature"), hwSensor("cpu", "cpu")})
	mc := dev.metricsCycler
	for k := 0; k < numDataPoints-1; k++ {
		at := mc.boot.Instant().Add(time.Duration(k)*metricsPointInterval + metricsPointInterval/2)
		movingFrom(dev, k)
		got := hardwareAt(dev, at)
		if got[0].SensorValue != mc.GetTemperature(k) || got[1].SensorValue != mc.GetCPUPercent(k) {
			t.Fatalf("point %d: got %q/%q, want %q/%q", k, got[0].SensorValue, got[1].SensorValue,
				mc.GetTemperature(k), mc.GetCPUPercent(k))
		}
	}
}

// TestHardwareGuardIsWiredIntoLoaders fails if a validateHardwareInventory
// call is deleted from a loader. An operator's resource can reach any of the
// four: the two directory loaders and the two single-file loaders. Each case
// has a positive control, so a loader that refused every fixture would fail.
func TestHardwareGuardIsWiredIntoLoaders(t *testing.T) {
	const (
		slug = "zzhardwarefixture"
		snmp = `"snmp":[{"oid":"1.3.6.1.2.1.1.5.0","response":"router-1"}]`
		bad  = `"hardware":[{"name":"psu","class":"iana-hardware:widget"}]`
		good = `"hardware":[{"name":"psu","class":"iana-hardware:power-supply"}]`
	)
	write := func(t *testing.T, path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, layout := range []string{"directory", "single-file"} {
		for _, loader := range []string{"LoadResources", "LoadSpecificResources"} {
			for _, tc := range []struct {
				name, hardware string
				wantErr        bool
			}{{"rejects", bad, true}, {"control", good, false}} {
				t.Run(layout+"/"+loader+"/"+tc.name, func(t *testing.T) {
					t.Chdir(t.TempDir())
					if layout == "directory" {
						dir := filepath.Join("resources", slug)
						write(t, filepath.Join(dir, slug+"_snmp.json"), "{"+snmp+"}")
						write(t, filepath.Join(dir, slug+"_hardware.json"), "{"+tc.hardware+"}")
					} else {
						write(t, filepath.Join("resources", slug+".json"), "{"+snmp+","+tc.hardware+"}")
					}
					sm := &SimulatorManager{resourcesCache: make(map[string]*DeviceResources)}
					var res *DeviceResources
					var err error
					if loader == "LoadResources" {
						err = sm.LoadResources(filepath.Join("resources", slug+".json"))
						res = sm.deviceResources
					} else {
						res, err = sm.LoadSpecificResources(slug + ".json")
					}
					if tc.wantErr {
						if err == nil || !strings.Contains(err.Error(), `"iana-hardware:widget"`) {
							t.Fatalf("err = %v, want the class refusal: is the guard still wired in?", err)
						}
						return
					}
					if err != nil {
						t.Fatalf("control did not load: %v", err)
					}
					if res == nil || len(res.Hardware) != 1 {
						t.Fatalf("control loaded %+v, want one hardware component", res)
					}
				})
			}
		}
	}
}
