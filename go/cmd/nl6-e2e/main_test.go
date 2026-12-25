/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFlagsSubcommand(t *testing.T) {
	var out, errb bytes.Buffer
	code := run([]string{"flags", "testdata/yang-push-interface-down.yml"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	abs, _ := filepath.Abs("testdata/keys/id_ed25519.pub")
	want := "-netconf-enable -netconf-authorized-keys=" + abs + "\n"
	if out.String() != want {
		t.Errorf("got %q want %q", out.String(), want)
	}
}

// The line is pasted after the nl6 command, so a value a shell would split or
// run is quoted, and a plain one is left as written.
func TestFlagsSubcommandQuotes(t *testing.T) {
	file := filepath.Join(t.TempDir(), "t.yml")
	yml := "nl6: {flags: ['-trap-community=a b; echo x', \"-syslog-catalog=it's.json\", '-trap-interval=5s']}\n" + okHead + "steps:\n  - settle: 1s\n"
	if err := os.WriteFile(file, []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"flags", file}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	want := `'-trap-community=a b; echo x' '-syslog-catalog=it'\''s.json' -trap-interval=5s` + "\n"
	if out.String() != want {
		t.Errorf("got  %s\nwant %s", out.String(), want)
	}
}

// Every wrong call prints the usage of its command and exits 2.
func TestUsageErrors(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{
		{nil, "usage: nl6-e2e [-version] <command> [args]"},
		{[]string{"flags"}, "usage: nl6-e2e flags <test.yml>"},
		{[]string{"flags", "a.yml", "b.yml"}, "usage: nl6-e2e flags <test.yml>"},
		{[]string{"run", "a.yml", "b.yml"}, "usage: nl6-e2e run <test.yml>"},
		{[]string{"run", "--bogus"}, "flag provided but not defined"},
	} {
		var out, errb bytes.Buffer
		if code := run(tt.args, &out, &errb); code != 2 {
			t.Errorf("%q: exit %d, want 2", tt.args, code)
		}
		if !strings.Contains(errb.String(), tt.want) || out.Len() != 0 {
			t.Errorf("%q: stdout %q, stderr %q, want %q on stderr", tt.args, out.String(), errb.String(), tt.want)
		}
	}
}

func TestFlagsSubcommandBadFile(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"flags", "testdata/missing.yml"}, &out, &errb); code != 2 {
		t.Errorf("exit %d", code)
	}
	if errb.Len() == 0 || out.Len() != 0 {
		t.Errorf("stdout %q stderr %q", out.String(), errb.String())
	}
}

func TestVersionFlag(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"-version"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if strings.TrimSpace(out.String()) != Version {
		t.Errorf("got %q", out.String())
	}
}

func TestUnknownSubcommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"bogus"}, &out, &errb); code != 2 {
		t.Errorf("exit %d", code)
	}
	if !strings.Contains(errb.String(), "usage") {
		t.Errorf("stderr %q", errb.String())
	}
}

func TestRunSubcommand(t *testing.T) {
	f, c := newFakeNL6(t)
	f.flags["netconf-authorized-keys"] = "/keys/id_ed25519.pub"
	f.onPost["/api/v1/devices"] = []Row{yangRow("10.42.0.1")}
	var out, errb bytes.Buffer
	steps := filepath.Join(t.TempDir(), "t.yml")
	if err := os.WriteFile(steps, []byte(fleetOf3+"  - settle: 10ms\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"run", steps, "--nl6", c.baseURL, "--out", filepath.Join(t.TempDir(), "x.json")}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr:\n%s", code, errb.String())
	}
	if !strings.Contains(out.String(), "1 rows from 1 devices") {
		t.Errorf("summary = %q", out.String())
	}

	f.flags["netconf-enable"] = "false"
	if code := run([]string{"run", "--nl6", c.baseURL, steps}, &out, &errb); code != 1 {
		t.Errorf("a failed run exits %d, want 1", code)
	}
	if code := run([]string{"run", "testdata/missing.yml", "--nl6", c.baseURL}, &out, &errb); code != 2 {
		t.Errorf("a missing file exits %d, want 2", code)
	}
	if code := run([]string{"run"}, &out, &errb); code != 2 {
		t.Errorf("no file exits %d, want 2", code)
	}
}

// An --out that cannot be written fails before the run changes anything.
func TestRunUnwritableOutFailsFirst(t *testing.T) {
	f, c := newFakeNL6(t)
	steps := filepath.Join(t.TempDir(), "t.yml")
	if err := os.WriteFile(steps, []byte(fleetOf3+"  - settle: 10ms\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A directory that does not exist, and a path that is a directory.
	for _, out := range []string{filepath.Join(t.TempDir(), "missing", "expected.json"), t.TempDir()} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{"run", steps, "--nl6", c.baseURL, "--out", out}, &stdout, &stderr); code != 2 {
			t.Fatalf("exit %d, want 2; stderr:\n%s", code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "nl6-e2e: cannot write "+out+": ") {
			t.Errorf("stderr = %q", stderr.String())
		}
	}
	if log := f.log(); len(log) != 0 {
		t.Errorf("the run called nl6: %q", log)
	}
}

func TestHelpExitsZero(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"run", "-h"}} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 0 {
			t.Errorf("%q: exit %d, want 0", args, code)
		}
	}
}

// An interrupt names itself, and a cleanup failure after it still shows.
func TestFailureText(t *testing.T) {
	canceled := fmt.Errorf("step 5 (settle): %w", context.Canceled)
	cleanup := errors.New("cleanup: DELETE /api/v1/devices/d1: 500")
	for _, tt := range []struct {
		err  error
		want string
	}{
		{canceled, "interrupted"},
		{errors.Join(canceled, cleanup), "interrupted\ncleanup: DELETE /api/v1/devices/d1: 500"},
		{cleanup, cleanup.Error()},
	} {
		if got := failureText(tt.err); got != tt.want {
			t.Errorf("failureText(%q) = %q, want %q", tt.err, got, tt.want)
		}
	}
}

// A journal row the runner cannot place fails the run after the steps, with
// exit 1, and leaves no expected file that silently misses the send.
func TestRunSubcommandUnknownCauseExitsOne(t *testing.T) {
	f, c := newFakeNL6(t)
	odd := yangRow("10.42.0.1")
	odd.Cause = "sideways"
	f.onPost["/api/v1/devices"] = []Row{odd}
	steps := filepath.Join(t.TempDir(), "t.yml")
	if err := os.WriteFile(steps, []byte(fleetOf3+"  - settle: 10ms\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "expected.json")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"run", steps, "--nl6", c.baseURL, "--out", out}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1; stderr:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), `has cause "sideways", which nl6-e2e does not know`) {
		t.Errorf("stderr = %q", stderr.String())
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("an expected file was written: %v", err)
	}
	if stdout.Len() != 0 {
		t.Errorf("a summary was printed: %q", stdout.String())
	}
}
