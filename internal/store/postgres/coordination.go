// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/textenc"
)

const canonicalSeedAdvisoryLockID int64 = 776877707783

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
		return store.Lease{}, false, mapPGError(err)
	}

	var current store.Lease
	if qErr := s.pool.QueryRow(ctx, `
		SELECT lease_key, holder, epoch, expires_at FROM ha_leases WHERE lease_key = $1
	`, key).Scan(&current.Key, &current.Holder, &current.Epoch, &current.ExpiresAt); qErr != nil {
		if errors.Is(qErr, pgx.ErrNoRows) {
			return store.Lease{}, false, nil
		}
		return store.Lease{}, false, mapPGError(qErr)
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
		return mapPGError(err)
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
		return nil, mapPGError(err)
	}
	return &lease, nil
}

// ListActiveLeases implements store.LeaseLister.
func (s *Store) ListActiveLeases(ctx context.Context) ([]store.Lease, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT lease_key, holder, epoch, expires_at
		FROM ha_leases
		WHERE expires_at > NOW()
		ORDER BY lease_key ASC
	`)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()
	var out []store.Lease
	for rows.Next() {
		var l store.Lease
		if err := rows.Scan(&l.Key, &l.Holder, &l.Epoch, &l.ExpiresAt); err != nil {
			return nil, mapPGError(err)
		}
		out = append(out, l)
	}
	return out, mapPGError(rows.Err())
}

// EnsureMinFencingEpochs implements store.FencingEpochAdvancer.
func (s *Store) EnsureMinFencingEpochs(ctx context.Context, minLeaderEpoch, minSchedulerEpoch int64) error {
	if minLeaderEpoch <= 0 && minSchedulerEpoch <= 0 {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return mapPGError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if minLeaderEpoch > 0 {
		for _, key := range []string{"arbiter:leader", "__copy_epoch_floor__"} {
			if _, err := tx.Exec(ctx, `
				INSERT INTO ha_leases (lease_key, holder, epoch, expires_at, updated_at)
				VALUES ($1, 'db-copy', $2, NOW() - INTERVAL '1 second', NOW())
				ON CONFLICT (lease_key) DO UPDATE SET
					epoch = GREATEST(ha_leases.epoch, EXCLUDED.epoch),
					updated_at = NOW()
				WHERE ha_leases.epoch < EXCLUDED.epoch
			`, key, minLeaderEpoch); err != nil {
				return mapPGError(err)
			}
		}
	}
	if minSchedulerEpoch > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO brok_cursors (scheduler_name, scheduler_epoch, last_seq, updated_at)
			VALUES ('__copy_epoch_floor__', $1, 0, NOW())
			ON CONFLICT (scheduler_name) DO UPDATE SET
				scheduler_epoch = GREATEST(brok_cursors.scheduler_epoch, EXCLUDED.scheduler_epoch),
				updated_at = NOW()
			WHERE brok_cursors.scheduler_epoch < EXCLUDED.scheduler_epoch
		`, minSchedulerEpoch); err != nil {
			return mapPGError(err)
		}
	}
	return mapPGError(tx.Commit(ctx))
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
		return nil, mapPGError(err)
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
		return mapPGError(err)
	}
	if tag.RowsAffected() == 0 {
		return store.ErrStaleEpoch
	}
	return nil
}

// --- CanonicalConfigStore ---

