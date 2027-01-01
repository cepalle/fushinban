// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/store"
)

const (
	defaultOIDCScopes       = "openid profile email groups"
	defaultOIDCDisplayName  = "SSO"
	defaultOIDCRole         = "viewer"
	defaultOIDCLoginURL     = "/api/v1/auth/oidc/login"
	defaultOIDCStateTTL     = 10 * time.Minute
	defaultOIDCDiscoveryTTL = 15 * time.Minute
	defaultOIDCJWKSTTL      = 15 * time.Minute
	minForcedJWKSRefresh    = time.Minute
	defaultOIDCMaxStates    = 4096
	maxOIDCCallbackBody     = 64 << 10
	oidcPasswordPlaceholder = "!oidc-managed"

	// OIDCStateCookieName binds an OIDC authorization flow to the initiating browser session.
	OIDCStateCookieName = "fushinban_oidc_state"
	// HostOIDCStateCookieName is the __Host- prefixed OIDC state cookie used on HTTPS origins.
	HostOIDCStateCookieName = "__Host-fushinban_oidc_state"
)

var (
	errOIDCAccountConflict = errors.New("cannot link OIDC identity to existing local password account")
	errOIDCSubjectMismatch = errors.New("userinfo subject mismatch")
)

// OIDCAuthStateData aliases store.OIDCState so Store implementations directly satisfy OIDCStateStore.
type OIDCAuthStateData = store.OIDCState

// OIDCStateStore is an optional persistence interface (e.g., PostgreSQL-backed in Wave 1)
// enabling active-active multi-Broker OIDC flows without sticky sessions.
type OIDCStateStore interface {
	SaveOIDCState(ctx context.Context, state string, data OIDCAuthStateData) error
	ConsumeOIDCState(ctx context.Context, state string) (OIDCAuthStateData, bool, error)
}

// OIDCUserStore is an optional store interface (wired in Wave 1) for binding
// OIDC users by immutable (issuer, subject) pair instead of mutable usernames.
type OIDCUserStore interface {
	GetUserByOIDC(ctx context.Context, issuer, subject string) (*store.User, error)
	CreateOIDCUser(ctx context.Context, u store.User, issuer, subject string) (*store.User, error)
}

// AuditAppender is an optional store interface for recording OIDC login audit entries.
type AuditAppender interface {
	AppendAudit(ctx context.Context, actor, action, target string, details json.RawMessage) error
}

// OIDCConfig configures OpenID Connect / OAuth2 single sign-on.
type OIDCConfig struct {
	IssuerURL            string
	ClientID             string
	ClientSecret         string
	RedirectURL          string
	Scopes               string
	AdminGroups          []string
	OperatorGroups       []string
	DefaultRole          string
	DisplayName          string
	AllowHS256           bool           // Opt-in for HS256 ID tokens; default false (RS256/ES256 only).
	AllowInsecureHTTP    bool           // Opt-in for http:// OIDC endpoints in dev/tests; default false (https:// required).
	AllowInsecureCookies bool           // Opt-in to omit Secure flag on cookies for plain HTTP dev; default false.
	AllowFormPost        bool           // Opt-in to use SameSite=None; Secure for cross-site form_post callbacks.
	AllowedCIDRs         []netip.Prefix // Optional allowlist permitting on-prem RFC1918/custom IdPs under netguard.
	HTTPClient           *http.Client   // Optional HTTP client override for tests; defaults to netguard.NewHTTPClient.
	StateStore           OIDCStateStore // Optional HA state store; defaults to store.(OIDCStateStore) or in-memory map.
}

// Enabled reports whether the minimum required OIDC configuration is present.
func (c OIDCConfig) Enabled() bool {
	return strings.TrimSpace(c.IssuerURL) != "" &&
		strings.TrimSpace(c.ClientID) != "" &&
		strings.TrimSpace(c.RedirectURL) != ""
}

