// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

// The register that keeps alerts from being sent twice. Every write holds lockAlerts and is
// committed before it is answered, so what one Scheduler was granted is known to all the others
// before the alert leaves. Times are those of the database.

type ownerDoc struct {
	Host  string            `json:"host"`
	Owner domain.AlertOwner `json:"owner"`
	Term  int64             `json:"term"`
}

type outboxDoc struct {
	Entry        store.OutboxEntry `json:"entry"`
	DispatchedBy string            `json:"dispatched_by,omitempty"`
	DispatchedAt time.Time         `json:"dispatched_at,omitzero"`
}

// The groups of the outbox: alerts to send, alerts being sent, and the others by the hour they were
// closed.
const (
	pendingGroup    = "pending"
	dispatchedGroup = "sending"
	closedGroup     = "x"
)

func putOutbox(u *unit, d outboxDoc) error {
	group := closedGroup + hourKey(d.Entry.UpdatedAt)
	switch d.Entry.Status {
	case domain.OutboxPending:
		group = pendingGroup
	case domain.OutboxDispatched:
		group = dispatchedGroup
	default:
	}
	return putJSON(u, outboxTable, nameKey(d.Entry.ID), group, d)
}

func ownerKeys[T any](items []T, host func(T) string) []string {
	keys := make([]string, len(items))
	for i, item := range items {
		keys[i] = nameKey(host(item))
	}
	return keys
}

func (s *Store) updateAlerts(ctx context.Context, fn func(u *unit, now time.Time) error) error {
	return s.update(ctx, lockAlerts, func(u *unit) error {
		now, err := u.Now(ctx)
		if err != nil {
			return err
		}
		return fn(u, now)
	})
}

// canTakeOver tells whether next is more recent than the owner in place. The same process may
// always take over again.
func canTakeOver(next, current domain.AlertOwner) bool {
	return cmp.Or(cmp.Compare(next.LeaderEpoch, current.LeaderEpoch), cmp.Compare(next.SchedulerEpoch, current.SchedulerEpoch)) > 0 ||
		next == current
}

// TakeOverAlerts implements store.NotificationOutboxStore.
func (s *Store) TakeOverAlerts(ctx context.Context, owner domain.AlertOwner, known map[string]int64) (domain.AlertTakeover, error) {
	if strings.TrimSpace(owner.ID) == "" {
		return domain.AlertTakeover{}, store.ErrValidation
	}
	hosts := make([]string, 0, len(known))
	for h := range known {
		hosts = append(hosts, h)
	}
	var out domain.AlertTakeover
	err := s.updateAlerts(ctx, func(u *unit, _ time.Time) error {
		out = domain.AlertTakeover{Terms: make(map[string]int64, len(known))}
		if err := u.load(ctx, ownerTable, ownerKeys(hosts, func(h string) string { return h })...); err != nil {
			return err
		}
		changed := make(map[string]bool)
		for _, h := range hosts {
			current, exists, err := getJSON[ownerDoc](ctx, u, ownerTable, nameKey(h))
			if err != nil {
				return err
			}
			if exists && !canTakeOver(owner, current.Owner) {
				return store.ErrStaleEpoch
			}
			next := ownerDoc{Host: h, Owner: owner, Term: current.Term}
			if current.Owner.ID != owner.ID {
				next.Term++
			}
			if next != current {
				if err := putJSON(u, ownerTable, nameKey(h), "", next); err != nil {
					return err
				}
			}
			out.Terms[h] = next.Term
			if next.Term != known[h] {
				changed[h] = true
			}
		}
		var err error
		if out.Pending, err = pendingAlerts(ctx, u, changed, store.MaxTakeoverPending); err != nil {
			return err
		}
		out.Latest, err = latestAlertStates(ctx, u, changed)
		return err
	})
	if err != nil {
		return domain.AlertTakeover{}, err
	}
	return out, nil
}

// owns tells whether ownerID may still send an alert of a host that was decided during term.
func owns(ctx context.Context, u *unit, ownerID, host string, term int64) (bool, error) {
	if term == 0 {
		return true, nil
	}
	current, _, err := getJSON[ownerDoc](ctx, u, ownerTable, nameKey(host))
	return current.Owner.ID == ownerID && current.Term == term, err
}

