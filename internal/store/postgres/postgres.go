// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cepalle/fushinban/internal/cryptobox"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/store"
)

// OpenOptions configures PostgreSQL connection pooling, protocol mode, and startup migrations.
type OpenOptions struct {
	AutoMigrate bool
	// MaxConns overrides pgxpool maximum connections (defaults to 16 unless set in DSN).
	// Recommended role sizing: Broker 16, Arbiter 4, Scheduler 4.
	MaxConns int32
	// MinConns overrides pgxpool minimum warm connections (defaults to 4 unless set in DSN).
	// Recommended role sizing: Broker 4, Arbiter 1, Scheduler 1.
	MinConns                 int32
	StatementTimeout         time.Duration
	IdleInTransactionTimeout time.Duration
	// DisableOutputCodec skips initializing the shared Zstd codec, loading dicts, and
	// running trainer/touch loops (used by Arbiter and Scheduler, which do not ingest broks).
	DisableOutputCodec bool
	// ManagePartitions controls whether OpenWithOptions pre-creates upcoming daily perfdata
	// partitions at startup. Nil defaults to true; set to false on Arbiter/Scheduler so only
	// Broker/migrator roles execute partition DDL.
	ManagePartitions *bool
	// PerfdataPartitionDaysAhead overrides how many UTC days ahead daily perfdata partitions
	// are pre-created at startup and during retention maintenance (defaults to 14).
	PerfdataPartitionDaysAhead int
	// PgBouncerTransactionPool enables pgx.QueryExecModeSimpleProtocol so the pool works
	// cleanly behind PgBouncer in transaction pooling mode (no server-side prepared statements).
	// Note: LISTEN/NOTIFY via SubscribeEvents still requires a session-mode or direct PG connection.
	PgBouncerTransactionPool bool
	// SimpleProtocol explicitly enables pgx.QueryExecModeSimpleProtocol (equivalent to PgBouncerTransactionPool).
	SimpleProtocol bool
	// EncryptionBox optionally supplies an AES-256-GCM box for encrypting sensitive columns at rest.
	// When nil, cryptobox.FromEnv() is consulted (FUSHINBAN_DB_ENCRYPTION_KEY).
	EncryptionBox *cryptobox.Box
	// EncryptOutputs optionally encrypts check output messages in state_history.
	// Defaults to false (FUSHINBAN_DB_ENCRYPT_OUTPUTS) so substring search remains fast.
	EncryptOutputs bool
}

// Options is an alias for OpenOptions for ergonomics.
type Options = OpenOptions

// Store implements store.Store and all coordination, fencing, keyset pagination,
// canonical config, security, and outbox interfaces backed by PostgreSQL 16 via pgxpool.
type Store struct {
	pool      *pgxpool.Pool
	listenCfg *pgx.ConnConfig

	partMu             sync.RWMutex
	knownPartDays      map[string]struct{}
	partitionDaysAhead int

	retMu           sync.RWMutex
	lastRunAt       *time.Time
	prunedLastRun   int64
	rolledUpLastRun int64

	droppedPublish  atomic.Int64
	droppedDispatch atomic.Int64

	outputCodec    *outputcodec.Codec
	trainCh        chan outputTrainJob
	trainCancel    context.CancelFunc
	trainWG        sync.WaitGroup
	dictSyncMu     sync.Mutex
	dictSyncAt     time.Time
	crypto         *cryptobox.Box
	encryptOutputs bool
}

