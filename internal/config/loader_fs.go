// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/fushinban/internal/formername"
	"github.com/cepalle/fushinban/internal/fsutil"
	"github.com/cepalle/fushinban/internal/textenc"
)

// LoadDirectory loads, inherits, expands, validates, and hashes a config directory.
func LoadDirectory(dir string) (*CompiledConfig, ValidationResult, error) {
	raw, err := LoadRawDirectory(dir)
	if err != nil {
		return nil, ValidationResult{Valid: false, Errors: []ValidationIssue{{Severity: "error", Object: "config", Message: err.Error()}}}, err
	}
	return compileRaw(raw, true)
}

// LoadRawDirectory loads shinken.cfg (or legacy nagios.cfg) if present (following
// cfg_file/cfg_dir/resource_file strictly confined inside dir) or recursively reads
// all *.cfg files inside dir in deterministic sorted order.
func LoadRawDirectory(dir string) (*RawConfig, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	rootCanonical, err := resolveCanonicalPath(absDir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(rootCanonical)
	if err != nil {
		return nil, fmt.Errorf("open config root %q: %w", rootCanonical, err)
	}
	defer func() { _ = root.Close() }()

	rc := &RawConfig{
		UserMacros:     make(map[string]string),
		GlobalSettings: make(map[string]string),
		Source:         absDir,
	}
	visitedFiles := make(map[string]bool)
	visitedDirs := make(map[string]bool)

	for _, candidate := range []string{"shinken.cfg", "nagios.cfg"} {
		if info, statErr := root.Stat(candidate); statErr == nil && !info.IsDir() {
			confined, err := confineIncludePath(rootCanonical, rootCanonical, candidate)
			if err != nil {
				return nil, err
			}
			if err := loadMainFile(root, rootCanonical, confined, rc, visitedFiles, visitedDirs); err != nil {
				return nil, err
			}
			rc.assumed = assumeInterval(rc, candidate)
			return rc, nil
		}
	}

	if err := loadDirParallel(root, rootCanonical, rootCanonical, rc, visitedFiles, visitedDirs); err != nil {
		return nil, err
	}
	rc.assumed = assumeInterval(rc, "")
	return rc, nil
}

type includeDirective struct {
	kind      string // "cfg_file", "cfg_dir", "resource_file"
	rawTarget string
	baseDir   string
}

type includeJob struct {
	path       string
	isResource bool
}

// resolveCanonicalPath returns an absolute, cleaned path with symlinks evaluated
// on p itself or, if p does not exist yet, on its deepest existing ancestor.
func resolveCanonicalPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if eval, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(eval), nil
	}
	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs), nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if eval, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, eval)
			for _, t := range slices.Backward(tail) {
				parts = append(parts, t)
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}

func isWithinRoot(rootCanonical, candCanonical string) bool {
	rel, err := filepath.Rel(rootCanonical, candCanonical)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return filepath.IsLocal(rel)
}

func readRootFile(root *os.Root, rootCanonical, fullPath string) ([]byte, error) {
	rel, err := filepath.Rel(rootCanonical, fullPath)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return nil, fmt.Errorf("config include path %q escapes config root %q", fullPath, rootCanonical)
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return fsutil.ReadBounded(f, int64(maxConfigFileBytes()), fmt.Sprintf("config file %s", fullPath))
}

// confineIncludePath validates rawTarget lexically against UNC/device paths,
// drive volume mismatches, and ".." traversal BEFORE performing any EvalSymlinks
// or OS syscall (preventing Windows SMB/NTLMv2 leaks), then fails closed on
// EvalSymlinks errors and rejects any resolved path outside rootCanonical.
func confineIncludePath(rootCanonical, baseDir, rawTarget string) (string, error) {
	trimmed := strings.TrimSpace(rawTarget)
	if trimmed == "" {
		return "", fmt.Errorf("empty config include path")
	}
	if fsutil.IsUNCOrDevicePath(trimmed) {
		return "", fmt.Errorf("config include path %q rejected: UNC or device path escapes config root %q", rawTarget, rootCanonical)
	}
	cleaned := filepath.FromSlash(trimmed)
	if fsutil.IsUNCOrDevicePath(cleaned) {
		return "", fmt.Errorf("config include path %q rejected: UNC or device path escapes config root %q", rawTarget, rootCanonical)
	}

	candidate := cleaned
	if !filepath.IsAbs(cleaned) {
		candidate = filepath.Join(baseDir, cleaned)
	}
	candidate = filepath.Clean(candidate)
	if candidate != rootCanonical {
		resolvedRoot, rel, err := fsutil.ResolveConfinedPath(rootCanonical, candidate, "config include")
		if err != nil {
			return "", fmt.Errorf("config include path %q escapes config root %q: %w", rawTarget, rootCanonical, err)
		}
		candidate = filepath.Join(resolvedRoot, rel)
	}

	// Fail closed on EvalSymlinks errors; never fall back to the unresolved path.
	candCanonical, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve include path %q: %w", rawTarget, err)
	}
	candCanonical = filepath.Clean(candCanonical)
	if !isWithinRoot(rootCanonical, candCanonical) {
		return "", fmt.Errorf("config include path %q escapes config root %q", rawTarget, rootCanonical)
	}
	return candCanonical, nil
}

