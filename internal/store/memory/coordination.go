// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/store"
)

// --- LeaseStore ---

func (s *Store) AcquireOrRenewLease(ctx context.Context, key, holder string, ttl time.Duration) (store.Lease, bool, error) {
	if err := checkCtx(ctx); err != nil {
		return store.Lease{}, false, err
	}
	if strings.TrimSpace(key) == "" || strings.TrimSpace(holder) == "" || ttl <= 0 {
		return store.Lease{}, false, store.ErrValidation
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	now := time.Now().UTC()
	existing, ok := s.leases[key]
	if !ok {
		lease := store.Lease{Key: key, Holder: holder, Epoch: 1, ExpiresAt: now.Add(ttl)}
		s.leases[key] = lease
		return lease, true, nil
	}
	if existing.Holder == holder {
		epoch := existing.Epoch
		if !existing.ExpiresAt.After(now) {
			epoch++
		}
		lease := store.Lease{Key: key, Holder: holder, Epoch: epoch, ExpiresAt: now.Add(ttl)}
		s.leases[key] = lease
		return lease, true, nil
	}
	if !existing.ExpiresAt.After(now) {
		lease := store.Lease{Key: key, Holder: holder, Epoch: existing.Epoch + 1, ExpiresAt: now.Add(ttl)}
		s.leases[key] = lease
		return lease, true, nil
	}
	return existing, false, nil
}

func (s *Store) ReleaseLease(ctx context.Context, key, holder string) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(key) == "" || strings.TrimSpace(holder) == "" {
		return store.ErrValidation
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	now := time.Now().UTC()
	existing, ok := s.leases[key]
	if !ok || existing.Holder != holder || !existing.ExpiresAt.After(now) {
		return store.ErrLeaseNotHeld
	}
	existing.ExpiresAt = now.Add(-time.Second)
	s.leases[key] = existing
	return nil
}

func (s *Store) GetLease(ctx context.Context, key string) (*store.Lease, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	now := time.Now().UTC()
	existing, ok := s.leases[key]
	if !ok || !existing.ExpiresAt.After(now) {
		return nil, store.ErrNotFound
	}
	cp := existing
	return &cp, nil
}

// --- BrokCursorStore ---

func (s *Store) GetBrokCursor(ctx context.Context, schedulerName string) (*store.BrokCursor, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	cur, ok := s.brokCursors[schedulerName]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := cur
	return &cp, nil
}

func (s *Store) saveBrokCursorLocked(cursor store.BrokCursor) error {
	if strings.TrimSpace(cursor.SchedulerName) == "" {
		return store.ErrValidation
	}
	if cursor.UpdatedAt.IsZero() {
		cursor.UpdatedAt = time.Now().UTC()
	}
	if existing, ok := s.brokCursors[cursor.SchedulerName]; ok {
		if cursor.SchedulerEpoch < existing.SchedulerEpoch {
			return store.ErrStaleEpoch
		}
		if cursor.SchedulerEpoch == existing.SchedulerEpoch && cursor.LastSeq < existing.LastSeq {
			cursor.LastSeq = existing.LastSeq
		}
	}
	s.brokCursors[cursor.SchedulerName] = cursor
	return nil
}

func (s *Store) SaveBrokCursor(ctx context.Context, cursor store.BrokCursor) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.saveBrokCursorLocked(cursor)
}

// --- CanonicalConfigStore ---

