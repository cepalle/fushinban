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

	"github.com/go-sql-driver/mysql"

	"github.com/cepalle/fushinban/internal/store/docstore"
)

const mysqlLockTable = tablePrefix + "locks"

var mysqlDialect = &dialect{
	name:   "MySQL",
	shared: true,
	create: func(t docstore.Table) []string {
		index := ""
		if t.Grouped {
			index = ", KEY g (g, k)"
		}
		return []string{
			"CREATE TABLE IF NOT EXISTS " + mysqlLockTable + " (name VARBINARY(255) NOT NULL PRIMARY KEY, n BIGINT UNSIGNED NOT NULL) ENGINE=InnoDB",
			"CREATE TABLE IF NOT EXISTS " + tablePrefix + t.Name +
				" (k VARBINARY(255) NOT NULL PRIMARY KEY, g VARBINARY(255) NULL, body LONGBLOB NOT NULL" + index + ") ENGINE=InnoDB",
		}
	},
	limit: limitClause,
	upsert: func(table string, n int) string {
		return "INSERT INTO " + table + " (k, g, body) VALUES " + strings.TrimSuffix(strings.Repeat("(?,?,?),", n), ",") +
			" ON DUPLICATE KEY UPDATE g = VALUES(g), body = VALUES(body)"
	},
	deleteSome: func(table, where, order string, limit int) string {
		return fmt.Sprintf("DELETE FROM %s%s%s LIMIT %d", table, where, order, limit)
	},
	// The row really changes. In a Galera cluster, where a lock is only held on one server, this is
	// what makes the others refuse a transaction that ran at the same time.
	lock: func(ctx context.Context, q querier, name string) error {
		_, err := q.ExecContext(ctx, "INSERT INTO "+mysqlLockTable+" (name, n) VALUES (?, 1) ON DUPLICATE KEY UPDATE n = n + 1", []byte(name))
		return err
	},
	now: func(ctx context.Context, q querier) (time.Time, error) {
		var micros int64
		err := q.QueryRowContext(ctx, "SELECT TIMESTAMPDIFF(MICROSECOND, '1970-01-01 00:00:00', UTC_TIMESTAMP(6))").Scan(&micros)
		return time.UnixMicro(micros).UTC(), err
	},
	count: func(ctx context.Context, q querier, table string) (n int64, err error) {
		err = q.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM (SELECT 1 FROM %s LIMIT %d) AS few", table, exactCount)).Scan(&n)
		if err != nil || n < exactCount {
			return n, err
		}
		var estimate sql.NullInt64
		err = q.QueryRowContext(ctx, "SELECT table_rows FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?", table).Scan(&estimate)
		return max(n, estimate.Int64), err
	},
	begin: func(ctx context.Context, db *sql.DB) (transaction, error) {
		return db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	},
	classify: classifyMySQL,
}

func classifyMySQL(err error) failure {
	var e *mysql.MySQLError
	if !errors.As(err, &e) {
		if connectionLost(err) || errors.Is(err, mysql.ErrInvalidConn) {
			return unavailable
		}
		return failed
	}
	switch e.Number {
	case 1205, // lock wait timeout
		1213, // deadlock, also a conflict between the servers of a Galera cluster
		3101: // conflict between the servers of a replication group
		return lost
	case 1040, 1203, // too many connections
		1053, 1077, // shutdown in progress
		1047,                   // the server of a Galera cluster is not ready
		1290, 1792, 1836, 3100: // the server is read-only, or may not commit
		return unavailable
	default:
		return failed
	}
}

// OpenMySQL opens the MySQL or MariaDB database of a mysql:// or mariadb:// URL. The options are
// those of the driver, such as tls=true, and socket for the path of a local socket.
func OpenMySQL(rawURL string, maxConns int) (*Engine, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		// The error of url.Parse repeats the URL, with its password.
		return nil, errors.New("invalid MySQL URL: expected mysql://user:password@host:3306/database")
	}
	name := strings.TrimPrefix(u.Path, "/")
	if name == "" || strings.Contains(name, "/") {
		return nil, errors.New("invalid MySQL URL: it must name a database, as in mysql://user:password@host:3306/fushinban")
	}
	options := u.Query()
	address := "tcp(" + net.JoinHostPort(cmp.Or(u.Hostname(), "127.0.0.1"), cmp.Or(u.Port(), "3306")) + ")"
	if socket := options.Get("socket"); socket != "" {
		address = "unix(" + socket + ")"
	}
	options.Del("socket")
	cfg, err := mysql.ParseDSN(address + "/?" + options.Encode())
	if err != nil {
		return nil, fmt.Errorf("invalid MySQL URL: %w", err)
	}
	cfg.DBName = name
	if u.User != nil {
		cfg.User = u.User.Username()
		cfg.Passwd, _ = u.User.Password()
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 10 * time.Second
	}
	cfg.InterpolateParams = true
	// When a client disappears without a word, the server cancels its transaction, and frees its
	// locks, after this time rather than hours.
	if cfg.Params == nil {
		cfg.Params = make(map[string]string)
	}
	if _, set := cfg.Params["wait_timeout"]; !set {
		cfg.Params["wait_timeout"] = "60"
	}
	// After a failover, a server that became read-only must not keep its clients.
	cfg.RejectReadOnly = true
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, fmt.Errorf("invalid MySQL URL: %w", err)
	}
	db := sql.OpenDB(connector)
	// Reading a dictionary may take a second connection during a transaction.
	maxConns = max(maxConns, 2)
	db.SetMaxOpenConns(maxConns)
	db.SetMaxIdleConns(maxConns)
	db.SetConnMaxLifetime(3 * time.Minute)
	db.SetConnMaxIdleTime(30 * time.Second)
	d := mysqlDialect
	if u.Scheme == "mariadb" {
		mariadb := *mysqlDialect
		mariadb.name = "MariaDB"
		d = &mariadb
	}
	return newEngine(d, db, db), nil
}
