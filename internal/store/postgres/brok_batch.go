// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/fushinban/internal/cryptobox"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/textenc"
)

const (
	hostHotUpsertReturningSQL    = hostHotUpsertSQL + "\nRETURNING (xmax = 0), ($44::bool AND ($11::text = '' OR long_output_sha256 IS DISTINCT FROM $11::text))"
	serviceHotUpsertReturningSQL = serviceHotUpsertSQL + "\nRETURNING (xmax = 0), ($47::bool AND ($12::text = '' OR long_output_sha256 IS DISTINCT FROM $12::text))"
)

// ApplyBrok decodes and persists a single domain.Brok via the shared store.ApplyBrokTo
// dispatcher. BrokInitialSync runs atomically inside a single PostgreSQL transaction,
// and broks carrying (Source, Seq > 0) automatically get epoch/seq fencing and idempotency.
func (s *Store) ApplyBrok(ctx context.Context, b domain.Brok) error {
	if b.Type == domain.BrokInitialSync {
		var p domain.InitialSyncPayload
		if err := json.Unmarshal(b.Payload, &p); err != nil {
			return err
		}
		return s.applyInitialSyncWithRetry(ctx, p, 0, int64(b.Seq))
	}
	if (b.Source != "" && b.Seq > 0) || b.LongOutputMode != "" {
		return s.ApplyBroksBatch(ctx, []domain.Brok{b})
	}
	return store.ApplyBrokTo(ctx, s, b)
}

// ApplyInitialSync implements store.InitialSyncApplier so BrokInitialSync persists
// hosts, services, downtimes, acknowledgements, comments, and contact downtimes in one tx.
func (s *Store) ApplyInitialSync(ctx context.Context, p domain.InitialSyncPayload) error {
	return s.applyInitialSyncWithRetry(ctx, p, 0, 0)
}

func collectSidecarDictIDs(hostSC, svcSC []domain.LongOutputSidecar) map[int32]struct{} {
	out := make(map[int32]struct{})
	for _, sc := range hostSC {
		if sc.Mode == domain.BrokLongOutputZstd && sc.DictID > 0 {
			out[sc.DictID] = struct{}{}
		}
	}
	for _, sc := range svcSC {
		if sc.Mode == domain.BrokLongOutputZstd && sc.DictID > 0 {
			out[sc.DictID] = struct{}{}
		}
	}
	return out
}

func (s *Store) applyInitialSyncWithRetry(ctx context.Context, p domain.InitialSyncPayload, epoch, brokSeq int64) error {
	sidecarIDs := collectSidecarDictIDs(p.HostLongSidecars, p.ServiceLongSidecars)
	for attempt := range 2 {
		sortedHosts, hostHot, sortedSvcs, svcHot, err := preEncodeSyncState(ctx, s, p.SchedulerName, epoch, brokSeq, p.Hosts, p.HostLongSidecars, p.Services, p.ServiceLongSidecars)
		if err != nil {
			return err
		}
		var rawFK error
		err = s.inTx(ctx, func(tx pgx.Tx) error {
			txErr := applyInitialSyncPreparedTx(ctx, tx, s.crypto, p, epoch, brokSeq, sortedHosts, hostHot, sortedSvcs, svcHot)
			if isLongOutputDictFKViolation(txErr) {
				rawFK = txErr
			}
			return txErr
		})
		if err != nil {
			if rawFK != nil {
				missing, evictErr := s.evictMissingDicts(ctx, collectHotDictIDs(hostHot, svcHot))
				if evictErr != nil {
					return mapPGError(evictErr)
				}
				for _, id := range missing {
					if _, fromSidecar := sidecarIDs[id]; fromSidecar {
						return fmt.Errorf("%w: dictionary %d pruned", store.ErrLongOutputDesync, id)
					}
				}
				if attempt == 0 {
					continue
				}
				return fmt.Errorf("%w: %w", store.ErrLongOutputDesync, rawFK)
			}
			return err
		}
		return nil
	}
	return store.ErrLongOutputDesync
}

func applyInitialSyncPreparedTx(
	ctx context.Context,
	tx pgx.Tx,
	box *cryptobox.Box,
	p domain.InitialSyncPayload,
	epoch, brokSeq int64,
	sortedHosts []domain.HostStatus,
	hostHot [][]any,
	sortedSvcs []domain.ServiceStatus,
	svcHot [][]any,
) error {
	if err := syncSchedulerStatePreparedTx(ctx, tx, p.SchedulerName, epoch, brokSeq, sortedHosts, hostHot, sortedSvcs, svcHot); err != nil {
		return err
	}
	for _, d := range p.Downtimes {
		if err := upsertDowntimeExec(ctx, tx.Exec, box, d); err != nil {
			return err
		}
	}
	for _, a := range p.Acknowledgements {
		if err := upsertAcknowledgementExec(ctx, tx.Exec, box, a); err != nil {
			return err
		}
	}
	for _, c := range p.Comments {
		if err := upsertCommentExec(ctx, tx.Exec, box, c); err != nil {
			return err
		}
	}
	for _, cd := range p.ContactDowntimes {
		if err := upsertContactDowntimeExec(ctx, tx.Exec, box, cd); err != nil {
			return err
		}
	}
	for _, o := range p.Overrides {
		if err := upsertRuntimeOverrideExec(ctx, tx.Exec, o); err != nil {
			return err
		}
	}
	return nil
}

