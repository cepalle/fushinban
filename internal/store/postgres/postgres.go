// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

// OpenOptions configures PostgreSQL connection pooling and startup migrations.
type OpenOptions struct {
	AutoMigrate bool
	MaxConns    int32
	MinConns    int32
}

// Store implements store.Store and all Wave 1 coordination/security/pagination
// interfaces backed by PostgreSQL 16 via pgxpool.
type Store struct {
	pool      *pgxpool.Pool
	listenCfg *pgx.ConnConfig

	retMu           sync.RWMutex
	lastRunAt       *time.Time
	prunedLastRun   int64
	rolledUpLastRun int64

	droppedPublish  atomic.Int64
	droppedDispatch atomic.Int64
}

var (
	_ store.Store                   = (*Store)(nil)
	_ store.BrokBatchStore          = (*Store)(nil)
	_ store.LeaseStore              = (*Store)(nil)
	_ store.BrokCursorStore         = (*Store)(nil)
	_ store.FencedStateStore        = (*Store)(nil)
	_ store.PaginatedStateStore     = (*Store)(nil)
	_ store.CanonicalConfigStore    = (*Store)(nil)
	_ store.AuthSecurityStore       = (*Store)(nil)
	_ store.NotificationOutboxStore = (*Store)(nil)
)

// Open connects to PostgreSQL with high-throughput defaults, verifies connectivity,
// and automatically applies embedded migrations (AutoMigrate: true).
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	return OpenWithOptions(ctx, databaseURL, OpenOptions{AutoMigrate: true})
}

// OpenWithOptions connects to PostgreSQL using explicit pool and migration controls.
// Explicit pool_max_conns / pool_min_conns parameters in databaseURL are always respected
// unless overridden via opts.MaxConns / opts.MinConns.
func OpenWithOptions(ctx context.Context, databaseURL string, opts OpenOptions) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}

	if opts.MaxConns > 0 {
		cfg.MaxConns = opts.MaxConns
	} else if !dsnHasParam(databaseURL, "pool_max_conns") && cfg.MaxConns < 32 {
		cfg.MaxConns = 64
	}

	if opts.MinConns > 0 {
		cfg.MinConns = opts.MinConns
	} else if !dsnHasParam(databaseURL, "pool_min_conns") && cfg.MinConns < 4 {
		cfg.MinConns = 4
	}

	if cfg.MaxConns > 0 && cfg.MinConns > cfg.MaxConns {
		cfg.MinConns = cfg.MaxConns
	}

	if !dsnHasParam(databaseURL, "pool_max_conn_lifetime") {
		cfg.MaxConnLifetime = 30 * time.Minute
	}
	if !dsnHasParam(databaseURL, "pool_max_conn_idle_time") {
		cfg.MaxConnIdleTime = 5 * time.Minute
	}
	if !dsnHasParam(databaseURL, "pool_health_check_period") {
		cfg.HealthCheckPeriod = 30 * time.Second
	}

	listenCfg := cfg.ConnConfig.Copy()

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open postgres pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	if opts.AutoMigrate {
		if err := Migrate(ctx, pool); err != nil {
			pool.Close()
			return nil, err
		}
	}
	return &Store{pool: pool, listenCfg: listenCfg}, nil
}

// dsnHasParam reports whether a PostgreSQL URI or keyword/value DSN explicitly specifies key.
func dsnHasParam(dsn, key string) bool {
	trimmed := strings.TrimSpace(dsn)
	if strings.HasPrefix(trimmed, "postgres://") || strings.HasPrefix(trimmed, "postgresql://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return false
		}
		for k := range u.Query() {
			if strings.EqualFold(k, key) {
				return true
			}
		}
		return false
	}
	lowerKey := strings.ToLower(key) + "="
	for _, tok := range strings.Fields(trimmed) {
		if strings.HasPrefix(strings.ToLower(tok), lowerKey) {
			return true
		}
	}
	return false
}

// Pool exposes the underlying pgxpool.Pool for advanced CLI/migration tooling.
func (s *Store) Pool() *pgxpool.Pool            { return s.pool }
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
func (s *Store) Close()                         { s.pool.Close() }

const hostUpsertSQL = `
INSERT INTO host_states (
	name, alias, address, realm, host_groups, parents,
	state, state_type, attempt, max_attempts,
	output, long_output, perfdata, perfdata_raw,
	latency_ms, execution_time_ms,
	last_check, next_check, last_state_change, last_hard_state_change,
	last_hard_state, last_notification, notification_number, problem_started_at,
	flapping, percent_state_change, state_history,
	acknowledged, in_downtime, downtime_depth,
	active_checks_enabled, passive_checks_enabled, notifications_enabled,
	business_impact, effective_business_impact,
	is_problem, is_impact, source_problems, impacts,
	check_command, event_handler, event_handler_enabled, active_modulations,
	notes, notes_url, action_url, icon_image, icon_image_alt, coords_2d,
	scheduler_name, custom_vars, updated_at,
	scheduler_epoch, brok_seq
) VALUES (
	$1,$2,$3,$4,$5,$6,
	$7,$8,$9,$10,
	$11,$12,$13,$14,
	$15,$16,
	$17,$18,$19,$20,
	$21,$22,$23,$24,
	$25,$26,$27,
	$28,$29,$30,
	$31,$32,$33,
	$34,$35,
	$36,$37,$38,$39,
	$40,$41,$42,$43,
	$44,$45,$46,$47,$48,$49,
	$50,$51,$52,
	$53,$54
)
ON CONFLICT (name) DO UPDATE SET
	alias=EXCLUDED.alias, address=EXCLUDED.address, realm=EXCLUDED.realm,
	host_groups=CASE WHEN host_states.host_groups IS DISTINCT FROM EXCLUDED.host_groups THEN EXCLUDED.host_groups ELSE host_states.host_groups END,
	parents=CASE WHEN host_states.parents IS DISTINCT FROM EXCLUDED.parents THEN EXCLUDED.parents ELSE host_states.parents END,
	state=EXCLUDED.state, state_type=EXCLUDED.state_type,
	attempt=EXCLUDED.attempt, max_attempts=EXCLUDED.max_attempts,
	output=EXCLUDED.output,
	long_output=CASE WHEN host_states.long_output IS DISTINCT FROM EXCLUDED.long_output THEN EXCLUDED.long_output ELSE host_states.long_output END,
	perfdata=CASE WHEN host_states.perfdata IS DISTINCT FROM EXCLUDED.perfdata THEN EXCLUDED.perfdata ELSE host_states.perfdata END,
	perfdata_raw=EXCLUDED.perfdata_raw,
	latency_ms=EXCLUDED.latency_ms, execution_time_ms=EXCLUDED.execution_time_ms,
	last_check=EXCLUDED.last_check, next_check=EXCLUDED.next_check,
	last_state_change=EXCLUDED.last_state_change, last_hard_state_change=EXCLUDED.last_hard_state_change,
	last_hard_state=EXCLUDED.last_hard_state, last_notification=EXCLUDED.last_notification,
	notification_number=EXCLUDED.notification_number, problem_started_at=EXCLUDED.problem_started_at,
	flapping=EXCLUDED.flapping, percent_state_change=EXCLUDED.percent_state_change,
	state_history=CASE WHEN host_states.state_history IS DISTINCT FROM EXCLUDED.state_history THEN EXCLUDED.state_history ELSE host_states.state_history END,
	acknowledged=EXCLUDED.acknowledged, in_downtime=EXCLUDED.in_downtime,
	downtime_depth=EXCLUDED.downtime_depth,
	active_checks_enabled=EXCLUDED.active_checks_enabled,
	passive_checks_enabled=EXCLUDED.passive_checks_enabled,
	notifications_enabled=EXCLUDED.notifications_enabled,
	business_impact=EXCLUDED.business_impact,
	effective_business_impact=EXCLUDED.effective_business_impact,
	is_problem=EXCLUDED.is_problem, is_impact=EXCLUDED.is_impact,
	source_problems=CASE WHEN host_states.source_problems IS DISTINCT FROM EXCLUDED.source_problems THEN EXCLUDED.source_problems ELSE host_states.source_problems END,
	impacts=CASE WHEN host_states.impacts IS DISTINCT FROM EXCLUDED.impacts THEN EXCLUDED.impacts ELSE host_states.impacts END,
	check_command=EXCLUDED.check_command,
	event_handler=EXCLUDED.event_handler,
	event_handler_enabled=EXCLUDED.event_handler_enabled,
	active_modulations=CASE WHEN host_states.active_modulations IS DISTINCT FROM EXCLUDED.active_modulations THEN EXCLUDED.active_modulations ELSE host_states.active_modulations END,
	notes=CASE WHEN host_states.notes IS DISTINCT FROM EXCLUDED.notes THEN EXCLUDED.notes ELSE host_states.notes END,
	notes_url=CASE WHEN host_states.notes_url IS DISTINCT FROM EXCLUDED.notes_url THEN EXCLUDED.notes_url ELSE host_states.notes_url END,
	action_url=CASE WHEN host_states.action_url IS DISTINCT FROM EXCLUDED.action_url THEN EXCLUDED.action_url ELSE host_states.action_url END,
	icon_image=CASE WHEN host_states.icon_image IS DISTINCT FROM EXCLUDED.icon_image THEN EXCLUDED.icon_image ELSE host_states.icon_image END,
	icon_image_alt=CASE WHEN host_states.icon_image_alt IS DISTINCT FROM EXCLUDED.icon_image_alt THEN EXCLUDED.icon_image_alt ELSE host_states.icon_image_alt END,
	coords_2d=CASE WHEN host_states.coords_2d IS DISTINCT FROM EXCLUDED.coords_2d THEN EXCLUDED.coords_2d ELSE host_states.coords_2d END,
	scheduler_name=EXCLUDED.scheduler_name,
	custom_vars=CASE WHEN host_states.custom_vars IS DISTINCT FROM EXCLUDED.custom_vars THEN EXCLUDED.custom_vars ELSE host_states.custom_vars END,
	updated_at=EXCLUDED.updated_at,
	scheduler_epoch=EXCLUDED.scheduler_epoch,
	brok_seq=CASE
		WHEN EXCLUDED.scheduler_epoch > host_states.scheduler_epoch THEN EXCLUDED.brok_seq
		WHEN EXCLUDED.brok_seq > 0 THEN EXCLUDED.brok_seq
		ELSE host_states.brok_seq
	END
WHERE EXCLUDED.scheduler_epoch > host_states.scheduler_epoch
   OR (EXCLUDED.scheduler_epoch = host_states.scheduler_epoch
       AND (EXCLUDED.brok_seq >= host_states.brok_seq OR EXCLUDED.brok_seq = 0))
`

