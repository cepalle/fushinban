// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
)

const (
	ldapPageSize        = 500
	ldapMaxEntries      = 100_000
	ldapMaxMessageBytes = 16 << 20
	ldapPagedResultsOID = "1.2.840.113556.1.4.319" // RFC 2696
)

// ---------- ASN.1 BER Wire Primitives ----------

func berEncodeLen(n int) []byte {
	if n < 0x80 {
		return []byte{byte(n)}
	}
	var buf []byte
	for v := n; v > 0; v >>= 8 {
		buf = append([]byte{byte(v & 0xff)}, buf...)
	}
	return append([]byte{byte(0x80 | len(buf))}, buf...)
}

func berWrap(tag byte, payload []byte) []byte {
	out := []byte{tag}
	out = append(out, berEncodeLen(len(payload))...)
	return append(out, payload...)
}

func berInt(v int) []byte {
	return berWrap(0x02, []byte{byte(v)})
}

func berOctet(s string) []byte {
	return berWrap(0x04, []byte(s))
}

func berReadElem(b []byte, pos int) (byte, []byte, int, bool) {
	if pos < 0 || pos+2 > len(b) {
		return 0, nil, pos, false
	}
	tag := b[pos]
	l := int(b[pos+1])
	hdr := 2
	if l&0x80 != 0 {
		num := l & 0x7f
		if num == 0 || num > 4 || pos+2+num > len(b) {
			return 0, nil, pos, false
		}
		l = 0
		for i := range num {
			l = (l << 8) | int(b[pos+2+i])
		}
		hdr = 2 + num
	}
	end := pos + hdr + l
	if end < pos+hdr || end > len(b) {
		return 0, nil, pos, false
	}
	return tag, b[pos+hdr : end], end, true
}

// ---------- RFC 4511 / RFC 2696 LDAPv3 Pure Wire Codecs ----------

// parseLDAPMessagePayload decodes the payload inside an outer LDAPMessage
// SEQUENCE (after the outer tag+length header has been stripped).
func parseLDAPMessagePayload(msg []byte) (op byte, val, controls []byte, err error) {
	_, _, p, ok := berReadElem(msg, 0) // message ID
	if !ok {
		return 0, nil, nil, fmt.Errorf("malformed LDAP message")
	}
	op, val, p, ok = berReadElem(msg, p)
	if !ok {
		return 0, nil, nil, fmt.Errorf("malformed LDAP message")
	}
	if tag, c, _, ok := berReadElem(msg, p); ok && tag == 0xa0 {
		controls = c
	}
	return op, val, controls, nil
}

// buildLDAPSimpleBindMessage constructs a BER-encoded LDAPv3 Simple BindRequest packet.
func buildLDAPSimpleBindMessage(msgID int, bindDN, password string) []byte {
	bindBody := append(berInt(3), berOctet(bindDN)...)
	bindBody = append(bindBody, berWrap(0x80, []byte(password))...)
	return berWrap(0x30, append(berInt(msgID), berWrap(0x60, bindBody)...))
}

// buildLDAPSearchRequest builds the inner SearchRequest element (tag 0x63) for
// whole-subtree `(objectClass=*)` searches under baseDN.
func buildLDAPSearchRequest(baseDN string) []byte {
	body := berOctet(baseDN)
	body = append(body, berWrap(0x0a, []byte{2})...)             // scope: wholeSubtree
	body = append(body, berWrap(0x0a, []byte{0})...)             // derefAliases: never
	body = append(body, berInt(0)...)                            // sizeLimit: none, pages instead
	body = append(body, berInt(10)...)                           // timeLimit: 10s
	body = append(body, berWrap(0x01, []byte{0})...)             // typesOnly: false
	body = append(body, berWrap(0x87, []byte("objectClass"))...) // present filter (objectClass=*)
	body = append(body, berWrap(0x30, nil)...)                   // all attributes
	return berWrap(0x63, body)
}

// buildLDAPPagedSearchMessage wraps searchReq in an LDAPMessage with an
// RFC 2696 Simple Paged Results control for the given pageSize and cookie.
func buildLDAPPagedSearchMessage(msgID int, searchReq, cookie []byte, pageSize int) []byte {
	pageSizeElem := berWrap(0x02, []byte{byte(pageSize >> 8), byte(pageSize & 0xff)})
	value := berWrap(0x30, append(pageSizeElem, berWrap(0x04, cookie)...))
	control := berWrap(0x30, append(berOctet(ldapPagedResultsOID), berWrap(0x04, value)...))
	msg := append(berInt(msgID), searchReq...)
	msg = append(msg, berWrap(0xa0, control)...)
	return berWrap(0x30, msg)
}