// ApplyBroksBatch persists a batch of broks atomically in a single PostgreSQL transaction,
// coalescing redundant host/service status updates while preserving causal ordering and
// idempotent ON CONFLICT DO NOTHING inserts for append-only tables.
func (s *Store) ApplyBroksBatch(ctx context.Context, broks []domain.Brok) error {
	if len(broks) == 0 {
		return nil
	}
	return s.applyBroksBatchTx(ctx, "", 0, "", 0, broks, 0, false)
}

// ApplyBroksBatchWithCursor atomically applies a batch of broks and advances the
// per-scheduler brok_cursors watermark inside ONE PostgreSQL transaction, guarded
// against stale scheduler epochs and regressed sequence numbers (store.ErrStaleEpoch).
func (s *Store) ApplyBroksBatchWithCursor(ctx context.Context, schedulerName string, epoch int64, broks []domain.Brok, lastSeq int64) error {
	return s.ApplyBroksBatchFenced(ctx, schedulerName, epoch, "", 0, broks, lastSeq)
}

// ApplyBroksBatchFenced atomically verifies the active ingest HA lease (if ingestLeaseKey != ""),
// validates monotonic scheduler_epoch and lastSeq against brok_cursors, applies all broks
// (using narrow hot-table upserts for BrokHostStatus/BrokServiceStatus ticks), and advances
// brok_cursors inside a single PostgreSQL transaction.
func (s *Store) ApplyBroksBatchFenced(ctx context.Context, schedulerName string, schedEpoch int64, ingestLeaseKey string, ingestLeaseEpoch int64, broks []domain.Brok, lastSeq int64) error {
	return s.applyBroksBatchTx(ctx, schedulerName, schedEpoch, ingestLeaseKey, ingestLeaseEpoch, broks, lastSeq, schedulerName != "")
}

type fencedHost struct {
	status domain.HostStatus
	seq    int64
	pre    *preEncodedLongOutput
}

type fencedService struct {
	status domain.ServiceStatus
	seq    int64
	pre    *preEncodedLongOutput
}

func brokPreEncoded(b domain.Brok) *preEncodedLongOutput {
	if b.LongOutputMode == "" {
		return nil
	}
	return &preEncodedLongOutput{
		mode:   b.LongOutputMode,
		dictID: b.LongOutputDictID,
		sha256: b.LongOutputSHA256,
		blob:   b.LongOutputBlob,
	}
}

type idempPerfPoint struct {
	point   domain.PerfdataPoint
	source  *string
	epoch   int64
	seq     int64
	itemIdx int
}

func verifyLeaseForShareTx(ctx context.Context, tx pgx.Tx, leaseKey string, expectedEpoch int64) error {
	if expectedEpoch <= 0 {
		return store.ErrLeaseNotHeld
	}
	var (
		actualEpoch int64
		unexpired   bool
	)
	err := tx.QueryRow(ctx, `
		SELECT epoch, expires_at > NOW()
		FROM ha_leases
		WHERE lease_key = $1
		FOR SHARE
	`, leaseKey).Scan(&actualEpoch, &unexpired)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrLeaseNotHeld
		}
		return err
	}
	if !unexpired || actualEpoch != expectedEpoch {
		return store.ErrLeaseNotHeld
	}
	return nil
}

type preparedBatchSegment struct {
	initSync    *domain.InitialSyncPayload
	initSeq     int64
	initHosts   []domain.HostStatus
	initHostHot [][]any
	initSvcs    []domain.ServiceStatus
	initSvcHot  [][]any
	hosts       []domain.HostStatus
	hostHot     [][]any
	svcs        []domain.ServiceStatus
	svcHot      [][]any
	perfRows    []idempPerfPoint
	other       []domain.Brok
}

type brokBatchState struct {
	store          *Store
	schedulerName  string
	epoch          int64
	hosts          map[string]fencedHost
	svcs           map[domain.ServiceKey]fencedService
	perfRows       []idempPerfPoint
	other          []domain.Brok
	segments       []preparedBatchSegment
	sidecarDictIDs map[int32]struct{}
}

func (st *brokBatchState) recordSidecarDictID(id int32) {
	if id <= 0 {
		return
	}
	if st.sidecarDictIDs == nil {
		st.sidecarDictIDs = make(map[int32]struct{})
	}
	st.sidecarDictIDs[id] = struct{}{}
}

func (st *brokBatchState) allUsedDictIDs() []int32 {
	var ids []int32
	for i := range st.segments {
		seg := &st.segments[i]
		ids = append(ids, collectHotDictIDs(seg.hostHot, seg.svcHot)...)
		ids = append(ids, collectHotDictIDs(seg.initHostHot, seg.initSvcHot)...)
	}
	return ids
}

func (st *brokBatchState) allPerfPoints() []domain.PerfdataPoint {
	var pts []domain.PerfdataPoint
	for i := range st.segments {
		for _, r := range st.segments[i].perfRows {
			pts = append(pts, r.point)
		}
	}
	return pts
}

