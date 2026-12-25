/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// TestFile is one declarative e2e test: how nl6 must be started, the fleet
// to create, and the steps to run against it.
type TestFile struct {
	Version int      `yaml:"version"` // must be 1
	NL6     NL6Block `yaml:"nl6"`
	// BeforeFleet are commands that run before the first device exists, for
	// example to start a collector that must not miss the devices' first sends.
	BeforeFleet []RunStep `yaml:"before_fleet"`
	Fleet       Fleet     `yaml:"fleet"`
	Steps       []Step    `yaml:"steps"`
	dir         string    // absolute directory of the file, for relative paths
	sha256      string    // hex SHA-256 of the file bytes
}

// NL6Block states how nl6 must be started for the test to mean anything.
type NL6Block struct {
	Flags          []string `yaml:"flags"`
	AuthorizedKeys string   `yaml:"authorized_keys"` // relative to the test file
}

// Fleet holds request bodies the runner passes to nl6 unchanged.
type Fleet struct {
	Devices []map[string]any `yaml:"devices"` // each is one POST /api/v1/devices body
	Links   []map[string]any `yaml:"links"`   // the links array of POST /api/v1/topology
}

// Step has exactly one of its kinds set.
type Step struct {
	Run           *RunStep       `yaml:"run"`
	Wait          *WaitStep      `yaml:"wait"`
	Interface     *InterfaceStep `yaml:"interface"`
	Trap          *FireStep      `yaml:"trap"`
	Syslog        *FireStep      `yaml:"syslog"`
	YangPushReset *ResetStep     `yaml:"yangpush-reset"`
	Scenario      map[string]any `yaml:"scenario"`
	Settle        *Duration      `yaml:"settle"`
}

// setKinds returns the file keys of the kinds the step has set, for example
// ["run"]. A valid step has exactly one.
func (s Step) setKinds() []string {
	var out []string
	for _, k := range []struct {
		name string
		set  bool
	}{{"run", s.Run != nil}, {"wait", s.Wait != nil}, {"interface", s.Interface != nil}, {"trap", s.Trap != nil},
		{"syslog", s.Syslog != nil}, {"yangpush-reset", s.YangPushReset != nil}, {"scenario", s.Scenario != nil},
		{"settle", s.Settle != nil}} {
		if k.set {
			out = append(out, k.name)
		}
	}
	return out
}

// Duration is a time.Duration written as "5s" or "2m" in the file.
type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// strictDecode decodes n into v and rejects unknown keys. A node decoded from
// inside UnmarshalYAML loses the outer decoder's KnownFields setting, so the
// node goes through a decoder of its own. The node is re-marshalled, so line
// numbers in its errors do not match the file: they are dropped, along with
// the Go type names yaml puts in them.
func strictDecode(n *yaml.Node, v any) error {
	inlined, err := (&aliasInliner{open: map[*yaml.Node]bool{}}).inline(n)
	if err != nil {
		return err
	}
	b, err := yaml.Marshal(inlined)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	return cleanDecodeError(dec.Decode(v), false)
}

// maxInlinedNodes bounds one node after its aliases are inlined. yaml's own
// guard against alias bombs does not see a node that is kept raw.
const maxInlinedNodes = 10_000

// aliasInliner copies a node with every alias replaced by the node it names
// and every anchor dropped. A node marshalled on its own would otherwise
// refer to an anchor that the rest of the file defines.
type aliasInliner struct {
	open  map[*yaml.Node]bool // the anchors being inlined
	nodes int                 // nodes copied so far
}

// inline returns the copy of n. An anchor that contains its own alias is an
// error, and so is a copy of more than maxInlinedNodes nodes.
func (a *aliasInliner) inline(n *yaml.Node) (*yaml.Node, error) {
	if n.Kind == yaml.AliasNode {
		if a.open[n.Alias] {
			return nil, fmt.Errorf("anchor %q contains itself", n.Value)
		}
		a.open[n.Alias] = true
		defer delete(a.open, n.Alias)
		return a.inline(n.Alias)
	}
	if a.nodes++; a.nodes > maxInlinedNodes {
		return nil, fmt.Errorf("its aliases expand to more than %d YAML nodes", maxInlinedNodes)
	}
	c := *n
	c.Anchor = ""
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, child := range n.Content {
		var err error
		if c.Content[i], err = a.inline(child); err != nil {
			return nil, err
		}
	}
	return &c, nil
}

