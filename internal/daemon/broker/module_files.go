// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/fsutil"
)

const defaultModuleMaxBytes = int64(64 << 20) // size at which an append-only file is rotated

// outputFile is a file that a module writes, reached through its directory only.
type outputFile struct {
	root *os.Root
	base string
	perm os.FileMode
}

func openOutputFile(cfg map[string]any, modName string) (outputFile, error) {
	perm, err := cfgPerm(cfg, 0o640)
	if err != nil {
		return outputFile{}, err
	}
	root, base, err := openConfinedPath(cfgString(cfg, "path"), modName)
	return outputFile{root: root, base: base, perm: perm}, err
}

// cfgPerm returns who may read and write the file of a module, given as in "0644".
func cfgPerm(cfg map[string]any, def os.FileMode) (os.FileMode, error) {
	raw := cfgString(cfg, "permissions")
	if raw == "" {
		return def, nil
	}
	perm, err := strconv.ParseUint(raw, 8, 32)
	if err != nil || perm > 0o777 {
		return 0, fmt.Errorf("invalid permissions %q (expected something like 0644)", raw)
	}
	return os.FileMode(perm), nil
}

// moduleVersion returns the name of the program to write in files.
func moduleVersion(cfg map[string]any) string {
	return cmp.Or(cfgString(cfg, "version"), "shinken-go")
}

func (f *outputFile) replace(data []byte) error {
	if f.root == nil {
		return errors.New("output file is not open")
	}
	if err := fsutil.WriteFileAtomicInRoot(f.root, f.base, data, f.perm); err != nil {
		return fmt.Errorf("write %s: %w", f.base, err)
	}
	return nil
}

func (f *outputFile) close() error {
	if f.root == nil {
		return nil
	}
	root := f.root
	f.root = nil
	return root.Close()
}

func openConfinedPath(rawPath, modName string) (*os.Root, string, error) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return nil, "", fmt.Errorf("%s broker module requires config key \"path\"", modName)
	}
	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		return nil, "", fmt.Errorf("%s module resolve path: %w", modName, err)
	}
	dir := filepath.Dir(absPath)
	base := filepath.Base(absPath)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return nil, "", fmt.Errorf("%s module invalid file path %q", modName, rawPath)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, "", fmt.Errorf("%s module mkdir %s: %w", modName, dir, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", fmt.Errorf("%s module open root %s: %w", modName, dir, err)
	}
	return root, base, nil
}

func cfgLookup(cfg map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		if v, ok := cfg[k]; ok {
			return v, true
		}
		for ck, cv := range cfg {
			if strings.EqualFold(strings.TrimSpace(ck), k) {
				return cv, true
			}
		}
	}
	return nil, false
}

func cfgString(cfg map[string]any, keys ...string) string {
	v, ok := cfgLookup(cfg, keys...)
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func cfgInt64(cfg map[string]any, def int64, keys ...string) (int64, error) {
	v, ok := cfgLookup(cfg, keys...)
	if !ok || v == nil {
		return def, nil
	}
	switch n := v.(type) {
	case int:
		return int64(n), nil
	case int32:
		return int64(n), nil
	case int64:
		return n, nil
	case float64:
		return int64(n), nil
	case string:
		s := strings.TrimSpace(n)
		if s == "" {
			return def, nil
		}
		parsed, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid integer %q for %s: %w", s, keys[0], err)
		}
		return parsed, nil
	default:
		return 0, fmt.Errorf("invalid integer type %T for %s", v, keys[0])
	}
}

func cfgDuration(cfg map[string]any, def time.Duration, keys ...string) (time.Duration, error) {
	v, ok := cfgLookup(cfg, keys...)
	if !ok || v == nil {
		return def, nil
	}
	switch d := v.(type) {
	case time.Duration:
		return d, nil
	case int:
		return time.Duration(d) * time.Second, nil
	case int64:
		return time.Duration(d) * time.Second, nil
	case float64:
		return time.Duration(d * float64(time.Second)), nil
	case string:
		s := strings.TrimSpace(d)
		if s == "" {
			return def, nil
		}
		if secs, err := strconv.ParseInt(s, 10, 64); err == nil {
			return time.Duration(secs) * time.Second, nil
		}
		parsed, err := time.ParseDuration(s)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q for %s: %w", s, keys[0], err)
		}
		return parsed, nil
	default:
		return 0, fmt.Errorf("invalid duration type %T for %s", v, keys[0])
	}
}

