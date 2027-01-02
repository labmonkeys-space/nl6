/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"strings"
	"testing"
	"time"
)

// An SNMPv3 GET or GETNEXT answers its whole variable-bindings list (RFC 3416
// §4.2.1 and §4.2.2), as v1/v2c does. A manager that asks for several objects
// and gets one binding back has no signal that the others were dropped.

// v3ReadMsg is a request as the dispatcher hands it on: the scoped PDU is
// plaintext, in contents form. declaredMax is its msgMaxSize.
func v3ReadMsg(s *SNMPServer, pduTag byte, oids []string, declaredMax int) *SNMPv3Message {
	msg := v3PrivSeed(s)
	msg.GlobalData.MsgMaxSize = declaredMax
	if s.v3Config.AuthProtocol != SNMPV3_AUTH_NONE {
		msg.GlobalData.MsgFlags |= SNMPV3_MSG_FLAG_AUTH
	}
	if s.v3Config.PrivProtocol != SNMPV3_PRIV_NONE {
		msg.GlobalData.MsgFlags |= SNMPV3_MSG_FLAG_PRIV
	}
	msg.ScopedPDU = v3ReadScopedPDU(s, pduTag, oids)
	return msg
}

// v3ReadScopedPDU carries the PDU of snmpRequestAt, so a v3 request and its
// v2c twin ask the same thing with the same request-id.
func v3ReadScopedPDU(s *SNMPServer, pduTag byte, oids []string) []byte {
	scoped := encodeOctetString(s.v3Config.EngineID)
	scoped = append(scoped, encodeOctetString("")...)
	return append(scoped, v2cPDUOf(snmpRequestAt(pduTag, snmpVersion2c, oids))...)
}

// v2cPDUOf returns the PDU of a v1/v2c message, from its tag on.
func v2cPDUOf(message []byte) []byte {
	_, pos := parseLength(message, 1)
	for range 2 { // version, community
		n, after := parseLength(message, pos+1)
		pos = after + n
	}
	return message[pos:]
}

// v3RequestOverTheWire is the message a manager would send, encrypted and
// signed at the level the device is configured for.
func v3RequestOverTheWire(t *testing.T, s *SNMPServer, scopedPDU []byte) []byte {
	t.Helper()
	scoped := encodeSequence(scopedPDU)
	if s.v3Config.PrivProtocol == SNMPV3_PRIV_NONE {
		return assembleV3(s, scoped, nil, false)
	}
	st := s.usmState()
	boots, engineTime := st.engineBoots, st.engineTimeSeconds()
	cipherText, privParams, err := s.encryptScopedPDUAt(scoped, boots, engineTime)
	if err != nil {
		t.Fatalf("encrypt the request: %v", err)
	}
	return assembleV3At(s, encodeOctetString(string(cipherText)), privParams, true, boots, engineTime)
}

// v3ResponsePDU decrypts a response when needed and returns its PDU bytes.
func v3ResponsePDU(t *testing.T, s *SNMPServer, resp []byte) []byte {
	t.Helper()
	msg, err := s.parseSNMPv3Message(resp)
	if err != nil {
		t.Fatalf("parse the response: %v", err)
	}
	scoped := msg.ScopedPDU
	if msg.GlobalData.MsgFlags&SNMPV3_MSG_FLAG_PRIV != 0 {
		dec, err := s.decryptScopedPDUAt(scoped, msg.SecurityParams.PrivParams,
			msg.SecurityParams.AuthoritativeEngineBoots, msg.SecurityParams.AuthoritativeEngineTime)
		if err != nil {
			t.Fatalf("decrypt the response: %v", err)
		}
		scoped = expectSeq(t, dec, "decrypted scoped PDU")
	}
	pos := skipTLV(t, scoped, 0, "contextEngineID")
	return scoped[skipTLV(t, scoped, pos, "contextName"):]
}