var (
	linePrefix = regexp.MustCompile(`line \d+: `)
	inType     = regexp.MustCompile(` in type .*$`)
)

// cleanDecodeError turns a yaml decode error into one plain error whose
// messages carry neither Go type names nor, unless keepLine, line numbers.
func cleanDecodeError(err error, keepLine bool) error {
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return err
	}
	var errs []error
	for _, m := range te.Errors {
		m = inType.ReplaceAllString(m, "")
		if !keepLine {
			m = linePrefix.ReplaceAllString(m, "")
		}
		errs = append(errs, errors.New(m))
	}
	return errors.Join(errs...)
}

const defaultRunTimeout = 10 * time.Minute

// RunStep runs a command of the team's own. In the file it is a bare string
// (the command) or a mapping with a timeout, which defaults to 10m.
type RunStep struct {
	Command string   `yaml:"command"`
	Timeout Duration `yaml:"timeout"`
}

func (r *RunStep) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		r.Command, r.Timeout = n.Value, Duration(defaultRunTimeout)
		return nil
	}
	type plain RunStep
	p := plain{Timeout: Duration(defaultRunTimeout)}
	if err := strictDecode(n, &p); err != nil {
		return err
	}
	*r = RunStep(p)
	return nil
}

// WaitStep blocks until the journal holds a matching send.
type WaitStep struct {
	Sent    Match    `yaml:"sent"`
	Timeout Duration `yaml:"timeout"` // required
}

// Match selects journal rows.
type Match struct {
	Protocol string `yaml:"protocol"` // trap | syslog | yang-push, required
	Kind     string `yaml:"kind"`     // yang-push only
	Entry    string `yaml:"entry"`    // trap and syslog only
	// SubscriptionID selects one YANG-Push subscription; nil means any.
	SubscriptionID *uint32 `yaml:"subscription_id"`
	Device         string  `yaml:"device"`
	Count          int     `yaml:"-"` // at least; default 1; decoded by UnmarshalYAML
	EachDevice     bool    `yaml:"each_device"`
	Attempted      bool    `yaml:"attempted"` // also match send-failed rows
}

func (m *Match) UnmarshalYAML(n *yaml.Node) error {
	// A pointer tells an absent count (default 1) from an explicit 0, which
	// validation rejects.
	type plain Match
	aux := struct {
		plain `yaml:",inline"`
		Count *int `yaml:"count"`
	}{}
	// yaml leaves the pointer nil for a key with no value, and nil means any
	// subscription: the wait would pass on the wrong one.
	if v := mappingValue(n, "subscription_id"); v != nil && (v.ShortTag() == "!!null" || v.Value == "") {
		return errors.New("sent.subscription_id: a value is required")
	}
	if err := strictDecode(n, &aux); err != nil {
		return fmt.Errorf("sent: %w", err)
	}
	*m = Match(aux.plain)
	m.Count = 1
	if aux.Count != nil {
		m.Count = *aux.Count
	}
	return nil
}

// InterfaceStep changes the oper or admin status of one interface.
type InterfaceStep struct {
	Device   string   `yaml:"device"`
	IfIndex  int      `yaml:"ifindex"`
	Oper     string   `yaml:"oper"`  // up | down | testing
	Admin    string   `yaml:"admin"` // up | down | testing
	Duration Duration `yaml:"duration"`
}

// FireStep fires one trap or syslog message on demand.
type FireStep struct {
	Device    string            `yaml:"device"`
	Name      string            `yaml:"name"`
	Overrides map[string]string `yaml:"overrides"`
}

