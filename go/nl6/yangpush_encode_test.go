/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	ypTestPublisher = uint32(3221225997)
	ypTestHost      = "ne8000-sim-1"
)

func ypFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "yangpush", "huawei", name))
	if err != nil {
		t.Fatal(err)
	}
	return bytes.TrimRight(b, "\n")
}

func ypMustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func ypCompare(t *testing.T, got []byte, fixture string) {
	t.Helper()
	want := ypFixture(t, fixture)
	if !bytes.Equal(got, want) {
		t.Errorf("%s mismatch\n got: %s\nwant: %s", fixture, got, want)
	}
	if !json.Valid(got) {
		t.Errorf("%s: output is not valid JSON", fixture)
	}
}

func ypTestIfaces(stats bool) []ypIface {
	st := iosxeStats{DiscontinuityTime: "2026-01-07T06:46:41Z"}
	first := ypIface{Name: "GigabitEthernet0/1/0", Type: "iana-if-type:ethernetCsmacd", Admin: "up", Oper: "up",
		Enabled: true, IfIndex: 1, Speed: 1000000000, Stats: st,
		Description: "uplink-a", LastChange: "2026-01-07T06:46:41Z", PhysAddress: "00:00:5e:00:53:01"}
	second := ypIface{Name: "GigabitEthernet0/1/1", Type: "iana-if-type:ethernetCsmacd", Admin: "up", Oper: "down",
		Enabled: true, IfIndex: 2, Speed: 1000000000, Stats: st,
		LastChange: "2026-01-07T06:46:41Z", PhysAddress: "00:00:5e:00:53:02"}
	if stats {
		first.Stats = iosxeStats{DiscontinuityTime: st.DiscontinuityTime,
			InOctets: 138303671, InUnicastPkts: 166138, InBroadcastPkts: 24780, InMulticastPkts: 1184847,
			OutOctets: 17399464, OutUnicastPkts: 29798, OutBroadcastPkts: 617, OutMulticastPkts: 37558}
	}
	return []ypIface{first, second}
}

func ypStarted(t *testing.T, s ypSub) []byte {
	return encodeEnvelope(ypMillis(ypMustTime(t, "2026-01-20T08:14:55.372Z")), ypTestHost, 0, encodeSubscriptionStarted(s, ypTestPublisher))
}

func TestEncodeSubscriptionStartedPeriodic(t *testing.T) {
	ypCompare(t, ypStarted(t, vrpSubs[vrpSubStats]), "subscription-started-8.json")
	ypCompare(t, ypStarted(t, vrpSubs[vrpSubPeriodic]), "subscription-started-6.json")
	ypCompare(t, ypStarted(t, vrpSubs[vrpSubPeriodic2]), "subscription-started-12.json")
}

func TestEncodeSubscriptionStartedOnChange(t *testing.T) {
	ypCompare(t, ypStarted(t, vrpSubs[vrpSubOnChange]), "subscription-started-11.json")
}

func ypUpdate(t *testing.T, s ypSub, ifs []ypIface) []byte {
	c := encodePushUpdate(s, ypMustTime(t, "2026-01-20T08:16:30.365Z"), ypTestPublisher, ifs)
	return encodeEnvelope(ypMillis(ypMustTime(t, "2026-01-20T08:16:33.401Z")), ypTestHost, 1, c)
}

func TestEncodePushUpdateStatistics(t *testing.T) {
	ypCompare(t, ypUpdate(t, vrpSubs[vrpSubStats], ypTestIfaces(true)), "push-update-8.json")
}

func TestEncodePushUpdateInterface(t *testing.T) {
	ypCompare(t, ypUpdate(t, vrpSubs[vrpSubPeriodic], ypTestIfaces(false)), "push-update-6.json")
	ypCompare(t, ypUpdate(t, vrpSubs[vrpSubPeriodic2], ypTestIfaces(false)), "push-update-12.json")
}

