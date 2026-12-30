// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

const (
	migrationAdvisoryLockID int64 = 776877707772
	noTransactionMarker           = "-- shinken:no-transaction"
	pgTrgmOpClassMarker           = "/*shinken:pg_trgm*/gin_trgm_ops"
	migrationLockTimeout          = "10s"
)

// Migrate applies embedded SQL migrations in sorted order under a PostgreSQL
// session advisory lock so concurrent starts never race.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return migrateFromFS(ctx, pool, migrationsFS, "migrations")
}

// Migrate applies embedded SQL migrations using the Store's pool.
func (s *Store) Migrate(ctx context.Context) error {
	return Migrate(ctx, s.pool)
}

func disableStatementTimeout(ctx context.Context, conn *pgxpool.Conn) (func(), error) {
	if _, err := conn.Exec(ctx, "SET statement_timeout = '0'"); err != nil {
		return nil, fmt.Errorf("disable statement_timeout: %w", err)
	}
	return func() {
		resetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if _, err := conn.Exec(resetCtx, "RESET statement_timeout"); err != nil {
			_ = conn.Conn().Close(resetCtx)
		}
	}, nil
}

// acquireAdvisoryLockPolling acquires a session-level PostgreSQL advisory lock
// via non-blocking pg_try_advisory_lock polling instead of blocking pg_advisory_lock.
// Blocking pg_advisory_lock holds an open VirtualXid while waiting, which deadlocks
// (SQLSTATE 40P01) against concurrent CREATE INDEX CONCURRENTLY or DETACH PARTITION
// CONCURRENTLY statements running under the same lock in another session.
func acquireAdvisoryLockPolling(ctx context.Context, conn *pgxpool.Conn, lockID int64) error {
	backoff := 25 * time.Millisecond
	const maxBackoff = 200 * time.Millisecond
	for {
		var locked bool
		if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockID).Scan(&locked); err != nil {
			return err
		}
		if locked {
			return nil
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if backoff < maxBackoff {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

func migrateFromFS(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS, dir string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	defer conn.Release()

	resetStmtTimeout, err := disableStatementTimeout(ctx, conn)
	if err != nil {
		return err
	}
	defer resetStmtTimeout()

	if err := acquireAdvisoryLockPolling(ctx, conn, migrationAdvisoryLockID); err != nil {
		return fmt.Errorf("acquire advisory lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if _, err := conn.Exec(unlockCtx, "SELECT pg_advisory_unlock($1)", migrationAdvisoryLockID); err != nil {
			_ = conn.Conn().Close(unlockCtx)
		}
	}()

	if _, err := conn.Exec(ctx, "SET lock_timeout = '"+migrationLockTimeout+"'"); err != nil {
		return fmt.Errorf("set lock_timeout for schema_migrations: %w", err)
	}
	prepErr := func() error {
		defer func() {
			resetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if _, err := conn.Exec(resetCtx, "RESET lock_timeout"); err != nil {
				_ = conn.Conn().Close(resetCtx)
			}
		}()
		if _, err := conn.Exec(ctx, `
			CREATE TABLE IF NOT EXISTS schema_migrations (
				version    TEXT PRIMARY KEY,
				applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
				checksum   TEXT        NOT NULL DEFAULT '',
				dirty      BOOLEAN     NOT NULL DEFAULT FALSE
			)
		`); err != nil {
			return fmt.Errorf("prepare schema_migrations: %w", err)
		}
		var hasChecksum, hasDirty bool
		rows, err := conn.Query(ctx, `
			SELECT column_name
			FROM information_schema.columns
			WHERE table_schema = current_schema()
			  AND table_name = 'schema_migrations'
			  AND column_name IN ('checksum', 'dirty')
		`)
		if err != nil {
			return fmt.Errorf("inspect schema_migrations columns: %w", err)
		}
		for rows.Next() {
			var col string
			if scanErr := rows.Scan(&col); scanErr != nil {
				rows.Close()
				return fmt.Errorf("scan schema_migrations column: %w", scanErr)
			}
			switch col {
			case "checksum":
				hasChecksum = true
			case "dirty":
				hasDirty = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("iterate schema_migrations columns: %w", err)
		}
		rows.Close()
		if !hasChecksum {
			if _, err := conn.Exec(ctx, "ALTER TABLE schema_migrations ADD COLUMN IF NOT EXISTS checksum TEXT NOT NULL DEFAULT ''"); err != nil {
				return fmt.Errorf("add schema_migrations.checksum: %w", err)
			}
		}
		if !hasDirty {
			if _, err := conn.Exec(ctx, "ALTER TABLE schema_migrations ADD COLUMN IF NOT EXISTS dirty BOOLEAN NOT NULL DEFAULT FALSE"); err != nil {
				return fmt.Errorf("add schema_migrations.dirty: %w", err)
			}
		}
		return nil
	}()
	if prepErr != nil {
		return prepErr
	}

	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return fmt.Errorf("read migrations dir %s: %w", dir, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	var migrationVersions []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		migrationVersions = append(migrationVersions, entry.Name())
	}
	if len(migrationVersions) > 0 {
		latestEmbedded := migrationVersions[len(migrationVersions)-1]
		var newerVersion string
		err := conn.QueryRow(ctx,
			"SELECT version FROM schema_migrations WHERE version > $1 ORDER BY version DESC LIMIT 1",
			latestEmbedded,
		).Scan(&newerVersion)
		if err == nil {
			return fmt.Errorf("database schema version %s is newer than latest embedded migration %s; upgrade binary before starting", newerVersion, latestEmbedded)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("check newer schema_migrations versions: %w", err)
		}
	}

	for _, version := range migrationVersions {
		sqlBytes, err := fs.ReadFile(fsys, dir+"/"+version)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", version, err)
		}
		sum := sha256.Sum256(sqlBytes)
		checksum := hex.EncodeToString(sum[:])

		var storedChecksum string
		var dirty bool
		err = conn.QueryRow(ctx, "SELECT COALESCE(checksum, ''), COALESCE(dirty, FALSE) FROM schema_migrations WHERE version = $1", version).Scan(&storedChecksum, &dirty)
		if err == nil {
			if dirty {
				return fmt.Errorf("migration %s is marked dirty; resolve manually before restarting", version)
			}
			if storedChecksum == "" {
				// Backfill checksum safely on existing installations upgraded from older migrate.go.
				if _, upErr := conn.Exec(ctx, "UPDATE schema_migrations SET checksum = $2 WHERE version = $1", version, checksum); upErr != nil {
					return fmt.Errorf("backfill checksum for migration %s: %w", version, upErr)
				}
			} else if storedChecksum != checksum {
				lfText := strings.ReplaceAll(string(sqlBytes), "\r\n", "\n")
				lfSum := sha256.Sum256([]byte(lfText))
				lfChecksum := hex.EncodeToString(lfSum[:])
				crlfSum := sha256.Sum256([]byte(strings.ReplaceAll(lfText, "\n", "\r\n")))
				crlfChecksum := hex.EncodeToString(crlfSum[:])
				if storedChecksum != lfChecksum && storedChecksum != crlfChecksum {
					return fmt.Errorf("migration %s checksum mismatch: applied=%s embedded=%s", version, storedChecksum, checksum)
				}
			}
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("check migration %s: %w", version, err)
		}

		sqlText := string(sqlBytes)
		if hasNoTransactionMarker(sqlText) {
			if err := execNoTxMigration(ctx, conn, version, checksum, sqlText); err != nil {
				return err
			}
			continue
		}

		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin migration %s: %w", version, err)
		}
		if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '"+migrationLockTimeout+"'"); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("set lock_timeout for migration %s: %w", version, err)
		}
		if _, err := tx.Exec(ctx, sqlText); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("exec migration %s: %w", version, err)
		}
		if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version, checksum, dirty) VALUES ($1, $2, FALSE)", version, checksum); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("record migration %s: %w", version, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit migration %s: %w", version, err)
		}
	}
	return nil
}

