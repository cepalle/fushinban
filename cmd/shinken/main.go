// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/cepalle/shinken-go/internal/api"
	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/daemon/arbiter"
	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/daemon/cluster"
	"github.com/cepalle/shinken-go/internal/daemon/poller"
	"github.com/cepalle/shinken-go/internal/daemon/reactionner"
	"github.com/cepalle/shinken-go/internal/daemon/receiver"
	"github.com/cepalle/shinken-go/internal/daemon/scheduler"
	"github.com/cepalle/shinken-go/internal/discovery"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/livestatus"
	"github.com/cepalle/shinken-go/internal/migration"
	"github.com/cepalle/shinken-go/internal/netguard"
	"github.com/cepalle/shinken-go/internal/nsca"
	"github.com/cepalle/shinken-go/internal/packs"
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/plugins"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
	"github.com/cepalle/shinken-go/internal/store/postgres"
)

// version is injected at build time via -ldflags "-X main.version=...".
var version = "dev"

const (
	defaultShutdownTimeout = 5 * time.Second
	defaultAdminPassword   = "shinken-admin"
	defaultLivestatusAddr  = "127.0.0.1:6557"
)

type usageError struct {
	err error
}

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

func newUsageError(format string, args ...any) error {
	return usageError{err: fmt.Errorf(format, args...)}
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		var uErr usageError
		if errors.As(err, &uErr) {
			os.Exit(2)
		}
		slog.Default().Error("fatal error", "err", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	globalFS := newFlagSet("shinken", stderr)
	globalFS.Usage = func() { printUsage(stderr) }
	logDefaults := addLogFlags(globalFS, envStr("SHINKEN_LOG_FORMAT", "text"), envStr("SHINKEN_LOG_LEVEL", "info"))
	if err := globalFS.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return usageError{err: err}
	}

	rest := globalFS.Args()
	if len(rest) == 0 {
		printUsage(stderr)
		return newUsageError("missing subcommand")
	}

	sub := rest[0]
	subArgs := rest[1:]

	switch sub {
	case "all-in-one":
		return runAllInOne(subArgs, *logDefaults, stdout, stderr)
	case "arbiter":
		return runArbiter(subArgs, *logDefaults, stdout, stderr)
	case "scheduler":
		return runScheduler(subArgs, *logDefaults, stdout, stderr)
	case "poller":
		return runPoller(subArgs, *logDefaults, stdout, stderr)
	case "reactionner":
		return runReactionner(subArgs, *logDefaults, stdout, stderr)
	case "receiver":
		return runReceiver(subArgs, *logDefaults, stdout, stderr)
	case "broker":
		return runBroker(subArgs, *logDefaults, stdout, stderr)
	case "check-config":
		return runCheckConfig(subArgs, stdout, stderr)
	case "migrate-config":
		return runMigrateConfig(subArgs, stdout, stderr)
	case "import-legacy-data":
		return runImportLegacyData(subArgs, *logDefaults, stdout, stderr)
	case "discover":
		return runDiscover(subArgs, stdout, stderr)
	case "packs":
		return runPacks(subArgs, stdout, stderr)
	case "migrate":
		return runMigrate(subArgs, *logDefaults, stdout, stderr)
	case "version":
		return runVersion(subArgs, stdout, stderr)
	case "help":
		if len(subArgs) > 0 {
			err := newUsageError("unexpected positional argument(s) for help: %s", strings.Join(subArgs, " "))
			fmt.Fprintln(stderr, err)
			return err
		}
		printUsage(stdout)
		return nil
	default:
		err := newUsageError("unknown subcommand %q", sub)
		fmt.Fprintf(stderr, "%v\n\n", err)
		printUsage(stderr)
		return err
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `shinken-go — Distributed monitoring framework (clean-room Go rewrite)

Usage:
  shinken [--log-format text|json] [--log-level debug|info|warn|error] <subcommand> [flags]

Subcommands:
  all-in-one         Run all 6 daemons + HTTP API + TCP Livestatus in one process (real loopback RPC)
  arbiter            Run Arbiter daemon (config compiler, dispatch, failover, hot reload)
  scheduler          Run Scheduler daemon (scheduling queues, FSM, bp_rule, impact graph)
  poller             Run Poller daemon (concurrent check execution workers)
  reactionner        Run Reactionner daemon (alert notification & event handler dispatcher)
  receiver           Run Receiver daemon (passive check & command ingestion)
  broker             Run Broker daemon (brok persistence, SSE stream, HTTP API, TCP Livestatus)
  check-config       Validate Nagios/Shinken configuration directory and print summary
  migrate-config     Auto-convert legacy Shinken 2.x / Nagios 3/4 .cfg directory into canonical Shinken-Go config
  import-legacy-data Import legacy retention.dat/status.dat, nagios.log archives, and perfdata logs into PostgreSQL
  discover           Scan network targets for open services and generate Nagios/Shinken .cfg
  packs              List or install built-in monitoring packs into a config directory
  migrate            Apply embedded PostgreSQL schema migrations
  version            Print version`)
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func parseFlagsNoPositional(fs *flag.FlagSet, args []string, stderr io.Writer) (helpShown bool, err error) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return true, nil
		}
		return false, usageError{err: err}
	}
	if fs.NArg() > 0 {
		err := newUsageError("unexpected positional argument(s) for %s: %s", fs.Name(), strings.Join(fs.Args(), " "))
		fmt.Fprintln(stderr, err)
		return false, err
	}
	return false, nil
}

func envStr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envStrAllowEmpty(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return strings.TrimSpace(v)
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	if v := strings.ToLower(strings.TrimSpace(os.Getenv(key))); v != "" {
		return v == "1" || v == "true" || v == "yes"
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return fallback
}

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// --- Structured Logging ---

type logFlags struct {
	Format string
	Level  string
}

func addLogFlags(fs *flag.FlagSet, defaultFormat, defaultLevel string) *logFlags {
	cfg := &logFlags{}
	fs.StringVar(&cfg.Format, "log-format", defaultFormat, "log output format: text | json (env: SHINKEN_LOG_FORMAT)")
	fs.StringVar(&cfg.Level, "log-level", defaultLevel, "log verbosity: debug | info | warn | error (env: SHINKEN_LOG_LEVEL)")
	return cfg
}

func buildLogger(format, level string, out io.Writer) (*slog.Logger, error) {
	if out == nil {
		out = io.Discard
	}
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "", "info":
		lvl = slog.LevelInfo
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		return nil, fmt.Errorf("invalid log level %q (expected debug, info, warn, or error)", level)
	}

	opts := &slog.HandlerOptions{Level: lvl}
	var handler slog.Handler
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "text":
		handler = slog.NewTextHandler(out, opts)
	case "json":
		handler = slog.NewJSONHandler(out, opts)
	default:
		return nil, fmt.Errorf("invalid log format %q (expected text or json)", format)
	}
	return slog.New(handler), nil
}

// --- Unified Declarative Flag Helpers ---

func addTLSFlags(fs *flag.FlagSet) *rpc.TLSConfig {
	cfg := &rpc.TLSConfig{}
	fs.StringVar(&cfg.CertFile, "rpc-tls-cert", envStr("SHINKEN_RPC_TLS_CERT", ""), "path to inter-daemon RPC TLS certificate PEM")
	fs.StringVar(&cfg.KeyFile, "rpc-tls-key", envStr("SHINKEN_RPC_TLS_KEY", ""), "path to inter-daemon RPC TLS private key PEM")
	fs.StringVar(&cfg.CAFile, "rpc-tls-ca", envStr("SHINKEN_RPC_TLS_CA", ""), "path to inter-daemon RPC TLS CA PEM (enables mTLS when set)")
	return cfg
}

type rpcSecurityFlags struct {
	Token            string
	TLS              *rpc.TLSConfig
	DevMode          bool
	AllowInsecureRPC bool
}

func addRPCSecurityFlags(fs *flag.FlagSet) *rpcSecurityFlags {
	cfg := &rpcSecurityFlags{
		TLS: addTLSFlags(fs),
	}
	fs.StringVar(&cfg.Token, "token", envStr("SHINKEN_RPC_TOKEN", ""), "shared inter-daemon RPC token")
	fs.BoolVar(&cfg.DevMode, "dev-mode", envBool("SHINKEN_DEV_MODE", false), "enable development mode (relaxes production security checks)")
	fs.BoolVar(&cfg.AllowInsecureRPC, "allow-insecure-rpc", envBool("SHINKEN_ALLOW_INSECURE_RPC", false), "allow unauthenticated RPC on non-loopback addresses (unsafe in production)")
	return cfg
}

type apiFlags struct {
	Addr                  string
	TLSCert               string
	TLSKey                string
	CORSOrigins           string
	TrustedProxies        string
	DevMode               bool
	AllowInsecureRPC      bool
	AllowInsecureCookies  bool
	MetricsToken          string
	ProtectMetrics        bool
	JWTSecret             string
	AdminUser             string
	AdminPassword         string
	OIDCIssuerURL         string
	OIDCClientID          string
	OIDCClientSecret      string
	OIDCRedirectURL       string
	OIDCScopes            string
	OIDCAdminGroups       string
	OIDCOperatorGroups    string
	OIDCDefaultRole       string
	OIDCDisplayName       string
	OIDCAllowInsecureHTTP bool
	PacksDir              string
	DiscoveryAllowedCIDRs string
}

