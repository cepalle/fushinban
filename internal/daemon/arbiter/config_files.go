// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsutil"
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

// mainFileNames are the names of the main file, the first one found being used.
var mainFileNames = []string{"shinken.cfg", "nagios.cfg"}

// loadOptions tell what to add to the files of the configuration.
type loadOptions struct {
	satellitesFile string
	useMainFiles   bool // see config.RawConfig
}

func (o *Options) load() loadOptions {
	return loadOptions{satellitesFile: strings.TrimSpace(o.SatellitesFile), useMainFiles: o.NagiosFiles}
}

func (o loadOptions) directory(dir string) (*config.CompiledConfig, config.ValidationResult, error) {
	satFile := o.satellitesFile
	if satFile == "" && !o.useMainFiles {
		return config.LoadDirectory(dir)
	}
	raw, err := config.LoadRawDirectory(dir)
	if err != nil {
		return nil, config.ValidationResult{
			Valid:  false,
			Errors: []config.ValidationIssue{{Severity: "error", Object: "config", Message: err.Error()}},
		}, err
	}
	if err := appendExternalSatellitesFile(dir, satFile, raw); err != nil {
		return nil, config.ValidationResult{
			Valid:  false,
			Errors: []config.ValidationIssue{{Severity: "error", Object: "satellites", File: satFile, Message: err.Error()}},
		}, err
	}
	raw.UseMainFiles = o.useMainFiles
	return config.Compile(raw)
}

func appendExternalSatellitesFile(dir, satFile string, raw *config.RawConfig) error {
	satFile = strings.TrimSpace(satFile)
	if satFile == "" {
		return nil
	}
	satAbs, err := filepath.Abs(satFile)
	if err != nil {
		return err
	}
	satInfo, statErr := os.Stat(satAbs)
	if statErr != nil {
		return fmt.Errorf("read satellites file %q: %w", satFile, statErr)
	}
	for _, loaded := range raw.Files {
		candidate := loaded
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(dir, candidate)
		}
		if fi, fiErr := os.Stat(candidate); fiErr == nil && os.SameFile(satInfo, fi) {
			return nil
		}
		if absLoaded, absErr := filepath.Abs(candidate); absErr == nil {
			if runtime.GOOS == "windows" {
				if strings.EqualFold(filepath.Clean(absLoaded), filepath.Clean(satAbs)) {
					return nil
				}
			} else if filepath.Clean(absLoaded) == filepath.Clean(satAbs) {
				return nil
			}
		}
	}
	satBytes, readErr := os.ReadFile(satAbs) // #nosec G304 -- operator-configured external satellites file path
	if readErr != nil {
		return fmt.Errorf("read satellites file %q: %w", satFile, readErr)
	}
	satRaw, parseErr := config.ParseBytes(satAbs, satBytes)
	if parseErr != nil {
		return fmt.Errorf("parse satellites file %q: %w", satFile, parseErr)
	}
	raw.Blocks = append(raw.Blocks, satRaw.Blocks...)
	raw.Files = append(raw.Files, satRaw.Files...)
	return nil
}

// Typed sentinel errors returned by Arbiter config-file operations.
var (
	ErrReadOnly         = errors.New("arbiter config is read-only")
	ErrForbidden        = errors.New("arbiter config operation forbidden")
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
			if p != absBase && strings.EqualFold(entry.Name(), StateDirName) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".cfg") {
			return nil
		}
		rel, err := filepath.Rel(absBase, p)
		if err != nil {
			return err
		}
		cleaned, err := confineConfigPathWithBase(absBase, resolvedBase, filepath.ToSlash(rel))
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
			slog.Warn("skipping config file after unexpected stat error", "path", cleaned, "err", err)
			return nil //nolint:nilerr // os.Root rejected symlink escaping ConfigDir or transient FS error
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
	cleaned, err := confineConfigPath(absBase, relPath)
	if err != nil {
		return nil, err
	}
	if d.isExcludedCanonicalPath(cleaned) {
		return nil, fmt.Errorf("%w: %s is excluded from canonical config management", errInvalidConfigPath, cleaned)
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

// SaveConfigFile validates a new/updated .cfg file in memory via config.ParseFiles,
// persists to canonical storage without holding fileMu across DB RPCs, atomically writes
// to disk (confined via os.OpenRoot), promotes the already-compiled config, and reconciles.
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
	cleaned, err := confineConfigPath(absBase, req.Path)
	if err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: req.Path, Message: err.Error()}, err
	}
	if d.isExcludedCanonicalPath(cleaned) {
		err := fmt.Errorf("%w: %s is excluded from canonical config management", errInvalidConfigPath, cleaned)
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}

	saveResp, err := d.saveConfigFileWithoutReconcile(ctx, absBase, cleaned, req)
	if err != nil {
		return saveResp, err
	}

	recCtx, cancel := d.detachReconcileContext(ctx)
	defer cancel()
	d.Reconcile(recCtx)
	return saveResp, nil
}

