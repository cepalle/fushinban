// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"cmp"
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

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/formername"
	"github.com/cepalle/fushinban/internal/fsutil"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/textenc"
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
			if p != absBase && formername.IsStateDir(entry.Name()) {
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
	saved, reload, err := d.commitConfigFiles(ctx, absBase, rpc.SaveConfigFilesRequest{
		Changes:          []rpc.ConfigFileChange{{Path: cleaned, Content: req.Content, ExpectedSHA256: req.ExpectedSHA256}},
		Author:           req.Author,
		LeaderEpoch:      req.LeaderEpoch,
		DelegatedContact: req.DelegatedContact,
	})
	if err != nil {
		return rpc.SaveConfigFileResponse{OK: false, Path: cleaned, Message: err.Error()}, err
	}
	return rpc.SaveConfigFileResponse{
		OK:              true,
		Path:            cleaned,
		SHA256:          saved[0].SHA256,
		PreviousContent: saved[0].PreviousContent,
		ConfigHash:      reload.ConfigHash,
		Message:         reload.Message,
	}, nil
}

// SaveConfigFiles applies several changes of files together: the configuration that results from all
// of them is validated once, and either all of them are written or none.
func (d *Daemon) SaveConfigFiles(ctx context.Context, req rpc.SaveConfigFilesRequest) (rpc.SaveConfigFilesResponse, error) {
	if d.opts.ReadOnlyConfig {
		return rpc.SaveConfigFilesResponse{}, ErrReadOnly
	}
	if len(req.Changes) == 0 {
		return rpc.SaveConfigFilesResponse{}, fmt.Errorf("%w: no file to change", errInvalidConfigPath)
	}
	absBase, err := filepath.Abs(d.opts.ConfigDir)
	if err != nil {
		return rpc.SaveConfigFilesResponse{}, err
	}
	changes := slices.Clone(req.Changes)
	for i := range changes {
		cleaned, err := confineConfigPath(absBase, changes[i].Path)
		if err != nil {
			return rpc.SaveConfigFilesResponse{}, err
		}
		if d.isExcludedCanonicalPath(cleaned) {
			return rpc.SaveConfigFilesResponse{}, fmt.Errorf("%w: %s is excluded from canonical config management", errInvalidConfigPath, cleaned)
		}
		if changes[i].Delete && strings.EqualFold(cleaned, "shinken.cfg") {
			return rpc.SaveConfigFilesResponse{}, fmt.Errorf("%w: cannot delete shinken.cfg", errInvalidConfigPath)
		}
		for _, other := range changes[:i] {
			if (fileOverlay{path: cleaned}).matches(other.Path) {
				return rpc.SaveConfigFilesResponse{}, fmt.Errorf("%w: %s is changed twice", errInvalidConfigPath, cleaned)
			}
		}
		changes[i].Path = cleaned
	}
	req.Changes = changes

	saved, reload, err := d.commitConfigFiles(ctx, absBase, req)
	if err != nil {
		return rpc.SaveConfigFilesResponse{}, err
	}
	recCtx, cancel := d.detachReconcileContext(ctx)
	defer cancel()
	d.Reconcile(recCtx)
	return rpc.SaveConfigFilesResponse{Files: saved, ConfigHash: reload.ConfigHash, Message: reload.Message}, nil
}

// fileBefore is a file as it was before a change.
type fileBefore struct {
	existed bool
	data    []byte
	sha     string
}

