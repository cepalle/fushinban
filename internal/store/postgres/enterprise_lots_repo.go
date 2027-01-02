// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/textenc"
)

func (s *Store) UpsertSLADailyRollups(ctx context.Context, rollups []store.SLADailyRollup) error {
	if len(rollups) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	pg := textenc.SanitizeUTF8
	for _, r := range rollups {
		day := r.Day.UTC().Truncate(24 * time.Hour)
		batch.Queue(`
			INSERT INTO sla_daily_rollups (
				day, object_type, host_name, service_desc, time_period,
				total_seconds, available_seconds, unplanned_downtime_seconds,
				scheduled_downtime_seconds, indeterminate_seconds, transitions
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
			ON CONFLICT (day, object_type, host_name, service_desc, time_period) DO UPDATE SET
				total_seconds = EXCLUDED.total_seconds,
				available_seconds = EXCLUDED.available_seconds,
				unplanned_downtime_seconds = EXCLUDED.unplanned_downtime_seconds,
				scheduled_downtime_seconds = EXCLUDED.scheduled_downtime_seconds,
				indeterminate_seconds = EXCLUDED.indeterminate_seconds,
				transitions = EXCLUDED.transitions
		`, day, string(r.ObjectType), pg(r.HostName), pg(r.ServiceDesc), pg(r.TimePeriod),
			r.TotalSeconds, r.AvailableSeconds, r.UnplannedDowntimeSeconds,
			r.ScheduledDowntimeSeconds, r.IndeterminateSeconds, r.Transitions)
	}
	br := s.pool.SendBatch(ctx, batch)
	for range rollups {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return mapPGError(err)
		}
	}
	return mapPGError(br.Close())
}

func (s *Store) ListSLADailyRollups(ctx context.Context, hostName, serviceDesc string, from, to time.Time) ([]store.SLADailyRollup, error) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	pg := textenc.SanitizeUTF8
	if hostName != "" {
		conds = append(conds, "host_name = "+arg(pg(hostName)))
	}
	if serviceDesc != "" {
		conds = append(conds, "service_desc = "+arg(pg(serviceDesc)))
	}
	if !from.IsZero() {
		conds = append(conds, "day >= "+arg(from.UTC().Truncate(24*time.Hour)))
	}
	if !to.IsZero() {
		conds = append(conds, "day <= "+arg(to.UTC().Truncate(24*time.Hour)))
	}
	sql := `SELECT day, object_type, host_name, service_desc, time_period,
		total_seconds, available_seconds, unplanned_downtime_seconds,
		scheduled_downtime_seconds, indeterminate_seconds, transitions
		FROM sla_daily_rollups`
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += " ORDER BY day ASC, host_name ASC, service_desc ASC"
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()
	var out []store.SLADailyRollup
	for rows.Next() {
		var r store.SLADailyRollup
		var obj string
		if err := rows.Scan(&r.Day, &obj, &r.HostName, &r.ServiceDesc, &r.TimePeriod,
			&r.TotalSeconds, &r.AvailableSeconds, &r.UnplannedDowntimeSeconds,
			&r.ScheduledDowntimeSeconds, &r.IndeterminateSeconds, &r.Transitions); err != nil {
			return nil, mapPGError(err)
		}
		r.ObjectType = domain.ObjectType(obj)
		r.Day = r.Day.UTC().Truncate(24 * time.Hour)
		out = append(out, r)
	}
	return out, mapPGError(rows.Err())
}

const configDraftCols = `
	id, title, description, author, delegated_contact, status,
	changes_json, reviewer, review_note, created_at, updated_at, applied_at
`

