// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/cepalle/shinken-go/internal/cryptobox"
)

// verifyEncryptionConfigured refuses to open a PostgreSQL database that already
// contains encrypted values when SHINKEN_DB_ENCRYPTION_KEY is missing.
func (s *Store) verifyEncryptionConfigured(ctx context.Context) error {
	if s.crypto.Enabled() {
		return nil
	}
	checks := []struct {
		table string
		col   string
	}{
		{"canonical_config_files", "content"},
		{"config_revisions", "content"},
		{"comments", "content"},
		{"acknowledgements", "comment"},
		{"downtimes", "comment"},
	}
	for _, chk := range checks {
		var found bool
		err := s.pool.QueryRow(ctx, fmt.Sprintf(
			"SELECT EXISTS (SELECT 1 FROM %s WHERE %s LIKE 'enc:v1:%%' OR %s LIKE 'enc:v2:%%' LIMIT 1)",
			chk.table, chk.col, chk.col,
		)).Scan(&found)
		if err != nil {
			// Table may not exist yet before migrations run.
			continue
		}
		if found {
			return fmt.Errorf("database table %s.%s contains encrypted values, but %s is not set", chk.table, chk.col, cryptobox.EnvEncryptionKey)
		}
	}
	return nil
}

// ReencryptAll encrypts existing plaintext rows and rotates ciphertexts under
// previous keys to the active primary key across PostgreSQL sensitive tables.
func (s *Store) ReencryptAll(ctx context.Context) (int64, error) {
	if !s.crypto.Enabled() {
		return 0, fmt.Errorf("%s is not configured", cryptobox.EnvEncryptionKey)
	}
	var updated int64

	// 1. canonical_config_files
	files, err := s.ListCanonicalConfigFiles(ctx)
	if err != nil {
		return updated, fmt.Errorf("read canonical_config_files: %w", err)
	}
	for _, f := range files {
		enc, err := s.crypto.EncryptWithAAD(f.Content, canonicalContentAAD(f.Path))
		if err != nil {
			return updated, err
		}
		if _, err := s.pool.Exec(ctx, "UPDATE canonical_config_files SET content = $2 WHERE path = $1", f.Path, enc); err != nil {
			return updated, err
		}
		updated++
	}

	// 2. config_revisions
	revs, err := s.ListConfigRevisions(ctx, "", 500)
	if err != nil {
		return updated, fmt.Errorf("read config_revisions: %w", err)
	}
	for _, r := range revs {
		encC, err := s.encryptText(r.Content)
		if err != nil {
			return updated, err
		}
		encP, err := s.encryptText(r.PreviousContent)
		if err != nil {
			return updated, err
		}
		if _, err := s.pool.Exec(ctx, "UPDATE config_revisions SET content = $2, previous_content = $3 WHERE id = $1", r.ID, encC, encP); err != nil {
			return updated, err
		}
		updated++
	}

	// 3. comments, acknowledgements, downtimes, contact_downtimes
	comments, err := s.ListComments(ctx, "", "")
	if err != nil {
		return updated, err
	}
	for _, c := range comments {
		enc, err := s.crypto.EncryptWithAAD(c.Content, "comments|"+c.ID+"|content")
		if err != nil {
			return updated, err
		}
		if _, err := s.pool.Exec(ctx, "UPDATE comments SET content = $2 WHERE id = $1", c.ID, enc); err != nil {
			return updated, err
		}
		updated++
	}

	acks, err := s.ListAcknowledgements(ctx, "", "", false)
	if err != nil {
		return updated, err
	}
	for _, a := range acks {
		enc, err := s.crypto.EncryptWithAAD(a.Comment, "acknowledgements|"+a.ID+"|comment")
		if err != nil {
			return updated, err
		}
		if _, err := s.pool.Exec(ctx, "UPDATE acknowledgements SET comment = $2 WHERE id = $1", a.ID, enc); err != nil {
			return updated, err
		}
		updated++
	}

	dts, err := s.ListDowntimes(ctx, "", "", false)
	if err != nil {
		return updated, err
	}
	for _, d := range dts {
		enc, err := s.crypto.EncryptWithAAD(d.Comment, "downtimes|"+d.ID+"|comment")
		if err != nil {
			return updated, err
		}
		if _, err := s.pool.Exec(ctx, "UPDATE downtimes SET comment = $2 WHERE id = $1", d.ID, enc); err != nil {
			return updated, err
		}
		updated++
	}

	cdts, err := s.ListContactDowntimes(ctx, "", false)
	if err != nil {
		return updated, err
	}
	for _, cd := range cdts {
		enc, err := s.crypto.EncryptWithAAD(cd.Comment, "contact_downtimes|"+cd.ID+"|comment")
		if err != nil {
			return updated, err
		}
		if _, err := s.pool.Exec(ctx, "UPDATE contact_downtimes SET comment = $2 WHERE id = $1", cd.ID, enc); err != nil {
			return updated, err
		}
		updated++
	}

	// 4. discovery_runs
	runs, err := s.ListDiscoveryRuns(ctx, 500)
	if err != nil {
		return updated, err
	}
	for _, run := range runs {
		encCfg, err := s.encryptText(run.GeneratedCfg)
		if err != nil {
			return updated, err
		}
		encRes, err := s.encryptJSON(json.RawMessage(mustJSON(run.Results, "[]")))
		if err != nil {
			return updated, err
		}
		if _, err := s.pool.Exec(ctx, "UPDATE discovery_runs SET generated_cfg = $2, results = $3 WHERE id = $1", run.ID, encCfg, encRes); err != nil {
			return updated, err
		}
		updated++
	}

	return updated, nil
}
