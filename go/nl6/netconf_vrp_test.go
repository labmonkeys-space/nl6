/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// startVrpTestClient drives a session built by newVrpNetconfSession over
// net.Pipe with base:1.1 chunked framing, as NetGauze connects.
func startVrpTestClient(t *testing.T, dev *DeviceSimulator) *netconfTestClient {
	t.Helper()
	return startDialectTestClient(t, newVrpNetconfSession, dev, newNetconfSessionRegistry(), 5)
}

// startDialectTestClient drives a session with id on reg, built by
// newSession, over net.Pipe with base:1.1 chunked framing.
func startDialectTestClient(t *testing.T, newSession func(uint32, *DeviceSimulator, io.ReadWriter, *netconfSessionRegistry, string) *netconfSession,
	dev *DeviceSimulator, reg *netconfSessionRegistry, id uint32) *netconfTestClient {
	t.Helper()
	srv, cli := net.Pipe()
	sess := newSession(id, dev, srv, reg, USERNAME)
	done := make(chan error, 1)
	go func() { done <- sess.Serve(context.Background()) }()
	t.Cleanup(func() { _ = cli.Close(); sess.close() })

	c := &netconfTestClient{t: t, conn: cli, f: newNetconfFramer(cli, cli), done: done}
	_ = cli.SetDeadline(time.Now().Add(10 * time.Second))
	h, err := c.f.ReadMessage()
	if err != nil {
		t.Fatalf("read server hello: %v", err)
	}
	c.hello = string(h)
	ch := `<hello xmlns="urn:ietf:params:xml:ns:netconf:base:1.0"><capabilities><capability>urn:ietf:params:netconf:base:1.1</capability></capabilities></hello>`
	if err := c.f.WriteMessage([]byte(ch)); err != nil {
		t.Fatalf("write client hello: %v", err)
	}
	c.f.chunked = true
	return c
}

// newVrpTestDevice is a huawei_ne8000 at 192.0.2.13. With exporter true it
// holds an unstarted exporter for collector 198.51.100.7:10003.
func newVrpTestDevice(exporter bool) *DeviceSimulator {
	dev := &DeviceSimulator{IP: net.IPv4(192, 0, 2, 13), resourceFile: "huawei_ne8000.json"}
	if exporter {
		e := &YangPushExporter{dev: dev, collector: "198.51.100.7:10003", segSize: 1436, subs: vrpSubs}
		dev.yangPushExporter = e
		dev.yangPushExporterPtr.Store(e)
	}
	return dev
}

// vrpDataInner returns what sits between <data> and </data>: the buffer
// NetGauze copies out (copy_buffer_till) and parses on its own, so every
// prefix it uses must be declared inside it.
func vrpDataInner(t *testing.T, reply string) string {
	t.Helper()
	if strings.Contains(reply, "<data/>") {
		return ""
	}
	i := strings.Index(reply, "<data>")
	j := strings.LastIndex(reply, "</data>")
	if i < 0 || j < i {
		t.Fatalf("no <data> in reply:\n%s", reply)
	}
	return reply[i+len("<data>") : j]
}

// NetGauze's literal requests.
const (
	vrpNGYangLibraryReq = `<get><filter type="subtree"><yang-library xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-library">
                    </yang-library>
                    <modules-state xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-library">
                    </modules-state></filter></get>`
	vrpNGFiltersReq = `<get><filter type="subtree"><filters xmlns="urn:ietf:params:xml:ns:yang:ietf-subscribed-notifications" /></filter></get>`
)

func vrpNGSubscriptionReq(id int) string {
	return fmt.Sprintf(`<get><filter type="subtree"><subscriptions xmlns="urn:ietf:params:xml:ns:yang:ietf-subscribed-notifications">
                  <subscription>
                    <id>%d</id>
                  </subscription>
                </subscriptions></filter></get>`, id)
}

