/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// sixwindHostname is the sysName of the test device, and the hostname the
// captured goldens carry in place of the captured one.
const sixwindHostname = "vrouter-sim-1"

// sixwindStartKinds is the start burst in order: one subscription-started per
// subscription, then the sync push-update of each on-change subscription.
var sixwindStartKinds = []struct {
	kind string
	sub  uint32
}{
	{ypKindStarted, 100}, {ypKindStarted, 101}, {ypKindStarted, 102},
	{ypKindStarted, 103}, {ypKindStarted, 104}, {ypKindStarted, 106},
	{ypKindPush, 100}, {ypKindPush, 102}, {ypKindPush, 104},
}

const (
	ypKindStarted = "ietf-subscribed-notifications:subscription-started"
	ypKindPush    = "ietf-yang-push:push-update"
)

func newSixwindTestDevice(t *testing.T) (*DeviceSimulator, *InterfaceState) {
	t.Helper()
	sm := &SimulatorManager{resourcesCache: make(map[string]*DeviceResources)}
	res, err := sm.LoadSpecificResources("6wind_vrouter.json")
	if err != nil {
		t.Fatalf("load profile: %v", err)
	}
	mc := NewMetricsCycler(1, GetDeviceProfile("6wind_vrouter.json"), newBootClock(time.Now()))
	mc.InitIfCountersWithScenario(res, 1, IfErrorClean)
	ic := mc.ifCounters.Load()
	if ic == nil || ic.State() == nil {
		t.Fatal("6wind_vrouter has no interface state engine")
	}
	dev := &DeviceSimulator{ID: "vrouter-test", IP: net.IPv4(127, 0, 0, 1), resources: res,
		metricsCycler: mc, resourceFile: "6wind_vrouter.json"}
	dev.cachedSysName.Store(sixwindHostname)
	return dev, ic.State()
}

func startSixwindTest(t *testing.T, dev *DeviceSimulator, collector string, segSize int) (*YangPushExporter, *ypFakeClock) {
	t.Helper()
	fc := &ypFakeClock{now: ypTestStart()}
	e, err := NewYangPushExporter(dev, &DeviceYangPushConfig{Collector: collector, SegmentSize: segSize}, fc.Now)
	if err != nil {
		t.Fatalf("NewYangPushExporter: %v", err)
	}
	e.newTimer = fc.NewTimer
	t.Cleanup(func() { _ = e.Close() })
	e.Start()
	return e, fc
}

// readSixwindStart reads the start burst and checks its order.
func readSixwindStart(t *testing.T, c *ypCollector) []ypRecv {
	t.Helper()
	var out []ypRecv
	for i, want := range sixwindStartKinds {
		m := c.mustNext(t)
		if m.Kind != want.kind || m.SubID != want.sub {
			t.Fatalf("start message %d = %s id %d, want %s id %d", i, m.Kind, m.SubID, want.kind, want.sub)
		}
		out = append(out, m)
	}
	return out
}

// sixwindPeriodicTimers is the number of timers the 6WIND run loop arms: one
// per periodic subscription and no dampening timer, since it sends no
// push-change-update.
const sixwindPeriodicTimers = 3

func TestSixwindStartBurst(t *testing.T) {
	dev, _ := newSixwindTestDevice(t)
	c := newYPCollector(t)
	startSixwindTest(t, dev, c.addr(), defaultYangPushSegmentSize)
	msgs := readSixwindStart(t, c)
	for i, m := range msgs {
		if m.MsgID != uint32(i+1) || m.Seq != uint64(i+1) {
			t.Errorf("message %d: id %d seq %d, want %d", i, m.MsgID, m.Seq, i+1)
		}
		if m.PubID != 0 {
			t.Errorf("message %d: publisher id %d, want 0", i, m.PubID)
		}
		if m.Src.Port != msgs[0].Src.Port {
			t.Errorf("message %d from port %d, want every message from port %d", i, m.Src.Port, msgs[0].Src.Port)
		}
	}
	if m, ok := c.next(t, 100*time.Millisecond); ok {
		t.Fatalf("after the start burst got %s id %d", m.Kind, m.SubID)
	}
}

