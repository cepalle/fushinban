// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/textenc"
)

const userSelectCols = `
	id, username, password_hash, role, display_name, COALESCE(contact_name, ''),
	COALESCE(can_manage_config, FALSE),
	auth_source, COALESCE(oidc_issuer, ''), COALESCE(oidc_subject, ''),
	token_version, created_at, updated_at
`

func scanUser(row pgx.Row) (store.User, error) {
	var u store.User
	err := row.Scan(
		&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.DisplayName, &u.ContactName,
		&u.CanManageConfig,
		&u.AuthSource, &u.OIDCIssuer, &u.OIDCSubject,
		&u.TokenVersion, &u.CreatedAt, &u.UpdatedAt,
	)
	return u, err
}

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, "SELECT COUNT(*) FROM users").Scan(&n)
	return n, mapPGError(err)
}

func (s *Store) CreateUser(ctx context.Context, u store.User) (*store.User, error) {
	if !store.ValidateUserRole(u.Role) {
		return nil, store.ErrValidation
	}
	authSrc := u.AuthSource
	if authSrc == "" {
		authSrc = "local"
	}
	if authSrc != "local" && authSrc != "oidc" {
		return nil, store.ErrValidation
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
		INSERT INTO users (username, password_hash, role, display_name, contact_name, can_manage_config, auth_source, oidc_issuer, oidc_subject, token_version, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,1,NOW())
		RETURNING `+userSelectCols,
		u.Username, u.PasswordHash, u.Role, u.DisplayName, strings.TrimSpace(u.ContactName), u.CanManageConfig, authSrc, issuerPtr, subjectPtr,
	))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, store.ErrConflict
		}
		return nil, mapPGError(err)
	}
	return &out, nil
}

func (s *Store) GetUserByUsername(ctx context.Context, username string) (*store.User, error) {
	out, err := scanUser(s.pool.QueryRow(ctx, "SELECT "+userSelectCols+" FROM users WHERE username = $1", username))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, mapPGError(err)
	}
	return &out, nil
}

func (s *Store) GetUserByID(ctx context.Context, id int64) (*store.User, error) {
	out, err := scanUser(s.pool.QueryRow(ctx, "SELECT "+userSelectCols+" FROM users WHERE id = $1", id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, mapPGError(err)
	}
	return &out, nil
}

// lockAdminIDsTx locks every current admin row in ascending ID order so concurrent
// demotions/deletions across multiple Broker replicas strictly serialize and cannot
// leave the system with zero administrators.
func lockAdminIDsTx(ctx context.Context, tx pgx.Tx) ([]int64, error) {
	rows, err := tx.Query(ctx, "SELECT id FROM users WHERE role = 'admin' ORDER BY id ASC FOR UPDATE")
	if err != nil {
		return nil, mapPGError(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, mapPGError(err)
	}
	return ids, nil
}

func (s *Store) UpdateUser(ctx context.Context, id int64, role, displayName, passwordHash string) (*store.User, error) {
	if role != "" && !store.ValidateUserRole(role) {
		return nil, store.ErrValidation
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if role != "" && role != "admin" {
		adminIDs, err := lockAdminIDsTx(ctx, tx)
		if err != nil {
			return nil, err
		}
		if len(adminIDs) == 1 && adminIDs[0] == id {
			return nil, store.ErrLastAdmin
		}
	}

	out, err := scanUser(tx.QueryRow(ctx, `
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
		if isUniqueViolation(err) {
			return nil, store.ErrConflict
		}
		return nil, mapPGError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPGError(err)
	}
	return &out, nil
}

func (s *Store) SetUserContactName(ctx context.Context, id int64, contactName string) (*store.User, error) {
	out, err := scanUser(s.pool.QueryRow(ctx, `
		UPDATE users
		SET contact_name = $2, updated_at = NOW()
		WHERE id = $1
		RETURNING `+userSelectCols,
		id, strings.TrimSpace(contactName),
	))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, mapPGError(err)
	}
	return &out, nil
}

func (s *Store) SetUserCanManageConfig(ctx context.Context, id int64, allowed bool) (*store.User, error) {
	out, err := scanUser(s.pool.QueryRow(ctx, `
		UPDATE users
		SET can_manage_config = $2, updated_at = NOW()
		WHERE id = $1
		RETURNING `+userSelectCols,
		id, allowed,
	))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, mapPGError(err)
	}
	return &out, nil
}

