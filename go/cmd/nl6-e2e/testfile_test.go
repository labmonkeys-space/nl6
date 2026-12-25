/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// loadInline writes a test file into a temporary directory and loads it.
func loadInline(t *testing.T, yml string) *TestFile {
	t.Helper()
	p := filepath.Join(t.TempDir(), "test.yml")
	if err := os.WriteFile(p, []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	tf, err := LoadTestFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return tf
}

func TestLoadDesignExample(t *testing.T) {
	tf, err := LoadTestFile("testdata/yang-push-interface-down.yml")
	if err != nil {
		t.Fatal(err)
	}
	if len(tf.Fleet.Devices) != 1 || len(tf.Fleet.Links) != 1 || len(tf.Steps) != 5 {
		t.Fatalf("devices %d links %d steps %d", len(tf.Fleet.Devices), len(tf.Fleet.Links), len(tf.Steps))
	}
	s := tf.Steps
	if s[0].Run == nil || s[1].Wait == nil || s[2].Interface == nil || s[3].Wait == nil || s[4].Settle == nil {
		t.Fatalf("step kinds wrong: %+v", s)
	}
	if s[0].Run.Command != "docker compose up -d --wait netcalyx" || s[0].Run.Timeout != Duration(10*time.Minute) {
		t.Errorf("run step: %+v", *s[0].Run)
	}
	if m := s[1].Wait.Sent; m.Count != 3 || !m.EachDevice {
		t.Errorf("first wait match: %+v", m)
	}
	if m := s[3].Wait.Sent; m.Count != 1 || m.Device != "10.42.0.1" {
		t.Errorf("second wait match: %+v", m)
	}
	if time.Duration(*s[4].Settle) != 5*time.Second {
		t.Errorf("settle %v", *s[4].Settle)
	}
	if len(tf.StartArgs()) != 2 {
		t.Errorf("start args %v", tf.StartArgs())
	}
	if len(tf.sha256) != 64 {
		t.Errorf("sha256 %q", tf.sha256)
	}
}

const okHead = "version: 1\nfleet:\n  devices: [{start_ip: 10.42.0.1, device_count: 1}]\n"

func TestLoadRejects(t *testing.T) {
	waitOK := "      timeout: 5s\n"
	cases := []struct {
		name, yaml string
		want       []string // every substring must appear in the error
	}{
		{"version", "version: 2\nfleet:\n  devices: [{a: 1}]\nsteps:\n  - settle: 1s\n", []string{"version"}},
		{"unknown top-level key", okHead + "bogus: 1\nsteps:\n  - settle: 1s\n", []string{"bogus"}},
		{"unknown key in nl6", okHead + "nl6: {colour: red}\nsteps:\n  - settle: 1s\n", []string{"colour"}},
		{"unknown key in fleet", "version: 1\nfleet:\n  colour: red\n  devices: [{a: 1}]\nsteps:\n  - settle: 1s\n", []string{"colour"}},
		{"unknown key in step", okHead + "steps:\n  - settle: 1s\n  - colour: red\n", []string{"steps[1]", "colour"}},
		{"unknown key in run", okHead + "steps:\n  - settle: 1s\n  - run: {command: ls, colour: red}\n", []string{"steps[1].run", "colour"}},
		{"unknown key in wait", okHead + "steps:\n  - settle: 1s\n  - wait: {colour: red, sent: {protocol: trap}, timeout: 5s}\n", []string{"steps[1].wait", "colour"}},
		{"unknown key in wait.sent", okHead + "steps:\n  - settle: 1s\n  - wait:\n      sent: {protocol: trap, colour: red}\n" + waitOK, []string{"steps[1].wait", "sent", "colour"}},
		{"unknown key in interface", okHead + "steps:\n  - settle: 1s\n  - interface: {device: a, ifindex: 1, oper: up, colour: red}\n", []string{"steps[1].interface", "colour"}},
		{"unknown key in trap", okHead + "steps:\n  - settle: 1s\n  - trap: {device: a, name: b, colour: red}\n", []string{"steps[1].trap", "colour"}},
		{"unknown key in syslog", okHead + "steps:\n  - settle: 1s\n  - syslog: {device: a, name: b, colour: red}\n", []string{"steps[1].syslog", "colour"}},
		{"unknown key in yangpush-reset", okHead + "steps:\n  - settle: 1s\n  - yangpush-reset: {colour: red}\n", []string{"steps[1].yangpush-reset", "colour"}},
		{"settle without value", okHead + "steps:\n  - settle: 1s\n  - settle:\n", []string{"steps[1].settle: a value is required"}},
		{"scenario without value", okHead + "steps:\n  - scenario: ~\n", []string{"steps[0].scenario: a value is required"}},
		{"bad duration", okHead + "steps:\n  - settle: 1s\n  - settle: 5x\n", []string{"steps[1].settle", "5x"}},
		{"second document", okHead + "steps:\n  - settle: 1s\n---\nsteps:\n  - settle: 2s\n", []string{"more than one"}},
		{"ifindex zero", okHead + "steps:\n  - interface: {device: a, oper: up}\n", []string{"steps[0].interface.ifindex"}},
		{"trap without name", okHead + "steps:\n  - trap: {device: a}\n", []string{"steps[0].trap.name"}},
		{"syslog without name", okHead + "steps:\n  - syslog: {device: a}\n", []string{"steps[0].syslog.name"}},
		{"flag twice", "nl6: {flags: [-netconf-enable, -netconf-enable]}\n" + okHead + "steps:\n  - settle: 1s\n", []string{"nl6.flags", "netconf-enable", "twice"}},
		{"empty flag value", "nl6: {flags: ['-trap-interval=']}\n" + okHead + "steps:\n  - settle: 1s\n", []string{"nl6.flags", "trap-interval", "empty"}},
		{"two kinds", okHead + "steps:\n  - settle: 1s\n  - settle: 1s\n    run: ls\n", []string{"steps[1]", "exactly one"}},
		{"no kind", okHead + "steps:\n  - settle: 1s\n  - {}\n", []string{"steps[1]", "exactly one"}},
		{"wait without timeout", okHead + "steps:\n  - wait:\n      sent: {protocol: trap}\n", []string{"steps[0].wait.timeout"}},
		{"subscription_id without value", okHead + "steps:\n  - wait:\n      sent: {protocol: yang-push, subscription_id: }\n" + waitOK, []string{"steps[0].wait", "sent.subscription_id: a value is required"}},
		{"subscription_id without value, block style", okHead + "steps:\n  - wait:\n      sent:\n        protocol: yang-push\n        subscription_id:\n" + waitOK, []string{"sent.subscription_id: a value is required"}},
		{"subscription_id null", okHead + "steps:\n  - wait:\n      sent: {protocol: yang-push, subscription_id: ~}\n" + waitOK, []string{"sent.subscription_id: a value is required"}},
		{"subscription_id with trap", okHead + "steps:\n  - wait:\n      sent: {protocol: trap, subscription_id: 8}\n" + waitOK, []string{"steps[0].wait.sent.subscription_id", "yang-push"}},
		{"device and each_device", okHead + "steps:\n  - wait:\n      sent: {protocol: trap, device: 10.42.0.1, each_device: true}\n" + waitOK, []string{"steps[0].wait.sent", "device", "each_device"}},
		{"protocol flow", okHead + "steps:\n  - wait:\n      sent: {protocol: flow}\n" + waitOK, []string{"steps[0].wait.sent.protocol", "flow"}},
		{"kind on trap", okHead + "steps:\n  - wait:\n      sent: {protocol: trap, kind: x}\n" + waitOK, []string{"steps[0].wait.sent.kind"}},
		{"entry on yang-push", okHead + "steps:\n  - wait:\n      sent: {protocol: yang-push, entry: x}\n" + waitOK, []string{"steps[0].wait.sent.entry"}},
		{"interface without status", okHead + "steps:\n  - settle: 1s\n  - interface: {device: 10.42.0.1, ifindex: 3}\n", []string{"steps[1].interface", "oper", "admin"}},
		{"oper sideways", okHead + "steps:\n  - interface: {device: 10.42.0.1, ifindex: 3, oper: sideways}\n", []string{"steps[0].interface.oper", "sideways"}},
		{"count zero", okHead + "steps:\n  - wait:\n      sent: {protocol: trap, count: 0}\n" + waitOK, []string{"steps[0].wait.sent.count"}},
		{"negative settle", okHead + "steps:\n  - settle: -1s\n", []string{"steps[0].settle"}},
		{"empty steps", okHead + "steps: []\n", []string{"steps"}},
		{"empty devices", "version: 1\nfleet:\n  devices: []\nsteps:\n  - settle: 1s\n", []string{"fleet.devices"}},
		{"every problem at once", "version: 2\nfleet:\n  devices: []\nsteps:\n  - settle: -1s\n", []string{"version", "fleet.devices", "steps[0].settle"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "t.yml")
			if err := os.WriteFile(p, []byte(c.yaml), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := LoadTestFile(p)
			if err == nil {
				t.Fatal("loaded without error")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
		})
	}
}

// A bare yangpush-reset, with no value, resets every streaming device.
func TestLoadBareYangPushReset(t *testing.T) {
	for _, form := range []string{"  - yangpush-reset:\n", "  - yangpush-reset: ~\n", "  - yangpush-reset: {}\n"} {
		p := filepath.Join(t.TempDir(), "t.yml")
		if err := os.WriteFile(p, []byte(okHead+"steps:\n"+form), 0o644); err != nil {
			t.Fatal(err)
		}
		tf, err := LoadTestFile(p)
		if err != nil {
			t.Fatalf("%q: %v", form, err)
		}
		if r := tf.Steps[0].YangPushReset; r == nil || r.Collector != "" {
			t.Errorf("%q: step = %+v", form, tf.Steps[0])
		}
	}
}

// A step may use an anchor that another step or another section defines, and
// a merge key.
func TestLoadStepsWithAliases(t *testing.T) {
	tf := loadInline(t, `version: 1
fleet:
  devices: [{start_ip: &r1 10.42.0.1, device_count: 1}]
steps:
  - interface: &down {device: *r1, ifindex: 3, oper: down}
  - wait: &trap
      sent: {protocol: trap, device: *r1}
      timeout: 5s
  - interface: {<<: *down, oper: up}
  - wait: *trap
`)
	s := tf.Steps
	if len(s) != 4 || s[0].Interface.Device != "10.42.0.1" || s[1].Wait.Sent.Device != "10.42.0.1" {
		t.Fatalf("steps = %+v", s)
	}
	if i := s[2].Interface; i.Device != "10.42.0.1" || i.IfIndex != 3 || i.Oper != "up" {
		t.Errorf("merged interface step = %+v", *i)
	}
	if w := s[3].Wait; w == nil || w.Sent != s[1].Wait.Sent || w.Timeout != Duration(5*time.Second) {
		t.Errorf("aliased wait step = %+v", w)
	}
}

// The step kinds are named in three places: the yaml tags of Step,
// stepKinds and setKinds. A kind added to one must be added to all.
func TestStepKindsAgree(t *testing.T) {
	var tags []string
	var all Step
	v := reflect.ValueOf(&all).Elem()
	for i := range v.NumField() {
		f := v.Type().Field(i)
		tags = append(tags, f.Tag.Get("yaml"))
		v.Field(i).Set(reflect.New(f.Type).Elem())
		if f.Type.Kind() == reflect.Pointer {
			v.Field(i).Set(reflect.New(f.Type.Elem()))
		} else { // the scenario map
			v.Field(i).Set(reflect.MakeMap(f.Type))
		}
	}
	if !slices.Equal(tags, stepKinds) {
		t.Errorf("yaml tags of Step %q, stepKinds %q", tags, stepKinds)
	}
	if got := all.setKinds(); !slices.Equal(got, stepKinds) {
		t.Errorf("setKinds of a step with every kind %q, stepKinds %q", got, stepKinds)
	}
}

func TestRunStepForms(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.yml")
	y := okHead + "steps:\n  - run: {command: make up, timeout: 2m}\n"
	if err := os.WriteFile(p, []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	tf, err := LoadTestFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if r := tf.Steps[0].Run; r.Command != "make up" || r.Timeout != Duration(2*time.Minute) {
		t.Errorf("%+v", *r)
	}
}

func TestRequiredFlags(t *testing.T) {
	cases := []struct {
		name  string
		nl6   NL6Block
		want  map[string]string
		wantE string
	}{
		{"bare", NL6Block{Flags: []string{"-netconf-enable"}}, map[string]string{"netconf-enable": "true"}, ""},
		{"value", NL6Block{Flags: []string{"-trap-interval=5s"}}, map[string]string{"trap-interval": "5s"}, ""},
		{"keys", NL6Block{AuthorizedKeys: "k.pub"}, map[string]string{"netconf-authorized-keys": ""}, ""},
		{"space form", NL6Block{Flags: []string{"-trap-interval 5s"}}, nil, "-trap-interval=5s"},
		{"no dash", NL6Block{Flags: []string{"netconf-enable"}}, nil, "netconf-enable"},
		{"keys twice", NL6Block{Flags: []string{"-netconf-authorized-keys=x"}, AuthorizedKeys: "k.pub"}, nil, "authorized_keys"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := (&TestFile{NL6: c.nl6}).RequiredFlags()
			if c.wantE != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantE) {
					t.Fatalf("err %v, want containing %q", err, c.wantE)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %v want %v", got, c.want)
			}
			for k, v := range c.want {
				if got[k] != v {
					t.Errorf("%s: got %q want %q", k, got[k], v)
				}
			}
		})
	}
}

// An anchor that holds its own alias has no finite expansion, so the file is
// refused with a message and the loader does not recurse forever.
func TestLoadTestFileRefusesSelfReferencingAnchor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.yml")
	body := "version: 1\nfleet:\n  devices: [{start_ip: 10.42.0.1}]\nsteps:\n  - scenario: &a\n      x: *a\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadTestFile(path)
	if err == nil || !strings.Contains(err.Error(), `steps[0].scenario: anchor "a" contains itself`) {
		t.Fatalf("LoadTestFile = %v, want the self-referencing anchor named", err)
	}
}

