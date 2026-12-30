// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

const outboxColumns = `id, idempotency_key, scheduler_name, request_json, attempts, max_attempts,
	next_attempt_at, status, last_error, created_at, updated_at, object_state`

// outboxObjectState is the JSON stored in notification_outbox.object_state.
type outboxObjectState struct {
	Host    *domain.HostStatus    `json:"host,omitempty"`
	Service *domain.ServiceStatus `json:"service,omitempty"`
}

func cleanJSON(v any) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(stripJSONNullEscapes(textenc.SanitizeUTF8(string(raw)))), nil
}

func sortedUnique(in []string) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = textenc.SanitizeUTF8(v)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (s *Store) TakeOverAlerts(ctx context.Context, owner domain.AlertOwner, known map[string]int64) (domain.AlertTakeover, error) {
	if strings.TrimSpace(owner.ID) == "" {
		return domain.AlertTakeover{}, store.ErrValidation
	}
	if len(known) == 0 {
		return domain.AlertTakeover{}, nil
	}
	// Hosts are locked in name order, like in lockHostTermsTx, so the two never deadlock.
	names := sortedUnique(slices.Collect(maps.Keys(known)))
	out := domain.AlertTakeover{Terms: make(map[string]int64, len(names))}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			INSERT INTO alert_owners (host_name, owner_id, leader_epoch, scheduler_epoch, updated_at)
			SELECT h.name, $2, $3, $4, NOW()
			FROM unnest($1::text[]) WITH ORDINALITY AS h(name, ord)
			ORDER BY h.ord
			ON CONFLICT (host_name) DO UPDATE SET
				owner_id = EXCLUDED.owner_id,
				leader_epoch = EXCLUDED.leader_epoch,
				scheduler_epoch = EXCLUDED.scheduler_epoch,
				term = alert_owners.term + CASE WHEN alert_owners.owner_id = EXCLUDED.owner_id THEN 0 ELSE 1 END,
				updated_at = NOW()
			WHERE (alert_owners.leader_epoch, alert_owners.scheduler_epoch)
			      < (EXCLUDED.leader_epoch, EXCLUDED.scheduler_epoch)
			   OR (alert_owners.owner_id = EXCLUDED.owner_id
			       AND (alert_owners.leader_epoch, alert_owners.scheduler_epoch)
			           = (EXCLUDED.leader_epoch, EXCLUDED.scheduler_epoch))
			RETURNING host_name, term
		`, names, owner.ID, owner.LeaderEpoch, owner.SchedulerEpoch)
		if err != nil {
			return err
		}
		var (
			name string
			term int64
		)
		if _, err := pgx.ForEachRow(rows, []any{&name, &term}, func() error {
			out.Terms[name] = term
			return nil
		}); err != nil {
			return err
		}
		if len(out.Terms) != len(names) {
			return store.ErrStaleEpoch
		}
		var changed []string
		for h, term := range known {
			if out.Terms[textenc.SanitizeUTF8(h)] != term {
				changed = append(changed, h)
			}
		}
		// Whoever held these hosts can no longer write about them, and what it was writing when
		// the locks were taken is visible to the statements below.
		if out.Pending, err = queryOutbox(ctx, tx, pendingOutboxSQL, changed, store.MaxTakeoverPending); err != nil {
			return err
		}
		out.Latest, err = queryLatestAlertState(ctx, tx, changed)
		return err
	})
	if err != nil {
		return domain.AlertTakeover{}, mapPGError(err)
	}
	return out, nil
}

func queryLatestAlertState(ctx context.Context, q outboxQuerier, hostNames []string) ([]store.OutboxEntry, error) {
	if len(hostNames) == 0 {
		return nil, nil
	}
	cleanHosts := sortedUnique(hostNames)
	var out []store.OutboxEntry
	for start := 0; start < len(cleanHosts); start += retentionHostChunkSize {
		end := min(start+retentionHostChunkSize, len(cleanHosts))
		rows, err := q.Query(ctx, `
			SELECT host_name, service_desc, state_json, updated_at
			FROM alert_latest_object_state
			WHERE host_name = ANY($1)
			ORDER BY host_name ASC, service_desc ASC
		`, cleanHosts[start:end])
		if err != nil {
			return nil, err
		}
		chunk, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.OutboxEntry, error) {
			var (
				hostName  string
				svcDesc   string
				rawState  []byte
				updatedAt time.Time
			)
			if err := row.Scan(&hostName, &svcDesc, &rawState, &updatedAt); err != nil {
				return store.OutboxEntry{}, err
			}
			var st outboxObjectState
			if err := json.Unmarshal(rawState, &st); err != nil {
				return store.OutboxEntry{}, err
			}
			objType := domain.ObjectHost
			if svcDesc != "" {
				objType = domain.ObjectService
			}
			return store.OutboxEntry{
				Request: domain.NotificationRequest{
					ObjectType:  objType,
					HostName:    hostName,
					ServiceDesc: svcDesc,
				},
				HostStatus:    st.Host,
				ServiceStatus: st.Service,
				UpdatedAt:     updatedAt,
			}, nil
		})
		if err != nil {
			return nil, err
		}
		out = append(out, chunk...)
	}
	return out, nil
}

// hostTerms returns the hosts of entries that must be owned, with the term expected for each.
func hostTerms(entries []store.OutboxEntry) map[string]int64 {
	terms := make(map[string]int64)
	for _, e := range entries {
		if e.HostTerm != 0 {
			terms[textenc.SanitizeUTF8(e.Request.HostName)] = 0
		}
	}
	return terms
}

// lockHostTermsTx returns the current terms of the hosts of entries that ownerID owns, and
// keeps ownership from changing until the transaction ends. A successor therefore reads the
// register either before or after the whole operation, never in the middle.
func lockHostTermsTx(ctx context.Context, tx pgx.Tx, ownerID string, entries []store.OutboxEntry) (map[string]int64, error) {
	terms := hostTerms(entries)
	if len(terms) == 0 {
		return terms, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT host_name, term FROM alert_owners
		WHERE host_name = ANY($1) AND owner_id = $2
		ORDER BY host_name
		FOR SHARE
	`, slices.Sorted(maps.Keys(terms)), ownerID)
	if err != nil {
		return nil, err
	}
	var (
		name string
		term int64
	)
	_, err = pgx.ForEachRow(rows, []any{&name, &term}, func() error {
		terms[name] = term
		return nil
	})
	return terms, err
}

