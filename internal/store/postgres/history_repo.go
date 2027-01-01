// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/fushinban/internal/cryptobox"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/textenc"
)

func (s *Store) AppendStateHistory(ctx context.Context, entry domain.StateHistoryEntry) error {
	var box *cryptobox.Box
	if s.encryptOutputs {
		box = s.crypto
	}
	return appendStateHistoryExec(ctx, s.pool.Exec, box, entry, nil, 0, 0, 0)
}

func stateHistoryInsertSQLAndArgs(box *cryptobox.Box, entry domain.StateHistoryEntry, brokSource *string, epoch, brokSeq int64, itemIdx int) (string, []any, error) {
	occ := entry.OccurredAt
	if occ.IsZero() {
		occ = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	outText := pg(entry.Output)
	if box.Enabled() {
		var err error
		outText, err = box.EncryptWithAAD(outText, "state_history|"+pg(entry.HostName)+"|"+pg(entry.ServiceDesc)+"|output")
		if err != nil {
			return "", nil, err
		}
	}
	if brokSource != nil {
		return `
			INSERT INTO state_history (object_type, host_name, service_desc, state, state_type, attempt, output, occurred_at, brok_source, scheduler_epoch, brok_seq, brok_item_idx)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
			ON CONFLICT (brok_source, scheduler_epoch, brok_seq, brok_item_idx) WHERE brok_source IS NOT NULL DO NOTHING
		`, []any{string(entry.ObjectType), pg(entry.HostName), pg(entry.ServiceDesc), pg(entry.State), int(entry.StateType), entry.Attempt, outText, occ, pg(*brokSource), epoch, brokSeq, itemIdx}, nil
	}
	return `
		INSERT INTO state_history (object_type, host_name, service_desc, state, state_type, attempt, output, occurred_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
	`, []any{string(entry.ObjectType), pg(entry.HostName), pg(entry.ServiceDesc), pg(entry.State), int(entry.StateType), entry.Attempt, outText, occ}, nil
}

func appendStateHistoryExec(ctx context.Context, execFn execFunc, box *cryptobox.Box, entry domain.StateHistoryEntry, brokSource *string, epoch, brokSeq int64, itemIdx int) error {
	sql, args, err := stateHistoryInsertSQLAndArgs(box, entry, brokSource, epoch, brokSeq, itemIdx)
	if err != nil {
		return err
	}
	_, err = execFn(ctx, sql, args...)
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
	if f.HostsOnly {
		conds = append(conds, "service_desc = ''")
	}
	if cond := visibilityCondition("host_name", "service_desc", f.AllowedHosts, f.AllowedServices, arg); cond != "" {
		conds = append(conds, cond)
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

const stateHistoryColumns = "id, object_type, host_name, service_desc, state, state_type, attempt, output, occurred_at"

func scanStateHistory(row pgx.Row) (domain.StateHistoryEntry, error) {
	var (
		e         domain.StateHistoryEntry
		objType   string
		stateType int
	)
	err := row.Scan(&e.ID, &objType, &e.HostName, &e.ServiceDesc, &e.State, &stateType, &e.Attempt, &e.Output, &e.OccurredAt)
	e.ObjectType, e.StateType = domain.ObjectType(objType), domain.StateType(stateType)
	return e, err
}

// EachStateChange implements store.HistoryStore.
func (s *Store) EachStateChange(ctx context.Context, f store.HistoryFilter, fn func(*domain.StateHistoryEntry) error) error {
	conds, args := buildStateHistoryWhere(f)
	sql := "SELECT " + stateHistoryColumns + " FROM state_history"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	rows, err := s.pool.Query(ctx, sql+" ORDER BY occurred_at, id", args...)
	if err != nil {
		return mapPGError(err)
	}
	defer rows.Close()
	for rows.Next() {
		e, err := scanStateHistory(rows)
		if err != nil {
			return mapPGError(err)
		}
		e.Output = s.crypto.DecryptOrPlaceholder(e.Output, "state_history|"+e.HostName+"|"+e.ServiceDesc+"|output")
		if err := fn(&e); err != nil {
			return err
		}
	}
	return mapPGError(rows.Err())
}

// LastStateChanges implements store.HistoryStore. It looks each object up in the index on
// (host_name, service_desc, occurred_at) rather than reading the whole history.
func (s *Store) LastStateChanges(ctx context.Context, f store.HistoryFilter, before time.Time) ([]domain.StateHistoryEntry, error) {
	conds, args := buildStateHistoryWhere(f)
	args = append(args, before.UTC())
	conds = append(conds, "host_name = o.host", "service_desc = o.service", fmt.Sprintf("occurred_at < $%d", len(args)))
	out, err := queryRows(ctx, s.pool, scanStateHistory, `
		SELECT `+stateHistoryColumns+`
		FROM (
			SELECT name AS host, '' AS service FROM host_states
			UNION ALL
			SELECT host_name, description FROM service_states
		) o CROSS JOIN LATERAL (
			SELECT `+stateHistoryColumns+` FROM state_history
			WHERE `+strings.Join(conds, " AND ")+`
			ORDER BY occurred_at DESC, id DESC LIMIT 1
		) last
		ORDER BY host_name, service_desc`, args...)
	return out, mapPGError(err)
}

// historyTable reads one of the tables of history, latest entry first.
type historyTable[T any] struct {
	selectSQL string
	where     func(store.HistoryFilter) (conds []string, args []any)
	scan      func(pgx.Row) (T, error)
	position  func(*T) store.HistoryCursor
}

func (h historyTable[T]) read(ctx context.Context, q rowQuerier, conds []string, args []any, limit, offset int) ([]T, error) {
	sql := h.selectSQL
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql, args = appendLimit(sql+" ORDER BY occurred_at DESC, id DESC", args, limit, offset)
	out, err := queryRows(ctx, q, h.scan, sql, args...)
	return out, mapPGError(err)
}

func (h historyTable[T]) list(ctx context.Context, q rowQuerier, f store.HistoryFilter) ([]T, error) {
	conds, args := h.where(f)
	return h.read(ctx, q, conds, args, clampHistoryLimit(f.Limit), f.Offset)
}

// keyset reads the page that follows f.Cursor, in a time that only depends on the limit.
func (h historyTable[T]) keyset(ctx context.Context, q rowQuerier, f store.HistoryFilter) ([]T, string, error) {
	conds, args := h.where(f)
	if f.Cursor != "" {
		cur, err := store.DecodeHistoryCursor(f.Cursor)
		if err != nil {
			return nil, "", err
		}
		args = append(args, cur.OccurredAt, cur.ID)
		conds = append(conds, fmt.Sprintf("(occurred_at, id) < ($%d, $%d)", len(args)-1, len(args)))
	}
	limit := clampHistoryLimit(f.Limit)
	out, err := h.read(ctx, q, conds, args, limit+1, 0)
	if err != nil {
		return nil, "", err
	}
	out, next := store.CutPage(out, limit, func(e *T) string { return store.EncodeHistoryCursor(h.position(e)) })
	return out, next, nil
}

var stateHistoryTable = historyTable[domain.StateHistoryEntry]{
	selectSQL: "SELECT " + stateHistoryColumns + " FROM state_history",
	where:     buildStateHistoryWhere,
	scan:      scanStateHistory,
	position:  store.StateChangePosition,
}

func (s *Store) decryptHistoryOutputs(items []domain.StateHistoryEntry) []domain.StateHistoryEntry {
	for i := range items {
		items[i].Output = s.crypto.DecryptOrPlaceholder(items[i].Output, "state_history|"+items[i].HostName+"|"+items[i].ServiceDesc+"|output")
	}
	return items
}

func (s *Store) ListStateHistory(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, error) {
	items, err := stateHistoryTable.list(ctx, s.pool, f)
	if err != nil {
		return nil, err
	}
	return s.decryptHistoryOutputs(items), nil
}

func (s *Store) ListStateHistoryKeyset(ctx context.Context, f store.HistoryFilter) ([]domain.StateHistoryEntry, string, error) {
	items, next, err := stateHistoryTable.keyset(ctx, s.pool, f)
	if err != nil {
		return nil, "", err
	}
	return s.decryptHistoryOutputs(items), next, nil
}

func (s *Store) AppendNotification(ctx context.Context, entry store.NotificationLogEntry) error {
	return appendNotificationExec(ctx, s.pool.Exec, entry, nil, 0, 0, 0)
}

func notificationInsertSQLAndArgs(entry store.NotificationLogEntry, brokSource *string, epoch, brokSeq int64, itemIdx int) (string, []any) {
	occ := entry.OccurredAt
	if occ.IsZero() {
		occ = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	values := []any{
		string(entry.ObjectType), pg(entry.HostName), pg(entry.ServiceDesc), pg(entry.NotificationType), pg(entry.State),
		pg(entry.ContactName), pg(entry.CommandName), pg(entry.Output), entry.Success, occ,
		pg(entry.Command), pg(entry.PluginOutput), pg(entry.Author), pg(entry.Comment), int(entry.StateType), entry.Attempt, entry.Global,
	}
	if brokSource != nil {
		return `
			INSERT INTO notifications (object_type, host_name, service_desc, notification_type, state, contact_name, command_name, output, success, occurred_at, command, plugin_output, author, comment, state_type, attempt, global, brok_source, scheduler_epoch, brok_seq, brok_item_idx)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21)
			ON CONFLICT (brok_source, scheduler_epoch, brok_seq, brok_item_idx) WHERE brok_source IS NOT NULL DO NOTHING
		`, append(values, pg(*brokSource), epoch, brokSeq, itemIdx)
	}
	return `
		INSERT INTO notifications (object_type, host_name, service_desc, notification_type, state, contact_name, command_name, output, success, occurred_at, command, plugin_output, author, comment, state_type, attempt, global)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
	`, values
}

func appendNotificationExec(ctx context.Context, execFn execFunc, entry store.NotificationLogEntry, brokSource *string, epoch, brokSeq int64, itemIdx int) error {
	sql, args := notificationInsertSQLAndArgs(entry, brokSource, epoch, brokSeq, itemIdx)
	_, err := execFn(ctx, sql, args...)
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
	if f.HostsOnly {
		conds = append(conds, "service_desc = ''")
	}
	if cond := visibilityCondition("host_name", "service_desc", f.AllowedHosts, f.AllowedServices, arg); cond != "" {
		conds = append(conds, cond)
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

var notificationTable = historyTable[store.NotificationLogEntry]{
	selectSQL: "SELECT id, object_type, host_name, service_desc, notification_type, state, contact_name, command_name, output, success, occurred_at, command, plugin_output, author, comment, state_type, attempt, global FROM notifications",
	where:     buildNotificationWhere,
	scan: func(row pgx.Row) (e store.NotificationLogEntry, err error) {
		var obj string
		err = row.Scan(&e.ID, &obj, &e.HostName, &e.ServiceDesc, &e.NotificationType, &e.State, &e.ContactName, &e.CommandName, &e.Output, &e.Success, &e.OccurredAt,
			&e.Command, &e.PluginOutput, &e.Author, &e.Comment, &e.StateType, &e.Attempt, &e.Global)
		e.ObjectType = domain.ObjectType(obj)
		return e, err
	},
	position: store.NotificationPosition,
}

func (s *Store) ListNotifications(ctx context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, error) {
	return notificationTable.list(ctx, s.pool, f)
}

func (s *Store) ListNotificationsKeyset(ctx context.Context, f store.HistoryFilter) ([]store.NotificationLogEntry, string, error) {
	return notificationTable.keyset(ctx, s.pool, f)
}

func (s *Store) AppendAudit(ctx context.Context, actor, action, target string, details json.RawMessage) error {
	return s.PutAuditEntry(ctx, domain.AuditEntry{
		Actor:   actor,
		Action:  action,
		Target:  target,
		Details: details,
	})
}

// PutAuditEntry implements store.AuditEntryWriter, preserving entry.OccurredAt when non-zero
// and binding AAD ("audit_log|<id>|details") when encryption is enabled.
func (s *Store) PutAuditEntry(ctx context.Context, entry domain.AuditEntry) error {
	details := entry.Details
	if len(details) == 0 {
		details = json.RawMessage(`{}`)
	}
	occ := entry.OccurredAt
	if occ.IsZero() {
		occ = time.Now().UTC()
	} else {
		occ = occ.UTC()
	}
	pg := textenc.SanitizeUTF8
	cleanDetails := json.RawMessage(stripJSONNullEscapes(pg(string(details))))

	if s.crypto.Enabled() {
		var id int64
		if err := s.pool.QueryRow(ctx, "SELECT nextval(pg_get_serial_sequence('audit_log', 'id'))").Scan(&id); err != nil {
			return mapPGError(err)
		}
		encDetails, err := s.crypto.EncryptJSONWithAAD(cleanDetails, "audit_log|"+strconv.FormatInt(id, 10)+"|details")
		if err != nil {
			return err
		}
		_, err = s.pool.Exec(ctx, `
			INSERT INTO audit_log (id, actor, action, target, details, occurred_at)
			VALUES ($1,$2,$3,$4,$5,$6)
		`, id, pg(entry.Actor), pg(entry.Action), pg(entry.Target), encDetails, occ)
		return mapPGError(err)
	}

	escDetails, err := s.crypto.EncryptJSONWithAAD(cleanDetails, "")
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO audit_log (actor, action, target, details, occurred_at)
		VALUES ($1,$2,$3,$4,$5)
	`, pg(entry.Actor), pg(entry.Action), pg(entry.Target), escDetails, occ)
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

var auditTable = historyTable[domain.AuditEntry]{
	selectSQL: "SELECT id, actor, action, target, details, occurred_at FROM audit_log",
	where:     buildAuditWhere,
	scan: func(row pgx.Row) (e domain.AuditEntry, err error) {
		err = row.Scan(&e.ID, &e.Actor, &e.Action, &e.Target, &e.Details, &e.OccurredAt)
		return e, err
	},
	position: store.AuditPosition,
}

func (s *Store) decryptAuditEntries(items []domain.AuditEntry) ([]domain.AuditEntry, error) {
	for i := range items {
		dec, err := s.crypto.DecryptJSONWithAADOrLegacy(items[i].Details, "audit_log|"+strconv.FormatInt(items[i].ID, 10)+"|details")
		if err != nil {
			return nil, fmt.Errorf("decrypt audit entry %d: %w", items[i].ID, err)
		}
		items[i].Details = dec
	}
	return items, nil
}

func (s *Store) ListAudit(ctx context.Context, f store.HistoryFilter) ([]domain.AuditEntry, error) {
	items, err := auditTable.list(ctx, s.pool, f)
	if err != nil {
		return nil, err
	}
	return s.decryptAuditEntries(items)
}

func (s *Store) ListAuditKeyset(ctx context.Context, f store.HistoryFilter) ([]domain.AuditEntry, string, error) {
	items, next, err := auditTable.keyset(ctx, s.pool, f)
	if err != nil {
		return nil, "", err
	}
	items, err = s.decryptAuditEntries(items)
	return items, next, err
}