func (s *Store) ListCanonicalConfigFiles(ctx context.Context) ([]store.CanonicalConfigFile, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	out := make([]store.CanonicalConfigFile, 0, len(s.canonicalConfigs))
	for _, f := range s.canonicalConfigs {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (s *Store) GetCanonicalConfigFile(ctx context.Context, path string) (*store.CanonicalConfigFile, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	p := strings.TrimSpace(path)
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	f, ok := s.canonicalConfigs[p]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := f
	return &cp, nil
}

func (s *Store) PutCanonicalConfigFile(ctx context.Context, file store.CanonicalConfigFile, expectedSHA256 string) (*store.CanonicalConfigFile, error) {
	return s.PutCanonicalConfigFileFenced(ctx, file, expectedSHA256, "", 0)
}

func (s *Store) PutCanonicalConfigFileFenced(ctx context.Context, file store.CanonicalConfigFile, expectedSHA256, leaseKey string, leaderEpoch int64) (*store.CanonicalConfigFile, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	path := strings.TrimSpace(file.Path)
	if path == "" {
		return nil, store.ErrValidation
	}
	sum := file.SHA256
	if sum == "" {
		h := sha256.Sum256([]byte(file.Content))
		sum = hex.EncodeToString(h[:])
	}
	now := time.Now().UTC()
	updatedAt := file.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = now
	}

	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if leaseKey != "" {
		if err := s.verifyLeaseLocked(leaseKey, leaderEpoch, now); err != nil {
			return nil, err
		}
	}
	existing, exists := s.canonicalConfigs[path]
	if existingEpoch := s.canonicalEpochs[path]; existingEpoch > 0 && existingEpoch > leaderEpoch {
		return nil, store.ErrStaleEpoch
	}
	if expectedSHA256 != "" {
		if !exists || existing.SHA256 != expectedSHA256 {
			return nil, store.ErrConflict
		}
	}
	ver := int64(1)
	if exists {
		ver = existing.Version + 1
	}
	saved := store.CanonicalConfigFile{
		Path:      path,
		Content:   file.Content,
		SHA256:    sum,
		Version:   ver,
		UpdatedBy: file.UpdatedBy,
		UpdatedAt: updatedAt,
	}
	s.canonicalConfigs[path] = saved
	s.canonicalEpochs[path] = leaderEpoch
	cp := saved
	return &cp, nil
}

func (s *Store) DeleteCanonicalConfigFile(ctx context.Context, path string) error {
	return s.DeleteCanonicalConfigFileFenced(ctx, path, "", "", 0)
}

func (s *Store) DeleteCanonicalConfigFileFenced(ctx context.Context, path, expectedSHA256, leaseKey string, leaderEpoch int64) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	p := strings.TrimSpace(path)
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	now := time.Now().UTC()
	if leaseKey != "" {
		if err := s.verifyLeaseLocked(leaseKey, leaderEpoch, now); err != nil {
			return err
		}
	}
	existing, ok := s.canonicalConfigs[p]
	if !ok {
		return store.ErrNotFound
	}
	if existingEpoch := s.canonicalEpochs[p]; existingEpoch > 0 && existingEpoch > leaderEpoch {
		return store.ErrStaleEpoch
	}
	if expectedSHA256 != "" && existing.SHA256 != expectedSHA256 {
		return store.ErrConflict
	}
	delete(s.canonicalConfigs, p)
	delete(s.canonicalEpochs, p)
	return nil
}

func (s *Store) SeedCanonicalConfigFiles(ctx context.Context, files []store.CanonicalConfigFile) (bool, error) {
	if err := checkCtx(ctx); err != nil {
		return false, err
	}
	if len(files) == 0 {
		return false, nil
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if len(s.canonicalConfigs) > 0 {
		return false, nil
	}
	now := time.Now().UTC()
	staged := make(map[string]store.CanonicalConfigFile, len(files))
	for _, f := range files {
		p := strings.TrimSpace(f.Path)
		if p == "" {
			return false, store.ErrValidation
		}
		if _, dup := staged[p]; dup {
			continue
		}
		sum := f.SHA256
		if sum == "" {
			h := sha256.Sum256([]byte(f.Content))
			sum = hex.EncodeToString(h[:])
		}
		ts := f.UpdatedAt
		if ts.IsZero() {
			ts = now
		}
		staged[p] = store.CanonicalConfigFile{
			Path:      p,
			Content:   f.Content,
			SHA256:    sum,
			Version:   1,
			UpdatedBy: f.UpdatedBy,
			UpdatedAt: ts,
		}
	}
	s.canonicalConfigs = staged
	s.canonicalEpochs = make(map[string]int64, len(staged))
	return true, nil
}
