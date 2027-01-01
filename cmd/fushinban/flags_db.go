// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"flag"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/database"
	"github.com/cepalle/fushinban/internal/store/memory"
)

// --- Retention, In-Memory Store & Database Flags ---

type retentionFlags struct {
	fs               *flag.FlagSet
	PerfdataDays     int
	HourlyRollupDays int
	HistoryDays      int
	NotificationDays int
	AuditDays        int
	CommentsDays     int
	OutputDictDays   int
	Interval         time.Duration
}

func addRetentionFlags(fs *flag.FlagSet) *retentionFlags {
	def := store.DefaultRetentionPolicy()
	r := &retentionFlags{fs: fs}
	fs.IntVar(&r.PerfdataDays, "retention-perfdata-days", envInt("FUSHINBAN_RETENTION_PERFDATA_DAYS", def.PerfdataDays), "days to retain raw perfdata samples")
	fs.IntVar(&r.HourlyRollupDays, "retention-rollup-days", envInt("FUSHINBAN_RETENTION_ROLLUP_DAYS", def.HourlyRollupDays), "days to retain hourly perfdata rollups")
	fs.IntVar(&r.HistoryDays, "retention-history-days", envInt("FUSHINBAN_RETENTION_HISTORY_DAYS", def.HistoryDays), "days to retain state history")
	fs.IntVar(&r.NotificationDays, "retention-notification-days", envInt("FUSHINBAN_RETENTION_NOTIFICATION_DAYS", -1), "days to retain notification history (defaults to --retention-history-days)")
	fs.IntVar(&r.AuditDays, "retention-audit-days", envInt("FUSHINBAN_RETENTION_AUDIT_DAYS", def.AuditDays), "days to retain audit logs")
	fs.IntVar(&r.CommentsDays, "retention-comments-days", envInt("FUSHINBAN_RETENTION_COMMENTS_DAYS", def.CommentsDays), "days to retain expired comments")
	fs.IntVar(&r.OutputDictDays, "retention-output-dict-days", envInt("FUSHINBAN_RETENTION_OUTPUT_DICT_DAYS", def.OutputDictDays), "days to retain unreferenced output compression dictionaries")
	fs.DurationVar(&r.Interval, "retention-interval", envDuration("FUSHINBAN_RETENTION_INTERVAL", time.Hour), "periodic retention maintenance interval")
	return r
}

func (r *retentionFlags) Policy() store.RetentionPolicy {
	notifDays := r.NotificationDays
	if notifDays < 0 {
		notifDays = r.HistoryDays
	}
	return store.RetentionPolicy{
		PerfdataDays:     r.PerfdataDays,
		HourlyRollupDays: r.HourlyRollupDays,
		HistoryDays:      r.HistoryDays,
		NotificationDays: notifDays,
		AuditDays:        r.AuditDays,
		CommentsDays:     r.CommentsDays,
		OutputDictDays:   r.OutputDictDays,
	}
}

// PolicyForStore returns the configured retention policy, defaulting to shorter
// memory-safe windows when running with the ephemeral in-memory store unless the
// operator explicitly overrode a window via CLI flag or environment variable.
func (r *retentionFlags) PolicyForStore(hasDatabase bool) store.RetentionPolicy {
	if hasDatabase {
		return r.Policy()
	}
	visited := make(map[string]bool)
	if r.fs != nil {
		r.fs.Visit(func(f *flag.Flag) {
			visited[f.Name] = true
		})
	}
	explicit := func(flagName, envKey string) bool {
		return visited[flagName] || strings.TrimSpace(os.Getenv(envKey)) != ""
	}
	mem := store.DefaultMemoryRetentionPolicy()
	if explicit("retention-perfdata-days", "FUSHINBAN_RETENTION_PERFDATA_DAYS") {
		mem.PerfdataDays = r.PerfdataDays
	}
	if explicit("retention-rollup-days", "FUSHINBAN_RETENTION_ROLLUP_DAYS") {
		mem.HourlyRollupDays = r.HourlyRollupDays
	}
	if explicit("retention-history-days", "FUSHINBAN_RETENTION_HISTORY_DAYS") {
		mem.HistoryDays = r.HistoryDays
		mem.NotificationDays = r.HistoryDays
	}
	if explicit("retention-notification-days", "FUSHINBAN_RETENTION_NOTIFICATION_DAYS") && r.NotificationDays >= 0 {
		mem.NotificationDays = r.NotificationDays
	}
	if explicit("retention-audit-days", "FUSHINBAN_RETENTION_AUDIT_DAYS") {
		mem.AuditDays = r.AuditDays
	}
	if explicit("retention-comments-days", "FUSHINBAN_RETENTION_COMMENTS_DAYS") {
		mem.CommentsDays = r.CommentsDays
	}
	if explicit("retention-output-dict-days", "FUSHINBAN_RETENTION_OUTPUT_DICT_DAYS") {
		mem.OutputDictDays = r.OutputDictDays
	}
	return mem
}