func (c OIDCConfig) normalized() OIDCConfig {
	out := OIDCConfig{
		IssuerURL:            strings.TrimRight(strings.TrimSpace(c.IssuerURL), "/"),
		ClientID:             strings.TrimSpace(c.ClientID),
		ClientSecret:         strings.TrimSpace(c.ClientSecret),
		RedirectURL:          strings.TrimSpace(c.RedirectURL),
		Scopes:               strings.TrimSpace(c.Scopes),
		DefaultRole:          strings.ToLower(strings.TrimSpace(c.DefaultRole)),
		DisplayName:          strings.TrimSpace(c.DisplayName),
		AllowHS256:           c.AllowHS256,
		AllowInsecureHTTP:    c.AllowInsecureHTTP,
		AllowInsecureCookies: c.AllowInsecureCookies,
		AllowFormPost:        c.AllowFormPost,
		AllowedCIDRs:         append([]netip.Prefix(nil), c.AllowedCIDRs...),
		HTTPClient:           c.HTTPClient,
		StateStore:           c.StateStore,
	}
	if out.Scopes == "" {
		out.Scopes = defaultOIDCScopes
	}
	if !isValidRole(out.DefaultRole) {
		out.DefaultRole = defaultOIDCRole
	}
	if out.DisplayName == "" {
		out.DisplayName = defaultOIDCDisplayName
	}
	for _, g := range c.AdminGroups {
		if trimmed := strings.TrimSpace(g); trimmed != "" {
			out.AdminGroups = append(out.AdminGroups, trimmed)
		}
	}
	for _, g := range c.OperatorGroups {
		if trimmed := strings.TrimSpace(g); trimmed != "" {
			out.OperatorGroups = append(out.OperatorGroups, trimmed)
		}
	}
	return out
}

