// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"encoding/binary"
	"hash/crc32"
	"math"
	"strings"
	"testing"
)

func buildFuzzSNMPResponse(community string, reqID, errStatus, errIndex int64, varBinds ...[]byte) []byte {
	var vbListBody []byte
	for _, vb := range varBinds {
		vbListBody = append(vbListBody, vb...)
	}
	vbList := encodeBERTLV(asn1Sequence, vbListBody)

	var pduBody []byte
	pduBody = append(pduBody, encodeBERInt(reqID)...)
	pduBody = append(pduBody, encodeBERInt(errStatus)...)
	pduBody = append(pduBody, encodeBERInt(errIndex)...)
	pduBody = append(pduBody, vbList...)
	pdu := encodeBERTLV(snmpPDUGetResponse, pduBody)

	var msgBody []byte
	msgBody = append(msgBody, encodeBERInt(snmpVersion2c)...)
	msgBody = append(msgBody, encodeBERTLV(asn1OctetString, []byte(community))...)
	msgBody = append(msgBody, pdu...)
	return encodeBERTLV(asn1Sequence, msgBody)
}

func buildFuzzVarBind(oid string, valTLV []byte) []byte {
	oidTLV, err := encodeBEROID(oid)
	if err != nil {
		return nil
	}
	return encodeBERTLV(asn1Sequence, append(oidTLV, valTLV...))
}

