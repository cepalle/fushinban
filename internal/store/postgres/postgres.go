// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

// Store implements store.Store backed by PostgreSQL 16 via pgxpool.
type Store struct {
	pool      *pgxpool.Pool
	listenCfg *pgx.ConnConfig

	retMu           sync.RWMutex
	lastRunAt       *time.Time
	prunedLastRun   int64
	rolledUpLastRun int64
}

var _ store.Store = (*Store)(nil)

// Open connects to PostgreSQL with high-throughput pool settings, verifies connectivity,
// and runs embedded migrations.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	if cfg.MaxConns < 32 {
		cfg.MaxConns = 64
	}
	if cfg.MinConns < 4 {
		cfg.MinConns = 4
	}
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.HealthCheckPeriod = 30 * time.Second

	listenCfg := cfg.ConnConfig.Copy()

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open postgres pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	if err := Migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool, listenCfg: listenCfg}, nil
}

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
	scheduler_name, custom_vars, updated_at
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
	$50,$51,$52
)
ON CONFLICT (name) DO UPDATE SET
	alias=EXCLUDED.alias, address=EXCLUDED.address, realm=EXCLUDED.realm,
	host_groups=EXCLUDED.host_groups, parents=EXCLUDED.parents,
	state=EXCLUDED.state, state_type=EXCLUDED.state_type,
	attempt=EXCLUDED.attempt, max_attempts=EXCLUDED.max_attempts,
	output=EXCLUDED.output, long_output=EXCLUDED.long_output,
	perfdata=EXCLUDED.perfdata, perfdata_raw=EXCLUDED.perfdata_raw,
	latency_ms=EXCLUDED.latency_ms, execution_time_ms=EXCLUDED.execution_time_ms,
	last_check=EXCLUDED.last_check, next_check=EXCLUDED.next_check,
	last_state_change=EXCLUDED.last_state_change, last_hard_state_change=EXCLUDED.last_hard_state_change,
	last_hard_state=EXCLUDED.last_hard_state, last_notification=EXCLUDED.last_notification,
	notification_number=EXCLUDED.notification_number, problem_started_at=EXCLUDED.problem_started_at,
	flapping=EXCLUDED.flapping, percent_state_change=EXCLUDED.percent_state_change,
	state_history=EXCLUDED.state_history,
	acknowledged=EXCLUDED.acknowledged, in_downtime=EXCLUDED.in_downtime,
	downtime_depth=EXCLUDED.downtime_depth,
	active_checks_enabled=EXCLUDED.active_checks_enabled,
	passive_checks_enabled=EXCLUDED.passive_checks_enabled,
	notifications_enabled=EXCLUDED.notifications_enabled,
	business_impact=EXCLUDED.business_impact,
	effective_business_impact=EXCLUDED.effective_business_impact,
	is_problem=EXCLUDED.is_problem, is_impact=EXCLUDED.is_impact,
	source_problems=EXCLUDED.source_problems, impacts=EXCLUDED.impacts,
	check_command=EXCLUDED.check_command,
	event_handler=EXCLUDED.event_handler,
	event_handler_enabled=EXCLUDED.event_handler_enabled,
	active_modulations=EXCLUDED.active_modulations,
	notes=EXCLUDED.notes,
	notes_url=EXCLUDED.notes_url,
	action_url=EXCLUDED.action_url,
	icon_image=EXCLUDED.icon_image,
	icon_image_alt=EXCLUDED.icon_image_alt,
	coords_2d=EXCLUDED.coords_2d,
	scheduler_name=EXCLUDED.scheduler_name,
	custom_vars=EXCLUDED.custom_vars, updated_at=EXCLUDED.updated_at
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
	scheduler_name, custom_vars, updated_at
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
	$51,$52,$53
)
ON CONFLICT (host_name, description) DO UPDATE SET
	display_name=EXCLUDED.display_name, realm=EXCLUDED.realm,
	service_groups=EXCLUDED.service_groups,
	state=EXCLUDED.state, state_type=EXCLUDED.state_type,
	attempt=EXCLUDED.attempt, max_attempts=EXCLUDED.max_attempts,
	output=EXCLUDED.output, long_output=EXCLUDED.long_output,
	perfdata=EXCLUDED.perfdata, perfdata_raw=EXCLUDED.perfdata_raw,
	latency_ms=EXCLUDED.latency_ms, execution_time_ms=EXCLUDED.execution_time_ms,
	last_check=EXCLUDED.last_check, next_check=EXCLUDED.next_check,
	last_state_change=EXCLUDED.last_state_change, last_hard_state_change=EXCLUDED.last_hard_state_change,
	last_hard_state=EXCLUDED.last_hard_state, last_notification=EXCLUDED.last_notification,
	notification_number=EXCLUDED.notification_number, problem_started_at=EXCLUDED.problem_started_at,
	flapping=EXCLUDED.flapping, percent_state_change=EXCLUDED.percent_state_change,
	state_history=EXCLUDED.state_history,
	acknowledged=EXCLUDED.acknowledged, in_downtime=EXCLUDED.in_downtime,
	downtime_depth=EXCLUDED.downtime_depth,
	active_checks_enabled=EXCLUDED.active_checks_enabled,
	passive_checks_enabled=EXCLUDED.passive_checks_enabled,
	notifications_enabled=EXCLUDED.notifications_enabled,
	business_impact=EXCLUDED.business_impact,
	effective_business_impact=EXCLUDED.effective_business_impact,
	is_problem=EXCLUDED.is_problem, is_impact=EXCLUDED.is_impact,
	source_problems=EXCLUDED.source_problems, impacts=EXCLUDED.impacts,
	bp_rule=EXCLUDED.bp_rule, bp_explanation=EXCLUDED.bp_explanation,
	check_command=EXCLUDED.check_command,
	event_handler=EXCLUDED.event_handler,
	event_handler_enabled=EXCLUDED.event_handler_enabled,
	active_modulations=EXCLUDED.active_modulations,
	notes=EXCLUDED.notes,
	notes_url=EXCLUDED.notes_url,
	action_url=EXCLUDED.action_url,
	icon_image=EXCLUDED.icon_image,
	icon_image_alt=EXCLUDED.icon_image_alt,
	coords_2d=EXCLUDED.coords_2d,
	scheduler_name=EXCLUDED.scheduler_name,
	custom_vars=EXCLUDED.custom_vars, updated_at=EXCLUDED.updated_at