func TestEncodePushUpdateOnChangeSync(t *testing.T) {
	ypCompare(t, ypUpdate(t, vrpSubs[vrpSubOnChange], ypTestIfaces(false)), "push-update-11.json")
}

func ypChange(t *testing.T, patchID uint64, ifcs []ypIface) []byte {
	c := encodePushChangeUpdate(vrpSubs[vrpSubOnChange], ypMustTime(t, "2026-01-20T08:17:12.240Z"), ypTestPublisher, patchID, ifcs)
	return encodeEnvelope(ypMillis(ypMustTime(t, "2026-01-20T08:17:12.250Z")), ypTestHost, 1, c)
}

// ypEdits decodes the yang-patch of a change-update envelope.
func ypEdits(t *testing.T, raw []byte) (patchID string, edits []struct {
	EditID string          `json:"edit-id"`
	Target string          `json:"target"`
	Value  json.RawMessage `json:"value"`
}) {
	t.Helper()
	var env struct {
		E struct {
			C struct {
				U struct {
					D struct {
						P struct {
							ID   string `json:"patch-id"`
							Edit []struct {
								EditID string          `json:"edit-id"`
								Target string          `json:"target"`
								Value  json.RawMessage `json:"value"`
							} `json:"edit"`
						} `json:"yang-patch"`
					} `json:"datastore-changes"`
				} `json:"ietf-yang-push:push-change-update"`
			} `json:"contents"`
		} `json:"ietf-yp-notification:envelope"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("change-update is not valid JSON: %v\n%s", err, raw)
	}
	return env.E.C.U.D.P.ID, env.E.C.U.D.P.Edit
}

func TestEncodePushChangeUpdateOneEdit(t *testing.T) {
	ifc := ypTestIfaces(false)[0]
	ifc.Oper, ifc.LastChange = "down", "2026-01-20T08:17:12Z"
	ypCompare(t, ypChange(t, 0, []ypIface{ifc}), "push-change-update-11.json")
}

func TestEncodePushChangeUpdateTwoEdits(t *testing.T) {
	id, edits := ypEdits(t, ypChange(t, 7, ypTestIfaces(false)))
	if id != "7" {
		t.Errorf("patch-id = %q, want 7", id)
	}
	if len(edits) != 2 || edits[0].EditID != "edit1" || edits[1].EditID != "edit2" {
		t.Fatalf("edits = %+v, want edit1 and edit2", edits)
	}
	if want := "/ietf-interfaces:interfaces/interface[name=GigabitEthernet0/1/1]"; edits[1].Target != want {
		t.Errorf("second target = %q, want %q", edits[1].Target, want)
	}
	// The captured on-change subscription writes description on every entry,
	// empty or not.
	if !bytes.Contains(edits[1].Value, []byte(`"name":"GigabitEthernet0/1/1","description":"","type":`)) {
		t.Errorf("second value lacks an empty description: %s", edits[1].Value)
	}
}

// The device writes the list key into the target as it is. Only JSON string
// escaping applies.
func TestEncodePushChangeUpdateNameIsUnescaped(t *testing.T) {
	ifc := ypTestIfaces(false)[0]
	ifc.Name = `Eth 1/0]"x`
	_, edits := ypEdits(t, ypChange(t, 0, []ypIface{ifc}))
	if want := `/ietf-interfaces:interfaces/interface[name=Eth 1/0]"x]`; len(edits) != 1 || edits[0].Target != want {
		t.Errorf("target = %+v, want %q", edits, want)
	}
}

