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
	"maps"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/api"
	"github.com/cepalle/fushinban/internal/daemon/reactionner"
	"github.com/cepalle/fushinban/internal/daemon/receiver"
	"github.com/cepalle/fushinban/internal/formername"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/nsca"
	"github.com/cepalle/fushinban/internal/packs"
	"github.com/cepalle/fushinban/internal/plugins"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/database"
	"github.com/cepalle/fushinban/internal/store/memory"
)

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
		n, err := strconv.Atoi(v)
		if err == nil {
			return n
		}
		slog.Warn("invalid integer environment variable; using default", "key", key, "value", v, "default", fallback, "err", err)
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		switch strings.ToLower(v) {
		case "yes", "on":
			return true
		case "no", "off":
			return false
		}
		b, err := strconv.ParseBool(v)
		if err == nil {
			return b
		}
		slog.Warn("invalid boolean environment variable; using default", "key", key, "value", v, "default", fallback, "err", err)
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		d, err := time.ParseDuration(v)
		if err == nil {
			return d
		}
		slog.Warn("invalid duration environment variable; using default", "key", key, "value", v, "default", fallback, "err", err)
	}
	return fallback
}

func envFloat(key string, fallback float64) float64 {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
		slog.Warn("invalid float environment variable; using default", "key", key, "value", v, "default", fallback, "err", err)
	}
	return fallback
}

func applyRuntimeMemLimit(logger *slog.Logger) {
	memlimit.Apply(memlimit.Config{
		Auto:   envBool("FUSHINBAN_AUTO_MEMLIMIT", true),
		Ratio:  envFloat("FUSHINBAN_MEMLIMIT_RATIO", 0),
		Logger: logger,
	})
	logger.Info("default limits follow this machine", "memory_mib", memlimit.Budget()>>20, "processors", runtime.GOMAXPROCS(0))
}

// addMaxPluginsFlag also accepts the former name of the option, so that an upgrade keeps the value.
func addMaxPluginsFlag(fs *flag.FlagSet) *int {
	most := fs.Int("max-plugins", envInt("FUSHINBAN_MAX_PLUGINS", envInt("FUSHINBAN_POLLER_WORKERS", 0)), "external plugins run at the same time (0=from the processors and the memory)")
	fs.IntVar(most, "workers", *most, "former name of --max-plugins")
	return most
}

func addMaxAlertsFlag(fs *flag.FlagSet) *int {
	return fs.Int("max-alerts", envInt("FUSHINBAN_MAX_ALERTS", envInt("FUSHINBAN_REACTIONNER_WORKERS", reactionner.DefaultMaxAlerts)), "alerts sent at the same time")
}

type lateEventsFlag struct{ mib int }

func addLateEventsFlag(fs *flag.FlagSet) *lateEventsFlag {
	f := &lateEventsFlag{}
	fs.IntVar(&f.mib, "late-events-memory", envInt("FUSHINBAN_LATE_EVENTS_MEMORY", 0), "memory for the results that wait for a late broker or database, in MiB (0=a quarter of what the process may use)")
	return f
}

func (f *lateEventsFlag) bytes() (int64, error) {
	if f.mib < 0 {
		return 0, fmt.Errorf("invalid --late-events-memory %d: must be >= 0", f.mib)
	}
	return int64(f.mib) << 20, nil
}

type pprofFlags struct {
	Addr               string
	AllowInsecurePprof bool
}

func addPprofFlags(fs *flag.FlagSet) *pprofFlags {
	cfg := &pprofFlags{}
	fs.StringVar(&cfg.Addr, "pprof-addr", envStr("FUSHINBAN_PPROF_ADDR", ""), "opt-in Go pprof HTTP listen address (empty disables; loopback-only unless --allow-insecure-pprof or --dev-mode)")
	fs.BoolVar(&cfg.AllowInsecurePprof, "allow-insecure-pprof", envBool("FUSHINBAN_ALLOW_INSECURE_PPROF", false), "allow opt-in pprof HTTP server on non-loopback addresses (unsafe in production)")
	return cfg
}

func (c *pprofFlags) validate(devMode bool, logger *slog.Logger) error {
	if c == nil || strings.TrimSpace(c.Addr) == "" {
		return nil
	}
	if isLoopbackListenAddr(c.Addr) {
		return nil
	}
	if c.AllowInsecurePprof || devMode {
		if logger != nil {
			logger.Warn("starting opt-in pprof HTTP server on non-loopback address (explicitly permitted)",
				"addr", c.Addr, "allow_insecure_pprof", c.AllowInsecurePprof, "dev_mode", devMode)
		}
		return nil
	}
	return fmt.Errorf("refusing to start pprof HTTP server on non-loopback address %q without --allow-insecure-pprof / FUSHINBAN_ALLOW_INSECURE_PPROF=true or --dev-mode", c.Addr)
}