func (s *Store) scanConfigDraft(row pgx.Row) (store.ConfigDraft, error) {
	var d store.ConfigDraft
	var changesRaw json.RawMessage
	err := row.Scan(&d.ID, &d.Title, &d.Description, &d.Author, &d.DelegatedContact, &d.Status,
		&changesRaw, &d.Reviewer, &d.ReviewNote, &d.CreatedAt, &d.UpdatedAt, &d.AppliedAt)
	if err != nil {
		return d, err
	}
	dec, err := s.crypto.DecryptJSONWithAAD(changesRaw, "config_drafts|"+d.ID+"|changes_json")
	if err != nil {
		return d, fmt.Errorf("decrypt draft %s: %w", d.ID, err)
	}
	if len(dec) > 0 {
		if uErr := json.Unmarshal(dec, &d.Changes); uErr != nil {
			return d, fmt.Errorf("decode draft %s changes: %w", d.ID, uErr)
		}
	}
	if d.Changes == nil {
		d.Changes = []store.ConfigDraftChange{}
	}
	return d, nil
}

func (s *Store) ListConfigDrafts(ctx context.Context, author, status string) ([]store.ConfigDraft, error) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if author != "" {
		conds = append(conds, "author = "+arg(textenc.SanitizeUTF8(author)))
	}
	if status != "" {
		conds = append(conds, "status = "+arg(textenc.SanitizeUTF8(status)))
	}
	sql := "SELECT " + configDraftCols + " FROM config_drafts"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += fmt.Sprintf(" ORDER BY updated_at DESC, id ASC LIMIT %d", store.MaxConfigDraftListRows)
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()
	var out []store.ConfigDraft
	for rows.Next() {
		d, err := s.scanConfigDraft(rows)
		if err != nil {
			return nil, mapPGError(err)
		}
		out = append(out, d)
	}
	return out, mapPGError(rows.Err())
}

