// SPDX-License-Identifier: AGPL-3.0-or-later

package packs

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/formername"
	"github.com/cepalle/fushinban/internal/fsutil"
)

//go:embed data
var embeddedFS embed.FS

type packMeta struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Category    string   `json:"category"`
	Tags        []string `json:"tags"`
}

// Registry stores monitoring packs loaded from embedded assets and/or on-disk
// directories with thread-safe lookup, rendering, and installation.
type Registry struct {
	mu       sync.RWMutex
	packs    map[string]domain.PackManifest
	embedded map[string]bool
}

// NewRegistry returns an empty composable monitoring pack Registry.
func NewRegistry() *Registry {
	return &Registry{
		packs:    make(map[string]domain.PackManifest),
		embedded: make(map[string]bool),
	}
}

// NewEmbeddedRegistry builds a Registry populated with all built-in embedded
// monitoring packs without panicking on initialization errors.
func NewEmbeddedRegistry() (*Registry, error) {
	r := NewRegistry()
	if err := r.loadFromFS(embeddedFS, "data", true); err != nil {
		return nil, fmt.Errorf("load embedded packs: %w", err)
	}
	return r, nil
}

const (
	maxPackFileBytes  = 1 << 20  // 1 MiB per pack file
	maxPackFiles      = 2048     // max total files loaded across a packs directory
	maxPackTotalBytes = 64 << 20 // 64 MiB max total pack data loaded
)

// LoadDir loads monitoring pack subdirectories from an on-disk directory into r,
// failing with domain.ErrConflict if any pack name collides with an already
// registered entry (canonical lowercase pack name).
// It uses os.OpenRoot to prevent symlink escapes and bounds every file read to 1 MiB.
func (r *Registry) LoadDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("stat packs dir %q: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("packs path %q is not a directory", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open packs root %q: %w", dir, err)
	}
	defer func() { _ = root.Close() }()
	return r.loadFromFS(root.FS(), ".", false)
}

func readLimitedFile(fsys fs.FS, filePath string, maxBytes int64) ([]byte, error) {
	f, err := fsys.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file %s exceeds maximum size of %d bytes", filePath, maxBytes)
	}
	return data, nil
}