// commitConfigFiles validates then writes changes whose paths are already confined.
func (d *Daemon) commitConfigFiles(ctx context.Context, absBase string, req rpc.SaveConfigFilesRequest) ([]rpc.SavedConfigFile, rpc.ReloadResponse, error) {
	d.mutateMu.Lock()
	defer d.mutateMu.Unlock()

	fail := func(err error) ([]rpc.SavedConfigFile, rpc.ReloadResponse, error) {
		return nil, rpc.ReloadResponse{OK: false, Message: err.Error()}, err
	}
	if !d.Active() {
		return fail(errNotActiveLeader)
	}
	if req.LeaderEpoch > 0 && req.LeaderEpoch < d.LeaderEpoch() {
		return fail(fmt.Errorf("%w: stale leader epoch %d < %d", ErrConflict, req.LeaderEpoch, d.LeaderEpoch()))
	}
	for _, ch := range req.Changes {
		if _, err := confineConfigPath(absBase, ch.Path); err != nil {
			return fail(err)
		}
	}

	mutCtx := ctx
	stopRenewer := func() {}
	if d.leaseStore != nil {
		mutCtx, stopRenewer = d.startLeaseRenewer(ctx, d.leaderEpoch.Load())
	}
	defer stopRenewer()

	// Concurrent readers are never blocked by the compilation or the database.
	d.fileMu.RLock()
	before, virtualFiles, err := readBeforeChanges(absBase, req.Changes)
	d.fileMu.RUnlock()
	if err != nil {
		return fail(err)
	}

	compiled, val, compileErr := d.opts.load().virtual(absBase, virtualFiles)
	if compileErr != nil || !val.Valid {
		return fail(newValidationError(compileErr, val))
	}
	if contact := strings.TrimSpace(req.DelegatedContact); contact != "" {
		d.mu.RLock()
		current := d.cfg
		d.mu.RUnlock()
		for i, ch := range req.Changes {
			content, previous := ch.Content, textenc.DecodeBytes(before[i].data)
			if ch.Delete {
				content, previous = "", ""
			}
			if err := config.CheckDelegatedChange(current, compiled, content, previous, contact); err != nil {
				return fail(fmt.Errorf("%w: %w", ErrForbidden, err))
			}
		}
	}
	if mutCtx.Err() != nil || !d.Active() {
		if !d.Active() {
			return fail(errNotActiveLeader)
		}
		return fail(mutCtx.Err())
	}

	// The database comes first, outside fileMu: other Arbiters read the files from it.
	if err := d.writeCanonicalChanges(mutCtx, req.Changes, before, req.Author); err != nil {
		return fail(err)
	}
	if mutCtx.Err() != nil || !d.Active() {
		d.restoreCanonical(ctx, req.Changes, before)
		if !d.Active() {
			return fail(errNotActiveLeader)
		}
		return fail(mutCtx.Err())
	}
	d.fileMu.Lock()
	err = d.writeChangesToDisk(absBase, req.Changes, before)
	d.fileMu.Unlock()
	if err != nil {
		d.restoreCanonical(ctx, req.Changes, before)
		return fail(err)
	}

	saved := make([]rpc.SavedConfigFile, len(req.Changes))
	for i, ch := range req.Changes {
		saved[i] = rpc.SavedConfigFile{Path: ch.Path, Deleted: ch.Delete, PreviousContent: textenc.DecodeBytes(before[i].data)}
		if !ch.Delete {
			saved[i].SHA256 = sha256Hex([]byte(ch.Content))
		}
	}
	// What was compiled to validate is used as is.
	return saved, d.applyCompiledConfig(compiled, val), nil
}

// readBeforeChanges returns the files to change as they are, and the whole configuration as it will be.
func readBeforeChanges(absBase string, changes []rpc.ConfigFileChange) ([]fileBefore, map[string]string, error) {
	root, err := os.OpenRoot(absBase)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()

	before := make([]fileBefore, len(changes))
	overlays := make([]fileOverlay, len(changes))
	deletes := false
	for i, ch := range changes {
		switch data, err := root.ReadFile(filepath.FromSlash(ch.Path)); {
		case err == nil:
			before[i] = fileBefore{existed: true, data: data, sha: sha256Hex(data)}
		case !errors.Is(err, os.ErrNotExist):
			return nil, nil, err
		case ch.Delete:
			return nil, nil, fmt.Errorf("%w: %s", errConfigFileNotFound, ch.Path)
		}
		switch expected := strings.TrimSpace(ch.ExpectedSHA256); {
		case expected == "" || expected == "*":
		case expected == rpc.NoFileSHA256:
			if before[i].existed {
				return nil, nil, fmt.Errorf("%w: %s was created in the meantime", ErrConflict, ch.Path)
			}
		case !before[i].existed || !strings.EqualFold(before[i].sha, expected):
			return nil, nil, fmt.Errorf("%w: %s: expected sha256 %s, current %s", ErrConflict, ch.Path, expected, before[i].sha)
		}
		overlays[i] = fileOverlay{path: ch.Path, content: ch.Content, delete: ch.Delete}
		deletes = deletes || ch.Delete
	}
	files, err := collectVirtualConfigFiles(absBase, overlays...)
	if err != nil {
		// To delete a file that cfg_file or resource_file names is a mistake in the request.
		var valErr *ValidationError
		if deletes && !errors.As(err, &valErr) && !errors.Is(err, errInvalidConfigPath) {
			err = &ValidationError{Message: err.Error()}
		}
		return nil, nil, err
	}
	return before, files, nil
}