func (d *Daemon) writeConfigFile(root *os.Root, cleaned string, data []byte) error {
	if d.writeFileFn != nil {
		return d.writeFileFn(root, cleaned, data)
	}
	return writeFileAtomicInRoot(root, cleaned, data)
}

func (d *Daemon) saveConfigFileWithoutReconcile(ctx context.Context, absBase, cleaned string, req rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error) {
	d.mutateMu.Lock()
	defer d.mutateMu.Unlock()

	if !d.Active() {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: errNotActiveLeader.Error()}, errNotActiveLeader
	}
	if req.LeaderEpoch > 0 && req.LeaderEpoch < d.LeaderEpoch() {
		err := fmt.Errorf("%w: stale leader epoch %d < %d", ErrConflict, req.LeaderEpoch, d.LeaderEpoch())
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}
	if _, cerr := confineConfigPath(absBase, cleaned); cerr != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: cerr.Error()}, cerr
	}

	osRel := filepath.FromSlash(cleaned)
	expectedSHA := strings.TrimSpace(req.ExpectedSHA256)

	var (
		existed         bool
		previousContent string
		prevSHA         string
		virtualFiles    map[string]string
	)

	// Read current file state and snapshot the virtual config bundle under fileMu.RLock
	// so concurrent GET /rpc/files readers are never blocked by compilation or DB RPCs.
	d.fileMu.RLock()
	readErr := func() error {
		root, err := os.OpenRoot(absBase)
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }()

		if b, rErr := root.ReadFile(osRel); rErr == nil {
			existed = true
			previousContent = textenc.DecodeBytes(b)
			prevSHA = sha256Hex(b)
		} else if !errors.Is(rErr, os.ErrNotExist) {
			return rErr
		}

		if expectedSHA != "" && expectedSHA != "*" {
			if !existed || !strings.EqualFold(prevSHA, expectedSHA) {
				return fmt.Errorf("%w: expected sha256 %s, current %s", ErrConflict, expectedSHA, prevSHA)
			}
		}

		var collectErr error
		virtualFiles, collectErr = collectVirtualConfigFiles(absBase, fileOverlay{
			path:    cleaned,
			content: req.Content,
		})
		return collectErr
	}()
	d.fileMu.RUnlock()

	if readErr != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: readErr.Error()}, readErr
	}

	// Validate and compile in memory via config.ParseFiles OUTSIDE fileMu and d.mu.
	compiled, val, compileErr := d.opts.load().virtual(absBase, virtualFiles)
	if compileErr != nil || !val.Valid {
		vErr := newValidationError(compileErr, val)
		return rpc.SaveConfigFileResponse{
			OK:      false,
			Path:    cleaned,
			Message: vErr.Message,
		}, vErr
	}
	if contact := strings.TrimSpace(req.DelegatedContact); contact != "" {
		d.mu.RLock()
		before := d.cfg
		d.mu.RUnlock()
		if delErr := config.CheckDelegatedChange(before, compiled, req.Content, previousContent, contact); delErr != nil {
			return rpc.SaveConfigFileResponse{
				OK:      false,
				Path:    cleaned,
				Message: delErr.Error(),
			}, fmt.Errorf("%w: %w", ErrForbidden, delErr)
		}
	}

	newBytes := []byte(req.Content)
	newSHA := sha256Hex(newBytes)

	// Persist to canonical storage OUTSIDE fileMu so slow DB RPCs never block file readers.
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

	// Atomically write to disk under brief fileMu.Lock().
	d.fileMu.Lock()
	writeErr := func() error {
		root, err := os.OpenRoot(absBase)
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }()
		if err := d.writeConfigFile(root, cleaned, newBytes); err != nil {
			return err
		}
		if wroteCanonical {
			d.files.agree(cleaned, req.Content)
			d.files.save()
		}
		return nil
	}()
	d.fileMu.Unlock()

	if writeErr != nil {
		rollbackCanonical()
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: writeErr.Error()}, writeErr
	}

	// Promote the already-compiled *CompiledConfig directly (no second compile).
	reloadResp := d.applyCompiledConfig(compiled, val)

	return rpc.SaveConfigFileResponse{
		OK:              true,
		Path:            cleaned,
		SHA256:          newSHA,
		PreviousContent: previousContent,
		ConfigHash:      reloadResp.ConfigHash,
		Message:         reloadResp.Message,
	}, nil
}

