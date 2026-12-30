// SPDX-License-Identifier: AGPL-3.0-or-later

// Package textenc provides zero-dependency string encoding detection, decoding,
// and UTF-8 sanitization for Nagios/Shinken probes, protocols (NRPE, NSCA, SNMP,
// HTTP), configuration files, and PostgreSQL persistence across Windows and Linux.
package textenc

import (
	"encoding/binary"
	"mime"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Windows-1252 mapping for bytes 0x80..0x9F (0xA0..0xFF matches Unicode code points).
// Undefined CP1252 slots (0x81, 0x8D, 0x8F, 0x90, 0x9D) map to U+FFFD.
var cp1252Table = [32]rune{
	0x20AC, 0xFFFD, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021, // 0x80..0x87
	0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0xFFFD, 0x017D, 0xFFFD, // 0x88..0x8F
	0xFFFD, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, // 0x90..0x97
	0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0xFFFD, 0x017E, 0x0178, // 0x98..0x9F
}

// CP850 (Windows Western European OEM console codepage) mapping for bytes 0x80..0xFF.
var cp850Table = [128]rune{
	0x00C7, 0x00FC, 0x00E9, 0x00E2, 0x00E4, 0x00E0, 0x00E5, 0x00E7, // 0x80..0x87
	0x00EA, 0x00EB, 0x00E8, 0x00EF, 0x00EE, 0x00EC, 0x00C4, 0x00C5, // 0x88..0x8F
	0x00C9, 0x00E6, 0x00C6, 0x00F4, 0x00F6, 0x00F2, 0x00FB, 0x00F9, // 0x90..0x97
	0x00FF, 0x00D6, 0x00DC, 0x00F8, 0x00A3, 0x00D8, 0x00D7, 0x0192, // 0x98..0x9F
	0x00E1, 0x00ED, 0x00F3, 0x00FA, 0x00F1, 0x00D1, 0x00AA, 0x00BA, // 0xA0..0xA7
	0x00BF, 0x00AE, 0x00AC, 0x00BD, 0x00BC, 0x00A1, 0x00AB, 0x00BB, // 0xA8..0xAF
	0x2591, 0x2592, 0x2593, 0x2502, 0x2524, 0x00C1, 0x00C2, 0x00C0, // 0xB0..0xB7
	0x00A9, 0x2563, 0x2551, 0x2557, 0x255D, 0x00A2, 0x00A5, 0x2510, // 0xB8..0xBF
	0x2514, 0x2534, 0x252C, 0x251C, 0x2500, 0x253C, 0x00E3, 0x00C3, // 0xC0..0xC7
	0x255A, 0x2554, 0x2569, 0x2566, 0x2560, 0x2550, 0x256C, 0x00A4, // 0xC8..0xCF
	0x00F0, 0x00D0, 0x00CA, 0x00CB, 0x00C8, 0x0131, 0x00CD, 0x00CE, // 0xD0..0xD7
	0x00CF, 0x2518, 0x250C, 0x2588, 0x2584, 0x00A6, 0x00CC, 0x2580, // 0xD8..0xDF
	0x00D3, 0x00DF, 0x00D4, 0x00D2, 0x00F5, 0x00D5, 0x00B5, 0x00FE, // 0xE0..0xE7
	0x00DE, 0x00DA, 0x00DB, 0x00D9, 0x00FD, 0x00DD, 0x00AF, 0x00B4, // 0xE8..0xEF
	0x00AD, 0x00B1, 0x2017, 0x00BE, 0x00B6, 0x00A7, 0x00F7, 0x00B8, // 0xF0..0xF7
	0x00B0, 0x00A8, 0x00B7, 0x00B9, 0x00B3, 0x00B2, 0x25A0, 0x00A0, // 0xF8..0xFF
}

// CP437 (US English DOS/Windows OEM codepage) mapping for bytes 0x80..0xFF.
var cp437Table = [128]rune{
	0x00C7, 0x00FC, 0x00E9, 0x00E2, 0x00E4, 0x00E0, 0x00E5, 0x00E7, // 0x80..0x87
	0x00EA, 0x00EB, 0x00E8, 0x00EF, 0x00EE, 0x00EC, 0x00C4, 0x00C5, // 0x88..0x8F
	0x00C9, 0x00E6, 0x00C6, 0x00F4, 0x00F6, 0x00F2, 0x00FB, 0x00F9, // 0x90..0x97
	0x00FF, 0x00D6, 0x00DC, 0x00A2, 0x00A3, 0x00A5, 0x20A7, 0x0192, // 0x98..0x9F
	0x00E1, 0x00ED, 0x00F3, 0x00FA, 0x00F1, 0x00D1, 0x00AA, 0x00BA, // 0xA0..0xA7
	0x00BF, 0x2310, 0x00AC, 0x00BD, 0x00BC, 0x00A1, 0x00AB, 0x00BB, // 0xA8..0xAF
	0x2591, 0x2592, 0x2593, 0x2502, 0x2524, 0x2561, 0x2562, 0x2556, // 0xB0..0xB7
	0x2555, 0x2563, 0x2551, 0x2557, 0x255D, 0x255C, 0x255B, 0x2510, // 0xB8..0xBF
	0x2514, 0x2534, 0x252C, 0x251C, 0x2500, 0x253C, 0x255E, 0x255F, // 0xC0..0xC7
	0x255A, 0x2554, 0x2569, 0x2566, 0x2560, 0x2550, 0x256C, 0x2567, // 0xC8..0xCF
	0x2568, 0x2564, 0x2565, 0x2559, 0x2558, 0x2552, 0x2553, 0x256B, // 0xD0..0xD7
	0x256A, 0x2518, 0x250C, 0x2588, 0x2584, 0x258C, 0x2590, 0x2580, // 0xD8..0xDF
	0x03B1, 0x00DF, 0x0393, 0x03C0, 0x03A3, 0x03C3, 0x00B5, 0x03C4, // 0xE0..0xE7
	0x03A6, 0x0398, 0x03A9, 0x03B4, 0x221E, 0x03C6, 0x03B5, 0x2229, // 0xE8..0xEF
	0x2261, 0x00B1, 0x2265, 0x2264, 0x2320, 0x2321, 0x00F7, 0x2248, // 0xF0..0xF7
	0x00B0, 0x2219, 0x00B7, 0x221A, 0x207F, 0x00B2, 0x25A0, 0x00A0, // 0xF8..0xFF
}

// DecodeBytes decodes raw bytes from probes, protocols, or config files into
// valid, NUL-free UTF-8 with normalized LF line endings.
//
// Detection order:
//  1. Explicit BOM (UTF-8, UTF-16LE, UTF-16BE)
//  2. BOM-less UTF-16LE / UTF-16BE (common in Windows WMI / PowerShell output)
//  3. Valid UTF-8 fast path
//  4. Heuristic CP850 OEM (French/European Windows console) vs Windows-1252 / ISO-8859-1
func DecodeBytes(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}

	// 1. BOM detection.
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		raw = raw[3:]
		if utf8.Valid(raw) {
			return cleanUTF8String(string(raw))
		}
	} else if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return cleanUTF8String(decodeUTF16(raw[2:], binary.LittleEndian))
	} else if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		return cleanUTF8String(decodeUTF16(raw[2:], binary.BigEndian))
	}

	// 2. BOM-less UTF-16 detection.
	if order, ok := detectBOMlessUTF16(raw); ok {
		return cleanUTF8String(decodeUTF16(raw, order))
	}

	// 3. Valid UTF-8 fast path.
	if utf8.Valid(raw) {
		return cleanUTF8String(string(raw))
	}

	// 4. Legacy 8-bit Windows OEM (CP850) vs Windows-1252 / ISO-8859-1.
	if looksLikeCP850(raw) {
		return cleanUTF8String(decodeTable(raw, &cp850Table))
	}
	return cleanUTF8String(decodeCP1252(raw))
}