func addAPIFlags(fs *flag.FlagSet) *apiFlags {
	cfg := &apiFlags{}
	fs.StringVar(&cfg.Addr, "api-addr", envStr("SHINKEN_API_ADDR", ":8090"), "public HTTP API listen address")
	fs.StringVar(&cfg.TLSCert, "api-tls-cert", envStr("SHINKEN_API_TLS_CERT", ""), "path to public API TLS certificate PEM")
	fs.StringVar(&cfg.TLSKey, "api-tls-key", envStr("SHINKEN_API_TLS_KEY", ""), "path to public API TLS private key PEM")
	fs.StringVar(&cfg.CORSOrigins, "cors-origins", envStr("SHINKEN_CORS_ORIGINS", ""), "comma-separated allowed CORS origins")
	fs.StringVar(&cfg.TrustedProxies, "trusted-proxies", envStr("SHINKEN_TRUSTED_PROXIES", ""), "comma-separated trusted reverse-proxy CIDRs or IPs")
	fs.BoolVar(&cfg.DevMode, "dev-mode", envBool("SHINKEN_DEV_MODE", false), "enable development mode (relaxes JWT secret, cookie, and RPC checks)")
	fs.BoolVar(&cfg.AllowInsecureRPC, "allow-insecure-rpc", envBool("SHINKEN_ALLOW_INSECURE_RPC", false), "allow unauthenticated RPC on non-loopback addresses (unsafe in production)")
	fs.BoolVar(&cfg.AllowInsecureCookies, "allow-insecure-cookies", envBool("SHINKEN_ALLOW_INSECURE_COOKIES", false), "omit Secure attribute on session/OIDC cookies (auto-enabled with --dev-mode)")
	fs.StringVar(&cfg.MetricsToken, "metrics-token", envStr("SHINKEN_METRICS_TOKEN", ""), "bearer/X-Metrics-Token secret required for GET /metrics")
	fs.BoolVar(&cfg.ProtectMetrics, "protect-metrics", envBool("SHINKEN_PROTECT_METRICS", false), "require authentication for GET /metrics")
	fs.StringVar(&cfg.JWTSecret, "jwt-secret", envStr("SHINKEN_JWT_SECRET", ""), "JWT signing secret (>=32 bytes required unless --dev-mode)")
	fs.StringVar(&cfg.AdminUser, "admin-user", envStr("SHINKEN_ADMIN_USER", "admin"), "initial admin username")
	fs.StringVar(&cfg.AdminPassword, "admin-password", envStr("SHINKEN_ADMIN_PASSWORD", defaultAdminPassword), "initial admin password")
	fs.StringVar(&cfg.OIDCIssuerURL, "oidc-issuer-url", envStr("SHINKEN_OIDC_ISSUER_URL", ""), "OIDC provider issuer URL")
	fs.StringVar(&cfg.OIDCClientID, "oidc-client-id", envStr("SHINKEN_OIDC_CLIENT_ID", ""), "OIDC client ID")
	fs.StringVar(&cfg.OIDCClientSecret, "oidc-client-secret", envStr("SHINKEN_OIDC_CLIENT_SECRET", ""), "OIDC client secret")
	fs.StringVar(&cfg.OIDCRedirectURL, "oidc-redirect-url", envStr("SHINKEN_OIDC_REDIRECT_URL", ""), "OIDC callback redirect URL")
	fs.StringVar(&cfg.OIDCScopes, "oidc-scopes", envStr("SHINKEN_OIDC_SCOPES", ""), "OIDC scopes (default: openid profile email groups)")
	fs.StringVar(&cfg.OIDCAdminGroups, "oidc-admin-groups", envStr("SHINKEN_OIDC_ADMIN_GROUPS", ""), "comma-separated OIDC groups mapped to admin role")
	fs.StringVar(&cfg.OIDCOperatorGroups, "oidc-operator-groups", envStr("SHINKEN_OIDC_OPERATOR_GROUPS", ""), "comma-separated OIDC groups mapped to operator role")
	fs.StringVar(&cfg.OIDCDefaultRole, "oidc-default-role", envStr("SHINKEN_OIDC_DEFAULT_ROLE", ""), "default role for OIDC users without matching groups")
	fs.StringVar(&cfg.OIDCDisplayName, "oidc-display-name", envStr("SHINKEN_OIDC_DISPLAY_NAME", ""), "OIDC provider display name in login UI")
	fs.BoolVar(&cfg.OIDCAllowInsecureHTTP, "oidc-allow-insecure-http", envBool("SHINKEN_OIDC_ALLOW_INSECURE_HTTP", false), "allow http:// OIDC provider endpoints (development only)")
	fs.StringVar(&cfg.PacksDir, "packs-dir", envStr("SHINKEN_PACKS_DIR", ""), "optional directory of custom monitoring packs overlaid onto built-in packs")
	fs.StringVar(&cfg.DiscoveryAllowedCIDRs, "discovery-allowed-cidrs", envStr("SHINKEN_DISCOVERY_ALLOWED_CIDRS", ""), "comma-separated CIDRs permitted for API network discovery scans")
	return cfg
}

func (c *apiFlags) effectiveAllowInsecureCookies() bool {
	return c.AllowInsecureCookies || c.DevMode
}

func (c *apiFlags) oidcConfig() *api.OIDCConfig {
	return &api.OIDCConfig{
		IssuerURL:            c.OIDCIssuerURL,
		ClientID:             c.OIDCClientID,
		ClientSecret:         c.OIDCClientSecret,
		RedirectURL:          c.OIDCRedirectURL,
		Scopes:               c.OIDCScopes,
		AdminGroups:          splitCSV(c.OIDCAdminGroups),
		OperatorGroups:       splitCSV(c.OIDCOperatorGroups),
		DefaultRole:          c.OIDCDefaultRole,
		DisplayName:          c.OIDCDisplayName,
		AllowInsecureHTTP:    c.OIDCAllowInsecureHTTP,
		AllowInsecureCookies: c.effectiveAllowInsecureCookies(),
	}
}

func (c *apiFlags) validateAndPrepare(logger *slog.Logger) ([]netip.Prefix, *tls.Config, *packs.Registry, error) {
	if err := api.ValidateSecret(c.JWTSecret, c.DevMode); err != nil {
		return nil, nil, nil, fmt.Errorf("invalid JWT secret: %w (set --jwt-secret / SHINKEN_JWT_SECRET >=32 bytes or pass --dev-mode for local development)", err)
	}
	apiTLS, err := prepareOptionalServerTLS(c.TLSCert, c.TLSKey, "", "api")
	if err != nil {
		return nil, nil, nil, err
	}
	trustedProxies, err := netguard.ParseCIDRs(c.TrustedProxies)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse --trusted-proxies: %w", err)
	}
	var packReg *packs.Registry
	if strings.TrimSpace(c.PacksDir) != "" {
		packReg, err = loadPacksRegistry(c.PacksDir)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("load --packs-dir %q: %w", c.PacksDir, err)
		}
		if logger != nil {
			logger.Info("loaded monitoring packs overlay", "packs_dir", c.PacksDir, "packs_total", len(packReg.List()))
		}
	}
	return trustedProxies, apiTLS, packReg, nil
}

func (c *apiFlags) buildServer(brk api.BrokerBackend, st store.Store, trustedProxies []netip.Prefix, packReg *packs.Registry, logger *slog.Logger) *api.Server {
	var discoveryPolicy *netguard.Policy
	if strings.TrimSpace(c.DiscoveryAllowedCIDRs) != "" {
		if cidrs, err := netguard.ParseCIDRs(c.DiscoveryAllowedCIDRs); err == nil {
			p := netguard.DefaultStrictPolicy()
			p.AllowedCIDRs = cidrs
			discoveryPolicy = &p
		} else {
			logger.Warn("invalid SHINKEN_DISCOVERY_ALLOWED_CIDRS ignored", "err", err)
		}
	} else if c.DevMode {
		p := netguard.DefaultStrictPolicy()
		p.AllowLoopback = true
		p.AllowPrivate = true
		discoveryPolicy = &p
	}

	return api.NewServer(api.Options{
		Broker:               brk,
		Store:                st,
		Packs:                packReg,
		JWTSecret:            c.JWTSecret,
		CORSOrigins:          splitCSV(c.CORSOrigins),
		TrustedProxies:       trustedProxies,
		DiscoveryPolicy:      discoveryPolicy,
		MetricsToken:         c.MetricsToken,
		ProtectMetrics:       c.ProtectMetrics,
		AllowInsecureCookies: c.effectiveAllowInsecureCookies(),
		OIDC:                 c.oidcConfig(),
		Logger:               logger,
	})
}