// EnqueueOutbox implements store.NotificationOutboxStore.
func (s *Store) EnqueueOutbox(ctx context.Context, ownerID string, entry store.OutboxEntry) error {
	if err := store.NormalizeOutboxEntry(&entry, time.Now().UTC()); err != nil {
		return err
	}
	return s.updateAlerts(ctx, func(u *unit, _ time.Time) error {
		owned, err := owns(ctx, u, ownerID, entry.Request.HostName, entry.HostTerm)
		if err != nil {
			return err
		}
		if !owned {
			return store.ErrNotOwner
		}
		return recordAlert(ctx, u, entry)
	})
}

// recordAlert writes an alert that is not recorded yet.
func recordAlert(ctx context.Context, u *unit, entry store.OutboxEntry) error {
	if _, exists, err := u.body(ctx, outboxTable, nameKey(entry.ID)); err != nil || exists {
		return err
	}
	if _, exists, err := u.body(ctx, outboxKeyTable, nameKey(entry.IdempotencyKey)); err != nil || exists {
		return err
	}
	entry.HostTerm = 0
	if err := putOutbox(u, outboxDoc{Entry: entry}); err != nil {
		return err
	}
	if err := putJSON(u, outboxKeyTable, nameKey(entry.IdempotencyKey), "", entry.ID); err != nil {
		return err
	}
	host, desc := entry.Request.HostName, entry.Request.ServiceDesc
	if (entry.HostStatus == nil && entry.ServiceStatus == nil) || host == "" {
		return nil
	}
	latest, exists, err := getJSON[store.OutboxEntry](ctx, u, alertStateTable, nameKey(host, desc))
	if err != nil || (exists && entry.CreatedAt.Before(latest.UpdatedAt)) {
		return err
	}
	objectType := domain.ObjectHost
	if desc != "" {
		objectType = domain.ObjectService
	}
	return putJSON(u, alertStateTable, nameKey(host, desc), hostGroup(host), store.OutboxEntry{
		Request:       domain.NotificationRequest{ObjectType: objectType, HostName: host, ServiceDesc: desc},
		HostStatus:    entry.HostStatus,
		ServiceStatus: entry.ServiceStatus,
		UpdatedAt:     entry.CreatedAt,
	})
}

// ClaimOutboxDispatch implements store.NotificationOutboxStore.
func (s *Store) ClaimOutboxDispatch(ctx context.Context, ownerID string, entries []store.OutboxEntry) (domain.OutboxClaims, error) {
	if len(entries) == 0 {
		return domain.OutboxClaims{}, ctx.Err()
	}
	attempts := make([]int, len(entries))
	entries = slices.Clone(entries)
	for i := range entries {
		e := &entries[i]
		attempts[i] = e.Attempts
		e.Attempts--
		e.Status = domain.OutboxPending
		if err := store.NormalizeOutboxEntry(e, time.Now().UTC()); err != nil || attempts[i] < 1 {
			return domain.OutboxClaims{}, store.ErrValidation
		}
	}
	var claims domain.OutboxClaims
	err := s.updateAlerts(ctx, func(u *unit, now time.Time) error {
		claims = domain.OutboxClaims{}
		for _, read := range []struct {
			table Table
			name  func(store.OutboxEntry) string
		}{
			{ownerTable, func(e store.OutboxEntry) string { return e.Request.HostName }},
			{outboxTable, func(e store.OutboxEntry) string { return e.ID }},
			{outboxKeyTable, func(e store.OutboxEntry) string { return e.IdempotencyKey }},
		} {
			if err := u.load(ctx, read.table, ownerKeys(entries, read.name)...); err != nil {
				return err
			}
		}
		for i, e := range entries {
			owned, err := owns(ctx, u, ownerID, e.Request.HostName, e.HostTerm)
			if err != nil {
				return err
			}
			if !owned {
				claims.NotOwned = append(claims.NotOwned, e.ID)
				continue
			}
			if err := recordAlert(ctx, u, e); err != nil {
				return err
			}
			d, exists, err := getJSON[outboxDoc](ctx, u, outboxTable, nameKey(e.ID))
			if err != nil {
				return err
			}
			// Each attempt is granted once, whoever asks for it again.
			if !exists || d.Entry.Attempts >= attempts[i] {
				continue
			}
			resumed := d.Entry.Status == domain.OutboxDispatched && d.DispatchedBy == ownerID
			if d.Entry.Status != domain.OutboxPending && !resumed {
				continue
			}
			d.Entry.Status, d.Entry.Attempts, d.Entry.UpdatedAt = domain.OutboxDispatched, attempts[i], now
			d.DispatchedBy, d.DispatchedAt = ownerID, now
			if err := putOutbox(u, d); err != nil {
				return err
			}
			claims.Granted = append(claims.Granted, e.ID)
		}
		return nil
	})
	if err != nil {
		// The commit may have failed, or not: nothing is granted, so nothing is sent.
		return domain.OutboxClaims{}, err
	}
	return claims, nil
}

