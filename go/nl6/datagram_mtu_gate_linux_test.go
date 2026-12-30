//go:build linux

/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The datagram-size gate for nl6#488.
//
// Every UDP-emitting subsystem must produce datagrams whose FRAME fits the
// egress path. Three of them got that wrong (nl6#485 flow, nl6#487 trap,
// nl6#489 getbulk) and the class kept recurring because nothing checked it
// automatically: the only evidence was a tcpdump run by hand, once, per change.
//
// This gate asks the KERNEL instead of watching the wire. With
// IP_MTU_DISCOVER=IP_PMTUDISC_INTERFACE the kernel REFUSES to fragment locally:
// a datagram whose frame exceeds the egress interface's MTU fails the send with
// EMSGSIZE rather than being silently split. The MTU is read from that
// interface, so the assertion holds on an overlay or a tunnel too rather than
// assuming 1500.
//
// NOT IP_PMTUDISC_DO, which also refuses. It sets Don't-Fragment on the wire,
// so a router with a smaller MTU anywhere on the way answers with an ICMP error.
// That lowers the route's MTU after the probe has read it, and the kernel
// reports the error on the NEXT send whatever its size, so datagrams that fit
// were refused and the gate failed on hosts behind such a router.
//
// What it does NOT prove: this is a local send-time check, not an observation
// of what left the host. A manual tcpdump capture remains the ground truth; this
// is the per-PR regression gate. The cheap check must not be allowed to retire
// the expensive one. It also does not see an MTU set only on a route
// (`ip route ... mtu`): the limit is the interface's.
//
// Linux-only: IP_MTU_DISCOVER and the netlink route lookup are Linux
// interfaces, and nl6's network paths are Linux-only anyway.

// pmtuProbe is a UDP socket that refuses to fragment, plus the MTU of the
// interface its route leaves through.
type pmtuProbe struct {
	conn *net.UDPConn
	addr *net.UDPAddr
	mtu  int
}

// newPMTUProbe connects to a discardable but routable destination and puts the
// socket in "never fragment" mode.
//
// TEST-NET-1 (RFC 5737) is reserved for documentation and is not expected to
// answer — which is fine, because nothing here needs a reply. What is needed is
// a route, so the kernel picks a real egress interface rather than loopback.
//
// Returns nil when the environment cannot answer the question, which the caller
// must treat as a SKIP rather than a pass (see the note on task 4.4): a green
// from an environment that could not have shown the failure is not a green.
func newPMTUProbe(t *testing.T) *pmtuProbe {
	t.Helper()

	c, err := net.Dial("udp4", "192.0.2.1:9999")
	if err != nil {
		t.Skipf("no IPv4 route to a test destination (%v); the gate cannot run here", err)
	}
	uc := c.(*net.UDPConn)
	t.Cleanup(func() { uc.Close() })

	raw, err := uc.SyscallConn()
	if err != nil {
		t.Skipf("SyscallConn: %v", err)
	}
	var serr error
	if cerr := raw.Control(func(fd uintptr) {
		serr = unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_MTU_DISCOVER, unix.IP_PMTUDISC_INTERFACE)
	}); cerr != nil {
		t.Skipf("raw.Control: %v", cerr)
	}
	if serr != nil {
		t.Skipf("IP_MTU_DISCOVER unavailable: %v", serr)
	}
	egress, err := egressInterface(uc.LocalAddr().(*net.UDPAddr), uc.RemoteAddr().(*net.UDPAddr))
	if err != nil {
		t.Skipf("cannot find the egress interface (%v); the gate cannot run here", err)
	}
	mtu := egress.MTU

	// An MTU this large means nothing nl6 emits could fragment, so the gate
	// would pass vacuously. Loopback (65536) lands here — which is exactly the
	// blindness that let nl6#485 ship through every in-process measurement.
	if mtu > 4096 {
		t.Skipf("route MTU is %d; nothing nl6 emits can fragment at that size, so a pass "+
			"here would carry no information (this is what loopback's 65536 does)", mtu)
	}

	return &pmtuProbe{conn: uc, addr: uc.RemoteAddr().(*net.UDPAddr), mtu: mtu}
}

