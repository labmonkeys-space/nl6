/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"sort"
	"strings"
	"testing"
)

// memoryMetricServes is the meaning and unit each memory metric type serves.
// A vendor OID may carry a type only if its MIB object has the same reading.
var memoryMetricServes = map[MetricOIDType]objectReading{
	MetricMemTotal:   {"total", "kbytes"},
	MetricMemUsed:    {"used", "kbytes"},
	MetricMemFree:    {"free", "kbytes"},
	MetricMemUsedPct: {"used-pct", "percent"},

	MetricPoolUsedBytes32:  {"used", "bytes"},
	MetricPoolFreeBytes32:  {"free", "bytes"},
	MetricPoolTotalBytes32: {"total", "bytes"},
	MetricMemTotalBytes64:  {"total", "bytes"},
	MetricMemUsedBytes64:   {"used", "bytes"},
	MetricMemFreeBytes64:   {"free", "bytes"},
	MetricMemTotalMB:       {"total", "mbytes"},
	MetricMemFreeMB:        {"free", "mbytes"},
}

// notVendorMemoryMetrics lists every metric type that is not a vendor memory
// object, with the reason. A type in neither this map nor memoryMetricServes
// fails TestVendorMemoryOIDsMatchTheirMIB, so a new memory type cannot be
// skipped by accident.
var notVendorMemoryMetrics = map[MetricOIDType]string{
	MetricCPUPercent:    "CPU, not memory",
	MetricTemperature:   "temperature, not memory",
	MetricHrStorageSize: "HOST-RESOURCES-MIB, held by TestHrStorageSizeAndUsedFitTheirUnits",
	MetricHrStorageUsed: "HOST-RESOURCES-MIB, held by TestHrStorageSizeAndUsedFitTheirUnits",
	MetricHrMemorySize:  "HOST-RESOURCES-MIB hrMemorySize.0, held by its own tests",
	MetricGPUUtil:       "GPU, not host memory",
	MetricGPUMemUsed:    "GPU VRAM under nl6's invented NVIDIA arc, not host memory",
	MetricGPUMemTotal:   "GPU VRAM under nl6's invented NVIDIA arc, not host memory",
	MetricGPUTemp:       "GPU, not host memory",
	MetricGPUPower:      "GPU, not host memory",
	MetricGPUFanSpeed:   "GPU, not host memory",
	MetricGPUClockSM:    "GPU, not host memory",
	MetricGPUClockMem:   "GPU clock, not host memory",
}

var memoryVocabulary = vendorObjectVocabulary{
	units:    words("bytes", "kbytes", "mbytes", "percent", "hrunits"),
	meanings: words("total", "used", "free", "used-pct", "none"),
	kinds:    words("scalar", "column"),
}

