/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"sort"
	"strconv"
	"testing"
)

// cpuTempMetricServes is the meaning and unit each CPU and temperature metric
// type serves. A vendor OID may carry a type only if its MIB object has the
// same reading. The GPU types are out of scope: their objects are nl6's own
// invention, and no MIB defines them.
var cpuTempMetricServes = map[MetricOIDType]objectReading{
	MetricCPUPercent:        {"cpu-pct", "percent"},
	MetricTemperature:       {"temperature", "celsius"},
	MetricTemperatureTenths: {"temperature", "deci-celsius"},
}

var cpuTempVocabulary = vendorObjectVocabulary{
	units:    words("percent", "celsius", "deci-celsius"),
	meanings: words("cpu-pct", "temperature", "none"),
	kinds:    words("scalar", "column", "column0"),
}

func loadVendorCPUTempObjects(t *testing.T) map[string]vendorObject {
	t.Helper()
	return loadVendorObjects(t, "vendor_cpu_temp_objects.tsv", cpuTempVocabulary)
}

// TestVendorCPUTempOIDsMatchTheirMIB: every vendor OID served as a CPU or
// temperature metric serves what its MIB object means, in the object's unit.
// The MIB readings live in testdata/mibs/vendor_cpu_temp_objects.tsv, each with
// the URL of the file read.
func TestVendorCPUTempOIDsMatchTheirMIB(t *testing.T) {
	mib := loadVendorCPUTempObjects(t)

	profiles := make([]string, 0, len(vendorOIDs))
	for rf := range vendorOIDs {
		profiles = append(profiles, rf)
	}
	sort.Strings(profiles)

	checked := 0
	for _, rf := range profiles {
		for oid, typ := range vendorOIDs[rf] {
			serves, ok := cpuTempMetricServes[typ]
			if !ok {
				continue
			}
			checked++
			obj, ok := mib[oid]
			if !ok {
				t.Errorf("%s maps %s to a CPU or temperature metric, but vendor_cpu_temp_objects.tsv "+
					"has no MIB reading for it. Read the object's definition and add its row", rf, oid)
				continue
			}
			if obj.meaning == "none" {
				t.Errorf("%s maps %s to a CPU or temperature metric, but by its MIB it is neither "+
					"(see the row's notes in vendor_cpu_temp_objects.tsv)", rf, oid)
				continue
			}
			if obj.objectReading != serves {
				t.Errorf("%s maps %s to a type serving %s in %s, but the MIB object is %s in %s",
					rf, oid, serves.meaning, serves.unit, obj.meaning, obj.unit)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no vendor OID maps to a CPU or temperature metric, so this test checked nothing")
	}
}

// TestVendorCPUTempColumnsAnswerAtATableRow: every vendor OID served as a CPU
// or temperature metric sits at an instance its object has.
func TestVendorCPUTempColumnsAnswerAtATableRow(t *testing.T) {
	mib := loadVendorCPUTempObjects(t)

	checked := 0
	for rf, oids := range vendorOIDs {
		for oid, typ := range oids {
			if _, ok := cpuTempMetricServes[typ]; !ok {
				continue
			}
			obj, ok := mib[oid]
			if !ok || obj.kind == "-" {
				continue // TestVendorCPUTempOIDsMatchTheirMIB names it
			}
			checked++
			if problem := instanceProblem(oid, obj.kind, obj.instance); problem != "" {
				t.Errorf("%s %s: %s", rf, oid, problem)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no vendor OID maps to a CPU or temperature metric, so this test checked nothing")
	}
}

// TestDellTemperatureServesTenthsOfADegree: temperatureProbeReading is in
// tenths of a degree Celsius, so a GET on a booted device answers ten times
// the engine's temperature at the point it reads.
func TestDellTemperatureServesTenthsOfADegree(t *testing.T) {
	const profile = "dell_poweredge_r750.json"
	const oid = ".1.3.6.1.4.1.674.10892.5.4.700.20.1.6.1.1" // temperatureProbeReading.1.1, "CPU1 Temp"
	srv := deviceForProfileWithMetrics(t, profile)
	at := srv.readRequest()
	got := srv.findResponseAt(oid, at)
	want := strconv.Itoa(srv.device.metricsCycler.tempPoints[at.point] * 10)
	if got != want {
		t.Errorf("%s GET %s = %q, want %q (10 x the engine's %d degrees Celsius)",
			profile, oid, got, want, srv.device.metricsCycler.tempPoints[at.point])
	}
}

// TestVendorCPUTempObjectsGoOutAtTheirMIBSyntax: every vendor OID served as a
// CPU or temperature metric goes on the wire with the tag of the SYNTAX its
// MIB declares.
func TestVendorCPUTempObjectsGoOutAtTheirMIBSyntax(t *testing.T) {
	requireWireTagsMatchMIBSyntax(t, loadVendorCPUTempObjects(t), cpuTempMetricServes)
}