// The device sends no push-change-update: interface changes go out only in the
// next periodic push.
func TestSixwindNoChangeUpdate(t *testing.T) {
	dev, st := newSixwindTestDevice(t)
	sm := &SimulatorManager{}
	sm.mu.Lock()
	sm.indexDeviceByIP(dev)
	sm.mu.Unlock()
	c := newYPCollector(t)
	_, fc := startSixwindTest(t, dev, c.addr(), defaultYangPushSegmentSize)
	readSixwindStart(t, c)
	waitArmedN(t, fc, sixwindPeriodicTimers)

	ens192 := sixwindIfIndex(t, dev, "ens192")
	if _, err := sm.mutateInterfaceState(dev.IP.String(), sixwindIfIndex(t, dev, "ens160"), true, OperDown, 0); err != nil {
		t.Fatal(err)
	}
	for n := range 4 {
		ypSetLink(st, ens192, ypFlap(n))
	}
	if m, ok := c.next(t, 300*time.Millisecond); ok {
		t.Fatalf("an interface change sent %s id %d", m.Kind, m.SubID)
	}
	fc.Advance(time.Minute)
	for range 3 {
		if m := c.mustNext(t); m.Kind != ypKindPush || !slices.Contains([]uint32{101, 103, 106}, m.SubID) {
			t.Fatalf("after the changes got %s id %d, want a periodic push-update", m.Kind, m.SubID)
		}
	}
	if m, ok := c.next(t, 100*time.Millisecond); ok {
		t.Fatalf("got %s id %d beyond the three periodic pushes", m.Kind, m.SubID)
	}
}

// sixwindIfIndex returns the ifIndex of the interface named name.
func sixwindIfIndex(t *testing.T, dev *DeviceSimulator, name string) int {
	t.Helper()
	for _, idx := range dev.metricsCycler.ifCounters.Load().IfIndices() {
		if devIfDescr(dev, idx) == name {
			return idx
		}
	}
	t.Fatalf("no interface %s", name)
	return 0
}

func TestSixwindPeriodicOffsets(t *testing.T) {
	dev, _ := newSixwindTestDevice(t)
	c := newYPCollector(t)
	_, fc := startSixwindTest(t, dev, c.addr(), defaultYangPushSegmentSize)
	readSixwindStart(t, c)
	waitArmedN(t, fc, sixwindPeriodicTimers)
	boundary := fc.Now().Add(50 * time.Second) // ypTestStart is 10 s past a boundary
	msgID := uint32(len(sixwindStartKinds))
	for k := range 2 {
		minute := boundary.Add(time.Duration(k) * time.Minute)
		for _, want := range []struct {
			sub    uint32
			offset time.Duration
		}{{101, 0}, {106, 4 * time.Second}, {103, 6 * time.Second}} {
			at := minute.Add(want.offset)
			fc.Advance(at.Sub(fc.Now()))
			m := c.mustNext(t)
			msgID++
			if m.Kind != ypKindPush || m.SubID != want.sub || m.MsgID != msgID {
				t.Fatalf("minute %d +%s: got %s id %d message %d, want push-update %d message %d",
					k, want.offset, m.Kind, m.SubID, m.MsgID, want.sub, msgID)
			}
			if wantObs := at.UTC().Format(sixwindTimestampLayout); m.Obs != wantObs {
				t.Errorf("sub %d observation %s, want %s", want.sub, m.Obs, wantObs)
			}
			if m, ok := c.next(t, 50*time.Millisecond); ok {
				t.Fatalf("sub %s id %d fired together with sub %d", m.Kind, m.SubID, want.sub)
			}
		}
		waitArmedN(t, fc, sixwindPeriodicTimers)
	}
}

// ypDatagram is one UDP-notif datagram as received.
type ypDatagram struct {
	headerLen, length int
	pubID, msgID      uint32
	last              bool
	payload           []byte
}

