// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlengine

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	oracle "github.com/sijms/go-ora/v2"
	"github.com/sijms/go-ora/v2/network"

	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/docstore"
)

const (
	oracleLockTable = tablePrefix + "locks"
	// oracleMaxRaw is the largest body that fits in a plain column. The driver reads and writes these
	// many at a time, while each BLOB costs a trip to the database.
	oracleMaxRaw = 2000
)

var oracleDialect = &dialect{
	name:   "Oracle",
	shared: true,
	create: func(t docstore.Table) []string {
		name := tablePrefix + t.Name
		statements := []string{
			oracleCreate(oracleLockTable, "CREATE TABLE "+oracleLockTable+" (name RAW(255) NOT NULL PRIMARY KEY, n NUMBER NOT NULL)"),
			oracleCreate(name, "CREATE TABLE "+name+" (k RAW(255) NOT NULL PRIMARY KEY, g RAW(255), body RAW(2000), large BLOB)"),
		}
		if t.Grouped {
			statements = append(statements, oracleCreate(name+"_g", "CREATE INDEX "+name+"_g ON "+name+" (g, k)"))
		}
		return statements
	},
	limit:    func(n int) string { return fmt.Sprintf(" FETCH FIRST %d ROWS ONLY", n) },
	numbered: true,
	split:    true,
	deaf:     true,
	put:      putOracle,
	deleteSome: func(table, where, order string, limit int) string {
		return fmt.Sprintf("DELETE FROM %[1]s WHERE k IN (SELECT k FROM %[1]s%[2]s%[3]s FETCH FIRST %[4]d ROWS ONLY)", table, where, order, limit)
	},
	// Two transactions that create the same row meet a duplicate key, and the second one runs again.
	lock: func(ctx context.Context, q querier, name string) error {
		res, err := q.ExecContext(ctx, "UPDATE "+oracleLockTable+" SET n = n + 1 WHERE name = :1", []byte(name))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n > 0 {
			return err
		}
		_, err = q.ExecContext(ctx, "INSERT INTO "+oracleLockTable+" (name, n) VALUES (:1, 1)", []byte(name))
		return err
	},
	now: func(ctx context.Context, q querier) (time.Time, error) {
		var now string
		err := q.QueryRowContext(ctx, `SELECT TO_CHAR(SYS_EXTRACT_UTC(SYSTIMESTAMP), 'YYYY-MM-DD HH24:MI:SS.FF6') FROM dual`).Scan(&now)
		if err != nil {
			return time.Time{}, err
		}
		return time.Parse("2006-01-02 15:04:05.000000", now)
	},
	count: func(ctx context.Context, q querier, table string) (n int64, err error) {
		err = q.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE ROWNUM <= %d", table, exactCount)).Scan(&n)
		if err != nil || n < exactCount {
			return n, err
		}
		var estimate sql.NullInt64
		err = q.QueryRowContext(ctx, "SELECT num_rows FROM user_tables WHERE table_name = :1", strings.ToUpper(table)).Scan(&estimate)
		return max(n, estimate.Int64), err
	},
	begin:    beginOracle,
	classify: classifyOracle,
}

// oracleCreate runs a statement unless what it creates exists. Oracle has no short way to say so
// before version 23.
func oracleCreate(name, statement string) string {
	return `DECLARE n NUMBER; BEGIN
SELECT COUNT(*) INTO n FROM user_objects WHERE object_name = '` + strings.ToUpper(name) + `';
IF n = 0 THEN EXECUTE IMMEDIATE '` + statement + `'; END IF;
EXCEPTION WHEN OTHERS THEN IF SQLCODE != -955 THEN RAISE; END IF; END;`
}

// putOracle replaces documents. Oracle has no upsert that takes many rows with large bodies.
func putOracle(ctx context.Context, t *sqlTx, table string, docs []docstore.Doc) error {
	for len(docs) > 0 {
		n := min(len(docs), maxDocsPerQuery)
		all := make([][]byte, n)
		var keys, groups, bodies [][]byte
		var large []docstore.Doc
		for i, d := range docs[:n] {
			all[i] = []byte(d.Key)
			if len(d.Body) > oracleMaxRaw {
				large = append(large, d)
				continue
			}
			keys, groups, bodies = append(keys, all[i]), append(groups, []byte(d.Group)), append(bodies, d.Body)
		}
		docs = docs[n:]
		if _, err := t.exec(ctx, "DELETE FROM "+table+" WHERE k = :1", []any{oracle.NewBatch(all)}); err != nil {
			return err
		}
		if len(keys) > 0 {
			if _, err := t.exec(ctx, "INSERT INTO "+table+" (k, g, body) VALUES (:1, :2, :3)", []any{oracle.NewBatch(keys), oracle.NewBatch(groups), oracle.NewBatch(bodies)}); err != nil {
				return err
			}
		}
		for _, d := range large {
			if _, err := t.exec(ctx, "INSERT INTO "+table+" (k, g, large) VALUES (:1, :2, :3)", []any{[]byte(d.Key), []byte(d.Group), oracle.Blob{Data: d.Body}}); err != nil {
				return err
			}
		}
	}
	return nil
}