// A chain of anchors, each ten aliases of the one before, grows tenfold per
// level. yaml's own guard does not see a step, so the loader bounds it.
func TestLoadTestFileBoundsAliasExpansion(t *testing.T) {
	var b strings.Builder
	b.WriteString("version: 1\nfleet:\n  devices: [{start_ip: 10.42.0.1}]\nsteps:\n  - scenario:\n      l0: &l0 [x, x, x, x, x, x, x, x, x, x]\n")
	for i := 1; i <= 9; i++ {
		fmt.Fprintf(&b, "      l%d: &l%d [%s]\n", i, i, strings.TrimSuffix(strings.Repeat(fmt.Sprintf("*l%d, ", i-1), 10), ", "))
	}
	path := filepath.Join(t.TempDir(), "test.yml")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadTestFile(path)
	if err == nil || !strings.Contains(err.Error(), "steps[0].scenario: its aliases expand to more than 10000 YAML nodes") {
		t.Fatalf("LoadTestFile = %v, want the alias expansion refused", err)
	}
}

// A wait may select one YANG-Push subscription, and its message names it.
func TestLoadWaitSubscriptionID(t *testing.T) {
	tf := loadInline(t, okHead+"steps:\n  - wait:\n      sent: {protocol: yang-push, kind: push-update, subscription_id: 8}\n      timeout: 5s\n")
	m := tf.Steps[0].Wait.Sent
	if m.SubscriptionID == nil || *m.SubscriptionID != 8 {
		t.Fatalf("subscription_id = %v, want 8", m.SubscriptionID)
	}
	if got, want := m.String(), "protocol=yang-push kind=push-update subscription_id=8 count>=1"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}
