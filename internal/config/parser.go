// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/textenc"
)

// Directive holds a single key-value entry with source location metadata.
type Directive struct {
	Key   string
	Value string
	File  string
	Line  int
}

// RawBlock represents an uncompiled "define <type> { ... }" object block.
type RawBlock struct {
	Type               string
	File               string
	Line               int
	Directives         map[string]Directive
	Ordered            []Directive
	InheritedTemplates map[string]bool

	// attached marks a service that is a template itself and that belongs to host templates, as
	// services of Shinken packs do: its host_name names templates only.
	attached bool
	// index is the rank of the block in the configuration.
	index int
	// addsContacts and addsContactGroups tell that these lists still begin with "+" once the
	// templates are merged, and refusesContacts that one of them is "null".
	addsContacts, addsContactGroups, refusesContacts bool
}

// RawConfig stores parsed blocks and top-level macros/settings.
type RawConfig struct {
	Blocks         []*RawBlock
	UserMacros     map[string]string
	GlobalSettings map[string]string
	IntervalLength int // what the files set, or 0
	Source         string
	Files          []string

	// MainFile is where the main file is, "" without any.
	MainFile string
	// UseMainFiles has the files that the main file names read and written, as Nagios does.
	UseMainFiles bool

	assumed assumedInterval
}

// Sites with 250,000 services often have one definition for each, or one file for each host, written
// by another tool. These limits follow the memory of the machine: the figures are for 1 GiB.
var (
	maxConfigFileBytes = scaledOnce(256 << 20) // per config file
	maxConfigFiles     = scaledOnce(200_000)   // per directory
	maxConfigBlocks    = scaledOnce(2_000_000) // "define" blocks per config
	maxRelationEdges   = scaledOnce(200_000)   // dependencies or escalations per config
)

func scaledOnce(limit int) func() int {
	return sync.OnceValue(func() int { return memlimit.Scale(limit) })
}

const (
	maxInternLen     = 128  // intern short repeated config tokens; clone longer values
	maxInternEntries = 8192 // cap per-worker interner table size
)

// commonConfigTokens holds immutable, process-wide interned strings for frequent
// Nagios/Shinken block types, directive keys, and common values so parallel file loads
// share a single backing string with zero lock contention.
var commonConfigTokens = func() map[string]string {
	toks := []string{
		"host", "service", "command", "contact", "contactgroup", "hostgroup",
		"servicegroup", "timeperiod", "realm", "hostdependency", "servicedependency",
		"hostescalation", "serviceescalation", "escalation", "hostextinfo", "serviceextinfo",
		"host_name", "service_description", "use", "name", "register", "alias", "address",
		"display_name", "parents", "hostgroups", "hostgroup_name", "servicegroups",
		"servicegroup_name", "check_command", "check_period", "check_interval",
		"normal_check_interval", "retry_interval", "retry_check_interval", "max_check_attempts",
		"active_checks_enabled", "passive_checks_enabled", "notifications_enabled",
		"notification_interval", "notification_period", "notification_options",
		"first_notification_delay", "contacts", "contact_groups", "contactgroups",
		"flap_detection_enabled", "flap_detection_options", "stalking_options",
		"business_impact", "realm", "event_handler", "event_handler_enabled",
		"process_perf_data", "retain_status_information", "retain_nonstatus_information",
		"command_name", "command_line", "timeperiod_name", "contact_name", "members",
		"0", "1", "2", "3", "5", "10", "15", "30", "60", "24x7", "All",
		"generic-host", "generic-service", "d,u,r", "w,u,c,r", "w,c,u,r",
	}
	m := make(map[string]string, len(toks))
	for _, t := range toks {
		m[t] = t
	}
	return m
}()

// stringInterner deduplicates short repeated tokens (directive keys, template names,
// period names, common values) and detaches all returned strings from raw .cfg file
// buffers so large file contents become immediately eligible for GC after parse.
// Each parser worker owns one interner reused across files (zero lock contention).
type stringInterner struct {
	pool map[string]string
}

