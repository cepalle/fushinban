// SPDX-License-Identifier: AGPL-3.0-or-later

package ber

import (
	"testing"
)

func TestEncodeDecodeIntBoundaryValues(t *testing.T) {
	// Ensures values >= 128 and negative values round-trip accurately (fixes signed high-bit bug).
	cases := []int64{0, 1, 127, 128, 255, 256, 32767, 32768, 65535, 1_000_000, -1, -128, -129, -32769}
	for _, want := range cases {
		enc := EncodeInt(want)
		tag, val, rest, err := DecodeTLV(enc)
		if err != nil {
			t.Fatalf("DecodeTLV(%d) err: %v", want, err)
		}
		if tag != TagInteger || len(rest) != 0 {
			t.Fatalf("unexpected tag=0x%02x rest=%d for %d", tag, len(rest), want)
		}
		got, err := DecodeInt(val)
		if err != nil || got != want {
			t.Fatalf("round-trip %d -> got=%d err=%v (raw=%x)", want, got, err, val)
		}
	}
}

func TestOIDRoundTrip(t *testing.T) {
	oids := []string{"1.3.6.1.2.1.1.1.0", "1.3.6.1.4.1.2021.10.1.3.1", "2.999.3.128.16384"}
	for _, want := range oids {
		tlv, err := EncodeOID(want)
		if err != nil {
			t.Fatalf("EncodeOID(%q): %v", want, err)
		}
		val, rest, err := ExpectTLV(tlv, TagObjectID, "oid")
		if err != nil || len(rest) != 0 {
			t.Fatalf("ExpectTLV(%q): err=%v rest=%d", want, err, len(rest))
		}
		got, err := DecodeOID(val)
		if err != nil || got != want {
			t.Fatalf("DecodeOID(%q) = %q, err=%v", want, got, err)
		}
	}
}