// Two filter elements of one name select the union of their subscriptions,
// in one <subscriptions>. A repeated id adds nothing.
func TestVrpGetRepeatedSubscriptionsFilter(t *testing.T) {
	c := startVrpTestClient(t, newVrpTestDevice(true))
	node := func(id int) string {
		return fmt.Sprintf(`<subscriptions xmlns="%s"><subscription><id>%d</id></subscription></subscriptions>`, netconfRFC8639, id)
	}
	in := vrpDataInner(t, c.rpc(`<get><filter type="subtree">`+node(8)+node(12)+node(8)+node(77)+`</filter></get>`))
	if strings.Count(in, "<subscriptions ") != 1 || strings.Count(in, "<subscription>") != 2 ||
		!strings.Contains(in, "<id>8</id>") || !strings.Contains(in, "<id>12</id>") {
		t.Fatalf("ids 8 and 12 selected:\n%s", in)
	}
}

func vrpGetSchemaReq(name, version string) string {
	v := ""
	if version != "" {
		v = "<version>" + version + "</version>"
	}
	return `<get-schema xmlns="urn:ietf:params:xml:ns:yang:ietf-netconf-monitoring"><identifier>` + name + `</identifier>` + v + `<format>yang</format></get-schema>`
}

func TestVrpHello(t *testing.T) {
	c := startVrpTestClient(t, newVrpTestDevice(false))
	var h struct {
		Caps      []string `xml:"capabilities>capability"`
		SessionID uint32   `xml:"session-id"`
	}
	if err := xml.Unmarshal([]byte(c.hello), &h); err != nil {
		t.Fatalf("hello: %v\n%s", err, c.hello)
	}
	want := []string{
		netconfBase10,
		netconfBase11,
		"urn:ietf:params:netconf:capability:yang-library:1.1?revision=2019-01-04&content-id=" + vrpContentID(),
		"urn:ietf:params:xml:ns:yang:ietf-netconf-monitoring?module=ietf-netconf-monitoring&revision=2010-10-04",
	}
	if strings.Join(h.Caps, "\n") != strings.Join(want, "\n") {
		t.Fatalf("capabilities\n got: %q\nwant: %q", h.Caps, want)
	}
	if h.SessionID != 5 {
		t.Fatalf("session-id = %d, want 5", h.SessionID)
	}
	// Every module the hello names is in the library and served.
	if !regexp.MustCompile(`<module>\s*<name>ietf-netconf-monitoring</name>\s*<revision>2010-10-04</revision>`).Match(vrpYangLibraryXML()) {
		t.Fatal("ietf-netconf-monitoring@2010-10-04 is not a module in the YANG library")
	}
	if r := c.rpc(vrpGetSchemaReq("ietf-netconf-monitoring", "2010-10-04")); !strings.Contains(r, "module ietf-netconf-monitoring") {
		t.Fatalf("get-schema ietf-netconf-monitoring:\n%.300s", r)
	}
	// The framing switched to chunked: a request round-trips.
	if r := c.rpc(vrpGetSchemaReq("ietf-interfaces", "")); !strings.Contains(r, "module ietf-interfaces") {
		t.Fatalf("chunked request failed:\n%.300s", r)
	}
}

func TestVrpGetYangLibrary(t *testing.T) {
	want, err := os.ReadFile("resources/huawei_ne8000/netconf/get-yang-library.xml")
	if err != nil {
		t.Fatal(err)
	}
	c := startVrpTestClient(t, newVrpTestDevice(false))
	if !strings.Contains(c.hello, "content-id=2338653103<") {
		t.Fatalf("hello does not carry content-id 2338653103:\n%s", c.hello)
	}
	r := c.rpc(vrpNGYangLibraryReq)
	if !strings.HasPrefix(r, `<rpc-reply xmlns="urn:ietf:params:xml:ns:netconf:base:1.0" message-id="m1"`) {
		t.Fatalf("reply envelope:\n%.300s", r)
	}
	if got := vrpDataInner(t, r); got != string(want) {
		t.Fatalf("data differs from the captured file\n got: %.400s\nwant: %.400s", got, want)
	}

	// Each subtree alone returns only itself, as captured. NetGauze takes the
	// YangLibrary branch only when <yang-library> is the first child of <data>.
	wantLib, wantMS := ypSplitLibrary(want)
	lib := vrpDataInner(t, c.rpc(`<get><filter type="subtree"><yang-library xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-library"/></filter></get>`))
	if lib != string(wantLib) || !strings.HasPrefix(strings.TrimSpace(lib), "<yang-library ") {
		t.Fatalf("yang-library alone differs from the captured subtree:\n%.300s", lib)
	}
	ms := vrpDataInner(t, c.rpc(`<get><filter type="subtree"><modules-state xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-library"/></filter></get>`))
	if ms != string(wantMS) {
		t.Fatalf("modules-state alone differs from the captured subtree:\n%.300s", ms)
	}
}

