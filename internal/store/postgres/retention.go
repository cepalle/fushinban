// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

func normalizeRetentionPolicy(policy store.RetentionPolicy) store.RetentionPolicy {
	def := store.DefaultRetentionPolicy()
	if policy.PerfdataDays <= 0 {
		policy.PerfdataDays = def.PerfdataDays
	}
	if policy.HourlyRollupDays <= 0 {
		policy.HourlyRollupDays = def.HourlyRollupDays
	}
	if policy.HistoryDays <= 0 {
		policy.HistoryDays = def.HistoryDays
	}
	if policy.NotificationDays <= 0 {
		policy.NotificationDays = def.NotificationDays
	}
	if policy.AuditDays <= 0 {
		policy.AuditDays = def.AuditDays
	}
	return policy
}

const retentionAdvisoryLockID int64 = 776877707779

// RunRetentionMaintenance aggregates raw perfdata_points into perfdata_hourly
// and prunes expired rows across time-series, history, notification, and audit tables.
// Guarded by a PostgreSQL advisory lock so active-active Brokers and manual prune calls
// never collide or deadlock, and uses an incremental 2h rollup watermark on steady-state runs.
func (s *Store) RunRetentionMaintenance(ctx context.Context, policy store.RetentionPolicy) (domain.RetentionStats, error) {
	policy = normalizeRetentionPolicy(policy)
	now := time.Now().UTC()

	lockConn, err := s.pool.Acquire(ctx)
	if err != nil {
		return domain.RetentionStats{}, fmt.Errorf("acquire retention lock conn: %w", err)
	}
	defer lockConn.Release()

	var locked bool
	if err := lockConn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", retentionAdvisoryLockID).Scan(&locked); err != nil {
		return domain.RetentionStats{}, fmt.Errorf("acquire retention advisory lock: %w", err)
	}
	if !locked {
		return s.GetRetentionStats(ctx)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = lockConn.Exec(unlockCtx, "SELECT pg_advisory_unlock($1)", retentionAdvisoryLockID)
		cancel()
	}()

	perfdataCutoff := now.Add(-time.Duration(policy.PerfdataDays) * 24 * time.Hour)
	hourlyCutoff := now.Add(-time.Duration(policy.HourlyRollupDays) * 24 * time.Hour)
	historyCutoff := now.Add(-time.Duration(policy.HistoryDays) * 24 * time.Hour)
	notifCutoff := now.Add(-time.Duration(policy.NotificationDays) * 24 * time.Hour)
	auditCutoff := now.Add(-time.Duration(policy.AuditDays) * 24 * time.Hour)

	// Step 1: Roll up perfdata_points incrementally since last run (or hourlyCutoff on cold start).
	// On steady-state hourly ticks this scans only the last ~2 hours instead of 50M rows over 7-90 days.
	rollupFrom := hourlyCutoff
	s.retMu.RLock()
	if s.lastRunAt != nil {
		incFrom := s.lastRunAt.Add(-2 * time.Hour)
		if incFrom.After(rollupFrom) {
			rollupFrom = incFrom
		}
	}
	s.retMu.RUnlock()

	rollupTag, err := s.pool.Exec(ctx, `
		INSERT INTO perfdata_hourly (bucket, host_name, service_desc, metric, avg_val, min_val, max_val, samples, uom, warn, crit)
		SELECT
			date_trunc('hour', time) AS bucket,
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
		WHERE time >= $1
		GROUP BY date_trunc('hour', time), host_name, service_desc, metric
		ON CONFLICT (bucket, host_name, service_desc, metric) DO UPDATE SET
			avg_val = EXCLUDED.avg_val,
			min_val = EXCLUDED.min_val,
			max_val = EXCLUDED.max_val,
			samples = EXCLUDED.samples,
			uom = EXCLUDED.uom,
			warn = EXCLUDED.warn,
			crit = EXCLUDED.crit
		WHERE perfdata_hourly.samples IS DISTINCT FROM EXCLUDED.samples
		   OR perfdata_hourly.avg_val IS DISTINCT FROM EXCLUDED.avg_val
	`, rollupFrom)
	if err != nil {
		return domain.RetentionStats{}, fmt.Errorf("rollup perfdata_hourly: %w", err)
	}
	rolledUp := rollupTag.RowsAffected()

	// Step 2: Prune rows older than their configured TTL cutoffs (including expired downtimes/acks).
	type pruneStep struct {
		name   string
		sql    string
		cutoff time.Time
	}
	steps := []pruneStep{
		{name: "perfdata_points", sql: "DELETE FROM perfdata_points WHERE time < $1", cutoff: perfdataCutoff},
		{name: "perfdata_hourly", sql: "DELETE FROM perfdata_hourly WHERE bucket < $1", cutoff: hourlyCutoff},
		{name: "state_history", sql: "DELETE FROM state_history WHERE occurred_at < $1", cutoff: historyCutoff},
		{name: "notifications", sql: "DELETE FROM notifications WHERE occurred_at < $1", cutoff: notifCutoff},
		{name: "audit_log", sql: "DELETE FROM audit_log WHERE occurred_at < $1", cutoff: auditCutoff},
		{name: "downtimes", sql: "DELETE FROM downtimes WHERE end_time < $1 AND (cancelled = TRUE OR active = FALSE)", cutoff: historyCutoff},
		{name: "contact_downtimes", sql: "DELETE FROM contact_downtimes WHERE end_time < $1 AND (cancelled = TRUE OR active = FALSE)", cutoff: historyCutoff},
		{name: "acknowledgements", sql: "DELETE FROM acknowledgements WHERE active = FALSE AND created_at < $1", cutoff: historyCutoff},
	}

	var pruned int64
	for _, stp := range steps {
		tag, err := s.pool.Exec(ctx, stp.sql, stp.cutoff)
		if err != nil {
			return domain.RetentionStats{}, fmt.Errorf("prune %s: %w", stp.name, err)
		}
		pruned += tag.RowsAffected()
	}

	runAt := time.Now().UTC()
	s.retMu.Lock()
	s.lastRunAt = &runAt
	s.prunedLastRun = pruned
	s.rolledUpLastRun = rolledUp
	s.retMu.Unlock()

	return s.GetRetentionStats(ctx)
}

// GetRetentionStats returns current row counts across retained tables and last maintenance metadata.
func (s *Store) GetRetentionStats(ctx context.Context) (domain.RetentionStats, error) {
	var stats domain.RetentionStats
	err := s.pool.QueryRow(ctx, `
		SELECT
			(SELECT COUNT(*) FROM perfdata_points),
			(SELECT COUNT(*) FROM perfdata_hourly),
			(SELECT COUNT(*) FROM state_history),
			(SELECT COUNT(*) FROM notifications),
			(SELECT COUNT(*) FROM audit_log)
	`).Scan(
		&stats.PerfdataRows,
		&stats.HourlyRollupRows,
		&stats.HistoryRows,
		&stats.NotificationRows,
		&stats.AuditRows,
	)
	if err != nil {
		return stats, fmt.Errorf("query retention stats: %w", err)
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
