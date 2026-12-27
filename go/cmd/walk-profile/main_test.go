/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// addModel writes a model of the given slug and walk into a models directory.
func addModel(t *testing.T, modelsDir, slug, walk string) {
	t.Helper()
	for name, content := range map[string]string{
		"allow.json":      testAllow,
		"walk.jsonl":      walk,
		"provenance.json": strings.Replace(testProv, "example_router", slug, 1),
	} {
		writeTestFile(t, filepath.Join(modelsDir, slug, name), content)
	}
}

// writeTestFile writes a file and the directories above it.
func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// filesUnder lists what a directory holds, itself left out.
func filesUnder(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err == nil && path != dir {
			rel, _ := filepath.Rel(dir, path)
			out = append(out, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var (
	goodWalk = lines(row(oidSysDescr, typeOctets, "6162"), row(oidSysUpTime, typeTimeTicks, "5"))
	badWalk  = lines(row(".1.3.6.1.4.1.9.1.0", typeInteger, "1"))
)

const goodReport = "model\texample_router\ndropped\t" + oidSysUpTime + "\t" + ReasonLiveObject + "\n"

// reportFor is the report of goodWalk in a model of the given slug.
func reportFor(slug string) string {
	return strings.Replace(goodReport, "example_router", slug, 1)
}

// drift returns one line per generated part under resourcesDir that is not what
// modelsDir renders to: missing, different, or left there without a model.
func drift(modelsDir, resourcesDir string) ([]string, error) {
	parts, _, err := renderAll(modelsDir, resourcesDir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(parts)) {
		got, err := os.ReadFile(filepath.Join(resourcesDir, name))
		if err != nil {
			out = append(out, err.Error())
			continue
		}
		if want := parts[name]; !bytes.Equal(got, want) {
			i := 0
			for i < min(len(got), len(want)) && got[i] == want[i] {
				i++
			}
			lo := max(0, i-80)
			out = append(out, fmt.Sprintf("%s differs from the model at byte %d\ncommitted: %q\nrendered:  %q",
				name, i, got[lo:min(len(got), i+80)], want[lo:min(len(want), i+80)]))
		}
	}
	committed, err := filepath.Glob(filepath.Join(resourcesDir, "*", PartName("*")))
	if err != nil {
		return nil, err
	}
	for _, path := range committed {
		name, err := filepath.Rel(resourcesDir, path)
		if err != nil {
			return nil, err
		}
		if _, ok := parts[name]; !ok {
			out = append(out, name+" has no model")
		}
	}
	return out, nil
}

// TestCommittedOutputsMatchModel fails when a generated part was edited by hand
// or a model changed without `make gen-walk-profile`.
func TestCommittedOutputsMatchModel(t *testing.T) {
	if info, err := os.Stat("models"); err != nil || !info.IsDir() {
		t.Fatalf("models is not a directory: %v", err)
	}
	found, err := drift("models", "../../nl6/resources")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range found {
		t.Errorf("%s\nedit go/cmd/walk-profile/models and run make gen-walk-profile", d)
	}
}

// The check above compares nothing while there is no model, so it is held here
// to a model that has drifted.
func TestDriftIsFound(t *testing.T) {
	models, resources := t.TempDir(), t.TempDir()
	addModel(t, models, "example_router", goodWalk)
	part := filepath.Join(resources, "example_router", "example_router_snmp_walk.json")
	check := func(when string, want ...string) {
		t.Helper()
		got, err := drift(models, resources)
		if err != nil {
			t.Fatal(err)
		}
		ok := len(got) == len(want)
		for i := 0; ok && i < len(want); i++ {
			ok = strings.Contains(got[i], want[i])
		}
		if !ok {
			t.Errorf("%s: drift %q, want %q", when, got, want)
		}
	}

	check("not written yet", "example_router_snmp_walk.json")
	if code := run([]string{"render", "-models", models, "-resources", resources}, &bytes.Buffer{}, &bytes.Buffer{}); code != 0 {
		t.Fatalf("render exits %d", code)
	}
	check("just written")
	written := readFile(t, part)
	writeTestFile(t, part, strings.Replace(written, `"ab"`, `"ac"`, 1))
	check("edited by hand", "differs from the model")
	writeTestFile(t, part, written)
	addModel(t, models, "example_router", lines(row(oidSysDescr, typeOctets, "6163")))
	check("model changed", "differs from the model")
	writeTestFile(t, filepath.Join(resources, "gone", "gone_snmp_walk.json"), "{}")
	check("model removed", "differs from the model", "has no model")
}

func TestOverlapRefused(t *testing.T) {
	const part = `{"snmp":[{"oid":".1.3.6.1.2.1.1.7.0","response":"72"},{"oid":"%s","response":"z"}]}`
	cases := []struct {
		name, file, content string
		want                []string // in the error, none for no error
	}{
		{"same OID", "example_router_snmp_1.json", fmt.Sprintf(part, oidSysDescr), []string{oidSysDescr, "example_router_snmp_1.json"}},
		{"without the leading dot", "example_router_snmp_1.json", fmt.Sprintf(part, oidSysDescr[1:]), []string{oidSysDescr, "example_router_snmp_1.json"}},
		{"with a leading zero", "example_router_snmp_1.json", fmt.Sprintf(part, ".1.3.6.1.2.1.1.01.0"), []string{oidSysDescr, "example_router_snmp_1.json"}},
		{"any part name", "extra.json", fmt.Sprintf(part, oidSysDescr), []string{oidSysDescr, "extra.json"}},
		{"key case nl6 accepts", "extra.json", `{"SNMP":[{"OID":"` + oidSysDescr + `"}]}`, []string{oidSysDescr, "extra.json"}},
		{"unreadable part", "extra.json", `{"snmp":[`, []string{"extra.json"}},
		{"other OID", "example_router_snmp_1.json", fmt.Sprintf(part, ".1.3.6.1.2.1.1.4.0"), nil},
		{"OID the walk row was dropped for", "example_router_snmp_1.json", fmt.Sprintf(part, oidSysUpTime), nil},
		{"part without snmp", "example_router_ssh_1.json", `{"ssh":[{"command":"a","response":"b"}]}`, nil},
		{"not a part", "notes.txt", fmt.Sprintf(part, oidSysDescr), nil},
		{"stale output", "example_router_snmp_walk.json", fmt.Sprintf(part, oidSysDescr), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			models, resources := t.TempDir(), t.TempDir()
			addModel(t, models, "example_router", goodWalk)
			writeTestFile(t, filepath.Join(resources, "example_router", c.file), c.content)
			parts, _, err := renderAll(models, resources)
			if c.want == nil {
				if err != nil || len(parts) != 1 {
					t.Errorf("renderAll = %d parts, %v, want one part", len(parts), err)
				}
				return
			}
			if err == nil {
				t.Fatal("no error")
			}
			for _, s := range append(c.want, "example_router: ") {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("error %q does not name %q", err, s)
				}
			}
		})
	}

	t.Run("directory named like a part", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "sub.json", "a.json"), fmt.Sprintf(part, oidSysDescr))
		if got, err := overlapping(dir, "own.json", []Row{{oidSysDescr, "ab"}}); err != nil || len(got) != 0 {
			t.Errorf("overlapping = %v, %v", got, err)
		}
	})
	t.Run("no directory", func(t *testing.T) {
		if got, err := overlapping(filepath.Join(t.TempDir(), "none"), "own.json", []Row{{oidSysDescr, "ab"}}); err != nil || len(got) != 0 {
			t.Errorf("overlapping = %v, %v", got, err)
		}
	})
	t.Run("a long list is cut and counted", func(t *testing.T) {
		models, resources := t.TempDir(), t.TempDir()
		var walk, keys []string
		for i := range 15 {
			oid := fmt.Sprintf(".1.3.6.1.2.1.47.1.1.1.1.2.%d", i+1)
			walk = append(walk, row(oid, typeOctets, "6162"))
			keys = append(keys, `{"oid":"`+oid+`"}`)
		}
		addModel(t, models, "example_router", lines(walk...))
		writeTestFile(t, filepath.Join(resources, "example_router", "a.json"), `{"snmp":[`+strings.Join(keys, ",")+`]}`)
		_, _, err := renderAll(models, resources)
		if err == nil || !strings.Contains(err.Error(), "15 OIDs") || strings.Count(err.Error(), "a.json") != 10 {
			t.Errorf("error %v, want 10 OIDs named out of 15", err)
		}
	})
}

