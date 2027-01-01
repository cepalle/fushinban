// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

// --- Leases. They are compared with the clock of the database, which all the processes share. ---

// AcquireOrRenewLease implements store.LeaseStore.
func (s *Store) AcquireOrRenewLease(ctx context.Context, key, holder string, ttl time.Duration) (lease store.Lease, held bool, err error) {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(holder) == "" || ttl <= 0 {
		return store.Lease{}, false, store.ErrValidation
	}
	err = s.update(ctx, lockLease+key, func(u *unit) error {
		current, exists, err := getJSON[store.Lease](ctx, u, leaseTable, nameKey(key))
		if err != nil {
			return err
		}
		now, err := u.Now(ctx)
		if err != nil {
			return err
		}
		expired := !current.ExpiresAt.After(now)
		if exists && !expired && current.Holder != holder {
			lease, held = current, false
			return nil
		}
		lease, held = store.Lease{Key: key, Holder: holder, Epoch: current.Epoch, ExpiresAt: now.Add(ttl)}, true
		if !exists || expired {
			lease.Epoch++
		}
		return putJSON(u, leaseTable, nameKey(key), "", lease)
	})
	if err != nil {
		return store.Lease{}, false, err
	}
	return lease, held, nil
}

// ReleaseLease implements store.LeaseStore.
func (s *Store) ReleaseLease(ctx context.Context, key, holder string) error {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(holder) == "" {
		return store.ErrValidation
	}
	return s.update(ctx, lockLease+key, func(u *unit) error {
		lease, exists, err := getJSON[store.Lease](ctx, u, leaseTable, nameKey(key))
		if err != nil {
			return err
		}
		now, err := u.Now(ctx)
		if err != nil {
			return err
		}
		if !exists || lease.Holder != holder || !lease.ExpiresAt.After(now) {
			return store.ErrLeaseNotHeld
		}
		lease.ExpiresAt = now.Add(-time.Second)
		return putJSON(u, leaseTable, nameKey(key), "", lease)
	})
}