// egressInterface returns the interface an IPv4 UDP datagram from src to dst
// leaves through. Its MTU is the limit an IP_PMTUDISC_INTERFACE socket enforces.
//
// It asks the kernel's routing table, because the interface that carries src can
// be another one: a route may prefer a source address that sits on loopback or a
// dummy interface. getsockopt(IP_MTU) does not give the limit either: it reports
// a smaller path MTU once any socket has made the kernel learn one.
//
// The ports are part of the question, because a policy rule can route on them.
func egressInterface(src, dst *net.UDPAddr) (*net.Interface, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return nil, fmt.Errorf("netlink socket: %w", err)
	}
	defer unix.Close(fd)

	// An RTM_GETROUTE request: struct nlmsghdr, struct rtmsg, the attributes.
	ne := binary.NativeEndian
	req := make([]byte, 4, 128) // the total length, set below
	req = ne.AppendUint16(req, unix.RTM_GETROUTE)
	req = ne.AppendUint16(req, unix.NLM_F_REQUEST)
	req = append(req, make([]byte, 8)...)                  // sequence, port ID
	req = append(req, unix.AF_INET, 32, 32)                // family, dst and src prefix length
	req = append(req, make([]byte, unix.SizeofRtMsg-3)...) // the rest of rtmsg
	for _, a := range []struct {
		typ   uint16
		value []byte
	}{
		{unix.RTA_DST, dst.IP.To4()},
		{unix.RTA_SRC, src.IP.To4()},
		{unix.RTA_IP_PROTO, []byte{unix.IPPROTO_UDP}},
		{unix.RTA_SPORT, binary.BigEndian.AppendUint16(nil, uint16(src.Port))},
		{unix.RTA_DPORT, binary.BigEndian.AppendUint16(nil, uint16(dst.Port))},
	} {
		req = ne.AppendUint16(req, uint16(unix.SizeofRtAttr+len(a.value)))
		req = ne.AppendUint16(req, a.typ)
		req = append(req, a.value...)
		for len(req)%unix.RTA_ALIGNTO != 0 {
			req = append(req, 0)
		}
	}
	ne.PutUint32(req, uint32(len(req)))
	if err := unix.Sendto(fd, req, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return nil, fmt.Errorf("route request: %w", err)
	}

	buf := make([]byte, 4096)
	n, _, err := unix.Recvfrom(fd, buf, 0)
	if err != nil {
		return nil, fmt.Errorf("route reply: %w", err)
	}
	msgs, err := syscall.ParseNetlinkMessage(buf[:n])
	if err != nil {
		return nil, fmt.Errorf("route reply: %w", err)
	}
	for _, m := range msgs {
		if m.Header.Type == unix.NLMSG_ERROR {
			// struct nlmsgerr starts with the negated errno.
			return nil, fmt.Errorf("route request refused: %w", syscall.Errno(-int32(ne.Uint32(m.Data))))
		}
		if m.Header.Type != unix.RTM_NEWROUTE {
			continue
		}
		attrs, err := syscall.ParseNetlinkRouteAttr(&m)
		if err != nil {
			return nil, fmt.Errorf("route reply: %w", err)
		}
		for _, a := range attrs {
			if a.Attr.Type == unix.RTA_OIF {
				return net.InterfaceByIndex(int(ne.Uint32(a.Value)))
			}
		}
	}
	return nil, fmt.Errorf("the kernel names no route from %s to %s", src, dst)
}

// budget is the payload ceiling implied by the interface MTU.
func (p *pmtuProbe) budget() int { return p.mtu - ipv4HeaderBytes - udpHeaderBytes }

// wouldFragment reports whether a payload of n bytes would need fragmenting on
// this route, by attempting the send and inspecting the error.
func (p *pmtuProbe) wouldFragment(t *testing.T, payload []byte) bool {
	t.Helper()
	_, err := p.conn.Write(payload)
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EMSGSIZE) {
		return true
	}
	// Anything else (no route to host, network unreachable) is an environment
	// problem, not an answer about size.
	t.Skipf("send failed for a reason other than size (%v); the gate cannot run here", err)
	return false
}

