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
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/bcrypt"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

type ctxKey string

const (
	claimsKey ctxKey = "auth_claims"

	// SessionCookieName is the HttpOnly session cookie carrying the signed JWT.
	SessionCookieName = "shinken_session"

	deprecatedWeakDevSecret = "shinken-go-dev-secret-change-in-production" // #nosec G101 -- blocklist constant rejecting legacy insecure dev secret
	minProdSecretBytes      = 32
	jwtClockSkewSeconds     = 60
	sseTicketTTL            = 30 * time.Second
	maxSSETickets           = 8192
)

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

// Claims represents a signed HMAC-SHA256 JWT payload.
type Claims struct {
	Sub          int64  `json:"sub"`
	Username     string `json:"username"`
	Role         string `json:"role"`
	DisplayName  string `json:"display_name"`
	Iat          int64  `json:"iat"`
	Nbf          int64  `json:"nbf,omitempty"`
	Exp          int64  `json:"exp"`
	TokenVersion int64  `json:"tv,omitempty"`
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
	secret []byte
	ttl    time.Duration
}

func NewAuthManager(secret string, ttl time.Duration) *AuthManager {
	var secretBytes []byte
	if secret == "" {
		secretBytes = make([]byte, 32)
		if _, err := rand.Read(secretBytes); err != nil {
			panic("api: crypto/rand unavailable for ephemeral JWT secret: " + err.Error())
		}
		slog.Warn("SHINKEN_JWT_SECRET not configured; generated ephemeral 32-byte CSPRNG secret (sessions will not survive restarts or span multiple brokers)")
	} else {
		secretBytes = []byte(secret)
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return &AuthManager{secret: secretBytes, ttl: ttl}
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
		password = "shinken-admin"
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
	return a.IssueTokenWithVersion(u, 0)
}

func (a *AuthManager) IssueTokenWithVersion(u *store.User, tokenVersion int64) (string, time.Time, error) {
	now := time.Now().UTC()
	exp := now.Add(a.ttl)
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payloadBytes, err := json.Marshal(Claims{
		Sub:          u.ID,
		Username:     u.Username,
		Role:         u.Role,
		DisplayName:  u.DisplayName,
		Iat:          now.Unix(),
		Nbf:          now.Unix(),
		Exp:          exp.Unix(),
		TokenVersion: tokenVersion,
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
	if !hmac.Equal([]byte(parts[2]), []byte(expected)) {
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
	mac := hmac.New(sha256.New, a.secret)
	mac.Write([]byte(input))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func setSessionCookie(w http.ResponseWriter, token string, exp time.Time, allowInsecure bool) {
	maxAge := int(time.Until(exp).Seconds())
	if maxAge < 0 {
		maxAge = 0
	}
	// #nosec G124 -- Secure defaults to true and is disabled only via explicit AllowInsecureCookies/dev-mode
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  exp.UTC(),
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   !allowInsecure,
		SameSite: http.SameSiteLaxMode,
	})
}

func clearSessionCookie(w http.ResponseWriter, allowInsecure bool) {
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
// HttpOnly shinken_session cookie (NEVER from ?token= query parameters).
func extractAuthToken(r *http.Request) (string, authSource) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		if tok := strings.TrimSpace(auth[7:]); tok != "" {
			return tok, authSourceBearer
		}
	}
	if c, err := r.Cookie(SessionCookieName); err == nil {
		if tok := strings.TrimSpace(c.Value); tok != "" {
			return tok, authSourceCookie
		}
	}
	return "", authSourceNone
}

func isSafeHTTPMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

func (s *Server) verifyCookieCSRF(r *http.Request) error {
	if isSafeHTTPMethod(r.Method) {
		return nil
	}
	sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if sfs != "" && sfs != "same-origin" && sfs != "none" {
		return fmt.Errorf("CSRF check failed: cross-site request rejected")
	}

	reqHost := strings.ToLower(strings.TrimSpace(r.Host))
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" {
			return fmt.Errorf("CSRF check failed: invalid Origin header")
		}
		if strings.ToLower(u.Host) != reqHost && !s.isExplicitCORSOrigin(origin) {
			return fmt.Errorf("CSRF check failed: origin mismatch")
		}
		return nil
	}

	if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || u.Host == "" || strings.ToLower(u.Host) != reqHost {
			return fmt.Errorf("CSRF check failed: referer mismatch")
		}
		return nil
	}

	if sfs == "same-origin" || sfs == "none" {
		return nil
	}
	return fmt.Errorf("CSRF check failed: missing Origin or Sec-Fetch-Site header")
}

func (s *Server) verifyTokenVersion(ctx context.Context, claims *Claims) error {
	if s.authStore == nil || claims == nil {
		return nil
	}
	tvr, ok := s.authStore.(TokenVersionReader)
	if !ok {
		return nil
	}
	ver, err := tvr.GetUserTokenVersion(ctx, claims.Sub)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errors.New("token revoked")
		}
		return fmt.Errorf("verify token version: %w", err)
	}
	if ver != claims.TokenVersion {
		return errors.New("token revoked")
	}
	return nil
}