// A module the library lists but nl6 holds no source for, and a listed module
// at a revision the library does not list, answer invalid-value.
func TestVrpGetSchemaNoSource(t *testing.T) {
	c := startVrpTestClient(t, newVrpTestDevice(false))
	if !vrpLibraryLists("ieee802-dot1ax-linkagg", "2025-09-30") {
		t.Fatal("ieee802-dot1ax-linkagg@2025-09-30 is not in the library")
	}
	if vrpLibraryLists("ietf-interfaces", "2014-05-08") {
		t.Fatal("ietf-interfaces@2014-05-08 is in the library")
	}
	for _, m := range [][2]string{{"ieee802-dot1ax-linkagg", "2025-09-30"}, {"ietf-interfaces", "2014-05-08"}} {
		r := c.rpc(vrpGetSchemaReq(m[0], m[1]))
		if !strings.Contains(r, "<error-tag>invalid-value</error-tag>") || strings.Contains(r, "<data") {
			t.Errorf("get-schema %s@%s:\n%.300s", m[0], m[1], r)
		}
	}
}

func TestVrpGetSchema(t *testing.T) {
	c := startVrpTestClient(t, newVrpTestDevice(false))
	const open = `<data xmlns="urn:ietf:params:xml:ns:yang:ietf-netconf-monitoring">`
	for _, m := range vrpYangModules() {
		r := c.rpc(vrpGetSchemaReq(m.Name, m.Revision))
		i := strings.Index(r, open)
		j := strings.LastIndex(r, "</data>")
		if i < 0 || j < i {
			t.Fatalf("%s: no monitoring <data>:\n%.300s", m.Name, r)
		}
		// Decode the text as an XML parser does and compare with the source.
		var d struct {
			Text string `xml:",chardata"`
		}
		if err := xml.Unmarshal([]byte(r[i:j+len("</data>")]), &d); err != nil {
			t.Fatalf("%s: %v", m.Name, err)
		}
		if d.Text != string(m.Source) {
			t.Fatalf("%s: schema text differs from the embedded source", m.Name)
		}
		if again := c.rpc(vrpGetSchemaReq(m.Name, m.Revision)); again[strings.Index(again, open):] != r[i:] {
			t.Fatalf("%s: second get-schema differs", m.Name)
		}
	}
	// No version means the served revision.
	if r := c.rpc(vrpGetSchemaReq("ietf-interfaces", "")); !strings.Contains(r, "module ietf-interfaces") {
		t.Fatalf("no version:\n%.300s", r)
	}
	for _, bad := range []string{vrpGetSchemaReq("no-such-module", ""), vrpGetSchemaReq("ietf-interfaces", "1999-01-01")} {
		r := c.rpc(bad)
		if !strings.Contains(r, "<error-tag>invalid-value</error-tag>") || strings.Contains(r, "<data") {
			t.Fatalf("unknown schema:\n%s", r)
		}
	}
	if r := c.rpc(`<get-schema xmlns="urn:ietf:params:xml:ns:yang:ietf-netconf-monitoring"><identifier>ietf-interfaces</identifier><format>yin</format></get-schema>`); !strings.Contains(r, "<error-tag>invalid-value</error-tag>") {
		t.Fatalf("yin format:\n%s", r)
	}
}

