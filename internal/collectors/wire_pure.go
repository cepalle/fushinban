// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"

	"github.com/cepalle/fushinban/internal/wire/ber"
)

const (
	ldapPageSize        = 500
	ldapMaxEntries      = 100_000
	ldapMaxMessageBytes = 16 << 20
	ldapPagedResultsOID = "1.2.840.113556.1.4.319" // RFC 2696
)

// ---------- RFC 4511 / RFC 2696 LDAPv3 Pure Wire Codecs ----------

func berOctet(s string) []byte {
	return ber.EncodeTLV(ber.TagOctetString, []byte(s))
}

// parseLDAPMessagePayload decodes the payload inside an outer LDAPMessage
// SEQUENCE (after the outer tag+length header has been stripped).
func parseLDAPMessagePayload(msg []byte) (op byte, val, controls []byte, err error) {
	_, _, rest, dErr := ber.DecodeTLV(msg) // message ID
	if dErr != nil {
		return 0, nil, nil, fmt.Errorf("malformed LDAP message")
	}
	op, val, rest, dErr = ber.DecodeTLV(rest)
	if dErr != nil {
		return 0, nil, nil, fmt.Errorf("malformed LDAP message")
	}
	if tag, c, _, cErr := ber.DecodeTLV(rest); cErr == nil && tag == 0xa0 {
		controls = c
	}
	return op, val, controls, nil
}

// buildLDAPSimpleBindMessage constructs a BER-encoded LDAPv3 Simple BindRequest packet.
func buildLDAPSimpleBindMessage(msgID int, bindDN, password string) []byte {
	bindBody := append(ber.EncodeInt(3), berOctet(bindDN)...)
	bindBody = append(bindBody, ber.EncodeTLV(0x80, []byte(password))...)
	return ber.EncodeTLV(ber.TagSequence, append(ber.EncodeInt(int64(msgID)), ber.EncodeTLV(0x60, bindBody)...))
}

// buildLDAPSearchRequest builds the inner SearchRequest element (tag 0x63) for
// whole-subtree `(objectClass=*)` searches under baseDN.
func buildLDAPSearchRequest(baseDN string) []byte {
	body := berOctet(baseDN)
	body = append(body, ber.EncodeTLV(0x0a, []byte{2})...)             // scope: wholeSubtree
	body = append(body, ber.EncodeTLV(0x0a, []byte{0})...)             // derefAliases: never
	body = append(body, ber.EncodeInt(0)...)                           // sizeLimit: none, pages instead
	body = append(body, ber.EncodeInt(10)...)                          // timeLimit: 10s
	body = append(body, ber.EncodeTLV(0x01, []byte{0})...)             // typesOnly: false
	body = append(body, ber.EncodeTLV(0x87, []byte("objectClass"))...) // present filter (objectClass=*)
	body = append(body, ber.EncodeTLV(ber.TagSequence, nil)...)        // all attributes
	return ber.EncodeTLV(0x63, body)
}

// buildLDAPPagedSearchMessage wraps searchReq in an LDAPMessage with an
// RFC 2696 Simple Paged Results control for the given pageSize and cookie.
func buildLDAPPagedSearchMessage(msgID int, searchReq, cookie []byte, pageSize int) []byte {
	pageSizeElem := ber.EncodeInt(int64(pageSize))
	value := ber.EncodeTLV(ber.TagSequence, append(pageSizeElem, ber.EncodeTLV(ber.TagOctetString, cookie)...))
	control := ber.EncodeTLV(ber.TagSequence, append(berOctet(ldapPagedResultsOID), ber.EncodeTLV(ber.TagOctetString, value)...))
	msg := append(ber.EncodeInt(int64(msgID)), searchReq...)
	msg = append(msg, ber.EncodeTLV(0xa0, control)...)
	return ber.EncodeTLV(ber.TagSequence, msg)
}

