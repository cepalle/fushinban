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
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if (b.Source != "" && b.Seq > 0) || b.LongOutputMode != "" {
		return s.ApplyBroksBatch(ctx, []domain.Brok{b})
	}
	return store.ApplyBrokTo(ctx, s, b)
}

// prepareOperations checks what operators left in an initial sync, before any lock is taken.
func prepareOperations(p *domain.InitialSyncPayload) error {
	now := time.Now().UTC()
	downtimes := make([]domain.Downtime, len(p.Downtimes))
	for i := range p.Downtimes {
		var err error
		if downtimes[i], err = store.PrepareDowntime(p.Downtimes[i], now); err != nil {
			return err
		}
	}
	overrides := make([]domain.RuntimeOverride, len(p.Overrides))
	for i := range p.Overrides {
		var err error
		if overrides[i], err = store.PrepareOverride(p.Overrides[i], now); err != nil {
			return err
		}
	}
	for i := range p.ContactDowntimes {
		if !p.ContactDowntimes[i].EndTime.After(p.ContactDowntimes[i].StartTime) {
			return fmt.Errorf("%w: contact downtime end_time must be after start_time", store.ErrValidation)
		}
	}
	p.Downtimes, p.Overrides = downtimes, overrides
	return nil
}

func (s *Store) ApplyInitialSync(ctx context.Context, p domain.InitialSyncPayload) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	for _, h := range p.Hosts {
		if err := validateHostStatus(h); err != nil {
			return err
		}
	}
	for _, svc := range p.Services {
		if err := validateServiceStatus(svc); err != nil {
			return err
		}
	}
	if err := prepareOperations(&p); err != nil {
		return err
	}

	sidecarDictIDs := make(map[int32]struct{})
	for _, sc := range p.HostLongSidecars {
		if sc.Mode == domain.BrokLongOutputZstd && sc.DictID > 0 {
			sidecarDictIDs[sc.DictID] = struct{}{}
		}
	}
	for _, sc := range p.ServiceLongSidecars {
		if sc.Mode == domain.BrokLongOutputZstd && sc.DictID > 0 {
			sidecarDictIDs[sc.DictID] = struct{}{}
		}
	}

	for attempt := range 2 {
		hostPreps := make([]preparedOutput, len(p.Hosts))
		hasHSC := len(p.HostLongSidecars) == len(p.Hosts)
		for i, h := range p.Hosts {
			if hasHSC {
				sc := p.HostLongSidecars[i]
				switch sc.Mode {
				case "":
					hostPreps[i] = s.prepareHostOutput(h)
				case domain.BrokLongOutputZstd:
					if err := s.validateSidecar(ctx, outputcodec.FamilyKeyForRealm(h.Realm, string(domain.ObjectHost), h.CheckCommand, ""), sc.DictID, sc.Blob); err != nil {
						return err
					}
					hostPreps[i] = s.prepareHostOutputWithSidecar(h, false, sc.SHA256, sc.DictID, sc.Blob)
				default:
					return fmt.Errorf("%w: unsupported host initial sync sidecar mode %q for %s", store.ErrValidation, sc.Mode, h.Name)
				}
			} else {
				hostPreps[i] = s.prepareHostOutput(h)
			}
		}
		svcPreps := make([]preparedOutput, len(p.Services))
		hasSSC := len(p.ServiceLongSidecars) == len(p.Services)
		for i, svc := range p.Services {
			if hasSSC {
				sc := p.ServiceLongSidecars[i]
				switch sc.Mode {
				case "":
					svcPreps[i] = s.prepareServiceOutput(svc)
				case domain.BrokLongOutputZstd:
					if err := s.validateSidecar(ctx, outputcodec.FamilyKeyForRealm(svc.Realm, string(domain.ObjectService), svc.CheckCommand, svc.Description), sc.DictID, sc.Blob); err != nil {
						return err
					}
					svcPreps[i] = s.prepareServiceOutputWithSidecar(svc, false, sc.SHA256, sc.DictID, sc.Blob)
				default:
					return fmt.Errorf("%w: unsupported service initial sync sidecar mode %q for %s/%s", store.ErrValidation, sc.Mode, svc.HostName, svc.Description)
				}
			} else {
				svcPreps[i] = s.prepareServiceOutput(svc)
			}
		}

		// Canonical lock order: stateMu -> dictMu -> opsMu.
		s.stateMu.Lock()
		s.dictMu.RLock()
		missing := s.findMissingPrepsDictIDsLocked(hostPreps, svcPreps)
		if len(missing) > 0 {
			s.dictMu.RUnlock()
			s.stateMu.Unlock()
			if s.outputCodec != nil {
				for _, id := range missing {
					s.outputCodec.EvictDictionary(id)
				}
			}
			for _, id := range missing {
				if _, fromSC := sidecarDictIDs[id]; fromSC {
					return fmt.Errorf("%w: dictionary %d pruned", store.ErrLongOutputDesync, id)
				}
			}
			if attempt == 0 {
				continue
			}
			return fmt.Errorf("%w: dictionary %d pruned", store.ErrLongOutputDesync, missing[0])
		}
		s.opsMu.Lock()
		err := s.applyInitialSyncWithPrepsLocked(p, hostPreps, svcPreps, 0, 0)
		s.opsMu.Unlock()
		s.dictMu.RUnlock()
		s.stateMu.Unlock()
		return err
	}
	return store.ErrLongOutputDesync
}