func newStringInterner() *stringInterner {
	return &stringInterner{
		pool: make(map[string]string, 64),
	}
}

func (si *stringInterner) intern(s string) string {
	if s == "" {
		return ""
	}
	if len(s) > maxInternLen {
		return strings.Clone(s)
	}
	if v, ok := commonConfigTokens[s]; ok {
		return v
	}
	if v, ok := si.pool[s]; ok {
		return v
	}
	cloned := strings.Clone(s)
	if len(si.pool) < maxInternEntries {
		si.pool[cloned] = cloned
	}
	return cloned
}

// ParseBytes decodes arbitrary byte encodings (UTF-8, UTF-16 BOM, Windows-1252)
// and parses Nagios/Shinken object configuration blocks.
func ParseBytes(filename string, data []byte) (*RawConfig, error) {
	if len(data) > maxConfigFileBytes() {
		return nil, fmt.Errorf("config file %s exceeds maximum size of %d bytes", filename, maxConfigFileBytes())
	}
	return ParseText(filename, textenc.DecodeBytes(data))
}

// ParseText parses Nagios/Shinken object configuration text (used by the API validator sandbox).
func ParseText(filename, content string) (*RawConfig, error) {
	if len(content) > maxConfigFileBytes() {
		return nil, fmt.Errorf("config file %s exceeds maximum size of %d bytes", filename, maxConfigFileBytes())
	}
	rc := &RawConfig{
		UserMacros:     make(map[string]string),
		GlobalSettings: make(map[string]string),
		Source:         filename,
		Files:          []string{filename},
	}
	if err := parseContent(filename, content, rc, func(k, v string) {
		recordGlobalSetting(rc, k, v)
	}); err != nil {
		return nil, err
	}
	return rc, nil
}

// ParseFiles parses a virtual set of named .cfg files in deterministic sorted order.
func ParseFiles(files map[string]string) (*RawConfig, error) {
	rc := &RawConfig{
		UserMacros:     make(map[string]string),
		GlobalSettings: make(map[string]string),
		Source:         "inline-bundle",
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	intern := newStringInterner()
	for _, name := range names {
		rc.Files = append(rc.Files, name)
		if err := parseContentWithInterner(name, files[name], rc, intern, func(k, v string) {
			recordGlobalSetting(rc, k, v)
		}); err != nil {
			return nil, err
		}
	}
	return rc, nil
}

func recordGlobalSetting(rc *RawConfig, k, v string) {
	lk := strings.ToLower(strings.TrimSpace(k))
	val := strings.TrimSpace(v)
	if lk == "" {
		return
	}
	if rc.GlobalSettings == nil {
		rc.GlobalSettings = make(map[string]string)
	}
	rc.GlobalSettings[lk] = val
	if lk == "interval_length" {
		if n, err := parsePositiveInt(val); err == nil && n > 0 {
			rc.IntervalLength = n
		}
	}
}

func parsePositiveInt(s string) (int, error) {
	trimmed := strings.TrimSpace(s)
	n, err := strconv.Atoi(trimmed)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid positive int %q", s)
	}
	return n, nil
}

func parseContent(file, content string, rc *RawConfig, onGlobal func(k, v string)) error {
	return parseContentWithInterner(file, content, rc, newStringInterner(), onGlobal)
}

func parseContentWithInterner(file, content string, rc *RawConfig, intern *stringInterner, onGlobal func(k, v string)) error {
	content = textenc.SanitizeUTF8(content)
	if strings.ContainsRune(content, '\r') {
		content = strings.ReplaceAll(content, "\r\n", "\n")
		content = strings.ReplaceAll(content, "\r", "\n")
	}
	return parseContentDecoded(file, content, rc, intern, onGlobal)
}

func appendRawBlock(rc *RawConfig, cur *RawBlock) error {
	if len(rc.Blocks) >= maxConfigBlocks() {
		return fmt.Errorf("%s:%d: config exceeds maximum block count of %d", cur.File, cur.Line, maxConfigBlocks())
	}
	rc.Blocks = append(rc.Blocks, cur)
	return nil
}