func mayRecord(terms map[string]int64, e *store.OutboxEntry) bool {
	return e.HostTerm == 0 || terms[textenc.SanitizeUTF8(e.Request.HostName)] == e.HostTerm
}

func queueOutboxInsert(batch *pgx.Batch, e store.OutboxEntry) error {
	req, err := cleanJSON(e.Request)
	if err != nil {
		return err
	}
	var state any
	if e.HostStatus != nil || e.ServiceStatus != nil {
		if state, err = cleanJSON(outboxObjectState{Host: e.HostStatus, Service: e.ServiceStatus}); err != nil {
			return err
		}
	}
	pg := textenc.SanitizeUTF8
	batch.Queue(`
		WITH ins AS (
			INSERT INTO notification_outbox (
				id, idempotency_key, scheduler_name, request_json, attempts, max_attempts,
				next_attempt_at, status, last_error, created_at, updated_at, object_state
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
			ON CONFLICT DO NOTHING
			RETURNING request_json, object_state, created_at
		)
		INSERT INTO alert_latest_object_state (host_name, service_desc, state_json, updated_at)
		SELECT
			ins.request_json->>'host_name',
			COALESCE(ins.request_json->>'service_desc', ''),
			ins.object_state,
			ins.created_at
		FROM ins
		WHERE ins.object_state IS NOT NULL
		  AND (ins.request_json->>'host_name') IS NOT NULL
		ON CONFLICT (host_name, service_desc) DO UPDATE SET
			state_json = EXCLUDED.state_json,
			updated_at = EXCLUDED.updated_at
		WHERE EXCLUDED.updated_at >= alert_latest_object_state.updated_at
	`, pg(e.ID), pg(e.IdempotencyKey), pg(e.SchedulerName), req, e.Attempts, e.MaxAttempts,
		e.NextAttemptAt, e.Status, pg(e.LastError), e.CreatedAt, e.UpdatedAt, state)
	return nil
}

