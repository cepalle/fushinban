// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

var dummyBcryptHash []byte

func init() {
	h, err := bcrypt.GenerateFromPassword([]byte("fushinban-dummy-timing-guard"), bcrypt.DefaultCost) // #nosec G101 -- non-secret timing-oracle guard input
	if err != nil {
		panic("api: failed to initialize dummy bcrypt hash: " + err.Error())
	}
	dummyBcryptHash = h
}

type ctxKey string

const (
	claimsKey           ctxKey = "auth_claims"
	requestUserCacheKey ctxKey = "request_user_cache"

	// SessionCookieName is the HttpOnly session cookie carrying the signed JWT.
	SessionCookieName = "fushinban_session"
	// HostSessionCookieName is the __Host- prefixed HttpOnly cookie used on HTTPS/Secure origins.
	HostSessionCookieName = "__Host-fushinban_session"

	deprecatedWeakDevSecret = "shinken-go-dev-secret-change-in-production" // #nosec G101 -- blocklist constant rejecting legacy insecure dev secret
	minProdSecretBytes      = 32
	minPasswordBytes        = 8
	maxPasswordBytes        = 72
	jwtClockSkewSeconds     = 60
	sseTicketTTL            = 30 * time.Second
	maxSSETickets           = 8192
)

var errTokenRevoked = errors.New("token revoked")

type authSource int

const (
	authSourceNone authSource = iota
	authSourceBearer
	authSourceCookie
	authSourceTicket
)

// TokenVersionReader is an optional store interface (satisfied in Wave 1)
// allowing immediate revocation of JWTs when a user is deleted, demoted, or resets password.
type TokenVersionReader interface {
	GetUserTokenVersion(ctx context.Context, userID int64) (int64, error)
}

// TokenVersionBumper is an optional store interface allowing logout to revoke
// all active JWTs for the user immediately.
type TokenVersionBumper interface {
	BumpUserTokenVersion(ctx context.Context, userID int64) error
}

// sseTicketPersistence is the subset of store.AuthSecurityStore used for HA SSE tickets.
type sseTicketPersistence interface {
	SaveSSETicket(ctx context.Context, ticketHash string, t store.SSETicket) error
	ConsumeSSETicket(ctx context.Context, ticketHash string) (store.SSETicket, bool, error)
}

