/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	yangTestStringRe  = regexp.MustCompile(`(?s)"(?:[^"\\]|\\.)*"`)
	yangTestCommentRe = regexp.MustCompile(`(?s)/\*.*?\*/`)
	yangTestImportRe  = regexp.MustCompile(`(?m)^\s*import\s+(\S+)`)
)

// vrpNoSource lists, with the revision the library names, every module an
// embedded module imports that nl6 holds no source for. get-schema answers
// invalid-value for these. The closure is complete today, so it is empty.
var vrpNoSource = map[string]string{}

func TestVrpYangModuleClosure(t *testing.T) {
	served := map[string]bool{}
	for _, m := range vrpYangModules() {
		served[m.Name] = true
	}
	if len(served) == 0 {
		t.Fatal("no modules served")
	}
	for _, m := range vrpYangModules() {
		for _, im := range yangTestImports(m.Source) {
			if served[im] {
				continue
			}
			rev, ok := vrpNoSource[im]
			if !ok {
				t.Errorf("%s imports %s, which is neither embedded nor in vrpNoSource", m.Name, im)
				continue
			}
			if !vrpLibraryLists(im, rev) {
				t.Errorf("vrpNoSource %s@%s is not in the library", im, rev)
			}
		}
	}
}

// yangTestImports returns the modules a YANG source imports, in source order.
func yangTestImports(src []byte) []string {
	s := yangTestCommentRe.ReplaceAllString(string(src), "")
	s = yangTestStringRe.ReplaceAllString(s, `""`)
	var out []string
	for _, im := range yangTestImportRe.FindAllStringSubmatch(s, -1) {
		out = append(out, im[1])
	}
	return out
}

// vrpLibraryLists reports whether the served library names module at
// revision, in yang-library or modules-state.
func vrpLibraryLists(module, revision string) bool {
	re := regexp.MustCompile(`<name>` + regexp.QuoteMeta(module) + `</name>\s*<revision>` + regexp.QuoteMeta(revision) + `</revision>`)
	return re.Match(vrpYangLibrary)
}

// The served library announces nl6's own content-id, not the router's, in
// every place that carries it.
func TestVrpContentIDFromLibrary(t *testing.T) {
	lib, id := vrpServedLibrary()
	if id == "2338653103" {
		t.Fatal("served library announces the router's content-id 2338653103")
	}
	if _, err := strconv.ParseUint(id, 10, 32); err != nil {
		t.Fatalf("content-id %q is not a decimal uint32: %v", id, err)
	}
	if id != vrpServedContentIDPin {
		t.Errorf("content-id = %s, want %s", id, vrpServedContentIDPin)
	}
	if vrpContentID() != id {
		t.Errorf("vrpContentID() = %s, want %s", vrpContentID(), id)
	}
	if !slices.Contains(vrpHelloCaps(), "urn:ietf:params:netconf:capability:yang-library:1.1?revision=2019-01-04&content-id="+id) {
		t.Errorf("hello capabilities do not carry content-id %s: %q", id, vrpHelloCaps())
	}
	d := ypTestDecodeLibrary(t, lib)
	if d.ContentID != id || d.ModuleSetID != id {
		t.Errorf("content-id %q, module-set-id %q, want both %s", d.ContentID, d.ModuleSetID, id)
	}
	// The id is a function of the library: the same input gives the same id,
	// another library another id.
	if _, again := servedYangLibrary(vrpYangLibrary, vrpYangModules()); again != id {
		t.Errorf("second derivation gives %s, want %s", again, id)
	}
	if _, other := servedYangLibrary(vrpYangLibrary, nil); other == id {
		t.Errorf("a library with every reference cut shares content-id %s", id)
	}
}

// vrpServedContentIDPin is the content-id of the served huawei_ne8000
// library. It changes only when the captured library or the embedded set
// does.
const vrpServedContentIDPin = "157030466"

// ypTestLibrary is a get reply holding <yang-library> and <modules-state>,
// decoded independently of the code under test.
type ypTestLibrary struct {
	ContentID   string            `xml:"yang-library>content-id"`
	Sets        []ypTestModuleSet `xml:"yang-library>module-set"`
	ModuleSetID string            `xml:"modules-state>module-set-id"`
	State       []ypTestModule    `xml:"modules-state>module"`
}

type ypTestModuleSet struct {
	Name       string         `xml:"name"`
	Modules    []ypTestModule `xml:"module"`
	ImportOnly []ypTestModule `xml:"import-only-module"`
}

type ypTestModule struct {
	Name        string            `xml:"name"`
	Revision    string            `xml:"revision"`
	Deviations  []ypTestDeviation `xml:"deviation"`
	AugmentedBy []string          `xml:"augmented-by"`
}