var v3ReadLevels = []struct {
	name       string
	auth, priv int
}{
	{"noAuthNoPriv", SNMPV3_AUTH_NONE, SNMPV3_PRIV_NONE},
	{"authNoPriv", SNMPV3_AUTH_SHA1, SNMPV3_PRIV_NONE},
	{"authPriv/des", SNMPV3_AUTH_MD5, SNMPV3_PRIV_DES},
	{"authPriv/aes128", SNMPV3_AUTH_SHA1, SNMPV3_PRIV_AES128},
}

const v3ReadAbsent = ".1.3.6.1.2.1.99.1.0"

// v3ReadFixture has a string, an INTEGER and a Counter64 column, and long
// values under ifAlias for the responses that must not fit.
func v3ReadFixture() map[string]string {
	vals := map[string]string{".1.3.6.1.2.1.1.1.0": "dev"}
	for i := 1; i <= 8; i++ {
		vals[fmt.Sprintf(".1.3.6.1.2.1.2.2.1.2.%d", i)] = fmt.Sprintf("Gi0/%d", i)
		vals[fmt.Sprintf(".1.3.6.1.2.1.2.2.1.3.%d", i)] = "6"
		vals[fmt.Sprintf(".1.3.6.1.2.1.31.1.1.1.6.%d", i)] = fmt.Sprint(1<<40 + i)
		vals[fmt.Sprintf(".1.3.6.1.2.1.31.1.1.1.18.%d", i)] = strings.Repeat("X", 200)
	}
	return vals
}

func v3ReadServer(auth, priv int) *SNMPServer {
	s := v3TestServer(v3ReadFixture())
	s.v3Config.AuthProtocol = auth
	s.v3Config.PrivProtocol = priv
	return s
}

// The response PDU of a v3 GET or GETNEXT is byte-identical to the v2c one, so
// order, naming, types, exceptions and tooBig all follow the v2c path. The
// binding count is checked on its own, because two empty answers also agree.
func TestV3ReadAnswersEveryBindingLikeV2c(t *testing.T) {
	aliases := make([]string, 8)
	for i := range aliases {
		aliases[i] = fmt.Sprintf(".1.3.6.1.2.1.31.1.1.1.18.%d", i+1)
	}
	many := make([]string, maxGetNextBindings()+20)
	for i := range many {
		many[i] = ".1.3"
	}
	rows := []struct {
		name      string
		tag       byte
		oids      []string
		want      []string // OIDs answered, in order
		errStatus int
	}{
		{"get one", ASN1_GET_REQUEST, []string{".1.3.6.1.2.1.1.1.0"}, []string{".1.3.6.1.2.1.1.1.0"}, 0},
		{"get several, one absent, one Counter64, one twice, out of order", ASN1_GET_REQUEST,
			[]string{".1.3.6.1.2.1.31.1.1.1.6.2", v3ReadAbsent, ".1.3.6.1.2.1.2.2.1.3.1", ".1.3.6.1.2.1.1.1.0", ".1.3.6.1.2.1.31.1.1.1.6.2"},
			[]string{".1.3.6.1.2.1.31.1.1.1.6.2", v3ReadAbsent, ".1.3.6.1.2.1.2.2.1.3.1", ".1.3.6.1.2.1.1.1.0", ".1.3.6.1.2.1.31.1.1.1.6.2"}, 0},
		{"get absent first", ASN1_GET_REQUEST, []string{v3ReadAbsent, ".1.3.6.1.2.1.1.1.0"},
			[]string{v3ReadAbsent, ".1.3.6.1.2.1.1.1.0"}, 0},
		{"get more than a getnext may carry", ASN1_GET_REQUEST, many, many, 0},
		{"get too big", ASN1_GET_REQUEST, aliases, nil, snmpErrTooBig},
		{"getnext one", ASN1_GET_NEXT, []string{".1.3.6.1.2.1.2.2.1.2"}, []string{".1.3.6.1.2.1.2.2.1.2.1"}, 0},
		{"getnext several columns, one past the end, one onto a Counter64", ASN1_GET_NEXT,
			[]string{".1.3.6.1.2.1.2.2.1.3.4", ".1.3.6.1.2.1.31.1.1.1.18.8", ".1.3.6.1.2.1.31.1.1.1.6", ".1.3.6.1.2.1.2.2.1.2.1"},
			[]string{".1.3.6.1.2.1.2.2.1.3.5", ".1.3.6.1.2.1.31.1.1.1.18.8", ".1.3.6.1.2.1.31.1.1.1.6.1", ".1.3.6.1.2.1.2.2.1.2.2"}, 0},
		{"getnext too big", ASN1_GET_NEXT, append([]string{".1.3.6.1.2.1.31.1.1.1.18"}, aliases[:7]...), nil, snmpErrTooBig},
	}
	for _, lvl := range v3ReadLevels {
		for _, r := range rows {
			t.Run(lvl.name+"/"+r.name, func(t *testing.T) {
				s := v3ReadServer(lvl.auth, lvl.priv)
				resp := s.handleSNMPv3Request(v3RequestOverTheWire(t, s, v3ReadScopedPDU(s, r.tag, r.oids)))
				if len(resp) == 0 {
					t.Fatal("no response")
				}
				if len(resp) > maxSNMPResponseSize {
					t.Errorf("response is %d bytes, over the %d-byte budget", len(resp), maxSNMPResponseSize)
				}
				got := decodeV3ResponsePossiblyEncrypted(t, s, resp, lvl.priv != SNMPV3_PRIV_NONE)
				if got.errStatus != r.errStatus || got.errIndex != 0 {
					t.Errorf("error-status %d index %d, want %d index 0", got.errStatus, got.errIndex, r.errStatus)
				}
				names := make([]string, 0, len(got.varbinds))
				for _, vb := range got.varbinds {
					names = append(names, vb.oid)
				}
				if fmt.Sprint(names) != fmt.Sprint(r.want) {
					t.Errorf("answered %v\nwant     %v", names, r.want)
				}
				v2c := v2cPDUOf(s.handleSNMPv2cRequest(snmpRequestAt(r.tag, snmpVersion2c, r.oids)))
				if pdu := v3ResponsePDU(t, s, resp); !bytes.Equal(pdu, v2c) {
					t.Errorf("the v3 response PDU differs from the v2c one:\nv3  % x\nv2c % x", pdu, v2c)
				}
			})
		}
	}
}