// Claims represents a signed HMAC-SHA256 JWT payload.
type Claims struct {
	Sub             int64  `json:"sub"`
	Username        string `json:"username"`
	Role            string `json:"role"`
	DisplayName     string `json:"display_name"`
	ContactName     string `json:"contact_name,omitempty"`
	CanManageConfig bool   `json:"can_manage_config,omitempty"`
	AuthSource      string `json:"as,omitempty"`
	Iat             int64  `json:"iat"`
	Nbf             int64  `json:"nbf,omitempty"`
	Exp             int64  `json:"exp"`
	TokenVersion    int64  `json:"tv,omitempty"`
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

// ValidateSecret checks that a JWT signing secret meets security requirements.
// Production mode (!devMode) requires at least 32 bytes and rejects weak defaults.
func ValidateSecret(secret string, devMode bool) error {
	if secret == deprecatedWeakDevSecret {
		return errors.New("insecure hardcoded JWT secret is forbidden")
	}
	if !devMode {
		if strings.TrimSpace(secret) == "" {
			return errors.New("JWT secret is required in production")
		}
		if len(secret) < minProdSecretBytes {
			return fmt.Errorf("JWT secret must be at least %d bytes in production (got %d)", minProdSecretBytes, len(secret))
		}
	}
	return nil
}

// AuthManager handles bcrypt passwords, JWT issuance/verification, and RBAC.
type AuthManager struct {
	secret         []byte
	mu             sync.RWMutex
	previousSecret []byte
	ttl            time.Duration
}

func NewAuthManager(secret string, ttl time.Duration) *AuthManager {
	var secretBytes []byte
	if secret == "" {
		secretBytes = make([]byte, 32)
		if _, err := rand.Read(secretBytes); err != nil {
			panic("api: crypto/rand unavailable for ephemeral JWT secret: " + err.Error())
		}
		slog.Warn("FUSHINBAN_JWT_SECRET not configured; generated ephemeral 32-byte CSPRNG secret (sessions will not survive restarts or span multiple brokers)")
	} else {
		secretBytes = []byte(secret)
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return &AuthManager{secret: secretBytes, ttl: ttl}
}

// SetPreviousSecret configures an optional prior JWT signing secret accepted
// during verification for zero-downtime key rotation. New tokens are always
// signed with the primary secret.
func (a *AuthManager) SetPreviousSecret(secret string) {
	a.mu.Lock()
	if secret == "" {
		a.previousSecret = nil
	} else {
		a.previousSecret = []byte(secret)
	}
	a.mu.Unlock()
}

func (a *AuthManager) previousSecretCopy() []byte {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if len(a.previousSecret) == 0 {
		return nil
	}
	return append([]byte(nil), a.previousSecret...)
}

func (a *AuthManager) SeedDefaultAdmin(ctx context.Context, st store.AuthStore, username, password string) error {
	count, err := st.CountUsers(ctx)
	if err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	if username == "" {
		username = "admin"
	}
	if password == "" {
		password = "fushinban-admin" // #nosec G101 -- published, and refused outside dev mode
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = st.CreateUser(ctx, store.User{
		Username:     username,
		PasswordHash: string(hash),
		Role:         "admin",
		DisplayName:  "Administrator",
	})
	if err != nil {
		// Active-active multi-Broker startup race: a peer Broker may have seeded the
		// default admin concurrently right after CountUsers() returned 0.
		if existing, getErr := st.GetUserByUsername(ctx, username); getErr == nil && existing != nil {
			return nil
		}
		if n, countErr := st.CountUsers(ctx); countErr == nil && n > 0 {
			return nil
		}
	}
	return err
}

func (a *AuthManager) IssueToken(u *store.User) (string, time.Time, error) {
	ver := u.TokenVersion
	if ver == 0 {
		ver = 1
	}
	return a.IssueTokenWithVersion(u, ver)
}

func (a *AuthManager) IssueTokenWithVersion(u *store.User, tokenVersion int64) (string, time.Time, error) {
	now := time.Now().UTC()
	exp := now.Add(a.ttl)
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	var authSource string
	if u.AuthSource == htpasswdAuthSource {
		authSource = htpasswdAuthSource
	}
	payloadBytes, err := json.Marshal(Claims{
		Sub:             u.ID,
		Username:        u.Username,
		Role:            u.Role,
		DisplayName:     u.DisplayName,
		ContactName:     strings.TrimSpace(u.ContactName),
		CanManageConfig: u.CanManageConfig,
		AuthSource:      authSource,
		Iat:             now.Unix(),
		Nbf:             now.Unix(),
		Exp:             exp.Unix(),
		TokenVersion:    tokenVersion,
	})
	if err != nil {
		return "", time.Time{}, err
	}
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	signing := header + "." + payload
	sig := a.sign(signing)
	return signing + "." + sig, exp, nil
}

func (a *AuthManager) VerifyToken(token string) (*Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("malformed token")
	}

	// Strictly validate JWT header before trusting claims.
	hdrRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("invalid token header")
	}
	var hdr jwtHeader
	if err := json.Unmarshal(hdrRaw, &hdr); err != nil {
		return nil, fmt.Errorf("invalid token header")
	}
	if hdr.Alg != "HS256" {
		return nil, fmt.Errorf("unsupported token algorithm")
	}
	if hdr.Typ != "" && hdr.Typ != "JWT" {
		return nil, fmt.Errorf("invalid token type")
	}

	signing := parts[0] + "." + parts[1]
	expected := a.sign(signing)
	sigOK := hmac.Equal([]byte(parts[2]), []byte(expected))
	if !sigOK {
		a.mu.RLock()
		prev := a.previousSecret
		a.mu.RUnlock()
		if len(prev) > 0 {
			sigOK = hmac.Equal([]byte(parts[2]), []byte(signWithSecret(prev, signing)))
		}
	}
	if !sigOK {
		return nil, fmt.Errorf("invalid token signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("invalid token payload")
	}
	var c Claims
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("decode token claims: %w", err)
	}
	nowUnix := time.Now().UTC().Unix()
	if c.Exp <= 0 || nowUnix >= c.Exp {
		return nil, fmt.Errorf("token expired")
	}
	if c.Nbf > 0 && nowUnix+jwtClockSkewSeconds < c.Nbf {
		return nil, fmt.Errorf("token not yet valid")
	}
	if c.Iat > 0 && c.Iat > nowUnix+jwtClockSkewSeconds {
		return nil, fmt.Errorf("token issued in the future")
	}
	return &c, nil
}

func (a *AuthManager) sign(input string) string {
	return signWithSecret(a.secret, input)
}

func signWithSecret(secret []byte, input string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(input))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func setSessionCookieForRequest(w http.ResponseWriter, token string, exp time.Time, allowInsecure, isHTTPS bool) {
	maxAge := max(int(time.Until(exp).Seconds()), 0)
	name := SessionCookieName
	if !allowInsecure && isHTTPS {
		name = HostSessionCookieName
	}
	// #nosec G124 -- Secure defaults to true and is disabled only via explicit AllowInsecureCookies/dev-mode
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    token,
		Path:     "/",
		Expires:  exp.UTC(),
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   !allowInsecure,
		SameSite: http.SameSiteLaxMode,
	})
}

func clearSessionCookieForRequest(w http.ResponseWriter, allowInsecure, isHTTPS bool) {
	if !allowInsecure && isHTTPS {
		http.SetCookie(w, &http.Cookie{
			Name:     HostSessionCookieName,
			Value:    "",
			Path:     "/",
			Expires:  time.Unix(0, 0).UTC(),
			MaxAge:   -1,
			HttpOnly: true,
			Secure:   true,
			SameSite: http.SameSiteLaxMode,
		})
	}
	// #nosec G124 -- Secure defaults to true and is disabled only via explicit AllowInsecureCookies/dev-mode
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   !allowInsecure,
		SameSite: http.SameSiteLaxMode,
	})
}

// extractAuthToken reads JWT strictly from Authorization: Bearer header or the
// HttpOnly __Host-fushinban_session / fushinban_session cookie (NEVER from ?token= query parameters).
func extractAuthToken(r *http.Request) (string, authSource) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		if tok := strings.TrimSpace(auth[7:]); tok != "" {
			return tok, authSourceBearer
		}
	}
	for _, name := range []string{HostSessionCookieName, SessionCookieName} {
		if c, err := r.Cookie(name); err == nil {
			if tok := strings.TrimSpace(c.Value); tok != "" {
				return tok, authSourceCookie
			}
		}
	}
	return "", authSourceNone
}

func isSafeHTTPMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

func (s *Server) effectiveRequestHost(r *http.Request) string {
	if len(s.trustedProxies) > 0 {
		if addr, ok := parseAddrCandidate(r.RemoteAddr); ok && ipInPrefixes(addr, s.trustedProxies) {
			if last := lastCommaToken(r.Header.Values("X-Forwarded-Host")); isValidHostCandidate(last) {
				return strings.ToLower(last)
			}
		}
	}
	return strings.ToLower(strings.TrimSpace(r.Host))
}

func (s *Server) effectiveRequestScheme(r *http.Request) string {
	if s.isHTTPSRequest(r) {
		return "https"
	}
	if len(s.trustedProxies) > 0 {
		if addr, ok := parseAddrCandidate(r.RemoteAddr); ok && ipInPrefixes(addr, s.trustedProxies) {
			if last := strings.ToLower(lastCommaToken(r.Header.Values("X-Forwarded-Proto"))); last == "https" || last == "http" {
				return last
			}
		}
	}
	if r.URL != nil && r.URL.Scheme != "" {
		if sc := strings.ToLower(strings.TrimSpace(r.URL.Scheme)); sc == "https" || sc == "http" {
			return sc
		}
	}
	return "http"
}

func normalizeOriginHost(scheme, host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	switch strings.ToLower(strings.TrimSpace(scheme)) {
	case "https":
		h = strings.TrimSuffix(h, ":443")
	case "http":
		h = strings.TrimSuffix(h, ":80")
	}
	return h
}

func isValidHostCandidate(host string) bool {
	if host == "" || len(host) > 255 {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		if c <= 0x20 || c >= 0x7f || c == '/' || c == '\\' || c == '@' || c == '?' || c == '#' {
			return false
		}
	}
	return true
}

func (s *Server) verifyCookieCSRF(r *http.Request) error {
	if isSafeHTTPMethod(r.Method) {
		return nil
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	// Evaluate explicit CORS origin allowlist BEFORE rejecting Sec-Fetch-Site so
	// trusted cross-origin frontends with cookie auth continue to work.
	if origin != "" {
		if u, err := url.Parse(origin); err == nil && u.Scheme != "" && u.Host != "" && s.isExplicitCORSOrigin(origin) {
			return nil
		}
	}

	sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if sfs != "" && sfs != "same-origin" && sfs != "none" {
		return fmt.Errorf("CSRF check failed: cross-site request rejected")
	}

	reqScheme := s.effectiveRequestScheme(r)
	reqHost := normalizeOriginHost(reqScheme, s.effectiveRequestHost(r))
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return fmt.Errorf("CSRF check failed: invalid Origin header")
		}
		originScheme := strings.ToLower(u.Scheme)
		if originScheme != reqScheme || normalizeOriginHost(originScheme, u.Host) != reqHost {
			return fmt.Errorf("CSRF check failed: origin mismatch")
		}
		return nil
	}

	if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return fmt.Errorf("CSRF check failed: referer mismatch")
		}
		refScheme := strings.ToLower(u.Scheme)
		if refScheme != reqScheme || normalizeOriginHost(refScheme, u.Host) != reqHost {
			return fmt.Errorf("CSRF check failed: referer mismatch")
		}
		return nil
	}

	if sfs == "same-origin" || sfs == "none" {
		return nil
	}
	return fmt.Errorf("CSRF check failed: missing Origin or Sec-Fetch-Site header")
}

type requestUserCache struct {
	mu     sync.Mutex
	loaded bool
	userID int64
	user   *store.User
	err    error
}

func withRequestUserCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, requestUserCacheKey, &requestUserCache{})
}

func withoutRequestUserCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, requestUserCacheKey, (*requestUserCache)(nil))
}

// requestUser returns the persisted user record for claims.Sub, memoizing the
// result per HTTP request so auth/scope/delegation/session checks share one DB
// query instead of hitting the users table multiple times.
func (s *Server) requestUser(ctx context.Context, claims *Claims) (*store.User, error) {
	if s.authStore == nil || claims == nil || claims.Sub <= 0 {
		return nil, nil
	}
	cache, _ := ctx.Value(requestUserCacheKey).(*requestUserCache)
	if cache != nil {
		cache.mu.Lock()
		if cache.loaded && cache.userID == claims.Sub {
			u, err := cache.user, cache.err
			cache.mu.Unlock()
			return u, err
		}
		cache.mu.Unlock()
	}
	u, err := s.authStore.GetUserByID(ctx, claims.Sub)
	if cache != nil {
		cache.mu.Lock()
		cache.loaded = true
		cache.userID = claims.Sub
		cache.user = u
		cache.err = err
		cache.mu.Unlock()
	}
	return u, err
}

func (s *Server) verifyTokenVersion(ctx context.Context, claims *Claims) error {
	if claims == nil {
		return nil
	}
	if claims.AuthSource == htpasswdAuthSource && claims.Sub == 0 {
		if s.htpasswd == nil {
			return errTokenRevoked
		}
		if _, ok := s.htpasswd.lookup(claims.Username); !ok {
			return errTokenRevoked
		}
		return nil
	}
	if s.tokenVersionReader == nil {
		return nil
	}
	ver, err := s.tokenVersionReader.GetUserTokenVersion(ctx, claims.Sub)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errTokenRevoked
		}
		return fmt.Errorf("verify token version: %w", err)
	}
	if ver != claims.TokenVersion {
		return errTokenRevoked
	}
	return nil
}