func TestEncodeEnvelopeSequence(t *testing.T) {
	ts := ypMustTime(t, "2026-01-20T08:14:55.372Z")
	for _, seq := range []uint64{0, 1, 4294967296} {
		got := encodeEnvelope(ypMillis(ts), "a<b>&\"", seq, []byte(`{}`))
		var v struct {
			E struct {
				EventTime string `json:"event-time"`
				Hostname  string `json:"hostname"`
				Seq       uint64 `json:"sequence-number"`
			} `json:"ietf-yp-notification:envelope"`
		}
		if err := json.Unmarshal(got, &v); err != nil {
			t.Fatalf("seq %d: %v: %s", seq, err, got)
		}
		if v.E.Seq != seq || v.E.Hostname != "a<b>&\"" || v.E.EventTime != "2026-01-20T08:14:55.372Z" {
			t.Errorf("seq %d: decoded %+v", seq, v.E)
		}
	}
}

func TestYpIfaceTypeIdentity(t *testing.T) {
	for ifType, want := range map[int]string{
		6: "iana-if-type:ethernetCsmacd", 24: "iana-if-type:softwareLoopback",
		23: "iana-if-type:ppp", 9999: "iana-if-type:other", 0: "iana-if-type:other",
	} {
		if got := ypIfaceFrom(iosxeRow{}, ifType, 0, "").Type; got != want {
			t.Errorf("ifType %d = %q, want %q", ifType, got, want)
		}
	}
}

// The entry leaves beyond status come from the row and the caller: last-change
// in seconds, phys-address as six lower-case bytes, description as given.
func TestYpIfaceFromEntryLeaves(t *testing.T) {
	row := iosxeRow{Name: "x", Admin: "if-state-up", Oper: "if-oper-state-ready",
		LastChange: "2026-01-07T06:46:41.123456+00:00", PhysAddress: "00:00:5E:00:53:01"}
	got := ypIfaceFrom(row, 6, 0, "uplink-a")
	if got.LastChange != "2026-01-07T06:46:41Z" {
		t.Errorf("LastChange = %q, want 2026-01-07T06:46:41Z", got.LastChange)
	}
	if got.PhysAddress != "00:00:5e:00:53:01" {
		t.Errorf("PhysAddress = %q, want 00:00:5e:00:53:01", got.PhysAddress)
	}
	if got.Description != "uplink-a" {
		t.Errorf("Description = %q, want uplink-a", got.Description)
	}
	for _, bad := range []string{"", "00:00:5E:00:53", "00:00:5E:00:53:0G", "not a mac"} {
		row.PhysAddress, row.LastChange = bad, ""
		got := ypIfaceFrom(row, 6, 0, "")
		if got.PhysAddress != "" || got.LastChange != "" {
			t.Errorf("phys %q: PhysAddress = %q, LastChange = %q, want both empty", bad, got.PhysAddress, got.LastChange)
		}
	}
}

func TestYpIfaceFromStatus(t *testing.T) {
	cases := []struct {
		admin, oper, wantAdmin, wantOper string
		enabled                          bool
	}{
		{iosxeAdminStatus(AdminUp), iosxeOperStatus(AdminUp, OperUp), "up", "up", true},
		{iosxeAdminStatus(AdminUp), iosxeOperStatus(AdminUp, OperDown), "up", "down", true},
		{iosxeAdminStatus(AdminUp), iosxeOperStatus(AdminUp, OperLowerLayerDn), "up", "down", true},
		{iosxeAdminStatus(AdminDown), iosxeOperStatus(AdminDown, OperDown), "down", "down", false},
		{iosxeAdminStatus(AdminTesting), iosxeOperStatus(AdminTesting, OperUp), "testing", "testing", true},
		{iosxeAdminStatus(AdminUp), iosxeOperStatus(AdminUp, OperDormant), "up", "dormant", true},
		{iosxeAdminStatus(AdminUp), iosxeOperStatus(AdminUp, OperNotPresent), "up", "not-present", true},
		{iosxeAdminStatus(AdminUp), iosxeOperInvalid, "up", "unknown", true},
	}
	for _, c := range cases {
		got := ypIfaceFrom(iosxeRow{Admin: c.admin, Oper: c.oper, Stats: iosxeStats{DiscontinuityTime: "2026-01-07T06:46:41.000000+00:00"}}, 6, 7, "")
		if got.Admin != c.wantAdmin || got.Oper != c.wantOper || got.Enabled != c.enabled {
			t.Errorf("%s/%s = %s/%s enabled=%v", c.admin, c.oper, got.Admin, got.Oper, got.Enabled)
		}
		if got.InUnknownProtos != 7 || got.Stats.DiscontinuityTime != "2026-01-07T06:46:41Z" {
			t.Errorf("unknown protos / discontinuity: %+v", got)
		}
	}
}