func collectConfinedDir(root *os.Root, rootCanonical, dirCanonical string, visitedFiles, visitedDirs map[string]bool, jobs *[]includeJob) error {
	if visitedDirs[dirCanonical] {
		return nil
	}
	visitedDirs[dirCanonical] = true

	relDir, err := filepath.Rel(rootCanonical, dirCanonical)
	if err != nil || !filepath.IsLocal(relDir) {
		return fmt.Errorf("config include path %q escapes config root %q", dirCanonical, rootCanonical)
	}
	dirFile, err := root.Open(relDir)
	if err != nil {
		return fmt.Errorf("read dir %s: %w", dirCanonical, err)
	}
	entries, err := dirFile.ReadDir(-1)
	_ = dirFile.Close()
	if err != nil {
		return fmt.Errorf("read dir %s: %w", dirCanonical, err)
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})

	for _, entry := range entries {
		if formername.IsStateDir(entry.Name()) {
			continue
		}
		entryCanonical, err := confineIncludePath(rootCanonical, dirCanonical, entry.Name())
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(rootCanonical, entryCanonical)
		if err != nil || !filepath.IsLocal(rel) {
			return fmt.Errorf("config include path %q escapes config root %q", entryCanonical, rootCanonical)
		}
		info, err := root.Stat(rel)
		if err != nil {
			return fmt.Errorf("stat %s: %w", entryCanonical, err)
		}
		if info.IsDir() {
			if err := collectConfinedDir(root, rootCanonical, entryCanonical, visitedFiles, visitedDirs, jobs); err != nil {
				return err
			}
			continue
		}
		if strings.EqualFold(filepath.Ext(entry.Name()), ".cfg") {
			if visitedFiles[entryCanonical] {
				continue
			}
			if len(visitedFiles) >= maxConfigFiles() {
				return fmt.Errorf("config exceeds maximum file count of %d", maxConfigFiles())
			}
			visitedFiles[entryCanonical] = true
			*jobs = append(*jobs, includeJob{path: entryCanonical, isResource: false})
		}
	}
	return nil
}

func expandIncludeDirectives(root *os.Root, rootCanonical string, includes []includeDirective, visitedFiles, visitedDirs map[string]bool) ([]includeJob, error) {
	var jobs []includeJob
	addFile := func(target string, isResource bool) error {
		if visitedFiles[target] {
			return nil
		}
		if len(visitedFiles) >= maxConfigFiles() {
			return fmt.Errorf("config exceeds maximum file count of %d", maxConfigFiles())
		}
		visitedFiles[target] = true
		jobs = append(jobs, includeJob{path: target, isResource: isResource})
		return nil
	}
	for _, inc := range includes {
		confined, err := confineIncludePath(rootCanonical, inc.baseDir, inc.rawTarget)
		if err != nil {
			return nil, err
		}
		switch inc.kind {
		case "resource_file":
			if err := addFile(confined, true); err != nil {
				return nil, err
			}
		case "cfg_file":
			if err := addFile(confined, false); err != nil {
				return nil, err
			}
		case "cfg_dir":
			if err := collectConfinedDir(root, rootCanonical, confined, visitedFiles, visitedDirs, &jobs); err != nil {
				return nil, err
			}
		}
	}
	return jobs, nil
}

func loadMainFile(root *os.Root, rootCanonical, mainCanonical string, rc *RawConfig, visitedFiles, visitedDirs map[string]bool) error {
	if visitedFiles[mainCanonical] {
		return nil
	}
	visitedFiles[mainCanonical] = true

	data, err := readRootFile(root, rootCanonical, mainCanonical)
	if err != nil {
		return fmt.Errorf("read %s: %w", mainCanonical, err)
	}
	rc.Files = append(rc.Files, mainCanonical)
	rc.MainFile = mainCanonical

	baseDir := filepath.Dir(mainCanonical)
	var includes []includeDirective
	if err := parseContent(mainCanonical, textenc.DecodeBytes(data), rc, func(k, v string) {
		recordGlobalSetting(rc, k, v)
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "cfg_file" || lk == "cfg_dir" || lk == "resource_file" {
			includes = append(includes, includeDirective{
				kind:      lk,
				rawTarget: v,
				baseDir:   baseDir,
			})
		}
	}); err != nil {
		return err
	}

	jobs, err := expandIncludeDirectives(root, rootCanonical, includes, visitedFiles, visitedDirs)
	if err != nil {
		return err
	}
	return loadFilesParallel(root, rootCanonical, jobs, rc, visitedFiles, visitedDirs)
}