// LLDP objects and the topology ifAlias are computed per request, outside the
// resource map, and a GETNEXT reaches them from a static predecessor too.
func TestV3ReadServesLLDPLikeV2c(t *testing.T) {
	_, a, _, _ := lineTopology(t)
	s := a.snmpServer
	s.v3Config = v3TestServer(nil).v3Config
	remName := remOID(colLldpRemSysName, 1)
	for _, r := range []struct {
		tag   byte
		oids  []string
		want  string // name of the first binding
		value string
	}{
		{ASN1_GET_REQUEST, []string{remName, ".1.3.6.1.2.1.31.1.1.1.18.1"}, remName, "bravo"},
		{ASN1_GET_NEXT, []string{strings.TrimSuffix(remName, ".0.1.1"), ".1.0.8802", ".1.3.6.1.2.1.31.1.1.1.18"}, remName, "bravo"},
	} {
		resp := s.handleSNMPv3Request(v3RequestOverTheWire(t, s, v3ReadScopedPDU(s, r.tag, r.oids)))
		got := decodeV3Response(t, resp)
		if len(got.varbinds) != len(r.oids) || got.varbinds[0].oid != r.want || string(got.varbinds[0].value) != r.value {
			t.Errorf("PDU 0x%02x: answered %v, want %d bindings, the first %s = %s", r.tag, pairs(got.varbinds), len(r.oids), r.want, r.value)
		}
		v2c := v2cPDUOf(s.handleSNMPv2cRequest(snmpRequestAt(r.tag, snmpVersion2c, r.oids)))
		if pdu := v3ResponsePDU(t, s, resp); !bytes.Equal(pdu, v2c) {
			t.Errorf("PDU 0x%02x: the v3 response PDU differs from the v2c one:\nv3  % x\nv2c % x", r.tag, pdu, v2c)
		}
	}
}

