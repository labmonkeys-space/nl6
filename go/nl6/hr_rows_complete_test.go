/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The rules of nl6#1086 for a HOST-RESOURCES-MIB row, as the maintainer set
// them: a served hrStorageEntry row carries columns 1 to 6
// (hrStorageAllocationFailures is optional), a served hrDeviceEntry row carries
// Index, Type and Descr, and a served hrProcessorLoad.N needs hrDeviceTable
// row N of type hrDeviceProcessor. These are what a collector reads: OpenNMS
// collects storage columns 2 to 6 and keeps a device row only when its type is
// hrDeviceProcessor. Full hrMIBCompliance is out of scope.

const (
	hrStorageEntryPrefix   = ".1.3.6.1.2.1.25.2.3.1."
	hrDeviceEntryPrefix    = ".1.3.6.1.2.1.25.3.2.1."
	hrProcessorLoadPrefix  = ".1.3.6.1.2.1.25.3.3.1.2."
	hrDeviceTypePrefix     = ".1.3.6.1.2.1.25.3.2.1.2."
	hrDeviceProcessorValue = "1.3.6.1.2.1.25.3.1.3"
)

var (
	hrStorageRequiredColumns = []int{1, 2, 3, 4, 5, 6}
	hrDeviceRequiredColumns  = []int{1, 2, 3}
)

// hrRowCounts is how many rows of each kind hostResRowGaps looked at, so a
// caller can tell a clean corpus from an empty one.
type hrRowCounts struct{ storage, device, processor int }

// hostResRowGaps checks one profile. served maps every OID the profile serves,
// with a leading dot, to its static value, or to "" for an OID only the metric
// engine serves. It returns one line per gap.
func hostResRowGaps(served map[string]string) ([]string, hrRowCounts) {
	var gaps []string
	var n hrRowCounts
	rows := func(prefix string) map[int]map[int]bool {
		out := map[int]map[int]bool{}
		for oid := range served {
			rest, ok := strings.CutPrefix(oid, prefix)
			if !ok {
				continue
			}
			col, idx, ok := strings.Cut(rest, ".")
			c, err1 := strconv.Atoi(col)
			i, err2 := strconv.Atoi(idx)
			if !ok || err1 != nil || err2 != nil {
				continue
			}
			if out[i] == nil {
				out[i] = map[int]bool{}
			}
			out[i][c] = true
		}
		return out
	}
	check := func(table, prefix string, required []int) int {
		r := rows(prefix)
		idxs := make([]int, 0, len(r))
		for i := range r {
			idxs = append(idxs, i)
		}
		sort.Ints(idxs)
		for _, i := range idxs {
			var missing []string
			for _, c := range required {
				if !r[i][c] {
					missing = append(missing, strconv.Itoa(c))
				}
			}
			if len(missing) > 0 {
				gaps = append(gaps, fmt.Sprintf("%s row %d lacks column(s) %s", table, i, strings.Join(missing, ", ")))
			}
			// Column 1 is the row's own index.
			if v, ok := served[prefix+"1."+strconv.Itoa(i)]; ok && v != strconv.Itoa(i) {
				gaps = append(gaps, fmt.Sprintf("%s row %d has index %q", table, i, v))
			}
		}
		return len(idxs)
	}
	n.storage = check("hrStorageTable", hrStorageEntryPrefix, hrStorageRequiredColumns)
	n.device = check("hrDeviceTable", hrDeviceEntryPrefix, hrDeviceRequiredColumns)

	var loads []int
	for oid := range served {
		if rest, ok := strings.CutPrefix(oid, hrProcessorLoadPrefix); ok {
			if i, err := strconv.Atoi(rest); err == nil {
				loads = append(loads, i)
			}
		}
	}
	sort.Ints(loads)
	for _, i := range loads {
		typ, ok := served[hrDeviceTypePrefix+strconv.Itoa(i)]
		switch {
		case !ok:
			gaps = append(gaps, fmt.Sprintf("hrProcessorLoad.%d has no hrDeviceTable row %d", i, i))
		case strings.TrimPrefix(typ, ".") != hrDeviceProcessorValue:
			gaps = append(gaps, fmt.Sprintf("hrProcessorLoad.%d: hrDeviceType.%d is %q, not hrDeviceProcessor", i, i, typ))
		}
	}
	n.processor = len(loads)
	return gaps, n
}