// A profile has one interface set, so a model that brings one is refused where
// another part has one, with or without an equal OID.
func TestSecondInterfaceSetRefused(t *testing.T) {
	withInterface := lines(row(oidIfDescr+"5", typeOctets, "6162"))
	key := func(oid string) string { return `{"snmp":[{"oid":"` + oidSysServices + `"},{"oid":"` + oid + `"}]}` }
	cases := []struct {
		name, walk, file, content string
		oid                       string // in the error, "" for no error
	}{
		{"ifDescr", withInterface, "a.json", key(oidIfDescr + "9"), oidIfDescr + "9"},
		{"ifHCInOctets", withInterface, "a.json", key(oidIfHCIn + "9"), oidIfHCIn + "9"},
		{"without the leading dot", withInterface, "a.json", key(oidIfDescr[1:] + "9"), oidIfDescr + "9"},
		{"the same interface", withInterface, "a.json", key(oidIfDescr + "1"), oidIfDescr + "1"},
		{"another interface column", withInterface, "a.json", key(oidIfMtu + "9"), ""},
		{"a column that shares the text", withInterface, "a.json", key(".1.3.6.1.2.1.2.2.1.20.9"), ""},
		{"stale output", withInterface, "example_router_snmp_walk.json", key(oidIfDescr + "9"), ""},
		{"model without interfaces", goodWalk, "a.json", key(oidIfDescr + "9"), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			models, resources := t.TempDir(), t.TempDir()
			addModel(t, models, "example_router", c.walk)
			writeTestFile(t, filepath.Join(resources, "example_router", c.file), c.content)
			_, _, err := renderAll(models, resources)
			if c.oid == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.oid+" ("+c.file+")") {
				t.Errorf("error %v does not name %s and %s", err, c.oid, c.file)
			}
		})
	}
}

