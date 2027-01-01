// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/wire/ber"
)

func TestLDAPWireCodecs(t *testing.T) {
	// Bind message round-trip (including msgID >= 128 to exercise multi-byte BER integers).
	bindMsg := buildLDAPSimpleBindMessage(200, "cn=admin,dc=example", "s3cret")
	tag, body, _, err := ber.DecodeTLV(bindMsg)
	if err != nil || tag != ber.TagSequence {
		t.Fatalf("invalid bind outer sequence: tag=0x%x err=%v", tag, err)
	}
	idBytes, _, err := ber.ExpectTLV(body, ber.TagInteger, "msg-id")
	if err != nil {
		t.Fatalf("bind msg-id: %v", err)
	}
	if gotID, err := ber.DecodeInt(idBytes); err != nil || gotID != 200 {
		t.Fatalf("bind msg-id = %d err=%v, want 200", gotID, err)
	}
	op, val, controls, err := parseLDAPMessagePayload(body)
	if err != nil || op != 0x60 || len(controls) != 0 {
		t.Fatalf("parseLDAPMessagePayload(bind) = op=0x%x controls=%x err=%v", op, controls, err)
	}
	if !bytes.Contains(val, []byte("cn=admin,dc=example")) || !bytes.Contains(val, []byte("s3cret")) {
		t.Fatalf("bind payload missing credentials")
	}

	// Paged search request + cookie round-trip.
	searchReq := buildLDAPSearchRequest("dc=example,dc=com")
	pagedMsg := buildLDAPPagedSearchMessage(2, searchReq, []byte("page-tok-1"), ldapPageSize)
	_, pBody, _, err := ber.DecodeTLV(pagedMsg)
	if err != nil {
		t.Fatalf("invalid paged search outer sequence: %v", err)
	}
	op, _, ctrls, err := parseLDAPMessagePayload(pBody)
	if err != nil || op != 0x63 {
		t.Fatalf("parseLDAPMessagePayload(search) = op=0x%x err=%v", op, err)
	}
	if gotCookie := ldapPageCookie(ctrls); string(gotCookie) != "page-tok-1" {
		t.Fatalf("ldapPageCookie = %q, want page-tok-1", gotCookie)
	}

	// ldapResult success vs error vs malformed.
	if err := ldapResult(append(ber.EncodeTLV(0x0a, []byte{0}), append(berOctet(""), berOctet("")...)...)); err != nil {
		t.Fatalf("expected nil on code 0, got %v", err)
	}
	if err := ldapResult(append(ber.EncodeTLV(0x0a, []byte{49}), append(berOctet(""), berOctet("bad pw")...)...)); err == nil || !strings.Contains(err.Error(), "invalidCredentials") {
		t.Fatalf("expected invalidCredentials error, got %v", err)
	}
	if err := ldapResult([]byte{0x04, 0x00}); err == nil {
		t.Fatal("expected malformed LDAP result error")
	}

	// ldapEntry with multi-valued attribute.
	attr := ber.EncodeTLV(ber.TagSequence, append(berOctet("objectClass"), ber.EncodeTLV(0x31, append(berOctet("top"), berOctet("computer")...))...))
	entryVal := append(berOctet("cn=box1,dc=example"), ber.EncodeTLV(ber.TagSequence, attr)...)
	attrs, ok := ldapEntry(entryVal)
	if !ok || attrs["dn"] != "cn=box1,dc=example" || attrs["objectClass"] != "top,computer" {
		t.Fatalf("ldapEntry = %+v ok=%v", attrs, ok)
	}
}

