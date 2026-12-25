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
		{"before_fleet with another kind", okHead + "before_fleet:\n  - settle: 1s\nsteps:\n  - settle: 1s\n", []string{"before_fleet[0]", "settle"}},
		{"before_fleet without a command", okHead + "before_fleet:\n  - run:\nsteps:\n  - settle: 1s\n", []string{"before_fleet[0]: a run step with a command is required"}},
		{"before_fleet with an empty command", okHead + "before_fleet:\n  - run: {command: ' '}\nsteps:\n  - settle: 1s\n", []string{"before_fleet[0].run.command: required"}},
		{"before_fleet with an unknown key", okHead + "before_fleet:\n  - run: {command: ls, colour: red}\nsteps:\n  - settle: 1s\n", []string{"before_fleet[0]", "colour"}},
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
		{"non-string key in a device", "version: 1\nfleet:\n  devices: [{start_ip: 10.42.0.1, labels: {1: a, true: b}}]\nsteps:\n  - settle: 1s\n", []string{"fleet.devices[0].labels: the key 1 must be a string", "the key true must be a string"}},
		{"non-string key in a link", "version: 1\nfleet:\n  devices: [{a: 1}]\n  links: [{a: {2: x}}]\nsteps:\n  - settle: 1s\n", []string{"fleet.links[0].a: the key 2 must be a string"}},
		{"non-string key in a scenario", okHead + "steps:\n  - scenario: {groups: [{1: 2}]}\n", []string{"steps[0].scenario.groups[0]: the key 1 must be a string"}},
		{"infinite number in a device", "version: 1\nfleet:\n  devices: [{rate: .inf}]\nsteps:\n  - settle: 1s\n", []string{"fleet.devices[0].rate: +Inf is not a number JSON can carry"}},
		{"run with an empty command", okHead + "steps:\n  - run: ' '\n", []string{"steps[0].run.command: required"}},
		{"run with a zero timeout", okHead + "steps:\n  - run: {command: ls, timeout: 0s}\n", []string{"steps[0].run.timeout: must be positive"}},
		{"wait with a negative timeout", okHead + "steps:\n  - wait:\n      sent: {protocol: trap}\n      timeout: -1s\n", []string{"steps[0].wait.timeout: required and positive"}},
		{"interface without device", okHead + "steps:\n  - interface: {ifindex: 1, oper: up}\n", []string{"steps[0].interface.device: required"}},
		{"admin sideways", okHead + "steps:\n  - interface: {device: a, ifindex: 1, admin: sideways}\n", []string{"steps[0].interface.admin", "sideways"}},
		{"negative interface duration", okHead + "steps:\n  - interface: {device: a, ifindex: 1, oper: down, duration: -1s}\n", []string{"steps[0].interface.duration: must not be negative"}},
		{"trap without device", okHead + "steps:\n  - trap: {name: x}\n", []string{"steps[0].trap.device: required"}},
		{"syslog without device", okHead + "steps:\n  - syslog: {name: x}\n", []string{"steps[0].syslog.device: required"}},
		{"flag without a dash", "nl6: {flags: [netconf-enable]}\n" + okHead + "steps:\n  - settle: 1s\n", []string{`nl6.flags: "netconf-enable" must start with a dash`}},
		{"flag that is only a dash", "nl6: {flags: ['-']}\n" + okHead + "steps:\n  - settle: 1s\n", []string{`nl6.flags: "-" must start with a dash`}},
		{"flag with a space before its value", "nl6: {flags: ['-trap-interval 5s']}\n" + okHead + "steps:\n  - settle: 1s\n", []string{"nl6.flags", "-name=value"}},
		{"authorized keys set twice", "nl6: {flags: ['-netconf-authorized-keys=/k'], authorized_keys: k.pub}\n" + okHead + "steps:\n  - settle: 1s\n", []string{"-netconf-authorized-keys conflicts with nl6.authorized_keys"}},
		{"unknown top-level key names its line", okHead + "steps:\n  - settle: 1s\nbogus: 1\n", []string{"line 6: field bogus not found"}},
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

// A flag is written with one dash or two, and a flag without a value is a
// boolean set to true.
func TestRequiredFlagsForms(t *testing.T) {
	tf := loadInline(t, "nl6: {flags: [--netconf-enable, '--trap-interval=5s', -fidelity]}\n"+okHead+"steps:\n  - settle: 1s\n")
	got, err := tf.RequiredFlags()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"netconf-enable": "true", "trap-interval": "5s", "fidelity": "true"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("flags = %v, want %v", got, want)
	}
}