func splitCSV(raw string) []string {
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

type multiStringFlag []string

func (m *multiStringFlag) String() string {
	return strings.Join(*m, ",")
}

func (m *multiStringFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

type brokerModuleFlags struct {
	ModulesRaw   string
	ConfigsEnv   string
	ConfigsCLI   multiStringFlag
	JSONFilePath string
}

func addBrokerModuleFlags(fs *flag.FlagSet) *brokerModuleFlags {
	cfg := &brokerModuleFlags{
		ConfigsEnv: envStr("FUSHINBAN_BROKER_MODULE_CONFIGS", ""),
	}
	fs.StringVar(&cfg.ModulesRaw, "modules", envStr("FUSHINBAN_BROKER_MODULES", ""), "comma-separated BrokerModule names to enable")
	fs.Var(&cfg.ConfigsCLI, "module-config", "broker module config entry module.key=value (repeatable; env: FUSHINBAN_BROKER_MODULE_CONFIGS)")
	fs.StringVar(&cfg.JSONFilePath, "json-file-path", envStr("FUSHINBAN_BROKER_JSON_FILE_PATH", ""), "output path for built-in json-file broker module")
	return cfg
}

func applyModuleConfigKV(dst map[string]map[string]any, entry string) error {
	lhs, val, ok := strings.Cut(entry, "=")
	if !ok {
		return fmt.Errorf("invalid broker module config %q (expected module.key=value)", entry)
	}
	modName, key, ok := strings.Cut(strings.TrimSpace(lhs), ".")
	if !ok {
		return fmt.Errorf("invalid broker module config %q (expected module.key=value)", entry)
	}
	modName = strings.TrimSpace(modName)
	key = strings.TrimSpace(key)
	if modName == "" || key == "" {
		return fmt.Errorf("invalid broker module config %q: empty module or key", entry)
	}
	if dst[modName] == nil {
		dst[modName] = make(map[string]any)
	}
	dst[modName][key] = strings.TrimSpace(val)
	return nil
}

func (c *brokerModuleFlags) parse() (enabled []string, configs map[string]map[string]any, err error) {
	enabled = splitCSV(c.ModulesRaw)
	configs = make(map[string]map[string]any)

	rawEnv := strings.TrimSpace(c.ConfigsEnv)
	if rawEnv != "" {
		if strings.HasPrefix(rawEnv, "{") {
			var parsed map[string]map[string]any
			if err := json.Unmarshal([]byte(rawEnv), &parsed); err != nil {
				return nil, nil, fmt.Errorf("parse FUSHINBAN_BROKER_MODULE_CONFIGS JSON: %w", err)
			}
			for modName, kvs := range parsed {
				modName = strings.TrimSpace(modName)
				if modName == "" {
					continue
				}
				if configs[modName] == nil {
					configs[modName] = make(map[string]any, len(kvs))
				}
				maps.Copy(configs[modName], kvs)
			}
		} else {
			for part := range strings.SplitSeq(rawEnv, ",") {
				entry := strings.TrimSpace(part)
				if entry == "" {
					continue
				}
				if err := applyModuleConfigKV(configs, entry); err != nil {
					return nil, nil, err
				}
			}
		}
	}

	for _, raw := range c.ConfigsCLI {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if err := applyModuleConfigKV(configs, entry); err != nil {
			return nil, nil, err
		}
	}

	if p := strings.TrimSpace(c.JSONFilePath); p != "" {
		if configs["json-file"] == nil {
			configs["json-file"] = make(map[string]any)
		}
		configs["json-file"]["path"] = p
	}
	if len(configs) == 0 {
		configs = nil
	}
	return enabled, configs, nil
}

// parseCIDRList parses a comma-separated list of CIDR prefixes or bare IP addresses.
func parseCIDRList(raw string) ([]netip.Prefix, error) {
	return netguard.ParseCIDRs(raw)
}

// --- Structured Logging ---

type logFlags struct {
	Format string
	Level  string
}

func addLogFlags(fs *flag.FlagSet, defaultFormat, defaultLevel string) *logFlags {
	cfg := &logFlags{}
	fs.StringVar(&cfg.Format, "log-format", defaultFormat, "log output format: text | json (env: FUSHINBAN_LOG_FORMAT)")
	fs.StringVar(&cfg.Level, "log-level", defaultLevel, "log verbosity: debug | info | warn | error (env: FUSHINBAN_LOG_LEVEL)")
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
	fs.StringVar(&cfg.CertFile, "rpc-tls-cert", envStr("FUSHINBAN_RPC_TLS_CERT", ""), "path to inter-daemon RPC TLS certificate PEM")
	fs.StringVar(&cfg.KeyFile, "rpc-tls-key", envStr("FUSHINBAN_RPC_TLS_KEY", ""), "path to inter-daemon RPC TLS private key PEM")
	fs.StringVar(&cfg.CAFile, "rpc-tls-ca", envStr("FUSHINBAN_RPC_TLS_CA", ""), "path to inter-daemon RPC TLS CA PEM (enables mTLS when set)")
	return cfg
}

type rpcSecurityFlags struct {
	Token            string
	RoleTokensRaw    string
	MetricsToken     string
	AllowLoopback    bool
	TLS              *rpc.TLSConfig
	DevMode          bool
	AllowInsecureRPC bool
}

func addRPCSecurityFlags(fs *flag.FlagSet) *rpcSecurityFlags {
	cfg := &rpcSecurityFlags{
		TLS: addTLSFlags(fs),
	}
	fs.StringVar(&cfg.Token, "token", envStr("FUSHINBAN_RPC_TOKEN", ""), "shared inter-daemon RPC token")
	fs.StringVar(&cfg.RoleTokensRaw, "rpc-role-tokens", envStr("FUSHINBAN_RPC_ROLE_TOKENS", ""), "comma-separated per-role RPC tokens (arbiter=tok1,scheduler=tok2,...)")
	fs.StringVar(&cfg.MetricsToken, "metrics-token", envStr("FUSHINBAN_METRICS_TOKEN", ""), "secret accepted by GET /metrics, as a bearer token or X-Metrics-Token (required on the public API when set)")
	fs.BoolVar(&cfg.AllowLoopback, "rpc-allow-loopback", envBool("FUSHINBAN_RPC_ALLOW_LOOPBACK", true), "allow unauthenticated RPC from loopback when no tokens or mTLS CA are configured")
	fs.BoolVar(&cfg.DevMode, "dev-mode", envBool("FUSHINBAN_DEV_MODE", false), "enable development mode (relaxes production security checks)")
	fs.BoolVar(&cfg.AllowInsecureRPC, "allow-insecure-rpc", envBool("FUSHINBAN_ALLOW_INSECURE_RPC", false), "allow unauthenticated RPC on non-loopback addresses (unsafe in production)")
	return cfg
}

func (c *rpcSecurityFlags) buildAuthOptions() (rpc.AuthOptions, error) {
	roleTokens, err := rpc.ParseRoleTokens(c.RoleTokensRaw)
	if err != nil {
		return rpc.AuthOptions{}, fmt.Errorf("parse --rpc-role-tokens: %w", err)
	}
	return rpc.AuthOptions{
		AllowInsecure: c.AllowInsecureRPC || c.DevMode,
		AllowLoopback: c.AllowLoopback,
		RequireMTLS:   strings.TrimSpace(c.TLS.CAFile) != "",
		RoleTokens:    roleTokens,
		MetricsToken:  strings.TrimSpace(c.MetricsToken),
	}, nil
}

func (c *rpcSecurityFlags) prepare(listenAddr string, logger *slog.Logger) (rpc.AuthOptions, *tls.Config, error) {
	authOpts, err := c.buildAuthOptions()
	if err != nil {
		return rpc.AuthOptions{}, nil, err
	}
	if err := validateRPCSecurityWithAuth(listenAddr, c.Token, authOpts.RoleTokens, *c.TLS, c.AllowInsecureRPC, c.DevMode, logger); err != nil {
		return rpc.AuthOptions{}, nil, err
	}
	serverTLS, err := prepareServerTLS(*c.TLS)
	if err != nil {
		return rpc.AuthOptions{}, nil, err
	}
	return authOpts, serverTLS, nil
}

type apiFlags struct {
	Addr                  string
	TLSCert               string
	TLSKey                string
	CORSOrigins           string
	TrustedProxies        string
	DevMode               bool
	AllowInsecureCookies  bool
	MetricsToken          string
	ProtectMetrics        bool
	JWTSecret             string
	JWTPreviousSecret     string
	AdminUser             string
	AdminPassword         string
	MaxSSEPerUser         int
	MaxSSEGlobal          int
	MaxConcurrentScans    int
	OIDCIssuerURL         string
	OIDCClientID          string
	OIDCClientSecret      string
	OIDCRedirectURL       string
	OIDCScopes            string
	OIDCAdminGroups       string
	OIDCOperatorGroups    string
	OIDCDefaultRole       string
	OIDCDisplayName       string
	OIDCAllowFormPost     bool
	OIDCAllowHS256        bool
	OIDCAllowInsecureHTTP bool
	OIDCAllowedCIDRs      string
	HTPasswdFile          string
	HTPasswdDefaultRole   string
	CGIConfigFile         string
	PacksDir              string
	DiscoveryAllowedCIDRs string

	rpcSec         *rpcSecurityFlags
	oidcFlagsBound bool
	discoveryCIDRs []netip.Prefix
	oidcCIDRs      []netip.Prefix
	cidrsValidated bool
}

// addRPCAndAPIFlags registers both inter-daemon RPC security flags and public HTTP API flags
// on fs, sharing --dev-mode and --metrics-token cleanly without duplicate registration or manual copying.
func addRPCAndAPIFlags(fs *flag.FlagSet) (*rpcSecurityFlags, *apiFlags) {
	rpcSec := addRPCSecurityFlags(fs)
	apiCfg := addAPIFlagsWithShared(fs, rpcSec)
	return rpcSec, apiCfg
}

func addAPIFlags(fs *flag.FlagSet) *apiFlags {
	return addAPIFlagsWithShared(fs, nil)
}

func addAPIFlagsWithShared(fs *flag.FlagSet, rpcSec *rpcSecurityFlags) *apiFlags {
	cfg := &apiFlags{
		rpcSec:         rpcSec,
		oidcFlagsBound: true,
	}
	fs.StringVar(&cfg.Addr, "api-addr", envStr("FUSHINBAN_API_ADDR", ":8090"), "public HTTP API listen address")
	fs.StringVar(&cfg.TLSCert, "api-tls-cert", envStr("FUSHINBAN_API_TLS_CERT", ""), "path to public API TLS certificate PEM")
	fs.StringVar(&cfg.TLSKey, "api-tls-key", envStr("FUSHINBAN_API_TLS_KEY", ""), "path to public API TLS private key PEM")
	fs.StringVar(&cfg.CORSOrigins, "cors-origins", envStr("FUSHINBAN_CORS_ORIGINS", ""), "comma-separated allowed CORS origins")
	fs.StringVar(&cfg.TrustedProxies, "trusted-proxies", envStr("FUSHINBAN_TRUSTED_PROXIES", ""), "comma-separated trusted reverse-proxy CIDRs or IPs")
	if rpcSec == nil {
		fs.BoolVar(&cfg.DevMode, "dev-mode", envBool("FUSHINBAN_DEV_MODE", false), "enable development mode (relaxes JWT secret, cookie, and RPC checks)")
	}
	fs.BoolVar(&cfg.AllowInsecureCookies, "allow-insecure-cookies", envBool("FUSHINBAN_ALLOW_INSECURE_COOKIES", false), "omit Secure attribute on session/OIDC cookies (auto-enabled with --dev-mode)")
	fs.BoolVar(&cfg.ProtectMetrics, "protect-metrics", envBool("FUSHINBAN_PROTECT_METRICS", false), "require authentication for GET /metrics")
	fs.StringVar(&cfg.JWTSecret, "jwt-secret", envStr("FUSHINBAN_JWT_SECRET", ""), "JWT signing secret (>=32 bytes required unless --dev-mode)")
	fs.StringVar(&cfg.JWTPreviousSecret, "jwt-previous-secret", envStr("FUSHINBAN_JWT_PREVIOUS_SECRET", ""), "optional previous JWT signing secret accepted during key rotation")
	fs.StringVar(&cfg.AdminUser, "admin-user", envStr("FUSHINBAN_ADMIN_USER", "admin"), "initial admin username")
	fs.StringVar(&cfg.AdminPassword, "admin-password", envStr("FUSHINBAN_ADMIN_PASSWORD", defaultAdminPassword), "initial admin password")
	fs.IntVar(&cfg.MaxSSEPerUser, "max-sse-per-user", envInt("FUSHINBAN_MAX_SSE_PER_USER", 0), "maximum concurrent SSE streams per authenticated user (0=default)")
	fs.IntVar(&cfg.MaxSSEGlobal, "max-sse-global", envInt("FUSHINBAN_MAX_SSE_GLOBAL", 0), "maximum global concurrent SSE streams (0=default)")
	fs.IntVar(&cfg.MaxConcurrentScans, "max-concurrent-scans", envInt("FUSHINBAN_MAX_CONCURRENT_SCANS", 0), "maximum concurrent API network discovery scans (0=default)")
	fs.StringVar(&cfg.OIDCIssuerURL, "oidc-issuer-url", envStr("FUSHINBAN_OIDC_ISSUER_URL", ""), "OIDC provider issuer URL")
	fs.StringVar(&cfg.OIDCClientID, "oidc-client-id", envStr("FUSHINBAN_OIDC_CLIENT_ID", ""), "OIDC client ID")
	fs.StringVar(&cfg.OIDCClientSecret, "oidc-client-secret", envStr("FUSHINBAN_OIDC_CLIENT_SECRET", ""), "OIDC client secret")
	fs.StringVar(&cfg.OIDCRedirectURL, "oidc-redirect-url", envStr("FUSHINBAN_OIDC_REDIRECT_URL", ""), "OIDC callback redirect URL")
	fs.StringVar(&cfg.OIDCScopes, "oidc-scopes", envStr("FUSHINBAN_OIDC_SCOPES", ""), "OIDC scopes (default: openid profile email groups)")
	fs.StringVar(&cfg.OIDCAdminGroups, "oidc-admin-groups", envStr("FUSHINBAN_OIDC_ADMIN_GROUPS", ""), "comma-separated OIDC groups mapped to admin role")
	fs.StringVar(&cfg.OIDCOperatorGroups, "oidc-operator-groups", envStr("FUSHINBAN_OIDC_OPERATOR_GROUPS", ""), "comma-separated OIDC groups mapped to operator role")
	fs.StringVar(&cfg.OIDCDefaultRole, "oidc-default-role", envStr("FUSHINBAN_OIDC_DEFAULT_ROLE", ""), "default role for OIDC users without matching groups")
	fs.StringVar(&cfg.OIDCDisplayName, "oidc-display-name", envStr("FUSHINBAN_OIDC_DISPLAY_NAME", ""), "OIDC provider display name in login UI")
	fs.BoolVar(&cfg.OIDCAllowFormPost, "oidc-allow-form-post", envBool("FUSHINBAN_OIDC_ALLOW_FORM_POST", false), "allow cross-site form_post OIDC callbacks (sets SameSite=None; Secure)")
	fs.BoolVar(&cfg.OIDCAllowHS256, "oidc-allow-hs256", envBool("FUSHINBAN_OIDC_ALLOW_HS256", false), "allow HS256-signed OIDC ID tokens (requires client secret; default requires RS256/ES256)")
	fs.BoolVar(&cfg.OIDCAllowInsecureHTTP, "oidc-allow-insecure-http", envBool("FUSHINBAN_OIDC_ALLOW_INSECURE_HTTP", false), "allow http:// OIDC provider endpoints (development only)")
	fs.StringVar(&cfg.OIDCAllowedCIDRs, "oidc-allowed-cidrs", envStr("FUSHINBAN_OIDC_ALLOWED_CIDRS", ""), "comma-separated CIDRs permitted for outbound OIDC provider requests")
	fs.StringVar(&cfg.HTPasswdFile, "htpasswd-file", envStr("FUSHINBAN_HTPASSWD_FILE", ""), "optional Apache htpasswd file fallback for local login (bcrypt/$apr1$/{SHA})")
	fs.StringVar(&cfg.HTPasswdDefaultRole, "htpasswd-default-role", envStr("FUSHINBAN_HTPASSWD_DEFAULT_ROLE", "viewer"), "default RBAC role for authenticated htpasswd users (admin|operator|viewer)")
	fs.StringVar(&cfg.CGIConfigFile, "cgi-config-file", envStr("FUSHINBAN_CGI_CONFIG_FILE", ""), "optional cgi.cfg of Nagios, for the rights and the look of the pages under /nagios/")
	fs.StringVar(&cfg.PacksDir, "packs-dir", envStr("FUSHINBAN_PACKS_DIR", ""), "optional directory of custom monitoring packs overlaid onto built-in packs")
	fs.StringVar(&cfg.DiscoveryAllowedCIDRs, "discovery-allowed-cidrs", envStr("FUSHINBAN_DISCOVERY_ALLOWED_CIDRS", ""), "comma-separated CIDRs permitted for API network discovery scans")
	return cfg
}

func (c *apiFlags) isDevMode() bool {
	if c.rpcSec != nil {
		return c.rpcSec.DevMode
	}
	return c.DevMode
}

func (c *apiFlags) effectiveMetricsToken() string {
	if c.rpcSec != nil {
		return c.rpcSec.MetricsToken
	}
	return c.MetricsToken
}

func (c *apiFlags) effectiveAllowInsecureCookies() bool {
	return c.AllowInsecureCookies || c.isDevMode()
}

func (c *apiFlags) oidcConfig() *api.OIDCConfig {
	allowedCIDRs := c.oidcCIDRs
	if !c.cidrsValidated && strings.TrimSpace(c.OIDCAllowedCIDRs) != "" {
		if parsed, err := parseCIDRList(c.OIDCAllowedCIDRs); err == nil {
			allowedCIDRs = parsed
		} else {
			slog.Warn("ignoring invalid --oidc-allowed-cidrs / FUSHINBAN_OIDC_ALLOWED_CIDRS", "value", c.OIDCAllowedCIDRs, "err", err)
		}
	}
	allowFormPost := c.OIDCAllowFormPost
	allowHS256 := c.OIDCAllowHS256
	if !c.oidcFlagsBound {
		allowFormPost = allowFormPost || envBool("FUSHINBAN_OIDC_ALLOW_FORM_POST", false)
		allowHS256 = allowHS256 || envBool("FUSHINBAN_OIDC_ALLOW_HS256", false)
	}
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
		AllowFormPost:        allowFormPost,
		AllowHS256:           allowHS256,
		AllowedCIDRs:         append([]netip.Prefix(nil), allowedCIDRs...),
	}
}

const maxAdminPasswordBytes = 72

func (c *apiFlags) validateAndPrepare(logger *slog.Logger) ([]netip.Prefix, *tls.Config, *packs.Registry, error) {
	devMode := c.isDevMode()
	if err := api.ValidateSecret(c.JWTSecret, devMode); err != nil {
		return nil, nil, nil, fmt.Errorf("invalid JWT secret: %w (set --jwt-secret / FUSHINBAN_JWT_SECRET >=32 bytes or pass --dev-mode for local development)", err)
	}
	if len(c.AdminPassword) > maxAdminPasswordBytes {
		return nil, nil, nil, fmt.Errorf("invalid --admin-password / FUSHINBAN_ADMIN_PASSWORD: password exceeds bcrypt maximum of %d bytes", maxAdminPasswordBytes)
	}
	if !devMode && (isDefaultPassword(c.AdminPassword) || len(c.AdminPassword) < 8) {
		return nil, nil, nil, fmt.Errorf("invalid --admin-password / FUSHINBAN_ADMIN_PASSWORD: default password %q and passwords shorter than 8 bytes are rejected unless --dev-mode is enabled", defaultAdminPassword)
	}
	if c.MaxSSEPerUser < 0 {
		return nil, nil, nil, fmt.Errorf("invalid --max-sse-per-user %d: must be >= 0", c.MaxSSEPerUser)
	}
	if c.MaxSSEGlobal < 0 {
		return nil, nil, nil, fmt.Errorf("invalid --max-sse-global %d: must be >= 0", c.MaxSSEGlobal)
	}
	if c.MaxConcurrentScans < 0 {
		return nil, nil, nil, fmt.Errorf("invalid --max-concurrent-scans %d: must be >= 0", c.MaxConcurrentScans)
	}
	apiTLS, err := prepareOptionalServerTLS(c.TLSCert, c.TLSKey, "", "api")
	if err != nil {
		return nil, nil, nil, err
	}
	trustedProxies, err := parseCIDRList(c.TrustedProxies)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse --trusted-proxies: %w", err)
	}
	discoveryCIDRs, err := parseCIDRList(c.DiscoveryAllowedCIDRs)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse --discovery-allowed-cidrs: %w", err)
	}
	oidcCIDRs, err := parseCIDRList(c.OIDCAllowedCIDRs)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse --oidc-allowed-cidrs: %w", err)
	}
	c.discoveryCIDRs = discoveryCIDRs
	c.oidcCIDRs = oidcCIDRs
	c.cidrsValidated = true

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