func loadDirParallel(root *os.Root, rootCanonical, dirCanonical string, rc *RawConfig, visitedFiles, visitedDirs map[string]bool) error {
	var jobs []includeJob
	if err := collectConfinedDir(root, rootCanonical, dirCanonical, visitedFiles, visitedDirs, &jobs); err != nil {
		return err
	}
	return loadFilesParallel(root, rootCanonical, jobs, rc, visitedFiles, visitedDirs)
}

// loadFilesParallel reads and parses all config files across CPU cores while
// merging parsed blocks, macros, settings, and nested includes in deterministic order.
func loadFilesParallel(root *os.Root, rootCanonical string, jobs []includeJob, rc *RawConfig, visitedFiles, visitedDirs map[string]bool) error {
	if len(jobs) == 0 {
		return nil
	}

	type parsedFile struct {
		sub      *RawConfig
		includes []includeDirective
	}

	parseOne := func(j includeJob, intern *stringInterner) (*parsedFile, error) {
		data, err := readRootFile(root, rootCanonical, j.path)
		if err != nil {
			if j.isResource {
				return nil, fmt.Errorf("read resource file %s: %w", j.path, err)
			}
			return nil, fmt.Errorf("read %s: %w", j.path, err)
		}
		sub := &RawConfig{
			UserMacros:     make(map[string]string),
			GlobalSettings: make(map[string]string),
		}
		baseDir := filepath.Dir(j.path)
		var nested []includeDirective
		if err := parseContentDecoded(j.path, textenc.DecodeBytes(data), sub, intern, func(k, v string) {
			recordGlobalSetting(sub, k, v)
			lk := strings.ToLower(strings.TrimSpace(k))
			if lk == "cfg_file" || lk == "cfg_dir" || lk == "resource_file" {
				nested = append(nested, includeDirective{
					kind:      lk,
					rawTarget: v,
					baseDir:   baseDir,
				})
			}
		}); err != nil {
			return nil, err
		}
		return &parsedFile{sub: sub, includes: nested}, nil
	}

	results := make([]*parsedFile, len(jobs))
	if len(jobs) < 4 {
		intern := newStringInterner()
		for i, j := range jobs {
			pf, err := parseOne(j, intern)
			if err != nil {
				return err
			}
			results[i] = pf
		}
	} else {
		var g errgroup.Group
		workers := min(len(jobs), max(runtime.GOMAXPROCS(0)*2, 4))
		var nextIdx atomic.Int64
		for range workers {
			g.Go(func() error {
				intern := newStringInterner()
				for {
					idx := int(nextIdx.Add(1) - 1)
					if idx >= len(jobs) {
						return nil
					}
					pf, err := parseOne(jobs[idx], intern)
					if err != nil {
						return err
					}
					results[idx] = pf
				}
			})
		}
		if err := g.Wait(); err != nil {
			return err
		}
	}

	totalBlocks := len(rc.Blocks)
	for _, pf := range results {
		if len(pf.sub.Blocks) > maxConfigBlocks()-totalBlocks {
			return fmt.Errorf("config exceeds maximum block count of %d", maxConfigBlocks())
		}
		totalBlocks += len(pf.sub.Blocks)
	}
	if cap(rc.Blocks) < totalBlocks {
		grown := make([]*RawBlock, len(rc.Blocks), totalBlocks)
		copy(grown, rc.Blocks)
		rc.Blocks = grown
	}
	for i, pf := range results {
		rc.Files = append(rc.Files, jobs[i].path)
		rc.Blocks = append(rc.Blocks, pf.sub.Blocks...)
		maps.Copy(rc.UserMacros, pf.sub.UserMacros)
		maps.Copy(rc.GlobalSettings, pf.sub.GlobalSettings)
		if pf.sub.IntervalLength > 0 {
			rc.IntervalLength = pf.sub.IntervalLength
		}
		if len(pf.includes) > 0 {
			nestedJobs, err := expandIncludeDirectives(root, rootCanonical, pf.includes, visitedFiles, visitedDirs)
			if err != nil {
				return err
			}
			if err := loadFilesParallel(root, rootCanonical, nestedJobs, rc, visitedFiles, visitedDirs); err != nil {
				return err
			}
		}
	}
	return nil
}
