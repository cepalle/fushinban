// SPDX-License-Identifier: AGPL-3.0-or-later

package outputcodec

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"unique"
)

const (
	// MinCompactBytes is the default minimum input size before Compact attempts template extraction.
	MinCompactBytes = 512
	// MinCompactOutputBytes is the recommended threshold for compacting long check outputs.
	MinCompactOutputBytes = 1024

	escSentinel = 0x01
	escLiteral  = 0x00 // \x01\x00 -> literal \x01
	escParam    = 0x01 // \x01\x01 -> next uvarint-prefixed dynamic token in params
	escHost     = 0x02 // \x01\x02 -> CompactText.host

	shortLineThreshold   = 32
	coalesceTargetBytes  = 128
	giantLineThreshold   = 4096
	giantLineTargetBytes = 1536
	giantLineMinBytes    = 1024
	giantLineMaxBytes    = 2048
	minHostHintLen       = 4
)

// CompactText stores a string either verbatim or as deduplicated interned template chunks
// plus a packed dynamic parameter byte slice. It is immutable once constructed.
type CompactText struct {
	raw     string
	host    string
	chunks  []unique.Handle[string]
	params  []byte
	origLen int
}

// Compact converts s into a CompactText using MinCompactBytes as the threshold.
func Compact(s, hostHint string) CompactText {
	return CompactWithMin(s, hostHint, MinCompactBytes)
}

// CompactWithMin converts s into a CompactText when len(s) >= minBytes and the compacted
// representation uses strictly fewer private bytes than len(s).
func CompactWithMin(s, hostHint string, minBytes int) CompactText {
	if minBytes < 0 {
		minBytes = 0
	}
	if len(s) == 0 || len(s) < minBytes {
		return CompactText{raw: s, origLen: len(s)}
	}

	if len(hostHint) < minHostHintLen {
		hostHint = ""
	}

	var (
		chunks        []unique.Handle[string]
		params        []byte
		lineBuf       []byte
		pendingBuf    []byte
		pendingRawLen int
	)

	flushPending := func() {
		if len(pendingBuf) == 0 {
			return
		}
		chunks = append(chunks, unique.Make(string(pendingBuf)))
		pendingBuf = pendingBuf[:0]
		pendingRawLen = 0
	}

	for start := 0; start < len(s); {
		end := len(s)
		if nl := strings.IndexByte(s[start:], '\n'); nl >= 0 {
			end = start + nl + 1
		}
		line := s[start:end]
		start = end

		if len(line) > giantLineThreshold {
			flushPending()
			for pos := 0; pos < len(line); {
				splitEnd := findGiantSplit(line, pos)
				lineBuf, params = tokenizeInto(line[pos:splitEnd], hostHint, lineBuf[:0], params)
				chunks = append(chunks, unique.Make(string(lineBuf)))
				pos = splitEnd
			}
			continue
		}

		if len(line) < shortLineThreshold {
			if pendingRawLen > 0 && pendingRawLen+len(line) > coalesceTargetBytes {
				flushPending()
			}
			pendingBuf, params = tokenizeInto(line, hostHint, pendingBuf, params)
			pendingRawLen += len(line)
			if pendingRawLen >= coalesceTargetBytes {
				flushPending()
			}
			continue
		}

		flushPending()
		lineBuf, params = tokenizeInto(line, hostHint, lineBuf[:0], params)
		chunks = append(chunks, unique.Make(string(lineBuf)))
	}
	flushPending()

	if len(chunks)*8+len(params) >= len(s) {
		return CompactText{raw: s, origLen: len(s)}
	}

	return CompactText{
		host:    hostHint,
		chunks:  chunks,
		params:  params,
		origLen: len(s),
	}
}

// IsEmpty reports whether the original string was empty.
func (c CompactText) IsEmpty() bool {
	return c.origLen == 0
}

// IsCompacted reports whether the value is stored as interned template chunks.
func (c CompactText) IsCompacted() bool {
	return len(c.chunks) > 0
}

// Len returns the byte length of the original string.
func (c CompactText) Len() int {
	return c.origLen
}

// PrivateBytes returns the estimated unshared memory footprint of this value in bytes.
func (c CompactText) PrivateBytes() int {
	if len(c.chunks) == 0 {
		return len(c.raw)
	}
	return len(c.chunks)*8 + len(c.params)
}