// DeleteConfigFile validates removing a .cfg file in memory via config.ParseFiles
// before deleting from ConfigDir and promoting the compiled configuration.
func (d *Daemon) DeleteConfigFile(ctx context.Context, relPath string) (rpc.ReloadResponse, error) {
	return d.DeleteConfigFileWithRequest(ctx, rpc.DeleteConfigFileRequest{Path: relPath})
}

// DeleteConfigFileWithRequest validates removing a .cfg file with optional
// ExpectedSHA256 and LeaderEpoch fencing before deleting and promoting the compiled config.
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
	cleaned, err := confineConfigPath(absBase, req.Path)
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

	reloadResp, err := d.deleteConfigFileWithoutReconcile(ctx, absBase, cleaned, strings.TrimSpace(req.ExpectedSHA256), req.LeaderEpoch, strings.TrimSpace(req.DelegatedContact))
	if err != nil {
		return reloadResp, err
	}

	recCtx, cancel := d.detachReconcileContext(ctx)
	defer cancel()
	d.Reconcile(recCtx)
	return reloadResp, nil
}

func (d *Daemon) deleteConfigFileWithoutReconcile(ctx context.Context, absBase, cleaned, expectedSHA string, reqLeaderEpoch int64, delegatedContact string) (rpc.ReloadResponse, error) {
	d.mutateMu.Lock()
	defer d.mutateMu.Unlock()

	if !d.Active() {
		return rpc.ReloadResponse{OK: false, Message: errNotActiveLeader.Error()}, errNotActiveLeader
	}
	if reqLeaderEpoch > 0 && reqLeaderEpoch < d.LeaderEpoch() {
		err := fmt.Errorf("%w: stale leader epoch %d < %d", ErrConflict, reqLeaderEpoch, d.LeaderEpoch())
		return rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	if _, cerr := confineConfigPath(absBase, cleaned); cerr != nil {
		return rpc.ReloadResponse{OK: false, Message: cerr.Error()}, cerr
	}

	osRel := filepath.FromSlash(cleaned)
	var (
		prevBytes    []byte
		prevSHA      string
		virtualFiles map[string]string
	)

	d.fileMu.RLock()
	readErr := func() error {
		root, err := os.OpenRoot(absBase)
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }()

		var rErr error
		prevBytes, rErr = root.ReadFile(osRel)
		if rErr != nil {
			if errors.Is(rErr, os.ErrNotExist) {
				return fmt.Errorf("%w: %s", errConfigFileNotFound, cleaned)
			}
			return rErr
		}
		prevSHA = sha256Hex(prevBytes)
		if expectedSHA != "" && expectedSHA != "*" && !strings.EqualFold(prevSHA, expectedSHA) {
			return fmt.Errorf("%w: expected sha256 %s, current %s", ErrConflict, expectedSHA, prevSHA)
		}

		var collectErr error
		virtualFiles, collectErr = collectVirtualConfigFiles(absBase, fileOverlay{
			path:   cleaned,
			delete: true,
		})
		if collectErr != nil {
			// Deleting a file explicitly required by cfg_file/resource_file is a validation failure.
			var valErr *ValidationError
			if errors.As(collectErr, &valErr) || errors.Is(collectErr, errInvalidConfigPath) {
				return collectErr
			}
			return &ValidationError{Message: collectErr.Error()}
		}
		return nil
	}()
	d.fileMu.RUnlock()

	if readErr != nil {
		return rpc.ReloadResponse{OK: false, Message: readErr.Error()}, readErr
	}

	compiled, val, compileErr := d.opts.load().virtual(absBase, virtualFiles)
	if compileErr != nil || !val.Valid {
		vErr := newValidationError(compileErr, val)
		return rpc.ReloadResponse{OK: false, Message: vErr.Message}, vErr
	}
	if delegatedContact != "" {
		d.mu.RLock()
		before := d.cfg
		d.mu.RUnlock()
		if delErr := config.CheckDelegatedChange(before, compiled, "", "", delegatedContact); delErr != nil {
			return rpc.ReloadResponse{OK: false, Message: delErr.Error()}, fmt.Errorf("%w: %w", ErrForbidden, delErr)
		}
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

	d.fileMu.Lock()
	rmErr := func() error {
		root, err := os.OpenRoot(absBase)
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }()
		if err := root.Remove(osRel); err != nil {
			return err
		}
		if deletedCanonical {
			d.files.forget(cleaned)
			d.files.save()
		}
		return nil
	}()
	d.fileMu.Unlock()

	if rmErr != nil {
		rollbackCanonical()
		return rpc.ReloadResponse{OK: false, Message: rmErr.Error()}, rmErr
	}

	return d.applyCompiledConfig(compiled, val), nil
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

func confineConfigPath(baseDir, rel string) (string, error) {
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	resolvedBase, err := evalSymlinksWithMissingTail(absBase, 0)
	if err != nil {
		return "", fmt.Errorf("%w: resolve config directory: %w", errInvalidConfigPath, err)
	}
	return confineConfigPathWithBase(absBase, resolvedBase, rel)
}

func confineConfigPathWithBase(absBase, resolvedBase, rel string) (string, error) {
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" {
		return "", fmt.Errorf("%w: path is required", errInvalidConfigPath)
	}
	if filepath.IsAbs(trimmed) || filepath.VolumeName(trimmed) != "" || strings.Contains(trimmed, ":") {
		return "", fmt.Errorf("%w: absolute paths are not allowed", errInvalidConfigPath)
	}
	norm := strings.ReplaceAll(trimmed, "\\", "/")
	if strings.HasPrefix(norm, "/") {
		return "", fmt.Errorf("%w: absolute paths are not allowed", errInvalidConfigPath)
	}
	for seg := range strings.SplitSeq(norm, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: path traversal is not allowed", errInvalidConfigPath)
		}
		if strings.EqualFold(seg, StateDirName) {
			return "", fmt.Errorf("%w: internal state directory %s is not permitted", errInvalidConfigPath, StateDirName)
		}
	}
	cleaned := path.Clean(norm)
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("%w: invalid relative path %q", errInvalidConfigPath, rel)
	}
	if !strings.HasSuffix(strings.ToLower(cleaned), ".cfg") {
		return "", fmt.Errorf("%w: only .cfg files are permitted", errInvalidConfigPath)
	}

	absTarget := filepath.Join(absBase, filepath.FromSlash(cleaned))
	if !isWithinBase(absBase, absTarget) || strings.EqualFold(filepath.Clean(absBase), filepath.Clean(absTarget)) {
		return "", fmt.Errorf("%w: path escapes config directory", errInvalidConfigPath)
	}

	// Also verify resolved symlinks / NTFS directory junctions stay inside baseDir
	// (including missing leaf tails or dangling links before os.OpenRoot is used).
	resolvedTarget, err := evalSymlinksWithMissingTail(absTarget, 0)
	if err != nil {
		return "", fmt.Errorf("%w: resolve config target: %w", errInvalidConfigPath, err)
	}
	if runtime.GOOS == "windows" {
		if !isWithinBase(strings.ToLower(resolvedBase), strings.ToLower(resolvedTarget)) ||
			strings.EqualFold(filepath.Clean(resolvedBase), filepath.Clean(resolvedTarget)) {
			return "", fmt.Errorf("%w: symlink escapes config directory", errInvalidConfigPath)
		}
	} else if !isWithinBase(resolvedBase, resolvedTarget) || filepath.Clean(resolvedBase) == filepath.Clean(resolvedTarget) {
		return "", fmt.Errorf("%w: symlink escapes config directory", errInvalidConfigPath)
	}
	return cleaned, nil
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
	for i, p := range slices.Backward(prefixes) {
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
		for _, t := range slices.Backward(tail) {
			next = filepath.Join(next, t)
		}
		return evalSymlinksWithMissingTail(next, depth+1)
	}

	resolved, err := filepath.EvalSymlinks(cur)
	if err != nil {
		return "", err
	}
	res := resolved
	for _, t := range slices.Backward(tail) {
		res = filepath.Join(res, t)
	}
	return filepath.Clean(res), nil
}