// ldapResult turns the LDAPResult of an answer into an error, unless it is a success.
func ldapResult(val []byte) error {
	tag, code, p, ok := berReadElem(val, 0)
	if !ok || tag != 0x0a || len(code) != 1 {
		return fmt.Errorf("malformed LDAP result")
	}
	if code[0] == 0 {
		return nil
	}
	_, _, p, _ = berReadElem(val, p) // matched DN
	_, diag, _, _ := berReadElem(val, p)
	name := map[byte]string{
		3: "timeLimitExceeded", 4: "sizeLimitExceeded", 8: "strongerAuthRequired", 10: "referral", 32: "noSuchObject",
		34: "invalidDNSyntax", 48: "inappropriateAuthentication", 49: "invalidCredentials", 50: "insufficientAccessRights",
		51: "busy", 52: "unavailable", 53: "unwillingToPerform",
	}[code[0]]
	return fmt.Errorf("the server answered with code %d %s: %s", code[0], name, strings.TrimSpace(string(diag)))
}

// ldapPageCookie extracts the RFC 2696 paging cookie from LDAP response controls,
// returning nil/empty after the final page.
func ldapPageCookie(controls []byte) []byte {
	for p := 0; p < len(controls); {
		_, control, next, ok := berReadElem(controls, p)
		if !ok {
			return nil
		}
		p = next
		_, oid, q, ok := berReadElem(control, 0)
		if !ok || string(oid) != ldapPagedResultsOID {
			continue
		}
		tag, val, q, ok := berReadElem(control, q)
		if ok && tag == 0x01 { // criticality
			_, val, _, ok = berReadElem(control, q)
		}
		if !ok {
			return nil
		}
		_, seq, _, ok := berReadElem(val, 0)
		if !ok {
			return nil
		}
		_, _, q, ok = berReadElem(seq, 0) // estimated size
		if !ok {
			return nil
		}
		_, cookie, _, _ := berReadElem(seq, q)
		return cookie
	}
	return nil
}

// ldapEntry decodes an LDAP SearchResultEntry body into a flat attribute map
// (with "dn" set to the entry distinguished name).
func ldapEntry(val []byte) (map[string]string, bool) {
	_, dnBytes, ap, ok := berReadElem(val, 0)
	if !ok {
		return nil, false
	}
	attrs := map[string]string{"dn": string(dnBytes)}
	_, attrList, _, _ := berReadElem(val, ap)
	for k := 0; k < len(attrList); {
		_, pa, kn, okPA := berReadElem(attrList, k)
		if !okPA {
			break
		}
		k = kn
		_, typeBytes, vp, okT := berReadElem(pa, 0)
		if !okT {
			continue
		}
		_, setBytes, _, okS := berReadElem(pa, vp)
		if !okS {
			continue
		}
		var vals []string
		for sp := 0; sp < len(setBytes); {
			_, vb, sn, okV := berReadElem(setBytes, sp)
			if !okV {
				break
			}
			sp = sn
			vals = append(vals, string(vb))
		}
		if len(vals) > 0 {
			attrs[string(typeBytes)] = strings.Join(vals, ",")
		}
	}
	return attrs, true
}

// ---------- SNMPv2c Pure Wire Codecs ----------

func encodeOID(oid string) ([]byte, error) {
	parts := strings.Split(strings.TrimPrefix(oid, "."), ".")
	if len(parts) < 2 {
		return nil, fmt.Errorf("invalid OID %q", oid)
	}
	first, err := strconv.Atoi(parts[0])
	if err != nil {
		return nil, err
	}
	second, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, err
	}
	if first < 0 || second < 0 {
		return nil, fmt.Errorf("invalid negative OID arc in %q", oid)
	}
	out := []byte{byte(first*40 + second)}
	for _, p := range parts[2:] {
		v, err := strconv.Atoi(p)
		if err != nil {
			return nil, err
		}
		if v < 0 {
			return nil, fmt.Errorf("invalid negative OID arc in %q", oid)
		}
		if v < 128 {
			out = append(out, byte(v))
		} else {
			var enc []byte
			enc = append(enc, byte(v&0x7f))
			for v >>= 7; v > 0; v >>= 7 {
				enc = append([]byte{byte((v & 0x7f) | 0x80)}, enc...)
			}
			out = append(out, enc...)
		}
	}
	return berWrap(0x06, out), nil
}