func (s *Store) applyInitialSyncWithPrepsLocked(p domain.InitialSyncPayload, hostPreps, svcPreps []preparedOutput, epoch, brokSeq int64) error {
	if err := s.syncSchedulerStateWithPrepsLocked(p.SchedulerName, epoch, brokSeq, p.Hosts, hostPreps, p.Services, svcPreps); err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, d := range p.Downtimes {
		s.downtimes[d.ID] = d
		s.changed(KindDowntime, d.ID)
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
		s.changed(KindAcknowledgement, a.ID)
	}
	for _, c := range p.Comments {
		if c.CreatedAt.IsZero() {
			c.CreatedAt = now
		}
		s.comments[c.ID] = c
		s.changed(KindComment, c.ID)
	}
	for _, cd := range p.ContactDowntimes {
		if cd.CreatedAt.IsZero() {
			cd.CreatedAt = now
		}
		s.contactDowntimes[cd.ID] = cd
		s.changed(KindContactDowntime, cd.ID)
	}
	for _, o := range p.Overrides {
		s.upsertOverrideLocked(o)
	}
	return nil
}

func (s *Store) ApplyBroksBatch(ctx context.Context, broks []domain.Brok) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if len(broks) == 0 {
		return nil
	}
	return s.applyBroksBatchAtomic(ctx, "", 0, "", 0, broks, 0, false)
}

func (s *Store) ApplyBroksBatchWithCursor(ctx context.Context, schedulerName string, epoch int64, broks []domain.Brok, lastSeq int64) error {
	return s.ApplyBroksBatchFenced(ctx, schedulerName, epoch, "", 0, broks, lastSeq)
}