func (s *Server) writeVerifyTokenVersionError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errTokenRevoked) {
		writeProblemReq(w, r, http.StatusUnauthorized, "token_revoked", "token revoked")
		return
	}
	s.logger.Error("token version verification backend failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
	writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "authentication backend temporarily unavailable")
}

func (s *Server) issueSessionToken(ctx context.Context, u *store.User) (string, time.Time, error) {
	var ver int64
	if u.AuthSource != htpasswdAuthSource && s.tokenVersionReader != nil {
		v, err := s.tokenVersionReader.GetUserTokenVersion(ctx, u.ID)
		if err != nil {
			return "", time.Time{}, fmt.Errorf("read user token version: %w", err)
		}
		ver = v
	}
	return s.auth.IssueTokenWithVersion(u, ver)
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, src := extractAuthToken(r)
		if tok == "" {
			writeProblemReq(w, r, http.StatusUnauthorized, "missing_token", "missing authentication token")
			return
		}
		if src == authSourceCookie {
			if err := s.verifyCookieCSRF(r); err != nil {
				writeProblemReq(w, r, http.StatusForbidden, "csrf_rejected", err.Error())
				return
			}
		}
		claims, err := s.auth.VerifyToken(tok)
		if err != nil {
			writeProblemReq(w, r, http.StatusUnauthorized, "invalid_token", err.Error())
			return
		}
		if err := s.verifyTokenVersion(r.Context(), claims); err != nil {
			s.writeVerifyTokenVersionError(w, r, err)
			return
		}
		ctx := withRequestUserCache(context.WithValue(r.Context(), claimsKey, claims))
		next(w, r.WithContext(ctx))
	}
}

// requireStreamAuth authenticates SSE connections via Authorization header,
// HttpOnly __Host-fushinban_session / fushinban_session cookie, OR a short-lived single-use ?ticket= issued
// by POST /api/v1/stream/ticket (never raw 24h JWTs in URLs).
func (s *Server) requireStreamAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if tok, _ := extractAuthToken(r); tok != "" {
			claims, err := s.auth.VerifyToken(tok)
			if err != nil {
				writeProblemReq(w, r, http.StatusUnauthorized, "invalid_token", err.Error())
				return
			}
			if err := s.verifyTokenVersion(r.Context(), claims); err != nil {
				s.writeVerifyTokenVersionError(w, r, err)
				return
			}
			ctx := context.WithValue(r.Context(), claimsKey, claims)
			next(w, r.WithContext(ctx))
			return
		}

		ticket := strings.TrimSpace(r.URL.Query().Get("ticket"))
		if ticket == "" {
			writeProblemReq(w, r, http.StatusUnauthorized, "missing_token", "missing authentication token or stream ticket")
			return
		}
		claims, ok := s.sseTickets.Consume(r.Context(), ticket)
		if !ok || claims == nil {
			writeProblemReq(w, r, http.StatusUnauthorized, "invalid_ticket", "invalid or expired stream ticket")
			return
		}
		if claims.Exp > 0 && time.Now().UTC().Unix() >= claims.Exp {
			writeProblemReq(w, r, http.StatusUnauthorized, "token_expired", "token expired")
			return
		}
		if err := s.verifyTokenVersion(r.Context(), claims); err != nil {
			s.writeVerifyTokenVersionError(w, r, err)
			return
		}
		ctx := context.WithValue(r.Context(), claimsKey, claims)
		next(w, r.WithContext(ctx))
	}
}

func (s *Server) requireRole(roles []string, next http.HandlerFunc) http.HandlerFunc {
	allowed := make(map[string]bool, len(roles))
	for _, r := range roles {
		allowed[r] = true
	}
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		claims := currentClaims(r)
		if claims == nil || !allowed[claims.Role] {
			writeProblemReq(w, r, http.StatusForbidden, "forbidden", "insufficient role permissions")
			return
		}
		next(w, r)
	})
}

func currentClaims(r *http.Request) *Claims {
	c, _ := r.Context().Value(claimsKey).(*Claims)
	return c
}

// verifyLocalCredentials looks up a local user and validates the password in constant time.
// Returns (user, authenticated, found, backendErr).
// When found is false and s.htpasswd is configured, callers should delegate the
// timing-oracle dummy bcrypt guard to s.htpasswd.Verify so valid htpasswd logins
// do not pay two bcrypt hashes.
func (s *Server) verifyLocalCredentials(ctx context.Context, username, password string) (*store.User, bool, bool, error) {
	if s.authStore == nil {
		return nil, false, false, nil
	}
	u, err := s.authStore.GetUserByUsername(ctx, username)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			if s.htpasswd == nil {
				_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(truncateBcryptInput(password))) //nolint:errcheck // intentional constant-time dummy compare to hide user existence
			}
			return nil, false, false, nil
		}
		return nil, false, false, err
	}
	if len(password) > maxPasswordBytes {
		return u, false, true, nil
	}
	if !strings.HasPrefix(u.PasswordHash, "$2") {
		_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(password)) //nolint:errcheck // intentional constant-time dummy compare for non-bcrypt accounts
		return u, false, true, nil
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)); err != nil {
		return u, false, true, nil //nolint:nilerr // password mismatch is an authentication failure, not an internal error
	}
	return u, true, true, nil
}