// findCGIConfig takes the cgi.cfg that sits beside the configuration, unless a flag names one.
func (c *apiFlags) findCGIConfig(dir string) {
	path := filepath.Join(dir, "cgi.cfg")
	if info, err := os.Stat(path); c.CGIConfigFile == "" && err == nil && info.Mode().IsRegular() {
		c.CGIConfigFile = path
	}
}

// discoveryPolicy tells which addresses discovery scans and sources may reach, empty for the default
// that refuses private ones.
func (c *apiFlags) discoveryPolicy() netguard.Policy {
	discoveryCIDRs := c.discoveryCIDRs
	if !c.cidrsValidated && strings.TrimSpace(c.DiscoveryAllowedCIDRs) != "" {
		if parsed, err := parseCIDRList(c.DiscoveryAllowedCIDRs); err == nil {
			discoveryCIDRs = parsed
		}
	}
	p := netguard.DefaultStrictPolicy()
	switch {
	case len(discoveryCIDRs) > 0:
		p.AllowedCIDRs = append([]netip.Prefix(nil), discoveryCIDRs...)
	case c.isDevMode():
		p.AllowLoopback = true
		p.AllowPrivate = true
	}
	return p
}

func (c *apiFlags) buildServer(brk api.BrokerBackend, st store.Store, trustedProxies []netip.Prefix, packReg *packs.Registry, retPolicy store.RetentionPolicy, logger *slog.Logger) *api.Server {
	var discoveryPolicy *netguard.Policy
	if p := c.discoveryPolicy(); p.AllowPrivate || len(p.AllowedCIDRs) > 0 {
		discoveryPolicy = &p
	}

	return api.NewServer(api.Options{
		Broker:               brk,
		Store:                st,
		Packs:                packReg,
		RetentionPolicy:      retPolicy,
		JWTSecret:            c.JWTSecret,
		PreviousJWTSecret:    c.JWTPreviousSecret,
		CORSOrigins:          splitCSV(c.CORSOrigins),
		TrustedProxies:       trustedProxies,
		DiscoveryPolicy:      discoveryPolicy,
		MetricsToken:         c.effectiveMetricsToken(),
		ProtectMetrics:       c.ProtectMetrics,
		AllowInsecureCookies: c.effectiveAllowInsecureCookies(),
		MaxSSEPerUser:        c.MaxSSEPerUser,
		MaxSSEGlobal:         c.MaxSSEGlobal,
		MaxConcurrentScans:   c.MaxConcurrentScans,
		OIDC:                 c.oidcConfig(),
		HTPasswdFile:         strings.TrimSpace(c.HTPasswdFile),
		HTPasswdDefaultRole:  strings.TrimSpace(c.HTPasswdDefaultRole),
		CGIConfigFile:        strings.TrimSpace(c.CGIConfigFile),
		Logger:               logger,
	})
}

