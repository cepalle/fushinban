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

func (s *Store) AcquireOrRenewLease(_ context.Context, key, holder string, ttl time.Duration) (store.Lease, bool, error) {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(holder) == "" || ttl <= 0 {
		return store.Lease{}, false, store.ErrValidation
	}
	s.mu.Lock()
	defer s.mu.Unlock()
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

func (s *Store) ReleaseLease(_ context.Context, key, holder string) error {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(holder) == "" {
		return store.ErrValidation
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	existing, ok := s.leases[key]
	if !ok || existing.Holder != holder || !existing.ExpiresAt.After(now) {
		return store.ErrLeaseNotHeld
	}
	existing.ExpiresAt = now.Add(-time.Second)
	s.leases[key] = existing
	return nil
}

func (s *Store) GetLease(_ context.Context, key string) (*store.Lease, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now().UTC()
	existing, ok := s.leases[key]
	if !ok || !existing.ExpiresAt.After(now) {
		return nil, store.ErrNotFound
	}
	cp := existing
	return &cp, nil
}

// --- BrokCursorStore ---

func (s *Store) GetBrokCursor(_ context.Context, schedulerName string) (*store.BrokCursor, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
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

func (s *Store) SaveBrokCursor(_ context.Context, cursor store.BrokCursor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveBrokCursorLocked(cursor)
}

// --- CanonicalConfigStore ---

func (s *Store) ListCanonicalConfigFiles(_ context.Context) ([]store.CanonicalConfigFile, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]store.CanonicalConfigFile, 0, len(s.canonicalConfigs))
	for _, f := range s.canonicalConfigs {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (s *Store) GetCanonicalConfigFile(_ context.Context, path string) (*store.CanonicalConfigFile, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	f, ok := s.canonicalConfigs[path]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := f
	return &cp, nil
}

func (s *Store) PutCanonicalConfigFile(ctx context.Context, file store.CanonicalConfigFile, expectedSHA256 string) (*store.CanonicalConfigFile, error) {
	return s.PutCanonicalConfigFileFenced(ctx, file, expectedSHA256, "", 0)
}

func (s *Store) PutCanonicalConfigFileFenced(_ context.Context, file store.CanonicalConfigFile, expectedSHA256, leaseKey string, leaderEpoch int64) (*store.CanonicalConfigFile, error) {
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

	s.mu.Lock()
	defer s.mu.Unlock()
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

func (s *Store) DeleteCanonicalConfigFileFenced(_ context.Context, path, expectedSHA256, leaseKey string, leaderEpoch int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	if leaseKey != "" {
		if err := s.verifyLeaseLocked(leaseKey, leaderEpoch, now); err != nil {
			return err
		}
	}
	existing, ok := s.canonicalConfigs[path]
	if !ok {
		return store.ErrNotFound
	}
	if expectedSHA256 != "" && existing.SHA256 != expectedSHA256 {
		return store.ErrConflict
	}
	if existingEpoch := s.canonicalEpochs[path]; existingEpoch > 0 && existingEpoch > leaderEpoch {
		return store.ErrStaleEpoch
	}
	delete(s.canonicalConfigs, path)
	delete(s.canonicalEpochs, path)
	return nil
}

func (s *Store) SeedCanonicalConfigFiles(_ context.Context, files []store.CanonicalConfigFile) (bool, error) {
	if len(files) == 0 {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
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

// --- NotificationOutboxStore ---

func (s *Store) EnqueueOutbox(_ context.Context, entry store.OutboxEntry) error {
	if strings.TrimSpace(entry.ID) == "" || strings.TrimSpace(entry.IdempotencyKey) == "" || strings.TrimSpace(entry.SchedulerName) == "" {
		return store.ErrValidation
	}
	now := time.Now().UTC()
	if entry.MaxAttempts <= 0 {
		entry.MaxAttempts = 5
	}
	if entry.Status == "" {
		entry.Status = "pending"
	}
	if entry.NextAttemptAt.IsZero() {
		entry.NextAttemptAt = now
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = now
	}
	if entry.UpdatedAt.IsZero() {
		entry.UpdatedAt = now
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.outbox[entry.ID]; exists {
		return nil
	}
	if _, exists := s.outboxByIdemp[entry.IdempotencyKey]; exists {
		return nil
	}
	s.outbox[entry.ID] = cloneOutboxEntry(entry)
	s.outboxByIdemp[entry.IdempotencyKey] = entry.ID
	return nil
}

const outboxClaimTTL = 60 * time.Second

func (s *Store) MarkOutboxDelivered(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.outbox[id]
	if !ok {
		return store.ErrNotFound
	}
	e.Status = "delivered"
	e.UpdatedAt = time.Now().UTC()
	s.outbox[id] = e
	delete(s.outboxClaims, id)
	return nil
}

func (s *Store) MarkOutboxRetry(_ context.Context, id, lastErr string, nextAttempt time.Time, deadLetter bool) error {
	if nextAttempt.IsZero() {
		nextAttempt = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.outbox[id]
	if !ok || e.Status != "pending" {
		return store.ErrNotFound
	}
	e.Attempts++
	e.LastError = lastErr
	e.NextAttemptAt = nextAttempt
	if deadLetter || e.Attempts >= e.MaxAttempts {
		e.Status = "dead_letter"
	} else {
		e.Status = "pending"
	}
	e.UpdatedAt = time.Now().UTC()
	s.outbox[id] = e
	delete(s.outboxClaims, id)
	return nil
}

func (s *Store) LoadPendingOutbox(_ context.Context, schedulerName string, limit int) ([]store.OutboxEntry, error) {
	limit = clampHistoryLimit(limit)
	now := time.Now().UTC()
	claimer := schedulerName
	if claimer == "" {
		claimer = "memory"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.OutboxEntry
	for id, e := range s.outbox {
		if e.Status != "pending" {
			continue
		}
		if schedulerName != "" && e.SchedulerName != schedulerName {
			continue
		}
		if e.NextAttemptAt.After(now) {
			continue
		}
		if claim, claimed := s.outboxClaims[id]; claimed && claim.until.After(now) {
			continue
		}
		out = append(out, cloneOutboxEntry(e))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].NextAttemptAt.Equal(out[j].NextAttemptAt) {
			return out[i].NextAttemptAt.Before(out[j].NextAttemptAt)
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	claimUntil := now.Add(outboxClaimTTL)
	for _, e := range out {
		s.outboxClaims[e.ID] = outboxClaim{by: claimer, until: claimUntil}
	}
	return out, nil
}

func (s *Store) LoadPendingOutboxForHosts(_ context.Context, hostNames []string, limit int) ([]store.OutboxEntry, error) {
	if len(hostNames) == 0 {
		return nil, nil
	}
	limit = clampHistoryLimit(limit)
	now := time.Now().UTC()
	wanted := make(map[string]bool, len(hostNames))
	for _, h := range hostNames {
		wanted[h] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.OutboxEntry
	for id, e := range s.outbox {
		if e.Status != "pending" {
			continue
		}
		if !wanted[e.Request.HostName] {
			continue
		}
		if e.NextAttemptAt.After(now) {
			continue
		}
		if claim, claimed := s.outboxClaims[id]; claimed && claim.until.After(now) {
			continue
		}
		out = append(out, cloneOutboxEntry(e))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].NextAttemptAt.Equal(out[j].NextAttemptAt) {
			return out[i].NextAttemptAt.Before(out[j].NextAttemptAt)
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	claimUntil := now.Add(outboxClaimTTL)
	for _, e := range out {
		s.outboxClaims[e.ID] = outboxClaim{by: "memory", until: claimUntil}
	}
	return out, nil
}

func cloneOutboxEntry(in store.OutboxEntry) store.OutboxEntry {
	out := in
	if len(in.Request.CommandArgs) > 0 {
		out.Request.CommandArgs = append([]string(nil), in.Request.CommandArgs...)
	}
	return out
}