func TestVrpGetSubscriptionByID(t *testing.T) {
	c := startVrpTestClient(t, newVrpTestDevice(true))
	in := vrpDataInner(t, c.rpc(vrpNGSubscriptionReq(8)))
	// Prefixed identities resolve inside the copied fragment.
	for _, s := range []string{
		`<subscriptions xmlns="urn:ietf:params:xml:ns:yang:ietf-subscribed-notifications"><subscription><id>8</id>`,
		`<datastore xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-push" xmlns:ds="urn:ietf:params:xml:ns:yang:ietf-datastores">ds:operational</datastore>`,
		`<transport xmlns:unt="urn:ietf:params:xml:ns:yang:ietf-udp-notif-transport">unt:udp-notif</transport>`,
	} {
		if !strings.Contains(in, s) {
			t.Fatalf("missing %s in\n%s", s, in)
		}
	}
	type receiver struct {
		Name string `xml:"name"`
		Ref  string `xml:"urn:ietf:params:xml:ns:yang:ietf-subscribed-notif-receivers receiver-instance-ref"`
	}
	type udp struct {
		Addr    string `xml:"remote-address"`
		Port    int    `xml:"remote-port"`
		Seg     bool   `xml:"enable-segmentation"`
		MaxSize int    `xml:"max-segment-size"`
	}
	var doc struct {
		XMLName xml.Name `xml:"urn:ietf:params:xml:ns:yang:ietf-subscribed-notifications subscriptions"`
		Subs    []struct {
			ID        uint32     `xml:"id"`
			Datastore string     `xml:"urn:ietf:params:xml:ns:yang:ietf-yang-push datastore"`
			FilterRef string     `xml:"urn:ietf:params:xml:ns:yang:ietf-yang-push selection-filter-ref"`
			Transport string     `xml:"transport"`
			Encoding  string     `xml:"encoding"`
			Receivers []receiver `xml:"receivers>receiver"`
			Periodic  *struct {
				Period uint32 `xml:"period"`
				Anchor string `xml:"anchor-time"`
			} `xml:"urn:ietf:params:xml:ns:yang:ietf-yang-push periodic"`
		} `xml:"subscription"`
		Instances []struct {
			Name string `xml:"name"`
			UDP  udp    `xml:"urn:ietf:params:xml:ns:yang:ietf-udp-notif-transport udp-notif-receiver"`
		} `xml:"urn:ietf:params:xml:ns:yang:ietf-subscribed-notif-receivers receiver-instances>receiver-instance"`
	}
	if err := xml.Unmarshal([]byte(in), &doc); err != nil {
		t.Fatalf("fragment: %v\n%s", err, in)
	}
	if len(doc.Subs) != 1 {
		t.Fatalf("got %d subscriptions, want 1", len(doc.Subs))
	}
	s := doc.Subs[0]
	if s.ID != 8 || s.FilterRef != "STATEINTERFACE2" || s.Encoding != "encode-json" || s.Periodic == nil ||
		s.Periodic.Period != 6000 || s.Periodic.Anchor != "2025-01-01T00:00:30Z" {
		t.Fatalf("subscription 8 = %+v", s)
	}
	if len(s.Receivers) != 1 || s.Receivers[0].Ref != s.Receivers[0].Name || len(doc.Instances) != 1 || doc.Instances[0].Name != s.Receivers[0].Name {
		t.Fatalf("receiver = %+v, instances = %+v", s.Receivers, doc.Instances)
	}
	if u := doc.Instances[0].UDP; u.Addr != "198.51.100.7" || u.Port != 10003 || !u.Seg || u.MaxSize != 1436 {
		t.Fatalf("udp-notif-receiver = %+v", u)
	}
	// NetGauze's Subscription parser stops at the first </subscription>, so
	// the receiver instances must come after it.
	if strings.Index(in, "<receiver-instances") < strings.Index(in, "</subscription>") {
		t.Fatal("receiver-instances precede the subscription")
	}

	on := vrpDataInner(t, c.rpc(vrpNGSubscriptionReq(11)))
	want := `<on-change xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-push"><dampening-period>500</dampening-period></on-change>`
	if !strings.Contains(on, "<id>11</id>") || !strings.Contains(on, want) || strings.Contains(on, "periodic") ||
		strings.Contains(on, "sync-on-start") ||
		!strings.Contains(on, ">STATEINTERFACE</selection-filter-ref>") {
		t.Fatalf("subscription 11:\n%s", on)
	}

	if r := c.rpc(vrpNGSubscriptionReq(77)); !strings.Contains(r, "<data/>") {
		t.Fatalf("unknown id:\n%s", r)
	}
	// A device that has not opted in serves no subscriptions.
	off := startVrpTestClient(t, newVrpTestDevice(false))
	if r := off.rpc(vrpNGSubscriptionReq(8)); !strings.Contains(r, "<data/>") {
		t.Fatalf("no exporter:\n%s", r)
	}
}

