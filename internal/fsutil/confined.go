// SPDX-License-Identifier: AGPL-3.0-or-later

package fsutil

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// IsUNCOrDevicePath reports whether raw starts with a Windows UNC prefix (\\server\share),
// a device namespace prefix (\\?\ or \\.\), or a double-slash network prefix (//server/share).
func IsUNCOrDevicePath(raw string) bool {
	if len(raw) < 2 {
		return false
	}
	return (raw[0] == '\\' || raw[0] == '/') && (raw[1] == '\\' || raw[1] == '/')
}

// ResolveConfinedPath validates and resolves filePath strictly inside rootDir.
// It fails closed when rootDir or filePath is empty, rejects UNC/device paths and
// mismatched Windows drive volumes up front, evaluates symlinks on rootDir, and
// verifies that the resulting relative path satisfies filepath.IsLocal so it can
// be opened safely through os.OpenRoot(rootCanonical).
func ResolveConfinedPath(rootDir, filePath, kind string) (rootCanonical, rel string, err error) {
	if kind == "" {
		kind = "file"
	}
	rootTrim := strings.TrimSpace(rootDir)
	if rootTrim == "" {
		return "", "", fmt.Errorf("%s local file reads disabled: allowed root directory is not configured", kind)
	}
	rawPath := strings.TrimSpace(filePath)
	if rawPath == "" {
		return "", "", fmt.Errorf("%s path is empty", kind)
	}
	if IsUNCOrDevicePath(rawPath) {
		return "", "", fmt.Errorf("%s path %q rejected: UNC or device path", kind, rawPath)
	}
	cleaned := filepath.FromSlash(rawPath)
	if IsUNCOrDevicePath(cleaned) {
		return "", "", fmt.Errorf("%s path %q rejected: UNC or device path", kind, rawPath)
	}

	rootAbs, err := filepath.Abs(rootTrim)
	if err != nil {
		return "", "", fmt.Errorf("resolve %s root: %w", kind, err)
	}
	rootCanonical, err = filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", "", fmt.Errorf("resolve %s root: %w", kind, err)
	}
	rootCanonical = filepath.Clean(rootCanonical)

	if filepath.IsAbs(cleaned) {
		// Reject mismatched volume/drive letters up front before touching the filesystem.
		if vol := filepath.VolumeName(cleaned); !strings.EqualFold(vol, filepath.VolumeName(rootAbs)) &&
			!strings.EqualFold(vol, filepath.VolumeName(rootCanonical)) {
			return "", "", fmt.Errorf("%s path %q escapes allowed root %q", kind, rawPath, rootDir)
		}
		// Compute relative path against both rootAbs and rootCanonical so paths referencing
		// a symlinked root (e.g. macOS /var -> /private/var) are accepted when strictly inside.
		relFromAbs, errAbs := filepath.Rel(rootAbs, cleaned)
		relFromCanon, errCanon := filepath.Rel(rootCanonical, cleaned)
		switch {
		case errCanon == nil && filepath.IsLocal(relFromCanon):
			rel = relFromCanon
		case errAbs == nil && filepath.IsLocal(relFromAbs):
			rel = relFromAbs
		default:
			return "", "", fmt.Errorf("%s path %q escapes allowed root %q", kind, rawPath, rootDir)
		}
	} else {
		rel = filepath.Clean(cleaned)
	}
	if !filepath.IsLocal(rel) || rel == "." {
		return "", "", fmt.Errorf("%s path %q escapes allowed root %q", kind, rawPath, rootDir)
	}
	return rootCanonical, rel, nil
}

// ReadBounded reads at most maxBytes from r, returning an error if the stream exceeds maxBytes.
// When maxBytes <= 0, no artificial cap is applied.
func ReadBounded(r io.Reader, maxBytes int64, label string) ([]byte, error) {
	if maxBytes <= 0 {
		return io.ReadAll(r)
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		if label == "" {
			label = "file"
		}
		return nil, fmt.Errorf("%s exceeds maximum size (%d bytes)", label, maxBytes)
	}
	return data, nil
}

// ReadConfinedFile opens filePath strictly confined inside rootDir via os.OpenRoot,
// rejecting symlinks/traversals escaping rootDir and capping reads to maxBytes.
// Fails closed when rootDir is empty.
func ReadConfinedFile(rootDir, filePath string, maxBytes int64, kind string) ([]byte, error) {
	rootCanonical, rel, err := ResolveConfinedPath(rootDir, filePath, kind)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(rootCanonical)
	if err != nil {
		return nil, fmt.Errorf("open %s root: %w", kind, err)
	}
	defer root.Close()

	f, err := root.Open(rel)
	if err != nil {
		return nil, fmt.Errorf("open %s %q: %w", kind, filePath, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s %q: %w", kind, filePath, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%s path %q is a directory", kind, filePath)
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return nil, fmt.Errorf("%s %q exceeds maximum size (%d bytes)", kind, filePath, maxBytes)
	}

	data, err := ReadBounded(f, maxBytes, fmt.Sprintf("%s %q", kind, filePath))
	if err != nil {
		return nil, err
	}
	return data, nil
}
