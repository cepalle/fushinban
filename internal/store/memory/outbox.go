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

// ownerCanTakeOver enforces strict epoch monotonicity across distinct owners while
// allowing idempotent re-takeover by the same owner_id at equal epochs.
func ownerCanTakeOver(next, cur domain.AlertOwner) bool {
	if next.LeaderEpoch != cur.LeaderEpoch {
		return next.LeaderEpoch > cur.LeaderEpoch
	}
	if next.SchedulerEpoch != cur.SchedulerEpoch {
		return next.SchedulerEpoch > cur.SchedulerEpoch
	}
	return next.ID == cur.ID
}

// ownsHostLocked reports whether ownerID may still send an alert decided during term.
func (s *Store) ownsHostLocked(ownerID, host string, term int64) bool {
	return term == 0 || (s.alertOwners[host].ID == ownerID && s.alertTerms[host] == term)
}

func (s *Store) TakeOverAlerts(ctx context.Context, owner domain.AlertOwner, known map[string]int64) (domain.AlertTakeover, error) {
	if err := checkCtx(ctx); err != nil {
		return domain.AlertTakeover{}, err
	}
	if strings.TrimSpace(owner.ID) == "" {
		return domain.AlertTakeover{}, store.ErrValidation
	}
	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()
	for h := range known {
		if cur, ok := s.alertOwners[h]; ok && !ownerCanTakeOver(owner, cur) {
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

func (s *Store) EnqueueOutbox(ctx context.Context, ownerID string, entry store.OutboxEntry) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if err := store.NormalizeOutboxEntry(&entry, time.Now().UTC()); err != nil {
		return err
	}
	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()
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
	cloned := entry.Clone()
	s.outbox[entry.ID] = cloned
	s.outboxByIdemp[entry.IdempotencyKey] = entry.ID
	// Ordered by the time alerts were raised: a write that failed the first time arrives late.
	at := len(s.outboxOrder)
	for at > 0 && s.outbox[s.outboxOrder[at-1]].CreatedAt.After(entry.CreatedAt) {
		at--
	}
	s.outboxOrder = slices.Insert(s.outboxOrder, at, entry.ID)

	if (cloned.HostStatus != nil || cloned.ServiceStatus != nil) && cloned.Request.HostName != "" {
		key := domain.ServiceKey{HostName: cloned.Request.HostName, Description: cloned.Request.ServiceDesc}
		if prev, ok := s.alertLatestState[key]; !ok || !cloned.CreatedAt.Before(prev.updatedAt) {
			objType := domain.ObjectHost
			if key.Description != "" {
				objType = domain.ObjectService
			}
			s.alertLatestState[key] = alertLatestRecord{
				entry: store.OutboxEntry{
					Request: domain.NotificationRequest{
						ObjectType:  objType,
						HostName:    key.HostName,
						ServiceDesc: key.Description,
					},
					HostStatus:    cloned.HostStatus,
					ServiceStatus: cloned.ServiceStatus,
					UpdatedAt:     cloned.CreatedAt,
				},
				updatedAt: cloned.CreatedAt,
			}
			observeMapPeak(len(s.alertLatestState), &s.peakAlertLatestState)
		}
	}
	observeMapPeak(len(s.outbox), &s.peakOutbox)
	observeMapPeak(len(s.outboxByIdemp), &s.peakOutboxByIdemp)
	if s.opts.MaxOutboxRows > 0 && len(s.outbox) > s.opts.MaxOutboxRows {
		s.evictExcessOutboxLocked(entry.ID)
	}
}

// evictExcessOutboxLocked enforces MaxOutboxRows by dropping oldest closed/terminal rows first,
// falling back to oldest overall open rows only if open rows alone exceed the cap.
func (s *Store) evictExcessOutboxLocked(keepID string) {
	maxRows := s.opts.MaxOutboxRows
	if maxRows <= 0 || len(s.outbox) <= maxRows {
		return
	}
	closedTarget := len(s.outbox) - maxRows
	if maxRows >= 1000 {
		closedTarget += maxRows / 20
	}
	droppedClosed := 0
	for _, id := range s.outboxOrder {
		if droppedClosed >= closedTarget {
			break
		}
		if id == keepID {
			continue
		}
		e, ok := s.outbox[id]
		if !ok {
			continue
		}
		open := e.Status == domain.OutboxPending || e.Status == domain.OutboxDispatched
		if open {
			continue
		}
		delete(s.outbox, id)
		delete(s.outboxByIdemp, e.IdempotencyKey)
		delete(s.outboxDispatch, id)
		droppedClosed++
	}
	if len(s.outbox) > maxRows {
		for _, id := range s.outboxOrder {
			if len(s.outbox) <= maxRows {
				break
			}
			if id == keepID {
				continue
			}
			e, ok := s.outbox[id]
			if !ok {
				continue
			}
			delete(s.outbox, id)
			delete(s.outboxByIdemp, e.IdempotencyKey)
			delete(s.outboxDispatch, id)
		}
	}
	s.outboxOrder, _ = compactSlice(s.outboxOrder, func(id string) bool {
		_, ok := s.outbox[id]
		return ok
	})
}

func (s *Store) ClaimOutboxDispatch(ctx context.Context, ownerID string, entries []store.OutboxEntry) (domain.OutboxClaims, error) {
	if err := checkCtx(ctx); err != nil {
		return domain.OutboxClaims{}, err
	}
	if len(entries) == 0 {
		return domain.OutboxClaims{}, nil
	}
	now := time.Now().UTC()
	// Pre-validate and normalize EVERY entry before acquiring the lock or mutating any state
	// so invalid entries keep ClaimOutboxDispatch strictly atomic (matching PG transaction rollback).
	type preparedClaim struct {
		entry   store.OutboxEntry
		attempt int
	}
	prepared := make([]preparedClaim, len(entries))
	for i, entry := range entries {
		attempt := entry.Attempts
		entry.Attempts = attempt - 1
		entry.Status = domain.OutboxPending
		if err := store.NormalizeOutboxEntry(&entry, now); err != nil || attempt < 1 {
			return domain.OutboxClaims{}, store.ErrValidation
		}
		prepared[i] = preparedClaim{entry: entry, attempt: attempt}
	}

	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()
	var claims domain.OutboxClaims
	for _, p := range prepared {
		if !s.ownsHostLocked(ownerID, p.entry.Request.HostName, p.entry.HostTerm) {
			claims.NotOwned = append(claims.NotOwned, p.entry.ID)
			continue
		}
		s.insertOutboxLocked(p.entry)
		cur, ok := s.outbox[p.entry.ID]
		if !ok || cur.Attempts >= p.attempt {
			continue
		}
		resumable := cur.Status == domain.OutboxDispatched && s.outboxDispatch[p.entry.ID].by == ownerID
		if cur.Status != domain.OutboxPending && !resumable {
			continue
		}
		cur.Status = domain.OutboxDispatched
		cur.Attempts = p.attempt
		cur.UpdatedAt = now
		s.outbox[p.entry.ID] = cur
		s.outboxDispatch[p.entry.ID] = outboxDispatch{by: ownerID, at: now}
		observeMapPeak(len(s.outboxDispatch), &s.peakOutboxDispatch)
		claims.Granted = append(claims.Granted, p.entry.ID)
	}
	return claims, nil
}

func (s *Store) MarkOutboxDelivered(ctx context.Context, id string) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	return s.updateOutbox(id, func(e *store.OutboxEntry) bool {
		e.Status = domain.OutboxDelivered
		return true
	})
}

func (s *Store) MarkOutboxRetry(ctx context.Context, id string, attempt int, lastErr string, nextAttempt time.Time, deadLetter bool) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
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

func (s *Store) MarkOutboxUnconfirmed(ctx context.Context, id, reason string) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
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
	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()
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

func (s *Store) LoadPendingOutboxForHosts(ctx context.Context, hostNames []string, limit int) ([]store.OutboxEntry, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.outboxMu.RLock()
	defer s.outboxMu.RUnlock()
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
	var out []store.OutboxEntry
	for key, rec := range s.alertLatestState {
		if !hosts[key.HostName] {
			continue
		}
		out = append(out, rec.entry.Clone())
	}
	slices.SortFunc(out, func(a, b store.OutboxEntry) int {
		if c := strings.Compare(a.Request.HostName, b.Request.HostName); c != 0 {
			return c
		}
		return strings.Compare(a.Request.ServiceDesc, b.Request.ServiceDesc)
	})
	return out
}

func (s *Store) ExpireForeignDispatches(ctx context.Context, ownerID string, hostNames []string, olderThan time.Duration) ([]store.OutboxEntry, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	wanted := hostSet(hostNames)
	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()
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
	s.outboxMu.RLock()
	defer s.outboxMu.RUnlock()
	out := make([]store.OutboxEntry, 0, len(s.outboxOrder))
	for _, id := range s.outboxOrder {
		e := s.outbox[id]
		out = append(out, e.Clone())
	}
	return out
}

func (s *Store) MaxFencingEpochs(ctx context.Context) (leaderEpoch, schedulerEpoch int64, err error) {
	if err := checkCtx(ctx); err != nil {
		return 0, 0, err
	}
	s.stateMu.RLock()
	for _, l := range s.leases {
		leaderEpoch = max(leaderEpoch, l.Epoch)
	}
	for _, ep := range s.canonicalEpochs {
		leaderEpoch = max(leaderEpoch, ep)
	}
	for _, c := range s.brokCursors {
		schedulerEpoch = max(schedulerEpoch, c.SchedulerEpoch)
	}
	s.stateMu.RUnlock()

	s.outboxMu.RLock()
	for _, o := range s.alertOwners {
		leaderEpoch = max(leaderEpoch, o.LeaderEpoch)
		schedulerEpoch = max(schedulerEpoch, o.SchedulerEpoch)
	}
	s.outboxMu.RUnlock()
	return leaderEpoch, schedulerEpoch, nil
}

// pruneOutboxLocked drops closed alerts and expired latest object state records last touched before cutoff.
func (s *Store) pruneOutboxLocked(cutoff time.Time) int64 {
	var pruned int64
	s.outboxOrder, pruned = compactSlice(s.outboxOrder, func(id string) bool {
		e := s.outbox[id]
		open := e.Status == domain.OutboxPending || e.Status == domain.OutboxDispatched
		if open || !e.UpdatedAt.Before(cutoff) {
			return true
		}
		delete(s.outbox, id)
		delete(s.outboxByIdemp, e.IdempotencyKey)
		delete(s.outboxDispatch, id)
		return false
	})
	for k, rec := range s.alertLatestState {
		if rec.updatedAt.Before(cutoff) {
			delete(s.alertLatestState, k)
			pruned++
		}
	}
	return pruned
}