func execNoTxMigration(ctx context.Context, conn *pgxpool.Conn, version, checksum, sqlText string) error {
	if _, err := conn.Exec(ctx, "SET lock_timeout = '"+migrationLockTimeout+"'"); err != nil {
		return fmt.Errorf("set lock_timeout for migration %s: %w", version, err)
	}
	defer func() {
		resetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if _, err := conn.Exec(resetCtx, "RESET lock_timeout"); err != nil {
			_ = conn.Conn().Close(resetCtx)
		}
	}()
	if _, err := conn.Exec(ctx, "INSERT INTO schema_migrations (version, checksum, dirty) VALUES ($1, $2, TRUE)", version, checksum); err != nil {
		return fmt.Errorf("mark dirty migration %s: %w", version, err)
	}

	stmts := splitSQLStatements(sqlText)
	var (
		trgmChecked bool
		trgmSchema  string
	)
	for _, stmt := range stmts {
		if strings.Contains(stmt, pgTrgmOpClassMarker) {
			if !trgmChecked {
				trgmChecked = true
				qErr := conn.QueryRow(ctx, `
					SELECT n.nspname
					FROM pg_extension e
					JOIN pg_namespace n ON n.oid = e.extnamespace
					WHERE e.extname = 'pg_trgm'
				`).Scan(&trgmSchema)
				if qErr != nil && !errors.Is(qErr, pgx.ErrNoRows) {
					return fmt.Errorf("check pg_trgm extension for migration %s: %w", version, qErr)
				}
			}
			if trgmSchema == "" {
				slog.Warn("skipping pg_trgm concurrent index statement because pg_trgm extension is not installed", "migration", version)
				continue
			}
			stmt = strings.ReplaceAll(stmt, pgTrgmOpClassMarker, pgx.Identifier{trgmSchema}.Sanitize()+".gin_trgm_ops")
		}
		if _, err := conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("exec no-tx migration %s: %w", version, err)
		}
	}
	if _, err := conn.Exec(ctx, "UPDATE schema_migrations SET dirty = FALSE, applied_at = NOW() WHERE version = $1", version); err != nil {
		return fmt.Errorf("finalize no-tx migration %s: %w", version, err)
	}
	return nil
}

