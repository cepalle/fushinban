// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/store"
)

func (s *Store) ApplyBrok(ctx context.Context, b domain.Brok) error {
	if (b.Source != "" && b.Seq > 0) || b.LongOutputMode != "" {
		return s.ApplyBroksBatch(ctx, []domain.Brok{b})
	}
	return store.ApplyBrokTo(ctx, s, b)
}

func (s *Store) ApplyInitialSync(_ context.Context, p domain.InitialSyncPayload) error {
	hostPreps := make([]preparedOutput, len(p.Hosts))
	for i, h := range p.Hosts {
		hostPreps[i] = prepareHostOutput(h)
	}
	svcPreps := make([]preparedOutput, len(p.Services))
	for i, svc := range p.Services {
		svcPreps[i] = prepareServiceOutput(svc)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.applyInitialSyncWithPrepsLocked(p, hostPreps, svcPreps, 0, 0)
}

func (s *Store) applyInitialSyncWithPrepsLocked(p domain.InitialSyncPayload, hostPreps, svcPreps []preparedOutput, epoch, brokSeq int64) error {
	if err := s.syncSchedulerStateWithPrepsLocked(p.SchedulerName, epoch, brokSeq, p.Hosts, hostPreps, p.Services, svcPreps); err != nil {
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
	// Decode every brok (including Zstd sidecars, template compaction, and SHA-256 hashing)
	// before acquiring s.mu so malformed payloads never mutate state, BrokInitialSync is
	// never triple-unmarshaled, and s.mu hold time stays minimal.
	decoded := make([]decodedBrok, len(broks))
	for i, b := range broks {
		d, err := s.decodeBrok(ctx, b)
		if err != nil {
			return err
		}
		if d.brok.Type == domain.BrokInitialSync && d.initialSync.SchedulerName == "" {
			d.initialSync.SchedulerName = schedulerName
		}
		decoded[i] = d
	}

	s.mu.Lock()

	now := time.Now().UTC()
	if ingestLeaseKey != "" {
		if err := s.verifyLeaseLocked(ingestLeaseKey, ingestLeaseEpoch, now); err != nil {
			s.mu.Unlock()
			return err
		}
	}

	if updateCursor {
		if existing, ok := s.brokCursors[schedulerName]; ok {
			if existing.SchedulerEpoch > epoch {
				s.mu.Unlock()
				return store.ErrStaleEpoch
			}
			if existing.SchedulerEpoch == epoch && lastSeq < existing.LastSeq {
				s.mu.Unlock()
				return store.ErrStaleEpoch
			}
		}
	}

	// Pre-check all fallible epoch guards before applying any mutation so batch failures
	// remain strictly atomic (zero partial mutations).
	for _, d := range decoded {
		if d.brok.Type == domain.BrokInitialSync && epoch > 0 {
			if err := s.checkSchedulerSyncEpochLocked(d.initialSync.SchedulerName, epoch); err != nil {
				s.mu.Unlock()
				return err
			}
		}
	}

	for _, d := range decoded {
		src := d.brok.Source
		if src == "" {
			src = schedulerName
		}
		target := &lockedBrokTarget{
			s:          s,
			epoch:      epoch,
			brokSource: src,
			brokSeq:    int64(d.brok.Seq),
			brokTime:   d.brok.Timestamp,
			now:        now,
		}
		if err := applyDecodedBrok(ctx, target, d); err != nil {
			s.mu.Unlock()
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
			s.mu.Unlock()
			return err
		}
	}
	s.mu.Unlock()

	for _, d := range decoded {
		if d.trainFamily != "" && d.trainPlain != "" {
			s.maybeTrainOutputDict(ctx, d.trainFamily, d.trainPlain)
		}
	}
	return nil
}

func (s *Store) checkSchedulerSyncEpochLocked(schedulerName string, epoch int64) error {
	if schedulerName == "" || epoch <= 0 {
		return nil
	}
	var maxEpoch int64
	if cur, ok := s.brokCursors[schedulerName]; ok && cur.SchedulerEpoch > maxEpoch {
		maxEpoch = cur.SchedulerEpoch
	}
	for name, h := range s.hosts {
		if h.SchedulerName == schedulerName && s.hostFences[name].epoch > maxEpoch {
			maxEpoch = s.hostFences[name].epoch
		}
	}
	for k, svc := range s.services {
		if svc.SchedulerName == schedulerName && s.serviceFences[k].epoch > maxEpoch {
			maxEpoch = s.serviceFences[k].epoch
		}
	}
	if maxEpoch > epoch {
		return store.ErrStaleEpoch
	}
	return nil
}

type decodedBrok struct {
	brok          domain.Brok
	initialSync   domain.InitialSyncPayload
	initHostPreps []preparedOutput
	initSvcPreps  []preparedOutput
	contactDT     domain.ContactDowntime
	host          domain.HostStatus
	hostPrep      preparedOutput
	service       domain.ServiceStatus
	svcPrep       preparedOutput
	trainFamily   string
	trainPlain    string
	history       domain.StateHistoryEntry
	perfdata      domain.PerfdataBatchPayload
	downtime      domain.Downtime
	ack           domain.Acknowledgement
	comment       domain.Comment
	commentID     string
	notif         store.NotificationLogEntry
	daemon        domain.DaemonInfo
	snapshot      domain.ConfigSnapshot
}

func (s *Store) decodeBrok(ctx context.Context, b domain.Brok) (decodedBrok, error) {
	d := decodedBrok{brok: b}
	switch b.Type {
	case domain.BrokInitialSync:
		if err := json.Unmarshal(b.Payload, &d.initialSync); err != nil {
			return d, err
		}
		d.initHostPreps = make([]preparedOutput, len(d.initialSync.Hosts))
		for i, h := range d.initialSync.Hosts {
			d.initHostPreps[i] = prepareHostOutput(h)
		}
		d.initSvcPreps = make([]preparedOutput, len(d.initialSync.Services))
		for i, svc := range d.initialSync.Services {
			d.initSvcPreps[i] = prepareServiceOutput(svc)
		}
		return d, nil
	case domain.BrokContactDowntime:
		return d, json.Unmarshal(b.Payload, &d.contactDT)
	case domain.BrokHostStatus:
		if err := json.Unmarshal(b.Payload, &d.host); err != nil {
			return d, err
		}
		switch b.LongOutputMode {
		case "":
			d.hostPrep = prepareHostOutput(d.host)
		case domain.BrokLongOutputZstd:
			if s.outputCodec == nil {
				return d, errors.New("output codec not initialized")
			}
			plain, err := s.outputCodec.Decode(ctx, b.LongOutputDictID, b.LongOutputBlob)
			if err != nil {
				return d, err
			}
			d.host.LongOutput = plain
			d.hostPrep = prepareHostOutput(d.host)
			if b.LongOutputDictID == 0 {
				d.trainFamily = outputcodec.FamilyKey(string(domain.ObjectHost), d.host.CheckCommand, "")
				d.trainPlain = plain
			}
		case domain.BrokLongOutputUnchanged:
			d.host.LongOutput = ""
			d.hostPrep = prepareHostOutputWithSidecar(d.host, true, b.LongOutputSHA256)
		default:
			return d, fmt.Errorf("%w: unsupported long_output_mode %q", store.ErrValidation, b.LongOutputMode)
		}
		return d, nil
	case domain.BrokServiceStatus:
		if err := json.Unmarshal(b.Payload, &d.service); err != nil {
			return d, err
		}
		switch b.LongOutputMode {
		case "":
			d.svcPrep = prepareServiceOutput(d.service)
		case domain.BrokLongOutputZstd:
			if s.outputCodec == nil {
				return d, errors.New("output codec not initialized")
			}
			plain, err := s.outputCodec.Decode(ctx, b.LongOutputDictID, b.LongOutputBlob)
			if err != nil {
				return d, err
			}
			d.service.LongOutput = plain
			d.svcPrep = prepareServiceOutput(d.service)
			if b.LongOutputDictID == 0 {
				d.trainFamily = outputcodec.FamilyKey(string(domain.ObjectService), d.service.CheckCommand, d.service.Description)
				d.trainPlain = plain
			}
		case domain.BrokLongOutputUnchanged:
			d.service.LongOutput = ""
			d.svcPrep = prepareServiceOutputWithSidecar(d.service, true, b.LongOutputSHA256)
		default:
			return d, fmt.Errorf("%w: unsupported long_output_mode %q", store.ErrValidation, b.LongOutputMode)
		}
		return d, nil
	case domain.BrokStateHistory:
		return d, json.Unmarshal(b.Payload, &d.history)
	case domain.BrokPerfdata:
		return d, json.Unmarshal(b.Payload, &d.perfdata)
	case domain.BrokDowntime:
		return d, json.Unmarshal(b.Payload, &d.downtime)
	case domain.BrokAcknowledgement:
		return d, json.Unmarshal(b.Payload, &d.ack)
	case domain.BrokComment:
		return d, json.Unmarshal(b.Payload, &d.comment)
	case domain.BrokCommentDelete:
		var p struct {
			ID string `json:"id"`
		}
		err := json.Unmarshal(b.Payload, &p)
		d.commentID = p.ID
		return d, err
	case domain.BrokNotification:
		return d, json.Unmarshal(b.Payload, &d.notif)
	case domain.BrokDaemonStatus:
		return d, json.Unmarshal(b.Payload, &d.daemon)
	case domain.BrokConfigSnapshot:
		return d, json.Unmarshal(b.Payload, &d.snapshot)
	default:
		return d, nil
	}
}

func applyDecodedBrok(ctx context.Context, target *lockedBrokTarget, d decodedBrok) error {
	switch d.brok.Type {
	case domain.BrokInitialSync:
		return target.s.applyInitialSyncWithPrepsLocked(d.initialSync, d.initHostPreps, d.initSvcPreps, target.epoch, target.brokSeq)
	case domain.BrokContactDowntime:
		return target.UpsertContactDowntime(ctx, d.contactDT)
	case domain.BrokHostStatus:
		target.s.upsertHostWithPreparedLocked(d.host, target.epoch, target.brokSeq, &d.hostPrep)
		return nil
	case domain.BrokServiceStatus:
		target.s.upsertServiceWithPreparedLocked(d.service, target.epoch, target.brokSeq, &d.svcPrep)
		return nil
	case domain.BrokStateHistory:
		return target.AppendStateHistory(ctx, d.history)
	case domain.BrokPerfdata:
		return target.InsertPerfdata(ctx, d.perfdata.Points)
	case domain.BrokDowntime:
		return target.UpsertDowntime(ctx, d.downtime)
	case domain.BrokAcknowledgement:
		return target.UpsertAcknowledgement(ctx, d.ack)
	case domain.BrokComment:
		return target.UpsertComment(ctx, d.comment)
	case domain.BrokCommentDelete:
		return target.DeleteComment(ctx, d.commentID)
	case domain.BrokNotification:
		return target.AppendNotification(ctx, d.notif)
	case domain.BrokDaemonStatus:
		return target.UpsertDaemon(ctx, d.daemon)
	case domain.BrokConfigSnapshot:
		return target.SaveConfigSnapshot(ctx, d.snapshot)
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
	return t.s.applyInitialSyncWithPrepsLocked(p, nil, nil, t.epoch, t.brokSeq)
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
	return t.s.syncSchedulerStateWithPrepsLocked(schedulerName, t.epoch, t.brokSeq, hosts, nil, services, nil)
}

func (t *lockedBrokTarget) AppendStateHistory(_ context.Context, entry domain.StateHistoryEntry) error {
	t.s.appendStateHistoryLocked(entry, t.idempKey(0))
	return nil
}

func (t *lockedBrokTarget) InsertPerfdata(_ context.Context, points []domain.PerfdataPoint) error {
	fallback := t.brokTime
	if fallback.IsZero() && (t.brokSource == "" || t.brokSeq <= 0) {
		fallback = t.now
	}
	return t.s.insertPerfdataLocked(points, t.brokSource, t.epoch, t.brokSeq, fallback)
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
