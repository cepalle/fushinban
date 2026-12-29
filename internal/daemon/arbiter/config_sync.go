// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

// StateDirName is the directory, inside the configuration one, for what daemons must remember
// across restarts. Nothing in it is loaded as configuration.
const StateDirName = ".shinken"

const (
	agreedFileName = StateDirName + "/synced.json"
	backupDirName  = StateDirName + "/backup"
	keptBackups    = 20
)

// configSync keeps the .cfg files on disk in step with the database, which other Arbiters and
// the web editor write to. It remembers, across restarts, the version of each file both sides
// last agreed on. That tells an old copy on disk, which is replaced, from a file changed on disk
// while the Arbiter was stopped, which is kept and recorded in the database.
type configSync struct {
	dir      string
	excluded canonicalExclusions
	load     func(string) (*config.CompiledConfig, config.ValidationResult, error)
	clk      clock.Clock
	logger   *slog.Logger
	// agreed maps a path to the hash of the content both sides had. It is nil when this
	// directory was never synchronized: then nothing tells which side changed.
	agreed map[string]string
}

func newConfigSync(dir string, excluded canonicalExclusions, load func(string) (*config.CompiledConfig, config.ValidationResult, error), clk clock.Clock, logger *slog.Logger) *configSync {
	s := &configSync{dir: dir, excluded: excluded, load: load, clk: clk, logger: logger}
	raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(agreedFileName))) // #nosec G304 -- fixed name in the configuration directory
	if err == nil {
		err = json.Unmarshal(raw, &s.agreed)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		logger.Warn("cannot read which configuration files are in step with the database", "err", err)
		s.agreed = nil
	}
	return s
}

// contentHash ignores the encoding and the line endings, which the database does not keep.
func contentHash(content string) string {
	return sha256Hex([]byte(textenc.DecodeBytes([]byte(content))))
}

func (s *configSync) agree(file, content string) {
	if s.agreed == nil {
		s.agreed = make(map[string]string)
	}
	s.agreed[file] = contentHash(content)
}

func (s *configSync) forget(file string) { delete(s.agreed, file) }

func (s *configSync) save() {
	root, err := os.OpenRoot(s.dir)
	if err == nil {
		defer func() { _ = root.Close() }()
		var raw []byte
		if raw, err = json.MarshalIndent(s.agreed, "", "  "); err == nil {
			err = writeFileAtomicInRoot(root, agreedFileName, raw)
		}
	}
	if err != nil {
		s.logger.Warn("cannot remember which configuration files are in step with the database", "err", err)
	}
}

// pull brings the directory in step with files, the content of the database. It leaves alone,
// and returns as edits, what was added, changed or deleted on disk since both sides last agreed.
// It never loses a file: what it overwrites or removes is copied to the backup directory first.
func (s *configSync) pull(files []store.CanonicalConfigFile) (edits []string, changed bool, err error) {
	if err := os.MkdirAll(s.dir, 0o750); err != nil {
		return nil, false, err
	}
	canonical, err := s.canonicalContents(files)
	if err != nil {
		return nil, false, err
	}
	entries, err := listConfigFilesLocked(s.dir, true, s.excluded)
	if err != nil {
		return nil, false, err
	}
	local := make(map[string]string, len(entries))
	for _, e := range entries {
		local[e.Path] = e.Content
	}

	var stale, conflicts []string
	aloneKnown, alone := false, false
	all := maps.Clone(canonical)
	maps.Copy(all, local)
	for _, file := range slices.Sorted(maps.Keys(all)) {
		onDisk, isLocal := local[file]
		inDB, isCanonical := canonical[file]
		last, synced := s.agreed[file]
		switch {
		case isLocal && isCanonical && contentHash(onDisk) == contentHash(inDB):
		case isLocal && synced && contentHash(onDisk) == last:
			stale = append(stale, file)
		case s.changedOnDiskOnly(file, inDB, isLocal, isCanonical):
			edits = append(edits, file)
		case !isLocal:
			stale = append(stale, file)
		case isCanonical || synced:
			conflicts = append(conflicts, file)
		default:
			// Never synchronized, and unknown to the database: a leftover, unless the
			// configuration of the database does not work without it.
			if !aloneKnown {
				aloneKnown, alone = true, s.loadsAlone(canonical)
			}
			if alone {
				conflicts = append(conflicts, file)
			}
		}
	}

	if len(conflicts) > 0 {
		s.logger.Warn("configuration files differ from the database, the version of the database is used and yours is kept aside",
			"files", conflicts, "backup_dir", filepath.Join(s.dir, filepath.FromSlash(backupDirName)))
	}
	if err := s.overwrite(slices.Concat(stale, conflicts), local, canonical); err != nil {
		return nil, true, err
	}
	if len(edits) > 0 {
		if _, val, loadErr := s.load(s.dir); loadErr != nil || !val.Valid {
			s.logger.Error("configuration files changed on disk are not valid: the last version of the database is used and yours is kept aside",
				"files", edits, "err", newValidationError(loadErr, val), "backup_dir", filepath.Join(s.dir, filepath.FromSlash(backupDirName)))
			if err := s.overwrite(edits, local, canonical); err != nil {
				return nil, true, err
			}
			changed, edits = true, nil
		}
	}

	before := maps.Clone(s.agreed)
	for file := range s.agreed {
		if _, ok := canonical[file]; !ok && !slices.Contains(edits, file) {
			s.forget(file)
		}
	}
	for file, content := range canonical {
		if !slices.Contains(edits, file) {
			s.agree(file, content)
		}
	}
	if !maps.Equal(before, s.agreed) {
		s.save()
	}
	return edits, changed || len(stale)+len(conflicts)+len(edits) > 0, nil
}