// A relative authorized_keys is read from the test file's directory, and an
// absolute one is passed as written.
func TestStartArgsAuthorizedKeys(t *testing.T) {
	rel := loadInline(t, "nl6: {authorized_keys: keys/id.pub}\n"+okHead+"steps:\n  - settle: 1s\n")
	if got, want := rel.StartArgs(), []string{"-netconf-authorized-keys=" + filepath.Join(rel.dir, "keys/id.pub")}; !slices.Equal(got, want) {
		t.Errorf("relative: %q, want %q", got, want)
	}
	abs := loadInline(t, "nl6: {authorized_keys: /srv/keys/id.pub}\n"+okHead+"steps:\n  - settle: 1s\n")
	if got, want := abs.StartArgs(), []string{"-netconf-authorized-keys=/srv/keys/id.pub"}; !slices.Equal(got, want) {
		t.Errorf("absolute: %q, want %q", got, want)
	}
}

// Both forms of a run step get the 10 minute timeout when they name none.
func TestRunStepDefaultTimeout(t *testing.T) {
	tf := loadInline(t, okHead+"steps:\n  - run: ls\n  - run: {command: ls}\n")
	for i, s := range tf.Steps {
		if got := time.Duration(s.Run.Timeout); got != 10*time.Minute {
			t.Errorf("steps[%d]: timeout %s, want 10m", i, got)
		}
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

// ${NAME} in a value is read from the environment. An unquoted reference to a
// decimal integer is a number, a quoted one stays a string, a run command is
// left to the shell, and $${NAME} keeps the reference as text. The typed reference is
// in block style: YAML reads an unquoted brace inside {...} as syntax.
func TestLoadExpandsEnvironment(t *testing.T) {
	t.Setenv("E2E_ROUTER", "10.42.0.7")
	t.Setenv("E2E_PORT", "3")
	t.Setenv("E2E_COUNT", "2")
	t.Setenv("E2E_INTERVAL", "5s")
	tf := loadInline(t, `version: 1
nl6: {flags: ["-trap-interval=${E2E_INTERVAL}"]}
fleet:
  devices:
    - start_ip: &ip ${E2E_ROUTER}
      device_count: ${E2E_COUNT}
      label: "${E2E_COUNT}"
      note: $${E2E_COUNT}
steps:
  - interface:
      device: *ip
      ifindex: ${E2E_PORT}
      oper: down
  - run: echo ${E2E_ROUTER} $${E2E_PORT}
  - trap: {device: "${E2E_ROUTER}", name: linkDown, overrides: {IfIndex: "${E2E_PORT}"}}
`)
	if got := tf.NL6.Flags; !slices.Equal(got, []string{"-trap-interval=5s"}) {
		t.Errorf("flags = %v", got)
	}
	want := map[string]any{"start_ip": "10.42.0.7", "device_count": 2, "label": "2", "note": "${E2E_COUNT}"}
	if got := tf.Fleet.Devices[0]; !reflect.DeepEqual(got, want) {
		t.Errorf("device = %#v, want %#v", got, want)
	}
	if i := tf.Steps[0].Interface; i.Device != "10.42.0.7" || i.IfIndex != 3 {
		t.Errorf("interface = %+v", i)
	}
	if got, want := tf.Steps[1].Run.Command, "echo ${E2E_ROUTER} $${E2E_PORT}"; got != want {
		t.Errorf("run command = %q, want it untouched: %q", got, want)
	}
	if f := tf.Steps[2].Trap; f.Device != "10.42.0.7" || f.Overrides["IfIndex"] != "3" {
		t.Errorf("trap = %+v", f)
	}
}

// Every unset variable is reported with its line, and nothing is loaded. An
// empty one is refused the same way: as a collector or a device it would
// select everything.
func TestLoadRefusesUnsetVariable(t *testing.T) {
	t.Setenv("E2E_EMPTY", "")
	_, err := loadInlineErr(t, okHead+"steps:\n  - trap: {device: \"${E2E_NOT_SET_A}\", name: x}\n  - settle: ${E2E_NOT_SET_B}\n  - yangpush-reset: {collector: \"${E2E_EMPTY}\"}\n")
	if err == nil {
		t.Fatal("no error for unset variables")
	}
	for _, want := range []string{
		"line 5: ${E2E_NOT_SET_A} is not set in the environment, or is empty",
		"line 6: ${E2E_NOT_SET_B} is not set",
		"line 7: ${E2E_EMPTY} is not set",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q:\n%v", want, err)
		}
	}
}

// A variable may stand wherever a value goes, also where the file is typed:
// the version, a run step's timeout, and a number in a flow mapping, where
// YAML needs the quotes and the tag says it is a number.
func TestLoadExpandsTypedValues(t *testing.T) {
	t.Setenv("E2E_VERSION", "1")
	t.Setenv("E2E_COUNT", "2")
	t.Setenv("E2E_TIMEOUT", "90s")
	tf := loadInline(t, `version: ${E2E_VERSION}
fleet:
  devices: [{start_ip: 10.42.0.1, device_count: !!int "${E2E_COUNT}"}]
steps:
  - run:
      command: echo ${E2E_COUNT}
      timeout: ${E2E_TIMEOUT}
`)
	if tf.Version != 1 {
		t.Errorf("version = %d", tf.Version)
	}
	if got := tf.Fleet.Devices[0]["device_count"]; got != 2 {
		t.Errorf("device_count = %#v, want the number 2", got)
	}
	if r := tf.Steps[0].Run; r.Command != "echo ${E2E_COUNT}" || time.Duration(r.Timeout) != 90*time.Second {
		t.Errorf("run = %+v, want the command untouched and a 90s timeout", r)
	}
}

// Only a decimal integer becomes a number. A value YAML itself would read as
// octal, a boolean or a float stays the text the variable holds, and so does
// a reference that is only part of the value.
func TestLoadKeepsVariableText(t *testing.T) {
	want := map[string]any{"a": "010", "b": "true", "c": "1.5", "d": "0x10", "e": "7x", "f": -7}
	t.Setenv("E2E_A", "010")
	t.Setenv("E2E_B", "true")
	t.Setenv("E2E_C", "1.5")
	t.Setenv("E2E_D", "0x10")
	t.Setenv("E2E_E", "7")
	t.Setenv("E2E_F", "-7")
	tf := loadInline(t, `version: 1
fleet:
  devices:
    - a: ${E2E_A}
      b: ${E2E_B}
      c: ${E2E_C}
      d: ${E2E_D}
      e: ${E2E_E}x
      f: ${E2E_F}
steps:
  - settle: 1s
`)
	if got := tf.Fleet.Devices[0]; !reflect.DeepEqual(got, want) {
		t.Errorf("device = %#v, want %#v", got, want)
	}
}

// fileKeys repeats the keys of the test file outside its steps. A key added
// to one and not the other would be refused, or pass unchecked.
func TestFileKeysAgree(t *testing.T) {
	keys := func(typ reflect.Type) []string {
		var out []string
		for i := 0; i < typ.NumField(); i++ {
			if tag := typ.Field(i).Tag.Get("yaml"); tag != "" {
				out = append(out, tag)
			}
		}
		return out
	}
	for _, c := range []struct {
		name       string
		keys, file any
	}{
		{"top level", fileKeys{}, TestFile{}},
		{"nl6", fileKeys{}.NL6, NL6Block{}},
		{"fleet", fileKeys{}.Fleet, Fleet{}},
	} {
		if got, want := keys(reflect.TypeOf(c.keys)), keys(reflect.TypeOf(c.file)); !slices.Equal(got, want) {
			t.Errorf("%s: fileKeys has %v, the test file has %v", c.name, got, want)
		}
	}
}

// before_fleet takes both forms of a run step, and its commands are left to
// the shell like those of a step.
func TestLoadBeforeFleet(t *testing.T) {
	t.Setenv("E2E_STACK", "collector")
	t.Setenv("E2E_READY", "30s")
	tf := loadInline(t, okHead+"before_fleet:\n  - run: start ${E2E_STACK}\n  - run: {command: wait-ready, timeout: \"${E2E_READY}\"}\nsteps:\n  - settle: 1s\n")
	want := []RunStep{
		{Command: "start ${E2E_STACK}", Timeout: Duration(defaultRunTimeout)},
		{Command: "wait-ready", Timeout: Duration(30 * time.Second)},
	}
	if !reflect.DeepEqual(tf.BeforeFleet, want) {
		t.Errorf("before_fleet = %+v, want %+v", tf.BeforeFleet, want)
	}
}
