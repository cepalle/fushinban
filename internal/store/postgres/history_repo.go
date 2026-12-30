// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

type timeIDCursor struct {
	OccurredAt time.Time `json:"t"`
	ID         int64     `json:"i"`
}

func encodeTimeIDCursor(ts time.Time, id int64) string {
	b, err := json.Marshal(timeIDCursor{OccurredAt: ts.UTC(), ID: id})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeTimeIDCursor(raw string) (timeIDCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return timeIDCursor{}, store.ErrValidation
	}
	var c timeIDCursor
	if err := json.Unmarshal(b, &c); err != nil || c.OccurredAt.IsZero() {
		return timeIDCursor{}, store.ErrValidation
	}
	return c, nil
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
	return mapPGError(err)
}

func buildStateHistoryWhere(f store.HistoryFilter) ([]string, []any) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	pg := textenc.SanitizeUTF8
	if f.HostName != "" {
		conds = append(conds, "host_name = "+arg(pg(f.HostName)))
	}
	if f.ServiceDesc != "" {
		conds = append(conds, "service_desc = "+arg(pg(f.ServiceDesc)))
	}
	if st := strings.TrimSpace(f.State); st != "" {
		conds = append(conds, "LOWER(state) = LOWER("+arg(pg(st))+")")
	}
	if stRaw := strings.TrimSpace(f.StateType); stRaw != "" {
		if want, ok := store.ParseStateTypeFilter(stRaw); ok {
			conds = append(conds, "state_type = "+arg(int(want)))
		} else {
			conds = append(conds, "1 = 0")
		}
	}
	if f.From != nil && !f.From.IsZero() {
		conds = append(conds, "occurred_at >= "+arg(f.From.UTC()))
	}
	if f.To != nil && !f.To.IsZero() {
		conds = append(conds, "occurred_at <= "+arg(f.To.UTC()))
	}
	if f.Query != "" {
		p := arg(escapeLikePattern(pg(f.Query)))
		conds = append(conds, fmt.Sprintf(`(host_name ILIKE %s ESCAPE '\' OR service_desc ILIKE %s ESCAPE '\' OR output ILIKE %s ESCAPE '\')`, p, p, p))
	}
	return conds, args
}

func (s *Store) ListStateHistory(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, error) {
	limit := clampHistoryLimit(f.Limit)
	offset := max(f.Offset, 0)
	conds, args := buildStateHistoryWhere(f)
	sql := "SELECT id, object_type, host_name, service_desc, state, state_type, attempt, output, occurred_at FROM state_history"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	args = append(args, limit, offset)
	sql += fmt.Sprintf(" ORDER BY occurred_at DESC, id DESC LIMIT $%d OFFSET $%d", len(args)-1, len(args))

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

// ListStateHistoryKeyset performs O(limit) cursor-based pagination over state_history.
func (s *Store) ListStateHistoryKeyset(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, string, error) {
	limit := clampHistoryLimit(f.Limit)
	conds, args := buildStateHistoryWhere(f)
	if f.Cursor != "" {
		cur, err := decodeTimeIDCursor(f.Cursor)
		if err != nil {
			return nil, "", err
		}
		args = append(args, cur.OccurredAt, cur.ID)
		conds = append(conds, fmt.Sprintf("(occurred_at, id) < ($%d, $%d)", len(args)-1, len(args)))
	}
	sql := "SELECT id, object_type, host_name, service_desc, state, state_type, attempt, output, occurred_at FROM state_history"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	args = append(args, limit+1)
	sql += fmt.Sprintf(" ORDER BY occurred_at DESC, id DESC LIMIT $%d", len(args))

	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	var out []domain.StateHistoryEntry
	for rows.Next() {
		var e domain.StateHistoryEntry
		var obj string
		var st int
		if err := rows.Scan(&e.ID, &obj, &e.HostName, &e.ServiceDesc, &e.State, &st, &e.Attempt, &e.Output, &e.OccurredAt); err != nil {
			return nil, "", err
		}
		e.ObjectType = domain.ObjectType(obj)
		e.StateType = domain.StateType(st)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = encodeTimeIDCursor(last.OccurredAt, last.ID)
	}
	return out, nextCursor, nil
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
	return mapPGError(err)
}

func buildNotificationWhere(f store.HistoryFilter) ([]string, []any) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	pg := textenc.SanitizeUTF8
	if f.HostName != "" {
		conds = append(conds, "host_name = "+arg(pg(f.HostName)))
	}
	if f.ServiceDesc != "" {
		conds = append(conds, "service_desc = "+arg(pg(f.ServiceDesc)))
	}
	if st := strings.TrimSpace(f.State); st != "" {
		conds = append(conds, "LOWER(state) = LOWER("+arg(pg(st))+")")
	}
	if f.From != nil && !f.From.IsZero() {
		conds = append(conds, "occurred_at >= "+arg(f.From.UTC()))
	}
	if f.To != nil && !f.To.IsZero() {
		conds = append(conds, "occurred_at <= "+arg(f.To.UTC()))
	}
	if f.Query != "" {
		p := arg(escapeLikePattern(pg(f.Query)))
		conds = append(conds, fmt.Sprintf(`(host_name ILIKE %s ESCAPE '\' OR contact_name ILIKE %s ESCAPE '\' OR output ILIKE %s ESCAPE '\')`, p, p, p))
	}
	return conds, args
}

