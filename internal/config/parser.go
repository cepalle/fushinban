// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
	Type       string
	File       string
	Line       int
	Directives map[string]Directive
	Ordered    []Directive
}

// RawConfig stores parsed blocks and top-level macros/settings.
type RawConfig struct {
	Blocks     []*RawBlock
	UserMacros map[string]string
	Source     string
	Files      []string
}

// ParseText parses Nagios/Shinken object configuration text (used by the API validator sandbox).
func ParseText(filename, content string) (*RawConfig, error) {
	rc := &RawConfig{
		UserMacros: make(map[string]string),
		Source:     filename,
		Files:      []string{filename},
	}
	if err := parseContent(filename, content, rc, nil); err != nil {
		return nil, err
	}
	return rc, nil
}

// LoadRawDirectory loads shinken.cfg if present (following cfg_file/cfg_dir/resource_file)
// or recursively reads all *.cfg files inside dir in deterministic sorted order.
func LoadRawDirectory(dir string) (*RawConfig, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	rc := &RawConfig{
		UserMacros: make(map[string]string),
		Source:     absDir,
	}
	visited := make(map[string]bool)

	mainCfg := filepath.Join(absDir, "shinken.cfg")
	if info, statErr := os.Stat(mainCfg); statErr == nil && !info.IsDir() {
		if err := loadMainFile(mainCfg, rc, visited); err != nil {
			return nil, err
		}
		return rc, nil
	}

	if err := loadDirRecursive(absDir, rc, visited); err != nil {
		return nil, err
	}
	return rc, nil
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
	if err := parseContent(abs, string(data), rc, func(k, v string) {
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

	for _, inc := range includes {
		halves := strings.SplitN(inc, "=", 2)
		kind, target := halves[0], halves[1]
		switch kind {
		case "resource_file":
			if err := loadResourceFile(target, rc, visited); err != nil {
				return err
			}
		case "cfg_file":
			if err := loadObjectFile(target, rc, visited); err != nil {
				return err
			}
		case "cfg_dir":
			if err := loadDirRecursive(target, rc, visited); err != nil {
				return err
			}
		}
	}
	return nil
}

func loadResourceFile(path string, rc *RawConfig, visited map[string]bool) error {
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
		return fmt.Errorf("read resource file %s: %w", abs, err)
	}
	rc.Files = append(rc.Files, abs)
	return parseContent(abs, string(data), rc, nil)
}

func loadDirRecursive(dir string, rc *RawConfig, visited map[string]bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read dir %s: %w", dir, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		full := filepath.Join(dir, entry.Name())
		if entry.IsDir() {
			if err := loadDirRecursive(full, rc, visited); err != nil {
				return err
			}
			continue
		}
		if strings.EqualFold(filepath.Ext(entry.Name()), ".cfg") {
			if err := loadObjectFile(full, rc, visited); err != nil {
				return err
			}
		}
	}
	return nil
}

func loadObjectFile(path string, rc *RawConfig, visited map[string]bool) error {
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
	return parseContent(abs, string(data), rc, nil)
}

func parseContent(file, content string, rc *RawConfig, onGlobal func(k, v string)) error {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(content, "\n")

	var cur *RawBlock
	for idx, rawLine := range lines {
		lineNo := idx + 1
		line := stripComment(rawLine)
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if cur == nil {
			if strings.HasPrefix(strings.ToLower(line), "define ") {
				rest := strings.TrimSpace(line[len("define "):])
				openIdx := strings.IndexByte(rest, '{')
				if openIdx < 0 {
					return fmt.Errorf("%s:%d: expected '{' after define %q", file, lineNo, rest)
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
					if err := parseBlockLine(cur, after, file, lineNo, rc); err != nil {
						return err
					}
					if strings.HasSuffix(after, "}") {
						rc.Blocks = append(rc.Blocks, cur)
						cur = nil
					}
				}
				continue
			}

			// Global key=value directive (e.g., cfg_file=..., $USER1$=...).
			if eq := strings.IndexByte(line, '='); eq > 0 {
				k := strings.TrimSpace(line[:eq])
				v := strings.TrimSpace(line[eq+1:])
				if strings.HasPrefix(k, "$") && strings.HasSuffix(k, "$") {
					rc.UserMacros[strings.ToUpper(k)] = v
				} else if onGlobal != nil {
					onGlobal(k, v)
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

	if cur != nil {
		return fmt.Errorf("%s:%d: unclosed define %s block", cur.File, cur.Line, cur.Type)
	}
	return nil
}

func parseBlockLine(block *RawBlock, line, file string, lineNo int, _ *RawConfig) error {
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
	block.Ordered = append(block.Ordered, d)
	return nil
}

// stripComment strips '#' full-line comments and unescaped ';' inline comments.
func stripComment(line string) string {
	trimmed := strings.TrimLeft(line, " \t")
	if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
		return ""
	}
	for i := 0; i < len(line); i++ {
		if line[i] == ';' && (i == 0 || line[i-1] != '\\') {
			return strings.ReplaceAll(line[:i], `\;`, `;`)
		}
	}
	return strings.ReplaceAll(line, `\;`, `;`)
}
