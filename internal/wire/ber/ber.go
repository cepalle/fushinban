// SPDX-License-Identifier: AGPL-3.0-or-later

// Package ber provides pure-Go ASN.1 BER and SNMPv1/v2c wire encoding and decoding
// primitives shared across monitoring probes (internal/plugins) and discovery
// analyzers (internal/collectors). Zero I/O, zero locks, zero clocks.
package ber

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"

	"github.com/cepalle/fushinban/internal/textenc"
)

// Common ASN.1 BER and SNMP universal/application/context tags.
const (
	TagInteger     byte = 0x02
	TagOctetString byte = 0x04
	TagNull        byte = 0x05
	TagObjectID    byte = 0x06
	TagSequence    byte = 0x30

	TagIPAddress      byte = 0x40
	TagCounter32      byte = 0x41
	TagGauge32        byte = 0x42
	TagTimeTicks      byte = 0x43
	TagOpaque         byte = 0x44
	TagCounter64      byte = 0x46
	TagNoSuchObject   byte = 0x80
	TagNoSuchInstance byte = 0x81
	TagEndOfMibView   byte = 0x82

	PDUGetRequest  byte = 0xa0
	PDUGetResponse byte = 0xa2

	SNMPVersion1  int64 = 0
	SNMPVersion2c int64 = 1

	// MaxVarBinds bounds varbind decoding to guard against maliciously crafted responses.
	MaxVarBinds = 256
)

// SNMPValue holds a decoded SNMP BER value.
type SNMPValue struct {
	TypeName   string
	IsNumeric  bool
	IsUnsigned bool
	UintValue  uint64
	NumValue   float64
	StrValue   string
	Missing    bool
}

// SNMPVarBind pairs a dotted OID string with its decoded value.
type SNMPVarBind struct {
	OID   string
	Value SNMPValue
}

// SNMPResponse holds a decoded SNMPv1/v2c GetResponse message.
type SNMPResponse struct {
	Version     int64
	Community   string
	RequestID   int64
	ErrorStatus int64
	ErrorIndex  int64
	VarBinds    []SNMPVarBind
}

// EncodeLength encodes a definite ASN.1 BER length.
func EncodeLength(n int) []byte {
	if n < 0x80 {
		return []byte{byte(n)}
	}
	var tmp [4]byte
	i := 4
	v := n
	for v > 0 {
		i--
		tmp[i] = byte(v & 0xff)
		v >>= 8
	}
	count := 4 - i
	out := make([]byte, 1+count)
	out[0] = byte(0x80 | count)
	copy(out[1:], tmp[i:])
	return out
}

// EncodeTLV wraps value in a BER tag-length-value sequence.
func EncodeTLV(tag byte, value []byte) []byte {
	lenBytes := EncodeLength(len(value))
	out := make([]byte, 0, 1+len(lenBytes)+len(value))
	out = append(out, tag)
	out = append(out, lenBytes...)
	out = append(out, value...)
	return out
}

// DecodeTLV reads the next BER TLV element from data, returning tag, value slice, and remainder.
func DecodeTLV(data []byte) (tag byte, value, rest []byte, err error) {
	if len(data) < 2 {
		return 0, nil, nil, errors.New("truncated BER TLV")
	}
	tag = data[0]
	lenByte := data[1]
	pos := 2
	var length int
	if lenByte&0x80 == 0 {
		length = int(lenByte)
	} else {
		numOctets := int(lenByte & 0x7f)
		if numOctets == 0 {
			return 0, nil, nil, errors.New("indefinite BER length unsupported")
		}
		if numOctets > 4 || pos+numOctets > len(data) {
			return 0, nil, nil, errors.New("invalid BER long length")
		}
		for _, octet := range data[pos : pos+numOctets] {
			length = (length << 8) | int(octet)
		}
		pos += numOctets
	}
	if length < 0 || pos+length > len(data) {
		return 0, nil, nil, fmt.Errorf("BER value length %d exceeds buffer (%d)", length, len(data)-pos)
	}
	return tag, data[pos : pos+length], data[pos+length:], nil
}