// ypTestDeviation is a deviation in either form: the module name as text
// (yang-library), or name and revision (modules-state).
type ypTestDeviation struct {
	Text     string `xml:",chardata"`
	Name     string `xml:"name"`
	Revision string `xml:"revision"`
}

// ypTestRef is one deviation or augmented-by reference: the part it sits in
// (a module set's name, or modules-state), the module that carries it, the
// module it names and the revision the part lists for that module.
type ypTestRef struct{ Part, Module, Kind, Ref, Revision string }

func ypTestDecodeLibrary(t *testing.T, lib []byte) ypTestLibrary {
	t.Helper()
	var d ypTestLibrary
	if err := xml.Unmarshal([]byte("<data>"+string(lib)+"</data>"), &d); err != nil {
		t.Fatalf("library does not decode: %v", err)
	}
	return d
}

// refs returns every reference of the library, in document order. A
// yang-library reference names no revision: it means the revision the part
// lists, in any module set, because a schema such as state-schema spans
// several sets (ietf-interfaces in config-module is augmented by ietf-ip,
// which state-module lists).
func (d ypTestLibrary) refs() []ypTestRef {
	var out []ypTestRef
	add := func(part string, mods []ypTestModule, listed map[string]string) {
		for _, m := range mods {
			for _, dv := range m.Deviations {
				name, rev := strings.TrimSpace(dv.Text), dv.Revision
				if dv.Name != "" {
					name = dv.Name
				}
				if rev == "" {
					rev = listed[name]
				}
				out = append(out, ypTestRef{part, m.Name, "deviation", name, rev})
			}
			for _, a := range m.AugmentedBy {
				out = append(out, ypTestRef{part, m.Name, "augmented-by", a, listed[a]})
			}
		}
	}
	listing := func(mods []ypTestModule, listed map[string]string) map[string]string {
		for _, m := range mods {
			listed[m.Name] = m.Revision
		}
		return listed
	}
	inSets := map[string]string{}
	for _, s := range d.Sets {
		listing(s.Modules, inSets)
	}
	for _, s := range d.Sets {
		add(s.Name, s.Modules, inSets)
	}
	add("modules-state", d.State, listing(d.State, map[string]string{}))
	return out
}

// served reports whether get-schema answers r's module at its listed revision.
func (r ypTestRef) served() bool {
	_, ok := vrpYangModule(r.Ref, r.Revision)
	return ok && r.Revision != ""
}

func TestVrpServedLibraryKeepsEveryModule(t *testing.T) {
	lib, _ := vrpServedLibrary()
	got, want := ypTestDecodeLibrary(t, lib), ypTestDecodeLibrary(t, vrpYangLibrary)
	key := func(mods []ypTestModule) []string {
		var out []string
		for _, m := range mods {
			out = append(out, m.Name+"@"+m.Revision)
		}
		return out
	}
	if len(got.Sets) != len(want.Sets) {
		t.Fatalf("%d module sets, want %d", len(got.Sets), len(want.Sets))
	}
	for i := range want.Sets {
		if got.Sets[i].Name != want.Sets[i].Name ||
			!slices.Equal(key(got.Sets[i].Modules), key(want.Sets[i].Modules)) ||
			!slices.Equal(key(got.Sets[i].ImportOnly), key(want.Sets[i].ImportOnly)) {
			t.Errorf("module set %s differs from the captured one", want.Sets[i].Name)
		}
	}
	if !slices.Equal(key(got.State), key(want.State)) {
		t.Error("modules-state differs from the captured one")
	}
	if len(key(want.State)) == 0 || len(want.Sets) != 2 {
		t.Fatal("captured library did not decode")
	}
}