// The bound is the smaller of the datagram budget and the msgMaxSize the
// manager declared, on the size of the whole encoded message. A response of
// exactly that size is sent, and one byte less room answers tooBig.
func TestV3ReadHonoursTheDeclaredMsgMaxSize(t *testing.T) {
	oids := []string{".1.3.6.1.2.1.31.1.1.1.18.1", ".1.3.6.1.2.1.31.1.1.1.18.2", ".1.3.6.1.2.1.31.1.1.1.18.3"}
	for _, lvl := range v3ReadLevels {
		for _, tag := range []byte{ASN1_GET_REQUEST, ASN1_GET_NEXT} {
			t.Run(fmt.Sprintf("%s/0x%02x", lvl.name, tag), func(t *testing.T) {
				s := v3ReadServer(lvl.auth, lvl.priv)
				serve := func(declared int) ([]byte, v3Response) {
					msg := v3ReadMsg(s, tag, oids, declared)
					resp := s.handleSNMPv3Read(tag, msg, msg.ScopedPDU)
					return resp, decodeV3ResponsePossiblyEncrypted(t, s, resp, lvl.priv != SNMPV3_PRIV_NONE)
				}
				full, r := serve(65507)
				if len(r.varbinds) != len(oids) || len(full) <= snmpV3MinMsgMaxSize {
					t.Fatalf("premise: %d bindings in %d bytes, want %d in more than %d",
						len(r.varbinds), len(full), len(oids), snmpV3MinMsgMaxSize)
				}
				if resp, r := serve(len(full)); len(r.varbinds) != len(oids) {
					t.Errorf("msgMaxSize %d: %d bindings in %d bytes; the full response fits exactly",
						len(full), len(r.varbinds), len(resp))
				}
				for _, declared := range []int{len(full) - 1, snmpV3MinMsgMaxSize} {
					resp, r := serve(declared)
					if r.errStatus != snmpErrTooBig || r.errIndex != 0 || len(r.varbinds) != 0 || r.requestID != 42 {
						t.Errorf("msgMaxSize %d: error-status %d index %d, %d bindings, request-id %d; want tooBig, 0, none, 42",
							declared, r.errStatus, r.errIndex, len(r.varbinds), r.requestID)
					}
					if len(resp) > declared {
						t.Errorf("msgMaxSize %d: the tooBig answer is %d bytes", declared, len(resp))
					}
				}
				// Below the RFC 3412 §6 floor the declaration is ignored.
				if _, r := serve(snmpV3MinMsgMaxSize - 1); len(r.varbinds) != len(oids) {
					t.Errorf("a msgMaxSize below %d was honoured", snmpV3MinMsgMaxSize)
				}
			})
		}
	}
}

// A GETNEXT with more bindings than a response could carry is refused before
// any walking, as on v1/v2c. The device clock shows it: a walk reads it once.
func TestV3GetNextWithTooManyBindingsDoesNotWalk(t *testing.T) {
	s := v3ReadServer(SNMPV3_AUTH_NONE, SNMPV3_PRIV_NONE)
	reads := 0
	s.device.now = func() time.Time { reads++; return time.Now() }
	serve := func(n int) v3Response {
		oids := make([]string, n)
		for i := range oids {
			oids[i] = ".1.3"
		}
		msg := v3ReadMsg(s, ASN1_GET_NEXT, oids, 65507)
		return decodeV3Response(t, s.handleSNMPv3Read(ASN1_GET_NEXT, msg, msg.ScopedPDU))
	}
	if r := serve(maxGetNextBindings() + 1); r.errStatus != snmpErrTooBig || len(r.varbinds) != 0 {
		t.Errorf("error-status %d with %d bindings, want tooBig and none", r.errStatus, len(r.varbinds))
	}
	if reads != 0 {
		t.Errorf("the refused request read the device clock %d times, so it walked", reads)
	}
	if serve(maxGetNextBindings()); reads != 1 {
		t.Errorf("a request at the limit read the device clock %d times, want 1", reads)
	}
}