// verifyCredentials looks up a user in the local store, then in the htpasswd file.
func (s *Server) verifyCredentials(ctx context.Context, username, password string) (u *store.User, ok bool, err error) {
	u, ok, found, err := s.verifyLocalCredentials(ctx, username, password)
	// Fall back to htpasswd ONLY when the user does not exist in the local store,
	// so local accounts (password changes, OIDC accounts, demotions) stay authoritative.
	if err != nil || found || s.htpasswd == nil || !s.htpasswd.Verify(username, password) {
		return u, ok, err
	}
	role := s.htpasswdDefaultRole
	if !isValidRole(role) {
		role = "viewer"
	}
	return &store.User{
		ID:          0,
		Username:    username,
		Role:        role,
		DisplayName: username,
		ContactName: username, // as in the Nagios CGIs: a user is the contact of the same name, or sees nothing
		AuthSource:  htpasswdAuthSource,
	}, true, nil
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.authStore == nil && s.htpasswd == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "auth store is not initialized")
		return
	}
	if r.ContentLength != 0 {
		mediaType, _, mErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if mErr != nil || mediaType != "application/json" {
			writeProblemReq(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
			return
		}
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	username := strings.TrimSpace(req.Username)
	clientIP := ClientIPWithTrustedProxies(r, s.trustedProxies)
	if blocked, retryAfter := s.loginBackoff.Check(username, clientIP); blocked {
		retrySecs := max(int(math.Ceil(retryAfter.Seconds())), 1)
		w.Header().Set("Retry-After", strconv.Itoa(retrySecs))
		writeProblemReq(w, r, http.StatusTooManyRequests, "account_backoff", "too many failed login attempts; please retry later")
		return
	}

	u, ok, err := s.verifyCredentials(r.Context(), username, req.Password)
	if err != nil {
		s.writeInternalError(w, r, "login lookup failed", err)
		return
	}
	if !ok {
		s.loginBackoff.RecordFailure(username, clientIP)
		writeProblemReq(w, r, http.StatusUnauthorized, "invalid_credentials", "invalid credentials")
		return
	}
	s.loginBackoff.RecordSuccess(username, clientIP)

	tok, exp, err := s.issueSessionToken(r.Context(), u)
	if err != nil {
		s.writeInternalError(w, r, "failed to issue session token", err)
		return
	}
	setSessionCookieForRequest(w, tok, exp, s.allowInsecureCookies, s.isHTTPSRequest(r))
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      tok,
		"expires_at": exp,
		"user": map[string]any{
			"id":           u.ID,
			"username":     u.Username,
			"role":         u.Role,
			"display_name": u.DisplayName,
			"contact_name": u.ContactName,
		},
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tok, src := extractAuthToken(r)
	if src == authSourceCookie {
		if err := s.verifyCookieCSRF(r); err != nil {
			writeProblemReq(w, r, http.StatusForbidden, "csrf_rejected", err.Error())
			return
		}
	}
	if tok != "" {
		if claims, err := s.auth.VerifyToken(tok); err == nil {
			if tvErr := s.verifyTokenVersion(r.Context(), claims); tvErr == nil {
				if claims.AuthSource != htpasswdAuthSource && s.tokenVersionBumper != nil {
					if bumpErr := s.tokenVersionBumper.BumpUserTokenVersion(r.Context(), claims.Sub); bumpErr != nil && !errors.Is(bumpErr, store.ErrNotFound) {
						s.logger.Warn("logout token version bump failed",
							"request_id", RequestIDFromContext(r.Context()),
							"user_id", claims.Sub,
							"err", bumpErr,
						)
					}
				}
				s.audit(r.Context(), claims.Username, "LOGOUT", claims.Username, mustJSON(map[string]any{"user_id": claims.Sub}))
			} else if !errors.Is(tvErr, errTokenRevoked) {
				s.logger.Warn("logout token version check failed",
					"request_id", RequestIDFromContext(r.Context()),
					"user_id", claims.Sub,
					"err", tvErr,
				)
			}
		}
	}
	clearSessionCookieForRequest(w, s.allowInsecureCookies, s.isHTTPSRequest(r))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleCreateStreamTicket(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	claims := currentClaims(r)
	if claims == nil {
		writeProblemReq(w, r, http.StatusUnauthorized, "unauthorized", "missing authentication")
		return
	}
	ticket, exp, err := s.sseTickets.Issue(r.Context(), claims)
	if err != nil {
		s.writeInternalError(w, r, "failed to issue stream ticket", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ticket":     ticket,
		"expires_at": exp,
	})
}

func (s *Server) sessionUserSummary(ctx context.Context, claims *Claims) map[string]any {
	contactName := strings.TrimSpace(claims.ContactName)
	canManageConfig := isAdminRole(claims.Role) || claims.CanManageConfig
	if u, uErr := s.requestUser(ctx, claims); uErr == nil && u != nil {
		contactName = strings.TrimSpace(u.ContactName)
		canManageConfig = isAdminRole(u.Role) || u.CanManageConfig
	}
	return map[string]any{
		"id":                claims.Sub,
		"username":          claims.Username,
		"role":              claims.Role,
		"display_name":      claims.DisplayName,
		"contact_name":      contactName,
		"can_manage_config": canManageConfig,
	}
}

// handleAuthSession returns the current session status without emitting HTTP 401
// on unauthenticated visits, keeping browser console logs clean on /login and logout.
func (s *Server) handleAuthSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tok, _ := extractAuthToken(r)
	if tok == "" {
		writeJSON(w, http.StatusOK, map[string]any{"authenticated": false, "user": nil})
		return
	}
	claims, err := s.auth.VerifyToken(tok)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"authenticated": false, "user": nil})
		return
	}
	if err := s.verifyTokenVersion(r.Context(), claims); err != nil {
		if !errors.Is(err, errTokenRevoked) {
			s.logger.Warn("auth session token version check failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"authenticated": false, "user": nil})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"user":          s.sessionUserSummary(r.Context(), claims),
	})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.sessionUserSummary(r.Context(), currentClaims(r)))
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	if s.authStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "auth store is not initialized")
		return
	}
	users, err := s.authStore.ListUsers(r.Context())
	if err != nil {
		s.writeInternalError(w, r, "list users failed", err)
		return
	}
	writeJSON(w, http.StatusOK, nonNilSlice(users))
}

func isConflictErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, store.ErrConflict) || errors.Is(err, domain.ErrConflict) {
		return true
	}
	var conflictMarker interface{ Conflict() bool }
	if errors.As(err, &conflictMarker) && conflictMarker.Conflict() {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "23505") ||
		strings.Contains(msg, "duplicate key") ||
		strings.Contains(msg, "unique constraint") ||
		strings.Contains(msg, "already exists")
}

func validatePasswordLength(password string) error {
	if len(password) < minPasswordBytes || len(password) > maxPasswordBytes {
		return fmt.Errorf("password must be between %d and %d bytes", minPasswordBytes, maxPasswordBytes)
	}
	return nil
}

func validateCreateUserInput(username, displayName, password, role string) (code, detail string) {
	if username == "" {
		return "invalid_input", "username is required"
	}
	if utf8.RuneCountInString(username) > 64 {
		return "invalid_input", "username must not exceed 64 characters"
	}
	if utf8.RuneCountInString(displayName) > 128 {
		return "invalid_input", "display_name must not exceed 128 characters"
	}
	if err := validatePasswordLength(password); err != nil {
		return "invalid_input", err.Error()
	}
	if !isValidRole(role) {
		return "invalid_role", "role must be admin, operator, or viewer"
	}
	return "", ""
}