// ypLibraryForSources reduces the served library lib to one yanglint can
// load from the sources mods. libyang must find a source for every module a
// library names, and it reads only the first module set, while the router
// splits its schema over two. The result holds one module set with exactly
// the entries of lib whose name and revision are in mods, each once (the two
// captured sets repeat some, identically), modules-state holds the same
// entries, and a deviation or augmented-by naming a module
// outside mods is dropped, because both are leafrefs to a listed module.
// Everything else is copied from lib. This is a test fixture: nl6 serves
// both module sets.
//
// libyang 6.5 holds its own ietf-yang-library-augmentedby (2026-08-26) and
// refuses a library that lists the module at another revision. The yanglint
// test therefore leaves that module out of mods, which drops the one
// reference the served library keeps to it; libyang still parses the
// augmented-by rows with its own copy.
func ypLibraryForSources(lib []byte, mods []yangModule) []byte {
	// nameRev returns the name@revision of an entry, or "" when mods lacks it.
	nameRev := func(entry []byte) string {
		n := regexp.MustCompile(`<name>([^<]+)</name>`).FindSubmatch(entry)
		r := regexp.MustCompile(`<revision>([^<]*)</revision>`).FindSubmatch(entry)
		if n == nil || r == nil {
			return ""
		}
		if _, ok := findYangModule(mods, string(n[1]), string(r[1])); !ok {
			return ""
		}
		return string(n[1]) + "@" + string(r[1])
	}
	ref := regexp.MustCompile(`(?s)<deviation>\s*(?:<name>)?([\w.-]+)(?:</name>.*?)?</deviation>|<augmented-by[^>]*>([\w.-]+)</augmented-by>`)
	dropRefs := func(entry []byte) []byte {
		return ref.ReplaceAllFunc(entry, func(m []byte) []byte {
			g := ref.FindSubmatch(m)
			if _, ok := findYangModule(mods, string(g[1])+string(g[2]), ""); ok {
				return m
			}
			return nil
		})
	}
	entries := func(part []byte, re *regexp.Regexp) []byte {
		var b bytes.Buffer
		seen := map[string]bool{}
		for _, e := range re.FindAll(part, -1) {
			if k := nameRev(e); k != "" && !seen[k] {
				seen[k] = true
				b.Write(dropRefs(e))
			}
		}
		return b.Bytes()
	}
	yl, ms := ypSplitLibrary(lib)
	id := regexp.MustCompile(`<content-id>[^<]*</content-id>`).Find(yl)
	setID := regexp.MustCompile(`<module-set-id>[^<]*</module-set-id>`).Find(ms)
	var b bytes.Buffer
	fmt.Fprintf(&b, `<yang-library xmlns="%s">%s<module-set><name>sources</name>`, yangLibNS, id)
	b.Write(entries(yl, regexp.MustCompile(`(?s)<(?:module|import-only-module)>.*?</(?:module|import-only-module)>`)))
	b.WriteString(`</module-set></yang-library>`)
	fmt.Fprintf(&b, `<modules-state xmlns="%s">%s`, yangLibNS, setID)
	b.Write(entries(ms, regexp.MustCompile(`(?s)<module>.*?</module>`)))
	b.WriteString(`</modules-state>`)
	return b.Bytes()
}

