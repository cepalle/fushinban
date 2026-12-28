// SPDX-License-Identifier: AGPL-3.0-or-later

package packs

import (
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/cepalle/shinken-go/internal/domain"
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
	mu    sync.RWMutex
	packs map[string]domain.PackManifest
}

// NewRegistry returns an empty composable monitoring pack Registry.
func NewRegistry() *Registry {
	return &Registry{
		packs: make(map[string]domain.PackManifest),
	}
}

// NewEmbeddedRegistry builds a Registry populated with all built-in embedded
// monitoring packs without panicking on initialization errors.
func NewEmbeddedRegistry() (*Registry, error) {
	r := NewRegistry()
	if err := r.loadFromFS(embeddedFS, "data"); err != nil {
		return nil, fmt.Errorf("load embedded packs: %w", err)
	}
	return r, nil
}

const maxPackFileBytes = 1 << 20 // 1 MiB per pack file

// LoadDir loads monitoring pack subdirectories from an on-disk directory into r,
// merging with (or overriding) existing entries by canonical lowercase pack name.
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
	return r.loadFromFS(root.FS(), ".")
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

func (r *Registry) loadFromFS(fsys fs.FS, root string) error {
	entries, err := fs.ReadDir(fsys, root)
	if err != nil {
		return err
	}

	loaded := make(map[string]domain.PackManifest, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dirName := entry.Name()
		dirPath := dirName
		if root != "." && root != "" {
			dirPath = path.Join(root, dirName)
		}

		metaBytes, err := readLimitedFile(fsys, path.Join(dirPath, "pack.json"), maxPackFileBytes)
		if err != nil {
			return fmt.Errorf("read %s/pack.json: %w", dirName, err)
		}
		var meta packMeta
		if err := json.Unmarshal(metaBytes, &meta); err != nil {
			return fmt.Errorf("parse %s/pack.json: %w", dirName, err)
		}
		name := strings.ToLower(strings.TrimSpace(meta.Name))
		if name == "" {
			name = strings.ToLower(dirName)
		}
		if !isValidPackName(name) {
			return fmt.Errorf("invalid pack name %q in %s/pack.json", name, dirName)
		}

		fileEntries, err := fs.ReadDir(fsys, dirPath)
		if err != nil {
			return fmt.Errorf("read dir %s: %w", dirPath, err)
		}
		files := make(map[string]string)
		for _, fe := range fileEntries {
			if fe.IsDir() || !strings.HasSuffix(strings.ToLower(fe.Name()), ".cfg") {
				continue
			}
			content, err := readLimitedFile(fsys, path.Join(dirPath, fe.Name()), maxPackFileBytes)
			if err != nil {
				return fmt.Errorf("read %s/%s: %w", dirName, fe.Name(), err)
			}
			files[fe.Name()] = string(content)
		}

		loaded[name] = domain.PackManifest{
			Name:        name,
			Version:     meta.Version,
			Description: meta.Description,
			Category:    meta.Category,
			Tags:        append([]string(nil), meta.Tags...),
			Files:       files,
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.packs == nil {
		r.packs = make(map[string]domain.PackManifest, len(loaded))
	}
	for k, v := range loaded {
		r.packs[k] = v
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
	fmt.Fprintf(&buf, "# Shinken-Go Monitoring Pack: %s (v%s)\n", m.Name, m.Version)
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

// Install renders pack name and writes it as pack-<name>.cfg inside destDir,
// creating destDir if needed and returning the written file path.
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
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return "", fmt.Errorf("create pack destination %s: %w", destDir, err)
	}
	target := filepath.Join(destDir, filename)
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		return "", fmt.Errorf("write pack file %s: %w", target, err)
	}
	return target, nil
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
		for k, v := range m.Files {
			cp.Files[k] = v
		}
	}
	return cp
}