var (
	_ store.Store                     = (*Store)(nil)
	_ store.ArbiterStore              = (*Store)(nil)
	_ store.SchedulerStore            = (*Store)(nil)
	_ store.BrokerStore               = (*Store)(nil)
	_ store.APIStore                  = (*Store)(nil)
	_ store.BrokBatchStore            = (*Store)(nil)
	_ store.LeaseStore                = (*Store)(nil)
	_ store.BrokCursorStore           = (*Store)(nil)
	_ store.FencedStateStore          = (*Store)(nil)
	_ store.PaginatedStateStore       = (*Store)(nil)
	_ store.KeysetStateStore          = (*Store)(nil)
	_ store.CanonicalConfigStore      = (*Store)(nil)
	_ store.AuthSecurityStore         = (*Store)(nil)
	_ store.NotificationOutboxStore   = (*Store)(nil)
	_ store.FencingEpochStore         = (*Store)(nil)
	_ store.OutputDictionaryStore     = (*Store)(nil)
	_ store.OutputDictionaryMetaStore = (*Store)(nil)
	_ store.OutputCodecProvider       = (*Store)(nil)
	_ store.CompactRetentionStore     = (*Store)(nil)
	_ store.SavedViewStore            = (*Store)(nil)
	_ store.RecurringDowntimeStore    = (*Store)(nil)
	_ store.UserDelegationStore       = (*Store)(nil)
	_ store.CanonicalConfigBatchStore = (*Store)(nil)
	_ store.ScheduleQueueStatsStore   = (*Store)(nil)
	_ store.AuditEntryWriter          = (*Store)(nil)
	_ store.UserTokenVersionSetter    = (*Store)(nil)
	_ store.LeaseLister               = (*Store)(nil)
	_ store.FencingEpochAdvancer      = (*Store)(nil)
	_ store.RawPerfdataReader         = (*Store)(nil)
	_ store.HourlyPerfdataCopier      = (*Store)(nil)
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
	if opts.PgBouncerTransactionPool || opts.SimpleProtocol {
		cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	}

	listenCfg := cfg.ConnConfig.Copy()

	cryptoBox := opts.EncryptionBox
	if cryptoBox == nil {
		cryptoBox, err = cryptobox.FromEnv()
		if err != nil {
			return nil, fmt.Errorf("init db encryption: %w", err)
		}
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open postgres pool: %w", mapPGError(err))
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", mapPGError(err))
	}
	daysAhead := opts.PerfdataPartitionDaysAhead
	if daysAhead <= 0 {
		daysAhead = defaultPerfdataDaysAhead
	}
	managePartitions := opts.ManagePartitions == nil || *opts.ManagePartitions
	st := &Store{
		pool:               pool,
		listenCfg:          listenCfg,
		knownPartDays:      make(map[string]struct{}),
		partitionDaysAhead: daysAhead,
		crypto:             cryptoBox,
		encryptOutputs:     opts.EncryptOutputs || cryptobox.EncryptOutputsFromEnv(),
	}
	if !opts.DisableOutputCodec {
		codec, err := outputcodec.NewCodec(outputcodec.CodecOptions{})
		if err != nil {
			pool.Close()
			return nil, fmt.Errorf("init output codec: %w", err)
		}
		st.outputCodec = codec
		codec.SetLoader(st.GetOutputDictionary)
	}
	if opts.AutoMigrate {
		if err := Migrate(ctx, pool); err != nil {
			if st.outputCodec != nil {
				st.outputCodec.Close()
			}
			pool.Close()
			return nil, err
		}
		if managePartitions {
			if err := st.EnsurePerfdataPartitions(ctx, time.Now().UTC(), daysAhead); err != nil {
				if st.outputCodec != nil {
					st.outputCodec.Close()
				}
				pool.Close()
				return nil, fmt.Errorf("ensure startup perfdata partitions: %w", err)
			}
		}
		if st.outputCodec != nil {
			dicts, err := st.listRecentOutputDictionaries(ctx, outputcodec.DefaultMaxCachedDicts)
			if err != nil {
				st.outputCodec.Close()
				pool.Close()
				return nil, fmt.Errorf("load output dictionaries: %w", err)
			}
			st.outputCodec.LoadDictionaries(dicts)
			if len(dicts) > 0 {
				st.dictSyncAt = dicts[len(dicts)-1].CreatedAt
			}
		}
	} else {
		// Best-effort partition pre-creation on non-migrating replicas when enabled (advisory-locked).
		if managePartitions {
			if err := st.EnsurePerfdataPartitions(ctx, time.Now().UTC(), daysAhead); err != nil {
				slog.Warn("best-effort startup perfdata partition creation failed", "error", err)
			}
		}
		if st.outputCodec != nil {
			dicts, err := st.listRecentOutputDictionaries(ctx, outputcodec.DefaultMaxCachedDicts)
			if err != nil {
				slog.Warn("best-effort startup output dictionary load failed", "error", err)
			} else {
				st.outputCodec.LoadDictionaries(dicts)
				if len(dicts) > 0 {
					st.dictSyncAt = dicts[len(dicts)-1].CreatedAt
				}
			}
		}
	}
	if st.outputCodec != nil {
		trainCtx, trainCancel := context.WithCancel(context.WithoutCancel(ctx))
		st.trainCh = make(chan outputTrainJob, outputTrainQueueCap)
		st.trainCancel = trainCancel
		st.trainWG.Add(2)
		go st.runOutputDictTrainer(trainCtx)
		go st.runOutputDictMaintenance(trainCtx)
	}
	if err := st.verifyEncryptionConfigured(ctx); err != nil {
		st.Close()
		return nil, err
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
	for tok := range strings.FieldsSeq(trimmed) {
		if strings.HasPrefix(strings.ToLower(tok), lowerKey) {
			return true
		}
	}
	return false
}

// Pool exposes the underlying pgxpool.Pool for advanced CLI/migration tooling.
func (s *Store) Pool() *pgxpool.Pool            { return s.pool }
func (s *Store) Ping(ctx context.Context) error { return mapPGError(s.pool.Ping(ctx)) }

// inTx runs fn inside a PostgreSQL transaction, rolling back on error or panic,
// committing on success, and mapping every database/network error via mapPGError.
func (s *Store) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return mapPGError(err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()
	if err := fn(tx); err != nil {
		return mapPGError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return mapPGError(err)
	}
	committed = true
	return nil
}

// inReadOnlyTx runs fn inside a RepeatableRead read-only PostgreSQL snapshot transaction,
// always rolling back before returning and mapping every error via mapPGError.
func (s *Store) inReadOnlyTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return mapPGError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return mapPGError(fn(tx))
}

