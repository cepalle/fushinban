// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

func slaRollupKey(r store.SLADailyRollup) string {
	return nameKey(r.Day.UTC().Format("2006-01-02"), string(r.ObjectType), r.HostName, r.ServiceDesc, r.TimePeriod)
}

func (s *Store) UpsertSLADailyRollups(ctx context.Context, rollups []store.SLADailyRollup) error {
	if len(rollups) == 0 {
		return nil
	}
	return s.update(ctx, "", func(u *unit) error {
		for _, r := range rollups {
			r.Day = r.Day.UTC().Truncate(24 * time.Hour)
			if err := putJSON(u, slaRollupTable, slaRollupKey(r), hashKey(r.HostName), r); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) ListSLADailyRollups(ctx context.Context, hostName, serviceDesc string, from, to time.Time) ([]store.SLADailyRollup, error) {
	var rng Range
	if hostName != "" {
		rng.Group = hashKey(hostName)
	}
	all, err := readAll[store.SLADailyRollup](ctx, s.eng, slaRollupTable, rng)
	if err != nil {
		return nil, err
	}
	fromDay := from.UTC().Truncate(24 * time.Hour)
	toDay := to.UTC().Truncate(24 * time.Hour)
	var out []store.SLADailyRollup
	for _, r := range all {
		r.Day = r.Day.UTC().Truncate(24 * time.Hour)
		if hostName != "" && r.HostName != hostName {
			continue
		}
		if serviceDesc != "" && r.ServiceDesc != serviceDesc {
			continue
		}
		if !from.IsZero() && r.Day.Before(fromDay) {
			continue
		}
		if !to.IsZero() && r.Day.After(toDay) {
			continue
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b store.SLADailyRollup) int {
		return cmp.Or(a.Day.Compare(b.Day), cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.ServiceDesc, b.ServiceDesc))
	})
	return out, nil
}

func (s *Store) ListConfigDrafts(ctx context.Context, author, status string) ([]store.ConfigDraft, error) {
	all, err := readAll[store.ConfigDraft](ctx, s.eng, draftTable, Range{})
	if err != nil {
		return nil, err
	}
	var out []store.ConfigDraft
	for _, d := range all {
		if author != "" && d.Author != author {
			continue
		}
		if status != "" && d.Status != status {
			continue
		}
		if d.Changes == nil {
			d.Changes = []store.ConfigDraftChange{}
		}
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b store.ConfigDraft) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.ID, b.ID))
	})
	if len(out) > store.MaxConfigDraftListRows {
		out = out[:store.MaxConfigDraftListRows]
	}
	return out, nil
}

func (s *Store) GetConfigDraft(ctx context.Context, id string) (*store.ConfigDraft, error) {
	d, err := found(readJSON[store.ConfigDraft](ctx, s.eng, draftTable, nameKey(strings.TrimSpace(id))))
	if err != nil {
		return nil, err
	}
	if d.Changes == nil {
		d.Changes = []store.ConfigDraftChange{}
	}
	return d, nil
}

func (s *Store) SaveConfigDraft(ctx context.Context, d store.ConfigDraft) (*store.ConfigDraft, error) {
	d, err := store.NormalizeConfigDraft(d)
	if err != nil {
		return nil, err
	}
	if d.Changes == nil {
		d.Changes = []store.ConfigDraftChange{}
	}
	var saved store.ConfigDraft
	err = s.update(ctx, "", func(u *unit) error {
		now, err := u.Now(ctx)
		if err != nil {
			return err
		}
		cur := d
		if existing, exists, err := getJSON[store.ConfigDraft](ctx, u, draftTable, nameKey(cur.ID)); err != nil {
			return err
		} else if exists {
			cur.Author = existing.Author
			cur.CreatedAt = existing.CreatedAt
		} else if cur.CreatedAt.IsZero() {
			cur.CreatedAt = now
		}
		cur.UpdatedAt = now
		if err := putJSON(u, draftTable, nameKey(cur.ID), "", cur); err != nil {
			return err
		}
		saved = cur
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &saved, nil
}

func (s *Store) DeleteConfigDraft(ctx context.Context, id string) error {
	key := nameKey(strings.TrimSpace(id))
	return s.update(ctx, "", func(u *unit) error {
		if _, exists, err := getJSON[store.ConfigDraft](ctx, u, draftTable, key); err != nil {
			return err
		} else if !exists {
			return store.ErrNotFound
		}
		u.remove(draftTable, key)
		return nil
	})
}

func (s *Store) SaveCollectorRun(ctx context.Context, run store.CollectorRun) error {
	if len(run.Details) == 0 {
		run.Details = json.RawMessage(`{}`)
	}
	return s.update(ctx, "", func(u *unit) error {
		cur := run
		if cur.StartedAt.IsZero() {
			now, err := u.Now(ctx)
			if err != nil {
				return err
			}
			cur.StartedAt = now
		}
		if cur.CompletedAt.IsZero() {
			cur.CompletedAt = cur.StartedAt
		}
		return putJSON(u, collectorTable, nameKey(cur.ID), "", cur)
	})
}

func (s *Store) ListCollectorRuns(ctx context.Context, sourceName string, limit int) ([]store.CollectorRun, error) {
	all, err := readAll[store.CollectorRun](ctx, s.eng, collectorTable, Range{})
	if err != nil {
		return nil, err
	}
	var out []store.CollectorRun
	for _, r := range all {
		if sourceName != "" && r.SourceName != sourceName {
			continue
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b store.CollectorRun) int {
		return cmp.Or(b.StartedAt.Compare(a.StartedAt), cmp.Compare(b.ID, a.ID))
	})
	return out[:min(len(out), clampListLimit(limit))], nil
}

func (s *Store) UpsertRecurringDowntime(ctx context.Context, r domain.RecurringDowntime) error {
	return s.update(ctx, "", func(u *unit) error {
		now, err := u.Now(ctx)
		if err != nil {
			return err
		}
		prepared, err := store.PrepareRecurringDowntime(r, now)
		if err != nil {
			return err
		}
		key := nameKey(prepared.ID)
		if existing, exists, err := getJSON[domain.RecurringDowntime](ctx, u, recurringDowntimeTable, key); err != nil {
			return err
		} else if exists {
			prepared.CreatedAt = existing.CreatedAt
			if existing.Author != "" {
				prepared.Author = existing.Author
			}
		}
		return putJSON(u, recurringDowntimeTable, key, "", prepared)
	})
}

func (s *Store) GetRecurringDowntime(ctx context.Context, id string) (*domain.RecurringDowntime, error) {
	return found(readJSON[domain.RecurringDowntime](ctx, s.eng, recurringDowntimeTable, nameKey(strings.TrimSpace(id))))
}

func (s *Store) ListRecurringDowntimes(ctx context.Context) ([]domain.RecurringDowntime, error) {
	all, err := readAll[domain.RecurringDowntime](ctx, s.eng, recurringDowntimeTable, Range{})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(all, func(a, b domain.RecurringDowntime) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return all, nil
}

func (s *Store) DeleteRecurringDowntime(ctx context.Context, id string) error {
	key := nameKey(strings.TrimSpace(id))
	return s.update(ctx, "", func(u *unit) error {
		if _, exists, err := getJSON[domain.RecurringDowntime](ctx, u, recurringDowntimeTable, key); err != nil {
			return err
		} else if !exists {
			return store.ErrNotFound
		}
		u.remove(recurringDowntimeTable, key)
		return nil
	})
}
