// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

func normalizeRetentionPolicy(policy store.RetentionPolicy) store.RetentionPolicy {
	return store.NormalizeRetentionPolicy(policy)
}

const (
	retentionAdvisoryLockID  int64         = 776877707779
	partitionAdvisoryLockID  int64         = 776877707787
	retentionJobName         string        = "retention"
	retentionBatchSize       int           = 10000
	retentionBatchPause      time.Duration = 50 * time.Millisecond
	defaultPerfdataDaysAhead int           = 14
)

var dailyPerfdataPartitionRe = regexp.MustCompile(`^perfdata_points_(\d{8})$`)

func (s *Store) effectivePartitionDaysAhead() int {
	if s.partitionDaysAhead > 0 {
		return s.partitionDaysAhead
	}
	return defaultPerfdataDaysAhead
}

func (s *Store) markPartitionDayKnown(dayKey string) {
	s.partMu.Lock()
	if s.knownPartDays == nil {
		s.knownPartDays = make(map[string]struct{})
	}
	s.knownPartDays[dayKey] = struct{}{}
	s.partMu.Unlock()
}

func (s *Store) forgetPartitionDay(dayKey string) {
	s.partMu.Lock()
	delete(s.knownPartDays, dayKey)
	s.partMu.Unlock()
}

func (s *Store) hasAllPartitionDaysKnown(days []time.Time) bool {
	s.partMu.RLock()
	defer s.partMu.RUnlock()
	if len(s.knownPartDays) == 0 {
		return false
	}
	for _, d := range days {
		if _, ok := s.knownPartDays[d.UTC().Format("20060102")]; !ok {
			return false
		}
	}
	return true
}

func (s *Store) forgetPartitionDays(days []time.Time) {
	s.partMu.Lock()
	for _, d := range days {
		delete(s.knownPartDays, d.UTC().Format("20060102"))
	}
	s.partMu.Unlock()
}

func collectPerfdataUTCDays(points []domain.PerfdataPoint) []time.Time {
	seen := make(map[string]struct{}, 4)
	days := make([]time.Time, 0, 4)
	for _, p := range points {
		u := p.Time.UTC()
		key := u.Format("20060102")
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		days = append(days, time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC))
	}
	return days
}

// ensurePerfdataPartitionsForPoints ensures daily UTC partitions exist for every distinct
// UTC day present in points, hitting the database ONLY when a day is not yet cached locally.
func (s *Store) ensurePerfdataPartitionsForPoints(ctx context.Context, points []domain.PerfdataPoint) error {
	if len(points) == 0 {
		return nil
	}
	days := collectPerfdataUTCDays(points)
	if s.hasAllPartitionDaysKnown(days) {
		return nil
	}
	return s.ensurePerfdataPartitionDays(ctx, days)
}

func (s *Store) ensurePerfdataPartitionDays(ctx context.Context, days []time.Time) error {
	if len(days) == 0 {
		return nil
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire partition lock conn: %w", mapPGError(err))
	}
	defer conn.Release()

	resetStmtTimeout, err := disableStatementTimeout(ctx, conn)
	if err != nil {
		return mapPGError(err)
	}
	defer resetStmtTimeout()

	if err := acquireAdvisoryLockPolling(ctx, conn, partitionAdvisoryLockID); err != nil {
		return fmt.Errorf("acquire partition advisory lock: %w", mapPGError(err))
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if _, uerr := conn.Exec(unlockCtx, "SELECT pg_advisory_unlock($1)", partitionAdvisoryLockID); uerr != nil {
			_ = conn.Conn().Close(unlockCtx)
		}
	}()

	return s.ensurePerfdataPartitionDaysConn(ctx, conn, days)
}

// EnsurePerfdataPartitions pre-creates daily UTC RANGE partitions on perfdata_points
// for today through now + daysAhead (defaulting to 14 when daysAhead <= 0) under an
// advisory lock so concurrent replicas never race.
func (s *Store) EnsurePerfdataPartitions(ctx context.Context, now time.Time, daysAhead int) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if daysAhead <= 0 {
		daysAhead = s.effectivePartitionDaysAhead()
	}
	baseDay := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	days := make([]time.Time, 0, daysAhead+1)
	for offset := 0; offset <= daysAhead; offset++ {
		days = append(days, baseDay.AddDate(0, 0, offset))
	}
	return s.ensurePerfdataPartitionDays(ctx, days)
}

