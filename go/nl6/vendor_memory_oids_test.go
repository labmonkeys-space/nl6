/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bufio"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// memoryObjectReading is what a vendor MIB says one memory object holds.
type memoryObjectReading struct {
	meaning string // total | used | free | used-pct | none
	unit    string // bytes | kbytes | mbytes | percent | hrunits, or "-"
}

// vendorMemoryObject is one row of vendor_memory_objects.tsv: what the object
// holds and the SYNTAX its MIB declares.
type vendorMemoryObject struct {
	memoryObjectReading
	syntax string // the MIB SYNTAX as written, range included, or "-"
}

// memoryMetricServes is the meaning and unit each memory metric type serves.
// A vendor OID may carry a type only if its MIB object has the same reading.
var memoryMetricServes = map[MetricOIDType]memoryObjectReading{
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

var (
	memoryUnits    = map[string]bool{"bytes": true, "kbytes": true, "mbytes": true, "percent": true, "hrunits": true}
	memoryMeanings = map[string]bool{"total": true, "used": true, "free": true, "used-pct": true, "none": true}
)

// loadVendorMemoryObjects reads testdata/mibs/vendor_memory_objects.tsv, keyed
// by instance OID. It fails on a malformed row or a word outside the
// vocabulary, so a typo cannot slip past the comparison as a mismatch.
func loadVendorMemoryObjects(t *testing.T) map[string]vendorMemoryObject {
	t.Helper()
	path := filepath.Join("testdata", "mibs", "vendor_memory_objects.tsv")
	f, err := os.Open(path) // #nosec G304 -- test-only, fixed repo path
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()

	rows := map[string]vendorMemoryObject{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		c := strings.Split(line, "\t")
		if len(c) != 7 {
			t.Fatalf("%s: malformed row %q (want 7 tab-separated columns)", path, line)
		}
		oid, syntax, unit, meaning := c[0], c[3], c[4], c[5]
		if !memoryMeanings[meaning] {
			t.Fatalf("%s: %s has meaning %q, not one of total|used|free|used-pct|none", path, oid, meaning)
		}
		if unit == "-" && meaning != "none" {
			t.Fatalf("%s: %s means %s but has no unit", path, oid, meaning)
		}
		if unit != "-" && !memoryUnits[unit] {
			t.Fatalf("%s: %s has unit %q, not one of bytes|kbytes|mbytes|percent|hrunits", path, oid, unit)
		}
		if _, dup := rows[oid]; dup {
			t.Fatalf("%s: %s appears twice", path, oid)
		}
		rows[oid] = vendorMemoryObject{memoryObjectReading{meaning: meaning, unit: unit}, syntax}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return rows
}

// TestVendorMemoryOIDsMatchTheirMIB: every vendor OID served as a memory
// metric serves what its MIB object means, in the object's unit. The MIB
// readings live in testdata/mibs/vendor_memory_objects.tsv, each with the URL
// of the file read.
func TestVendorMemoryOIDsMatchTheirMIB(t *testing.T) {
	mib := loadVendorMemoryObjects(t)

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
			if obj.memoryObjectReading != serves {
				t.Errorf("%s maps %s to a type serving %s in %s, but the MIB object is %s in %s",
					rf, oid, serves.meaning, serves.unit, obj.meaning, obj.unit)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no vendor OID maps to a memory metric, so this test checked nothing")
	}
}

// syntaxTags maps the base word of a MIB SYNTAX to the tag a value of that
// syntax goes on the wire with.
var syntaxTags = map[string]byte{
	"INTEGER":       ASN1_INTEGER,
	"Integer32":     ASN1_INTEGER,
	"Unsigned32":    ASN1_GAUGE32,
	"Gauge32":       ASN1_GAUGE32,
	"Gauge":         ASN1_GAUGE32,
	"Counter64":     ASN1_COUNTER64,
	"DisplayString": ASN1_OCTET_STRING,
}

// pendingRemap names the vendor memory mappings that do not go out at their
// MIB syntax yet. The Extreme pair is DisplayString in its MIB but served as a
// number; the follow-up remaps extreme_vsp4450 to RAPID-CITY and deletes this
// set. It must name nothing else.
var pendingRemap = map[string]bool{
	".1.3.6.1.4.1.1916.1.32.2.2.1.2.1": true, // extremeMemoryMonitorSystemTotal
	".1.3.6.1.4.1.1916.1.32.2.2.1.3.1": true, // extremeMemoryMonitorSystemFree
}

// TestVendorMemoryObjectsGoOutAtTheirMIBSyntax: every vendor OID served as a
// memory metric goes on the wire with the tag of the SYNTAX its MIB declares.
// The value is served through the production path, so a missing or wrong
// oidTypeTable row fails here.
func TestVendorMemoryObjectsGoOutAtTheirMIBSyntax(t *testing.T) {
	mib := loadVendorMemoryObjects(t)

	profiles := make([]string, 0, len(vendorOIDs))
	for rf := range vendorOIDs {
		profiles = append(profiles, rf)
	}
	sort.Strings(profiles)

	checked := 0
	remapSeen := map[string]bool{}
	for _, rf := range profiles {
		var srv *SNMPServer
		for oid, typ := range vendorOIDs[rf] {
			if _, isMemory := memoryMetricServes[typ]; !isMemory {
				continue
			}
			obj, ok := mib[oid]
			if !ok {
				continue // TestVendorMemoryOIDsMatchTheirMIB names it
			}
			if pendingRemap[oid] {
				remapSeen[oid] = true
				continue
			}
			// Strip a trailing range, "(0..100)" or "(SIZE(0..8))".
			word, _, _ := strings.Cut(obj.syntax, " ")
			want, known := syntaxTags[word]
			if !known {
				t.Errorf("%s %s has MIB syntax %q, whose base word %q has no tag in syntaxTags",
					rf, oid, obj.syntax, word)
				continue
			}
			if srv == nil {
				srv = deviceForProfileWithMetrics(t, rf)
			}
			value := srv.findResponse(oid)
			enc := encodeTypedValue(oid, value)
			if len(enc) == 0 || enc[0] != want {
				t.Errorf("%s %s (%s) = %q goes on the wire as % X, want tag 0x%02X (%s)",
					rf, oid, obj.syntax, value, enc, want, snmpTypeName(want))
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("no vendor OID maps to a memory metric, so this test checked nothing")
	}
	for oid := range pendingRemap {
		if !remapSeen[oid] {
			t.Errorf("pendingRemap names %s, which no profile maps to a memory metric any more. Delete it", oid)
		}
	}
}