func parseEnvBool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// OIDCConfigFromEnv builds an OIDCConfig from FUSHINBAN_OIDC_* environment variables.
func OIDCConfigFromEnv() OIDCConfig {
	splitCSV := func(raw string) []string {
		var out []string
		for part := range strings.SplitSeq(raw, ",") {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	allowedCIDRs, err := netguard.ParseCIDRs(os.Getenv("FUSHINBAN_OIDC_ALLOWED_CIDRS"))
	if err != nil {
		slog.Warn("invalid FUSHINBAN_OIDC_ALLOWED_CIDRS ignored", "err", err)
	}
	return OIDCConfig{
		IssuerURL:         strings.TrimSpace(os.Getenv("FUSHINBAN_OIDC_ISSUER_URL")),
		ClientID:          strings.TrimSpace(os.Getenv("FUSHINBAN_OIDC_CLIENT_ID")),
		ClientSecret:      strings.TrimSpace(os.Getenv("FUSHINBAN_OIDC_CLIENT_SECRET")),
		RedirectURL:       strings.TrimSpace(os.Getenv("FUSHINBAN_OIDC_REDIRECT_URL")),
		Scopes:            strings.TrimSpace(os.Getenv("FUSHINBAN_OIDC_SCOPES")),
		AdminGroups:       splitCSV(os.Getenv("FUSHINBAN_OIDC_ADMIN_GROUPS")),
		OperatorGroups:    splitCSV(os.Getenv("FUSHINBAN_OIDC_OPERATOR_GROUPS")),
		DefaultRole:       strings.TrimSpace(os.Getenv("FUSHINBAN_OIDC_DEFAULT_ROLE")),
		DisplayName:       strings.TrimSpace(os.Getenv("FUSHINBAN_OIDC_DISPLAY_NAME")),
		AllowFormPost:     parseEnvBool("FUSHINBAN_OIDC_ALLOW_FORM_POST"),
		AllowHS256:        parseEnvBool("FUSHINBAN_OIDC_ALLOW_HS256"),
		AllowInsecureHTTP: parseEnvBool("FUSHINBAN_OIDC_ALLOW_INSECURE_HTTP"),
		AllowedCIDRs:      allowedCIDRs,
	}.normalized()
}

type oidcAuthState struct {
	codeVerifier  string
	nonce         string
	cookieBinding string
	returnTo      string
	expiresAt     time.Time
}

// OIDCProvider implements an OpenID Connect Authorization Code + PKCE (S256) relying party
// using only the Go standard library and netguard SSRF protection.
type OIDCProvider struct {
	cfg                OIDCConfig
	store              store.AuthStore
	tokenVersionReader TokenVersionReader
	oidcUserStore      OIDCUserStore
	audit              AuditAppender
	auth               *AuthManager
	logger             *slog.Logger
	httpClient         *http.Client
	ownsHTTPClient     bool
	stateStore         OIDCStateStore
	discoveryTTL       time.Duration
	jwksTTL            time.Duration
	stateTTL           time.Duration
	nowFn              func() time.Time
	isHTTPS            func(*http.Request) bool

	cacheMu       sync.RWMutex
	discovery     *oidcDiscoveryDoc
	discoveryExp  time.Time
	jwks          *oidcJWKS
	jwksURI       string
	jwksExp       time.Time
	lastJWKSFetch time.Time
	discoverySF   singleflight.Group
	jwksSF        singleflight.Group

	stateMu sync.Mutex
	states  map[string]oidcAuthState
}

// NewOIDCProvider constructs an OIDCProvider wired to the Fushinban AuthStore, AuthManager,
// and an SSRF-safe netguard HTTP client by default.
func NewOIDCProvider(cfg OIDCConfig, st store.AuthStore, auth *AuthManager, logger *slog.Logger) *OIDCProvider {
	if logger == nil {
		logger = slog.Default()
	}
	if isNilInterface(st) {
		st = nil
	}
	norm := cfg.normalized()
	client := norm.HTTPClient
	ownsClient := false
	if client == nil {
		policy := netguard.DefaultStrictPolicy()
		policy.RequireHTTPS = !norm.AllowInsecureHTTP
		policy.AllowedCIDRs = append([]netip.Prefix(nil), norm.AllowedCIDRs...)
		client = netguard.NewHTTPClient(policy, 10*time.Second, false)
		ownsClient = true
	}
	stateSt := norm.StateStore
	if stateSt == nil && st != nil {
		if ss, ok := st.(OIDCStateStore); ok {
			stateSt = ss
		}
	}
	var (
		auditSt   AuditAppender
		tvReader  TokenVersionReader
		oidcUsers OIDCUserStore
	)
	if st != nil {
		if a, ok := st.(AuditAppender); ok {
			auditSt = a
		}
		if tvr, ok := st.(TokenVersionReader); ok {
			tvReader = tvr
		}
		if ous, ok := st.(OIDCUserStore); ok {
			oidcUsers = ous
		}
	}
	return &OIDCProvider{
		cfg:                norm,
		store:              st,
		tokenVersionReader: tvReader,
		oidcUserStore:      oidcUsers,
		audit:              auditSt,
		auth:               auth,
		logger:             logger,
		httpClient:         client,
		ownsHTTPClient:     ownsClient,
		stateStore:         stateSt,
		discoveryTTL:       defaultOIDCDiscoveryTTL,
		jwksTTL:            defaultOIDCJWKSTTL,
		stateTTL:           defaultOIDCStateTTL,
		nowFn:              func() time.Time { return time.Now().UTC() },
		states:             make(map[string]oidcAuthState),
	}
}

// Close releases idle HTTP connections when this provider created its own HTTP client.
func (p *OIDCProvider) Close() {
	if p != nil && p.ownsHTTPClient && p.httpClient != nil {
		p.httpClient.CloseIdleConnections()
	}
}

// Enabled reports whether OIDC SSO is active on this provider.
func (p *OIDCProvider) Enabled() bool {
	return p != nil && p.cfg.Enabled()
}

// Config returns a copy of the normalized OIDC configuration.
func (p *OIDCProvider) Config() OIDCConfig {
	if p == nil {
		return OIDCConfig{}.normalized()
	}
	return p.cfg
}

func (p *OIDCProvider) validateEndpointURL(raw, field string) (*url.URL, error) {
	return validateOIDCEndpointURL(raw, field, p.cfg.AllowInsecureHTTP)
}

func (p *OIDCProvider) storeState(ctx context.Context, state string, entry oidcAuthState) error {
	entry.returnTo = sanitizeOIDCReturnTo(entry.returnTo)
	if p.stateStore != nil {
		return p.stateStore.SaveOIDCState(ctx, state, OIDCAuthStateData{
			CodeVerifier:  entry.codeVerifier,
			Nonce:         entry.nonce,
			CookieBinding: encodeOIDCCookieBinding(entry.cookieBinding, entry.returnTo),
			ExpiresAt:     entry.expiresAt,
		})
	}
	now := p.nowFn()
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	for k, v := range p.states {
		if !now.Before(v.expiresAt) {
			delete(p.states, k)
		}
	}
	if len(p.states) >= defaultOIDCMaxStates {
		// Evict oldest expiring entry to bound memory under flood.
		var oldestKey string
		var oldestExp time.Time
		for k, v := range p.states {
			if oldestKey == "" || v.expiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = v.expiresAt
			}
		}
		if oldestKey != "" {
			delete(p.states, oldestKey)
		}
	}
	p.states[state] = entry
	return nil
}

func (p *OIDCProvider) consumeState(ctx context.Context, state string) (oidcAuthState, bool, error) {
	if p.stateStore != nil {
		data, ok, err := p.stateStore.ConsumeOIDCState(ctx, state)
		if err != nil || !ok {
			return oidcAuthState{}, ok, err
		}
		if !p.nowFn().Before(data.ExpiresAt) {
			return oidcAuthState{}, false, nil
		}
		binding, returnTo := decodeOIDCCookieBinding(data.CookieBinding)
		return oidcAuthState{
			codeVerifier:  data.CodeVerifier,
			nonce:         data.Nonce,
			cookieBinding: binding,
			returnTo:      returnTo,
			expiresAt:     data.ExpiresAt,
		}, true, nil
	}
	now := p.nowFn()
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	for k, v := range p.states {
		if !now.Before(v.expiresAt) {
			delete(p.states, k)
		}
	}
	entry, ok := p.states[state]
	if !ok {
		return oidcAuthState{}, false, nil
	}
	delete(p.states, state)
	if !now.Before(entry.expiresAt) {
		return oidcAuthState{}, false, nil
	}
	return entry, true, nil
}

func (p *OIDCProvider) verifyIDToken(ctx context.Context, doc *oidcDiscoveryDoc, rawToken, expectedNonce string) (*oidcIDTokenClaims, error) {
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 {
		return nil, errors.New("malformed JWT")
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("decode JWT header: %w", err)
	}
	var hdr oidcJWTHeader
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		return nil, fmt.Errorf("unmarshal JWT header: %w", err)
	}

	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("decode JWT signature: %w", err)
	}
	signingInput := parts[0] + "." + parts[1]

	switch hdr.Alg {
	case "RS256", "RS384", "RS512", "PS256", "PS384", "PS512":
		if err := p.verifyJWKS(ctx, doc.JWKSURI, "RSA", hdr.Alg, hdr.Kid, signingInput, sigBytes); err != nil {
			return nil, err
		}
	case "ES256", "ES384", "ES512":
		if err := p.verifyJWKS(ctx, doc.JWKSURI, "EC", hdr.Alg, hdr.Kid, signingInput, sigBytes); err != nil {
			return nil, err
		}
	case "EdDSA":
		if err := p.verifyJWKS(ctx, doc.JWKSURI, "OKP", hdr.Alg, hdr.Kid, signingInput, sigBytes); err != nil {
			return nil, err
		}
	case "HS256":
		if !p.cfg.AllowHS256 {
			return nil, errors.New("HS256 id_token is disabled by default (asymmetric JWS required)")
		}
		if p.cfg.ClientSecret == "" {
			return nil, errors.New("HS256 id_token requires client_secret")
		}
		mac := hmac.New(sha256.New, []byte(p.cfg.ClientSecret))
		mac.Write([]byte(signingInput))
		if !hmac.Equal(mac.Sum(nil), sigBytes) {
			return nil, errors.New("invalid HS256 signature")
		}
	default:
		return nil, fmt.Errorf("unsupported JWT algorithm %q", hdr.Alg)
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("decode JWT payload: %w", err)
	}
	var claims oidcIDTokenClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, fmt.Errorf("unmarshal JWT claims: %w", err)
	}

	if err := p.validateClaims(&claims, doc, expectedNonce); err != nil {
		return nil, err
	}
	return &claims, nil
}