func (st *brokBatchState) sealSegment(ctx context.Context) error {
	if len(st.hosts) == 0 && len(st.svcs) == 0 && len(st.perfRows) == 0 && len(st.other) == 0 {
		return nil
	}
	var seg preparedBatchSegment
	if len(st.hosts) > 0 {
		hNames := make([]string, 0, len(st.hosts))
		for name := range st.hosts {
			hNames = append(hNames, name)
		}
		sort.Strings(hNames)
		seg.hosts = make([]domain.HostStatus, len(hNames))
		seg.hostHot = make([][]any, len(hNames))
		for i, name := range hNames {
			fh := st.hosts[name]
			seg.hosts[i] = fh.status
			args, err := hostHotArgs(ctx, st.store, fh.status, st.epoch, fh.seq, fh.pre)
			if err != nil {
				return err
			}
			seg.hostHot[i] = args
		}
		clear(st.hosts)
	}
	if len(st.svcs) > 0 {
		sKeys := make([]domain.ServiceKey, 0, len(st.svcs))
		for k := range st.svcs {
			sKeys = append(sKeys, k)
		}
		sort.Slice(sKeys, func(i, j int) bool {
			if sKeys[i].HostName != sKeys[j].HostName {
				return sKeys[i].HostName < sKeys[j].HostName
			}
			return sKeys[i].Description < sKeys[j].Description
		})
		seg.svcs = make([]domain.ServiceStatus, len(sKeys))
		seg.svcHot = make([][]any, len(sKeys))
		for i, k := range sKeys {
			fs := st.svcs[k]
			seg.svcs[i] = fs.status
			args, err := serviceHotArgs(ctx, st.store, fs.status, st.epoch, fs.seq, fs.pre)
			if err != nil {
				return err
			}
			seg.svcHot[i] = args
		}
		clear(st.svcs)
	}
	if len(st.perfRows) > 0 {
		seg.perfRows = st.perfRows
		st.perfRows = nil
	}
	if len(st.other) > 0 {
		seg.other = st.other
		st.other = nil
	}
	st.segments = append(st.segments, seg)
	return nil
}

func (st *brokBatchState) processBrok(ctx context.Context, b domain.Brok) error {
	src := b.Source
	if src == "" {
		src = st.schedulerName
	}
	seq := int64(b.Seq)

	switch b.Type {
	case domain.BrokInitialSync:
		if err := st.sealSegment(ctx); err != nil {
			return err
		}
		var p domain.InitialSyncPayload
		if err := json.Unmarshal(b.Payload, &p); err != nil {
			return err
		}
		if p.SchedulerName == "" {
			p.SchedulerName = st.schedulerName
		}
		for _, sc := range p.HostLongSidecars {
			if sc.Mode == domain.BrokLongOutputZstd {
				st.recordSidecarDictID(sc.DictID)
			}
		}
		for _, sc := range p.ServiceLongSidecars {
			if sc.Mode == domain.BrokLongOutputZstd {
				st.recordSidecarDictID(sc.DictID)
			}
		}
		sh, hh, ss, shh, err := preEncodeSyncState(ctx, st.store, p.SchedulerName, st.epoch, seq, p.Hosts, p.HostLongSidecars, p.Services, p.ServiceLongSidecars)
		if err != nil {
			return err
		}
		st.segments = append(st.segments, preparedBatchSegment{
			initSync:    &p,
			initSeq:     seq,
			initHosts:   sh,
			initHostHot: hh,
			initSvcs:    ss,
			initSvcHot:  shh,
		})
		return nil
	case domain.BrokHostStatus:
		return st.recordHostBrokCtx(ctx, b, seq)
	case domain.BrokServiceStatus:
		return st.recordServiceBrokCtx(ctx, b, seq)
	case domain.BrokPerfdata:
		return st.recordPerfdataBrok(b, src, seq)
	default:
		st.other = append(st.other, b)
		return nil
	}
}

func preSHAOf(longOut string, pre *preEncodedLongOutput) string {
	if pre != nil {
		return pre.sha256
	}
	if longOut != "" {
		return outputcodec.SHA256Hex(longOut)
	}
	return ""
}

func (st *brokBatchState) recordHostBrok(b domain.Brok, seq int64) error {
	return st.recordHostBrokCtx(context.Background(), b, seq)
}

func (st *brokBatchState) recordHostBrokCtx(ctx context.Context, b domain.Brok, seq int64) error {
	var h domain.HostStatus
	if err := json.Unmarshal(b.Payload, &h); err != nil {
		return err
	}
	pre := brokPreEncoded(b)
	if pre != nil && pre.mode == domain.BrokLongOutputZstd {
		st.recordSidecarDictID(pre.dictID)
	}
	if prev, exists := st.hosts[h.Name]; !exists || seq >= prev.seq {
		if exists {
			if pre != nil && pre.mode == domain.BrokLongOutputUnchanged {
				if pre.sha256 == "" {
					return fmt.Errorf("%w: unchanged long_output missing sha256", store.ErrValidation)
				}
				prevSHA := preSHAOf(prev.status.LongOutput, prev.pre)
				if prevSHA != pre.sha256 {
					// Never mask an intra-batch hash mismatch (e.g. zstd(H1) -> unchanged(H2)
					// or clear -> unchanged(H1)) by dropping the earlier update.
					return fmt.Errorf("%w: host %s", store.ErrLongOutputDesync, h.Name)
				}
				if prev.pre == nil && prev.status.LongOutput != "" {
					h.LongOutput = prev.status.LongOutput
					pre = nil
				} else if prev.pre != nil && prev.pre.mode == domain.BrokLongOutputZstd && len(prev.pre.blob) > 0 {
					pre = prev.pre
				}
			} else if prev.pre != nil && prev.pre.mode == domain.BrokLongOutputUnchanged {
				// Seal the current segment so the prior Unchanged hash assertion is verified
				// against the database before this non-unchanged update overwrites it.
				if err := st.sealSegment(ctx); err != nil {
					return err
				}
			}
		}
		st.hosts[h.Name] = fencedHost{status: h, seq: seq, pre: pre}
	}
	return nil
}

func (st *brokBatchState) recordServiceBrok(b domain.Brok, seq int64) error {
	return st.recordServiceBrokCtx(context.Background(), b, seq)
}

