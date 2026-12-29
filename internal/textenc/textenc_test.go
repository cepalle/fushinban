// SPDX-License-Identifier: AGPL-3.0-or-later

package textenc

import (
	"encoding/binary"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

func encodeUTF16Bytes(s string, order binary.ByteOrder, withBOM bool) []byte {
	u16 := utf16.Encode([]rune(s))
	var out []byte
	if withBOM {
		if order == binary.LittleEndian {
			out = append(out, 0xFF, 0xFE)
		} else {
			out = append(out, 0xFE, 0xFF)
		}
	}
	buf := make([]byte, 2)
	for _, v := range u16 {
		order.PutUint16(buf, v)
		out = append(out, buf...)
	}
	return out
}

func TestDecodeBytes_AllEncodings(t *testing.T) {
	t.Run("utf8_and_bom_and_crlf_and_nul", func(t *testing.T) {
		in := append([]byte{0xEF, 0xBB, 0xBF}, []byte("OK - Mémoire utilisée: 42%\r\nLigne 2\x00!\rLigne 3")...)
		got := DecodeBytes(in)
		want := "OK - Mémoire utilisée: 42%\nLigne 2!\nLigne 3"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("utf16le_with_bom", func(t *testing.T) {
		in := encodeUTF16Bytes("OK - Disque C:\\ utilisé à 64% (Succès)", binary.LittleEndian, true)
		got := DecodeBytes(in)
		want := "OK - Disque C:\\ utilisé à 64% (Succès)"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("utf16le_without_bom", func(t *testing.T) {
		in := encodeUTF16Bytes("OK - Windows WMI Service Running (Été)", binary.LittleEndian, false)
		got := DecodeBytes(in)
		want := "OK - Windows WMI Service Running (Été)"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("utf16be_with_bom", func(t *testing.T) {
		in := encodeUTF16Bytes("WARNING - Température élevée: 78°C", binary.BigEndian, true)
		got := DecodeBytes(in)
		want := "WARNING - Température élevée: 78°C"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("windows_1252_french_probe", func(t *testing.T) {
		// "OK - Mémoire utilisée: 82% — coût 12€" in Windows-1252:
		// é=0xE9, —=0x97, û=0xFB, €=0x80
		in := []byte{'O', 'K', ' ', '-', ' ', 'M', 0xE9, 'm', 'o', 'i', 'r', 'e', ' ', 'u', 't', 'i', 'l', 'i', 's', 0xE9, 'e', ':', ' ', '8', '2', '%', ' ', 0x97, ' ', 'c', 'o', 0xFB, 't', ' ', '1', '2', 0x80}
		got := DecodeBytes(in)
		want := "OK - Mémoire utilisée: 82% — coût 12€"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("cp850_french_windows_console_ping", func(t *testing.T) {
		// "Réponse de 10.0.0.1 : octets envoyés = 4, reçus = 4 (Échec = 0)" in CP850:
		// é=0x82, ç=0x87, É=0x90
		in := []byte{'R', 0x82, 'p', 'o', 'n', 's', 'e', ' ', 'd', 'e', ' ', '1', '0', '.', '0', '.', '0', '.', '1', ' ', ':', ' ', 'o', 'c', 't', 'e', 't', 's', ' ', 'e', 'n', 'v', 'o', 'y', 0x82, 's', ' ', '=', ' ', '4', ',', ' ', 'r', 'e', 0x87, 'u', 's', ' ', '=', ' ', '4', ' ', '(', 0x90, 'c', 'h', 'e', 'c', ' ', '=', ' ', '0', ')'}
		got := DecodeBytes(in)
		want := "Réponse de 10.0.0.1 : octets envoyés = 4, reçus = 4 (Échec = 0)"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("explicit_charsets_and_http_body", func(t *testing.T) {
		// ISO-8859-15 "Système opérationnel 10€" (è=0xE8, é=0xE9, €=0xA4)
		iso15 := []byte{'S', 'y', 's', 't', 0xE8, 'm', 'e', ' ', 'o', 'p', 0xE9, 'r', 'a', 't', 'i', 'o', 'n', 'n', 'e', 'l', ' ', '1', '0', 0xA4}
		got := DecodeHTTPBody(iso15, "text/html; charset=ISO-8859-15")
		want := "Système opérationnel 10€"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func TestDecodeSNMPOctetString(t *testing.T) {
	// Windows-1252 French SNMP description
	win1252 := []byte{'D', 'i', 's', 'q', 'u', 'e', ' ', 'C', ':', '\\', ' ', '-', ' ', 'S', 'y', 's', 't', 0xE8, 'm', 'e', 0x00}
	txt, ok := DecodeSNMPOctetString(win1252)
	if !ok || txt != `Disque C:\ - Système` {
		t.Fatalf("expected decoded Windows-1252 SNMP string, got ok=%v txt=%q", ok, txt)
	}

	// Genuine binary 6-byte MAC address must NOT be misclassified as text
	mac := []byte{0x00, 0x1a, 0x2b, 0x3c, 0x4d, 0x5e}
	if txt, ok := DecodeSNMPOctetString(mac); ok {
		t.Fatalf("expected binary MAC address to return ok=false, got %q", txt)
	}
}

func TestSanitizeUTF8_AlwaysValidAndNoNul(t *testing.T) {
	cases := []string{
		"plain ascii",
		"UTF-8 déjà valide €",
		"\uFEFFwith bom",
		string([]byte{'M', 0xE9, 'm', 'o', 'i', 'r', 'e', 0x00, '!'}),
	}
	for _, tc := range cases {
		out := SanitizeUTF8(tc)
		if !utf8.ValidString(out) {
			t.Fatalf("SanitizeUTF8 produced invalid UTF-8: %q", out)
		}
		for i := 0; i < len(out); i++ {
			if out[i] == 0 {
				t.Fatalf("SanitizeUTF8 left NUL byte in %q", out)
			}
		}
	}
}

func TestSanitizeUTF8_CRLFParityWithDecodeBytes(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"valid_utf8_crlf", "line1\r\nline2\r\nline3", "line1\nline2\nline3"},
		{"valid_utf8_lone_cr", "a\rb\rc", "a\nb\nc"},
		{"valid_utf8_bom_crlf", "\uFEFFline1\r\nline2", "line1\nline2"},
		{"utf8_with_nul_and_crlf", "line1\r\nline2\x00!\rline3", "line1\nline2!\nline3"},
		{"invalid_utf8_with_crlf", string([]byte{'O', 'K', '\r', '\n', 'M', 0xE9, 'm'}), "OK\nMém"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotSanitize := SanitizeUTF8(tc.in)
			gotDecode := DecodeBytes([]byte(tc.in))
			if gotSanitize != tc.want {
				t.Fatalf("SanitizeUTF8(%q) = %q, want %q", tc.in, gotSanitize, tc.want)
			}
			if gotSanitize != gotDecode {
				t.Fatalf("SanitizeUTF8 vs DecodeBytes mismatch for %q: %q != %q", tc.in, gotSanitize, gotDecode)
			}
		})
	}
}
