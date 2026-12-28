// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/textenc"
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
}

// RawConfig stores parsed blocks and top-level macros/settings.
type RawConfig struct {
	Blocks         []*RawBlock
	UserMacros     map[string]string
	GlobalSettings map[string]string
	IntervalLength int // 0 means unset (defaults to 1s); Nagios/Shinken legacy sets 60
	Source         string
	Files          []string
}

// ParseText parses Nagios/Shinken object configuration text (used by the API validator sandbox).
func ParseText(filename, content string) (*RawConfig, error) {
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
	for _, name := range names {
		rc.Files = append(rc.Files, name)
		if err := parseContent(name, files[name], rc, func(k, v string) {
			recordGlobalSetting(rc, k, v)
		}); err != nil {
			return nil, err
		}
	}
	return rc, nil
}

// LoadRawDirectory loads shinken.cfg (or legacy nagios.cfg) if present (following
// cfg_file/cfg_dir/resource_file) or recursively reads all *.cfg files inside dir
// in deterministic sorted order.
func LoadRawDirectory(dir string) (*RawConfig, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	rc := &RawConfig{
		UserMacros:     make(map[string]string),
		GlobalSettings: make(map[string]string),
		Source:         absDir,
	}
	visited := make(map[string]bool)

	for _, candidate := range []string{"shinken.cfg", "nagios.cfg"} {
		mainCfg := filepath.Join(absDir, candidate)
		if info, statErr := os.Stat(mainCfg); statErr == nil && !info.IsDir() {
			if err := loadMainFile(mainCfg, rc, visited); err != nil {
				return nil, err
			}
			return rc, nil
		}
	}

	if err := loadDirParallel(absDir, rc, visited); err != nil {
		return nil, err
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
	var n int
	_, err := fmt.Sscanf(strings.TrimSpace(s), "%d", &n)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid positive int %q", s)
	}
	return n, nil
}

func loadMainFile(path string, rc *RawConfig, visited map[string]bool) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if visited[abs] {
		return nil
	}
	visited[abs] = true

	data, err := os.ReadFile(abs)
	if err != nil {
		return fmt.Errorf("read %s: %w", abs, err)
	}
	rc.Files = append(rc.Files, abs)

	baseDir := filepath.Dir(abs)
	var includes []string
	if err := parseContent(abs, textenc.DecodeBytes(data), rc, func(k, v string) {
		recordGlobalSetting(rc, k, v)
		switch strings.ToLower(k) {
		case "cfg_file", "cfg_dir", "resource_file":
			p := v
			if !filepath.IsAbs(p) {
				p = filepath.Join(baseDir, filepath.FromSlash(p))
			}
			includes = append(includes, strings.ToLower(k)+"="+p)
		}
	}); err != nil {
		return err
	}

	type includeJob struct {
		path       string
		isResource bool
	}
	var jobs []includeJob
	addJob := func(p string, isResource bool) error {
		absP, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		if visited[absP] {
			return nil
		}
		visited[absP] = true
		jobs = append(jobs, includeJob{path: absP, isResource: isResource})
		return nil
	}
	var collectDir func(dir string) error
	collectDir = func(dir string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return fmt.Errorf("read dir %s: %w", dir, err)
		}
		for _, entry := range entries {
			full := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				if err := collectDir(full); err != nil {
					return err
				}
				continue
			}
			if strings.EqualFold(filepath.Ext(entry.Name()), ".cfg") {
				if err := addJob(full, false); err != nil {
					return err
				}
			}
		}
		return nil
	}

	for _, inc := range includes {
		halves := strings.SplitN(inc, "=", 2)
		kind, target := halves[0], halves[1]
		switch kind {
		case "resource_file":
			if err := addJob(target, true); err != nil {
				return err
			}
		case "cfg_file":
			if err := addJob(target, false); err != nil {
				return err
			}
		case "cfg_dir":
			if err := collectDir(target); err != nil {
				return err
			}
		}
	}
	paths := make([]string, len(jobs))
	resFlags := make([]bool, len(jobs))
	for i, j := range jobs {
		paths[i] = j.path
		resFlags[i] = j.isResource
	}
	return loadFilesParallel(paths, resFlags, rc)
}

func loadDirParallel(dir string, rc *RawConfig, visited map[string]bool) error {
	var paths []string
	var walk func(d string) error
	walk = func(d string) error {
		entries, err := os.ReadDir(d)
		if err != nil {
			return fmt.Errorf("read dir %s: %w", d, err)
		}
		for _, entry := range entries {
			full := filepath.Join(d, entry.Name())
			if entry.IsDir() {
				if err := walk(full); err != nil {
					return err
				}
				continue
			}
			if strings.EqualFold(filepath.Ext(entry.Name()), ".cfg") {
				absP, err := filepath.Abs(full)
				if err != nil {
					return err
				}
				if visited[absP] {
					continue
				}
				visited[absP] = true
				paths = append(paths, absP)
			}
		}
		return nil
	}
	if err := walk(dir); err != nil {
		return err
	}
	return loadFilesParallel(paths, nil, rc)
}