func (s *Store) ApplyBroksBatchFenced(ctx context.Context, schedulerName string, schedEpoch int64, ingestLeaseKey string, ingestLeaseEpoch int64, broks []domain.Brok, lastSeq int64) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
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
	for attempt := range 2 {
		// Decode and validate every brok (including Zstd sidecars, template compaction,
		// perfdata timestamp/float checks, and SHA-256 hashing) BEFORE acquiring any lock.
		decoded := make([]decodedBrok, len(broks))
		var (
			needDict bool
			needPerf bool
			needHist bool
			needOps  bool
		)
		sidecarDictIDs := make(map[int32]struct{})

		for i, b := range broks {
			d, err := s.decodeBrok(ctx, b)
			if err != nil {
				return err
			}
			if d.brok.Type == domain.BrokInitialSync && d.initialSync.SchedulerName == "" {
				d.initialSync.SchedulerName = schedulerName
			}
			switch d.brok.Type {
			case domain.BrokInitialSync:
				needOps = true
				for _, p := range d.initHostPreps {
					if p.hasLongStored && len(p.longStored.blob) > 0 && p.longStored.dictID > 0 {
						needDict = true
					}
				}
				for _, p := range d.initSvcPreps {
					if p.hasLongStored && len(p.longStored.blob) > 0 && p.longStored.dictID > 0 {
						needDict = true
					}
				}
				for _, sc := range d.initialSync.HostLongSidecars {
					if sc.Mode == domain.BrokLongOutputZstd && sc.DictID > 0 {
						sidecarDictIDs[sc.DictID] = struct{}{}
					}
				}
				for _, sc := range d.initialSync.ServiceLongSidecars {
					if sc.Mode == domain.BrokLongOutputZstd && sc.DictID > 0 {
						sidecarDictIDs[sc.DictID] = struct{}{}
					}
				}
			case domain.BrokHostStatus:
				if d.hostPrep.hasLongStored && len(d.hostPrep.longStored.blob) > 0 && d.hostPrep.longStored.dictID > 0 {
					needDict = true
				}
				if b.LongOutputMode == domain.BrokLongOutputZstd && b.LongOutputDictID > 0 {
					sidecarDictIDs[b.LongOutputDictID] = struct{}{}
				}
			case domain.BrokServiceStatus:
				if d.svcPrep.hasLongStored && len(d.svcPrep.longStored.blob) > 0 && d.svcPrep.longStored.dictID > 0 {
					needDict = true
				}
				if b.LongOutputMode == domain.BrokLongOutputZstd && b.LongOutputDictID > 0 {
					sidecarDictIDs[b.LongOutputDictID] = struct{}{}
				}
			case domain.BrokPerfdata:
				needPerf = true
			case domain.BrokStateHistory, domain.BrokNotification:
				needHist = true
			case domain.BrokDowntime, domain.BrokAcknowledgement, domain.BrokComment,
				domain.BrokCommentDelete, domain.BrokConfigSnapshot, domain.BrokContactDowntime,
				domain.BrokRuntimeOverride:
				needOps = true
			default:
			}
			decoded[i] = d
		}

		// Acquire ONLY the shards needed by this batch, always in canonical lock order:
		// stateMu -> dictMu -> perfMu -> histMu -> opsMu.
		s.stateMu.Lock()
		if needDict {
			s.dictMu.RLock()
		}
		if needPerf {
			s.perfMu.Lock()
		}
		if needHist {
			s.histMu.Lock()
		}
		if needOps {
			s.opsMu.Lock()
		}
		unlockAll := func() {
			if needOps {
				s.opsMu.Unlock()
			}
			if needHist {
				s.histMu.Unlock()
			}
			if needPerf {
				s.perfMu.Unlock()
			}
			if needDict {
				s.dictMu.RUnlock()
			}
			s.stateMu.Unlock()
		}

		now := time.Now().UTC()
		if ingestLeaseKey != "" {
			if err := s.verifyLeaseLocked(ingestLeaseKey, ingestLeaseEpoch, now); err != nil {
				unlockAll()
				return err
			}
		}

		var (
			filterReplayed  bool
			existingLastSeq int64
		)
		if updateCursor {
			if existing, ok := s.brokCursors[schedulerName]; ok {
				if existing.SchedulerEpoch > epoch {
					unlockAll()
					return store.ErrStaleEpoch
				}
				if existing.SchedulerEpoch == epoch && lastSeq < existing.LastSeq {
					unlockAll()
					return store.ErrStaleEpoch
				}
				if existing.SchedulerEpoch == epoch && existing.LastSeq > 0 {
					filterReplayed = true
					existingLastSeq = existing.LastSeq
				}
			}
		}

		active := decoded
		if filterReplayed {
			filtered := make([]decodedBrok, 0, len(decoded))
			for _, d := range decoded {
				if d.brok.Seq > 0 && int64(d.brok.Seq) <= existingLastSeq && (d.brok.Source == "" || d.brok.Source == schedulerName) {
					continue
				}
				filtered = append(filtered, d)
			}
			active = filtered
		}

		// Verify all referenced output dictionary IDs still exist under stateMu + dictMu.
		if needDict {
			var missing []int32
			seenMissing := make(map[int32]struct{})
			checkPrep := func(p preparedOutput) {
				if p.hasLongStored && len(p.longStored.blob) > 0 && p.longStored.dictID > 0 {
					id := p.longStored.dictID
					if _, dup := seenMissing[id]; dup {
						return
					}
					if _, ok := s.outputDicts[id]; !ok {
						seenMissing[id] = struct{}{}
						missing = append(missing, id)
					}
				}
			}
			for _, d := range active {
				switch d.brok.Type {
				case domain.BrokInitialSync:
					for _, p := range d.initHostPreps {
						checkPrep(p)
					}
					for _, p := range d.initSvcPreps {
						checkPrep(p)
					}
				case domain.BrokHostStatus:
					checkPrep(d.hostPrep)
				case domain.BrokServiceStatus:
					checkPrep(d.svcPrep)
				default:
				}
			}
			if len(missing) > 0 {
				unlockAll()
				if s.outputCodec != nil {
					for _, id := range missing {
						s.outputCodec.EvictDictionary(id)
					}
				}
				for _, id := range missing {
					if _, fromSC := sidecarDictIDs[id]; fromSC {
						return fmt.Errorf("%w: dictionary %d pruned", store.ErrLongOutputDesync, id)
					}
				}
				if attempt == 0 {
					continue
				}
				return fmt.Errorf("%w: dictionary %d pruned", store.ErrLongOutputDesync, missing[0])
			}
		}

		// Pre-check all fallible epoch guards and unchanged-hash invariants before applying any
		// mutation so batch failures remain strictly atomic (zero partial mutations or wipes).
		type shaMark struct {
			seq int64
			sha string
		}
		seenHostSHA := make(map[string]shaMark)
		seenSvcSHA := make(map[domain.ServiceKey]shaMark)
		for _, d := range active {
			seq := int64(d.brok.Seq)
			switch d.brok.Type {
			case domain.BrokInitialSync:
				if epoch > 0 {
					if err := s.checkSchedulerSyncEpochLocked(d.initialSync.SchedulerName, epoch); err != nil {
						unlockAll()
						return err
					}
				}
				for i, h := range d.initialSync.Hosts {
					if i < len(d.initHostPreps) && d.initHostPreps[i].longSHA256 != "" {
						seenHostSHA[h.Name] = shaMark{seq: seq, sha: d.initHostPreps[i].longSHA256}
					} else {
						delete(seenHostSHA, h.Name)
					}
				}
				for i, svc := range d.initialSync.Services {
					k := svc.Key()
					if i < len(d.initSvcPreps) && d.initSvcPreps[i].longSHA256 != "" {
						seenSvcSHA[k] = shaMark{seq: seq, sha: d.initSvcPreps[i].longSHA256}
					} else {
						delete(seenSvcSHA, k)
					}
				}
			case domain.BrokHostStatus:
				if d.hostPrep.longUnchanged {
					mark, hasSeen := seenHostSHA[d.host.Name]
					sha := mark.sha
					if !hasSeen {
						sha = s.hostLongHashes[d.host.Name]
					}
					if d.hostPrep.longSHA256 == "" || sha != d.hostPrep.longSHA256 {
						unlockAll()
						return fmt.Errorf("%w: host %s", store.ErrLongOutputDesync, d.host.Name)
					}
				} else if prev, hasPrev := seenHostSHA[d.host.Name]; !hasPrev || seq >= prev.seq {
					seenHostSHA[d.host.Name] = shaMark{seq: seq, sha: d.hostPrep.longSHA256}
				}
			case domain.BrokServiceStatus:
				k := d.service.Key()
				if d.svcPrep.longUnchanged {
					mark, hasSeen := seenSvcSHA[k]
					sha := mark.sha
					if !hasSeen {
						sha = s.svcLongHashes[k]
					}
					if d.svcPrep.longSHA256 == "" || sha != d.svcPrep.longSHA256 {
						unlockAll()
						return fmt.Errorf("%w: service %s/%s", store.ErrLongOutputDesync, k.HostName, k.Description)
					}
				} else if prev, hasPrev := seenSvcSHA[k]; !hasPrev || seq >= prev.seq {
					seenSvcSHA[k] = shaMark{seq: seq, sha: d.svcPrep.longSHA256}
				}
			default:
			}
		}

		// Track newly created hosts/services within this batch so multiple ticks for a brand-new
		// object in the same batch match PostgreSQL's coalesced INSERT metadata behavior while
		// ticks for pre-existing objects preserve cold metadata (HOT split parity).
		createdHostInBatch := make(map[string]bool)
		createdSvcInBatch := make(map[domain.ServiceKey]bool)

		for _, d := range active {
			src := d.brok.Source
			if src == "" {
				src = schedulerName
			}
			target := &lockedBrokTarget{
				s:                  s,
				epoch:              epoch,
				brokSource:         src,
				brokSeq:            int64(d.brok.Seq),
				brokTime:           d.brok.Timestamp,
				now:                now,
				createdHostInBatch: createdHostInBatch,
				createdSvcInBatch:  createdSvcInBatch,
			}
			if err := applyDecodedBrok(ctx, target, d); err != nil {
				unlockAll()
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
				unlockAll()
				return err
			}
		}
		unlockAll()

		for _, d := range active {
			if d.trainFamily != "" && d.trainPlain != "" {
				s.maybeEnqueueTrainOutputDict(d.trainFamily, d.trainPlain)
			}
		}
		return nil
	}
	return store.ErrLongOutputDesync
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
	override      domain.RuntimeOverride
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
		for _, h := range d.initialSync.Hosts {
			if err := validateHostStatus(h); err != nil {
				return d, err
			}
		}
		for _, svc := range d.initialSync.Services {
			if err := validateServiceStatus(svc); err != nil {
				return d, err
			}
		}
		if err := prepareOperations(&d.initialSync); err != nil {
			return d, err
		}
		d.initHostPreps = make([]preparedOutput, len(d.initialSync.Hosts))
		hasHSC := len(d.initialSync.HostLongSidecars) == len(d.initialSync.Hosts)
		for i, h := range d.initialSync.Hosts {
			if hasHSC {
				sc := d.initialSync.HostLongSidecars[i]
				switch sc.Mode {
				case "":
					d.initHostPreps[i] = s.prepareHostOutput(h)
				case domain.BrokLongOutputZstd:
					if err := s.validateSidecar(ctx, outputcodec.FamilyKeyForRealm(h.Realm, string(domain.ObjectHost), h.CheckCommand, ""), sc.DictID, sc.Blob); err != nil {
						return d, err
					}
					d.initHostPreps[i] = s.prepareHostOutputWithSidecar(h, false, sc.SHA256, sc.DictID, sc.Blob)
				default:
					return d, fmt.Errorf("%w: unsupported initial sync host sidecar mode %q", store.ErrValidation, sc.Mode)
				}
			} else {
				d.initHostPreps[i] = s.prepareHostOutput(h)
			}
		}
		d.initSvcPreps = make([]preparedOutput, len(d.initialSync.Services))
		hasSSC := len(d.initialSync.ServiceLongSidecars) == len(d.initialSync.Services)
		for i, svc := range d.initialSync.Services {
			if hasSSC {
				sc := d.initialSync.ServiceLongSidecars[i]
				switch sc.Mode {
				case "":
					d.initSvcPreps[i] = s.prepareServiceOutput(svc)
				case domain.BrokLongOutputZstd:
					if err := s.validateSidecar(ctx, outputcodec.FamilyKeyForRealm(svc.Realm, string(domain.ObjectService), svc.CheckCommand, svc.Description), sc.DictID, sc.Blob); err != nil {
						return d, err
					}
					d.initSvcPreps[i] = s.prepareServiceOutputWithSidecar(svc, false, sc.SHA256, sc.DictID, sc.Blob)
				default:
					return d, fmt.Errorf("%w: unsupported initial sync service sidecar mode %q", store.ErrValidation, sc.Mode)
				}
			} else {
				d.initSvcPreps[i] = s.prepareServiceOutput(svc)
			}
		}
		return d, nil
	case domain.BrokContactDowntime:
		if err := json.Unmarshal(b.Payload, &d.contactDT); err != nil {
			return d, err
		}
		if !d.contactDT.EndTime.After(d.contactDT.StartTime) {
			return d, fmt.Errorf("%w: contact downtime end_time must be after start_time", store.ErrValidation)
		}
		return d, nil
	case domain.BrokHostStatus:
		if err := json.Unmarshal(b.Payload, &d.host); err != nil {
			return d, err
		}
		if err := validateHostStatus(d.host); err != nil {
			return d, err
		}
		familyKey := outputcodec.FamilyKeyForRealm(d.host.Realm, string(domain.ObjectHost), d.host.CheckCommand, "")
		switch b.LongOutputMode {
		case "":
			d.hostPrep = s.prepareHostOutput(d.host)
			if d.host.LongOutput != "" && len(d.host.LongOutput) >= outputcodec.MinCompressBytes && s.outputCodec != nil && s.outputCodec.NeedsSample(familyKey) {
				d.trainFamily = familyKey
				d.trainPlain = d.host.LongOutput
			}
		case domain.BrokLongOutputZstd:
			if s.outputCodec == nil {
				return d, errors.New("output codec not initialized")
			}
			if err := s.validateSidecar(ctx, familyKey, b.LongOutputDictID, b.LongOutputBlob); err != nil {
				return d, err
			}
			sha := b.LongOutputSHA256
			if b.LongOutputDictID == 0 && (sha == "" || s.outputCodec.NeedsSample(familyKey) || s.outputCodec.ActiveDictID(familyKey) > 0) {
				plain, err := s.outputCodec.Decode(ctx, 0, b.LongOutputBlob)
				if err != nil {
					return d, fmt.Errorf("%w: decode standalone zstd long_output: %w", store.ErrValidation, err)
				}
				if sha == "" {
					sha = outputcodec.SHA256Hex(plain)
				}
				d.trainFamily = familyKey
				d.trainPlain = plain
				if s.outputCodec.ActiveDictID(familyKey) > 0 {
					if reID, reBlob, ok := s.outputCodec.Encode(familyKey, plain); ok && reID > 0 {
						d.hostPrep = s.prepareHostOutputWithSidecar(d.host, false, sha, reID, reBlob)
						return d, nil
					}
				}
			}
			d.hostPrep = s.prepareHostOutputWithSidecar(d.host, false, sha, b.LongOutputDictID, b.LongOutputBlob)
		case domain.BrokLongOutputUnchanged:
			if b.LongOutputSHA256 == "" {
				return d, fmt.Errorf("%w: unchanged long_output missing sha256", store.ErrValidation)
			}
			d.host.LongOutput = ""
			d.hostPrep = s.prepareHostOutputWithSidecar(d.host, true, b.LongOutputSHA256, 0, nil)
		default:
			return d, fmt.Errorf("%w: unsupported long_output_mode %q", store.ErrValidation, b.LongOutputMode)
		}
		return d, nil
	case domain.BrokServiceStatus:
		if err := json.Unmarshal(b.Payload, &d.service); err != nil {
			return d, err
		}
		if err := validateServiceStatus(d.service); err != nil {
			return d, err
		}
		familyKey := outputcodec.FamilyKeyForRealm(d.service.Realm, string(domain.ObjectService), d.service.CheckCommand, d.service.Description)
		switch b.LongOutputMode {
		case "":
			d.svcPrep = s.prepareServiceOutput(d.service)
			if d.service.LongOutput != "" && len(d.service.LongOutput) >= outputcodec.MinCompressBytes && s.outputCodec != nil && s.outputCodec.NeedsSample(familyKey) {
				d.trainFamily = familyKey
				d.trainPlain = d.service.LongOutput
			}
		case domain.BrokLongOutputZstd:
			if s.outputCodec == nil {
				return d, errors.New("output codec not initialized")
			}
			if err := s.validateSidecar(ctx, familyKey, b.LongOutputDictID, b.LongOutputBlob); err != nil {
				return d, err
			}
			sha := b.LongOutputSHA256
			if b.LongOutputDictID == 0 && (sha == "" || s.outputCodec.NeedsSample(familyKey) || s.outputCodec.ActiveDictID(familyKey) > 0) {
				plain, err := s.outputCodec.Decode(ctx, 0, b.LongOutputBlob)
				if err != nil {
					return d, fmt.Errorf("%w: decode standalone zstd long_output: %w", store.ErrValidation, err)
				}
				if sha == "" {
					sha = outputcodec.SHA256Hex(plain)
				}
				d.trainFamily = familyKey
				d.trainPlain = plain
				if s.outputCodec.ActiveDictID(familyKey) > 0 {
					if reID, reBlob, ok := s.outputCodec.Encode(familyKey, plain); ok && reID > 0 {
						d.svcPrep = s.prepareServiceOutputWithSidecar(d.service, false, sha, reID, reBlob)
						return d, nil
					}
				}
			}
			d.svcPrep = s.prepareServiceOutputWithSidecar(d.service, false, sha, b.LongOutputDictID, b.LongOutputBlob)
		case domain.BrokLongOutputUnchanged:
			if b.LongOutputSHA256 == "" {
				return d, fmt.Errorf("%w: unchanged long_output missing sha256", store.ErrValidation)
			}
			d.service.LongOutput = ""
			d.svcPrep = s.prepareServiceOutputWithSidecar(d.service, true, b.LongOutputSHA256, 0, nil)
		default:
			return d, fmt.Errorf("%w: unsupported long_output_mode %q", store.ErrValidation, b.LongOutputMode)
		}
		return d, nil
	case domain.BrokStateHistory:
		return d, json.Unmarshal(b.Payload, &d.history)
	case domain.BrokPerfdata:
		if err := json.Unmarshal(b.Payload, &d.perfdata); err != nil {
			return d, err
		}
		for i := range d.perfdata.Points {
			if d.perfdata.Points[i].Time.IsZero() && !b.Timestamp.IsZero() {
				d.perfdata.Points[i].Time = b.Timestamp
			}
			if err := validatePerfdataPoint(d.perfdata.Points[i]); err != nil {
				return d, err
			}
		}
		return d, nil
	case domain.BrokDowntime:
		if err := json.Unmarshal(b.Payload, &d.downtime); err != nil {
			return d, err
		}
		var err error
		d.downtime, err = store.PrepareDowntime(d.downtime, time.Now().UTC())
		return d, err
	case domain.BrokRuntimeOverride:
		if err := json.Unmarshal(b.Payload, &d.override); err != nil {
			return d, err
		}
		var err error
		d.override, err = store.PrepareOverride(d.override, time.Now().UTC())
		return d, err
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
	case domain.BrokRuntimeOverride:
		target.s.upsertOverrideLocked(d.override)
		return nil
	case domain.BrokHostStatus:
		_, exists := target.s.hosts[d.host.Name]
		if !exists {
			target.createdHostInBatch[d.host.Name] = true
		}
		hotTickOnly := exists && !target.createdHostInBatch[d.host.Name]
		target.s.upsertHostWithPreparedLocked(d.host, target.epoch, target.brokSeq, &d.hostPrep, hotTickOnly)
		return nil
	case domain.BrokServiceStatus:
		k := d.service.Key()
		_, exists := target.s.services[k]
		if !exists {
			target.createdSvcInBatch[k] = true
		}
		hotTickOnly := exists && !target.createdSvcInBatch[k]
		target.s.upsertServiceWithPreparedLocked(d.service, target.epoch, target.brokSeq, &d.svcPrep, hotTickOnly)
		return nil
	case domain.BrokStateHistory:
		return target.AppendStateHistory(ctx, d.history)
	case domain.BrokPerfdata:
		return target.InsertPerfdata(ctx, d.perfdata.Points)
	case domain.BrokDowntime:
		target.s.downtimes[d.downtime.ID] = d.downtime
		target.s.changed(KindDowntime, d.downtime.ID)
		return nil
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
	s                  *Store
	epoch              int64
	brokSource         string
	brokSeq            int64
	brokTime           time.Time
	now                time.Time
	createdHostInBatch map[string]bool
	createdSvcInBatch  map[domain.ServiceKey]bool
}

