// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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

type oidcDiscoveryDoc struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserInfoEndpoint      string `json:"userinfo_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
}

type oidcJWK struct {
	Kty string `json:"kty"`
	Use string `json:"use"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

type oidcJWKS struct {
	Keys []oidcJWK `json:"keys"`
}

type oidcTokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	IDToken     string `json:"id_token"`
	ExpiresIn   int64  `json:"expires_in"`
	Error       string `json:"error"`
	ErrorDesc   string `json:"error_description"`
}

type oidcJWTHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	Typ string `json:"typ"`
}

type oidcStringList []string

func (l *oidcStringList) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*l = nil
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var arr []string
		if err := json.Unmarshal(data, &arr); err != nil {
			return err
		}
		*l = arr
		return nil
	}
	var single string
	if err := json.Unmarshal(data, &single); err != nil {
		return err
	}
	if single != "" {
		*l = []string{single}
	}
	return nil
}

type oidcIDTokenClaims struct {
	Iss               string         `json:"iss"`
	Sub               string         `json:"sub"`
	Aud               oidcStringList `json:"aud"`
	Azp               string         `json:"azp"`
	Exp               int64          `json:"exp"`
	Nbf               int64          `json:"nbf"`
	Iat               int64          `json:"iat"`
	Nonce             string         `json:"nonce"`
	PreferredUsername string         `json:"preferred_username"`
	Email             string         `json:"email"`
	Name              string         `json:"name"`
	GivenName         string         `json:"given_name"`
	FamilyName        string         `json:"family_name"`
	Groups            oidcStringList `json:"groups"`
	Roles             oidcStringList `json:"roles"`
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
	cfg            OIDCConfig
	store          store.AuthStore
	audit          AuditAppender
	auth           *AuthManager
	logger         *slog.Logger
	httpClient     *http.Client
	ownsHTTPClient bool
	stateStore     OIDCStateStore
	discoveryTTL   time.Duration
	jwksTTL        time.Duration
	stateTTL       time.Duration
	nowFn          func() time.Time
	isHTTPS        func(*http.Request) bool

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
	var auditSt AuditAppender
	if st != nil {
		if a, ok := st.(AuditAppender); ok {
			auditSt = a
		}
	}
	return &OIDCProvider{
		cfg:            norm,
		store:          st,
		audit:          auditSt,
		auth:           auth,
		logger:         logger,
		httpClient:     client,
		ownsHTTPClient: ownsClient,
		stateStore:     stateSt,
		discoveryTTL:   defaultOIDCDiscoveryTTL,
		jwksTTL:        defaultOIDCJWKSTTL,
		stateTTL:       defaultOIDCStateTTL,
		nowFn:          func() time.Time { return time.Now().UTC() },
		states:         make(map[string]oidcAuthState),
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

// HandleConfig exposes public OIDC configuration metadata for the login UI.
func (p *OIDCProvider) HandleConfig(w http.ResponseWriter, _ *http.Request) {
	enabled := p.Enabled()
	displayName := defaultOIDCDisplayName
	if p != nil && p.cfg.DisplayName != "" {
		displayName = p.cfg.DisplayName
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":       enabled,
		"provider_name": displayName,
		"login_url":     defaultOIDCLoginURL,
	})
}

func (p *OIDCProvider) validateEndpointURL(raw, field string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid OIDC %s URL", field)
	}
	scheme := strings.ToLower(u.Scheme)
	if !p.cfg.AllowInsecureHTTP {
		if scheme != "https" {
			return nil, fmt.Errorf("OIDC %s must use https://", field)
		}
	} else if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("OIDC %s must use http:// or https://", field)
	}
	return u, nil
}

