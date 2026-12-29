// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"runtime"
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

type canonicalExclusions struct {
	exact     map[string]bool
	baseNames map[string]bool
}

func buildCanonicalExclusions(satellitesFile string, extra []string) canonicalExclusions {
	ex := canonicalExclusions{
		exact:     make(map[string]bool),
		baseNames: map[string]bool{"satellites.cfg": true},
	}
	if sf := strings.TrimSpace(satellitesFile); sf != "" {
		base := strings.ToLower(filepath.Base(sf))
		if base != "" && base != "." && base != string(filepath.Separator) && base != "/" {
			ex.baseNames[base] = true
		}
	}
	for _, raw := range extra {
		norm := normalizeExclusionEntry(raw)
		if norm == "" {
			continue
		}
		if strings.Contains(norm, "/") {
			ex.exact[norm] = true
		} else {
			ex.baseNames[norm] = true
		}
	}
	return ex
}

func normalizeExclusionEntry(raw string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	norm = strings.TrimLeft(norm, "/")
	if norm == "" {
		return ""
	}
	cleaned := strings.ToLower(path.Clean(norm))
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return ""
	}
	return cleaned
}

func isExcludedCanonicalPath(relPath string, ex canonicalExclusions) bool {
	norm := normalizeExclusionEntry(relPath)
	if norm == "" {
		return false
	}
	if ex.exact[norm] {
		return true
	}
	return ex.baseNames[path.Base(norm)]
}

func (d *Daemon) isExcludedCanonicalPath(relPath string) bool {
	return isExcludedCanonicalPath(relPath, d.excludedCanonical)
}

func loadDirectoryWithSatellites(dir, satFile string) (*config.CompiledConfig, config.ValidationResult, error) {
	satFile = strings.TrimSpace(satFile)
	if satFile == "" {
		return config.LoadDirectory(dir)
	}
	raw, err := config.LoadRawDirectory(dir)
	if err != nil {
		return nil, config.ValidationResult{
			Valid:  false,
			Errors: []config.ValidationIssue{{Severity: "error", Object: "config", Message: err.Error()}},
		}, err
	}
	satAbs, err := filepath.Abs(satFile)
	if err != nil {
		return nil, config.ValidationResult{
			Valid:  false,
			Errors: []config.ValidationIssue{{Severity: "error", Object: "satellites", File: satFile, Message: err.Error()}},
		}, err
	}
	satInfo, statErr := os.Stat(satAbs)
	if statErr != nil {
		err = fmt.Errorf("read satellites file %q: %w", satFile, statErr)
		return nil, config.ValidationResult{
			Valid:  false,
			Errors: []config.ValidationIssue{{Severity: "error", Object: "satellites", File: satFile, Message: err.Error()}},
		}, err
	}
	alreadyLoaded := false
	for _, loaded := range raw.Files {
		candidate := loaded
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(dir, candidate)
		}
		if fi, fiErr := os.Stat(candidate); fiErr == nil && os.SameFile(satInfo, fi) {
			alreadyLoaded = true
			break
		}
		if absLoaded, absErr := filepath.Abs(candidate); absErr == nil {
			if runtime.GOOS == "windows" {
				if strings.EqualFold(filepath.Clean(absLoaded), filepath.Clean(satAbs)) {
					alreadyLoaded = true
					break
				}
			} else if filepath.Clean(absLoaded) == filepath.Clean(satAbs) {
				alreadyLoaded = true
				break
			}
		}
	}
	if !alreadyLoaded {
		satBytes, readErr := os.ReadFile(satAbs)
		if readErr != nil {
			err = fmt.Errorf("read satellites file %q: %w", satFile, readErr)
			return nil, config.ValidationResult{
				Valid:  false,
				Errors: []config.ValidationIssue{{Severity: "error", Object: "satellites", File: satFile, Message: err.Error()}},
			}, err
		}
		satRaw, parseErr := config.ParseBytes(satAbs, satBytes)
		if parseErr != nil {
			err = fmt.Errorf("parse satellites file %q: %w", satFile, parseErr)
			return nil, config.ValidationResult{
				Valid:  false,
				Errors: []config.ValidationIssue{{Severity: "error", Object: "satellites", File: satFile, Message: err.Error()}},
			}, err
		}
		raw.Blocks = append(raw.Blocks, satRaw.Blocks...)
		raw.Files = append(raw.Files, satRaw.Files...)
	}
	return config.Compile(raw)
}

// Typed sentinel errors returned by Arbiter config-file operations.
var (
	ErrReadOnly         = errors.New("arbiter config is read-only")
	ErrConflict         = errors.New("config file version conflict")
	ErrValidation       = errors.New("config validation failed")
	ErrStoreUnavailable = errors.New("canonical config store unavailable")

	errInvalidConfigPath  = errors.New("invalid config file path")
	errConfigFileNotFound = errors.New("config file not found")
	errNotActiveLeader    = errors.New("arbiter is not the active leader")
)

