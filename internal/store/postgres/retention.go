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

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

func normalizeRetentionPolicy(policy store.RetentionPolicy) store.RetentionPolicy {
	return store.NormalizeRetentionPolicy(policy)
}

const (
	retentionAdvisoryLockID int64  = 776877707779
	partitionAdvisoryLockID int64  = 776877707787
	retentionJobName        string = "retention"
	retentionBatchSize      int    = 10000
)

var dailyPerfdataPartitionRe = regexp.MustCompile(`^perfdata_points_(\d{8})$`)

// EnsurePerfdataPartitions pre-creates daily UTC RANGE partitions on perfdata_points
// for today through now + daysAhead under an advisory lock so concurrent replicas never race.
// Any rows that already landed in perfdata_points_default for a newly created day are
// transparently migrated into the new partition.
func (s *Store) EnsurePerfdataPartitions(ctx context.Context, now time.Time, daysAhead int) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire partition lock conn: %w", err)
	}
	defer conn.Release()

	resetStmtTimeout, err := disableStatementTimeout(ctx, conn)
	if err != nil {
		return err
	}
	defer resetStmtTimeout()

	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", partitionAdvisoryLockID); err != nil {
		return fmt.Errorf("acquire partition advisory lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, uerr := conn.Exec(unlockCtx, "SELECT pg_advisory_unlock($1)", partitionAdvisoryLockID); uerr != nil {
			_ = conn.Conn().Close(unlockCtx)
		}
	}()

	return ensurePerfdataPartitionsConn(ctx, conn, now, daysAhead)
}