func TestRenderAllNoModels(t *testing.T) {
	models := t.TempDir()
	writeTestFile(t, filepath.Join(models, "README.md"), "a file is not a model")
	writeTestFile(t, filepath.Join(models, ".cache", "notes.md"), "a directory whose name starts with a dot is not a model")
	if err := os.Symlink("gone", filepath.Join(models, ".#README.md")); err != nil { // the lock of an editor
		t.Fatal(err)
	}
	parts, report, err := renderAll(models, t.TempDir())
	if err != nil || len(parts) != 0 || len(report) != 0 {
		t.Errorf("renderAll = %v, %q, %v", parts, report, err)
	}
	if _, _, err := renderAll(filepath.Join(models, "none"), t.TempDir()); err == nil {
		t.Error("a models directory that does not exist gives no error")
	}
}

func TestRenderAllReportsInModelOrder(t *testing.T) {
	models := t.TempDir()
	addModel(t, models, "b_router", goodWalk)
	addModel(t, models, "a_router", lines(row(oidSysDescr, typeOctets, "ff"), row(oidSysServices, typeInteger, "72")))
	addModel(t, models, "c_router", lines(row(oidSysServices, typeInteger, "72")))
	parts, report, err := renderAll(models, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkEqual(t, "parts", slices.Sorted(maps.Keys(parts)), []string{
		filepath.Join("a_router", "a_router_snmp_walk.json"), filepath.Join("b_router", "b_router_snmp_walk.json"),
		filepath.Join("c_router", "c_router_snmp_walk.json"),
	})
	want := "model\ta_router\ndropped\t" + oidSysDescr + "\t" + ReasonBinaryOctets + "\n" +
		reportFor("b_router") + "model\tc_router\n"
	if string(report) != want {
		t.Errorf("report %q, want %q", report, want)
	}
}

// A link to a model directory is a model of the name of the link.
func TestRenderAllFollowsLinks(t *testing.T) {
	link := func(target, path string) {
		t.Helper()
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	elsewhere, models := t.TempDir(), t.TempDir()
	addModel(t, elsewhere, "example_router", goodWalk)
	writeTestFile(t, filepath.Join(elsewhere, "notes.md"), "a file is not a model")
	link(filepath.Join(elsewhere, "example_router"), filepath.Join(models, "example_router"))
	link(filepath.Join(elsewhere, "notes.md"), filepath.Join(models, "README.md"))
	parts, report, err := renderAll(models, t.TempDir())
	if err != nil || len(parts) != 1 || string(report) != goodReport {
		t.Errorf("renderAll = %d parts, %q, %v, want the linked model", len(parts), report, err)
	}

	link(filepath.Join(elsewhere, "gone"), filepath.Join(models, "gone"))
	if _, _, err := renderAll(models, t.TempDir()); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Errorf("with a broken link, renderAll = %v, want an error that names it", err)
	}
}

// The report is written to what the path names: a device stays a device, and a
// link stays a link.
func TestReportPath(t *testing.T) {
	models := t.TempDir()
	addModel(t, models, "example_router", goodWalk)
	renderTo := func(report string) {
		t.Helper()
		var stderr bytes.Buffer
		args := []string{"render", "-models", models, "-resources", t.TempDir(), "-report", report}
		if code := run(args, &bytes.Buffer{}, &stderr); code != 0 {
			t.Errorf("-report %s: exit code %d, %s", report, code, &stderr)
		}
	}

	renderTo(os.DevNull)
	if info, err := os.Stat(os.DevNull); err != nil || info.Mode()&fs.ModeDevice == 0 {
		t.Errorf("%s is no device: %v", os.DevNull, err)
	}

	dir := t.TempDir()
	target, link := filepath.Join(dir, "target.txt"), filepath.Join(dir, "link.txt")
	writeTestFile(t, target, strings.Repeat("a longer report from before\n", 20))
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	renderTo(link)
	if info, err := os.Lstat(link); err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("the link is gone: %v", err)
	}
	if got := readFile(t, target); got != goodReport {
		t.Errorf("target of the link %q, want %q", got, goodReport)
	}
	checkEqual(t, "files", filesUnder(t, dir), []string{"link.txt", "target.txt"})
}