// String reconstructs the exact original string byte-for-byte.
func (c CompactText) String() string {
	if len(c.chunks) == 0 {
		return c.raw
	}

	var b strings.Builder
	b.Grow(c.origLen)
	pIdx := 0
	for _, h := range c.chunks {
		tpl := h.Value()
		for pos := 0; pos < len(tpl); {
			idx := strings.IndexByte(tpl[pos:], escSentinel)
			if idx < 0 {
				b.WriteString(tpl[pos:])
				break
			}
			b.WriteString(tpl[pos : pos+idx])
			escPos := pos + idx + 1
			if escPos >= len(tpl) {
				break
			}
			switch tpl[escPos] {
			case escLiteral:
				b.WriteByte(escSentinel)
			case escParam:
				n, sz := binary.Uvarint(c.params[pIdx:])
				if sz <= 0 || n > uint64(len(c.params)-pIdx-sz) {
					return ""
				}
				pIdx += sz
				b.Write(c.params[pIdx : pIdx+int(n)])
				pIdx += int(n)
			case escHost:
				b.WriteString(c.host)
			}
			pos = escPos + 1
		}
	}
	return b.String()
}

// EqualString reports whether the reconstructed string equals s without allocating.
func (c CompactText) EqualString(s string) bool {
	if len(s) != c.origLen {
		return false
	}
	if len(c.chunks) == 0 {
		return c.raw == s
	}

	sIdx := 0
	pIdx := 0
	for _, h := range c.chunks {
		tpl := h.Value()
		for pos := 0; pos < len(tpl); {
			idx := strings.IndexByte(tpl[pos:], escSentinel)
			if idx < 0 {
				lit := tpl[pos:]
				if !hasPrefixAt(s, sIdx, lit) {
					return false
				}
				sIdx += len(lit)
				break
			}
			if idx > 0 {
				lit := tpl[pos : pos+idx]
				if !hasPrefixAt(s, sIdx, lit) {
					return false
				}
				sIdx += len(lit)
			}
			escPos := pos + idx + 1
			if escPos >= len(tpl) {
				return false
			}
			switch tpl[escPos] {
			case escLiteral:
				if sIdx >= len(s) || s[sIdx] != escSentinel {
					return false
				}
				sIdx++
			case escParam:
				n, sz := binary.Uvarint(c.params[pIdx:])
				if sz <= 0 || n > uint64(len(c.params)-pIdx-sz) {
					return false
				}
				pIdx += sz
				tokLen := int(n)
				if sIdx+tokLen > len(s) {
					return false
				}
				if s[sIdx:sIdx+tokLen] != string(c.params[pIdx:pIdx+tokLen]) {
					return false
				}
				pIdx += tokLen
				sIdx += tokLen
			case escHost:
				if !hasPrefixAt(s, sIdx, c.host) {
					return false
				}
				sIdx += len(c.host)
			default:
				return false
			}
			pos = escPos + 1
		}
	}
	return sIdx == len(s)
}

// SHA256Hex returns the lowercase hexadecimal SHA-256 digest of s.
func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func hasPrefixAt(s string, offset int, prefix string) bool {
	if offset+len(prefix) > len(s) {
		return false
	}
	return s[offset:offset+len(prefix)] == prefix
}

func findGiantSplit(line string, pos int) int {
	rem := len(line) - pos
	if rem <= giantLineMaxBytes {
		return len(line)
	}

	target := pos + giantLineTargetBytes
	minPos := pos + giantLineMinBytes
	maxPos := pos + giantLineMaxBytes

	// Search backward from target for a natural delimiter, avoiding splitting numeric commas.
	for i := target; i >= minPos; i-- {
		if isSplitDelimiter(line, i) {
			return i + 1
		}
	}
	// Fall back to searching forward up to maxPos.
	for i := target + 1; i < maxPos; i++ {
		if isSplitDelimiter(line, i) {
			return i + 1
		}
	}
	return target
}

func isSplitDelimiter(line string, i int) bool {
	switch line[i] {
	case ';', '}', ']', ' ':
		return true
	case ',':
		// Avoid splitting inside a French decimal like 42,5.
		if i > 0 && i+1 < len(line) && isDigit(line[i-1]) && isDigit(line[i+1]) {
			return false
		}
		return true
	default:
		return false
	}
}