func TestVrpServedLibraryReferencesAreServed(t *testing.T) {
	lib, _ := vrpServedLibrary()
	got := ypTestDecodeLibrary(t, lib).refs()
	captured := ypTestDecodeLibrary(t, vrpYangLibrary).refs()
	var want []ypTestRef
	for _, r := range captured {
		if r.served() {
			want = append(want, r)
		}
	}
	for _, r := range got {
		if !r.served() {
			t.Errorf("%s: %s keeps %s %s@%s, which get-schema cannot answer", r.Part, r.Module, r.Kind, r.Ref, r.Revision)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("served references\n got: %v\nwant: %v", got, want)
	}
	for _, r := range []ypTestRef{
		{"config-module", "ietf-interfaces", "deviation", "huawei-ietf-interfaces-deviations-NE8000-F1A", "2026-02-24"},
		{"state-module", "ietf-ip", "deviation", "huawei-ietf-ip-deviations-NE8000-F1A", "2026-02-24"},
		{"config-module", "ietf-interfaces", "augmented-by", "ietf-network-instance", "2019-01-21"},
		{"config-module", "ietf-interfaces", "augmented-by", "ietf-ip", "2018-02-22"},
		{"modules-state", "ietf-interfaces", "deviation", "huawei-ietf-interfaces-deviations-NE8000-F1A", "2026-02-24"},
		{"modules-state", "ietf-interfaces", "augmented-by", "ietf-ip", "2018-02-22"},
	} {
		if !slices.Contains(got, r) {
			t.Errorf("served library lost %+v", r)
		}
	}
	for _, dev := range []string{"huawei-ietf-yang-push-deviations-NE8000-F1A", "huawei-ietf-yang-push-revision-deviations-NE8000-F1A"} {
		if !slices.ContainsFunc(got, func(r ypTestRef) bool { return r.Ref == dev }) {
			t.Errorf("served library lost the deviation %s", dev)
		}
	}
	// The counts the docs quote.
	count := func(refs []ypTestRef) map[string]int {
		n := map[string]int{}
		for _, r := range refs {
			part := "yang-library"
			if r.Part == "modules-state" {
				part = r.Part
			}
			n[part]++
		}
		return n
	}
	c, k := count(captured), count(got)
	for _, part := range []string{"yang-library", "modules-state"} {
		t.Logf("%s: %d references captured, %d kept, %d cut", part, c[part], k[part], c[part]-k[part])
	}
}

func TestVrpServedLibraryCutsReferences(t *testing.T) {
	cut := func(r ypTestRef) bool {
		return r.Module == "ietf-interfaces" && r.Ref == "ieee802-dot1ax-linkagg" ||
			r.Module == "ietf-subscribed-notifications" && r.Ref == "huawei-ietf-subscribed-notifications-deviations-NE8000-F1A"
	}
	parts := func(refs []ypTestRef) map[string]int {
		n := map[string]int{}
		for _, r := range refs {
			if cut(r) {
				n[r.Kind+" in "+r.Part]++
			}
		}
		return n
	}
	if n := parts(ypTestDecodeLibrary(t, vrpYangLibrary).refs()); len(n) < 4 {
		t.Fatalf("captured library lacks the references to cut in both parts: %v", n)
	}
	lib, _ := vrpServedLibrary()
	if n := parts(ypTestDecodeLibrary(t, lib).refs()); len(n) != 0 {
		t.Errorf("served library keeps %v", n)
	}
}

// The served library is well-formed XML to the end, and a cut reference
// leaves no blank line behind.
func TestVrpServedLibraryIsWellFormed(t *testing.T) {
	lib, _ := vrpServedLibrary()
	dec := xml.NewDecoder(bytes.NewReader([]byte("<data>" + string(lib) + "</data>")))
	for {
		_, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("served library: %v", err)
		}
	}
	blank := regexp.MustCompile(`(?m)^[ \t]*$`)
	if got, want := len(blank.FindAll(lib, -1)), len(blank.FindAll(vrpYangLibrary, -1)); got != want {
		t.Errorf("%d blank lines, the captured library has %d", got, want)
	}
}

// TestVrpReferenceWalkStaysInsideSources simulates a collector that fetches
// the served library's modules through get-schema, as NetCalyx v0.4.0 does:
// it aborts on the first module it cannot fetch.
func TestVrpReferenceWalkStaysInsideSources(t *testing.T) {
	lib, _ := vrpServedLibrary()
	if miss := vrpReferenceWalkMiss(t, lib); miss != "" {
		t.Fatalf("the walk reaches %s, which get-schema cannot answer at a revision the library lists", miss)
	}
}

// vrpReferenceWalkMiss walks lib from ietf-interfaces,
// ietf-subscribed-notifications, ietf-yang-push, ietf-yp-notification and
// then every other embedded module, breadth first. From a module it follows
// the imports of its source and the deviation and augmented-by references lib
// lists for it. It returns the first module reached that vrpYangModule does
// not answer at a revision lib lists, or "" when there is none.
func vrpReferenceWalkMiss(t *testing.T, lib []byte) string {
	t.Helper()
	d := ypTestDecodeLibrary(t, lib)
	listed := map[string][]string{}
	note := func(mods []ypTestModule) {
		for _, m := range mods {
			listed[m.Name] = append(listed[m.Name], m.Revision)
		}
	}
	for _, s := range d.Sets {
		note(s.Modules)
		note(s.ImportOnly)
	}
	note(d.State)
	refs := map[string][]string{}
	for _, r := range d.refs() {
		refs[r.Module] = append(refs[r.Module], r.Ref)
	}
	queue := []string{"ietf-interfaces", "ietf-subscribed-notifications", "ietf-yang-push", "ietf-yp-notification"}
	for _, m := range vrpYangModules() {
		queue = append(queue, m.Name)
	}
	seen := map[string]bool{}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if seen[name] {
			continue
		}
		seen[name] = true
		var src []byte
		for _, rev := range listed[name] {
			if m, ok := vrpYangModule(name, rev); ok {
				src = m.Source
			}
		}
		if src == nil {
			return name + fmt.Sprintf(" (listed at %v)", listed[name])
		}
		queue = append(queue, yangTestImports(src)...)
		queue = append(queue, refs[name]...)
	}
	return ""
}