func hasNoTransactionMarker(sqlText string) bool {
	lines := strings.Split(sqlText, "\n")
	for _, raw := range lines {
		line := strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
		if line == "" {
			continue
		}
		if strings.EqualFold(line, noTransactionMarker) {
			return true
		}
		if !strings.HasPrefix(line, "--") {
			return false
		}
	}
	return false
}

// splitSQLStatements splits a PostgreSQL script into individual top-level statements
// while respecting single/double quotes, E'...' C-style escape strings, line/block
// comments, and $tag$ dollar quoting. Needed for -- shinken:no-transaction scripts
// (e.g. CREATE INDEX CONCURRENTLY) because PostgreSQL wraps multi-statement
// simple-protocol strings in an implicit transaction block.
func splitSQLStatements(src string) []string {
	var (
		stmts          []string
		buf            strings.Builder
		inSingle       bool
		inEscapeSingle bool
		inDouble       bool
		inLineCmt      bool
		blockDepth     int
		dollarTag      string
	)
	flush := func() {
		s := strings.TrimSpace(buf.String())
		if s != "" && !isCommentsOnly(s) {
			stmts = append(stmts, s)
		}
		buf.Reset()
	}

	n := len(src)
	for i := 0; i < n; i++ {
		c := src[i]
		if inLineCmt {
			buf.WriteByte(c)
			if c == '\n' {
				inLineCmt = false
			}
			continue
		}
		if blockDepth > 0 {
			if c == '/' && i+1 < n && src[i+1] == '*' {
				blockDepth++
				buf.WriteString("/*")
				i++
				continue
			}
			if c == '*' && i+1 < n && src[i+1] == '/' {
				blockDepth--
				buf.WriteString("*/")
				i++
				continue
			}
			buf.WriteByte(c)
			continue
		}
		if dollarTag != "" {
			if c == '$' && strings.HasPrefix(src[i:], dollarTag) {
				buf.WriteString(dollarTag)
				i += len(dollarTag) - 1
				dollarTag = ""
				continue
			}
			buf.WriteByte(c)
			continue
		}
		if inEscapeSingle {
			buf.WriteByte(c)
			if c == '\\' && i+1 < n {
				buf.WriteByte(src[i+1])
				i++
				continue
			}
			if c == '\'' {
				if i+1 < n && src[i+1] == '\'' {
					buf.WriteByte(src[i+1])
					i++
				} else {
					inEscapeSingle = false
				}
			}
			continue
		}
		if inSingle {
			buf.WriteByte(c)
			if c == '\'' {
				if i+1 < n && src[i+1] == '\'' {
					buf.WriteByte(src[i+1])
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if inDouble {
			buf.WriteByte(c)
			if c == '"' {
				if i+1 < n && src[i+1] == '"' {
					buf.WriteByte(src[i+1])
					i++
				} else {
					inDouble = false
				}
			}
			continue
		}

		if c == '-' && i+1 < n && src[i+1] == '-' {
			inLineCmt = true
			buf.WriteString("--")
			i++
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '*' {
			blockDepth = 1
			buf.WriteString("/*")
			i++
			continue
		}
		if (c == 'e' || c == 'E') && i+1 < n && src[i+1] == '\'' && (i == 0 || !isSQLIdentCont(src[i-1])) {
			inEscapeSingle = true
			buf.WriteByte(c)
			buf.WriteByte('\'')
			i++
			continue
		}
		if c == '\'' {
			inSingle = true
			buf.WriteByte(c)
			continue
		}
		if c == '"' {
			inDouble = true
			buf.WriteByte(c)
			continue
		}
		if c == '$' && (i == 0 || !isSQLIdentCont(src[i-1])) {
			if tag, ok := matchDollarTag(src[i:]); ok {
				dollarTag = tag
				buf.WriteString(tag)
				i += len(tag) - 1
				continue
			}
		}
		if c == ';' {
			flush()
			continue
		}
		buf.WriteByte(c)
	}
	flush()
	return stmts
}

func isSQLIdentCont(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '$'
}

func matchDollarTag(s string) (string, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", false
	}
	for i := 1; i < len(s); i++ {
		ch := s[i]
		if ch == '$' {
			return s[:i+1], true
		}
		if ch != '_' && (ch < 'a' || ch > 'z') && (ch < 'A' || ch > 'Z') && (i <= 1 || ch < '0' || ch > '9') {
			return "", false
		}
	}
	return "", false
}

func isCommentsOnly(s string) bool {
	n := len(s)
	inLine := false
	blockDepth := 0
	for i := 0; i < n; i++ {
		c := s[i]
		if inLine {
			if c == '\n' {
				inLine = false
			}
			continue
		}
		if blockDepth > 0 {
			if c == '/' && i+1 < n && s[i+1] == '*' {
				blockDepth++
				i++
				continue
			}
			if c == '*' && i+1 < n && s[i+1] == '/' {
				blockDepth--
				i++
				continue
			}
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			continue
		}
		if c == '-' && i+1 < n && s[i+1] == '-' {
			inLine = true
			i++
			continue
		}
		if c == '/' && i+1 < n && s[i+1] == '*' {
			blockDepth = 1
			i++
			continue
		}
		return false
	}
	return true
}
