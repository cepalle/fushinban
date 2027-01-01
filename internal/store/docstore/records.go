// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

// --- Configuration snapshots and revisions. Their key is their identifier. ---

func putSnapshot(ctx context.Context, u *unit, snap domain.ConfigSnapshot) (err error) {
	if snap.ID, err = nextIDs(ctx, u, 1); err != nil {
		return err
	}
	if snap.LoadedAt.IsZero() {
		snap.LoadedAt = time.Now().UTC()
	}
	return putJSON(u, snapshotTable, idKey(snap.ID), "", snap)
}

func idKey(id int64) string { return be64(uint64(id)) } //nolint:gosec // identifiers are positive

// SaveConfigSnapshot implements store.ConfigStore.
func (s *Store) SaveConfigSnapshot(ctx context.Context, snap domain.ConfigSnapshot) error {
	return s.update(ctx, "", func(u *unit) error { return putSnapshot(ctx, u, snap) })
}

// LatestConfigSnapshot implements store.ConfigStore.
func (s *Store) LatestConfigSnapshot(ctx context.Context) (*domain.ConfigSnapshot, error) {
	docs, err := s.eng.Scan(ctx, snapshotTable, Range{Reverse: true, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(docs) == 0 {
		return nil, store.ErrNotFound
	}
	snap, err := decode[domain.ConfigSnapshot](snapshotTable, docs[0].Body)
	return &snap, err
}

// SaveConfigRevision implements store.ConfigRevisionStore.
func (s *Store) SaveConfigRevision(ctx context.Context, rev domain.ConfigRevision) (*domain.ConfigRevision, error) {
	if rev.CreatedAt.IsZero() {
		rev.CreatedAt = time.Now().UTC()
	}
	err := s.update(ctx, "", func(u *unit) (err error) {
		if rev.ID, err = nextIDs(ctx, u, 1); err != nil {
			return err
		}
		return putJSON(u, revisionTable, idKey(rev.ID), hashKey(rev.Path), rev)
	})
	if err != nil {
		return nil, err
	}
	return &rev, nil
}

func latestRevisionFirst(a, b domain.ConfigRevision) int {
	return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID))
}

func clampListLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	return min(limit, 500)
}

// ListConfigRevisions implements store.ConfigRevisionStore.
func (s *Store) ListConfigRevisions(ctx context.Context, path string, limit int) ([]domain.ConfigRevision, error) {
	var rng Range
	if path != "" {
		rng.Group = hashKey(path)
	}
	out, err := readAll[domain.ConfigRevision](ctx, s.eng, revisionTable, rng)
	slices.SortFunc(out, latestRevisionFirst)
	return out[:min(len(out), clampListLimit(limit))], err
}

// GetConfigRevision implements store.ConfigRevisionStore.
func (s *Store) GetConfigRevision(ctx context.Context, id int64) (*domain.ConfigRevision, error) {
	return found(readJSON[domain.ConfigRevision](ctx, s.eng, revisionTable, idKey(id)))
}

// --- Discovery runs ---

// SaveDiscoveryRun implements store.DiscoveryStore.
func (s *Store) SaveDiscoveryRun(ctx context.Context, run domain.DiscoveryRun) error {
	if run.StartedAt.IsZero() {
		run.StartedAt = time.Now().UTC()
	}
	if run.CompletedAt.IsZero() {
		run.CompletedAt = run.StartedAt
	}
	return s.update(ctx, "", func(u *unit) error { return putJSON(u, discoverTable, nameKey(run.ID), "", run) })
}

// ListDiscoveryRuns implements store.DiscoveryStore.
func (s *Store) ListDiscoveryRuns(ctx context.Context, limit int) ([]domain.DiscoveryRun, error) {
	out, err := readAll[domain.DiscoveryRun](ctx, s.eng, discoverTable, Range{})
	slices.SortFunc(out, func(a, b domain.DiscoveryRun) int {
		return cmp.Or(b.StartedAt.Compare(a.StartedAt), strings.Compare(b.ID, a.ID))
	})
	return out[:min(len(out), clampListLimit(limit))], err
}