func (s *Server) issueSessionToken(ctx context.Context, u *store.User) (string, time.Time, error) {
	var ver int64
	if s.authStore != nil {
		if tvr, ok := s.authStore.(TokenVersionReader); ok {
			if v, err := tvr.GetUserTokenVersion(ctx, u.ID); err == nil {
				ver = v
			}
		}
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
			writeProblemReq(w, r, http.StatusUnauthorized, "token_revoked", "token revoked")
			return
		}
		ctx := context.WithValue(r.Context(), claimsKey, claims)
		next(w, r.WithContext(ctx))
	}
}

// requireStreamAuth authenticates SSE connections via Authorization header,
// HttpOnly shinken_session cookie, OR a short-lived single-use ?ticket= issued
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
				writeProblemReq(w, r, http.StatusUnauthorized, "token_revoked", "token revoked")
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
		claims, ok := s.sseTickets.Consume(ticket)
		if !ok || claims == nil {
			writeProblemReq(w, r, http.StatusUnauthorized, "invalid_ticket", "invalid or expired stream ticket")
			return
		}
		if time.Now().UTC().Unix() >= claims.Exp {
			writeProblemReq(w, r, http.StatusUnauthorized, "token_expired", "token expired")
			return
		}
		if err := s.verifyTokenVersion(r.Context(), claims); err != nil {
			writeProblemReq(w, r, http.StatusUnauthorized, "token_revoked", "token revoked")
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

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	username := strings.TrimSpace(req.Username)
	if blocked, retryAfter := s.loginBackoff.Check(username); blocked {
		retrySecs := int(math.Ceil(retryAfter.Seconds()))
		if retrySecs < 1 {
			retrySecs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(retrySecs))
		writeProblemReq(w, r, http.StatusTooManyRequests, "account_backoff", "too many failed login attempts; please retry later")
		return
	}

	u, err := s.authStore.GetUserByUsername(r.Context(), username)
	if err != nil {
		s.loginBackoff.RecordFailure(username)
		writeProblemReq(w, r, http.StatusUnauthorized, "invalid_credentials", "invalid credentials")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(req.Password)); err != nil {
		s.loginBackoff.RecordFailure(username)
		writeProblemReq(w, r, http.StatusUnauthorized, "invalid_credentials", "invalid credentials")
		return
	}
	s.loginBackoff.RecordSuccess(username)

	tok, exp, err := s.issueSessionToken(r.Context(), u)
	if err != nil {
		s.writeInternalError(w, r, "failed to issue session token", err)
		return
	}
	setSessionCookie(w, tok, exp, s.allowInsecureCookies)
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      tok,
		"expires_at": exp,
		"user": map[string]any{
			"id":           u.ID,
			"username":     u.Username,
			"role":         u.Role,
			"display_name": u.DisplayName,
		},
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if _, src := extractAuthToken(r); src == authSourceCookie {
		if err := s.verifyCookieCSRF(r); err != nil {
			writeProblemReq(w, r, http.StatusForbidden, "csrf_rejected", err.Error())
			return
		}
	}
	clearSessionCookie(w, s.allowInsecureCookies)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleCreateStreamTicket(w http.ResponseWriter, r *http.Request) {
	claims := currentClaims(r)
	if claims == nil {
		writeProblemReq(w, r, http.StatusUnauthorized, "unauthorized", "missing authentication")
		return
	}
	ticket, exp, err := s.sseTickets.Issue(claims)
	if err != nil {
		s.writeInternalError(w, r, "failed to issue stream ticket", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ticket":     ticket,
		"expires_at": exp,
	})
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
		writeJSON(w, http.StatusOK, map[string]any{"authenticated": false, "user": nil})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"user": map[string]any{
			"id":           claims.Sub,
			"username":     claims.Username,
			"role":         claims.Role,
			"display_name": claims.DisplayName,
		},
	})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	claims := currentClaims(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"id":           claims.Sub,
		"username":     claims.Username,
		"role":         claims.Role,
		"display_name": claims.DisplayName,
	})
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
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
	if errors.Is(err, domain.ErrConflict) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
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

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username    string `json:"username"`
		Password    string `json:"password"`
		Role        string `json:"role"`
		DisplayName string `json:"display_name"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	req.Role = strings.ToLower(strings.TrimSpace(req.Role))
	if req.Username == "" || len(req.Password) < 6 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "username required and password must be >= 6 chars")
		return
	}
	if !isValidRole(req.Role) {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_role", "role must be admin, operator, or viewer")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		s.writeInternalError(w, r, "bcrypt hash failed", err)
		return
	}
	u, err := s.authStore.CreateUser(r.Context(), store.User{
		Username:     req.Username,
		PasswordHash: string(hash),
		Role:         req.Role,
		DisplayName:  req.DisplayName,
	})
	if err != nil {
		if isConflictErr(err) {
			writeProblemReq(w, r, http.StatusConflict, "user_exists", "username already exists")
			return
		}
		s.writeInternalError(w, r, "create user failed", err)
		return
	}
	u.PasswordHash = ""
	s.audit(r.Context(), currentClaims(r).Username, "CREATE_USER", u.Username, mustJSON(map[string]string{"role": u.Role}))
	writeJSON(w, http.StatusCreated, u)
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "invalid user id")
		return
	}
	var req struct {
		Role        *string `json:"role"`
		DisplayName *string `json:"display_name"`
		Password    *string `json:"password"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}

	target, err := s.authStore.GetUserByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "user not found")
			return
		}
		s.writeInternalError(w, r, "get user by id failed", err)
		return
	}

	newRole := target.Role
	if req.Role != nil && strings.TrimSpace(*req.Role) != "" {
		normalized := strings.ToLower(strings.TrimSpace(*req.Role))
		if !isValidRole(normalized) {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_role", "role must be admin, operator, or viewer")
			return
		}
		newRole = normalized
	}

	newDisplayName := target.DisplayName
	if req.DisplayName != nil {
		newDisplayName = *req.DisplayName
	}

	var passwordHash string
	if req.Password != nil && *req.Password != "" {
		if len(*req.Password) < 6 {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "password must be >= 6 chars")
			return
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(*req.Password), bcrypt.DefaultCost)
		if err != nil {
			s.writeInternalError(w, r, "bcrypt hash failed", err)
			return
		}
		passwordHash = string(hash)
	}

	if target.Role == "admin" && newRole != "admin" {
		admins, err := s.countAdmins(r.Context())
		if err != nil {
			s.writeInternalError(w, r, "count admins failed", err)
			return
		}
		if admins <= 1 {
			writeProblemReq(w, r, http.StatusBadRequest, "last_admin_protected", "cannot demote the last admin user")
			return
		}
	}

	updated, err := s.authStore.UpdateUser(r.Context(), id, newRole, newDisplayName, passwordHash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "user not found")
			return
		}
		s.writeInternalError(w, r, "update user failed", err)
		return
	}
	updated.PasswordHash = ""
	s.audit(r.Context(), currentClaims(r).Username, "UPDATE_USER", updated.Username, mustJSON(map[string]any{
		"id":               updated.ID,
		"role":             updated.Role,
		"display_name":     updated.DisplayName,
		"password_changed": passwordHash != "",
	}))
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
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
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "user not found")
			return
		}
		s.writeInternalError(w, r, "get user by id failed", err)
		return
	}
	if target.Role == "admin" {
		admins, err := s.countAdmins(r.Context())
		if err != nil {
			s.writeInternalError(w, r, "count admins failed", err)
			return
		}
		if admins <= 1 {
			writeProblemReq(w, r, http.StatusBadRequest, "last_admin_protected", "cannot delete the last admin user")
			return
		}
	}

	if err := s.authStore.DeleteUser(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "user not found")
			return
		}
		s.writeInternalError(w, r, "delete user failed", err)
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