func (s *Server) writeUserStoreError(w http.ResponseWriter, r *http.Request, err error, lastAdminDetail, logMsg string) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeProblemReq(w, r, http.StatusNotFound, "not_found", "user not found")
	case errors.Is(err, store.ErrLastAdmin):
		writeProblemReq(w, r, http.StatusConflict, "last_admin_protected", lastAdminDetail)
	case errors.Is(err, store.ErrValidation):
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "invalid user attributes")
	case isConflictErr(err):
		writeProblemReq(w, r, http.StatusConflict, "user_exists", "username already exists")
	default:
		s.writeInternalError(w, r, logMsg, err)
	}
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	if s.authStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "auth store is not initialized")
		return
	}
	var req struct {
		Username        string `json:"username"`
		Password        string `json:"password"`
		Role            string `json:"role"`
		DisplayName     string `json:"display_name"`
		ContactName     string `json:"contact_name"`
		CanManageConfig bool   `json:"can_manage_config"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	req.Role = strings.ToLower(strings.TrimSpace(req.Role))
	req.ContactName = strings.TrimSpace(req.ContactName)
	if utf8.RuneCountInString(req.ContactName) > 128 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "contact_name must not exceed 128 characters")
		return
	}
	if code, detail := validateCreateUserInput(req.Username, req.DisplayName, req.Password, req.Role); code != "" {
		writeProblemReq(w, r, http.StatusBadRequest, code, detail)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		s.writeInternalError(w, r, "bcrypt hash failed", err)
		return
	}
	u, err := s.authStore.CreateUser(r.Context(), store.User{
		Username:        req.Username,
		PasswordHash:    string(hash),
		Role:            req.Role,
		DisplayName:     req.DisplayName,
		ContactName:     req.ContactName,
		CanManageConfig: req.CanManageConfig,
	})
	if err != nil {
		s.writeUserStoreError(w, r, err, "", "create user failed")
		return
	}
	u.PasswordHash = ""
	s.audit(r.Context(), currentClaims(r).Username, "CREATE_USER", u.Username, mustJSON(map[string]any{
		"role":         u.Role,
		"contact_name": u.ContactName,
	}))
	writeJSON(w, http.StatusCreated, u)
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	if s.authStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "auth store is not initialized")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "invalid user id")
		return
	}
	var req struct {
		Role            *string `json:"role"`
		DisplayName     *string `json:"display_name"`
		Password        *string `json:"password"`
		ContactName     *string `json:"contact_name"`
		CanManageConfig *bool   `json:"can_manage_config"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}

	var requestedRole string
	if req.Role != nil && strings.TrimSpace(*req.Role) != "" {
		normalized := strings.ToLower(strings.TrimSpace(*req.Role))
		if !isValidRole(normalized) {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_role", "role must be admin, operator, or viewer")
			return
		}
		requestedRole = normalized
	}

	var passwordHash string
	if req.Password != nil && *req.Password != "" {
		if err := validatePasswordLength(*req.Password); err != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", err.Error())
			return
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(*req.Password), bcrypt.DefaultCost)
		if err != nil {
			s.writeInternalError(w, r, "bcrypt hash failed", err)
			return
		}
		passwordHash = string(hash)
	}

	if req.DisplayName != nil {
		if utf8.RuneCountInString(*req.DisplayName) > 128 {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "display_name must not exceed 128 characters")
			return
		}
	}

	if req.ContactName != nil {
		if utf8.RuneCountInString(strings.TrimSpace(*req.ContactName)) > 128 {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "contact_name must not exceed 128 characters")
			return
		}
	}

	target, err := s.authStore.GetUserByID(r.Context(), id)
	if err != nil {
		s.writeUserStoreError(w, r, err, "", "get user by id failed")
		return
	}

	if passwordHash != "" && (strings.EqualFold(target.AuthSource, "oidc") || target.PasswordHash == oidcPasswordPlaceholder) {
		writeProblemReq(w, r, http.StatusConflict, "oidc_user_password_forbidden", "cannot set a local password on an OIDC-managed user")
		return
	}

	newRole := target.Role
	if requestedRole != "" {
		newRole = requestedRole
	}
	newDisplayName := target.DisplayName
	if req.DisplayName != nil {
		newDisplayName = *req.DisplayName
	}

	// Rely on store.UpdateUser's transactional multi-Broker last-admin guard (store.ErrLastAdmin).
	updated, err := s.authStore.UpdateUser(r.Context(), id, newRole, newDisplayName, passwordHash)
	if err != nil {
		s.writeUserStoreError(w, r, err, "cannot demote the last admin user", "update user failed")
		return
	}
	contactChanged := false
	if req.ContactName != nil {
		updated, err = s.authStore.SetUserContactName(r.Context(), id, *req.ContactName)
		if err != nil {
			s.writeUserStoreError(w, r, err, "", "update user contact scope failed")
			return
		}
		contactChanged = target.ContactName != updated.ContactName
	}
	if req.CanManageConfig != nil {
		updated, err = s.setUserDelegation(r.Context(), id, *req.CanManageConfig)
		if err != nil {
			s.writeUserStoreError(w, r, err, "", "update user delegation flag failed")
			return
		}
		if target.CanManageConfig != updated.CanManageConfig {
			contactChanged = true
		}
	}
	if contactChanged && s.tokenVersionBumper != nil {
		if bumpErr := s.tokenVersionBumper.BumpUserTokenVersion(r.Context(), id); bumpErr != nil && !errors.Is(bumpErr, store.ErrNotFound) {
			s.logger.Warn("contact scope change token version bump failed",
				"request_id", RequestIDFromContext(r.Context()),
				"user_id", id,
				"err", bumpErr,
			)
		}
	}
	updated.PasswordHash = ""
	s.audit(r.Context(), currentClaims(r).Username, "UPDATE_USER", updated.Username, mustJSON(map[string]any{
		"id":                updated.ID,
		"role":              updated.Role,
		"display_name":      updated.DisplayName,
		"contact_name":      updated.ContactName,
		"can_manage_config": updated.CanManageConfig,
		"password_changed":  passwordHash != "",
	}))
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	if s.authStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "auth store is not initialized")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "invalid user id")
		return
	}
	claims := currentClaims(r)
	if claims != nil && claims.Sub == id {
		writeProblemReq(w, r, http.StatusBadRequest, "self_delete_forbidden", "cannot delete your own account")
		return
	}

	target, err := s.authStore.GetUserByID(r.Context(), id)
	if err != nil {
		s.writeUserStoreError(w, r, err, "", "get user by id failed")
		return
	}

	// Rely on store.DeleteUser's transactional multi-Broker last-admin guard (store.ErrLastAdmin).
	if err := s.authStore.DeleteUser(r.Context(), id); err != nil {
		s.writeUserStoreError(w, r, err, "cannot delete the last admin user", "delete user failed")
		return
	}
	s.audit(r.Context(), claims.Username, "DELETE_USER", target.Username, mustJSON(map[string]any{
		"id":   target.ID,
		"role": target.Role,
	}))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func isValidRole(role string) bool {
	return role == "admin" || role == "operator" || role == "viewer"
}

type sseTicketPayload struct {
	JTI          string `json:"jti"`
	Sub          int64  `json:"sub"`
	Username     string `json:"u"`
	Role         string `json:"r"`
	ContactName  string `json:"cn,omitempty"`
	AuthSource   string `json:"as,omitempty"`
	TokenVersion int64  `json:"tv,omitempty"`
	SessionExp   int64  `json:"se,omitempty"`
	TicketExp    int64  `json:"te"`
}

type sseTicketStore struct {
	secStore         sseTicketPersistence
	hmacSecret       []byte
	previousSecret   []byte
	previousSecretFn func() []byte
	now              func() time.Time

	mu       sync.Mutex
	consumed map[string]time.Time
}

func newSSETicketStore(authSt store.AuthStore, hmacSecret []byte, clock func() time.Time) *sseTicketStore {
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	var secSt sseTicketPersistence
	if !isNilInterface(authSt) {
		if ss, ok := authSt.(sseTicketPersistence); ok {
			secSt = ss
		}
	}
	secret := append([]byte(nil), hmacSecret...)
	if len(secret) == 0 {
		secret = make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			panic("api: crypto/rand unavailable for ephemeral SSE ticket secret: " + err.Error())
		}
	}
	return &sseTicketStore{
		secStore:   secSt,
		hmacSecret: secret,
		now:        clock,
		consumed:   make(map[string]time.Time),
	}
}

