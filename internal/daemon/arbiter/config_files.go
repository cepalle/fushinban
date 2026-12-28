// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

const maxSymlinkDepth = 40

var (
	errInvalidConfigPath  = errors.New("invalid config file path")
	errConfigFileNotFound = errors.New("config file not found")
	errConfigValidation   = errors.New("config validation failed")
	errReadOnlyConfig     = errors.New("arbiter config is read-only")
	errNotActiveLeader    = errors.New("arbiter is not the active leader")
	errConfigConflict     = errors.New("config file version conflict")
)

// syncCanonicalConfigOnTakeover runs when this Arbiter acquires leadership.
// If the canonical store contains files, they are materialized to local ConfigDir
// and reloaded; if empty, local ConfigDir files are seeded into the store.
func (d *Daemon) syncCanonicalConfigOnTakeover(ctx context.Context) error {
	if d.canonicalStore == nil {
		return nil
	}
	files, err := d.canonicalStore.ListCanonicalConfigFiles(ctx)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		d.fileMu.Lock()
		defer d.fileMu.Unlock()
		return d.seedCanonicalConfigLocked(ctx)
	}
	if d.opts.ReadOnlyConfig {
		return nil
	}

	d.fileMu.Lock()
	defer d.fileMu.Unlock()

	if err := os.MkdirAll(d.opts.ConfigDir, 0o750); err != nil {
		return err
	}
	changed, err := materializeCanonicalFiles(d.opts.ConfigDir, files, d.syncedCanonical, d.loadDir)
	if err != nil {
		return err
	}
	if changed {
		if _, err := d.reloadLocked(true); err != nil {
			return err
		}
	}
	return nil
}

func (d *Daemon) seedCanonicalConfigLocked(ctx context.Context) error {
	entries, err := listConfigFilesLocked(d.opts.ConfigDir, true)
	if err != nil {
		return err
	}
	now := d.clk.Now().UTC()
	for _, entry := range entries {
		cf := store.CanonicalConfigFile{
			Path:      entry.Path,
			Content:   entry.Content,
			SHA256:    entry.SHA256,
			UpdatedBy: d.opts.Name,
			UpdatedAt: now,
		}
		if _, err := d.canonicalStore.PutCanonicalConfigFile(ctx, cf, ""); err != nil {
			if errors.Is(err, store.ErrConflict) {
				continue
			}
			return err
		}
		d.syncedCanonical[entry.Path] = true
	}
	return nil
}

// materializeCanonicalFiles writes canonical store .cfg files into baseDir and
// safely prunes deleted canonical files without wiping non-canonical local base files.
func materializeCanonicalFiles(
	baseDir string,
	files []store.CanonicalConfigFile,
	tracked map[string]bool,
	loadFn func(string) (*config.CompiledConfig, config.ValidationResult, error),
) (bool, error) {
	canonicalSet := make(map[string]store.CanonicalConfigFile, len(files))
	canonicalTargets := make(map[string]string, len(files))
	for _, f := range files {
		cleaned, absTarget, err := confineConfigPath(baseDir, f.Path)
		if err != nil {
			return false, fmt.Errorf("canonical config path %q: %w", f.Path, err)
		}
		canonicalSet[cleaned] = f
		canonicalTargets[cleaned] = absTarget
	}

	// Determine whether canonicalSet is a complete standalone config set (so stale
	// local .cfg files absent from canonicalSet can be safely pruned on takeover).
	pruneUntracked := false
	if loadFn != nil && len(canonicalSet) > 0 {
		if stageDir, err := os.MkdirTemp("", "shinken-canonical-check-*"); err == nil {
			okStage := true
			for cleaned, f := range canonicalSet {
				dst := filepath.Join(stageDir, filepath.FromSlash(cleaned))
				if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
					okStage = false
					break
				}
				if err := os.WriteFile(dst, []byte(f.Content), 0o600); err != nil {
					okStage = false
					break
				}
			}
			if okStage {
				if absBase, err := filepath.Abs(baseDir); err == nil {
					if rwErr := rewriteStagingExternalIncludes(absBase, stageDir); rwErr != nil {
						okStage = false
					}
				}
			}
			if okStage {
				if _, val, loadErr := loadFn(stageDir); loadErr == nil && val.Valid {
					pruneUntracked = true
				}
			}
			_ = os.RemoveAll(stageDir)
		}
	}

	changed := false
	paths := make([]string, 0, len(canonicalSet))
	for p := range canonicalSet {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	for _, cleaned := range paths {
		f := canonicalSet[cleaned]
		absTarget := canonicalTargets[cleaned]
		wantBytes := []byte(f.Content)
		wantSHA := sha256Hex(wantBytes)

		existing, readErr := os.ReadFile(absTarget)
		if readErr != nil || sha256Hex(existing) != wantSHA {
			if err := writeFileAtomic(absTarget, wantBytes); err != nil {
				return changed, err
			}
			changed = true
		}
		if tracked != nil {
			tracked[cleaned] = true
		}
	}

	// Remove local .cfg files that were deleted from CanonicalConfigStore.
	localEntries, err := listConfigFilesLocked(baseDir, false)
	if err == nil {
		for _, le := range localEntries {
			if _, exists := canonicalSet[le.Path]; exists {
				continue
			}
			wasTracked := tracked != nil && tracked[le.Path]
			if !pruneUntracked && !wasTracked {
				continue
			}
			_, absTarget, cerr := confineConfigPath(baseDir, le.Path)
			if cerr != nil {
				continue
			}
			if err := os.Remove(absTarget); err == nil {
				changed = true
			}
			if tracked != nil {
				delete(tracked, le.Path)
			}
		}
	}

	return changed, nil
}