func (st *brokBatchState) recordServiceBrokCtx(ctx context.Context, b domain.Brok, seq int64) error {
	var svc domain.ServiceStatus
	if err := json.Unmarshal(b.Payload, &svc); err != nil {
		return err
	}
	pre := brokPreEncoded(b)
	if pre != nil && pre.mode == domain.BrokLongOutputZstd {
		st.recordSidecarDictID(pre.dictID)
	}
	k := svc.Key()
	if prev, exists := st.svcs[k]; !exists || seq >= prev.seq {
		if exists {
			if pre != nil && pre.mode == domain.BrokLongOutputUnchanged {
				if pre.sha256 == "" {
					return fmt.Errorf("%w: unchanged long_output missing sha256", store.ErrValidation)
				}
				prevSHA := preSHAOf(prev.status.LongOutput, prev.pre)
				if prevSHA != pre.sha256 {
					return fmt.Errorf("%w: service %s/%s", store.ErrLongOutputDesync, k.HostName, k.Description)
				}
				if prev.pre == nil && prev.status.LongOutput != "" {
					svc.LongOutput = prev.status.LongOutput
					pre = nil
				} else if prev.pre != nil && prev.pre.mode == domain.BrokLongOutputZstd && len(prev.pre.blob) > 0 {
					pre = prev.pre
				}
			} else if prev.pre != nil && prev.pre.mode == domain.BrokLongOutputUnchanged {
				if err := st.sealSegment(ctx); err != nil {
					return err
				}
			}
		}
		st.svcs[k] = fencedService{status: svc, seq: seq, pre: pre}
	}
	return nil
}

func (st *brokBatchState) recordPerfdataBrok(b domain.Brok, src string, seq int64) error {
	var p domain.PerfdataBatchPayload
	if err := json.Unmarshal(b.Payload, &p); err != nil {
		return err
	}
	var srcPtr *string
	if src != "" && seq > 0 {
		v := src
		srcPtr = &v
	}
	for idx, pt := range p.Points {
		if pt.Time.IsZero() && !b.Timestamp.IsZero() {
			pt.Time = b.Timestamp
		}
		if err := store.ValidatePerfdataPoint(pt); err != nil {
			return err
		}
		st.perfRows = append(st.perfRows, idempPerfPoint{
			point:   pt,
			source:  srcPtr,
			epoch:   st.epoch,
			seq:     seq,
			itemIdx: idx,
		})
	}
	return nil
}

func lockBrokCursorTx(ctx context.Context, tx pgx.Tx, schedulerName string, epoch, lastSeq int64) (hasCursor bool, existingEpoch, existingLastSeq int64, err error) {
	err = tx.QueryRow(ctx, "SELECT scheduler_epoch, last_seq FROM brok_cursors WHERE scheduler_name = $1 FOR UPDATE", schedulerName).Scan(&existingEpoch, &existingLastSeq)
	if err == nil {
		if existingEpoch > epoch {
			return true, existingEpoch, existingLastSeq, store.ErrStaleEpoch
		}
		if existingEpoch == epoch && lastSeq < existingLastSeq {
			return true, existingEpoch, existingLastSeq, store.ErrStaleEpoch
		}
		return true, existingEpoch, existingLastSeq, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, 0, 0, err
	}
	return false, 0, 0, nil
}

func advanceBrokCursorTx(ctx context.Context, tx pgx.Tx, schedulerName string, epoch, lastSeq int64) error {
	tag, err := tx.Exec(ctx, `
		INSERT INTO brok_cursors (scheduler_name, scheduler_epoch, last_seq, updated_at)
		VALUES ($1, $2, $3, NOW())
		ON CONFLICT (scheduler_name) DO UPDATE SET
			scheduler_epoch = EXCLUDED.scheduler_epoch,
			last_seq = CASE
				WHEN EXCLUDED.scheduler_epoch > brok_cursors.scheduler_epoch THEN EXCLUDED.last_seq
				ELSE GREATEST(brok_cursors.last_seq, EXCLUDED.last_seq)
			END,
			updated_at = NOW()
		WHERE EXCLUDED.scheduler_epoch >= brok_cursors.scheduler_epoch
	`, schedulerName, epoch, lastSeq)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrStaleEpoch
	}
	return nil
}