func buildSNMPv2GetPacket(community, oid string, reqID int32) ([]byte, error) {
	oidBytes, err := encodeOID(oid)
	if err != nil {
		return nil, err
	}
	varBind := berWrap(0x30, append(oidBytes, 0x05, 0x00))
	varBindList := berWrap(0x30, varBind)
	reqIDBytes := make([]byte, 4)
	binary.BigEndian.PutUint32(reqIDBytes, uint32(reqID))
	pduBody := berWrap(0x02, reqIDBytes)
	pduBody = append(pduBody, berInt(0)...)
	pduBody = append(pduBody, berInt(0)...)
	pduBody = append(pduBody, varBindList...)
	pdu := berWrap(0xA0, pduBody)

	msgBody := berInt(1) // SNMPv2c
	msgBody = append(msgBody, berOctet(community)...)
	msgBody = append(msgBody, pdu...)
	return berWrap(0x30, msgBody), nil
}

func parseSNMPv2FirstString(pkt []byte) (string, bool) {
	tag, body, _, ok := berReadElem(pkt, 0)
	if !ok || tag != 0x30 {
		return "", false
	}
	_, _, p1, ok := berReadElem(body, 0) // version
	if !ok {
		return "", false
	}
	_, _, p2, ok := berReadElem(body, p1) // community
	if !ok {
		return "", false
	}
	pduTag, pduBody, _, ok := berReadElem(body, p2)
	if !ok || pduTag != 0xA2 {
		return "", false
	}
	_, _, q1, ok := berReadElem(pduBody, 0) // reqID
	if !ok {
		return "", false
	}
	_, errStatus, q2, ok := berReadElem(pduBody, q1)
	if !ok || (len(errStatus) > 0 && errStatus[0] != 0) {
		return "", false
	}
	_, _, q3, ok := berReadElem(pduBody, q2) // errIndex
	if !ok {
		return "", false
	}
	_, vbList, _, ok := berReadElem(pduBody, q3)
	if !ok {
		return "", false
	}
	_, firstVB, _, ok := berReadElem(vbList, 0)
	if !ok {
		return "", false
	}
	_, _, vp, ok := berReadElem(firstVB, 0) // OID
	if !ok {
		return "", false
	}
	valTag, valBytes, _, ok := berReadElem(firstVB, vp)
	if !ok || valTag != 0x04 {
		return "", false
	}
	return string(valBytes), true
}

// ---------- WinRM WS-Man SOAP Pure Builder & XML Parser ----------

func xmlEscapeText(s string) string {
	var buf bytes.Buffer
	if err := xml.EscapeText(&buf, []byte(s)); err != nil {
		return ""
	}
	return buf.String()
}

// wqlQuotes preserves literal quotes in WQL text because Windows WinRM cuts queries at &#39;/&#34;.
var wqlQuotes = strings.NewReplacer("&#39;", "'", "&#34;", `"`)

// buildWinRMWQLEnvelope builds a WS-Man SOAP Enumerate envelope for a WQL query,
// XML-escaping endpoint and WQL while preserving literal quotes in WQL.
func buildWinRMWQLEnvelope(endpoint, wql string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>` +
		`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:a="http://schemas.xmlsoap.org/ws/2004/08/addressing" xmlns:n="http://schemas.xmlsoap.org/ws/2004/09/enumeration" xmlns:w="http://schemas.dmtf.org/wbem/wsman/1/wsman.xsd">` +
		`<s:Header><a:To>` + xmlEscapeText(endpoint) + `</a:To><w:ResourceURI>http://schemas.microsoft.com/wbem/wsman/1/wmi/root/cimv2/*</w:ResourceURI>` +
		`<a:Action>http://schemas.xmlsoap.org/ws/2004/09/enumeration/Enumerate</a:Action></s:Header>` +
		`<s:Body><n:Enumerate><w:OptimizeEnumeration/><w:MaxElements>100</w:MaxElements>` +
		`<w:Filter Dialect="http://schemas.microsoft.com/wbem/wsman/1/WQL">` + wqlQuotes.Replace(xmlEscapeText(wql)) + `</w:Filter></n:Enumerate></s:Body></s:Envelope>`
}

type xmlGenericNode struct {
	XMLName  xml.Name
	Text     string           `xml:",chardata"`
	Children []xmlGenericNode `xml:",any"`
}

func parseWinRMItemsXML(data []byte) []map[string]string {
	var root xmlGenericNode
	if xml.Unmarshal(data, &root) != nil {
		return nil
	}
	var rows []map[string]string
	var walk func(n *xmlGenericNode)
	walk = func(n *xmlGenericNode) {
		if n.XMLName.Local == "Items" {
			for i := range n.Children {
				item := &n.Children[i]
				row := make(map[string]string, len(item.Children))
				for j := range item.Children {
					c := &item.Children[j]
					row[c.XMLName.Local] = strings.TrimSpace(c.Text)
				}
				if len(row) > 0 {
					rows = append(rows, row)
				}
			}
			return
		}
		for i := range n.Children {
			walk(&n.Children[i])
		}
	}
	walk(&root)
	return rows
}