// ListConfigFiles lists all .cfg files recursively under ConfigDir sorted by relative forward-slash path.
func (d *Daemon) ListConfigFiles() ([]domain.ConfigFileEntry, error) {
	d.fileMu.RLock()
	defer d.fileMu.RUnlock()
	return listConfigFilesLocked(d.opts.ConfigDir, false)
}

func listConfigFilesLocked(configDir string, includeContent bool) ([]domain.ConfigFileEntry, error) {
	absBase, err := filepath.Abs(configDir)
	if err != nil {
		return nil, err
	}
	files := make([]domain.ConfigFileEntry, 0)
	err = filepath.WalkDir(absBase, func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".cfg") {
			return nil
		}
		rel, err := filepath.Rel(absBase, p)
		if err != nil {
			return err
		}
		cleaned, absTarget, err := confineConfigPath(configDir, filepath.ToSlash(rel))
		if err != nil {
			// Skip symlinks that escape ConfigDir instead of leaking external files.
			return nil //nolint:nilerr // intentionally skip escaping/invalid .cfg entries during walk
		}
		info, err := os.Stat(absTarget)
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		data, err := os.ReadFile(absTarget) // #nosec G122 -- absTarget is symlink-confined inside ConfigDir by confineConfigPath
		if err != nil {
			return err
		}
		item := domain.ConfigFileEntry{
			Path:      cleaned,
			SHA256:    sha256Hex(data),
			Size:      info.Size(),
			UpdatedAt: info.ModTime().UTC(),
		}
		if includeContent {
			item.Content = textenc.DecodeBytes(data)
		}
		files = append(files, item)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

// GetConfigFile reads a single .cfg file confined inside ConfigDir.
func (d *Daemon) GetConfigFile(relPath string) (*domain.ConfigFileEntry, error) {
	d.fileMu.RLock()
	defer d.fileMu.RUnlock()

	cleaned, absTarget, err := confineConfigPath(d.opts.ConfigDir, relPath)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absTarget) // #nosec G703 -- absTarget is symlink-confined inside ConfigDir by confineConfigPath
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", errConfigFileNotFound, cleaned)
		}
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%w: %s is a directory", errInvalidConfigPath, cleaned)
	}
	data, err := os.ReadFile(absTarget) // #nosec G703 -- absTarget is symlink-confined inside ConfigDir by confineConfigPath
	if err != nil {
		return nil, err
	}
	return &domain.ConfigFileEntry{
		Path:      cleaned,
		Content:   textenc.DecodeBytes(data),
		SHA256:    sha256Hex(data),
		Size:      info.Size(),
		UpdatedAt: info.ModTime().UTC(),
	}, nil
}