type memoryStoreFlags struct {
	AutoScale           bool
	MaxPerfdataPoints   int
	MaxHourlyBuckets    int
	MaxHistoryRows      int
	MaxNotificationRows int
	MaxAuditRows        int
	MaxOutboxRows       int
	MaxSnapshots        int
	MaxConfigRevisions  int
	MaxDiscoveryRuns    int
}

func addMemoryStoreFlags(fs *flag.FlagSet) *memoryStoreFlags {
	cfg := &memoryStoreFlags{}
	fs.BoolVar(&cfg.AutoScale, "memory-auto-scale", envBool("FUSHINBAN_MEMORY_AUTO_SCALE", true), "scale unset in-memory store caps with the memory the process may use; the defaults are for 1 GiB")
	fs.IntVar(&cfg.MaxPerfdataPoints, "memory-max-perfdata-points", envInt("FUSHINBAN_MEMORY_MAX_PERFDATA_POINTS", 0), fmt.Sprintf("max raw perfdata points in memory store (0=default %d, -1=unlimited)", memory.DefaultMaxPerfdataPoints))
	fs.IntVar(&cfg.MaxHourlyBuckets, "memory-max-hourly-buckets", envInt("FUSHINBAN_MEMORY_MAX_HOURLY_BUCKETS", 0), fmt.Sprintf("max hourly perfdata rollup buckets in memory store (0=default %d, -1=unlimited)", memory.DefaultMaxHourlyBuckets))
	fs.IntVar(&cfg.MaxHistoryRows, "memory-max-history-rows", envInt("FUSHINBAN_MEMORY_MAX_HISTORY_ROWS", 0), fmt.Sprintf("max state history rows in memory store (0=default %d, -1=unlimited)", memory.DefaultMaxHistoryRows))
	fs.IntVar(&cfg.MaxNotificationRows, "memory-max-notification-rows", envInt("FUSHINBAN_MEMORY_MAX_NOTIFICATION_ROWS", 0), fmt.Sprintf("max notification log rows in memory store (0=default %d, -1=unlimited)", memory.DefaultMaxNotificationRows))
	fs.IntVar(&cfg.MaxAuditRows, "memory-max-audit-rows", envInt("FUSHINBAN_MEMORY_MAX_AUDIT_ROWS", 0), fmt.Sprintf("max audit log rows in memory store (0=default %d, -1=unlimited)", memory.DefaultMaxAuditRows))
	fs.IntVar(&cfg.MaxOutboxRows, "memory-max-outbox-rows", envInt("FUSHINBAN_MEMORY_MAX_OUTBOX_ROWS", 0), fmt.Sprintf("max notification outbox rows in memory store (0=default %d, -1=unlimited)", memory.DefaultMaxOutboxRows))
	fs.IntVar(&cfg.MaxSnapshots, "memory-max-snapshots", envInt("FUSHINBAN_MEMORY_MAX_SNAPSHOTS", 0), fmt.Sprintf("max config snapshots in memory store (0=default %d, -1=unlimited)", memory.DefaultMaxSnapshots))
	fs.IntVar(&cfg.MaxConfigRevisions, "memory-max-config-revisions", envInt("FUSHINBAN_MEMORY_MAX_CONFIG_REVISIONS", 0), fmt.Sprintf("max config revisions in memory store (0=default %d, -1=unlimited)", memory.DefaultMaxConfigRevisions))
	fs.IntVar(&cfg.MaxDiscoveryRuns, "memory-max-discovery-runs", envInt("FUSHINBAN_MEMORY_MAX_DISCOVERY_RUNS", 0), fmt.Sprintf("max discovery runs in memory store (0=default %d, -1=unlimited)", memory.DefaultMaxDiscoveryRuns))
	return cfg
}

func (c *memoryStoreFlags) validate() error {
	if c == nil {
		return nil
	}
	checks := []struct {
		flag string
		val  int
	}{
		{"--memory-max-perfdata-points", c.MaxPerfdataPoints},
		{"--memory-max-hourly-buckets", c.MaxHourlyBuckets},
		{"--memory-max-history-rows", c.MaxHistoryRows},
		{"--memory-max-notification-rows", c.MaxNotificationRows},
		{"--memory-max-audit-rows", c.MaxAuditRows},
		{"--memory-max-outbox-rows", c.MaxOutboxRows},
		{"--memory-max-snapshots", c.MaxSnapshots},
		{"--memory-max-config-revisions", c.MaxConfigRevisions},
		{"--memory-max-discovery-runs", c.MaxDiscoveryRuns},
	}
	for _, chk := range checks {
		if chk.val < -1 {
			return fmt.Errorf("invalid %s %d: must be >= -1 (0=default, -1=unlimited)", chk.flag, chk.val)
		}
	}
	return nil
}