func (s *Store) validateSidecar(ctx context.Context, familyKey string, dictID int32, blob []byte) error {
	if len(blob) == 0 {
		return fmt.Errorf("%w: zstd long_output missing blob", store.ErrValidation)
	}
	if dictID < 0 {
		return fmt.Errorf("%w: negative long_output dict_id %d", store.ErrValidation, dictID)
	}
	if err := outputcodec.ValidateZstdFrame(blob, dictID); err != nil {
		return fmt.Errorf("%w: %w", store.ErrValidation, err)
	}
	if dictID > 0 {
		d, err := s.GetOutputDictionary(ctx, dictID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("%w: dictionary %d missing", store.ErrLongOutputDesync, dictID)
			}
			return err
		}
		if d.FamilyKey != familyKey {
			return fmt.Errorf("%w: dictionary %d belongs to family %q, expected %q", store.ErrValidation, dictID, d.FamilyKey, familyKey)
		}
	}
	return nil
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

func (t *lockedBrokTarget) AppendStateHistory(_ context.Context, entry domain.StateHistoryEntry) error {
	t.s.appendStateHistoryLocked(entry, t.idempKey(0))
	return nil
}

func (t *lockedBrokTarget) InsertPerfdata(_ context.Context, points []domain.PerfdataPoint) error {
	return t.s.insertPerfdataLocked(points, t.brokSource, t.epoch, t.brokSeq)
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
	t.s.changed(KindAcknowledgement, a.ID)
	return nil
}