// SaveConfigFile validates a new/updated .cfg file in an isolated staging copy of
// ConfigDir before atomically writing to disk and triggering hot reload.
func (d *Daemon) SaveConfigFile(ctx context.Context, req rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error) {
	if d.opts.ReadOnlyConfig {
		return rpc.SaveConfigFileResponse{OK: false, Path: req.Path, Message: errReadOnlyConfig.Error()}, errReadOnlyConfig
	}
	if !d.Active() {
		return rpc.SaveConfigFileResponse{OK: false, Path: req.Path, Message: errNotActiveLeader.Error()}, errNotActiveLeader
	}

	cleaned, absTarget, err := confineConfigPath(d.opts.ConfigDir, req.Path)
	if err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: req.Path, Message: err.Error()}, err
	}

	saveResp, err := d.saveConfigFileLocked(ctx, cleaned, absTarget, req)
	if err != nil {
		return saveResp, err
	}

	recCtx, cancel := detachReconcileContext(ctx)
	defer cancel()
	d.Reconcile(recCtx)
	return saveResp, nil
}

func (d *Daemon) saveConfigFileLocked(ctx context.Context, cleaned, absTarget string, req rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error) {
	d.fileMu.Lock()
	defer d.fileMu.Unlock()

	if !d.Active() {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: errNotActiveLeader.Error()}, errNotActiveLeader
	}

	var (
		existed         bool
		prevBytes       []byte
		previousContent string
		prevSHA         string
	)
	if b, readErr := os.ReadFile(absTarget); readErr == nil {
		existed = true
		prevBytes = b
		previousContent = textenc.DecodeBytes(b)
		prevSHA = sha256Hex(b)
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: readErr.Error()}, readErr
	}

	expectedSHA := strings.TrimSpace(req.ExpectedSHA256)
	if expectedSHA != "" && expectedSHA != "*" {
		if !existed || !strings.EqualFold(prevSHA, expectedSHA) {
			err := fmt.Errorf("%w: expected sha256 %s, current %s", errConfigConflict, expectedSHA, prevSHA)
			return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
		}
	}

	stagingDir, err := os.MkdirTemp("", "shinken-cfg-stage-*")
	if err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}
	defer func() { _ = os.RemoveAll(stagingDir) }()

	absBase, err := filepath.Abs(d.opts.ConfigDir)
	if err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}
	if err := copyDirContents(absBase, stagingDir); err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}

	newBytes := []byte(req.Content)
	newSHA := sha256Hex(newBytes)

	stagedTarget := filepath.Join(stagingDir, filepath.FromSlash(cleaned))
	if err := os.MkdirAll(filepath.Dir(stagedTarget), 0o750); err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}
	if err := os.WriteFile(stagedTarget, newBytes, 0o600); err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}
	if err := rewriteStagingExternalIncludes(absBase, stagingDir); err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}

	if _, val, loadErr := d.loadDir(stagingDir); loadErr != nil || !val.Valid {
		msg := "configuration validation failed"
		if loadErr != nil {
			msg = loadErr.Error()
		} else if len(val.Errors) > 0 {
			msg = val.Errors[0].Message
		}
		return rpc.SaveConfigFileResponse{
			OK:      false,
			Path:    cleaned,
			Message: msg,
		}, fmt.Errorf("%w: %s", errConfigValidation, msg)
	}

	wroteCanonical := false
	if d.canonicalStore != nil {
		author := strings.TrimSpace(req.Author)
		if author == "" {
			author = d.opts.Name
		}
		cf := store.CanonicalConfigFile{
			Path:      cleaned,
			Content:   req.Content,
			SHA256:    newSHA,
			UpdatedBy: author,
			UpdatedAt: d.clk.Now().UTC(),
		}
		storeExpected := expectedSHA
		if storeExpected == "*" {
			storeExpected = ""
		}
		if _, putErr := d.canonicalStore.PutCanonicalConfigFile(ctx, cf, storeExpected); putErr != nil {
			if errors.Is(putErr, store.ErrConflict) {
				err := fmt.Errorf("%w: %w", errConfigConflict, putErr)
				return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
			}
			return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: putErr.Error()}, putErr
		}
		wroteCanonical = true
	}

	rollbackCanonical := func() {
		if !wroteCanonical || d.canonicalStore == nil {
			return
		}
		rbCtx, rbCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer rbCancel()
		if existed {
			if _, rbErr := d.canonicalStore.PutCanonicalConfigFile(rbCtx, store.CanonicalConfigFile{
				Path:      cleaned,
				Content:   previousContent,
				SHA256:    prevSHA,
				UpdatedBy: d.opts.Name,
				UpdatedAt: d.clk.Now().UTC(),
			}, ""); rbErr != nil {
				d.logger.Error("failed to rollback canonical config file", "path", cleaned, "err", rbErr)
			}
		} else {
			if rbErr := d.canonicalStore.DeleteCanonicalConfigFile(rbCtx, cleaned); rbErr != nil && !errors.Is(rbErr, store.ErrNotFound) {
				d.logger.Error("failed to delete rolled-back canonical config file", "path", cleaned, "err", rbErr)
			}
		}
	}

	if err := writeFileAtomic(absTarget, newBytes); err != nil {
		rollbackCanonical()
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}

	reloadResp, reloadErr := d.reloadLocked(true)
	if reloadErr != nil {
		// Roll back both disk file and canonical store so failed reload never leaves
		// diverged/unloaded files persisted on disk or in shared storage.
		if existed {
			if rbErr := writeFileAtomic(absTarget, prevBytes); rbErr != nil {
				d.logger.Error("failed to rollback config file on disk after reload failure", "path", cleaned, "err", rbErr)
			}
		} else {
			if rbErr := os.Remove(absTarget); rbErr != nil && !errors.Is(rbErr, os.ErrNotExist) {
				d.logger.Error("failed to remove newly created config file after reload failure", "path", cleaned, "err", rbErr)
			}
		}
		rollbackCanonical()
		return rpc.SaveConfigFileResponse{
			OK:              false,
			Path:            cleaned,
			SHA256:          newSHA,
			PreviousContent: previousContent,
			Message:         reloadErr.Error(),
		}, reloadErr
	}

	if wroteCanonical {
		d.syncedCanonical[cleaned] = true
	}

	return rpc.SaveConfigFileResponse{
		OK:              true,
		Path:            cleaned,
		SHA256:          newSHA,
		PreviousContent: previousContent,
		ConfigHash:      reloadResp.ConfigHash,
		Message:         reloadResp.Message,
	}, nil
}

