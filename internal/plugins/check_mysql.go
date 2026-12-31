// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"
)

// Error codes of MySQL and MariaDB.
const (
	mysqlSyntaxError         = 1064
	mysqlTableAccessDenied   = 1142
	mysqlSpecialAccessDenied = 1227
)

type silentMySQLLogger struct{}

func (silentMySQLLogger) Print(...any) {}

func mysqlTLSConfig(mode, host string) (cfg *tls.Config, fallback bool, err error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "disable":
		return nil, false, nil
	case "prefer":
		return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}, true, nil // #nosec G402 -- same meaning as --ssl-mode=PREFERRED
	case "require":
		return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}, false, nil // #nosec G402 -- same meaning as --ssl-mode=REQUIRED
	case "verify-full":
		return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}, false, nil
	default:
		return nil, false, fmt.Errorf("unsupported --sslmode %q (disable|prefer|require|verify-full)", mode)
	}
}

// checkMySQL also tests MariaDB, which speaks the same protocol.
func checkMySQL(ctx context.Context, env PluginEnv, args []string) (int, string) {
	const check, label = "check_mysql", "MYSQL"
	fs := flag.NewFlagSet(check, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	host := fs.String("H", "", "MySQL hostname")
	port := fs.Int("p", 3306, "MySQL port")
	dbName := fs.String("d", "", "database name")
	fs.StringVar(dbName, "database", "", "database name")
	user := fs.String("U", "root", "database user")
	fs.StringVar(user, "user", "root", "database user")
	password := fs.String("password", "", "database password")
	sslMode := fs.String("sslmode", "prefer", "disable|prefer|require|verify-full")
	mode := fs.String("mode", "ping", "ping|connections|replication-lag|database-size|tx-age|status")
	metric := fs.String("metric", "", "name in SHOW GLOBAL STATUS, for --mode status")
	expect := fs.String("expect", "", "expected value, for --mode status")
	warnRaw := fs.String("w", "", "warning threshold (Nagios range)")
	critRaw := fs.String("c", "", "critical threshold (Nagios range)")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - %s args: %v", check, err)
	}
	if strings.TrimSpace(*host) == "" || *port < 1 || *port > 65535 {
		return probeResultf(3, "", "UNKNOWN - %s requires -H and -p (1..65535)", check)
	}
	tlsCfg, fallback, err := mysqlTLSConfig(*sslMode, *host)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - %s %v", check, err)
	}

	addr := net.JoinHostPort(*host, strconv.Itoa(*port))
	cfg := mysql.NewConfig()
	cfg.Net, cfg.Addr = "tcp", addr
	cfg.User, cfg.Passwd, cfg.DBName = *user, *password, *dbName
	cfg.TLS, cfg.AllowFallbackToPlaintext = tlsCfg, fallback
	cfg.Logger = silentMySQLLogger{}
	cfg.InterpolateParams = true
	// The dialer applies the policy on probed addresses, as for every other check.
	cfg.DialFunc = env.dialerOrDefault().DialContext
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - %s %v", check, err)
	}
	db := sql.OpenDB(connector)
	defer func() { _ = db.Close() }()

	clk := env.clockOrReal()
	start := clk.Now()
	conn, err := db.Conn(ctx)
	if err != nil {
		return probeResultf(2, "", "%s CRITICAL - %s connect failed: %v", label, addr, err)
	}
	defer func() { _ = conn.Close() }()

	report := gaugeReport{check: check, label: label, warn: *warnRaw, crit: *critRaw}
	queryFailed := func(what string, err error) (int, string) {
		if my, ok := errors.AsType[*mysql.MySQLError](err); ok && (my.Number == mysqlSpecialAccessDenied || my.Number == mysqlTableAccessDenied) {
			return probeResultf(3, "", "UNKNOWN - %s %s: %s lacks a right (%s)", check, what, *user, my.Message)
		}
		return probeResultf(2, "", "%s CRITICAL - %s query failed: %v", label, what, err)
	}

	switch strings.ToLower(strings.TrimSpace(*mode)) {
	case "ping":
		var version string
		if err := conn.QueryRowContext(ctx, "SELECT VERSION()").Scan(&version); err != nil {
			return queryFailed("ping", err)
		}
		ms := float64(max(clk.Now().Sub(start), 0).Microseconds()) / 1000
		report.add(gauge{name: "time", unit: "ms", value: ms, text: fmt.Sprintf("%s version %s answers in %.2fms", addr, version, ms)})

	case "connections":
		report.warn, report.crit = orDefault(*warnRaw, "80"), orDefault(*critRaw, "95")
		used, err := mysqlNumber(ctx, conn, "SHOW GLOBAL STATUS LIKE 'Threads_connected'")
		if err != nil {
			return queryFailed("connections", err)
		}
		limit, err := mysqlNumber(ctx, conn, "SHOW GLOBAL VARIABLES LIKE 'max_connections'")
		if err != nil {
			return queryFailed("connections", err)
		}
		pct := percent(used, limit)
		report.add(gauge{name: "conn_pct", unit: "%", value: pct, max: "100", text: fmt.Sprintf("%.0f/%.0f connections (%.1f%%)", used, limit, pct)})
		report.perf = append(report.perf, fmt.Sprintf("connections=%.0f;;;0;%.0f", used, limit))

	case "replication-lag":
		report.warn, report.crit = orDefault(*warnRaw, "30"), orDefault(*critRaw, "120")
		replicas, err := mysqlReplicas(ctx, conn)
		if err != nil {
			return queryFailed("replication-lag", err)
		}
		if len(replicas) == 0 {
			report.add(gauge{name: "lag_s", unit: "s", text: "not a replica"})
		}
		for _, replica := range replicas {
			name := "lag_s"
			what := "replication"
			if replica.channel != "" {
				name += "_" + replica.channel
				what += " " + replica.channel
			}
			if !replica.running || !replica.lag.Valid {
				report.note(2, what+" is stopped"+replica.lastError)
				continue
			}
			lag := replica.lag.V
			report.add(gauge{name: name, unit: "s", value: lag, text: fmt.Sprintf("%s lag %ss", what, formatNumber(lag))})
		}

	case "database-size":
		if *dbName == "" {
			return probeResultf(3, "", "UNKNOWN - %s --mode database-size requires -d", check)
		}
		var size float64
		if err := conn.QueryRowContext(ctx, `SELECT COALESCE(SUM(data_length + index_length), 0)
			FROM information_schema.tables WHERE table_schema = DATABASE()`).Scan(&size); err != nil {
			return queryFailed("database-size", err)
		}
		report.add(gauge{name: "db_size_bytes", unit: "B", value: size, text: fmt.Sprintf("%s size %.0fB", *dbName, size)})

	case "tx-age":
		report.warn, report.crit = orDefault(*warnRaw, "60"), orDefault(*critRaw, "300")
		var age float64
		if err := conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(TIMESTAMPDIFF(SECOND, trx_started, NOW())), 0)
			FROM information_schema.innodb_trx WHERE trx_mysql_thread_id <> CONNECTION_ID()`).Scan(&age); err != nil {
			return queryFailed("tx-age", err)
		}
		age = max(age, 0)
		report.add(gauge{name: "max_tx_age_s", unit: "s", value: age, text: fmt.Sprintf("oldest transaction %.0fs", age)})

	case "status":
		if strings.TrimSpace(*metric) == "" {
			return probeResultf(3, "", "UNKNOWN - %s --mode status requires --metric", check)
		}
		var name, value string
		err := conn.QueryRowContext(ctx, "SHOW GLOBAL STATUS WHERE Variable_name = ?", strings.TrimSpace(*metric)).Scan(&name, &value)
		if errors.Is(err, sql.ErrNoRows) {
			return probeResultf(3, "", "UNKNOWN - %s status %q does not exist", check, *metric)
		}
		if err != nil {
			return queryFailed("status", err)
		}
		if *expect != "" {
			if !strings.EqualFold(value, *expect) {
				return probeResultf(2, "", "%s CRITICAL - %s=%q (expected %q)", label, name, value, *expect)
			}
			return probeResultf(0, "", "%s OK - %s=%s", label, name, value)
		}
		number, err := strconv.ParseFloat(value, 64)
		if err != nil {
			if *warnRaw != "" || *critRaw != "" {
				return probeResultf(3, "", "UNKNOWN - %s status %s is not a number (%q)", check, name, truncateSnippet(value, 40))
			}
			return probeResultf(0, "", "%s OK - %s=%s", label, name, truncateSnippet(value, 80))
		}
		report.add(gauge{name: name, value: number, text: fmt.Sprintf("%s=%s", name, formatNumber(number))})

	default:
		return probeResultf(3, "", "UNKNOWN - %s unsupported mode %q (ping|connections|replication-lag|database-size|tx-age|status)", check, *mode)
	}
	return report.result()
}

func mysqlNumber(ctx context.Context, conn *sql.Conn, query string) (float64, error) {
	var name string
	var value float64
	err := conn.QueryRowContext(ctx, query).Scan(&name, &value)
	return value, err
}

type mysqlReplica struct {
	channel   string
	running   bool
	lag       sql.Null[float64]
	lastError string
}

// mysqlReplicas reads one line per replication channel. MariaDB only lists its named channels with
// SHOW ALL SLAVES STATUS. MySQL 8.4 only knows SHOW REPLICA STATUS, and the versions before 8.0.22
// only SHOW SLAVE STATUS. The names of the columns differ too.
func mysqlReplicas(ctx context.Context, conn *sql.Conn) ([]mysqlReplica, error) {
	var rows *sql.Rows
	var err error
	for _, statement := range []string{"SHOW ALL SLAVES STATUS", "SHOW REPLICA STATUS", "SHOW SLAVE STATUS"} {
		rows, err = conn.QueryContext(ctx, statement) //nolint:sqlclosecheck // closed below, and a refused statement has no rows
		if my, ok := errors.AsType[*mysql.MySQLError](err); !ok || my.Number != mysqlSyntaxError {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []mysqlReplica
	for rows.Next() {
		values := make([]sql.NullString, len(columns))
		targets := make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		field := make(map[string]sql.NullString, len(columns))
		for i, column := range columns {
			field[strings.ToLower(column)] = values[i]
		}
		first := func(names ...string) sql.NullString {
			for _, name := range names {
				if v, ok := field[name]; ok {
					return v
				}
			}
			return sql.NullString{}
		}
		replica := mysqlReplica{
			channel: first("channel_name", "connection_name").String,
			running: strings.EqualFold(first("replica_io_running", "slave_io_running").String, "Yes") &&
				strings.EqualFold(first("replica_sql_running", "slave_sql_running").String, "Yes"),
		}
		if lag := first("seconds_behind_source", "seconds_behind_master"); lag.Valid {
			seconds, err := strconv.ParseFloat(lag.String, 64)
			replica.lag = sql.Null[float64]{V: seconds, Valid: err == nil}
		}
		for _, text := range []string{first("last_io_error").String, first("last_sql_error").String} {
			if text != "" && replica.lastError == "" {
				replica.lastError = ": " + truncateSnippet(text, 160)
			}
		}
		out = append(out, replica)
	}
	return out, rows.Err()
}
