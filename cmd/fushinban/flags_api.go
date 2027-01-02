// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/cepalle/fushinban/internal/api"
	"github.com/cepalle/fushinban/internal/formername"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/packs"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
)

// --- Inter-Daemon RPC Security & Public HTTP API Flags ---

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
		if parsed, err := netguard.ParseCIDRs(c.OIDCAllowedCIDRs); err == nil {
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
	trustedProxies, err := netguard.ParseCIDRs(c.TrustedProxies)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse --trusted-proxies: %w", err)
	}
	discoveryCIDRs, err := netguard.ParseCIDRs(c.DiscoveryAllowedCIDRs)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse --discovery-allowed-cidrs: %w", err)
	}
	oidcCIDRs, err := netguard.ParseCIDRs(c.OIDCAllowedCIDRs)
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
		if parsed, err := netguard.ParseCIDRs(c.DiscoveryAllowedCIDRs); err == nil {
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

func (c *apiFlags) buildServer(brk api.BrokerBackend, st store.Store, trustedProxies []netip.Prefix, packReg *packs.Registry, retPolicy store.RetentionPolicy, notifierPolicy *netguard.Policy, logger *slog.Logger) *api.Server {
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
		NotifierPolicy:       notifierPolicy,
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

func validateRPCSecurity(listenAddr, token string, tlsCfg rpc.TLSConfig, allowInsecureRPC, devMode bool, logger *slog.Logger) error {
	return validateRPCSecurityWithAuth(listenAddr, token, nil, tlsCfg, allowInsecureRPC, devMode, logger)
}

func validateRPCSecurityWithAuth(listenAddr, token string, roleTokens map[string]string, tlsCfg rpc.TLSConfig, allowInsecureRPC, devMode bool, logger *slog.Logger) error {
	if netguard.IsLoopbackListenAddr(listenAddr) {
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