func (c *apiFlags) seedAdmin(ctx context.Context, srv *api.Server, st store.AuthStore, logger *slog.Logger) error {
	if err := srv.Auth().SeedDefaultAdmin(ctx, st, c.AdminUser, c.AdminPassword); err != nil {
		return fmt.Errorf("seed default admin: %w", err)
	}
	if strings.TrimSpace(c.AdminPassword) == "" || isDefaultPassword(c.AdminPassword) {
		logger.Warn("default admin password in use; change FUSHINBAN_ADMIN_PASSWORD in production", "username", c.AdminUser)
	}
	return nil
}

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

type pluginExecutionFlags struct {
	AllowExternal       bool
	PluginDir           string
	CredentialsDir      string
	AllowLoopbackProbes bool
}

func addNagiosFilesFlag(fs *flag.FlagSet) *bool {
	return fs.Bool("nagios-files", envBool("FUSHINBAN_NAGIOS_FILES", false),
		"read and write the files that nagios.cfg names, as Nagios does: status_file, object_cache_file, log_file, state_retention_file, *_perfdata_file, command_file, check_result_path, query_socket, lock_file")
}

// addExternalProgramFlags is for the daemons that run programs but no checks.
func addExternalProgramFlags(fs *flag.FlagSet) *pluginExecutionFlags {
	cfg := &pluginExecutionFlags{}
	fs.BoolVar(&cfg.AllowExternal, "allow-external-plugins", envBool("FUSHINBAN_ALLOW_EXTERNAL_PLUGINS", false), "allow external plugin binaries")
	fs.StringVar(&cfg.PluginDir, "plugin-dir", envStr("FUSHINBAN_PLUGIN_DIR", ""), "allowed external plugin directory")
	return cfg
}