func (c *apiFlags) seedAdmin(ctx context.Context, srv *api.Server, st store.AuthStore, logger *slog.Logger) error {
	if err := srv.Auth().SeedDefaultAdmin(ctx, st, c.AdminUser, c.AdminPassword); err != nil {
		return fmt.Errorf("seed default admin: %w", err)
	}
	if strings.TrimSpace(c.AdminPassword) == "" || c.AdminPassword == defaultAdminPassword {
		logger.Warn("default admin password in use; change SHINKEN_ADMIN_PASSWORD in production", "username", c.AdminUser)
	}
	return nil
}

type retentionFlags struct {
	PerfdataDays     int
	HourlyRollupDays int
	HistoryDays      int
	NotificationDays int
	AuditDays        int
	Interval         time.Duration
}

func addRetentionFlags(fs *flag.FlagSet) *retentionFlags {
	def := store.DefaultRetentionPolicy()
	r := &retentionFlags{}
	fs.IntVar(&r.PerfdataDays, "retention-perfdata-days", envInt("SHINKEN_RETENTION_PERFDATA_DAYS", def.PerfdataDays), "days to retain raw perfdata samples")
	fs.IntVar(&r.HourlyRollupDays, "retention-rollup-days", envInt("SHINKEN_RETENTION_ROLLUP_DAYS", def.HourlyRollupDays), "days to retain hourly perfdata rollups")
	fs.IntVar(&r.HistoryDays, "retention-history-days", envInt("SHINKEN_RETENTION_HISTORY_DAYS", def.HistoryDays), "days to retain state history")
	fs.IntVar(&r.NotificationDays, "retention-notification-days", envInt("SHINKEN_RETENTION_NOTIFICATION_DAYS", -1), "days to retain notification history (defaults to --retention-history-days)")
	fs.IntVar(&r.AuditDays, "retention-audit-days", envInt("SHINKEN_RETENTION_AUDIT_DAYS", def.AuditDays), "days to retain audit logs")
	fs.DurationVar(&r.Interval, "retention-interval", envDuration("SHINKEN_RETENTION_INTERVAL", time.Hour), "periodic retention maintenance interval")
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
	}
}

type dbFlags struct {
	DatabaseURL string
	AutoMigrate bool
}

func addDBFlags(fs *flag.FlagSet, defaultAutoMigrate bool) *dbFlags {
	cfg := &dbFlags{}
	fs.StringVar(&cfg.DatabaseURL, "database-url", envStr("SHINKEN_DATABASE_URL", ""), "PostgreSQL connection string")
	fs.BoolVar(&cfg.AutoMigrate, "auto-migrate", envBool("SHINKEN_AUTO_MIGRATE", defaultAutoMigrate), "automatically apply embedded PostgreSQL migrations on startup")
	return cfg
}

type livestatusFlags struct {
	Addr         string
	AllowedCIDRs string
	TLSCert      string
	TLSKey       string
	TLSCA        string
}

func addLivestatusFlags(fs *flag.FlagSet) *livestatusFlags {
	cfg := &livestatusFlags{}
	fs.StringVar(&cfg.Addr, "livestatus-addr", envStrAllowEmpty("SHINKEN_LIVESTATUS_ADDR", defaultLivestatusAddr), "TCP Livestatus listen address (empty disables)")
	fs.StringVar(&cfg.AllowedCIDRs, "livestatus-allowed-cidrs", envStr("SHINKEN_LIVESTATUS_ALLOWED_CIDRS", ""), "comma-separated CIDR prefixes/IPs allowed to connect to TCP Livestatus")
	fs.StringVar(&cfg.TLSCert, "livestatus-tls-cert", envStr("SHINKEN_LIVESTATUS_TLS_CERT", ""), "path to TCP Livestatus TLS certificate PEM")
	fs.StringVar(&cfg.TLSKey, "livestatus-tls-key", envStr("SHINKEN_LIVESTATUS_TLS_KEY", ""), "path to TCP Livestatus TLS private key PEM")
	fs.StringVar(&cfg.TLSCA, "livestatus-tls-ca", envStr("SHINKEN_LIVESTATUS_TLS_CA", ""), "path to TCP Livestatus client CA PEM (enables mTLS when set)")
	return cfg
}

func (c *livestatusFlags) prepare() (allowedCIDRs []netip.Prefix, tlsCfg *tls.Config, err error) {
	if strings.TrimSpace(c.Addr) == "" {
		return nil, nil, nil
	}
	allowedCIDRs, err = netguard.ParseCIDRs(c.AllowedCIDRs)
	if err != nil {
		return nil, nil, fmt.Errorf("parse --livestatus-allowed-cidrs: %w", err)
	}
	tlsCfg, err = prepareOptionalServerTLS(c.TLSCert, c.TLSKey, c.TLSCA, "livestatus")
	if err != nil {
		return nil, nil, err
	}
	return allowedCIDRs, tlsCfg, nil
}

type nscaFlags struct {
	Addr       string
	Password   string
	Encryption int
	TLSCert    string
	TLSKey     string
}

func addNSCAFlags(fs *flag.FlagSet) *nscaFlags {
	cfg := &nscaFlags{}
	fs.StringVar(&cfg.Addr, "nsca-addr", envStrAllowEmpty("SHINKEN_NSCA_ADDR", ":5667"), "NSCA v3 TCP listen address (empty disables)")
	fs.StringVar(&cfg.Password, "nsca-password", envStr("SHINKEN_NSCA_PASSWORD", ""), "NSCA v3 shared password")
	fs.IntVar(&cfg.Encryption, "nsca-encryption", envInt("SHINKEN_NSCA_ENCRYPTION", -1), "NSCA v3 encryption mode (0=none, 1=XOR; default 1 when password set else 0)")
	fs.StringVar(&cfg.TLSCert, "nsca-tls-cert", envStr("SHINKEN_NSCA_TLS_CERT", ""), "path to NSCA v3 TLS certificate PEM")
	fs.StringVar(&cfg.TLSKey, "nsca-tls-key", envStr("SHINKEN_NSCA_TLS_KEY", ""), "path to NSCA v3 TLS private key PEM")
	return cfg
}

func (c *nscaFlags) prepareTLS() (*tls.Config, error) {
	return prepareOptionalServerTLS(c.TLSCert, c.TLSKey, "", "nsca")
}

func resolveNSCAEncryption(flagVal int, password string) int {
	if flagVal >= 0 {
		return flagVal
	}
	if password != "" {
		return nsca.EncryptXOR
	}
	return nsca.EncryptNone
}

func loadPacksRegistry(packsDir string) (*packs.Registry, error) {
	reg, err := packs.NewEmbeddedRegistry()
	if err != nil {
		return nil, err
	}
	if dir := strings.TrimSpace(packsDir); dir != "" {
		if err := reg.LoadDir(dir); err != nil {
			return nil, err
		}
	}
	return reg, nil
}

// --- Security & TLS Helpers ---

func prepareServerTLS(tlsCfg rpc.TLSConfig) (*tls.Config, error) {
	if !tlsCfg.Enabled() {
		return nil, nil
	}
	return tlsCfg.ServerTLSConfig()
}

func prepareOptionalServerTLS(certFile, keyFile, caFile, component string) (*tls.Config, error) {
	certFile = strings.TrimSpace(certFile)
	keyFile = strings.TrimSpace(keyFile)
	caFile = strings.TrimSpace(caFile)
	if certFile == "" && keyFile == "" && caFile == "" {
		return nil, nil
	}
	if certFile == "" || keyFile == "" {
		return nil, fmt.Errorf("both --%s-tls-cert and --%s-tls-key must be provided together", component, component)
	}
	cfg, err := rpc.TLSConfig{CertFile: certFile, KeyFile: keyFile, CAFile: caFile}.ServerTLSConfig()
	if err != nil {
		return nil, fmt.Errorf("init %s TLS: %w", component, err)
	}
	return cfg, nil
}

func isLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	host = strings.TrimSpace(host)
	if host == "" || host == "0.0.0.0" || host == "::" || host == "*" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return ip.Unmap().IsLoopback()
}

func validateRPCSecurity(listenAddr, token string, tlsCfg rpc.TLSConfig, allowInsecureRPC, devMode bool, logger *slog.Logger) error {
	if isLoopbackListenAddr(listenAddr) {
		return nil
	}
	if strings.TrimSpace(token) != "" {
		return nil
	}
	if strings.TrimSpace(tlsCfg.CAFile) != "" {
		return nil
	}
	if allowInsecureRPC || devMode {
		if logger != nil {
			logger.Warn("starting non-loopback RPC listener without token or mTLS CA (explicitly permitted)",
				"addr", listenAddr, "allow_insecure_rpc", allowInsecureRPC, "dev_mode", devMode)
		}
		return nil
	}
	return fmt.Errorf("refusing to start RPC listener on non-loopback address %q without SHINKEN_RPC_TOKEN (--token) or mTLS CA (--rpc-tls-ca); set a token, configure mTLS, or pass --allow-insecure-rpc / --dev-mode", listenAddr)
}

// --- Hardened HTTP Server & Ordered Graceful Shutdown ---