// ValidationError carries structured config validation issues alongside ErrValidation.
type ValidationError struct {
	Message string
	Issues  []config.ValidationIssue
}

func (e *ValidationError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s: %s", ErrValidation.Error(), e.Message)
	}
	return ErrValidation.Error()
}

func (e *ValidationError) Unwrap() error {
	return ErrValidation
}

func newValidationError(loadErr error, val config.ValidationResult) *ValidationError {
	msg := "configuration validation failed"
	if loadErr != nil {
		msg = loadErr.Error()
	} else if len(val.Errors) > 0 {
		msg = val.Errors[0].Message
	}
	issues := make([]config.ValidationIssue, 0, len(val.Errors)+len(val.Warnings))
	issues = append(issues, val.Errors...)
	issues = append(issues, val.Warnings...)
	return &ValidationError{
		Message: msg,
		Issues:  issues,
	}
}

// syncCanonicalConfigOnTakeover runs when this Arbiter acquires leadership.
// If the canonical store contains files, they are materialized to local ConfigDir
// and reloaded; if empty and writable, local ConfigDir files are atomically seeded.
func (d *Daemon) syncCanonicalConfigOnTakeover(ctx context.Context) error {
	if d.canonicalStore == nil || d.opts.ReadOnlyConfig {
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

	d.fileMu.Lock()
	defer d.fileMu.Unlock()

	if err := os.MkdirAll(d.opts.ConfigDir, 0o750); err != nil {
		return err
	}
	changed, err := materializeCanonicalFiles(d.opts.ConfigDir, files, d.syncedCanonical, d.excludedCanonical, d.loadDir, d.logger)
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
	if d.opts.ReadOnlyConfig || d.canonicalStore == nil {
		return nil
	}
	entries, err := listConfigFilesLocked(d.opts.ConfigDir, true, d.excludedCanonical)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}
	now := d.clk.Now().UTC()
	files := make([]store.CanonicalConfigFile, 0, len(entries))
	for _, entry := range entries {
		files = append(files, store.CanonicalConfigFile{
			Path:      entry.Path,
			Content:   entry.Content,
			SHA256:    entry.SHA256,
			UpdatedBy: d.opts.Name,
			UpdatedAt: now,
		})
	}
	seeded, err := d.canonicalStore.SeedCanonicalConfigFiles(ctx, files)
	if err != nil {
		return err
	}
	if seeded {
		for _, entry := range entries {
			d.syncedCanonical[entry.Path] = true
		}
	}
	return nil
}

func (d *Daemon) syncDiskConfigToCanonicalLocked(ctx context.Context) error {
	if d.opts.ReadOnlyConfig || d.canonicalStore == nil {
		return nil
	}
	entries, err := listConfigFilesLocked(d.opts.ConfigDir, true, d.excludedCanonical)
	if err != nil {
		return err
	}
	existingList, err := d.canonicalStore.ListCanonicalConfigFiles(ctx)
	if err != nil {
		return err
	}
	existingByPath := make(map[string]store.CanonicalConfigFile, len(existingList))
	for _, f := range existingList {
		existingByPath[f.Path] = f
	}
	diskPaths := make(map[string]bool, len(entries))
	now := d.clk.Now().UTC()
	for _, entry := range entries {
		diskPaths[entry.Path] = true
		ex, exists := existingByPath[entry.Path]
		expectedSHA := ""
		if exists {
			if strings.EqualFold(ex.SHA256, entry.SHA256) {
				d.syncedCanonical[entry.Path] = true
				continue
			}
			expectedSHA = ex.SHA256
		}
		cf := store.CanonicalConfigFile{
			Path:      entry.Path,
			Content:   entry.Content,
			SHA256:    entry.SHA256,
			UpdatedBy: d.opts.Name,
			UpdatedAt: now,
		}
		if _, putErr := d.putCanonical(ctx, cf, expectedSHA); putErr != nil {
			if errors.Is(putErr, store.ErrLeaseNotHeld) {
				d.handleLostLeaseOnConfigWrite()
				return putErr
			}
			return putErr
		}
		d.syncedCanonical[entry.Path] = true
	}
	for _, ex := range existingList {
		if isExcludedCanonicalPath(ex.Path, d.excludedCanonical) || diskPaths[ex.Path] {
			continue
		}
		if delErr := d.deleteCanonical(ctx, ex.Path, ex.SHA256); delErr != nil {
			if errors.Is(delErr, store.ErrNotFound) {
				delete(d.syncedCanonical, ex.Path)
				continue
			}
			if errors.Is(delErr, store.ErrLeaseNotHeld) {
				d.handleLostLeaseOnConfigWrite()
				return delErr
			}
			return delErr
		}
		delete(d.syncedCanonical, ex.Path)
	}
	return nil
}

