/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"fmt"
	"testing"
)

// A request-id is a signed INTEGER the manager picks and matches the response by
// (RFC 3416 §3), so a response must carry the value it sent, negative ones
// included. The expected octets are written out: the response decoders of this
// package read integers with the parser under test.

// requestIDRow is one request-id: the content octets a manager sends, and the
// minimal two's complement octets the response must carry.
type requestIDRow struct {
	name string
	sent []byte
	want []byte
}

var requestIDRows = []requestIDRow{
	{"0", []byte{0x00}, []byte{0x00}},
	{"127", []byte{0x7f}, []byte{0x7f}},
	{"128", []byte{0x00, 0x80}, []byte{0x00, 0x80}},
	{"255", []byte{0x00, 0xff}, []byte{0x00, 0xff}},
	{"2^31-1", []byte{0x7f, 0xff, 0xff, 0xff}, []byte{0x7f, 0xff, 0xff, 0xff}},
	{"-1", []byte{0xff}, []byte{0xff}},
	{"-128", []byte{0x80}, []byte{0x80}},
	{"-129", []byte{0xff, 0x7f}, []byte{0xff, 0x7f}},
	{"-32769", []byte{0xff, 0x7f, 0xff}, []byte{0xff, 0x7f, 0xff}},
	{"-8388609", []byte{0xff, 0x7f, 0xff, 0xff}, []byte{0xff, 0x7f, 0xff, 0xff}},
	{"-2^31", []byte{0x80, 0x00, 0x00, 0x00}, []byte{0x80, 0x00, 0x00, 0x00}},
	{"-1 in four octets", []byte{0xff, 0xff, 0xff, 0xff}, []byte{0xff}},
	{"127 in five octets", []byte{0x00, 0x00, 0x00, 0x00, 0x7f}, []byte{0x7f}},
}

// requestIDPDU builds a one-binding PDU around a request-id given as content
// octets, so a row can carry any spelling of it.
func requestIDPDU(pduTag byte, requestID []byte, oid string, value []byte) []byte {
	third := 0
	if pduTag == ASN1_GET_BULK {
		third = 2 // max-repetitions
	}
	body := append([]byte{ASN1_INTEGER}, append(encodeLength(len(requestID)), requestID...)...)
	body = append(body, encodeInteger(0)...)
	body = append(body, encodeInteger(third)...)
	body = append(body, encodeSequence(encodeVarBind(oid, value))...)
	return append([]byte{pduTag}, append(encodeLength(len(body)), body...)...)
}

// responseRequestID returns the content octets of the request-id of the
// Response-PDU at pos.
func responseRequestID(t *testing.T, data []byte, pos int) []byte {
	t.Helper()
	pos = expectTag(t, data, pos, ASN1_GET_RESPONSE)
	n, start := parseLength(data, pos+1)
	expectTag(t, data, pos, ASN1_INTEGER)
	return data[start : start+n]
}

// v3PlainScopedPDU returns the scoped PDU contents of a v3 message, decrypted
// with the engine boots and time the message advertises.
func v3PlainScopedPDU(t *testing.T, s *SNMPServer, message []byte) []byte {
	t.Helper()
	msg, err := s.parseSNMPv3Message(message)
	if err != nil {
		t.Fatalf("parse response: %v", err)
	}
	if msg.GlobalData.MsgFlags&SNMPV3_MSG_FLAG_PRIV == 0 {
		return msg.ScopedPDU
	}
	plain, err := s.decryptScopedPDUAt(msg.ScopedPDU, msg.SecurityParams.PrivParams,
		msg.SecurityParams.AuthoritativeEngineBoots, msg.SecurityParams.AuthoritativeEngineTime)
	if err != nil {
		t.Fatalf("decrypt response: %v", err)
	}
	start := expectTag(t, plain, 0, ASN1_SEQUENCE)
	n, _ := parseLength(plain, 1)
	return plain[start : start+n]
}