func addPluginExecutionFlags(fs *flag.FlagSet) *pluginExecutionFlags {
	cfg := addExternalProgramFlags(fs)
	fs.StringVar(&cfg.CredentialsDir, "credentials-dir", envStr("FUSHINBAN_CREDENTIALS_DIR", ""), "confined directory for file-based cloud plugin credentials (e.g. GCP service account JSON; disabled when empty)")
	fs.BoolVar(&cfg.AllowLoopbackProbes, "allow-loopback-probes", envBool("FUSHINBAN_ALLOW_LOOPBACK_PROBES", false), "allow built-in checks to probe loopback addresses (auto-enabled with --dev-mode)")
	return cfg
}

type livestatusFlags struct {
	Addr                    string
	SocketPath              string
	AllowedCIDRs            string
	TLSCert                 string
	TLSKey                  string
	TLSCA                   string
	AllowInsecureLivestatus bool
	Role                    string
}

func addLivestatusFlags(fs *flag.FlagSet) *livestatusFlags {
	cfg := &livestatusFlags{}
	fs.StringVar(&cfg.Addr, "livestatus-addr", envStrAllowEmpty("FUSHINBAN_LIVESTATUS_ADDR", defaultLivestatusAddr), "TCP Livestatus listen address (empty disables)")
	fs.StringVar(&cfg.SocketPath, "livestatus-socket", envStr("FUSHINBAN_LIVESTATUS_SOCKET", ""), "optional Unix socket path for Livestatus (empty disables)")
	fs.StringVar(&cfg.AllowedCIDRs, "livestatus-allowed-cidrs", envStr("FUSHINBAN_LIVESTATUS_ALLOWED_CIDRS", ""), "comma-separated CIDR prefixes/IPs allowed to connect to TCP Livestatus")
	fs.StringVar(&cfg.TLSCert, "livestatus-tls-cert", envStr("FUSHINBAN_LIVESTATUS_TLS_CERT", ""), "path to TCP Livestatus TLS certificate PEM")
	fs.StringVar(&cfg.TLSKey, "livestatus-tls-key", envStr("FUSHINBAN_LIVESTATUS_TLS_KEY", ""), "path to TCP Livestatus TLS private key PEM")
	fs.StringVar(&cfg.TLSCA, "livestatus-tls-ca", envStr("FUSHINBAN_LIVESTATUS_TLS_CA", ""), "path to TCP Livestatus client CA PEM (enables mTLS when set)")
	fs.BoolVar(&cfg.AllowInsecureLivestatus, "allow-insecure-livestatus", envBool("FUSHINBAN_ALLOW_INSECURE_LIVESTATUS", false), "allow unauthenticated TCP Livestatus without CIDR allowlist on non-loopback addresses (unsafe in production)")
	fs.StringVar(&cfg.Role, "livestatus-role", envStr("FUSHINBAN_LIVESTATUS_ROLE", "viewer"), "what TCP Livestatus clients may do: viewer reads the state without its secrets, operator also sends commands, admin also reads the secrets")
	return cfg
}