// TestHostResRowGapsFindsEachGap is the rule's positive control: each kind of
// gap is reported, and a complete set reports none.
func TestHostResRowGapsFindsEachGap(t *testing.T) {
	complete := map[string]string{
		hrStorageEntryPrefix + "1.1": "1", hrStorageEntryPrefix + "2.1": "1.3.6.1.2.1.25.2.1.2",
		hrStorageEntryPrefix + "3.1": "Physical memory", hrStorageEntryPrefix + "4.1": "1024",
		hrStorageEntryPrefix + "5.1": "", hrStorageEntryPrefix + "6.1": "",
		hrDeviceEntryPrefix + "1.1": "1", hrDeviceEntryPrefix + "2.1": hrDeviceProcessorValue,
		hrDeviceEntryPrefix + "3.1": "x86 CPU",
		hrProcessorLoadPrefix + "1": "",
	}
	if gaps, n := hostResRowGaps(complete); len(gaps) != 0 || n != (hrRowCounts{1, 1, 1}) {
		t.Fatalf("complete rows: gaps %q, counts %+v, want none and {1 1 1}", gaps, n)
	}
	// Every required column, dropped in turn, must be reported: a rule that
	// stopped requiring one would otherwise pass, since the shipped data is
	// complete. The columns are written out here rather than read from
	// hrStorageRequiredColumns and hrDeviceRequiredColumns, so a column
	// removed from those lists is still dropped and still expected.
	for _, tbl := range []struct {
		name, prefix string
		required     []int
	}{
		{"hrStorageTable", hrStorageEntryPrefix, []int{1, 2, 3, 4, 5, 6}},
		{"hrDeviceTable", hrDeviceEntryPrefix, []int{1, 2, 3}},
	} {
		for _, c := range tbl.required {
			served := map[string]string{}
			for k, v := range complete {
				served[k] = v
			}
			delete(served, tbl.prefix+strconv.Itoa(c)+".1")
			gaps, _ := hostResRowGaps(served)
			if want := fmt.Sprintf("%s row 1 lacks column(s) %d", tbl.name, c); !strings.Contains(strings.Join(gaps, "\n"), want) {
				t.Errorf("dropping %s column %d: gaps %q do not report %q", tbl.name, c, gaps, want)
			}
		}
	}
	for _, tc := range []struct {
		name, drop, set, value, want string
	}{
		{"storage type", hrStorageEntryPrefix + "2.1", "", "", "hrStorageTable row 1 lacks column(s) 2"},
		{"storage size", hrStorageEntryPrefix + "5.1", "", "", "hrStorageTable row 1 lacks column(s) 5"},
		{"device descr", hrDeviceEntryPrefix + "3.1", "", "", "hrDeviceTable row 1 lacks column(s) 3"},
		{"storage index", "", hrStorageEntryPrefix + "1.1", "2", `hrStorageTable row 1 has index "2"`},
		{"processor row", hrDeviceEntryPrefix + "2.1", "", "", "hrProcessorLoad.1 has no hrDeviceTable row 1"},
		{"processor type", "", hrDeviceEntryPrefix + "2.1", "1.3.6.1.2.1.25.3.1.12", "not hrDeviceProcessor"},
	} {
		served := map[string]string{}
		for k, v := range complete {
			served[k] = v
		}
		if tc.drop != "" {
			delete(served, tc.drop)
		}
		if tc.set != "" {
			served[tc.set] = tc.value
		}
		gaps, _ := hostResRowGaps(served)
		if !strings.Contains(strings.Join(gaps, "\n"), tc.want) {
			t.Errorf("%s: gaps %q do not report %q", tc.name, gaps, tc.want)
		}
	}
}

// TestShippedHostResourcesRowsAreComplete applies the rules to every shipped
// profile. An OID the metric map serves counts as served, so a row the engine
// alone answers cannot slip through (nl6#1086 found two).
func TestShippedHostResourcesRowsAreComplete(t *testing.T) {
	byProfile := map[string]map[string]string{}
	for _, e := range shippedSNMPEntries(t) {
		if byProfile[e.Profile] == nil {
			byProfile[e.Profile] = map[string]string{}
		}
		byProfile[e.Profile][e.OID] = e.Value
	}
	var total hrRowCounts
	for _, profile := range shippedProfileNames(t) {
		served := byProfile[profile]
		if served == nil {
			served = map[string]string{}
		}
		for oid := range GetMetricOIDs(profile) {
			if _, ok := served[oid]; !ok {
				served[oid] = ""
			}
		}
		gaps, n := hostResRowGaps(served)
		for _, g := range gaps {
			t.Errorf("%s: %s", profile, g)
		}
		total.storage += n.storage
		total.device += n.device
		total.processor += n.processor
	}
	// arista_7280r3 1, dell_poweredge_r750 1, hpe_proliant_dl380 2 and the
	// three NVIDIA profiles 2 each; 10 devices on each NVIDIA profile and one
	// on Arista, palo_alto_pa3220 and ibm_power_s922; hrProcessorLoad.1 on
	// those five profiles. The vendor CPU and temperature audit moved Palo Alto
	// and IBM to hrProcessorLoad.1 and added their device row: +2 and +2.
	if want := (hrRowCounts{storage: 10, device: 33, processor: 6}); total != want {
		t.Errorf("checked %+v rows across the shipped profiles, want %+v", total, want)
	}
}