// HandleLogin initiates the OIDC Authorization Code + PKCE (S256) flow with
// browser-bound login-CSRF state cookie protection.
func (p *OIDCProvider) HandleLogin(w http.ResponseWriter, r *http.Request) {
	if !p.Enabled() {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "oidc_disabled", "OIDC authentication is not configured")
		return
	}

	doc, err := p.getDiscovery(r.Context())
	if err != nil {
		p.logger.Error("oidc discovery failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblemReq(w, r, http.StatusBadGateway, "oidc_discovery_failed", "failed to load OIDC discovery metadata")
		return
	}

	state, err := randomURLToken(32)
	if err != nil {
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to generate OIDC state")
		return
	}
	codeVerifier, err := randomURLToken(32)
	if err != nil {
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to generate PKCE verifier")
		return
	}
	nonce, err := randomURLToken(16)
	if err != nil {
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to generate OIDC nonce")
		return
	}
	cookieBinding, err := randomURLToken(32)
	if err != nil {
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to generate OIDC state binding")
		return
	}

	rawReturnTo := r.URL.Query().Get("returnTo")
	if strings.TrimSpace(rawReturnTo) == "" {
		rawReturnTo = r.URL.Query().Get("return_to")
	}
	returnTo := sanitizeOIDCReturnTo(rawReturnTo)

	if err := p.storeState(r.Context(), state, oidcAuthState{
		codeVerifier:  codeVerifier,
		nonce:         nonce,
		cookieBinding: cookieBinding,
		returnTo:      returnTo,
		expiresAt:     p.nowFn().Add(p.stateTTL),
	}); err != nil {
		p.logger.Error("oidc persist state failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to store OIDC login state")
		return
	}

	authURL, err := p.validateEndpointURL(doc.AuthorizationEndpoint, "authorization_endpoint")
	if err != nil {
		writeProblemReq(w, r, http.StatusBadGateway, "oidc_invalid_metadata", "invalid OIDC authorization endpoint")
		return
	}

	cookieName, cookiePath, secureCookie, sameSite := p.stateCookieConfig(r)
	// #nosec G124 -- Secure defaults to true and is disabled only via explicit AllowInsecureCookies
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    cookieBinding,
		Path:     cookiePath,
		MaxAge:   int(p.stateTTL.Seconds()),
		Expires:  p.nowFn().Add(p.stateTTL),
		HttpOnly: true,
		Secure:   secureCookie,
		SameSite: sameSite,
	})

	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", p.cfg.ClientID)
	q.Set("redirect_uri", p.cfg.RedirectURL)
	q.Set("scope", p.cfg.Scopes)
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", pkceS256Challenge(codeVerifier))
	q.Set("code_challenge_method", "S256")
	authURL.RawQuery = q.Encode()

	http.Redirect(w, r, authURL.String(), http.StatusFound)
}

func (p *OIDCProvider) requestIsHTTPS(r *http.Request) bool {
	if p.isHTTPS != nil {
		return p.isHTTPS(r)
	}
	return r != nil && r.TLS != nil
}

func (p *OIDCProvider) stateCookieConfig(r *http.Request) (name, path string, secure bool, sameSite http.SameSite) {
	sameSite = http.SameSiteLaxMode
	secure = !p.cfg.AllowInsecureCookies
	if p.cfg.AllowFormPost {
		sameSite = http.SameSiteNoneMode
		secure = true
	}
	if secure && p.requestIsHTTPS(r) {
		return HostOIDCStateCookieName, "/", true, sameSite
	}
	return OIDCStateCookieName, "/api/v1/auth/oidc", secure, sameSite
}

func (p *OIDCProvider) clearOIDCStateCookie(w http.ResponseWriter, r *http.Request) {
	_, _, clearSecure, clearSameSite := p.stateCookieConfig(r)
	if clearSecure && p.requestIsHTTPS(r) {
		// #nosec G124 -- Secure is true and SameSite is always Lax or None (set by stateCookieConfig)
		http.SetCookie(w, &http.Cookie{
			Name:     HostOIDCStateCookieName,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			Expires:  time.Unix(0, 0).UTC(),
			HttpOnly: true,
			Secure:   true,
			SameSite: clearSameSite,
		})
	}
	// #nosec G124 -- Secure defaults to true and is disabled only via explicit AllowInsecureCookies
	http.SetCookie(w, &http.Cookie{
		Name:     OIDCStateCookieName,
		Value:    "",
		Path:     "/api/v1/auth/oidc",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		HttpOnly: true,
		Secure:   clearSecure,
		SameSite: clearSameSite,
	})
}