func canonicalContentAAD(path string) string {
	return "canonical_config_files|" + path + "|content"
}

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
		dec, err := s.crypto.DecryptWithAAD(f.Content, canonicalContentAAD(f.Path))
		if err != nil {
			return nil, fmt.Errorf("decrypt canonical config %s: %w", f.Path, err)
		}
		f.Content = dec
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) GetCanonicalConfigFile(ctx context.Context, path string) (*store.CanonicalConfigFile, error) {
	p := textenc.SanitizeUTF8(strings.TrimSpace(path))
	var f store.CanonicalConfigFile
	err := s.pool.QueryRow(ctx, `
		SELECT path, content, sha256, version, updated_by, updated_at
		FROM canonical_config_files
		WHERE path = $1
	`, p).Scan(&f.Path, &f.Content, &f.SHA256, &f.Version, &f.UpdatedBy, &f.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	dec, err := s.crypto.DecryptWithAAD(f.Content, canonicalContentAAD(f.Path))
	if err != nil {
		return nil, fmt.Errorf("decrypt canonical config %s: %w", f.Path, err)
	}
	f.Content = dec
	return &f, nil
}

func (s *Store) PutCanonicalConfigFile(ctx context.Context, file store.CanonicalConfigFile, expectedSHA256 string) (*store.CanonicalConfigFile, error) {
	return s.PutCanonicalConfigFileFenced(ctx, file, expectedSHA256, "", 0)
}

func (s *Store) PutCanonicalConfigFileFenced(ctx context.Context, file store.CanonicalConfigFile, expectedSHA256, leaseKey string, leaderEpoch int64) (*store.CanonicalConfigFile, error) {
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
	encContent, err := s.crypto.EncryptWithAAD(content, canonicalContentAAD(pg(path)))
	if err != nil {
		return nil, err
	}
	updatedAt := file.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if leaseKey != "" {
		if err := verifyLeaseForShareTx(ctx, tx, leaseKey, leaderEpoch); err != nil {
			return nil, err
		}
	}

	var out store.CanonicalConfigFile
	if expectedSHA256 != "" {
		err = tx.QueryRow(ctx, `
			UPDATE canonical_config_files
			SET content = $2,
			    sha256 = $3,
			    version = version + 1,
			    updated_by = $4,
			    updated_at = $5,
			    leader_epoch = $7
			WHERE path = $1 AND sha256 = $6 AND (leader_epoch <= $7 OR leader_epoch = 0)
			RETURNING path, content, sha256, version, updated_by, updated_at
		`, pg(path), encContent, sum, pg(file.UpdatedBy), updatedAt, expectedSHA256, leaderEpoch).Scan(
			&out.Path, &out.Content, &out.SHA256, &out.Version, &out.UpdatedBy, &out.UpdatedAt,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			var actualEpoch int64
			qErr := tx.QueryRow(ctx,
				"SELECT leader_epoch FROM canonical_config_files WHERE path = $1",
				pg(path),
			).Scan(&actualEpoch)
			if qErr != nil && !errors.Is(qErr, pgx.ErrNoRows) {
				return nil, qErr
			}
			if qErr == nil && actualEpoch > 0 && actualEpoch > leaderEpoch {
				return nil, store.ErrStaleEpoch
			}
			return nil, store.ErrConflict
		}
	} else {
		err = tx.QueryRow(ctx, `
			INSERT INTO canonical_config_files (path, content, sha256, version, updated_by, updated_at, leader_epoch)
			VALUES ($1, $2, $3, 1, $4, $5, $6)
			ON CONFLICT (path) DO UPDATE SET
				content = EXCLUDED.content,
				sha256 = EXCLUDED.sha256,
				version = canonical_config_files.version + 1,
				updated_by = EXCLUDED.updated_by,
				updated_at = EXCLUDED.updated_at,
				leader_epoch = EXCLUDED.leader_epoch
			WHERE canonical_config_files.leader_epoch <= EXCLUDED.leader_epoch OR canonical_config_files.leader_epoch = 0
			RETURNING path, content, sha256, version, updated_by, updated_at
		`, pg(path), encContent, sum, pg(file.UpdatedBy), updatedAt, leaderEpoch).Scan(
			&out.Path, &out.Content, &out.SHA256, &out.Version, &out.UpdatedBy, &out.UpdatedAt,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrStaleEpoch
		}
	}
	if err != nil {
		return nil, mapPGError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPGError(err)
	}
	out.Content = content
	return &out, nil
}

func (s *Store) DeleteCanonicalConfigFile(ctx context.Context, path string) error {
	return s.DeleteCanonicalConfigFileFenced(ctx, path, "", "", 0)
}

func (s *Store) DeleteCanonicalConfigFileFenced(ctx context.Context, path, expectedSHA256, leaseKey string, leaderEpoch int64) error {
	p := textenc.SanitizeUTF8(strings.TrimSpace(path))
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if leaseKey != "" {
		if err := verifyLeaseForShareTx(ctx, tx, leaseKey, leaderEpoch); err != nil {
			return err
		}
	}

	if expectedSHA256 != "" {
		var (
			actualSHA   string
			actualEpoch int64
		)
		err := tx.QueryRow(ctx, "SELECT sha256, leader_epoch FROM canonical_config_files WHERE path = $1 FOR UPDATE", p).Scan(&actualSHA, &actualEpoch)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}
		if actualEpoch > 0 && actualEpoch > leaderEpoch {
			return store.ErrStaleEpoch
		}
		if actualSHA != expectedSHA256 {
			return store.ErrConflict
		}
	}

	tag, err := tx.Exec(ctx,
		"DELETE FROM canonical_config_files WHERE path = $1 AND (leader_epoch <= $2 OR leader_epoch = 0)",
		p, leaderEpoch,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		if expectedSHA256 != "" {
			return store.ErrStaleEpoch
		}
		var exists bool
		if qErr := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM canonical_config_files WHERE path = $1)", p).Scan(&exists); qErr != nil {
			return qErr
		}
		if exists {
			return store.ErrStaleEpoch
		}
		return store.ErrNotFound
	}
	return mapPGError(tx.Commit(ctx))
}

