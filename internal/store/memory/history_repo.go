// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

func (s *Store) appendStateHistoryLocked(entry domain.StateHistoryEntry, idemp *brokIdempKey) {
	if entry.OccurredAt.IsZero() {
		entry.OccurredAt = time.Now().UTC()
	}
	if s.opts.Sink != nil {
		s.opts.Sink.StateChange(entry, idemp.origin())
		return
	}
	if idemp != nil {
		if _, exists := s.historyIdemp[*idemp]; exists {
			return
		}
		s.historyIdemp[*idemp] = entry.OccurredAt.UTC()
		observeMapPeak(len(s.historyIdemp), &s.peakHistoryIdemp)
	}
	entry.ID = s.nextID.Add(1)
	s.history = append(s.history, entry)
	if s.opts.MaxHistoryRows > 0 && len(s.history) > s.opts.MaxHistoryRows {
		s.history = trimOldestSlice(s.history, s.opts.MaxHistoryRows)
		if len(s.historyIdemp) > s.opts.MaxHistoryRows && len(s.history) > 0 {
			minOcc := s.history[0].OccurredAt
			for i := 1; i < len(s.history); i++ {
				if s.history[i].OccurredAt.Before(minOcc) {
					minOcc = s.history[i].OccurredAt
				}
			}
			for ik, occ := range s.historyIdemp {
				if occ.Before(minOcc) {
					delete(s.historyIdemp, ik)
				}
			}
		}
	}
}

func (s *Store) AppendStateHistory(ctx context.Context, entry domain.StateHistoryEntry) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.histMu.Lock()
	defer s.histMu.Unlock()
	s.appendStateHistoryLocked(entry, nil)
	return nil
}

func (s *Store) filterHistoryLocked(f store.HistoryFilter) []domain.StateHistoryEntry {
	return latestFirst(matching(s.history, store.MatchStateChange(f)), store.StateChangePosition)
}

func matching[T any](entries []T, match func(*T) bool) []T {
	if match == nil {
		return nil
	}
	var out []T
	for i := range entries {
		if match(&entries[i]) {
			out = append(out, entries[i])
		}
	}
	return out
}

func latestFirst[T any](entries []T, position func(*T) store.HistoryCursor) []T {
	sort.Slice(entries, func(i, j int) bool { return position(&entries[j]).OlderThan(position(&entries[i])) })
	return entries
}

// historyLog reads one of the histories of the store.
type historyLog[T any] struct {
	filter   func(*Store, store.HistoryFilter) []T // latest entry first, with histMu held
	position func(*T) store.HistoryCursor
	clone    func([]T) []T
}

func (h historyLog[T]) list(ctx context.Context, s *Store, f store.HistoryFilter) ([]T, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.histMu.RLock()
	defer s.histMu.RUnlock()
	matched := h.filter(s, f)
	matched = matched[min(max(f.Offset, 0), len(matched)):]
	return h.clone(matched[:min(store.ClampHistoryLimit(f.Limit), len(matched))]), nil
}

func (h historyLog[T]) keyset(ctx context.Context, s *Store, f store.HistoryFilter) ([]T, string, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, "", err
	}
	var cur store.HistoryCursor
	if f.Cursor != "" {
		var err error
		if cur, err = store.DecodeHistoryCursor(f.Cursor); err != nil {
			return nil, "", err
		}
	}
	s.histMu.RLock()
	defer s.histMu.RUnlock()
	matched := h.filter(s, f)
	if f.Cursor != "" {
		matched = matched[sort.Search(len(matched), func(i int) bool { return h.position(&matched[i]).OlderThan(cur) }):]
	}
	page, next := store.CutPage(matched, store.ClampHistoryLimit(f.Limit), func(e *T) string { return store.EncodeHistoryCursor(h.position(e)) })
	return h.clone(page), next, nil
}

var stateHistoryLog = historyLog[domain.StateHistoryEntry]{(*Store).filterHistoryLocked, store.StateChangePosition, copySlice}

func (s *Store) ListStateHistory(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, error) {
	return stateHistoryLog.list(ctx, s, f)
}

// EachStateChange implements store.HistoryStore. fn runs without any lock held.
func (s *Store) EachStateChange(ctx context.Context, f store.HistoryFilter, fn func(*domain.StateHistoryEntry) error) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.histMu.RLock()
	matched := copySlice(s.filterHistoryLocked(f))
	s.histMu.RUnlock()
	for i := range slices.Backward(matched) {
		if err := fn(&matched[i]); err != nil {
			return err
		}
	}
	return nil
}

// LastStateChanges implements store.HistoryStore.
func (s *Store) LastStateChanges(ctx context.Context, f store.HistoryFilter, before time.Time) ([]domain.StateHistoryEntry, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	s.histMu.RLock()
	defer s.histMu.RUnlock()
	seen := make(map[domain.ServiceKey]bool)
	var out []domain.StateHistoryEntry
	for _, e := range s.filterHistoryLocked(f) { // latest first
		key := domain.ServiceKey{HostName: e.HostName, Description: e.ServiceDesc}
		if seen[key] || !e.OccurredAt.Before(before) {
			continue
		}
		var known bool
		if e.ServiceDesc == "" {
			_, known = s.hosts[e.HostName]
		} else {
			_, known = s.services[key]
		}
		if known {
			seen[key] = true
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].HostName != out[j].HostName {
			return out[i].HostName < out[j].HostName
		}
		return out[i].ServiceDesc < out[j].ServiceDesc
	})
	return out, nil
}