// TestPMTUGate_DetectsAKnownBadSize is task 5: prove the gate can see the
// failure before trusting a pass from it. A payload one byte past the budget
// must be refused, and one at the budget must not be.
func TestPMTUGate_DetectsAKnownBadSize(t *testing.T) {
	p := newPMTUProbe(t)
	t.Logf("route MTU %d; payload budget %d", p.mtu, p.budget())

	if p.wouldFragment(t, make([]byte, p.budget())) {
		t.Errorf("a payload of exactly the budget (%d B, frame %d B) was refused; the gate's "+
			"boundary is wrong and it would fail correct builds", p.budget(), p.mtu)
	}
	if !p.wouldFragment(t, make([]byte, p.budget()+1)) {
		t.Fatalf("a payload one byte over the budget (%d B, frame %d B) was ACCEPTED; the gate "+
			"cannot detect oversized datagrams and every pass from it is meaningless",
			p.budget()+1, p.mtu+1)
	}
}

// TestPMTUGate_FlowDatagramsFitTheRoute takes the datagrams the real
// FlowExporter.Tick emits and replays each one through a never-fragment socket.
// This is the automated form of the manual tcpdump check.
//
// Tick is driven against an ordinary loopback listener rather than the probe
// socket, because Tick does not return write errors: a failed WriteTo is logged
// once and counted in SendFailures, which names neither the datagram nor
// EMSGSIZE. Collecting the bytes and sending them ourselves keeps the assertion
// on the datagrams Tick actually produces and says which one is too big.
func TestPMTUGate_FlowDatagramsFitTheRoute(t *testing.T) {
	restoreLinkMTU(t)
	p := newPMTUProbe(t)

	// Match the simulator's budget to the route, which is what an operator does
	// with -datagram-mtu on a lower-MTU path.
	if err := SetLinkMTU(p.mtu); err != nil {
		t.Fatalf("SetLinkMTU(%d): %v", p.mtu, err)
	}

	for _, tc := range []struct {
		protocol string
		encoder  FlowEncoder
	}{
		{"netflow9", NetFlow9Encoder{}},
		{"ipfix", IPFIXEncoder{}},
		{"netflow5", &NetFlow5Encoder{}},
		{"sflow", SFlowEncoder{}},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			ln, ch := testUDPListener(t)
			defer ln.Close()
			conn := testSender(t)
			defer conn.Close()

			fe := newTestFlowExporter(testDevice("10.1.2.7"), mtuTestProfile(),
				1*time.Millisecond, 1*time.Millisecond, 10*time.Minute)
			fe.protocol = tc.protocol
			if tc.protocol == "sflow" {
				fe.counterSources = []CounterSource{NewCPUCounterSource(nil)}
			}

			// Two ticks: the first carries a template (larger overhead), the
			// second is data-only. Both fill toward the same ceiling.
			var datagrams [][]byte
			for i := 0; i < 2; i++ {
				fillExpiredFlows(t, fe, 240)
				tickWithEncoder(fe, time.Now(), tc.encoder, conn,
					ln.LocalAddr().(*net.UDPAddr), testPool())
				datagrams = append(datagrams, drainPackets(ch)...)
			}
			if len(datagrams) == 0 {
				t.Fatal("Tick emitted nothing; the gate would pass vacuously")
			}

			largest := 0
			for i, d := range datagrams {
				if len(d) > largest {
					largest = len(d)
				}
				if p.wouldFragment(t, d) {
					t.Errorf("datagram %d of %d is %d B (frame %d B) and needs fragmenting on a "+
						"route with MTU %d — %s pagination is over budget",
						i, len(datagrams), len(d), len(d)+ipv4HeaderBytes+udpHeaderBytes,
						p.mtu, tc.protocol)
				}
			}
			t.Logf("%s: %d datagrams, largest %d B (frame %d B) against route MTU %d",
				tc.protocol, len(datagrams), largest,
				largest+ipv4HeaderBytes+udpHeaderBytes, p.mtu)
		})
	}
}