type fileOverlay struct {
	path    string // cleaned forward-slash relative path, or "" for none
	content string
	delete  bool
}

func (o fileOverlay) matches(rel string) bool {
	if o.path == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(o.path, rel)
	}
	return o.path == rel
}

type virtualInclude struct {
	kind   string // "cfg_file", "cfg_dir", "resource_file"
	target string
}

func isPathUnderDir(filePath, dirPath string) bool {
	if dirPath == "" || dirPath == "." {
		return true
	}
	prefix := strings.TrimSuffix(dirPath, "/") + "/"
	if runtime.GOOS == "windows" {
		return strings.HasPrefix(strings.ToLower(filePath), strings.ToLower(prefix))
	}
	return strings.HasPrefix(filePath, prefix)
}

func hasStateDirSegment(rel string) bool {
	for seg := range strings.SplitSeq(rel, "/") {
		if strings.EqualFold(seg, StateDirName) {
			return true
		}
	}
	return false
}

func isWithinResolvedBase(resolvedBase, resolvedTarget string) bool {
	if runtime.GOOS == "windows" {
		return isWithinBase(strings.ToLower(resolvedBase), strings.ToLower(resolvedTarget))
	}
	return isWithinBase(resolvedBase, resolvedTarget)
}

func isUNCOrDevicePath(raw string) bool {
	if len(raw) < 2 {
		return false
	}
	return (raw[0] == '\\' || raw[0] == '/') && (raw[1] == '\\' || raw[1] == '/')
}