// DecodeWithCharset decodes raw bytes using an explicitly declared charset name
// (e.g. from HTTP Content-Type), falling back to DecodeBytes when unknown/empty.
func DecodeWithCharset(raw []byte, charset string) string {
	if len(raw) == 0 {
		return ""
	}
	cs := strings.ToLower(strings.TrimSpace(charset))
	cs = strings.ReplaceAll(cs, "_", "-")
	switch cs {
	case "", "utf-8", "utf8":
		return DecodeBytes(raw)
	case "utf-16", "utf16":
		if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
			return cleanUTF8String(decodeUTF16(raw[2:], binary.BigEndian))
		}
		if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
			return cleanUTF8String(decodeUTF16(raw[2:], binary.LittleEndian))
		}
		if order, ok := detectBOMlessUTF16(raw); ok {
			return cleanUTF8String(decodeUTF16(raw, order))
		}
		return cleanUTF8String(decodeUTF16(raw, binary.LittleEndian))
	case "utf-16le", "utf16le":
		if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
			raw = raw[2:]
		}
		return cleanUTF8String(decodeUTF16(raw, binary.LittleEndian))
	case "utf-16be", "utf16be":
		if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
			raw = raw[2:]
		}
		return cleanUTF8String(decodeUTF16(raw, binary.BigEndian))
	case "windows-1252", "cp1252", "win1252", "ansi", "iso-8859-1", "iso8859-1", "latin1", "latin-1":
		return cleanUTF8String(decodeCP1252(raw))
	case "iso-8859-15", "iso8859-15", "latin9", "latin-9":
		return cleanUTF8String(decodeISO885915(raw))
	case "cp850", "ibm850", "850":
		return cleanUTF8String(decodeTable(raw, &cp850Table))
	case "cp437", "ibm437", "437":
		return cleanUTF8String(decodeTable(raw, &cp437Table))
	default:
		return DecodeBytes(raw)
	}
}