func TestVrpGetFilters(t *testing.T) {
	c := startVrpTestClient(t, newVrpTestDevice(true))
	in := vrpDataInner(t, c.rpc(vrpNGFiltersReq))
	want := `<filters xmlns="urn:ietf:params:xml:ns:yang:ietf-subscribed-notifications">` +
		`<selection-filter xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-push"><filter-id>STATSINTERFACE</filter-id><datastore-xpath-filter xmlns:if="urn:ietf:params:xml:ns:yang:ietf-interfaces">/if:interfaces/if:interface</datastore-xpath-filter></selection-filter>` +
		`<selection-filter xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-push"><filter-id>STATEINTERFACE2</filter-id><datastore-xpath-filter xmlns:if="urn:ietf:params:xml:ns:yang:ietf-interfaces">/if:interfaces/if:interface/if:statistics</datastore-xpath-filter></selection-filter>` +
		`<selection-filter xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-push"><filter-id>STATEINTERFACE</filter-id><datastore-xpath-filter xmlns:if="urn:ietf:params:xml:ns:yang:ietf-interfaces">/if:interfaces/if:interface</datastore-xpath-filter></selection-filter>` +
		`</filters>`
	if in != want {
		t.Fatalf("filters\n got: %s\nwant: %s", in, want)
	}
	off := startVrpTestClient(t, newVrpTestDevice(false))
	if r := off.rpc(vrpNGFiltersReq); !strings.Contains(r, "<data/>") {
		t.Fatalf("no exporter:\n%s", r)
	}
}

func TestVrpGetFilterHandling(t *testing.T) {
	c := startVrpTestClient(t, newVrpTestDevice(true))
	r := c.rpc(`<get><filter type="xpath" select="/sn:filters" xmlns:sn="urn:ietf:params:xml:ns:yang:ietf-subscribed-notifications"/></get>`)
	if !strings.Contains(r, "<error-tag>operation-not-supported</error-tag>") || strings.Contains(r, "<data") {
		t.Fatalf("xpath filter:\n%s", r)
	}
	// An element after </filter> is not part of the filter.
	r = c.rpc(`<get><filter type="subtree"><filters xmlns="urn:ietf:params:xml:ns:yang:ietf-subscribed-notifications"/></filter><with-defaults xmlns="urn:ietf:params:xml:ns:yang:ietf-netconf-with-defaults"><yang-library xmlns="urn:ietf:params:xml:ns:yang:ietf-yang-library"/></with-defaults></get>`)
	if in := vrpDataInner(t, r); !strings.HasPrefix(in, "<filters ") || strings.Contains(in, "yang-library") {
		t.Fatalf("element after the filter was selected:\n%.300s", in)
	}
	f := parseNetconfGetFilter([]byte(`<get><filter><a xmlns="x"/></filter><b xmlns="y"><c/></b></get>`))
	if !f.filtered || f.xpath || len(f.nodes) != 1 || f.nodes[0].name.Local != "a" || len(f.nodes[0].elems) != 1 {
		t.Fatalf("parseNetconfGetFilter = %+v", f)
	}
}