func rfc3986QueryEscape(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// HandleCallback validates browser-bound state, exchanges the authorization code with PKCE,
// verifies the ID token JWT, auto-provisions/updates the OIDC user (without overwriting local
// password accounts), audits OIDC_LOGIN, and sets an HttpOnly session cookie.
func (p *OIDCProvider) HandleCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !p.Enabled() {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "oidc_disabled", "OIDC authentication is not configured")
		return
	}
	if p.store == nil || p.auth == nil {
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "OIDC provider dependencies not initialized")
		return
	}

	params := r.URL.Query()
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, maxOIDCCallbackBody)
		if err := r.ParseForm(); err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				writeProblemReq(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "OIDC callback body too large")
				return
			}
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_form", "invalid OIDC callback form payload")
			return
		}
		params = r.PostForm
	}

	if errCode := sanitizeOIDCErrorCode(params.Get("error")); errCode != "" {
		p.clearOIDCStateCookie(w, r)
		writeProblemReq(w, r, http.StatusUnauthorized, "oidc_provider_error", fmt.Sprintf("OIDC provider error: %s", errCode))
		return
	}

	state := strings.TrimSpace(params.Get("state"))
	code := strings.TrimSpace(params.Get("code"))
	if state == "" || code == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "missing required OIDC state or code parameter")
		return
	}

	// Clear the single-use OIDC state binding cookie only after verifying state/code presence.
	p.clearOIDCStateCookie(w, r)

	wantCookieName, _, _, _ := p.stateCookieConfig(r)
	stateCookie, cookieErr := r.Cookie(wantCookieName)
	if cookieErr != nil || strings.TrimSpace(stateCookie.Value) == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "oidc_csrf", "missing OIDC state binding cookie")
		return
	}

	stateEntry, ok, err := p.consumeState(r.Context(), state)
	if err != nil {
		p.logger.Error("oidc consume state failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to validate OIDC state")
		return
	}
	if !ok {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_state", "invalid or expired OIDC state")
		return
	}
	if subtle.ConstantTimeCompare([]byte(stateCookie.Value), []byte(stateEntry.cookieBinding)) != 1 {
		writeProblemReq(w, r, http.StatusBadRequest, "oidc_csrf", "OIDC login state binding mismatch")
		return
	}

	doc, err := p.getDiscovery(r.Context())
	if err != nil {
		p.logger.Error("oidc discovery failed during callback", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblemReq(w, r, http.StatusBadGateway, "oidc_discovery_failed", "failed to load OIDC discovery metadata")
		return
	}

	tokResp, err := p.exchangeCode(r.Context(), doc.TokenEndpoint, code, stateEntry.codeVerifier)
	if err != nil {
		p.logger.Warn("oidc code exchange failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblemReq(w, r, http.StatusUnauthorized, "oidc_exchange_failed", "OIDC token exchange failed")
		return
	}

	claims, err := p.verifyIDToken(r.Context(), doc, tokResp.IDToken, stateEntry.nonce)
	if err != nil {
		p.logger.Warn("oidc id_token verification failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblemReq(w, r, http.StatusUnauthorized, "invalid_id_token", "invalid OIDC ID token")
		return
	}

	username := extractOIDCUsername(claims)
	if username == "" {
		writeProblemReq(w, r, http.StatusUnauthorized, "invalid_id_token", "OIDC ID token missing user identifier")
		return
	}
	displayName := extractOIDCDisplayName(claims, username)
	groups := claims.Groups
	if len(groups) == 0 && len(claims.Roles) > 0 {
		groups = claims.Roles
	}
	needsGroupLookup := len(p.cfg.AdminGroups) > 0 || len(p.cfg.OperatorGroups) > 0
	if needsGroupLookup && len(groups) == 0 && strings.TrimSpace(doc.UserInfoEndpoint) != "" && strings.TrimSpace(tokResp.AccessToken) != "" {
		if uiGroups, uiErr := p.fetchUserInfoGroups(r.Context(), doc.UserInfoEndpoint, tokResp.AccessToken, claims.Sub); uiErr != nil {
			if errors.Is(uiErr, errOIDCSubjectMismatch) {
				p.logger.Warn("oidc userinfo subject mismatch", "request_id", RequestIDFromContext(r.Context()), "err", uiErr)
				writeProblemReq(w, r, http.StatusUnauthorized, "oidc_subject_mismatch", "OIDC userinfo subject does not match ID token")
				return
			}
			p.logger.Warn("oidc userinfo lookup failed", "request_id", RequestIDFromContext(r.Context()), "err", uiErr)
			writeProblemReq(w, r, http.StatusBadGateway, "oidc_userinfo_failed", "failed to fetch OIDC userinfo")
			return
		} else {
			groups = uiGroups
		}
	}
	role := p.mapGroupsToRole(groups)

	user, err := p.provisionOrUpdateUser(r.Context(), claims.Iss, claims.Sub, username, displayName, role)
	if err != nil {
		if errors.Is(err, errOIDCAccountConflict) || isConflictErr(err) {
			p.logger.Warn("oidc account conflict blocked", "request_id", RequestIDFromContext(r.Context()), "username", username, "sub", claims.Sub)
			writeProblemReq(w, r, http.StatusConflict, "oidc_account_conflict", "cannot link OIDC login to conflicting account")
			return
		}
		p.logger.Error("oidc user provisioning failed", "request_id", RequestIDFromContext(r.Context()), "username", username, "err", err)
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to provision OIDC user")
		return
	}

	var tokenVer int64
	if tvr, ok := p.store.(TokenVersionReader); ok {
		v, vErr := tvr.GetUserTokenVersion(r.Context(), user.ID)
		if vErr != nil {
			p.logger.Error("oidc token version lookup failed", "request_id", RequestIDFromContext(r.Context()), "user_id", user.ID, "err", vErr)
			writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to read user session state")
			return
		}
		tokenVer = v
	}
	sessionToken, exp, err := p.auth.IssueTokenWithVersion(user, tokenVer)
	if err != nil {
		p.logger.Error("oidc issue session token failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to issue session token")
		return
	}

	if p.audit != nil {
		if auditErr := p.audit.AppendAudit(r.Context(), user.Username, "OIDC_LOGIN", user.Username, mustJSON(map[string]any{
			"provider": p.cfg.DisplayName,
			"role":     user.Role,
			"groups":   nonNilSlice([]string(groups)),
			"sub":      claims.Sub,
		})); auditErr != nil {
			p.logger.Warn("oidc audit log append failed", "request_id", RequestIDFromContext(r.Context()), "username", user.Username, "err", auditErr)
		}
	}

	// Deliver session via HttpOnly cookie rather than URL fragment.
	isHTTPS := r.TLS != nil
	if p.isHTTPS != nil {
		isHTTPS = p.isHTTPS(r)
	}
	setSessionCookieForRequest(w, sessionToken, exp, p.cfg.AllowInsecureCookies, isHTTPS)

	if wantsJSONResponse(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"token":      sessionToken,
			"expires_at": exp,
			"user": map[string]any{
				"id":           user.ID,
				"username":     user.Username,
				"role":         user.Role,
				"display_name": user.DisplayName,
			},
		})
		return
	}

	http.Redirect(w, r, sanitizeOIDCReturnTo(stateEntry.returnTo), http.StatusFound)
}

