// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

// logTable is one of the histories: state changes, notifications or audit. The key of an entry is
// its time followed by its identifier, and its group is its host.
type logTable[T any] struct {
	table    Table
	match    func(store.HistoryFilter) func(*T) bool
	position func(*T) store.HistoryCursor
	host     func(*T) string // nil when entries are not about hosts
	set      func(*T, int64)
}

var (
	stateLog = logTable[domain.StateHistoryEntry]{
		historyTable, store.MatchStateChange, store.StateChangePosition,
		func(e *domain.StateHistoryEntry) string { return e.HostName },
		func(e *domain.StateHistoryEntry, id int64) { e.ID = id },
	}
	notificationLog = logTable[store.NotificationLogEntry]{
		notificationTable, store.MatchNotification, store.NotificationPosition,
		func(e *store.NotificationLogEntry) string { return e.HostName },
		func(e *store.NotificationLogEntry, id int64) { e.ID = id },
	}
	auditLog = logTable[domain.AuditEntry]{
		auditTable, store.MatchAudit, store.AuditPosition, nil,
		func(e *domain.AuditEntry, id int64) { e.ID = id },
	}
)

func logKey(c store.HistoryCursor) string { return timeKey(c.OccurredAt) + be64(uint64(c.ID)) } //nolint:gosec // identifiers are positive

// originID gives the entry that a message brought the same identifier each time the message is
// received, so that it replaces itself. It is small enough for JavaScript, which has 53 bits.
func originID(o memory.Origin) int64 {
	key := hashKey(o.Source, be64(uint64(o.Epoch)), be64(uint64(o.Seq))) //nolint:gosec // only hashed
	return int64(readBE64(key[:8])>>12 | 1<<51)                          //nolint:gosec // 52 bits
}

func writeLog[T any](ctx context.Context, u *unit, l logTable[T], entries []logged[T]) error {
	numbered := 0
	for _, e := range entries {
		if e.origin == (memory.Origin{}) || e.origin.Seq <= 0 || e.origin.Source == "" {
			numbered++
		}
	}
	var next int64
	if numbered > 0 {
		var err error
		if next, err = nextIDs(ctx, u, numbered); err != nil {
			return err
		}
	}
	for i := range entries {
		e := entries[i].entry
		if o := entries[i].origin; o.Seq > 0 && o.Source != "" {
			l.set(&e, originID(o))
		} else {
			l.set(&e, next)
			next++
		}
		group := ""
		if l.host != nil {
			group = hostGroup(l.host(&e))
		}
		if err := putJSON(u, l.table, logKey(l.position(&e)), group, e); err != nil {
			return err
		}
	}
	return nil
}

// span returns the range of keys that the bounds of a filter select, on both sides.
func span(f store.HistoryFilter) Range {
	r := Range{
		From: logKey(store.HistoryCursor{OccurredAt: minKeyTime}),
		To:   logKey(store.HistoryCursor{OccurredAt: maxKeyTime, ID: math.MaxInt64}),
	}
	if f.From != nil && !f.From.IsZero() {
		r.From = logKey(store.HistoryCursor{OccurredAt: *f.From})
	}
	if f.To != nil && !f.To.IsZero() {
		r.To = logKey(store.HistoryCursor{OccurredAt: *f.To, ID: math.MaxInt64})
	}
	return r
}

// maxHostScans is the greatest number of hosts whose entries are read separately, rather than
// among those of all the hosts.
const maxHostScans = 50

// groups returns the groups to read for a filter: those of its hosts, or "" for the whole table.
func (l logTable[T]) groups(f store.HistoryFilter) []string {
	switch {
	case l.host == nil:
		return []string{""}
	case f.HostName != "":
		return []string{hostGroup(f.HostName)}
	case f.AllowedHosts == nil && f.AllowedServices == nil:
		return []string{""}
	}
	hosts := store.HostSet(f.AllowedHosts)
	for _, k := range f.AllowedServices {
		hosts[k.HostName] = true
	}
	if len(hosts) > maxHostScans {
		return []string{""}
	}
	out := make([]string, 0, len(hosts))
	for h := range hosts {
		out = append(out, hostGroup(h))
	}
	return out
}