// SeedCanonicalConfigFiles atomically seeds canonical_config_files only when the table is
// currently empty, returning true if seeded and false if already populated (or files is empty).
func (s *Store) SeedCanonicalConfigFiles(ctx context.Context, files []store.CanonicalConfigFile) (bool, error) {
	if len(files) == 0 {
		return false, nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", canonicalSeedAdvisoryLockID); err != nil {
		return false, err
	}

	var exists bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM canonical_config_files LIMIT 1)").Scan(&exists); err != nil {
		return false, err
	}
	if exists {
		return false, nil
	}

	sorted := make([]store.CanonicalConfigFile, len(files))
	copy(sorted, files)
	sort.SliceStable(sorted, func(i, j int) bool { return strings.TrimSpace(sorted[i].Path) < strings.TrimSpace(sorted[j].Path) })

	pg := textenc.SanitizeUTF8
	now := time.Now().UTC()
	batch := &pgx.Batch{}
	inserted := 0
	for _, f := range sorted {
		p := strings.TrimSpace(f.Path)
		if p == "" {
			return false, store.ErrValidation
		}
		content := pg(f.Content)
		sum := f.SHA256
		if sum == "" {
			h := sha256.Sum256([]byte(content))
			sum = hex.EncodeToString(h[:])
		}
		encContent, err := s.crypto.EncryptWithAAD(content, canonicalContentAAD(pg(p)))
		if err != nil {
			return false, err
		}
		ts := f.UpdatedAt
		if ts.IsZero() {
			ts = now
		}
		batch.Queue(`
			INSERT INTO canonical_config_files (path, content, sha256, version, updated_by, updated_at, leader_epoch)
			VALUES ($1, $2, $3, 1, $4, $5, 0)
			ON CONFLICT (path) DO NOTHING
		`, pg(p), encContent, sum, pg(f.UpdatedBy), ts)
		inserted++
	}
	br := tx.SendBatch(ctx, batch)
	for range inserted {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return false, err
		}
	}
	if err := br.Close(); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// ApplyCanonicalConfigBatchFenced implements store.CanonicalConfigBatchStore atomically in one transaction.