func (s *Store) EnqueueOutbox(ctx context.Context, ownerID string, entry store.OutboxEntry) error {
	if err := store.NormalizeOutboxEntry(&entry, time.Now().UTC()); err != nil {
		return err
	}
	batch := &pgx.Batch{}
	if err := queueOutboxInsert(batch, entry); err != nil {
		return err
	}
	return mapPGError(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		terms, err := lockHostTermsTx(ctx, tx, ownerID, []store.OutboxEntry{entry})
		if err != nil {
			return err
		}
		if !mayRecord(terms, &entry) {
			return store.ErrNotOwner
		}
		return tx.SendBatch(ctx, batch).Close()
	}))
}

func (s *Store) ClaimOutboxDispatch(ctx context.Context, ownerID string, entries []store.OutboxEntry) (domain.OutboxClaims, error) {
	if len(entries) == 0 {
		return domain.OutboxClaims{}, nil
	}
	now := time.Now().UTC()
	var claims domain.OutboxClaims
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		terms, err := lockHostTermsTx(ctx, tx, ownerID, entries)
		if err != nil {
			return err
		}
		batch := &pgx.Batch{}
		ids := make([]string, 0, len(entries))
		attempts := make([]int32, 0, len(entries))
		for _, e := range entries {
			attempt := e.Attempts
			e.Attempts = attempt - 1
			e.Status = domain.OutboxPending
			if err := store.NormalizeOutboxEntry(&e, now); err != nil || attempt < 1 {
				return store.ErrValidation
			}
			if !mayRecord(terms, &e) {
				claims.NotOwned = append(claims.NotOwned, e.ID)
				continue
			}
			if err := queueOutboxInsert(batch, e); err != nil {
				return err
			}
			ids = append(ids, textenc.SanitizeUTF8(e.ID))
			attempts = append(attempts, int32(attempt))
		}
		if len(ids) == 0 {
			return nil
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
		// A row this owner already dispatched may move to a later attempt: the previous one was
		// reported as not sent and its MarkOutboxRetry simply has not reached the database yet.
		rows, err := tx.Query(ctx, `
			UPDATE notification_outbox o
			SET status = 'dispatched', dispatched_by = $3, dispatched_at = NOW(),
			    attempts = c.attempt, updated_at = NOW()
			FROM (SELECT unnest($1::text[]) AS id, unnest($2::int[]) AS attempt) c
			WHERE o.id = c.id AND o.attempts < c.attempt
			  AND (o.status = 'pending' OR (o.status = 'dispatched' AND o.dispatched_by = $3))
			RETURNING o.id
		`, ids, attempts, ownerID)
		if err != nil {
			return err
		}
		claims.Granted, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return domain.OutboxClaims{}, mapPGError(err)
	}
	return claims, nil
}

func (s *Store) MarkOutboxDelivered(ctx context.Context, id string) error {
	return s.updateOutbox(ctx, `
		UPDATE notification_outbox SET status = 'delivered', updated_at = NOW() WHERE id = $1
	`, id)
}

func (s *Store) MarkOutboxRetry(ctx context.Context, id string, attempt int, lastErr string, nextAttempt time.Time, deadLetter bool) error {
	if nextAttempt.IsZero() {
		nextAttempt = time.Now().UTC()
	}
	return s.updateOutbox(ctx, `
		UPDATE notification_outbox
		SET status = CASE WHEN $5::boolean THEN 'dead_letter' ELSE 'pending' END,
		    last_error = $3, next_attempt_at = $4, updated_at = NOW()
		WHERE id = $1 AND status = 'dispatched' AND attempts = $2
	`, id, attempt, textenc.SanitizeUTF8(lastErr), nextAttempt, deadLetter)
}