// TestPMTUGate_FlowRefusesWhenBudgetExceedsRoute is the negative control for
// the flow path, and it needs no code revert: raising -datagram-mtu above the
// route's real MTU reproduces exactly the pre-nl6#485 condition, where the
// budget was the full MTU rather than the MTU minus headers.
func TestPMTUGate_FlowRefusesWhenBudgetExceedsRoute(t *testing.T) {
	restoreLinkMTU(t)
	p := newPMTUProbe(t)

	// Budget = route MTU + headers, i.e. datagrams sized to the frame limit
	// with no room for the headers. This is the bug.
	if err := SetLinkMTU(p.mtu + ipv4HeaderBytes + udpHeaderBytes); err != nil {
		t.Fatalf("SetLinkMTU: %v", err)
	}
	if maxFlowPayloadIPv4 <= p.budget() {
		t.Fatalf("budget %d did not exceed the route budget %d; the control is not testing anything",
			maxFlowPayloadIPv4, p.budget())
	}

	fe := newTestFlowExporter(testDevice("10.1.2.7"), mtuTestProfile(),
		1*time.Millisecond, 1*time.Millisecond, 10*time.Minute)
	fe.seqNo = 1 // suppress the template so every datagram is a full data one
	fe.lastTempl = time.Now()
	fillExpiredFlows(t, fe, 240)

	// Send the largest payload this budget produces directly, so the assertion
	// is on the size rather than on Tick's error swallowing.
	oversized := make([]byte, maxFlowPayloadIPv4)
	if !p.wouldFragment(t, oversized) {
		t.Fatalf("a %d B payload (frame %d B) was accepted on a route with MTU %d — the gate "+
			"cannot detect the very condition nl6#485 was about",
			len(oversized), len(oversized)+28, p.mtu)
	}
}

// TestPMTUGate_TrapNotificationsFitTheRoute covers the trap path (nl6#487),
// closing that change's task 6.4 and its untested 6.3.
func TestPMTUGate_TrapNotificationsFitTheRoute(t *testing.T) {
	restoreLinkMTU(t)
	p := newPMTUProbe(t)
	if err := SetLinkMTU(p.mtu); err != nil {
		t.Fatalf("SetLinkMTU(%d): %v", p.mtu, err)
	}

	ctx := worstCaseTrapCtx()
	ctx.Detail = worstCaseDetail
	for src, c := range shippedTrapCatalogs(t) {
		if d := c.ApplySizeBudget(maxTrapPDU, src); len(d) > 0 {
			t.Logf("%s: %d entries disabled at route MTU %d: %v", src, len(d), p.mtu, d)
		}
		for _, e := range c.Entries {
			if e.oversized {
				continue // disabled entries never reach the wire, by design
			}
			vbs, err := e.Resolve(ctx, nil)
			if err != nil {
				t.Fatalf("resolve %s: %v", e.Name, err)
			}
			// Both PDU tags: TRAP and INFORM differ only in the tag and encode
			// to the same length, which nl6#487 task 6.3 asserted but never ran.
			for _, tag := range []byte{ASN1_TRAP_V2C, ASN1_INFORM_REQUEST} {
				pdu, err := encodeV2cNotificationFast(make([]byte, 0, 65535), tag,
					dryRenderCommunity, 1, e.pre, e.SnmpTrapOID, e.SnmpTrapEnterprise, ctx.Uptime, vbs)
				if err != nil {
					t.Errorf("%s/%s survived the size check but does not encode: %v", src, e.Name, err)
					continue
				}
				if p.wouldFragment(t, pdu) {
					t.Errorf("%s/%s (tag %#x) encodes to %d B, which needs fragmenting on a "+
						"route with MTU %d — a schedulable entry must always fit",
						src, e.Name, tag, len(pdu), p.mtu)
				}
			}
		}
	}
}