func (c *memoryStoreFlags) options(disableOutputCodec bool, memLimitBytes int64) (memory.Options, bool, error) {
	if err := c.validate(); err != nil {
		return memory.Options{}, false, err
	}
	opts := memory.Options{DisableOutputCodec: disableOutputCodec}
	autoScale := true
	if c != nil {
		autoScale = c.AutoScale
		opts.MaxPerfdataPoints = c.MaxPerfdataPoints
		opts.MaxHourlyBuckets = c.MaxHourlyBuckets
		opts.MaxHistoryRows = c.MaxHistoryRows
		opts.MaxNotificationRows = c.MaxNotificationRows
		opts.MaxAuditRows = c.MaxAuditRows
		opts.MaxOutboxRows = c.MaxOutboxRows
		opts.MaxSnapshots = c.MaxSnapshots
		opts.MaxConfigRevisions = c.MaxConfigRevisions
		opts.MaxDiscoveryRuns = c.MaxDiscoveryRuns
	}
	if !autoScale {
		memLimitBytes = 0
	}
	resolved, scaled := opts.WithDefaultsForMemoryLimit(memLimitBytes)
	return resolved, scaled, nil
}

type dbRoleDefaults struct {
	MaxConns         int32
	MinConns         int32
	ManagePartitions bool
}

var (
	dbRoleArbiter   = dbRoleDefaults{MaxConns: 4, MinConns: 1, ManagePartitions: false}
	dbRoleScheduler = dbRoleDefaults{MaxConns: 6, MinConns: 1, ManagePartitions: false}
	dbRoleBroker    = dbRoleDefaults{MaxConns: 16, MinConns: 4, ManagePartitions: true}
	dbRoleAllInOne  = dbRoleDefaults{MaxConns: 0, MinConns: 0, ManagePartitions: true}
)

const databaseURLUsage = "URL of the database: postgres://, mysql://, mariadb://, mongodb://, oracle:// or, for all-in-one, sqlite:/path/to/file"

type dbFlags struct {
	DatabaseURL              string
	AutoMigrate              bool
	MaxConns                 int
	MinConns                 int
	PgBouncerTransactionPool bool
}

func addDBFlags(fs *flag.FlagSet, defaultAutoMigrate bool) *dbFlags {
	cfg := &dbFlags{}
	fs.StringVar(&cfg.DatabaseURL, "database-url", envStr("FUSHINBAN_DATABASE_URL", ""), databaseURLUsage)
	fs.BoolVar(&cfg.AutoMigrate, "auto-migrate", envBool("FUSHINBAN_AUTO_MIGRATE", defaultAutoMigrate), "create and update the tables of the database on startup")
	fs.IntVar(&cfg.MaxConns, "db-max-conns", envInt("FUSHINBAN_DB_MAX_CONNS", 0), "most connections to the database at once (0=default of the role, or pool_max_conns of a PostgreSQL URL)")
	fs.IntVar(&cfg.MinConns, "db-min-conns", envInt("FUSHINBAN_DB_MIN_CONNS", 0), "connections to PostgreSQL kept open (0=default of the role, or pool_min_conns of the URL)")
	fs.BoolVar(&cfg.PgBouncerTransactionPool, "db-pgbouncer-tx-pool", envBool("FUSHINBAN_DB_PGBOUNCER_TX_POOL", false), "enable pgx simple protocol mode for PgBouncer transaction pooling")
	return cfg
}

func (c *dbFlags) openOptions(defaults dbRoleDefaults, disableOutputCodec bool) (database.Options, error) {
	if c.MaxConns < 0 || c.MaxConns > math.MaxInt32 {
		return database.Options{}, fmt.Errorf("invalid --db-max-conns %d: must be between 0 and %d", c.MaxConns, math.MaxInt32)
	}
	if c.MinConns < 0 || c.MinConns > math.MaxInt32 {
		return database.Options{}, fmt.Errorf("invalid --db-min-conns %d: must be between 0 and %d", c.MinConns, math.MaxInt32)
	}
	maxConns := defaults.MaxConns
	if c.MaxConns > 0 {
		maxConns = int32(c.MaxConns)
	}
	minConns := defaults.MinConns
	if c.MinConns > 0 {
		minConns = int32(c.MinConns)
	}
	if maxConns > 0 && minConns > maxConns {
		minConns = maxConns
	}
	return database.Options{
		AutoMigrate:              c.AutoMigrate,
		MaxConns:                 maxConns,
		MinConns:                 minConns,
		DisableOutputCodec:       disableOutputCodec,
		ManagePartitions:         new(defaults.ManagePartitions),
		PgBouncerTransactionPool: c.PgBouncerTransactionPool,
	}, nil
}