func (d *Daemon) putCanonical(ctx context.Context, cf store.CanonicalConfigFile, expectedSHA string) (*store.CanonicalConfigFile, error) {
	if d.leaseStore != nil {
		return d.canonicalStore.PutCanonicalConfigFileFenced(ctx, cf, expectedSHA, arbiterLeaderLeaseKey, d.LeaderEpoch())
	}
	return d.canonicalStore.PutCanonicalConfigFile(ctx, cf, expectedSHA)
}

func (d *Daemon) deleteCanonical(ctx context.Context, cleaned, expectedSHA string) error {
	if d.leaseStore != nil {
		return d.canonicalStore.DeleteCanonicalConfigFileFenced(ctx, cleaned, expectedSHA, arbiterLeaderLeaseKey, d.LeaderEpoch())
	}
	return d.canonicalStore.DeleteCanonicalConfigFile(ctx, cleaned)
}

func (d *Daemon) handleLostLeaseOnConfigWrite() {
	d.heldLease.Store(false)
	d.mu.Lock()
	d.setActiveLocked(false)
	d.clearPushedMarkersLocked()
	d.mu.Unlock()
}

// materializeCanonicalFiles writes canonical store .cfg files into baseDir using
// os.OpenRoot confinement and safely prunes deleted canonical files.
func materializeCanonicalFiles(
	baseDir string,
	files []store.CanonicalConfigFile,
	tracked map[string]bool,
	excluded canonicalExclusions,
	loadFn func(string) (*config.CompiledConfig, config.ValidationResult, error),
	logger *slog.Logger,
) (bool, error) {
	if logger == nil {
		logger = slog.Default()
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return false, err
	}
	root, err := os.OpenRoot(absBase)
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()

	resolvedBase, err := evalSymlinksWithMissingTail(absBase, 0)
	if err != nil {
		return false, fmt.Errorf("%w: resolve config directory: %w", errInvalidConfigPath, err)
	}

	canonicalSet := make(map[string]store.CanonicalConfigFile, len(files))
	for _, f := range files {
		cleaned, _, cerr := confineConfigPathWithBase(absBase, resolvedBase, f.Path)
		if cerr != nil {
			return false, fmt.Errorf("canonical config path %q: %w", f.Path, cerr)
		}
		if isExcludedCanonicalPath(cleaned, excluded) {
			continue
		}
		canonicalSet[cleaned] = f
	}

	pruneUntracked := false
	if loadFn != nil && len(canonicalSet) > 0 {
		stageDir, mkErr := os.MkdirTemp("", "shinken-canonical-check-*")
		if mkErr != nil {
			logger.Warn("failed to create canonical config staging dir; skipping untracked prune", "err", mkErr)
		} else {
			okStage := true
			stageRoot, rErr := os.OpenRoot(stageDir)
			if rErr != nil {
				logger.Warn("failed to open canonical config staging root; skipping untracked prune", "err", rErr)
				okStage = false
			} else {
				for cleaned, f := range canonicalSet {
					osRel := filepath.FromSlash(cleaned)
					osDir := filepath.Dir(osRel)
					if osDir != "." {
						if mkDirErr := stageRoot.MkdirAll(osDir, 0o750); mkDirErr != nil {
							logger.Warn("failed to mkdir in canonical staging dir; skipping untracked prune", "path", cleaned, "err", mkDirErr)
							okStage = false
							break
						}
					}
					if wErr := stageRoot.WriteFile(osRel, []byte(f.Content), 0o600); wErr != nil {
						logger.Warn("failed to write canonical staging file; skipping untracked prune", "path", cleaned, "err", wErr)
						okStage = false
						break
					}
				}
				if okStage {
					if incErr := rejectExternalStagingIncludes(absBase, stageRoot); incErr != nil {
						logger.Warn("canonical staging config references external include; skipping untracked prune", "err", incErr)
						okStage = false
					}
				}
				_ = stageRoot.Close()
			}
			if okStage {
				if _, val, loadErr := loadFn(stageDir); loadErr == nil && val.Valid {
					pruneUntracked = true
				} else if loadErr != nil {
					logger.Warn("canonical staging config failed to load; skipping untracked prune", "err", loadErr)
				}
			}
			if rmErr := os.RemoveAll(stageDir); rmErr != nil {
				logger.Warn("failed to remove canonical config staging dir", "dir", stageDir, "err", rmErr)
			}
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
		wantBytes := []byte(f.Content)
		wantSHA := sha256Hex(wantBytes)
		osRel := filepath.FromSlash(cleaned)

		existing, readErr := root.ReadFile(osRel)
		if readErr != nil || sha256Hex(existing) != wantSHA {
			if wErr := writeFileAtomicInRoot(root, cleaned, wantBytes); wErr != nil {
				return changed, wErr
			}
			changed = true
		}
		if tracked != nil {
			tracked[cleaned] = true
		}
	}

	localEntries, err := listConfigFilesLocked(absBase, false, excluded)
	if err != nil {
		logger.Warn("failed to list local config files while pruning canonical deletions", "dir", absBase, "err", err)
		return changed, nil
	}
	for _, le := range localEntries {
		if _, exists := canonicalSet[le.Path]; exists {
			continue
		}
		wasTracked := tracked != nil && tracked[le.Path]
		if !pruneUntracked && !wasTracked {
			continue
		}
		if _, _, cerr := confineConfigPathWithBase(absBase, resolvedBase, le.Path); cerr != nil {
			logger.Warn("skipping prune of unconfined local config file", "path", le.Path, "err", cerr)
			continue
		}
		if rmErr := root.Remove(filepath.FromSlash(le.Path)); rmErr != nil {
			logger.Warn("failed to remove stale local config file", "path", le.Path, "err", rmErr)
			continue
		}
		changed = true
		if tracked != nil {
			delete(tracked, le.Path)
		}
	}

	return changed, nil
}

// ListConfigFiles lists all .cfg files recursively under ConfigDir sorted by relative forward-slash path.
func (d *Daemon) ListConfigFiles() ([]domain.ConfigFileEntry, error) {
	d.fileMu.RLock()
	defer d.fileMu.RUnlock()
	return listConfigFilesLocked(d.opts.ConfigDir, false, d.excludedCanonical)
}

func listConfigFilesLocked(configDir string, includeContent bool, excluded canonicalExclusions) ([]domain.ConfigFileEntry, error) {
	absBase, err := filepath.Abs(configDir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(absBase)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	resolvedBase, err := evalSymlinksWithMissingTail(absBase, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve config directory: %w", errInvalidConfigPath, err)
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
		cleaned, _, err := confineConfigPathWithBase(absBase, resolvedBase, filepath.ToSlash(rel))
		if err != nil {
			// Skip symlinks that escape ConfigDir instead of leaking external files.
			return nil //nolint:nilerr // intentionally skip escaping/invalid .cfg entries during walk
		}
		if isExcludedCanonicalPath(cleaned, excluded) {
			return nil
		}
		osRel := filepath.FromSlash(cleaned)
		info, err := root.Stat(osRel)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
				return nil //nolint:nilerr // skip dangling or disallowed symlinks during walk
			}
			return nil //nolint:nilerr // os.Root rejected symlink escaping ConfigDir
		}
		if info.IsDir() {
			return nil
		}
		data, err := root.ReadFile(osRel)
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

// GetConfigFile reads a single .cfg file confined inside ConfigDir via os.OpenRoot.
func (d *Daemon) GetConfigFile(relPath string) (*domain.ConfigFileEntry, error) {
	d.fileMu.RLock()
	defer d.fileMu.RUnlock()

	absBase, err := filepath.Abs(d.opts.ConfigDir)
	if err != nil {
		return nil, err
	}
	cleaned, _, err := confineConfigPath(absBase, relPath)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(absBase)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	osRel := filepath.FromSlash(cleaned)
	info, err := root.Stat(osRel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", errConfigFileNotFound, cleaned)
		}
		return nil, fmt.Errorf("%w: %w", errInvalidConfigPath, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%w: %s is a directory", errInvalidConfigPath, cleaned)
	}
	data, err := root.ReadFile(osRel)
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
// ConfigDir before atomically writing to disk (confined via os.OpenRoot) and triggering hot reload.
func (d *Daemon) SaveConfigFile(ctx context.Context, req rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error) {
	if d.opts.ReadOnlyConfig {
		return rpc.SaveConfigFileResponse{OK: false, Path: req.Path, Message: ErrReadOnly.Error()}, ErrReadOnly
	}
	if !d.Active() {
		return rpc.SaveConfigFileResponse{OK: false, Path: req.Path, Message: errNotActiveLeader.Error()}, errNotActiveLeader
	}
	if req.LeaderEpoch > 0 && req.LeaderEpoch < d.LeaderEpoch() {
		err := fmt.Errorf("%w: stale leader epoch %d < %d", ErrConflict, req.LeaderEpoch, d.LeaderEpoch())
		return rpc.SaveConfigFileResponse{OK: false, Path: req.Path, Message: err.Error()}, err
	}

	absBase, err := filepath.Abs(d.opts.ConfigDir)
	if err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: req.Path, Message: err.Error()}, err
	}
	cleaned, _, err := confineConfigPath(absBase, req.Path)
	if err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: req.Path, Message: err.Error()}, err
	}
	if d.isExcludedCanonicalPath(cleaned) {
		err := fmt.Errorf("%w: %s is excluded from canonical config management", errInvalidConfigPath, cleaned)
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}

	saveResp, err := d.saveConfigFileLocked(ctx, absBase, cleaned, req)
	if err != nil {
		return saveResp, err
	}

	recCtx, cancel := detachReconcileContext(ctx)
	defer cancel()
	d.Reconcile(recCtx)
	return saveResp, nil
}