// ypYanglintDir writes every embedded module and the library reduced to the
// sources yanglint can load into a fresh directory, and returns the
// directory and the library file.
func ypYanglintDir(t *testing.T) (dir, libFile string) {
	t.Helper()
	dir = t.TempDir()
	var mods []yangModule
	for _, m := range vrpYangModules() {
		if err := os.WriteFile(filepath.Join(dir, m.Name+"@"+m.Revision+".yang"), m.Source, 0o644); err != nil {
			t.Fatal(err)
		}
		if m.Name != "ietf-yang-library-augmentedby" { // libyang holds its own, see ypLibraryForSources
			mods = append(mods, m)
		}
	}
	libFile = filepath.Join(dir, "yang-library.xml")
	served, _ := vrpServedLibrary()
	if err := os.WriteFile(libFile, ypLibraryForSources(served, mods), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, libFile
}

// ypYanglintErrors returns the error lines of yanglint output. yanglint 6.5
// exits 0 on some errors, so the lines decide.
func ypYanglintErrors(out []byte) []string {
	var errs []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "libyang err") || strings.HasPrefix(l, "YANGLINT[E]") {
			errs = append(errs, l)
		}
	}
	return errs
}

func TestYangPushPayloadsValidateWithYanglint(t *testing.T) {
	yl, err := exec.LookPath("yanglint")
	if err != nil {
		t.Skip("yanglint not on PATH")
	}
	dir, libFile := ypYanglintDir(t)
	// The envelope is an sx:structure, which yanglint cannot take as data.
	// Validate the notification inside "contents" as a top-level notification.
	for _, name := range []string{"subscription-started-8", "subscription-started-6", "subscription-started-11", "subscription-started-12",
		"push-update-8", "push-update-6", "push-update-11", "push-update-12", "push-change-update-11",
		"push-update-6-layers", "push-update-11-layers", "push-change-update-11-layers"} {
		var env struct {
			E struct {
				Contents json.RawMessage `json:"contents"`
			} `json:"ietf-yp-notification:envelope"`
		}
		if err := json.Unmarshal(ypFixture(t, name+".json"), &env); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, name+".json")
		if err := os.WriteFile(file, env.E.Contents, 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(yl, "-p", dir, "-Y", libFile, "-f", "json", "-t", "notif", file).CombinedOutput()
		if errs := ypYanglintErrors(out); err != nil || len(errs) > 0 {
			t.Errorf("%s: yanglint: %v\n%s", name, err, out)
		}
	}
}

// ypYanglintDataErrors validates the datastore-contents of the push-update
// fixture name as data against the embedded modules and the reduced library
// in dir, and returns the yanglint error lines.
func ypYanglintDataErrors(t *testing.T, yl, dir, libFile, name string) []string {
	t.Helper()
	var env struct {
		E struct {
			Contents struct {
				Update struct {
					Data json.RawMessage `json:"datastore-contents"`
				} `json:"ietf-yang-push:push-update"`
			} `json:"contents"`
		} `json:"ietf-yp-notification:envelope"`
	}
	if err := json.Unmarshal(ypFixture(t, name+".json"), &env); err != nil {
		t.Fatal(err)
	}
	if len(env.E.Contents.Update.Data) == 0 {
		t.Fatalf("%s has no push-update datastore-contents", name)
	}
	file := filepath.Join(dir, "datastore-contents-"+name+".json")
	if err := os.WriteFile(file, env.E.Contents.Update.Data, 0o644); err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command(yl, "-p", dir, "-Y", libFile, "-f", "json", "-t", "data", file).CombinedOutput()
	return ypYanglintErrors(out)
}