func encodeOIDCCookieBinding(binding, returnTo string) string {
	safe := sanitizeOIDCReturnTo(returnTo)
	if safe == "/" {
		return binding
	}
	return binding + "." + base64.RawURLEncoding.EncodeToString([]byte(safe))
}

func decodeOIDCCookieBinding(stored string) (binding, returnTo string) {
	b, enc, hasReturnTo := strings.Cut(stored, ".")
	if !hasReturnTo || enc == "" {
		return b, "/"
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return b, "/"
	}
	return b, sanitizeOIDCReturnTo(string(raw))
}

func sanitizeOIDCReturnTo(raw string) string {
	const maxReturnToLen = 512
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxReturnToLen {
		return "/"
	}
	if !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, `/\`) || strings.ContainsRune(trimmed, '\\') {
		return "/"
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < 0x20 || trimmed[i] == 0x7f {
			return "/"
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "/"
	}
	p := u.Path
	if p == "/login" || strings.HasPrefix(p, "/login/") || p == "/api" || strings.HasPrefix(p, "/api/") {
		return "/"
	}
	return trimmed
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

func (p *OIDCProvider) getDiscovery(ctx context.Context) (*oidcDiscoveryDoc, error) {
	if _, err := p.validateEndpointURL(p.cfg.IssuerURL, "issuer_url"); err != nil {
		return nil, err
	}
	now := p.nowFn()
	p.cacheMu.RLock()
	if p.discovery != nil && now.Before(p.discoveryExp) {
		doc := *p.discovery
		p.cacheMu.RUnlock()
		return &doc, nil
	}
	p.cacheMu.RUnlock()

	ch := p.discoverySF.DoChan("discovery", func() (any, error) {
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), singleflightQueryTimeout)
		defer cancel()

		nowInner := p.nowFn()
		p.cacheMu.RLock()
		if p.discovery != nil && nowInner.Before(p.discoveryExp) {
			doc := *p.discovery
			p.cacheMu.RUnlock()
			return &doc, nil
		}
		p.cacheMu.RUnlock()

		discoveryURL := strings.TrimRight(p.cfg.IssuerURL, "/") + "/.well-known/openid-configuration"
		req, reqErr := http.NewRequestWithContext(sfCtx, http.MethodGet, discoveryURL, nil)
		if reqErr != nil {
			return nil, fmt.Errorf("build discovery request: %w", reqErr)
		}
		req.Header.Set("Accept", "application/json")

		resp, doErr := p.httpClient.Do(req)
		if doErr != nil {
			return nil, fmt.Errorf("fetch discovery: %w", doErr)
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("discovery returned HTTP %d", resp.StatusCode)
		}

		var doc oidcDiscoveryDoc
		if decErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); decErr != nil {
			return nil, fmt.Errorf("decode discovery document: %w", decErr)
		}
		if doc.Issuer == "" || doc.AuthorizationEndpoint == "" || doc.TokenEndpoint == "" {
			return nil, errors.New("discovery document missing required endpoints")
		}
		if strings.TrimRight(strings.TrimSpace(doc.Issuer), "/") != p.cfg.IssuerURL {
			return nil, fmt.Errorf("discovery issuer %q does not match configured issuer %q", doc.Issuer, p.cfg.IssuerURL)
		}
		if _, vErr := p.validateEndpointURL(doc.AuthorizationEndpoint, "authorization_endpoint"); vErr != nil {
			return nil, vErr
		}
		if _, vErr := p.validateEndpointURL(doc.TokenEndpoint, "token_endpoint"); vErr != nil {
			return nil, vErr
		}
		if strings.TrimSpace(doc.JWKSURI) != "" {
			if _, vErr := p.validateEndpointURL(doc.JWKSURI, "jwks_uri"); vErr != nil {
				return nil, vErr
			}
		}
		if strings.TrimSpace(doc.UserInfoEndpoint) != "" {
			if _, vErr := p.validateEndpointURL(doc.UserInfoEndpoint, "userinfo_endpoint"); vErr != nil {
				return nil, vErr
			}
		}

		p.cacheMu.Lock()
		p.discovery = &doc
		p.discoveryExp = nowInner.Add(p.discoveryTTL)
		p.cacheMu.Unlock()

		cp := doc
		return &cp, nil
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		cp := *res.Val.(*oidcDiscoveryDoc)
		return &cp, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *OIDCProvider) getJWKS(ctx context.Context, jwksURI string, forceRefresh bool) (*oidcJWKS, error) {
	if strings.TrimSpace(jwksURI) == "" {
		return nil, errors.New("OIDC discovery document missing jwks_uri")
	}
	if _, err := p.validateEndpointURL(jwksURI, "jwks_uri"); err != nil {
		return nil, err
	}
	now := p.nowFn()
	p.cacheMu.RLock()
	if p.jwks != nil && p.jwksURI == jwksURI {
		if (!forceRefresh && now.Before(p.jwksExp)) || (forceRefresh && !p.lastJWKSFetch.IsZero() && now.Sub(p.lastJWKSFetch) < minForcedJWKSRefresh) {
			keysCopy := append([]oidcJWK(nil), p.jwks.Keys...)
			p.cacheMu.RUnlock()
			return &oidcJWKS{Keys: keysCopy}, nil
		}
	}
	p.cacheMu.RUnlock()

	ch := p.jwksSF.DoChan(jwksURI, func() (any, error) {
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), singleflightQueryTimeout)
		defer cancel()

		nowInner := p.nowFn()
		p.cacheMu.RLock()
		if p.jwks != nil && p.jwksURI == jwksURI {
			if (!forceRefresh && nowInner.Before(p.jwksExp)) || (forceRefresh && !p.lastJWKSFetch.IsZero() && nowInner.Sub(p.lastJWKSFetch) < minForcedJWKSRefresh) {
				keysCopy := append([]oidcJWK(nil), p.jwks.Keys...)
				p.cacheMu.RUnlock()
				return &oidcJWKS{Keys: keysCopy}, nil
			}
		}
		p.cacheMu.RUnlock()

		req, reqErr := http.NewRequestWithContext(sfCtx, http.MethodGet, jwksURI, nil)
		if reqErr != nil {
			return nil, fmt.Errorf("build jwks request: %w", reqErr)
		}
		req.Header.Set("Accept", "application/json")

		resp, doErr := p.httpClient.Do(req)
		if doErr != nil {
			return nil, fmt.Errorf("fetch jwks: %w", doErr)
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("jwks endpoint returned HTTP %d", resp.StatusCode)
		}

		var jwks oidcJWKS
		if decErr := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&jwks); decErr != nil {
			return nil, fmt.Errorf("decode jwks: %w", decErr)
		}

		p.cacheMu.Lock()
		p.jwks = &oidcJWKS{Keys: append([]oidcJWK(nil), jwks.Keys...)}
		p.jwksURI = jwksURI
		p.jwksExp = nowInner.Add(p.jwksTTL)
		p.lastJWKSFetch = nowInner
		p.cacheMu.Unlock()

		return &oidcJWKS{Keys: append([]oidcJWK(nil), jwks.Keys...)}, nil
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		jwks := res.Val.(*oidcJWKS)
		return &oidcJWKS{Keys: append([]oidcJWK(nil), jwks.Keys...)}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *OIDCProvider) fetchUserInfoGroups(ctx context.Context, userInfoEndpoint, accessToken, expectedSub string) ([]string, error) {
	if _, err := p.validateEndpointURL(userInfoEndpoint, "userinfo_endpoint"); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userInfoEndpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build userinfo request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch userinfo: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("userinfo endpoint returned HTTP %d", resp.StatusCode)
	}
	var ui struct {
		Sub    string         `json:"sub"`
		Groups oidcStringList `json:"groups"`
		Roles  oidcStringList `json:"roles"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ui); err != nil {
		return nil, fmt.Errorf("decode userinfo response: %w", err)
	}
	if expectedSub != "" && (ui.Sub == "" || subtle.ConstantTimeCompare([]byte(ui.Sub), []byte(expectedSub)) != 1) {
		return nil, errOIDCSubjectMismatch
	}
	if len(ui.Groups) > 0 {
		return []string(ui.Groups), nil
	}
	if len(ui.Roles) > 0 {
		return []string(ui.Roles), nil
	}
	return nil, nil
}