// readDatagrams returns every datagram that arrives before the line is quiet
// for 200 ms.
func readDatagrams(t *testing.T, c *ypCollector) []ypDatagram {
	t.Helper()
	var out []ypDatagram
	buf := make([]byte, 65536)
	for {
		_ = c.conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, _, err := c.conn.ReadFromUDP(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return out
			}
			t.Fatalf("collector read: %v", err)
		}
		d := buf[:n]
		g := ypDatagram{headerLen: int(d[1]), length: n,
			pubID: binary.BigEndian.Uint32(d[4:8]), msgID: binary.BigEndian.Uint32(d[8:12]), last: true,
			payload: bytes.Clone(d[d[1]:])}
		if g.headerLen == udpNotifSegHeader {
			g.last = binary.BigEndian.Uint16(d[14:16])&1 == 1
		}
		out = append(out, g)
	}
}

// checkSegments checks the framing of the start burst at segment size seg:
// every segmented message fills each segment but the last, and the headers are
// 12 bytes unsegmented and 16 segmented, with publisher id 0, and every
// message reassembles into JSON. It returns the number of segments of each
// message id.
func checkSegments(t *testing.T, grams []ypDatagram, seg int) map[uint32]int {
	t.Helper()
	segs := map[uint32]int{}
	bodies := map[uint32][]byte{}
	for _, g := range grams {
		segs[g.msgID]++
		bodies[g.msgID] = append(bodies[g.msgID], g.payload...)
	}
	for id, b := range bodies {
		if !json.Valid(b) {
			t.Errorf("message %d does not reassemble into JSON", id)
		}
	}
	for i, g := range grams {
		if g.pubID != 0 {
			t.Errorf("datagram %d: publisher id %d, want 0", i, g.pubID)
		}
		switch {
		case segs[g.msgID] == 1 && g.headerLen != udpNotifBaseHeader:
			t.Errorf("datagram %d (message %d, unsegmented): header %d bytes, want %d", i, g.msgID, g.headerLen, udpNotifBaseHeader)
		case segs[g.msgID] > 1 && g.headerLen != udpNotifSegHeader:
			t.Errorf("datagram %d (message %d, segmented): header %d bytes, want %d", i, g.msgID, g.headerLen, udpNotifSegHeader)
		case segs[g.msgID] > 1 && !g.last && g.length != seg:
			t.Errorf("datagram %d (message %d): %d bytes, want %d in every segment but the last", i, g.msgID, g.length, seg)
		case g.length > seg:
			t.Errorf("datagram %d (message %d): %d bytes over the segment size %d", i, g.msgID, g.length, seg)
		}
	}
	return segs
}

func TestSixwindFraming(t *testing.T) {
	dev, _ := newSixwindTestDevice(t)
	c := newYPCollector(t)
	startSixwindTest(t, dev, c.addr(), defaultYangPushSegmentSize)
	segs := checkSegments(t, readDatagrams(t, c), defaultYangPushSegmentSize)
	// Message 8 is the sync push-update of 102, the whole hardware tree.
	if segs[8] < 2 {
		t.Fatalf("the sync push-update of 102 went out in %d segment(s), want several", segs[8])
	}
	if len(segs) != len(sixwindStartKinds) {
		t.Fatalf("received %d messages, want %d", len(segs), len(sixwindStartKinds))
	}
}

func TestSixwindSmallSegmentSize(t *testing.T) {
	dev, _ := newSixwindTestDevice(t)
	c := newYPCollector(t)
	const seg = 576
	startSixwindTest(t, dev, c.addr(), seg)
	if segs := checkSegments(t, readDatagrams(t, c), seg); len(segs) != len(sixwindStartKinds) {
		t.Fatalf("received %d messages, want %d", len(segs), len(sixwindStartKinds))
	}
}

func TestSixwindCollectorUnreachable(t *testing.T) {
	dev, _ := newSixwindTestDevice(t)
	dead, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	addr := dead.LocalAddr().String()
	_ = dead.Close()
	e, fc := startSixwindTest(t, dev, addr, defaultYangPushSegmentSize)
	waitArmedN(t, fc, sixwindPeriodicTimers)
	// As TestYangPushCollectorUnreachable: not every send fails, because macOS
	// rate-limits ICMP, so the count must keep rising over many ticks. After
	// each tick all three periodic timers are armed again.
	tick := func(n int) uint64 {
		for range n {
			fc.Advance(time.Minute)
			waitArmedN(t, fc, sixwindPeriodicTimers)
			time.Sleep(20 * time.Millisecond)
		}
		t.Logf("failures %d segments %d messages %d", e.sendFailures.Load(), e.segmentsSent.Load(), e.messagesSent.Load())
		return e.sendFailures.Load()
	}
	first := tick(5)
	second := tick(10)
	if first == 0 || second <= first {
		t.Fatalf("send_failures after 5 ticks %d, after 15 ticks %d; want >0 and growing", first, second)
	}
}