func (s *Store) ListNotifications(ctx context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, error) {
	limit := clampHistoryLimit(f.Limit)
	offset := max(f.Offset, 0)
	conds, args := buildNotificationWhere(f)
	sql := "SELECT id, object_type, host_name, service_desc, notification_type, state, contact_name, command_name, output, success, occurred_at FROM notifications"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	args = append(args, limit, offset)
	sql += fmt.Sprintf(" ORDER BY occurred_at DESC, id DESC LIMIT $%d OFFSET $%d", len(args)-1, len(args))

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

// ListNotificationsKeyset performs O(limit) cursor-based pagination over notifications.
func (s *Store) ListNotificationsKeyset(ctx context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, string, error) {
	limit := clampHistoryLimit(f.Limit)
	conds, args := buildNotificationWhere(f)
	if f.Cursor != "" {
		cur, err := decodeTimeIDCursor(f.Cursor)
		if err != nil {
			return nil, "", err
		}
		args = append(args, cur.OccurredAt, cur.ID)
		conds = append(conds, fmt.Sprintf("(occurred_at, id) < ($%d, $%d)", len(args)-1, len(args)))
	}
	sql := "SELECT id, object_type, host_name, service_desc, notification_type, state, contact_name, command_name, output, success, occurred_at FROM notifications"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	args = append(args, limit+1)
	sql += fmt.Sprintf(" ORDER BY occurred_at DESC, id DESC LIMIT $%d", len(args))

	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	var out []store.NotificationLogEntry
	for rows.Next() {
		var e store.NotificationLogEntry
		var obj string
		if err := rows.Scan(&e.ID, &obj, &e.HostName, &e.ServiceDesc, &e.NotificationType, &e.State, &e.ContactName, &e.CommandName, &e.Output, &e.Success, &e.OccurredAt); err != nil {
			return nil, "", err
		}
		e.ObjectType = domain.ObjectType(obj)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = encodeTimeIDCursor(last.OccurredAt, last.ID)
	}
	return out, nextCursor, nil
}

func (s *Store) AppendAudit(ctx context.Context, actor, action, target string, details json.RawMessage) error {
	if len(details) == 0 {
		details = json.RawMessage(`{}`)
	}
	pg := textenc.SanitizeUTF8
	cleanDetails := stripJSONNullEscapes(pg(string(details)))
	_, err := s.pool.Exec(ctx, `
		INSERT INTO audit_log (actor, action, target, details) VALUES ($1,$2,$3,$4)
	`, pg(actor), pg(action), pg(target), json.RawMessage(cleanDetails))
	return mapPGError(err)
}

func buildAuditWhere(f store.HistoryFilter) ([]string, []any) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if f.From != nil && !f.From.IsZero() {
		conds = append(conds, "occurred_at >= "+arg(f.From.UTC()))
	}
	if f.To != nil && !f.To.IsZero() {
		conds = append(conds, "occurred_at <= "+arg(f.To.UTC()))
	}
	if f.Query != "" {
		p := arg(escapeLikePattern(textenc.SanitizeUTF8(f.Query)))
		conds = append(conds, fmt.Sprintf(`(actor ILIKE %s ESCAPE '\' OR action ILIKE %s ESCAPE '\' OR target ILIKE %s ESCAPE '\')`, p, p, p))
	}
	return conds, args
}

func (s *Store) ListAudit(ctx context.Context, f store.HistoryFilter) ([]domain.AuditEntry, error) {
	limit := clampHistoryLimit(f.Limit)
	offset := max(f.Offset, 0)
	conds, args := buildAuditWhere(f)
	sql := "SELECT id, actor, action, target, details, occurred_at FROM audit_log"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	args = append(args, limit, offset)
	sql += fmt.Sprintf(" ORDER BY occurred_at DESC, id DESC LIMIT $%d OFFSET $%d", len(args)-1, len(args))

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

// ListAuditKeyset performs O(limit) cursor-based pagination over audit_log.
func (s *Store) ListAuditKeyset(ctx context.Context, f store.HistoryFilter) ([]domain.AuditEntry, string, error) {
	limit := clampHistoryLimit(f.Limit)
	conds, args := buildAuditWhere(f)
	if f.Cursor != "" {
		cur, err := decodeTimeIDCursor(f.Cursor)
		if err != nil {
			return nil, "", err
		}
		args = append(args, cur.OccurredAt, cur.ID)
		conds = append(conds, fmt.Sprintf("(occurred_at, id) < ($%d, $%d)", len(args)-1, len(args)))
	}
	sql := "SELECT id, actor, action, target, details, occurred_at FROM audit_log"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	args = append(args, limit+1)
	sql += fmt.Sprintf(" ORDER BY occurred_at DESC, id DESC LIMIT $%d", len(args))

	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	var out []domain.AuditEntry
	for rows.Next() {
		var e domain.AuditEntry
		if err := rows.Scan(&e.ID, &e.Actor, &e.Action, &e.Target, &e.Details, &e.OccurredAt); err != nil {
			return nil, "", err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = encodeTimeIDCursor(last.OccurredAt, last.ID)
	}
	return out, nextCursor, nil
}