// TestVrpReconnectStable opens three sessions in turn on one listener, as a
// collector reconnecting, and checks the hello content-id and the get-schema
// bytes do not change between them.
func TestVrpReconnectStable(t *testing.T) {
	mgr := useNetconfTestManager(t, true)
	dev := newVrpTestDevice(true)
	dev.ID, dev.IP = "ne8000-reconnect", net.IPv4(127, 0, 0, 1)
	mgr.devices[dev.ID] = dev
	dev.mu.Lock()
	err := dev.startNetconfServer()
	dev.mu.Unlock()
	if err != nil || dev.netconfListener == nil {
		t.Fatalf("startNetconfServer: %v", err)
	}
	t.Cleanup(func() {
		dev.mu.Lock()
		dev.stopNetconfServer()
		dev.mu.Unlock()
	})
	addr := dev.netconfListener.Addr().String()
	cidRe := regexp.MustCompile(`content-id=(\d+)`)
	var firstCID, firstSchema, firstSub string
	for i := 0; i < 3; i++ {
		cl := dialNetconfTestSSH(t, addr)
		f, hello := netconfHello(t, cl)
		m := cidRe.FindStringSubmatch(hello)
		if m == nil || m[1] != vrpContentID() {
			t.Fatalf("session %d: hello content-id %v, want %s", i, m, vrpContentID())
		}
		schema, err := netconfRPCWithin(f, "1", vrpGetSchemaReq("ietf-interfaces", "2018-02-20"), 5*time.Second)
		if err != nil {
			t.Fatalf("session %d get-schema: %v", i, err)
		}
		sub, err := netconfRPCWithin(f, "2", vrpNGSubscriptionReq(12), 5*time.Second)
		if err != nil {
			t.Fatalf("session %d get subscription: %v", i, err)
		}
		if i == 0 {
			firstCID, firstSchema, firstSub = m[1], schema, sub
		} else if m[1] != firstCID || schema != firstSchema || sub != firstSub {
			t.Fatalf("session %d differs from session 0", i)
		}
		if r, err := netconfRPCWithin(f, "3", `<close-session/>`, 5*time.Second); err != nil || !strings.Contains(r, "<ok/>") {
			t.Fatalf("session %d close: %q %v", i, r, err)
		}
		_ = cl.Close()
	}
}

// TestNetconfCallHomePublicKeyLogin checks that an authorized key also logs
// in on a call-home connection.
func TestNetconfCallHomePublicKeyLogin(t *testing.T) {
	withCallHomeTiming(t, 100*time.Millisecond, time.Hour)
	key := newNetconfTestSigner(t)
	mgr := useNetconfTestManager(t, true)
	mgr.netconfAuthorizedKeys = [][]byte{key.PublicKey().Marshal()}
	dev, _, _ := newJunosListenDevice(t, mgr)
	ln := newCallHomeListener(t)
	startCallHome(t, mgr, dev, ln.Addr().String(), "")
	c := acceptCallHome(t, ln, 2*time.Second)
	readPreamble(t, c, len(junosCallHomePreamble(dev.sysName)))
	sc, chans, reqs, err := ssh.NewClientConn(c, c.RemoteAddr().String(), &ssh.ClientConfig{
		User:            USERNAME,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(key)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), //nolint:gosec // test server
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("key login over call home: %v", err)
	}
	client := ssh.NewClient(sc, chans, reqs)
	t.Cleanup(func() { _ = client.Close() })
	if _, hello := netconfHello(t, client); !strings.Contains(hello, "<session-id>") {
		t.Fatalf("no hello over call home:\n%s", hello)
	}
}

func TestVrpUnknownRPC(t *testing.T) {
	c := startVrpTestClient(t, newVrpTestDevice(false))
	r := c.rpc(`<get-config><source><running/></source></get-config>`)
	if !strings.Contains(r, "<error-tag>operation-not-supported</error-tag>") {
		t.Fatalf("unknown rpc:\n%s", r)
	}
	if r := c.rpc(`<close-session/>`); !strings.Contains(r, "<ok/>") {
		t.Fatalf("close-session:\n%s", r)
	}
	c.waitDone()
}