func parseContentDecoded(file, content string, rc *RawConfig, intern *stringInterner, onGlobal func(k, v string)) error {
	if intern == nil {
		intern = newStringInterner()
	}
	var cur *RawBlock
	var pendingDefineType string
	var pendingDefineLine int

	rest := content
	nextLineNo := 1
	for rest != "" {
		rawLine, afterNL, found := strings.Cut(rest, "\n")
		rest = afterNL
		lineNo := nextLineNo
		nextLineNo++

		// Join classic Nagios/Shinken backslash line continuations while preserving line numbers.
		combined := rawLine
		for found {
			trimmedRight := strings.TrimRight(combined, " \t")
			if !strings.HasSuffix(trimmedRight, `\`) {
				break
			}
			trailing := 0
			for j := len(trimmedRight) - 1; j >= 0 && trimmedRight[j] == '\\'; j-- {
				trailing++
			}
			if trailing%2 == 0 {
				break
			}
			var cont string
			cont, rest, found = strings.Cut(rest, "\n")
			nextLineNo++
			combined = trimmedRight[:len(trimmedRight)-1] + strings.TrimLeft(cont, " \t")
		}

		line := stripComment(combined)
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if cur == nil && pendingDefineType != "" {
			if strings.HasPrefix(line, "{") {
				cur = &RawBlock{
					Type:       pendingDefineType,
					File:       file,
					Line:       pendingDefineLine,
					Directives: make(map[string]Directive, 8),
				}
				pendingDefineType = ""
				after := strings.TrimSpace(line[1:])
				if after == "}" {
					if err := appendRawBlock(rc, cur); err != nil {
						return err
					}
					cur = nil
				} else if after != "" {
					var closing bool
					after, closing = splitClosingBrace(after)
					if after != "" {
						if err := parseBlockLine(cur, after, file, lineNo, intern); err != nil {
							return err
						}
					}
					if closing {
						if err := appendRawBlock(rc, cur); err != nil {
							return err
						}
						cur = nil
					}
				}
				continue
			}
			return fmt.Errorf("%s:%d: expected '{' after define %q", file, pendingDefineLine, pendingDefineType)
		}

		if cur == nil {
			if len(line) >= 7 && strings.EqualFold(line[:6], "define") && (line[6] == ' ' || line[6] == '\t') {
				rest := strings.TrimSpace(line[len("define"):])
				kind, body, ok := strings.Cut(rest, "{")
				if !ok {
					// Support "define host\n{" across two lines.
					blockType := intern.intern(strings.ToLower(strings.TrimSpace(rest)))
					if blockType == "" {
						return fmt.Errorf("%s:%d: missing object type in define block", file, lineNo)
					}
					pendingDefineType = blockType
					pendingDefineLine = lineNo
					continue
				}
				blockType := intern.intern(strings.ToLower(strings.TrimSpace(kind)))
				if blockType == "" {
					return fmt.Errorf("%s:%d: missing object type in define block", file, lineNo)
				}
				cur = &RawBlock{
					Type:       blockType,
					File:       file,
					Line:       lineNo,
					Directives: make(map[string]Directive),
				}
				after := strings.TrimSpace(body)
				if after == "}" {
					if err := appendRawBlock(rc, cur); err != nil {
						return err
					}
					cur = nil
				} else if after != "" {
					var closing bool
					after, closing = splitClosingBrace(after)
					if after != "" {
						if err := parseBlockLine(cur, after, file, lineNo, intern); err != nil {
							return err
						}
					}
					if closing {
						if err := appendRawBlock(rc, cur); err != nil {
							return err
						}
						cur = nil
					}
				}
				continue
			}

			// Global key=value directive (e.g., cfg_file=..., $USER1$=..., interval_length=60).
			if eq := strings.IndexByte(line, '='); eq > 0 {
				k := intern.intern(strings.TrimSpace(line[:eq]))
				v := intern.intern(strings.TrimSpace(line[eq+1:]))
				if strings.HasPrefix(k, "$") && strings.HasSuffix(k, "$") {
					rc.UserMacros[intern.intern(strings.ToUpper(k))] = v
				} else if onGlobal != nil {
					onGlobal(k, v)
				} else {
					recordGlobalSetting(rc, k, v)
				}
				continue
			}

			return fmt.Errorf("%s:%d: unexpected line outside define block: %q", file, lineNo, line)
		}

		if line == "}" {
			if err := appendRawBlock(rc, cur); err != nil {
				return err
			}
			cur = nil
			continue
		}

		// Inside a multi-line define block, only close on a standalone "}" line so
		// directive values ending with "}" (JSON, shell vars, quoted strings) stay intact.
		if err := parseBlockLine(cur, line, file, lineNo, intern); err != nil {
			return err
		}
	}

	if pendingDefineType != "" {
		return fmt.Errorf("%s:%d: expected '{' after define %q", file, pendingDefineLine, pendingDefineType)
	}
	if cur != nil {
		return fmt.Errorf("%s:%d: unclosed define %s block", cur.File, cur.Line, cur.Type)
	}
	return nil
}

// splitClosingBrace detects an unmatched trailing "}" outside single/double quotes
// and balanced braces (e.g. closing a single-line "define host { host_name h1 }" block)
// without stripping "}" that belongs to a directive value such as JSON or "${VAR}".
func splitClosingBrace(s string) (string, bool) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return "", false
	}
	if trimmed == "}" {
		return "", true
	}
	if trimmed[len(trimmed)-1] != '}' {
		return trimmed, false
	}
	inSingle := false
	inDouble := false
	escaped := false
	depth := 0
	lastIdx := len(trimmed) - 1
	for i := range lastIdx {
		ch := trimmed[i]
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' && !inSingle {
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if inSingle || inDouble {
			continue
		}
		switch ch {
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
			}
		}
	}
	if inSingle || inDouble || escaped || depth > 0 {
		return trimmed, false
	}
	return strings.TrimSpace(trimmed[:lastIdx]), true
}

func parseBlockLine(block *RawBlock, line, file string, lineNo int, intern *stringInterner) error {
	if block.Type == "timeperiod" {
		if k, v, ok := splitTimePeriodDirective(line); ok {
			lk := intern.intern(strings.ToLower(k))
			val := intern.intern(v)
			d := Directive{Key: lk, Value: val, File: file, Line: lineNo}
			setTimePeriodDirective(block, d)
			return nil
		}
	}
	sep := strings.IndexAny(line, " \t")
	if sep < 0 {
		// A directive may be left without a value, which cancels an inherited one. checkDirectives
		// tells about those that are not custom variables.
		sep = len(line)
	}
	key := strings.TrimSpace(line[:sep])
	val := strings.TrimSpace(line[sep:])
	if strings.HasPrefix(key, "_") {
		key = strings.ToUpper(key)
	} else {
		key = strings.ToLower(key)
	}
	key = intern.intern(key)
	val = intern.intern(val)
	d := Directive{Key: key, Value: val, File: file, Line: lineNo}
	if block.Type == "timeperiod" {
		setTimePeriodDirective(block, d)
		return nil
	}
	if key == serviceOverrides {
		d = appendOverride(block.Directives[key], d)
	}
	block.Directives[key] = d
	return nil
}

func setTimePeriodDirective(block *RawBlock, d Directive) {
	block.Ordered = append(block.Ordered, d)
	if d.Key == "exclude" {
		newVal := strings.TrimSpace(d.Value)
		if existing, ok := block.Directives["exclude"]; ok &&
			strings.TrimSpace(existing.Value) != "" &&
			!strings.EqualFold(strings.TrimSpace(existing.Value), "null") &&
			!strings.EqualFold(newVal, "null") {
			exVal := strings.TrimSpace(existing.Value)
			keepPlus := strings.HasPrefix(exVal, "+")
			if keepPlus {
				exVal = strings.TrimSpace(exVal[1:])
			}
			addVal := strings.TrimPrefix(newVal, "+")
			combined := mergeUniqueLists(splitList(exVal), splitList(addVal))
			joined := strings.Join(combined, ",")
			if keepPlus && joined != "" {
				joined = "+" + joined
			}
			block.Directives["exclude"] = Directive{Key: "exclude", Value: joined, File: d.File, Line: d.Line}
			return
		}
	}
	block.Directives[d.Key] = d
}

// splitTimePeriodDirective splits Nagios/Shinken timeperiod lines including multi-word
// calendar date exceptions such as "january 1 00:00-24:00", "monday 1 september 00:00-24:00",
// and empty-range exceptions such as "january 1" or "2026-12-25".
func splitTimePeriodDirective(line string) (string, string, bool) {
	sep := strings.IndexAny(line, " \t")
	if sep < 0 {
		// Accept standalone exact-date empty-range exception like "2026-12-25".
		trimmed := strings.TrimSpace(line)
		if _, ok := parseEmptyRangeDateException(trimmed); ok {
			return strings.ToLower(trimmed), "", true
		}
		return "", "", false
	}
	first := strings.ToLower(strings.TrimSpace(line[:sep]))
	switch first {
	case "timeperiod_name", "alias", "use", "name", "register", "exclude",
		"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday":
		// Note: "monday 1 september 00:00-24:00" starts with a weekday too; detect when
		// the rest starts with an ordinal integer instead of HH:MM.
		rest := strings.TrimSpace(line[sep+1:])
		if first == "timeperiod_name" || first == "alias" || first == "use" || first == "name" || first == "register" || first == "exclude" {
			return first, rest, true
		}
		if restFields := strings.Fields(rest); len(restFields) > 0 && strings.Contains(restFields[0], ":") {
			return first, rest, true
		}
	}
	fields := strings.Fields(line)
	if len(fields) < 1 {
		return "", "", false
	}
	// Locate the first token that looks like a time range (contains ':' and '-').
	rangeIdx := -1
	for i := 1; i < len(fields); i++ {
		if strings.Contains(fields[i], ":") && strings.Contains(fields[i], "-") {
			rangeIdx = i
			break
		}
	}
	if rangeIdx <= 0 {
		key := strings.ToLower(strings.Join(fields, " "))
		if _, ok := parseEmptyRangeDateException(key); ok {
			return key, "", true
		}
		return "", "", false
	}
	return strings.ToLower(strings.Join(fields[:rangeIdx], " ")), strings.Join(fields[rangeIdx:], " "), true
}

// stripComment strips '#' full-line comments and unescaped ';' inline comments,
// handling backslash runs before ';' (e.g. '\\;' is a literal backslash followed
// by a comment, while '\;' is a literal semicolon).
func stripComment(line string) string {
	trimmed := strings.TrimLeft(line, " \t")
	if len(trimmed) == 0 || trimmed[0] == '#' || trimmed[0] == ';' {
		return ""
	}
	var b strings.Builder
	wrote := false
	for i := 0; i < len(line); i++ {
		if line[i] == '\\' {
			bsStart := i
			for i < len(line) && line[i] == '\\' {
				i++
			}
			if i < len(line) && line[i] == ';' {
				bsCount := i - bsStart
				if !wrote {
					b.WriteString(line[:bsStart])
					wrote = true
				}
				for range bsCount / 2 {
					b.WriteByte('\\')
				}
				if bsCount%2 == 0 {
					return b.String()
				}
				b.WriteByte(';')
				continue
			}
			if wrote {
				b.WriteString(line[bsStart:i])
			}
			i--
			continue
		}
		if line[i] == ';' {
			if wrote {
				return b.String()
			}
			return line[:i]
		}
		if wrote {
			b.WriteByte(line[i])
		}
	}
	if wrote {
		return b.String()
	}
	return line
}
