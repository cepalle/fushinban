// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/textenc"
)

const (
	outputTrainQueueCap       = 16
	outputDictSaveTimeout     = 10 * time.Second
	outputDictTouchInterval   = 2 * time.Minute
	outputDictRefreshInterval = 60 * time.Second
	maxDictIDCollisionRetries = 4
)

type outputTrainJob struct {
	familyKey string
	samples   [][]byte
}

type preEncodedLongOutput struct {
	mode   string
	dictID int32
	sha256 string
	blob   []byte
}

func nullableDictID(id int32) pgtype.Int4 {
	return pgtype.Int4{Int32: id, Valid: id > 0}
}

// evictMissingDicts checks which of ids no longer exist in output_dictionaries,
// evicts those IDs from s.outputCodec, and returns the missing IDs.
func (s *Store) evictMissingDicts(ctx context.Context, ids []int32) ([]int32, error) {
	seen := make(map[int32]struct{}, len(ids))
	unique := make([]int32, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return nil, nil
	}
	existing := make(map[int32]struct{}, len(unique))
	if s.pool != nil {
		rows, err := s.pool.Query(ctx, "SELECT dict_id FROM output_dictionaries WHERE dict_id = ANY($1)", unique)
		if err != nil {
			// Fallback: evict all candidate IDs so the next attempt reloads cleanly.
			if s.outputCodec != nil {
				for _, id := range unique {
					s.outputCodec.EvictDictionary(id)
				}
			}
			return unique, mapPGError(err)
		}
		for rows.Next() {
			var id int32
			if scanErr := rows.Scan(&id); scanErr != nil {
				rows.Close()
				return nil, mapPGError(scanErr)
			}
			existing[id] = struct{}{}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, mapPGError(err)
		}
		rows.Close()
	}
	var missing []int32
	for _, id := range unique {
		if _, ok := existing[id]; !ok {
			missing = append(missing, id)
			if s.outputCodec != nil {
				s.outputCodec.EvictDictionary(id)
			}
		}
	}
	return missing, nil
}

// OutputCodec exposes the Store's shared Zstd dictionary codec for long_output mutualization.
func (s *Store) OutputCodec() *outputcodec.Codec {
	if s == nil {
		return nil
	}
	return s.outputCodec
}

