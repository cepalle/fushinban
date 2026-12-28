// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"encoding/json"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

func (s *Store) ApplyBrok(ctx context.Context, b domain.Brok) error {
	if b.Source != "" && b.Seq > 0 {
		return s.ApplyBroksBatch(ctx, []domain.Brok{b})
	}
	return store.ApplyBrokTo(ctx, s, b)
}

func (s *Store) ApplyInitialSync(_ context.Context, p domain.InitialSyncPayload) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.applyInitialSyncLocked(p, 0, 0)
}

func (s *Store) applyInitialSyncLocked(p domain.InitialSyncPayload, epoch, brokSeq int64) error {
	if err := s.syncSchedulerStateLocked(p.SchedulerName, epoch, brokSeq, p.Hosts, p.Services); err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, d := range p.Downtimes {
		if d.CreatedAt.IsZero() {
			d.CreatedAt = now
		}
		s.downtimes[d.ID] = d
	}
	for _, a := range p.Acknowledgements {
		if a.CreatedAt.IsZero() {
			a.CreatedAt = now
		}
		cp := a
		if a.ExpiresAt != nil {
			t := *a.ExpiresAt
			cp.ExpiresAt = &t
		}
		s.acks[a.ID] = cp
	}
	for _, c := range p.Comments {
		if c.CreatedAt.IsZero() {
			c.CreatedAt = now
		}
		s.comments[c.ID] = c
	}
	for _, cd := range p.ContactDowntimes {
		if cd.CreatedAt.IsZero() {
			cd.CreatedAt = now
		}
		s.contactDowntimes[cd.ID] = cd
	}
	return nil
}

func (s *Store) ApplyBroksBatch(ctx context.Context, broks []domain.Brok) error {
	if len(broks) == 0 {
		return nil
	}
	return s.applyBroksBatchAtomic(ctx, "", 0, "", 0, broks, 0, false)
}

func (s *Store) ApplyBroksBatchWithCursor(ctx context.Context, schedulerName string, epoch int64, broks []domain.Brok, lastSeq int64) error {
	return s.ApplyBroksBatchFenced(ctx, schedulerName, epoch, "", 0, broks, lastSeq)
}

func (s *Store) ApplyBroksBatchFenced(ctx context.Context, schedulerName string, schedEpoch int64, ingestLeaseKey string, ingestLeaseEpoch int64, broks []domain.Brok, lastSeq int64) error {
	return s.applyBroksBatchAtomic(ctx, schedulerName, schedEpoch, ingestLeaseKey, ingestLeaseEpoch, broks, lastSeq, schedulerName != "")
}

func (s *Store) verifyLeaseLocked(leaseKey string, expectedEpoch int64, now time.Time) error {
	if expectedEpoch <= 0 {
		return store.ErrLeaseNotHeld
	}
	lease, ok := s.leases[leaseKey]
	if !ok || !lease.ExpiresAt.After(now) || lease.Epoch != expectedEpoch {
		return store.ErrLeaseNotHeld
	}
	return nil
}