// GetLease implements store.LeaseStore.
func (s *Store) GetLease(ctx context.Context, key string) (*store.Lease, error) {
	var lease store.Lease
	err := s.eng.Update(ctx, func(tx Tx) error {
		current, exists, err := readJSON[store.Lease](ctx, tx, leaseTable, nameKey(key))
		if err != nil {
			return err
		}
		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}
		if !exists || !current.ExpiresAt.After(now) {
			return store.ErrNotFound
		}
		lease = current
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &lease, nil
}

// ListActiveLeases implements store.LeaseLister.
func (s *Store) ListActiveLeases(ctx context.Context) ([]store.Lease, error) {
	var out []store.Lease
	err := s.eng.Update(ctx, func(tx Tx) error {
		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}
		all, err := readAll[store.Lease](ctx, tx, leaseTable, Range{})
		if err != nil {
			return err
		}
		out = out[:0]
		for _, l := range all {
			if l.ExpiresAt.After(now) {
				out = append(out, l)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b store.Lease) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

// EnsureMinFencingEpochs implements store.FencingEpochAdvancer.
func (s *Store) EnsureMinFencingEpochs(ctx context.Context, minLeaderEpoch, minSchedulerEpoch int64) error {
	if minLeaderEpoch > 0 {
		for _, key := range []string{"arbiter:leader", "__copy_epoch_floor__"} {
			if err := s.update(ctx, lockLease+key, func(u *unit) error {
				current, exists, err := getJSON[store.Lease](ctx, u, leaseTable, nameKey(key))
				if err != nil {
					return err
				}
				if exists && current.Epoch >= minLeaderEpoch {
					return nil
				}
				now, err := u.Now(ctx)
				if err != nil {
					return err
				}
				current.Key = key
				if current.Holder == "" {
					current.Holder = "db-copy"
				}
				current.Epoch = minLeaderEpoch
				if !current.ExpiresAt.After(now) {
					current.ExpiresAt = now.Add(-time.Second)
				}
				return putJSON(u, leaseTable, nameKey(key), "", current)
			}); err != nil {
				return err
			}
		}
	}
	if minSchedulerEpoch > 0 {
		const floorKey = "__copy_epoch_floor__"
		if err := s.update(ctx, lockState, func(u *unit) error {
			current, exists, err := getJSON[store.BrokCursor](ctx, u, cursorTable, nameKey(floorKey))
			if err != nil {
				return err
			}
			if exists && current.SchedulerEpoch >= minSchedulerEpoch {
				return nil
			}
			now, err := u.Now(ctx)
			if err != nil {
				return err
			}
			return putJSON(u, cursorTable, nameKey(floorKey), "", store.BrokCursor{
				SchedulerName:  floorKey,
				SchedulerEpoch: minSchedulerEpoch,
				LastSeq:        current.LastSeq,
				UpdatedAt:      now,
			})
		}); err != nil {
			return err
		}
	}
	return nil
}

// verifyLease returns the lease of key if it still has the given epoch.
func verifyLease(ctx context.Context, u *unit, key string, epoch int64) (store.Lease, error) {
	lease, exists, err := getJSON[store.Lease](ctx, u, leaseTable, nameKey(key))
	if err != nil {
		return lease, err
	}
	now, err := u.Now(ctx)
	if err != nil {
		return lease, err
	}
	if epoch <= 0 || !exists || lease.Epoch != epoch || !lease.ExpiresAt.After(now) {
		return lease, store.ErrLeaseNotHeld
	}
	return lease, nil
}

// --- Configuration files that the Arbiters share ---

type configDoc struct {
	File store.CanonicalConfigFile `json:"file"`
	// Epoch is that of the leader that wrote the file.
	Epoch int64 `json:"epoch,omitempty"`
}

// updateConfig runs a write of the shared configuration. leaseKey, unless empty, is the lease that
// the caller must still hold. No one else can take it before the end.
func (s *Store) updateConfig(ctx context.Context, leaseKey string, leaderEpoch int64, fn func(*unit) error) error {
	lock := ""
	if leaseKey != "" {
		lock = lockLease + leaseKey
	}
	return s.update(ctx, lock, func(u *unit) error {
		if err := u.Lock(ctx, lockConfig); err != nil {
			return err
		}
		if leaseKey != "" {
			if _, err := verifyLease(ctx, u, leaseKey, leaderEpoch); err != nil {
				return err
			}
		}
		return fn(u)
	})
}

// ListCanonicalConfigFiles implements store.CanonicalConfigStore.
func (s *Store) ListCanonicalConfigFiles(ctx context.Context) ([]store.CanonicalConfigFile, error) {
	docs, err := readAll[configDoc](ctx, s.eng, configTable, Range{})
	if err != nil {
		return nil, err
	}
	out := make([]store.CanonicalConfigFile, len(docs))
	for i, d := range docs {
		out[i] = d.File
	}
	slices.SortFunc(out, func(a, b store.CanonicalConfigFile) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// GetCanonicalConfigFile implements store.CanonicalConfigStore.
func (s *Store) GetCanonicalConfigFile(ctx context.Context, path string) (*store.CanonicalConfigFile, error) {
	d, err := found(readJSON[configDoc](ctx, s.eng, configTable, nameKey(strings.TrimSpace(path))))
	if err != nil {
		return nil, err
	}
	return &d.File, nil
}

// PutCanonicalConfigFile implements store.CanonicalConfigStore.
func (s *Store) PutCanonicalConfigFile(ctx context.Context, file store.CanonicalConfigFile, expectedSHA256 string) (*store.CanonicalConfigFile, error) {
	return s.PutCanonicalConfigFileFenced(ctx, file, expectedSHA256, "", 0)
}

func contentSHA256(file store.CanonicalConfigFile) string {
	if file.SHA256 != "" {
		return file.SHA256
	}
	sum := sha256.Sum256([]byte(file.Content))
	return hex.EncodeToString(sum[:])
}

// PutCanonicalConfigFileFenced implements store.CanonicalConfigStore.
func (s *Store) PutCanonicalConfigFileFenced(ctx context.Context, file store.CanonicalConfigFile, expectedSHA256, leaseKey string, leaderEpoch int64) (*store.CanonicalConfigFile, error) {
	file.Path = strings.TrimSpace(file.Path)
	if file.Path == "" {
		return nil, store.ErrValidation
	}
	file.SHA256 = contentSHA256(file)
	if file.UpdatedAt.IsZero() {
		file.UpdatedAt = time.Now().UTC()
	}
	err := s.updateConfig(ctx, leaseKey, leaderEpoch, func(u *unit) error {
		current, exists, err := getJSON[configDoc](ctx, u, configTable, nameKey(file.Path))
		if err != nil {
			return err
		}
		if current.Epoch > leaderEpoch {
			return store.ErrStaleEpoch
		}
		if expectedSHA256 != "" && (!exists || current.File.SHA256 != expectedSHA256) {
			return store.ErrConflict
		}
		file.Version = current.File.Version + 1
		return putJSON(u, configTable, nameKey(file.Path), "", configDoc{File: file, Epoch: leaderEpoch})
	})
	if err != nil {
		return nil, err
	}
	return &file, nil
}

// DeleteCanonicalConfigFile implements store.CanonicalConfigStore.
func (s *Store) DeleteCanonicalConfigFile(ctx context.Context, path string) error {
	return s.DeleteCanonicalConfigFileFenced(ctx, path, "", "", 0)
}

// DeleteCanonicalConfigFileFenced implements store.CanonicalConfigStore.
func (s *Store) DeleteCanonicalConfigFileFenced(ctx context.Context, path, expectedSHA256, leaseKey string, leaderEpoch int64) error {
	key := nameKey(strings.TrimSpace(path))
	return s.updateConfig(ctx, leaseKey, leaderEpoch, func(u *unit) error {
		current, exists, err := getJSON[configDoc](ctx, u, configTable, key)
		if err != nil {
			return err
		}
		if !exists {
			return store.ErrNotFound
		}
		if current.Epoch > leaderEpoch {
			return store.ErrStaleEpoch
		}
		if expectedSHA256 != "" && current.File.SHA256 != expectedSHA256 {
			return store.ErrConflict
		}
		u.remove(configTable, key)
		return nil
	})
}

// SeedCanonicalConfigFiles implements store.CanonicalConfigStore.
func (s *Store) SeedCanonicalConfigFiles(ctx context.Context, files []store.CanonicalConfigFile) (seeded bool, err error) {
	if len(files) == 0 {
		return false, nil
	}
	err = s.updateConfig(ctx, "", 0, func(u *unit) error {
		seeded = false
		held, err := u.Scan(ctx, configTable, Range{Limit: 1})
		if err != nil || len(held) > 0 {
			return err
		}
		seen := make(map[string]bool, len(files))
		for _, f := range files {
			f.Path = strings.TrimSpace(f.Path)
			if f.Path == "" {
				return store.ErrValidation
			}
			if seen[f.Path] {
				continue
			}
			seen[f.Path] = true
			f.SHA256, f.Version = contentSHA256(f), 1
			if f.UpdatedAt.IsZero() {
				f.UpdatedAt = time.Now().UTC()
			}
			if err := putJSON(u, configTable, nameKey(f.Path), "", configDoc{File: f}); err != nil {
				return err
			}
		}
		seeded = true
		return nil
	})
	return seeded && err == nil, err
}

// ApplyCanonicalConfigBatchFenced implements store.CanonicalConfigBatchStore atomically in one transaction.
func (s *Store) ApplyCanonicalConfigBatchFenced(ctx context.Context, leaseKey string, leaseEpoch int64, puts []domain.ConfigFileEntry, deletes []string) error {
	now := time.Now().UTC()
	cleanPuts := make([]store.CanonicalConfigFile, len(puts))
	for i, p := range puts {
		path := strings.TrimSpace(p.Path)
		if path == "" {
			return store.ErrValidation
		}
		f := store.CanonicalConfigFile{
			Path:      path,
			Content:   p.Content,
			SHA256:    p.SHA256,
			UpdatedAt: p.UpdatedAt,
		}
		f.SHA256 = contentSHA256(f)
		if f.UpdatedAt.IsZero() {
			f.UpdatedAt = now
		}
		cleanPuts[i] = f
	}
	cleanDeletes := make([]string, len(deletes))
	for i, d := range deletes {
		path := strings.TrimSpace(d)
		if path == "" {
			return store.ErrValidation
		}
		cleanDeletes[i] = path
	}

	return s.updateConfig(ctx, leaseKey, leaseEpoch, func(u *unit) error {
		keys := make([]string, 0, len(cleanPuts)+len(cleanDeletes))
		for _, p := range cleanPuts {
			keys = append(keys, nameKey(p.Path))
		}
		for _, d := range cleanDeletes {
			keys = append(keys, nameKey(d))
		}
		if err := u.load(ctx, configTable, keys...); err != nil {
			return err
		}
		// Pre-check stale epoch across every target path before mutating anything.
		for _, p := range cleanPuts {
			current, exists, err := getJSON[configDoc](ctx, u, configTable, nameKey(p.Path))
			if err != nil {
				return err
			}
			if exists && current.Epoch > leaseEpoch {
				return store.ErrStaleEpoch
			}
		}
		for _, d := range cleanDeletes {
			current, exists, err := getJSON[configDoc](ctx, u, configTable, nameKey(d))
			if err != nil {
				return err
			}
			if exists && current.Epoch > leaseEpoch {
				return store.ErrStaleEpoch
			}
		}
		for _, d := range cleanDeletes {
			u.remove(configTable, nameKey(d))
		}
		for _, f := range cleanPuts {
			current, _, err := getJSON[configDoc](ctx, u, configTable, nameKey(f.Path))
			if err != nil {
				return err
			}
			f.Version = current.File.Version + 1
			if err := putJSON(u, configTable, nameKey(f.Path), "", configDoc{File: f, Epoch: leaseEpoch}); err != nil {
				return err
			}
		}
		return nil
	})
}

// MaxFencingEpochs implements store.FencingEpochStore.
func (s *Store) MaxFencingEpochs(ctx context.Context) (leaderEpoch, schedulerEpoch int64, err error) {
	leases, err := readAll[store.Lease](ctx, s.eng, leaseTable, Range{})
	if err != nil {
		return 0, 0, err
	}
	for _, l := range leases {
		leaderEpoch = max(leaderEpoch, l.Epoch)
	}
	files, err := readAll[configDoc](ctx, s.eng, configTable, Range{})
	if err != nil {
		return 0, 0, err
	}
	for _, f := range files {
		leaderEpoch = max(leaderEpoch, f.Epoch)
	}
	cursors, err := readAll[store.BrokCursor](ctx, s.eng, cursorTable, Range{})
	if err != nil {
		return 0, 0, err
	}
	for _, c := range cursors {
		schedulerEpoch = max(schedulerEpoch, c.SchedulerEpoch)
	}
	owners, err := readAll[ownerDoc](ctx, s.eng, ownerTable, Range{})
	if err != nil {
		return 0, 0, err
	}
	for _, o := range owners {
		leaderEpoch = max(leaderEpoch, o.Owner.LeaderEpoch)
		schedulerEpoch = max(schedulerEpoch, o.Owner.SchedulerEpoch)
	}
	return leaderEpoch, schedulerEpoch, nil
}

// --- Daemons ---

func putDaemon(u *unit, d domain.DaemonInfo) error {
	return putJSON(u, daemonTable, nameKey(d.Name), "", d)
}

// UpsertDaemon implements store.DaemonStore.
func (s *Store) UpsertDaemon(ctx context.Context, d domain.DaemonInfo) error {
	return s.update(ctx, "", func(u *unit) error { return putDaemon(u, d) })
}

func (s *Store) readDaemons(ctx context.Context) ([]domain.DaemonInfo, error) {
	return readAll[domain.DaemonInfo](ctx, s.eng, daemonTable, Range{})
}

// ListDaemons implements store.DaemonStore.
func (s *Store) ListDaemons(ctx context.Context) ([]domain.DaemonInfo, error) {
	out, err := s.readDaemons(ctx)
	slices.SortFunc(out, func(a, b domain.DaemonInfo) int {
		if a.Role != b.Role {
			return strings.Compare(string(a.Role), string(b.Role))
		}
		if a.Realm != b.Realm {
			return strings.Compare(a.Realm, b.Realm)
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out, err
}