// DeleteConfigFile validates removing a .cfg file inside an isolated staging copy
// before deleting from ConfigDir and triggering hot reload.
func (d *Daemon) DeleteConfigFile(ctx context.Context, relPath string) (rpc.ReloadResponse, error) {
	if d.opts.ReadOnlyConfig {
		return rpc.ReloadResponse{OK: false, Message: errReadOnlyConfig.Error()}, errReadOnlyConfig
	}
	if !d.Active() {
		return rpc.ReloadResponse{OK: false, Message: errNotActiveLeader.Error()}, errNotActiveLeader
	}

	cleaned, absTarget, err := confineConfigPath(d.opts.ConfigDir, relPath)
	if err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	if strings.EqualFold(cleaned, "shinken.cfg") {
		err := fmt.Errorf("%w: cannot delete shinken.cfg", errInvalidConfigPath)
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}

	reloadResp, err := d.deleteConfigFileLocked(ctx, cleaned, absTarget)
	if err != nil {
		return reloadResp, err
	}

	recCtx, cancel := detachReconcileContext(ctx)
	defer cancel()
	d.Reconcile(recCtx)
	return reloadResp, nil
}

func (d *Daemon) deleteConfigFileLocked(ctx context.Context, cleaned, absTarget string) (rpc.ReloadResponse, error) {
	d.fileMu.Lock()
	defer d.fileMu.Unlock()

	if !d.Active() {
		return rpc.ReloadResponse{OK: false, Message: errNotActiveLeader.Error()}, errNotActiveLeader
	}

	prevBytes, err := os.ReadFile(absTarget) // #nosec G703 -- absTarget is symlink-confined inside ConfigDir by confineConfigPath
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			notFound := fmt.Errorf("%w: %s", errConfigFileNotFound, cleaned)
			return rpc.ReloadResponse{OK: false, Message: notFound.Error()}, notFound
		}
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}

	stagingDir, err := os.MkdirTemp("", "shinken-cfg-stage-*")
	if err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	defer func() { _ = os.RemoveAll(stagingDir) }()

	absBase, err := filepath.Abs(d.opts.ConfigDir)
	if err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	if err := copyDirContents(absBase, stagingDir); err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}

	stagedTarget := filepath.Join(stagingDir, filepath.FromSlash(cleaned))
	if err := os.Remove(stagedTarget); err != nil { // #nosec G703 -- stagedTarget is confined inside ephemeral stagingDir via cleaned relative path
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	if err := rewriteStagingExternalIncludes(absBase, stagingDir); err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}

	if _, val, loadErr := d.loadDir(stagingDir); loadErr != nil || !val.Valid {
		msg := "configuration validation failed"
		if loadErr != nil {
			msg = loadErr.Error()
		} else if len(val.Errors) > 0 {
			msg = val.Errors[0].Message
		}
		return rpc.ReloadResponse{OK: false, Message: msg}, fmt.Errorf("%w: %s", errConfigValidation, msg)
	}

	deletedCanonical := false
	if d.canonicalStore != nil {
		if delErr := d.canonicalStore.DeleteCanonicalConfigFile(ctx, cleaned); delErr != nil && !errors.Is(delErr, store.ErrNotFound) {
			return rpc.ReloadResponse{OK: false, Message: delErr.Error()}, delErr
		}
		deletedCanonical = true
	}

	rollbackCanonical := func() {
		if !deletedCanonical || d.canonicalStore == nil {
			return
		}
		rbCtx, rbCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer rbCancel()
		if _, rbErr := d.canonicalStore.PutCanonicalConfigFile(rbCtx, store.CanonicalConfigFile{
			Path:      cleaned,
			Content:   textenc.DecodeBytes(prevBytes),
			SHA256:    sha256Hex(prevBytes),
			UpdatedBy: d.opts.Name,
			UpdatedAt: d.clk.Now().UTC(),
		}, ""); rbErr != nil {
			d.logger.Error("failed to restore canonical config file after delete failure", "path", cleaned, "err", rbErr)
		}
	}

	if err := os.Remove(absTarget); err != nil { // #nosec G703 -- absTarget is symlink-confined inside ConfigDir by confineConfigPath
		rollbackCanonical()
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}

	reloadResp, reloadErr := d.reloadLocked(true)
	if reloadErr != nil {
		if rbErr := writeFileAtomic(absTarget, prevBytes); rbErr != nil {
			d.logger.Error("failed to restore deleted config file on disk after reload failure", "path", cleaned, "err", rbErr)
		}
		rollbackCanonical()
		return rpc.ReloadResponse{OK: false, Message: reloadErr.Error()}, reloadErr
	}

	if deletedCanonical {
		delete(d.syncedCanonical, cleaned)
	}

	return reloadResp, nil
}