// loadFilesParallel reads and parses all config files across CPU cores while
// merging parsed blocks, macros, and settings in exact deterministic file order.
func loadFilesParallel(paths []string, isResource []bool, rc *RawConfig) error {
	if len(paths) == 0 {
		return nil
	}
	if len(paths) < 4 {
		for i, abs := range paths {
			data, err := os.ReadFile(abs)
			if err != nil {
				if isResource != nil && isResource[i] {
					return fmt.Errorf("read resource file %s: %w", abs, err)
				}
				return fmt.Errorf("read %s: %w", abs, err)
			}
			rc.Files = append(rc.Files, abs)
			if err := parseContentDecoded(abs, textenc.DecodeBytes(data), rc, nil); err != nil {
				return err
			}
		}
		return nil
	}

	results := make([]*RawConfig, len(paths))
	var g errgroup.Group
	limit := runtime.GOMAXPROCS(0) * 2
	if limit < 4 {
		limit = 4
	}
	g.SetLimit(limit)

	for i, abs := range paths {
		idx := i
		filePath := abs
		resFlag := isResource != nil && isResource[idx]
		g.Go(func() error {
			data, err := os.ReadFile(filePath)
			if err != nil {
				if resFlag {
					return fmt.Errorf("read resource file %s: %w", filePath, err)
				}
				return fmt.Errorf("read %s: %w", filePath, err)
			}
			sub := &RawConfig{
				UserMacros:     make(map[string]string),
				GlobalSettings: make(map[string]string),
			}
			if err := parseContentDecoded(filePath, textenc.DecodeBytes(data), sub, nil); err != nil {
				return err
			}
			results[idx] = sub
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}

	totalBlocks := len(rc.Blocks)
	for _, sub := range results {
		totalBlocks += len(sub.Blocks)
	}
	if cap(rc.Blocks) < totalBlocks {
		grown := make([]*RawBlock, len(rc.Blocks), totalBlocks)
		copy(grown, rc.Blocks)
		rc.Blocks = grown
	}
	for i, sub := range results {
		rc.Files = append(rc.Files, paths[i])
		rc.Blocks = append(rc.Blocks, sub.Blocks...)
		for k, v := range sub.UserMacros {
			rc.UserMacros[k] = v
		}
		for k, v := range sub.GlobalSettings {
			rc.GlobalSettings[k] = v
		}
		if sub.IntervalLength > 0 {
			rc.IntervalLength = sub.IntervalLength
		}
	}
	return nil
}

func parseContent(file, content string, rc *RawConfig, onGlobal func(k, v string)) error {
	content = textenc.SanitizeUTF8(content)
	if strings.ContainsRune(content, '\r') {
		content = strings.ReplaceAll(content, "\r\n", "\n")
		content = strings.ReplaceAll(content, "\r", "\n")
	}
	return parseContentDecoded(file, content, rc, onGlobal)
}

func parseContentDecoded(file, content string, rc *RawConfig, onGlobal func(k, v string)) error {
	rawLines := strings.Split(content, "\n")

	// Join classic Nagios/Shinken backslash line continuations while preserving line numbers.
	type logicalLine struct {
		text string
		line int
	}
	lines := make([]logicalLine, 0, len(rawLines))
	for i := 0; i < len(rawLines); i++ {
		startLine := i + 1
		combined := rawLines[i]
		for strings.HasSuffix(strings.TrimRight(combined, " \t"), `\`) && i+1 < len(rawLines) {
			trimmedRight := strings.TrimRight(combined, " \t")
			if strings.HasSuffix(trimmedRight, `\\`) {
				break
			}
			i++
			combined = strings.TrimSuffix(trimmedRight, `\`) + strings.TrimLeft(rawLines[i], " \t")
		}
		lines = append(lines, logicalLine{text: combined, line: startLine})
	}

	var cur *RawBlock
	var pendingDefineType string
	var pendingDefineLine int

	for _, entry := range lines {
		lineNo := entry.line
		line := stripComment(entry.text)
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
					Directives: make(map[string]Directive),
				}
				pendingDefineType = ""
				after := strings.TrimSpace(line[1:])
				if after == "}" {
					rc.Blocks = append(rc.Blocks, cur)
					cur = nil
				} else if after != "" {
					closing := strings.HasSuffix(after, "}")
					if closing {
						after = strings.TrimSpace(strings.TrimSuffix(after, "}"))
					}
					if after != "" {
						if err := parseBlockLine(cur, after, file, lineNo, rc); err != nil {
							return err
						}
					}
					if closing {
						rc.Blocks = append(rc.Blocks, cur)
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
				openIdx := strings.IndexByte(rest, '{')
				if openIdx < 0 {
					// Support "define host\n{" across two lines.
					blockType := strings.ToLower(strings.TrimSpace(rest))
					if blockType == "" {
						return fmt.Errorf("%s:%d: missing object type in define block", file, lineNo)
					}
					pendingDefineType = blockType
					pendingDefineLine = lineNo
					continue
				}
				blockType := strings.ToLower(strings.TrimSpace(rest[:openIdx]))
				if blockType == "" {
					return fmt.Errorf("%s:%d: missing object type in define block", file, lineNo)
				}
				cur = &RawBlock{
					Type:       blockType,
					File:       file,
					Line:       lineNo,
					Directives: make(map[string]Directive),
				}
				after := strings.TrimSpace(rest[openIdx+1:])
				if after == "}" {
					rc.Blocks = append(rc.Blocks, cur)
					cur = nil
				} else if after != "" {
					closing := strings.HasSuffix(after, "}")
					if closing {
						after = strings.TrimSpace(strings.TrimSuffix(after, "}"))
					}
					if after != "" {
						if err := parseBlockLine(cur, after, file, lineNo, rc); err != nil {
							return err
						}
					}
					if closing {
						rc.Blocks = append(rc.Blocks, cur)
						cur = nil
					}
				}
				continue
			}

			// Global key=value directive (e.g., cfg_file=..., $USER1$=..., interval_length=60).
			if eq := strings.IndexByte(line, '='); eq > 0 {
				k := strings.TrimSpace(line[:eq])
				v := strings.TrimSpace(line[eq+1:])
				if strings.HasPrefix(k, "$") && strings.HasSuffix(k, "$") {
					rc.UserMacros[strings.ToUpper(k)] = v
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
			rc.Blocks = append(rc.Blocks, cur)
			cur = nil
			continue
		}

		closing := false
		if strings.HasSuffix(line, "}") {
			line = strings.TrimSpace(line[:len(line)-1])
			closing = true
		}
		if line != "" {
			if err := parseBlockLine(cur, line, file, lineNo, rc); err != nil {
				return err
			}
		}
		if closing {
			rc.Blocks = append(rc.Blocks, cur)
			cur = nil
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

func parseBlockLine(block *RawBlock, line, file string, lineNo int, _ *RawConfig) error {
	if block.Type == "timeperiod" {
		if k, v, ok := splitTimePeriodDirective(line); ok {
			d := Directive{Key: k, Value: v, File: file, Line: lineNo}
			block.Directives[k] = d
			block.Ordered = append(block.Ordered, d)
			return nil
		}
	}
	sep := strings.IndexAny(line, " \t")
	if sep < 0 {
		return fmt.Errorf("%s:%d: directive %q is missing a value", file, lineNo, line)
	}
	key := strings.TrimSpace(line[:sep])
	val := strings.TrimSpace(line[sep+1:])
	if block.Type != "timeperiod" {
		key = strings.ToLower(key)
	}
	if strings.HasPrefix(key, "_") {
		key = strings.ToUpper(key)
	}
	d := Directive{Key: key, Value: val, File: file, Line: lineNo}
	block.Directives[key] = d
	if block.Type == "timeperiod" {
		block.Ordered = append(block.Ordered, d)
	}
	return nil
}

// splitTimePeriodDirective splits Nagios/Shinken timeperiod lines including multi-word
// calendar date exceptions such as "january 1 00:00-24:00" or "monday 1 september 00:00-24:00".
func splitTimePeriodDirective(line string) (string, string, bool) {
	sep := strings.IndexAny(line, " \t")
	if sep < 0 {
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
		if len(rest) > 0 && strings.Contains(strings.Fields(rest)[0], ":") {
			return first, rest, true
		}
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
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
		return "", "", false
	}
	return strings.Join(fields[:rangeIdx], " "), strings.Join(fields[rangeIdx:], " "), true
}

// stripComment strips '#' full-line comments and unescaped ';' inline comments.
func stripComment(line string) string {
	trimmed := strings.TrimLeft(line, " \t")
	if len(trimmed) == 0 || trimmed[0] == '#' || trimmed[0] == ';' {
		return ""
	}
	hasEscape := false
	for i := 0; i < len(line); i++ {
		if line[i] == '\\' && i+1 < len(line) && line[i+1] == ';' {
			hasEscape = true
			i++
			continue
		}
		if line[i] == ';' {
			part := line[:i]
			if hasEscape {
				return strings.ReplaceAll(part, `\;`, `;`)
			}
			return part
		}
	}
	if hasEscape {
		return strings.ReplaceAll(line, `\;`, `;`)
	}
	return line
}
