// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

type outboxDispatch struct {
	by string
	at time.Time
}

func hostSet(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// ownsHostLocked reports whether ownerID may still send an alert decided during term.
func (s *Store) ownsHostLocked(ownerID, host string, term int64) bool {
	return term == 0 || (s.alertOwners[host].ID == ownerID && s.alertTerms[host] == term)
}

func (s *Store) TakeOverAlerts(_ context.Context, owner domain.AlertOwner, known map[string]int64) (domain.AlertTakeover, error) {
	if strings.TrimSpace(owner.ID) == "" {
		return domain.AlertTakeover{}, store.ErrValidation
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for h := range known {
		if cur, ok := s.alertOwners[h]; ok && !owner.Supersedes(cur) {
			return domain.AlertTakeover{}, store.ErrStaleEpoch
		}
	}
	out := domain.AlertTakeover{Terms: make(map[string]int64, len(known))}
	changed := make(map[string]bool)
	for h, term := range known {
		if s.alertOwners[h].ID != owner.ID {
			s.alertTerms[h]++
		}
		s.alertOwners[h] = owner
		out.Terms[h] = s.alertTerms[h]
		changed[h] = s.alertTerms[h] != term
	}
	out.Pending = s.pendingOutboxLocked(changed, store.MaxTakeoverPending)
	out.Latest = s.latestOutboxLocked(changed)
	return out, nil
}

func (s *Store) EnqueueOutbox(_ context.Context, ownerID string, entry store.OutboxEntry) error {
	if err := store.NormalizeOutboxEntry(&entry, time.Now().UTC()); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ownsHostLocked(ownerID, entry.Request.HostName, entry.HostTerm) {
		return store.ErrNotOwner
	}
	s.insertOutboxLocked(entry)
	return nil
}

func (s *Store) insertOutboxLocked(entry store.OutboxEntry) {
	if _, exists := s.outbox[entry.ID]; exists {
		return
	}
	if _, exists := s.outboxByIdemp[entry.IdempotencyKey]; exists {
		return
	}
	entry.HostTerm = 0
	s.outbox[entry.ID] = entry.Clone()
	s.outboxByIdemp[entry.IdempotencyKey] = entry.ID
	// Ordered by the time alerts were raised: a write that failed the first time arrives late.
	at := len(s.outboxOrder)
	for at > 0 && s.outbox[s.outboxOrder[at-1]].CreatedAt.After(entry.CreatedAt) {
		at--
	}
	s.outboxOrder = slices.Insert(s.outboxOrder, at, entry.ID)
}

func (s *Store) ClaimOutboxDispatch(_ context.Context, ownerID string, entries []store.OutboxEntry) (domain.OutboxClaims, error) {
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	var claims domain.OutboxClaims
	for _, entry := range entries {
		attempt := entry.Attempts
		entry.Attempts = attempt - 1
		entry.Status = domain.OutboxPending
		if err := store.NormalizeOutboxEntry(&entry, now); err != nil || attempt < 1 {
			return domain.OutboxClaims{}, store.ErrValidation
		}
		if !s.ownsHostLocked(ownerID, entry.Request.HostName, entry.HostTerm) {
			claims.NotOwned = append(claims.NotOwned, entry.ID)
			continue
		}
		s.insertOutboxLocked(entry)
		cur, ok := s.outbox[entry.ID]
		if !ok || cur.Attempts >= attempt {
			continue
		}
		resumable := cur.Status == domain.OutboxDispatched && s.outboxDispatch[entry.ID].by == ownerID
		if cur.Status != domain.OutboxPending && !resumable {
			continue
		}
		cur.Status = domain.OutboxDispatched
		cur.Attempts = attempt
		cur.UpdatedAt = now
		s.outbox[entry.ID] = cur
		s.outboxDispatch[entry.ID] = outboxDispatch{by: ownerID, at: now}
		claims.Granted = append(claims.Granted, entry.ID)
	}
	return claims, nil
}

func (s *Store) MarkOutboxDelivered(_ context.Context, id string) error {
	return s.updateOutbox(id, func(e *store.OutboxEntry) bool {
		e.Status = domain.OutboxDelivered
		return true
	})
}

func (s *Store) MarkOutboxRetry(_ context.Context, id string, attempt int, lastErr string, nextAttempt time.Time, deadLetter bool) error {
	return s.updateOutbox(id, func(e *store.OutboxEntry) bool {
		if e.Status != domain.OutboxDispatched || e.Attempts != attempt {
			return false
		}
		e.Status = domain.OutboxPending
		if deadLetter {
			e.Status = domain.OutboxDeadLetter
		}
		e.LastError = lastErr
		if !nextAttempt.IsZero() {
			e.NextAttemptAt = nextAttempt
		}
		return true
	})
}

func (s *Store) MarkOutboxUnconfirmed(_ context.Context, id, reason string) error {
	return s.updateOutbox(id, func(e *store.OutboxEntry) bool {
		if e.Status != domain.OutboxDispatched {
			return false
		}
		e.Status = domain.OutboxUnconfirmed
		e.LastError = reason
		return true
	})
}

func (s *Store) updateOutbox(id string, mutate func(*store.OutboxEntry) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.outbox[id]
	if !ok || !mutate(&e) {
		return store.ErrNotFound
	}
	e.UpdatedAt = time.Now().UTC()
	s.outbox[id] = e
	if e.Status != domain.OutboxDispatched {
		delete(s.outboxDispatch, id)
	}
	return nil
}

func (s *Store) LoadPendingOutboxForHosts(_ context.Context, hostNames []string, limit int) ([]store.OutboxEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pendingOutboxLocked(hostSet(hostNames), clampOutboxLimit(limit)), nil
}

func (s *Store) pendingOutboxLocked(hosts map[string]bool, limit int) []store.OutboxEntry {
	var out []store.OutboxEntry
	for _, id := range s.outboxOrder {
		if len(out) == limit {
			break
		}
		if e := s.outbox[id]; e.Status == domain.OutboxPending && hosts[e.Request.HostName] {
			out = append(out, e.Clone())
		}
	}
	return out
}

func (s *Store) latestOutboxLocked(hosts map[string]bool) []store.OutboxEntry {
	seen := make(map[domain.ServiceKey]bool)
	var out []store.OutboxEntry
	for i := len(s.outboxOrder) - 1; i >= 0; i-- {
		e := s.outbox[s.outboxOrder[i]]
		key := domain.ServiceKey{HostName: e.Request.HostName, Description: e.Request.ServiceDesc}
		if (e.HostStatus == nil && e.ServiceStatus == nil) || seen[key] || !hosts[key.HostName] {
			continue
		}
		seen[key] = true
		out = append(out, e.Clone())
	}
	return out
}

func (s *Store) ExpireForeignDispatches(_ context.Context, ownerID string, hostNames []string, olderThan time.Duration) ([]store.OutboxEntry, error) {
	now := time.Now().UTC()
	wanted := hostSet(hostNames)
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.OutboxEntry
	for _, id := range s.outboxOrder {
		e := s.outbox[id]
		disp := s.outboxDispatch[id]
		if e.Status != domain.OutboxDispatched || disp.by == ownerID || now.Sub(disp.at) < olderThan || !wanted[e.Request.HostName] {
			continue
		}
		e.Status = domain.OutboxUnconfirmed
		e.LastError = store.OutboxOwnerLostReason
		e.UpdatedAt = now
		s.outbox[id] = e
		delete(s.outboxDispatch, id)
		out = append(out, e.Clone())
	}
	return out, nil
}

// OutboxEntries returns a copy of the whole register, oldest alert first.
func (s *Store) OutboxEntries() []store.OutboxEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]store.OutboxEntry, 0, len(s.outboxOrder))
	for _, id := range s.outboxOrder {
		e := s.outbox[id]
		out = append(out, e.Clone())
	}
	return out
}

func (s *Store) MaxFencingEpochs(_ context.Context) (leaderEpoch, schedulerEpoch int64, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, o := range s.alertOwners {
		leaderEpoch = max(leaderEpoch, o.LeaderEpoch)
		schedulerEpoch = max(schedulerEpoch, o.SchedulerEpoch)
	}
	for _, c := range s.brokCursors {
		schedulerEpoch = max(schedulerEpoch, c.SchedulerEpoch)
	}
	return leaderEpoch, schedulerEpoch, nil
}

// pruneOutboxLocked drops closed alerts last touched before cutoff.
func (s *Store) pruneOutboxLocked(cutoff time.Time) int64 {
	var pruned int64
	s.outboxOrder = slices.DeleteFunc(s.outboxOrder, func(id string) bool {
		e := s.outbox[id]
		open := e.Status == domain.OutboxPending || e.Status == domain.OutboxDispatched
		if open || !e.UpdatedAt.Before(cutoff) {
			return false
		}
		delete(s.outbox, id)
		delete(s.outboxByIdemp, e.IdempotencyKey)
		pruned++
		return true
	})
	return pruned
}
