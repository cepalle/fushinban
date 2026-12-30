// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

type timeIDCursor struct {
	OccurredAt time.Time `json:"t"`
	ID         int64     `json:"i"`
}

func encodeTimeIDCursor(ts time.Time, id int64) string {
	b, err := json.Marshal(timeIDCursor{OccurredAt: ts.UTC(), ID: id})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeTimeIDCursor(raw string) (timeIDCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return timeIDCursor{}, store.ErrValidation
	}
	var c timeIDCursor
	if err := json.Unmarshal(b, &c); err != nil || c.OccurredAt.IsZero() {
		return timeIDCursor{}, store.ErrValidation
	}
	return c, nil
}

func beforeTimeID(ts time.Time, id int64, cur timeIDCursor) bool {
	if ts.Before(cur.OccurredAt) {
		return true
	}
	return ts.Equal(cur.OccurredAt) && id < cur.ID
}

func (s *Store) appendStateHistoryLocked(entry domain.StateHistoryEntry, idemp *brokIdempKey) {
	if entry.OccurredAt.IsZero() {
		entry.OccurredAt = time.Now().UTC()
	}
	if idemp != nil {
		if _, exists := s.historyIdemp[*idemp]; exists {
			return
		}
		s.historyIdemp[*idemp] = entry.OccurredAt.UTC()
	}
	entry.ID = s.nextID.Add(1)
	s.history = append(s.history, entry)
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
	q := strings.ToLower(f.Query)
	var matched []domain.StateHistoryEntry
	for _, e := range s.history {
		if f.HostName != "" && e.HostName != f.HostName {
			continue
		}
		if f.ServiceDesc != "" && e.ServiceDesc != f.ServiceDesc {
			continue
		}
		if q != "" &&
			!strings.Contains(strings.ToLower(e.HostName), q) &&
			!strings.Contains(strings.ToLower(e.ServiceDesc), q) &&
			!strings.Contains(strings.ToLower(e.Output), q) {
			continue
		}
		matched = append(matched, e)
	}
	sort.Slice(matched, func(i, j int) bool {
		if !matched[i].OccurredAt.Equal(matched[j].OccurredAt) {
			return matched[i].OccurredAt.After(matched[j].OccurredAt)
		}
		return matched[i].ID > matched[j].ID
	})
	return matched
}

func (s *Store) ListStateHistory(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.histMu.RLock()
	defer s.histMu.RUnlock()
	limit := clampHistoryLimit(f.Limit)
	offset := max(f.Offset, 0)
	matched := s.filterHistoryLocked(f)
	if offset >= len(matched) {
		return nil, nil
	}
	out := matched[offset:]
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) ListStateHistoryKeyset(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, string, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, "", err
	}
	var (
		hasCursor bool
		cur       timeIDCursor
		err       error
	)
	if f.Cursor != "" {
		cur, err = decodeTimeIDCursor(f.Cursor)
		if err != nil {
			return nil, "", err
		}
		hasCursor = true
	}
	limit := clampHistoryLimit(f.Limit)

	s.histMu.RLock()
	defer s.histMu.RUnlock()
	matched := s.filterHistoryLocked(f)
	var out []domain.StateHistoryEntry
	for _, e := range matched {
		if hasCursor && !beforeTimeID(e.OccurredAt, e.ID, cur) {
			continue
		}
		out = append(out, e)
		if len(out) > limit {
			break
		}
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = encodeTimeIDCursor(last.OccurredAt, last.ID)
	}
	return out, nextCursor, nil
}

func (s *Store) appendNotificationLocked(entry store.NotificationLogEntry, idemp *brokIdempKey) {
	if entry.OccurredAt.IsZero() {
		entry.OccurredAt = time.Now().UTC()
	}
	if idemp != nil {
		if _, exists := s.notifIdemp[*idemp]; exists {
			return
		}
		s.notifIdemp[*idemp] = entry.OccurredAt.UTC()
	}
	entry.ID = s.nextID.Add(1)
	s.notifications = append(s.notifications, entry)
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
	q := strings.ToLower(f.Query)
	var matched []store.NotificationLogEntry
	for _, e := range s.notifications {
		if f.HostName != "" && e.HostName != f.HostName {
			continue
		}
		if f.ServiceDesc != "" && e.ServiceDesc != f.ServiceDesc {
			continue
		}
		if q != "" &&
			!strings.Contains(strings.ToLower(e.HostName), q) &&
			!strings.Contains(strings.ToLower(e.ContactName), q) &&
			!strings.Contains(strings.ToLower(e.Output), q) {
			continue
		}
		matched = append(matched, e)
	}
	sort.Slice(matched, func(i, j int) bool {
		if !matched[i].OccurredAt.Equal(matched[j].OccurredAt) {
			return matched[i].OccurredAt.After(matched[j].OccurredAt)
		}
		return matched[i].ID > matched[j].ID
	})
	return matched
}

