// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"bytes"
	"strings"
	"testing"
)

func TestBEREncodeDecodeRoundTrip(t *testing.T) {
	for _, size := range []int{0, 1, 127, 128, 255, 256, 4096} {
		payload := bytes.Repeat([]byte("A"), size)
		wrapped := berWrap(0x04, payload)
		tag, got, next, ok := berReadElem(wrapped, 0)
		if !ok || tag != 0x04 || !bytes.Equal(got, payload) || next != len(wrapped) {
			t.Fatalf("size=%d: ok=%v tag=0x%x len=%d next=%d wantLen=%d", size, ok, tag, len(got), next, len(wrapped))
		}
	}

	// Malformed inputs must fail cleanly without panicking.
	for _, bad := range [][]byte{
		nil,
		{0x04},
		{0x04, 0x05, 0x01},       // truncated short length
		{0x04, 0x80},             // indefinite length rejected
		{0x04, 0x85, 1, 2, 3, 4}, // >4 length bytes rejected
		{0x04, 0x82, 0x01},       // truncated length octets
	} {
		if _, _, _, ok := berReadElem(bad, 0); ok {
			t.Errorf("expected berReadElem(%x) to fail", bad)
		}
	}
	if _, _, _, ok := berReadElem([]byte{0x04, 0x00}, -1); ok {
		t.Error("expected negative pos to fail")
	}
}

func TestLDAPWireCodecs(t *testing.T) {
	// Bind message round-trip.
	bindMsg := buildLDAPSimpleBindMessage(1, "cn=admin,dc=example", "s3cret")
	tag, body, _, ok := berReadElem(bindMsg, 0)
	if !ok || tag != 0x30 {
		t.Fatalf("invalid bind outer sequence")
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
	_, pBody, _, ok := berReadElem(pagedMsg, 0)
	if !ok {
		t.Fatal("invalid paged search outer sequence")
	}
	op, _, ctrls, err := parseLDAPMessagePayload(pBody)
	if err != nil || op != 0x63 {
		t.Fatalf("parseLDAPMessagePayload(search) = op=0x%x err=%v", op, err)
	}
	if gotCookie := ldapPageCookie(ctrls); string(gotCookie) != "page-tok-1" {
		t.Fatalf("ldapPageCookie = %q, want page-tok-1", gotCookie)
	}

	// ldapResult success vs error vs malformed.
	if err := ldapResult(append(berWrap(0x0a, []byte{0}), append(berOctet(""), berOctet("")...)...)); err != nil {
		t.Fatalf("expected nil on code 0, got %v", err)
	}
	if err := ldapResult(append(berWrap(0x0a, []byte{49}), append(berOctet(""), berOctet("bad pw")...)...)); err == nil || !strings.Contains(err.Error(), "invalidCredentials") {
		t.Fatalf("expected invalidCredentials error, got %v", err)
	}
	if err := ldapResult([]byte{0x04, 0x00}); err == nil {
		t.Fatal("expected malformed LDAP result error")
	}

	// ldapEntry with multi-valued attribute.
	attr := berWrap(0x30, append(berOctet("objectClass"), berWrap(0x31, append(berOctet("top"), berOctet("computer")...))...))
	entryVal := append(berOctet("cn=box1,dc=example"), berWrap(0x30, attr)...)
	attrs, ok := ldapEntry(entryVal)
	if !ok || attrs["dn"] != "cn=box1,dc=example" || attrs["objectClass"] != "top,computer" {
		t.Fatalf("ldapEntry = %+v ok=%v", attrs, ok)
	}
}

func TestSNMPv2WireCodecs(t *testing.T) {
	// OID encoding including multi-byte sub-identifier (>127).
	oidBytes, err := encodeOID("1.3.6.1.4.1.8072.1.3.2")
	if err != nil || len(oidBytes) == 0 || oidBytes[0] != 0x06 {
		t.Fatalf("encodeOID failed: %x err=%v", oidBytes, err)
	}
	for _, bad := range []string{"1", "a.b", "1.3.-5", ""} {
		if _, err := encodeOID(bad); err == nil {
			t.Errorf("encodeOID(%q) expected error", bad)
		}
	}

	pkt, err := buildSNMPv2GetPacket("public", "1.3.6.1.2.1.1.1.0", 42)
	if err != nil || len(pkt) == 0 || pkt[0] != 0x30 {
		t.Fatalf("buildSNMPv2GetPacket failed: err=%v", err)
	}

	// Build a valid GetResponse and verify parseSNMPv2FirstString.
	makeResp := func(errStatus byte, valElem []byte) []byte {
		oidB, _ := encodeOID("1.3.6.1.2.1.1.1.0")
		vb := berWrap(0x30, append(oidB, valElem...))
		vbList := berWrap(0x30, vb)
		pduBody := append(berInt(42), berWrap(0x02, []byte{errStatus})...)
		pduBody = append(pduBody, berInt(0)...)
		pduBody = append(pduBody, vbList...)
		msgBody := append(berInt(1), berOctet("public")...)
		msgBody = append(msgBody, berWrap(0xA2, pduBody)...)
		return berWrap(0x30, msgBody)
	}

	if got, ok := parseSNMPv2FirstString(makeResp(0, berOctet("Linux host 6.8"))); !ok || got != "Linux host 6.8" {
		t.Fatalf("parseSNMPv2FirstString = %q, %v", got, ok)
	}
	if _, ok := parseSNMPv2FirstString(makeResp(2, berOctet("err"))); ok {
		t.Fatal("expected non-zero error status to fail")
	}
	if _, ok := parseSNMPv2FirstString(makeResp(0, berInt(5))); ok {
		t.Fatal("expected non-octet value to fail")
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

func FuzzBerReadElem(f *testing.F) {
	f.Add(berWrap(0x30, berOctet("hello")))
	f.Add([]byte{0x04, 0x81, 0x02, 0xaa, 0xbb})
	f.Add([]byte{0x30, 0x84, 0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, _, _ = berReadElem(data, 0)
	})
}

func FuzzParseSNMPv2FirstString(f *testing.F) {
	pkt, _ := buildSNMPv2GetPacket("public", "1.3.6.1.2.1.1.1.0", 1)
	f.Add(pkt)
	f.Add([]byte{0x30, 0x00})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = parseSNMPv2FirstString(data)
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