func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return mapPGError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	adminIDs, err := lockAdminIDsTx(ctx, tx)
	if err != nil {
		return err
	}
	if len(adminIDs) == 1 && adminIDs[0] == id {
		return store.ErrLastAdmin
	}

	tag, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, id)
	if err != nil {
		return mapPGError(err)
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return mapPGError(tx.Commit(ctx))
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

// SetUserTokenVersion implements store.UserTokenVersionSetter.
func (s *Store) SetUserTokenVersion(ctx context.Context, userID, version int64) error {
	if version < 1 {
		return store.ErrValidation
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE users SET token_version = $2, updated_at = NOW() WHERE id = $1
	`, userID, version)
	if err != nil {
		return mapPGError(err)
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
	if strings.TrimSpace(u.Username) == "" || strings.TrimSpace(issuer) == "" || strings.TrimSpace(subject) == "" || !store.ValidateUserRole(u.Role) {
		return nil, store.ErrValidation
	}
	out, err := scanUser(s.pool.QueryRow(ctx, `
		INSERT INTO users (username, password_hash, role, display_name, contact_name, auth_source, oidc_issuer, oidc_subject, token_version, updated_at)
		VALUES ($1,$2,$3,$4,$5,'oidc',$6,$7,1,NOW())
		RETURNING `+userSelectCols,
		u.Username, u.PasswordHash, u.Role, u.DisplayName, strings.TrimSpace(u.ContactName), issuer, subject,
	))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, store.ErrConflict
		}
		return nil, mapPGError(err)
	}
	return &out, nil
}

func (s *Store) SaveOIDCState(ctx context.Context, state string, data store.OIDCState) error {
	if strings.TrimSpace(state) == "" {
		return store.ErrValidation
	}
	encVerifier, err := s.crypto.EncryptWithAAD(textenc.SanitizeUTF8(data.CodeVerifier), "oidc_states|"+state+"|code_verifier")
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		WITH pruned AS (
			DELETE FROM oidc_states
			WHERE state IN (
				SELECT state FROM oidc_states
				WHERE expires_at <= NOW() AND state <> $1
				LIMIT 64
				FOR UPDATE SKIP LOCKED
			)
		)
		INSERT INTO oidc_states (state, code_verifier, nonce, cookie_binding, expires_at)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (state) DO UPDATE SET
			code_verifier = EXCLUDED.code_verifier,
			nonce = EXCLUDED.nonce,
			cookie_binding = EXCLUDED.cookie_binding,
			expires_at = EXCLUDED.expires_at
	`, state, encVerifier, data.Nonce, data.CookieBinding, data.ExpiresAt)
	return err
}

func (s *Store) ConsumeOIDCState(ctx context.Context, state string) (store.OIDCState, bool, error) {
	if strings.TrimSpace(state) == "" {
		return store.OIDCState{}, false, nil
	}
	var (
		data  store.OIDCState
		valid bool
	)
	err := s.pool.QueryRow(ctx, `
		DELETE FROM oidc_states
		WHERE state = $1
		RETURNING code_verifier, nonce, cookie_binding, expires_at, (expires_at > NOW())
	`, state).Scan(&data.CodeVerifier, &data.Nonce, &data.CookieBinding, &data.ExpiresAt, &valid)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return store.OIDCState{}, false, nil
		}
		return store.OIDCState{}, false, err
	}
	if !valid {
		return store.OIDCState{}, false, nil
	}
	decVerifier, err := s.crypto.DecryptWithAAD(data.CodeVerifier, "oidc_states|"+state+"|code_verifier")
	if err != nil {
		return store.OIDCState{}, false, fmt.Errorf("decrypt oidc state verifier: %w", err)
	}
	data.CodeVerifier = decVerifier
	return data, true, nil
}

func (s *Store) SaveSSETicket(ctx context.Context, ticketHash string, t store.SSETicket) error {
	if strings.TrimSpace(ticketHash) == "" || strings.TrimSpace(t.Username) == "" {
		return store.ErrValidation
	}
	var sessionExpPtr *time.Time
	if !t.SessionExp.IsZero() {
		v := t.SessionExp.UTC()
		sessionExpPtr = &v
	}
	pg := textenc.SanitizeUTF8
	_, err := s.pool.Exec(ctx, `
		WITH pruned AS (
			DELETE FROM sse_tickets
			WHERE ticket_hash IN (
				SELECT ticket_hash FROM sse_tickets
				WHERE expires_at <= NOW() AND ticket_hash <> $1
				LIMIT 64
				FOR UPDATE SKIP LOCKED
			)
		)
		INSERT INTO sse_tickets (ticket_hash, user_id, username, role, auth_source, contact_name, token_version, expires_at, session_exp)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT (ticket_hash) DO UPDATE SET
			user_id = EXCLUDED.user_id,
			username = EXCLUDED.username,
			role = EXCLUDED.role,
			auth_source = EXCLUDED.auth_source,
			contact_name = EXCLUDED.contact_name,
			token_version = EXCLUDED.token_version,
			expires_at = EXCLUDED.expires_at,
			session_exp = EXCLUDED.session_exp
	`, ticketHash, t.UserID, pg(t.Username), pg(t.Role), pg(t.AuthSource), pg(t.ContactName), t.TokenVersion, t.ExpiresAt, sessionExpPtr)
	return err
}

func (s *Store) ConsumeSSETicket(ctx context.Context, ticketHash string) (store.SSETicket, bool, error) {
	if strings.TrimSpace(ticketHash) == "" {
		return store.SSETicket{}, false, nil
	}
	var (
		t          store.SSETicket
		sessionExp *time.Time
		valid      bool
	)
	err := s.pool.QueryRow(ctx, `
		DELETE FROM sse_tickets
		WHERE ticket_hash = $1
		RETURNING user_id, username, role, COALESCE(auth_source, ''), COALESCE(contact_name, ''), token_version, expires_at, session_exp, (expires_at > NOW())
	`, ticketHash).Scan(&t.UserID, &t.Username, &t.Role, &t.AuthSource, &t.ContactName, &t.TokenVersion, &t.ExpiresAt, &sessionExp, &valid)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return store.SSETicket{}, false, nil
		}
		return store.SSETicket{}, false, err
	}
	if !valid {
		return store.SSETicket{}, false, nil
	}
	if sessionExp != nil {
		t.SessionExp = sessionExp.UTC()
	}
	return t, true, nil
}