// The walk has detection power: against the captured library it trips on
// the module NetCalyx v0.4.0 aborted on.
func TestVrpReferenceWalkTripsOnCapturedLibrary(t *testing.T) {
	if miss := vrpReferenceWalkMiss(t, vrpYangLibrary); !strings.HasPrefix(miss, "ieee802-dot1ax-linkagg ") {
		t.Fatalf("walk over the captured library misses %q, want ieee802-dot1ax-linkagg", miss)
	}
}

func TestVrpEmbeddedModulesAreListed(t *testing.T) {
	for _, m := range vrpYangModules() {
		if !vrpLibraryLists(m.Name, m.Revision) {
			t.Errorf("embedded %s@%s is not in the library", m.Name, m.Revision)
		}
	}
}

// Every Huawei deviation of an embedded module with a source at the listed
// revision is embedded.
func TestVrpDeviationsEmbedded(t *testing.T) {
	for name, rev := range map[string]string{
		"huawei-ietf-interfaces-deviations-NE8000-F1A":         "2026-02-24",
		"huawei-ietf-ip-deviations-NE8000-F1A":                 "2026-02-24",
		"huawei-ietf-yang-push-deviations-NE8000-F1A":          "2025-02-24",
		"huawei-ietf-yang-push-revision-deviations-NE8000-F1A": "2025-02-24",
	} {
		if _, ok := vrpYangModule(name, rev); !ok {
			t.Errorf("%s@%s is not embedded", name, rev)
		}
	}
	if n := len(vrpYangModules()); n != 38 {
		t.Errorf("%d modules embedded, want 38", n)
	}
}

func TestVrpYangModuleRevisions(t *testing.T) {
	want := map[string]string{
		"ietf-interfaces":               "2018-02-20",
		"ietf-yang-push":                "2019-09-09",
		"ietf-subscribed-notifications": "2019-09-09",
		"ietf-udp-notif-transport":      "2025-06-04",
		"ietf-yp-notification":          "2025-06-04",
		"ietf-yp-observation":           "2025-06-04",
		"ietf-yang-library-augmentedby": "2025-05-28",
		"ietf-distributed-notif":        "2025-04-12",
		"ietf-yang-patch":               "2017-02-22",
		"ietf-yang-push-revision":       "2025-08-29",
		"ietf-netconf-monitoring":       "2010-10-04",
		"ietf-udp-client":               "2025-06-10",
	}
	for name, rev := range want {
		m, ok := vrpYangModule(name, "")
		if !ok {
			t.Errorf("%s not served", name)
			continue
		}
		if m.Revision != rev {
			t.Errorf("%s revision = %s, want %s", name, m.Revision, rev)
		}
		if m.Namespace == "" || len(m.Source) == 0 {
			t.Errorf("%s has empty namespace or source", name)
		}
		if _, ok := vrpYangModule(name, rev); !ok {
			t.Errorf("%s@%s not found by explicit revision", name, rev)
		}
		if _, ok := vrpYangModule(name, "1999-01-01"); ok {
			t.Errorf("%s found at bogus revision", name)
		}
	}
	mods := vrpYangModules()
	if !slices.IsSortedFunc(mods, func(a, b yangModule) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	}) {
		t.Error("modules not sorted by name")
	}
}

// A reference stays only when the source is at the revision the library
// lists for the module it names, in both forms of the library.
func TestServedYangLibraryCutsReferenceAtOtherRevision(t *testing.T) {
	const captured = `<yang-library xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-library">
  <module>
    <name>base</name>
    <revision>2018-02-20</revision>
    <deviation>dev</deviation>
  </module>
  <module>
    <name>dev</name>
    <revision>2026-02-24</revision>
  </module>
  <content-id>1</content-id>
</yang-library>
<modules-state xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-library">
  <module-set-id>1</module-set-id>
  <module>
    <name>base</name>
    <revision>2018-02-20</revision>
    <deviation>
      <name>dev</name>
      <revision>2026-02-24</revision>
    </deviation>
  </module>
</modules-state>
`
	for _, tc := range []struct {
		revision string
		want     int
	}{
		{"2026-02-24", 2},
		{"2025-02-24", 0},
	} {
		lib, _ := servedYangLibrary([]byte(captured), []yangModule{{Name: "dev", Revision: tc.revision}})
		if got := bytes.Count(lib, []byte("<deviation>")); got != tc.want {
			t.Errorf("source at %s: %d deviation references served, want %d\n%s", tc.revision, got, tc.want, lib)
		}
	}
}