func (c *livestatusFlags) prepare() (allowedCIDRs []netip.Prefix, tlsCfg *tls.Config, err error) {
	return c.prepareWithLogger(nil)
}

func (c *livestatusFlags) prepareWithLogger(logger *slog.Logger) (allowedCIDRs []netip.Prefix, tlsCfg *tls.Config, err error) {
	if strings.TrimSpace(c.Addr) == "" {
		return nil, nil, nil
	}
	c.Role = strings.ToLower(strings.TrimSpace(c.Role))
	switch c.Role {
	case "", "viewer", "operator", "admin":
	default:
		return nil, nil, fmt.Errorf("--livestatus-role must be viewer, operator or admin, not %q", c.Role)
	}
	allowedCIDRs, err = parseCIDRList(c.AllowedCIDRs)
	if err != nil {
		return nil, nil, fmt.Errorf("parse --livestatus-allowed-cidrs: %w", err)
	}
	tlsCfg, err = prepareOptionalServerTLS(c.TLSCert, c.TLSKey, c.TLSCA, "livestatus")
	if err != nil {
		return nil, nil, err
	}
	if !isLoopbackListenAddr(c.Addr) && len(allowedCIDRs) == 0 && strings.TrimSpace(c.TLSCA) == "" {
		if !c.AllowInsecureLivestatus {
			return nil, nil, fmt.Errorf("refusing to start TCP Livestatus on non-loopback address %q without --livestatus-allowed-cidrs, --livestatus-tls-ca (mTLS), or explicit --allow-insecure-livestatus / FUSHINBAN_ALLOW_INSECURE_LIVESTATUS=true", c.Addr)
		}
		if c.Role != "" && c.Role != "viewer" {
			return nil, nil, fmt.Errorf("refusing --livestatus-role=%s on non-loopback address %q open to everyone: set --livestatus-allowed-cidrs or --livestatus-tls-ca (mTLS)", c.Role, c.Addr)
		}
		if logger != nil {
			logger.Warn("starting non-loopback TCP Livestatus without CIDR allowlist or mTLS CA (explicitly permitted)",
				"addr", c.Addr, "allow_insecure_livestatus", true)
		}
	}
	return allowedCIDRs, tlsCfg, nil
}