func (s *Store) applyBroksBatchAtomic(ctx context.Context, schedulerName string, epoch int64, ingestLeaseKey string, ingestLeaseEpoch int64, broks []domain.Brok, lastSeq int64, updateCursor bool) error {
	for _, b := range broks {
		if err := validateBrokPayload(b); err != nil {
			return err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	if ingestLeaseKey != "" {
		if err := s.verifyLeaseLocked(ingestLeaseKey, ingestLeaseEpoch, now); err != nil {
			return err
		}
	}

	if updateCursor {
		if existing, ok := s.brokCursors[schedulerName]; ok {
			if existing.SchedulerEpoch > epoch {
				return store.ErrStaleEpoch
			}
			if existing.SchedulerEpoch == epoch && lastSeq < existing.LastSeq {
				return store.ErrStaleEpoch
			}
		}
	}

	for _, b := range broks {
		if b.Type == domain.BrokInitialSync && epoch > 0 {
			var p domain.InitialSyncPayload
			if err := json.Unmarshal(b.Payload, &p); err != nil {
				return err
			}
			if p.SchedulerName != "" {
				if cur, ok := s.brokCursors[p.SchedulerName]; ok && cur.SchedulerEpoch > epoch {
					return store.ErrStaleEpoch
				}
			}
		}
	}

	for _, b := range broks {
		src := b.Source
		if src == "" {
			src = schedulerName
		}
		target := &lockedBrokTarget{
			s:          s,
			epoch:      epoch,
			brokSource: src,
			brokSeq:    int64(b.Seq),
			brokTime:   b.Timestamp,
			now:        now,
		}
		if err := store.ApplyBrokTo(ctx, target, b); err != nil {
			return err
		}
	}

	if updateCursor {
		if err := s.saveBrokCursorLocked(store.BrokCursor{
			SchedulerName:  schedulerName,
			SchedulerEpoch: epoch,
			LastSeq:        lastSeq,
			UpdatedAt:      now,
		}); err != nil {
			return err
		}
	}
	return nil
}

func validateBrokPayload(b domain.Brok) error {
	switch b.Type {
	case domain.BrokInitialSync:
		var p domain.InitialSyncPayload
		return json.Unmarshal(b.Payload, &p)
	case domain.BrokContactDowntime:
		var cd domain.ContactDowntime
		return json.Unmarshal(b.Payload, &cd)
	case domain.BrokHostStatus:
		var h domain.HostStatus
		return json.Unmarshal(b.Payload, &h)
	case domain.BrokServiceStatus:
		var svc domain.ServiceStatus
		return json.Unmarshal(b.Payload, &svc)
	case domain.BrokStateHistory:
		var e domain.StateHistoryEntry
		return json.Unmarshal(b.Payload, &e)
	case domain.BrokPerfdata:
		var p domain.PerfdataBatchPayload
		return json.Unmarshal(b.Payload, &p)
	case domain.BrokDowntime:
		var d domain.Downtime
		return json.Unmarshal(b.Payload, &d)
	case domain.BrokAcknowledgement:
		var a domain.Acknowledgement
		return json.Unmarshal(b.Payload, &a)
	case domain.BrokComment:
		var c domain.Comment
		return json.Unmarshal(b.Payload, &c)
	case domain.BrokCommentDelete:
		var p struct {
			ID string `json:"id"`
		}
		return json.Unmarshal(b.Payload, &p)
	case domain.BrokNotification:
		var n store.NotificationLogEntry
		return json.Unmarshal(b.Payload, &n)
	case domain.BrokDaemonStatus:
		var d domain.DaemonInfo
		return json.Unmarshal(b.Payload, &d)
	case domain.BrokConfigSnapshot:
		var snap domain.ConfigSnapshot
		return json.Unmarshal(b.Payload, &snap)
	default:
		return nil
	}
}

type lockedBrokTarget struct {
	s          *Store
	epoch      int64
	brokSource string
	brokSeq    int64
	brokTime   time.Time
	now        time.Time
}

func (t *lockedBrokTarget) idempKey(idx int) *brokIdempKey {
	if t.brokSource != "" && t.brokSeq > 0 {
		return &brokIdempKey{
			source:  t.brokSource,
			epoch:   t.epoch,
			seq:     t.brokSeq,
			itemIdx: idx,
		}
	}
	return nil
}

func (t *lockedBrokTarget) ApplyInitialSync(_ context.Context, p domain.InitialSyncPayload) error {
	return t.s.applyInitialSyncLocked(p, t.epoch, t.brokSeq)
}

func (t *lockedBrokTarget) UpsertHostStatus(_ context.Context, h domain.HostStatus) error {
	t.s.upsertHostLocked(h, t.epoch, t.brokSeq)
	return nil
}

func (t *lockedBrokTarget) UpsertServiceStatus(_ context.Context, svc domain.ServiceStatus) error {
	t.s.upsertServiceLocked(svc, t.epoch, t.brokSeq)
	return nil
}

func (t *lockedBrokTarget) SyncSchedulerState(_ context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	return t.s.syncSchedulerStateLocked(schedulerName, t.epoch, t.brokSeq, hosts, services)
}

func (t *lockedBrokTarget) AppendStateHistory(_ context.Context, entry domain.StateHistoryEntry) error {
	t.s.appendStateHistoryLocked(entry, t.idempKey(0))
	return nil
}

func (t *lockedBrokTarget) InsertPerfdata(_ context.Context, points []domain.PerfdataPoint) error {
	fallback := t.brokTime
	if fallback.IsZero() {
		fallback = t.now
	}
	t.s.insertPerfdataLocked(points, t.brokSource, t.epoch, t.brokSeq, fallback)
	return nil
}

func (t *lockedBrokTarget) UpsertDowntime(_ context.Context, d domain.Downtime) error {
	if d.CreatedAt.IsZero() {
		d.CreatedAt = t.now
	}
	t.s.downtimes[d.ID] = d
	return nil
}

func (t *lockedBrokTarget) UpsertAcknowledgement(_ context.Context, a domain.Acknowledgement) error {
	if a.CreatedAt.IsZero() {
		a.CreatedAt = t.now
	}
	cp := a
	if a.ExpiresAt != nil {
		ts := *a.ExpiresAt
		cp.ExpiresAt = &ts
	}
	t.s.acks[a.ID] = cp
	return nil
}

func (t *lockedBrokTarget) UpsertComment(_ context.Context, c domain.Comment) error {
	if c.CreatedAt.IsZero() {
		c.CreatedAt = t.now
	}
	t.s.comments[c.ID] = c
	return nil
}

func (t *lockedBrokTarget) DeleteComment(_ context.Context, id string) error {
	delete(t.s.comments, id)
	return nil
}

func (t *lockedBrokTarget) AppendNotification(_ context.Context, entry store.NotificationLogEntry) error {
	t.s.appendNotificationLocked(entry, t.idempKey(0))
	return nil
}

func (t *lockedBrokTarget) UpsertDaemon(_ context.Context, d domain.DaemonInfo) error {
	t.s.daemons[d.Name] = d
	return nil
}

func (t *lockedBrokTarget) SaveConfigSnapshot(_ context.Context, snap domain.ConfigSnapshot) error {
	t.s.nextID++
	snap.ID = t.s.nextID
	if snap.LoadedAt.IsZero() {
		snap.LoadedAt = t.now
	}
	t.s.snapshots = append(t.s.snapshots, snap)
	return nil
}

func (t *lockedBrokTarget) UpsertContactDowntime(_ context.Context, d domain.ContactDowntime) error {
	if d.CreatedAt.IsZero() {
		d.CreatedAt = t.now
	}
	t.s.contactDowntimes[d.ID] = d
	return nil
}