// extractIncludeDirectives extracts top-level cfg_file, cfg_dir, and resource_file
// directives from config file content while ignoring comments and define blocks.
func extractIncludeDirectives(content string) []virtualInclude {
	var includes []virtualInclude
	inBlock := false
	lines := strings.SplitSeq(strings.ReplaceAll(strings.ReplaceAll(content, "\r\n", "\n"), "\r", "\n"), "\n")
	for raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if semi := strings.IndexByte(trimmed, ';'); semi >= 0 {
			trimmed = strings.TrimSpace(trimmed[:semi])
			if trimmed == "" {
				continue
			}
		}
		if !inBlock {
			if len(trimmed) >= 7 && strings.EqualFold(trimmed[:6], "define") && (trimmed[6] == ' ' || trimmed[6] == '\t') {
				if !strings.HasSuffix(trimmed, "}") {
					inBlock = true
				}
				continue
			}
		} else {
			if trimmed == "}" {
				inBlock = false
			}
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
		if v != "" {
			includes = append(includes, virtualInclude{kind: k, target: v})
		}
	}
	return includes
}

// confineVirtualIncludeTarget validates a cfg_file, cfg_dir, or resource_file include target
// lexically against UNC/device paths, volume mismatches, traversal, and .shinken segments,
// returning its normalized forward-slash relative path inside absBase.
func confineVirtualIncludeTarget(absBase, baseRelDir, kind, rawTarget string) (string, error) {
	v := strings.TrimSpace(rawTarget)
	if v == "" {
		return "", fmt.Errorf("%s has empty include path", kind)
	}
	if isUNCOrDevicePath(v) {
		return "", fmt.Errorf("%s references UNC/device path %q outside config directory", kind, v)
	}
	normV := path.Clean(strings.ReplaceAll(v, "\\", "/"))
	var childRel string
	if filepath.IsAbs(v) || filepath.VolumeName(v) != "" || strings.HasPrefix(normV, "/") {
		cleanedAbs := filepath.Clean(v)
		within := isWithinBase(absBase, cleanedAbs)
		if runtime.GOOS == "windows" {
			within = isWithinBase(strings.ToLower(absBase), strings.ToLower(cleanedAbs))
		}
		if !within {
			return "", fmt.Errorf("%s references absolute path %q outside config directory", kind, v)
		}
		rel, relErr := filepath.Rel(absBase, cleanedAbs)
		if relErr != nil {
			return "", fmt.Errorf("%s references path %q outside config directory", kind, v)
		}
		childRel = path.Clean(filepath.ToSlash(rel))
	} else {
		if normV == ".." || strings.HasPrefix(normV, "../") {
			return "", fmt.Errorf("%s references external path %q outside config directory", kind, v)
		}
		if baseRelDir != "" && baseRelDir != "." {
			candidate := path.Clean(path.Join(baseRelDir, normV))
			if candidate == ".." || strings.HasPrefix(candidate, "../") {
				return "", fmt.Errorf("%s references external path %q outside config directory", kind, v)
			}
			childRel = candidate
		} else {
			childRel = normV
		}
	}
	if childRel == ".." || strings.HasPrefix(childRel, "../") || strings.HasPrefix(childRel, "/") {
		return "", fmt.Errorf("%s references external path %q outside config directory", kind, v)
	}
	if childRel != "." && hasStateDirSegment(childRel) {
		return "", fmt.Errorf("%s references internal state directory %q", kind, v)
	}
	return childRel, nil
}