func (s *configSync) canonicalContents(files []store.CanonicalConfigFile) (map[string]string, error) {
	absBase, err := filepath.Abs(s.dir)
	if err != nil {
		return nil, err
	}
	resolvedBase, err := evalSymlinksWithMissingTail(absBase, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve config directory: %w", errInvalidConfigPath, err)
	}
	out := make(map[string]string, len(files))
	for _, f := range files {
		cleaned, err := confineConfigPathWithBase(absBase, resolvedBase, f.Path)
		if err != nil {
			return nil, fmt.Errorf("canonical config path %q: %w", f.Path, err)
		}
		if !isExcludedCanonicalPath(cleaned, s.excluded) {
			out[cleaned] = f.Content
		}
	}
	return out, nil
}

// changedOnDiskOnly reports whether the database still has the version both sides agreed on, or
// still ignores the file, so that the difference comes from the disk.
func (s *configSync) changedOnDiskOnly(file, inDB string, isLocal, isCanonical bool) bool {
	if s.agreed == nil || (!isLocal && strings.EqualFold(file, "shinken.cfg")) {
		return false
	}
	last, synced := s.agreed[file]
	if !isCanonical {
		return !synced
	}
	return synced && contentHash(inDB) == last
}

// overwrite replaces files on disk by their version in the database, or removes them.
func (s *configSync) overwrite(files []string, local, canonical map[string]string) error {
	if len(files) == 0 {
		return nil
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	backup := path.Join(backupDirName, s.clk.Now().UTC().Format("20060102T150405.000Z"))
	saved := false
	for _, file := range files {
		if _, isLocal := local[file]; isLocal {
			raw, err := root.ReadFile(filepath.FromSlash(file))
			if err != nil {
				return err
			}
			// The added extension keeps the copy out of any cfg_dir.
			if err := writeFileAtomicInRoot(root, path.Join(backup, file+".bak"), raw); err != nil {
				return fmt.Errorf("keep a copy of %s before replacing it: %w", file, err)
			}
			saved = true
		}
		if content, ok := canonical[file]; ok {
			err = writeFileAtomicInRoot(root, file, []byte(content))
		} else {
			err = root.Remove(filepath.FromSlash(file))
		}
		if err != nil {
			return err
		}
	}
	if saved {
		s.pruneBackups(root)
	}
	return nil
}

func (s *configSync) pruneBackups(root *os.Root) {
	dir, err := root.Open(filepath.FromSlash(backupDirName))
	if err != nil {
		return
	}
	names, err := dir.Readdirnames(-1)
	_ = dir.Close()
	if err != nil || len(names) <= keptBackups {
		return
	}
	slices.Sort(names)
	for _, name := range names[:len(names)-keptBackups] {
		if err := root.RemoveAll(filepath.Join(filepath.FromSlash(backupDirName), name)); err != nil {
			s.logger.Warn("cannot remove an old configuration backup", "backup", name, "err", err)
		}
	}
}

// loadsAlone reports whether the files of the database are a valid configuration by themselves.
func (s *configSync) loadsAlone(canonical map[string]string) bool {
	if len(canonical) == 0 {
		return false
	}
	stage, err := os.MkdirTemp("", "shinken-canonical-check-*")
	if err != nil {
		s.logger.Warn("cannot check the configuration of the database", "err", err)
		return false
	}
	defer func() { _ = os.RemoveAll(stage) }()
	root, err := os.OpenRoot(stage)
	if err != nil {
		s.logger.Warn("cannot check the configuration of the database", "err", err)
		return false
	}
	defer func() { _ = root.Close() }()
	for file, content := range canonical {
		if err := writeFileAtomicInRoot(root, file, []byte(content)); err != nil {
			s.logger.Warn("cannot check the configuration of the database", "file", file, "err", err)
			return false
		}
	}
	absBase, err := filepath.Abs(s.dir)
	if err != nil || rejectExternalStagingIncludes(absBase, root) != nil {
		return false
	}
	_, val, err := s.load(stage)
	return err == nil && val.Valid
}

// syncCanonicalConfigOnTakeover runs when this Arbiter becomes the leader. It takes what the
// previous leader or the web editor recorded, and records what changed on this disk. An empty
// database receives the whole directory.
func (d *Daemon) syncCanonicalConfigOnTakeover(ctx context.Context) error {
	if d.canonicalStore == nil || d.opts.ReadOnlyConfig {
		return nil
	}
	files, err := d.canonicalStore.ListCanonicalConfigFiles(ctx)
	if err != nil {
		return err
	}
	d.fileMu.Lock()
	defer d.fileMu.Unlock()
	if len(files) == 0 {
		return d.seedCanonicalConfigLocked(ctx)
	}
	edits, changed, err := d.files.pull(files)
	if err != nil {
		return err
	}
	if changed {
		if _, err := d.reloadLocked(); err != nil {
			return err
		}
	}
	return d.recordLocalFilesLocked(ctx, files, edits)
}

func (d *Daemon) seedCanonicalConfigLocked(ctx context.Context) error {
	if d.opts.ReadOnlyConfig || d.canonicalStore == nil {
		return nil
	}
	entries, err := listConfigFilesLocked(d.opts.ConfigDir, true, d.excludedCanonical)
	if err != nil || len(entries) == 0 {
		return err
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
	if err != nil || !seeded {
		return err
	}
	for _, f := range files {
		d.files.agree(f.Path, f.Content)
	}
	d.files.save()
	return nil
}

// syncDiskConfigToCanonicalLocked records the whole directory: the operator asked to load it.
func (d *Daemon) syncDiskConfigToCanonicalLocked(ctx context.Context) error {
	if d.opts.ReadOnlyConfig || d.canonicalStore == nil {
		return nil
	}
	entries, err := listConfigFilesLocked(d.opts.ConfigDir, true, d.excludedCanonical)
	if err != nil {
		return err
	}
	recorded, err := d.canonicalStore.ListCanonicalConfigFiles(ctx)
	if err != nil {
		return err
	}
	differ := make(map[string]bool, len(recorded))
	hashes := make(map[string]string, len(recorded))
	for _, f := range recorded {
		if !isExcludedCanonicalPath(f.Path, d.excludedCanonical) {
			differ[f.Path] = true
			hashes[f.Path] = contentHash(f.Content)
		}
	}
	for _, e := range entries {
		if h, ok := hashes[e.Path]; ok && h == contentHash(e.Content) {
			delete(differ, e.Path)
			d.files.agree(e.Path, e.Content)
			continue
		}
		differ[e.Path] = true
	}
	if err := d.recordLocalFilesLocked(ctx, recorded, slices.Sorted(maps.Keys(differ))); err != nil {
		return err
	}
	d.files.save()
	return nil
}

// recordLocalFilesLocked writes the state of paths on disk to the database, whose current
// content is recorded.
func (d *Daemon) recordLocalFilesLocked(ctx context.Context, recorded []store.CanonicalConfigFile, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	entries, err := listConfigFilesLocked(d.opts.ConfigDir, true, d.excludedCanonical)
	if err != nil {
		return err
	}
	byPath := make(map[string]domain.ConfigFileEntry, len(entries))
	for _, e := range entries {
		byPath[e.Path] = e
	}
	expected := make(map[string]string, len(recorded))
	for _, f := range recorded {
		expected[f.Path] = f.SHA256
	}
	defer d.files.save()
	for _, file := range paths {
		entry, exists := byPath[file]
		if !exists {
			err = d.deleteCanonical(ctx, file, expected[file])
			if errors.Is(err, store.ErrNotFound) {
				err = nil
			}
		} else {
			_, err = d.putCanonical(ctx, store.CanonicalConfigFile{
				Path:      file,
				Content:   entry.Content,
				SHA256:    entry.SHA256,
				UpdatedBy: d.opts.Name,
				UpdatedAt: d.clk.Now().UTC(),
			}, expected[file])
		}
		if errors.Is(err, store.ErrLeaseNotHeld) {
			d.handleLostLeaseOnConfigWrite()
		}
		if err != nil {
			return fmt.Errorf("record %s: %w", file, err)
		}
		if !exists {
			d.files.forget(file)
		} else {
			d.files.agree(file, entry.Content)
		}
	}
	d.logger.Info("configuration files changed on disk are now recorded in the database", "files", paths)
	return nil
}