// SaveOutputDictionary persists a shared Zstd or raw-baseline output dictionary.
// Re-saving an identical dict_id with the same content_sha256 refreshes last_used_at;
// a hash collision on an existing dict_id returns store.ErrConflict.
func (s *Store) SaveOutputDictionary(ctx context.Context, dict outputcodec.Dictionary) error {
	if dict.ID <= 0 {
		return fmt.Errorf("%w: output dictionary id must be positive, got %d", store.ErrValidation, dict.ID)
	}
	familyKey := textenc.SanitizeUTF8(dict.FamilyKey)
	if familyKey == "" {
		return fmt.Errorf("%w: output dictionary family_key is required", store.ErrValidation)
	}
	if dict.Kind != outputcodec.DictKindZstd && dict.Kind != outputcodec.DictKindRaw {
		return fmt.Errorf("%w: unsupported output dictionary kind %q", store.ErrValidation, dict.Kind)
	}
	if len(dict.Bytes) == 0 {
		return fmt.Errorf("%w: output dictionary %d bytes are empty", store.ErrValidation, dict.ID)
	}

	if err := outputcodec.ValidateDictionary(dict); err != nil {
		return fmt.Errorf("%w: %w", store.ErrValidation, err)
	}

	contentSHA := textenc.SanitizeUTF8(dict.ContentSHA256)
	if contentSHA == "" {
		contentSHA = outputcodec.SHA256Hex(string(dict.Bytes))
	}
	createdAt := dict.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	lastUsedAt := dict.LastUsedAt
	if lastUsedAt.IsZero() {
		lastUsedAt = createdAt
	}

	tag, err := s.pool.Exec(ctx, `
		INSERT INTO output_dictionaries (
			dict_id, family_key, kind, content_sha256, dict_bytes, sample_count, created_at, last_used_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (dict_id) DO UPDATE SET
			last_used_at = NOW()
		WHERE output_dictionaries.content_sha256 = EXCLUDED.content_sha256
	`, dict.ID, familyKey, dict.Kind, contentSHA, dict.Bytes, dict.SampleCount, createdAt, lastUsedAt)
	if err != nil {
		return mapPGError(err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: output dictionary %d exists with different content_sha256", store.ErrConflict, dict.ID)
	}
	return nil
}

// GetOutputDictionary loads a single output dictionary by ID, returning store.ErrNotFound if missing.
func (s *Store) GetOutputDictionary(ctx context.Context, dictID int32) (*outputcodec.Dictionary, error) {
	var d outputcodec.Dictionary
	err := s.pool.QueryRow(ctx, `
		SELECT dict_id, family_key, kind, content_sha256, dict_bytes, sample_count, created_at, last_used_at
		FROM output_dictionaries
		WHERE dict_id = $1
	`, dictID).Scan(&d.ID, &d.FamilyKey, &d.Kind, &d.ContentSHA256, &d.Bytes, &d.SampleCount, &d.CreatedAt, &d.LastUsedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, mapPGError(err)
	}
	return &d, nil
}

func (s *Store) latestOutputDictionaryForFamily(ctx context.Context, familyKey string) (*outputcodec.Dictionary, error) {
	var d outputcodec.Dictionary
	err := s.pool.QueryRow(ctx, `
		SELECT dict_id, family_key, kind, content_sha256, dict_bytes, sample_count, created_at, last_used_at
		FROM output_dictionaries
		WHERE family_key = $1
		ORDER BY created_at DESC, dict_id DESC
		LIMIT 1
	`, familyKey).Scan(&d.ID, &d.FamilyKey, &d.Kind, &d.ContentSHA256, &d.Bytes, &d.SampleCount, &d.CreatedAt, &d.LastUsedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, mapPGError(err)
	}
	return &d, nil
}

// listRecentOutputDictionaries loads at most limit newest dictionaries ordered ascending
// by (created_at, dict_id) so Codec.LoadDictionaries activates the newest dictionary per
// family without fetching thousands of historical rows only to discard them.
func (s *Store) listRecentOutputDictionaries(ctx context.Context, limit int) ([]outputcodec.Dictionary, error) {
	if limit <= 0 {
		limit = outputcodec.DefaultMaxCachedDicts
	}
	rows, err := s.pool.Query(ctx, `
		SELECT dict_id, family_key, kind, content_sha256, dict_bytes, sample_count, created_at, last_used_at
		FROM (
			SELECT dict_id, family_key, kind, content_sha256, dict_bytes, sample_count, created_at, last_used_at
			FROM output_dictionaries
			ORDER BY created_at DESC, dict_id DESC
			LIMIT $1
		) recent
		ORDER BY created_at ASC, dict_id ASC
	`, limit)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()

	var out []outputcodec.Dictionary
	for rows.Next() {
		var d outputcodec.Dictionary
		if err := rows.Scan(&d.ID, &d.FamilyKey, &d.Kind, &d.ContentSHA256, &d.Bytes, &d.SampleCount, &d.CreatedAt, &d.LastUsedAt); err != nil {
			return nil, mapPGError(err)
		}
		out = append(out, d)
	}
	return out, mapPGError(rows.Err())
}

// ListOutputDictionaries returns all persisted output dictionaries ordered from oldest to newest
// so Codec.LoadDictionaries activates the newest dictionary per family.
func (s *Store) ListOutputDictionaries(ctx context.Context) ([]outputcodec.Dictionary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT dict_id, family_key, kind, content_sha256, dict_bytes, sample_count, created_at, last_used_at
		FROM output_dictionaries
		ORDER BY created_at ASC, dict_id ASC
	`)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()

	var out []outputcodec.Dictionary
	for rows.Next() {
		var d outputcodec.Dictionary
		if err := rows.Scan(&d.ID, &d.FamilyKey, &d.Kind, &d.ContentSHA256, &d.Bytes, &d.SampleCount, &d.CreatedAt, &d.LastUsedAt); err != nil {
			return nil, mapPGError(err)
		}
		out = append(out, d)
	}
	return out, mapPGError(rows.Err())
}

// ListOutputDictionaryMeta returns dictionary metadata (omitting dict_bytes) ordered from oldest to newest.
func (s *Store) ListOutputDictionaryMeta(ctx context.Context) ([]outputcodec.Dictionary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT dict_id, family_key, kind, content_sha256, created_at, last_used_at
		FROM output_dictionaries
		ORDER BY created_at ASC, dict_id ASC
	`)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()

	var out []outputcodec.Dictionary
	for rows.Next() {
		var d outputcodec.Dictionary
		if err := rows.Scan(&d.ID, &d.FamilyKey, &d.Kind, &d.ContentSHA256, &d.CreatedAt, &d.LastUsedAt); err != nil {
			return nil, mapPGError(err)
		}
		out = append(out, d)
	}
	return out, mapPGError(rows.Err())
}