func (s *Store) encryptText(v string) (string, error) {
	return s.crypto.Encrypt(v)
}

// EncryptionEnabled reports whether at-rest AES-256-GCM encryption is active.
func (s *Store) EncryptionEnabled() bool {
	return s != nil && s.crypto.Enabled()
}
func (s *Store) Close() {
	if s.trainCancel != nil {
		s.trainCancel()
	}
	s.trainWG.Wait()
	if s.outputCodec != nil {
		s.outputCodec.Close()
	}
	if s.pool != nil {
		s.pool.Close()
	}
}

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

func escapeLikePrefix(prefix string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(prefix) + "%"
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

func clampOutboxLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 1000 {
		return 1000
	}
	return limit
}

// stripJSONNullEscapes removes JSON \u0000 escape sequences only when preceded by
// an odd number of backslashes so literal \\u0000 remains valid intact JSON.
func stripJSONNullEscapes(s string) string {
	if !strings.Contains(s, `\u0000`) {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		if s[i] != '\\' {
			sb.WriteByte(s[i])
			i++
			continue
		}
		j := i
		for j < n && s[j] == '\\' {
			j++
		}
		if (j-i)%2 == 1 && strings.HasPrefix(s[j:], "u0000") {
			sb.WriteString(s[i : j-1])
			i = j + 5
			continue
		}
		sb.WriteString(s[i:j])
		i = j
	}
	return sb.String()
}

func sanitizeNonFiniteFloatPtr(p *float64) (*float64, bool) {
	if p == nil {
		return nil, false
	}
	if math.IsNaN(*p) || math.IsInf(*p, 0) {
		return nil, true
	}
	return p, false
}

func sanitizeNonFiniteValue(v any) (any, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, true
		}
		return x, false
	case float32:
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return nil, true
		}
		return x, false
	case []domain.PerfMetric:
		var out []domain.PerfMetric
		for i, m := range x {
			valBad := math.IsNaN(m.Value) || math.IsInf(m.Value, 0)
			w, wBad := sanitizeNonFiniteFloatPtr(m.Warn)
			c, cBad := sanitizeNonFiniteFloatPtr(m.Crit)
			mn, mnBad := sanitizeNonFiniteFloatPtr(m.Min)
			mx, mxBad := sanitizeNonFiniteFloatPtr(m.Max)
			if (valBad || wBad || cBad || mnBad || mxBad) && out == nil {
				out = make([]domain.PerfMetric, len(x))
				copy(out, x)
			}
			if out != nil {
				if valBad {
					out[i].Value = 0
				}
				out[i].Warn = w
				out[i].Crit = c
				out[i].Min = mn
				out[i].Max = mx
			}
		}
		if out != nil {
			return out, true
		}
		return x, false
	case map[string]any:
		var out map[string]any
		for k, mv := range x {
			clean, changed := sanitizeNonFiniteValue(mv)
			if changed && out == nil {
				out = make(map[string]any, len(x))
				maps.Copy(out, x)
			}
			if out != nil {
				out[k] = clean
			}
		}
		if out != nil {
			return out, true
		}
		return x, false
	case []any:
		var out []any
		for i, av := range x {
			clean, changed := sanitizeNonFiniteValue(av)
			if changed && out == nil {
				out = make([]any, len(x))
				copy(out, x)
			}
			if out != nil {
				out[i] = clean
			}
		}
		if out != nil {
			return out, true
		}
		return x, false
	default:
		return v, false
	}
}

type execFunc func(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)

func mustJSON(v any, empty string) string {
	switch x := v.(type) {
	case nil:
		return empty
	case []string:
		if len(x) == 0 {
			return empty
		}
	case []int:
		if len(x) == 0 {
			return empty
		}
	case []domain.PerfMetric:
		if len(x) == 0 {
			return empty
		}
	case map[string]string:
		if len(x) == 0 {
			return empty
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		if sanitized, changed := sanitizeNonFiniteValue(v); changed {
			b, err = json.Marshal(sanitized)
		}
		if err != nil {
			return empty
		}
	}
	if string(b) == "null" {
		return empty
	}
	return stripJSONNullEscapes(string(b))
}
