// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

type slaRollupKey struct {
	day         int64
	objectType  domain.ObjectType
	hostName    string
	serviceDesc string
	timePeriod  string
}

func (s *Store) UpsertSLADailyRollups(ctx context.Context, rollups []store.SLADailyRollup) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if len(rollups) == 0 {
		return nil
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	for _, r := range rollups {
		day := r.Day.UTC().Truncate(24 * time.Hour)
		r.Day = day
		k := slaRollupKey{
			day:         day.Unix(),
			objectType:  r.ObjectType,
			hostName:    r.HostName,
			serviceDesc: r.ServiceDesc,
			timePeriod:  r.TimePeriod,
		}
		s.slaRollups[k] = r
	}
	return nil
}

func (s *Store) ListSLADailyRollups(ctx context.Context, hostName, serviceDesc string, from, to time.Time) ([]store.SLADailyRollup, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	fromDay := from.UTC().Truncate(24 * time.Hour)
	toDay := to.UTC().Truncate(24 * time.Hour)
	var out []store.SLADailyRollup
	for _, r := range s.slaRollups {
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
		return cmp.Or(
			a.Day.Compare(b.Day),
			cmp.Compare(a.HostName, b.HostName),
			cmp.Compare(a.ServiceDesc, b.ServiceDesc),
		)
	})
	return out, nil
}

func cloneDraft(d store.ConfigDraft) store.ConfigDraft {
	d.Changes = slices.Clone(d.Changes)
	if d.Changes == nil {
		d.Changes = []store.ConfigDraftChange{}
	}
	if d.AppliedAt != nil {
		t := *d.AppliedAt
		d.AppliedAt = &t
	}
	return d
}

func (s *Store) ListConfigDrafts(ctx context.Context, author, status string) ([]store.ConfigDraft, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	var out []store.ConfigDraft
	for _, d := range s.configDrafts {
		if author != "" && d.Author != author {
			continue
		}
		if status != "" && d.Status != status {
			continue
		}
		out = append(out, cloneDraft(d))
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
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	d, ok := s.configDrafts[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := cloneDraft(d)
	return &cp, nil
}

func (s *Store) SaveConfigDraft(ctx context.Context, d store.ConfigDraft) (*store.ConfigDraft, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	d, err := store.NormalizeConfigDraft(d)
	if err != nil {
		return nil, err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	now := time.Now().UTC()
	if existing, ok := s.configDrafts[d.ID]; ok {
		d.Author = existing.Author
		d.CreatedAt = existing.CreatedAt
	} else if d.CreatedAt.IsZero() {
		d.CreatedAt = now
	}
	d.UpdatedAt = now
	d = cloneDraft(d)
	s.configDrafts[d.ID] = d
	cp := cloneDraft(d)
	return &cp, nil
}

func (s *Store) DeleteConfigDraft(ctx context.Context, id string) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	if _, ok := s.configDrafts[id]; !ok {
		return store.ErrNotFound
	}
	delete(s.configDrafts, id)
	return nil
}

func (s *Store) SaveCollectorRun(ctx context.Context, run store.CollectorRun) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if run.StartedAt.IsZero() {
		run.StartedAt = time.Now().UTC()
	}
	if run.CompletedAt.IsZero() {
		run.CompletedAt = run.StartedAt
	}
	if len(run.Details) == 0 {
		run.Details = json.RawMessage(`{}`)
	}
	run.Details = slices.Clone(run.Details)
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	replaced := false
	for i := range s.collectorRuns {
		if s.collectorRuns[i].ID == run.ID {
			s.collectorRuns[i] = run
			replaced = true
			break
		}
	}
	if !replaced {
		s.collectorRuns = append(s.collectorRuns, run)
		if len(s.collectorRuns) > 500 {
			s.collectorRuns = s.collectorRuns[len(s.collectorRuns)-500:]
		}
	}
	return nil
}

func (s *Store) ListCollectorRuns(ctx context.Context, sourceName string, limit int) ([]store.CollectorRun, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	} else if limit > 500 {
		limit = 500
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	var out []store.CollectorRun
	for _, r := range s.collectorRuns {
		if sourceName != "" && r.SourceName != sourceName {
			continue
		}
		r.Details = slices.Clone(r.Details)
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b store.CollectorRun) int {
		return cmp.Or(b.StartedAt.Compare(a.StartedAt), cmp.Compare(b.ID, a.ID))
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) UpsertRecurringDowntime(ctx context.Context, r domain.RecurringDowntime) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	prepared, err := store.PrepareRecurringDowntime(r, time.Now().UTC())
	if err != nil {
		return err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	if existing, ok := s.recurringDowntimes[prepared.ID]; ok {
		prepared.CreatedAt = existing.CreatedAt
		if existing.Author != "" {
			prepared.Author = existing.Author
		}
	}
	s.recurringDowntimes[prepared.ID] = prepared.Clone()
	return nil
}

func (s *Store) GetRecurringDowntime(ctx context.Context, id string) (*domain.RecurringDowntime, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	r, ok := s.recurringDowntimes[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := r.Clone()
	return &cp, nil
}

func (s *Store) ListRecurringDowntimes(ctx context.Context) ([]domain.RecurringDowntime, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	out := make([]domain.RecurringDowntime, 0, len(s.recurringDowntimes))
	for _, r := range s.recurringDowntimes {
		out = append(out, r.Clone())
	}
	slices.SortFunc(out, func(a, b domain.RecurringDowntime) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

func (s *Store) DeleteRecurringDowntime(ctx context.Context, id string) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	if _, ok := s.recurringDowntimes[id]; !ok {
		return store.ErrNotFound
	}
	delete(s.recurringDowntimes, id)
	return nil
}