// TouchOutputDictionary refreshes last_used_at for dictID to protect active dictionaries from pruning.
func (s *Store) TouchOutputDictionary(ctx context.Context, dictID int32) error {
	_, err := s.pool.Exec(ctx, "UPDATE output_dictionaries SET last_used_at = NOW() WHERE dict_id = $1", dictID)
	return mapPGError(err)
}

// DeleteOutputDictionary deletes an unreferenced output dictionary (returning ErrConflict if still
// referenced by host_states or service_states, or ErrNotFound if absent) and evicts it from cache.
func (s *Store) DeleteOutputDictionary(ctx context.Context, dictID int32) error {
	if dictID <= 0 {
		return fmt.Errorf("%w: output dictionary id must be positive, got %d", store.ErrValidation, dictID)
	}
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var exists int
		if err := tx.QueryRow(ctx, "SELECT 1 FROM output_dictionaries WHERE dict_id = $1 FOR UPDATE", dictID).Scan(&exists); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}
		var referenced bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM host_states WHERE long_output_dict_id = $1)
			    OR EXISTS (SELECT 1 FROM service_states WHERE long_output_dict_id = $1)
		`, dictID).Scan(&referenced); err != nil {
			return err
		}
		if referenced {
			return fmt.Errorf("%w: output dictionary %d is still referenced by live status rows", store.ErrConflict, dictID)
		}
		if _, err := tx.Exec(ctx, "DELETE FROM output_dictionaries WHERE dict_id = $1", dictID); err != nil {
			if isForeignKeyViolation(err) {
				return fmt.Errorf("%w: output dictionary %d is still referenced by live status rows", store.ErrConflict, dictID)
			}
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if s.outputCodec != nil {
		s.outputCodec.EvictDictionary(dictID)
	}
	return nil
}

// fetchMissingDictsQ batch-fetches any dictionary IDs missing from codec using q (same tx/pool)
// so scanning rows never deadlocks the connection pool or escapes RepeatableRead snapshots.
func fetchMissingDictsQ(ctx context.Context, q rowQuerier, codec *outputcodec.Codec, ids []int32) error {
	if len(ids) == 0 || codec == nil {
		return nil
	}
	seen := make(map[int32]struct{}, len(ids))
	missing := make([]int32, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if !codec.HasDict(id) {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `
		SELECT dict_id, family_key, kind, content_sha256, dict_bytes, sample_count, created_at, last_used_at
		FROM output_dictionaries
		WHERE dict_id = ANY($1)
	`, missing)
	if err != nil {
		return mapPGError(err)
	}
	var loaded []outputcodec.Dictionary
	for rows.Next() {
		var d outputcodec.Dictionary
		if err := rows.Scan(&d.ID, &d.FamilyKey, &d.Kind, &d.ContentSHA256, &d.Bytes, &d.SampleCount, &d.CreatedAt, &d.LastUsedAt); err != nil {
			rows.Close()
			return mapPGError(err)
		}
		loaded = append(loaded, d)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return mapPGError(err)
	}
	rows.Close()

	for _, d := range loaded {
		if err := codec.RegisterForDecode(d); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) maybeSampleLongOutput(familyKey, plaintext string) {
	if s == nil || s.outputCodec == nil || s.trainCh == nil {
		return
	}
	samples, shouldTrain := s.outputCodec.RecordSample(familyKey, plaintext)
	if !shouldTrain {
		return
	}
	select {
	case s.trainCh <- outputTrainJob{familyKey: familyKey, samples: samples}:
	default:
		s.outputCodec.RecordTrainDropped()
		s.outputCodec.MarkTrainingDone(familyKey, false)
	}
}

func (s *Store) runOutputDictTrainer(ctx context.Context) {
	defer s.trainWG.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-s.trainCh:
			s.trainAndPersistOutputDict(ctx, job)
		}
	}
}

func (s *Store) runOutputDictMaintenance(ctx context.Context) {
	defer s.trainWG.Done()
	touchTicker := time.NewTicker(outputDictTouchInterval)
	refreshTicker := time.NewTicker(outputDictRefreshInterval)
	defer touchTicker.Stop()
	defer refreshTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-touchTicker.C:
			s.flushTouchedOutputDicts(ctx)
		case <-refreshTicker.C:
			s.refreshNewOutputDicts(ctx)
		}
	}
}

func (s *Store) flushTouchedOutputDicts(ctx context.Context) {
	if s.outputCodec == nil || ctx.Err() != nil {
		return
	}
	ids := s.outputCodec.DrainTouchedDictIDs()
	if len(ids) == 0 {
		return
	}
	tctx, cancel := context.WithTimeout(ctx, outputDictSaveTimeout)
	defer cancel()
	if _, err := s.pool.Exec(tctx, "UPDATE output_dictionaries SET last_used_at = NOW() WHERE dict_id = ANY($1)", ids); err != nil && ctx.Err() == nil {
		slog.Warn("touch output dictionaries failed", "count", len(ids), "error", err)
	}
}

func (s *Store) refreshNewOutputDicts(ctx context.Context) {
	if s.outputCodec == nil || ctx.Err() != nil {
		return
	}
	s.dictSyncMu.Lock()
	since := s.dictSyncAt
	s.dictSyncMu.Unlock()

	rctx, cancel := context.WithTimeout(ctx, outputDictSaveTimeout)
	defer cancel()

	var (
		loaded []outputcodec.Dictionary
		err    error
	)
	if since.IsZero() {
		loaded, err = s.listRecentOutputDictionaries(rctx, outputcodec.DefaultMaxCachedDicts)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("initial output dictionary refresh failed", "error", err)
			}
			return
		}
	} else {
		var rows pgx.Rows
		rows, err = s.pool.Query(rctx, `
			SELECT dict_id, family_key, kind, content_sha256, dict_bytes, sample_count, created_at, last_used_at
			FROM output_dictionaries
			WHERE created_at >= $1
			ORDER BY created_at ASC, dict_id ASC
		`, since.Add(-1*time.Second))
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("incremental output dictionary refresh failed", "error", err)
			}
			return
		}
		for rows.Next() {
			var d outputcodec.Dictionary
			if scanErr := rows.Scan(&d.ID, &d.FamilyKey, &d.Kind, &d.ContentSHA256, &d.Bytes, &d.SampleCount, &d.CreatedAt, &d.LastUsedAt); scanErr != nil {
				rows.Close()
				return
			}
			loaded = append(loaded, d)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return
		}
		rows.Close()
	}

	if len(loaded) == 0 {
		return
	}
	maxCreated := since
	for _, d := range loaded {
		if !s.outputCodec.HasDict(d.ID) {
			if err := s.outputCodec.RegisterDictionary(d); err != nil {
				slog.Warn("failed to register refreshed output dictionary", "dict_id", d.ID, "family", d.FamilyKey, "err", err)
				continue
			}
		}
		if d.CreatedAt.After(maxCreated) {
			maxCreated = d.CreatedAt
		}
	}
	s.dictSyncMu.Lock()
	if maxCreated.After(s.dictSyncAt) {
		s.dictSyncAt = maxCreated
	}
	s.dictSyncMu.Unlock()
}

func (s *Store) trainAndPersistOutputDict(ctx context.Context, job outputTrainJob) {
	ok := false
	defer func() {
		if s.outputCodec != nil {
			s.outputCodec.MarkTrainingDone(job.familyKey, ok)
		}
	}()
	if ctx.Err() != nil {
		return
	}

	// Coordinate across HA Brokers: reuse an existing fresh dictionary created by a peer
	// if we simply haven't loaded it yet.
	checkCtx, checkCancel := context.WithTimeout(ctx, outputDictSaveTimeout)
	existing, checkErr := s.latestOutputDictionaryForFamily(checkCtx, job.familyKey)
	checkCancel()
	if checkErr == nil && existing != nil && !s.outputCodec.HasDict(existing.ID) && time.Since(existing.CreatedAt) < outputcodec.DefaultDictMaxAge {
		if err := s.outputCodec.RegisterDictionary(*existing); err == nil {
			ok = true
			return
		}
	}

	for salt := range maxDictIDCollisionRetries {
		if ctx.Err() != nil {
			return
		}
		dict, err := outputcodec.TrainPreRedactedDictionaryWithSalt(job.familyKey, job.samples, salt)
		if err != nil {
			if !errors.Is(err, outputcodec.ErrDictNoImprovement) && !errors.Is(err, outputcodec.ErrInsufficientSamples) {
				slog.Warn("output dictionary training failed", "family_key", job.familyKey, "error", err)
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		saveCtx, cancel := context.WithTimeout(ctx, outputDictSaveTimeout)
		err = s.SaveOutputDictionary(saveCtx, dict)
		cancel()
		if errors.Is(err, store.ErrConflict) {
			continue
		}
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("persist output dictionary failed", "family_key", job.familyKey, "dict_id", dict.ID, "error", err)
			}
			return
		}
		if err := s.outputCodec.RegisterDictionary(dict); err != nil {
			if ctx.Err() == nil {
				slog.Warn("register output dictionary failed", "family_key", job.familyKey, "dict_id", dict.ID, "error", err)
			}
			return
		}
		s.dictSyncMu.Lock()
		if dict.CreatedAt.After(s.dictSyncAt) {
			s.dictSyncAt = dict.CreatedAt
		}
		s.dictSyncMu.Unlock()
		ok = true
		return
	}
	slog.Warn("output dictionary id collision exhausted retries", "family_key", job.familyKey)
}

func nonNilBytes(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}

// encodeLongOutputForWrite validates and pre-encodes long_output OUTSIDE database transactions.
func (s *Store) encodeLongOutputForWrite(ctx context.Context, familyKey, longOut string, pre *preEncodedLongOutput) (plainText string, dictID int32, blob []byte, shaHex string, isUnchanged bool, err error) {
	if pre != nil {
		preSHA := textenc.SanitizeUTF8(pre.sha256)
		switch pre.mode {
		case "":
			// Fall through to plaintext handling.
		case domain.BrokLongOutputUnchanged:
			if preSHA == "" {
				return "", 0, []byte{}, "", false, fmt.Errorf("%w: unchanged long_output missing sha256", store.ErrValidation)
			}
			return "", 0, []byte{}, preSHA, true, nil
		case domain.BrokLongOutputZstd:
			if len(pre.blob) == 0 {
				return "", 0, []byte{}, "", false, fmt.Errorf("%w: zstd long_output missing blob", store.ErrValidation)
			}
			if pre.dictID < 0 {
				return "", 0, []byte{}, "", false, fmt.Errorf("%w: negative long_output dict_id %d", store.ErrValidation, pre.dictID)
			}
			if ferr := outputcodec.ValidateZstdFrame(pre.blob, pre.dictID); ferr != nil {
				return "", 0, []byte{}, "", false, fmt.Errorf("%w: %w", store.ErrValidation, ferr)
			}
			if pre.dictID > 0 {
				var dictFamily string
				var cached bool
				if s != nil && s.outputCodec != nil {
					dictFamily, cached = s.outputCodec.GetCachedDictFamily(pre.dictID)
				}
				if !cached {
					d, derr := s.GetOutputDictionary(ctx, pre.dictID)
					if derr != nil {
						if errors.Is(derr, store.ErrNotFound) {
							return "", 0, []byte{}, "", false, fmt.Errorf("%w: dictionary %d missing", store.ErrLongOutputDesync, pre.dictID)
						}
						return "", 0, []byte{}, "", false, derr
					}
					dictFamily = d.FamilyKey
					if s != nil && s.outputCodec != nil {
						if rerr := s.outputCodec.RegisterForDecode(*d); rerr != nil {
							slog.Warn("failed to cache output dictionary for decode", "dict_id", pre.dictID, "err", rerr)
						}
					}
				}
				if dictFamily != familyKey {
					return "", 0, []byte{}, "", false, fmt.Errorf("%w: dictionary %d belongs to family %q, expected %q", store.ErrValidation, pre.dictID, dictFamily, familyKey)
				}
				if preSHA == "" && s != nil && s.outputCodec != nil {
					decoded, derr := s.outputCodec.Decode(ctx, pre.dictID, pre.blob)
					if derr != nil {
						return "", 0, []byte{}, "", false, fmt.Errorf("%w: decode dict zstd long_output: %w", store.ErrValidation, derr)
					}
					preSHA = outputcodec.SHA256Hex(decoded)
				}
				return "", pre.dictID, nonNilBytes(pre.blob), preSHA, false, nil
			}
			// Standalone Zstd (dictID == 0): only decode when needed for SHA, sampling, or re-encoding.
			if s != nil && s.outputCodec != nil {
				activeID := s.outputCodec.ActiveDictID(familyKey)
				needDecode := preSHA == "" || s.outputCodec.NeedsSample(familyKey) || activeID > 0
				if needDecode {
					decoded, derr := s.outputCodec.Decode(ctx, 0, pre.blob)
					if derr != nil {
						return "", 0, []byte{}, "", false, fmt.Errorf("%w: decode standalone zstd long_output: %w", store.ErrValidation, derr)
					}
					if preSHA == "" {
						preSHA = outputcodec.SHA256Hex(decoded)
					}
					s.maybeSampleLongOutput(familyKey, decoded)
					if activeID > 0 {
						if reDictID, reBlob, ok := s.outputCodec.Encode(familyKey, decoded); ok && reDictID > 0 {
							return "", reDictID, nonNilBytes(reBlob), preSHA, false, nil
						}
					}
				}
			}
			return "", 0, nonNilBytes(pre.blob), preSHA, false, nil
		default:
			return "", 0, []byte{}, "", false, fmt.Errorf("%w: unsupported long_output_mode %q", store.ErrValidation, pre.mode)
		}
	}

	if longOut == "" {
		return "", 0, []byte{}, "", false, nil
	}
	shaHex = outputcodec.SHA256Hex(longOut)
	if s != nil && s.outputCodec != nil && len(longOut) >= outputcodec.MinCompressBytes {
		s.maybeSampleLongOutput(familyKey, longOut)
		if encodedDictID, encodedBlob, ok := s.outputCodec.Encode(familyKey, longOut); ok {
			return "", encodedDictID, nonNilBytes(encodedBlob), shaHex, false, nil
		}
	}
	return textenc.SanitizeUTF8(longOut), 0, []byte{}, shaHex, false, nil
}