// TestPMTUGate_ReportsTheRouteMTU makes the environment visible in the test
// log. On an overlay a failure here is the -datagram-mtu decision (nl6#488),
// not a regression, and an operator reading CI output should not have to
// investigate twice to tell those apart.
func TestPMTUGate_ReportsTheRouteMTU(t *testing.T) {
	p := newPMTUProbe(t)
	t.Logf("route MTU %d, payload budget %d, simulator budget %d (-datagram-mtu %d)",
		p.mtu, p.budget(), maxFlowPayloadIPv4, linkMTU)
	if p.mtu < defaultLinkMTU {
		t.Logf("NOTE: this route is below the %d default. nl6 needs -datagram-mtu %d here, "+
			"or full-size datagrams fragment (nl6#488).", defaultLinkMTU, p.mtu)
	}
}

// TestPMTUGate_SNMPResponsesFitTheRoute covers the SNMP response path
// (nl6#489), which had no size bound at all before that change: handleGetBulk
// built maxRepetitions × repeaterCols bindings and handed the result to the
// kernel. At 10 columns × 127 repetitions that was a ~29 KB datagram in 20
// fragments.
//
// Responses are generated by the real handler and then replayed through the
// probe, the same shape as the flow case — a handler that swallows its own
// write error would otherwise hide the failure.
func TestPMTUGate_SNMPResponsesFitTheRoute(t *testing.T) {
	restoreLinkMTU(t)
	p := newPMTUProbe(t)
	if err := SetLinkMTU(p.mtu); err != nil {
		t.Fatalf("SetLinkMTU(%d): %v", p.mtu, err)
	}

	s := newSizeTestServer(64)
	for _, c := range []struct{ cols, rep int }{
		{30, 2},   // the OpenNMS collector default
		{10, 10},  // just past the old fragmentation onset
		{10, 127}, // the old single-byte parser ceiling
		{10, 1000},
		{30, 1000},
	} {
		name := fmt.Sprintf("cols%d_rep%d", c.cols, c.rep)
		t.Run(name, func(t *testing.T) {
			cols := columnsFor(c.cols)
			resp := s.handleGetBulk(cols[0], buildGetBulkPDU(0, c.rep, cols))
			if len(resp) == 0 {
				t.Fatal("empty response; the gate would pass vacuously")
			}
			if p.wouldFragment(t, resp) {
				t.Errorf("GETBULK response is %d B (frame %d B) and needs fragmenting on a "+
					"route with MTU %d — truncation is not bounding the response",
					len(resp), len(resp)+ipv4HeaderBytes+udpHeaderBytes, p.mtu)
			}
			t.Logf("%d cols x %d reps -> %d B (frame %d B), route MTU %d",
				c.cols, c.rep, len(resp), len(resp)+ipv4HeaderBytes+udpHeaderBytes, p.mtu)
		})
	}
}

// TestPMTUGate_SNMPRefusesWhenBudgetExceedsRoute is the negative control for
// the SNMP path: with the simulator's budget raised above the route's real MTU,
// the same walk must produce a datagram the kernel refuses. A gate that cannot
// see the failure proves nothing about the pass.
func TestPMTUGate_SNMPRefusesWhenBudgetExceedsRoute(t *testing.T) {
	restoreLinkMTU(t)
	p := newPMTUProbe(t)
	if err := SetLinkMTU(p.mtu + ipv4HeaderBytes + udpHeaderBytes); err != nil {
		t.Fatalf("SetLinkMTU: %v", err)
	}
	if maxSNMPResponseSize <= p.budget() {
		t.Fatalf("budget %d did not exceed the route budget %d; the control tests nothing",
			maxSNMPResponseSize, p.budget())
	}

	s := newSizeTestServer(64)
	cols := columnsFor(10)
	resp := s.handleGetBulk(cols[0], buildGetBulkPDU(0, 127, cols))
	if !p.wouldFragment(t, resp) {
		t.Fatalf("a %d B response (frame %d B) was accepted on a route with MTU %d — the gate "+
			"cannot detect an oversized SNMP response",
			len(resp), len(resp)+ipv4HeaderBytes+udpHeaderBytes, p.mtu)
	}
}