func (p *OIDCProvider) exchangeCode(ctx context.Context, tokenEndpoint, code, codeVerifier string) (*oidcTokenResponse, error) {
	tokResp, status, oauthErr, err := p.doTokenExchange(ctx, tokenEndpoint, code, codeVerifier, false)
	if err == nil {
		return tokResp, nil
	}
	if p.cfg.ClientSecret != "" && shouldFallbackToBasicAuth(status, oauthErr) {
		if basicResp, _, _, basicErr := p.doTokenExchange(ctx, tokenEndpoint, code, codeVerifier, true); basicErr == nil {
			return basicResp, nil
		}
	}
	return nil, err
}

func shouldFallbackToBasicAuth(status int, oauthErr string) bool {
	if status == http.StatusUnauthorized || status == http.StatusBadRequest {
		switch strings.ToLower(strings.TrimSpace(oauthErr)) {
		case "", "invalid_client", "unauthorized_client", "invalid_request":
			return true
		}
	}
	return false
}

func (p *OIDCProvider) doTokenExchange(ctx context.Context, tokenEndpoint, code, codeVerifier string, useBasicAuth bool) (*oidcTokenResponse, int, string, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", p.cfg.RedirectURL)
	form.Set("code_verifier", codeVerifier)
	if !useBasicAuth {
		form.Set("client_id", p.cfg.ClientID)
		if p.cfg.ClientSecret != "" {
			form.Set("client_secret", p.cfg.ClientSecret)
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, 0, "", fmt.Errorf("build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if useBasicAuth {
		req.SetBasicAuth(rfc3986QueryEscape(p.cfg.ClientID), rfc3986QueryEscape(p.cfg.ClientSecret))
	}

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, 0, "", fmt.Errorf("request token endpoint: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, resp.StatusCode, "", fmt.Errorf("read token response: %w", err)
	}

	var tokResp oidcTokenResponse
	if err := json.Unmarshal(body, &tokResp); err != nil {
		if resp.StatusCode != http.StatusOK {
			return nil, resp.StatusCode, "", fmt.Errorf("token endpoint returned HTTP %d", resp.StatusCode)
		}
		return nil, resp.StatusCode, "", fmt.Errorf("decode token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		if tokResp.Error != "" {
			if tokResp.ErrorDesc != "" {
				return nil, resp.StatusCode, tokResp.Error, fmt.Errorf("%s: %s", tokResp.Error, tokResp.ErrorDesc)
			}
			return nil, resp.StatusCode, tokResp.Error, errors.New(tokResp.Error)
		}
		return nil, resp.StatusCode, "", fmt.Errorf("token endpoint returned HTTP %d", resp.StatusCode)
	}
	if strings.TrimSpace(tokResp.IDToken) == "" {
		return nil, resp.StatusCode, "", errors.New("token response missing id_token")
	}
	return &tokResp, resp.StatusCode, "", nil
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

func hashForJWSAlg(alg string, signingInput []byte) (crypto.Hash, []byte, error) {
	switch alg {
	case "RS256", "PS256", "ES256":
		sum := sha256.Sum256(signingInput)
		return crypto.SHA256, sum[:], nil
	case "RS384", "PS384", "ES384":
		sum := sha512.Sum384(signingInput)
		return crypto.SHA384, sum[:], nil
	case "RS512", "PS512", "ES512":
		sum := sha512.Sum512(signingInput)
		return crypto.SHA512, sum[:], nil
	case "EdDSA":
		return 0, signingInput, nil
	default:
		return 0, nil, fmt.Errorf("unsupported JWS algorithm %q", alg)
	}
}

func (p *OIDCProvider) verifyJWKS(ctx context.Context, jwksURI, kty, alg, kid, signingInput string, sigBytes []byte) error {
	hashAlg, digest, err := hashForJWSAlg(alg, []byte(signingInput))
	if err != nil {
		return err
	}
	tryVerify := func(keys []oidcJWK) (bool, error) {
		candidates := matchJWKs(keys, kty, alg, kid)
		if len(candidates) == 0 {
			return false, nil
		}
		var lastErr error
		for _, jwk := range candidates {
			switch kty {
			case "RSA":
				pub, err := parseRSAPublicKey(jwk)
				if err != nil {
					lastErr = err
					continue
				}
				if strings.HasPrefix(alg, "PS") {
					if err := rsa.VerifyPSS(pub, hashAlg, digest, sigBytes, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthAuto, Hash: hashAlg}); err != nil {
						lastErr = fmt.Errorf("invalid %s signature: %w", alg, err)
						continue
					}
				} else {
					if err := rsa.VerifyPKCS1v15(pub, hashAlg, digest, sigBytes); err != nil {
						lastErr = fmt.Errorf("invalid %s signature: %w", alg, err)
						continue
					}
				}
				return true, nil
			case "EC":
				pub, coordLen, err := parseECPublicKeyForAlg(jwk, alg)
				if err != nil {
					lastErr = err
					continue
				}
				if verifyECDSASignature(pub, digest, sigBytes, coordLen) {
					return true, nil
				}
				lastErr = fmt.Errorf("invalid %s signature", alg)
			case "OKP":
				pub, err := parseEd25519PublicKey(jwk)
				if err != nil {
					lastErr = err
					continue
				}
				if len(sigBytes) == ed25519.SignatureSize && ed25519.Verify(pub, digest, sigBytes) {
					return true, nil
				}
				lastErr = errors.New("invalid EdDSA signature")
			}
		}
		return true, lastErr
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
	nowUnix := p.nowFn().Unix()

	if strings.TrimSpace(claims.Sub) == "" {
		return errors.New("token missing subject claim")
	}
	iss := strings.TrimRight(strings.TrimSpace(claims.Iss), "/")
	expectedDocIss := strings.TrimRight(strings.TrimSpace(doc.Issuer), "/")
	expectedCfgIss := strings.TrimRight(strings.TrimSpace(p.cfg.IssuerURL), "/")
	if iss == "" || iss != expectedCfgIss || iss != expectedDocIss {
		return fmt.Errorf("unexpected issuer %q", claims.Iss)
	}

	audOK := slices.Contains(claims.Aud, p.cfg.ClientID)
	if !audOK {
		return fmt.Errorf("token audience %v does not contain client_id %q", claims.Aud, p.cfg.ClientID)
	}
	if len(claims.Aud) > 1 {
		if strings.TrimSpace(claims.Azp) != p.cfg.ClientID {
			return fmt.Errorf("multi-audience token azp %q does not match client_id %q", claims.Azp, p.cfg.ClientID)
		}
	} else if strings.TrimSpace(claims.Azp) != "" && strings.TrimSpace(claims.Azp) != p.cfg.ClientID {
		return fmt.Errorf("token azp %q does not match client_id %q", claims.Azp, p.cfg.ClientID)
	}

	if claims.Exp <= 0 || nowUnix >= claims.Exp+jwtClockSkewSeconds {
		return errors.New("token expired")
	}
	if claims.Nbf > 0 && nowUnix+jwtClockSkewSeconds < claims.Nbf {
		return errors.New("token not yet valid")
	}
	if claims.Iat > 0 && claims.Iat > nowUnix+jwtClockSkewSeconds {
		return errors.New("token issued in the future")
	}
	if expectedNonce != "" {
		if claims.Nonce == "" || subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(expectedNonce)) != 1 {
			return errors.New("token nonce missing or mismatch")
		}
	}
	return nil
}

func (p *OIDCProvider) mapGroupsToRole(groups []string) string {
	if hasGroupMatch(groups, p.cfg.AdminGroups) {
		return "admin"
	}
	if hasGroupMatch(groups, p.cfg.OperatorGroups) {
		return "operator"
	}
	return p.cfg.DefaultRole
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
	if oidcStore, ok := p.store.(OIDCUserStore); ok && issuer != "" && subject != "" {
		existing, err := oidcStore.GetUserByOIDC(ctx, issuer, subject)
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
		return oidcStore.CreateOIDCUser(ctx, store.User{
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

func matchJWKs(keys []oidcJWK, kty, alg, kid string) []oidcJWK {
	var out []oidcJWK
	for _, k := range keys {
		if k.Kty != kty {
			continue
		}
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		if k.Alg != "" && alg != "" && k.Alg != alg {
			continue
		}
		if kid != "" && k.Kid != kid {
			continue
		}
		out = append(out, k)
	}
	return out
}

func parseRSAPublicKey(jwk oidcJWK) (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(jwk.N)
	if err != nil || len(nBytes) == 0 {
		return nil, errors.New("invalid RSA JWK modulus")
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(jwk.E)
	if err != nil || len(eBytes) == 0 {
		return nil, errors.New("invalid RSA JWK exponent")
	}
	eBig := new(big.Int).SetBytes(eBytes)
	if !eBig.IsInt64() {
		return nil, errors.New("RSA JWK exponent out of range")
	}
	eVal := eBig.Int64()
	if eVal < 3 || eVal > math.MaxInt32 || eVal%2 == 0 {
		return nil, errors.New("invalid RSA JWK exponent value")
	}
	nBig := new(big.Int).SetBytes(nBytes)
	if nBig.BitLen() < 2048 {
		return nil, errors.New("RSA JWK modulus too small (minimum 2048 bits)")
	}
	return &rsa.PublicKey{N: nBig, E: int(eVal)}, nil
}

func parseECPublicKeyForAlg(jwk oidcJWK, alg string) (*ecdsa.PublicKey, int, error) {
	var (
		wantCrv  string
		curve    elliptic.Curve
		coordLen int
	)
	switch alg {
	case "ES256":
		wantCrv, curve, coordLen = "P-256", elliptic.P256(), 32
	case "ES384":
		wantCrv, curve, coordLen = "P-384", elliptic.P384(), 48
	case "ES512":
		wantCrv, curve, coordLen = "P-521", elliptic.P521(), 66
	default:
		return nil, 0, fmt.Errorf("unsupported EC JWS algorithm %q", alg)
	}
	if jwk.Crv != wantCrv {
		return nil, 0, fmt.Errorf("EC JWK curve %q does not match %s (want %s)", jwk.Crv, alg, wantCrv)
	}
	xBytes, err := base64.RawURLEncoding.DecodeString(jwk.X)
	if err != nil {
		return nil, 0, fmt.Errorf("decode EC JWK x: %w", err)
	}
	yBytes, err := base64.RawURLEncoding.DecodeString(jwk.Y)
	if err != nil {
		return nil, 0, fmt.Errorf("decode EC JWK y: %w", err)
	}
	if len(xBytes) == 0 || len(xBytes) > coordLen || len(yBytes) == 0 || len(yBytes) > coordLen {
		return nil, 0, fmt.Errorf("invalid %s coordinate length", wantCrv)
	}
	uncompressed := make([]byte, 1+2*coordLen)
	uncompressed[0] = 0x04
	copy(uncompressed[1+coordLen-len(xBytes):1+coordLen], xBytes)
	copy(uncompressed[1+2*coordLen-len(yBytes):], yBytes)
	pub, err := ecdsa.ParseUncompressedPublicKey(curve, uncompressed)
	if err != nil {
		return nil, 0, fmt.Errorf("invalid %s public key point: %w", wantCrv, err)
	}
	return pub, coordLen, nil
}

func verifyECDSASignature(pub *ecdsa.PublicKey, digest, sigBytes []byte, coordLen int) bool {
	// RFC 7518 Section 3.4: JWS ECDSA signature is raw R || S, each padded to coordLen bytes.
	if len(sigBytes) != 2*coordLen {
		return false
	}
	r := new(big.Int).SetBytes(sigBytes[:coordLen])
	s := new(big.Int).SetBytes(sigBytes[coordLen:])
	return ecdsa.Verify(pub, digest, r, s)
}

func parseEd25519PublicKey(jwk oidcJWK) (ed25519.PublicKey, error) {
	if jwk.Crv != "Ed25519" {
		return nil, fmt.Errorf("unsupported OKP curve %q", jwk.Crv)
	}
	xBytes, err := base64.RawURLEncoding.DecodeString(jwk.X)
	if err != nil {
		return nil, fmt.Errorf("decode OKP JWK x: %w", err)
	}
	if len(xBytes) != ed25519.PublicKeySize {
		return nil, errors.New("invalid Ed25519 public key length")
	}
	return ed25519.PublicKey(xBytes), nil
}

func extractOIDCUsername(claims *oidcIDTokenClaims) string {
	for _, candidate := range []string{claims.PreferredUsername, claims.Email, claims.Sub} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func extractOIDCDisplayName(claims *oidcIDTokenClaims, fallback string) string {
	fullName := strings.TrimSpace(claims.GivenName + " " + claims.FamilyName)
	for _, candidate := range []string{claims.Name, fullName, claims.Email, fallback} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return trimmed
		}
	}
	return fallback
}

func hasGroupMatch(userGroups, targetGroups []string) bool {
	if len(userGroups) == 0 || len(targetGroups) == 0 {
		return false
	}
	for _, ug := range userGroups {
		ugTrim := strings.TrimSpace(ug)
		if ugTrim == "" {
			continue
		}
		for _, tg := range targetGroups {
			if strings.EqualFold(ugTrim, strings.TrimSpace(tg)) {
				return true
			}
		}
	}
	return false
}

// wantsJSONResponse parses RFC 9110 Accept media-type quality weights so browser
// headers (e.g. "text/html,application/xhtml+xml,application/xml;q=0.9,application/json;q=0.8")
// prefer HTML 302 redirects instead of dumping raw JSON + JWT into the browser.
func wantsJSONResponse(r *http.Request) bool {
	values := r.Header.Values("Accept")
	if len(values) == 0 {
		return false
	}
	jsonQ := -1.0
	htmlQ := -1.0
	for _, hdr := range values {
		for part := range strings.SplitSeq(hdr, ",") {
			segs := strings.Split(part, ";")
			mediaType := strings.ToLower(strings.TrimSpace(segs[0]))
			if mediaType == "" {
				continue
			}
			q := 1.0
			valid := true
			for _, param := range segs[1:] {
				k, v, ok := strings.Cut(param, "=")
				if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
					continue
				}
				parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil || math.IsNaN(parsed) || parsed < 0 || parsed > 1 {
					valid = false
					break
				}
				q = parsed
			}
			if !valid {
				continue
			}
			switch {
			case mediaType == "application/json" || (strings.HasPrefix(mediaType, "application/") && strings.HasSuffix(mediaType, "+json")):
				if q > jsonQ {
					jsonQ = q
				}
			case mediaType == "text/html" || mediaType == "application/xhtml+xml":
				if q > htmlQ {
					htmlQ = q
				}
			}
		}
	}
	if jsonQ <= 0 {
		return false
	}
	if htmlQ > 0 && htmlQ >= jsonQ {
		return false
	}
	return true
}

func randomURLToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func sanitizeOIDCErrorCode(raw string) string {
	const maxLen = 64
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(raw), maxLen))
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > maxLen {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func pkceS256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