func (p *OIDCProvider) verifyJWKS(ctx context.Context, jwksURI, kty, alg, kid, signingInput string, sigBytes []byte) error {
	hashAlg, digest, err := hashForJWSAlg(alg, []byte(signingInput))
	if err != nil {
		return err
	}
	tryVerify := func(keys []oidcJWK) (bool, error) {
		return verifyJWSWithKeys(keys, kty, alg, kid, hashAlg, digest, sigBytes)
	}

	p.cacheMu.RLock()
	prevFetch := p.lastJWKSFetch
	p.cacheMu.RUnlock()

	jwks, err := p.getJWKS(ctx, jwksURI, false)
	if err != nil {
		return err
	}
	hadCandidates, verifyErr := tryVerify(jwks.Keys)
	if hadCandidates && verifyErr == nil {
		return nil
	}

	// Force a throttled JWKS refresh (at most 1/min) on missing kid OR signature failure
	// so key rotation under the same kid recovers immediately without DoS amplification.
	jwksRefreshed, refreshErr := p.getJWKS(ctx, jwksURI, true)
	if refreshErr != nil {
		return refreshErr
	}
	p.cacheMu.RLock()
	newFetch := p.lastJWKSFetch
	p.cacheMu.RUnlock()
	if !newFetch.Equal(prevFetch) || !hadCandidates {
		hadRefreshed, refVerifyErr := tryVerify(jwksRefreshed.Keys)
		if hadRefreshed && refVerifyErr == nil {
			return nil
		}
		if hadRefreshed {
			verifyErr = refVerifyErr
		}
		hadCandidates = hadRefreshed
	}
	if !hadCandidates {
		return fmt.Errorf("no matching %s signing key found in JWKS (kid=%q)", kty, kid)
	}
	if verifyErr != nil {
		return verifyErr
	}
	return errors.New("JWT signature verification failed")
}