func (s *Store) ListNotifications(ctx context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.histMu.RLock()
	defer s.histMu.RUnlock()
	limit := clampHistoryLimit(f.Limit)
	offset := max(f.Offset, 0)
	matched := s.filterNotificationsLocked(f)
	if offset >= len(matched) {
		return nil, nil
	}
	out := matched[offset:]
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) ListNotificationsKeyset(ctx context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, string, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, "", err
	}
	var (
		hasCursor bool
		cur       timeIDCursor
		err       error
	)
	if f.Cursor != "" {
		cur, err = decodeTimeIDCursor(f.Cursor)
		if err != nil {
			return nil, "", err
		}
		hasCursor = true
	}
	limit := clampHistoryLimit(f.Limit)

	s.histMu.RLock()
	defer s.histMu.RUnlock()
	matched := s.filterNotificationsLocked(f)
	var out []store.NotificationLogEntry
	for _, e := range matched {
		if hasCursor && !beforeTimeID(e.OccurredAt, e.ID, cur) {
			continue
		}
		out = append(out, e)
		if len(out) > limit {
			break
		}
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = encodeTimeIDCursor(last.OccurredAt, last.ID)
	}
	return out, nextCursor, nil
}

func (s *Store) AppendAudit(ctx context.Context, actor, action, target string, details json.RawMessage) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.histMu.Lock()
	defer s.histMu.Unlock()
	if len(details) == 0 {
		details = json.RawMessage(`{}`)
	}
	s.audit = append(s.audit, domain.AuditEntry{
		ID: s.nextID.Add(1), Actor: actor, Action: action, Target: target, Details: append(json.RawMessage(nil), details...), OccurredAt: time.Now().UTC(),
	})
	return nil
}

func (s *Store) filterAuditLocked(f store.HistoryFilter) []domain.AuditEntry {
	q := strings.ToLower(f.Query)
	var matched []domain.AuditEntry
	for _, e := range s.audit {
		if q != "" &&
			!strings.Contains(strings.ToLower(e.Actor), q) &&
			!strings.Contains(strings.ToLower(e.Action), q) &&
			!strings.Contains(strings.ToLower(e.Target), q) {
			continue
		}
		e.Details = append(json.RawMessage(nil), e.Details...)
		matched = append(matched, e)
	}
	sort.Slice(matched, func(i, j int) bool {
		if !matched[i].OccurredAt.Equal(matched[j].OccurredAt) {
			return matched[i].OccurredAt.After(matched[j].OccurredAt)
		}
		return matched[i].ID > matched[j].ID
	})
	return matched
}

func (s *Store) ListAudit(ctx context.Context, f store.HistoryFilter) ([]domain.AuditEntry, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.histMu.RLock()
	defer s.histMu.RUnlock()
	limit := clampHistoryLimit(f.Limit)
	offset := max(f.Offset, 0)
	matched := s.filterAuditLocked(f)
	if offset >= len(matched) {
		return nil, nil
	}
	out := matched[offset:]
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) ListAuditKeyset(ctx context.Context, f store.HistoryFilter) ([]domain.AuditEntry, string, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, "", err
	}
	var (
		hasCursor bool
		cur       timeIDCursor
		err       error
	)
	if f.Cursor != "" {
		cur, err = decodeTimeIDCursor(f.Cursor)
		if err != nil {
			return nil, "", err
		}
		hasCursor = true
	}
	limit := clampHistoryLimit(f.Limit)

	s.histMu.RLock()
	defer s.histMu.RUnlock()
	matched := s.filterAuditLocked(f)
	var out []domain.AuditEntry
	for _, e := range matched {
		if hasCursor && !beforeTimeID(e.OccurredAt, e.ID, cur) {
			continue
		}
		out = append(out, e)
		if len(out) > limit {
			break
		}
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = encodeTimeIDCursor(last.OccurredAt, last.ID)
	}
	return out, nextCursor, nil
}
