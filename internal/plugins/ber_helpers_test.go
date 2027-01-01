// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import "github.com/cepalle/fushinban/internal/wire/ber"

// Test-only forwarding aliases to internal/wire/ber so existing plugin wire tests
// stay concise while production code calls internal/wire/ber directly.
var (
	encodeBERTLV          = ber.EncodeTLV
	decodeBERTLV          = ber.DecodeTLV
	expectTLV             = ber.ExpectTLV
	encodeBERInt          = ber.EncodeInt
	decodeBERInt          = ber.DecodeInt
	decodeBERUint         = ber.DecodeUint
	encodeBEROID          = ber.EncodeOID
	decodeBEROID          = ber.DecodeOID
	decodeSNMPValue       = ber.DecodeSNMPValue
	formatSNMPOctetString = ber.FormatOctetString
)

func encodeSNMPv2cGetRequest(community string, reqID int32, oid string) ([]byte, error) {
	return ber.EncodeSNMPGetRequestMulti(ber.SNMPVersion2c, community, reqID, []string{oid})
}

func encodeSNMPGetRequest(version int64, community string, reqID int32, oid string) ([]byte, error) {
	return ber.EncodeSNMPGetRequestMulti(version, community, reqID, []string{oid})
}

func encodeSNMPGetRequestMulti(version int64, community string, reqID int32, oids []string) ([]byte, error) {
	return ber.EncodeSNMPGetRequestMulti(version, community, reqID, oids)
}