func flushBrokHostsPreparedTx(ctx context.Context, tx pgx.Tx, hosts []domain.HostStatus, hotArgs [][]any) error {
	if len(hosts) == 0 {
		return nil
	}
	const batchChunk = 500
	for start := 0; start < len(hosts); start += batchChunk {
		end := min(start+batchChunk, len(hosts))
		batch := &pgx.Batch{}
		for i := start; i < end; i++ {
			batch.Queue(hostHotUpsertReturningSQL, hotArgs[i]...)
		}
		br := tx.SendBatch(ctx, batch)
		var newMetaIdx []int
		for i := start; i < end; i++ {
			var inserted, desync bool
			if execErr := br.QueryRow().Scan(&inserted, &desync); execErr != nil {
				if errors.Is(execErr, pgx.ErrNoRows) {
					continue
				}
				_ = br.Close()
				return execErr
			}
			if desync {
				_ = br.Close()
				return fmt.Errorf("%w: host %s", store.ErrLongOutputDesync, hosts[i].Name)
			}
			if inserted {
				newMetaIdx = append(newMetaIdx, i)
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
		if len(newMetaIdx) == 0 {
			continue
		}
		metaBatch := &pgx.Batch{}
		for _, i := range newMetaIdx {
			metaBatch.Queue(hostMetadataUpsertSQL, hostMetadataArgs(hosts[i])...)
		}
		mbr := tx.SendBatch(ctx, metaBatch)
		for range newMetaIdx {
			if _, execErr := mbr.Exec(); execErr != nil {
				_ = mbr.Close()
				return execErr
			}
		}
		if err := mbr.Close(); err != nil {
			return err
		}
	}
	return nil
}

func flushBrokServicesPreparedTx(ctx context.Context, tx pgx.Tx, svcs []domain.ServiceStatus, hotArgs [][]any) error {
	if len(svcs) == 0 {
		return nil
	}
	const batchChunk = 500
	for start := 0; start < len(svcs); start += batchChunk {
		end := min(start+batchChunk, len(svcs))
		batch := &pgx.Batch{}
		for i := start; i < end; i++ {
			batch.Queue(serviceHotUpsertReturningSQL, hotArgs[i]...)
		}
		br := tx.SendBatch(ctx, batch)
		var newMetaIdx []int
		for i := start; i < end; i++ {
			var inserted, desync bool
			if execErr := br.QueryRow().Scan(&inserted, &desync); execErr != nil {
				if errors.Is(execErr, pgx.ErrNoRows) {
					continue
				}
				_ = br.Close()
				return execErr
			}
			if desync {
				_ = br.Close()
				return fmt.Errorf("%w: service %s/%s", store.ErrLongOutputDesync, svcs[i].HostName, svcs[i].Description)
			}
			if inserted {
				newMetaIdx = append(newMetaIdx, i)
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
		if len(newMetaIdx) == 0 {
			continue
		}
		metaBatch := &pgx.Batch{}
		for _, i := range newMetaIdx {
			metaBatch.Queue(serviceMetadataUpsertSQL, serviceMetadataArgs(svcs[i])...)
		}
		mbr := tx.SendBatch(ctx, metaBatch)
		for range newMetaIdx {
			if _, execErr := mbr.Exec(); execErr != nil {
				_ = mbr.Close()
				return execErr
			}
		}
		if err := mbr.Close(); err != nil {
			return err
		}
	}
	return nil
}

func applyOtherBroksTx(ctx context.Context, tx pgx.Tx, codecStore *Store, schedulerName string, epoch int64, other []domain.Brok) error {
	const batchChunk = 500
	var (
		histNotifBatch *pgx.Batch
		queued         int
	)
	flushHistNotif := func() error {
		if queued == 0 {
			return nil
		}
		br := tx.SendBatch(ctx, histNotifBatch)
		for range queued {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return err
			}
		}
		histNotifBatch = nil
		queued = 0
		return br.Close()
	}

	var histBox *cryptobox.Box
	if codecStore.encryptOutputs {
		histBox = codecStore.crypto
	}

	for _, b := range other {
		src := b.Source
		if src == "" {
			src = schedulerName
		}
		seq := int64(b.Seq)
		var idempSrc *string
		if src != "" && seq > 0 {
			s := src
			idempSrc = &s
		}

		switch b.Type {
		case domain.BrokStateHistory:
			var e domain.StateHistoryEntry
			if err := json.Unmarshal(b.Payload, &e); err != nil {
				return err
			}
			sql, args, err := stateHistoryInsertSQLAndArgs(histBox, e, idempSrc, epoch, seq, 0)
			if err != nil {
				return err
			}
			if histNotifBatch == nil {
				histNotifBatch = &pgx.Batch{}
			}
			histNotifBatch.Queue(sql, args...)
			queued++
			if queued >= batchChunk {
				if err := flushHistNotif(); err != nil {
					return err
				}
			}
			continue
		case domain.BrokNotification:
			var n store.NotificationLogEntry
			if err := json.Unmarshal(b.Payload, &n); err != nil {
				return err
			}
			sql, args := notificationInsertSQLAndArgs(n, idempSrc, epoch, seq, 0)
			if histNotifBatch == nil {
				histNotifBatch = &pgx.Batch{}
			}
			histNotifBatch.Queue(sql, args...)
			queued++
			if queued >= batchChunk {
				if err := flushHistNotif(); err != nil {
					return err
				}
			}
			continue
		default:
		}

		target := &txBrokTarget{
			store:      codecStore,
			tx:         tx,
			epoch:      epoch,
			brokSource: src,
			brokSeq:    seq,
			brokTime:   b.Timestamp,
		}
		if err := store.ApplyBrokTo(ctx, target, b); err != nil {
			return err
		}
	}
	return flushHistNotif()
}

func (s *Store) buildBatchState(ctx context.Context, schedulerName string, epoch int64, broks []domain.Brok) (*brokBatchState, error) {
	st := &brokBatchState{
		store:         s,
		schedulerName: schedulerName,
		epoch:         epoch,
		hosts:         make(map[string]fencedHost),
		svcs:          make(map[domain.ServiceKey]fencedService),
	}
	for _, b := range broks {
		if err := st.processBrok(ctx, b); err != nil {
			return nil, err
		}
	}
	if err := st.sealSegment(ctx); err != nil {
		return nil, err
	}
	return st, nil
}

func hasBroksAtOrBelowSeq(broks []domain.Brok, schedulerName string, existingLastSeq int64) bool {
	if existingLastSeq <= 0 {
		return false
	}
	for _, b := range broks {
		if b.Seq > 0 && int64(b.Seq) <= existingLastSeq && (b.Source == "" || b.Source == schedulerName) {
			return true
		}
	}
	return false
}

func filterBroksAfterSeq(broks []domain.Brok, schedulerName string, existingLastSeq int64) []domain.Brok {
	out := make([]domain.Brok, 0, len(broks))
	for _, b := range broks {
		if b.Seq > 0 && int64(b.Seq) <= existingLastSeq && (b.Source == "" || b.Source == schedulerName) {
			continue
		}
		out = append(out, b)
	}
	return out
}

func (s *Store) applyBroksBatchTx(ctx context.Context, schedulerName string, epoch int64, ingestLeaseKey string, ingestLeaseEpoch int64, broks []domain.Brok, lastSeq int64, updateCursor bool) error {
	for attempt := range 2 {
		// Pre-decode, validate, sample, and Zstd-encode all broks BEFORE opening the PostgreSQL
		// transaction so ha_leases FOR SHARE and brok_cursors FOR UPDATE are never held during CPU work.
		st, err := s.buildBatchState(ctx, schedulerName, epoch, broks)
		if err != nil {
			return err
		}
		allPerf := st.allPerfPoints()
		if len(allPerf) > 0 {
			if err := s.ensurePerfdataPartitionsForPoints(ctx, allPerf); err != nil {
				return err
			}
		}

		activeState := st
		st = nil

		var rawFK error
		txErr := s.inTx(ctx, func(tx pgx.Tx) error {
			if ingestLeaseKey != "" {
				if err := verifyLeaseForShareTx(ctx, tx, ingestLeaseKey, ingestLeaseEpoch); err != nil {
					return err
				}
			}
			if updateCursor {
				hasCursor, existingEpoch, existingLastSeq, err := lockBrokCursorTx(ctx, tx, schedulerName, epoch, lastSeq)
				if err != nil {
					return err
				}
				// Under brok_cursors FOR UPDATE at the same epoch, skip any already-committed
				// broks (b.Seq <= existingLastSeq) so perfdata can be bulk-loaded directly via tx.CopyFrom.
				if hasCursor && existingEpoch == epoch && hasBroksAtOrBelowSeq(broks, schedulerName, existingLastSeq) {
					remaining := filterBroksAfterSeq(broks, schedulerName, existingLastSeq)
					if len(remaining) == 0 {
						activeState = nil
						return advanceBrokCursorTx(ctx, tx, schedulerName, epoch, lastSeq)
					}
					activeState = nil
					rebuilt, err := s.buildBatchState(ctx, schedulerName, epoch, remaining)
					if err != nil {
						return err
					}
					activeState = rebuilt
				}
			}

			for i := range activeState.segments {
				seg := &activeState.segments[i]
				if seg.initSync != nil {
					if err := applyInitialSyncPreparedTx(ctx, tx, s.crypto, *seg.initSync, epoch, seg.initSeq, seg.initHosts, seg.initHostHot, seg.initSvcs, seg.initSvcHot); err != nil {
						if isLongOutputDictFKViolation(err) {
							rawFK = err
						}
						return err
					}
					continue
				}
				if err := flushBrokHostsPreparedTx(ctx, tx, seg.hosts, seg.hostHot); err != nil {
					if isLongOutputDictFKViolation(err) {
						rawFK = err
					}
					return err
				}
				if err := flushBrokServicesPreparedTx(ctx, tx, seg.svcs, seg.svcHot); err != nil {
					if isLongOutputDictFKViolation(err) {
						rawFK = err
					}
					return err
				}
				if len(seg.perfRows) > 0 {
					if updateCursor {
						if err := insertCursorFencedPerfdataTx(ctx, tx, seg.perfRows); err != nil {
							return err
						}
					} else {
						if err := insertIdempPerfdataNoCursorTx(ctx, tx, seg.perfRows); err != nil {
							return err
						}
					}
				}
				if err := applyOtherBroksTx(ctx, tx, s, schedulerName, epoch, seg.other); err != nil {
					return err
				}
			}
			if updateCursor {
				if err := advanceBrokCursorTx(ctx, tx, schedulerName, epoch, lastSeq); err != nil {
					return err
				}
			}
			return nil
		})

		if txErr != nil {
			if rawFK != nil && activeState != nil {
				missing, evictErr := s.evictMissingDicts(ctx, activeState.allUsedDictIDs())
				if evictErr != nil {
					return mapPGError(evictErr)
				}
				for _, id := range missing {
					if _, fromSidecar := activeState.sidecarDictIDs[id]; fromSidecar {
						return fmt.Errorf("%w: dictionary %d pruned", store.ErrLongOutputDesync, id)
					}
				}
				if attempt == 0 {
					continue
				}
				return fmt.Errorf("%w: %w", store.ErrLongOutputDesync, rawFK)
			}
			if isPartitionMissingError(txErr) && attempt == 0 && len(allPerf) > 0 {
				s.forgetPartitionDays(collectPerfdataUTCDays(allPerf))
				continue
			}
			return txErr
		}
		return nil
	}
	return store.ErrLongOutputDesync
}

type intraBatchPerfKey struct {
	timeUnixNano int64
	source       string
	epoch        int64
	seq          int64
	itemIdx      int
}

// insertCursorFencedPerfdataTx deduplicates any repeated idempotency keys within the same
// batch in Go and bulk-inserts all perfdata directly into perfdata_points via tx.CopyFrom
// (enabled by brok_cursors FOR UPDATE filtering out replayed sequences).
func insertCursorFencedPerfdataTx(ctx context.Context, tx pgx.Tx, rows []idempPerfPoint) error {
	if len(rows) == 0 {
		return nil
	}
	seen := make(map[intraBatchPerfKey]struct{}, len(rows))
	pts := make([]domain.PerfdataPoint, 0, len(rows))
	for _, r := range rows {
		if r.source != nil {
			k := intraBatchPerfKey{
				timeUnixNano: r.point.Time.UTC().UnixNano(),
				source:       *r.source,
				epoch:        r.epoch,
				seq:          r.seq,
				itemIdx:      r.itemIdx,
			}
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
		}
		pts = append(pts, r.point)
	}
	if err := store.ValidatePerfdataPoints(pts); err != nil {
		return err
	}
	return insertPerfdataCopyTx(ctx, tx, pts)
}

type idempPerfCopySource struct {
	rows []idempPerfPoint
	idx  int
	buf  [14]any
}

func (c *idempPerfCopySource) Next() bool {
	c.idx++
	return c.idx < len(c.rows)
}

func (c *idempPerfCopySource) Values() ([]any, error) {
	r := c.rows[c.idx]
	pg := textenc.SanitizeUTF8
	c.buf[0] = r.point.Time.UTC()
	c.buf[1] = pg(r.point.HostName)
	c.buf[2] = pg(r.point.ServiceDesc)
	c.buf[3] = pg(r.point.Metric)
	c.buf[4] = r.point.Value
	c.buf[5] = pg(r.point.UOM)
	c.buf[6] = r.point.Warn
	c.buf[7] = r.point.Crit
	c.buf[8] = r.point.Min
	c.buf[9] = r.point.Max
	if r.source != nil {
		c.buf[10] = pg(*r.source)
		c.buf[11] = r.epoch
		c.buf[12] = r.seq
		c.buf[13] = r.itemIdx
	} else {
		c.buf[10] = nil
		c.buf[11] = nil
		c.buf[12] = nil
		c.buf[13] = nil
	}
	return c.buf[:], nil
}

func (c *idempPerfCopySource) Err() error { return nil }

// insertIdempPerfdataNoCursorTx handles cursorless ApplyBroksBatch (e.g. import-legacy-data)
// without requiring the dropped 5-column idx_perfdata_points_brok_idemp B-tree.
func insertIdempPerfdataNoCursorTx(ctx context.Context, tx pgx.Tx, rows []idempPerfPoint) error {
	if len(rows) == 0 {
		return nil
	}
	var hasIdemp bool
	rawPts := make([]domain.PerfdataPoint, len(rows))
	for i, r := range rows {
		if r.source != nil {
			hasIdemp = true
		}
		rawPts[i] = r.point
	}
	if err := store.ValidatePerfdataPoints(rawPts); err != nil {
		return err
	}
	if !hasIdemp {
		return insertPerfdataTx(ctx, tx, rawPts)
	}

	// Deduplicate within the batch first.
	seen := make(map[intraBatchPerfKey]struct{}, len(rows))
	deduped := make([]idempPerfPoint, 0, len(rows))
	for _, r := range rows {
		if r.source != nil {
			k := intraBatchPerfKey{
				timeUnixNano: r.point.Time.UTC().UnixNano(),
				source:       *r.source,
				epoch:        r.epoch,
				seq:          r.seq,
				itemIdx:      r.itemIdx,
			}
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
		}
		deduped = append(deduped, r)
	}

	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE IF NOT EXISTS tmp_perfdata_idemp (LIKE perfdata_points) ON COMMIT DROP`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `TRUNCATE tmp_perfdata_idemp`); err != nil {
		return err
	}
	src := &idempPerfCopySource{rows: deduped, idx: -1}
	if _, err := tx.CopyFrom(
		ctx,
		pgx.Identifier{"tmp_perfdata_idemp"},
		[]string{
			"time", "host_name", "service_desc", "metric", "value", "uom", "warn", "crit", "min_val", "max_val",
			"brok_source", "scheduler_epoch", "brok_seq", "brok_item_idx",
		},
		src,
	); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO perfdata_points (
			time, host_name, service_desc, metric, value, uom, warn, crit, min_val, max_val,
			brok_source, scheduler_epoch, brok_seq, brok_item_idx
		)
		SELECT
			t.time, t.host_name, t.service_desc, t.metric, t.value, t.uom, t.warn, t.crit, t.min_val, t.max_val,
			t.brok_source, t.scheduler_epoch, t.brok_seq, t.brok_item_idx
		FROM tmp_perfdata_idemp t
		WHERE t.brok_source IS NULL
		   OR NOT EXISTS (
		       SELECT 1 FROM perfdata_points p
		       WHERE p.host_name = t.host_name
		         AND p.service_desc = t.service_desc
		         AND p.metric = t.metric
		         AND p.time = t.time
		         AND p.brok_source = t.brok_source
		         AND p.scheduler_epoch = t.scheduler_epoch
		         AND p.brok_seq = t.brok_seq
		         AND p.brok_item_idx = t.brok_item_idx
		   )
	`); err != nil {
		return err
	}

	return upsertMetricCatalogTx(ctx, tx, rawPts, time.Now().UTC())
}

// txBrokTarget implements store.BrokTarget and store.InitialSyncApplier scoped to an active pgx.Tx.
type txBrokTarget struct {
	store      *Store
	tx         pgx.Tx
	epoch      int64
	brokSource string
	brokSeq    int64
	brokTime   time.Time
}

func (t *txBrokTarget) idempSource() *string {
	if t.brokSource != "" && t.brokSeq > 0 {
		s := t.brokSource
		return &s
	}
	return nil
}

func (t *txBrokTarget) ApplyInitialSync(ctx context.Context, p domain.InitialSyncPayload) error {
	sh, hh, ss, shh, err := preEncodeSyncState(ctx, t.store, p.SchedulerName, t.epoch, t.brokSeq, p.Hosts, p.HostLongSidecars, p.Services, p.ServiceLongSidecars)
	if err != nil {
		return err
	}
	return applyInitialSyncPreparedTx(ctx, t.tx, t.store.crypto, p, t.epoch, t.brokSeq, sh, hh, ss, shh)
}

func (t *txBrokTarget) UpsertHostStatus(ctx context.Context, h domain.HostStatus) error {
	args, err := hostHotArgs(ctx, t.store, h, t.epoch, t.brokSeq, nil)
	if err != nil {
		return err
	}
	var inserted, desync bool
	err = t.tx.QueryRow(ctx, hostHotUpsertReturningSQL, args...).Scan(&inserted, &desync)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if desync {
		return fmt.Errorf("%w: host %s", store.ErrLongOutputDesync, h.Name)
	}
	if inserted {
		if _, err := t.tx.Exec(ctx, hostMetadataUpsertSQL, hostMetadataArgs(h)...); err != nil {
			return err
		}
	}
	return nil
}

func (t *txBrokTarget) UpsertServiceStatus(ctx context.Context, svc domain.ServiceStatus) error {
	args, err := serviceHotArgs(ctx, t.store, svc, t.epoch, t.brokSeq, nil)
	if err != nil {
		return err
	}
	var inserted, desync bool
	err = t.tx.QueryRow(ctx, serviceHotUpsertReturningSQL, args...).Scan(&inserted, &desync)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if desync {
		return fmt.Errorf("%w: service %s/%s", store.ErrLongOutputDesync, svc.HostName, svc.Description)
	}
	if inserted {
		if _, err := t.tx.Exec(ctx, serviceMetadataUpsertSQL, serviceMetadataArgs(svc)...); err != nil {
			return err
		}
	}
	return nil
}

func (t *txBrokTarget) SyncSchedulerState(ctx context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	sh, hh, ss, shh, err := preEncodeSyncState(ctx, t.store, schedulerName, t.epoch, t.brokSeq, hosts, nil, services, nil)
	if err != nil {
		return err
	}
	return syncSchedulerStatePreparedTx(ctx, t.tx, schedulerName, t.epoch, t.brokSeq, sh, hh, ss, shh)
}

func (t *txBrokTarget) AppendStateHistory(ctx context.Context, entry domain.StateHistoryEntry) error {
	var box *cryptobox.Box
	if t.store.encryptOutputs {
		box = t.store.crypto
	}
	return appendStateHistoryExec(ctx, t.tx.Exec, box, entry, t.idempSource(), t.epoch, t.brokSeq, 0)
}

func (t *txBrokTarget) InsertPerfdata(ctx context.Context, points []domain.PerfdataPoint) error {
	if len(points) == 0 {
		return nil
	}
	src := t.idempSource()
	if src == nil {
		return insertPerfdataTx(ctx, t.tx, points)
	}
	rows := make([]idempPerfPoint, len(points))
	for i, pt := range points {
		if pt.Time.IsZero() && !t.brokTime.IsZero() {
			pt.Time = t.brokTime
		}
		if err := store.ValidatePerfdataPoint(pt); err != nil {
			return err
		}
		rows[i] = idempPerfPoint{
			point:   pt,
			source:  src,
			epoch:   t.epoch,
			seq:     t.brokSeq,
			itemIdx: i,
		}
	}
	return insertIdempPerfdataNoCursorTx(ctx, t.tx, rows)
}

func (t *txBrokTarget) UpsertDowntime(ctx context.Context, d domain.Downtime) error {
	return upsertDowntimeExec(ctx, t.tx.Exec, t.store.crypto, d)
}

func (t *txBrokTarget) UpsertAcknowledgement(ctx context.Context, a domain.Acknowledgement) error {
	return upsertAcknowledgementExec(ctx, t.tx.Exec, t.store.crypto, a)
}

func (t *txBrokTarget) UpsertComment(ctx context.Context, c domain.Comment) error {
	return upsertCommentExec(ctx, t.tx.Exec, t.store.crypto, c)
}

func (t *txBrokTarget) DeleteComment(ctx context.Context, id string) error {
	_, err := t.tx.Exec(ctx, "DELETE FROM comments WHERE id = $1", id)
	return err
}

func (t *txBrokTarget) AppendNotification(ctx context.Context, entry store.NotificationLogEntry) error {
	return appendNotificationExec(ctx, t.tx.Exec, entry, t.idempSource(), t.epoch, t.brokSeq, 0)
}

func (t *txBrokTarget) UpsertDaemon(ctx context.Context, d domain.DaemonInfo) error {
	return upsertDaemonExec(ctx, t.tx.Exec, d)
}

func (t *txBrokTarget) SaveConfigSnapshot(ctx context.Context, snap domain.ConfigSnapshot) error {
	return saveConfigSnapshotExec(ctx, t.tx.Exec, t.store.crypto, snap)
}

func (t *txBrokTarget) UpsertContactDowntime(ctx context.Context, d domain.ContactDowntime) error {
	return upsertContactDowntimeExec(ctx, t.tx.Exec, t.store.crypto, d)
}

func (t *txBrokTarget) UpsertRuntimeOverride(ctx context.Context, o domain.RuntimeOverride) error {
	return upsertRuntimeOverrideExec(ctx, t.tx.Exec, o)
}
