// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlengine

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlitelib "modernc.org/sqlite/lib"

	"github.com/cepalle/fushinban/internal/store/docstore"
)

var sqliteDialect = &dialect{
	name:   "SQLite",
	shared: false,
	create: func(t docstore.Table) []string {
		name, options := tablePrefix+t.Name, ""
		if t.Small {
			options = " WITHOUT ROWID"
		}
		statements := []string{"CREATE TABLE IF NOT EXISTS " + name + " (k BLOB NOT NULL PRIMARY KEY, g BLOB, body BLOB NOT NULL)" + options}
		if t.Grouped {
			statements = append(statements, "CREATE INDEX IF NOT EXISTS "+name+"_g ON "+name+" (g, k)")
		}
		return statements
	},
	limit: limitClause,
	upsert: func(table string, n int) string {
		return "INSERT INTO " + table + " (k, g, body) VALUES " + strings.TrimSuffix(strings.Repeat("(?,?,?),", n), ",") +
			" ON CONFLICT (k) DO UPDATE SET g = excluded.g, body = excluded.body"
	},
	deleteSome: func(table, where, order string, limit int) string {
		return fmt.Sprintf("DELETE FROM %[1]s WHERE k IN (SELECT k FROM %[1]s%[2]s%[3]s LIMIT %[4]d)", table, where, order, limit)
	},
	// Only one transaction writes at a time.
	lock: func(context.Context, querier, string) error { return nil },
	now:  func(context.Context, querier) (time.Time, error) { return time.Now().UTC(), nil },
	count: func(ctx context.Context, q querier, table string) (n int64, err error) {
		err = q.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n)
		return n, err
	},
	begin: beginImmediate,
	classify: func(err error) failure {
		var e *sqlite.Error
		if errors.As(err, &e) {
			switch e.Code() & 0xff {
			case sqlitelib.SQLITE_BUSY, sqlitelib.SQLITE_LOCKED:
				return unavailable
			default:
			}
		}
		return failed
	},
}

// OpenSQLite opens the database file that follows "sqlite:" in a URL, and creates it if needed.
func OpenSQLite(rawURL string) (*Engine, error) {
	path := strings.TrimPrefix(rawURL, "sqlite:")
	if strings.HasPrefix(path, "//") {
		path = path[2:]
		// sqlite:///C:/fushinban.db names a drive, not a folder at the root.
		if runtime.GOOS == "windows" && len(path) > 2 && path[0] == '/' && path[2] == ':' {
			path = path[1:]
		}
	}
	if path == "" || strings.ContainsAny(path, "?#") {
		return nil, fmt.Errorf("invalid SQLite URL: expected sqlite: followed by the path of a file, without options")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// It holds accounts and the state of the installation: only its owner may read it.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // the path is the administrator's choice
	if err != nil {
		return nil, fmt.Errorf("open SQLite database: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	location := filepath.ToSlash(path)
	if !strings.HasPrefix(location, "/") {
		location = "/" + location
	}
	open := func(maxConns int, pragmas ...string) (*sql.DB, error) {
		// An alert is recorded before it is sent: FULL keeps the record when the power fails.
		pragmas = append([]string{"busy_timeout(15000)", "journal_mode(WAL)", "synchronous(FULL)"}, pragmas...)
		db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: location, RawQuery: url.Values{"_pragma": pragmas}.Encode()}).String())
		if err != nil {
			return nil, err
		}
		db.SetMaxOpenConns(maxConns)
		db.SetMaxIdleConns(maxConns)
		return db, nil
	}
	write, err := open(1)
	if err != nil {
		return nil, err
	}
	read, err := open(max(4, runtime.GOMAXPROCS(0)), "query_only(1)")
	if err != nil {
		_ = write.Close()
		return nil, err
	}
	return newEngine(sqliteDialect, write, read), nil
}

// immediate is a transaction that holds the right to write from its start.
type immediate struct {
	*sql.Conn
	//nolint:containedctx // only to finish the transaction, after its caller gave up
	ctx context.Context
}

func beginImmediate(ctx context.Context, db *sql.DB) (transaction, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &immediate{Conn: conn, ctx: context.WithoutCancel(ctx)}, nil
}

func (t *immediate) Commit() error {
	if _, err := t.ExecContext(t.ctx, "COMMIT"); err != nil {
		_ = t.Rollback() //nolint:errcheck // the error of the commit is the one to report
		return err
	}
	return t.Close()
}

func (t *immediate) Rollback() error {
	if _, err := t.ExecContext(t.ctx, "ROLLBACK"); err != nil {
		// SQLite cancels the transaction by itself after some errors. Do not reuse the connection.
		_ = t.Raw(func(any) error { return driver.ErrBadConn }) //nolint:errcheck // returns the error it is given
	}
	return t.Close()
}
