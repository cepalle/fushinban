// SPDX-License-Identifier: AGPL-3.0-or-later

package trigger

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokLParen
	tokRParen
	tokComma
	tokAnd
	tokOr
	tokNot
	tokEq
	tokNeq
	tokLt
	tokLte
	tokGt
	tokGte
	tokRegex
	tokNotRegex
	tokIdent
	tokString
	tokNumber
)

type token struct {
	kind tokenKind
	text string
	pos  int
}

const (
	maxTokens             = 512
	maxSourceBytes        = 64 * 1024
	maxStringLiteralBytes = 4096
)

func tokenize(src string) ([]token, error) {
	if len(src) > maxSourceBytes {
		return nil, fmt.Errorf("trigger condition exceeds maximum length of %d bytes", maxSourceBytes)
	}
	var tokens []token
	i := 0
	n := len(src)

	for i < n {
		if ch := src[i]; ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' || ch == '\v' || ch == '\f' {
			i++
			continue
		} else if ch >= utf8.RuneSelf {
			if r, size := utf8.DecodeRuneInString(src[i:]); unicode.IsSpace(r) {
				i += size
				continue
			}
		}
		if len(tokens) >= maxTokens {
			return nil, fmt.Errorf("trigger condition exceeds maximum token count of %d", maxTokens)
		}
		start := i
		ch := src[i]

		switch ch {
		case '(':
			tokens = append(tokens, token{kind: tokLParen, text: "(", pos: start})
			i++
		case ')':
			tokens = append(tokens, token{kind: tokRParen, text: ")", pos: start})
			i++
		case ',':
			tokens = append(tokens, token{kind: tokComma, text: ",", pos: start})
			i++
		case '&':
			if i+1 < n && src[i+1] == '&' {
				tokens = append(tokens, token{kind: tokAnd, text: "&&", pos: start})
				i += 2
			} else {
				tokens = append(tokens, token{kind: tokAnd, text: "&", pos: start})
				i++
			}
		case '|':
			if i+1 < n && src[i+1] == '|' {
				tokens = append(tokens, token{kind: tokOr, text: "||", pos: start})
				i += 2
			} else {
				tokens = append(tokens, token{kind: tokOr, text: "|", pos: start})
				i++
			}
		case '!':
			if i+1 < n && src[i+1] == '=' {
				tokens = append(tokens, token{kind: tokNeq, text: "!=", pos: start})
				i += 2
			} else if i+1 < n && src[i+1] == '~' {
				tokens = append(tokens, token{kind: tokNotRegex, text: "!~", pos: start})
				i += 2
			} else {
				tokens = append(tokens, token{kind: tokNot, text: "!", pos: start})
				i++
			}
		case '=':
			if i+1 < n && src[i+1] == '=' {
				tokens = append(tokens, token{kind: tokEq, text: "==", pos: start})
				i += 2
			} else if i+1 < n && src[i+1] == '~' {
				tokens = append(tokens, token{kind: tokRegex, text: "=~", pos: start})
				i += 2
			} else {
				return nil, fmt.Errorf("unexpected '=' at position %d (use '==' or '~')", start)
			}
		case '~':
			tokens = append(tokens, token{kind: tokRegex, text: "~", pos: start})
			i++
		case '<':
			if i+1 < n && src[i+1] == '=' {
				tokens = append(tokens, token{kind: tokLte, text: "<=", pos: start})
				i += 2
			} else {
				tokens = append(tokens, token{kind: tokLt, text: "<", pos: start})
				i++
			}
		case '>':
			if i+1 < n && src[i+1] == '=' {
				tokens = append(tokens, token{kind: tokGte, text: ">=", pos: start})
				i += 2
			} else {
				tokens = append(tokens, token{kind: tokGt, text: ">", pos: start})
				i++
			}
		case '"', '\'':
			quote := ch
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				c := src[i]
				if c == '\\' && i+1 < n {
					next := src[i+1]
					switch next {
					case '"', '\'', '\\':
						sb.WriteByte(next)
					case 'n':
						sb.WriteByte('\n')
					case 't':
						sb.WriteByte('\t')
					default:
						sb.WriteByte('\\')
						sb.WriteByte(next)
					}
					i += 2
					if sb.Len() > maxStringLiteralBytes {
						return nil, fmt.Errorf("string literal starting at position %d exceeds maximum length of %d bytes", start, maxStringLiteralBytes)
					}
					continue
				}
				if c == quote {
					closed = true
					i++
					break
				}
				sb.WriteByte(c)
				if sb.Len() > maxStringLiteralBytes {
					return nil, fmt.Errorf("string literal starting at position %d exceeds maximum length of %d bytes", start, maxStringLiteralBytes)
				}
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated string literal starting at position %d", start)
			}
			tokens = append(tokens, token{kind: tokString, text: sb.String(), pos: start})
		default:
			if isDigit(ch) || (ch == '-' && i+1 < n && isDigit(src[i+1])) {
				if ch == '-' {
					i++
				}
				hasDot := false
				for i < n && (isDigit(src[i]) || (src[i] == '.' && !hasDot)) {
					if src[i] == '.' {
						hasDot = true
					}
					i++
				}
				if i < n && (src[i] == 'e' || src[i] == 'E') {
					expStart := i
					j := i + 1
					if j < n && (src[j] == '+' || src[j] == '-') {
						j++
					}
					if j >= n || !isDigit(src[j]) {
						return nil, fmt.Errorf("malformed scientific notation exponent at position %d", expStart)
					}
					for j < n && isDigit(src[j]) {
						j++
					}
					i = j
				}
				tokens = append(tokens, token{kind: tokNumber, text: src[start:i], pos: start})
			} else if isIdentStart(ch) {
				for i < n && isIdentPart(src[i]) {
					i++
				}
				tokens = append(tokens, token{kind: tokIdent, text: src[start:i], pos: start})
			} else {
				return nil, fmt.Errorf("unexpected character %q at position %d", ch, start)
			}
		}
	}

	tokens = append(tokens, token{kind: tokEOF, pos: n})
	return tokens, nil
}

func isDigit(ch byte) bool {
	return ch >= '0' && ch <= '9'
}

func isIdentStart(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_'
}

func isIdentPart(ch byte) bool {
	return isIdentStart(ch) || isDigit(ch) || ch == '-' || ch == '.'
}