// pinned is a transaction on a connection of its own.
type pinned struct {
	*sql.Tx
	conn *sql.Conn
}

// beginOracle starts a transaction, or gives up when ctx ends.
func beginOracle(ctx context.Context, db *sql.DB) (transaction, error) {
	type begun struct {
		tx  transaction
		err error
	}
	done := make(chan begun)
	go func() {
		tx, err := beginPinned(ctx, db)
		select {
		case done <- begun{tx, err}:
		case <-ctx.Done():
			if err == nil {
				_ = tx.Rollback() //nolint:errcheck // the caller has already left
			}
		}
	}()
	select {
	case b := <-done:
		return b.tx, b.err
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: no answer in time: %w", store.ErrTransient, ctx.Err())
	}
}

// beginPinned starts a transaction that its caller cannot interrupt while it is being committed: the
// driver would then not be able to tell whether it was.
func beginPinned(ctx context.Context, db *sql.DB) (transaction, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := conn.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &pinned{Tx: tx, conn: conn}, nil
}

func (t *pinned) Commit() error {
	defer func() { _ = t.conn.Close() }()
	return t.Tx.Commit()
}

func (t *pinned) Rollback() error {
	defer func() { _ = t.conn.Close() }()
	return t.Tx.Rollback()
}

func classifyOracle(err error) failure {
	var e *network.OracleError
	if !errors.As(err, &e) {
		if connectionLost(err) || errors.Is(err, network.ErrConnReset) {
			return unavailable
		}
		return failed
	}
	switch e.ErrCode {
	case 1, // another transaction created the same key at the same time
		60,   // deadlock
		8177: // conflict between transactions
		return lost
	case 18, 20, // too many sessions
		54, 30006, // busy resource
		1555,        // a long read outlived the old versions of the rows
		3150, 16456, // the server is a standby, or becomes one
		12170, 12514, 12516, 12519, 12520, 12521, 12541, 12543, 12545, 12547, 12560, 12564, // the listener has no server to offer
		16000: // the database is read-only
		return unavailable
	default:
		if e.Bad() {
			return unavailable
		}
		return failed
	}
}

// OpenOracle opens the Oracle database of an oracle:// URL, which names a service. The options are
// those of the driver, such as SSL=true.
func OpenOracle(rawURL string, maxConns int) (*Engine, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		// The error of url.Parse repeats the URL, with its password.
		return nil, errors.New("invalid Oracle URL: expected oracle://user:password@host:1521/service")
	}
	if strings.Trim(u.Path, "/") == "" && u.Query().Get("SID") == "" && u.Query().Get("connStr") == "" {
		return nil, errors.New("invalid Oracle URL: it must name a service, as in oracle://user:password@host:1521/service")
	}
	u.Host = net.JoinHostPort(cmp.Or(u.Hostname(), "127.0.0.1"), cmp.Or(u.Port(), "1521"))
	options := u.Query()
	for name, value := range map[string]string{"CONNECT TIMEOUT": "10", "TIMEOUT": "30", "PREFETCH_ROWS": "500"} {
		if !options.Has(name) {
			options.Set(name, value)
		}
	}
	u.RawQuery = options.Encode()
	// The driver only looks at its options when it connects, and its errors may repeat them.
	if _, err := oracle.ParseConfig(u.String()); err != nil {
		return nil, errors.New("invalid Oracle URL: the driver refuses its options")
	}
	db := sql.OpenDB(oracle.NewConnector(u.String()))
	// Reading a dictionary may take a second connection during a transaction.
	maxConns = max(maxConns, 2)
	db.SetMaxOpenConns(maxConns)
	db.SetMaxIdleConns(maxConns)
	db.SetConnMaxLifetime(30 * time.Minute)
	return newEngine(oracleDialect, db, db), nil
}