func tokenizeInto(line, hostHint string, tpl, params []byte) ([]byte, []byte) {
	n := len(line)
	hl := len(hostHint)

	for i := 0; i < n; {
		// 1. Exact hostHint match at [A-Za-z0-9_-] token boundary.
		if hl > 0 && i+hl <= n &&
			(i == 0 || !isIdentByte(line[i-1])) &&
			(i+hl == n || !isIdentByte(line[i+hl])) &&
			line[i:i+hl] == hostHint {
			tpl = append(tpl, escSentinel, escHost)
			i += hl
			continue
		}

		if isTokenStartBoundary(line, i) {
			// 2. ISO-8601 / RFC3339 / slash date-time.
			if end := matchDateTime(line, i); end > i {
				tpl = append(tpl, escSentinel, escParam)
				params = appendParam(params, line[i:end])
				i = end
				continue
			}

			// 3. UUID (8-4-4-4-12 hex).
			if end := matchUUID(line, i); end > i {
				tpl = append(tpl, escSentinel, escParam)
				params = appendParam(params, line[i:end])
				i = end
				continue
			}

			// 4. IPv4 (d.d.d.d, 1-3 digits per octet).
			if end := matchIPv4(line, i); end > i {
				tpl = append(tpl, escSentinel, escParam)
				params = appendParam(params, line[i:end])
				i = end
				continue
			}

			// 5. Hex literals / hashes.
			if end := matchHex(line, i); end > i {
				tpl = append(tpl, escSentinel, escParam)
				params = appendParam(params, line[i:end])
				i = end
				continue
			}
		}

		// 6. Numbers (integers, signed after delimiter, floats incl. French comma, scientific).
		if end := matchNumber(line, i); end > i {
			tpl = append(tpl, escSentinel, escParam)
			params = appendParam(params, line[i:end])
			i = end
			continue
		}

		b := line[i]
		if b == escSentinel {
			tpl = append(tpl, escSentinel, escLiteral)
		} else {
			tpl = append(tpl, b)
		}
		i++
	}
	return tpl, params
}