func TestSixwindFidelityMutes(t *testing.T) {
	withFidelity(t, true)
	dev, st := newSixwindTestDevice(t)
	c := newYPCollector(t)
	e, fc := startSixwindTest(t, dev, c.addr(), defaultYangPushSegmentSize)
	waitArmedN(t, fc, sixwindPeriodicTimers)
	fc.Advance(time.Minute)
	waitArmedN(t, fc, sixwindPeriodicTimers)
	ypSetLink(st, sixwindIfIndex(t, dev, "ens192"), OperDown)
	if m, ok := c.next(t, 300*time.Millisecond); ok {
		t.Fatalf("fidelity on, yet received %s id %d", m.Kind, m.SubID)
	}
	if e.fidelitySuppressed.Load() == 0 {
		t.Fatal("fidelity_suppressed = 0")
	}
	if e.messagesSent.Load() != 0 {
		t.Fatalf("messages_sent = %d with fidelity on", e.messagesSent.Load())
	}
}

func TestSixwindResourcesLoad(t *testing.T) {
	dev, _ := newSixwindTestDevice(t)
	var names []string
	for _, idx := range dev.metricsCycler.ifCounters.Load().IfIndices() {
		names = append(names, devIfDescr(dev, idx))
	}
	slices.Sort(names)
	want := []string{"Loopback-A9", "Loppback-A9", "ens160", "ens192", "ens224", "lo0",
		"vlan-582", "vlan-583", "vlan-584", "vlan-585", "vlan-589"}
	if !slices.Equal(names, want) {
		t.Errorf("interfaces = %v, want %v", names, want)
	}
	hw := dev.resources.Hardware
	network := 0
	for _, c := range hw {
		if c.Name == "network" {
			network++
		}
	}
	if len(hw) != 134 || network != 2 {
		t.Errorf("hardware has %d components, %d named network; want 134 (132 captured, 2 sensors) and 2", len(hw), network)
	}
}

// sixwindGoldenDir holds one golden per message kind and subscription.
const sixwindGoldenDir = "testdata/yangpush/6wind"

// sixwindGeneratedGoldens are the goldens written from nl6's own output (see
// the README). NL6_UPDATE_6WIND_GOLDEN=1 rewrites these, and only these: the
// others are cut from the capture.
var sixwindGeneratedGoldens = []string{
	"push-update-100", "push-update-101", "push-update-102", "push-update-103", "push-update-104",
}