func confineConfigPath(baseDir, rel string) (string, string, error) {
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" {
		return "", "", fmt.Errorf("%w: path is required", errInvalidConfigPath)
	}
	if filepath.IsAbs(trimmed) || filepath.VolumeName(trimmed) != "" || strings.Contains(trimmed, ":") {
		return "", "", fmt.Errorf("%w: absolute paths are not allowed", errInvalidConfigPath)
	}
	norm := strings.ReplaceAll(trimmed, "\\", "/")
	if strings.HasPrefix(norm, "/") {
		return "", "", fmt.Errorf("%w: absolute paths are not allowed", errInvalidConfigPath)
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return "", "", fmt.Errorf("%w: path traversal is not allowed", errInvalidConfigPath)
		}
	}
	cleaned := path.Clean(norm)
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", "", fmt.Errorf("%w: invalid relative path %q", errInvalidConfigPath, rel)
	}
	if !strings.HasSuffix(strings.ToLower(cleaned), ".cfg") {
		return "", "", fmt.Errorf("%w: only .cfg files are permitted", errInvalidConfigPath)
	}

	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", "", err
	}
	absTarget := filepath.Join(absBase, filepath.FromSlash(cleaned))
	relCheck, err := filepath.Rel(absBase, absTarget)
	if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
		return "", "", fmt.Errorf("%w: path escapes config directory", errInvalidConfigPath)
	}

	// Resolve symlinks and Windows junctions on absBase and absTarget (or deepest
	// existing ancestor, including dangling symlinks) to prevent escape out of ConfigDir.
	resolvedBase, err := evalSymlinksWithMissingTail(absBase, 0)
	if err != nil {
		return "", "", fmt.Errorf("%w: resolve config directory: %w", errInvalidConfigPath, err)
	}
	resolvedBase = filepath.Clean(resolvedBase)

	resolvedTarget, err := evalSymlinksWithMissingTail(absTarget, 0)
	if err != nil {
		return "", "", fmt.Errorf("%w: resolve config target: %w", errInvalidConfigPath, err)
	}

	relResolved, err := filepath.Rel(resolvedBase, resolvedTarget)
	if err != nil || relResolved == "." || relResolved == ".." ||
		strings.HasPrefix(relResolved, ".."+string(filepath.Separator)) ||
		filepath.IsAbs(relResolved) {
		return "", "", fmt.Errorf("%w: symlink escapes config directory", errInvalidConfigPath)
	}
	return cleaned, absTarget, nil
}