func (s *Store) ApplyCanonicalConfigBatchFenced(ctx context.Context, leaseKey string, leaseEpoch int64, puts []domain.ConfigFileEntry, deletes []string) error {
	pg := textenc.SanitizeUTF8
	now := time.Now().UTC()

	type preparedPut struct {
		path      string
		content   string
		enc       string
		sha       string
		updatedAt time.Time
	}
	cleanPuts := make([]preparedPut, len(puts))
	allPathsSet := make(map[string]struct{}, len(puts)+len(deletes))
	for i, p := range puts {
		path := pg(strings.TrimSpace(p.Path))
		if path == "" {
			return store.ErrValidation
		}
		content := pg(p.Content)
		sum := p.SHA256
		if sum == "" {
			h := sha256.Sum256([]byte(content))
			sum = hex.EncodeToString(h[:])
		}
		encContent, err := s.crypto.EncryptWithAAD(content, canonicalContentAAD(path))
		if err != nil {
			return err
		}
		ts := p.UpdatedAt
		if ts.IsZero() {
			ts = now
		}
		cleanPuts[i] = preparedPut{path: path, content: content, enc: encContent, sha: sum, updatedAt: ts}
		allPathsSet[path] = struct{}{}
	}
	cleanDeletes := make([]string, len(deletes))
	for i, d := range deletes {
		path := pg(strings.TrimSpace(d))
		if path == "" {
			return store.ErrValidation
		}
		cleanDeletes[i] = path
		allPathsSet[path] = struct{}{}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return mapPGError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if leaseKey != "" {
		if err := verifyLeaseForShareTx(ctx, tx, leaseKey, leaseEpoch); err != nil {
			return err
		}
	}

	if len(allPathsSet) > 0 {
		allPaths := make([]string, 0, len(allPathsSet))
		for p := range allPathsSet {
			allPaths = append(allPaths, p)
		}
		sort.Strings(allPaths)

		rows, err := tx.Query(ctx, `
			SELECT path, leader_epoch
			FROM canonical_config_files
			WHERE path = ANY($1::text[])
			ORDER BY path ASC
			FOR UPDATE
		`, allPaths)
		if err != nil {
			return mapPGError(err)
		}
		for rows.Next() {
			var (
				path        string
				actualEpoch int64
			)
			if err := rows.Scan(&path, &actualEpoch); err != nil {
				rows.Close()
				return mapPGError(err)
			}
			if actualEpoch > 0 && actualEpoch > leaseEpoch {
				rows.Close()
				return store.ErrStaleEpoch
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return mapPGError(err)
		}
		rows.Close()
	}

	if len(cleanDeletes) > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM canonical_config_files
			WHERE path = ANY($1::text[]) AND (leader_epoch <= $2 OR leader_epoch = 0)
		`, cleanDeletes, leaseEpoch); err != nil {
			return mapPGError(err)
		}
	}
	if len(cleanPuts) > 0 {
		batch := &pgx.Batch{}
		for _, p := range cleanPuts {
			batch.Queue(`
				INSERT INTO canonical_config_files (path, content, sha256, version, updated_by, updated_at, leader_epoch)
				VALUES ($1, $2, $3, 1, '', $4, $5)
				ON CONFLICT (path) DO UPDATE SET
					content = EXCLUDED.content,
					sha256 = EXCLUDED.sha256,
					version = canonical_config_files.version + 1,
					updated_at = EXCLUDED.updated_at,
					leader_epoch = EXCLUDED.leader_epoch
				WHERE canonical_config_files.leader_epoch <= EXCLUDED.leader_epoch OR canonical_config_files.leader_epoch = 0
			`, p.path, p.enc, p.sha, p.updatedAt, leaseEpoch)
		}
		br := tx.SendBatch(ctx, batch)
		for range cleanPuts {
			tag, execErr := br.Exec()
			if execErr != nil {
				_ = br.Close()
				return mapPGError(execErr)
			}
			if tag.RowsAffected() == 0 {
				_ = br.Close()
				return store.ErrStaleEpoch
			}
		}
		if err := br.Close(); err != nil {
			return mapPGError(err)
		}
	}
	return mapPGError(tx.Commit(ctx))
}