// ExpectTLV decodes the next BER TLV and verifies its tag equals wantTag.
func ExpectTLV(data []byte, wantTag byte, ctxName string) (val, rest []byte, err error) {
	tag, val, rest, err := DecodeTLV(data)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid %s TLV (tag=0x%02x): %w", ctxName, tag, err)
	}
	if tag != wantTag {
		return nil, nil, fmt.Errorf("invalid %s TLV (expected 0x%02x, got 0x%02x)", ctxName, wantTag, tag)
	}
	return val, rest, nil
}

// EncodeInt encodes a signed 64-bit integer in canonical minimal two's-complement BER form.
func EncodeInt(v int64) []byte {
	var raw [8]byte
	binary.BigEndian.PutUint64(raw[:], uint64(v))
	start := 0
	if v >= 0 {
		for start < 7 && raw[start] == 0x00 && raw[start+1]&0x80 == 0 {
			start++
		}
	} else {
		for start < 7 && raw[start] == 0xff && raw[start+1]&0x80 != 0 {
			start++
		}
	}
	return EncodeTLV(TagInteger, raw[start:])
}

// DecodeInt decodes a signed BER integer value payload.
func DecodeInt(b []byte) (int64, error) {
	if len(b) == 0 || len(b) > 8 {
		return 0, fmt.Errorf("invalid BER integer length %d", len(b))
	}
	var val int64
	if b[0]&0x80 != 0 {
		val = -1
	}
	for _, octet := range b {
		val = (val << 8) | int64(octet)
	}
	return val, nil
}

// DecodeUint decodes an unsigned BER integer (Counter32/Gauge32/TimeTicks/Counter64).
func DecodeUint(b []byte) (uint64, error) {
	if len(b) == 0 || len(b) > 9 {
		return 0, fmt.Errorf("invalid BER unsigned integer length %d", len(b))
	}
	if len(b) == 9 {
		if b[0] != 0x00 {
			return 0, errors.New("BER unsigned integer overflows uint64")
		}
		b = b[1:]
	}
	var val uint64
	for _, octet := range b {
		val = (val << 8) | uint64(octet)
	}
	return val, nil
}

// EncodeOID encodes a dotted object identifier string into a BER OBJECT IDENTIFIER TLV.
func EncodeOID(oid string) ([]byte, error) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(oid), ".")
	if trimmed == "" {
		return nil, errors.New("empty OID")
	}
	parts := strings.Split(trimmed, ".")
	if len(parts) < 2 {
		return nil, fmt.Errorf("OID %q must have at least 2 arcs", oid)
	}
	arcs := make([]uint64, len(parts))
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid OID arc %q in %q", p, oid)
		}
		arcs[i] = n
	}
	if arcs[0] > 2 {
		return nil, fmt.Errorf("invalid first OID arc %d in %q", arcs[0], oid)
	}
	if arcs[0] < 2 && arcs[1] >= 40 {
		return nil, fmt.Errorf("invalid second OID arc %d in %q", arcs[1], oid)
	}

	var body []byte
	body = appendBase128(body, arcs[0]*40+arcs[1])
	for _, arc := range arcs[2:] {
		body = appendBase128(body, arc)
	}
	return EncodeTLV(TagObjectID, body), nil
}

func appendBase128(dst []byte, v uint64) []byte {
	var tmp [10]byte
	n := 0
	for {
		tmp[n] = byte(v & 0x7f)
		n++
		v >>= 7
		if v == 0 {
			break
		}
	}
	for i := n - 1; i >= 0; i-- {
		b := tmp[i]
		if i > 0 {
			b |= 0x80
		}
		dst = append(dst, b)
	}
	return dst
}

// DecodeOID decodes a BER OBJECT IDENTIFIER value payload into a dotted OID string.
func DecodeOID(b []byte) (string, error) {
	if len(b) == 0 {
		return "", errors.New("empty BER OID")
	}
	pos := 0
	first, nextPos, err := readBase128(b, pos)
	if err != nil {
		return "", err
	}
	pos = nextPos

	var arcs []uint64
	switch {
	case first < 40:
		arcs = append(arcs, 0, first)
	case first < 80:
		arcs = append(arcs, 1, first-40)
	default:
		arcs = append(arcs, 2, first-80)
	}

	for pos < len(b) {
		arc, np, err := readBase128(b, pos)
		if err != nil {
			return "", err
		}
		arcs = append(arcs, arc)
		pos = np
	}

	var sb strings.Builder
	for i, arc := range arcs {
		if i > 0 {
			sb.WriteByte('.')
		}
		sb.WriteString(strconv.FormatUint(arc, 10))
	}
	return sb.String(), nil
}