func (s *Store) updateOutbox(ctx context.Context, id string, mutate func(*store.OutboxEntry) bool) error {
	return s.updateAlerts(ctx, func(u *unit, now time.Time) error {
		d, exists, err := getJSON[outboxDoc](ctx, u, outboxTable, nameKey(id))
		if err != nil {
			return err
		}
		if !exists || !mutate(&d.Entry) {
			return store.ErrNotFound
		}
		d.Entry.UpdatedAt = now
		d.DispatchedBy, d.DispatchedAt = "", time.Time{}
		return putOutbox(u, d)
	})
}

// MarkOutboxDelivered implements store.NotificationOutboxStore.
func (s *Store) MarkOutboxDelivered(ctx context.Context, id string) error {
	return s.updateOutbox(ctx, id, func(e *store.OutboxEntry) bool {
		e.Status = domain.OutboxDelivered
		return true
	})
}

// MarkOutboxRetry implements store.NotificationOutboxStore.
func (s *Store) MarkOutboxRetry(ctx context.Context, id string, attempt int, lastErr string, nextAttempt time.Time, deadLetter bool) error {
	return s.updateOutbox(ctx, id, func(e *store.OutboxEntry) bool {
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

// MarkOutboxUnconfirmed implements store.NotificationOutboxStore.
func (s *Store) MarkOutboxUnconfirmed(ctx context.Context, id, reason string) error {
	return s.updateOutbox(ctx, id, func(e *store.OutboxEntry) bool {
		if e.Status != domain.OutboxDispatched {
			return false
		}
		e.Status = domain.OutboxUnconfirmed
		e.LastError = reason
		return true
	})
}

func hostSet(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// LoadPendingOutboxForHosts implements store.NotificationOutboxStore.
func (s *Store) LoadPendingOutboxForHosts(ctx context.Context, hostNames []string, limit int) ([]store.OutboxEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	return pendingAlerts(ctx, s.eng, hostSet(hostNames), min(limit, 1000))
}

// pendingAlerts returns the oldest alerts to send of some hosts.
func pendingAlerts(ctx context.Context, r Reader, hosts map[string]bool, limit int) ([]store.OutboxEntry, error) {
	if len(hosts) == 0 {
		return nil, nil
	}
	var out []store.OutboxEntry
	err := each(ctx, r, outboxTable, Range{Group: pendingGroup}, func(doc Doc) (bool, error) {
		d, err := decode[outboxDoc](outboxTable, doc.Body)
		if err == nil && hosts[d.Entry.Request.HostName] {
			out = append(out, d.Entry)
		}
		return true, err
	})
	slices.SortStableFunc(out, func(a, b store.OutboxEntry) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out[:min(limit, len(out))], err
}

// latestAlertStates returns the state in which the objects of some hosts last raised an alert.
func latestAlertStates(ctx context.Context, r Reader, hosts map[string]bool) ([]store.OutboxEntry, error) {
	var out []store.OutboxEntry
	add := func(doc Doc) (bool, error) {
		e, err := decode[store.OutboxEntry](alertStateTable, doc.Body)
		if err == nil && hosts[e.Request.HostName] {
			out = append(out, e)
		}
		return true, err
	}
	if len(hosts) > retentionHosts {
		if err := each(ctx, r, alertStateTable, Range{}, add); err != nil {
			return nil, err
		}
	} else {
		for h := range hosts {
			if err := each(ctx, r, alertStateTable, Range{Group: hostGroup(h)}, add); err != nil {
				return nil, err
			}
		}
	}
	slices.SortFunc(out, func(a, b store.OutboxEntry) int {
		return cmp.Or(strings.Compare(a.Request.HostName, b.Request.HostName), strings.Compare(a.Request.ServiceDesc, b.Request.ServiceDesc))
	})
	return out, nil
}

// ExpireForeignDispatches implements store.NotificationOutboxStore.
func (s *Store) ExpireForeignDispatches(ctx context.Context, ownerID string, hostNames []string, olderThan time.Duration) ([]store.OutboxEntry, error) {
	hosts := hostSet(hostNames)
	foreign := func(r Reader) (docs []outboxDoc, err error) {
		err = each(ctx, r, outboxTable, Range{Group: dispatchedGroup}, func(doc Doc) (bool, error) {
			d, err := decode[outboxDoc](outboxTable, doc.Body)
			if err == nil && d.DispatchedBy != ownerID && hosts[d.Entry.Request.HostName] {
				docs = append(docs, d)
			}
			return true, err
		})
		return docs, err
	}
	// Most of the time there is nothing to close, and nobody has to wait for it.
	if docs, err := foreign(s.eng); err != nil || len(docs) == 0 {
		return nil, err
	}
	var out []store.OutboxEntry
	err := s.updateAlerts(ctx, func(u *unit, now time.Time) error {
		out = nil
		docs, err := foreign(u)
		if err != nil {
			return err
		}
		for _, d := range docs {
			if now.Sub(d.DispatchedAt) < olderThan {
				continue
			}
			d.Entry.Status, d.Entry.LastError, d.Entry.UpdatedAt = domain.OutboxUnconfirmed, store.OutboxOwnerLostReason, now
			d.DispatchedBy, d.DispatchedAt = "", time.Time{}
			if err := putOutbox(u, d); err != nil {
				return err
			}
			out = append(out, d.Entry)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(out, func(a, b store.OutboxEntry) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out, nil
}

// pruneAlerts deletes the alerts closed before cutoff, and the states recorded before it.
func (s *Store) pruneAlerts(ctx context.Context, cutoff time.Time) (int64, error) {
	var pruned int64
	for group := closedGroup + timeKey(minKeyTime); ; {
		first, err := s.eng.FirstGroup(ctx, outboxTable, group)
		if err != nil || !strings.HasPrefix(first, closedGroup) || first > closedGroup+hourKey(cutoff) {
			if err != nil {
				return pruned, err
			}
			break
		}
		n, err := s.pruneClosedAlerts(ctx, first, cutoff)
		pruned += n
		if err != nil {
			return pruned, err
		}
		group = closedGroup + hourKey(readTimeKey(first[len(closedGroup):]).Add(time.Hour))
	}
	var stale []string
	err := each(ctx, s.eng, alertStateTable, Range{}, func(doc Doc) (bool, error) {
		e, err := decode[store.OutboxEntry](alertStateTable, doc.Body)
		if err == nil && e.UpdatedAt.Before(cutoff) {
			stale = append(stale, doc.Key)
		}
		return true, err
	})
	for err == nil && len(stale) > 0 {
		keys := stale[:min(len(stale), pruneBatch)]
		stale = stale[len(keys):]
		err = s.updateAlerts(ctx, func(u *unit, _ time.Time) error {
			if err := u.load(ctx, alertStateTable, keys...); err != nil {
				return err
			}
			for _, key := range keys {
				// It may have been written again in the meantime.
				if e, exists, err := getJSON[store.OutboxEntry](ctx, u, alertStateTable, key); err != nil {
					return err
				} else if exists && e.UpdatedAt.Before(cutoff) {
					u.remove(alertStateTable, key)
				}
			}
			return nil
		})
		pruned += int64(len(keys))
	}
	return pruned, err
}

func (s *Store) pruneClosedAlerts(ctx context.Context, group string, cutoff time.Time) (pruned int64, err error) {
	next := ""
	for {
		var docs []Doc
		var n int64
		// A closed alert is never opened again, so there is no need for the lock.
		err := s.update(ctx, "", func(u *unit) (err error) {
			n = 0
			if docs, err = u.Scan(ctx, outboxTable, Range{Group: group, From: next, After: true, Limit: firstPage}); err != nil {
				return err
			}
			for _, doc := range docs {
				d, err := decode[outboxDoc](outboxTable, doc.Body)
				if err != nil {
					return err
				}
				if d.Entry.UpdatedAt.Before(cutoff) {
					u.remove(outboxTable, doc.Key)
					u.remove(outboxKeyTable, nameKey(d.Entry.IdempotencyKey))
					n++
				}
			}
			return nil
		})
		pruned += n
		if err != nil || len(docs) < firstPage {
			return pruned, err
		}
		next = docs[len(docs)-1].Key
	}
}