// A part has the mode of nl6's other resource files, whatever was there before.
func TestPartMode(t *testing.T) {
	models := t.TempDir()
	addModel(t, models, "example_router", goodWalk)
	for _, before := range []fs.FileMode{0, 0o600, 0o666} { // 0 for no file
		resources := t.TempDir()
		part := filepath.Join(resources, "example_router", "example_router_snmp_walk.json")
		if before != 0 {
			writeTestFile(t, part, "stale")
			if err := os.Chmod(part, before); err != nil {
				t.Fatal(err)
			}
		}
		args := []string{"render", "-models", models, "-resources", resources}
		if code := run(args, &bytes.Buffer{}, &bytes.Buffer{}); code != 0 {
			t.Fatalf("exit code %d", code)
		}
		info, err := os.Stat(part)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode() != 0o644 {
			t.Errorf("mode %v after %v, want 0644", info.Mode(), before)
		}
	}
}

// Many reasons, so that the order of a map cannot pass by chance.
func TestReasonCountsAreSorted(t *testing.T) {
	var dropped []Dropped
	for _, reason := range strings.Split("hgfedcbah", "") {
		dropped = append(dropped, Dropped{Reason: reason})
	}
	const want = "a (1), b (1), c (1), d (1), e (1), f (1), g (1), h (2)"
	if got := reasonCounts(dropped); got != want {
		t.Errorf("reasonCounts = %q, want %q", got, want)
	}
}