func ensurePerfdataPartitionsConn(ctx context.Context, conn *pgxpool.Conn, now time.Time, daysAhead int) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if daysAhead < 0 {
		daysAhead = 0
	}
	baseDay := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)

	var relkind string
	err := conn.QueryRow(ctx, `
		SELECT c.relkind::TEXT
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relname = 'perfdata_points'
	`).Scan(&relkind)
	if err != nil {
		return fmt.Errorf("check perfdata_points relkind: %w", err)
	}
	if relkind != "p" {
		return nil
	}

	for offset := 0; offset <= daysAhead; offset++ {
		dayStart := baseDay.AddDate(0, 0, offset)
		dayEnd := dayStart.AddDate(0, 0, 1)
		partName := "perfdata_points_" + dayStart.Format("20060102")

		var exists bool
		if err := conn.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_class c
				JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = current_schema() AND c.relname = $1
			)
		`, partName).Scan(&exists); err != nil {
			return fmt.Errorf("check partition %s: %w", partName, err)
		}
		if exists {
			continue
		}

		if err := createDailyPerfdataPartitionConn(ctx, conn, partName, dayStart, dayEnd); err != nil {
			return err
		}
	}
	return nil
}

func createDailyPerfdataPartitionConn(ctx context.Context, conn *pgxpool.Conn, partName string, dayStart, dayEnd time.Time) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin create partition %s: %w", partName, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '10s'"); err != nil {
		return err
	}

	var exists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = current_schema() AND c.relname = $1
		)
	`, partName).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return tx.Commit(ctx)
	}

	// Serialize writers against perfdata_points_default before checking/moving rows.
	if _, err := tx.Exec(ctx, "LOCK TABLE perfdata_points_default IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return fmt.Errorf("lock default partition for %s: %w", partName, err)
	}

	var hasDefaultRows bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM perfdata_points_default
			WHERE time >= $1 AND time < $2
		)
	`, dayStart, dayEnd).Scan(&hasDefaultRows); err != nil {
		return fmt.Errorf("check default partition rows for %s: %w", partName, err)
	}

	if hasDefaultRows {
		if _, err := tx.Exec(ctx, `
			CREATE TEMP TABLE tmp_perfdata_part_move (LIKE perfdata_points) ON COMMIT DROP
		`); err != nil {
			return fmt.Errorf("create temp move table for %s: %w", partName, err)
		}
		if _, err := tx.Exec(ctx, `
			WITH moved AS (
				DELETE FROM perfdata_points_default
				WHERE time >= $1 AND time < $2
				RETURNING *
			)
			INSERT INTO tmp_perfdata_part_move SELECT * FROM moved
		`, dayStart, dayEnd); err != nil {
			return fmt.Errorf("stage default partition rows for %s: %w", partName, err)
		}
	}

	ident := pgx.Identifier{partName}.Sanitize()
	createSQL := fmt.Sprintf(
		"CREATE TABLE IF NOT EXISTS %s PARTITION OF perfdata_points FOR VALUES FROM ('%s') TO ('%s')",
		ident,
		dayStart.UTC().Format(time.RFC3339),
		dayEnd.UTC().Format(time.RFC3339),
	)
	if _, err := tx.Exec(ctx, createSQL); err != nil {
		return fmt.Errorf("create partition %s: %w", partName, err)
	}

	if hasDefaultRows {
		if _, err := tx.Exec(ctx, "INSERT INTO perfdata_points SELECT * FROM tmp_perfdata_part_move"); err != nil {
			return fmt.Errorf("restore staged rows into %s: %w", partName, err)
		}
	}
	return tx.Commit(ctx)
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
			return total, err
		}
		n := tag.RowsAffected()
		total += n
		if n < int64(retentionBatchSize) {
			break
		}
	}
	return total, nil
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
		return domain.RetentionStats{}, fmt.Errorf("acquire retention lock conn: %w", err)
	}
	defer lockConn.Release()

	resetStmtTimeout, err := disableStatementTimeout(ctx, lockConn)
	if err != nil {
		return domain.RetentionStats{}, err
	}
	defer resetStmtTimeout()

	var locked bool
	if err := lockConn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", retentionAdvisoryLockID).Scan(&locked); err != nil {
		return domain.RetentionStats{}, fmt.Errorf("acquire retention advisory lock: %w", err)
	}
	if !locked {
		return s.GetRetentionStats(ctx)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, uerr := lockConn.Exec(unlockCtx, "SELECT pg_advisory_unlock($1)", retentionAdvisoryLockID); uerr != nil {
			_ = lockConn.Conn().Close(unlockCtx)
		}
	}()

	// Acquire partitionAdvisoryLockID around partition creation so concurrent EnsurePerfdataPartitions
	// calls never race with RunRetentionMaintenance.
	if _, err := lockConn.Exec(ctx, "SELECT pg_advisory_lock($1)", partitionAdvisoryLockID); err != nil {
		return domain.RetentionStats{}, fmt.Errorf("acquire partition advisory lock: %w", err)
	}
	partErr := ensurePerfdataPartitionsConn(ctx, lockConn, now, 7)
	unlockPartCtx, unlockPartCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, unlockPartErr := lockConn.Exec(unlockPartCtx, "SELECT pg_advisory_unlock($1)", partitionAdvisoryLockID)
	unlockPartCancel()
	if unlockPartErr != nil {
		_ = lockConn.Conn().Close(context.Background())
		return domain.RetentionStats{}, fmt.Errorf("release partition advisory lock: %w", unlockPartErr)
	}
	if partErr != nil {
		return domain.RetentionStats{}, fmt.Errorf("ensure perfdata partitions: %w", partErr)
	}

	perfdataCutoff := now.Add(-time.Duration(policy.PerfdataDays) * 24 * time.Hour)
	hourlyCutoff := now.Add(-time.Duration(policy.HourlyRollupDays) * 24 * time.Hour)
	historyCutoff := now.Add(-time.Duration(policy.HistoryDays) * 24 * time.Hour)
	notifCutoff := now.Add(-time.Duration(policy.NotificationDays) * 24 * time.Hour)
	auditCutoff := now.Add(-time.Duration(policy.AuditDays) * 24 * time.Hour)

	currentHour := now.Truncate(time.Hour)
	safeUpdateBoundary := perfdataCutoff.Truncate(time.Hour).Add(time.Hour)

	var lastRollupHour *time.Time
	err = lockConn.QueryRow(ctx, `
		SELECT last_rollup_hour FROM maintenance_runs WHERE job_name = $1
	`, retentionJobName).Scan(&lastRollupHour)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return domain.RetentionStats{}, fmt.Errorf("read maintenance_runs watermark: %w", err)
	}

	rollupFrom := hourlyCutoff.Truncate(time.Hour)
	if policy.BackfillRollups {
		safeUpdateBoundary = rollupFrom
	} else if lastRollupHour != nil {
		// Look back at least 1 hour to catch late-arriving samples near the previous boundary.
		incFrom := lastRollupHour.UTC().Truncate(time.Hour).Add(-time.Hour)
		if incFrom.After(rollupFrom) {
			rollupFrom = incFrom
		}
	}

	// Step 1: Roll up complete closed hours (time < currentHour) in 24h chunks BEFORE any DETACH/DROP/DELETE.
	var rolledUp int64
	if rollupFrom.Before(currentHour) {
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
				return domain.RetentionStats{}, fmt.Errorf("rollup perfdata_hourly: %w", err)
			}
			rolledUp += rollupTag.RowsAffected()
			wStart = wEnd
		}
	}

	changedTables := make(map[string]bool, 6)
	if rolledUp > 0 {
		changedTables["perfdata_hourly"] = true
	}

	// Step 2: DETACH PARTITION (non-concurrent under lock_timeout='5s') + DROP TABLE for fully-expired daily perfdata partitions.
	var pruned int64
	droppedRows, err := dropExpiredPerfdataPartitionsConn(ctx, lockConn, perfdataCutoff)
	if err != nil {
		return domain.RetentionStats{}, fmt.Errorf("drop expired perfdata partitions: %w", err)
	}
	pruned += droppedRows
	if droppedRows > 0 {
		changedTables["perfdata_points"] = true
	}

	// Step 3: Batched 10,000-row deletes (default partition only when perfdata_points is partitioned).
	var perfRelkind string
	if err := lockConn.QueryRow(ctx, `
		SELECT c.relkind::TEXT
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relname = 'perfdata_points'
	`).Scan(&perfRelkind); err != nil {
		return domain.RetentionStats{}, fmt.Errorf("check perfdata_points relkind for prune: %w", err)
	}

	type pruneStep struct {
		table  string
		where  string
		cutoff time.Time
	}
	perfTable := "perfdata_points_default"
	if perfRelkind != "p" {
		perfTable = "perfdata_points"
	}
	steps := []pruneStep{
		{table: perfTable, where: "time < $1", cutoff: perfdataCutoff},
		{table: "perfdata_hourly", where: "bucket < $1", cutoff: hourlyCutoff},
		{table: "perfdata_metric_catalog", where: "last_seen < $1", cutoff: hourlyCutoff},
		{table: "state_history", where: "occurred_at < $1", cutoff: historyCutoff},
		{table: "notifications", where: "occurred_at < $1", cutoff: notifCutoff},
		{table: "audit_log", where: "occurred_at < $1", cutoff: auditCutoff},
		{table: "downtimes", where: "end_time < $1 AND (cancelled = TRUE OR active = FALSE)", cutoff: historyCutoff},
		{table: "contact_downtimes", where: "end_time < $1 AND (cancelled = TRUE OR active = FALSE)", cutoff: historyCutoff},
		{table: "acknowledgements", where: "active = FALSE AND created_at < $1", cutoff: historyCutoff},
		{table: "oidc_states", where: "expires_at < $1", cutoff: now},
		{table: "sse_tickets", where: "expires_at < $1", cutoff: now},
		{table: "notification_outbox", where: "status IN ('delivered', 'dead_letter', 'unconfirmed') AND updated_at < $1", cutoff: notifCutoff},
		{table: "discovery_runs", where: "started_at < $1", cutoff: historyCutoff},
		{table: "config_snapshots", where: "loaded_at < $1 AND id <> COALESCE((SELECT id FROM config_snapshots ORDER BY loaded_at DESC, id DESC LIMIT 1), -1)", cutoff: historyCutoff},
	}

	for _, stp := range steps {
		deleted, err := batchDeleteConn(ctx, lockConn, stp.table, stp.where, stp.cutoff)
		if err != nil {
			return domain.RetentionStats{}, fmt.Errorf("prune %s: %w", stp.table, err)
		}
		pruned += deleted
		if deleted > 0 {
			if stp.table == "perfdata_points_default" {
				changedTables["perfdata_points"] = true
			} else {
				changedTables[stp.table] = true
			}
		}
	}

	// Prune old config_revisions while always preserving the latest 5 revisions per path.
	revPruned, err := pruneConfigRevisionsConn(ctx, lockConn, historyCutoff, 5)
	if err != nil {
		return domain.RetentionStats{}, fmt.Errorf("prune config_revisions: %w", err)
	}
	pruned += revPruned

	// Prune stale unreferenced output_dictionaries using a TTL decoupled from perfdataCutoff.
	dictCutoff := time.Now().UTC().AddDate(0, 0, -policy.OutputDictDays)
	maxAgeCutoff := time.Now().UTC().AddDate(0, 0, -90)
	dictPruned, err := pruneOutputDictionariesConn(ctx, lockConn, dictCutoff, maxAgeCutoff)
	if err != nil {
		return domain.RetentionStats{}, fmt.Errorf("prune output_dictionaries: %w", err)
	}
	pruned += dictPruned

	for _, tbl := range []string{"perfdata_points", "perfdata_hourly", "perfdata_metric_catalog", "state_history", "notifications", "audit_log"} {
		if !changedTables[tbl] {
			continue
		}
		if _, err := lockConn.Exec(ctx, "ANALYZE "+tbl); err != nil && ctx.Err() == nil {
			slog.Warn("retention ANALYZE failed", "table", tbl, "error", err)
		}
	}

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
		return domain.RetentionStats{}, fmt.Errorf("persist maintenance_runs: %w", err)
	}

	s.retMu.Lock()
	s.lastRunAt = &runAt
	s.prunedLastRun = pruned
	s.rolledUpLastRun = rolledUp
	s.retMu.Unlock()

	return s.getRetentionStatsQ(ctx, lockConn)
}

func pruneOutputDictionariesConn(ctx context.Context, conn *pgxpool.Conn, cutoff, maxAgeCutoff time.Time) (int64, error) {
	var hasOld bool
	if err := conn.QueryRow(ctx, `
		WITH newest AS (
			SELECT DISTINCT ON (family_key) dict_id
			FROM output_dictionaries
			ORDER BY family_key, created_at DESC, dict_id DESC
		)
		SELECT EXISTS (
			SELECT 1
			FROM output_dictionaries od
			WHERE (od.last_used_at < $1 AND NOT EXISTS (SELECT 1 FROM newest n WHERE n.dict_id = od.dict_id))
			   OR od.last_used_at < $2
		)
	`, cutoff, maxAgeCutoff).Scan(&hasOld); err != nil {
		return 0, err
	}
	if !hasOld {
		return 0, nil
	}
	var total int64
	for {
		tag, err := conn.Exec(ctx, `
			WITH newest AS (
				SELECT DISTINCT ON (family_key) dict_id
				FROM output_dictionaries
				ORDER BY family_key, created_at DESC, dict_id DESC
			)
			DELETE FROM output_dictionaries
			WHERE dict_id IN (
				SELECT od.dict_id
				FROM output_dictionaries od
				WHERE (
					(od.last_used_at < $1 AND NOT EXISTS (SELECT 1 FROM newest n WHERE n.dict_id = od.dict_id))
					OR od.last_used_at < $2
				)
				  AND NOT EXISTS (SELECT 1 FROM host_states hs WHERE hs.long_output_dict_id = od.dict_id)
				  AND NOT EXISTS (SELECT 1 FROM service_states ss WHERE ss.long_output_dict_id = od.dict_id)
				LIMIT $3
			)
		`, cutoff, maxAgeCutoff, retentionBatchSize)
		if err != nil {
			return total, err
		}
		n := tag.RowsAffected()
		total += n
		if n < int64(retentionBatchSize) {
			break
		}
	}
	return total, nil
}

func pruneConfigRevisionsConn(ctx context.Context, conn *pgxpool.Conn, cutoff time.Time, keepPerPath int) (int64, error) {
	var hasOld bool
	if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM config_revisions WHERE created_at < $1)", cutoff).Scan(&hasOld); err != nil {
		return 0, err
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
			return total, err
		}
		n := tag.RowsAffected()
		total += n
		if n < int64(retentionBatchSize) {
			break
		}
	}
	return total, nil
}

func dropExpiredPerfdataPartitionsConn(ctx context.Context, conn *pgxpool.Conn, perfdataCutoff time.Time) (int64, error) {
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
		return 0, err
	}
	type partInfo struct {
		name          string
		estRows       int64
		detachPending bool
	}
	var candidates []partInfo
	for rows.Next() {
		var pi partInfo
		if err := rows.Scan(&pi.name, &pi.estRows, &pi.detachPending); err != nil {
			rows.Close()
			return 0, err
		}
		candidates = append(candidates, pi)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	// Apply session-scoped lock_timeout and always RESET before releasing conn to pool.
	// PostgreSQL 16 rejects DETACH PARTITION ... CONCURRENTLY when a DEFAULT partition
	// exists (SQLSTATE 55000), so detach non-concurrently under lock_timeout='5s' before DROP.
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
		expired = append(expired, pi)
	}
	if len(expired) == 0 {
		return 0, nil
	}

	if _, err := conn.Exec(ctx, "SET lock_timeout = '5s'"); err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		slog.Warn("skipping expired perfdata partition drop: failed to set lock_timeout", "error", err)
		return 0, nil
	}
	defer func() {
		resetCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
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
			if _, err := conn.Exec(ctx, "ALTER TABLE perfdata_points DETACH PARTITION "+ident); err != nil {
				if ctx.Err() != nil {
					return droppedRows, ctx.Err()
				}
				slog.Warn("skipping expired perfdata partition detach", "partition", pi.name, "error", err)
				continue
			}
		}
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
		return stats, fmt.Errorf("query retention stats: %w", err)
	}
	for rows.Next() {
		var tbl string
		var cnt int64
		if scanErr := rows.Scan(&tbl, &cnt); scanErr != nil {
			rows.Close()
			return stats, scanErr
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
		return stats, err
	}
	rows.Close()

	// output_dictionaries is small (bounded by families/history); use an exact count
	// so newly saved dictionaries are immediately visible without waiting for pgstat flush.
	if err := q.QueryRow(ctx, "SELECT COUNT(*) FROM output_dictionaries").Scan(&stats.OutputDictionaryRows); err != nil {
		return stats, err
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
		return stats, fmt.Errorf("query maintenance_runs: %w", err)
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