func (t *sseTicketStore) SetPreviousSecret(secret []byte) {
	t.mu.Lock()
	if len(secret) == 0 {
		t.previousSecret = nil
	} else {
		t.previousSecret = append([]byte(nil), secret...)
	}
	t.mu.Unlock()
}

func hashSSETicket(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func signSSETicket(secret []byte, payload string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("sse-ticket-v1:" + payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (t *sseTicketStore) sign(payload string) string {
	return signSSETicket(t.hmacSecret, payload)
}

func (t *sseTicketStore) verifySignature(payload, sig string) bool {
	if hmac.Equal([]byte(sig), []byte(t.sign(payload))) {
		return true
	}
	t.mu.Lock()
	prev := append([]byte(nil), t.previousSecret...)
	prevFn := t.previousSecretFn
	t.mu.Unlock()
	if len(prev) > 0 && hmac.Equal([]byte(sig), []byte(signSSETicket(prev, payload))) {
		return true
	}
	if prevFn != nil {
		if dynPrev := prevFn(); len(dynPrev) > 0 && hmac.Equal([]byte(sig), []byte(signSSETicket(dynPrev, payload))) {
			return true
		}
	}
	return false
}

func (t *sseTicketStore) Issue(ctx context.Context, c *Claims) (string, time.Time, error) {
	now := t.now()
	exp := now.Add(sseTicketTTL)
	if t.secStore != nil {
		tok, err := randomURLToken(32)
		if err != nil {
			return "", time.Time{}, err
		}
		var sessionExp time.Time
		if c.Exp > 0 {
			sessionExp = time.Unix(c.Exp, 0).UTC()
		}
		if err := t.secStore.SaveSSETicket(ctx, hashSSETicket(tok), store.SSETicket{
			UserID:       c.Sub,
			Username:     c.Username,
			Role:         c.Role,
			AuthSource:   c.AuthSource,
			ContactName:  c.ContactName,
			TokenVersion: c.TokenVersion,
			ExpiresAt:    exp,
			SessionExp:   sessionExp,
		}); err != nil {
			return "", time.Time{}, err
		}
		return tok, exp, nil
	}

	// HMAC-signed stateless fallback when no AuthSecurityStore is wired (single-use tracked in-process).
	jti, err := randomURLToken(16)
	if err != nil {
		return "", time.Time{}, err
	}
	raw, err := json.Marshal(sseTicketPayload{
		JTI:          jti,
		Sub:          c.Sub,
		Username:     c.Username,
		Role:         c.Role,
		ContactName:  c.ContactName,
		AuthSource:   c.AuthSource,
		TokenVersion: c.TokenVersion,
		SessionExp:   c.Exp,
		TicketExp:    exp.Unix(),
	})
	if err != nil {
		return "", time.Time{}, err
	}
	b64 := base64.RawURLEncoding.EncodeToString(raw)
	return "v1." + b64 + "." + t.sign(b64), exp, nil
}

func (t *sseTicketStore) Consume(ctx context.Context, tok string) (*Claims, bool) {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return nil, false
	}
	now := t.now()
	if t.secStore != nil {
		entry, ok, err := t.secStore.ConsumeSSETicket(ctx, hashSSETicket(tok))
		if err != nil || !ok || !entry.ExpiresAt.After(now) {
			return nil, false
		}
		var sessionExpUnix int64
		if !entry.SessionExp.IsZero() {
			sessionExpUnix = entry.SessionExp.Unix()
		}
		return &Claims{
			Sub:          entry.UserID,
			Username:     entry.Username,
			Role:         entry.Role,
			AuthSource:   entry.AuthSource,
			ContactName:  entry.ContactName,
			TokenVersion: entry.TokenVersion,
			Exp:          sessionExpUnix,
		}, true
	}

	parts := strings.Split(tok, ".")
	if len(parts) != 3 || parts[0] != "v1" {
		return nil, false
	}
	if !t.verifySignature(parts[1], parts[2]) {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, false
	}
	var p sseTicketPayload
	if err := json.Unmarshal(raw, &p); err != nil || p.JTI == "" || p.Username == "" {
		return nil, false
	}
	ticketExp := time.Unix(p.TicketExp, 0).UTC()
	if !ticketExp.After(now) {
		return nil, false
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	for k, expAt := range t.consumed {
		if !now.Before(expAt) {
			delete(t.consumed, k)
		}
	}
	if _, already := t.consumed[p.JTI]; already {
		return nil, false
	}
	if len(t.consumed) >= maxSSETickets {
		var oldestKey string
		var oldestExp time.Time
		for k, expAt := range t.consumed {
			if oldestKey == "" || expAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = expAt
			}
		}
		if oldestKey != "" {
			delete(t.consumed, oldestKey)
		}
	}
	t.consumed[p.JTI] = ticketExp
	return &Claims{
		Sub:          p.Sub,
		Username:     p.Username,
		Role:         p.Role,
		ContactName:  p.ContactName,
		AuthSource:   p.AuthSource,
		TokenVersion: p.TokenVersion,
		Exp:          p.SessionExp,
	}, true
}