// ResetStep makes YANG-Push devices send their start burst again.
type ResetStep struct {
	Collector string `yaml:"collector"`
}

// LoadTestFile reads, strictly decodes and validates a test file. Every
// validation problem is reported in one error.
func LoadTestFile(path string) (*TestFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// The first read checks the keys outside the steps, strictly and with the
	// line numbers of the file as written. Its values stay untyped nodes,
	// because a variable is not expanded yet and may stand where a number goes.
	var keys fileKeys
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&keys); err != nil {
		if errors.Is(err, io.EOF) {
			err = errors.New("file is empty")
		}
		return nil, fmt.Errorf("%s: %w", path, cleanDecodeError(err, true))
	}
	// A stray --- would silently drop every step after it.
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: the file holds more than one YAML document", path)
	}
	// The values come from a second read of the same bytes, as a node tree in
	// which the variables are expanded before anything is typed. Steps stay
	// raw nodes so each one is decoded strictly under its own index.
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := expandEnv(&root, os.LookupEnv); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var doc struct {
		Version     int         `yaml:"version"`
		NL6         NL6Block    `yaml:"nl6"`
		BeforeFleet []yaml.Node `yaml:"before_fleet"`
		Fleet       Fleet       `yaml:"fleet"`
		Steps       []yaml.Node `yaml:"steps"`
	}
	if err := root.Decode(&doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, cleanDecodeError(err, true))
	}
	t := TestFile{Version: doc.Version, NL6: doc.NL6, Fleet: doc.Fleet}
	var errs []error
	for i := range doc.BeforeFleet {
		// Only a run step can come before the fleet: every other kind needs a device.
		var entry struct {
			Run *RunStep `yaml:"run"`
		}
		at := fmt.Sprintf("before_fleet[%d]", i)
		if err := strictDecode(&doc.BeforeFleet[i], &entry); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", at, err))
		} else if entry.Run == nil {
			errs = append(errs, fmt.Errorf("%s: a run step with a command is required", at))
		} else {
			t.BeforeFleet = append(t.BeforeFleet, *entry.Run)
		}
	}
	for i := range doc.Steps {
		var st Step
		if err := strictDecode(&doc.Steps[i], &st); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", stepPath(i, &doc.Steps[i]), err))
		}
		// yaml leaves a kind written with no value unset, so it is read here.
		// A bare yangpush-reset means every streaming device.
		for _, kind := range kindsWithoutValue(&doc.Steps[i]) {
			if kind == "yangpush-reset" {
				st.YangPushReset = &ResetStep{}
				continue
			}
			errs = append(errs, fmt.Errorf("steps[%d].%s: a value is required", i, kind))
		}
		t.Steps = append(t.Steps, st)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s: %w", path, errors.Join(errs...))
	}
	sum := sha256.Sum256(data)
	t.dir, t.sha256 = filepath.Dir(abs), hex.EncodeToString(sum[:])
	if err := t.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &t, nil
}

// fileKeys is the shape of a test file outside its steps, with every value
// left as an untyped node. It exists so the keys can be checked before the
// variables are expanded. TestFileKeysAgree keeps it in step with TestFile.
type fileKeys struct {
	Version yaml.Node `yaml:"version"`
	NL6     struct {
		Flags          yaml.Node `yaml:"flags"`
		AuthorizedKeys yaml.Node `yaml:"authorized_keys"`
	} `yaml:"nl6"`
	BeforeFleet yaml.Node `yaml:"before_fleet"`
	Fleet       struct {
		Devices yaml.Node `yaml:"devices"`
		Links   yaml.Node `yaml:"links"`
	} `yaml:"fleet"`
	Steps yaml.Node `yaml:"steps"`
}