type nscaFlags struct {
	Addr              string
	Password          string
	Encryption        int
	AllowedCIDRs      string
	TLSCert           string
	TLSKey            string
	TLSCA             string
	AllowInsecureNSCA bool
	LegacyStaticXORIV bool
}

func addNSCAFlags(fs *flag.FlagSet) *nscaFlags {
	cfg := &nscaFlags{}
	fs.StringVar(&cfg.Addr, "nsca-addr", envStrAllowEmpty("FUSHINBAN_NSCA_ADDR", nsca.DefaultListenAddr), "NSCA v3 TCP listen address (empty disables)")
	fs.StringVar(&cfg.Password, "nsca-password", envStr("FUSHINBAN_NSCA_PASSWORD", ""), "NSCA v3 shared password")
	fs.IntVar(&cfg.Encryption, "nsca-encryption", envInt("FUSHINBAN_NSCA_ENCRYPTION", -1), "NSCA v3 encryption mode (0=none, 1=XOR; default 1 when password set else 0)")
	fs.StringVar(&cfg.AllowedCIDRs, "nsca-allowed-cidrs", envStr("FUSHINBAN_NSCA_ALLOWED_CIDRS", ""), "comma-separated CIDR prefixes/IPs allowed to connect to NSCA v3")
	fs.StringVar(&cfg.TLSCert, "nsca-tls-cert", envStr("FUSHINBAN_NSCA_TLS_CERT", ""), "path to NSCA v3 TLS certificate PEM")
	fs.StringVar(&cfg.TLSKey, "nsca-tls-key", envStr("FUSHINBAN_NSCA_TLS_KEY", ""), "path to NSCA v3 TLS private key PEM")
	fs.StringVar(&cfg.TLSCA, "nsca-tls-ca", envStr("FUSHINBAN_NSCA_TLS_CA", ""), "path to NSCA v3 client CA PEM (enables mTLS when set)")
	fs.BoolVar(&cfg.AllowInsecureNSCA, "allow-insecure-nsca", envBool("FUSHINBAN_ALLOW_INSECURE_NSCA", false), "allow plaintext (non-TLS) NSCA v3 on non-loopback addresses (unsafe in production)")
	fs.BoolVar(&cfg.LegacyStaticXORIV, "nsca-legacy-static-xor-iv", envBool("FUSHINBAN_NSCA_LEGACY_STATIC_XOR_IV", false), "enable legacy send_nsca static XOR IV compatibility (weakens replay resistance)")
	return cfg
}

func (c *nscaFlags) prepareTLS() (*tls.Config, error) {
	return prepareOptionalServerTLS(c.TLSCert, c.TLSKey, c.TLSCA, "nsca")
}

func (c *nscaFlags) prepare() (allowedCIDRs []netip.Prefix, tlsCfg *tls.Config, err error) {
	return c.prepareWithLogger(nil)
}

func (c *nscaFlags) prepareWithLogger(logger *slog.Logger) (allowedCIDRs []netip.Prefix, tlsCfg *tls.Config, err error) {
	if strings.TrimSpace(c.Addr) == "" {
		return nil, nil, nil
	}
	if c.Encryption == nsca.EncryptXOR && strings.TrimSpace(c.Password) == "" {
		return nil, nil, fmt.Errorf("refusing to start NSCA listener with --nsca-encryption=%d (XOR) and empty --nsca-password / FUSHINBAN_NSCA_PASSWORD", nsca.EncryptXOR)
	}
	allowedCIDRs, err = parseCIDRList(c.AllowedCIDRs)
	if err != nil {
		return nil, nil, fmt.Errorf("parse --nsca-allowed-cidrs: %w", err)
	}
	tlsCfg, err = c.prepareTLS()
	if err != nil {
		return nil, nil, err
	}
	if !isLoopbackListenAddr(c.Addr) && tlsCfg == nil {
		if !c.AllowInsecureNSCA {
			return nil, nil, fmt.Errorf("refusing to start NSCA listener on non-loopback address %q without TLS (--nsca-tls-cert and --nsca-tls-key) or explicit --allow-insecure-nsca / FUSHINBAN_ALLOW_INSECURE_NSCA=true (--nsca-allowed-cidrs alone does not encrypt NSCA transport)", c.Addr)
		}
		if logger != nil {
			logger.Warn("starting non-loopback NSCA listener without TLS (explicitly permitted; NSCA XOR does not provide transport encryption)",
				"addr", c.Addr, "allow_insecure_nsca", true)
		}
	}
	if c.LegacyStaticXORIV && logger != nil {
		logger.Warn("NSCA legacy static XOR IV mode enabled (reuses init IV per packet for send_nsca compatibility; prefer TLS)")
	}
	return allowedCIDRs, tlsCfg, nil
}