func newHTTPServer(addr string, handler http.Handler, tlsCfg *tls.Config, isSSE bool) *http.Server {
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	if !isSSE {
		srv.WriteTimeout = 60 * time.Second
	}
	return srv
}

func shutdownServersConcurrently(timeout time.Duration, srvs ...*http.Server) {
	if timeout <= 0 {
		timeout = defaultShutdownTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var wg sync.WaitGroup
	for _, srv := range srvs {
		if srv == nil {
			continue
		}
		s := srv
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Shutdown(ctx); err != nil {
				_ = s.Close()
			}
		}()
	}
	wg.Wait()
}

func serveHTTPOnListener(srv *http.Server, ln net.Listener) error {
	var err error
	if srv.TLSConfig != nil {
		err = srv.ServeTLS(ln, "", "")
	} else {
		err = srv.Serve(ln)
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type managedHTTPServer struct {
	srv      *http.Server
	ln       net.Listener
	onListen func()
}

type managedAuxListener struct {
	run func(ctx context.Context) error
}

// runOrderedLifecycle coordinates startup and deterministic 2-phase shutdown
// (with caller-deferred DB/resource cleanup running strictly as Phase 3):
//
//	Phase 1: Stop all public HTTP/RPC listeners concurrently (with Close fallback)
//	         and stop auxiliary TCP listeners (Livestatus, NSCA TLS).
//	Phase 2: Cancel daemonCtx and wait for daemon loops, in-flight drains, and
//	         distributed lease releases to complete cleanly.
func runOrderedLifecycle(
	sigCtx context.Context,
	httpServers []managedHTTPServer,
	auxListeners []managedAuxListener,
	daemonRun func(context.Context) error,
	shutdownTimeout time.Duration,
) error {
	runCtx, cancelRun := context.WithCancel(sigCtx)
	defer cancelRun()

	auxCtx, cancelAux := context.WithCancel(context.Background())
	defer cancelAux()

	daemonCtx, cancelDaemon := context.WithCancel(context.Background())
	defer cancelDaemon()

	var (
		errMu    sync.Mutex
		firstErr error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
		cancelRun()
	}

	var daemonWG sync.WaitGroup
	if daemonRun != nil {
		daemonWG.Add(1)
		go func() {
			defer daemonWG.Done()
			if err := daemonRun(daemonCtx); err != nil {
				recordErr(err)
			}
		}()
	}

	var srvWG sync.WaitGroup
	srvs := make([]*http.Server, 0, len(httpServers))
	for _, item := range httpServers {
		if item.srv == nil || item.ln == nil {
			continue
		}
		srvs = append(srvs, item.srv)
		it := item
		srvWG.Add(1)
		go func() {
			defer srvWG.Done()
			if it.onListen != nil {
				it.onListen()
			}
			if err := serveHTTPOnListener(it.srv, it.ln); err != nil {
				recordErr(err)
			}
		}()
	}

	for _, aux := range auxListeners {
		if aux.run == nil {
			continue
		}
		a := aux
		srvWG.Add(1)
		go func() {
			defer srvWG.Done()
			if err := a.run(auxCtx); err != nil {
				recordErr(err)
			}
		}()
	}

	<-runCtx.Done()

	// Phase 1: Stop public HTTP/RPC and auxiliary TCP listeners concurrently.
	cancelAux()
	shutdownServersConcurrently(shutdownTimeout, srvs...)
	srvWG.Wait()

	// Phase 2: Cancel daemon background loops and wait for graceful drain & lease release.
	cancelDaemon()
	daemonWG.Wait()

	errMu.Lock()
	defer errMu.Unlock()
	return firstErr
}

// --- Store Opening Helpers ---

func openStoreWithOptions(ctx context.Context, cfg dbFlags, logger *slog.Logger) (store.Store, error) {
	if strings.TrimSpace(cfg.DatabaseURL) == "" {
		logger.Warn("SHINKEN_DATABASE_URL is empty; running with ephemeral in-memory store")
		return memory.New(), nil
	}
	return openPostgresWithRetry(ctx, cfg.DatabaseURL, cfg.AutoMigrate, logger)
}

func openPostgresWithRetry(ctx context.Context, dbURL string, autoMigrate bool, logger *slog.Logger) (*postgres.Store, error) {
	var lastErr error
	for attempt := range 15 {
		st, err := postgres.OpenWithOptions(ctx, dbURL, postgres.OpenOptions{AutoMigrate: autoMigrate})
		if err == nil {
			logger.Info("connected to PostgreSQL", "auto_migrate", autoMigrate)
			return st, nil
		}
		lastErr = err
		logger.Warn("waiting for PostgreSQL", "attempt", attempt+1, "err", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil, lastErr
}

func listenTCP(ctx context.Context, addr string) (net.Listener, error) {
	return (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
}

func buildTLSNSCAAuxListener(ctx context.Context, nscaCfg *nscaFlags, nscaTLS *tls.Config, submitPassive func(context.Context, rpc.PassiveCheckRequest) error, logger *slog.Logger) (managedAuxListener, net.Listener, error) {
	ln, err := listenTCP(ctx, nscaCfg.Addr)
	if err != nil {
		return managedAuxListener{}, nil, fmt.Errorf("listen NSCA TLS %s: %w", nscaCfg.Addr, err)
	}
	enc := resolveNSCAEncryption(nscaCfg.Encryption, nscaCfg.Password)
	srv := nsca.NewServer(nsca.Options{
		ListenAddr: nscaCfg.Addr,
		Password:   nscaCfg.Password,
		Encryption: enc,
		TLSConfig:  nscaTLS,
		Logger:     logger,
		OnCheck: func(checkCtx context.Context, pkt nsca.Packet) error {
			output, _, perfRaw, _ := perfdata.SplitOutput(pkt.PluginOutput)
			return submitPassive(checkCtx, rpc.PassiveCheckRequest{
				HostName:    pkt.HostName,
				ServiceDesc: pkt.ServiceDesc,
				ExitCode:    pkt.ReturnCode,
				Output:      output,
				PerfdataRaw: perfRaw,
				Author:      "nsca",
			})
		},
	})
	return managedAuxListener{
		run: func(ctx context.Context) error {
			logger.Info("NSCA v3 TLS listener started", "addr", ln.Addr().String(), "encryption", enc)
			return srv.Serve(ctx, ln)
		},
	}, ln, nil
}

// --- Daemon Subcommands ---

func runAllInOne(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("all-in-one", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", "./configs/demo"), "config directory")
	dbCfg := addDBFlags(fs, true)
	apiCfg := addAPIFlags(fs)
	arbURLsRaw := fs.String("arbiter-urls", envStr("SHINKEN_ARBITER_URLS", ""), "comma-separated primary+spare arbiter RPC URLs")
	lsCfg := addLivestatusFlags(fs)
	nscaCfg := addNSCAFlags(fs)
	cmdFile := fs.String("command-file", envStr("SHINKEN_COMMAND_FILE", ""), "optional Nagios external command file path to watch")
	rpcBase := fs.Int("rpc-base-port", envInt("SHINKEN_RPC_BASE_PORT", 17770), "base loopback RPC port (0=ephemeral)")
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared inter-daemon RPC token")
	tlsCfg := addTLSFlags(fs)
	retCfg := addRetentionFlags(fs)
	workers := fs.Int("workers", envInt("SHINKEN_POLLER_WORKERS", 16), "poller worker count")
	allowExt := fs.Bool("allow-external-plugins", envBool("SHINKEN_ALLOW_EXTERNAL_PLUGINS", false), "allow external plugin binaries")
	pluginDir := fs.String("plugin-dir", envStr("SHINKEN_PLUGIN_DIR", ""), "allowed external plugin directory")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	logger, err := buildLogger(logCfg.Format, logCfg.Level, stdout)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	trustedProxies, apiTLS, packReg, err := apiCfg.validateAndPrepare(logger)
	if err != nil {
		return err
	}
	lsAllowedCIDRs, lsTLS, err := lsCfg.prepare()
	if err != nil {
		return err
	}
	nscaTLS, err := nscaCfg.prepareTLS()
	if err != nil {
		return err
	}

	ctx, cancel := signalContext()
	defer cancel()

	st, err := openStoreWithOptions(ctx, *dbCfg, logger)
	if err != nil {
		return err
	}
	defer st.Close()

	// When NSCA TLS is enabled, run the TLS-wrapped NSCA listener at the CLI layer
	// forwarding into aio.Receiver.SubmitPassive; otherwise let Receiver manage plaintext NSCA.
	internalNSCAAddr := nscaCfg.Addr
	if nscaTLS != nil {
		internalNSCAAddr = ""
	}

	aio, err := cluster.NewAllInOne(cluster.AllInOneOptions{
		ConfigDir:            *cfgDir,
		Token:                *token,
		TLS:                  *tlsCfg,
		LivestatusAddr:       "", // managed below via livestatus.NewTCPServer with AllowedCIDRs & optional TLS
		NSCAAddr:             internalNSCAAddr,
		NSCAPassword:         nscaCfg.Password,
		NSCAEncryption:       resolveNSCAEncryption(nscaCfg.Encryption, nscaCfg.Password),
		CommandFile:          *cmdFile,
		ArbiterURLs:          splitCSV(*arbURLsRaw),
		RetentionPolicy:      retCfg.Policy(),
		RetentionInterval:    retCfg.Interval,
		Version:              version,
		RPCBasePort:          *rpcBase,
		Workers:              *workers,
		AllowExternalPlugins: *allowExt,
		AllowedPluginDir:     *pluginDir,
		AllowLoopbackProbes:  apiCfg.DevMode,
		SuppressImpactAlerts: true,
		Store:                st,
		Logger:               logger,
	})
	if err != nil {
		return err
	}

	apiSrv := apiCfg.buildServer(aio.Broker, st, trustedProxies, packReg, logger)
	if err := apiCfg.seedAdmin(ctx, apiSrv, st, logger); err != nil {
		return err
	}

	apiLn, err := listenTCP(ctx, apiCfg.Addr)
	if err != nil {
		return fmt.Errorf("listen API %s: %w", apiCfg.Addr, err)
	}
	var cleanupListeners []net.Listener
	cleanupListeners = append(cleanupListeners, apiLn)
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			for _, ln := range cleanupListeners {
				_ = ln.Close()
			}
		}
	}()

	var auxListeners []managedAuxListener
	if strings.TrimSpace(lsCfg.Addr) != "" {
		lsLn, err := listenTCP(ctx, lsCfg.Addr)
		if err != nil {
			return fmt.Errorf("listen livestatus %s: %w", lsCfg.Addr, err)
		}
		cleanupListeners = append(cleanupListeners, lsLn)
		lsSrv := livestatus.NewTCPServer(livestatus.TCPServerOptions{
			ListenAddr:   lsCfg.Addr,
			Store:        st,
			Logger:       logger,
			TLSConfig:    lsTLS,
			AllowedCIDRs: lsAllowedCIDRs,
		})
		auxListeners = append(auxListeners, managedAuxListener{
			run: func(auxCtx context.Context) error {
				return lsSrv.Serve(auxCtx, lsLn)
			},
		})
	}

	if nscaTLS != nil && strings.TrimSpace(nscaCfg.Addr) != "" {
		nscaAux, nscaLn, err := buildTLSNSCAAuxListener(ctx, nscaCfg, nscaTLS, aio.Receiver.SubmitPassive, logger)
		if err != nil {
			return err
		}
		cleanupListeners = append(cleanupListeners, nscaLn)
		auxListeners = append(auxListeners, nscaAux)
	}

	httpSrv := newHTTPServer(apiCfg.Addr, apiSrv.Handler(), apiTLS, true)
	cleanupOnErr = false

	return runOrderedLifecycle(
		ctx,
		[]managedHTTPServer{{
			srv: httpSrv,
			ln:  apiLn,
			onListen: func() {
				logger.Info("Shinken all-in-one HTTP API listening",
					"addr", apiCfg.Addr,
					"tls", apiTLS != nil,
					"config_dir", *cfgDir,
					"livestatus_addr", lsCfg.Addr,
					"nsca_addr", nscaCfg.Addr,
					"nsca_tls", nscaTLS != nil,
				)
			},
		}},
		auxListeners,
		aio.Run,
		defaultShutdownTimeout,
	)
}

func runArbiter(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("arbiter", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	name := fs.String("name", envStr("SHINKEN_NAME", "arbiter-1"), "daemon name")
	cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", "./configs/cluster"), "config directory")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7770"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "arbiter"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7770), "advertised port")
	spare := fs.Bool("spare", envBool("SHINKEN_SPARE", false), "run as standby spare arbiter")
	peerArb := fs.String("peer-arbiter", envStr("SHINKEN_PEER_ARBITER", ""), "primary peer arbiter RPC URL to monitor when running as spare")
	readOnlyCfg := fs.Bool("read-only-config", envBool("SHINKEN_READ_ONLY_CONFIG", false), "reject runtime config writes (GitOps / read-only ConfigMap mode)")
	dbCfg := addDBFlags(fs, false)
	rpcSec := addRPCSecurityFlags(fs)
	hb := fs.Duration("heartbeat-interval", envDuration("SHINKEN_HEARTBEAT_INTERVAL", 3*time.Second), "heartbeat interval")
	maxMissed := fs.Int("max-missed", envInt("SHINKEN_MAX_MISSED", 3), "missed heartbeats before failover")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	logger, err := buildLogger(logCfg.Format, logCfg.Level, stdout)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	if err := validateRPCSecurity(*listen, rpcSec.Token, *rpcSec.TLS, rpcSec.AllowInsecureRPC, rpcSec.DevMode, logger); err != nil {
		return err
	}
	serverTLS, err := prepareServerTLS(*rpcSec.TLS)
	if err != nil {
		return err
	}

	ctx, cancel := signalContext()
	defer cancel()

	var arbStore store.Store
	if strings.TrimSpace(dbCfg.DatabaseURL) != "" {
		pgStore, err := openPostgresWithRetry(ctx, dbCfg.DatabaseURL, dbCfg.AutoMigrate, logger)
		if err != nil {
			return err
		}
		defer pgStore.Close()
		arbStore = pgStore
	}

	arb, err := arbiter.New(arbiter.Options{
		Name:              *name,
		ConfigDir:         *cfgDir,
		Address:           *advAddr,
		Port:              *advPort,
		Spare:             *spare,
		PeerArbiterURL:    *peerArb,
		ReadOnlyConfig:    *readOnlyCfg,
		Store:             arbStore,
		Token:             rpcSec.Token,
		TLS:               *rpcSec.TLS,
		Version:           version,
		HeartbeatInterval: *hb,
		MaxMissed:         *maxMissed,
		Logger:            logger,
	})
	if err != nil {
		return err
	}
	return serveDaemonWithContext(ctx, *listen, arb.Handler(), serverTLS, nil, arb.Run, logger, "arbiter", *name)
}

func runScheduler(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("scheduler", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	name := fs.String("name", envStr("SHINKEN_NAME", "scheduler-1"), "daemon name")
	realm := fs.String("realm", envStr("SHINKEN_REALM", "All"), "realm")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7768"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "scheduler-1"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7768), "advertised port")
	rpcSec := addRPCSecurityFlags(fs)

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	logger, err := buildLogger(logCfg.Format, logCfg.Level, stdout)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	if err := validateRPCSecurity(*listen, rpcSec.Token, *rpcSec.TLS, rpcSec.AllowInsecureRPC, rpcSec.DevMode, logger); err != nil {
		return err
	}
	serverTLS, err := prepareServerTLS(*rpcSec.TLS)
	if err != nil {
		return err
	}

	sched, err := scheduler.New(scheduler.Options{
		Name:                 *name,
		Realm:                *realm,
		Address:              *advAddr,
		Port:                 *advPort,
		Token:                rpcSec.Token,
		TLS:                  *rpcSec.TLS,
		Version:              version,
		SuppressImpactAlerts: true,
		Logger:               logger,
	})
	if err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	return serveDaemonWithContext(ctx, *listen, sched.Handler(), serverTLS, nil, sched.Run, logger, "scheduler", *name)
}

func runPoller(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("poller", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	name := fs.String("name", envStr("SHINKEN_NAME", "poller-1"), "daemon name")
	realm := fs.String("realm", envStr("SHINKEN_REALM", "All"), "realm")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7771"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "poller-1"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7771), "advertised port")
	workers := fs.Int("workers", envInt("SHINKEN_POLLER_WORKERS", 16), "worker count")
	rpcSec := addRPCSecurityFlags(fs)
	allowExt := fs.Bool("allow-external-plugins", envBool("SHINKEN_ALLOW_EXTERNAL_PLUGINS", false), "allow external plugin binaries")
	pluginDir := fs.String("plugin-dir", envStr("SHINKEN_PLUGIN_DIR", ""), "allowed plugin dir")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	logger, err := buildLogger(logCfg.Format, logCfg.Level, stdout)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	if err := validateRPCSecurity(*listen, rpcSec.Token, *rpcSec.TLS, rpcSec.AllowInsecureRPC, rpcSec.DevMode, logger); err != nil {
		return err
	}
	serverTLS, err := prepareServerTLS(*rpcSec.TLS)
	if err != nil {
		return err
	}

	rOpts := []plugins.Option{plugins.WithAllowExternal(*allowExt)}
	if *pluginDir != "" {
		rOpts = append(rOpts, plugins.WithAllowedPluginDir(*pluginDir))
	}
	runner := plugins.NewHybridRunner(rOpts...)
	defer runner.Close()

	poll, err := poller.New(poller.Options{
		Name:    *name,
		Realm:   *realm,
		Address: *advAddr,
		Port:    *advPort,
		Token:   rpcSec.Token,
		TLS:     *rpcSec.TLS,
		Version: version,
		Workers: *workers,
		Runner:  runner,
		Logger:  logger,
	})
	if err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	return serveDaemonWithContext(ctx, *listen, poll.Handler(), serverTLS, nil, poll.Run, logger, "poller", *name)
}

func runReactionner(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("reactionner", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	name := fs.String("name", envStr("SHINKEN_NAME", "reactionner-1"), "daemon name")
	realm := fs.String("realm", envStr("SHINKEN_REALM", "All"), "realm")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7769"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "reactionner-1"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7769), "advertised port")
	workers := fs.Int("workers", envInt("SHINKEN_REACTIONNER_WORKERS", 16), "worker count")
	rpcSec := addRPCSecurityFlags(fs)
	allowExt := fs.Bool("allow-external-plugins", envBool("SHINKEN_ALLOW_EXTERNAL_PLUGINS", false), "allow external notification/remediation binaries")
	pluginDir := fs.String("plugin-dir", envStr("SHINKEN_PLUGIN_DIR", ""), "allowed external plugin directory")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	logger, err := buildLogger(logCfg.Format, logCfg.Level, stdout)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	if err := validateRPCSecurity(*listen, rpcSec.Token, *rpcSec.TLS, rpcSec.AllowInsecureRPC, rpcSec.DevMode, logger); err != nil {
		return err
	}
	serverTLS, err := prepareServerTLS(*rpcSec.TLS)
	if err != nil {
		return err
	}

	nOpts := []plugins.NotifierOption{plugins.WithNotifierAllowExternal(*allowExt)}
	if *pluginDir != "" {
		nOpts = append(nOpts, plugins.WithNotifierAllowedPluginDir(*pluginDir))
	}
	notifier := plugins.NewMultiNotifier(logger, nOpts...)
	defer notifier.Close()

	react, err := reactionner.New(reactionner.Options{
		Name:     *name,
		Realm:    *realm,
		Address:  *advAddr,
		Port:     *advPort,
		Token:    rpcSec.Token,
		TLS:      *rpcSec.TLS,
		Version:  version,
		Workers:  *workers,
		Notifier: notifier,
		Logger:   logger,
	})
	if err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	return serveDaemonWithContext(ctx, *listen, react.Handler(), serverTLS, nil, react.Run, logger, "reactionner", *name)
}

func runReceiver(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("receiver", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	name := fs.String("name", envStr("SHINKEN_NAME", "receiver-1"), "daemon name")
	realm := fs.String("realm", envStr("SHINKEN_REALM", "All"), "realm")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7773"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "receiver-1"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7773), "advertised port")
	nscaCfg := addNSCAFlags(fs)
	cmdFile := fs.String("command-file", envStr("SHINKEN_COMMAND_FILE", ""), "optional Nagios external command file path to watch")
	rpcSec := addRPCSecurityFlags(fs)

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	logger, err := buildLogger(logCfg.Format, logCfg.Level, stdout)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	if err := validateRPCSecurity(*listen, rpcSec.Token, *rpcSec.TLS, rpcSec.AllowInsecureRPC, rpcSec.DevMode, logger); err != nil {
		return err
	}
	serverTLS, err := prepareServerTLS(*rpcSec.TLS)
	if err != nil {
		return err
	}
	nscaTLS, err := nscaCfg.prepareTLS()
	if err != nil {
		return err
	}

	internalNSCAAddr := nscaCfg.Addr
	if nscaTLS != nil {
		internalNSCAAddr = ""
	}

	recv, err := receiver.New(receiver.Options{
		Name:           *name,
		Realm:          *realm,
		Address:        *advAddr,
		Port:           *advPort,
		NSCAAddr:       internalNSCAAddr,
		NSCAPassword:   nscaCfg.Password,
		NSCAEncryption: resolveNSCAEncryption(nscaCfg.Encryption, nscaCfg.Password),
		CommandFile:    *cmdFile,
		Token:          rpcSec.Token,
		TLS:            *rpcSec.TLS,
		Version:        version,
		Logger:         logger,
	})
	if err != nil {
		return err
	}

	ctx, cancel := signalContext()
	defer cancel()

	var cleanupListeners []net.Listener
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			for _, ln := range cleanupListeners {
				_ = ln.Close()
			}
		}
	}()

	rpcLn, err := listenTCP(ctx, *listen)
	if err != nil {
		return fmt.Errorf("listen receiver RPC %s: %w", *listen, err)
	}
	cleanupListeners = append(cleanupListeners, rpcLn)

	var auxListeners []managedAuxListener
	if nscaTLS != nil && strings.TrimSpace(nscaCfg.Addr) != "" {
		aux, nscaLn, err := buildTLSNSCAAuxListener(ctx, nscaCfg, nscaTLS, recv.SubmitPassive, logger)
		if err != nil {
			return err
		}
		cleanupListeners = append(cleanupListeners, nscaLn)
		auxListeners = append(auxListeners, aux)
	}

	rpcSrv := newHTTPServer(*listen, recv.Handler(), serverTLS, false)
	cleanupOnErr = false
	return runOrderedLifecycle(
		ctx,
		[]managedHTTPServer{{
			srv: rpcSrv,
			ln:  rpcLn,
			onListen: func() {
				logger.Info("daemon listening", "role", "receiver", "name", *name, "addr", *listen, "tls", serverTLS != nil)
			},
		}},
		auxListeners,
		recv.Run,
		defaultShutdownTimeout,
	)
}

func runBroker(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("broker", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	name := fs.String("name", envStr("SHINKEN_NAME", "broker-1"), "daemon name")
	realm := fs.String("realm", envStr("SHINKEN_REALM", "All"), "realm")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7772"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "broker-1"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7772), "advertised port")
	arbURL := fs.String("arbiter-url", envStr("SHINKEN_ARBITER_URL", ""), "primary arbiter RPC URL")
	arbURLsRaw := fs.String("arbiter-urls", envStr("SHINKEN_ARBITER_URLS", ""), "comma-separated primary+spare arbiter RPC URLs")
	dbCfg := addDBFlags(fs, true)
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared RPC token")
	tlsCfg := addTLSFlags(fs)
	apiCfg := addAPIFlags(fs)
	retCfg := addRetentionFlags(fs)
	lsCfg := addLivestatusFlags(fs)

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	logger, err := buildLogger(logCfg.Format, logCfg.Level, stdout)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	if err := validateRPCSecurity(*listen, *token, *tlsCfg, apiCfg.AllowInsecureRPC, apiCfg.DevMode, logger); err != nil {
		return err
	}
	serverTLS, err := prepareServerTLS(*tlsCfg)
	if err != nil {
		return err
	}
	trustedProxies, apiTLS, packReg, err := apiCfg.validateAndPrepare(logger)
	if err != nil {
		return err
	}
	lsAllowedCIDRs, lsTLS, err := lsCfg.prepare()
	if err != nil {
		return err
	}

	arbURLs := splitCSV(*arbURLsRaw)
	if *arbURL == "" {
		if len(arbURLs) > 0 {
			*arbURL = arbURLs[0]
		} else {
			scheme := "http"
			if tlsCfg.Enabled() {
				scheme = "https"
			}
			*arbURL = rpc.FormatBaseURLWithScheme(scheme, "arbiter", 7770)
		}
	}

	ctx, cancel := signalContext()
	defer cancel()

	st, err := openStoreWithOptions(ctx, *dbCfg, logger)
	if err != nil {
		return err
	}
	defer st.Close()

	brk, err := broker.New(broker.Options{
		Name:              *name,
		Realm:             *realm,
		Address:           *advAddr,
		Port:              *advPort,
		ArbiterURL:        *arbURL,
		ArbiterURLs:       arbURLs,
		RetentionPolicy:   retCfg.Policy(),
		RetentionInterval: retCfg.Interval,
		Token:             *token,
		TLS:               *tlsCfg,
		Version:           version,
		Store:             st,
		Logger:            logger,
	})
	if err != nil {
		return err
	}

	apiSrv := apiCfg.buildServer(brk, st, trustedProxies, packReg, logger)
	if err := apiCfg.seedAdmin(ctx, apiSrv, st, logger); err != nil {
		return err
	}

	var cleanupListeners []net.Listener
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			for _, ln := range cleanupListeners {
				_ = ln.Close()
			}
		}
	}()

	rpcLn, err := listenTCP(ctx, *listen)
	if err != nil {
		return fmt.Errorf("listen broker RPC %s: %w", *listen, err)
	}
	cleanupListeners = append(cleanupListeners, rpcLn)

	apiLn, err := listenTCP(ctx, apiCfg.Addr)
	if err != nil {
		return fmt.Errorf("listen broker API %s: %w", apiCfg.Addr, err)
	}
	cleanupListeners = append(cleanupListeners, apiLn)

	var auxListeners []managedAuxListener
	if strings.TrimSpace(lsCfg.Addr) != "" {
		lsLn, err := listenTCP(ctx, lsCfg.Addr)
		if err != nil {
			return fmt.Errorf("listen livestatus %s: %w", lsCfg.Addr, err)
		}
		cleanupListeners = append(cleanupListeners, lsLn)
		lsSrv := livestatus.NewTCPServer(livestatus.TCPServerOptions{
			ListenAddr:   lsCfg.Addr,
			Store:        st,
			Logger:       logger,
			TLSConfig:    lsTLS,
			AllowedCIDRs: lsAllowedCIDRs,
		})
		auxListeners = append(auxListeners, managedAuxListener{
			run: func(auxCtx context.Context) error {
				return lsSrv.Serve(auxCtx, lsLn)
			},
		})
	}

	rpcSrv := newHTTPServer(*listen, brk.Handler(), serverTLS, false)
	httpSrv := newHTTPServer(apiCfg.Addr, apiSrv.Handler(), apiTLS, true)
	cleanupOnErr = false

	return runOrderedLifecycle(
		ctx,
		[]managedHTTPServer{
			{
				srv: rpcSrv,
				ln:  rpcLn,
				onListen: func() {
					logger.Info("broker RPC listening", "addr", *listen, "tls", serverTLS != nil)
				},
			},
			{
				srv: httpSrv,
				ln:  apiLn,
				onListen: func() {
					logger.Info("broker HTTP API listening", "addr", apiCfg.Addr, "tls", apiTLS != nil)
				},
			},
		},
		auxListeners,
		brk.Run,
		defaultShutdownTimeout,
	)
}

func serveDaemonWithContext(
	ctx context.Context,
	addr string,
	handler http.Handler,
	serverTLS *tls.Config,
	auxListeners []managedAuxListener,
	runFn func(context.Context) error,
	logger *slog.Logger,
	role, name string,
) error {
	ln, err := listenTCP(ctx, addr)
	if err != nil {
		return err
	}
	srv := newHTTPServer(addr, handler, serverTLS, false)
	return runOrderedLifecycle(
		ctx,
		[]managedHTTPServer{{
			srv: srv,
			ln:  ln,
			onListen: func() {
				logger.Info("daemon listening", "role", role, "name", name, "addr", addr, "tls", serverTLS != nil)
			},
		}},
		auxListeners,
		runFn,
		defaultShutdownTimeout,
	)
}

// --- Utility / CLI Subcommands ---

func runVersion(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("version", stderr)
	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}
	fmt.Fprintf(stdout, "shinken-go %s\n", version)
	return nil
}

func runCheckConfig(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("check-config", stderr)
	cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", "./configs/demo"), "config directory")
	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	_, res, err := config.LoadDirectory(*cfgDir)
	fmt.Fprintf(stdout, "Configuration directory: %s\n", *cfgDir)
	fmt.Fprintf(stdout, "Config SHA-256 hash:     %s\n", res.Hash)
	if len(res.Counts) > 0 {
		fmt.Fprintf(stdout, "Objects: hosts=%d services=%d commands=%d contacts=%d realms=%d satellites=%d bp_deps=%d\n",
			res.Counts["hosts"], res.Counts["services"], res.Counts["commands"],
			res.Counts["contacts"], res.Counts["realms"], res.Counts["satellites"], res.Counts["service_deps"])
		fmt.Fprintf(stdout, "Modulations: check=%d result=%d bi=%d macro=%d discovery_rules=%d notification_ways=%d triggers=%d\n",
			res.Counts["check_modulations"], res.Counts["result_modulations"],
			res.Counts["business_impact_modulations"], res.Counts["macro_modulations"],
			res.Counts["discovery_rules"], res.Counts["notification_ways"], res.Counts["triggers"])
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(stdout, "WARNING [%s] %s\n", w.Object, w.Message)
	}
	for _, e := range res.Errors {
		fmt.Fprintf(stdout, "ERROR   [%s] %s\n", e.Object, e.Message)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Configuration OK — zero errors.")
	return nil
}

func runMigrateConfig(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("migrate-config", stderr)
	fromDir := fs.String("from", "", "source legacy Shinken 2.x / Nagios 3/4 config directory (required)")
	toDir := fs.String("to", "", "destination directory to write canonical Shinken-Go .cfg files")
	convertPlugins := fs.Bool("convert-plugins", true, "auto-convert standard Nagios plugins (check_http/tcp/dns/icmp/ping/snmp/nrpe/ssl_cert/dummy & mail) to pure-Go builtin://")
	targetMode := fs.String("target-mode", "all-in-one", "target deployment mode: all-in-one | cluster")
	dryRun := fs.Bool("dry-run", false, "analyze and print migration report without writing files")
	jsonOut := fs.Bool("json", false, "output structured JSON migration report")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	if strings.TrimSpace(*fromDir) == "" {
		return newUsageError("--from <legacy-dir> is required")
	}

	opts := migration.MigrateOptions{
		ConvertPlugins:    *convertPlugins,
		IncludeSatellites: *targetMode == "cluster",
		TargetMode:        *targetMode,
	}
	report, err := migration.MigrateLegacyDirectory(*fromDir, opts)
	if err != nil {
		return err
	}

	if *toDir != "" && !*dryRun {
		val, writeErr := migration.WriteMigratedDirectory(*toDir, report)
		report.Validation = val
		if writeErr != nil {
			return fmt.Errorf("wrote migrated files to %s, but validation reported errors: %w", *toDir, writeErr)
		}
	}

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}

	fmt.Fprintf(stdout, "Legacy Migration Report (%s -> Shinken-Go)\n", report.SourceFormat)
	fmt.Fprintf(stdout, "  Source directory:  %s (%d files, %d blocks)\n", *fromDir, report.FilesRead, report.BlocksRead)
	if report.IntervalLength > 0 {
		fmt.Fprintf(stdout, "  Interval length:   %ds (normalized to explicit durations)\n", report.IntervalLength)
	}
	fmt.Fprintf(stdout, "  Conversions:       %d automatic conversion(s)\n", len(report.Conversions))
	fmt.Fprintf(stdout, "  Warnings:          %d warning(s)\n", len(report.Warnings))
	fmt.Fprintf(stdout, "  Validation:        valid=%v hash=%s\n", report.Validation.Valid, report.Validation.Hash)

	if len(report.Conversions) > 0 {
		fmt.Fprintln(stdout, "\nAutomatic conversions:")
		for _, c := range report.Conversions {
			fmt.Fprintf(stdout, "  [%s/%s] %s: %s\n", c.Severity, c.Category, c.Object, c.Message)
		}
	}
	if len(report.Warnings) > 0 {
		fmt.Fprintln(stdout, "\nWarnings / Manual review:")
		for _, w := range report.Warnings {
			fmt.Fprintf(stdout, "  [%s] %s: %s\n", w.Category, w.Object, w.Message)
		}
	}
	if *toDir != "" && !*dryRun {
		fmt.Fprintf(stdout, "\nMigrated %d canonical .cfg files to %s (ready for `shinken all-in-one --config-dir %s`).\n", len(report.Files), *toDir, *toDir)
	} else {
		fmt.Fprintln(stdout, "\nDry-run complete (pass --to <dir> to write the converted Shinken-Go configuration).")
	}
	return nil
}

func runImportLegacyData(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("import-legacy-data", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	dbCfg := addDBFlags(fs, true)
	retFile := fs.String("retention-file", "", "path to legacy Nagios/Shinken retention.dat or status.dat")
	logFiles := fs.String("log-files", "", "comma-separated Nagios/Shinken log files or archive directories (nagios.log, archives/)")
	perfFiles := fs.String("perfdata-files", "", "comma-separated Nagios/Shinken perfdata spool files or directories")
	dryRun := fs.Bool("dry-run", false, "parse inputs and print zero-loss counts without modifying PostgreSQL")
	rollups := fs.Bool("run-rollups", true, "trigger hourly perfdata rollups after importing metrics")
	jsonOut := fs.Bool("json", false, "output structured JSON import report")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	logOut := stdout
	if *jsonOut {
		logOut = stderr
	}
	logger, err := buildLogger(logCfg.Format, logCfg.Level, logOut)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	if strings.TrimSpace(*retFile) == "" && strings.TrimSpace(*logFiles) == "" && strings.TrimSpace(*perfFiles) == "" {
		return newUsageError("specify at least one of --retention-file, --log-files, or --perfdata-files")
	}

	ctx, cancel := signalContext()
	defer cancel()

	var st store.Store
	if !*dryRun {
		if strings.TrimSpace(dbCfg.DatabaseURL) == "" {
			return newUsageError("--database-url or SHINKEN_DATABASE_URL is required unless --dry-run is set")
		}
		opened, err := openPostgresWithRetry(ctx, dbCfg.DatabaseURL, dbCfg.AutoMigrate, logger)
		if err != nil {
			return err
		}
		defer opened.Close()
		st = opened
	}

	rep, err := migration.ImportLegacyData(ctx, st, migration.LegacyDataImportOptions{
		RetentionFile: *retFile,
		LogFiles:      splitCSV(*logFiles),
		PerfdataFiles: splitCSV(*perfFiles),
		DryRun:        *dryRun,
		RunRollups:    *rollups,
	})
	if err != nil {
		return err
	}

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}

	mode := "IMPORTED"
	if rep.DryRun {
		mode = "DRY-RUN"
	}
	fmt.Fprintf(stdout, "Legacy Data Import (%s)\n", mode)
	fmt.Fprintf(stdout, "  Hosts:             %d\n", rep.HostsImported)
	fmt.Fprintf(stdout, "  Services:          %d\n", rep.ServicesImported)
	fmt.Fprintf(stdout, "  Acknowledgements:  %d\n", rep.Acknowledgements)
	fmt.Fprintf(stdout, "  Host/Svc Downtimes:%d\n", rep.Downtimes)
	fmt.Fprintf(stdout, "  Contact Downtimes: %d\n", rep.ContactDowntimes)
	fmt.Fprintf(stdout, "  Comments:          %d\n", rep.Comments)
	fmt.Fprintf(stdout, "  State History:     %d\n", rep.StateHistory)
	fmt.Fprintf(stdout, "  Notifications:     %d\n", rep.Notifications)
	fmt.Fprintf(stdout, "  Perfdata Points:   %d\n", rep.PerfdataPoints)
	if rep.RollupsCreated > 0 {
		fmt.Fprintf(stdout, "  Hourly Rollups:    %d\n", rep.RollupsCreated)
	}
	for _, w := range rep.Warnings {
		fmt.Fprintf(stdout, "  WARNING: %s\n", w)
	}
	return nil
}

func runDiscover(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("discover", stderr)
	targets := fs.String("targets", "", "comma-separated target IPs, hostnames, or CIDRs (max 256)")
	portsRaw := fs.String("ports", "", "comma-separated TCP ports (default: 22,80,443,5432,6379,8090)")
	cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", ""), "optional config directory to load discovery rules from")
	timeout := fs.Duration("timeout", discovery.DefaultTimeout, "per-probe dial/HTTP timeout")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	if strings.TrimSpace(*targets) == "" {
		return newUsageError("--targets is required (e.g. --targets 127.0.0.1 or --targets 10.0.0.0/24)")
	}

	var ports []int
	if strings.TrimSpace(*portsRaw) != "" {
		for _, tok := range strings.Split(*portsRaw, ",") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			p, err := strconv.Atoi(tok)
			if err != nil || p < 1 || p > 65535 {
				return newUsageError("invalid port %q", tok)
			}
			ports = append(ports, p)
		}
	}

	var rules []domain.DiscoveryRule
	if strings.TrimSpace(*cfgDir) != "" {
		compiled, _, err := config.LoadDirectory(*cfgDir)
		if err != nil {
			return fmt.Errorf("load discovery rules from %s: %w", *cfgDir, err)
		}
		rules = compiled.DiscoveryRules
	}

	ctx, cancel := signalContext()
	defer cancel()

	run, err := discovery.Scan(ctx, discovery.ScanRequest{
		Targets:     *targets,
		Ports:       ports,
		Timeout:     *timeout,
		Rules:       rules,
		TriggeredBy: "cli",
	})
	if err != nil {
		return err
	}

	fmt.Fprintf(stdout, "Discovery scan %s completed in %s (%d host(s) found)\n",
		run.ID, run.CompletedAt.Sub(run.StartedAt).Round(time.Millisecond), run.HostsFound)
	for _, h := range run.Results {
		portStrs := make([]string, len(h.OpenPorts))
		for i, p := range h.OpenPorts {
			portStrs[i] = strconv.Itoa(p)
		}
		fmt.Fprintf(stdout, "  - %s (%s) ports=[%s] template=%s", h.Hostname, h.Address, strings.Join(portStrs, ","), h.HostTemplate)
		if h.HTTPTitle != "" {
			fmt.Fprintf(stdout, " title=%q", h.HTTPTitle)
		}
		if len(h.MatchedRules) > 0 {
			fmt.Fprintf(stdout, " rules=[%s]", strings.Join(h.MatchedRules, ","))
		}
		if len(h.SuggestedService) > 0 {
			fmt.Fprintf(stdout, " services=[%s]", strings.Join(h.SuggestedService, ","))
		}
		fmt.Fprintln(stdout)
	}
	fmt.Fprintln(stdout)
	fmt.Fprint(stdout, run.GeneratedCfg)
	return nil
}

func runPacks(args []string, stdout, stderr io.Writer) error {
	topFS := newFlagSet("packs", stderr)
	topFS.Usage = func() {
		fmt.Fprintln(stderr, "Usage: shinken packs <list|install> [flags]")
	}
	if err := topFS.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return usageError{err: err}
	}
	rest := topFS.Args()
	if len(rest) == 0 {
		topFS.Usage()
		return newUsageError("usage: shinken packs <list|install> [flags]")
	}

	switch rest[0] {
	case "list":
		fs := newFlagSet("packs list", stderr)
		packsDir := fs.String("packs-dir", envStr("SHINKEN_PACKS_DIR", ""), "optional directory of custom monitoring packs")
		if handled, err := parseFlagsNoPositional(fs, rest[1:], stderr); err != nil {
			return err
		} else if handled {
			return nil
		}
		reg, err := loadPacksRegistry(*packsDir)
		if err != nil {
			return err
		}
		list := reg.List()
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "NAME\tVERSION\tCATEGORY\tTAGS\tDESCRIPTION")
		for _, p := range list {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
				p.Name, p.Version, p.Category, strings.Join(p.Tags, ","), p.Description)
		}
		return tw.Flush()

	case "install":
		fs := newFlagSet("packs install", stderr)
		cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", "./configs/demo"), "target config directory")
		packsDir := fs.String("packs-dir", envStr("SHINKEN_PACKS_DIR", ""), "optional directory of custom monitoring packs")
		fs.Usage = func() {
			fmt.Fprintln(stderr, "Usage: shinken packs install [flags] <pack-name>")
			fs.PrintDefaults()
		}

		// Two-pass flag.FlagSet parsing cleanly supports both:
		//   shinken packs install --config-dir <dir> <name>
		//   shinken packs install <name> --config-dir <dir>
		// while preserving standard -h/--help handling and rejecting stray positional args.
		if err := fs.Parse(rest[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return usageError{err: err}
		}
		var packName string
		if fs.NArg() > 0 {
			packName = fs.Arg(0)
			if tail := fs.Args()[1:]; len(tail) > 0 {
				if err := fs.Parse(tail); err != nil {
					if errors.Is(err, flag.ErrHelp) {
						return nil
					}
					return usageError{err: err}
				}
				if fs.NArg() > 0 {
					err := newUsageError("unexpected positional argument(s) for packs install: %s", strings.Join(fs.Args(), " "))
					fmt.Fprintln(stderr, err)
					return err
				}
			}
		}
		if strings.TrimSpace(packName) == "" {
			fs.Usage()
			return newUsageError("usage: shinken packs install [flags] <pack-name>")
		}

		reg, err := loadPacksRegistry(*packsDir)
		if err != nil {
			return err
		}
		filename, content, ok := reg.RenderPackFile(packName)
		if !ok {
			var names []string
			for _, p := range reg.List() {
				names = append(names, p.Name)
			}
			return fmt.Errorf("unknown monitoring pack %q (available: %s)", packName, strings.Join(names, ", "))
		}

		destPacksDir := filepath.Join(*cfgDir, "packs")
		if err := os.MkdirAll(destPacksDir, 0o750); err != nil {
			return fmt.Errorf("create packs directory %s: %w", destPacksDir, err)
		}
		targetPath := filepath.Join(destPacksDir, filename)
		prevBytes, prevErr := os.ReadFile(targetPath)
		existed := prevErr == nil
		if err := os.WriteFile(targetPath, []byte(content), 0o600); err != nil {
			return fmt.Errorf("write pack file %s: %w", targetPath, err)
		}

		_, res, err := config.LoadDirectory(*cfgDir)
		if err != nil {
			if existed {
				if rbErr := os.WriteFile(targetPath, prevBytes, 0o600); rbErr != nil { // #nosec G703 -- targetPath is CLI --config-dir/packs/<validated pack filename> rolled back on validation failure
					return fmt.Errorf("installed pack failed validation (%w) and rollback failed: %w", err, rbErr)
				}
			} else if rbErr := os.Remove(targetPath); rbErr != nil && !errors.Is(rbErr, os.ErrNotExist) {
				return fmt.Errorf("installed pack failed validation (%w) and rollback removal failed: %w", err, rbErr)
			}
			return fmt.Errorf("installed pack failed validation (rolled back): %w", err)
		}
		fmt.Fprintf(stdout, "Installed pack %q to %s (config hash: %s)\n", packName, targetPath, res.Hash)
		return nil

	default:
		err := newUsageError("unknown packs subcommand %q (expected list or install)", rest[0])
		fmt.Fprintln(stderr, err)
		return err
	}
}

func runMigrate(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("migrate", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	dbURL := fs.String("database-url", envStr("SHINKEN_DATABASE_URL", ""), "PostgreSQL connection string")
	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	logger, err := buildLogger(logCfg.Format, logCfg.Level, stdout)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	if strings.TrimSpace(*dbURL) == "" {
		return newUsageError("--database-url or SHINKEN_DATABASE_URL required")
	}
	ctx, cancel := signalContext()
	defer cancel()
	st, err := postgres.OpenWithOptions(ctx, *dbURL, postgres.OpenOptions{AutoMigrate: true})
	if err != nil {
		return err
	}
	defer st.Close()
	logger.Info("PostgreSQL migrations applied successfully")
	return nil
}