func TestSNMPv2WireCodecs(t *testing.T) {
	makeResp := func(community string, reqID int32, errStatus int64, valElem []byte) []byte {
		oidB, _ := ber.EncodeOID("1.3.6.1.2.1.1.1.0")
		vb := ber.EncodeTLV(ber.TagSequence, append(oidB, valElem...))
		vbList := ber.EncodeTLV(ber.TagSequence, vb)
		pduBody := append(ber.EncodeInt(int64(reqID)), ber.EncodeInt(errStatus)...)
		pduBody = append(pduBody, ber.EncodeInt(0)...)
		pduBody = append(pduBody, vbList...)
		msgBody := append(ber.EncodeInt(ber.SNMPVersion2c), berOctet(community)...)
		msgBody = append(msgBody, ber.EncodeTLV(ber.PDUGetResponse, pduBody)...)
		return ber.EncodeTLV(ber.TagSequence, msgBody)
	}

	vals, matched, err := validateSNMPv2StringResponse(makeResp("public", 12345, 0, berOctet("Linux host 6.8")), "public", 12345)
	if err != nil || !matched || vals["1.3.6.1.2.1.1.1.0"] != "Linux host 6.8" {
		t.Fatalf("validateSNMPv2StringResponse = %+v matched=%v err=%v", vals, matched, err)
	}
	if _, matched, err := validateSNMPv2StringResponse(makeResp("wrong", 12345, 0, berOctet("Linux")), "public", 12345); matched || err == nil {
		t.Fatalf("expected community mismatch to be unmatched error, got matched=%v err=%v", matched, err)
	}
	if _, matched, err := validateSNMPv2StringResponse(makeResp("public", 99999, 0, berOctet("Linux")), "public", 12345); matched || err == nil {
		t.Fatalf("expected request-id mismatch to be unmatched error, got matched=%v err=%v", matched, err)
	}
	if _, matched, err := validateSNMPv2StringResponse(makeResp("public", 12345, 2, berOctet("err")), "public", 12345); !matched || err == nil {
		t.Fatalf("expected non-zero error-status to be matched error, got matched=%v err=%v", matched, err)
	}
	vals, matched, err = validateSNMPv2StringResponse(makeResp("public", 12345, 0, ber.EncodeInt(5)), "public", 12345)
	if err != nil || !matched || len(vals) != 0 {
		t.Fatalf("expected non-octet value to be skipped, got vals=%+v matched=%v err=%v", vals, matched, err)
	}
}

func TestWinRMWQLWireCodecs(t *testing.T) {
	env := buildWinRMWQLEnvelope("http://win:5985/wsman?a=1&b=2", "SELECT Name FROM Win32_Service WHERE StartMode='Auto' AND Name<>'x&y'")
	if !strings.Contains(env, "a=1&amp;b=2") {
		t.Fatalf("endpoint not XML-escaped:\n%s", env)
	}
	if !strings.Contains(env, "StartMode='Auto' AND Name&lt;&gt;'x&amp;y'") {
		t.Fatalf("WQL quotes/entities unexpected:\n%s", env)
	}

	rows := parseWinRMItemsXML([]byte(`<s:Envelope><s:Body><w:Items><p:Row><p:DeviceID> C: </p:DeviceID></p:Row><p:Row><p:DeviceID>D:</p:DeviceID></p:Row></w:Items></s:Body></s:Envelope>`))
	if len(rows) != 2 || rows[0]["DeviceID"] != "C:" || rows[1]["DeviceID"] != "D:" {
		t.Fatalf("parseWinRMItemsXML = %+v", rows)
	}
	if bad := parseWinRMItemsXML([]byte(`<unclosed`)); bad != nil {
		t.Fatalf("expected nil on malformed XML, got %+v", bad)
	}
}

func FuzzValidateSNMPv2StringResponse(f *testing.F) {
	pkt, _ := ber.EncodeSNMPGetRequestMulti(ber.SNMPVersion2c, "public", 1, []string{"1.3.6.1.2.1.1.1.0"})
	f.Add(pkt)
	f.Add([]byte{0x30, 0x00})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, _ = validateSNMPv2StringResponse(data, "public", 1)
	})
}

func FuzzLDAPWireDecoders(f *testing.F) {
	f.Add(buildLDAPSimpleBindMessage(1, "cn=u", "pw"))
	f.Add(buildLDAPSearchRequest("dc=example"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, _, _ = parseLDAPMessagePayload(data)
		_ = ldapResult(data)
		_ = ldapPageCookie(data)
		_, _ = ldapEntry(data)
	})
}