func (s *Server) countAdmins(ctx context.Context) (int, error) {
	users, err := s.authStore.ListUsers(ctx)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, u := range users {
		if u.Role == "admin" {
			count++
		}
	}
	return count, nil
}

type sseTicketEntry struct {
	claims    Claims
	expiresAt time.Time
}

type sseTicketStore struct {
	mu      sync.Mutex
	now     func() time.Time
	tickets map[string]sseTicketEntry
}

func newSSETicketStore(clock func() time.Time) *sseTicketStore {
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	return &sseTicketStore{
		now:     clock,
		tickets: make(map[string]sseTicketEntry),
	}
}

func (t *sseTicketStore) Issue(c *Claims) (string, time.Time, error) {
	tok, err := randomURLToken(32)
	if err != nil {
		return "", time.Time{}, err
	}
	now := t.now()
	exp := now.Add(sseTicketTTL)
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, v := range t.tickets {
		if !now.Before(v.expiresAt) {
			delete(t.tickets, k)
		}
	}
	if len(t.tickets) >= maxSSETickets {
		var oldestKey string
		var oldestExp time.Time
		for k, v := range t.tickets {
			if oldestKey == "" || v.expiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = v.expiresAt
			}
		}
		if oldestKey != "" {
			delete(t.tickets, oldestKey)
		}
	}
	t.tickets[tok] = sseTicketEntry{claims: *c, expiresAt: exp}
	return tok, exp, nil
}

func (t *sseTicketStore) Consume(tok string) (*Claims, bool) {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	entry, ok := t.tickets[tok]
	if !ok {
		return nil, false
	}
	delete(t.tickets, tok)
	if !now.Before(entry.expiresAt) {
		return nil, false
	}
	cp := entry.claims
	return &cp, true
}
