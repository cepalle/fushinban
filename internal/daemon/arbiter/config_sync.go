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
	dir            string
	satellitesFile string
	excluded       canonicalExclusions
	load           func(string) (*config.CompiledConfig, config.ValidationResult, error)
	clk            clock.Clock
	logger         *slog.Logger
	// agreed maps a path to the hash of the content both sides had. It is nil when this
	// directory was never synchronized: then nothing tells which side changed.
	agreed map[string]string
}

func newConfigSync(dir, satellitesFile string, excluded canonicalExclusions, load func(string) (*config.CompiledConfig, config.ValidationResult, error), clk clock.Clock, logger *slog.Logger) *configSync {
	s := &configSync{dir: dir, satellitesFile: satellitesFile, excluded: excluded, load: load, clk: clk, logger: logger}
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

// loadsAlone reports whether the files of the database are a valid configuration by themselves,
// validated strictly in memory via config.ParseFiles without staging to /tmp.
func (s *configSync) loadsAlone(canonical map[string]string) bool {
	if len(canonical) == 0 {
		return false
	}
	absBase, err := filepath.Abs(s.dir)
	if err != nil {
		return false
	}
	selected, err := collectVirtualConfigFromMap(absBase, canonical)
	if err != nil {
		return false
	}
	_, val, err := compileVirtualConfig(absBase, s.satellitesFile, selected)
	return err == nil && val.Valid
}

// syncCanonicalConfigOnTakeover runs when this Arbiter becomes the leader. It takes what the
// previous leader or the web editor recorded, and records what changed on this disk. An empty
// database receives the whole directory. All DB RPCs execute outside d.fileMu so file readers
// are never blocked on database network I/O.
func (d *Daemon) syncCanonicalConfigOnTakeover(ctx context.Context) error {
	if d.canonicalStore == nil || d.opts.ReadOnlyConfig {
		return nil
	}
	d.mutateMu.Lock()
	defer d.mutateMu.Unlock()

	files, err := d.canonicalStore.ListCanonicalConfigFiles(ctx)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return d.seedCanonicalConfig(ctx)
	}

	d.fileMu.Lock()
	edits, changed, err := d.files.pull(files)
	var (
		compiled *config.CompiledConfig
		val      config.ValidationResult
		loadErr  error
		entries  []domain.ConfigFileEntry
		listErr  error
	)
	if err == nil && changed {
		compiled, val, loadErr = d.loadDir(d.opts.ConfigDir)
	}
	if err == nil && loadErr == nil && len(edits) > 0 {
		entries, listErr = listConfigFilesLocked(d.opts.ConfigDir, true, d.excludedCanonical)
	}
	d.fileMu.Unlock()

	if err != nil {
		return err
	}
	if loadErr != nil {
		return loadErr
	}
	if listErr != nil {
		return listErr
	}
	if err := d.recordLocalFiles(ctx, files, edits, entries); err != nil {
		return err
	}
	if changed {
		d.applyCompiledConfig(compiled, val)
	}
	return nil
}

func (d *Daemon) seedCanonicalConfig(ctx context.Context) error {
	if d.opts.ReadOnlyConfig || d.canonicalStore == nil {
		return nil
	}
	d.fileMu.RLock()
	entries, err := listConfigFilesLocked(d.opts.ConfigDir, true, d.excludedCanonical)
	d.fileMu.RUnlock()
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
	d.fileMu.Lock()
	for _, f := range files {
		d.files.agree(f.Path, f.Content)
	}
	d.files.save()
	d.fileMu.Unlock()
	return nil
}

// syncEntriesToCanonical records a snapshotted view of the config directory to canonical storage
// without holding d.fileMu across DB network I/O. Caller must hold d.mutateMu.
func (d *Daemon) syncEntriesToCanonical(ctx context.Context, entries []domain.ConfigFileEntry) error {
	if d.opts.ReadOnlyConfig || d.canonicalStore == nil {
		return nil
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
	var unchanged []domain.ConfigFileEntry
	for _, e := range entries {
		if h, ok := hashes[e.Path]; ok && h == contentHash(e.Content) {
			delete(differ, e.Path)
			unchanged = append(unchanged, e)
			continue
		}
		differ[e.Path] = true
	}
	if len(unchanged) > 0 {
		d.fileMu.Lock()
		for _, e := range unchanged {
			d.files.agree(e.Path, e.Content)
		}
		d.fileMu.Unlock()
	}
	if err := d.recordLocalFiles(ctx, recorded, slices.Sorted(maps.Keys(differ)), entries); err != nil {
		return err
	}
	d.fileMu.Lock()
	d.files.save()
	d.fileMu.Unlock()
	return nil
}

// recordLocalFiles writes the state of paths (from snapshotted entries) to the database
// without holding d.fileMu across DB RPCs, updating d.files agreed state under brief fileMu.Lock().
func (d *Daemon) recordLocalFiles(ctx context.Context, recorded []store.CanonicalConfigFile, paths []string, entries []domain.ConfigFileEntry) error {
	if len(paths) == 0 {
		return nil
	}
	byPath := make(map[string]domain.ConfigFileEntry, len(entries))
	for _, e := range entries {
		byPath[e.Path] = e
	}
	expected := make(map[string]string, len(recorded))
	for _, f := range recorded {
		expected[f.Path] = f.SHA256
	}
	anySynced := false
	defer func() {
		if anySynced {
			d.fileMu.Lock()
			d.files.save()
			d.fileMu.Unlock()
		}
	}()
	for _, file := range paths {
		entry, exists := byPath[file]
		var err error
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
		d.fileMu.Lock()
		if !exists {
			d.files.forget(file)
		} else {
			d.files.agree(file, entry.Content)
		}
		d.fileMu.Unlock()
		anySynced = true
	}
	d.logger.Info("configuration files changed on disk are now recorded in the database", "files", paths)
	return nil
}