func (t *lockedBrokTarget) UpsertComment(_ context.Context, c domain.Comment) error {
	if c.CreatedAt.IsZero() {
		c.CreatedAt = t.now
	}
	t.s.comments[c.ID] = c
	t.s.changed(KindComment, c.ID)
	return nil
}

func (t *lockedBrokTarget) DeleteComment(_ context.Context, id string) error {
	observeMapPeak(len(t.s.comments), &t.s.peakComments)
	delete(t.s.comments, id)
	t.s.changed(KindComment, id)
	return nil
}

func (t *lockedBrokTarget) AppendNotification(_ context.Context, entry store.NotificationLogEntry) error {
	t.s.appendNotificationLocked(entry, t.idempKey(0))
	return nil
}

func (t *lockedBrokTarget) UpsertDaemon(_ context.Context, d domain.DaemonInfo) error {
	if t.s.opts.Sink != nil {
		t.s.opts.Sink.Daemon(d)
		return nil
	}
	t.s.daemons[d.Name] = d
	return nil
}

func (t *lockedBrokTarget) SaveConfigSnapshot(_ context.Context, snap domain.ConfigSnapshot) error {
	if t.s.opts.Sink != nil {
		t.s.opts.Sink.Snapshot(snap)
		return nil
	}
	t.s.saveConfigSnapshotLocked(snap, t.now)
	return nil
}

func (t *lockedBrokTarget) UpsertContactDowntime(_ context.Context, d domain.ContactDowntime) error {
	if d.CreatedAt.IsZero() {
		d.CreatedAt = t.now
	}
	t.s.contactDowntimes[d.ID] = d
	t.s.changed(KindContactDowntime, d.ID)
	return nil
}