func (s *Store) ensurePerfdataPartitionsConn(ctx context.Context, conn *pgxpool.Conn, now time.Time, daysAhead int) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if daysAhead <= 0 {
		daysAhead = s.effectivePartitionDaysAhead()
	}
	baseDay := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	days := make([]time.Time, 0, daysAhead+1)
	for offset := 0; offset <= daysAhead; offset++ {
		days = append(days, baseDay.AddDate(0, 0, offset))
	}
	return s.ensurePerfdataPartitionDaysConn(ctx, conn, days)
}

func (s *Store) ensurePerfdataPartitionDaysConn(ctx context.Context, conn *pgxpool.Conn, days []time.Time) error {
	var relkind string
	err := conn.QueryRow(ctx, `
		SELECT c.relkind::TEXT
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relname = 'perfdata_points'
	`).Scan(&relkind)
	if err != nil {
		return fmt.Errorf("check perfdata_points relkind: %w", mapPGError(err))
	}
	if relkind != "p" {
		for _, d := range days {
			s.markPartitionDayKnown(d.UTC().Format("20060102"))
		}
		return nil
	}

	for _, rawDay := range days {
		dayStart := time.Date(rawDay.UTC().Year(), rawDay.UTC().Month(), rawDay.UTC().Day(), 0, 0, 0, 0, time.UTC)
		dayEnd := dayStart.AddDate(0, 0, 1)
		dayKey := dayStart.Format("20060102")
		partName := "perfdata_points_" + dayKey

		var exists bool
		if err := conn.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_class c
				JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = current_schema() AND c.relname = $1
			)
		`, partName).Scan(&exists); err != nil {
			return fmt.Errorf("check partition %s: %w", partName, mapPGError(err))
		}
		if exists {
			s.markPartitionDayKnown(dayKey)
			continue
		}

		if err := createDailyPerfdataPartitionConn(ctx, conn, partName, dayStart, dayEnd); err != nil {
			return err
		}
		s.markPartitionDayKnown(dayKey)
	}
	return nil
}

func createDailyPerfdataPartitionConn(ctx context.Context, conn *pgxpool.Conn, partName string, dayStart, dayEnd time.Time) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin create partition %s: %w", partName, mapPGError(err))
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '10s'"); err != nil {
		return mapPGError(err)
	}

	ident := pgx.Identifier{partName}.Sanitize()
	createSQL := fmt.Sprintf(
		"CREATE TABLE IF NOT EXISTS %s PARTITION OF perfdata_points FOR VALUES FROM ('%s') TO ('%s')",
		ident,
		dayStart.UTC().Format(time.RFC3339),
		dayEnd.UTC().Format(time.RFC3339),
	)
	if _, err := tx.Exec(ctx, createSQL); err != nil {
		return fmt.Errorf("create partition %s: %w", partName, mapPGError(err))
	}
	return mapPGError(tx.Commit(ctx))
}

func pauseRetentionBatch(ctx context.Context) error {
	timer := time.NewTimer(retentionBatchPause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func batchDeleteConn(ctx context.Context, conn *pgxpool.Conn, table, whereClause string, cutoff time.Time) (int64, error) {
	ident := pgx.Identifier{table}.Sanitize()
	sql := fmt.Sprintf(`
		DELETE FROM %s
		WHERE ctid IN (
			SELECT ctid FROM %s
			WHERE %s
			LIMIT %d
		)
	`, ident, ident, whereClause, retentionBatchSize)

	var total int64
	for {
		tag, err := conn.Exec(ctx, sql, cutoff)
		if err != nil {
			return total, mapPGError(err)
		}
		n := tag.RowsAffected()
		total += n
		if n < int64(retentionBatchSize) {
			break
		}
		if err := pauseRetentionBatch(ctx); err != nil {
			return total, err
		}
	}
	return total, nil
}

type retentionCutoffs struct {
	perfdata     time.Time
	hourly       time.Time
	history      time.Time
	notification time.Time
	audit        time.Time
	comments     time.Time
}

func computeRetentionCutoffs(now time.Time, policy store.RetentionPolicy) retentionCutoffs {
	return retentionCutoffs{
		perfdata:     now.Add(-time.Duration(policy.PerfdataDays) * 24 * time.Hour),
		hourly:       now.Add(-time.Duration(policy.HourlyRollupDays) * 24 * time.Hour),
		history:      now.Add(-time.Duration(policy.HistoryDays) * 24 * time.Hour),
		notification: now.Add(-time.Duration(policy.NotificationDays) * 24 * time.Hour),
		audit:        now.Add(-time.Duration(policy.AuditDays) * 24 * time.Hour),
		comments:     now.Add(-time.Duration(policy.CommentsDays) * 24 * time.Hour),
	}
}

// RunRetentionMaintenance aggregates complete closed hours of perfdata_points into
// perfdata_hourly (with 1h lookback or full backfill when policy.BackfillRollups is true),
// persists the rollup watermark in maintenance_runs, detaches+drops expired daily perfdata
// partitions, and batch-prunes expired rows in 10,000-row chunks. All SQL executes on
// lockConn so losing the session advisory lock connection aborts maintenance immediately.
func (s *Store) RunRetentionMaintenance(ctx context.Context, policy store.RetentionPolicy) (domain.RetentionStats, error) {
	policy = normalizeRetentionPolicy(policy)
	now := time.Now().UTC()

	lockConn, err := s.pool.Acquire(ctx)
	if err != nil {
		return domain.RetentionStats{}, fmt.Errorf("acquire retention lock conn: %w", mapPGError(err))
	}
	defer lockConn.Release()

	resetStmtTimeout, err := disableStatementTimeout(ctx, lockConn)
	if err != nil {
		return domain.RetentionStats{}, mapPGError(err)
	}
	defer resetStmtTimeout()

	var locked bool
	if err := lockConn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", retentionAdvisoryLockID).Scan(&locked); err != nil {
		return domain.RetentionStats{}, fmt.Errorf("acquire retention advisory lock: %w", mapPGError(err))
	}
	if !locked {
		return s.GetRetentionStats(ctx)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if _, uerr := lockConn.Exec(unlockCtx, "SELECT pg_advisory_unlock($1)", retentionAdvisoryLockID); uerr != nil {
			_ = lockConn.Conn().Close(unlockCtx)
		}
	}()

	if err := s.ensureRetentionPartitionsLocked(ctx, lockConn, now); err != nil {
		return domain.RetentionStats{}, err
	}

	cutoffs := computeRetentionCutoffs(now, policy)
	currentHour := now.Truncate(time.Hour)
	changedTables := make(map[string]bool, 6)

	// Step 1: Roll up complete closed hours (time < currentHour) in 24h chunks BEFORE any DETACH/DROP/DELETE.
	rolledUp, err := s.rollupPerfdataHourlyConn(ctx, lockConn, policy, currentHour, cutoffs)
	if err != nil {
		return domain.RetentionStats{}, err
	}
	if rolledUp > 0 {
		changedTables["perfdata_hourly"] = true
	}

	// Step 2: DETACH PARTITION CONCURRENTLY + DROP TABLE for fully-expired daily perfdata partitions.
	var pruned int64
	droppedRows, err := s.dropExpiredPerfdataPartitionsConn(ctx, lockConn, cutoffs.perfdata)
	if err != nil {
		return domain.RetentionStats{}, fmt.Errorf("drop expired perfdata partitions: %w", err)
	}
	pruned += droppedRows
	if droppedRows > 0 {
		changedTables["perfdata_points"] = true
	}

	// Step 3: Paced 10,000-row deletes across operational, historical, revision, and dictionary tables.
	tablePruned, err := s.pruneExpiredTablesConn(ctx, lockConn, policy, now, cutoffs, changedTables)
	if err != nil {
		return domain.RetentionStats{}, err
	}
	pruned += tablePruned

	analyzeRetentionTablesConn(ctx, lockConn, changedTables)

	if err := s.recordMaintenanceRunConn(ctx, lockConn, currentHour, pruned, rolledUp); err != nil {
		return domain.RetentionStats{}, err
	}
	return s.getRetentionStatsQ(ctx, lockConn)
}

// ensureRetentionPartitionsLocked acquires partitionAdvisoryLockID around partition creation
// so concurrent EnsurePerfdataPartitions calls never race with RunRetentionMaintenance.
func (s *Store) ensureRetentionPartitionsLocked(ctx context.Context, lockConn *pgxpool.Conn, now time.Time) error {
	if err := acquireAdvisoryLockPolling(ctx, lockConn, partitionAdvisoryLockID); err != nil {
		return fmt.Errorf("acquire partition advisory lock: %w", mapPGError(err))
	}
	partErr := s.ensurePerfdataPartitionsConn(ctx, lockConn, now, s.effectivePartitionDaysAhead())
	unlockPartCtx, unlockPartCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	_, unlockPartErr := lockConn.Exec(unlockPartCtx, "SELECT pg_advisory_unlock($1)", partitionAdvisoryLockID)
	unlockPartCancel()
	if unlockPartErr != nil {
		closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		_ = lockConn.Conn().Close(closeCtx)
		closeCancel()
		return fmt.Errorf("release partition advisory lock: %w", mapPGError(unlockPartErr))
	}
	if partErr != nil {
		return fmt.Errorf("ensure perfdata partitions: %w", partErr)
	}
	return nil
}

func (s *Store) rollupPerfdataHourlyConn(ctx context.Context, lockConn *pgxpool.Conn, policy store.RetentionPolicy, currentHour time.Time, cutoffs retentionCutoffs) (int64, error) {
	safeUpdateBoundary := cutoffs.perfdata.Truncate(time.Hour).Add(time.Hour)

	var lastRollupHour *time.Time
	err := lockConn.QueryRow(ctx, `
		SELECT last_rollup_hour FROM maintenance_runs WHERE job_name = $1
	`, retentionJobName).Scan(&lastRollupHour)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("read maintenance_runs watermark: %w", mapPGError(err))
	}

	rollupFrom := cutoffs.hourly.Truncate(time.Hour)
	if policy.BackfillRollups {
		safeUpdateBoundary = rollupFrom
	} else if lastRollupHour != nil {
		// Look back at least 1 hour to catch late-arriving samples near the previous boundary.
		incFrom := lastRollupHour.UTC().Truncate(time.Hour).Add(-time.Hour)
		if incFrom.After(rollupFrom) {
			rollupFrom = incFrom
		}
	}

	var rolledUp int64
	if !rollupFrom.Before(currentHour) {
		return 0, nil
	}
	const rollupChunk = 24 * time.Hour
	for wStart := rollupFrom; wStart.Before(currentHour); {
		wEnd := wStart.Add(rollupChunk)
		if wEnd.After(currentHour) {
			wEnd = currentHour
		}
		rollupTag, err := lockConn.Exec(ctx, `
			INSERT INTO perfdata_hourly (bucket, host_name, service_desc, metric, avg_val, min_val, max_val, samples, uom, warn, crit)
			SELECT
				date_trunc('hour', time, 'UTC') AS bucket,
				host_name,
				service_desc,
				metric,
				AVG(value) AS avg_val,
				MIN(value) AS min_val,
				MAX(value) AS max_val,
				COUNT(*)::INT AS samples,
				MAX(uom) AS uom,
				MAX(warn) AS warn,
				MAX(crit) AS crit
			FROM perfdata_points
			WHERE time >= $1 AND time < $2
			GROUP BY date_trunc('hour', time, 'UTC'), host_name, service_desc, metric
			ON CONFLICT (bucket, host_name, service_desc, metric) DO UPDATE SET
				avg_val = EXCLUDED.avg_val,
				min_val = EXCLUDED.min_val,
				max_val = EXCLUDED.max_val,
				samples = EXCLUDED.samples,
				uom = EXCLUDED.uom,
				warn = EXCLUDED.warn,
				crit = EXCLUDED.crit
			WHERE perfdata_hourly.bucket >= $3
			  AND EXCLUDED.samples >= perfdata_hourly.samples
			  AND (perfdata_hourly.samples IS DISTINCT FROM EXCLUDED.samples
			       OR perfdata_hourly.avg_val IS DISTINCT FROM EXCLUDED.avg_val)
		`, wStart, wEnd, safeUpdateBoundary)
		if err != nil {
			return rolledUp, fmt.Errorf("rollup perfdata_hourly: %w", mapPGError(err))
		}
		rolledUp += rollupTag.RowsAffected()
		wStart = wEnd
	}
	return rolledUp, nil
}

func (s *Store) pruneExpiredTablesConn(ctx context.Context, lockConn *pgxpool.Conn, policy store.RetentionPolicy, now time.Time, cutoffs retentionCutoffs, changedTables map[string]bool) (int64, error) {
	var perfRelkind string
	if err := lockConn.QueryRow(ctx, `
		SELECT c.relkind::TEXT
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relname = 'perfdata_points'
	`).Scan(&perfRelkind); err != nil {
		return 0, fmt.Errorf("check perfdata_points relkind for prune: %w", mapPGError(err))
	}

	type pruneStep struct {
		table  string
		where  string
		cutoff time.Time
	}
	var steps []pruneStep
	if perfRelkind != "p" {
		steps = append(steps, pruneStep{table: "perfdata_points", where: "time < $1", cutoff: cutoffs.perfdata})
	}
	steps = append(steps,
		pruneStep{table: "perfdata_hourly", where: "bucket < $1", cutoff: cutoffs.hourly},
		pruneStep{table: "perfdata_metric_catalog", where: "last_seen < $1", cutoff: cutoffs.hourly},
		pruneStep{table: "state_history", where: "occurred_at < $1", cutoff: cutoffs.history},
		pruneStep{table: "notifications", where: "occurred_at < $1", cutoff: cutoffs.notification},
		pruneStep{table: "audit_log", where: "occurred_at < $1", cutoff: cutoffs.audit},
		pruneStep{table: "comments", where: "persistent = FALSE AND created_at < $1", cutoff: cutoffs.comments},
		pruneStep{table: "downtimes", where: "end_time < $1 AND COALESCE(expires_at, end_time) < $1", cutoff: cutoffs.history},
		pruneStep{table: "contact_downtimes", where: "end_time < $1", cutoff: cutoffs.history},
		pruneStep{table: "acknowledgements", where: "(active = FALSE AND created_at < $1) OR (expires_at IS NOT NULL AND expires_at < $1)", cutoff: cutoffs.history},
		pruneStep{
			table: "runtime_overrides",
			where: `updated_at < $1 AND (removed OR (host_name <> '' AND NOT EXISTS (
				SELECT 1 FROM host_states hs WHERE hs.name = runtime_overrides.host_name)))`,
			cutoff: cutoffs.history,
		},
		pruneStep{table: "oidc_states", where: "expires_at < $1", cutoff: now},
		pruneStep{table: "sse_tickets", where: "expires_at < $1", cutoff: now},
		pruneStep{table: "notification_outbox", where: "status IN ('delivered', 'dead_letter', 'unconfirmed') AND updated_at < $1", cutoff: cutoffs.notification},
		pruneStep{table: "alert_latest_object_state", where: "updated_at < $1", cutoff: cutoffs.notification},
		pruneStep{table: "discovery_runs", where: "started_at < $1", cutoff: cutoffs.history},
		pruneStep{table: "config_snapshots", where: "loaded_at < $1 AND id <> COALESCE((SELECT id FROM config_snapshots ORDER BY loaded_at DESC, id DESC LIMIT 1), -1)", cutoff: cutoffs.history},
	)

	var pruned int64
	for _, stp := range steps {
		deleted, err := batchDeleteConn(ctx, lockConn, stp.table, stp.where, stp.cutoff)
		if err != nil {
			return pruned, fmt.Errorf("prune %s: %w", stp.table, err)
		}
		pruned += deleted
		if deleted > 0 {
			changedTables[stp.table] = true
		}
	}

	// Prune old config_revisions while always preserving the latest 5 revisions per path.
	revPruned, err := pruneConfigRevisionsConn(ctx, lockConn, cutoffs.history, 5)
	if err != nil {
		return pruned, fmt.Errorf("prune config_revisions: %w", err)
	}
	pruned += revPruned

	// Prune stale unreferenced output_dictionaries using a TTL decoupled from perfdataCutoff.
	dictCutoff := time.Now().UTC().AddDate(0, 0, -policy.OutputDictDays)
	maxAgeCutoff := time.Now().UTC().AddDate(0, 0, -90)
	dictPruned, err := s.pruneOutputDictionariesConn(ctx, lockConn, dictCutoff, maxAgeCutoff)
	if err != nil {
		return pruned, fmt.Errorf("prune output_dictionaries: %w", err)
	}
	pruned += dictPruned
	return pruned, nil
}

func analyzeRetentionTablesConn(ctx context.Context, lockConn *pgxpool.Conn, changedTables map[string]bool) {
	for _, tbl := range []string{"perfdata_points", "perfdata_hourly", "perfdata_metric_catalog", "state_history", "notifications", "audit_log", "comments"} {
		if !changedTables[tbl] {
			continue
		}
		if _, err := lockConn.Exec(ctx, "ANALYZE "+tbl); err != nil && ctx.Err() == nil {
			slog.Warn("retention ANALYZE failed", "table", tbl, "error", err)
		}
	}
}

func (s *Store) recordMaintenanceRunConn(ctx context.Context, lockConn *pgxpool.Conn, currentHour time.Time, pruned, rolledUp int64) error {
	runAt := time.Now().UTC()
	if _, err := lockConn.Exec(ctx, `
		INSERT INTO maintenance_runs (job_name, last_run_at, last_rollup_hour, pruned_last_run, rolled_up_last_run, updated_at)
		VALUES ($1, $2, $3, $4, $5, $2)
		ON CONFLICT (job_name) DO UPDATE SET
			last_run_at        = EXCLUDED.last_run_at,
			last_rollup_hour   = GREATEST(COALESCE(maintenance_runs.last_rollup_hour, EXCLUDED.last_rollup_hour), EXCLUDED.last_rollup_hour),
			pruned_last_run    = EXCLUDED.pruned_last_run,
			rolled_up_last_run = EXCLUDED.rolled_up_last_run,
			updated_at         = EXCLUDED.updated_at
	`, retentionJobName, runAt, currentHour, pruned, rolledUp); err != nil {
		return fmt.Errorf("persist maintenance_runs: %w", mapPGError(err))
	}

	s.retMu.Lock()
	s.lastRunAt = &runAt
	s.prunedLastRun = pruned
	s.rolledUpLastRun = rolledUp
	s.retMu.Unlock()
	return nil
}

func (s *Store) pruneOutputDictionariesConn(ctx context.Context, conn *pgxpool.Conn, cutoff, maxAgeCutoff time.Time) (int64, error) {
	var total int64
	for {
		rows, err := conn.Query(ctx, `
			WITH newest AS (
				SELECT DISTINCT ON (family_key) dict_id
				FROM output_dictionaries
				ORDER BY family_key, created_at DESC, dict_id DESC
			)
			SELECT od.dict_id
			FROM output_dictionaries od
			WHERE (
				(od.last_used_at < $1 AND NOT EXISTS (SELECT 1 FROM newest n WHERE n.dict_id = od.dict_id))
				OR od.last_used_at < $2
			)
			  AND NOT EXISTS (SELECT 1 FROM host_states hs WHERE hs.long_output_dict_id = od.dict_id)
			  AND NOT EXISTS (SELECT 1 FROM service_states ss WHERE ss.long_output_dict_id = od.dict_id)
			LIMIT $3
		`, cutoff, maxAgeCutoff, retentionBatchSize)
		if err != nil {
			return total, mapPGError(err)
		}
		candidates, err := pgx.CollectRows(rows, pgx.RowTo[int32])
		if err != nil {
			return total, mapPGError(err)
		}
		if len(candidates) == 0 {
			break
		}

		delRows, delErr := conn.Query(ctx, "DELETE FROM output_dictionaries WHERE dict_id = ANY($1) RETURNING dict_id", candidates)
		var deletedIDs []int32
		if delErr == nil {
			deletedIDs, delErr = pgx.CollectRows(delRows, pgx.RowTo[int32])
		}
		if delErr != nil {
			if !isForeignKeyViolation(delErr) {
				return total, mapPGError(delErr)
			}
			// A concurrent status write referenced one of the candidates mid-flight:
			// delete candidates individually so still-unreferenced ones are pruned cleanly
			// while ON DELETE RESTRICT protects any newly referenced dictionary.
			for _, id := range candidates {
				tag, ierr := conn.Exec(ctx, "DELETE FROM output_dictionaries WHERE dict_id = $1", id)
				if ierr != nil {
					if isForeignKeyViolation(ierr) {
						continue
					}
					return total, mapPGError(ierr)
				}
				if tag.RowsAffected() > 0 {
					deletedIDs = append(deletedIDs, id)
				}
			}
		}
		if s.outputCodec != nil {
			for _, id := range deletedIDs {
				s.outputCodec.EvictDictionary(id)
			}
		}
		total += int64(len(deletedIDs))
		if len(candidates) < retentionBatchSize {
			break
		}
		if err := pauseRetentionBatch(ctx); err != nil {
			return total, err
		}
	}
	return total, nil
}

func pruneConfigRevisionsConn(ctx context.Context, conn *pgxpool.Conn, cutoff time.Time, keepPerPath int) (int64, error) {
	var hasOld bool
	if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM config_revisions WHERE created_at < $1)", cutoff).Scan(&hasOld); err != nil {
		return 0, mapPGError(err)
	}
	if !hasOld {
		return 0, nil
	}
	var total int64
	for {
		tag, err := conn.Exec(ctx, `
			DELETE FROM config_revisions
			WHERE id IN (
				SELECT cr.id
				FROM (
					SELECT id, created_at,
					       ROW_NUMBER() OVER (PARTITION BY path ORDER BY created_at DESC, id DESC) AS rn
					FROM config_revisions
				) cr
				WHERE cr.created_at < $1 AND cr.rn > $2
				LIMIT $3
			)
		`, cutoff, keepPerPath, retentionBatchSize)
		if err != nil {
			return total, mapPGError(err)
		}
		n := tag.RowsAffected()
		total += n
		if n < int64(retentionBatchSize) {
			break
		}
		if err := pauseRetentionBatch(ctx); err != nil {
			return total, err
		}
	}
	return total, nil
}

func (s *Store) dropExpiredPerfdataPartitionsConn(ctx context.Context, conn *pgxpool.Conn, perfdataCutoff time.Time) (int64, error) {
	rows, err := conn.Query(ctx, `
		SELECT
			c.relname,
			COALESCE(
				GREATEST(
					CASE WHEN c.reltuples > 0 THEN c.reltuples::BIGINT ELSE 0 END,
					GREATEST(COALESCE(st.n_live_tup, 0), 0)
				),
				0
			)::BIGINT AS est_rows,
			i.inhdetachpending
		FROM pg_inherits i
		JOIN pg_class p ON p.oid = i.inhparent
		JOIN pg_class c ON c.oid = i.inhrelid
		JOIN pg_namespace n ON n.oid = p.relnamespace
		LEFT JOIN pg_stat_user_tables st ON st.relid = c.oid
		WHERE n.nspname = current_schema()
		  AND p.relname = 'perfdata_points'
		  AND c.relname ~ '^perfdata_points_[0-9]{8}$'
		ORDER BY c.relname ASC
	`)
	if err != nil {
		return 0, mapPGError(err)
	}
	type partInfo struct {
		name          string
		dayKey        string
		estRows       int64
		detachPending bool
	}
	var candidates []partInfo
	for rows.Next() {
		var pi partInfo
		if err := rows.Scan(&pi.name, &pi.estRows, &pi.detachPending); err != nil {
			rows.Close()
			return 0, mapPGError(err)
		}
		candidates = append(candidates, pi)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, mapPGError(err)
	}
	rows.Close()

	var expired []partInfo
	for _, pi := range candidates {
		m := dailyPerfdataPartitionRe.FindStringSubmatch(pi.name)
		if len(m) != 2 {
			continue
		}
		dayStart, parseErr := time.Parse("20060102", m[1])
		if parseErr != nil {
			continue
		}
		dayEnd := dayStart.UTC().AddDate(0, 0, 1)
		if dayEnd.After(perfdataCutoff) {
			continue
		}
		pi.dayKey = m[1]
		expired = append(expired, pi)
	}
	if len(expired) == 0 {
		return 0, nil
	}

	// Apply session-scoped lock_timeout and always RESET before releasing conn to pool.
	// With perfdata_points_default dropped by migration 0013, PostgreSQL 16 executes
	// DETACH PARTITION ... CONCURRENTLY outside a transaction using only SHARE UPDATE EXCLUSIVE
	// locks so live perfdata writes and queries never stall.
	if _, err := conn.Exec(ctx, "SET lock_timeout = '5s'"); err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		slog.Warn("skipping expired perfdata partition drop: failed to set lock_timeout", "error", err)
		return 0, nil
	}
	defer func() {
		resetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if _, rerr := conn.Exec(resetCtx, "RESET lock_timeout"); rerr != nil {
			_ = conn.Conn().Close(resetCtx)
		}
	}()

	var droppedRows int64
	for _, pi := range expired {
		ident := pgx.Identifier{pi.name}.Sanitize()
		if pi.detachPending {
			if _, err := conn.Exec(ctx, "ALTER TABLE perfdata_points DETACH PARTITION "+ident+" FINALIZE"); err != nil {
				if ctx.Err() != nil {
					return droppedRows, ctx.Err()
				}
				slog.Warn("skipping expired perfdata partition finalize detach", "partition", pi.name, "error", err)
				continue
			}
		} else {
			if _, err := conn.Exec(ctx, "ALTER TABLE perfdata_points DETACH PARTITION "+ident+" CONCURRENTLY"); err != nil {
				if ctx.Err() != nil {
					return droppedRows, ctx.Err()
				}
				slog.Warn("skipping expired perfdata partition concurrent detach", "partition", pi.name, "error", err)
				continue
			}
		}
		s.forgetPartitionDay(pi.dayKey)
		if _, err := conn.Exec(ctx, "DROP TABLE IF EXISTS "+ident); err != nil {
			if ctx.Err() != nil {
				return droppedRows, ctx.Err()
			}
			slog.Warn("skipping drop of detached expired perfdata partition", "partition", pi.name, "error", err)
			continue
		}
		droppedRows += max(pi.estRows, 0)
	}
	// Sweep previously detached-but-undropped orphan daily partitions older than perfdataCutoff.
	if orphRows, oerr := conn.Query(ctx, `
		SELECT c.relname
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema()
		  AND c.relkind = 'r'
		  AND c.relname ~ '^perfdata_points_[0-9]{8}$'
		  AND NOT EXISTS (SELECT 1 FROM pg_inherits i WHERE i.inhrelid = c.oid)
	`); oerr == nil {
		var orphans []string
		for orphRows.Next() {
			var rel string
			if serr := orphRows.Scan(&rel); serr == nil {
				m := dailyPerfdataPartitionRe.FindStringSubmatch(rel)
				if len(m) == 2 {
					if dayStart, perr := time.Parse("20060102", m[1]); perr == nil && !dayStart.UTC().AddDate(0, 0, 1).After(perfdataCutoff) {
						orphans = append(orphans, rel)
					}
				}
			}
		}
		orphRows.Close()
		for _, rel := range orphans {
			if _, derr := conn.Exec(ctx, "DROP TABLE IF EXISTS "+pgx.Identifier{rel}.Sanitize()); derr != nil && ctx.Err() == nil {
				slog.Warn("failed to sweep detached orphan perfdata partition", "partition", rel, "error", derr)
			}
		}
	}
	return droppedRows, nil
}

type retentionQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// GetRetentionStats returns instant O(1) row count estimates combining pg_class.reltuples
// and pg_stat_user_tables.n_live_tup (avoiding the reltuples=0 trap on fresh/un-analyzed tables).
func (s *Store) GetRetentionStats(ctx context.Context) (domain.RetentionStats, error) {
	return s.getRetentionStatsQ(ctx, s.pool)
}

func (s *Store) getRetentionStatsQ(ctx context.Context, q retentionQuerier) (domain.RetentionStats, error) {
	var stats domain.RetentionStats

	rows, err := q.Query(ctx, `
		WITH targets(tbl) AS (
			VALUES ('perfdata_points'), ('perfdata_hourly'), ('state_history'), ('notifications'), ('audit_log')
		),
		rels AS (
			SELECT t.tbl, c.oid, c.relkind, c.reltuples
			FROM targets t
			JOIN pg_class c ON c.relname = t.tbl
			JOIN pg_namespace n ON n.oid = c.relnamespace AND n.nspname = current_schema()
		),
		leaves AS (
			SELECT r.tbl, r.oid, r.reltuples
			FROM rels r
			WHERE r.relkind <> 'p'
			UNION ALL
			SELECT r.tbl, child.oid, child.reltuples
			FROM rels r
			JOIN pg_inherits i ON i.inhparent = r.oid
			JOIN pg_class child ON child.oid = i.inhrelid
			WHERE r.relkind = 'p'
		)
		SELECT
			l.tbl,
			COALESCE(SUM(
				GREATEST(
					CASE WHEN l.reltuples > 0 THEN l.reltuples::BIGINT ELSE 0 END,
					GREATEST(COALESCE(st.n_live_tup, 0), 0)
				)
			), 0)::BIGINT
		FROM leaves l
		LEFT JOIN pg_stat_user_tables st ON st.relid = l.oid
		GROUP BY l.tbl
	`)
	if err != nil {
		return stats, fmt.Errorf("query retention stats: %w", mapPGError(err))
	}
	for rows.Next() {
		var tbl string
		var cnt int64
		if scanErr := rows.Scan(&tbl, &cnt); scanErr != nil {
			rows.Close()
			return stats, mapPGError(scanErr)
		}
		switch tbl {
		case "perfdata_points":
			stats.PerfdataRows = cnt
		case "perfdata_hourly":
			stats.HourlyRollupRows = cnt
		case "state_history":
			stats.HistoryRows = cnt
		case "notifications":
			stats.NotificationRows = cnt
		case "audit_log":
			stats.AuditRows = cnt
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, mapPGError(err)
	}
	rows.Close()

	// output_dictionaries is small (bounded by families/history); use an exact count
	// so newly saved dictionaries are immediately visible without waiting for pgstat flush.
	if err := q.QueryRow(ctx, "SELECT COUNT(*) FROM output_dictionaries").Scan(&stats.OutputDictionaryRows); err != nil {
		return stats, mapPGError(err)
	}

	var (
		lastRun  time.Time
		pruned   int64
		rolledUp int64
	)
	err = q.QueryRow(ctx, `
		SELECT last_run_at, pruned_last_run, rolled_up_last_run
		FROM maintenance_runs
		WHERE job_name = $1
	`, retentionJobName).Scan(&lastRun, &pruned, &rolledUp)
	if err == nil {
		t := lastRun.UTC()
		stats.LastRunAt = &t
		stats.PrunedLastRun = pruned
		stats.RolledUpLastRun = rolledUp
		return stats, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return stats, fmt.Errorf("query maintenance_runs: %w", mapPGError(err))
	}

	s.retMu.RLock()
	stats.PrunedLastRun = s.prunedLastRun
	stats.RolledUpLastRun = s.rolledUpLastRun
	if s.lastRunAt != nil {
		t := *s.lastRunAt
		stats.LastRunAt = &t
	}
	s.retMu.RUnlock()

	return stats, nil
}