func readBase128(b []byte, pos int) (uint64, int, error) {
	var val uint64
	for range 10 {
		if pos >= len(b) {
			return 0, pos, errors.New("truncated base-128 OID arc")
		}
		octet := b[pos]
		pos++
		if val > (math.MaxUint64 >> 7) {
			return 0, pos, errors.New("OID arc overflow")
		}
		val = (val << 7) | uint64(octet&0x7f)
		if octet&0x80 == 0 {
			return val, pos, nil
		}
	}
	return 0, pos, errors.New("OID arc exceeds 10 bytes")
}

// EncodeSNMPGetRequestMulti builds an SNMPv1 or SNMPv2c GetRequest packet for one or more OIDs.
func EncodeSNMPGetRequestMulti(version int64, community string, reqID int32, oids []string) ([]byte, error) {
	nullTLV := EncodeTLV(TagNull, nil)
	var vbItems []byte
	for _, oid := range oids {
		oidTLV, err := EncodeOID(oid)
		if err != nil {
			return nil, err
		}
		varBind := EncodeTLV(TagSequence, append(oidTLV, nullTLV...))
		vbItems = append(vbItems, varBind...)
	}
	varBindList := EncodeTLV(TagSequence, vbItems)

	var pduBody []byte
	pduBody = append(pduBody, EncodeInt(int64(reqID))...)
	pduBody = append(pduBody, EncodeInt(0)...)
	pduBody = append(pduBody, EncodeInt(0)...)
	pduBody = append(pduBody, varBindList...)
	pdu := EncodeTLV(PDUGetRequest, pduBody)

	var msgBody []byte
	msgBody = append(msgBody, EncodeInt(version)...)
	msgBody = append(msgBody, EncodeTLV(TagOctetString, []byte(community))...)
	msgBody = append(msgBody, pdu...)
	return EncodeTLV(TagSequence, msgBody), nil
}

// DecodeVarBindList decodes a BER SEQUENCE payload of SNMP varbinds (bounded by maxCount; defaults to MaxVarBinds).
func DecodeVarBindList(vbListBytes []byte, maxCount int) ([]SNMPVarBind, error) {
	if maxCount <= 0 {
		maxCount = MaxVarBinds
	}
	var out []SNMPVarBind
	for len(vbListBytes) > 0 {
		if len(out) >= maxCount {
			return out, fmt.Errorf("SNMP response exceeds max varbind count (%d)", maxCount)
		}
		vbBody, rest, err := ExpectTLV(vbListBytes, TagSequence, "varbind entry")
		if err != nil {
			return nil, err
		}
		vbListBytes = rest

		oidBytes, valRest, err := ExpectTLV(vbBody, TagObjectID, "varbind OID")
		if err != nil {
			return nil, err
		}
		oidStr, err := DecodeOID(oidBytes)
		if err != nil {
			return nil, err
		}
		valTag, valBytes, _, err := DecodeTLV(valRest)
		if err != nil {
			return nil, err
		}
		sv, err := DecodeSNMPValue(valTag, valBytes)
		if err != nil {
			return nil, err
		}
		out = append(out, SNMPVarBind{OID: oidStr, Value: sv})
	}
	return out, nil
}