// --- Tickets that serve once ---

// maxTickets bounds what a flood of requests can leave in the database.
const maxTickets = 10_000

func saveTicket[T any](ctx context.Context, s *Store, t Table, key string, ticket T, expiry func(T) time.Time) error {
	if strings.TrimSpace(key) == "" {
		return store.ErrValidation
	}
	if n, err := s.eng.Count(ctx, t); err != nil {
		return err
	} else if n >= maxTickets {
		if err := evictTickets(ctx, s, t, expiry); err != nil {
			return err
		}
	}
	return s.update(ctx, "", func(u *unit) error { return putJSON(u, t, nameKey(key), "", ticket) })
}

// evictTickets deletes the tickets that expired, or else those that expire first.
func evictTickets[T any](ctx context.Context, s *Store, t Table, expiry func(T) time.Time) error {
	type held struct {
		key    string
		expiry time.Time
	}
	var all []held
	err := each(ctx, s.eng, t, Range{}, func(d Doc) (bool, error) {
		ticket, err := decode[T](t, d.Body)
		all = append(all, held{d.Key, expiry(ticket)})
		return true, err
	})
	if err != nil {
		return err
	}
	slices.SortFunc(all, func(a, b held) int { return a.expiry.Compare(b.expiry) })
	return s.update(ctx, "", func(u *unit) error {
		now, err := u.Now(ctx)
		if err != nil {
			return err
		}
		n := 0
		for n < len(all) && (!all[n].expiry.After(now) || len(all)-n > maxTickets*9/10) {
			n++
		}
		for _, h := range all[:n] {
			u.remove(t, h.key)
		}
		return nil
	})
}

// consumeTicket takes a ticket out, so that it serves only once.
func consumeTicket[T any](ctx context.Context, s *Store, t Table, lock, key string, expiry func(T) time.Time) (ticket T, valid bool, err error) {
	var none T
	if strings.TrimSpace(key) == "" {
		return none, false, ctx.Err()
	}
	err = s.update(ctx, lock, func(u *unit) error {
		valid = false
		var exists bool
		var err error
		if ticket, exists, err = getJSON[T](ctx, u, t, nameKey(key)); err != nil || !exists {
			return err
		}
		now, err := u.Now(ctx)
		if err != nil {
			return err
		}
		valid = expiry(ticket).After(now)
		u.remove(t, nameKey(key))
		return nil
	})
	if err != nil || !valid {
		return none, false, err
	}
	return ticket, true, nil
}

func oidcExpiry(st store.OIDCState) time.Time  { return st.ExpiresAt }
func ticketExpiry(t store.SSETicket) time.Time { return t.ExpiresAt }

// SaveOIDCState implements store.AuthSecurityStore.
func (s *Store) SaveOIDCState(ctx context.Context, state string, data store.OIDCState) error {
	data.ExpiresAt = data.ExpiresAt.UTC()
	return saveTicket(ctx, s, oidcTable, state, data, oidcExpiry)
}

// ConsumeOIDCState implements store.AuthSecurityStore.
func (s *Store) ConsumeOIDCState(ctx context.Context, state string) (store.OIDCState, bool, error) {
	return consumeTicket(ctx, s, oidcTable, lockOIDCStates, state, oidcExpiry)
}

// SaveSSETicket implements store.AuthSecurityStore.
func (s *Store) SaveSSETicket(ctx context.Context, ticketHash string, t store.SSETicket) error {
	if strings.TrimSpace(t.Username) == "" {
		return store.ErrValidation
	}
	t.ExpiresAt = t.ExpiresAt.UTC()
	if !t.SessionExp.IsZero() {
		t.SessionExp = t.SessionExp.UTC()
	}
	return saveTicket(ctx, s, ticketTable, ticketHash, t, ticketExpiry)
}

// ConsumeSSETicket implements store.AuthSecurityStore.
func (s *Store) ConsumeSSETicket(ctx context.Context, ticketHash string) (store.SSETicket, bool, error) {
	return consumeTicket(ctx, s, ticketTable, lockSSETickets, ticketHash, ticketExpiry)
}