// TestSixwindGolden compares every message kind of every subscription, after
// normalisation, with its golden.
func TestSixwindGolden(t *testing.T) {
	dev, _ := newSixwindTestDevice(t)
	c := newYPCollector(t)
	_, fc := startSixwindTest(t, dev, c.addr(), defaultYangPushSegmentSize)
	msgs := readSixwindStart(t, c)
	waitArmedN(t, fc, sixwindPeriodicTimers)
	fc.Advance(56 * time.Second) // past 101 at +50 s, 106 at +54 s and 103 at +56 s
	for range 3 {
		msgs = append(msgs, c.mustNext(t))
	}
	update := os.Getenv("NL6_UPDATE_6WIND_GOLDEN") != ""
	seen := map[string]bool{}
	for _, m := range msgs {
		name := fmt.Sprintf("%s-%d", m.Kind[strings.IndexByte(m.Kind, ':')+1:], m.SubID)
		seen[name] = true
		got := ypNormalise(t, m.Raw)
		path := filepath.Join(sixwindGoldenDir, name+".json")
		if update && slices.Contains(sixwindGeneratedGoldens, name) {
			if err := os.WriteFile(path, append(got, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if want := ypNormalise(t, raw); !bytes.Equal(got, want) {
			t.Errorf("%s differs from its golden\n got: %s\nwant: %s", name, got, want)
		}
	}
	for _, name := range append([]string{"subscription-started-100", "subscription-started-101",
		"subscription-started-102", "subscription-started-103", "subscription-started-104",
		"subscription-started-106", "push-update-106"}, sixwindGeneratedGoldens...) {
		if !seen[name] {
			t.Errorf("no message matched golden %s", name)
		}
	}
}

// ypNormalise returns the compact JSON of raw with every value that moves
// between runs replaced by "*", member order kept: event-time, the observation
// timestamp, sequence-number, every interface statistics value, a sensor's
// value and value-timestamp, and the instants of a derived link alarm.
func ypNormalise(t *testing.T, raw []byte) []byte {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out bytes.Buffer
	if err := ypNormaliseValue(dec, &out, "", ypNormCtx{}); err != nil {
		t.Fatalf("normalise: %v\n%s", err, raw)
	}
	return out.Bytes()
}

// ypNormCtx says which enclosing containers the current value sits in.
type ypNormCtx struct {
	statistics, sensorData, linkAlarm, statusChange, alarmList bool
}

// ypNormalisedKey reports whether the value of key in ctx moves between runs.
func ypNormalisedKey(key string, ctx ypNormCtx) bool {
	switch {
	case key == "event-time", key == "sequence-number", key == "ietf-yp-observation:timestamp":
		return true
	case ctx.statistics:
		return true
	case ctx.sensorData && (key == "value" || key == "value-timestamp"):
		return true
	case ctx.alarmList && key == "last-changed":
		return true
	case ctx.statusChange && ctx.linkAlarm && key == "time":
		return true
	case !ctx.statusChange && ctx.linkAlarm:
		return key == "time-created" || key == "last-raised" || key == "last-changed"
	}
	return false
}

func ypNormaliseValue(dec *json.Decoder, out *bytes.Buffer, key string, ctx ypNormCtx) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			out.WriteByte('{')
			child := ctx
			switch key {
			case "statistics":
				child.statistics = true
			case "sensor-data":
				child.sensorData = true
			case "status-change":
				child.statusChange = true
			case "alarm-list":
				child.alarmList = true
			case "alarm":
				// An alarm's own last-changed is checked unless it is a link alarm.
				child.alarmList = false
			}
			for n := 0; dec.More(); n++ {
				kt, err := dec.Token()
				if err != nil {
					return err
				}
				k := kt.(string)
				if n > 0 {
					out.WriteByte(',')
				}
				ypStr(out, k)
				out.WriteByte(':')
				if ypNormalisedKey(k, child) {
					if err := ypSkipValue(dec); err != nil {
						return err
					}
					out.WriteString(`"*"`)
					continue
				}
				if k == "alarm-type-id" {
					var id string
					if err := dec.Decode(&id); err != nil {
						return err
					}
					child.linkAlarm = id == "vrouter-alarm:link-alarm"
					ypStr(out, id)
					continue
				}
				if err := ypNormaliseValue(dec, out, k, child); err != nil {
					return err
				}
			}
			if _, err := dec.Token(); err != nil {
				return err
			}
			out.WriteByte('}')
		case '[':
			out.WriteByte('[')
			for n := 0; dec.More(); n++ {
				if n > 0 {
					out.WriteByte(',')
				}
				// A list entry keeps the list's name as its context key.
				if err := ypNormaliseValue(dec, out, key, ctx); err != nil {
					return err
				}
			}
			if _, err := dec.Token(); err != nil {
				return err
			}
			out.WriteByte(']')
		}
	case string:
		ypStr(out, v)
	case json.Number:
		out.WriteString(v.String())
	case bool:
		if v {
			out.WriteString("true")
		} else {
			out.WriteString("false")
		}
	case nil:
		out.WriteString("null")
	}
	return nil
}

func ypSkipValue(dec *json.Decoder) error {
	var skip json.RawMessage
	err := dec.Decode(&skip)
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// The resource listing and the round-robin category filter class a type by
// name. A router that falls through to "Other" is listed apart from the other
// routers.
func TestSixwindVrouterIsANetworkDevice(t *testing.T) {
	if got := getDeviceCategoryFromName("6wind_vrouter"); got != "Network Devices" {
		t.Errorf("category %q, want Network Devices", got)
	}
}
