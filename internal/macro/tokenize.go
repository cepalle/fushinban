// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import "errors"

// SplitCommandLine tokenizes a command line respecting single/double quotes and
// POSIX backslash escapes while preserving Windows drive/UNC backslashes
// (e.g., C:\plugins\check_disk.exe, "C:\Program Files\check.exe", drive=C:\),
// avoiding shell invocation completely. Scans UTF-8 bytes directly (zero []rune copy).
func SplitCommandLine(cmd string) ([]string, error) {
	n := len(cmd)
	args := make([]string, 0, 8)
	var stackBuf [128]byte
	cur := stackBuf[:0]
	inSingle := false
	inDouble := false
	hasToken := false
	tokStart := -1
	dirty := false

	materialize := func(end int) {
		if !dirty && tokStart >= 0 {
			cur = append(cur[:0], cmd[tokStart:end]...)
			dirty = true
		}
	}

	for i := 0; i < n; i++ {
		b := cmd[i]
		if inSingle {
			if b == '\'' {
				inSingle = false
			} else {
				cur = append(cur, b)
			}
			hasToken = true
			continue
		}
		if inDouble {
			if b == '\\' && i+1 < n {
				next := cmd[i+1]
				if next == '"' {
					isWinTrailingSlash := looksLikeWindowsPathBytes(cur) &&
						(i+2 >= n || cmd[i+2] == ' ' || cmd[i+2] == '\t' || cmd[i+2] == '\r' || cmd[i+2] == '\n')
					if isWinTrailingSlash {
						cur = append(cur, b)
						hasToken = true
						continue
					}
					cur = append(cur, '"')
					i++
					hasToken = true
					continue
				}
				if next == '\\' && i+2 < n && cmd[i+2] == '"' {
					cur = append(cur, '\\')
					i++
					hasToken = true
					continue
				}
			}
			if b == '"' {
				inDouble = false
			} else {
				cur = append(cur, b)
			}
			hasToken = true
			continue
		}

		if b == '\\' && i+1 < n {
			next := cmd[i+1]
			if next == '\'' || next == '"' {
				materialize(i)
				cur = append(cur, next)
				i++
				hasToken = true
				continue
			}
			if next == '\\' {
				isWin := (!dirty && tokStart >= 0 && looksLikeWindowsPathBytes([]byte(cmd[tokStart:i]))) ||
					(dirty && looksLikeWindowsPathBytes(cur))
				if !isWin && (i+2 >= n || cmd[i+2] == ' ' || cmd[i+2] == '\t' || cmd[i+2] == '\r' || cmd[i+2] == '\n' || cmd[i+2] == '\\') {
					materialize(i)
					cur = append(cur, '\\')
					i++
					hasToken = true
					continue
				}
			}
			if next == ' ' || next == '\t' {
				isWin := (!dirty && tokStart >= 0 && looksLikeWindowsPathBytes([]byte(cmd[tokStart:i]))) ||
					(dirty && looksLikeWindowsPathBytes(cur))
				if !isWin {
					materialize(i)
					cur = append(cur, next)
					i++
					hasToken = true
					continue
				}
			}
		}
		if b == '\'' {
			materialize(i)
			inSingle = true
			hasToken = true
			continue
		}
		if b == '"' {
			materialize(i)
			inDouble = true
			hasToken = true
			continue
		}
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			if hasToken {
				if !dirty && tokStart >= 0 {
					args = append(args, cmd[tokStart:i])
				} else {
					args = append(args, string(cur))
				}
				cur = cur[:0]
				hasToken = false
				tokStart = -1
				dirty = false
			}
			continue
		}
		if !hasToken {
			tokStart = i
			hasToken = true
			dirty = false
		} else if dirty {
			cur = append(cur, b)
		}
	}

	if inSingle || inDouble {
		return nil, errors.New("unterminated quote in command line")
	}
	if hasToken {
		if !dirty && tokStart >= 0 {
			args = append(args, cmd[tokStart:n])
		} else {
			args = append(args, string(cur))
		}
	}
	return args, nil
}

// looksLikeWindowsPathBytes reports whether a partially-built command-line token
// represents a Windows drive path (C:, drive=C:, C:\Dir) or UNC share (\\host\share).
func looksLikeWindowsPathBytes(tok []byte) bool {
	if len(tok) >= 2 && tok[0] == '\\' && tok[1] == '\\' {
		return true
	}
	for i := 0; i+1 < len(tok); i++ {
		if tok[i+1] == ':' && ((tok[i] >= 'A' && tok[i] <= 'Z') || (tok[i] >= 'a' && tok[i] <= 'z')) {
			if i == 0 || tok[i-1] == '=' || tok[i-1] == ':' {
				if i+2 == len(tok) || tok[i+2] == '\\' {
					return true
				}
			}
		}
	}
	return false
}