func (s *Store) ListStateHistoryKeyset(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, string, error) {
	return stateHistoryLog.keyset(ctx, s, f)
}

func (s *Store) appendNotificationLocked(entry store.NotificationLogEntry, idemp *brokIdempKey) {
	if entry.OccurredAt.IsZero() {
		entry.OccurredAt = time.Now().UTC()
	}
	if s.opts.Sink != nil {
		s.opts.Sink.Notification(entry, idemp.origin())
		return
	}
	if idemp != nil {
		if _, exists := s.notifIdemp[*idemp]; exists {
			return
		}
		s.notifIdemp[*idemp] = entry.OccurredAt.UTC()
		observeMapPeak(len(s.notifIdemp), &s.peakNotifIdemp)
	}
	entry.ID = s.nextID.Add(1)
	s.notifications = append(s.notifications, entry)
	if s.opts.MaxNotificationRows > 0 && len(s.notifications) > s.opts.MaxNotificationRows {
		s.notifications = trimOldestSlice(s.notifications, s.opts.MaxNotificationRows)
		if len(s.notifIdemp) > s.opts.MaxNotificationRows && len(s.notifications) > 0 {
			minOcc := s.notifications[0].OccurredAt
			for i := 1; i < len(s.notifications); i++ {
				if s.notifications[i].OccurredAt.Before(minOcc) {
					minOcc = s.notifications[i].OccurredAt
				}
			}
			for ik, occ := range s.notifIdemp {
				if occ.Before(minOcc) {
					delete(s.notifIdemp, ik)
				}
			}
		}
	}
}

func (s *Store) AppendNotification(ctx context.Context, entry store.NotificationLogEntry) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.histMu.Lock()
	defer s.histMu.Unlock()
	s.appendNotificationLocked(entry, nil)
	return nil
}

func (s *Store) filterNotificationsLocked(f store.HistoryFilter) []store.NotificationLogEntry {
	return latestFirst(matching(s.notifications, store.MatchNotification(f)), store.NotificationPosition)
}

var notificationLog = historyLog[store.NotificationLogEntry]{(*Store).filterNotificationsLocked, store.NotificationPosition, copySlice}

func (s *Store) ListNotifications(ctx context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, error) {
	return notificationLog.list(ctx, s, f)
}

func (s *Store) ListNotificationsKeyset(ctx context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, string, error) {
	return notificationLog.keyset(ctx, s, f)
}

func (s *Store) AppendAudit(ctx context.Context, actor, action, target string, details json.RawMessage) error {
	return s.PutAuditEntry(ctx, domain.AuditEntry{
		Actor:      actor,
		Action:     action,
		Target:     target,
		Details:    details,
		OccurredAt: time.Now().UTC(),
	})
}

// PutAuditEntry implements store.AuditEntryWriter, preserving entry.OccurredAt when non-zero.
func (s *Store) PutAuditEntry(ctx context.Context, entry domain.AuditEntry) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.histMu.Lock()
	defer s.histMu.Unlock()
	if len(entry.Details) == 0 {
		entry.Details = json.RawMessage(`{}`)
	}
	occ := entry.OccurredAt
	if occ.IsZero() {
		occ = time.Now().UTC()
	}
	s.audit = append(s.audit, domain.AuditEntry{
		ID:         s.nextID.Add(1),
		Actor:      entry.Actor,
		Action:     entry.Action,
		Target:     entry.Target,
		Details:    append(json.RawMessage(nil), entry.Details...),
		OccurredAt: occ.UTC(),
	})
	if s.opts.MaxAuditRows > 0 && len(s.audit) > s.opts.MaxAuditRows {
		s.audit = trimOldestSlice(s.audit, s.opts.MaxAuditRows)
	}
	return nil
}

func (s *Store) filterAuditLocked(f store.HistoryFilter) []domain.AuditEntry {
	return latestFirst(matching(s.audit, store.MatchAudit(f)), store.AuditPosition)
}

func cloneAuditPage(page []domain.AuditEntry) []domain.AuditEntry {
	if len(page) == 0 {
		return nil
	}
	out := make([]domain.AuditEntry, len(page))
	for i, e := range page {
		e.Details = append(json.RawMessage(nil), e.Details...)
		out[i] = e
	}
	return out
}

var auditLog = historyLog[domain.AuditEntry]{(*Store).filterAuditLocked, store.AuditPosition, cloneAuditPage}

func (s *Store) ListAudit(ctx context.Context, f store.HistoryFilter) ([]domain.AuditEntry, error) {
	return auditLog.list(ctx, s, f)
}

func (s *Store) ListAuditKeyset(ctx context.Context, f store.HistoryFilter) ([]domain.AuditEntry, string, error) {
	return auditLog.keyset(ctx, s, f)
}