func TestRun(t *testing.T) {
	const partPath = "example_router/example_router_snmp_walk.json"
	longSlug := strings.Repeat("a", 250) // fits a file name, and the part name does not
	cases := []struct {
		name      string
		walks     map[string]string // by slug
		resources map[string]string // files there before the run
		args      func(models, resources, report string) []string
		code      int
		stdout    string
		stderr    string // a part of it
		added     []string
		report    string
	}{
		{name: "no argument", args: func(_, _, _ string) []string { return nil }, code: 2, stderr: "usage:"},
		{name: "unknown command", args: func(m, r, _ string) []string { return []string{"rendr", "-models", m, "-resources", r} }, code: 2, stderr: "usage:"},
		{name: "unknown flag", args: func(m, r, _ string) []string { return []string{"render", "-models", m, "-resources", r, "-x"} }, code: 2, stderr: "-x"},
		{name: "no models flag", args: func(_, r, _ string) []string { return []string{"render", "-resources", r} }, code: 2, stderr: "usage:"},
		{name: "no resources flag", args: func(m, _, _ string) []string { return []string{"render", "-models", m} }, code: 2, stderr: "usage:"},
		{name: "extra argument", walks: map[string]string{"example_router": goodWalk},
			args: func(m, r, _ string) []string { return []string{"render", "-models", m, "-resources", r, "x"} }, code: 2, stderr: "usage:"},
		{name: "help", args: func(_, _, _ string) []string { return []string{"render", "-h"} }, stderr: "-models"},

		{name: "no models", stdout: "no models\n"},
		{name: "one model", walks: map[string]string{"example_router": goodWalk},
			stdout: goodReport, added: []string{"example_router", partPath}},
		{name: "report file", walks: map[string]string{"example_router": goodWalk},
			args: func(m, r, report string) []string {
				return []string{"render", "-models", m, "-resources", r, "-report", report}
			},
			added: []string{"example_router", partPath}, report: goodReport},
		{name: "report that cannot be written", walks: map[string]string{"example_router": goodWalk},
			args: func(m, r, report string) []string {
				return []string{"render", "-models", m, "-resources", r, "-report", filepath.Join(report, "none")}
			}, code: 1, stderr: "none"},
		{name: "one model of two fails", walks: map[string]string{"a_router": goodWalk, "b_router": badWalk},
			code: 1, stderr: "b_router: walk.jsonl line 1"},
		{name: "no row left", walks: map[string]string{"example_router": lines(row(oidSysDescr, typeOctets, "ff"), row(oidSysUpTime, typeTimeTicks, "5"),
			row(".1.3.6.1.2.1.1.5.0", typeOctets, "6162"))},
			code: 1, stderr: "example_router: no row left to serve (rows dropped: 3): " + ReasonBinaryOctets + " (1), " + ReasonLiveObject + " (2)\n"},
		{name: "second interface set", walks: map[string]string{"example_router": lines(row(oidIfDescr+"5", typeOctets, "6162"))},
			resources: map[string]string{"example_router/a.json": `{"snmp":[{"oid":"` + oidIfHCIn + `9"}]}`},
			code:      1, stderr: "a.json"},
		{name: "overlap", walks: map[string]string{"example_router": goodWalk},
			resources: map[string]string{"example_router/a.json": `{"snmp":[{"oid":"` + oidSysDescr + `"}]}`},
			code:      1, stderr: "a.json"},
		// A directory in the place of the part refuses the last step of the write.
		{name: "part that cannot be written", walks: map[string]string{"a_router": goodWalk, "example_router": goodWalk},
			resources: map[string]string{partPath + "/x": ""}, code: 1, stdout: reportFor("a_router") + goodReport,
			stderr: "example_router_snmp_walk.json", added: []string{"a_router", "a_router/a_router_snmp_walk.json"}},
		{name: "new directory whose part cannot be written", walks: map[string]string{longSlug: goodWalk},
			code: 1, stdout: reportFor(longSlug), stderr: "name too long"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			models, resources := t.TempDir(), t.TempDir()
			report := filepath.Join(t.TempDir(), "report.txt")
			for slug, walk := range c.walks {
				addModel(t, models, slug, walk)
			}
			for name, content := range c.resources {
				writeTestFile(t, filepath.Join(resources, name), content)
			}
			before := filesUnder(t, resources)
			args := []string{"render", "-models", models, "-resources", resources}
			if c.args != nil {
				args = c.args(models, resources, report)
			}
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code != c.code {
				t.Errorf("exit code %d, want %d", code, c.code)
			}
			if stdout.String() != c.stdout {
				t.Errorf("stdout %q, want %q", &stdout, c.stdout)
			}
			if !strings.Contains(stderr.String(), c.stderr) || c.stderr == "" && stderr.Len() > 0 {
				t.Errorf("stderr %q, want %q", &stderr, c.stderr)
			}
			want := append(slices.Clone(before), c.added...)
			slices.Sort(want)
			got := filesUnder(t, resources)
			slices.Sort(got)
			checkEqual(t, "files", got, want)
			b, err := os.ReadFile(report)
			if string(b) != c.report || (err == nil) != (c.report != "") {
				t.Errorf("report file %q, %v, want %q", b, err, c.report)
			}
		})
	}

	t.Run("resources directory that does not exist", func(t *testing.T) {
		models, parent := t.TempDir(), t.TempDir()
		addModel(t, models, "example_router", goodWalk)
		args := []string{"render", "-models", models, "-resources", filepath.Join(parent, "none")}
		if code := run(args, &bytes.Buffer{}, &bytes.Buffer{}); code != 1 {
			t.Errorf("exit code %d, want 1", code)
		}
		checkEqual(t, "files", filesUnder(t, parent), nil)
	})

	// The previous part is replaced on success and kept whole on failure.
	t.Run("previous part", func(t *testing.T) {
		models, resources := t.TempDir(), t.TempDir()
		part := filepath.Join(resources, partPath)
		writeTestFile(t, part, "stale")
		args := []string{"render", "-models", models, "-resources", resources}
		addModel(t, models, "example_router", badWalk)
		if code := run(args, &bytes.Buffer{}, &bytes.Buffer{}); code != 1 || readFile(t, part) != "stale" {
			t.Errorf("after a failure, exit code %d and part %q", code, readFile(t, part))
		}
		addModel(t, models, "example_router", goodWalk)
		if code := run(args, &bytes.Buffer{}, &bytes.Buffer{}); code != 0 || !strings.Contains(readFile(t, part), `"response": "ab"`) {
			t.Errorf("after a success, exit code %d and part %q", code, readFile(t, part))
		}
	})
}