func TestNetconfPublicKeyLogin(t *testing.T) {
	good, bad := newNetconfTestSigner(t), newNetconfTestSigner(t)
	path := filepath.Join(t.TempDir(), "authorized_keys")
	body := "# nl6 test\n\n" + string(ssh.MarshalAuthorizedKey(good.PublicKey()))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	keys, err := loadNetconfAuthorizedKeys(path)
	if err != nil || len(keys) != 1 {
		t.Fatalf("loadNetconfAuthorizedKeys = %d keys, %v", len(keys), err)
	}

	mgr := useNetconfTestManager(t, true)
	mgr.netconfAuthorizedKeys = keys
	dev := newVrpTestDevice(false)
	dev.ID, dev.IP = "ne8000-test", net.IPv4(127, 0, 0, 1)
	mgr.devices[dev.ID] = dev
	dev.mu.Lock()
	err = dev.startNetconfServer()
	dev.mu.Unlock()
	if err != nil || dev.netconfListener == nil {
		t.Fatalf("startNetconfServer: %v", err)
	}
	t.Cleanup(func() {
		dev.mu.Lock()
		dev.stopNetconfServer()
		dev.mu.Unlock()
	})
	addr := dev.netconfListener.Addr().String()

	dial := func(user string, s ssh.Signer) (*ssh.Client, error) {
		return ssh.Dial("tcp", addr, &ssh.ClientConfig{
			User:            user,
			Auth:            []ssh.AuthMethod{ssh.PublicKeys(s)},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(), //nolint:gosec // test server
			Timeout:         5 * time.Second,
		})
	}
	cl, err := dial(USERNAME, good)
	if err != nil {
		t.Fatalf("authorized key refused: %v", err)
	}
	t.Cleanup(func() { _ = cl.Close() })
	f, _ := openNetconfOverSSH(t, cl)
	if r, err := netconfRPCWithin(f, "1", vrpGetSchemaReq("ietf-datastores", ""), 5*time.Second); err != nil || !strings.Contains(r, "module ietf-datastores") {
		t.Fatalf("VRP get-schema over SSH: %.300s %v", r, err)
	}
	if c, err := dial(USERNAME, bad); err == nil {
		_ = c.Close()
		t.Fatal("unknown key accepted")
	}
	if c, err := dial("other", good); err == nil {
		_ = c.Close()
		t.Fatal("authorized key accepted for another user")
	}
	// Password login stays.
	_ = dialNetconfTestSSH(t, addr)
}

func TestNetconfAuthorizedKeysBadFile(t *testing.T) {
	dir := t.TempDir()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	s, _ := ssh.NewSignerFromKey(priv)
	for name, body := range map[string]string{
		"garbage": string(ssh.MarshalAuthorizedKey(s.PublicKey())) + "not a key\n",
		"empty":   "# only a comment\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadNetconfAuthorizedKeys(p); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := loadNetconfAuthorizedKeys(filepath.Join(dir, "missing")); err == nil {
		t.Error("missing file: no error")
	}
}

func TestNetconfDialectTableVrp(t *testing.T) {
	d, ok := netconfDialectFor(&DeviceSimulator{resourceFile: "huawei_ne8000.json"})
	if !ok || d.Name != "vrp" || !d.SSH || d.TLS || d.CallHome || d.NewSession == nil {
		t.Fatalf("huawei_ne8000 = %+v, %v; want vrp over SSH only", d, ok)
	}
}

// An empty <id/> is a selection node (RFC 6241 6.2.4): it selects every
// subscription.
func TestVrpGetSubscriptionsEmptyIDSelectsAll(t *testing.T) {
	c := startVrpTestClient(t, newVrpTestDevice(true))
	in := vrpDataInner(t, c.rpc(`<get><filter type="subtree"><subscriptions xmlns="urn:ietf:params:xml:ns:yang:ietf-subscribed-notifications"><subscription><id/></subscription></subscriptions></filter></get>`))
	for _, id := range []string{"<id>6</id>", "<id>8</id>", "<id>11</id>", "<id>12</id>"} {
		if !strings.Contains(in, id) {
			t.Fatalf("missing %s in\n%.500s", id, in)
		}
	}
}
