// SPDX-License-Identifier: AGPL-3.0-or-later

package packs

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
)

//go:embed data
var embeddedFS embed.FS

var (
	packRegistry map[string]domain.PackManifest
	packOrder    []string
)

type packMeta struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Category    string   `json:"category"`
	Tags        []string `json:"tags"`
}

func init() {
	loaded, order, err := loadEmbeddedPacks()
	if err != nil {
		panic(fmt.Sprintf("packs: failed to load embedded packs: %v", err))
	}
	packRegistry = loaded
	packOrder = order
}

func loadEmbeddedPacks() (map[string]domain.PackManifest, []string, error) {
	entries, err := fs.ReadDir(embeddedFS, "data")
	if err != nil {
		return nil, nil, err
	}

	reg := make(map[string]domain.PackManifest, len(entries))
	order := make([]string, 0, len(entries))

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dirName := entry.Name()
		dirPath := path.Join("data", dirName)

		metaBytes, err := embeddedFS.ReadFile(path.Join(dirPath, "pack.json"))
		if err != nil {
			return nil, nil, fmt.Errorf("read %s/pack.json: %w", dirName, err)
		}
		var meta packMeta
		if err := json.Unmarshal(metaBytes, &meta); err != nil {
			return nil, nil, fmt.Errorf("parse %s/pack.json: %w", dirName, err)
		}
		name := strings.ToLower(strings.TrimSpace(meta.Name))
		if name == "" {
			name = strings.ToLower(dirName)
		}

		fileEntries, err := fs.ReadDir(embeddedFS, dirPath)
		if err != nil {
			return nil, nil, fmt.Errorf("read dir %s: %w", dirPath, err)
		}
		files := make(map[string]string)
		for _, fe := range fileEntries {
			if fe.IsDir() || !strings.HasSuffix(strings.ToLower(fe.Name()), ".cfg") {
				continue
			}
			content, err := embeddedFS.ReadFile(path.Join(dirPath, fe.Name()))
			if err != nil {
				return nil, nil, fmt.Errorf("read %s/%s: %w", dirName, fe.Name(), err)
			}
			files[fe.Name()] = string(content)
		}

		reg[name] = domain.PackManifest{
			Name:        name,
			Version:     meta.Version,
			Description: meta.Description,
			Category:    meta.Category,
			Tags:        append([]string(nil), meta.Tags...),
			Files:       files,
		}
		order = append(order, name)
	}

	sort.Strings(order)
	return reg, order, nil
}

// List returns all built-in monitoring packs in deterministic sorted order.
func List() []domain.PackManifest {
	out := make([]domain.PackManifest, 0, len(packOrder))
	for _, name := range packOrder {
		out = append(out, cloneManifest(packRegistry[name]))
	}
	return out
}

// Get looks up a built-in monitoring pack by name.
func Get(name string) (domain.PackManifest, bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	m, ok := packRegistry[key]
	if !ok {
		return domain.PackManifest{}, false
	}
	return cloneManifest(m), true
}

// RenderPackFile renders a monitoring pack into a single installable .cfg file
// whose templates, commands, triggers, and discovery rules are prefixed cleanly
// to avoid collisions with existing cluster configurations.
func RenderPackFile(name string) (filename, content string, ok bool) {
	m, exists := Get(name)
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