// TestRequestIDIsEchoedAtEveryVersion drives the same PDU through the v1/v2c
// and the v3 dispatcher, for each PDU type and security level. v1 and v2c are
// the control.
func TestRequestIDIsEchoedAtEveryVersion(t *testing.T) {
	pdus := []struct {
		name  string
		tag   byte
		oid   string
		value []byte
	}{
		{"GET", ASN1_GET_REQUEST, oidSysDescr0, encodeNull()},
		{"GETNEXT", ASN1_GET_NEXT, oidSysDescr0, encodeNull()},
		{"GETBULK", ASN1_GET_BULK, oidSysDescr0, encodeNull()},
		{"SET", ASN1_SET_REQUEST, oidIfAdminStatus + ".1", encodeInteger(1)},
	}
	levels := []struct {
		name       string
		auth, priv int
	}{
		{"noAuthNoPriv", SNMPV3_AUTH_NONE, SNMPV3_PRIV_NONE},
		{"authNoPriv", SNMPV3_AUTH_SHA1, SNMPV3_PRIV_NONE},
		{"authPriv DES", SNMPV3_AUTH_MD5, SNMPV3_PRIV_DES},
		{"authPriv AES128", SNMPV3_AUTH_SHA1, SNMPV3_PRIV_AES128},
	}

	community, _ := newSetTestServer(t, 1)
	for _, version := range []int{snmpVersion1, snmpVersion2c} {
		for _, pdu := range pdus {
			if version == snmpVersion1 && pdu.tag == ASN1_GET_BULK {
				continue // SNMPv1 has no GETBULK
			}
			for _, row := range requestIDRows {
				t.Run(fmt.Sprintf("version %d/%s/%s", version, pdu.name, row.name), func(t *testing.T) {
					msg := append(encodeInteger(version), encodeOctetString("public")...)
					msg = append(msg, requestIDPDU(pdu.tag, row.sent, pdu.oid, pdu.value)...)
					resp := community.handleSNMPv2cRequest(encodeSequence(msg))
					pos := expectTag(t, resp, 0, ASN1_SEQUENCE)
					pos = skipTLV(t, resp, pos, "version")
					pos = skipTLV(t, resp, pos, "community")
					if got := responseRequestID(t, resp, pos); !bytes.Equal(got, row.want) {
						t.Errorf("request-id sent as % x came back as % x, want % x", row.sent, got, row.want)
					}
				})
			}
		}
	}

	for _, level := range levels {
		s, _ := newSetTestServer(t, 1)
		s.v3Config.AuthProtocol, s.v3Config.PrivProtocol = level.auth, level.priv
		for _, pdu := range pdus {
			for _, row := range requestIDRows {
				t.Run(fmt.Sprintf("v3 %s/%s/%s", level.name, pdu.name, row.name), func(t *testing.T) {
					scoped := encodeOctetString(s.v3Config.EngineID)
					scoped = append(scoped, encodeOctetString("")...)
					scoped = append(scoped, requestIDPDU(pdu.tag, row.sent, pdu.oid, pdu.value)...)
					var req []byte
					if level.priv == SNMPV3_PRIV_NONE {
						req = assembleV3(s, encodeSequence(scoped), nil, false)
					} else {
						req = v3PrivRequestFromScoped(t, s, scoped)
					}
					resp := s.handleSNMPv3Request(req)
					if len(resp) == 0 {
						t.Fatal("request discarded")
					}
					plain := v3PlainScopedPDU(t, s, resp)
					pos := skipTLV(t, plain, 0, "contextEngineID")
					pos = skipTLV(t, plain, pos, "contextName")
					if got := responseRequestID(t, plain, pos); !bytes.Equal(got, row.want) {
						t.Errorf("request-id sent as % x came back as % x, want % x", row.sent, got, row.want)
					}
				})
			}
		}
	}
}

// TestV3MsgIDIsEchoed covers the other number a manager matches a v3 answer
// by, in a Response and in the Report an unknown user gets. RFC 3412 §6 keeps
// msgID at 0..2^31-1, so the negative rows are a manager's fault, and the
// answer still has to name the message it answers.
func TestV3MsgIDIsEchoed(t *testing.T) {
	s, _ := newSetTestServer(t, 1)
	scoped := encodeOctetString(s.v3Config.EngineID)
	scoped = append(scoped, encodeOctetString("")...)
	scoped = append(scoped, requestIDPDU(ASN1_GET_REQUEST, []byte{0x05}, oidSysDescr0, encodeNull())...)

	for _, user := range []string{s.v3Config.Username, "nobody"} {
		usm, err := s.encodeUSMSecurityParameters(&SNMPv3SecurityParams{
			AuthoritativeEngineID: s.v3Config.EngineID, UserName: user})
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range requestIDRows {
			t.Run(user+"/"+row.name, func(t *testing.T) {
				global := append([]byte{ASN1_INTEGER, byte(len(row.sent))}, row.sent...)
				global = append(global, encodeInteger(65507)...)
				global = append(global, encodeOctetString(string([]byte{SNMPV3_MSG_FLAG_REPORT}))...)
				global = append(global, encodeInteger(SNMPV3_SECURITY_MODEL_USM)...)
				msg := append(encodeInteger(SNMPV3_VERSION), encodeSequence(global)...)
				msg = append(msg, encodeOctetString(string(usm))...)
				msg = append(msg, encodeSequence(scoped)...)

				resp := s.handleSNMPv3Request(encodeSequence(msg))
				pos := expectTag(t, resp, 0, ASN1_SEQUENCE)
				pos = skipTLV(t, resp, pos, "version")
				pos = expectTag(t, resp, pos, ASN1_SEQUENCE)
				start := expectTag(t, resp, pos, ASN1_INTEGER)
				n, _ := parseLength(resp, pos+1)
				if got := resp[start : start+n]; !bytes.Equal(got, row.want) {
					t.Errorf("msgID sent as % x came back as % x, want % x", row.sent, got, row.want)
				}
			})
		}
	}
}

// TestParseIntegerReadsTwosComplement pins the reader itself: the request-id
// test above only sees what the response encoder writes back.
func TestParseIntegerReadsTwosComplement(t *testing.T) {
	const next = 0x02 // one octet after the INTEGER, which must stay unread
	tests := []struct {
		name    string
		content []byte
		want    int
		wantErr bool
	}{
		{"zero", []byte{0x00}, 0, false},
		{"128", []byte{0x00, 0x80}, 128, false},
		{"-1", []byte{0xff}, -1, false},
		{"-2^31", []byte{0x80, 0x00, 0x00, 0x00}, -1 << 31, false},
		{"2^31 padded", []byte{0x00, 0x80, 0x00, 0x00, 0x00}, 1 << 31, false},
		{"5 in ten octets", []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 5}, 5, false},
		{"no content", nil, 0, true},
		{"nine significant octets", []byte{1, 0, 0, 0, 0, 0, 0, 0, 0}, 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			data := append([]byte{ASN1_INTEGER, byte(len(tc.content))}, tc.content...)
			end := len(data)
			got, pos, err := parseInteger(append(data, next), 0)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want an error: %v", err, tc.wantErr)
			}
			if err == nil && (got != tc.want || pos != end) {
				t.Errorf("value %d, next position %d; want %d, %d", got, pos, tc.want, end)
			}
		})
	}

	// A declared length the data does not hold.
	if _, _, err := parseInteger([]byte{ASN1_INTEGER, 0x04, 0x01, 0x02}, 0); err == nil {
		t.Error("a truncated INTEGER was read")
	}
}
