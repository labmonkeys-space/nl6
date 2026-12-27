/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

// Command walk-profile turns a sanitised SNMP walk into a resource file nl6
// loads. A model is a directory holding walk.jsonl (the objects), allow.json
// (the subtrees the walk may carry, each with its reason) and provenance.json
// (where the walk comes from). Run it through `make gen-walk-profile`.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const usage = "usage: walk-profile render -models <dir> -resources <dir> [-report <file>]"

// maxNamedOverlaps is how many overlapping OIDs an error names.
const maxNamedOverlaps = 10

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run returns the exit code: 0, 1 when the command fails, or 2 when the command
// line is wrong.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "render" {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	flags := flag.NewFlagSet("walk-profile render", flag.ContinueOnError)
	flags.SetOutput(stderr)
	models := flags.String("models", "", "directory with one subdirectory per model")
	resources := flags.String("resources", "", "resource directory of nl6, with one subdirectory per profile")
	report := flags.String("report", "", "file for the list of dropped rows and notes (default: standard output)")
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if *models == "" || *resources == "" || flags.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	if err := renderCommand(*models, *resources, *report, stdout); err != nil {
		_, _ = fmt.Fprintln(stderr, "walk-profile:", err)
		return 1
	}
	return 0
}

// renderCommand renders every model, and writes nothing when one of them fails.
// The report goes out before the parts, so that no part is written without the
// list of what it leaves out.
func renderCommand(modelsDir, resourcesDir, reportPath string, stdout io.Writer) error {
	parts, report, err := renderAll(modelsDir, resourcesDir)
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		if _, err := fmt.Fprintln(stdout, "no models"); err != nil {
			return err
		}
	}
	if reportPath != "" {
		// Not a rename: the path may be a device or a link.
		err = os.WriteFile(reportPath, report, 0o600)
	} else {
		_, err = stdout.Write(report)
	}
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(parts)) {
		if err := writePart(filepath.Join(resourcesDir, name), parts[name]); err != nil {
			return err
		}
	}
	return nil
}

// renderAll renders each subdirectory of modelsDir, or link to a directory,
// except one whose name starts with a dot. It returns the parts by their path
// under resourcesDir, and the reports in the order of the models, each under a
// line that names its model.
func renderAll(modelsDir, resourcesDir string) (map[string][]byte, []byte, error) {
	entries, err := os.ReadDir(modelsDir) // sorted by name
	if err != nil {
		return nil, nil, err
	}
	rules, err := LoadRules()
	if err != nil {
		return nil, nil, err
	}
	tables, err := LoadMIBTables()
	if err != nil {
		return nil, nil, err
	}
	parts := map[string][]byte{}
	var report bytes.Buffer
	for _, e := range entries {
		slug := e.Name()
		if strings.HasPrefix(slug, ".") {
			continue
		}
		info, err := os.Stat(filepath.Join(modelsDir, slug)) // follows a link
		if err != nil {
			return nil, nil, err
		}
		if !info.IsDir() {
			continue
		}
		res, err := renderModel(filepath.Join(modelsDir, slug), filepath.Join(resourcesDir, slug), rules, tables)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", slug, err)
		}
		if parts[filepath.Join(slug, PartName(slug))], err = MarshalPart(slug, res.Rows); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", slug, err)
		}
		fmt.Fprintf(&report, "model\t%s\n", slug)
		report.Write(FormatReport(res))
	}
	return parts, report.Bytes(), nil
}

// renderModel renders one model. It refuses a model that leaves no row to serve,
// since nl6 does not load a profile without one, and a model whose OIDs or
// interfaces clash with the other parts of the profile it joins.
func renderModel(modelDir, profileDir string, r *Rules, t *MIBTables) (*Result, error) {
	m, err := LoadModel(modelDir)
	if err != nil {
		return nil, err
	}
	res, err := Render(m, r, t)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, fmt.Errorf("no row left to serve (rows dropped: %d): %s", len(res.Dropped), reasonCounts(res.Dropped))
	}
	ownPart := PartName(m.Prov.Slug)
	overlaps, err := overlapping(profileDir, ownPart, res.Rows)
	if err != nil {
		return nil, err
	}
	if len(overlaps) > 0 {
		return nil, fmt.Errorf("another part of the profile has %d OIDs of this one, the first ones: %s",
			len(overlaps), strings.Join(overlaps[:min(len(overlaps), maxNamedOverlaps)], ", "))
	}
	other, err := otherInterface(profileDir, ownPart, res.Rows)
	if err != nil {
		return nil, err
	}
	if other != "" {
		return nil, fmt.Errorf("the model has interfaces and another part of the profile has some too: %s", other)
	}
	return res, nil
}

// reasonCounts lists each reason with the number of rows dropped for it, in
// alphabetical order.
func reasonCounts(dropped []Dropped) string {
	counts := map[string]int{}
	for _, d := range dropped {
		counts[d.Reason]++
	}
	var out []string
	for _, reason := range slices.Sorted(maps.Keys(counts)) {
		out = append(out, fmt.Sprintf("%s (%d)", reason, counts[reason]))
	}
	return strings.Join(out, ", ")
}