func (l logTable[T]) read(ctx context.Context, r Reader, rng Range, fn func(*T) (bool, error)) error {
	return each(ctx, r, l.table, rng, func(d Doc) (bool, error) {
		e, err := decode[T](l.table, d.Body)
		if err != nil {
			return false, err
		}
		return fn(&e)
	})
}

// latest returns the n latest entries that match a filter, latest first. Those from the position
// before on are left out, if there is one.
func (l logTable[T]) latest(ctx context.Context, r Reader, f store.HistoryFilter, before *store.HistoryCursor, n int) ([]T, error) {
	match := l.match(f)
	if match == nil {
		return nil, nil
	}
	rng := span(f)
	rng.Reverse = true
	if before != nil {
		rng.To = min(rng.To, logKey(*before))
	}
	groups := l.groups(f)
	var out []T
	for _, group := range groups {
		rng.Group = group
		kept := 0
		err := l.read(ctx, r, rng, func(e *T) (bool, error) {
			if match(e) {
				out = append(out, *e)
				kept++
			}
			return kept < n, nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(groups) > 1 {
		slices.SortFunc(out, func(a, b T) int { return strings.Compare(logKey(l.position(&b)), logKey(l.position(&a))) })
	}
	return out[:min(n, len(out))], nil
}

func (l logTable[T]) list(ctx context.Context, r Reader, f store.HistoryFilter) ([]T, error) {
	offset := max(f.Offset, 0)
	out, err := l.latest(ctx, r, f, nil, offset+store.ClampHistoryLimit(f.Limit))
	if err != nil || len(out) <= offset {
		return nil, err
	}
	return out[offset:], nil
}

func (l logTable[T]) keyset(ctx context.Context, r Reader, f store.HistoryFilter) ([]T, string, error) {
	var before *store.HistoryCursor
	if f.Cursor != "" {
		c, err := store.DecodeHistoryCursor(f.Cursor)
		if err != nil {
			return nil, "", err
		}
		before = &c
	}
	limit := store.ClampHistoryLimit(f.Limit)
	out, err := l.latest(ctx, r, f, before, limit+1)
	if err != nil {
		return nil, "", err
	}
	items, next := store.CutPage(out, limit, func(e *T) string { return store.EncodeHistoryCursor(l.position(e)) })
	return items, next, nil
}

func appendLog[T any](ctx context.Context, s *Store, l logTable[T], entry T) error {
	return s.update(ctx, "", func(u *unit) error { return writeLog(ctx, u, l, []logged[T]{{entry: entry}}) })
}

// AppendStateHistory implements store.HistoryStore.
func (s *Store) AppendStateHistory(ctx context.Context, entry domain.StateHistoryEntry) error {
	if entry.OccurredAt.IsZero() {
		entry.OccurredAt = time.Now().UTC()
	}
	return appendLog(ctx, s, stateLog, entry)
}

// AppendNotification implements store.HistoryStore.
func (s *Store) AppendNotification(ctx context.Context, entry store.NotificationLogEntry) error {
	if entry.OccurredAt.IsZero() {
		entry.OccurredAt = time.Now().UTC()
	}
	return appendLog(ctx, s, notificationLog, entry)
}

// AppendAudit implements store.HistoryStore.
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
	if len(entry.Details) == 0 {
		entry.Details = json.RawMessage(`{}`)
	}
	if entry.OccurredAt.IsZero() {
		entry.OccurredAt = time.Now().UTC()
	} else {
		entry.OccurredAt = entry.OccurredAt.UTC()
	}
	return appendLog(ctx, s, auditLog, entry)
}

// ListStateHistory implements store.HistoryStore.
func (s *Store) ListStateHistory(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, error) {
	return stateLog.list(ctx, s.eng, f)
}

// ListNotifications implements store.HistoryStore.
func (s *Store) ListNotifications(ctx context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, error) {
	return notificationLog.list(ctx, s.eng, f)
}

// ListAudit implements store.HistoryStore.
func (s *Store) ListAudit(ctx context.Context, f store.HistoryFilter) ([]domain.AuditEntry, error) {
	return auditLog.list(ctx, s.eng, f)
}

// ListStateHistoryKeyset implements store.HistoryKeysetStore.
func (s *Store) ListStateHistoryKeyset(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, string, error) {
	return stateLog.keyset(ctx, s.eng, f)
}

// ListNotificationsKeyset implements store.HistoryKeysetStore.
func (s *Store) ListNotificationsKeyset(ctx context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, string, error) {
	return notificationLog.keyset(ctx, s.eng, f)
}

// ListAuditKeyset implements store.HistoryKeysetStore.
func (s *Store) ListAuditKeyset(ctx context.Context, f store.HistoryFilter) ([]domain.AuditEntry, string, error) {
	return auditLog.keyset(ctx, s.eng, f)
}

// EachStateChange implements store.HistoryStore.
func (s *Store) EachStateChange(ctx context.Context, f store.HistoryFilter, fn func(*domain.StateHistoryEntry) error) error {
	match := store.MatchStateChange(f)
	if match == nil {
		return nil
	}
	rng := span(f)
	switch groups := stateLog.groups(f); len(groups) {
	case 0:
		return nil
	case 1:
		rng.Group = groups[0]
	default: // the entries of several hosts are only in order in the whole table
	}
	return stateLog.read(ctx, s.eng, rng, func(e *domain.StateHistoryEntry) (bool, error) {
		if !match(e) {
			return true, nil
		}
		return true, fn(e)
	})
}

// LastStateChanges implements store.HistoryStore.
func (s *Store) LastStateChanges(ctx context.Context, f store.HistoryFilter, before time.Time) ([]domain.StateHistoryEntry, error) {
	match := store.MatchStateChange(f)
	if match == nil {
		return nil, nil
	}
	mem, err := s.state(ctx)
	if err != nil {
		return nil, err
	}
	visible := store.VisibilityOf(f.AllowedHosts, f.AllowedServices)
	missing := mem.ObjectsByHost(func(host, desc string) bool {
		return (f.HostName == "" || host == f.HostName) && (f.ServiceDesc == "" || desc == f.ServiceDesc) && visible.Allows(host, desc)
	})
	rng := span(f)
	rng.Reverse = true
	rng.To = min(rng.To, logKey(store.HistoryCursor{OccurredAt: before}))

	var out []domain.StateHistoryEntry
	// take keeps an entry if it is the first one of an object, and tells whether any is missing.
	take := func(e *domain.StateHistoryEntry) {
		if left := missing[e.HostName]; left[e.ServiceDesc] && match(e) {
			out = append(out, *e)
			if delete(left, e.ServiceDesc); len(left) == 0 {
				delete(missing, e.HostName)
			}
		}
	}
	if len(missing) > maxHostScans {
		err = stateLog.read(ctx, s.eng, rng, func(e *domain.StateHistoryEntry) (bool, error) {
			take(e)
			return len(missing) > 0, nil
		})
	} else {
		hosts := make([]string, 0, len(missing))
		for h := range missing {
			hosts = append(hosts, h)
		}
		for _, h := range hosts {
			rng.Group = hostGroup(h)
			if err = stateLog.read(ctx, s.eng, rng, func(e *domain.StateHistoryEntry) (bool, error) {
				take(e)
				return missing[h] != nil, nil
			}); err != nil {
				break
			}
		}
	}
	slices.SortFunc(out, func(a, b domain.StateHistoryEntry) int {
		if c := strings.Compare(a.HostName, b.HostName); c != 0 {
			return c
		}
		return strings.Compare(a.ServiceDesc, b.ServiceDesc)
	})
	return out, err
}