// DecodeSNMPResponse decodes an SNMPv1/v2c GetResponse packet.
func DecodeSNMPResponse(data []byte) (SNMPResponse, error) {
	var resp SNMPResponse
	msgBody, _, err := ExpectTLV(data, TagSequence, "outer SEQUENCE")
	if err != nil {
		return resp, err
	}

	verBytes, rest, err := ExpectTLV(msgBody, TagInteger, "SNMP version")
	if err != nil {
		return resp, err
	}
	resp.Version, err = DecodeInt(verBytes)
	if err != nil {
		return resp, err
	}

	commBytes, rest, err := ExpectTLV(rest, TagOctetString, "SNMP community")
	if err != nil {
		return resp, err
	}
	resp.Community = string(commBytes)

	pduBody, _, err := ExpectTLV(rest, PDUGetResponse, "GetResponse-PDU")
	if err != nil {
		return resp, err
	}

	reqIDBytes, pduRest, err := ExpectTLV(pduBody, TagInteger, "request-id")
	if err != nil {
		return resp, err
	}
	resp.RequestID, err = DecodeInt(reqIDBytes)
	if err != nil {
		return resp, err
	}

	errStatusBytes, pduRest, err := ExpectTLV(pduRest, TagInteger, "error-status")
	if err != nil {
		return resp, err
	}
	resp.ErrorStatus, err = DecodeInt(errStatusBytes)
	if err != nil {
		return resp, err
	}

	errIdxBytes, pduRest, err := ExpectTLV(pduRest, TagInteger, "error-index")
	if err != nil {
		return resp, err
	}
	resp.ErrorIndex, err = DecodeInt(errIdxBytes)
	if err != nil {
		return resp, err
	}

	vbListBytes, _, err := ExpectTLV(pduRest, TagSequence, "varbind list")
	if err != nil {
		return resp, err
	}

	resp.VarBinds, err = DecodeVarBindList(vbListBytes, MaxVarBinds)
	if err != nil {
		return resp, err
	}
	return resp, nil
}

// DecodeSNMPValue decodes a single SNMP value TLV into an SNMPValue.
func DecodeSNMPValue(tag byte, raw []byte) (SNMPValue, error) {
	switch tag {
	case TagInteger:
		v, err := DecodeInt(raw)
		if err != nil {
			return SNMPValue{}, err
		}
		return SNMPValue{
			TypeName:  "INTEGER",
			IsNumeric: true,
			NumValue:  float64(v),
			StrValue:  strconv.FormatInt(v, 10),
		}, nil
	case TagOctetString:
		return SNMPValue{
			TypeName: "OCTET STRING",
			StrValue: FormatOctetString(raw),
		}, nil
	case TagNull:
		return SNMPValue{
			TypeName: "NULL",
			StrValue: "NULL",
		}, nil
	case TagObjectID:
		oidStr, err := DecodeOID(raw)
		if err != nil {
			return SNMPValue{}, err
		}
		return SNMPValue{
			TypeName: "OID",
			StrValue: oidStr,
		}, nil
	case TagIPAddress:
		if len(raw) != 4 {
			return SNMPValue{}, fmt.Errorf("invalid IpAddress length %d", len(raw))
		}
		return SNMPValue{
			TypeName: "IpAddress",
			StrValue: net.IP(raw).String(),
		}, nil
	case TagCounter32, TagGauge32, TagTimeTicks, TagCounter64:
		v, err := DecodeUint(raw)
		if err != nil {
			return SNMPValue{}, err
		}
		name := "Counter32"
		switch tag {
		case TagGauge32:
			name = "Gauge32"
		case TagTimeTicks:
			name = "TimeTicks"
		case TagCounter64:
			name = "Counter64"
		}
		return SNMPValue{
			TypeName:   name,
			IsNumeric:  true,
			IsUnsigned: true,
			UintValue:  v,
			NumValue:   float64(v),
			StrValue:   strconv.FormatUint(v, 10),
		}, nil
	case TagOpaque:
		return SNMPValue{
			TypeName: "Opaque",
			StrValue: "0x" + hex.EncodeToString(raw),
		}, nil
	case TagNoSuchObject:
		return SNMPValue{TypeName: "NoSuchObject", StrValue: "NoSuchObject", Missing: true}, nil
	case TagNoSuchInstance:
		return SNMPValue{TypeName: "NoSuchInstance", StrValue: "NoSuchInstance", Missing: true}, nil
	case TagEndOfMibView:
		return SNMPValue{TypeName: "EndOfMibView", StrValue: "EndOfMibView", Missing: true}, nil
	default:
		return SNMPValue{}, fmt.Errorf("unsupported SNMP BER tag 0x%02x", tag)
	}
}

// FormatOctetString formats a printable SNMP OCTET STRING or falls back to 0x-hex.
func FormatOctetString(raw []byte) string {
	if s, ok := textenc.DecodeSNMPOctetString(raw); ok {
		return s
	}
	return "0x" + hex.EncodeToString(raw)
}