var (
	// envRef is ${NAME} in a value. A second dollar in front, $${NAME}, keeps
	// it as the literal text ${NAME}.
	envRef = regexp.MustCompile(`\$?\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	// decimalInt is the only form an unquoted reference is typed as a number
	// for. yaml's own rules would also read 010 as 8 and yes as a boolean.
	decimalInt = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
)

// expandEnv replaces every ${NAME} in the values of a test file with what
// lookup returns for NAME, in place. A name that lookup does not know, or
// knows as the empty string, is an error that carries its line: an empty
// value would turn a selector such as a device or a collector into "all".
//
// The result is a string, with one exception: a value that is one unquoted
// reference and expands to a decimal integer becomes a number, so
// "ifindex: ${PORT}" works. An explicit tag is kept, so !!int "${PORT}" is a
// number where YAML needs the quotes.
//
// Keys are not expanded, and neither is the command of a run step: the shell
// expands that itself, from the same environment.
func expandEnv(root *yaml.Node, lookup func(string) (string, bool)) error {
	shell := map[*yaml.Node]bool{} // the commands, left to the shell
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		for _, list := range []string{"before_fleet", "steps"} {
			steps := mappingValue(root.Content[0], list)
			if steps == nil {
				continue
			}
			for _, step := range steps.Content {
				switch run := mappingValue(step, "run"); {
				case run == nil:
				case run.Kind == yaml.ScalarNode:
					shell[run] = true
				default:
					if command := mappingValue(run, "command"); command != nil {
						shell[command] = true
					}
				}
			}
		}
	}
	var errs []error
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		switch {
		case shell[n]:
		case n.Kind == yaml.MappingNode:
			for i := 1; i < len(n.Content); i += 2 {
				walk(n.Content[i])
			}
		case n.Kind == yaml.ScalarNode:
			oneReference := n.Style == 0 && envRef.FindString(n.Value) == n.Value && !strings.HasPrefix(n.Value, "$$")
			n.Value = envRef.ReplaceAllStringFunc(n.Value, func(ref string) string {
				if strings.HasPrefix(ref, "$$") {
					return ref[1:]
				}
				v, ok := lookup(ref[2 : len(ref)-1])
				if !ok || v == "" {
					errs = append(errs, fmt.Errorf("line %d: %s is not set in the environment, or is empty", n.Line, ref))
				}
				return v
			})
			if oneReference && decimalInt.MatchString(n.Value) {
				n.Tag = "!!int"
			}
		default: // a document or a sequence; an alias is expanded at its anchor
			if n.Kind != yaml.AliasNode {
				for _, c := range n.Content {
					walk(c)
				}
			}
		}
	}
	walk(root)
	return errors.Join(errs...)
}

// mappingValue returns the value of key in the mapping n, or nil when n is no
// mapping or has no such key.
func mappingValue(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// stepPath names a step in an error: its index and, when the step mapping
// holds a known kind key, that kind.
func stepPath(i int, n *yaml.Node) string {
	p := fmt.Sprintf("steps[%d]", i)
	if n.Kind == yaml.MappingNode {
		for k := 0; k+1 < len(n.Content); k += 2 {
			if slices.Contains(stepKinds, n.Content[k].Value) {
				return p + "." + n.Content[k].Value
			}
		}
	}
	return p
}

// kindsWithoutValue returns the step kind keys of a step mapping whose value
// is null, as in "- settle:".
func kindsWithoutValue(n *yaml.Node) []string {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	var out []string
	for k := 0; k+1 < len(n.Content); k += 2 {
		if key, v := n.Content[k].Value, n.Content[k+1]; slices.Contains(stepKinds, key) && v.ShortTag() == "!!null" {
			out = append(out, key)
		}
	}
	return out
}

// stepKinds are the keys of Step, in field order.
var stepKinds = []string{"run", "wait", "interface", "trap", "syslog", "yangpush-reset", "scenario", "settle"}

func (t *TestFile) validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if t.Version != 1 {
		bad("version: must be 1, got %d", t.Version)
	}
	if len(t.Fleet.Devices) == 0 {
		bad("fleet.devices: at least one device block is required")
	}
	if len(t.Steps) == 0 {
		bad("steps: at least one step is required")
	}
	if _, err := t.RequiredFlags(); err != nil {
		errs = append(errs, err)
	}
	for i, d := range t.Fleet.Devices {
		errs = append(errs, notJSON(fmt.Sprintf("fleet.devices[%d]", i), d)...)
	}
	for i, l := range t.Fleet.Links {
		errs = append(errs, notJSON(fmt.Sprintf("fleet.links[%d]", i), l)...)
	}
	for i, r := range t.BeforeFleet {
		errs = append(errs, Step{Run: &r}.validate(fmt.Sprintf("before_fleet[%d]", i))...)
	}
	for i, s := range t.Steps {
		errs = append(errs, s.validate(fmt.Sprintf("steps[%d]", i))...)
	}
	return errors.Join(errs...)
}

func (s Step) validate(at string) []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(at+format, a...)) }
	if kinds := len(s.setKinds()); kinds != 1 {
		bad(": exactly one step kind is required, got %d", kinds)
	}
	if s.Run != nil {
		if strings.TrimSpace(s.Run.Command) == "" {
			bad(".run.command: required")
		}
		if s.Run.Timeout <= 0 {
			bad(".run.timeout: must be positive")
		}
	}
	if w := s.Wait; w != nil {
		if w.Timeout <= 0 {
			bad(".wait.timeout: required and positive")
		}
		m := w.Sent
		sent := ".wait.sent"
		if !slices.Contains([]string{"trap", "syslog", "yang-push"}, m.Protocol) {
			bad(sent+".protocol: must be trap, syslog or yang-push, got %q", m.Protocol)
		}
		if m.Kind != "" && m.Protocol != "yang-push" {
			bad(sent + ".kind: only valid with protocol yang-push")
		}
		if m.SubscriptionID != nil && m.Protocol != "yang-push" {
			bad(sent + ".subscription_id: only valid with protocol yang-push")
		}
		if m.Entry != "" && m.Protocol != "trap" && m.Protocol != "syslog" {
			bad(sent + ".entry: only valid with protocol trap or syslog")
		}
		if m.Device != "" && m.EachDevice {
			bad(sent + ": device and each_device are mutually exclusive")
		}
		if m.Count < 1 {
			bad(sent+".count: must be at least 1, got %d", m.Count)
		}
	}
	if i := s.Interface; i != nil {
		if i.Device == "" {
			bad(".interface.device: required")
		}
		if i.Oper == "" && i.Admin == "" {
			bad(".interface: oper or admin is required")
		}
		for _, f := range []struct{ field, v string }{{"oper", i.Oper}, {"admin", i.Admin}} {
			if f.v != "" && !slices.Contains([]string{"up", "down", "testing"}, f.v) {
				bad(".interface."+f.field+": must be up, down or testing, got %q", f.v)
			}
		}
		if i.IfIndex < 1 {
			bad(".interface.ifindex: must be at least 1, got %d", i.IfIndex)
		}
		if i.Duration < 0 {
			bad(".interface.duration: must not be negative")
		}
	}
	for _, k := range []struct {
		kind string
		f    *FireStep
	}{{"trap", s.Trap}, {"syslog", s.Syslog}} {
		if k.f == nil {
			continue
		}
		if k.f.Device == "" {
			bad("." + k.kind + ".device: required")
		}
		if k.f.Name == "" {
			bad("." + k.kind + ".name: required")
		}
	}
	if s.Scenario != nil {
		if _, _, err := splitScenario(s.Scenario); err != nil {
			bad(".scenario.timeout: %v", err)
		}
		errs = append(errs, notJSON(at+".scenario", s.Scenario)...)
	}
	if s.Settle != nil && *s.Settle <= 0 {
		bad(".settle: must be positive, got %v", time.Duration(*s.Settle))
	}
	return errs
}

// notJSON returns one error for each part of v that a JSON request body
// cannot hold: a mapping key that is not a string, and a number that is not
// finite. v is a value as yaml decodes it, and at is its path in the file.
// The runner sends such a value to nl6 as JSON, so the load refuses what the
// send would fail on in the middle of a run.
func notJSON(at string, v any) []error {
	var errs []error
	switch v := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			errs = append(errs, notJSON(at+"."+k, v[k])...)
		}
	case map[any]any: // how yaml decodes a mapping with a key that is no string
		keys := slices.SortedFunc(maps.Keys(v), func(a, b any) int { return cmp.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
		for _, k := range keys {
			name, isString := k.(string)
			if !isString {
				errs = append(errs, fmt.Errorf("%s: the key %v must be a string, write it in quotes", at, k))
				continue
			}
			errs = append(errs, notJSON(at+"."+name, v[k])...)
		}
	case []any:
		for i, child := range v {
			errs = append(errs, notJSON(fmt.Sprintf("%s[%d]", at, i), child)...)
		}
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			errs = append(errs, fmt.Errorf("%s: %v is not a number JSON can carry", at, v))
		}
	}
	return errs
}

const defaultScenarioTimeout = 15 * time.Minute

// splitScenario separates the runner's own key, timeout, from the scenario
// spec nl6 receives. The timeout is a positive Go duration string; the rest of
// the map is returned unchanged.
func splitScenario(spec map[string]any) (body map[string]any, timeout time.Duration, err error) {
	body = maps.Clone(spec)
	raw, ok := body["timeout"]
	if !ok {
		return body, defaultScenarioTimeout, nil
	}
	delete(body, "timeout")
	s, isString := raw.(string)
	if !isString {
		return nil, 0, fmt.Errorf("must be a duration string such as \"15m\", got %v", raw)
	}
	if timeout, err = time.ParseDuration(s); err != nil || timeout <= 0 {
		return nil, 0, fmt.Errorf("must be a positive duration such as \"15m\", got %q", s)
	}
	return body, timeout, nil
}

// RequiredFlags returns the nl6: block as name -> value, names without the dash.
// "-netconf-enable" gives {"netconf-enable": "true"}; "-trap-interval=5s" gives {"trap-interval": "5s"}.
// authorized_keys adds "netconf-authorized-keys" with the value "" meaning "must be set".
func (t *TestFile) RequiredFlags() (map[string]string, error) {
	out := map[string]string{}
	var errs []error
	for _, f := range t.NL6.Flags {
		body, ok := strings.CutPrefix(f, "-")
		body = strings.TrimPrefix(body, "-")
		if !ok || body == "" {
			errs = append(errs, fmt.Errorf("nl6.flags: %q must start with a dash", f))
			continue
		}
		name, val, hasVal := strings.Cut(body, "=")
		if !hasVal {
			if strings.ContainsAny(body, " \t") {
				errs = append(errs, fmt.Errorf("nl6.flags: %q: write a flag with a value as -name=value, for example -trap-interval=5s", f))
				continue
			}
			val = "true"
		} else if val == "" {
			errs = append(errs, fmt.Errorf("nl6.flags: %q has an empty value", f))
			continue
		}
		if _, dup := out[name]; dup {
			errs = append(errs, fmt.Errorf("nl6.flags: -%s is listed twice", name))
			continue
		}
		out[name] = val
	}
	if t.NL6.AuthorizedKeys != "" {
		if _, dup := out[authorizedKeysFlag]; dup {
			errs = append(errs, fmt.Errorf("nl6.flags: -%s conflicts with nl6.authorized_keys, set one", authorizedKeysFlag))
		}
		out[authorizedKeysFlag] = ""
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return out, nil
}

const authorizedKeysFlag = "netconf-authorized-keys"

// StartArgs returns the nl6 command line flags the test needs: the flags list
// in file order, then the authorized keys file as an absolute path. The runner
// does not check that the file exists, since the starter mounts it.
// LoadTestFile has already validated the flags.
func (t *TestFile) StartArgs() []string {
	args := slices.Clone(t.NL6.Flags)
	if k := t.NL6.AuthorizedKeys; k != "" {
		if !filepath.IsAbs(k) {
			k = filepath.Join(t.dir, k)
		}
		args = append(args, "-"+authorizedKeysFlag+"="+k)
	}
	return args
}
