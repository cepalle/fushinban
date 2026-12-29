// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

const (
	hostHotUpsertReturningSQL    = hostHotUpsertSQL + "\nRETURNING (xmax = 0)"
	serviceHotUpsertReturningSQL = serviceHotUpsertSQL + "\nRETURNING (xmax = 0)"
)

// ApplyBrok decodes and persists a single domain.Brok via the shared store.ApplyBrokTo
// dispatcher. BrokInitialSync runs atomically inside a single PostgreSQL transaction,
// and broks carrying (Source, Seq > 0) automatically get epoch/seq fencing and idempotency.
func (s *Store) ApplyBrok(ctx context.Context, b domain.Brok) error {
	if b.Type == domain.BrokInitialSync {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		target := &txBrokTarget{store: s, tx: tx, epoch: 0, brokSource: b.Source, brokSeq: int64(b.Seq), brokTime: b.Timestamp}
		if err := store.ApplyBrokTo(ctx, target, b); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if (b.Source != "" && b.Seq > 0) || b.LongOutputMode != "" {
		return s.ApplyBroksBatch(ctx, []domain.Brok{b})
	}
	return store.ApplyBrokTo(ctx, s, b)
}

// ApplyInitialSync implements store.InitialSyncApplier so BrokInitialSync persists
// hosts, services, downtimes, acknowledgements, comments, and contact downtimes in one tx.
func (s *Store) ApplyInitialSync(ctx context.Context, p domain.InitialSyncPayload) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := applyInitialSyncTx(ctx, tx, s, p, 0, 0); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func applyInitialSyncTx(ctx context.Context, tx pgx.Tx, codecStore *Store, p domain.InitialSyncPayload, epoch, brokSeq int64) error {
	if err := syncSchedulerStateTx(ctx, tx, codecStore, p.SchedulerName, epoch, brokSeq, p.Hosts, p.Services); err != nil {
		return err
	}
	for _, d := range p.Downtimes {
		if err := upsertDowntimeExec(ctx, tx.Exec, d); err != nil {
			return err
		}
	}
	for _, a := range p.Acknowledgements {
		if err := upsertAcknowledgementExec(ctx, tx.Exec, a); err != nil {
			return err
		}
	}
	for _, c := range p.Comments {
		if err := upsertCommentExec(ctx, tx.Exec, c); err != nil {
			return err
		}
	}
	for _, cd := range p.ContactDowntimes {
		if err := upsertContactDowntimeExec(ctx, tx.Exec, cd); err != nil {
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

type zeroPerfSample struct {
	count  int
	source string
	epoch  int64
	seq    int64
	host   string
	svc    string
	metric string
}

type brokBatchState struct {
	store         *Store
	tx            pgx.Tx
	schedulerName string
	epoch         int64
	hosts         map[string]fencedHost
	svcs          map[domain.ServiceKey]fencedService
	perfRows      []idempPerfPoint
	other         []domain.Brok
	zeroPerf      zeroPerfSample
	fallbackNow   time.Time
}

func (st *brokBatchState) getFallbackNow() time.Time {
	if st.fallbackNow.IsZero() {
		st.fallbackNow = time.Now().UTC()
	}
	return st.fallbackNow
}

func (st *brokBatchState) flushSegment(ctx context.Context) error {
	if err := flushBrokHostsTx(ctx, st.tx, st.store, st.hosts, st.epoch); err != nil {
		return err
	}
	if err := flushBrokServicesTx(ctx, st.tx, st.store, st.svcs, st.epoch); err != nil {
		return err
	}
	clear(st.hosts)
	clear(st.svcs)

	if len(st.perfRows) > 0 {
		if err := insertIdempPerfdataTx(ctx, st.tx, st.perfRows, st.fallbackNow); err != nil {
			return err
		}
		st.perfRows = st.perfRows[:0]
	}

	if err := applyOtherBroksTx(ctx, st.tx, st.store, st.schedulerName, st.epoch, st.other); err != nil {
		return err
	}
	st.other = st.other[:0]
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
		if err := st.flushSegment(ctx); err != nil {
			return err
		}
		return applyInitialSyncBrokTx(ctx, st.tx, st.store, b, st.schedulerName, st.epoch, seq)
	case domain.BrokHostStatus:
		return st.recordHostBrok(b, seq)
	case domain.BrokServiceStatus:
		return st.recordServiceBrok(b, seq)
	case domain.BrokPerfdata:
		return st.recordPerfdataBrok(b, src, seq)
	default:
		st.other = append(st.other, b)
		return nil
	}
}

func (st *brokBatchState) recordHostBrok(b domain.Brok, seq int64) error {
	var h domain.HostStatus
	if err := json.Unmarshal(b.Payload, &h); err != nil {
		return err
	}
	pre := brokPreEncoded(b)
	if prev, exists := st.hosts[h.Name]; !exists || seq >= prev.seq {
		if exists && pre != nil && pre.mode == domain.BrokLongOutputUnchanged && pre.sha256 != "" {
			if prev.pre == nil && prev.status.LongOutput != "" && outputcodec.SHA256Hex(prev.status.LongOutput) == pre.sha256 {
				h.LongOutput = prev.status.LongOutput
				pre = nil
			} else if prev.pre != nil && prev.pre.mode == domain.BrokLongOutputZstd && len(prev.pre.blob) > 0 && prev.pre.sha256 == pre.sha256 {
				pre = prev.pre
			}
		}
		st.hosts[h.Name] = fencedHost{status: h, seq: seq, pre: pre}
	}
	return nil
}

func (st *brokBatchState) recordServiceBrok(b domain.Brok, seq int64) error {
	var svc domain.ServiceStatus
	if err := json.Unmarshal(b.Payload, &svc); err != nil {
		return err
	}
	pre := brokPreEncoded(b)
	k := svc.Key()
	if prev, exists := st.svcs[k]; !exists || seq >= prev.seq {
		if exists && pre != nil && pre.mode == domain.BrokLongOutputUnchanged && pre.sha256 != "" {
			if prev.pre == nil && prev.status.LongOutput != "" && outputcodec.SHA256Hex(prev.status.LongOutput) == pre.sha256 {
				svc.LongOutput = prev.status.LongOutput
				pre = nil
			} else if prev.pre != nil && prev.pre.mode == domain.BrokLongOutputZstd && len(prev.pre.blob) > 0 && prev.pre.sha256 == pre.sha256 {
				pre = prev.pre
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
		if pt.Time.IsZero() {
			if !b.Timestamp.IsZero() {
				pt.Time = b.Timestamp
			} else if srcPtr != nil {
				// Use deterministic epoch timestamp so idx_perfdata_points_brok_idemp
				// deduplicates replays even when both point and brok timestamps are zero.
				pt.Time = time.Unix(0, 0).UTC()
				if st.zeroPerf.count == 0 {
					st.zeroPerf.source = src
					st.zeroPerf.epoch = st.epoch
					st.zeroPerf.seq = seq
					st.zeroPerf.host = pt.HostName
					st.zeroPerf.svc = pt.ServiceDesc
					st.zeroPerf.metric = pt.Metric
				}
				st.zeroPerf.count++
			} else {
				pt.Time = st.getFallbackNow()
			}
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

func applyInitialSyncBrokTx(ctx context.Context, tx pgx.Tx, codecStore *Store, b domain.Brok, schedulerName string, epoch, seq int64) error {
	var p domain.InitialSyncPayload
	if err := json.Unmarshal(b.Payload, &p); err != nil {
		return err
	}
	if p.SchedulerName == "" {
		p.SchedulerName = schedulerName
	}
	return applyInitialSyncTx(ctx, tx, codecStore, p, epoch, seq)
}

func checkBrokCursorTx(ctx context.Context, tx pgx.Tx, schedulerName string, epoch, lastSeq int64) error {
	var (
		existingEpoch   int64
		existingLastSeq int64
	)
	err := tx.QueryRow(ctx, "SELECT scheduler_epoch, last_seq FROM brok_cursors WHERE scheduler_name = $1 FOR UPDATE", schedulerName).Scan(&existingEpoch, &existingLastSeq)
	if err == nil {
		if existingEpoch > epoch {
			return store.ErrStaleEpoch
		}
		if existingEpoch == epoch && lastSeq < existingLastSeq {
			return store.ErrStaleEpoch
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return nil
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

func flushBrokHostsTx(ctx context.Context, tx pgx.Tx, codecStore *Store, hosts map[string]fencedHost, epoch int64) error {
	if len(hosts) == 0 {
		return nil
	}
	const batchChunk = 500
	hNames := make([]string, 0, len(hosts))
	for name := range hosts {
		hNames = append(hNames, name)
	}
	sort.Strings(hNames)
	for start := 0; start < len(hNames); start += batchChunk {
		end := min(start+batchChunk, len(hNames))
		batch := &pgx.Batch{}
		for i := start; i < end; i++ {
			fh := hosts[hNames[i]]
			batch.Queue(hostHotUpsertReturningSQL, hostHotArgs(ctx, codecStore, fh.status, epoch, fh.seq, fh.pre)...)
		}
		br := tx.SendBatch(ctx, batch)
		var newMetaIdx []int
		for i := start; i < end; i++ {
			var inserted bool
			if execErr := br.QueryRow().Scan(&inserted); execErr != nil {
				if errors.Is(execErr, pgx.ErrNoRows) {
					continue
				}
				_ = br.Close()
				return execErr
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
			metaBatch.Queue(hostMetadataUpsertSQL, hostMetadataArgs(hosts[hNames[i]].status)...)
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

func flushBrokServicesTx(ctx context.Context, tx pgx.Tx, codecStore *Store, svcs map[domain.ServiceKey]fencedService, epoch int64) error {
	if len(svcs) == 0 {
		return nil
	}
	const batchChunk = 500
	sKeys := make([]domain.ServiceKey, 0, len(svcs))
	for k := range svcs {
		sKeys = append(sKeys, k)
	}
	sort.Slice(sKeys, func(i, j int) bool {
		if sKeys[i].HostName != sKeys[j].HostName {
			return sKeys[i].HostName < sKeys[j].HostName
		}
		return sKeys[i].Description < sKeys[j].Description
	})
	for start := 0; start < len(sKeys); start += batchChunk {
		end := min(start+batchChunk, len(sKeys))
		batch := &pgx.Batch{}
		for i := start; i < end; i++ {
			fs := svcs[sKeys[i]]
			batch.Queue(serviceHotUpsertReturningSQL, serviceHotArgs(ctx, codecStore, fs.status, epoch, fs.seq, fs.pre)...)
		}
		br := tx.SendBatch(ctx, batch)
		var newMetaIdx []int
		for i := start; i < end; i++ {
			var inserted bool
			if execErr := br.QueryRow().Scan(&inserted); execErr != nil {
				if errors.Is(execErr, pgx.ErrNoRows) {
					continue
				}
				_ = br.Close()
				return execErr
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
			metaBatch.Queue(serviceMetadataUpsertSQL, serviceMetadataArgs(svcs[sKeys[i]].status)...)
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
	for _, b := range other {
		src := b.Source
		if src == "" {
			src = schedulerName
		}
		target := &txBrokTarget{
			store:      codecStore,
			tx:         tx,
			epoch:      epoch,
			brokSource: src,
			brokSeq:    int64(b.Seq),
			brokTime:   b.Timestamp,
		}
		if err := store.ApplyBrokTo(ctx, target, b); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) applyBroksBatchTx(ctx context.Context, schedulerName string, epoch int64, ingestLeaseKey string, ingestLeaseEpoch int64, broks []domain.Brok, lastSeq int64, updateCursor bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if ingestLeaseKey != "" {
		if err := verifyLeaseForShareTx(ctx, tx, ingestLeaseKey, ingestLeaseEpoch); err != nil {
			return err
		}
	}
	if updateCursor {
		if err := checkBrokCursorTx(ctx, tx, schedulerName, epoch, lastSeq); err != nil {
			return err
		}
	}

	st := &brokBatchState{
		store:         s,
		tx:            tx,
		schedulerName: schedulerName,
		epoch:         epoch,
		hosts:         make(map[string]fencedHost),
		svcs:          make(map[domain.ServiceKey]fencedService),
	}
	for _, b := range broks {
		if err := st.processBrok(ctx, b); err != nil {
			return err
		}
	}
	if err := st.flushSegment(ctx); err != nil {
		return err
	}
	if updateCursor {
		if err := advanceBrokCursorTx(ctx, tx, schedulerName, epoch, lastSeq); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if st.zeroPerf.count > 0 {
		slog.Warn("idempotent perfdata points missing timestamp; using Unix epoch for deterministic dedup",
			"count", st.zeroPerf.count,
			"sample_source", st.zeroPerf.source,
			"sample_epoch", st.zeroPerf.epoch,
			"sample_seq", st.zeroPerf.seq,
			"sample_host", st.zeroPerf.host,
			"sample_service", st.zeroPerf.svc,
			"sample_metric", st.zeroPerf.metric)
	}
	return nil
}

func insertIdempPerfdataTx(ctx context.Context, tx pgx.Tx, rows []idempPerfPoint, fallbackNow time.Time) error {
	if len(rows) == 0 {
		return nil
	}
	pg := textenc.SanitizeUTF8
	getFallback := func() time.Time {
		if fallbackNow.IsZero() {
			fallbackNow = time.Now().UTC()
		}
		return fallbackNow
	}

	var hasIdemp bool
	rawPts := make([]domain.PerfdataPoint, len(rows))
	for i, r := range rows {
		if r.source != nil {
			hasIdemp = true
		}
		rawPts[i] = r.point
	}
	if err := validatePerfdataPoints(rawPts); err != nil {
		return err
	}
	if !hasIdemp {
		return insertPerfdataTx(ctx, tx, rawPts)
	}

	n := len(rows)
	times := make([]time.Time, n)
	hosts := make([]string, n)
	svcs := make([]string, n)
	metrics := make([]string, n)
	vals := make([]float64, n)
	uoms := make([]string, n)
	warns := make([]*float64, n)
	crits := make([]*float64, n)
	mins := make([]*float64, n)
	maxs := make([]*float64, n)
	sources := make([]*string, n)
	epochs := make([]*int64, n)
	seqs := make([]*int64, n)
	itemIdxs := make([]*int32, n)

	for i, r := range rows {
		ts := r.point.Time
		if ts.IsZero() {
			if r.source != nil {
				ts = time.Unix(0, 0).UTC()
			} else {
				ts = getFallback()
			}
		}
		times[i] = ts
		hosts[i] = pg(r.point.HostName)
		svcs[i] = pg(r.point.ServiceDesc)
		metrics[i] = pg(r.point.Metric)
		vals[i] = r.point.Value
		uoms[i] = pg(r.point.UOM)
		warns[i] = r.point.Warn
		crits[i] = r.point.Crit
		mins[i] = r.point.Min
		maxs[i] = r.point.Max
		if r.source != nil {
			s := pg(*r.source)
			e := r.epoch
			q := r.seq
			idx := int32(r.itemIdx)
			sources[i] = &s
			epochs[i] = &e
			seqs[i] = &q
			itemIdxs[i] = &idx
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO perfdata_points (
			time, host_name, service_desc, metric, value, uom, warn, crit, min_val, max_val,
			brok_source, scheduler_epoch, brok_seq, brok_item_idx
		)
		SELECT * FROM UNNEST(
			$1::timestamptz[], $2::text[], $3::text[], $4::text[], $5::double precision[],
			$6::text[], $7::double precision[], $8::double precision[], $9::double precision[], $10::double precision[],
			$11::text[], $12::bigint[], $13::bigint[], $14::int[]
		)
		ON CONFLICT (time, brok_source, scheduler_epoch, brok_seq, brok_item_idx) WHERE brok_source IS NOT NULL DO NOTHING
	`, times, hosts, svcs, metrics, vals, uoms, warns, crits, mins, maxs, sources, epochs, seqs, itemIdxs); err != nil {
		return err
	}

	return upsertMetricCatalogTx(ctx, tx, rawPts, getFallback())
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
	return applyInitialSyncTx(ctx, t.tx, t.store, p, t.epoch, t.brokSeq)
}

func (t *txBrokTarget) UpsertHostStatus(ctx context.Context, h domain.HostStatus) error {
	var inserted bool
	err := t.tx.QueryRow(ctx, hostHotUpsertReturningSQL, hostHotArgs(ctx, t.store, h, t.epoch, t.brokSeq, nil)...).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if inserted {
		if _, err := t.tx.Exec(ctx, hostMetadataUpsertSQL, hostMetadataArgs(h)...); err != nil {
			return err
		}
	}
	return nil
}

func (t *txBrokTarget) UpsertServiceStatus(ctx context.Context, svc domain.ServiceStatus) error {
	var inserted bool
	err := t.tx.QueryRow(ctx, serviceHotUpsertReturningSQL, serviceHotArgs(ctx, t.store, svc, t.epoch, t.brokSeq, nil)...).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if inserted {
		if _, err := t.tx.Exec(ctx, serviceMetadataUpsertSQL, serviceMetadataArgs(svc)...); err != nil {
			return err
		}
	}
	return nil
}

func (t *txBrokTarget) SyncSchedulerState(ctx context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	return syncSchedulerStateTx(ctx, t.tx, t.store, schedulerName, t.epoch, t.brokSeq, hosts, services)
}

func (t *txBrokTarget) AppendStateHistory(ctx context.Context, entry domain.StateHistoryEntry) error {
	return appendStateHistoryExec(ctx, t.tx.Exec, entry, t.idempSource(), t.epoch, t.brokSeq, 0)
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
		if pt.Time.IsZero() {
			if !t.brokTime.IsZero() {
				pt.Time = t.brokTime
			} else {
				pt.Time = time.Unix(0, 0).UTC()
			}
		}
		rows[i] = idempPerfPoint{
			point:   pt,
			source:  src,
			epoch:   t.epoch,
			seq:     t.brokSeq,
			itemIdx: i,
		}
	}
	return insertIdempPerfdataTx(ctx, t.tx, rows, t.brokTime)
}

func (t *txBrokTarget) UpsertDowntime(ctx context.Context, d domain.Downtime) error {
	return upsertDowntimeExec(ctx, t.tx.Exec, d)
}

func (t *txBrokTarget) UpsertAcknowledgement(ctx context.Context, a domain.Acknowledgement) error {
	return upsertAcknowledgementExec(ctx, t.tx.Exec, a)
}

func (t *txBrokTarget) UpsertComment(ctx context.Context, c domain.Comment) error {
	return upsertCommentExec(ctx, t.tx.Exec, c)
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
	return saveConfigSnapshotExec(ctx, t.tx.Exec, snap)
}

func (t *txBrokTarget) UpsertContactDowntime(ctx context.Context, d domain.ContactDowntime) error {
	return upsertContactDowntimeExec(ctx, t.tx.Exec, d)
}