// DecodeHTTPBody decodes an HTTP response body honoring the Content-Type charset
// parameter when present, otherwise auto-detecting UTF-8/UTF-16/CP1252/CP850.
func DecodeHTTPBody(raw []byte, contentType string) string {
	charset := ""
	if strings.TrimSpace(contentType) != "" {
		if _, params, err := mime.ParseMediaType(contentType); err == nil {
			charset = params["charset"]
		}
	}
	return DecodeWithCharset(raw, charset)
}

// DecodeSNMPOctetString decodes an SNMP OCTET STRING into human-readable UTF-8
// text when it contains printable UTF-8, UTF-16, or Windows-1252/CP850 text.
// Returns ("", false) for genuine binary blobs (e.g., 6-byte MAC addresses) so
// callers can format them as hexadecimal.
func DecodeSNMPOctetString(raw []byte) (string, bool) {
	if len(raw) == 0 {
		return "", true
	}

	// Explicit UTF-16 BOM or BOM-less UTF-16 text.
	if (len(raw) >= 2 && ((raw[0] == 0xFF && raw[1] == 0xFE) || (raw[0] == 0xFE && raw[1] == 0xFF))) ||
		hasUTF16TextPattern(raw) {
		decoded := DecodeBytes(raw)
		if isPrintableText(decoded) {
			return flattenSingleLine(decoded), true
		}
		return "", false
	}

	// Strip optional trailing NUL terminators from C-style SNMP agents.
	trimmed := raw
	for len(trimmed) > 0 && trimmed[len(trimmed)-1] == 0 {
		trimmed = trimmed[:len(trimmed)-1]
	}
	if len(trimmed) == 0 {
		return "", true
	}

	// Reject buffers containing embedded low control bytes (0x00..0x1F except \t, \r, \n) or 0x7F.
	for _, b := range trimmed {
		if (b < 0x20 && b != '\t' && b != '\n' && b != '\r') || b == 0x7F {
			return "", false
		}
	}

	if utf8.Valid(trimmed) {
		return flattenSingleLine(cleanUTF8String(string(trimmed))), true
	}

	// Non-UTF-8 8-bit text (Windows SNMP / network devices using CP1252/Latin-1/CP850).
	// Require predominantly printable letters/spaces/punctuation so short random binary blobs
	// aren't misclassified as text.
	decoded := DecodeBytes(trimmed)
	if !isLikelyHumanText(decoded) {
		return "", false
	}
	return flattenSingleLine(decoded), true
}