const serviceUpsertSQL = `
INSERT INTO service_states (
	host_name, description, display_name, realm, service_groups,
	state, state_type, attempt, max_attempts,
	output, long_output, perfdata, perfdata_raw,
	latency_ms, execution_time_ms,
	last_check, next_check, last_state_change, last_hard_state_change,
	last_hard_state, last_notification, notification_number, problem_started_at,
	flapping, percent_state_change, state_history,
	acknowledged, in_downtime, downtime_depth,
	active_checks_enabled, passive_checks_enabled, notifications_enabled,
	business_impact, effective_business_impact,
	is_problem, is_impact, source_problems, impacts,
	bp_rule, bp_explanation, check_command, event_handler, event_handler_enabled, active_modulations,
	notes, notes_url, action_url, icon_image, icon_image_alt, coords_2d,
	scheduler_name, custom_vars, updated_at,
	scheduler_epoch, brok_seq
) VALUES (
	$1,$2,$3,$4,$5,
	$6,$7,$8,$9,
	$10,$11,$12,$13,
	$14,$15,
	$16,$17,$18,$19,
	$20,$21,$22,$23,
	$24,$25,$26,
	$27,$28,$29,
	$30,$31,$32,
	$33,$34,
	$35,$36,$37,$38,
	$39,$40,$41,$42,$43,$44,
	$45,$46,$47,$48,$49,$50,
	$51,$52,$53,
	$54,$55
)
ON CONFLICT (host_name, description) DO UPDATE SET
	display_name=EXCLUDED.display_name, realm=EXCLUDED.realm,
	service_groups=CASE WHEN service_states.service_groups IS DISTINCT FROM EXCLUDED.service_groups THEN EXCLUDED.service_groups ELSE service_states.service_groups END,
	state=EXCLUDED.state, state_type=EXCLUDED.state_type,
	attempt=EXCLUDED.attempt, max_attempts=EXCLUDED.max_attempts,
	output=EXCLUDED.output,
	long_output=CASE WHEN service_states.long_output IS DISTINCT FROM EXCLUDED.long_output THEN EXCLUDED.long_output ELSE service_states.long_output END,
	perfdata=CASE WHEN service_states.perfdata IS DISTINCT FROM EXCLUDED.perfdata THEN EXCLUDED.perfdata ELSE service_states.perfdata END,
	perfdata_raw=EXCLUDED.perfdata_raw,
	latency_ms=EXCLUDED.latency_ms, execution_time_ms=EXCLUDED.execution_time_ms,
	last_check=EXCLUDED.last_check, next_check=EXCLUDED.next_check,
	last_state_change=EXCLUDED.last_state_change, last_hard_state_change=EXCLUDED.last_hard_state_change,
	last_hard_state=EXCLUDED.last_hard_state, last_notification=EXCLUDED.last_notification,
	notification_number=EXCLUDED.notification_number, problem_started_at=EXCLUDED.problem_started_at,
	flapping=EXCLUDED.flapping, percent_state_change=EXCLUDED.percent_state_change,
	state_history=CASE WHEN service_states.state_history IS DISTINCT FROM EXCLUDED.state_history THEN EXCLUDED.state_history ELSE service_states.state_history END,
	acknowledged=EXCLUDED.acknowledged, in_downtime=EXCLUDED.in_downtime,
	downtime_depth=EXCLUDED.downtime_depth,
	active_checks_enabled=EXCLUDED.active_checks_enabled,
	passive_checks_enabled=EXCLUDED.passive_checks_enabled,
	notifications_enabled=EXCLUDED.notifications_enabled,
	business_impact=EXCLUDED.business_impact,
	effective_business_impact=EXCLUDED.effective_business_impact,
	is_problem=EXCLUDED.is_problem, is_impact=EXCLUDED.is_impact,
	source_problems=CASE WHEN service_states.source_problems IS DISTINCT FROM EXCLUDED.source_problems THEN EXCLUDED.source_problems ELSE service_states.source_problems END,
	impacts=CASE WHEN service_states.impacts IS DISTINCT FROM EXCLUDED.impacts THEN EXCLUDED.impacts ELSE service_states.impacts END,
	bp_rule=EXCLUDED.bp_rule,
	bp_explanation=CASE WHEN service_states.bp_explanation IS DISTINCT FROM EXCLUDED.bp_explanation THEN EXCLUDED.bp_explanation ELSE service_states.bp_explanation END,
	check_command=EXCLUDED.check_command,
	event_handler=EXCLUDED.event_handler,
	event_handler_enabled=EXCLUDED.event_handler_enabled,
	active_modulations=CASE WHEN service_states.active_modulations IS DISTINCT FROM EXCLUDED.active_modulations THEN EXCLUDED.active_modulations ELSE service_states.active_modulations END,
	notes=CASE WHEN service_states.notes IS DISTINCT FROM EXCLUDED.notes THEN EXCLUDED.notes ELSE service_states.notes END,
	notes_url=CASE WHEN service_states.notes_url IS DISTINCT FROM EXCLUDED.notes_url THEN EXCLUDED.notes_url ELSE service_states.notes_url END,
	action_url=CASE WHEN service_states.action_url IS DISTINCT FROM EXCLUDED.action_url THEN EXCLUDED.action_url ELSE service_states.action_url END,
	icon_image=CASE WHEN service_states.icon_image IS DISTINCT FROM EXCLUDED.icon_image THEN EXCLUDED.icon_image ELSE service_states.icon_image END,
	icon_image_alt=CASE WHEN service_states.icon_image_alt IS DISTINCT FROM EXCLUDED.icon_image_alt THEN EXCLUDED.icon_image_alt ELSE service_states.icon_image_alt END,
	coords_2d=CASE WHEN service_states.coords_2d IS DISTINCT FROM EXCLUDED.coords_2d THEN EXCLUDED.coords_2d ELSE service_states.coords_2d END,
	scheduler_name=EXCLUDED.scheduler_name,
	custom_vars=CASE WHEN service_states.custom_vars IS DISTINCT FROM EXCLUDED.custom_vars THEN EXCLUDED.custom_vars ELSE service_states.custom_vars END,
	updated_at=EXCLUDED.updated_at,
	scheduler_epoch=EXCLUDED.scheduler_epoch,
	brok_seq=CASE
		WHEN EXCLUDED.scheduler_epoch > service_states.scheduler_epoch THEN EXCLUDED.brok_seq
		WHEN EXCLUDED.brok_seq > 0 THEN EXCLUDED.brok_seq
		ELSE service_states.brok_seq
	END
WHERE EXCLUDED.scheduler_epoch > service_states.scheduler_epoch
   OR (EXCLUDED.scheduler_epoch = service_states.scheduler_epoch
       AND (EXCLUDED.brok_seq >= service_states.brok_seq OR EXCLUDED.brok_seq = 0))
`

// hostArgs builds the canonical 54-column parameter slice for hostUpsertSQL.
func hostArgs(h domain.HostStatus, epoch, brokSeq int64) []any {
	updated := h.UpdatedAt
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	return []any{
		pg(h.Name), pg(h.Alias), pg(h.Address), pg(h.Realm), mustJSON(h.HostGroups, "[]"), mustJSON(h.Parents, "[]"),
		int(h.State), int(h.StateType), h.Attempt, h.MaxAttempts,
		pg(h.Output), pg(h.LongOutput), mustJSON(h.Perfdata, "[]"), pg(h.PerfdataRaw),
		h.LatencyMs, h.ExecutionTimeMs,
		h.LastCheck, h.NextCheck, h.LastStateChange, h.LastHardStateChange,
		int(h.LastHardState), h.LastNotification, h.NotificationNumber, h.ProblemStartedAt,
		h.Flapping, h.PercentStateChange, mustJSON(h.StateHistory, "[]"),
		h.Acknowledged, h.InDowntime, h.DowntimeDepth,
		h.ActiveChecksEnabled, h.PassiveChecksEnabled, h.NotificationsEnabled,
		int(h.BusinessImpact), int(h.EffectiveBusinessImpact),
		h.IsProblem, h.IsImpact, mustJSON(h.SourceProblems, "[]"), mustJSON(h.Impacts, "[]"),
		pg(h.CheckCommand), pg(h.EventHandler), h.EventHandlerEnabled, mustJSON(h.ActiveModulations, "[]"),
		pg(h.Notes), pg(h.NotesURL), pg(h.ActionURL), pg(h.IconImage), pg(h.IconImageAlt), pg(h.Coords2D),
		pg(h.SchedulerName), mustJSON(h.CustomVars, "{}"), updated,
		epoch, brokSeq,
	}
}

// serviceArgs builds the canonical 55-column parameter slice for serviceUpsertSQL.
func serviceArgs(svc domain.ServiceStatus, epoch, brokSeq int64) []any {
	updated := svc.UpdatedAt
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	return []any{
		pg(svc.HostName), pg(svc.Description), pg(svc.DisplayName), pg(svc.Realm), mustJSON(svc.ServiceGroups, "[]"),
		int(svc.State), int(svc.StateType), svc.Attempt, svc.MaxAttempts,
		pg(svc.Output), pg(svc.LongOutput), mustJSON(svc.Perfdata, "[]"), pg(svc.PerfdataRaw),
		svc.LatencyMs, svc.ExecutionTimeMs,
		svc.LastCheck, svc.NextCheck, svc.LastStateChange, svc.LastHardStateChange,
		int(svc.LastHardState), svc.LastNotification, svc.NotificationNumber, svc.ProblemStartedAt,
		svc.Flapping, svc.PercentStateChange, mustJSON(svc.StateHistory, "[]"),
		svc.Acknowledged, svc.InDowntime, svc.DowntimeDepth,
		svc.ActiveChecksEnabled, svc.PassiveChecksEnabled, svc.NotificationsEnabled,
		int(svc.BusinessImpact), int(svc.EffectiveBusinessImpact),
		svc.IsProblem, svc.IsImpact, mustJSON(svc.SourceProblems, "[]"), mustJSON(svc.Impacts, "[]"),
		pg(svc.BPRule), pg(svc.BPExplanation), pg(svc.CheckCommand), pg(svc.EventHandler), svc.EventHandlerEnabled, mustJSON(svc.ActiveModulations, "[]"),
		pg(svc.Notes), pg(svc.NotesURL), pg(svc.ActionURL), pg(svc.IconImage), pg(svc.IconImageAlt), pg(svc.Coords2D),
		pg(svc.SchedulerName), mustJSON(svc.CustomVars, "{}"), updated,
		epoch, brokSeq,
	}
}

func (s *Store) UpsertHostStatus(ctx context.Context, h domain.HostStatus) error {
	_, err := s.pool.Exec(ctx, hostUpsertSQL, hostArgs(h, 0, 0)...)
	return err
}

func (s *Store) UpsertServiceStatus(ctx context.Context, svc domain.ServiceStatus) error {
	_, err := s.pool.Exec(ctx, serviceUpsertSQL, serviceArgs(svc, 0, 0)...)
	return err
}

func (s *Store) SyncSchedulerState(ctx context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	return s.SyncSchedulerStateFenced(ctx, schedulerName, 0, hosts, services)
}