// isLinkOrReparse reports whether mode indicates a symlink or irregular reparse point
// (such as a Windows NTFS directory junction under Go 1.23+ winsymlink=1).
func isLinkOrReparse(mode fs.FileMode) bool {
	return mode&os.ModeSymlink != 0 || mode&os.ModeIrregular != 0
}

// evalSymlinksWithMissingTail resolves symlinks and Windows directory junctions on
// target; if target (or intermediate components) do not exist yet, it resolves the
// deepest existing ancestor (following dangling links too) and rejoins the tail.
func evalSymlinksWithMissingTail(target string, depth int) (string, error) {
	if depth > maxSymlinkDepth {
		return "", errors.New("too many symlink levels")
	}
	cur := filepath.Clean(target)
	var tail []string
	for {
		if _, err := os.Lstat(cur); err == nil { // #nosec G703 -- evalSymlinksWithMissingTail inspects ancestors to enforce symlink confinement
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", os.ErrNotExist
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}

	// Collect prefixes from root down to cur so nested symlinks/junctions are
	// expanded in kernel resolution order.
	var prefixes []string
	for p := cur; ; {
		prefixes = append(prefixes, p)
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	for i := len(prefixes) - 1; i >= 0; i-- {
		p := prefixes[i]
		fi, err := os.Lstat(p) // #nosec G703 -- evalSymlinksWithMissingTail inspects prefix components for symlink/junction escape
		if err != nil {
			return "", err
		}
		if !isLinkOrReparse(fi.Mode()) {
			continue
		}
		linkTarget, rerr := os.Readlink(p)
		if rerr != nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				return "", rerr
			}
			// Non-link irregular file (e.g. FIFO/device); not a reparse link.
			continue
		}
		if !filepath.IsAbs(linkTarget) {
			linkTarget = filepath.Join(filepath.Dir(p), linkTarget)
		}
		next := linkTarget
		// Append remaining path segments below p (prefixes[i-1]..prefixes[0]) plus missing tail.
		for j := i - 1; j >= 0; j-- {
			next = filepath.Join(next, filepath.Base(prefixes[j]))
		}
		for j := len(tail) - 1; j >= 0; j-- {
			next = filepath.Join(next, tail[j])
		}
		return evalSymlinksWithMissingTail(next, depth+1)
	}

	resolved, err := filepath.EvalSymlinks(cur)
	if err != nil {
		return "", err
	}
	res := resolved
	for i := len(tail) - 1; i >= 0; i-- {
		res = filepath.Join(res, tail[i])
	}
	return filepath.Clean(res), nil
}