// A malformed binding after the first discards the datagram (RFC 3412 §7.2),
// and so does a PDU length that runs past the message or cuts the list. Each
// device logs the first one only.
func TestV3ReadMalformedListIsDiscarded(t *testing.T) {
	for _, tag := range []byte{ASN1_GET_REQUEST, ASN1_GET_NEXT} {
		s := v3ReadServer(SNMPV3_AUTH_NONE, SNMPV3_PRIV_NONE)
		var buf bytes.Buffer
		prev := log.Writer()
		log.SetOutput(&buf)
		t.Cleanup(func() { log.SetOutput(prev) })

		for name, sp := range brokenMultiColumnScopedPDUs(s.v3Config.EngineID) {
			sp = bytes.Clone(sp)
			at := len(encodeOctetString(s.v3Config.EngineID)) + len(encodeOctetString(""))
			if sp[at] != ASN1_GET_BULK {
				t.Fatalf("%s: no PDU tag at %d", name, at)
			}
			sp[at] = tag
			if _, _, err := s.extractOIDAndTypeFromScopedPDU(sp); err != nil {
				t.Fatalf("%s: premise broken, the first binding is refused already: %v", name, err)
			}
			if resp := s.handleSNMPv3Request(v3RequestOverTheWire(t, s, sp)); len(resp) != 0 {
				t.Errorf("PDU 0x%02x, %s: answered with %d bytes, want no datagram", tag, name, len(resp))
			}
		}
		if n := strings.Count(buf.String(), errV3VarBindListMalformed.Error()); n != 1 {
			t.Errorf("PDU 0x%02x: logged the discard %d times, want 1: %q", tag, n, buf.String())
		}
	}
}

// Whatever the length octet of the PDU or of the binding list says, a request
// for two objects is answered with two bindings or not at all.
func TestV3ReadDamagedLengthNeverShortensTheAnswer(t *testing.T) {
	s := v3ReadServer(SNMPV3_AUTH_NONE, SNMPV3_PRIV_NONE)
	prev := log.Writer()
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(prev) })
	oids := []string{".1.3.6.1.2.1.2.2.1.2.1", ".1.3.6.1.2.1.2.2.1.2.2"}
	for _, tag := range []byte{ASN1_GET_REQUEST, ASN1_GET_NEXT} {
		good := v3ReadScopedPDU(s, tag, oids)
		pdu := len(encodeOctetString(s.v3Config.EngineID)) + len(encodeOctetString(""))
		list := len(good) - 1
		for ; good[list] != ASN1_SEQUENCE || list+2+int(good[list+1]) != len(good) || good[list+2] != ASN1_SEQUENCE; list-- {
		}
		for name, at := range map[string]int{"PDU": pdu + 1, "list": list + 1} {
			answered := 0
			for v := range 256 {
				sp := bytes.Clone(good)
				sp[at] = byte(v)
				resp := s.handleSNMPv3Request(v3RequestOverTheWire(t, s, sp))
				if len(resp) == 0 {
					continue
				}
				answered++
				if r := decodeV3Response(t, resp); len(r.varbinds) != len(oids) {
					t.Errorf("PDU 0x%02x, %s length octet 0x%02x: answered %d bindings, want %d or no datagram",
						tag, name, v, len(r.varbinds), len(oids))
				}
			}
			if answered != 1 {
				t.Errorf("PDU 0x%02x, %s length octet: %d values answered, want the correct one only", tag, name, answered)
			}
		}
	}
}

// v3ReadBindings serves a request and returns its bindings only: the message
// around them carries the engine time, which moves on its own.
func v3ReadBindings(t *testing.T, s *SNMPServer, tag byte, oids []string) []byte {
	t.Helper()
	msg := v3ReadMsg(s, tag, oids, 65507)
	r := decodeV3Response(t, s.handleSNMPv3Read(tag, msg, msg.ScopedPDU))
	if len(r.varbinds) != len(oids) {
		t.Fatalf("PDU 0x%02x of %v answered %d bindings", tag, oids, len(r.varbinds))
	}
	return []byte(fmt.Sprint(pairs(r.varbinds)))
}
