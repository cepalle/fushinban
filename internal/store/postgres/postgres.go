// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cepalle/shinken-go/internal/store"
)

// OpenOptions configures PostgreSQL connection pooling and startup migrations.
type OpenOptions struct {
	AutoMigrate              bool
	MaxConns                 int32
	MinConns                 int32
	StatementTimeout         time.Duration
	IdleInTransactionTimeout time.Duration
}

// Store implements store.Store and all coordination, fencing, keyset pagination,
// canonical config, security, and outbox interfaces backed by PostgreSQL 16 via pgxpool.
type Store struct {
	pool      *pgxpool.Pool
	listenCfg *pgx.ConnConfig

	retMu           sync.RWMutex
	lastRunAt       *time.Time
	prunedLastRun   int64
	rolledUpLastRun int64

	droppedPublish  atomic.Int64
	droppedDispatch atomic.Int64
}

var (
	_ store.Store                   = (*Store)(nil)
	_ store.BrokBatchStore          = (*Store)(nil)
	_ store.LeaseStore              = (*Store)(nil)
	_ store.BrokCursorStore         = (*Store)(nil)
	_ store.FencedStateStore        = (*Store)(nil)
	_ store.PaginatedStateStore     = (*Store)(nil)
	_ store.KeysetStateStore        = (*Store)(nil)
	_ store.CanonicalConfigStore    = (*Store)(nil)
	_ store.AuthSecurityStore       = (*Store)(nil)
	_ store.NotificationOutboxStore = (*Store)(nil)
)

// Open connects to PostgreSQL with tuned pool defaults, verifies connectivity,
// applies embedded migrations, and ensures upcoming daily perfdata partitions exist.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	return OpenWithOptions(ctx, databaseURL, OpenOptions{AutoMigrate: true})
}

// OpenWithOptions connects to PostgreSQL using explicit pool and migration controls.
// Explicit pool_max_conns / pool_min_conns parameters in databaseURL are always respected
// unless overridden via opts.MaxConns / opts.MinConns.
func OpenWithOptions(ctx context.Context, databaseURL string, opts OpenOptions) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}

	if opts.MaxConns > 0 {
		cfg.MaxConns = opts.MaxConns
	} else if !dsnHasParam(databaseURL, "pool_max_conns") {
		cfg.MaxConns = 16
	}

	if opts.MinConns > 0 {
		cfg.MinConns = opts.MinConns
	} else if !dsnHasParam(databaseURL, "pool_min_conns") && cfg.MinConns < 4 {
		cfg.MinConns = 4
	}

	if cfg.MaxConns > 0 && cfg.MinConns > cfg.MaxConns {
		cfg.MinConns = cfg.MaxConns
	}

	if !dsnHasParam(databaseURL, "pool_max_conn_lifetime") {
		cfg.MaxConnLifetime = 30 * time.Minute
	}
	if !dsnHasParam(databaseURL, "pool_max_conn_idle_time") {
		cfg.MaxConnIdleTime = 5 * time.Minute
	}
	if !dsnHasParam(databaseURL, "pool_health_check_period") {
		cfg.HealthCheckPeriod = 30 * time.Second
	}

	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = make(map[string]string)
	}
	if opts.StatementTimeout > 0 {
		cfg.ConnConfig.RuntimeParams["statement_timeout"] = fmt.Sprintf("%d", opts.StatementTimeout.Milliseconds())
	} else if _, ok := cfg.ConnConfig.RuntimeParams["statement_timeout"]; !ok && !dsnHasParam(databaseURL, "statement_timeout") {
		cfg.ConnConfig.RuntimeParams["statement_timeout"] = "30000"
	}
	if opts.IdleInTransactionTimeout > 0 {
		cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = fmt.Sprintf("%d", opts.IdleInTransactionTimeout.Milliseconds())
	} else if _, ok := cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"]; !ok && !dsnHasParam(databaseURL, "idle_in_transaction_session_timeout") {
		cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "60000"
	}

	listenCfg := cfg.ConnConfig.Copy()

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open postgres pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	st := &Store{pool: pool, listenCfg: listenCfg}
	if opts.AutoMigrate {
		if err := Migrate(ctx, pool); err != nil {
			pool.Close()
			return nil, err
		}
		if err := st.EnsurePerfdataPartitions(ctx, time.Now().UTC(), 7); err != nil {
			pool.Close()
			return nil, fmt.Errorf("ensure startup perfdata partitions: %w", err)
		}
	} else {
		// Best-effort partition pre-creation on non-migrating replicas (advisory-locked).
		if err := st.EnsurePerfdataPartitions(ctx, time.Now().UTC(), 7); err != nil {
			slog.Warn("best-effort startup perfdata partition creation failed", "error", err)
		}
	}
	return st, nil
}

// dsnHasParam reports whether a PostgreSQL URI or keyword/value DSN explicitly specifies key.
func dsnHasParam(dsn, key string) bool {
	trimmed := strings.TrimSpace(dsn)
	if strings.HasPrefix(trimmed, "postgres://") || strings.HasPrefix(trimmed, "postgresql://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return false
		}
		for k := range u.Query() {
			if strings.EqualFold(k, key) {
				return true
			}
		}
		return false
	}
	lowerKey := strings.ToLower(key) + "="
	for _, tok := range strings.Fields(trimmed) {
		if strings.HasPrefix(strings.ToLower(tok), lowerKey) {
			return true
		}
	}
	return false
}

// Pool exposes the underlying pgxpool.Pool for advanced CLI/migration tooling.
func (s *Store) Pool() *pgxpool.Pool            { return s.pool }
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
func (s *Store) Close()                         { s.pool.Close() }

func unmarshalJSONB(raw []byte, dst any) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func escapeLikePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

func clampHistoryLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 500 {
		return 500
	}
	return limit
}

type execFunc func(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)

func mustJSON(v any, empty string) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return empty
	}
	return strings.ReplaceAll(string(b), `\u0000`, "")
}