// TestVendorMemoryOIDsMatchTheirMIB: every vendor OID served as a memory
// metric serves what its MIB object means, in the object's unit. The MIB
// readings live in testdata/mibs/vendor_memory_objects.tsv, each with the URL
// of the file read.
func TestVendorMemoryOIDsMatchTheirMIB(t *testing.T) {
	mib := loadVendorObjects(t, "vendor_memory_objects.tsv", memoryVocabulary)

	profiles := make([]string, 0, len(vendorOIDs))
	for rf := range vendorOIDs {
		profiles = append(profiles, rf)
	}
	sort.Strings(profiles)

	checked := 0
	for _, rf := range profiles {
		for oid, typ := range vendorOIDs[rf] {
			serves, isMemory := memoryMetricServes[typ]
			if !isMemory {
				if _, classified := notVendorMemoryMetrics[typ]; !classified {
					t.Errorf("%s maps %s to metric type %d, which is in neither memoryMetricServes nor "+
						"notVendorMemoryMetrics. Classify it", rf, oid, typ)
				}
				continue
			}
			checked++
			obj, ok := mib[oid]
			if !ok {
				t.Errorf("%s maps %s to a memory metric, but vendor_memory_objects.tsv has no MIB "+
					"reading for it. Read the object's definition and add its row", rf, oid)
				continue
			}
			if obj.meaning == "none" {
				t.Errorf("%s maps %s to a memory metric, but by its MIB it is not the device's "+
					"memory (see the row's notes in vendor_memory_objects.tsv)", rf, oid)
				continue
			}
			if obj.objectReading != serves {
				t.Errorf("%s maps %s to a type serving %s in %s, but the MIB object is %s in %s",
					rf, oid, serves.meaning, serves.unit, obj.meaning, obj.unit)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no vendor OID maps to a memory metric, so this test checked nothing")
	}
}

// TestVendorMemoryColumnsAnswerAtATableRow: every vendor OID served as a
// memory metric sits at an instance its object has. A scalar answers at .0
// only. A column answers at a row index, and .0 is no row, so a poller walking
// the table never finds the value.
func TestVendorMemoryColumnsAnswerAtATableRow(t *testing.T) {
	mib := loadVendorObjects(t, "vendor_memory_objects.tsv", memoryVocabulary)

	checked := 0
	for rf, oids := range vendorOIDs {
		for oid, typ := range oids {
			if _, isMemory := memoryMetricServes[typ]; !isMemory {
				continue
			}
			obj, ok := mib[oid]
			if !ok || obj.kind == "-" {
				continue // TestVendorMemoryOIDsMatchTheirMIB names it
			}
			checked++
			if problem := instanceProblem(oid, obj.kind, obj.instance); problem != "" {
				t.Errorf("%s %s: %s", rf, oid, problem)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no vendor OID maps to a memory metric, so this test checked nothing")
	}
}

// TestHuaweiMemoryRowIsAModule: every Huawei memory OID sits on a
// hwEntityStateEntry row whose entity the profile declares as a module(9) in
// entPhysicalTable. hwEntityStateEntry is indexed by entPhysicalIndex, so a row
// with no matching entity is a row no real device carries.
func TestHuaweiMemoryRowIsAModule(t *testing.T) {
	const profile = "huawei_ne8000.json"
	const stateEntry = ".1.3.6.1.4.1.2011.5.25.31.1.1.1.1."
	const physicalClass = ".1.3.6.1.2.1.47.1.1.1.1.5."
	sm := &SimulatorManager{resourcesCache: make(map[string]*DeviceResources)}
	res, err := sm.LoadSpecificResources(profile)
	if err != nil {
		t.Fatalf("LoadSpecificResources(%s): %v", profile, err)
	}
	classOf := map[string]string{}
	for _, r := range res.SNMP {
		if oid := normaliseResourceOID(r.OID); strings.HasPrefix(oid, physicalClass) {
			classOf[strings.TrimPrefix(oid, physicalClass)] = r.Response
		}
	}
	checked := 0
	for oid, typ := range vendorOIDs[profile] {
		if _, isMemory := memoryMetricServes[typ]; !isMemory || !strings.HasPrefix(oid, stateEntry) {
			continue
		}
		checked++
		column, instance, _ := strings.Cut(strings.TrimPrefix(oid, stateEntry), ".")
		if got := classOf[instance]; got != "9" {
			t.Errorf("%s %s (column %s): entPhysicalClass.%s is %q, want module(9)",
				profile, oid, column, instance, got)
		}
	}
	if checked == 0 {
		t.Fatalf("%s maps no hwEntityStateEntry memory OID, so this test checked nothing", profile)
	}
}

// TestVendorMemoryObjectsGoOutAtTheirMIBSyntax: every vendor OID served as a
// memory metric goes on the wire with the tag of the SYNTAX its MIB declares.
func TestVendorMemoryObjectsGoOutAtTheirMIBSyntax(t *testing.T) {
	requireWireTagsMatchMIBSyntax(t, loadVendorObjects(t, "vendor_memory_objects.tsv", memoryVocabulary), memoryMetricServes)
}