func (s *Store) MarkOutboxUnconfirmed(ctx context.Context, id, reason string) error {
	return s.updateOutbox(ctx, `
		UPDATE notification_outbox SET status = 'unconfirmed', last_error = $2, updated_at = NOW()
		WHERE id = $1 AND status = 'dispatched'
	`, id, textenc.SanitizeUTF8(reason))
}

func (s *Store) updateOutbox(ctx context.Context, sql string, args ...any) error {
	tag, err := s.pool.Exec(ctx, sql, args...)
	if err != nil {
		return mapPGError(err)
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}

const pendingOutboxSQL = `
	SELECT ` + outboxColumns + ` FROM notification_outbox
	WHERE status = 'pending' AND (request_json->>'host_name') = ANY($1)
	ORDER BY created_at, record_seq
	LIMIT $2
`

func (s *Store) LoadPendingOutboxForHosts(ctx context.Context, hostNames []string, limit int) ([]store.OutboxEntry, error) {
	return queryOutbox(ctx, s.pool, pendingOutboxSQL, hostNames, clampOutboxLimit(limit))
}

func (s *Store) ExpireForeignDispatches(ctx context.Context, ownerID string, hostNames []string, olderThan time.Duration) ([]store.OutboxEntry, error) {
	return queryOutbox(ctx, s.pool, `
		UPDATE notification_outbox
		SET status = 'unconfirmed', last_error = $4, updated_at = NOW()
		WHERE status = 'dispatched' AND dispatched_by <> $2
		  AND (request_json->>'host_name') = ANY($1)
		  AND dispatched_at <= NOW() - $3::interval
		RETURNING `+outboxColumns+`
	`, hostNames, ownerID, olderThan, store.OutboxOwnerLostReason)
}

type outboxQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// queryOutbox runs sql, whose first argument is hostNames and whose columns are outboxColumns.
func queryOutbox(ctx context.Context, q outboxQuerier, sql string, hostNames []string, args ...any) ([]store.OutboxEntry, error) {
	if len(hostNames) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, sql, append([]any{sortedUnique(hostNames)}, args...)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.OutboxEntry, error) {
		var (
			e        store.OutboxEntry
			req      []byte
			rawState []byte
		)
		if err := row.Scan(&e.ID, &e.IdempotencyKey, &e.SchedulerName, &req, &e.Attempts, &e.MaxAttempts,
			&e.NextAttemptAt, &e.Status, &e.LastError, &e.CreatedAt, &e.UpdatedAt, &rawState); err != nil {
			return e, err
		}
		if err := json.Unmarshal(req, &e.Request); err != nil {
			return e, err
		}
		if len(rawState) > 0 {
			var st outboxObjectState
			if err := json.Unmarshal(rawState, &st); err != nil {
				return e, err
			}
			e.HostStatus, e.ServiceStatus = st.Host, st.Service
		}
		return e, nil
	})
}

func (s *Store) MaxFencingEpochs(ctx context.Context) (leaderEpoch, schedulerEpoch int64, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT GREATEST(
		           COALESCE((SELECT MAX(leader_epoch) FROM alert_owners), 0),
		           COALESCE((SELECT MAX(epoch) FROM ha_leases), 0),
		           COALESCE((SELECT MAX(leader_epoch) FROM canonical_config_files), 0)),
		       GREATEST(
		           COALESCE((SELECT MAX(scheduler_epoch) FROM alert_owners), 0),
		           COALESCE((SELECT MAX(scheduler_epoch) FROM brok_cursors), 0))
	`).Scan(&leaderEpoch, &schedulerEpoch)
	return leaderEpoch, schedulerEpoch, mapPGError(err)
}
