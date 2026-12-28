// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

// --- LeaseStore ---

// AcquireOrRenewLease atomically acquires an unheld/expired lease (incrementing the
// monotonic fencing epoch) or renews an active lease already held by holder (keeping
// the current epoch). Uses PostgreSQL NOW() to avoid cross-node clock skew.
func (s *Store) AcquireOrRenewLease(ctx context.Context, key, holder string, ttl time.Duration) (store.Lease, bool, error) {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(holder) == "" || ttl <= 0 {
		return store.Lease{}, false, store.ErrValidation
	}
	ttlSec := ttl.Seconds()

	var lease store.Lease
	err := s.pool.QueryRow(ctx, `
		INSERT INTO ha_leases (lease_key, holder, epoch, expires_at, updated_at)
		VALUES ($1, $2, 1, NOW() + make_interval(secs => $3), NOW())
		ON CONFLICT (lease_key) DO UPDATE SET
			holder = EXCLUDED.holder,
			epoch = CASE
				WHEN ha_leases.holder = EXCLUDED.holder AND ha_leases.expires_at > NOW() THEN ha_leases.epoch
				ELSE ha_leases.epoch + 1
			END,
			expires_at = EXCLUDED.expires_at,
			updated_at = NOW()
		WHERE ha_leases.holder = EXCLUDED.holder OR ha_leases.expires_at <= NOW()
		RETURNING lease_key, holder, epoch, expires_at
	`, key, holder, ttlSec).Scan(&lease.Key, &lease.Holder, &lease.Epoch, &lease.ExpiresAt)
	if err == nil {
		return lease, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return store.Lease{}, false, err
	}

	// Lease is actively held by a different holder; return current holder details.
	var current store.Lease
	if qErr := s.pool.QueryRow(ctx, `
		SELECT lease_key, holder, epoch, expires_at FROM ha_leases WHERE lease_key = $1
	`, key).Scan(&current.Key, &current.Holder, &current.Epoch, &current.ExpiresAt); qErr != nil {
		if errors.Is(qErr, pgx.ErrNoRows) {
			return store.Lease{}, false, nil
		}
		return store.Lease{}, false, qErr
	}
	return current, false, nil
}

// ReleaseLease voluntarily releases an active lease held by holder by expiring it
// immediately while preserving the row's monotonic epoch counter for the next holder.
func (s *Store) ReleaseLease(ctx context.Context, key, holder string) error {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(holder) == "" {
		return store.ErrValidation
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE ha_leases
		SET expires_at = NOW() - INTERVAL '1 second', updated_at = NOW()
		WHERE lease_key = $1 AND holder = $2 AND expires_at > NOW()
	`, key, holder)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrLeaseNotHeld
	}
	return nil
}

// GetLease returns the currently active (unexpired) lease for key, or store.ErrNotFound.
func (s *Store) GetLease(ctx context.Context, key string) (*store.Lease, error) {
	var lease store.Lease
	err := s.pool.QueryRow(ctx, `
		SELECT lease_key, holder, epoch, expires_at
		FROM ha_leases
		WHERE lease_key = $1 AND expires_at > NOW()
	`, key).Scan(&lease.Key, &lease.Holder, &lease.Epoch, &lease.ExpiresAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &lease, nil
}

// --- BrokCursorStore ---

func (s *Store) GetBrokCursor(ctx context.Context, schedulerName string) (*store.BrokCursor, error) {
	var cur store.BrokCursor
	err := s.pool.QueryRow(ctx, `
		SELECT scheduler_name, scheduler_epoch, last_seq, updated_at
		FROM brok_cursors
		WHERE scheduler_name = $1
	`, schedulerName).Scan(&cur.SchedulerName, &cur.SchedulerEpoch, &cur.LastSeq, &cur.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &cur, nil
}

func (s *Store) SaveBrokCursor(ctx context.Context, cursor store.BrokCursor) error {
	if strings.TrimSpace(cursor.SchedulerName) == "" {
		return store.ErrValidation
	}
	updated := cursor.UpdatedAt
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO brok_cursors (scheduler_name, scheduler_epoch, last_seq, updated_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (scheduler_name) DO UPDATE SET
			scheduler_epoch = EXCLUDED.scheduler_epoch,
			last_seq = CASE
				WHEN EXCLUDED.scheduler_epoch > brok_cursors.scheduler_epoch THEN EXCLUDED.last_seq
				ELSE GREATEST(brok_cursors.last_seq, EXCLUDED.last_seq)
			END,
			updated_at = EXCLUDED.updated_at
		WHERE EXCLUDED.scheduler_epoch >= brok_cursors.scheduler_epoch
	`, cursor.SchedulerName, cursor.SchedulerEpoch, cursor.LastSeq, updated)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrStaleEpoch
	}
	return nil
}

