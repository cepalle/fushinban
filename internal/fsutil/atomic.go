// SPDX-License-Identifier: AGPL-3.0-or-later

package fsutil

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// WriteFileAtomic writes data to a temporary file in path's directory, sets perm
// before fsync/close, atomically renames it into place, and best-effort fsyncs
// the parent directory.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) (retErr error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".fushinban-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			if rmErr := os.Remove(tmpPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				retErr = errors.Join(retErr, rmErr)
			}
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	if dirFile, err := os.Open(dir); err == nil {
		_ = dirFile.Sync() //nolint:errcheck // best-effort directory fsync (unsupported on Windows)
		_ = dirFile.Close()
	}
	return nil
}

// WriteFileAtomicInRoot writes data to a temporary file inside root (preserving
// os.Root confinement), sets perm before fsync/close, atomically renames it to
// relPath, and best-effort fsyncs the parent directory.
func WriteFileAtomicInRoot(root *os.Root, relPath string, data []byte, perm os.FileMode) (retErr error) {
	if root == nil {
		return errors.New("fsutil: root is nil")
	}
	osRel := filepath.FromSlash(relPath)
	osDir := filepath.Dir(osRel)
	if osDir != "." && osDir != "" {
		if err := root.MkdirAll(osDir, 0o750); err != nil {
			return err
		}
	}
	var (
		tmpRel string
		tmp    *os.File
	)
	for range 16 {
		var rnd [8]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return err
		}
		tmpName := ".fushinban-" + hex.EncodeToString(rnd[:]) + ".tmp"
		if osDir == "." || osDir == "" {
			tmpRel = tmpName
		} else {
			tmpRel = filepath.Join(osDir, tmpName)
		}
		var err error
		tmp, err = root.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	if tmp == nil {
		return fmt.Errorf("fsutil: failed to create temporary file for %s", relPath)
	}
	cleanup := true
	defer func() {
		if cleanup {
			if rmErr := root.Remove(tmpRel); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				retErr = errors.Join(retErr, rmErr)
			}
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmpRel, osRel); err != nil {
		return err
	}
	cleanup = false
	if dirFile, err := root.Open(osDir); err == nil {
		_ = dirFile.Sync() //nolint:errcheck // best-effort directory fsync (unsupported on Windows)
		_ = dirFile.Close()
	}
	return nil
}