// SyncSchedulerStateFenced atomically synchronizes a Scheduler's host/service inventory
// guarded by monotonic scheduler_epoch fencing so stale/zombie Schedulers cannot regress
// newer state or delete rows owned by a newer epoch.
func (s *Store) SyncSchedulerStateFenced(ctx context.Context, schedulerName string, epoch int64, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := syncSchedulerStateTx(ctx, tx, schedulerName, epoch, hosts, services); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func syncSchedulerStateTx(ctx context.Context, tx pgx.Tx, schedulerName string, epoch int64, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	if schedulerName != "" && epoch > 0 {
		var maxEpoch int64
		if err := tx.QueryRow(ctx, `
			SELECT GREATEST(
				COALESCE((SELECT scheduler_epoch FROM brok_cursors WHERE scheduler_name = $1), 0),
				COALESCE((SELECT MAX(scheduler_epoch) FROM host_states WHERE scheduler_name = $1), 0),
				COALESCE((SELECT MAX(scheduler_epoch) FROM service_states WHERE scheduler_name = $1), 0)
			)
		`, schedulerName).Scan(&maxEpoch); err != nil {
			return err
		}
		if maxEpoch > epoch {
			return store.ErrStaleEpoch
		}
	}

	// Sort by primary key before batched upserts to guarantee deadlock-free lock acquisition.
	sortedHosts := make([]domain.HostStatus, len(hosts))
	copy(sortedHosts, hosts)
	sort.Slice(sortedHosts, func(i, j int) bool { return sortedHosts[i].Name < sortedHosts[j].Name })

	sortedSvcs := make([]domain.ServiceStatus, len(services))
	copy(sortedSvcs, services)
	sort.Slice(sortedSvcs, func(i, j int) bool {
		if sortedSvcs[i].HostName != sortedSvcs[j].HostName {
			return sortedSvcs[i].HostName < sortedSvcs[j].HostName
		}
		return sortedSvcs[i].Description < sortedSvcs[j].Description
	})

	const batchChunk = 500
	for start := 0; start < len(sortedHosts); start += batchChunk {
		end := min(start+batchChunk, len(sortedHosts))
		batch := &pgx.Batch{}
		for i := start; i < end; i++ {
			h := sortedHosts[i]
			h.SchedulerName = schedulerName
			batch.Queue(hostUpsertSQL, hostArgs(h, epoch, 0)...)
		}
		br := tx.SendBatch(ctx, batch)
		for i := start; i < end; i++ {
			if _, execErr := br.Exec(); execErr != nil {
				_ = br.Close()
				return execErr
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
	}

	for start := 0; start < len(sortedSvcs); start += batchChunk {
		end := min(start+batchChunk, len(sortedSvcs))
		batch := &pgx.Batch{}
		for i := start; i < end; i++ {
			svc := sortedSvcs[i]
			svc.SchedulerName = schedulerName
			batch.Queue(serviceUpsertSQL, serviceArgs(svc, epoch, 0)...)
		}
		br := tx.SendBatch(ctx, batch)
		for i := start; i < end; i++ {
			if _, execErr := br.Exec(); execErr != nil {
				_ = br.Close()
				return execErr
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
	}

	if schedulerName != "" {
		if len(sortedHosts) == 0 {
			if _, err := tx.Exec(ctx, "DELETE FROM host_states WHERE scheduler_name = $1 AND scheduler_epoch <= $2", schedulerName, epoch); err != nil {
				return err
			}
		} else {
			// Hash anti-join via temporary COPY table avoids O(H^2) NOT (name = ANY($2)) scans at scale.
			if _, err := tx.Exec(ctx, "CREATE TEMP TABLE IF NOT EXISTS tmp_sync_hosts (name TEXT PRIMARY KEY) ON COMMIT DROP; TRUNCATE tmp_sync_hosts"); err != nil {
				return err
			}
			rows := make([][]any, len(sortedHosts))
			for i, h := range sortedHosts {
				rows[i] = []any{textenc.SanitizeUTF8(h.Name)}
			}
			if _, err := tx.CopyFrom(ctx, pgx.Identifier{"tmp_sync_hosts"}, []string{"name"}, pgx.CopyFromRows(rows)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				DELETE FROM host_states hs
				WHERE hs.scheduler_name = $1
				  AND hs.scheduler_epoch <= $2
				  AND NOT EXISTS (SELECT 1 FROM tmp_sync_hosts t WHERE t.name = hs.name)
			`, schedulerName, epoch); err != nil {
				return err
			}
		}

		if len(sortedSvcs) == 0 {
			if _, err := tx.Exec(ctx, "DELETE FROM service_states WHERE scheduler_name = $1 AND scheduler_epoch <= $2", schedulerName, epoch); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(ctx, "CREATE TEMP TABLE IF NOT EXISTS tmp_sync_svcs (host_name TEXT NOT NULL, description TEXT NOT NULL, PRIMARY KEY (host_name, description)) ON COMMIT DROP; TRUNCATE tmp_sync_svcs"); err != nil {
				return err
			}
			rows := make([][]any, len(sortedSvcs))
			for i, svc := range sortedSvcs {
				rows[i] = []any{textenc.SanitizeUTF8(svc.HostName), textenc.SanitizeUTF8(svc.Description)}
			}
			if _, err := tx.CopyFrom(ctx, pgx.Identifier{"tmp_sync_svcs"}, []string{"host_name", "description"}, pgx.CopyFromRows(rows)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				DELETE FROM service_states ss
				WHERE ss.scheduler_name = $1
				  AND ss.scheduler_epoch <= $2
				  AND NOT EXISTS (
				      SELECT 1 FROM tmp_sync_svcs t
				      WHERE t.host_name = ss.host_name AND t.description = ss.description
				  )
			`, schedulerName, epoch); err != nil {
				return err
			}
		}

		if epoch > 0 {
			if _, err := tx.Exec(ctx, `
				INSERT INTO brok_cursors (scheduler_name, scheduler_epoch, last_seq, updated_at)
				VALUES ($1, $2, 0, NOW())
				ON CONFLICT (scheduler_name) DO UPDATE SET
					scheduler_epoch = EXCLUDED.scheduler_epoch,
					last_seq = CASE WHEN EXCLUDED.scheduler_epoch > brok_cursors.scheduler_epoch THEN 0 ELSE brok_cursors.last_seq END,
					updated_at = NOW()
				WHERE EXCLUDED.scheduler_epoch >= brok_cursors.scheduler_epoch
			`, schedulerName, epoch); err != nil {
				return err
			}
		}
	}
	return nil
}

const hostSelectCols = `
	name, alias, address, realm, host_groups, parents,
	state, state_type, attempt, max_attempts,
	output, long_output, perfdata, perfdata_raw,
	latency_ms, execution_time_ms,
	last_check, next_check, last_state_change, last_hard_state_change,
	last_hard_state, last_notification, notification_number, problem_started_at,
	flapping, percent_state_change, state_history,
	acknowledged, in_downtime, downtime_depth,
	active_checks_enabled, passive_checks_enabled, notifications_enabled,
	business_impact, effective_business_impact,
	is_problem, is_impact, source_problems, impacts,
	check_command, event_handler, event_handler_enabled, active_modulations,
	notes, notes_url, action_url, icon_image, icon_image_alt, coords_2d,
	scheduler_name, custom_vars, updated_at
`

func unmarshalJSONB(raw []byte, dst any) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func scanHost(row pgx.Row) (domain.HostStatus, error) {
	var h domain.HostStatus
	var hgroups, parents, perf, hist, sources, impacts, activeMods, cv []byte
	var state, stType, lastHard, bi, effBI int
	err := row.Scan(
		&h.Name, &h.Alias, &h.Address, &h.Realm, &hgroups, &parents,
		&state, &stType, &h.Attempt, &h.MaxAttempts,
		&h.Output, &h.LongOutput, &perf, &h.PerfdataRaw,
		&h.LatencyMs, &h.ExecutionTimeMs,
		&h.LastCheck, &h.NextCheck, &h.LastStateChange, &h.LastHardStateChange,
		&lastHard, &h.LastNotification, &h.NotificationNumber, &h.ProblemStartedAt,
		&h.Flapping, &h.PercentStateChange, &hist,
		&h.Acknowledged, &h.InDowntime, &h.DowntimeDepth,
		&h.ActiveChecksEnabled, &h.PassiveChecksEnabled, &h.NotificationsEnabled,
		&bi, &effBI,
		&h.IsProblem, &h.IsImpact, &sources, &impacts,
		&h.CheckCommand, &h.EventHandler, &h.EventHandlerEnabled, &activeMods,
		&h.Notes, &h.NotesURL, &h.ActionURL, &h.IconImage, &h.IconImageAlt, &h.Coords2D,
		&h.SchedulerName, &cv, &h.UpdatedAt,
	)
	if err != nil {
		return h, err
	}
	h.State = domain.HostState(state)
	h.StateType = domain.StateType(stType)
	h.LastHardState = domain.HostState(lastHard)
	h.BusinessImpact = domain.BusinessImpact(bi)
	h.EffectiveBusinessImpact = domain.BusinessImpact(effBI)
	if err := unmarshalJSONB(hgroups, &h.HostGroups); err != nil {
		return h, fmt.Errorf("decode host %s host_groups: %w", h.Name, err)
	}
	if err := unmarshalJSONB(parents, &h.Parents); err != nil {
		return h, fmt.Errorf("decode host %s parents: %w", h.Name, err)
	}
	if err := unmarshalJSONB(perf, &h.Perfdata); err != nil {
		return h, fmt.Errorf("decode host %s perfdata: %w", h.Name, err)
	}
	if err := unmarshalJSONB(hist, &h.StateHistory); err != nil {
		return h, fmt.Errorf("decode host %s state_history: %w", h.Name, err)
	}
	if err := unmarshalJSONB(sources, &h.SourceProblems); err != nil {
		return h, fmt.Errorf("decode host %s source_problems: %w", h.Name, err)
	}
	if err := unmarshalJSONB(impacts, &h.Impacts); err != nil {
		return h, fmt.Errorf("decode host %s impacts: %w", h.Name, err)
	}
	if err := unmarshalJSONB(activeMods, &h.ActiveModulations); err != nil {
		return h, fmt.Errorf("decode host %s active_modulations: %w", h.Name, err)
	}
	if err := unmarshalJSONB(cv, &h.CustomVars); err != nil {
		return h, fmt.Errorf("decode host %s custom_vars: %w", h.Name, err)
	}
	return h, nil
}

const serviceSelectCols = `
	host_name, description, display_name, realm, service_groups,
	state, state_type, attempt, max_attempts,
	output, long_output, perfdata, perfdata_raw,
	latency_ms, execution_time_ms,
	last_check, next_check, last_state_change, last_hard_state_change,
	last_hard_state, last_notification, notification_number, problem_started_at,
	flapping, percent_state_change, state_history,
	acknowledged, in_downtime, downtime_depth,
	active_checks_enabled, passive_checks_enabled, notifications_enabled,
	business_impact, effective_business_impact,
	is_problem, is_impact, source_problems, impacts,
	bp_rule, bp_explanation, check_command, event_handler, event_handler_enabled, active_modulations,
	notes, notes_url, action_url, icon_image, icon_image_alt, coords_2d,
	scheduler_name, custom_vars, updated_at
`

func scanService(row pgx.Row) (domain.ServiceStatus, error) {
	var svc domain.ServiceStatus
	var sgroups, perf, hist, sources, impacts, activeMods, cv []byte
	var state, stType, lastHard, bi, effBI int
	err := row.Scan(
		&svc.HostName, &svc.Description, &svc.DisplayName, &svc.Realm, &sgroups,
		&state, &stType, &svc.Attempt, &svc.MaxAttempts,
		&svc.Output, &svc.LongOutput, &perf, &svc.PerfdataRaw,
		&svc.LatencyMs, &svc.ExecutionTimeMs,
		&svc.LastCheck, &svc.NextCheck, &svc.LastStateChange, &svc.LastHardStateChange,
		&lastHard, &svc.LastNotification, &svc.NotificationNumber, &svc.ProblemStartedAt,
		&svc.Flapping, &svc.PercentStateChange, &hist,
		&svc.Acknowledged, &svc.InDowntime, &svc.DowntimeDepth,
		&svc.ActiveChecksEnabled, &svc.PassiveChecksEnabled, &svc.NotificationsEnabled,
		&bi, &effBI,
		&svc.IsProblem, &svc.IsImpact, &sources, &impacts,
		&svc.BPRule, &svc.BPExplanation, &svc.CheckCommand, &svc.EventHandler, &svc.EventHandlerEnabled, &activeMods,
		&svc.Notes, &svc.NotesURL, &svc.ActionURL, &svc.IconImage, &svc.IconImageAlt, &svc.Coords2D,
		&svc.SchedulerName, &cv, &svc.UpdatedAt,
	)
	if err != nil {
		return svc, err
	}
	svc.State = domain.ServiceState(state)
	svc.StateType = domain.StateType(stType)
	svc.LastHardState = domain.ServiceState(lastHard)
	svc.BusinessImpact = domain.BusinessImpact(bi)
	svc.EffectiveBusinessImpact = domain.BusinessImpact(effBI)
	if err := unmarshalJSONB(sgroups, &svc.ServiceGroups); err != nil {
		return svc, fmt.Errorf("decode service %s/%s service_groups: %w", svc.HostName, svc.Description, err)
	}
	if err := unmarshalJSONB(perf, &svc.Perfdata); err != nil {
		return svc, fmt.Errorf("decode service %s/%s perfdata: %w", svc.HostName, svc.Description, err)
	}
	if err := unmarshalJSONB(hist, &svc.StateHistory); err != nil {
		return svc, fmt.Errorf("decode service %s/%s state_history: %w", svc.HostName, svc.Description, err)
	}
	if err := unmarshalJSONB(sources, &svc.SourceProblems); err != nil {
		return svc, fmt.Errorf("decode service %s/%s source_problems: %w", svc.HostName, svc.Description, err)
	}
	if err := unmarshalJSONB(impacts, &svc.Impacts); err != nil {
		return svc, fmt.Errorf("decode service %s/%s impacts: %w", svc.HostName, svc.Description, err)
	}
	if err := unmarshalJSONB(activeMods, &svc.ActiveModulations); err != nil {
		return svc, fmt.Errorf("decode service %s/%s active_modulations: %w", svc.HostName, svc.Description, err)
	}
	if err := unmarshalJSONB(cv, &svc.CustomVars); err != nil {
		return svc, fmt.Errorf("decode service %s/%s custom_vars: %w", svc.HostName, svc.Description, err)
	}
	return svc, nil
}

func escapeLikePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

func buildHostFilterWhere(f store.HostFilter) (string, []any) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if f.State != "" {
		if st, ok := domain.ParseHostState(f.State); ok {
			conds = append(conds, "state = "+arg(int(st)))
		}
	}
	if f.Realm != "" {
		conds = append(conds, "realm = "+arg(f.Realm))
	}
	if f.HostGroup != "" {
		conds = append(conds, "host_groups @> "+arg(mustJSON([]string{f.HostGroup}, "[]"))+"::jsonb")
	}
	if f.Problem {
		conds = append(conds, "state IN (1, 2)")
	}
	if f.Unhandled {
		// Aligned with OverviewStats.UnhandledProblems: root problem, unhandled.
		conds = append(conds, "is_problem = TRUE AND state IN (1, 2) AND acknowledged = FALSE AND in_downtime = FALSE")
	}
	if f.Query != "" {
		p := arg(escapeLikePattern(f.Query))
		conds = append(conds, fmt.Sprintf(`(name ILIKE %s ESCAPE '\' OR alias ILIKE %s ESCAPE '\' OR address ILIKE %s ESCAPE '\' OR output ILIKE %s ESCAPE '\')`, p, p, p, p))
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

func hostOrderSQL(sortBy string) string {
	switch sortBy {
	case "impact":
		return " ORDER BY effective_business_impact DESC, state DESC, name ASC"
	case "state":
		return " ORDER BY state DESC, effective_business_impact DESC, name ASC"
	default:
		return " ORDER BY name ASC"
	}
}

func (s *Store) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	where, args := buildHostFilterWhere(f)
	sql := "SELECT " + hostSelectCols + " FROM host_states" + where + hostOrderSQL(f.Sort)
	if f.Limit > 0 {
		args = append(args, f.Limit)
		sql += fmt.Sprintf(" LIMIT $%d", len(args))
	}
	if f.Offset > 0 {
		args = append(args, f.Offset)
		sql += fmt.Sprintf(" OFFSET $%d", len(args))
	}
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.HostStatus
	for rows.Next() {
		h, err := scanHost(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// ListHostsPage executes SQL-side pagination and exact total counting inside a
// single read-only RepeatableRead snapshot so items and total are always consistent.
func (s *Store) ListHostsPage(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, int, error) {
	where, baseArgs := buildHostFilterWhere(f)

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var total int
	if err := tx.QueryRow(ctx, "SELECT COUNT(*)::INT FROM host_states"+where, baseArgs...).Scan(&total); err != nil {
		return nil, 0, err
	}

	offset := max(f.Offset, 0)
	if total == 0 || offset >= total {
		return nil, total, nil
	}

	args := append([]any(nil), baseArgs...)
	sql := "SELECT " + hostSelectCols + " FROM host_states" + where + hostOrderSQL(f.Sort)
	if f.Limit > 0 {
		args = append(args, f.Limit)
		sql += fmt.Sprintf(" LIMIT $%d", len(args))
	}
	if offset > 0 {
		args = append(args, offset)
		sql += fmt.Sprintf(" OFFSET $%d", len(args))
	}

	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var out []domain.HostStatus
	for rows.Next() {
		h, err := scanHost(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

func (s *Store) GetHost(ctx context.Context, name string) (*domain.HostStatus, error) {
	h, err := scanHost(s.pool.QueryRow(ctx, "SELECT "+hostSelectCols+" FROM host_states WHERE name = $1", name))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &h, nil
}

func buildServiceFilterWhere(f store.ServiceFilter) (string, []any) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if f.State != "" {
		if st, ok := domain.ParseServiceState(f.State); ok {
			conds = append(conds, "state = "+arg(int(st)))
		}
	}
	if f.HostName != "" {
		conds = append(conds, "host_name = "+arg(f.HostName))
	}
	if f.Realm != "" {
		conds = append(conds, "realm = "+arg(f.Realm))
	}
	if f.ServiceGroup != "" {
		conds = append(conds, "service_groups @> "+arg(mustJSON([]string{f.ServiceGroup}, "[]"))+"::jsonb")
	}
	if f.BPOnly {
		conds = append(conds, "bp_rule <> ''")
	}
	if f.Problem {
		conds = append(conds, "state IN (1, 2, 3)")
	}
	if f.Unhandled {
		// Aligned with OverviewStats.UnhandledProblems: root problem, unhandled.
		conds = append(conds, "is_problem = TRUE AND state IN (1, 2, 3) AND acknowledged = FALSE AND in_downtime = FALSE")
	}
	if f.Query != "" {
		p := arg(escapeLikePattern(f.Query))
		conds = append(conds, fmt.Sprintf(`(host_name ILIKE %s ESCAPE '\' OR description ILIKE %s ESCAPE '\' OR output ILIKE %s ESCAPE '\')`, p, p, p))
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

func serviceOrderSQL(sortBy string) string {
	switch sortBy {
	case "impact":
		return " ORDER BY effective_business_impact DESC, state DESC, host_name ASC, description ASC"
	case "state":
		return " ORDER BY state DESC, effective_business_impact DESC, host_name ASC, description ASC"
	default:
		return " ORDER BY host_name ASC, description ASC"
	}
}

func (s *Store) ListServices(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
	where, args := buildServiceFilterWhere(f)
	sql := "SELECT " + serviceSelectCols + " FROM service_states" + where + serviceOrderSQL(f.Sort)
	if f.Limit > 0 {
		args = append(args, f.Limit)
		sql += fmt.Sprintf(" LIMIT $%d", len(args))
	}
	if f.Offset > 0 {
		args = append(args, f.Offset)
		sql += fmt.Sprintf(" OFFSET $%d", len(args))
	}
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.ServiceStatus
	for rows.Next() {
		svc, err := scanService(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, svc)
	}
	return out, rows.Err()
}

// ListServicesPage executes SQL-side pagination and exact total counting inside a
// single read-only RepeatableRead snapshot so items and total are always consistent.
func (s *Store) ListServicesPage(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, int, error) {
	where, baseArgs := buildServiceFilterWhere(f)

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var total int
	if err := tx.QueryRow(ctx, "SELECT COUNT(*)::INT FROM service_states"+where, baseArgs...).Scan(&total); err != nil {
		return nil, 0, err
	}

	offset := max(f.Offset, 0)
	if total == 0 || offset >= total {
		return nil, total, nil
	}

	args := append([]any(nil), baseArgs...)
	sql := "SELECT " + serviceSelectCols + " FROM service_states" + where + serviceOrderSQL(f.Sort)
	if f.Limit > 0 {
		args = append(args, f.Limit)
		sql += fmt.Sprintf(" LIMIT $%d", len(args))
	}
	if offset > 0 {
		args = append(args, offset)
		sql += fmt.Sprintf(" OFFSET $%d", len(args))
	}

	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var out []domain.ServiceStatus
	for rows.Next() {
		svc, err := scanService(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, svc)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

func (s *Store) GetService(ctx context.Context, hostName, desc string) (*domain.ServiceStatus, error) {
	svc, err := scanService(s.pool.QueryRow(ctx, "SELECT "+serviceSelectCols+" FROM service_states WHERE host_name = $1 AND description = $2", hostName, desc))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &svc, nil
}

func (s *Store) ListRootProblems(ctx context.Context) ([]store.ProblemSummary, error) {
	return s.listRootProblemsLimit(ctx, 1000)
}

func (s *Store) listRootProblemsLimit(ctx context.Context, limit int) ([]store.ProblemSummary, error) {
	if limit <= 0 {
		limit = 1000
	}
	// Queries ONLY root problem rows directly via partial index WHERE is_problem = TRUE,
	// avoiding streaming & unmarshaling hundreds of thousands of impacted rows during outages.
	rows, err := s.pool.Query(ctx, `
		SELECT object_type, host_name, service_desc, state_code, state_type, output,
		       business_impact, effective_business_impact, acknowledged, in_downtime,
		       flapping, impacts, problem_started_at, last_check, realm
		FROM (
			SELECT 'host'::TEXT AS object_type, name AS host_name, ''::TEXT AS service_desc,
			       state AS state_code, state_type, output, business_impact, effective_business_impact,
			       acknowledged, in_downtime, flapping, impacts, problem_started_at, last_check, realm
			FROM host_states
			WHERE is_problem = TRUE AND state IN (1, 2)
			UNION ALL
			SELECT 'service'::TEXT AS object_type, host_name, description AS service_desc,
			       state AS state_code, state_type, output, business_impact, effective_business_impact,
			       acknowledged, in_downtime, flapping, impacts, problem_started_at, last_check, realm
			FROM service_states
			WHERE is_problem = TRUE AND state IN (1, 2, 3)
		) p
		ORDER BY effective_business_impact DESC, host_name ASC, service_desc ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []store.ProblemSummary
	for rows.Next() {
		var (
			p          store.ProblemSummary
			objType    string
			stateCode  int
			stateType  int
			bi, effBI  int
			impactsRaw []byte
		)
		if err := rows.Scan(
			&objType, &p.HostName, &p.ServiceDesc, &stateCode, &stateType, &p.Output,
			&bi, &effBI, &p.Acknowledged, &p.InDowntime,
			&p.Flapping, &impactsRaw, &p.ProblemStartedAt, &p.LastCheck, &p.Realm,
		); err != nil {
			return nil, err
		}
		p.ObjectType = domain.ObjectType(objType)
		if p.ObjectType == domain.ObjectHost {
			p.State = domain.HostState(stateCode).String()
		} else {
			p.State = domain.ServiceState(stateCode).String()
		}
		p.StateType = domain.StateType(stateType)
		p.BusinessImpact = domain.BusinessImpact(bi)
		p.EffectiveBusinessImpact = domain.BusinessImpact(effBI)
		if err := unmarshalJSONB(impactsRaw, &p.Impacts); err != nil {
			return nil, fmt.Errorf("decode root problem impacts: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetOverview computes cluster counters directly in PostgreSQL using COUNT(*) FILTER
// aggregates (O(1) RAM instead of loading 550k+ wide rows into Go memory).
func (s *Store) GetOverview(ctx context.Context) (store.OverviewStats, error) {
	stats := store.OverviewStats{
		HostsByState:    map[string]int{"UP": 0, "DOWN": 0, "UNREACHABLE": 0, "PENDING": 0},
		ServicesByState: map[string]int{"OK": 0, "WARNING": 0, "CRITICAL": 0, "UNKNOWN": 0, "PENDING": 0},
		StorageBackend:  "PostgreSQL 16",
	}

	var hUp, hDown, hUnreach, hPending, hRoot, hImp, hUnhandled int
	if err := s.pool.QueryRow(ctx, `
		SELECT
			COUNT(*)::INT,
			COUNT(*) FILTER (WHERE state = 0)::INT,
			COUNT(*) FILTER (WHERE state = 1)::INT,
			COUNT(*) FILTER (WHERE state = 2)::INT,
			COUNT(*) FILTER (WHERE state = 3)::INT,
			COUNT(*) FILTER (WHERE is_problem)::INT,
			COUNT(*) FILTER (WHERE is_impact)::INT,
			COUNT(*) FILTER (WHERE state IN (1, 2) AND NOT acknowledged AND NOT in_downtime AND is_problem)::INT
		FROM host_states
	`).Scan(&stats.TotalHosts, &hUp, &hDown, &hUnreach, &hPending, &hRoot, &hImp, &hUnhandled); err != nil {
		return stats, err
	}
	stats.HostsByState["UP"] = hUp
	stats.HostsByState["DOWN"] = hDown
	stats.HostsByState["UNREACHABLE"] = hUnreach
	stats.HostsByState["PENDING"] = hPending

	var sOK, sWarn, sCrit, sUnk, sPend, sBP, sRoot, sImp, sUnhandled int
	if err := s.pool.QueryRow(ctx, `
		SELECT
			COUNT(*)::INT,
			COUNT(*) FILTER (WHERE state = 0)::INT,
			COUNT(*) FILTER (WHERE state = 1)::INT,
			COUNT(*) FILTER (WHERE state = 2)::INT,
			COUNT(*) FILTER (WHERE state = 3)::INT,
			COUNT(*) FILTER (WHERE state = 4)::INT,
			COUNT(*) FILTER (WHERE bp_rule <> '')::INT,
			COUNT(*) FILTER (WHERE is_problem)::INT,
			COUNT(*) FILTER (WHERE is_impact)::INT,
			COUNT(*) FILTER (WHERE state IN (1, 2, 3) AND NOT acknowledged AND NOT in_downtime AND is_problem)::INT
		FROM service_states
	`).Scan(&stats.TotalServices, &sOK, &sWarn, &sCrit, &sUnk, &sPend, &sBP, &sRoot, &sImp, &sUnhandled); err != nil {
		return stats, err
	}
	stats.ServicesByState["OK"] = sOK
	stats.ServicesByState["WARNING"] = sWarn
	stats.ServicesByState["CRITICAL"] = sCrit
	stats.ServicesByState["UNKNOWN"] = sUnk
	stats.ServicesByState["PENDING"] = sPend
	stats.BPRuleServices = sBP
	stats.RootProblems = hRoot + sRoot
	stats.ImpactedNodes = hImp + sImp
	stats.UnhandledProblems = hUnhandled + sUnhandled

	if err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*)::INT, COUNT(*) FILTER (WHERE healthy)::INT FROM daemons
	`).Scan(&stats.DaemonsTotal, &stats.DaemonsHealthy); err != nil {
		return stats, err
	}

	problems, err := s.listRootProblemsLimit(ctx, 10)
	if err != nil {
		return stats, err
	}
	stats.TopImpacts = problems
	return stats, nil
}

func clampHistoryLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 500 {
		return 500
	}
	return limit
}

func (s *Store) AppendStateHistory(ctx context.Context, entry domain.StateHistoryEntry) error {
	return appendStateHistoryExec(ctx, s.pool.Exec, entry, nil, 0, 0, 0)
}

func appendStateHistoryExec(ctx context.Context, execFn execFunc, entry domain.StateHistoryEntry, brokSource *string, epoch, brokSeq int64, itemIdx int) error {
	occ := entry.OccurredAt
	if occ.IsZero() {
		occ = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	if brokSource != nil {
		_, err := execFn(ctx, `
			INSERT INTO state_history (object_type, host_name, service_desc, state, state_type, attempt, output, occurred_at, brok_source, scheduler_epoch, brok_seq, brok_item_idx)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
			ON CONFLICT (brok_source, scheduler_epoch, brok_seq, brok_item_idx) WHERE brok_source IS NOT NULL DO NOTHING
		`, string(entry.ObjectType), pg(entry.HostName), pg(entry.ServiceDesc), pg(entry.State), int(entry.StateType), entry.Attempt, pg(entry.Output), occ, pg(*brokSource), epoch, brokSeq, itemIdx)
		return err
	}
	_, err := execFn(ctx, `
		INSERT INTO state_history (object_type, host_name, service_desc, state, state_type, attempt, output, occurred_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
	`, string(entry.ObjectType), pg(entry.HostName), pg(entry.ServiceDesc), pg(entry.State), int(entry.StateType), entry.Attempt, pg(entry.Output), occ)
	return err
}

func (s *Store) ListStateHistory(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, error) {
	limit := clampHistoryLimit(f.Limit)
	offset := max(f.Offset, 0)
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if f.HostName != "" {
		conds = append(conds, "host_name = "+arg(f.HostName))
	}
	if f.ServiceDesc != "" {
		conds = append(conds, "service_desc = "+arg(f.ServiceDesc))
	}
	if f.Query != "" {
		p := arg(escapeLikePattern(f.Query))
		conds = append(conds, fmt.Sprintf(`(host_name ILIKE %s ESCAPE '\' OR service_desc ILIKE %s ESCAPE '\' OR output ILIKE %s ESCAPE '\')`, p, p, p))
	}
	sql := "SELECT id, object_type, host_name, service_desc, state, state_type, attempt, output, occurred_at FROM state_history"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += fmt.Sprintf(" ORDER BY occurred_at DESC, id DESC LIMIT %s OFFSET %s", arg(limit), arg(offset))

	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.StateHistoryEntry
	for rows.Next() {
		var e domain.StateHistoryEntry
		var obj string
		var st int
		if err := rows.Scan(&e.ID, &obj, &e.HostName, &e.ServiceDesc, &e.State, &st, &e.Attempt, &e.Output, &e.OccurredAt); err != nil {
			return nil, err
		}
		e.ObjectType = domain.ObjectType(obj)
		e.StateType = domain.StateType(st)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) AppendNotification(ctx context.Context, entry store.NotificationLogEntry) error {
	return appendNotificationExec(ctx, s.pool.Exec, entry, nil, 0, 0, 0)
}

func appendNotificationExec(ctx context.Context, execFn execFunc, entry store.NotificationLogEntry, brokSource *string, epoch, brokSeq int64, itemIdx int) error {
	occ := entry.OccurredAt
	if occ.IsZero() {
		occ = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	if brokSource != nil {
		_, err := execFn(ctx, `
			INSERT INTO notifications (object_type, host_name, service_desc, notification_type, state, contact_name, command_name, output, success, occurred_at, brok_source, scheduler_epoch, brok_seq, brok_item_idx)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
			ON CONFLICT (brok_source, scheduler_epoch, brok_seq, brok_item_idx) WHERE brok_source IS NOT NULL DO NOTHING
		`, string(entry.ObjectType), pg(entry.HostName), pg(entry.ServiceDesc), pg(entry.NotificationType), pg(entry.State), pg(entry.ContactName), pg(entry.CommandName), pg(entry.Output), entry.Success, occ, pg(*brokSource), epoch, brokSeq, itemIdx)
		return err
	}
	_, err := execFn(ctx, `
		INSERT INTO notifications (object_type, host_name, service_desc, notification_type, state, contact_name, command_name, output, success, occurred_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
	`, string(entry.ObjectType), pg(entry.HostName), pg(entry.ServiceDesc), pg(entry.NotificationType), pg(entry.State), pg(entry.ContactName), pg(entry.CommandName), pg(entry.Output), entry.Success, occ)
	return err
}

func (s *Store) ListNotifications(ctx context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, error) {
	limit := clampHistoryLimit(f.Limit)
	offset := max(f.Offset, 0)
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if f.HostName != "" {
		conds = append(conds, "host_name = "+arg(f.HostName))
	}
	if f.ServiceDesc != "" {
		conds = append(conds, "service_desc = "+arg(f.ServiceDesc))
	}
	if f.Query != "" {
		p := arg(escapeLikePattern(f.Query))
		conds = append(conds, fmt.Sprintf(`(host_name ILIKE %s ESCAPE '\' OR contact_name ILIKE %s ESCAPE '\' OR output ILIKE %s ESCAPE '\')`, p, p, p))
	}
	sql := "SELECT id, object_type, host_name, service_desc, notification_type, state, contact_name, command_name, output, success, occurred_at FROM notifications"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += fmt.Sprintf(" ORDER BY occurred_at DESC, id DESC LIMIT %s OFFSET %s", arg(limit), arg(offset))

	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []store.NotificationLogEntry
	for rows.Next() {
		var e store.NotificationLogEntry
		var obj string
		if err := rows.Scan(&e.ID, &obj, &e.HostName, &e.ServiceDesc, &e.NotificationType, &e.State, &e.ContactName, &e.CommandName, &e.Output, &e.Success, &e.OccurredAt); err != nil {
			return nil, err
		}
		e.ObjectType = domain.ObjectType(obj)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) AppendAudit(ctx context.Context, actor, action, target string, details json.RawMessage) error {
	if len(details) == 0 {
		details = json.RawMessage(`{}`)
	}
	pg := textenc.SanitizeUTF8
	cleanDetails := strings.ReplaceAll(pg(string(details)), `\u0000`, "")
	_, err := s.pool.Exec(ctx, `
		INSERT INTO audit_log (actor, action, target, details) VALUES ($1,$2,$3,$4)
	`, pg(actor), pg(action), pg(target), json.RawMessage(cleanDetails))
	return err
}

func (s *Store) ListAudit(ctx context.Context, f store.HistoryFilter) ([]domain.AuditEntry, error) {
	limit := clampHistoryLimit(f.Limit)
	offset := max(f.Offset, 0)
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if f.Query != "" {
		p := arg(escapeLikePattern(f.Query))
		conds = append(conds, fmt.Sprintf(`(actor ILIKE %s ESCAPE '\' OR action ILIKE %s ESCAPE '\' OR target ILIKE %s ESCAPE '\')`, p, p, p))
	}
	sql := "SELECT id, actor, action, target, details, occurred_at FROM audit_log"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += fmt.Sprintf(" ORDER BY occurred_at DESC, id DESC LIMIT %s OFFSET %s", arg(limit), arg(offset))

	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.AuditEntry
	for rows.Next() {
		var e domain.AuditEntry
		if err := rows.Scan(&e.ID, &e.Actor, &e.Action, &e.Target, &e.Details, &e.OccurredAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) InsertPerfdata(ctx context.Context, points []domain.PerfdataPoint) error {
	if len(points) == 0 {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := insertPerfdataTx(ctx, tx, points); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func insertPerfdataTx(ctx context.Context, tx pgx.Tx, points []domain.PerfdataPoint) error {
	if len(points) == 0 {
		return nil
	}
	pg := textenc.SanitizeUTF8
	now := time.Now().UTC()
	if len(points) >= 8 {
		rows := make([][]any, len(points))
		for i, p := range points {
			ts := p.Time
			if ts.IsZero() {
				ts = now
			}
			rows[i] = []any{ts, pg(p.HostName), pg(p.ServiceDesc), pg(p.Metric), p.Value, pg(p.UOM), p.Warn, p.Crit, p.Min, p.Max}
		}
		if _, err := tx.CopyFrom(
			ctx,
			pgx.Identifier{"perfdata_points"},
			[]string{"time", "host_name", "service_desc", "metric", "value", "uom", "warn", "crit", "min_val", "max_val"},
			pgx.CopyFromRows(rows),
		); err != nil {
			return err
		}
	} else {
		batch := &pgx.Batch{}
		for _, p := range points {
			ts := p.Time
			if ts.IsZero() {
				ts = now
			}
			batch.Queue(`
				INSERT INTO perfdata_points (time, host_name, service_desc, metric, value, uom, warn, crit, min_val, max_val)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
			`, ts, pg(p.HostName), pg(p.ServiceDesc), pg(p.Metric), p.Value, pg(p.UOM), p.Warn, p.Crit, p.Min, p.Max)
		}
		br := tx.SendBatch(ctx, batch)
		for range points {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return err
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
	}
	return upsertMetricCatalogTx(ctx, tx, points, now)
}

type metricCatalogKey struct {
	hostName    string
	serviceDesc string
	metric      string
}

func upsertMetricCatalogTx(ctx context.Context, tx pgx.Tx, points []domain.PerfdataPoint, fallbackNow time.Time) error {
	if len(points) == 0 {
		return nil
	}
	pg := textenc.SanitizeUTF8
	latest := make(map[metricCatalogKey]time.Time, len(points))
	for _, p := range points {
		ts := p.Time
		if ts.IsZero() {
			ts = fallbackNow
		}
		k := metricCatalogKey{
			hostName:    pg(p.HostName),
			serviceDesc: pg(p.ServiceDesc),
			metric:      pg(p.Metric),
		}
		if prev, ok := latest[k]; !ok || ts.After(prev) {
			latest[k] = ts
		}
	}
	keys := make([]metricCatalogKey, 0, len(latest))
	for k := range latest {
		keys = append(keys, k)
	}
	// Deterministic key sort avoids deadlocks across concurrent catalog upserts.
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].hostName != keys[j].hostName {
			return keys[i].hostName < keys[j].hostName
		}
		if keys[i].serviceDesc != keys[j].serviceDesc {
			return keys[i].serviceDesc < keys[j].serviceDesc
		}
		return keys[i].metric < keys[j].metric
	})

	hosts := make([]string, len(keys))
	svcs := make([]string, len(keys))
	metrics := make([]string, len(keys))
	seen := make([]time.Time, len(keys))
	for i, k := range keys {
		hosts[i] = k.hostName
		svcs[i] = k.serviceDesc
		metrics[i] = k.metric
		seen[i] = latest[k]
	}

	_, err := tx.Exec(ctx, `
		INSERT INTO perfdata_metric_catalog (host_name, service_desc, metric, last_seen)
		SELECT * FROM UNNEST($1::text[], $2::text[], $3::text[], $4::timestamptz[])
		ON CONFLICT (host_name, service_desc, metric) DO UPDATE
			SET last_seen = GREATEST(perfdata_metric_catalog.last_seen, EXCLUDED.last_seen)
	`, hosts, svcs, metrics, seen)
	return err
}

func (s *Store) QueryPerfdata(ctx context.Context, q store.PerfdataQuery) ([]domain.PerfdataPoint, error) {
	maxPts := q.MaxPoints
	if maxPts <= 0 {
		maxPts = 240
	} else if maxPts > 1000 {
		maxPts = 1000
	}
	to := q.To
	if to.IsZero() {
		to = time.Now().UTC()
	}
	from := q.From
	if from.IsZero() {
		from = to.Add(-1 * time.Hour)
	}
	if to.Sub(from) > 24*time.Hour {
		hourly, err := s.queryPerfdataHourly(ctx, q.HostName, q.ServiceDesc, q.Metric, from, to, maxPts)
		if err != nil {
			return nil, err
		}
		if len(hourly) > 0 {
			return hourly, nil
		}
	}

	// Fast path: probe maxPts+1 raw points. If <= maxPts, return exact un-downsampled points.
	rows, err := s.pool.Query(ctx, `
		SELECT time, host_name, service_desc, metric, value, uom, warn, crit, min_val, max_val
		FROM perfdata_points
		WHERE host_name = $1 AND service_desc = $2 AND metric = $3 AND time >= $4 AND time <= $5
		ORDER BY time ASC
		LIMIT $6
	`, q.HostName, q.ServiceDesc, q.Metric, from, to, maxPts+1)
	if err != nil {
		return nil, err
	}
	var out []domain.PerfdataPoint
	for rows.Next() {
		var p domain.PerfdataPoint
		if err := rows.Scan(&p.Time, &p.HostName, &p.ServiceDesc, &p.Metric, &p.Value, &p.UOM, &p.Warn, &p.Crit, &p.Min, &p.Max); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	if len(out) <= maxPts {
		return out, nil
	}

	// Downsample across the ENTIRE [from, to] span via SQL time-bucketing so the newest
	// samples are never truncated away.
	spanSec := to.Sub(from).Seconds()
	if spanSec <= 0 {
		spanSec = 1
	}
	bucketSec := spanSec / float64(maxPts)
	if bucketSec < 0.001 {
		bucketSec = 0.001
	}
	dsRows, err := s.pool.Query(ctx, `
		SELECT
			MIN(time)  AS bucket_time,
			AVG(value) AS avg_val,
			MIN(value) AS min_val,
			MAX(value) AS max_val,
			MAX(uom)   AS uom,
			MAX(warn)  AS warn,
			MAX(crit)  AS crit
		FROM perfdata_points
		WHERE host_name = $1 AND service_desc = $2 AND metric = $3
		  AND time >= $4 AND time <= $5
		GROUP BY LEAST($6 - 1, GREATEST(0, FLOOR(EXTRACT(EPOCH FROM (time - $4::timestamptz)) / $7)::INT))
		ORDER BY 1 ASC
	`, q.HostName, q.ServiceDesc, q.Metric, from, to, maxPts, bucketSec)
	if err != nil {
		return nil, err
	}
	defer dsRows.Close()

	downsampled := make([]domain.PerfdataPoint, 0, maxPts)
	for dsRows.Next() {
		var (
			p      domain.PerfdataPoint
			minVal float64
			maxVal float64
		)
		if err := dsRows.Scan(&p.Time, &p.Value, &minVal, &maxVal, &p.UOM, &p.Warn, &p.Crit); err != nil {
			return nil, err
		}
		p.HostName = q.HostName
		p.ServiceDesc = q.ServiceDesc
		p.Metric = q.Metric
		p.Min = &minVal
		p.Max = &maxVal
		downsampled = append(downsampled, p)
	}
	return downsampled, dsRows.Err()
}

func (s *Store) queryPerfdataHourly(ctx context.Context, hostName, serviceDesc, metric string, from, to time.Time, maxPts int) ([]domain.PerfdataPoint, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT bucket, host_name, service_desc, metric, avg_val, uom, warn, crit, min_val, max_val
		FROM perfdata_hourly
		WHERE host_name = $1 AND service_desc = $2 AND metric = $3 AND bucket >= date_trunc('hour', $4::timestamptz) AND bucket <= $5
		ORDER BY bucket ASC
		LIMIT $6
	`, hostName, serviceDesc, metric, from, to, maxPts+1)
	if err != nil {
		return nil, err
	}
	var out []domain.PerfdataPoint
	for rows.Next() {
		var p domain.PerfdataPoint
		if err := rows.Scan(&p.Time, &p.HostName, &p.ServiceDesc, &p.Metric, &p.Value, &p.UOM, &p.Warn, &p.Crit, &p.Min, &p.Max); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	if len(out) <= maxPts {
		return out, nil
	}

	// Downsample wide hourly ranges (e.g. 90 days = 2160h) into <= maxPts buckets across [from, to].
	fromBucket := from.UTC().Truncate(time.Hour)
	spanSec := to.Sub(fromBucket).Seconds()
	if spanSec <= 0 {
		spanSec = 3600
	}
	bucketSec := spanSec / float64(maxPts)
	if bucketSec < 3600 {
		bucketSec = 3600
	}
	dsRows, err := s.pool.Query(ctx, `
		SELECT
			MIN(bucket) AS bucket_time,
			COALESCE(SUM(avg_val * GREATEST(samples, 1)) / NULLIF(SUM(GREATEST(samples, 1)), 0), AVG(avg_val)) AS avg_val,
			MIN(min_val) AS min_val,
			MAX(max_val) AS max_val,
			MAX(uom)     AS uom,
			MAX(warn)    AS warn,
			MAX(crit)    AS crit
		FROM perfdata_hourly
		WHERE host_name = $1 AND service_desc = $2 AND metric = $3
		  AND bucket >= $4 AND bucket <= $5
		GROUP BY LEAST($6 - 1, GREATEST(0, FLOOR(EXTRACT(EPOCH FROM (bucket - $4::timestamptz)) / $7)::INT))
		ORDER BY 1 ASC
	`, hostName, serviceDesc, metric, fromBucket, to, maxPts, bucketSec)
	if err != nil {
		return nil, err
	}
	defer dsRows.Close()

	downsampled := make([]domain.PerfdataPoint, 0, maxPts)
	for dsRows.Next() {
		var (
			p      domain.PerfdataPoint
			minVal float64
			maxVal float64
		)
		if err := dsRows.Scan(&p.Time, &p.Value, &minVal, &maxVal, &p.UOM, &p.Warn, &p.Crit); err != nil {
			return nil, err
		}
		p.HostName = hostName
		p.ServiceDesc = serviceDesc
		p.Metric = metric
		p.Min = &minVal
		p.Max = &maxVal
		downsampled = append(downsampled, p)
	}
	return downsampled, dsRows.Err()
}

// ListPerfdataMetrics queries perfdata_metric_catalog in O(metrics_per_object),
// falling back to perfdata_points / perfdata_hourly only when the catalog is empty
// (e.g. rows inserted externally bypassing InsertPerfdata).
func (s *Store) ListPerfdataMetrics(ctx context.Context, hostName, serviceDesc string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT metric
		FROM perfdata_metric_catalog
		WHERE host_name = $1 AND service_desc = $2
		ORDER BY metric ASC
	`, hostName, serviceDesc)
	if err != nil {
		return nil, err
	}
	var out []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(out) > 0 {
		return out, nil
	}

	// Fallback for legacy/un-cataloged rows.
	fbRows, err := s.pool.Query(ctx, `
		SELECT DISTINCT metric FROM (
			SELECT metric FROM perfdata_points WHERE host_name = $1 AND service_desc = $2
			UNION
			SELECT metric FROM perfdata_hourly WHERE host_name = $1 AND service_desc = $2
		) metrics
		ORDER BY metric ASC
	`, hostName, serviceDesc)
	if err != nil {
		return nil, err
	}
	defer fbRows.Close()
	for fbRows.Next() {
		var m string
		if err := fbRows.Scan(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, fbRows.Err()
}

func (s *Store) UpsertDowntime(ctx context.Context, d domain.Downtime) error {
	return upsertDowntimeExec(ctx, s.pool.Exec, d)
}

func upsertDowntimeExec(ctx context.Context, execFn execFunc, d domain.Downtime) error {
	created := d.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	_, err := execFn(ctx, `
		INSERT INTO downtimes (id, object_type, host_name, service_desc, author, comment, start_time, end_time, active, cancelled, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT (id) DO UPDATE SET
			active=EXCLUDED.active, cancelled=EXCLUDED.cancelled,
			start_time=EXCLUDED.start_time, end_time=EXCLUDED.end_time, comment=EXCLUDED.comment
	`, pg(d.ID), string(d.ObjectType), pg(d.HostName), pg(d.ServiceDesc), pg(d.Author), pg(d.Comment), d.StartTime, d.EndTime, d.Active, d.Cancelled, created)
	return err
}

func (s *Store) ListDowntimes(ctx context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Downtime, error) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if hostName != "" {
		conds = append(conds, "host_name = "+arg(hostName))
	}
	if serviceDesc != "" {
		conds = append(conds, "service_desc = "+arg(serviceDesc))
	}
	if activeOnly {
		conds = append(conds, "cancelled = FALSE AND end_time > NOW()")
	}
	sql := "SELECT id, object_type, host_name, service_desc, author, comment, start_time, end_time, active, cancelled, created_at FROM downtimes"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += " ORDER BY start_time DESC, id ASC"

	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Downtime
	for rows.Next() {
		var d domain.Downtime
		var obj string
		if err := rows.Scan(&d.ID, &obj, &d.HostName, &d.ServiceDesc, &d.Author, &d.Comment, &d.StartTime, &d.EndTime, &d.Active, &d.Cancelled, &d.CreatedAt); err != nil {
			return nil, err
		}
		d.ObjectType = domain.ObjectType(obj)
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) UpsertAcknowledgement(ctx context.Context, a domain.Acknowledgement) error {
	return upsertAcknowledgementExec(ctx, s.pool.Exec, a)
}

func upsertAcknowledgementExec(ctx context.Context, execFn execFunc, a domain.Acknowledgement) error {
	created := a.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	_, err := execFn(ctx, `
		INSERT INTO acknowledgements (id, object_type, host_name, service_desc, author, comment, sticky, persistent, notify, active, created_at, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		ON CONFLICT (id) DO UPDATE SET active=EXCLUDED.active, comment=EXCLUDED.comment, expires_at=EXCLUDED.expires_at
	`, pg(a.ID), string(a.ObjectType), pg(a.HostName), pg(a.ServiceDesc), pg(a.Author), pg(a.Comment), a.Sticky, a.Persistent, a.Notify, a.Active, created, a.ExpiresAt)
	return err
}

func (s *Store) ListAcknowledgements(ctx context.Context, hostName, serviceDesc string, activeOnly bool) ([]domain.Acknowledgement, error) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if hostName != "" {
		conds = append(conds, "host_name = "+arg(hostName))
	}
	if serviceDesc != "" {
		conds = append(conds, "service_desc = "+arg(serviceDesc))
	}
	if activeOnly {
		conds = append(conds, "active = TRUE AND (expires_at IS NULL OR expires_at > NOW())")
	}
	sql := "SELECT id, object_type, host_name, service_desc, author, comment, sticky, persistent, notify, active, created_at, expires_at FROM acknowledgements"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += " ORDER BY created_at DESC, id ASC"

	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Acknowledgement
	for rows.Next() {
		var a domain.Acknowledgement
		var obj string
		if err := rows.Scan(&a.ID, &obj, &a.HostName, &a.ServiceDesc, &a.Author, &a.Comment, &a.Sticky, &a.Persistent, &a.Notify, &a.Active, &a.CreatedAt, &a.ExpiresAt); err != nil {
			return nil, err
		}
		a.ObjectType = domain.ObjectType(obj)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) UpsertComment(ctx context.Context, c domain.Comment) error {
	return upsertCommentExec(ctx, s.pool.Exec, c)
}

func upsertCommentExec(ctx context.Context, execFn execFunc, c domain.Comment) error {
	created := c.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	_, err := execFn(ctx, `
		INSERT INTO comments (id, object_type, host_name, service_desc, author, content, persistent, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (id) DO UPDATE SET content=EXCLUDED.content, persistent=EXCLUDED.persistent
	`, pg(c.ID), string(c.ObjectType), pg(c.HostName), pg(c.ServiceDesc), pg(c.Author), pg(c.Content), c.Persistent, created)
	return err
}

func (s *Store) DeleteComment(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM comments WHERE id = $1", id)
	return err
}

func (s *Store) ListComments(ctx context.Context, hostName, serviceDesc string) ([]domain.Comment, error) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if hostName != "" {
		conds = append(conds, "host_name = "+arg(hostName))
	}
	if serviceDesc != "" {
		conds = append(conds, "service_desc = "+arg(serviceDesc))
	}
	sql := "SELECT id, object_type, host_name, service_desc, author, content, persistent, created_at FROM comments"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += " ORDER BY created_at DESC, id ASC"

	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Comment
	for rows.Next() {
		var c domain.Comment
		var obj string
		if err := rows.Scan(&c.ID, &obj, &c.HostName, &c.ServiceDesc, &c.Author, &c.Content, &c.Persistent, &c.CreatedAt); err != nil {
			return nil, err
		}
		c.ObjectType = domain.ObjectType(obj)
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) UpsertDaemon(ctx context.Context, d domain.DaemonInfo) error {
	return upsertDaemonExec(ctx, s.pool.Exec, d)
}

func upsertDaemonExec(ctx context.Context, execFn execFunc, d domain.DaemonInfo) error {
	_, err := execFn(ctx, `
		INSERT INTO daemons (name, role, realm, address, port, spare, active, healthy, config_hash, version, last_heartbeat, started_at, stats)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (name) DO UPDATE SET
			role=EXCLUDED.role, realm=EXCLUDED.realm, address=EXCLUDED.address, port=EXCLUDED.port,
			spare=EXCLUDED.spare, active=EXCLUDED.active, healthy=EXCLUDED.healthy,
			config_hash=EXCLUDED.config_hash, version=EXCLUDED.version,
			last_heartbeat=EXCLUDED.last_heartbeat, started_at=EXCLUDED.started_at, stats=EXCLUDED.stats
	`, d.Name, string(d.Role), d.Realm, d.Address, d.Port, d.Spare, d.Active, d.Healthy, d.ConfigHash, d.Version, d.LastHeartbeat, d.StartedAt, mustJSON(d.Stats, "{}"))
	return err
}

func (s *Store) ListDaemons(ctx context.Context) ([]domain.DaemonInfo, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT name, role, realm, address, port, spare, active, healthy, config_hash, version, last_heartbeat, started_at, stats
		FROM daemons ORDER BY role ASC, realm ASC, name ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.DaemonInfo
	for rows.Next() {
		var d domain.DaemonInfo
		var role string
		var statsRaw []byte
		if err := rows.Scan(&d.Name, &role, &d.Realm, &d.Address, &d.Port, &d.Spare, &d.Active, &d.Healthy, &d.ConfigHash, &d.Version, &d.LastHeartbeat, &d.StartedAt, &statsRaw); err != nil {
			return nil, err
		}
		d.Role = domain.DaemonRole(role)
		if err := unmarshalJSONB(statsRaw, &d.Stats); err != nil {
			return nil, fmt.Errorf("decode daemon %s stats: %w", d.Name, err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) SaveConfigSnapshot(ctx context.Context, snap domain.ConfigSnapshot) error {
	return saveConfigSnapshotExec(ctx, s.pool.Exec, snap)
}

func saveConfigSnapshotExec(ctx context.Context, execFn execFunc, snap domain.ConfigSnapshot) error {
	loaded := snap.LoadedAt
	if loaded.IsZero() {
		loaded = time.Now().UTC()
	}
	raw := snap.RawSummary
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	_, err := execFn(ctx, `
		INSERT INTO config_snapshots (hash, source, loaded_at, host_count, service_count, command_count, contact_count, realm_count, raw_summary)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
	`, snap.Hash, snap.Source, loaded, snap.HostCount, snap.ServiceCount, snap.CommandCount, snap.ContactCount, snap.RealmCount, raw)
	return err
}

func (s *Store) LatestConfigSnapshot(ctx context.Context) (*domain.ConfigSnapshot, error) {
	var snap domain.ConfigSnapshot
	err := s.pool.QueryRow(ctx, `
		SELECT id, hash, source, loaded_at, host_count, service_count, command_count, contact_count, realm_count, raw_summary
		FROM config_snapshots ORDER BY loaded_at DESC, id DESC LIMIT 1
	`).Scan(&snap.ID, &snap.Hash, &snap.Source, &snap.LoadedAt, &snap.HostCount, &snap.ServiceCount, &snap.CommandCount, &snap.ContactCount, &snap.RealmCount, &snap.RawSummary)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &snap, nil
}

const userSelectCols = `
	id, username, password_hash, role, display_name,
	auth_source, COALESCE(oidc_issuer, ''), COALESCE(oidc_subject, ''),
	token_version, created_at, updated_at
`

func scanUser(row pgx.Row) (store.User, error) {
	var u store.User
	err := row.Scan(
		&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.DisplayName,
		&u.AuthSource, &u.OIDCIssuer, &u.OIDCSubject,
		&u.TokenVersion, &u.CreatedAt, &u.UpdatedAt,
	)
	return u, err
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, "SELECT COUNT(*) FROM users").Scan(&n)
	return n, err
}

func (s *Store) CreateUser(ctx context.Context, u store.User) (*store.User, error) {
	authSrc := u.AuthSource
	if authSrc == "" {
		authSrc = "local"
	}
	var issuerPtr, subjectPtr *string
	if u.OIDCIssuer != "" {
		v := u.OIDCIssuer
		issuerPtr = &v
	}
	if u.OIDCSubject != "" {
		v := u.OIDCSubject
		subjectPtr = &v
	}
	out, err := scanUser(s.pool.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, role, display_name, auth_source, oidc_issuer, oidc_subject, token_version, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,1,NOW())
		RETURNING `+userSelectCols,
		u.Username, u.PasswordHash, u.Role, u.DisplayName, authSrc, issuerPtr, subjectPtr,
	))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, store.ErrConflict
		}
		return nil, err
	}
	return &out, nil
}

func (s *Store) GetUserByUsername(ctx context.Context, username string) (*store.User, error) {
	out, err := scanUser(s.pool.QueryRow(ctx, "SELECT "+userSelectCols+" FROM users WHERE username = $1", username))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &out, nil
}

func (s *Store) GetUserByID(ctx context.Context, id int64) (*store.User, error) {
	out, err := scanUser(s.pool.QueryRow(ctx, "SELECT "+userSelectCols+" FROM users WHERE id = $1", id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &out, nil
}

func (s *Store) UpdateUser(ctx context.Context, id int64, role, displayName, passwordHash string) (*store.User, error) {
	out, err := scanUser(s.pool.QueryRow(ctx, `
		UPDATE users
		SET role = CASE WHEN $2 <> '' THEN $2 ELSE role END,
		    display_name = $3,
		    password_hash = CASE WHEN $4 <> '' THEN $4 ELSE password_hash END,
		    token_version = CASE
		        WHEN ($2 <> '' AND $2 <> role) OR $4 <> '' THEN token_version + 1
		        ELSE token_version
		    END,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING `+userSelectCols,
		id, role, displayName, passwordHash,
	))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &out, nil
}

func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	// Bump token_version prior to deleting inside a single transaction so any replication/audit
	// stream sees revocation, and deleting removes the row so GetUserTokenVersion returns ErrNotFound.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `UPDATE users SET token_version = token_version + 1, updated_at = NOW() WHERE id = $1`, id); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return tx.Commit(ctx)
}

func (s *Store) ListUsers(ctx context.Context) ([]store.User, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+userSelectCols+" FROM users ORDER BY username ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		u.PasswordHash = ""
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) GetUserTokenVersion(ctx context.Context, userID int64) (int64, error) {
	var ver int64
	err := s.pool.QueryRow(ctx, "SELECT token_version FROM users WHERE id = $1", userID).Scan(&ver)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, store.ErrNotFound
		}
		return 0, err
	}
	return ver, nil
}

func (s *Store) BumpUserTokenVersion(ctx context.Context, userID int64) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE users SET token_version = token_version + 1, updated_at = NOW() WHERE id = $1
	`, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) GetUserByOIDC(ctx context.Context, issuer, subject string) (*store.User, error) {
	if issuer == "" || subject == "" {
		return nil, store.ErrNotFound
	}
	out, err := scanUser(s.pool.QueryRow(ctx,
		"SELECT "+userSelectCols+" FROM users WHERE oidc_issuer = $1 AND oidc_subject = $2",
		issuer, subject,
	))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &out, nil
}

func (s *Store) CreateOIDCUser(ctx context.Context, u store.User, issuer, subject string) (*store.User, error) {
	if strings.TrimSpace(u.Username) == "" || strings.TrimSpace(issuer) == "" || strings.TrimSpace(subject) == "" {
		return nil, store.ErrValidation
	}
	out, err := scanUser(s.pool.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, role, display_name, auth_source, oidc_issuer, oidc_subject, token_version, updated_at)
		VALUES ($1,$2,$3,$4,'oidc',$5,$6,1,NOW())
		RETURNING `+userSelectCols,
		u.Username, u.PasswordHash, u.Role, u.DisplayName, issuer, subject,
	))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, store.ErrConflict
		}
		return nil, err
	}
	return &out, nil
}

func (s *Store) SaveOIDCState(ctx context.Context, state string, data store.OIDCState) error {
	if strings.TrimSpace(state) == "" {
		return store.ErrValidation
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO oidc_states (state, code_verifier, nonce, cookie_binding, expires_at)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (state) DO UPDATE SET
			code_verifier = EXCLUDED.code_verifier,
			nonce = EXCLUDED.nonce,
			cookie_binding = EXCLUDED.cookie_binding,
			expires_at = EXCLUDED.expires_at
	`, state, data.CodeVerifier, data.Nonce, data.CookieBinding, data.ExpiresAt)
	return err
}

func (s *Store) ConsumeOIDCState(ctx context.Context, state string) (store.OIDCState, bool, error) {
	if strings.TrimSpace(state) == "" {
		return store.OIDCState{}, false, nil
	}
	var data store.OIDCState
	err := s.pool.QueryRow(ctx, `
		DELETE FROM oidc_states
		WHERE state = $1
		RETURNING code_verifier, nonce, cookie_binding, expires_at
	`, state).Scan(&data.CodeVerifier, &data.Nonce, &data.CookieBinding, &data.ExpiresAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return store.OIDCState{}, false, nil
		}
		return store.OIDCState{}, false, err
	}
	if !data.ExpiresAt.After(time.Now().UTC()) {
		return store.OIDCState{}, false, nil
	}
	return data, true, nil
}

func (s *Store) SaveDiscoveryRun(ctx context.Context, run domain.DiscoveryRun) error {
	started := run.StartedAt
	if started.IsZero() {
		started = time.Now().UTC()
	}
	completed := run.CompletedAt
	if completed.IsZero() {
		completed = started
	}
	pg := textenc.SanitizeUTF8
	_, err := s.pool.Exec(ctx, `
		INSERT INTO discovery_runs (id, targets, ports, triggered_by, started_at, completed_at, hosts_found, results, generated_cfg)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT (id) DO UPDATE SET
			targets=EXCLUDED.targets,
			ports=EXCLUDED.ports,
			triggered_by=EXCLUDED.triggered_by,
			started_at=EXCLUDED.started_at,
			completed_at=EXCLUDED.completed_at,
			hosts_found=EXCLUDED.hosts_found,
			results=EXCLUDED.results,
			generated_cfg=EXCLUDED.generated_cfg
	`, pg(run.ID), pg(run.Targets), mustJSON(run.Ports, "[]"), pg(run.TriggeredBy), started, completed, run.HostsFound, mustJSON(run.Results, "[]"), pg(run.GeneratedCfg))
	return err
}

func (s *Store) ListDiscoveryRuns(ctx context.Context, limit int) ([]domain.DiscoveryRun, error) {
	if limit <= 0 {
		limit = 50
	} else if limit > 500 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, targets, ports, triggered_by, started_at, completed_at, hosts_found, results, generated_cfg
		FROM discovery_runs
		ORDER BY started_at DESC, id DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.DiscoveryRun
	for rows.Next() {
		var run domain.DiscoveryRun
		var portsRaw, resultsRaw []byte
		if err := rows.Scan(&run.ID, &run.Targets, &portsRaw, &run.TriggeredBy, &run.StartedAt, &run.CompletedAt, &run.HostsFound, &resultsRaw, &run.GeneratedCfg); err != nil {
			return nil, err
		}
		if err := unmarshalJSONB(portsRaw, &run.Ports); err != nil {
			return nil, fmt.Errorf("decode discovery run %s ports: %w", run.ID, err)
		}
		if err := unmarshalJSONB(resultsRaw, &run.Results); err != nil {
			return nil, fmt.Errorf("decode discovery run %s results: %w", run.ID, err)
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// LoadRetention hydrates a Scheduler's full state snapshot across 6 tables inside a single
// RepeatableRead read-only transaction to eliminate torn snapshots under concurrent writes.
func (s *Store) LoadRetention(ctx context.Context, hostNames []string) (domain.RetentionSnapshot, error) {
	var snap domain.RetentionSnapshot

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return snap, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 1. Hosts.
	var rows pgx.Rows
	if len(hostNames) > 0 {
		rows, err = tx.Query(ctx, "SELECT "+hostSelectCols+" FROM host_states WHERE name = ANY($1) ORDER BY name ASC", hostNames)
	} else {
		rows, err = tx.Query(ctx, "SELECT "+hostSelectCols+" FROM host_states ORDER BY name ASC")
	}
	if err != nil {
		return snap, err
	}
	for rows.Next() {
		h, scanErr := scanHost(rows)
		if scanErr != nil {
			rows.Close()
			return snap, scanErr
		}
		snap.Hosts = append(snap.Hosts, h)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return snap, err
	}
	rows.Close()

	// 2. Services.
	if len(hostNames) > 0 {
		rows, err = tx.Query(ctx, "SELECT "+serviceSelectCols+" FROM service_states WHERE host_name = ANY($1) ORDER BY host_name ASC, description ASC", hostNames)
	} else {
		rows, err = tx.Query(ctx, "SELECT "+serviceSelectCols+" FROM service_states ORDER BY host_name ASC, description ASC")
	}
	if err != nil {
		return snap, err
	}
	for rows.Next() {
		svc, scanErr := scanService(rows)
		if scanErr != nil {
			rows.Close()
			return snap, scanErr
		}
		snap.Services = append(snap.Services, svc)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return snap, err
	}
	rows.Close()

	// 3. Active/unexpired downtimes.
	if len(hostNames) > 0 {
		rows, err = tx.Query(ctx, `
			SELECT id, object_type, host_name, service_desc, author, comment, start_time, end_time, active, cancelled, created_at
			FROM downtimes
			WHERE cancelled = FALSE AND end_time > NOW() AND host_name = ANY($1)
			ORDER BY start_time DESC, id ASC
		`, hostNames)
	} else {
		rows, err = tx.Query(ctx, `
			SELECT id, object_type, host_name, service_desc, author, comment, start_time, end_time, active, cancelled, created_at
			FROM downtimes
			WHERE cancelled = FALSE AND end_time > NOW()
			ORDER BY start_time DESC, id ASC
		`)
	}
	if err != nil {
		return snap, err
	}
	for rows.Next() {
		var d domain.Downtime
		var obj string
		if scanErr := rows.Scan(&d.ID, &obj, &d.HostName, &d.ServiceDesc, &d.Author, &d.Comment, &d.StartTime, &d.EndTime, &d.Active, &d.Cancelled, &d.CreatedAt); scanErr != nil {
			rows.Close()
			return snap, scanErr
		}
		d.ObjectType = domain.ObjectType(obj)
		snap.Downtimes = append(snap.Downtimes, d)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return snap, err
	}
	rows.Close()

	// 4. Active acknowledgements.
	if len(hostNames) > 0 {
		rows, err = tx.Query(ctx, `
			SELECT id, object_type, host_name, service_desc, author, comment, sticky, persistent, notify, active, created_at, expires_at
			FROM acknowledgements
			WHERE active = TRUE AND (expires_at IS NULL OR expires_at > NOW()) AND host_name = ANY($1)
			ORDER BY created_at DESC, id ASC
		`, hostNames)
	} else {
		rows, err = tx.Query(ctx, `
			SELECT id, object_type, host_name, service_desc, author, comment, sticky, persistent, notify, active, created_at, expires_at
			FROM acknowledgements
			WHERE active = TRUE AND (expires_at IS NULL OR expires_at > NOW())
			ORDER BY created_at DESC, id ASC
		`)
	}
	if err != nil {
		return snap, err
	}
	for rows.Next() {
		var a domain.Acknowledgement
		var obj string
		if scanErr := rows.Scan(&a.ID, &obj, &a.HostName, &a.ServiceDesc, &a.Author, &a.Comment, &a.Sticky, &a.Persistent, &a.Notify, &a.Active, &a.CreatedAt, &a.ExpiresAt); scanErr != nil {
			rows.Close()
			return snap, scanErr
		}
		a.ObjectType = domain.ObjectType(obj)
		snap.Acknowledgements = append(snap.Acknowledgements, a)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return snap, err
	}
	rows.Close()

	// 5. Comments.
	if len(hostNames) > 0 {
		rows, err = tx.Query(ctx, `
			SELECT id, object_type, host_name, service_desc, author, content, persistent, created_at
			FROM comments
			WHERE host_name = ANY($1)
			ORDER BY created_at DESC, id ASC
		`, hostNames)
	} else {
		rows, err = tx.Query(ctx, `
			SELECT id, object_type, host_name, service_desc, author, content, persistent, created_at
			FROM comments
			ORDER BY created_at DESC, id ASC
		`)
	}
	if err != nil {
		return snap, err
	}
	for rows.Next() {
		var c domain.Comment
		var obj string
		if scanErr := rows.Scan(&c.ID, &obj, &c.HostName, &c.ServiceDesc, &c.Author, &c.Content, &c.Persistent, &c.CreatedAt); scanErr != nil {
			rows.Close()
			return snap, scanErr
		}
		c.ObjectType = domain.ObjectType(obj)
		snap.Comments = append(snap.Comments, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return snap, err
	}
	rows.Close()

	// 6. Active/unexpired contact downtimes (global across contacts).
	rows, err = tx.Query(ctx, `
		SELECT id, contact_name, author, comment, start_time, end_time, active, cancelled, created_at
		FROM contact_downtimes
		WHERE cancelled = FALSE AND end_time > NOW()
		ORDER BY start_time DESC, id ASC
	`)
	if err != nil {
		return snap, err
	}
	for rows.Next() {
		var cd domain.ContactDowntime
		if scanErr := rows.Scan(&cd.ID, &cd.ContactName, &cd.Author, &cd.Comment, &cd.StartTime, &cd.EndTime, &cd.Active, &cd.Cancelled, &cd.CreatedAt); scanErr != nil {
			rows.Close()
			return snap, scanErr
		}
		snap.ContactDowntimes = append(snap.ContactDowntimes, cd)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return snap, err
	}
	rows.Close()

	return snap, nil
}

func (s *Store) UpsertContactDowntime(ctx context.Context, d domain.ContactDowntime) error {
	return upsertContactDowntimeExec(ctx, s.pool.Exec, d)
}

func upsertContactDowntimeExec(ctx context.Context, execFn execFunc, d domain.ContactDowntime) error {
	created := d.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	_, err := execFn(ctx, `
		INSERT INTO contact_downtimes (id, contact_name, author, comment, start_time, end_time, active, cancelled, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT (id) DO UPDATE SET
			contact_name=EXCLUDED.contact_name,
			author=EXCLUDED.author,
			comment=EXCLUDED.comment,
			start_time=EXCLUDED.start_time,
			end_time=EXCLUDED.end_time,
			active=EXCLUDED.active,
			cancelled=EXCLUDED.cancelled
	`, pg(d.ID), pg(d.ContactName), pg(d.Author), pg(d.Comment), d.StartTime, d.EndTime, d.Active, d.Cancelled, created)
	return err
}

func (s *Store) ListContactDowntimes(ctx context.Context, contactName string, activeOnly bool) ([]domain.ContactDowntime, error) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if contactName != "" {
		conds = append(conds, "contact_name = "+arg(contactName))
	}
	if activeOnly {
		conds = append(conds, "cancelled = FALSE AND end_time > NOW()")
	}
	sql := "SELECT id, contact_name, author, comment, start_time, end_time, active, cancelled, created_at FROM contact_downtimes"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += " ORDER BY start_time DESC, id ASC"

	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.ContactDowntime
	for rows.Next() {
		var d domain.ContactDowntime
		if err := rows.Scan(&d.ID, &d.ContactName, &d.Author, &d.Comment, &d.StartTime, &d.EndTime, &d.Active, &d.Cancelled, &d.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) SaveConfigRevision(ctx context.Context, rev domain.ConfigRevision) (*domain.ConfigRevision, error) {
	created := rev.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	var out domain.ConfigRevision
	err := s.pool.QueryRow(ctx, `
		INSERT INTO config_revisions (path, content, previous_content, author, message, sha256, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		RETURNING id, path, content, previous_content, author, message, sha256, created_at
	`, pg(rev.Path), pg(rev.Content), pg(rev.PreviousContent), pg(rev.Author), pg(rev.Message), pg(rev.SHA256), created).Scan(
		&out.ID, &out.Path, &out.Content, &out.PreviousContent, &out.Author, &out.Message, &out.SHA256, &out.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) ListConfigRevisions(ctx context.Context, path string, limit int) ([]domain.ConfigRevision, error) {
	if limit <= 0 {
		limit = 50
	} else if limit > 500 {
		limit = 500
	}
	var (
		rows pgx.Rows
		err  error
	)
	if path != "" {
		rows, err = s.pool.Query(ctx, `
			SELECT id, path, content, previous_content, author, message, sha256, created_at
			FROM config_revisions
			WHERE path = $1
			ORDER BY created_at DESC, id DESC
			LIMIT $2
		`, path, limit)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT id, path, content, previous_content, author, message, sha256, created_at
			FROM config_revisions
			ORDER BY created_at DESC, id DESC
			LIMIT $1
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.ConfigRevision
	for rows.Next() {
		var rev domain.ConfigRevision
		if err := rows.Scan(&rev.ID, &rev.Path, &rev.Content, &rev.PreviousContent, &rev.Author, &rev.Message, &rev.SHA256, &rev.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, rev)
	}
	return out, rows.Err()
}

func (s *Store) GetConfigRevision(ctx context.Context, id int64) (*domain.ConfigRevision, error) {
	var rev domain.ConfigRevision
	err := s.pool.QueryRow(ctx, `
		SELECT id, path, content, previous_content, author, message, sha256, created_at
		FROM config_revisions
		WHERE id = $1
	`, id).Scan(&rev.ID, &rev.Path, &rev.Content, &rev.PreviousContent, &rev.Author, &rev.Message, &rev.SHA256, &rev.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &rev, nil
}

type execFunc func(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)

func mustJSON(v any, empty string) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return empty
	}
	return strings.ReplaceAll(string(b), `\u0000`, "")
}