func (d *Daemon) saveConfigFileLocked(ctx context.Context, absBase, cleaned string, req rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error) {
	d.fileMu.Lock()
	defer d.fileMu.Unlock()

	if !d.Active() {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: errNotActiveLeader.Error()}, errNotActiveLeader
	}
	if req.LeaderEpoch > 0 && req.LeaderEpoch < d.LeaderEpoch() {
		err := fmt.Errorf("%w: stale leader epoch %d < %d", ErrConflict, req.LeaderEpoch, d.LeaderEpoch())
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}

	if _, _, cerr := confineConfigPath(absBase, cleaned); cerr != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: cerr.Error()}, cerr
	}
	root, err := os.OpenRoot(absBase)
	if err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}
	defer func() { _ = root.Close() }()

	osRel := filepath.FromSlash(cleaned)
	var (
		existed         bool
		prevBytes       []byte
		previousContent string
		prevSHA         string
	)
	if b, readErr := root.ReadFile(osRel); readErr == nil {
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
			err := fmt.Errorf("%w: expected sha256 %s, current %s", ErrConflict, expectedSHA, prevSHA)
			return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
		}
	}

	stagingDir, err := os.MkdirTemp("", "shinken-cfg-stage-*")
	if err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}
	defer func() { _ = os.RemoveAll(stagingDir) }()

	if err := copyDirContents(absBase, stagingDir); err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}

	stageRoot, err := os.OpenRoot(stagingDir)
	if err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}
	defer func() { _ = stageRoot.Close() }()

	newBytes := []byte(req.Content)
	newSHA := sha256Hex(newBytes)

	if osDir := filepath.Dir(osRel); osDir != "." {
		if mkErr := stageRoot.MkdirAll(osDir, 0o750); mkErr != nil {
			return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: mkErr.Error()}, mkErr
		}
	}
	if wErr := stageRoot.WriteFile(osRel, newBytes, 0o600); wErr != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: wErr.Error()}, wErr
	}
	if incErr := rejectExternalStagingIncludes(absBase, stageRoot); incErr != nil {
		vErr := &ValidationError{Message: incErr.Error()}
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: vErr.Error()}, vErr
	}

	if _, val, loadErr := d.loadDir(stagingDir); loadErr != nil || !val.Valid {
		vErr := newValidationError(loadErr, val)
		return rpc.SaveConfigFileResponse{
			OK:      false,
			Path:    cleaned,
			Message: vErr.Message,
		}, vErr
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
		if _, putErr := d.putCanonical(ctx, cf, storeExpected); putErr != nil {
			if errors.Is(putErr, store.ErrLeaseNotHeld) {
				d.handleLostLeaseOnConfigWrite()
				err := fmt.Errorf("%w: %w", ErrConflict, putErr)
				return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
			}
			if errors.Is(putErr, store.ErrConflict) {
				err := fmt.Errorf("%w: %w", ErrConflict, putErr)
				return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
			}
			err := fmt.Errorf("%w: %w", ErrStoreUnavailable, putErr)
			return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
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
			if _, rbErr := d.putCanonical(rbCtx, store.CanonicalConfigFile{
				Path:      cleaned,
				Content:   previousContent,
				SHA256:    prevSHA,
				UpdatedBy: d.opts.Name,
				UpdatedAt: d.clk.Now().UTC(),
			}, ""); rbErr != nil {
				d.logger.Error("failed to rollback canonical config file", "path", cleaned, "err", rbErr)
			}
		} else {
			if rbErr := d.deleteCanonical(rbCtx, cleaned, ""); rbErr != nil && !errors.Is(rbErr, store.ErrNotFound) {
				d.logger.Error("failed to delete rolled-back canonical config file", "path", cleaned, "err", rbErr)
			}
		}
	}

	if err := writeFileAtomicInRoot(root, cleaned, newBytes); err != nil {
		rollbackCanonical()
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}

	reloadResp, reloadErr := d.reloadLocked(true)
	if reloadErr != nil {
		if existed {
			if rbErr := writeFileAtomicInRoot(root, cleaned, prevBytes); rbErr != nil {
				d.logger.Error("failed to rollback config file on disk after reload failure", "path", cleaned, "err", rbErr)
			}
		} else {
			if rbErr := root.Remove(osRel); rbErr != nil && !errors.Is(rbErr, os.ErrNotExist) {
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
	return d.DeleteConfigFileWithRequest(ctx, rpc.DeleteConfigFileRequest{Path: relPath})
}

// DeleteConfigFileWithRequest validates removing a .cfg file with optional
// ExpectedSHA256 and LeaderEpoch fencing before deleting and hot reloading.
func (d *Daemon) DeleteConfigFileWithRequest(ctx context.Context, req rpc.DeleteConfigFileRequest) (rpc.ReloadResponse, error) {
	if d.opts.ReadOnlyConfig {
		return rpc.ReloadResponse{OK: false, Message: ErrReadOnly.Error()}, ErrReadOnly
	}
	if !d.Active() {
		return rpc.ReloadResponse{OK: false, Message: errNotActiveLeader.Error()}, errNotActiveLeader
	}
	if req.LeaderEpoch > 0 && req.LeaderEpoch < d.LeaderEpoch() {
		err := fmt.Errorf("%w: stale leader epoch %d < %d", ErrConflict, req.LeaderEpoch, d.LeaderEpoch())
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}

	absBase, err := filepath.Abs(d.opts.ConfigDir)
	if err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	cleaned, _, err := confineConfigPath(absBase, req.Path)
	if err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	if strings.EqualFold(cleaned, "shinken.cfg") {
		err := fmt.Errorf("%w: cannot delete shinken.cfg", errInvalidConfigPath)
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	if d.isExcludedCanonicalPath(cleaned) {
		err := fmt.Errorf("%w: %s is excluded from canonical config management", errInvalidConfigPath, cleaned)
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}

	reloadResp, err := d.deleteConfigFileLocked(ctx, absBase, cleaned, strings.TrimSpace(req.ExpectedSHA256), req.LeaderEpoch)
	if err != nil {
		return reloadResp, err
	}

	recCtx, cancel := detachReconcileContext(ctx)
	defer cancel()
	d.Reconcile(recCtx)
	return reloadResp, nil
}

func (d *Daemon) deleteConfigFileLocked(ctx context.Context, absBase, cleaned, expectedSHA string, reqLeaderEpoch int64) (rpc.ReloadResponse, error) {
	d.fileMu.Lock()
	defer d.fileMu.Unlock()

	if !d.Active() {
		return rpc.ReloadResponse{OK: false, Message: errNotActiveLeader.Error()}, errNotActiveLeader
	}
	if reqLeaderEpoch > 0 && reqLeaderEpoch < d.LeaderEpoch() {
		err := fmt.Errorf("%w: stale leader epoch %d < %d", ErrConflict, reqLeaderEpoch, d.LeaderEpoch())
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	if _, _, cerr := confineConfigPath(absBase, cleaned); cerr != nil {
		return rpc.ReloadResponse{OK: false, Message: cerr.Error()}, cerr
	}
	root, err := os.OpenRoot(absBase)
	if err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	defer func() { _ = root.Close() }()

	osRel := filepath.FromSlash(cleaned)
	prevBytes, err := root.ReadFile(osRel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			notFound := fmt.Errorf("%w: %s", errConfigFileNotFound, cleaned)
			return rpc.ReloadResponse{OK: false, Message: notFound.Error()}, notFound
		}
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	prevSHA := sha256Hex(prevBytes)
	if expectedSHA != "" && expectedSHA != "*" && !strings.EqualFold(prevSHA, expectedSHA) {
		conflictErr := fmt.Errorf("%w: expected sha256 %s, current %s", ErrConflict, expectedSHA, prevSHA)
		return rpc.ReloadResponse{OK: false, Message: conflictErr.Error()}, conflictErr
	}

	stagingDir, err := os.MkdirTemp("", "shinken-cfg-stage-*")
	if err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	defer func() { _ = os.RemoveAll(stagingDir) }()

	if err := copyDirContents(absBase, stagingDir); err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	stageRoot, err := os.OpenRoot(stagingDir)
	if err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	defer func() { _ = stageRoot.Close() }()

	if err := stageRoot.Remove(osRel); err != nil {
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	if incErr := rejectExternalStagingIncludes(absBase, stageRoot); incErr != nil {
		vErr := &ValidationError{Message: incErr.Error()}
		return rpc.ReloadResponse{OK: false, Message: vErr.Message}, vErr
	}

	if _, val, loadErr := d.loadDir(stagingDir); loadErr != nil || !val.Valid {
		vErr := newValidationError(loadErr, val)
		return rpc.ReloadResponse{OK: false, Message: vErr.Message}, vErr
	}

	deletedCanonical := false
	if d.canonicalStore != nil {
		storeExpected := expectedSHA
		if storeExpected == "*" {
			storeExpected = ""
		}
		if delErr := d.deleteCanonical(ctx, cleaned, storeExpected); delErr != nil && !errors.Is(delErr, store.ErrNotFound) {
			if errors.Is(delErr, store.ErrLeaseNotHeld) {
				d.handleLostLeaseOnConfigWrite()
				conflictErr := fmt.Errorf("%w: %w", ErrConflict, delErr)
				return rpc.ReloadResponse{OK: false, Message: conflictErr.Error()}, conflictErr
			}
			if errors.Is(delErr, store.ErrConflict) {
				conflictErr := fmt.Errorf("%w: %w", ErrConflict, delErr)
				return rpc.ReloadResponse{OK: false, Message: conflictErr.Error()}, conflictErr
			}
			storeErr := fmt.Errorf("%w: %w", ErrStoreUnavailable, delErr)
			return rpc.ReloadResponse{OK: false, Message: storeErr.Error()}, storeErr
		}
		deletedCanonical = true
	}

	rollbackCanonical := func() {
		if !deletedCanonical || d.canonicalStore == nil {
			return
		}
		rbCtx, rbCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer rbCancel()
		if _, rbErr := d.putCanonical(rbCtx, store.CanonicalConfigFile{
			Path:      cleaned,
			Content:   textenc.DecodeBytes(prevBytes),
			SHA256:    prevSHA,
			UpdatedBy: d.opts.Name,
			UpdatedAt: d.clk.Now().UTC(),
		}, ""); rbErr != nil {
			d.logger.Error("failed to restore canonical config file after delete failure", "path", cleaned, "err", rbErr)
		}
	}

	if err := root.Remove(osRel); err != nil {
		rollbackCanonical()
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}

	reloadResp, reloadErr := d.reloadLocked(true)
	if reloadErr != nil {
		if rbErr := writeFileAtomicInRoot(root, cleaned, prevBytes); rbErr != nil {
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

func isWithinBase(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func confineConfigPath(baseDir, rel string) (string, string, error) {
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", "", err
	}
	resolvedBase, err := evalSymlinksWithMissingTail(absBase, 0)
	if err != nil {
		return "", "", fmt.Errorf("%w: resolve config directory: %w", errInvalidConfigPath, err)
	}
	return confineConfigPathWithBase(absBase, resolvedBase, rel)
}

func confineConfigPathWithBase(absBase, resolvedBase, rel string) (string, string, error) {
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

	absTarget := filepath.Join(absBase, filepath.FromSlash(cleaned))
	if !isWithinBase(absBase, absTarget) || strings.EqualFold(filepath.Clean(absBase), filepath.Clean(absTarget)) {
		return "", "", fmt.Errorf("%w: path escapes config directory", errInvalidConfigPath)
	}

	// Also verify resolved symlinks / NTFS directory junctions stay inside baseDir
	// (including missing leaf tails or dangling links before os.OpenRoot is used).
	resolvedTarget, err := evalSymlinksWithMissingTail(absTarget, 0)
	if err != nil {
		return "", "", fmt.Errorf("%w: resolve config target: %w", errInvalidConfigPath, err)
	}
	if runtime.GOOS == "windows" {
		if !isWithinBase(strings.ToLower(resolvedBase), strings.ToLower(resolvedTarget)) ||
			strings.EqualFold(filepath.Clean(resolvedBase), filepath.Clean(resolvedTarget)) {
			return "", "", fmt.Errorf("%w: symlink escapes config directory", errInvalidConfigPath)
		}
	} else if !isWithinBase(resolvedBase, resolvedTarget) || filepath.Clean(resolvedBase) == filepath.Clean(resolvedTarget) {
		return "", "", fmt.Errorf("%w: symlink escapes config directory", errInvalidConfigPath)
	}
	return cleaned, absTarget, nil
}

func isLinkOrReparse(mode fs.FileMode) bool {
	return mode&os.ModeSymlink != 0 || mode&os.ModeIrregular != 0
}

func evalSymlinksWithMissingTail(target string, depth int) (string, error) {
	if depth > maxSymlinkDepth {
		return "", errors.New("too many symlink levels")
	}
	cur := filepath.Clean(target)
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", os.ErrNotExist
		}
		parentRoot, rErr := os.OpenRoot(parent)
		if rErr == nil {
			_, statErr := parentRoot.Lstat(filepath.Base(cur))
			_ = parentRoot.Close()
			if statErr == nil {
				break
			}
			if !errors.Is(statErr, os.ErrNotExist) {
				return "", statErr
			}
		} else if !errors.Is(rErr, os.ErrNotExist) {
			return "", rErr
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}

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
		parent := filepath.Dir(p)
		base := filepath.Base(p)
		if parent == p {
			continue
		}
		parentRoot, rErr := os.OpenRoot(parent)
		if rErr != nil {
			return "", rErr
		}
		fi, err := parentRoot.Lstat(base)
		if err != nil {
			_ = parentRoot.Close()
			return "", err
		}
		if !isLinkOrReparse(fi.Mode()) {
			_ = parentRoot.Close()
			continue
		}
		linkTarget, rlErr := parentRoot.Readlink(base)
		_ = parentRoot.Close()
		if rlErr != nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				return "", rlErr
			}
			continue
		}
		if !filepath.IsAbs(linkTarget) {
			linkTarget = filepath.Join(parent, linkTarget)
		}
		next := linkTarget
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
	srcRoot, err := os.OpenRoot(absSrc)
	if err != nil {
		return err
	}
	defer func() { _ = srcRoot.Close() }()

	dstRoot, err := os.OpenRoot(dstDir)
	if err != nil {
		return err
	}
	defer func() { _ = dstRoot.Close() }()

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
		openRel := rel
		if isLinkOrReparse(entry.Type()) {
			isLink := entry.Type()&os.ModeSymlink != 0
			if !isLink {
				if _, rerr := srcRoot.Readlink(rel); rerr == nil {
					isLink = true
				}
			}
			if isLink {
				resolved, rerr := evalSymlinksWithMissingTail(p, 0)
				if rerr != nil {
					return fmt.Errorf("%w: invalid symlink %s: %w", errInvalidConfigPath, rel, rerr)
				}
				within := isWithinBase(resolvedSrc, resolved)
				if runtime.GOOS == "windows" {
					within = isWithinBase(strings.ToLower(resolvedSrc), strings.ToLower(resolved))
				}
				if !within {
					return fmt.Errorf("%w: symlink %s escapes config directory", errInvalidConfigPath, rel)
				}
				targetRel, relErr := filepath.Rel(resolvedSrc, resolved)
				if relErr != nil || targetRel == ".." || strings.HasPrefix(targetRel, ".."+string(os.PathSeparator)) {
					return fmt.Errorf("%w: symlink %s escapes config directory", errInvalidConfigPath, rel)
				}
				info, statErr := srcRoot.Stat(targetRel)
				if statErr != nil {
					return fmt.Errorf("%w: unreadable symlink %s: %w", errInvalidConfigPath, rel, statErr)
				}
				if info.IsDir() {
					// Return nil (NOT filepath.SkipDir) so sibling entries in the same
					// parent directory are still visited by WalkDir.
					return nil
				}
				if !info.Mode().IsRegular() {
					return nil
				}
				// Open the resolved intra-root target directly because os.Root rejects
				// following absolute symlink targets even when they stay inside the root.
				openRel = targetRel
			} else if entry.IsDir() {
				return dstRoot.MkdirAll(rel, 0o750)
			} else {
				return nil
			}
		} else if entry.IsDir() {
			return dstRoot.MkdirAll(rel, 0o750)
		} else if !entry.Type().IsRegular() {
			return nil
		}

		if dir := filepath.Dir(rel); dir != "." {
			if mkErr := dstRoot.MkdirAll(dir, 0o750); mkErr != nil {
				return mkErr
			}
		}
		src, openErr := srcRoot.Open(openRel)
		if openErr != nil {
			return openErr
		}
		defer func() { _ = src.Close() }()
		dst, dstErr := dstRoot.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if dstErr != nil {
			return dstErr
		}
		if _, cpErr := io.Copy(dst, src); cpErr != nil {
			_ = dst.Close()
			return cpErr
		}
		return dst.Close()
	})
}

// rejectExternalStagingIncludes rejects cfg_file, cfg_dir, and resource_file directives
// in shinken.cfg that traverse outside ConfigDir via "../" or absolute external paths.
func rejectExternalStagingIncludes(absBaseDir string, stageRoot *os.Root) error {
	data, err := stageRoot.ReadFile("shinken.cfg")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	lines := strings.Split(textenc.DecodeBytes(data), "\n")
	for _, raw := range lines {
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
		if v == "" {
			continue
		}
		normV := path.Clean(strings.ReplaceAll(v, "\\", "/"))
		if normV == ".." || strings.HasPrefix(normV, "../") {
			return fmt.Errorf("%s references external path %q outside config directory", k, v)
		}
		if filepath.IsAbs(v) || filepath.VolumeName(v) != "" || strings.HasPrefix(normV, "/") {
			within := isWithinBase(absBaseDir, filepath.Clean(v))
			if runtime.GOOS == "windows" {
				within = isWithinBase(strings.ToLower(absBaseDir), strings.ToLower(filepath.Clean(v)))
			}
			if !within {
				return fmt.Errorf("%s references absolute path %q outside config directory", k, v)
			}
		}
	}
	return nil
}

func writeFileAtomicInRoot(root *os.Root, cleaned string, data []byte) (retErr error) {
	osRel := filepath.FromSlash(cleaned)
	osDir := filepath.Dir(osRel)
	if osDir != "." {
		if err := root.MkdirAll(osDir, 0o750); err != nil {
			return err
		}
	}
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmpName := ".shinken-cfg-" + hex.EncodeToString(rnd[:])
	tmpRel := tmpName
	if osDir != "." {
		tmpRel = filepath.Join(osDir, tmpName)
	}
	tmp, err := root.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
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

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