// collectVirtualConfigFiles collects the exact set of config files (with overlay applied)
// confined within absBase for in-memory parsing via config.ParseFiles — avoiding any /tmp copy.
func collectVirtualConfigFiles(absBase string, overlay fileOverlay) (map[string]string, error) {
	absBase, err := filepath.Abs(absBase)
	if err != nil {
		return nil, err
	}
	resolvedBase, err := evalSymlinksWithMissingTail(absBase, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve config directory: %w", errInvalidConfigPath, err)
	}
	resolvedBase = filepath.Clean(resolvedBase)

	root, err := os.OpenRoot(absBase)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	// resolveDiskRel verifies relPath (including any symlink/junction) stays inside absBase
	// and returns an intra-root relative path safe to open via os.Root.
	resolveDiskRel := func(relPath string) (string, error) {
		if relPath == "." || relPath == "" {
			return ".", nil
		}
		absTarget := filepath.Join(absBase, filepath.FromSlash(relPath))
		if !isWithinBase(absBase, absTarget) {
			return "", fmt.Errorf("%w: path %s escapes config directory", errInvalidConfigPath, relPath)
		}
		resolvedTarget, rErr := evalSymlinksWithMissingTail(absTarget, 0)
		if rErr != nil {
			return "", fmt.Errorf("%w: invalid symlink %s: %w", errInvalidConfigPath, relPath, rErr)
		}
		if !isWithinResolvedBase(resolvedBase, resolvedTarget) {
			return "", fmt.Errorf("%w: symlink %s escapes config directory", errInvalidConfigPath, relPath)
		}
		targetRel, relErr := filepath.Rel(resolvedBase, resolvedTarget)
		if relErr != nil || targetRel == ".." || strings.HasPrefix(targetRel, ".."+string(filepath.Separator)) || filepath.IsAbs(targetRel) {
			return "", fmt.Errorf("%w: symlink %s escapes config directory", errInvalidConfigPath, relPath)
		}
		return targetRel, nil
	}

	statDisk := func(relPath string) (fs.FileInfo, string, error) {
		openRel, rErr := resolveDiskRel(relPath)
		if rErr != nil {
			return nil, "", rErr
		}
		info, sErr := root.Stat(openRel)
		return info, openRel, sErr
	}

	fileExistsVirtual := func(relPath string) (bool, error) {
		if overlay.matches(relPath) {
			return !overlay.delete, nil
		}
		info, _, sErr := statDisk(relPath)
		if sErr != nil {
			if errors.Is(sErr, os.ErrNotExist) {
				return false, nil //nolint:nilerr // non-existent file simply does not exist
			}
			return false, sErr
		}
		return !info.IsDir(), nil
	}

	files := make(map[string]string)
	visitedFiles := make(map[string]bool)
	visitedDirs := make(map[string]bool)

	var visitFile func(relPath string) error
	var visitDir func(relDir string) error

	visitFile = func(relPath string) error {
		norm := path.Clean(strings.ReplaceAll(relPath, "\\", "/"))
		if visitedFiles[norm] {
			return nil
		}
		visitedFiles[norm] = true

		var content string
		if overlay.matches(norm) {
			if overlay.delete {
				return fmt.Errorf("read %s: %w", norm, os.ErrNotExist)
			}
			content = overlay.content
		} else {
			openRel, rErr := resolveDiskRel(norm)
			if rErr != nil {
				return rErr
			}
			data, rdErr := root.ReadFile(openRel)
			if rdErr != nil {
				return fmt.Errorf("read %s: %w", norm, rdErr)
			}
			content = textenc.DecodeBytes(data)
		}
		files[norm] = content

		baseDir := path.Dir(norm)
		for _, inc := range extractIncludeDirectives(content) {
			childRel, cErr := confineVirtualIncludeTarget(absBase, baseDir, inc.kind, inc.target)
			if cErr != nil {
				return &ValidationError{Message: cErr.Error()}
			}
			// If baseDir != "." and the target doesn't exist relative to baseDir, check root-relative
			// if the raw target was relative (matching legacy include resolution behavior).
			if baseDir != "." && !filepath.IsAbs(inc.target) && !strings.HasPrefix(strings.ReplaceAll(inc.target, "\\", "/"), "/") {
				rootCand := path.Clean(strings.ReplaceAll(strings.TrimSpace(inc.target), "\\", "/"))
				if rootCand != childRel && rootCand != ".." && !strings.HasPrefix(rootCand, "../") && !hasStateDirSegment(rootCand) {
					exists, exErr := fileExistsVirtual(childRel)
					if exErr == nil && !exists {
						if _, _, stErr := statDisk(childRel); errors.Is(stErr, os.ErrNotExist) {
							if _, _, rootStErr := statDisk(rootCand); rootStErr == nil {
								childRel = rootCand
							}
						}
					}
				}
			}
			if _, rErr := resolveDiskRel(childRel); rErr != nil {
				return rErr
			}
			if inc.kind == "cfg_dir" {
				if err := visitDir(childRel); err != nil {
					return err
				}
			} else if err := visitFile(childRel); err != nil {
				return err
			}
		}
		return nil
	}

	visitDir = func(relDir string) error {
		normDir := path.Clean(strings.ReplaceAll(relDir, "\\", "/"))
		if normDir == "" {
			normDir = "."
		}
		if visitedDirs[normDir] {
			return nil
		}
		visitedDirs[normDir] = true

		info, openRel, sErr := statDisk(normDir)
		overlayInside := !overlay.delete && overlay.path != "" && isPathUnderDir(overlay.path, normDir)
		if sErr != nil {
			if errors.Is(sErr, os.ErrNotExist) && overlayInside {
				// Directory will be created atomically when writing the new overlay file.
				if strings.HasSuffix(strings.ToLower(overlay.path), ".cfg") {
					return visitFile(overlay.path)
				}
				return nil //nolint:nilerr // missing cfg_dir is created atomically when writing overlay file
			}
			return sErr
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", normDir)
		}

		dirFile, openErr := root.Open(openRel)
		if openErr != nil {
			return openErr
		}
		entries, rdErr := dirFile.ReadDir(-1)
		_ = dirFile.Close()
		if rdErr != nil {
			return rdErr
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

		for _, e := range entries {
			if strings.EqualFold(e.Name(), StateDirName) {
				continue
			}
			childRel := e.Name()
			if normDir != "." {
				childRel = path.Join(normDir, e.Name())
			}
			childInfo, _, cErr := statDisk(childRel)
			if cErr != nil {
				return cErr
			}
			if childInfo.IsDir() {
				if err := visitDir(childRel); err != nil {
					return err
				}
				continue
			}
			if !strings.EqualFold(filepath.Ext(e.Name()), ".cfg") {
				continue
			}
			if overlay.delete && overlay.matches(childRel) {
				continue
			}
			if err := visitFile(childRel); err != nil {
				return err
			}
		}

		if overlayInside && strings.HasSuffix(strings.ToLower(overlay.path), ".cfg") {
			if err := visitFile(overlay.path); err != nil {
				return err
			}
		}
		return nil
	}

	// Follow shinken.cfg (or nagios.cfg) if present, otherwise walk ConfigDir recursively.
	for _, mainFile := range []string{"shinken.cfg", "nagios.cfg"} {
		exists, exErr := fileExistsVirtual(mainFile)
		if exErr != nil {
			return nil, exErr
		}
		if exists {
			if err := visitFile(mainFile); err != nil {
				return nil, err
			}
			return files, nil
		}
	}

	if err := visitDir("."); err != nil {
		return nil, err
	}
	return files, nil
}

// collectVirtualConfigFromMap selects the active config files from an in-memory map
// (e.g. canonical DB snapshot), enforcing include confinement without touching disk.
func collectVirtualConfigFromMap(absBase string, all map[string]string) (map[string]string, error) {
	selected := make(map[string]string, len(all))
	visitedFiles := make(map[string]bool)
	visitedDirs := make(map[string]bool)

	var visitFile func(relPath string) error
	var visitDir func(relDir string) error

	visitFile = func(relPath string) error {
		norm := path.Clean(strings.ReplaceAll(relPath, "\\", "/"))
		if visitedFiles[norm] {
			return nil
		}
		visitedFiles[norm] = true
		content, ok := all[norm]
		if !ok {
			return fmt.Errorf("read %s: %w", norm, os.ErrNotExist)
		}
		selected[norm] = content
		baseDir := path.Dir(norm)
		for _, inc := range extractIncludeDirectives(content) {
			childRel, err := confineVirtualIncludeTarget(absBase, baseDir, inc.kind, inc.target)
			if err != nil {
				return err
			}
			if inc.kind == "cfg_dir" {
				if err := visitDir(childRel); err != nil {
					return err
				}
			} else if err := visitFile(childRel); err != nil {
				return err
			}
		}
		return nil
	}

	visitDir = func(relDir string) error {
		normDir := path.Clean(strings.ReplaceAll(relDir, "\\", "/"))
		if normDir == "" {
			normDir = "."
		}
		if visitedDirs[normDir] {
			return nil
		}
		visitedDirs[normDir] = true
		keys := make([]string, 0, len(all))
		for k := range all {
			if !hasStateDirSegment(k) && isPathUnderDir(k, normDir) && strings.HasSuffix(strings.ToLower(k), ".cfg") {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			if err := visitFile(k); err != nil {
				return err
			}
		}
		return nil
	}

	for _, mainFile := range mainFileNames {
		if _, ok := all[mainFile]; ok {
			if err := visitFile(mainFile); err != nil {
				return nil, err
			}
			return selected, nil
		}
	}
	if err := visitDir("."); err != nil {
		return nil, err
	}
	return selected, nil
}

// virtual parses an in-memory map of config files via config.ParseFiles,
// appends any configured external SatellitesFile, and compiles into a validated CompiledConfig.
func (o loadOptions) virtual(absBase string, files map[string]string) (*config.CompiledConfig, config.ValidationResult, error) {
	raw, parseErr := config.ParseFiles(files)
	if parseErr != nil {
		return nil, config.ValidationResult{
			Valid:  false,
			Errors: []config.ValidationIssue{{Severity: "error", Object: "config", Message: parseErr.Error()}},
		}, parseErr
	}
	raw.Source, raw.UseMainFiles = absBase, o.useMainFiles
	for _, name := range mainFileNames {
		if _, ok := files[name]; ok {
			raw.MainFile = filepath.Join(absBase, name)
			break
		}
	}
	satFile := o.satellitesFile
	if err := appendExternalSatellitesFile(absBase, satFile, raw); err != nil {
		return nil, config.ValidationResult{
			Valid:  false,
			Errors: []config.ValidationIssue{{Severity: "error", Object: "satellites", File: satFile, Message: err.Error()}},
		}, err
	}
	return config.Compile(raw)
}

func writeFileAtomicInRoot(root *os.Root, cleaned string, data []byte) error {
	return fsutil.WriteFileAtomicInRoot(root, cleaned, data, 0o600)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