// --- CanonicalConfigStore ---

func (s *Store) ListCanonicalConfigFiles(ctx context.Context) ([]store.CanonicalConfigFile, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT path, content, sha256, version, updated_by, updated_at
		FROM canonical_config_files
		ORDER BY path ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.CanonicalConfigFile
	for rows.Next() {
		var f store.CanonicalConfigFile
		if err := rows.Scan(&f.Path, &f.Content, &f.SHA256, &f.Version, &f.UpdatedBy, &f.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) GetCanonicalConfigFile(ctx context.Context, path string) (*store.CanonicalConfigFile, error) {
	var f store.CanonicalConfigFile
	err := s.pool.QueryRow(ctx, `
		SELECT path, content, sha256, version, updated_by, updated_at
		FROM canonical_config_files
		WHERE path = $1
	`, path).Scan(&f.Path, &f.Content, &f.SHA256, &f.Version, &f.UpdatedBy, &f.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &f, nil
}

func (s *Store) PutCanonicalConfigFile(ctx context.Context, file store.CanonicalConfigFile, expectedSHA256 string) (*store.CanonicalConfigFile, error) {
	path := strings.TrimSpace(file.Path)
	if path == "" {
		return nil, store.ErrValidation
	}
	pg := textenc.SanitizeUTF8
	content := pg(file.Content)
	sum := file.SHA256
	if sum == "" {
		h := sha256.Sum256([]byte(content))
		sum = hex.EncodeToString(h[:])
	}
	updatedAt := file.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}

	var out store.CanonicalConfigFile
	var err error
	if expectedSHA256 != "" {
		err = s.pool.QueryRow(ctx, `
			UPDATE canonical_config_files
			SET content = $2,
			    sha256 = $3,
			    version = version + 1,
			    updated_by = $4,
			    updated_at = $5
			WHERE path = $1 AND sha256 = $6
			RETURNING path, content, sha256, version, updated_by, updated_at
		`, pg(path), content, sum, pg(file.UpdatedBy), updatedAt, expectedSHA256).Scan(
			&out.Path, &out.Content, &out.SHA256, &out.Version, &out.UpdatedBy, &out.UpdatedAt,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrConflict
		}
	} else {
		err = s.pool.QueryRow(ctx, `
			INSERT INTO canonical_config_files (path, content, sha256, version, updated_by, updated_at)
			VALUES ($1, $2, $3, 1, $4, $5)
			ON CONFLICT (path) DO UPDATE SET
				content = EXCLUDED.content,
				sha256 = EXCLUDED.sha256,
				version = canonical_config_files.version + 1,
				updated_by = EXCLUDED.updated_by,
				updated_at = EXCLUDED.updated_at
			RETURNING path, content, sha256, version, updated_by, updated_at
		`, pg(path), content, sum, pg(file.UpdatedBy), updatedAt).Scan(
			&out.Path, &out.Content, &out.SHA256, &out.Version, &out.UpdatedBy, &out.UpdatedAt,
		)
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) DeleteCanonicalConfigFile(ctx context.Context, path string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM canonical_config_files WHERE path = $1", path)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}

// --- NotificationOutboxStore ---

func (s *Store) EnqueueOutbox(ctx context.Context, entry store.OutboxEntry) error {
	if strings.TrimSpace(entry.ID) == "" || strings.TrimSpace(entry.IdempotencyKey) == "" || strings.TrimSpace(entry.SchedulerName) == "" {
		return store.ErrValidation
	}
	now := time.Now().UTC()
	maxAttempts := entry.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	nextAttempt := entry.NextAttemptAt
	if nextAttempt.IsZero() {
		nextAttempt = now
	}
	createdAt := entry.CreatedAt
	if createdAt.IsZero() {
		createdAt = now
	}
	updatedAt := entry.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = now
	}
	status := entry.Status
	if status == "" {
		status = "pending"
	}
	reqRaw, err := json.Marshal(entry.Request)
	if err != nil {
		return err
	}
	pg := textenc.SanitizeUTF8
	cleanReq := strings.ReplaceAll(pg(string(reqRaw)), `\u0000`, "")
	_, err = s.pool.Exec(ctx, `
		INSERT INTO notification_outbox (
			id, idempotency_key, scheduler_name, request_json,
			attempts, max_attempts, next_attempt_at, status, last_error, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT DO NOTHING
	`, pg(entry.ID), pg(entry.IdempotencyKey), pg(entry.SchedulerName), json.RawMessage(cleanReq),
		entry.Attempts, maxAttempts, nextAttempt, status, pg(entry.LastError), createdAt, updatedAt)
	return err
}

func (s *Store) MarkOutboxDelivered(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE notification_outbox
		SET status = 'delivered', updated_at = NOW()
		WHERE id = $1
	`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) MarkOutboxRetry(ctx context.Context, id, lastErr string, nextAttempt time.Time, deadLetter bool) error {
	if nextAttempt.IsZero() {
		nextAttempt = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	tag, err := s.pool.Exec(ctx, `
		UPDATE notification_outbox
		SET attempts = attempts + 1,
		    last_error = $2,
		    next_attempt_at = $3,
		    status = CASE WHEN $4 OR attempts + 1 >= max_attempts THEN 'dead_letter' ELSE 'pending' END,
		    updated_at = NOW()
		WHERE id = $1
	`, id, pg(lastErr), nextAttempt, deadLetter)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) LoadPendingOutbox(ctx context.Context, schedulerName string, limit int) ([]store.OutboxEntry, error) {
	limit = clampHistoryLimit(limit)
	var (
		rows pgx.Rows
		err  error
	)
	if schedulerName != "" {
		rows, err = s.pool.Query(ctx, `
			SELECT id, idempotency_key, scheduler_name, request_json, attempts, max_attempts, next_attempt_at, status, last_error, created_at, updated_at
			FROM notification_outbox
			WHERE status = 'pending' AND scheduler_name = $1 AND next_attempt_at <= NOW()
			ORDER BY next_attempt_at ASC, created_at ASC
			LIMIT $2
		`, schedulerName, limit)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT id, idempotency_key, scheduler_name, request_json, attempts, max_attempts, next_attempt_at, status, last_error, created_at, updated_at
			FROM notification_outbox
			WHERE status = 'pending' AND next_attempt_at <= NOW()
			ORDER BY next_attempt_at ASC, created_at ASC
			LIMIT $1
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []store.OutboxEntry
	for rows.Next() {
		var (
			e      store.OutboxEntry
			reqRaw []byte
		)
		if err := rows.Scan(
			&e.ID, &e.IdempotencyKey, &e.SchedulerName, &reqRaw,
			&e.Attempts, &e.MaxAttempts, &e.NextAttemptAt, &e.Status, &e.LastError,
			&e.CreatedAt, &e.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(reqRaw, &e.Request); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