// writeCanonicalChanges writes one or more configuration changes to the shared database.
// Multi-file batches use store.CanonicalConfigBatchStore when available so all puts and deletes
// commit atomically in a single fenced transaction ("all of them, or none").
func (d *Daemon) writeCanonicalChanges(ctx context.Context, changes []rpc.ConfigFileChange, before []fileBefore, author string) error {
	if d.canonicalStore == nil || len(changes) == 0 {
		return nil
	}
	if len(changes) > 1 {
		if batchStore, ok := d.canonicalStore.(store.CanonicalConfigBatchStore); ok {
			now := d.clk.Now().UTC()
			var (
				puts    []domain.ConfigFileEntry
				deletes []string
			)
			for _, ch := range changes {
				if ch.Delete {
					deletes = append(deletes, ch.Path)
				} else {
					puts = append(puts, domain.ConfigFileEntry{
						Path:      ch.Path,
						Content:   ch.Content,
						SHA256:    sha256Hex([]byte(ch.Content)),
						UpdatedAt: now,
					})
				}
			}
			var leaseKey string
			var leaseEpoch int64
			if d.leaseStore != nil {
				leaseKey = arbiterLeaderLeaseKey
				leaseEpoch = d.LeaderEpoch()
			}
			err := batchStore.ApplyCanonicalConfigBatchFenced(ctx, leaseKey, leaseEpoch, puts, deletes)
			switch {
			case err == nil:
				return nil
			case errors.Is(err, store.ErrLeaseNotHeld):
				d.handleLostLeaseOnConfigWrite()
				return fmt.Errorf("%w: %w", ErrConflict, err)
			case errors.Is(err, store.ErrConflict):
				return fmt.Errorf("%w: %w", ErrConflict, err)
			default:
				return fmt.Errorf("%w: %w", ErrStoreUnavailable, err)
			}
		}
	}
	for i, ch := range changes {
		if err := d.writeCanonicalChange(ctx, ch, author); err != nil {
			d.restoreCanonical(ctx, changes[:i], before)
			return err
		}
	}
	return nil
}

// writeCanonicalChange writes a change to the database that Arbiters share, if there is one.
func (d *Daemon) writeCanonicalChange(ctx context.Context, ch rpc.ConfigFileChange, author string) error {
	if d.canonicalStore == nil {
		return nil
	}
	expected := strings.TrimSpace(ch.ExpectedSHA256)
	if expected == "*" || expected == rpc.NoFileSHA256 {
		expected = ""
	}
	var err error
	if ch.Delete {
		if err = d.deleteCanonical(ctx, ch.Path, expected); errors.Is(err, store.ErrNotFound) {
			err = nil
		}
	} else {
		_, err = d.putCanonical(ctx, store.CanonicalConfigFile{
			Path:      ch.Path,
			Content:   ch.Content,
			SHA256:    sha256Hex([]byte(ch.Content)),
			UpdatedBy: cmp.Or(strings.TrimSpace(author), d.opts.Name),
			UpdatedAt: d.clk.Now().UTC(),
		}, expected)
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrLeaseNotHeld):
		d.handleLostLeaseOnConfigWrite()
		return fmt.Errorf("%w: %w", ErrConflict, err)
	case errors.Is(err, store.ErrConflict):
		return fmt.Errorf("%w: %w", ErrConflict, err)
	default:
		return fmt.Errorf("%w: %w", ErrStoreUnavailable, err)
	}
}

