// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import "github.com/cepalle/fushinban/internal/wire/ber"

// EncodeTrapV2 writes a trap of version 2c whose variables are texts, to try a Receiver.
func EncodeTrapV2(community, oid string, variables []TrapVariable) ([]byte, error) {
	return encodeTrapV2(community, snmpPDUTrapV2, oid, variables)
}

// EncodeInformV2 does the same for an inform request, which the receiver answers.
func EncodeInformV2(community, oid string, variables []TrapVariable) ([]byte, error) {
	return encodeTrapV2(community, snmpPDUInform, oid, variables)
}

func encodeTrapV2(community string, tag byte, oid string, variables []TrapVariable) ([]byte, error) {
	reqID, err := randomSNMPRequestID()
	if err != nil {
		return nil, err
	}
	trapOID, err := ber.EncodeOID(oid)
	if err != nil {
		return nil, err
	}
	var list []byte
	add := func(oid string, value []byte) error {
		name, err := ber.EncodeOID(oid)
		if err != nil {
			return err
		}
		list = append(list, ber.EncodeTLV(ber.TagSequence, append(name, value...))...)
		return nil
	}
	if err := add("1.3.6.1.2.1.1.3.0", ber.EncodeTLV(ber.TagTimeTicks, []byte{0})); err != nil {
		return nil, err
	}
	if err := add(oidSNMPTrapOID, trapOID); err != nil {
		return nil, err
	}
	for _, v := range variables {
		if err := add(v.OID, ber.EncodeTLV(ber.TagOctetString, []byte(v.Value))); err != nil {
			return nil, err
		}
	}
	pdu := append(ber.EncodeInt(int64(reqID)), ber.EncodeInt(0)...)
	pdu = append(append(pdu, ber.EncodeInt(0)...), ber.EncodeTLV(ber.TagSequence, list)...)
	msg := append(ber.EncodeInt(snmpVersion2c), ber.EncodeTLV(ber.TagOctetString, []byte(community))...)
	return ber.EncodeTLV(ber.TagSequence, append(msg, ber.EncodeTLV(tag, pdu)...)), nil
}
