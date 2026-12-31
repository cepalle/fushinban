// SPDX-License-Identifier: AGPL-3.0-or-later

package fsutil

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

// MoveFile renames a file, or copies it when to is on another file system. A directory given as to
// receives the file under its own name.
func MoveFile(from, to string) error {
	if info, err := os.Stat(to); err == nil && info.IsDir() {
		to = filepath.Join(to, filepath.Base(from))
	}
	renameErr := os.Rename(from, to)
	if renameErr == nil || errors.Is(renameErr, os.ErrNotExist) {
		return renameErr
	}
	if err := copyFile(from, to); err != nil {
		return errors.Join(renameErr, err)
	}
	return os.Remove(from)
}

func copyFile(from, to string) (err error) {
	src, err := os.Open(from) // #nosec G304 -- both paths are the choice of the caller
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, src.Close()) }()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return &os.PathError{Op: "copy", Path: from, Err: errors.ErrUnsupported}
	}
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm()) // #nosec G304
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	return errors.Join(err, dst.Close())
}