`

func (s *Store) UpsertHostStatus(ctx context.Context, h domain.HostStatus) error {
	return s.upsertHostTx(ctx, func(c context.Context, sql string, args ...any) error {
		_, err := s.pool.Exec(c, sql, args...)
		return err
	}, h)
}

func (s *Store) upsertHostTx(ctx context.Context, execFn func(context.Context, string, ...any) error, h domain.HostStatus) error {
	updated := h.UpdatedAt
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	return execFn(ctx, hostUpsertSQL,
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
	)
}

func (s *Store) upsertServiceTx(ctx context.Context, execFn func(context.Context, string, ...any) error, svc domain.ServiceStatus) error {
	updated := svc.UpdatedAt
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	return execFn(ctx, serviceUpsertSQL,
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
	)
}

func (s *Store) UpsertServiceStatus(ctx context.Context, svc domain.ServiceStatus) error {
	return s.upsertServiceTx(ctx, func(c context.Context, sql string, args ...any) error {
		_, err := s.pool.Exec(c, sql, args...)
		return err
	}, svc)
}

func (s *Store) SyncSchedulerState(ctx context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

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
			s.queueHostUpsert(batch, h)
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
			s.queueServiceUpsert(batch, svc)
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
			if _, err = tx.Exec(ctx, "DELETE FROM host_states WHERE scheduler_name = $1", schedulerName); err != nil {
				return err
			}
		} else {
			// Hash anti-join via temporary COPY table avoids O(H^2) NOT (name = ANY($2)) scans at scale.
			if _, err = tx.Exec(ctx, "CREATE TEMP TABLE tmp_sync_hosts (name TEXT PRIMARY KEY) ON COMMIT DROP"); err != nil {
				return err
			}
			rows := make([][]any, len(sortedHosts))
			for i, h := range sortedHosts {
				rows[i] = []any{textenc.SanitizeUTF8(h.Name)}
			}
			if _, err = tx.CopyFrom(ctx, pgx.Identifier{"tmp_sync_hosts"}, []string{"name"}, pgx.CopyFromRows(rows)); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `
				DELETE FROM host_states hs
				WHERE hs.scheduler_name = $1
				  AND NOT EXISTS (SELECT 1 FROM tmp_sync_hosts t WHERE t.name = hs.name)
			`, schedulerName); err != nil {
				return err
			}
		}

		if len(sortedSvcs) == 0 {
			if _, err = tx.Exec(ctx, "DELETE FROM service_states WHERE scheduler_name = $1", schedulerName); err != nil {
				return err
			}
		} else {
			if _, err = tx.Exec(ctx, "CREATE TEMP TABLE tmp_sync_svcs (host_name TEXT NOT NULL, description TEXT NOT NULL, PRIMARY KEY (host_name, description)) ON COMMIT DROP"); err != nil {
				return err
			}
			rows := make([][]any, len(sortedSvcs))
			for i, svc := range sortedSvcs {
				rows[i] = []any{textenc.SanitizeUTF8(svc.HostName), textenc.SanitizeUTF8(svc.Description)}
			}
			if _, err = tx.CopyFrom(ctx, pgx.Identifier{"tmp_sync_svcs"}, []string{"host_name", "description"}, pgx.CopyFromRows(rows)); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `
				DELETE FROM service_states ss
				WHERE ss.scheduler_name = $1
				  AND NOT EXISTS (
				      SELECT 1 FROM tmp_sync_svcs t
				      WHERE t.host_name = ss.host_name AND t.description = ss.description
				  )
			`, schedulerName); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) queueHostUpsert(batch *pgx.Batch, h domain.HostStatus) {
	updated := h.UpdatedAt
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	batch.Queue(hostUpsertSQL,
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
	)
}

func (s *Store) queueServiceUpsert(batch *pgx.Batch, svc domain.ServiceStatus) {
	updated := svc.UpdatedAt
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	batch.Queue(serviceUpsertSQL,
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
	)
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
	_ = json.Unmarshal(hgroups, &h.HostGroups)
	_ = json.Unmarshal(parents, &h.Parents)
	_ = json.Unmarshal(perf, &h.Perfdata)
	_ = json.Unmarshal(hist, &h.StateHistory)
	_ = json.Unmarshal(sources, &h.SourceProblems)
	_ = json.Unmarshal(impacts, &h.Impacts)
	_ = json.Unmarshal(activeMods, &h.ActiveModulations)
	_ = json.Unmarshal(cv, &h.CustomVars)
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
	_ = json.Unmarshal(sgroups, &svc.ServiceGroups)
	_ = json.Unmarshal(perf, &svc.Perfdata)
	_ = json.Unmarshal(hist, &svc.StateHistory)
	_ = json.Unmarshal(sources, &svc.SourceProblems)
	_ = json.Unmarshal(impacts, &svc.Impacts)
	_ = json.Unmarshal(activeMods, &svc.ActiveModulations)
	_ = json.Unmarshal(cv, &svc.CustomVars)
	return svc, nil
}

func (s *Store) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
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
		conds = append(conds, "state IN (1, 2) AND acknowledged = FALSE AND in_downtime = FALSE")
	}
	if f.Query != "" {
		p := arg("%" + strings.ToLower(f.Query) + "%")
		conds = append(conds, fmt.Sprintf("(LOWER(name) LIKE %s OR LOWER(alias) LIKE %s OR LOWER(address) LIKE %s OR LOWER(output) LIKE %s)", p, p, p, p))
	}

	sql := "SELECT " + hostSelectCols + " FROM host_states"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	switch f.Sort {
	case "impact":
		sql += " ORDER BY effective_business_impact DESC, state DESC, name ASC"
	case "state":
		sql += " ORDER BY state DESC, effective_business_impact DESC, name ASC"
	default:
		sql += " ORDER BY name ASC"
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

func (s *Store) ListServices(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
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
		conds = append(conds, "state IN (1, 2, 3) AND acknowledged = FALSE AND in_downtime = FALSE")
	}
	if f.Query != "" {
		p := arg("%" + strings.ToLower(f.Query) + "%")
		conds = append(conds, fmt.Sprintf("(LOWER(host_name) LIKE %s OR LOWER(description) LIKE %s OR LOWER(output) LIKE %s)", p, p, p))
	}

	sql := "SELECT " + serviceSelectCols + " FROM service_states"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	switch f.Sort {
	case "impact":
		sql += " ORDER BY effective_business_impact DESC, state DESC, host_name ASC, description ASC"
	case "state":
		sql += " ORDER BY state DESC, effective_business_impact DESC, host_name ASC, description ASC"
	default:
		sql += " ORDER BY host_name ASC, description ASC"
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
		_ = json.Unmarshal(impactsRaw, &p.Impacts)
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

func (s *Store) AppendStateHistory(ctx context.Context, entry domain.StateHistoryEntry) error {
	occ := entry.OccurredAt
	if occ.IsZero() {
		occ = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	_, err := s.pool.Exec(ctx, `
		INSERT INTO state_history (object_type, host_name, service_desc, state, state_type, attempt, output, occurred_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
	`, string(entry.ObjectType), pg(entry.HostName), pg(entry.ServiceDesc), pg(entry.State), int(entry.StateType), entry.Attempt, pg(entry.Output), occ)
	return err
}

func (s *Store) ListStateHistory(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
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
		p := arg("%" + strings.ToLower(f.Query) + "%")
		conds = append(conds, fmt.Sprintf("(LOWER(host_name) LIKE %s OR LOWER(service_desc) LIKE %s OR LOWER(output) LIKE %s)", p, p, p))
	}
	sql := "SELECT id, object_type, host_name, service_desc, state, state_type, attempt, output, occurred_at FROM state_history"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += fmt.Sprintf(" ORDER BY occurred_at DESC, id DESC LIMIT %s OFFSET %s", arg(limit), arg(f.Offset))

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
	occ := entry.OccurredAt
	if occ.IsZero() {
		occ = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	_, err := s.pool.Exec(ctx, `
		INSERT INTO notifications (object_type, host_name, service_desc, notification_type, state, contact_name, command_name, output, success, occurred_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
	`, string(entry.ObjectType), pg(entry.HostName), pg(entry.ServiceDesc), pg(entry.NotificationType), pg(entry.State), pg(entry.ContactName), pg(entry.CommandName), pg(entry.Output), entry.Success, occ)
	return err
}

func (s *Store) ListNotifications(ctx context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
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
		p := arg("%" + strings.ToLower(f.Query) + "%")
		conds = append(conds, fmt.Sprintf("(LOWER(host_name) LIKE %s OR LOWER(contact_name) LIKE %s OR LOWER(output) LIKE %s)", p, p, p))
	}
	sql := "SELECT id, object_type, host_name, service_desc, notification_type, state, contact_name, command_name, output, success, occurred_at FROM notifications"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += fmt.Sprintf(" ORDER BY occurred_at DESC, id DESC LIMIT %s OFFSET %s", arg(limit), arg(f.Offset))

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
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if f.Query != "" {
		p := arg("%" + strings.ToLower(f.Query) + "%")
		conds = append(conds, fmt.Sprintf("(LOWER(actor) LIKE %s OR LOWER(action) LIKE %s OR LOWER(target) LIKE %s)", p, p, p))
	}
	sql := "SELECT id, actor, action, target, details, occurred_at FROM audit_log"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += fmt.Sprintf(" ORDER BY occurred_at DESC, id DESC LIMIT %s OFFSET %s", arg(limit), arg(f.Offset))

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
	pg := textenc.SanitizeUTF8
	// Use binary PostgreSQL COPY protocol for medium/large batches (5-10x faster than individual INSERTs).
	if len(points) >= 8 {
		rows := make([][]any, len(points))
		for i, p := range points {
			ts := p.Time
			if ts.IsZero() {
				ts = time.Now().UTC()
			}
			rows[i] = []any{ts, pg(p.HostName), pg(p.ServiceDesc), pg(p.Metric), p.Value, pg(p.UOM), p.Warn, p.Crit, p.Min, p.Max}
		}
		_, err := s.pool.CopyFrom(
			ctx,
			pgx.Identifier{"perfdata_points"},
			[]string{"time", "host_name", "service_desc", "metric", "value", "uom", "warn", "crit", "min_val", "max_val"},
			pgx.CopyFromRows(rows),
		)
		return err
	}
	batch := &pgx.Batch{}
	for _, p := range points {
		ts := p.Time
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		batch.Queue(`
			INSERT INTO perfdata_points (time, host_name, service_desc, metric, value, uom, warn, crit, min_val, max_val)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		`, ts, pg(p.HostName), pg(p.ServiceDesc), pg(p.Metric), p.Value, pg(p.UOM), p.Warn, p.Crit, p.Min, p.Max)
	}
	br := s.pool.SendBatch(ctx, batch)
	defer br.Close()
	for range points {
		if _, err := br.Exec(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) QueryPerfdata(ctx context.Context, q store.PerfdataQuery) ([]domain.PerfdataPoint, error) {
	maxPts := q.MaxPoints
	if maxPts <= 0 || maxPts > 1000 {
		maxPts = 240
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
	rows, err := s.pool.Query(ctx, `
		SELECT time, host_name, service_desc, metric, value, uom, warn, crit, min_val, max_val
		FROM perfdata_points
		WHERE host_name = $1 AND service_desc = $2 AND metric = $3 AND time >= $4 AND time <= $5
		ORDER BY time ASC
		LIMIT $6
	`, q.HostName, q.ServiceDesc, q.Metric, from, to, maxPts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.PerfdataPoint
	for rows.Next() {
		var p domain.PerfdataPoint
		if err := rows.Scan(&p.Time, &p.HostName, &p.ServiceDesc, &p.Metric, &p.Value, &p.UOM, &p.Warn, &p.Crit, &p.Min, &p.Max); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) queryPerfdataHourly(ctx context.Context, hostName, serviceDesc, metric string, from, to time.Time, maxPts int) ([]domain.PerfdataPoint, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT bucket, host_name, service_desc, metric, avg_val, uom, warn, crit, min_val, max_val
		FROM perfdata_hourly
		WHERE host_name = $1 AND service_desc = $2 AND metric = $3 AND bucket >= date_trunc('hour', $4::timestamptz) AND bucket <= $5
		ORDER BY bucket ASC
		LIMIT $6
	`, hostName, serviceDesc, metric, from, to, maxPts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.PerfdataPoint
	for rows.Next() {
		var p domain.PerfdataPoint
		if err := rows.Scan(&p.Time, &p.HostName, &p.ServiceDesc, &p.Metric, &p.Value, &p.UOM, &p.Warn, &p.Crit, &p.Min, &p.Max); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) ListPerfdataMetrics(ctx context.Context, hostName, serviceDesc string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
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
	defer rows.Close()
	var out []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) UpsertDowntime(ctx context.Context, d domain.Downtime) error {
	pg := textenc.SanitizeUTF8
	_, err := s.pool.Exec(ctx, `
		INSERT INTO downtimes (id, object_type, host_name, service_desc, author, comment, start_time, end_time, active, cancelled, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT (id) DO UPDATE SET
			active=EXCLUDED.active, cancelled=EXCLUDED.cancelled,
			start_time=EXCLUDED.start_time, end_time=EXCLUDED.end_time, comment=EXCLUDED.comment
	`, pg(d.ID), string(d.ObjectType), pg(d.HostName), pg(d.ServiceDesc), pg(d.Author), pg(d.Comment), d.StartTime, d.EndTime, d.Active, d.Cancelled, d.CreatedAt)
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
	sql += " ORDER BY start_time DESC"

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
	pg := textenc.SanitizeUTF8
	_, err := s.pool.Exec(ctx, `
		INSERT INTO acknowledgements (id, object_type, host_name, service_desc, author, comment, sticky, persistent, notify, active, created_at, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		ON CONFLICT (id) DO UPDATE SET active=EXCLUDED.active, comment=EXCLUDED.comment, expires_at=EXCLUDED.expires_at
	`, pg(a.ID), string(a.ObjectType), pg(a.HostName), pg(a.ServiceDesc), pg(a.Author), pg(a.Comment), a.Sticky, a.Persistent, a.Notify, a.Active, a.CreatedAt, a.ExpiresAt)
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
		conds = append(conds, "active = TRUE")
	}
	sql := "SELECT id, object_type, host_name, service_desc, author, comment, sticky, persistent, notify, active, created_at, expires_at FROM acknowledgements"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += " ORDER BY created_at DESC"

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
	pg := textenc.SanitizeUTF8
	_, err := s.pool.Exec(ctx, `
		INSERT INTO comments (id, object_type, host_name, service_desc, author, content, persistent, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (id) DO UPDATE SET content=EXCLUDED.content, persistent=EXCLUDED.persistent
	`, pg(c.ID), string(c.ObjectType), pg(c.HostName), pg(c.ServiceDesc), pg(c.Author), pg(c.Content), c.Persistent, c.CreatedAt)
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
	sql += " ORDER BY created_at DESC"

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
	_, err := s.pool.Exec(ctx, `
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
		_ = json.Unmarshal(statsRaw, &d.Stats)
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) SaveConfigSnapshot(ctx context.Context, snap domain.ConfigSnapshot) error {
	loaded := snap.LoadedAt
	if loaded.IsZero() {
		loaded = time.Now().UTC()
	}
	raw := snap.RawSummary
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	_, err := s.pool.Exec(ctx, `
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

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, "SELECT COUNT(*) FROM users").Scan(&n)
	return n, err
}

func (s *Store) CreateUser(ctx context.Context, u store.User) (*store.User, error) {
	var out store.User
	err := s.pool.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, role, display_name)
		VALUES ($1,$2,$3,$4)
		RETURNING id, username, password_hash, role, display_name, created_at
	`, u.Username, u.PasswordHash, u.Role, u.DisplayName).Scan(&out.ID, &out.Username, &out.PasswordHash, &out.Role, &out.DisplayName, &out.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) GetUserByUsername(ctx context.Context, username string) (*store.User, error) {
	var out store.User
	err := s.pool.QueryRow(ctx, `
		SELECT id, username, password_hash, role, display_name, created_at
		FROM users WHERE username = $1
	`, username).Scan(&out.ID, &out.Username, &out.PasswordHash, &out.Role, &out.DisplayName, &out.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &out, nil
}

func (s *Store) GetUserByID(ctx context.Context, id int64) (*store.User, error) {
	var out store.User
	err := s.pool.QueryRow(ctx, `
		SELECT id, username, password_hash, role, display_name, created_at
		FROM users WHERE id = $1
	`, id).Scan(&out.ID, &out.Username, &out.PasswordHash, &out.Role, &out.DisplayName, &out.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &out, nil
}

func (s *Store) UpdateUser(ctx context.Context, id int64, role, displayName, passwordHash string) (*store.User, error) {
	var out store.User
	var err error
	if passwordHash != "" {
		err = s.pool.QueryRow(ctx, `
			UPDATE users
			SET role = CASE WHEN $2 <> '' THEN $2 ELSE role END,
			    display_name = $3,
			    password_hash = $4
			WHERE id = $1
			RETURNING id, username, password_hash, role, display_name, created_at
		`, id, role, displayName, passwordHash).Scan(&out.ID, &out.Username, &out.PasswordHash, &out.Role, &out.DisplayName, &out.CreatedAt)
	} else {
		err = s.pool.QueryRow(ctx, `
			UPDATE users
			SET role = CASE WHEN $2 <> '' THEN $2 ELSE role END,
			    display_name = $3
			WHERE id = $1
			RETURNING id, username, password_hash, role, display_name, created_at
		`, id, role, displayName).Scan(&out.ID, &out.Username, &out.PasswordHash, &out.Role, &out.DisplayName, &out.CreatedAt)
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &out, nil
}

func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM users WHERE id = $1", id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) ListUsers(ctx context.Context) ([]store.User, error) {
	rows, err := s.pool.Query(ctx, "SELECT id, username, role, display_name, created_at FROM users ORDER BY username ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.User
	for rows.Next() {
		var u store.User
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.DisplayName, &u.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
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
		_ = json.Unmarshal(portsRaw, &run.Ports)
		_ = json.Unmarshal(resultsRaw, &run.Results)
		out = append(out, run)
	}
	return out, rows.Err()
}

func (s *Store) LoadRetention(ctx context.Context, hostNames []string) (domain.RetentionSnapshot, error) {
	var snap domain.RetentionSnapshot

	// 1. Hosts.
	var (
		rows pgx.Rows
		err  error
	)
	if len(hostNames) > 0 {
		rows, err = s.pool.Query(ctx, "SELECT "+hostSelectCols+" FROM host_states WHERE name = ANY($1) ORDER BY name ASC", hostNames)
	} else {
		rows, err = s.pool.Query(ctx, "SELECT "+hostSelectCols+" FROM host_states ORDER BY name ASC")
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
		rows, err = s.pool.Query(ctx, "SELECT "+serviceSelectCols+" FROM service_states WHERE host_name = ANY($1) ORDER BY host_name ASC, description ASC", hostNames)
	} else {
		rows, err = s.pool.Query(ctx, "SELECT "+serviceSelectCols+" FROM service_states ORDER BY host_name ASC, description ASC")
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
		rows, err = s.pool.Query(ctx, `
			SELECT id, object_type, host_name, service_desc, author, comment, start_time, end_time, active, cancelled, created_at
			FROM downtimes
			WHERE cancelled = FALSE AND end_time > NOW() AND host_name = ANY($1)
			ORDER BY start_time DESC
		`, hostNames)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT id, object_type, host_name, service_desc, author, comment, start_time, end_time, active, cancelled, created_at
			FROM downtimes
			WHERE cancelled = FALSE AND end_time > NOW()
			ORDER BY start_time DESC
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
		rows, err = s.pool.Query(ctx, `
			SELECT id, object_type, host_name, service_desc, author, comment, sticky, persistent, notify, active, created_at, expires_at
			FROM acknowledgements
			WHERE active = TRUE AND (expires_at IS NULL OR expires_at > NOW()) AND host_name = ANY($1)
			ORDER BY created_at DESC
		`, hostNames)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT id, object_type, host_name, service_desc, author, comment, sticky, persistent, notify, active, created_at, expires_at
			FROM acknowledgements
			WHERE active = TRUE AND (expires_at IS NULL OR expires_at > NOW())
			ORDER BY created_at DESC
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
		rows, err = s.pool.Query(ctx, `
			SELECT id, object_type, host_name, service_desc, author, content, persistent, created_at
			FROM comments
			WHERE host_name = ANY($1)
			ORDER BY created_at DESC
		`, hostNames)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT id, object_type, host_name, service_desc, author, content, persistent, created_at
			FROM comments
			ORDER BY created_at DESC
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
	rows, err = s.pool.Query(ctx, `
		SELECT id, contact_name, author, comment, start_time, end_time, active, cancelled, created_at
		FROM contact_downtimes
		WHERE cancelled = FALSE AND end_time > NOW()
		ORDER BY start_time DESC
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
	created := d.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	_, err := s.pool.Exec(ctx, `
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
	sql += " ORDER BY start_time DESC"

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

func (s *Store) ApplyBrok(ctx context.Context, b domain.Brok) error {
	switch b.Type {
	case domain.BrokInitialSync:
		var p domain.InitialSyncPayload
		if err := json.Unmarshal(b.Payload, &p); err != nil {
			return err
		}
		if err := s.SyncSchedulerState(ctx, p.SchedulerName, p.Hosts, p.Services); err != nil {
			return err
		}
		for _, d := range p.Downtimes {
			if err := s.UpsertDowntime(ctx, d); err != nil {
				return err
			}
		}
		for _, a := range p.Acknowledgements {
			if err := s.UpsertAcknowledgement(ctx, a); err != nil {
				return err
			}
		}
		for _, c := range p.Comments {
			if err := s.UpsertComment(ctx, c); err != nil {
				return err
			}
		}
		for _, cd := range p.ContactDowntimes {
			if err := s.UpsertContactDowntime(ctx, cd); err != nil {
				return err
			}
		}
		return nil
	case domain.BrokContactDowntime:
		var cd domain.ContactDowntime
		if err := json.Unmarshal(b.Payload, &cd); err != nil {
			return err
		}
		return s.UpsertContactDowntime(ctx, cd)
	case domain.BrokHostStatus:
		var h domain.HostStatus
		if err := json.Unmarshal(b.Payload, &h); err != nil {
			return err
		}
		return s.UpsertHostStatus(ctx, h)
	case domain.BrokServiceStatus:
		var svc domain.ServiceStatus
		if err := json.Unmarshal(b.Payload, &svc); err != nil {
			return err
		}
		return s.UpsertServiceStatus(ctx, svc)
	case domain.BrokStateHistory:
		var e domain.StateHistoryEntry
		if err := json.Unmarshal(b.Payload, &e); err != nil {
			return err
		}
		return s.AppendStateHistory(ctx, e)
	case domain.BrokPerfdata:
		var p domain.PerfdataBatchPayload
		if err := json.Unmarshal(b.Payload, &p); err != nil {
			return err
		}
		return s.InsertPerfdata(ctx, p.Points)
	case domain.BrokDowntime:
		var d domain.Downtime
		if err := json.Unmarshal(b.Payload, &d); err != nil {
			return err
		}
		return s.UpsertDowntime(ctx, d)
	case domain.BrokAcknowledgement:
		var a domain.Acknowledgement
		if err := json.Unmarshal(b.Payload, &a); err != nil {
			return err
		}
		return s.UpsertAcknowledgement(ctx, a)
	case domain.BrokComment:
		var c domain.Comment
		if err := json.Unmarshal(b.Payload, &c); err != nil {
			return err
		}
		return s.UpsertComment(ctx, c)
	case domain.BrokCommentDelete:
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(b.Payload, &p); err != nil {
			return err
		}
		return s.DeleteComment(ctx, p.ID)
	case domain.BrokNotification:
		var n store.NotificationLogEntry
		if err := json.Unmarshal(b.Payload, &n); err != nil {
			return err
		}
		return s.AppendNotification(ctx, n)
	case domain.BrokDaemonStatus:
		var d domain.DaemonInfo
		if err := json.Unmarshal(b.Payload, &d); err != nil {
			return err
		}
		return s.UpsertDaemon(ctx, d)
	case domain.BrokConfigSnapshot:
		var snap domain.ConfigSnapshot
		if err := json.Unmarshal(b.Payload, &snap); err != nil {
			return err
		}
		return s.SaveConfigSnapshot(ctx, snap)
	default:
		return nil
	}
}

// ApplyBroksBatch coalesces high-volume status updates and uses bulk COPY/pgx.Batch
// pipelines to reduce O(B) database round-trips to O(1) per broker batch window.
func (s *Store) ApplyBroksBatch(ctx context.Context, broks []domain.Brok) error {
	if len(broks) == 0 {
		return nil
	}
	if len(broks) == 1 {
		return s.ApplyBrok(ctx, broks[0])
	}

	// If an InitialSync is present, execute sequentially up through it to preserve ordering semantics.
	for _, b := range broks {
		if b.Type == domain.BrokInitialSync {
			for _, item := range broks {
				if err := s.ApplyBrok(ctx, item); err != nil {
					return err
				}
			}
			return nil
		}
	}

	hosts := make(map[string]domain.HostStatus)
	svcs := make(map[domain.ServiceKey]domain.ServiceStatus)
	var perfPoints []domain.PerfdataPoint
	var other []domain.Brok

	for _, b := range broks {
		switch b.Type {
		case domain.BrokHostStatus:
			var h domain.HostStatus
			if err := json.Unmarshal(b.Payload, &h); err != nil {
				return err
			}
			hosts[h.Name] = h
		case domain.BrokServiceStatus:
			var svc domain.ServiceStatus
			if err := json.Unmarshal(b.Payload, &svc); err != nil {
				return err
			}
			svcs[domain.ServiceKey{HostName: svc.HostName, Description: svc.Description}] = svc
		case domain.BrokPerfdata:
			var p domain.PerfdataBatchPayload
			if err := json.Unmarshal(b.Payload, &p); err != nil {
				return err
			}
			perfPoints = append(perfPoints, p.Points...)
		default:
			other = append(other, b)
		}
	}

	if len(hosts) > 0 || len(svcs) > 0 {
		batch := &pgx.Batch{}
		// Sort by primary key to prevent deadlocks across concurrent ingest workers.
		if len(hosts) > 0 {
			hNames := make([]string, 0, len(hosts))
			for name := range hosts {
				hNames = append(hNames, name)
			}
			sort.Strings(hNames)
			for _, name := range hNames {
				s.queueHostUpsert(batch, hosts[name])
			}
		}
		if len(svcs) > 0 {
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
			for _, k := range sKeys {
				s.queueServiceUpsert(batch, svcs[k])
			}
		}
		br := s.pool.SendBatch(ctx, batch)
		total := len(hosts) + len(svcs)
		for range total {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return err
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
	}

	if len(perfPoints) > 0 {
		if err := s.InsertPerfdata(ctx, perfPoints); err != nil {
			return err
		}
	}

	for _, b := range other {
		if err := s.ApplyBrok(ctx, b); err != nil {
			return err
		}
	}
	return nil
}

func mustJSON(v any, empty string) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return empty
	}
	return strings.ReplaceAll(string(b), `\u0000`, "")
}