// rotatingAppendFile writes lines inside an os.Root-confined directory,
// rotating base -> base.1 when maxBytes is exceeded.
type rotatingAppendFile struct {
	mu       sync.Mutex
	root     *os.Root
	base     string
	file     *os.File
	buf      *bufio.Writer
	size     int64
	maxBytes int64
	perm     os.FileMode
	// archives is where the files of the past go, "" to leave them in the same directory.
	archives string
	// lastWrite is when the file found at opening was last written, zero for a new one.
	lastWrite time.Time
}

func openRotatingAppendFile(cfg map[string]any, modName string, maxBytes int64) (*rotatingAppendFile, error) {
	perm, err := cfgPerm(cfg, 0o600)
	if err != nil {
		return nil, err
	}
	root, base, err := openConfinedPath(cfgString(cfg, "path"), modName)
	if err != nil {
		return nil, err
	}
	f, err := root.OpenFile(base, os.O_CREATE|os.O_WRONLY|os.O_APPEND, perm)
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("%s module open %s: %w", modName, base, err)
	}
	w := &rotatingAppendFile{
		root:     root,
		base:     base,
		file:     f,
		buf:      bufio.NewWriterSize(f, 32*1024),
		maxBytes: maxBytes,
		perm:     perm,
		archives: cfgString(cfg, "archive_dir"),
	}
	if st, serr := f.Stat(); serr == nil && st.Size() > 0 {
		w.size, w.lastWrite = st.Size(), st.ModTime()
	}
	return w, nil
}

func (w *rotatingAppendFile) writeLines(lines []string) error {
	if len(lines) == 0 {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf == nil {
		return errors.New("append file is closed")
	}
	for _, line := range lines {
		need := int64(len(line) + 1)
		if w.maxBytes > 0 && w.size > 0 && w.size+need > w.maxBytes {
			if err := w.rotateLocked(); err != nil {
				return err
			}
		}
		if _, err := w.buf.WriteString(line); err != nil {
			return err
		}
		if err := w.buf.WriteByte('\n'); err != nil {
			return err
		}
		w.size += need
	}
	return w.buf.Flush()
}

func (w *rotatingAppendFile) rotateLocked() error {
	return w.rotateToLocked(w.base + ".1")
}

// archive renames the file to "<name>.log", or to the next free name, and starts a new one.
func (w *rotatingAppendFile) archive(name string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf == nil {
		return errors.New("append file is closed")
	}
	exists := w.root.Lstat
	if w.archives != "" {
		if err := os.MkdirAll(w.archives, 0o750); err != nil {
			return err
		}
		exists = func(name string) (os.FileInfo, error) { return os.Lstat(filepath.Join(w.archives, name)) }
	}
	target := name + ".log"
	for n := 2; ; n++ {
		if _, err := exists(target); errors.Is(err, os.ErrNotExist) {
			return w.rotateToLocked(target)
		} else if err != nil {
			return err
		}
		target = fmt.Sprintf("%s-%d.log", name, n)
	}
}

func (w *rotatingAppendFile) rotateToLocked(backup string) error {
	if err := w.buf.Flush(); err != nil {
		return err
	}
	if err := w.file.Close(); err != nil {
		return err
	}
	var moveErr error
	if w.archives != "" {
		moveErr = fsutil.MoveFile(filepath.Join(w.root.Name(), w.base), filepath.Join(w.archives, backup))
	} else if moveErr = w.root.Remove(backup); moveErr == nil || errors.Is(moveErr, os.ErrNotExist) {
		moveErr = w.root.Rename(w.base, backup)
	}
	if errors.Is(moveErr, os.ErrNotExist) {
		moveErr = nil
	}
	// The same file goes on if it could not be moved.
	f, err := w.root.OpenFile(w.base, os.O_CREATE|os.O_WRONLY|os.O_APPEND, w.perm)
	if err != nil {
		w.file = nil
		w.buf = nil
		return errors.Join(moveErr, err)
	}
	w.file = f
	w.buf = bufio.NewWriterSize(f, 32*1024)
	if moveErr == nil {
		w.size = 0
	}
	return moveErr
}

func (w *rotatingAppendFile) close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var errs []error
	if w.buf != nil {
		if err := w.buf.Flush(); err != nil {
			errs = append(errs, err)
		}
		w.buf = nil
	}
	if w.file != nil {
		if err := w.file.Close(); err != nil {
			errs = append(errs, err)
		}
		w.file = nil
	}
	if w.root != nil {
		if err := w.root.Close(); err != nil {
			errs = append(errs, err)
		}
		w.root = nil
	}
	return errors.Join(errs...)
}