// restoreCanonical puts files back in the database as they were before changes that failed.
func (d *Daemon) restoreCanonical(ctx context.Context, changes []rpc.ConfigFileChange, before []fileBefore) {
	if d.canonicalStore == nil || len(changes) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for i, ch := range slices.Backward(changes) {
		var err error
		if before[i].existed {
			_, err = d.putCanonical(ctx, store.CanonicalConfigFile{
				Path:      ch.Path,
				Content:   textenc.DecodeBytes(before[i].data),
				SHA256:    before[i].sha,
				UpdatedBy: d.opts.Name,
				UpdatedAt: d.clk.Now().UTC(),
			}, "")
		} else if err = d.deleteCanonical(ctx, ch.Path, ""); errors.Is(err, store.ErrNotFound) {
			err = nil
		}
		if err != nil {
			d.logger.Error("cannot restore a configuration file in the database", "path", ch.Path, "err", err)
		}
	}
}

// writeChangesToDisk writes changes in the configuration directory. When one fails, it puts back those
// already written.
func (d *Daemon) writeChangesToDisk(absBase string, changes []rpc.ConfigFileChange, before []fileBefore) error {
	root, err := os.OpenRoot(absBase)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	for i, ch := range changes {
		if ch.Delete {
			err = root.Remove(filepath.FromSlash(ch.Path))
		} else {
			err = d.writeConfigFile(root, ch.Path, []byte(ch.Content))
		}
		if err == nil {
			continue
		}
		for j, done := range slices.Backward(changes[:i]) {
			var undo error
			if before[j].existed {
				undo = writeFileAtomicInRoot(root, done.Path, before[j].data)
			} else {
				undo = root.Remove(filepath.FromSlash(done.Path))
			}
			if undo != nil {
				d.logger.Error("cannot restore a configuration file", "path", done.Path, "err", undo)
			}
		}
		return err
	}
	if d.canonicalStore != nil {
		for _, ch := range changes {
			if ch.Delete {
				d.files.forget(ch.Path)
			} else {
				d.files.agree(ch.Path, ch.Content)
			}
		}
		d.files.save()
	}
	return nil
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

	_, reloadResp, err := d.commitConfigFiles(ctx, absBase, rpc.SaveConfigFilesRequest{
		Changes:          []rpc.ConfigFileChange{{Path: cleaned, Delete: true, ExpectedSHA256: req.ExpectedSHA256}},
		Author:           req.Author,
		LeaderEpoch:      req.LeaderEpoch,
		DelegatedContact: req.DelegatedContact,
	})
	if err != nil {
		return reloadResp, err
	}

	recCtx, cancel := d.detachReconcileContext(ctx)
	defer cancel()
	d.Reconcile(recCtx)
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
		if formername.IsStateDir(seg) {
			return "", fmt.Errorf("%w: internal state directory %s is not permitted", errInvalidConfigPath, seg)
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

func findOverlay(overlays []fileOverlay, rel string) *fileOverlay {
	for i := range overlays {
		if overlays[i].matches(rel) {
			return &overlays[i]
		}
	}
	return nil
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
		if formername.IsStateDir(seg) {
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
// lexically against UNC/device paths, volume mismatches, traversal, and .fushinban segments,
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
func collectVirtualConfigFiles(absBase string, overlays ...fileOverlay) (map[string]string, error) {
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
		if overlay := findOverlay(overlays, relPath); overlay != nil {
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
		if overlay := findOverlay(overlays, norm); overlay != nil {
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
		inside := slices.DeleteFunc(slices.Clone(overlays), func(o fileOverlay) bool {
			return o.delete || o.path == "" || !isPathUnderDir(o.path, normDir)
		})
		visitInside := func() error {
			for _, o := range inside {
				if strings.HasSuffix(strings.ToLower(o.path), ".cfg") {
					if err := visitFile(o.path); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if sErr != nil {
			if errors.Is(sErr, os.ErrNotExist) && len(inside) > 0 {
				return visitInside() // to write the files creates the directory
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
			if formername.IsStateDir(e.Name()) {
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
			if overlay := findOverlay(overlays, childRel); overlay != nil && overlay.delete {
				continue
			}
			if err := visitFile(childRel); err != nil {
				return err
			}
		}

		return visitInside()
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