func appendParam(params []byte, tok string) []byte {
	params = binary.AppendUvarint(params, uint64(len(tok)))
	return append(params, tok...)
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isHex(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isHexLetter(b byte) bool {
	return (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isAlnum(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isIdentByte(b byte) bool {
	return isAlnum(b) || b == '_' || b == '-'
}

func isTokenStartBoundary(s string, i int) bool {
	return i == 0 || (!isAlnum(s[i-1]) && s[i-1] != '_')
}

func isTokenEndBoundary(s string, end int) bool {
	return end == len(s) || (!isAlnum(s[end]) && s[end] != '_')
}

func isSignPrefixDelim(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '=', ':', ',', ';', '(', '[', '{', '<', '>', '|', '/', '"', '\'':
		return true
	default:
		return false
	}
}

func hasDigits(s string, start, count int) bool {
	if start+count > len(s) {
		return false
	}
	for i := range count {
		if !isDigit(s[start+i]) {
			return false
		}
	}
	return true
}

func hasHex(s string, start, count int) bool {
	if start+count > len(s) {
		return false
	}
	for i := range count {
		if !isHex(s[start+i]) {
			return false
		}
	}
	return true
}

// matchDateTime matches YYYY-MM-DD[T ]HH:MM:SS[.frac][Z|±HH:MM] and slash variant.
func matchDateTime(s string, i int) int {
	if i+19 > len(s) || !hasDigits(s, i, 4) {
		return i
	}
	sep := s[i+4]
	if sep != '-' && sep != '/' {
		return i
	}
	if !hasDigits(s, i+5, 2) || s[i+7] != sep || !hasDigits(s, i+8, 2) {
		return i
	}
	tSep := s[i+10]
	if tSep != 'T' && tSep != 't' && tSep != ' ' {
		return i
	}
	if !hasDigits(s, i+11, 2) || s[i+13] != ':' || !hasDigits(s, i+14, 2) || s[i+16] != ':' || !hasDigits(s, i+17, 2) {
		return i
	}
	end := i + 19

	if end < len(s) && s[end] == '.' && end+1 < len(s) && isDigit(s[end+1]) {
		end++
		for end < len(s) && isDigit(s[end]) {
			end++
		}
	}

	if end < len(s) {
		switch s[end] {
		case 'Z', 'z':
			end++
		case '+', '-':
			if hasDigits(s, end+1, 2) {
				if end+5 < len(s) && s[end+3] == ':' && hasDigits(s, end+4, 2) {
					end += 6
				} else if hasDigits(s, end+3, 2) {
					end += 5
				}
			}
		}
	}

	if !isTokenEndBoundary(s, end) {
		return i
	}
	return end
}

// matchUUID matches 8-4-4-4-12 hexadecimal UUID strings.
func matchUUID(s string, i int) int {
	if i+36 > len(s) {
		return i
	}
	if s[i+8] != '-' || s[i+13] != '-' || s[i+18] != '-' || s[i+23] != '-' {
		return i
	}
	if !hasHex(s, i, 8) || !hasHex(s, i+9, 4) || !hasHex(s, i+14, 4) || !hasHex(s, i+19, 4) || !hasHex(s, i+24, 12) {
		return i
	}
	end := i + 36
	if !isTokenEndBoundary(s, end) {
		return i
	}
	return end
}

// matchIPv4 matches d.d.d.d where each octet is 1-3 decimal digits in [0, 255].
func matchIPv4(s string, i int) int {
	pos := i
	for octet := range 4 {
		if octet > 0 {
			if pos >= len(s) || s[pos] != '.' {
				return i
			}
			pos++
		}
		start := pos
		val := 0
		for pos < len(s) && isDigit(s[pos]) && pos-start < 3 {
			val = val*10 + int(s[pos]-'0')
			pos++
		}
		if pos == start || val > 255 {
			return i
		}
		// Reject a 4th consecutive digit in the same octet.
		if pos < len(s) && isDigit(s[pos]) {
			return i
		}
	}
	if !isTokenEndBoundary(s, pos) {
		return i
	}
	// Avoid matching the prefix of a 5+ segment dotted sequence like 1.2.3.4.5.
	if pos+1 < len(s) && s[pos] == '.' && isDigit(s[pos+1]) {
		return i
	}
	return pos
}

// matchHex matches 0x[0-9a-fA-F]+ or standalone [0-9a-fA-F]{8,} containing either
// both a digit and a hex letter, or length >= 12.
func matchHex(s string, i int) int {
	if i+3 <= len(s) && s[i] == '0' && (s[i+1] == 'x' || s[i+1] == 'X') && isHex(s[i+2]) {
		end := i + 2
		for end < len(s) && isHex(s[end]) {
			end++
		}
		if !isTokenEndBoundary(s, end) {
			return i
		}
		return end
	}

	if !isHex(s[i]) {
		return i
	}
	end := i
	hasDig := false
	hasLet := false
	for end < len(s) && isHex(s[end]) {
		if isDigit(s[end]) {
			hasDig = true
		} else if isHexLetter(s[end]) {
			hasLet = true
		}
		end++
	}
	length := end - i
	if length < 8 || !isTokenEndBoundary(s, end) {
		return i
	}
	if (hasDig && hasLet) || length >= 12 {
		return end
	}
	return i
}

// matchNumber matches integers, signed numbers after a delimiter, floats (incl. French decimal comma),
// and scientific notation, leaving unit suffixes (ms, MB, %, s) in the template.
func matchNumber(s string, i int) int {
	pos := i
	b := s[pos]
	if b == '+' || b == '-' {
		if (i > 0 && !isSignPrefixDelim(s[i-1])) || pos+1 >= len(s) || !isDigit(s[pos+1]) {
			return i
		}
		pos++
	} else {
		if !isTokenStartBoundary(s, i) || !isDigit(b) {
			return i
		}
	}

	for pos < len(s) && isDigit(s[pos]) {
		pos++
	}

	// Optional fractional part: '.' or French decimal ',' (avoid collapsing CSV "1,2,3").
	if pos+1 < len(s) && isDigit(s[pos+1]) {
		switch s[pos] {
		case '.':
			pos++
			for pos < len(s) && isDigit(s[pos]) {
				pos++
			}
		case ',':
			fracEnd := pos + 1
			for fracEnd < len(s) && isDigit(s[fracEnd]) {
				fracEnd++
			}
			if fracEnd >= len(s) || s[fracEnd] != ',' {
				pos = fracEnd
			}
		}
	}

	// Optional scientific exponent.
	if pos < len(s) && (s[pos] == 'e' || s[pos] == 'E') {
		expPos := pos + 1
		if expPos < len(s) && (s[expPos] == '+' || s[expPos] == '-') {
			expPos++
		}
		if expPos < len(s) && isDigit(s[expPos]) {
			expPos++
			for expPos < len(s) && isDigit(s[expPos]) {
				expPos++
			}
			pos = expPos
		}
	}

	return pos
}
