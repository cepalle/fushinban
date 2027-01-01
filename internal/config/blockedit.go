// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"sort"
	"strings"
)

// BlockKey identifies a single `define <type> { ... }` block inside a .cfg file.
type BlockKey struct {
	Type        string `json:"type"`
	Name        string `json:"name,omitempty"`         // host_name, contact_name, hostgroup_name, template `name`, etc.
	HostName    string `json:"host_name,omitempty"`    // for services
	ServiceDesc string `json:"service_desc,omitempty"` // for services
}

type blockSpan struct {
	objType    string
	startLine  int // 0-based inclusive
	endLine    int // 0-based inclusive
	directives map[string]string
	dirLines   map[string]int
}

func scanBlockSpans(lines []string) []blockSpan {
	var spans []blockSpan
	inBlock := false
	var cur blockSpan

	for i, raw := range lines {
		trimmed := strings.TrimSpace(stripInlineComment(raw))
		if !inBlock {
			if strings.HasPrefix(trimmed, "define ") {
				rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "define "))
				if idx := strings.IndexByte(rest, '{'); idx >= 0 {
					objType := strings.ToLower(strings.TrimSpace(rest[:idx]))
					if objType != "" {
						inBlock = true
						cur = blockSpan{
							objType:    objType,
							startLine:  i,
							directives: make(map[string]string),
							dirLines:   make(map[string]int),
						}
						if strings.Contains(rest[idx+1:], "}") {
							cur.endLine = i
							spans = append(spans, cur)
							inBlock = false
						}
					}
				}
			}
			continue
		}
		if trimmed == "}" || strings.HasPrefix(trimmed, "}") {
			cur.endLine = i
			spans = append(spans, cur)
			inBlock = false
			continue
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		k, v := splitDirectiveKV(trimmed)
		if k != "" {
			lk := strings.ToLower(k)
			cur.directives[lk] = v
			cur.dirLines[lk] = i
		}
	}
	return spans
}

func stripInlineComment(line string) string {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
		return ""
	}
	if idx := strings.IndexByte(line, ';'); idx >= 0 {
		return line[:idx]
	}
	return line
}

func splitDirectiveKV(trimmed string) (string, string) {
	i := strings.IndexAny(trimmed, " \t")
	if i < 0 {
		return trimmed, ""
	}
	return trimmed[:i], strings.TrimSpace(trimmed[i+1:])
}

func (b blockSpan) matches(key BlockKey) bool {
	if !strings.EqualFold(b.objType, strings.TrimSpace(key.Type)) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(key.Type)) {
	case "host":
		if key.Name == "" {
			return false
		}
		return strings.EqualFold(b.directives["host_name"], key.Name) ||
			strings.EqualFold(b.directives["name"], key.Name)
	case "service":
		if key.HostName != "" && key.ServiceDesc != "" {
			return strings.EqualFold(b.directives["host_name"], key.HostName) &&
				strings.EqualFold(b.directives["service_description"], key.ServiceDesc)
		}
		if key.Name != "" {
			return strings.EqualFold(b.directives["name"], key.Name)
		}
		return false
	case "hostgroup":
		return key.Name != "" && (strings.EqualFold(b.directives["hostgroup_name"], key.Name) || strings.EqualFold(b.directives["name"], key.Name))
	case "servicegroup":
		return key.Name != "" && (strings.EqualFold(b.directives["servicegroup_name"], key.Name) || strings.EqualFold(b.directives["name"], key.Name))
	case "contact":
		return key.Name != "" && (strings.EqualFold(b.directives["contact_name"], key.Name) || strings.EqualFold(b.directives["name"], key.Name))
	case "contactgroup":
		return key.Name != "" && (strings.EqualFold(b.directives["contactgroup_name"], key.Name) || strings.EqualFold(b.directives["name"], key.Name))
	case "command":
		return key.Name != "" && (strings.EqualFold(b.directives["command_name"], key.Name) || strings.EqualFold(b.directives["name"], key.Name))
	case "timeperiod":
		return key.Name != "" && (strings.EqualFold(b.directives["timeperiod_name"], key.Name) || strings.EqualFold(b.directives["name"], key.Name))
	case typeSource:
		return key.Name != "" && (strings.EqualFold(b.directives["source_name"], key.Name) || strings.EqualFold(b.directives["name"], key.Name))
	default:
		if key.Name == "" {
			return false
		}
		return strings.EqualFold(b.directives["name"], key.Name) ||
			strings.EqualFold(b.directives[strings.ToLower(key.Type)+"_name"], key.Name)
	}
}

