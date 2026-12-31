// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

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
	trapOID, err := encodeBEROID(oid)
	if err != nil {
		return nil, err
	}
	var list []byte
	add := func(oid string, value []byte) error {
		name, err := encodeBEROID(oid)
		if err != nil {
			return err
		}
		list = append(list, encodeBERTLV(asn1Sequence, append(name, value...))...)
		return nil
	}
	if err := add("1.3.6.1.2.1.1.3.0", encodeBERTLV(asn1TimeTicks, []byte{0})); err != nil {
		return nil, err
	}
	if err := add(oidSNMPTrapOID, trapOID); err != nil {
		return nil, err
	}
	for _, v := range variables {
		if err := add(v.OID, encodeBERTLV(asn1OctetString, []byte(v.Value))); err != nil {
			return nil, err
		}
	}
	pdu := append(encodeBERInt(int64(reqID)), encodeBERInt(0)...)
	pdu = append(append(pdu, encodeBERInt(0)...), encodeBERTLV(asn1Sequence, list)...)
	msg := append(encodeBERInt(snmpVersion2c), encodeBERTLV(asn1OctetString, []byte(community))...)
	return encodeBERTLV(asn1Sequence, append(msg, encodeBERTLV(tag, pdu)...)), nil
}