func (r *Registry) loadFromFS(fsys fs.FS, root string, markEmbedded bool) error {
	loaded := make(map[string]domain.PackManifest)
	walkRoot := root
	if walkRoot == "" {
		walkRoot = "."
	}
	var totalFiles int
	var totalBytes int64

	err := fs.WalkDir(fsys, walkRoot, func(curPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() {
			return nil
		}
		metaPath := "pack.json"
		if curPath != "." {
			metaPath = path.Join(curPath, "pack.json")
		}
		if _, statErr := fs.Stat(fsys, metaPath); statErr != nil {
			// Not a pack directory itself; continue descending to support nested subdirectories.
			if errors.Is(statErr, fs.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("stat %s: %w", metaPath, statErr)
		}

		totalFiles++
		if totalFiles > maxPackFiles {
			return fmt.Errorf("pack directory exceeds maximum file count of %d", maxPackFiles)
		}
		dirName := path.Base(curPath)
		if curPath == "." {
			dirName = "."
		}
		metaBytes, err := readLimitedFile(fsys, metaPath, maxPackFileBytes)
		if err != nil {
			return fmt.Errorf("read %s: %w", metaPath, err)
		}
		totalBytes += int64(len(metaBytes))
		if totalBytes > maxPackTotalBytes {
			return fmt.Errorf("pack directory exceeds maximum total size of %d bytes", maxPackTotalBytes)
		}
		var meta packMeta
		if err := json.Unmarshal(metaBytes, &meta); err != nil {
			return fmt.Errorf("parse %s: %w", metaPath, err)
		}
		name := strings.ToLower(strings.TrimSpace(meta.Name))
		if name == "" && dirName != "." {
			name = strings.ToLower(dirName)
		}
		if !isValidPackName(name) {
			return fmt.Errorf("invalid pack name %q in %s", name, metaPath)
		}
		if _, dup := loaded[name]; dup {
			return fmt.Errorf("duplicate pack name %q in %s", name, curPath)
		}

		files := make(map[string]string)
		err = fs.WalkDir(fsys, curPath, func(fp string, fe fs.DirEntry, feErr error) error {
			if feErr != nil {
				return feErr
			}
			if fe.IsDir() || !strings.HasSuffix(strings.ToLower(fe.Name()), ".cfg") {
				return nil
			}
			totalFiles++
			if totalFiles > maxPackFiles {
				return fmt.Errorf("pack directory exceeds maximum file count of %d", maxPackFiles)
			}
			content, readErr := readLimitedFile(fsys, fp, maxPackFileBytes)
			if readErr != nil {
				return fmt.Errorf("read %s: %w", fp, readErr)
			}
			totalBytes += int64(len(content))
			if totalBytes > maxPackTotalBytes {
				return fmt.Errorf("pack directory exceeds maximum total size of %d bytes", maxPackTotalBytes)
			}
			relKey := fp
			if curPath != "." {
				relKey = strings.TrimPrefix(fp, curPath+"/")
			}
			files[relKey] = string(content)
			return nil
		})
		if err != nil {
			return err
		}

		loaded[name] = domain.PackManifest{
			Name:        name,
			Version:     meta.Version,
			Description: meta.Description,
			Category:    meta.Category,
			Tags:        append([]string(nil), meta.Tags...),
			Files:       files,
		}
		return fs.SkipDir
	})
	if err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.packs == nil {
		r.packs = make(map[string]domain.PackManifest, len(loaded))
	}
	if r.embedded == nil {
		r.embedded = make(map[string]bool)
	}
	names := make([]string, 0, len(loaded))
	for k := range loaded {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if _, exists := r.packs[k]; exists {
			if r.embedded[k] {
				return fmt.Errorf("pack name collision: %q is already registered as a built-in pack (FUSHINBAN_PACKS_DIR / --packs-dir is only for custom packs; built-in packs are already embedded): %w", k, domain.ErrConflict)
			}
			return fmt.Errorf("pack name collision: %q is already registered: %w", k, domain.ErrConflict)
		}
	}
	maps.Copy(r.packs, loaded)
	if markEmbedded {
		for _, k := range names {
			r.embedded[k] = true
		}
	}
	return nil
}

// List returns all monitoring packs in r in deterministic sorted name order.
func (r *Registry) List() []domain.PackManifest {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()

	names := make([]string, 0, len(r.packs))
	for name := range r.packs {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]domain.PackManifest, 0, len(names))
	for _, name := range names {
		out = append(out, cloneManifest(r.packs[name]))
	}
	return out
}

// Get looks up a monitoring pack by name (case-insensitive) and returns a deep copy.
func (r *Registry) Get(name string) (domain.PackManifest, bool) {
	if r == nil {
		return domain.PackManifest{}, false
	}
	key := strings.ToLower(strings.TrimSpace(name))
	r.mu.RLock()
	m, ok := r.packs[key]
	r.mu.RUnlock()
	if !ok {
		return domain.PackManifest{}, false
	}
	return cloneManifest(m), true
}

// RenderPackFile renders a monitoring pack into a single installable .cfg file.
func (r *Registry) RenderPackFile(name string) (filename, content string, ok bool) {
	m, exists := r.Get(name)
	if !exists {
		return "", "", false
	}

	var buf strings.Builder
	fmt.Fprintf(&buf, "# Fushinban Monitoring Pack: %s (v%s)\n", m.Name, m.Version)
	fmt.Fprintf(&buf, "# Category: %s\n", m.Category)
	fmt.Fprintf(&buf, "# %s\n\n", m.Description)

	preferred := []string{"commands.cfg", "triggers.cfg", "templates.cfg", "discovery.cfg"}
	emitted := make(map[string]bool, len(m.Files))

	writeSection := func(fname string) {
		body, found := m.Files[fname]
		if !found || emitted[fname] {
			return
		}
		emitted[fname] = true
		fmt.Fprintf(&buf, "# --- %s ---\n", fname)
		trimmed := strings.TrimSpace(body)
		if trimmed != "" {
			fmt.Fprintf(&buf, "%s\n\n", trimmed)
		}
	}

	for _, fname := range preferred {
		writeSection(fname)
	}

	var rest []string
	for fname := range m.Files {
		if !emitted[fname] {
			rest = append(rest, fname)
		}
	}
	sort.Strings(rest)
	for _, fname := range rest {
		writeSection(fname)
	}

	return fmt.Sprintf("pack-%s.cfg", m.Name), buf.String(), true
}