func FuzzDecodeSNMPBER(f *testing.F) {
	// Valid SNMPv2c GetResponse packets covering every supported ASN.1 BER value type.
	vbInt := buildFuzzVarBind("1.3.6.1.2.1.1.3.0", encodeBERInt(42))
	vbNegInt := buildFuzzVarBind("1.3.6.1.4.1.2021.10.1.3.1", encodeBERInt(-123456789))
	vbOctet := buildFuzzVarBind("1.3.6.1.2.1.1.1.0", encodeBERTLV(asn1OctetString, []byte("Linux router 6.8")))
	vbBinOctet := buildFuzzVarBind("1.3.6.1.2.1.2.2.1.6.1", encodeBERTLV(asn1OctetString, []byte{0x00, 0x1a, 0x2b, 0xff, 0xfe, 0x01}))
	vbNull := buildFuzzVarBind("1.3.6.1.2.1.1.2.0", encodeBERTLV(asn1Null, nil))
	oidVal, _ := encodeBEROID("1.3.6.1.4.1.8072.3.2.10")
	vbOID := buildFuzzVarBind("1.3.6.1.2.1.1.2.0", oidVal)
	vbIP := buildFuzzVarBind("1.3.6.1.2.1.4.20.1.1.1", encodeBERTLV(asn1IPAddress, []byte{192, 0, 2, 1}))
	vbCounter32 := buildFuzzVarBind("1.3.6.1.2.1.2.2.1.10.1", encodeBERTLV(asn1Counter32, []byte{0x00, 0xff, 0xff, 0xff, 0xff}))
	vbGauge32 := buildFuzzVarBind("1.3.6.1.2.1.2.2.1.5.1", encodeBERTLV(asn1Gauge32, []byte{0x3b, 0x9a, 0xca, 0x00}))
	vbTimeTicks := buildFuzzVarBind("1.3.6.1.2.1.1.3.0", encodeBERTLV(asn1TimeTicks, []byte{0x01, 0x02, 0x03, 0x04}))
	// Counter64 > 2^53 and MaxUint64 (9-byte BER encoding with leading 0x00).
	vbCounter64Max := buildFuzzVarBind("1.3.6.1.2.1.31.1.1.1.6.1",
		encodeBERTLV(asn1Counter64, []byte{0x00, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}))
	vbNoSuchObj := buildFuzzVarBind("1.3.6.1.2.1.99.0", encodeBERTLV(asn1NoSuchObject, nil))
	vbNoSuchInst := buildFuzzVarBind("1.3.6.1.2.1.99.1", encodeBERTLV(asn1NoSuchInstance, nil))
	vbEndMib := buildFuzzVarBind("1.3.6.1.2.1.99.2", encodeBERTLV(asn1EndOfMibView, nil))

	f.Add(buildFuzzSNMPResponse("public", 1001, 0, 0, vbInt))
	f.Add(buildFuzzSNMPResponse("public", 1002, 0, 0, vbNegInt, vbOctet, vbBinOctet, vbNull, vbOID, vbIP))
	f.Add(buildFuzzSNMPResponse("private", 1003, 0, 0, vbCounter32, vbGauge32, vbTimeTicks, vbCounter64Max))
	f.Add(buildFuzzSNMPResponse("public", 1004, 2, 1, vbNoSuchObj, vbNoSuchInst, vbEndMib))

	// Long-form BER length (>256 bytes using 0x82 length encoding).
	vbLongStr := buildFuzzVarBind("1.3.6.1.2.1.1.1.0",
		encodeBERTLV(asn1OctetString, []byte(strings.Repeat("snmp-long-octet-", 24))))
	f.Add(buildFuzzSNMPResponse("public", 1005, 0, 0, vbLongStr))

	// GetRequest PDU (valid BER, wrong PDU tag for response).
	if reqPkt, err := encodeSNMPv2cGetRequest("public", 42, "1.3.6.1.2.1.1.3.0"); err == nil {
		f.Add(reqPkt)
	}

	// Malformed, truncated, long-length overflow, and deeply nested BER sequences.
	nested := []byte{asn1Null, 0x00}
	for range 32 {
		nested = encodeBERTLV(asn1Sequence, nested)
	}
	malformed := [][]byte{
		{},
		{0x30},
		{0x30, 0x00},
		{0x30, 0x80, 0x00, 0x00}, // indefinite length
		{0x30, 0x85, 0x01, 0x02, 0x03, 0x04, 0x05},                                             // >4 length octets
		{0x30, 0x84, 0x7f, 0xff, 0xff, 0xff, 0x00},                                             // huge 2GB length
		{0x30, 0x84, 0xff, 0xff, 0xff, 0xff, 0x00},                                             // 4GB unsigned length
		{0x30, 0x82, 0x01, 0x00, 0x02, 0x01, 0x01},                                             // truncated long-form length
		{asn1Counter64, 0x09, 0x01, 0, 0, 0, 0, 0, 0, 0, 1},                                    // Counter64 overflow
		{asn1Integer, 0x09, 1, 2, 3, 4, 5, 6, 7, 8, 9},                                         // >8B integer
		{asn1ObjectID, 0x03, 0x2b, 0x81, 0x80},                                                 // truncated base-128 arc
		{asn1ObjectID, 0x0b, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01}, // >10B arc
		{asn1IPAddress, 0x03, 10, 0, 1},                                                        // invalid IP length
		nested,
	}
	for _, m := range malformed {
		f.Add(m)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 65535 {
			return
		}

		// 1. Full SNMPv2c response parser.
		if resp, err := decodeSNMPv2cResponse(data); err == nil {
			for _, vb := range resp.VarBinds {
				_, _ = encodeBEROID(vb.OID)
				_ = snmpValueExceedsThreshold(vb.Value, vb.Value.NumValue, "18446744073709551615", math.MaxFloat64)
			}
		}

		// 2. Direct primitive BER decoders.
		_, _ = decodeBERInt(data)
		_, _ = decodeBERUint(data)
		_, _ = decodeBEROID(data)

		// 3. Bounded iterative TLV traversal for arbitrary nested sequences and value tags.
		type frame struct {
			buf   []byte
			depth int
		}
		stack := []frame{{buf: data, depth: 0}}
		visited := 0
		for len(stack) > 0 && visited < 256 {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			cur := top.buf
			for len(cur) > 0 && visited < 256 {
				tag, val, rest, err := decodeBERTLV(cur)
				if err != nil {
					break
				}
				visited++
				_, _ = decodeSNMPValue(tag, val)
				// Descend into constructed BER tags (bit 5 set: SEQUENCE, PDU, etc.).
				if tag&0x20 != 0 && len(val) > 0 && top.depth < 32 {
					stack = append(stack, frame{buf: val, depth: top.depth + 1})
				}
				cur = rest
			}
		}
	})
}