func formatDirectiveLine(indent, key, val string) string {
	pad := 24 - len(key)
	if pad < 2 {
		pad = 2
	}
	return indent + key + strings.Repeat(" ", pad) + val
}

// UpsertBlock surgically updates an existing `define <type> { ... }` block or
// appends a new block if absent, preserving all comments, blank lines, and
// formatting of every surrounding line in the .cfg file.
func UpsertBlock(content string, key BlockKey, directives map[string]string, removeKeys []string) (string, bool, error) {
	objType := strings.ToLower(strings.TrimSpace(key.Type))
	if objType == "" {
		return "", false, fmt.Errorf("object type is required")
	}
	cleanDirs := make(map[string]string, len(directives))
	for k, v := range directives {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "" || strings.ContainsAny(k, " \t\r\n{}") {
			return "", false, fmt.Errorf("invalid directive key %q", k)
		}
		if strings.ContainsAny(v, "\r\n") {
			return "", false, fmt.Errorf("directive %q value must be single-line", k)
		}
		if v == "" {
			continue
		}
		cleanDirs[k] = v
	}
	removeSet := make(map[string]bool, len(removeKeys))
	for _, rk := range removeKeys {
		rk = strings.ToLower(strings.TrimSpace(rk))
		if rk != "" {
			removeSet[rk] = true
		}
	}

	norm := strings.ReplaceAll(content, "\r\n", "\n")
	var lines []string
	if norm != "" {
		lines = strings.Split(norm, "\n")
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
	}
	spans := scanBlockSpans(lines)

	for _, sp := range spans {
		if !sp.matches(key) {
			continue
		}
		// Detect existing indentation inside the block.
		indent := "    "
		for ln := sp.startLine + 1; ln < sp.endLine; ln++ {
			trimmed := strings.TrimSpace(lines[ln])
			if trimmed != "" && !strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, ";") {
				ws := len(lines[ln]) - len(strings.TrimLeft(lines[ln], " \t"))
				if ws > 0 {
					indent = lines[ln][:ws]
				}
				break
			}
		}

		// Map lowercase -> desired (original key, value).
		pending := make(map[string][2]string, len(cleanDirs))
		for k, v := range cleanDirs {
			pending[strings.ToLower(k)] = [2]string{k, v}
		}

		var out []string
		out = append(out, lines[:sp.startLine+1]...)
		for ln := sp.startLine + 1; ln < sp.endLine; ln++ {
			rawLine := lines[ln]
			trimmed := strings.TrimSpace(stripInlineComment(rawLine))
			if trimmed == "" {
				out = append(out, rawLine)
				continue
			}
			k, _ := splitDirectiveKV(trimmed)
			lk := strings.ToLower(k)
			if removeSet[lk] {
				delete(pending, lk)
				continue
			}
			if kv, ok := pending[lk]; ok {
				// Preserve inline `; comment` suffix if present on the edited line.
				suffix := ""
				if idx := strings.IndexByte(rawLine, ';'); idx >= 0 {
					suffix = " " + strings.TrimSpace(rawLine[idx:])
				}
				out = append(out, formatDirectiveLine(indent, kv[0], kv[1])+suffix)
				delete(pending, lk)
				continue
			}
			out = append(out, rawLine)
		}
		// Append any newly added directives in deterministic order before `}`.
		if len(pending) > 0 {
			addKeys := make([]string, 0, len(pending))
			for lk := range pending {
				addKeys = append(addKeys, lk)
			}
			sort.Strings(addKeys)
			for _, lk := range addKeys {
				kv := pending[lk]
				out = append(out, formatDirectiveLine(indent, kv[0], kv[1]))
			}
		}
		out = append(out, lines[sp.endLine:]...)
		return strings.Join(out, "\n") + "\n", true, nil
	}

	// Not found -> append a new cleanly formatted block.
	newBlock := RenderNewBlock(objType, cleanDirs)
	if len(lines) == 0 {
		return newBlock, false, nil
	}
	res := strings.Join(lines, "\n")
	if !strings.HasSuffix(res, "\n\n") {
		res += "\n\n"
	}
	return res + newBlock, false, nil
}