// Install renders pack name and writes it atomically as pack-<name>.cfg inside destDir
// using os.OpenRoot, rejecting symlinks and detecting object/command/template collisions
// across the full config directory. When destDir is a "packs" subdirectory (e.g. <cfgDir>/packs),
// Install checks collisions against all .cfg files in <cfgDir> (skipping .fushinban/) and verifies
// that shinken.cfg/nagios.cfg (if present in <cfgDir>) includes cfg_dir=packs so packs are never
// silently installed into an unloaded directory.
func (r *Registry) Install(name, destDir string) (string, error) {
	if r == nil {
		return "", fmt.Errorf("pack registry not initialized: %w", domain.ErrInvalidConfig)
	}
	if strings.TrimSpace(destDir) == "" {
		return "", fmt.Errorf("destination directory is required: %w", domain.ErrValidation)
	}
	filename, content, ok := r.RenderPackFile(name)
	if !ok {
		return "", fmt.Errorf("unknown monitoring pack %q: %w", name, domain.ErrNotFound)
	}
	if strings.ContainsAny(filename, `/\`) || strings.Contains(filename, "..") {
		return "", fmt.Errorf("unsafe pack filename %q: %w", filename, domain.ErrValidation)
	}

	cleanDest := filepath.Clean(destDir)
	base := filepath.Base(cleanDest)
	inPacksSubdir := strings.EqualFold(base, "packs") && filepath.Dir(cleanDest) != cleanDest

	cfgDir := cleanDest
	packsSubdir := "."
	relTarget := filename
	if inPacksSubdir {
		cfgDir = filepath.Dir(cleanDest)
		packsSubdir = base
		relTarget = path.Join(packsSubdir, filename)
	}

	if err := os.MkdirAll(cfgDir, 0o750); err != nil {
		return "", fmt.Errorf("create pack destination %s: %w", cfgDir, err)
	}
	cfgRoot, err := os.OpenRoot(cfgDir)
	if err != nil {
		return "", fmt.Errorf("open config root %s: %w", cfgDir, err)
	}
	defer func() { _ = cfgRoot.Close() }()

	if inPacksSubdir {
		if info, lerr := cfgRoot.Lstat(packsSubdir); lerr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("pack directory %q is a symlink: %w", packsSubdir, domain.ErrValidation)
			}
			if !info.IsDir() {
				return "", fmt.Errorf("pack directory %q is not a directory: %w", packsSubdir, domain.ErrValidation)
			}
		} else if !errors.Is(lerr, os.ErrNotExist) {
			return "", fmt.Errorf("stat pack directory %s: %w", packsSubdir, lerr)
		}
	}

	osRelTarget := filepath.FromSlash(relTarget)
	if info, lerr := cfgRoot.Lstat(osRelTarget); lerr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("pack target %q is a symlink: %w", relTarget, domain.ErrValidation)
		}
		if info.IsDir() {
			return "", fmt.Errorf("pack target %q is a directory: %w", relTarget, domain.ErrValidation)
		}
	} else if !errors.Is(lerr, os.ErrNotExist) {
		return "", fmt.Errorf("stat pack target %s: %w", relTarget, lerr)
	}

	if err := checkMainConfigIncludesPack(cfgRoot, cfgDir, name, packsSubdir, filename); err != nil {
		return "", err
	}
	if err := checkInstallCollisions(cfgRoot.FS(), name, relTarget, content); err != nil {
		return "", err
	}
	if inPacksSubdir {
		if err := cfgRoot.Mkdir(packsSubdir, 0o750); err != nil && !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("create packs directory %s: %w", destDir, err)
		}
	}
	if err := writePackFileAtomic(cfgRoot, relTarget, []byte(content), 0o600); err != nil {
		return "", fmt.Errorf("write pack file %s: %w", filepath.Join(destDir, filename), err)
	}
	return filepath.Join(destDir, filename), nil
}

// checkMainConfigIncludesPack checks whether shinken.cfg (or legacy nagios.cfg), when
// present in cfgDir, actually loads packsSubdir/targetFilename via cfg_dir or cfg_file.
// If neither main config file exists, config.LoadDirectory loads all *.cfg recursively,
// so no error is returned.
func checkMainConfigIncludesPack(cfgRoot *os.Root, cfgDir, packName, packsSubdir, targetFilename string) error {
	mainFile := ""
	for _, candidate := range []string{"shinken.cfg", "nagios.cfg"} {
		if info, err := cfgRoot.Stat(candidate); err == nil && !info.IsDir() {
			mainFile = candidate
			break
		}
	}
	if mainFile == "" {
		return nil
	}

	targetRel := targetFilename
	if packsSubdir != "." {
		targetRel = path.Join(packsSubdir, targetFilename)
	}
	included, err := mainConfigIncludesTarget(cfgRoot.FS(), cfgDir, mainFile, packsSubdir, targetRel)
	if err != nil {
		return fmt.Errorf("inspect %s for pack include: %w", mainFile, err)
	}
	if included {
		return nil
	}
	if packsSubdir != "." {
		return fmt.Errorf("%s in %s does not include cfg_dir=%s; pack %q would not be loaded (add 'cfg_dir=%s' to %s): %w",
			mainFile, cfgDir, packsSubdir, packName, packsSubdir, mainFile, domain.ErrInvalidConfig)
	}
	return fmt.Errorf("%s in %s does not include %s or cfg_dir=.; pack %q would not be loaded: %w",
		mainFile, cfgDir, targetFilename, packName, domain.ErrInvalidConfig)
}

func mainConfigIncludesTarget(fsys fs.FS, cfgDir, mainFile, packsSubdir, targetRel string) (bool, error) {
	const maxFollowedFiles = 256
	absCfgDir, err := filepath.Abs(cfgDir)
	if err != nil {
		absCfgDir = cfgDir
	}
	if evalDir, err := filepath.EvalSymlinks(absCfgDir); err == nil {
		absCfgDir = evalDir
	}
	absCfgDir = filepath.Clean(absCfgDir)

	visited := map[string]bool{mainFile: true}
	queue := []string{mainFile}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		data, err := readLimitedFile(fsys, cur, maxPackFileBytes)
		if err != nil {
			if cur == mainFile {
				return false, err
			}
			continue
		}
		baseDir := path.Dir(cur)
		inBlock := false
		for rawLine := range strings.SplitSeq(string(data), "\n") {
			line := stripMainCfgComment(rawLine)
			if line == "" {
				continue
			}
			if !inBlock && strings.ContainsRune(line, '{') {
				if !strings.ContainsRune(line, '}') {
					inBlock = true
				}
				continue
			}
			if inBlock {
				if strings.ContainsRune(line, '}') {
					inBlock = false
				}
				continue
			}
			eq := strings.IndexByte(line, '=')
			if eq <= 0 {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(line[:eq]))
			if key != "cfg_dir" && key != "cfg_file" {
				continue
			}
			rawVal := strings.TrimSpace(line[eq+1:])
			if rawVal == "" {
				continue
			}
			var resolved string
			nativeVal := filepath.FromSlash(strings.ReplaceAll(rawVal, `\`, "/"))
			if filepath.IsAbs(nativeVal) && absCfgDir != "" {
				rel, relErr := filepath.Rel(absCfgDir, filepath.Clean(nativeVal))
				if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
					continue
				}
				resolved = path.Clean(filepath.ToSlash(rel))
			} else {
				slashVal := strings.ReplaceAll(rawVal, `\`, "/")
				if strings.HasPrefix(slashVal, "/") {
					continue
				}
				if baseDir == "." {
					resolved = path.Clean(slashVal)
				} else {
					resolved = path.Clean(path.Join(baseDir, slashVal))
				}
			}
			if resolved == ".." || strings.HasPrefix(resolved, "../") {
				continue
			}
			if key == "cfg_dir" {
				if resolved == "." {
					return true, nil
				}
				if packsSubdir != "." {
					if strings.EqualFold(resolved, packsSubdir) ||
						strings.HasPrefix(strings.ToLower(packsSubdir)+"/", strings.ToLower(resolved)+"/") {
						return true, nil
					}
				}
				continue
			}
			// key == "cfg_file"
			if strings.EqualFold(resolved, targetRel) {
				return true, nil
			}
			if !visited[resolved] && len(visited) < maxFollowedFiles {
				visited[resolved] = true
				queue = append(queue, resolved)
			}
		}
	}
	return false, nil
}

func stripMainCfgComment(line string) string {
	line = strings.TrimRight(line, "\r")
	if idx := strings.IndexAny(line, "#;"); idx >= 0 {
		line = line[:idx]
	}
	return strings.TrimSpace(line)
}

func checkInstallCollisions(fsys fs.FS, packName, targetRelPath, content string) error {
	parsed, err := config.ParseText(targetRelPath, content)
	if err != nil {
		return fmt.Errorf("parse pack %q: %w", packName, err)
	}
	newKeys := make(map[string]string, len(parsed.Blocks))
	for _, blk := range parsed.Blocks {
		if key, label, ok := blockCollisionKey(blk); ok {
			newKeys[key] = label
		}
	}
	if len(newKeys) == 0 {
		return nil
	}

	return fs.WalkDir(fsys, ".", func(curPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if formername.IsStateDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".cfg") {
			return nil
		}
		if strings.EqualFold(curPath, targetRelPath) {
			return nil
		}
		data, readErr := readLimitedFile(fsys, curPath, maxPackFileBytes)
		if readErr != nil {
			return fmt.Errorf("read existing config %s: %w", curPath, readErr)
		}
		existing, parseErr := config.ParseBytes(curPath, data)
		if parseErr != nil {
			slog.Warn("skipping unparseable config during pack collision check", "path", curPath, "pack", packName, "err", parseErr)
			return nil
		}
		for _, blk := range existing.Blocks {
			key, _, ok := blockCollisionKey(blk)
			if !ok {
				continue
			}
			if label, collides := newKeys[key]; collides {
				return fmt.Errorf("pack %q collides with existing %s in %s: %w", packName, label, curPath, domain.ErrConflict)
			}
		}
		return nil
	})
}

func blockCollisionKey(blk *config.RawBlock) (key, label string, ok bool) {
	if blk == nil {
		return "", "", false
	}
	if nameDir, hasName := blk.Directives["name"]; hasName && strings.TrimSpace(nameDir.Value) != "" {
		tname := strings.TrimSpace(nameDir.Value)
		return blk.Type + "\x00tpl\x00" + tname, blk.Type + " template " + fmt.Sprintf("%q", tname), true
	}
	spec, found := config.LookupObjectSpec(blk.Type)
	if !found || !spec.DeduplicateByKey || len(spec.PrimaryKeys) == 0 {
		return "", "", false
	}
	vals := make([]string, 0, len(spec.PrimaryKeys))
	for _, pk := range spec.PrimaryKeys {
		d, exists := blk.Directives[pk]
		v := strings.TrimSpace(d.Value)
		if !exists || v == "" {
			return "", "", false
		}
		vals = append(vals, v)
	}
	joined := strings.Join(vals, "/")
	return blk.Type + "\x00obj\x00" + joined, blk.Type + " " + fmt.Sprintf("%q", joined), true
}

func writePackFileAtomic(root *os.Root, filename string, data []byte, perm os.FileMode) error {
	return fsutil.WriteFileAtomicInRoot(root, filename, data, perm)
}

// Lazy-initialized default embedded registry for package-level backward compatibility.
var (
	defaultOnce sync.Once
	defaultReg  *Registry
	defaultErr  error
)

func getDefaultRegistry() (*Registry, error) {
	defaultOnce.Do(func() {
		defaultReg, defaultErr = NewEmbeddedRegistry()
	})
	return defaultReg, defaultErr
}

// List returns all built-in monitoring packs in deterministic sorted order.
func List() []domain.PackManifest {
	r, err := getDefaultRegistry()
	if err != nil || r == nil {
		return nil
	}
	return r.List()
}

// Get looks up a built-in monitoring pack by name.
func Get(name string) (domain.PackManifest, bool) {
	r, err := getDefaultRegistry()
	if err != nil || r == nil {
		return domain.PackManifest{}, false
	}
	return r.Get(name)
}

// RenderPackFile renders a built-in monitoring pack into a single installable .cfg file.
func RenderPackFile(name string) (filename, content string, ok bool) {
	r, err := getDefaultRegistry()
	if err != nil || r == nil {
		return "", "", false
	}
	return r.RenderPackFile(name)
}

// Install renders and writes a built-in monitoring pack into destDir.
func Install(name, destDir string) (string, error) {
	r, err := getDefaultRegistry()
	if err != nil {
		return "", err
	}
	return r.Install(name, destDir)
}

func isValidPackName(name string) bool {
	if name == "" || strings.Contains(name, "..") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
		if i == 0 && (c == '.' || c == '-') {
			return false
		}
	}
	return true
}

func cloneManifest(m domain.PackManifest) domain.PackManifest {
	cp := m
	if len(m.Tags) > 0 {
		cp.Tags = append([]string(nil), m.Tags...)
	}
	if len(m.Files) > 0 {
		cp.Files = make(map[string]string, len(m.Files))
		maps.Copy(cp.Files, m.Files)
	}
	return cp
}
