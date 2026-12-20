/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// The captured replies hold only the replies, not the requests. The library
// request is NetGauze's literal (vrpNGYangLibraryReq), which NetCalyx
// inherits; the other two are the plain subtree filters for the data the
// captured replies hold.
const (
	sixwindCapabilitiesReq  = `<get><filter type="subtree"><system-capabilities xmlns="urn:ietf:params:xml:ns:yang:ietf-system-capabilities"/></filter></get>`
	sixwindSubscriptionsReq = `<get><filter type="subtree"><subscriptions xmlns="urn:ietf:params:xml:ns:yang:ietf-subscribed-notifications"/></filter></get>`
)

// sixwindNetconfFixture reads a captured <data> content from disk, so the
// tests compare the reply with the file and not with the embedded copy.
func sixwindNetconfFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("resources", "6wind_vrouter", "netconf", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// newSixwindNetconfDevice is a 6wind_vrouter at 192.0.2.58. With exporter
// true it holds an unstarted exporter for collector 198.51.100.7:10100,
// built from the type's publisher description.
func newSixwindNetconfDevice(t *testing.T, exporter bool) *DeviceSimulator {
	t.Helper()
	dev := &DeviceSimulator{IP: net.IPv4(192, 0, 2, 58), resourceFile: "6wind_vrouter.json"}
	if exporter {
		pub, ok := ypPublisherFor(dev)
		if !ok {
			t.Fatal("6wind_vrouter has no publisher")
		}
		e := &YangPushExporter{dev: dev, pub: pub, pubID: pub.PublisherID(dev.IP), collector: "198.51.100.7:10100",
			segSize: 1436, subs: pub.Subs}
		dev.yangPushExporter = e
		dev.yangPushExporterPtr.Store(e)
	}
	return dev
}

func startSixwindNetconfClient(t *testing.T, dev *DeviceSimulator) *netconfTestClient {
	t.Helper()
	return startDialectTestClient(t, newSixwindNetconfSession, dev, newNetconfSessionRegistry(), 5)
}

func TestSixwindNetconfHello(t *testing.T) {
	d, ok := netconfDialectFor(&DeviceSimulator{resourceFile: "6wind_vrouter.json"})
	if !ok || d.Name != "6wnos" || !d.SSH || d.TLS || d.CallHome || d.NewSession == nil {
		t.Fatalf("6wind_vrouter = %+v, %v; want 6wnos over SSH only", d, ok)
	}
	c := startSixwindNetconfClient(t, newSixwindNetconfDevice(t, false))
	var h struct {
		Caps      []string `xml:"capabilities>capability"`
		SessionID uint32   `xml:"session-id"`
	}
	if err := xml.Unmarshal([]byte(c.hello), &h); err != nil {
		t.Fatalf("hello: %v\n%s", err, c.hello)
	}
	want := []string{
		"urn:ietf:params:netconf:base:1.0",
		"urn:ietf:params:netconf:base:1.1",
		"urn:ietf:params:netconf:capability:yang-library:1.1?revision=2019-01-04&content-id=0x3980436b",
	}
	if !slices.Equal(h.Caps, want) {
		t.Fatalf("capabilities\n got: %q\nwant: %q", h.Caps, want)
	}
	if h.SessionID != 5 {
		t.Fatalf("session-id = %d, want 5", h.SessionID)
	}
	// The pushed subscription-started carries the same id in decimal.
	if sixwindContentID != "964707179" {
		t.Fatalf("sixwindContentID = %q, want 964707179", sixwindContentID)
	}
	// The framing switched to chunked: a request round-trips.
	if r := c.rpc(vrpGetSchemaReq("ietf-interfaces", "")); !strings.Contains(r, "module ietf-interfaces") {
		t.Fatalf("chunked request failed:\n%.300s", r)
	}
}

func TestSixwindNetconfLibrary(t *testing.T) {
	c := startSixwindNetconfClient(t, newSixwindNetconfDevice(t, true))
	want := sixwindNetconfFixture(t, "get-yang-library.xml")
	r := c.rpc(vrpNGYangLibraryReq)
	if !strings.HasPrefix(r, `<rpc-reply xmlns="urn:ietf:params:xml:ns:netconf:base:1.0" message-id="m1"`) {
		t.Fatalf("reply envelope:\n%.300s", r)
	}
	got := vrpDataInner(t, r)
	if got != want {
		t.Fatalf("data differs from the captured file\n got: %.300s\nwant: %.300s", got, want)
	}
	if n := strings.Count(got, "<module>"); n != 392 {
		t.Fatalf("%d <module> entries, want 392", n)
	}
	// NetGauze takes the YangLibrary branch only when <yang-library> is the
	// first element of <data>.
	if !strings.HasPrefix(strings.TrimSpace(got), "<yang-library ") {
		t.Fatalf("data does not start with <yang-library>:\n%.200s", got)
	}
	// Each subtree alone returns only itself.
	lib := vrpDataInner(t, c.rpc(`<get><filter type="subtree"><yang-library xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-library"/></filter></get>`))
	if !strings.HasPrefix(strings.TrimSpace(lib), "<yang-library ") || strings.Contains(lib, "modules-state") {
		t.Fatalf("yang-library alone:\n%.300s", lib)
	}
	ms := vrpDataInner(t, c.rpc(`<get><filter type="subtree"><modules-state xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-library"/></filter></get>`))
	if !strings.HasPrefix(ms, "<modules-state ") || strings.Contains(ms, "<yang-library") {
		t.Fatalf("modules-state alone:\n%.300s", ms)
	}
}

func TestSixwindNetconfCapabilities(t *testing.T) {
	c := startSixwindNetconfClient(t, newSixwindNetconfDevice(t, true))
	want := sixwindNetconfFixture(t, "get-systems-capa.xml")
	got := vrpDataInner(t, c.rpc(sixwindCapabilitiesReq))
	if got != want {
		t.Fatalf("data differs from the captured file\n got: %.300s\nwant: %.300s", got, want)
	}
	if n := strings.Count(got, "<on-change-supported>"); n != 315 {
		t.Fatalf("%d <on-change-supported>, want 315", n)
	}
}

// A filter that repeats a subtree gets that subtree once. Without that, a
// request of 1 MiB could ask for the capabilities tens of thousands of times
// and the reply would run to gigabytes.
func TestSixwindNetconfRepeatedFilterNode(t *testing.T) {
	c := startSixwindNetconfClient(t, newSixwindNetconfDevice(t, true))
	const node = `<system-capabilities xmlns="urn:ietf:params:xml:ns:yang:ietf-system-capabilities"/>`
	once := vrpDataInner(t, c.rpc(sixwindCapabilitiesReq))
	got := vrpDataInner(t, c.rpc(`<get><filter type="subtree">`+strings.Repeat(node, 50)+`</filter></get>`))
	if got != once {
		t.Fatalf("50 repeated nodes returned %d bytes, one node returns %d", len(got), len(once))
	}
}

// sixwindCapturedTargets are the datastore-xpath-filter elements of the six
// served subscriptions, as the captured configuration writes them.
var sixwindCapturedTargets = map[uint32]string{
	100: `<datastore-xpath-filter xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-push" xmlns:if="urn:ietf:params:xml:ns:yang:ietf-interfaces">/if:interfaces/if:interface</datastore-xpath-filter>`,
	101: `<datastore-xpath-filter xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-push" xmlns:if="urn:ietf:params:xml:ns:yang:ietf-interfaces">/if:interfaces/if:interface/if:statistics</datastore-xpath-filter>`,
	102: `<datastore-xpath-filter xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-push" xmlns:hw="urn:ietf:params:xml:ns:yang:ietf-hardware">/hw:hardware</datastore-xpath-filter>`,
	103: `<datastore-xpath-filter xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-push" xmlns:hw="urn:ietf:params:xml:ns:yang:ietf-hardware">/hw:hardware/hw:component/hw:sensor-data</datastore-xpath-filter>`,
	104: `<datastore-xpath-filter xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-push" xmlns:al="urn:ietf:params:xml:ns:yang:ietf-alarms">/al:alarms/al:alarm-list</datastore-xpath-filter>`,
	106: `<datastore-xpath-filter xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-push" xmlns:vrouter="urn:6wind:vrouter" xmlns:vrouter-tracker="urn:6wind:vrouter/tracker">/vrouter:state/vrouter-tracker:tracker/vrouter-tracker:icmp-rtt</datastore-xpath-filter>`,
}

// sixwindSubscriptionsDoc is the decoded <subscriptions> of a reply.
type sixwindSubscriptionsDoc struct {
	XMLName xml.Name `xml:"urn:ietf:params:xml:ns:yang:ietf-subscribed-notifications subscriptions"`
	Subs    []struct {
		ID        uint32 `xml:"id"`
		Datastore string `xml:"urn:ietf:params:xml:ns:yang:ietf-yang-push datastore"`
		Encoding  string `xml:"encoding"`
		Source    string `xml:"source-address"`
		Receivers []struct {
			Name string `xml:"name"`
			Ref  string `xml:"urn:ietf:params:xml:ns:yang:ietf-subscribed-notif-receivers receiver-instance-ref"`
		} `xml:"receivers>receiver"`
		PublisherID *uint32 `xml:"urn:ietf:params:xml:ns:yang:ietf-distributed-notif message-publisher-id"`
		Periodic    *struct {
			Period uint32 `xml:"period"`
			Anchor string `xml:"anchor-time"`
		} `xml:"urn:ietf:params:xml:ns:yang:ietf-yang-push periodic"`
		OnChange *struct {
			Dampening uint32 `xml:"dampening-period"`
			Sync      string `xml:"sync-on-start"`
		} `xml:"urn:ietf:params:xml:ns:yang:ietf-yang-push on-change"`
	} `xml:"subscription"`
	Instances []struct {
		Name string `xml:"name"`
		UDP  struct {
			Addr    string `xml:"remote-address"`
			Port    int    `xml:"remote-port"`
			Seg     bool   `xml:"enable-segmentation"`
			MaxSize int    `xml:"max-segment-size"`
		} `xml:"urn:ietf:params:xml:ns:yang:ietf-udp-notif-transport udp-notif-receiver"`
	} `xml:"urn:ietf:params:xml:ns:yang:ietf-subscribed-notif-receivers receiver-instances>receiver-instance"`
}

func TestSixwindNetconfSubscriptions(t *testing.T) {
	c := startSixwindNetconfClient(t, newSixwindNetconfDevice(t, true))
	in := vrpDataInner(t, c.rpc(sixwindSubscriptionsReq))
	var doc sixwindSubscriptionsDoc
	if err := xml.Unmarshal([]byte(in), &doc); err != nil {
		t.Fatalf("subscriptions: %v\n%s", err, in)
	}
	var ids []uint32
	for _, s := range doc.Subs {
		ids = append(ids, s.ID)
		if !strings.Contains(in, fmt.Sprintf("<id>%d</id>", s.ID)) {
			t.Fatalf("subscription %d not found raw", s.ID)
		}
		if s.Datastore != "ds:operational" || s.Encoding != "encode-json" || s.Source != "192.0.2.58" ||
			s.PublisherID == nil || *s.PublisherID != 0 {
			t.Errorf("subscription %d = %+v", s.ID, s)
		}
		if len(s.Receivers) != 1 || s.Receivers[0].Ref != s.Receivers[0].Name {
			t.Errorf("subscription %d receivers = %+v", s.ID, s.Receivers)
		}
		switch s.ID {
		case 101, 103, 106:
			if s.Periodic == nil || s.OnChange != nil || s.Periodic.Period != 6000 || s.Periodic.Anchor != "2025-01-01T00:00:30Z" {
				t.Errorf("subscription %d periodic = %+v, on-change = %+v", s.ID, s.Periodic, s.OnChange)
			}
		default:
			if s.OnChange == nil || s.Periodic != nil || s.OnChange.Dampening != 500 || s.OnChange.Sync != "true" {
				t.Errorf("subscription %d on-change = %+v, periodic = %+v", s.ID, s.OnChange, s.Periodic)
			}
		}
	}
	if want := []uint32{100, 101, 102, 103, 104, 106}; !slices.Equal(ids, want) {
		t.Fatalf("subscription ids = %v, want %v", ids, want)
	}
	// Each target is the captured element, its prefixes declared on it.
	for id, target := range sixwindCapturedTargets {
		if !strings.Contains(in, target) {
			t.Errorf("subscription %d: missing captured target %s", id, target)
		}
	}
	if len(doc.Instances) != 1 || doc.Instances[0].Name != doc.Subs[0].Receivers[0].Name {
		t.Fatalf("receiver instances = %+v", doc.Instances)
	}
	if u := doc.Instances[0].UDP; u.Addr != "198.51.100.7" || u.Port != 10100 || !u.Seg || u.MaxSize != 1436 {
		t.Fatalf("udp-notif-receiver = %+v", u)
	}

	// By id, as NetGauze asks.
	one := vrpDataInner(t, c.rpc(vrpNGSubscriptionReq(102)))
	if strings.Count(one, "<subscription>") != 1 || !strings.Contains(one, "<id>102</id>") || !strings.Contains(one, sixwindCapturedTargets[102]) {
		t.Fatalf("subscription 102:\n%s", one)
	}
	for _, absent := range []int{105, 300, 301, 302, 303, 304} {
		if r := c.rpc(vrpNGSubscriptionReq(absent)); !strings.Contains(r, "<data/>") {
			t.Errorf("subscription %d:\n%s", absent, r)
		}
	}
	// A device that has not opted in serves no subscriptions.
	off := startSixwindNetconfClient(t, newSixwindNetconfDevice(t, false))
	if r := off.rpc(sixwindSubscriptionsReq); !strings.Contains(r, "<data/>") {
		t.Fatalf("no exporter:\n%s", r)
	}
}

// sixwindSchemaText returns the decoded module text of a get-schema reply.
func sixwindSchemaText(t *testing.T, r string) (string, bool) {
	t.Helper()
	const open = `<data xmlns="urn:ietf:params:xml:ns:yang:ietf-netconf-monitoring">`
	i := strings.Index(r, open)
	j := strings.LastIndex(r, "</data>")
	if i < 0 || j < i {
		return "", false
	}
	var d struct {
		Text string `xml:",chardata"`
	}
	if err := xml.Unmarshal([]byte(r[i:j+len("</data>")]), &d); err != nil {
		t.Fatalf("schema reply: %v", err)
	}
	return d.Text, true
}

func TestSixwindNetconfGetSchema(t *testing.T) {
	c := startSixwindNetconfClient(t, newSixwindNetconfDevice(t, false))
	want, err := os.ReadFile(filepath.Join("resources", "6wind_vrouter", "yang", "vrouter-alarm@2024-12-20.yang"))
	if err != nil {
		t.Fatal(err)
	}
	got, ok := sixwindSchemaText(t, c.rpc(vrpGetSchemaReq("vrouter-alarm", "2024-12-20")))
	if !ok || got != string(want) {
		t.Fatalf("vrouter-alarm@2024-12-20: schema text differs from the embedded source (reply ok=%v)", ok)
	}
	// sysrepo is in the library but its source is not embedded.
	for _, bad := range []string{vrpGetSchemaReq("sysrepo", "2025-04-04"), vrpGetSchemaReq("no-such-module", ""),
		vrpGetSchemaReq("vrouter-alarm", "1999-01-01")} {
		r := c.rpc(bad)
		if !strings.Contains(r, "<error-type>application</error-type><error-tag>invalid-value</error-tag>") || strings.Contains(r, "<data") {
			t.Fatalf("schema not embedded:\n%s", r)
		}
	}
}

func TestSixwindNetconfUnfiltered(t *testing.T) {
	dev := newSixwindNetconfDevice(t, true)
	c := startSixwindNetconfClient(t, dev)
	subs := vrpDataInner(t, c.rpc(sixwindSubscriptionsReq))
	got := vrpDataInner(t, c.rpc(`<get/>`))
	want := sixwindNetconfFixture(t, "get-yang-library.xml") + sixwindNetconfFixture(t, "get-systems-capa.xml") + subs
	if got != want {
		t.Fatalf("unfiltered get is not library, capabilities and subscriptions in order\n got: %.300s", got)
	}
}

func TestSixwindNetconfOther(t *testing.T) {
	dev := newSixwindNetconfDevice(t, false)
	reg := newNetconfSessionRegistry()
	victim := startDialectTestClient(t, newSixwindNetconfSession, dev, reg, 1)
	c := startDialectTestClient(t, newSixwindNetconfSession, dev, reg, 2)
	r := c.rpc(`<edit-config><target><running/></target><config/></edit-config>`)
	if !strings.Contains(r, "<error-type>protocol</error-type><error-tag>operation-not-supported</error-tag>") {
		t.Fatalf("edit-config:\n%s", r)
	}
	if r := c.rpc(`<get><filter type="xpath" select="/sn:subscriptions" xmlns:sn="urn:ietf:params:xml:ns:yang:ietf-subscribed-notifications"/></get>`); !strings.Contains(r, "<error-tag>operation-not-supported</error-tag>") {
		t.Fatalf("xpath filter:\n%s", r)
	}
	// Registration happens in Serve, which races the helper return. A
	// completed RPC proves the victim is registered.
	victim.rpc(vrpGetSchemaReq("vrouter", ""))
	if r := c.rpc(`<kill-session><session-id>1</session-id></kill-session>`); !strings.Contains(r, "<ok/>") {
		t.Fatalf("kill other:\n%s", r)
	}
	victim.waitDone()
	for _, id := range []string{"2", "99"} {
		if r := c.rpc(`<kill-session><session-id>` + id + `</session-id></kill-session>`); !strings.Contains(r, "<error-tag>invalid-value</error-tag>") {
			t.Fatalf("kill-session %s:\n%s", id, r)
		}
	}
	if r := c.rpc(`<close-session/>`); !strings.Contains(r, "<ok/>") {
		t.Fatalf("close-session:\n%s", r)
	}
	c.waitDone()
}

var (
	sixwindImportRe       = regexp.MustCompile(`(?m)^\s*import\s+([\w.-]+)\s*\{([^}]*)\}`)
	sixwindMetaRe         = regexp.MustCompile(`(?m)^\s*(organization|contact|description|reference|revision)\b`)
	sixwindRevisionDateRe = regexp.MustCompile(`revision-date\s+"?(\d{4}-\d{2}-\d{2})"?`)
	sixwindLibModuleRe    = regexp.MustCompile(`(?s)<(module|import-only-module)>\s*<name>([^<]+)</name>\s*<revision>([^<]*)</revision>`)
)

// sixwindLibraryModules returns name -> revisions of every module the served
// yang-library module set lists, implemented or import-only.
func sixwindLibraryModules(t *testing.T) map[string][]string {
	t.Helper()
	lib := sixwindNetconfFixture(t, "get-yang-library.xml")
	ylib := lib[:strings.Index(lib, "<modules-state ")]
	out := map[string][]string{}
	for _, m := range sixwindLibModuleRe.FindAllStringSubmatch(ylib, -1) {
		out[m[2]] = append(out[m[2]], m[3])
	}
	return out
}

func TestSixwindYangSources(t *testing.T) {
	mods := sixwindYangModules()
	if len(mods) != 169 {
		t.Fatalf("%d embedded modules, want 169", len(mods))
	}
	lib := sixwindLibraryModules(t)
	for _, m := range mods {
		if !slices.Contains(lib[m.Name], m.Revision) {
			t.Errorf("%s@%s is not in the served library (library has %v)", m.Name, m.Revision, lib[m.Name])
		}
		// Linkage statements precede the meta and revision statements, so
		// an import further down is example text in a description.
		linkage := m.Source
		if loc := sixwindMetaRe.FindIndex(linkage); loc != nil {
			linkage = linkage[:loc[0]]
		}
		for _, imp := range sixwindImportRe.FindAllSubmatch(linkage, -1) {
			rev := ""
			if g := sixwindRevisionDateRe.FindSubmatch(imp[2]); g != nil {
				rev = string(g[1])
			}
			if _, ok := findYangModule(mods, string(imp[1]), rev); !ok {
				t.Errorf("%s imports %s@%s, which is not embedded", m.Name, imp[1], rev)
			}
		}
	}
	c := startSixwindNetconfClient(t, newSixwindNetconfDevice(t, false))
	served := 0
	for name, revs := range lib {
		for _, rev := range revs {
			m, ok := findYangModule(mods, name, rev)
			if !ok {
				continue
			}
			got, ok := sixwindSchemaText(t, c.rpc(vrpGetSchemaReq(name, rev)))
			if !ok || got != string(m.Source) {
				t.Errorf("get-schema %s@%s: reply ok=%v, text equal=%v", name, rev, ok, got == string(m.Source))
			}
			served++
		}
	}
	if served != 169 {
		t.Errorf("get-schema served %d library modules, want 169", served)
	}
	for _, want := range [][2]string{{"ietf-yp-notification", "2026-05-11"}, {"ietf-yang-types", "2025-12-22"},
		{"ietf-udp-notif-transport", "2026-07-29"}} {
		if !slices.Contains(lib[want[0]], want[1]) {
			t.Errorf("library lacks %s@%s", want[0], want[1])
		}
		if _, ok := findYangModule(mods, want[0], want[1]); !ok {
			t.Errorf("%s@%s is not embedded", want[0], want[1])
		}
	}
}

// sixwindEmbeddedLibrary returns the captured library with the entries
// whose source nl6 does not embed removed. yanglint must load every module a
// library names, and the 36 without a source would stop it.
func sixwindEmbeddedLibrary(t *testing.T, mods []yangModule) []byte {
	t.Helper()
	entry := regexp.MustCompile(`(?s)<(module|import-only-module)>.*?</(?:module|import-only-module)>`)
	name := regexp.MustCompile(`<name>([^<]+)</name>`)
	rev := regexp.MustCompile(`<revision>([^<]*)</revision>`)
	lib := sixwindNetconfFixture(t, "get-yang-library.xml")
	return []byte(entry.ReplaceAllStringFunc(lib, func(e string) string {
		n, r := name.FindStringSubmatch(e), rev.FindStringSubmatch(e)
		if n == nil || r == nil {
			return ""
		}
		if _, ok := findYangModule(mods, n[1], r[1]); ok {
			return e
		}
		return ""
	}))
}

func TestSixwindPayloadsValidateWithYanglint(t *testing.T) {
	yl, err := exec.LookPath("yanglint")
	if err != nil {
		t.Skip("yanglint not on PATH")
	}
	dir := t.TempDir()
	mods := sixwindYangModules()
	for _, m := range mods {
		if err := os.WriteFile(filepath.Join(dir, m.Name+"@"+m.Revision+".yang"), m.Source, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	libFile := filepath.Join(dir, "yang-library.xml")
	if err := os.WriteFile(libFile, sixwindEmbeddedLibrary(t, mods), 0o644); err != nil {
		t.Fatal(err)
	}

	// Every message kind of every subscription, from a running exporter.
	dev, _ := newSixwindTestDevice(t)
	c := newYPCollector(t)
	_, fc := startSixwindTest(t, dev, c.addr(), defaultYangPushSegmentSize)
	msgs := readSixwindStart(t, c)
	waitArmedN(t, fc, sixwindPeriodicTimers)
	fc.Advance(56 * time.Second) // past 101 at +50 s, 106 at +54 s and 103 at +56 s
	for range 3 {
		msgs = append(msgs, c.mustNext(t))
	}
	// yanglint exits 0 on some errors, so every libyang err line counts as a
	// failure, keyed by the file it came from.
	errs := map[string][]string{}
	run := func(name, typ string, data []byte) []byte {
		file := filepath.Join(dir, name+"."+typ+".json")
		if err := os.WriteFile(file, data, 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(yl, "-p", dir, "-Y", libFile, "-f", "json", "-t", typ, file).CombinedOutput()
		if err != nil {
			t.Errorf("%s: yanglint -t %s: %v\n%s", name, typ, err, sixwindYanglintErrors(out))
		}
		for _, l := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(l, "libyang err") {
				errs[name+"."+typ] = append(errs[name+"."+typ], l)
			}
		}
		return out
	}
	var hardware []byte
	pushed := map[uint32]bool{}
	for _, m := range msgs {
		name := fmt.Sprintf("%s-%d", m.Kind[strings.IndexByte(m.Kind, ':')+1:], m.SubID)
		// The envelope is an sx:structure, which yanglint cannot take as
		// data. Validate the notification inside "contents" on its own.
		var env struct {
			E struct {
				Contents json.RawMessage `json:"contents"`
			} `json:"ietf-yp-notification:envelope"`
		}
		if err := json.Unmarshal(m.Raw, &env); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		run(name, "notif", env.E.Contents)
		if m.Kind != ypKindPush {
			continue
		}
		// datastore-contents is anydata, which the notification check does
		// not parse. Validate it as datastore data on its own.
		var pu struct {
			P struct {
				DS json.RawMessage `json:"datastore-contents"`
			} `json:"ietf-yang-push:push-update"`
		}
		if err := json.Unmarshal(env.E.Contents, &pu); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		pushed[m.SubID] = true
		out := run(fmt.Sprintf("contents-%d", m.SubID), "data", pu.P.DS)
		if m.SubID == 102 {
			hardware = out
		}
	}
	for _, id := range []uint32{100, 101, 102, 103, 104, 106} {
		if !pushed[id] {
			t.Errorf("no push-update for subscription %d", id)
		}
	}
	// The two port components named "network" break the ietf-hardware list
	// key rule (RFC 7950 section 7.8.2), as on the captured device. Checked
	// as datastore data, yanglint accepts them and warns.
	if !bytes.Contains(hardware, []byte(`libyang warn: Duplicate instance of "component"`)) {
		t.Errorf("yanglint -t data did not warn about the repeated component name in 102:\n%s", hardware)
	}
	// Every interface type in 100 is an iana-if-type identity, which no
	// embedded module imports. It resolves only because the module itself is
	// embedded, so an error here on 100 means that source went missing.
	for file, lines := range errs {
		if len(lines) > 0 {
			t.Errorf("%s: yanglint reported errors:\n%s", file, strings.Join(lines, "\n"))
		}
	}
}

// sixwindYanglintErrors keeps the lines of yanglint output that are not
// warnings. The 6WIND modules make libyang warn about their own XPath on
// every run.
func sixwindYanglintErrors(out []byte) string {
	var keep []string
	for _, l := range strings.Split(string(out), "\n") {
		if !strings.HasPrefix(l, "libyang warn") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}