func FuzzDecodeNRPEPacket(f *testing.F) {
	// Valid encoded NRPE v2 query & response packets.
	validSeeds := []nrpePacketV2{
		{Version: nrpePacketVersion2, Type: nrpePacketQuery, ResultCode: 0, Buffer: "_NRPE_CHECK"},
		{Version: nrpePacketVersion2, Type: nrpePacketResponse, ResultCode: 0, Buffer: "OK - load average: 0.12 | load1=0.12;5;10;0;"},
		{Version: nrpePacketVersion2, Type: nrpePacketResponse, ResultCode: 1, Buffer: "WARNING - disk 85%\r\n"},
		{Version: nrpePacketVersion2, Type: nrpePacketResponse, ResultCode: 2, Buffer: "CRITICAL - service down\n"},
		{Version: nrpePacketVersion2, Type: nrpePacketResponse, ResultCode: 3, Buffer: ""},
		{Version: nrpePacketVersion2, Type: nrpePacketResponse, ResultCode: -1, Buffer: strings.Repeat("A", nrpeBufferSize-1)},
		{Version: nrpePacketVersion2, Type: nrpePacketResponse, ResultCode: 0, Buffer: "OK - Température 42°C"},
	}
	for _, p := range validSeeds {
		if raw, err := encodeNRPEv2Packet(p); err == nil {
			f.Add(raw[:])
			// Also seed a CRC-corrupted variant.
			corrupted := raw
			corrupted[5] ^= 0xaa
			f.Add(corrupted[:])
		}
	}

	// Non-NUL-terminated buffer with Windows-1252 bytes and valid CRC.
	var fullWin1252 [nrpePacketSizeV2]byte
	binary.BigEndian.PutUint16(fullWin1252[0:2], nrpePacketVersion2)
	binary.BigEndian.PutUint16(fullWin1252[2:4], nrpePacketResponse)
	binary.BigEndian.PutUint16(fullWin1252[8:10], 0)
	for i := 10; i < 10+nrpeBufferSize; i++ {
		fullWin1252[i] = 0xE9
	}
	binary.BigEndian.PutUint32(fullWin1252[4:8], crc32.ChecksumIEEE(fullWin1252[:]))
	f.Add(fullWin1252[:])

	// Truncated, short, and oversized inputs.
	f.Add([]byte{})
	f.Add([]byte{0x00, 0x02, 0x00, 0x02})
	f.Add(make([]byte, 10))
	f.Add(make([]byte, 512))
	f.Add(make([]byte, nrpePacketSizeV2-1))
	f.Add(make([]byte, 2048))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 8192 {
			return
		}

		// 1. Decode raw bytes copied into fixed 1036-byte NRPE v2 frame.
		var raw [nrpePacketSizeV2]byte
		copy(raw[:], data)
		_, _ = decodeNRPEv2Packet(raw)

		// 2. Decode CRC-valid frame so fuzzer exercises post-CRC header & payload decoding.
		crcFixed := raw
		binary.BigEndian.PutUint32(crcFixed[4:8], 0)
		binary.BigEndian.PutUint32(crcFixed[4:8], crc32.ChecksumIEEE(crcFixed[:]))
		pkt, err := decodeNRPEv2Packet(crcFixed)
		if err != nil {
			t.Fatalf("decodeNRPEv2Packet failed despite valid CRC32: %v", err)
		}

		// 3. Round-trip valid buffers (UTF-8 expansion from Windows-1252 can exceed 1023 bytes).
		if len(pkt.Buffer) < nrpeBufferSize {
			reencoded, err := encodeNRPEv2Packet(pkt)
			if err != nil {
				t.Fatalf("encodeNRPEv2Packet failed for len=%d: %v", len(pkt.Buffer), err)
			}
			rt, err := decodeNRPEv2Packet(reencoded)
			if err != nil {
				t.Fatalf("decodeNRPEv2Packet roundtrip failed: %v", err)
			}
			if rt.Version != pkt.Version || rt.Type != pkt.Type || rt.ResultCode != pkt.ResultCode || rt.Buffer != pkt.Buffer {
				t.Fatalf("NRPE v2 roundtrip mismatch: got %+v, want %+v", rt, pkt)
			}
		}
	})
}