// -t notif takes datastore-contents as anydata, so the interface entries of
// the periodic updates are checked against ietf-interfaces as data here.
func TestYangPushDatastoreContentsValidateAsData(t *testing.T) {
	yl, err := exec.LookPath("yanglint")
	if err != nil {
		t.Skip("yanglint not on PATH")
	}
	dir, libFile := ypYanglintDir(t)
	for _, name := range []string{"push-update-6", "push-update-12", "push-update-8", "push-update-6-layers"} {
		if errs := ypYanglintDataErrors(t, yl, dir, libFile, name); len(errs) > 0 {
			t.Errorf("%s: datastore-contents fail as data:\n%s", name, strings.Join(errs, "\n"))
		}
	}
}

// The router's deviation limits description to 1..242 characters, and its
// subscription 11 sync update writes an empty description, as nl6 does. As
// data the update must fail on that length rule of description and on
// nothing else. The deviation limits name to 1..63 with the same message,
// so every error line must carry the path of a description leaf.
func TestVrpDeviationRejectsEmptyDescription(t *testing.T) {
	yl, err := exec.LookPath("yanglint")
	if err != nil {
		t.Skip("yanglint not on PATH")
	}
	dir, libFile := ypYanglintDir(t)
	descPath := regexp.MustCompile(`\(/ietf-interfaces:interfaces/interface\[name='[^']*'\]/description\)`)
	for _, name := range []string{"push-update-11", "push-update-11-layers"} {
		errs := ypYanglintDataErrors(t, yl, dir, libFile, name)
		if len(errs) == 0 {
			t.Errorf("yanglint accepted the datastore-contents of %s", name)
		}
		for _, l := range errs {
			if !strings.Contains(l, "Unsatisfied length") || !descPath.MatchString(l) {
				t.Errorf("%s: unexpected yanglint error: %s", name, l)
			}
		}
	}
}

func TestVrpSubscriptionSet(t *testing.T) {
	var ids []uint32
	for _, s := range vrpSubs {
		ids = append(ids, s.ID)
	}
	if !reflect.DeepEqual(ids, []uint32{6, 8, 11, 12}) {
		t.Fatalf("subscription ids = %v, want [6 8 11 12]", ids)
	}
	for _, c := range []struct {
		idx    int
		offset time.Duration
	}{{vrpSubPeriodic, time.Second}, {vrpSubStats, 0}, {vrpSubPeriodic2, 2 * time.Second}} {
		s := vrpSubs[c.idx]
		if !s.Periodic || s.PeriodCs != 6000 || !s.Anchor.Equal(ypMustTime(t, "2025-01-01T00:00:30Z")) || s.Offset != c.offset {
			t.Errorf("subscription %d = %+v, want periodic 6000 cs, anchor 2025-01-01T00:00:30Z, offset %s", s.ID, s, c.offset)
		}
	}
	if s := vrpSubs[vrpSubOnChange]; s.Periodic || s.DampeningCs != 500 {
		t.Errorf("subscription 11 = %+v, want on-change with dampening 500", s)
	}
}

// ypLayerIfaces is a parent and its subinterface, the shape of a VRP port with
// one VLAN subinterface.
func ypLayerIfaces() []ypIface {
	ifs := ypTestIfaces(false)
	ifs[0].Name, ifs[0].HigherLayerIf = "100GE0/1/2", []string{"100GE0/1/2.23"}
	ifs[1].Name, ifs[1].LowerLayerIf = "100GE0/1/2.23", []string{"100GE0/1/2"}
	return ifs
}

// higher-layer-if and lower-layer-if sit after speed in a periodic push-update
// and between phys-address and speed in the on-change subscription, whose
// sync and change updates agree. An empty list writes nothing.
func TestEncodeEntryLayerLeaves(t *testing.T) {
	ypCompare(t, ypUpdate(t, vrpSubs[vrpSubPeriodic], ypLayerIfaces()), "push-update-6-layers.json")
	ypCompare(t, ypUpdate(t, vrpSubs[vrpSubOnChange], ypLayerIfaces()), "push-update-11-layers.json")
	ypCompare(t, ypChange(t, 0, ypLayerIfaces()), "push-change-update-11-layers.json")
}
