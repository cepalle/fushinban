// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/store"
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
	if len(out) > 200 {
		out = out[:200]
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
	d.ID = strings.TrimSpace(d.ID)
	d.Title = strings.TrimSpace(d.Title)
	d.Author = strings.TrimSpace(d.Author)
	if d.Status == "" {
		d.Status = "draft"
	}
	if d.ID == "" || d.Title == "" || d.Author == "" || !store.ValidateDraftStatus(d.Status) {
		return nil, fmt.Errorf("%w: draft requires id, title, author, and valid status", store.ErrValidation)
	}
	if d.Changes == nil {
		d.Changes = []store.ConfigDraftChange{}
	}
	err := s.update(ctx, "", func(u *unit) error {
		now := time.Now().UTC()
		if existing, exists, err := getJSON[store.ConfigDraft](ctx, u, draftTable, nameKey(d.ID)); err != nil {
			return err
		} else if exists {
			d.Author = existing.Author
			d.CreatedAt = existing.CreatedAt
		} else if d.CreatedAt.IsZero() {
			d.CreatedAt = now
		}
		d.UpdatedAt = now
		return putJSON(u, draftTable, nameKey(d.ID), "", d)
	})
	if err != nil {
		return nil, err
	}
	return &d, nil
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
	if run.StartedAt.IsZero() {
		run.StartedAt = time.Now().UTC()
	}
	if run.CompletedAt.IsZero() {
		run.CompletedAt = run.StartedAt
	}
	if len(run.Details) == 0 {
		run.Details = json.RawMessage(`{}`)
	}
	return s.update(ctx, "", func(u *unit) error {
		return putJSON(u, collectorTable, nameKey(run.ID), "", run)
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
