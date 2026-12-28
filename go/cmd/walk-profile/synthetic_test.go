/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"flag"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write the golden files of the synthetic model")

// TestSyntheticRendersGolden renders a model with a row for each rule and
// compares the part and the report with the committed ones. Read every line that
// -update changes: a golden file is what the rules say, not what the tool wrote.
func TestSyntheticRendersGolden(t *testing.T) {
	const golden = "testdata/synthetic.golden"
	parts, report, err := renderAll("testdata/synthetic", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outputs := maps.Clone(parts)
	outputs["report.txt"] = report
	names := slices.Sorted(maps.Keys(outputs))
	checkEqual(t, "outputs", names, []string{filepath.Join("example_router", PartName("example_router")), "report.txt"})
	for _, name := range names {
		path := filepath.Join(golden, name)
		if *update {
			writeTestFile(t, path, string(outputs[name]))
		}
		got, want := strings.Split(string(outputs[name]), "\n"), strings.Split(readFile(t, path), "\n")
		for i := range max(len(got), len(want)) {
			if i >= len(got) || i >= len(want) || got[i] != want[i] {
				t.Errorf("%s differs from line %d on\n got %q\nwant %q\n"+
					"If the change is wanted, run go test ./cmd/walk-profile/ -run TestSyntheticRendersGolden -update and read each changed line.",
					path, i+1, got[i:min(i+3, len(got))], want[i:min(i+3, len(want))])
				break
			}
		}
	}
}

// A model with a row outside its allow list stops the run before any file. The
// row is under mib-2.10 and the list has mib-2.1, so text alone would accept it.
func TestInvalidModelFails(t *testing.T) {
	resources := t.TempDir()
	const want = "outside_allow: walk.jsonl line 2: OID .1.3.6.1.2.1.10.7.2.1.19.1 is not covered by allow.json"
	if parts, report, err := renderAll("testdata/invalid", resources); err == nil || err.Error() != want || parts != nil || report != nil {
		t.Errorf("renderAll = %v, %q, %v, want the error %q", parts, report, err, want)
	}
	var stdout, stderr bytes.Buffer
	args := []string{"render", "-models", "testdata/invalid", "-resources", resources, "-report", filepath.Join(resources, "report.txt")}
	if code := run(args, &stdout, &stderr); code != 1 || stdout.Len() > 0 || !strings.Contains(stderr.String(), want) {
		t.Errorf("run = %d, stdout %q, stderr %q", code, &stdout, &stderr)
	}
	checkEqual(t, "files", filesUnder(t, resources), nil)
}