func (p *OIDCProvider) validateClaims(claims *oidcIDTokenClaims, doc *oidcDiscoveryDoc, expectedNonce string) error {
	return validateOIDCIDTokenClaims(claims, doc.Issuer, p.cfg.IssuerURL, p.cfg.ClientID, expectedNonce, p.nowFn().Unix())
}

func (p *OIDCProvider) mapGroupsToRole(groups []string) string {
	return mapOIDCGroupsToRole(groups, p.cfg.AdminGroups, p.cfg.OperatorGroups, p.cfg.DefaultRole)
}

func (p *OIDCProvider) syncExistingOIDCUser(ctx context.Context, existing *store.User, role, displayName string) (*store.User, error) {
	if existing.Role == role && (displayName == "" || existing.DisplayName == displayName) {
		return existing, nil
	}
	updated, err := p.store.UpdateUser(ctx, existing.ID, role, displayName, "")
	if err == nil {
		return updated, nil
	}
	if !errors.Is(err, store.ErrLastAdmin) {
		return nil, err
	}
	p.logger.Warn("oidc role sync preserved admin role for sole remaining admin",
		"request_id", RequestIDFromContext(ctx),
		"user_id", existing.ID,
		"username", existing.Username,
		"requested_role", role,
	)
	if displayName != "" && existing.DisplayName != displayName {
		if renamed, renErr := p.store.UpdateUser(ctx, existing.ID, existing.Role, displayName, ""); renErr == nil {
			return renamed, nil
		}
	}
	return existing, nil //nolint:nilerr // intentionally preserve sole admin role rather than failing OIDC login on ErrLastAdmin
}

func (p *OIDCProvider) provisionOrUpdateUser(ctx context.Context, issuer, subject, username, displayName, role string) (*store.User, error) {
	if p.oidcUserStore != nil && issuer != "" && subject != "" {
		existing, err := p.oidcUserStore.GetUserByOIDC(ctx, issuer, subject)
		if err == nil && existing != nil {
			return p.syncExistingOIDCUser(ctx, existing, role, displayName)
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		// Ensure we never hijack a local password account sharing the same username.
		if byName, nameErr := p.store.GetUserByUsername(ctx, username); nameErr == nil && byName != nil {
			if byName.PasswordHash != oidcPasswordPlaceholder {
				return nil, errOIDCAccountConflict
			}
		} else if nameErr != nil && !errors.Is(nameErr, store.ErrNotFound) {
			return nil, nameErr
		}
		return p.oidcUserStore.CreateOIDCUser(ctx, store.User{
			Username:     username,
			PasswordHash: oidcPasswordPlaceholder,
			Role:         role,
			DisplayName:  displayName,
		}, issuer, subject)
	}

	existing, err := p.store.GetUserByUsername(ctx, username)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		return p.store.CreateUser(ctx, store.User{
			Username:     username,
			PasswordHash: oidcPasswordPlaceholder,
			Role:         role,
			DisplayName:  displayName,
		})
	}
	// Refuse to link/overwrite an existing local password account (prevents account takeover).
	if existing.PasswordHash != oidcPasswordPlaceholder {
		return nil, errOIDCAccountConflict
	}
	return p.syncExistingOIDCUser(ctx, existing, role, displayName)
}

func randomURLToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