// DeleteBlock removes the matching `define <type> { ... }` block while preserving
// all surrounding blocks, comments, and blank lines.
func DeleteBlock(content string, key BlockKey) (string, bool, error) {
	if strings.TrimSpace(key.Type) == "" {
		return "", false, fmt.Errorf("object type is required")
	}
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	if norm == "" {
		return "", false, nil
	}
	lines := strings.Split(norm, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	spans := scanBlockSpans(lines)
	for _, sp := range spans {
		if !sp.matches(key) {
			continue
		}
		end := sp.endLine + 1
		// Trim one trailing blank line if we deleted a block separated by blank lines.
		if end < len(lines) && strings.TrimSpace(lines[end]) == "" {
			end++
		}
		out := append([]string{}, lines[:sp.startLine]...)
		out = append(out, lines[end:]...)
		if len(out) == 0 {
			return "", true, nil
		}
		return strings.Join(out, "\n") + "\n", true, nil
	}
	return content, false, nil
}

// RenderNewBlock formats a new `define <type> { ... }` block with identity
// directives first, followed by remaining directives in alphabetical order.
func RenderNewBlock(objType string, directives map[string]string) string {
	priority := []string{
		"use", "name", "register",
		"host_name", "service_description", "alias", "address",
		"hostgroup_name", "servicegroup_name", "contact_name", "contactgroup_name",
		"command_name", "timeperiod_name", "source_name", "source_type",
		"check_command", "command_line",
	}
	seen := make(map[string]bool, len(directives))
	var ordered []string
	for _, pk := range priority {
		for k := range directives {
			if strings.EqualFold(k, pk) && !seen[k] {
				ordered = append(ordered, k)
				seen[k] = true
			}
		}
	}
	var rest []string
	for k := range directives {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	ordered = append(ordered, rest...)

	var sb strings.Builder
	sb.WriteString("define ")
	sb.WriteString(objType)
	sb.WriteString(" {\n")
	for _, k := range ordered {
		v := strings.TrimSpace(directives[k])
		if v == "" {
			continue
		}
		sb.WriteString(formatDirectiveLine("    ", k, v))
		sb.WriteByte('\n')
	}
	sb.WriteString("}\n")
	return sb.String()
}

// UnifiedDiff produces a concise unified line diff between before and after for preview UIs.
func UnifiedDiff(path, before, after string) string {
	a := splitLinesTrimTrailing(before)
	b := splitLinesTrimTrailing(after)
	if len(a) == len(b) {
		same := true
		for i := range a {
			if a[i] != b[i] {
				same = false
				break
			}
		}
		if same {
			return ""
		}
	}

	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "--- a/%s\n+++ b/%s\n", path, path)
	ctxStart := prefix - 2
	if ctxStart < 0 {
		ctxStart = 0
	}
	ctxEndA := len(a) - suffix + 2
	if ctxEndA > len(a) {
		ctxEndA = len(a)
	}
	ctxEndB := len(b) - suffix + 2
	if ctxEndB > len(b) {
		ctxEndB = len(b)
	}
	fmt.Fprintf(&sb, "@@ -%d,%d +%d,%d @@\n", ctxStart+1, ctxEndA-ctxStart, ctxStart+1, ctxEndB-ctxStart)
	for i := ctxStart; i < prefix; i++ {
		sb.WriteString(" " + a[i] + "\n")
	}
	for i := prefix; i < len(a)-suffix; i++ {
		sb.WriteString("-" + a[i] + "\n")
	}
	for i := prefix; i < len(b)-suffix; i++ {
		sb.WriteString("+" + b[i] + "\n")
	}
	for i := len(a) - suffix; i < ctxEndA; i++ {
		sb.WriteString(" " + a[i] + "\n")
	}
	return sb.String()
}

func splitLinesTrimTrailing(s string) []string {
	if s == "" {
		return nil
	}
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