type snmpTrapFlags struct {
	Addr         string
	Community    string
	UsersFile    string
	AllowedCIDRs string
}

func addSNMPTrapFlags(fs *flag.FlagSet) *snmpTrapFlags {
	cfg := &snmpTrapFlags{}
	fs.StringVar(&cfg.Addr, "snmp-trap-addr", envStr("FUSHINBAN_SNMP_TRAP_ADDR", ""), "UDP listen address for SNMP traps, e.g. :162 (empty disables)")
	fs.StringVar(&cfg.Community, "snmp-trap-community", envStr("FUSHINBAN_SNMP_TRAP_COMMUNITY", ""), "comma-separated communities accepted for SNMP v1 and v2c traps (empty refuses them)")
	fs.StringVar(&cfg.UsersFile, "snmp-trap-users-file", envStr("FUSHINBAN_SNMP_TRAP_USERS_FILE", ""), "file with the createUser lines of snmptrapd.conf, for SNMPv3 traps")
	fs.StringVar(&cfg.AllowedCIDRs, "snmp-trap-allowed-cidrs", envStr("FUSHINBAN_SNMP_TRAP_ALLOWED_CIDRS", ""), "comma-separated CIDR prefixes/IPs allowed to send SNMP traps")
	return cfg
}

func (c *snmpTrapFlags) prepare() (receiver.SNMPTrapOptions, error) {
	out := receiver.SNMPTrapOptions{Addr: strings.TrimSpace(c.Addr)}
	if out.Addr == "" {
		return out, nil
	}
	var err error
	if out.AllowedCIDRs, err = parseCIDRList(c.AllowedCIDRs); err != nil {
		return out, fmt.Errorf("parse --snmp-trap-allowed-cidrs: %w", err)
	}
	var users []plugins.TrapUser
	if c.UsersFile != "" {
		f, err := os.Open(c.UsersFile)
		if err != nil {
			return out, fmt.Errorf("open --snmp-trap-users-file: %w", err)
		}
		defer func() { _ = f.Close() }()
		if users, err = plugins.ReadTrapUsers(f); err != nil {
			return out, fmt.Errorf("read %s: %w", c.UsersFile, err)
		}
	}
	communities := splitCSV(c.Community)
	if len(communities) == 0 && len(users) == 0 {
		return out, errors.New("receiving SNMP traps needs --snmp-trap-community / FUSHINBAN_SNMP_TRAP_COMMUNITY, or --snmp-trap-users-file / FUSHINBAN_SNMP_TRAP_USERS_FILE")
	}
	out.Decoder, err = plugins.NewTrapDecoder(communities, users)
	return out, err
}

type notifierFlags struct {
	AllowedCIDRs string
	AllowPrivate bool
}

func addNotifierFlags(fs *flag.FlagSet) *notifierFlags {
	cfg := &notifierFlags{}
	fs.StringVar(&cfg.AllowedCIDRs, "notifier-allowed-cidrs", envStr("FUSHINBAN_NOTIFIER_ALLOWED_CIDRS", ""), "comma-separated CIDR prefixes/IPs permitted for outbound webhook/SMTP notifications")
	fs.BoolVar(&cfg.AllowPrivate, "allow-private-notifiers", envBool("FUSHINBAN_ALLOW_PRIVATE_NOTIFIERS", false), "allow outbound webhook/SMTP notifications to private RFC1918/ULA addresses")
	return cfg
}

func (c *notifierFlags) buildPolicy() (policy netguard.Policy, configured bool, err error) {
	cidrs, err := parseCIDRList(c.AllowedCIDRs)
	if err != nil {
		return netguard.Policy{}, false, fmt.Errorf("parse --notifier-allowed-cidrs: %w", err)
	}
	if !c.AllowPrivate && len(cidrs) == 0 {
		return netguard.DefaultStrictPolicy(), false, nil
	}
	p := netguard.DefaultStrictPolicy()
	p.AllowPrivate = c.AllowPrivate
	p.AllowedCIDRs = cidrs
	return p, true, nil
}

func warnIfUnconfinedExternalPlugins(allowExt bool, pluginDir string, logger *slog.Logger, component string) {
	if allowExt && strings.TrimSpace(pluginDir) == "" && logger != nil {
		logger.Warn("allow-external-plugins is set without --plugin-dir / FUSHINBAN_PLUGIN_DIR; external binary execution fails closed unless confined to a plugin directory",
			"component", component)
	}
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
	cfg, err := rpc.TLSConfig{CertFile: certFile, KeyFile: keyFile, CAFile: caFile}.StrictServerTLSConfig()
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
	return validateRPCSecurityWithAuth(listenAddr, token, nil, tlsCfg, allowInsecureRPC, devMode, logger)
}

func validateRPCSecurityWithAuth(listenAddr, token string, roleTokens map[string]string, tlsCfg rpc.TLSConfig, allowInsecureRPC, devMode bool, logger *slog.Logger) error {
	if isLoopbackListenAddr(listenAddr) {
		return nil
	}
	if strings.TrimSpace(token) != "" || len(roleTokens) > 0 {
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
	return fmt.Errorf("refusing to start RPC listener on non-loopback address %q without FUSHINBAN_RPC_TOKEN (--token), FUSHINBAN_RPC_ROLE_TOKENS (--rpc-role-tokens), or mTLS CA (--rpc-tls-ca); set a token, configure mTLS, or pass --allow-insecure-rpc / --dev-mode", listenAddr)
}

// isDefaultPassword tells whether a password is one that the documentation gives, or gave.
func isDefaultPassword(password string) bool {
	return password == defaultAdminPassword || password == formername.OldDefaultAdminPassword
}