// ldapResult turns the LDAPResult of an answer into an error, unless it is a success.
func ldapResult(val []byte) error {
	tag, code, rest, err := ber.DecodeTLV(val)
	if err != nil || tag != 0x0a || len(code) != 1 {
		return fmt.Errorf("malformed LDAP result")
	}
	if code[0] == 0 {
		return nil
	}
	var diag []byte
	if _, _, next, dnErr := ber.DecodeTLV(rest); dnErr == nil {
		if _, d, _, diagErr := ber.DecodeTLV(next); diagErr == nil {
			diag = d
		}
	}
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
	for len(controls) > 0 {
		_, control, next, err := ber.DecodeTLV(controls)
		if err != nil {
			return nil
		}
		controls = next
		_, oid, rest, err := ber.DecodeTLV(control)
		if err != nil || string(oid) != ldapPagedResultsOID {
			continue
		}
		tag, val, rest, err := ber.DecodeTLV(rest)
		if err == nil && tag == 0x01 { // criticality
			_, val, _, err = ber.DecodeTLV(rest)
		}
		if err != nil {
			return nil
		}
		_, seq, _, err := ber.DecodeTLV(val)
		if err != nil {
			return nil
		}
		_, _, seqRest, err := ber.DecodeTLV(seq) // estimated size
		if err != nil {
			return nil
		}
		_, cookie, _, err := ber.DecodeTLV(seqRest)
		if err != nil {
			return nil
		}
		return cookie
	}
	return nil
}

// ldapEntry decodes an LDAP SearchResultEntry body into a flat attribute map
// (with "dn" set to the entry distinguished name).
func ldapEntry(val []byte) (map[string]string, bool) {
	_, dnBytes, rest, err := ber.DecodeTLV(val)
	if err != nil {
		return nil, false
	}
	attrs := map[string]string{"dn": string(dnBytes)}
	_, attrList, _, err := ber.DecodeTLV(rest)
	if err != nil {
		return attrs, true
	}
	for len(attrList) > 0 {
		_, pa, next, errPA := ber.DecodeTLV(attrList)
		if errPA != nil {
			break
		}
		attrList = next
		_, typeBytes, paRest, errT := ber.DecodeTLV(pa)
		if errT != nil {
			continue
		}
		_, setBytes, _, errS := ber.DecodeTLV(paRest)
		if errS != nil {
			continue
		}
		var vals []string
		for len(setBytes) > 0 {
			_, vb, setNext, errV := ber.DecodeTLV(setBytes)
			if errV != nil {
				break
			}
			setBytes = setNext
			vals = append(vals, string(vb))
		}
		if len(vals) > 0 {
			attrs[string(typeBytes)] = strings.Join(vals, ",")
		}
	}
	return attrs, true
}

// ---------- SNMPv2c Pure Wire Helpers (backed by internal/wire/ber) ----------

// validateSNMPv2StringResponse decodes pkt as an SNMPv2c GetResponse and verifies
// version, community, and request-id. When matched is false, pkt is malformed or
// belongs to another exchange and should be ignored. When matched is true and
// err != nil, the agent returned a non-zero SNMP error-status for this request.
func validateSNMPv2StringResponse(pkt []byte, wantCommunity string, wantReqID int32) (vals map[string]string, matched bool, err error) {
	resp, err := ber.DecodeSNMPResponse(pkt)
	if err != nil {
		return nil, false, err
	}
	if resp.Version != ber.SNMPVersion2c {
		return nil, false, fmt.Errorf("unexpected SNMP version %d", resp.Version)
	}
	if resp.Community != wantCommunity {
		return nil, false, fmt.Errorf("SNMPv2c community mismatch")
	}
	if resp.RequestID != int64(wantReqID) {
		return nil, false, fmt.Errorf("SNMPv2c request-id mismatch (got %d, want %d)", resp.RequestID, wantReqID)
	}
	if resp.ErrorStatus != 0 {
		return nil, true, fmt.Errorf("SNMPv2c error-status %d (index %d)", resp.ErrorStatus, resp.ErrorIndex)
	}
	vals = make(map[string]string, len(resp.VarBinds))
	for _, vb := range resp.VarBinds {
		if vb.Value.Missing || vb.Value.TypeName != "OCTET STRING" {
			continue
		}
		vals[strings.TrimPrefix(vb.OID, ".")] = vb.Value.StrValue
	}
	return vals, true, nil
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