func (s *Store) GetConfigDraft(ctx context.Context, id string) (*store.ConfigDraft, error) {
	d, err := s.scanConfigDraft(s.pool.QueryRow(ctx, "SELECT "+configDraftCols+" FROM config_drafts WHERE id = $1", textenc.SanitizeUTF8(id)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, mapPGError(err)
	}
	return &d, nil
}

func (s *Store) SaveConfigDraft(ctx context.Context, d store.ConfigDraft) (*store.ConfigDraft, error) {
	d, err := store.NormalizeConfigDraft(d)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if d.CreatedAt.IsZero() {
		d.CreatedAt = now
	}
	pg := textenc.SanitizeUTF8
	rawChanges := json.RawMessage(mustJSON(d.Changes, "[]"))
	encChanges, err := s.crypto.EncryptJSONWithAAD(rawChanges, "config_drafts|"+pg(d.ID)+"|changes_json")
	if err != nil {
		return nil, err
	}
	out, err := s.scanConfigDraft(s.pool.QueryRow(ctx, `
		INSERT INTO config_drafts (
			id, title, description, author, delegated_contact, status,
			changes_json, reviewer, review_note, created_at, updated_at, applied_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		ON CONFLICT (id) DO UPDATE SET
			title = EXCLUDED.title,
			description = EXCLUDED.description,
			status = EXCLUDED.status,
			changes_json = EXCLUDED.changes_json,
			reviewer = EXCLUDED.reviewer,
			review_note = EXCLUDED.review_note,
			updated_at = EXCLUDED.updated_at,
			applied_at = EXCLUDED.applied_at
		RETURNING `+configDraftCols,
		pg(d.ID), pg(d.Title), pg(d.Description), pg(d.Author), pg(d.DelegatedContact), d.Status,
		encChanges, pg(d.Reviewer), pg(d.ReviewNote), d.CreatedAt, now, d.AppliedAt,
	))
	if err != nil {
		return nil, mapPGError(err)
	}
	return &out, nil
}

func (s *Store) DeleteConfigDraft(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM config_drafts WHERE id = $1", textenc.SanitizeUTF8(id))
	if err != nil {
		return mapPGError(err)
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) SaveCollectorRun(ctx context.Context, run store.CollectorRun) error {
	if run.StartedAt.IsZero() {
		run.StartedAt = time.Now().UTC()
	}
	if run.CompletedAt.IsZero() {
		run.CompletedAt = run.StartedAt
	}
	rawDetails := run.Details
	if len(rawDetails) == 0 {
		rawDetails = json.RawMessage(`{}`)
	}
	pg := textenc.SanitizeUTF8
	encDetails, err := s.crypto.EncryptJSONWithAAD(rawDetails, "collector_runs|"+pg(run.ID)+"|details")
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO collector_runs (
			id, source_name, source_type, status, assets_seen, added_count, changed_count,
			missing_count, draft_id, error_message, details_json, started_at, completed_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (id) DO UPDATE SET
			status = EXCLUDED.status,
			assets_seen = EXCLUDED.assets_seen,
			added_count = EXCLUDED.added_count,
			changed_count = EXCLUDED.changed_count,
			missing_count = EXCLUDED.missing_count,
			draft_id = EXCLUDED.draft_id,
			error_message = EXCLUDED.error_message,
			details_json = EXCLUDED.details_json,
			completed_at = EXCLUDED.completed_at
	`, pg(run.ID), pg(run.SourceName), pg(run.SourceType), pg(run.Status), run.AssetsSeen,
		run.AddedCount, run.ChangedCount, run.MissingCount, pg(run.DraftID), pg(run.ErrorMessage),
		encDetails, run.StartedAt, run.CompletedAt)
	return mapPGError(err)
}

func (s *Store) ListCollectorRuns(ctx context.Context, sourceName string, limit int) ([]store.CollectorRun, error) {
	if limit <= 0 {
		limit = 50
	} else if limit > 500 {
		limit = 500
	}
	var (
		rows pgx.Rows
		err  error
	)
	if sourceName != "" {
		rows, err = s.pool.Query(ctx, `
			SELECT id, source_name, source_type, status, assets_seen, added_count, changed_count,
			       missing_count, draft_id, error_message, details_json, started_at, completed_at
			FROM collector_runs WHERE source_name = $1 ORDER BY started_at DESC, id DESC LIMIT $2
		`, textenc.SanitizeUTF8(sourceName), limit)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT id, source_name, source_type, status, assets_seen, added_count, changed_count,
			       missing_count, draft_id, error_message, details_json, started_at, completed_at
			FROM collector_runs ORDER BY started_at DESC, id DESC LIMIT $1
		`, limit)
	}
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()
	var out []store.CollectorRun
	for rows.Next() {
		var r store.CollectorRun
		var raw json.RawMessage
		if err := rows.Scan(&r.ID, &r.SourceName, &r.SourceType, &r.Status, &r.AssetsSeen,
			&r.AddedCount, &r.ChangedCount, &r.MissingCount, &r.DraftID, &r.ErrorMessage,
			&raw, &r.StartedAt, &r.CompletedAt); err != nil {
			return nil, mapPGError(err)
		}
		dec, err := s.crypto.DecryptJSONWithAAD(raw, "collector_runs|"+r.ID+"|details")
		if err != nil {
			return nil, fmt.Errorf("decrypt collector run %s: %w", r.ID, err)
		}
		r.Details = dec
		out = append(out, r)
	}
	return out, mapPGError(rows.Err())
}

const recurringDowntimeCols = `
	id, name, target_type, host_name, service_desc, target_name, include_services,
	schedule_kind, weekdays, day_of_month, start_hour, start_minute, duration_minutes,
	timezone, fixed, comment, author, enabled, created_at, updated_at
`

func (s *Store) scanRecurringDowntime(row pgx.Row) (domain.RecurringDowntime, error) {
	var r domain.RecurringDowntime
	var weekdaysRaw []byte
	if err := row.Scan(
		&r.ID, &r.Name, &r.TargetType, &r.HostName, &r.ServiceDesc, &r.TargetName, &r.IncludeServices,
		&r.ScheduleKind, &weekdaysRaw, &r.DayOfMonth, &r.StartHour, &r.StartMinute, &r.DurationMinutes,
		&r.Timezone, &r.Fixed, &r.Comment, &r.Author, &r.Enabled, &r.CreatedAt, &r.UpdatedAt,
	); err != nil {
		return r, err
	}
	if len(weekdaysRaw) > 0 {
		if err := json.Unmarshal(weekdaysRaw, &r.Weekdays); err != nil {
			return r, fmt.Errorf("decode recurring downtime %s weekdays: %w", r.ID, err)
		}
		if len(r.Weekdays) == 0 {
			r.Weekdays = nil
		}
	}
	r.Comment = s.crypto.DecryptOrPlaceholder(r.Comment, "recurring_downtimes|"+r.ID+"|comment")
	return r, nil
}

func (s *Store) UpsertRecurringDowntime(ctx context.Context, r domain.RecurringDowntime) error {
	prepared, err := store.PrepareRecurringDowntime(r, time.Now().UTC())
	if err != nil {
		return err
	}
	pg := textenc.SanitizeUTF8
	encComment, err := s.crypto.EncryptWithAAD(pg(prepared.Comment), "recurring_downtimes|"+pg(prepared.ID)+"|comment")
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO recurring_downtimes (
			id, name, target_type, host_name, service_desc, target_name, include_services,
			schedule_kind, weekdays, day_of_month, start_hour, start_minute, duration_minutes,
			timezone, fixed, comment, author, enabled, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)
		ON CONFLICT (id) DO UPDATE SET
			name = EXCLUDED.name,
			target_type = EXCLUDED.target_type,
			host_name = EXCLUDED.host_name,
			service_desc = EXCLUDED.service_desc,
			target_name = EXCLUDED.target_name,
			include_services = EXCLUDED.include_services,
			schedule_kind = EXCLUDED.schedule_kind,
			weekdays = EXCLUDED.weekdays,
			day_of_month = EXCLUDED.day_of_month,
			start_hour = EXCLUDED.start_hour,
			start_minute = EXCLUDED.start_minute,
			duration_minutes = EXCLUDED.duration_minutes,
			timezone = EXCLUDED.timezone,
			fixed = EXCLUDED.fixed,
			comment = EXCLUDED.comment,
			author = CASE WHEN recurring_downtimes.author <> '' THEN recurring_downtimes.author ELSE EXCLUDED.author END,
			enabled = EXCLUDED.enabled,
			updated_at = EXCLUDED.updated_at
	`,
		pg(prepared.ID), pg(prepared.Name), pg(prepared.TargetType), pg(prepared.HostName),
		pg(prepared.ServiceDesc), pg(prepared.TargetName), prepared.IncludeServices,
		pg(prepared.ScheduleKind), mustJSON(prepared.Weekdays, "[]"), prepared.DayOfMonth,
		prepared.StartHour, prepared.StartMinute, prepared.DurationMinutes,
		pg(prepared.Timezone), prepared.Fixed, encComment, pg(prepared.Author),
		prepared.Enabled, prepared.CreatedAt, prepared.UpdatedAt,
	)
	return mapPGError(err)
}

func (s *Store) GetRecurringDowntime(ctx context.Context, id string) (*domain.RecurringDowntime, error) {
	r, err := s.scanRecurringDowntime(s.pool.QueryRow(
		ctx,
		"SELECT "+recurringDowntimeCols+" FROM recurring_downtimes WHERE id = $1",
		textenc.SanitizeUTF8(strings.TrimSpace(id)),
	))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, mapPGError(err)
	}
	return &r, nil
}

func (s *Store) ListRecurringDowntimes(ctx context.Context) ([]domain.RecurringDowntime, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+recurringDowntimeCols+" FROM recurring_downtimes ORDER BY name ASC, id ASC")
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()
	var out []domain.RecurringDowntime
	for rows.Next() {
		r, err := s.scanRecurringDowntime(rows)
		if err != nil {
			return nil, mapPGError(err)
		}
		out = append(out, r)
	}
	return out, mapPGError(rows.Err())
}

func (s *Store) DeleteRecurringDowntime(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM recurring_downtimes WHERE id = $1", textenc.SanitizeUTF8(strings.TrimSpace(id)))
	if err != nil {
		return mapPGError(err)
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}