func copyDirContents(srcDir, dstDir string) error {
	absSrc, err := filepath.Abs(srcDir)
	if err != nil {
		return err
	}
	resolvedSrc, err := evalSymlinksWithMissingTail(absSrc, 0)
	if err != nil {
		return err
	}
	resolvedSrc = filepath.Clean(resolvedSrc)

	return filepath.WalkDir(absSrc, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(absSrc, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dstDir, rel)
		srcFile := p
		if isLinkOrReparse(entry.Type()) {
			isLink := entry.Type()&os.ModeSymlink != 0
			if !isLink {
				if _, rerr := os.Readlink(p); rerr == nil {
					isLink = true
				}
			}
			if isLink {
				resolved, rerr := evalSymlinksWithMissingTail(p, 0)
				if rerr != nil {
					return fmt.Errorf("%w: invalid symlink %s: %w", errInvalidConfigPath, rel, rerr)
				}
				relCheck, relErr := filepath.Rel(resolvedSrc, resolved)
				if relErr != nil || relCheck == ".." ||
					strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) ||
					filepath.IsAbs(relCheck) {
					return fmt.Errorf("%w: symlink %s escapes config directory", errInvalidConfigPath, rel)
				}
				info, statErr := os.Stat(resolved)
				if statErr != nil {
					return fmt.Errorf("%w: unreadable symlink %s: %w", errInvalidConfigPath, rel, statErr)
				}
				if info.IsDir() {
					return filepath.SkipDir
				}
				if !info.Mode().IsRegular() {
					return nil
				}
				srcFile = resolved
			} else if entry.IsDir() {
				return os.MkdirAll(target, 0o750)
			} else {
				return nil
			}
		} else if entry.IsDir() {
			return os.MkdirAll(target, 0o750)
		} else if !entry.Type().IsRegular() {
			return nil
		}

		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return err
		}
		src, err := os.Open(srcFile) // #nosec G122 -- srcFile is symlink-verified inside resolvedSrc before opening
		if err != nil {
			return err
		}
		defer func() { _ = src.Close() }()
		dst, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(dst, src); err != nil {
			_ = dst.Close()
			return err
		}
		return dst.Close()
	})
}

// rewriteStagingExternalIncludes resolves relative "../" cfg_file/cfg_dir/resource_file
// references in the staged shinken.cfg against absBaseDir so validation works for layouts
// like configs/cluster referencing ../demo/*.cfg while still reading local files from stagingDir.
func rewriteStagingExternalIncludes(absBaseDir, stagingDir string) error {
	mainCfg := filepath.Join(stagingDir, "shinken.cfg")
	data, err := os.ReadFile(mainCfg)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	lines := strings.Split(textenc.DecodeBytes(data), "\n")
	changed := false
	for i, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		eq := strings.IndexByte(trimmed, '=')
		if eq <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(trimmed[:eq]))
		if k != "cfg_file" && k != "cfg_dir" && k != "resource_file" {
			continue
		}
		v := strings.TrimSpace(trimmed[eq+1:])
		if v == "" || filepath.IsAbs(v) {
			continue
		}
		normV := path.Clean(strings.ReplaceAll(v, "\\", "/"))
		if normV == ".." || strings.HasPrefix(normV, "../") {
			resolved := filepath.Join(absBaseDir, filepath.FromSlash(v))
			lines[i] = trimmed[:eq+1] + resolved
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return os.WriteFile(mainCfg, []byte(strings.Join(lines, "\n")), 0o600) // #nosec G703 -- mainCfg is fixed shinken.cfg inside ephemeral stagingDir
}

func writeFileAtomic(dstPath string, data []byte) error {
	dir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dir, 0o750); err != nil { // #nosec G703 -- dir is parent of symlink-confined dstPath validated by confineConfigPath
		return err
	}
	tmp, err := os.CreateTemp(dir, ".shinken-cfg-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName) // #nosec G703 -- tmpName was created by os.CreateTemp in validated config dir
		}
	}()
	if _, err := tmp.Write(data); err != nil {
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
	if err := os.Rename(tmpName, dstPath); err != nil { // #nosec G703 -- dstPath is symlink-confined inside ConfigDir by confineConfigPath
		return err
	}
	cleanup = false
	// Fsync parent directory for rename durability on POSIX filesystems; ignore
	// unsupported directory-fsync errors (e.g. Windows).
	if dirFile, err := os.Open(dir); err == nil { // #nosec G703 -- dir is parent of confined config destination path
		_ = dirFile.Sync() //nolint:errcheck // best-effort directory fsync (unsupported on Windows)
		_ = dirFile.Close()
	}
	return nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