// SanitizeUTF8 ensures s is valid UTF-8 with no NUL bytes and normalized LF
// line endings (PostgreSQL UTF-8 safe).
// Zero-allocation single-pass fast path when s is clean ASCII without NUL or CR.
func SanitizeUTF8(s string) string {
	if s == "" {
		return ""
	}
	cleanASCII := true
	for i := 0; i < len(s); i++ {
		b := s[i]
		if (b < 0x20 && b != '\n' && b != '\t') || b >= 0x80 {
			cleanASCII = false
			break
		}
	}
	if cleanASCII {
		return s
	}
	if utf8.ValidString(s) && !strings.ContainsRune(s, 0) && !strings.HasPrefix(s, "\uFEFF") {
		return cleanUTF8String(s)
	}
	return DecodeBytes([]byte(s))
}

func cleanUTF8String(s string) string {
	s = strings.TrimPrefix(s, "\uFEFF")
	if !strings.ContainsAny(s, "\x00\r") {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch ch {
		case 0:
			continue
		case '\r':
			if i+1 < len(s) && s[i+1] == '\n' {
				continue
			}
			sb.WriteByte('\n')
		default:
			sb.WriteByte(ch)
		}
	}
	return sb.String()
}

func flattenSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func decodeUTF16(raw []byte, order binary.ByteOrder) string {
	n := len(raw) / 2
	if n == 0 {
		return ""
	}
	u16 := make([]uint16, n)
	for i := 0; i < n; i++ {
		u16[i] = order.Uint16(raw[i*2 : i*2+2])
	}
	runes := utf16.Decode(u16)
	var sb strings.Builder
	sb.Grow(len(runes))
	for _, r := range runes {
		if r == 0 || r == '\uFEFF' {
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

func detectBOMlessUTF16(raw []byte) (binary.ByteOrder, bool) {
	if len(raw) < 4 || len(raw)%2 != 0 {
		return nil, false
	}
	pairs := len(raw) / 2
	evenZeros, oddZeros := 0, 0
	for i := 0; i < pairs; i++ {
		if raw[i*2] == 0 {
			evenZeros++
		}
		if raw[i*2+1] == 0 {
			oddZeros++
		}
	}
	// Require strong asymmetry so ASCII text with a single stray NUL isn't misdetected.
	if oddZeros*4 >= pairs && evenZeros*20 < pairs {
		return binary.LittleEndian, true
	}
	if evenZeros*4 >= pairs && oddZeros*20 < pairs {
		return binary.BigEndian, true
	}
	return nil, false
}

func hasUTF16TextPattern(raw []byte) bool {
	_, ok := detectBOMlessUTF16(raw)
	return ok
}

func decodeCP1252(raw []byte) string {
	var sb strings.Builder
	sb.Grow(len(raw) + 16)
	for _, b := range raw {
		switch {
		case b == 0:
			continue
		case b < 0x80:
			sb.WriteByte(b)
		case b < 0xA0:
			sb.WriteRune(cp1252Table[b-0x80])
		default:
			sb.WriteRune(rune(b))
		}
	}
	return sb.String()
}

func decodeISO885915(raw []byte) string {
	var sb strings.Builder
	sb.Grow(len(raw) + 16)
	for _, b := range raw {
		switch b {
		case 0:
			continue
		case 0xA4:
			sb.WriteRune(0x20AC) // €
		case 0xA6:
			sb.WriteRune(0x0160) // Š
		case 0xA8:
			sb.WriteRune(0x0161) // š
		case 0xB4:
			sb.WriteRune(0x017D) // Ž
		case 0xB8:
			sb.WriteRune(0x017E) // ž
		case 0xBC:
			sb.WriteRune(0x0152) // Œ
		case 0xBD:
			sb.WriteRune(0x0153) // œ
		case 0xBE:
			sb.WriteRune(0x0178) // Ÿ
		default:
			sb.WriteRune(rune(b))
		}
	}
	return sb.String()
}

func decodeTable(raw []byte, tbl *[128]rune) string {
	var sb strings.Builder
	sb.Grow(len(raw) + 16)
	for _, b := range raw {
		if b == 0 {
			continue
		}
		if b < 0x80 {
			sb.WriteByte(b)
		} else {
			sb.WriteRune(tbl[b-0x80])
		}
	}
	return sb.String()
}

// looksLikeCP850 distinguishes Windows OEM console output (French/German/Spanish
// cmd.exe / ping.exe / netstat using CP850) from Windows-1252 / ISO-8859-1.
func looksLikeCP850(raw []byte) bool {
	cp850Score := 0
	cp1252Score := 0

	for i, b := range raw {
		if b < 0x80 {
			continue
		}
		prevLetter := i > 0 && isASCIILetter(raw[i-1])
		nextLetter := i+1 < len(raw) && isASCIILetter(raw[i+1])
		inWord := prevLetter || nextLetter

		switch b {
		// Undefined in Windows-1252, common accented letters in CP850 (ü, ì, Å, É, Ø).
		case 0x81, 0x8D, 0x8F, 0x90, 0x9D:
			if inWord {
				cp850Score += 4
			} else {
				cp850Score += 2
			}
		// Common French/European lowercase accented letters in CP850 (é, â, ä, à, ç, ê, ë, è, ï, î, ô, ö, û, ù)
		// that correspond to punctuation/symbols in Windows-1252.
		case 0x82, 0x83, 0x84, 0x85, 0x87, 0x88, 0x89, 0x8A, 0x8B, 0x8C, 0x93, 0x94, 0x96, 0x97:
			if prevLetter && nextLetter {
				cp850Score += 3
			} else if inWord {
				cp850Score += 2
			}
		// Strong Windows-1252 / ISO-8859-1 letters (À..ÿ, e.g. é=0xE9, è=0xE8, à=0xE0, ç=0xE7, ô=0xF4).
		case 0xC0, 0xC2, 0xC7, 0xC8, 0xC9, 0xCA, 0xCE, 0xD4, 0xD9, 0xDB,
			0xE0, 0xE2, 0xE4, 0xE7, 0xE8, 0xE9, 0xEA, 0xEB, 0xEC, 0xED, 0xEE, 0xEF,
			0xF1, 0xF2, 0xF3, 0xF4, 0xF6, 0xF9, 0xFA, 0xFB, 0xFC, 0xFF:
			if inWord {
				cp1252Score += 3
			} else {
				cp1252Score++
			}
		// Windows-1252 euro sign / œ / smart apostrophe.
		case 0x80, 0x92, 0x9C:
			cp1252Score += 2
		}
	}
	return cp850Score > cp1252Score && cp850Score >= 2
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isPrintableText(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r == unicode.ReplacementChar {
			return false
		}
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
			return false
		}
	}
	return true
}

func isLikelyHumanText(s string) bool {
	if !isPrintableText(s) {
		return false
	}
	total := 0
	lettersOrSpace := 0
	for _, r := range s {
		total++
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) ||
			strings.ContainsRune(`-_:.,/\()[]{}%'"=+*?!@#&—–€`, r) {
			lettersOrSpace++
		}
	}
	return total > 0 && lettersOrSpace*10 >= total*7
}
