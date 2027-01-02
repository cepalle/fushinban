// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/cepalle/fushinban/internal/daemon/broker"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/graph"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

// --- Auth, Cookies, CSRF, TokenVersion, PATCH, CreateUser 409 vs 500 ---

func TestSecurity_AuthSecretValidationAndEphemeralCSPRNG(t *testing.T) {
	if err := ValidateSecret("", false); err == nil {
		t.Fatal("expected ValidateSecret to fail on empty secret in production")
	}
	if err := ValidateSecret("too-short-secret", false); err == nil {
		t.Fatal("expected ValidateSecret to fail on <32-byte secret in production")
	}
	if err := ValidateSecret(deprecatedWeakDevSecret, true); err == nil {
		t.Fatal("expected ValidateSecret to reject hardcoded dev secret even in dev mode")
	}
	if err := ValidateSecret(strings.Repeat("k", 32), false); err != nil {
		t.Fatalf("expected 32-byte secret to pass production validation, got: %v", err)
	}

	// Two empty-secret managers must produce distinct random CSPRNG secrets (never static).
	m1 := NewAuthManager("", time.Hour)
	m2 := NewAuthManager("", time.Hour)
	if len(m1.secret) != 32 || bytes.Equal(m1.secret, []byte(deprecatedWeakDevSecret)) {
		t.Fatalf("expected 32-byte random CSPRNG secret, got len=%d", len(m1.secret))
	}
	if bytes.Equal(m1.secret, m2.secret) {
		t.Fatal("two empty-secret AuthManagers generated identical secrets")
	}
}

func TestSecurity_JWTStrictHeaderNbfIatAndTokenVersionRevocation(t *testing.T) {
	auth := NewAuthManager(strings.Repeat("s", 32), time.Hour)

	// 1. Reject alg=none even if signed with the same secret!
	badHdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payloadBytes, _ := json.Marshal(Claims{Sub: 1, Username: "admin", Role: "admin", Iat: time.Now().Unix(), Exp: time.Now().Add(time.Hour).Unix()})
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	sig := auth.sign(badHdr + "." + payload)
	if _, err := auth.VerifyToken(badHdr + "." + payload + "." + sig); err == nil {
		t.Fatal("expected alg=none JWT to be rejected")
	}

	// 2. Reject invalid typ header.
	badTypHdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"NOTJWT"}`))
	if _, err := auth.VerifyToken(badTypHdr + "." + payload + "." + auth.sign(badTypHdr+"."+payload)); err == nil {
		t.Fatal("expected invalid typ JWT to be rejected")
	}

	// 3. Reject future nbf and far-future iat.
	goodHdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	futureNbfBytes, _ := json.Marshal(Claims{Sub: 1, Username: "admin", Role: "admin", Nbf: time.Now().Add(10 * time.Minute).Unix(), Exp: time.Now().Add(time.Hour).Unix()})
	futureNbfPayload := base64.RawURLEncoding.EncodeToString(futureNbfBytes)
	if _, err := auth.VerifyToken(goodHdr + "." + futureNbfPayload + "." + auth.sign(goodHdr+"."+futureNbfPayload)); err == nil {
		t.Fatal("expected future nbf token to be rejected")
	}
	futureIatBytes, _ := json.Marshal(Claims{Sub: 1, Username: "admin", Role: "admin", Iat: time.Now().Add(10 * time.Minute).Unix(), Exp: time.Now().Add(time.Hour).Unix()})
	futureIatPayload := base64.RawURLEncoding.EncodeToString(futureIatBytes)
	if _, err := auth.VerifyToken(goodHdr + "." + futureIatPayload + "." + auth.sign(goodHdr+"."+futureIatPayload)); err == nil {
		t.Fatal("expected future iat token to be rejected")
	}

	// 4. TokenVersionReader immediate revocation.
	baseStore := memory.New()
	tvStore := &tokenVersionMockStore{Store: baseStore, versions: map[int64]int64{1: 1}}
	srv := NewServer(Options{Store: tvStore, JWTSecret: strings.Repeat("s", 32), OIDC: &OIDCConfig{}})
	if err := srv.Auth().SeedDefaultAdmin(context.Background(), tvStore, "admin", "secret123"); err != nil {
		t.Fatal(err)
	}
	tok := loginForToken(t, srv.Handler(), "admin", "secret123")
	if rec := doAPIReq(srv.Handler(), http.MethodGet, "/api/v1/auth/me", tok, nil); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with matching token version, got %d %s", rec.Code, rec.Body.String())
	}
	// Bump token version -> existing JWT immediately revoked!
	tvStore.setVersion(1, 2)
	if rec := doAPIReq(srv.Handler(), http.MethodGet, "/api/v1/auth/me", tok, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after token version bump, got %d %s", rec.Code, rec.Body.String())
	}
}

type tokenVersionMockStore struct {
	store.Store
	mu       sync.RWMutex
	versions map[int64]int64
}

func (s *tokenVersionMockStore) setVersion(id, v int64) {
	s.mu.Lock()
	s.versions[id] = v
	s.mu.Unlock()
}

func (s *tokenVersionMockStore) GetUserTokenVersion(_ context.Context, userID int64) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.versions[userID]
	if !ok {
		return 0, store.ErrNotFound
	}
	return v, nil
}

func TestSecurity_SessionCookieLogoutCSRFNoQueryTokenAndPatchUser(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      strings.Repeat("x", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	if err := srv.Auth().SeedDefaultAdmin(ctx, st, "admin", "adminpass"); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. Login sets HttpOnly; Secure; SameSite=Lax fushinban_session cookie.
	loginRec := doAPIReq(h, http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"username": "admin", "password": "adminpass",
	})
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d", loginRec.Code)
	}
	var loginResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)

	var sessCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == SessionCookieName {
			sessCookie = c
			break
		}
	}
	if sessCookie == nil || !sessCookie.HttpOnly || !sessCookie.Secure || sessCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("expected HttpOnly Secure SameSite=Lax session cookie, got %+v", sessCookie)
	}

	// 2. ?token= query parameter MUST be rejected on general endpoints AND on /api/v1/stream.
	qReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me?token="+url.QueryEscape(loginResp.Token), nil)
	qRec := httptest.NewRecorder()
	h.ServeHTTP(qRec, qReq)
	if qRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 rejecting ?token= on /auth/me, got %d", qRec.Code)
	}
	qStreamReq := httptest.NewRequest(http.MethodGet, "/api/v1/stream?token="+url.QueryEscape(loginResp.Token), nil)
	qStreamRec := httptest.NewRecorder()
	h.ServeHTTP(qStreamRec, qStreamReq)
	if qStreamRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 rejecting ?token= on /stream, got %d", qStreamRec.Code)
	}

	// 3. Cookie auth works on GET.
	meReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	meReq.AddCookie(sessCookie)
	meRec := httptest.NewRecorder()
	h.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("cookie-authenticated GET /auth/me failed: %d %s", meRec.Code, meRec.Body.String())
	}

	// 4. Cookie-authenticated state-changing POST without CSRF headers or cross-site is rejected (403).
	createBody := `{"username":"u2","password":"password123","role":"viewer"}`
	csrfBad := httptest.NewRequest(http.MethodPost, "https://fushinban.local/api/v1/users", strings.NewReader(createBody))
	csrfBad.AddCookie(sessCookie)
	csrfBad.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfBad.Header.Set("Origin", "https://evil.example")
	csrfBadRec := httptest.NewRecorder()
	h.ServeHTTP(csrfBadRec, csrfBad)
	if csrfBadRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-site cookie POST, got %d", csrfBadRec.Code)
	}

	// Missing Origin and Sec-Fetch-Site also rejected.
	csrfMissing := httptest.NewRequest(http.MethodPost, "https://fushinban.local/api/v1/users", strings.NewReader(createBody))
	csrfMissing.AddCookie(sessCookie)
	csrfMissingRec := httptest.NewRecorder()
	h.ServeHTTP(csrfMissingRec, csrfMissing)
	if csrfMissingRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on cookie POST without Origin/Sec-Fetch-Site, got %d", csrfMissingRec.Code)
	}

	// Same-origin cookie POST succeeds.
	csrfOK := httptest.NewRequest(http.MethodPost, "https://fushinban.local/api/v1/users", strings.NewReader(createBody))
	csrfOK.AddCookie(sessCookie)
	csrfOK.Header.Set("Origin", "https://fushinban.local")
	csrfOK.Header.Set("Sec-Fetch-Site", "same-origin")
	csrfOKRec := httptest.NewRecorder()
	h.ServeHTTP(csrfOKRec, csrfOK)
	if csrfOKRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 on same-origin cookie POST, got %d %s", csrfOKRec.Code, csrfOKRec.Body.String())
	}
	var createdUser store.User
	_ = json.Unmarshal(csrfOKRec.Body.Bytes(), &createdUser)

	// 5. PATCH /api/v1/users/{id} partial update works.
	patchRec := doAPIReq(h, http.MethodPatch, fmt.Sprintf("/api/v1/users/%d", createdUser.ID), loginResp.Token, map[string]string{
		"display_name": "Patched Display",
	})
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/users/{id} failed: %d %s", patchRec.Code, patchRec.Body.String())
	}
	var patched store.User
	_ = json.Unmarshal(patchRec.Body.Bytes(), &patched)
	if patched.DisplayName != "Patched Display" || patched.Role != "viewer" {
		t.Fatalf("unexpected PATCH user result: %+v", patched)
	}

	// 6. POST /api/v1/auth/logout clears fushinban_session cookie (MaxAge=-1).
	logoutReq := httptest.NewRequest(http.MethodPost, "https://fushinban.local/api/v1/auth/logout", nil)
	logoutReq.AddCookie(sessCookie)
	logoutReq.Header.Set("Origin", "https://fushinban.local")
	logoutRec := httptest.NewRecorder()
	h.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("logout failed: %d", logoutRec.Code)
	}
	cleared := false
	for _, c := range logoutRec.Result().Cookies() {
		if c.Name == SessionCookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatalf("expected logout to clear %s cookie, got %+v", SessionCookieName, logoutRec.Result().Cookies())
	}
}

type failingUserStore struct {
	store.Store
	createErr error
}

func (f *failingUserStore) CreateUser(ctx context.Context, u store.User) (*store.User, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	return f.Store.CreateUser(ctx, u)
}

func TestSecurity_CreateUser409ConflictVs500DBError(t *testing.T) {
	base := memory.New()
	st := &failingUserStore{Store: base}
	srv := NewServer(Options{Store: st, JWTSecret: strings.Repeat("k", 32), OIDC: &OIDCConfig{}})
	if err := srv.Auth().SeedDefaultAdmin(context.Background(), base, "admin", "adminpass"); err != nil {
		t.Fatal(err)
	}
	tok := loginForToken(t, srv.Handler(), "admin", "adminpass")

	// store.ErrConflict (wrapping PG SQLSTATE 23505 in postgres store) -> 409 Conflict.
	st.createErr = fmt.Errorf("create user: %w", store.ErrConflict)
	rec := doAPIReq(srv.Handler(), http.MethodPost, "/api/v1/users", tok, map[string]string{
		"username": "dup", "password": "password123", "role": "viewer",
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for store.ErrConflict, got %d %s", rec.Code, rec.Body.String())
	}

	// Generic DB outage -> 500 Internal Server Error (sanitized detail!).
	st.createErr = errors.New("FATAL: connection to postgres://secret:pass@db:5432 refused")
	rec = doAPIReq(srv.Handler(), http.MethodPost, "/api/v1/users", tok, map[string]string{
		"username": "other", "password": "password123", "role": "viewer",
	})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on DB outage, got %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret:pass") {
		t.Fatalf("500 response leaked raw DB error: %s", rec.Body.String())
	}
}

func TestSecurity_PerUsernameLoginBackoff(t *testing.T) {
	st := memory.New()
	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      strings.Repeat("b", 32),
		LoginRateLimit: NewRateLimiter(1000, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	if err := srv.Auth().SeedDefaultAdmin(context.Background(), st, "admin", "correctpass"); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 5 consecutive failures for (admin, 198.51.100.1) trigger backoff for that (user, IP) pair only.
	for i := range 5 {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"wrong"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "198.51.100.1:1234"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i+1, rec.Code)
		}
	}

	req6 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"correctpass"}`))
	req6.Header.Set("Content-Type", "application/json")
	req6.RemoteAddr = "198.51.100.1:5678"
	rec6 := httptest.NewRecorder()
	h.ServeHTTP(rec6, req6)
	if rec6.Code != http.StatusTooManyRequests || rec6.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 (user,IP) backoff with Retry-After, got %d hdr=%q body=%s", rec6.Code, rec6.Header().Get("Retry-After"), rec6.Body.String())
	}

	// Legitimate admin login from a DIFFERENT IP must NOT be locked out (no global admin lockout DoS).
	reqOtherIP := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"correctpass"}`))
	reqOtherIP.Header.Set("Content-Type", "application/json")
	reqOtherIP.RemoteAddr = "198.51.100.99:1234"
	recOtherIP := httptest.NewRecorder()
	h.ServeHTTP(recOtherIP, reqOtherIP)
	if recOtherIP.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin from different IP, got %d %s", recOtherIP.Code, recOtherIP.Body.String())
	}
}

// --- OIDC Hardening Tests ---

type mockOIDCHAStateStore struct {
	mu     sync.Mutex
	states map[string]OIDCAuthStateData
}

func (m *mockOIDCHAStateStore) SaveOIDCState(_ context.Context, state string, data OIDCAuthStateData) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.states == nil {
		m.states = make(map[string]OIDCAuthStateData)
	}
	m.states[state] = data
	return nil
}

func (m *mockOIDCHAStateStore) ConsumeOIDCState(_ context.Context, state string) (OIDCAuthStateData, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.states[state]
	delete(m.states, state)
	return v, ok, nil
}

func TestSecurity_OIDCHardening(t *testing.T) {
	idp := newMockOIDCIdP(t, "oidc-secret")
	st := memory.New()
	auth := NewAuthManager(strings.Repeat("z", 32), time.Hour)

	// 1. Default OIDCConfig rejects http:// issuer and blocks loopback/IMDS via netguard.
	strictProvider := NewOIDCProvider(OIDCConfig{
		IssuerURL:   idp.server.URL, // http://127.0.0.1:...
		ClientID:    "fushinban-web",
		RedirectURL: "https://fushinban.local/api/v1/auth/oidc/callback",
	}, st, auth, nil)
	recHTTP := httptest.NewRecorder()
	strictProvider.HandleLogin(recHTTP, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/login", nil))
	if recHTTP.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 rejecting http:// issuer by default, got %d", recHTTP.Code)
	}
	// Even with AllowInsecureHTTP, default netguard HTTPClient blocks 127.0.0.1 loopback SSRF!
	netguardProvider := NewOIDCProvider(OIDCConfig{
		IssuerURL:         idp.server.URL,
		ClientID:          "fushinban-web",
		RedirectURL:       "https://fushinban.local/api/v1/auth/oidc/callback",
		AllowInsecureHTTP: true,
	}, st, auth, nil)
	recSSRF := httptest.NewRecorder()
	netguardProvider.HandleLogin(recSSRF, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/login", nil))
	if recSSRF.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 blocking loopback SSRF via netguard, got %d", recSSRF.Code)
	}

	haStates := &mockOIDCHAStateStore{}
	provider := NewOIDCProvider(OIDCConfig{
		IssuerURL:         idp.server.URL,
		ClientID:          "fushinban-web",
		ClientSecret:      "oidc-secret",
		RedirectURL:       "https://fushinban.local/api/v1/auth/oidc/callback",
		AllowInsecureHTTP: true,
		HTTPClient:        idp.server.Client(),
		StateStore:        haStates,
	}, st, auth, nil)

	// 2. Login CSRF: missing or mismatched fushinban_oidc_state cookie rejected with 400.
	t.Run("login_csrf_blocked", func(t *testing.T) {
		state, _, _, _ := startLoginAndExtractAuthParams(t, provider)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=c&state="+url.QueryEscape(state), nil)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 without state binding cookie, got %d", rec.Code)
		}

		state2, _, _, _ := startLoginAndExtractAuthParams(t, provider)
		rec2 := httptest.NewRecorder()
		req2 := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=c&state="+url.QueryEscape(state2), nil)
		req2.AddCookie(&http.Cookie{Name: OIDCStateCookieName, Value: "attacker-cookie"})
		provider.HandleCallback(rec2, req2)
		if rec2.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 with mismatched state binding cookie, got %d", rec2.Code)
		}
	})

	// 3. Nonce bypass closed: omitting nonce in ID token MUST be rejected!
	t.Run("missing_nonce_rejected", func(t *testing.T) {
		state, challenge, _, stateCookie := startLoginAndExtractAuthParams(t, provider)
		idp.registerCode("code-no-nonce", challenge)
		idp.mu.Lock()
		idp.signAlg = "RS256"
		idp.tamperSig = false
		idp.nextClaims = map[string]any{
			"iss": idp.server.URL,
			"sub": "u-nononce",
			"aud": "fushinban-web",
			"exp": time.Now().UTC().Add(5 * time.Minute).Unix(),
			// intentionally omitting "nonce"
		}
		idp.mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-no-nonce&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 rejecting missing nonce, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	// 4. HS256 rejected by default unless AllowHS256=true.
	t.Run("hs256_rejected_by_default", func(t *testing.T) {
		state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)
		idp.registerCode("code-hs256-deny", challenge)
		idp.mu.Lock()
		idp.signAlg = "HS256"
		idp.tamperSig = false
		idp.nextClaims = map[string]any{
			"iss":   idp.server.URL,
			"sub":   "u-hs256",
			"aud":   "fushinban-web",
			"exp":   time.Now().UTC().Add(5 * time.Minute).Unix(),
			"nonce": nonce,
		}
		idp.mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-hs256-deny&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 rejecting HS256 by default, got %d", rec.Code)
		}
	})

	// 5. Multi-audience without matching azp rejected.
	t.Run("multi_aud_requires_azp", func(t *testing.T) {
		state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)
		idp.registerCode("code-no-azp", challenge)
		idp.mu.Lock()
		idp.signAlg = "RS256"
		idp.tamperSig = false
		idp.nextClaims = map[string]any{
			"iss":   idp.server.URL,
			"sub":   "u-multiaud",
			"aud":   []string{"fushinban-web", "other-client"},
			"exp":   time.Now().UTC().Add(5 * time.Minute).Unix(),
			"nonce": nonce,
		}
		idp.mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-no-azp&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 when multi-aud missing azp, got %d", rec.Code)
		}
	})

	// 6. Account takeover blocked: refuses to link/overwrite existing local password account.
	t.Run("account_takeover_blocked", func(t *testing.T) {
		hash, _ := bcrypt.GenerateFromPassword([]byte("local-admin-pass"), bcrypt.MinCost)
		_, _ = st.CreateUser(context.Background(), store.User{
			Username: "localadmin", PasswordHash: string(hash), Role: "admin", DisplayName: "Local Admin",
		})

		state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)
		idp.registerCode("code-takeover", challenge)
		idp.mu.Lock()
		idp.signAlg = "RS256"
		idp.tamperSig = false
		idp.nextClaims = map[string]any{
			"iss":                idp.server.URL,
			"sub":                "attacker-sub",
			"aud":                "fushinban-web",
			"exp":                time.Now().UTC().Add(5 * time.Minute).Unix(),
			"nonce":              nonce,
			"preferred_username": "localadmin",
		}
		idp.mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-takeover&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409 blocking OIDC takeover of local password account, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	// 7. POST callback body size limit returns 413.
	t.Run("post_callback_body_capped", func(t *testing.T) {
		bigForm := "state=" + strings.Repeat("a", 80*1024) + "&code=x"
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/oidc/callback", strings.NewReader(bigForm))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413 on oversized POST callback body, got %d", rec.Code)
		}
	})
}

// --- CORS, Security Headers, Metrics Protection, Request-ID ---

func TestSecurity_CORSHeadersRequestIDAndMetricsProtection(t *testing.T) {
	st := memory.New()

	// Empty CORSOrigins MUST deny cross-origin (no ACAO header, 403 on OPTIONS preflight).
	denySrv := NewServer(Options{
		Store:        st,
		JWTSecret:    strings.Repeat("c", 32),
		MetricsToken: "scrape-secret-123",
		OIDC:         &OIDCConfig{},
	})
	hDeny := denySrv.Handler()

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Origin", "https://evil.example")
	req.TLS = &tls.ConnectionState{}
	rec := httptest.NewRecorder()
	hDeny.ServeHTTP(rec, req)
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("expected no ACAO when CORSOrigins empty, got %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
	if rec.Header().Get("X-Request-ID") == "" ||
		rec.Header().Get("Content-Security-Policy") == "" ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		rec.Header().Get("X-Frame-Options") != "DENY" ||
		rec.Header().Get("Referrer-Policy") != "no-referrer" ||
		rec.Header().Get("Strict-Transport-Security") == "" {
		t.Fatalf("missing required security headers: %+v", rec.Header())
	}

	optReq := httptest.NewRequest(http.MethodOptions, "/api/v1/overview", nil)
	optReq.Header.Set("Origin", "https://evil.example")
	optRec := httptest.NewRecorder()
	hDeny.ServeHTTP(optRec, optReq)
	if optRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on disallowed CORS preflight, got %d", optRec.Code)
	}

	// Metrics protected by MetricsToken.
	mUnauth := httptest.NewRecorder()
	hDeny.ServeHTTP(mUnauth, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if mUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on protected /metrics without token, got %d", mUnauth.Code)
	}
	mAuthReq := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	mAuthReq.Header.Set("Authorization", "Bearer scrape-secret-123")
	mAuthRec := httptest.NewRecorder()
	hDeny.ServeHTTP(mAuthRec, mAuthReq)
	if mAuthRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on protected /metrics with valid token, got %d", mAuthRec.Code)
	}

	// Explicit CORS origin reflects with Vary: Origin + Allow-Credentials: true.
	allowSrv := NewServer(Options{
		Store:       st,
		JWTSecret:   strings.Repeat("c", 32),
		CORSOrigins: []string{"https://console.fushinban.local"},
		OIDC:        &OIDCConfig{},
	})
	okReq := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	okReq.Header.Set("Origin", "https://console.fushinban.local")
	okRec := httptest.NewRecorder()
	allowSrv.Handler().ServeHTTP(okRec, okReq)
	if okRec.Header().Get("Access-Control-Allow-Origin") != "https://console.fushinban.local" ||
		okRec.Header().Get("Access-Control-Allow-Credentials") != "true" ||
		!strings.Contains(okRec.Header().Get("Vary"), "Origin") {
		t.Fatalf("unexpected allowlisted CORS headers: %+v", okRec.Header())
	}

	// Wildcard CORS NEVER emits Access-Control-Allow-Credentials: true.
	wildSrv := NewServer(Options{
		Store:       st,
		JWTSecret:   strings.Repeat("c", 32),
		CORSOrigins: []string{"*"},
		OIDC:        &OIDCConfig{},
	})
	wReq := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	wReq.Header.Set("Origin", "https://anything.example")
	wRec := httptest.NewRecorder()
	wildSrv.Handler().ServeHTTP(wRec, wReq)
	if wRec.Header().Get("Access-Control-Allow-Origin") != "*" || wRec.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("wildcard CORS must not emit credentials: %+v", wRec.Header())
	}
}

// --- Command Safety, Secret Redaction, Optimistic Concurrency, Structured 422 ---

type stubBroker struct {
	mu        sync.Mutex
	sentCmds  []domain.ExternalCommand
	cfgObjs   map[string]any
	edges     []graph.Edge
	reloadErr error
	readyErr  error
	subCh     chan broker.StreamEvent
}

func (b *stubBroker) SendCommand(_ context.Context, cmd domain.ExternalCommand) error {
	b.mu.Lock()
	b.sentCmds = append(b.sentCmds, cmd)
	b.mu.Unlock()
	return nil
}
func (b *stubBroker) SubmitPassive(_ context.Context, _ rpc.PassiveCheckRequest) error { return nil }
func (b *stubBroker) GetTopology(_ context.Context) (rpc.TopologySnapshot, error) {
	return rpc.TopologySnapshot{ConfigHash: "h1"}, nil
}
func (b *stubBroker) GetEdges(_ context.Context) ([]graph.Edge, error) { return b.edges, nil }
func (b *stubBroker) ConfigObjectsJSON(_ context.Context) ([]byte, error) {
	return json.Marshal(b.cfgObjs)
}
func (b *stubBroker) TriggerReload(_ context.Context) (rpc.ReloadResponse, error) {
	if b.reloadErr != nil {
		return rpc.ReloadResponse{OK: false, Message: b.reloadErr.Error()}, b.reloadErr
	}
	return rpc.ReloadResponse{OK: true, ConfigHash: "h2"}, nil
}
func (b *stubBroker) Subscribe() (<-chan broker.StreamEvent, func()) {
	ch := make(chan broker.StreamEvent, 16)
	b.mu.Lock()
	b.subCh = ch
	b.mu.Unlock()
	return ch, func() { close(ch) }
}
func (b *stubBroker) Ready(_ context.Context) error { return b.readyErr }

func TestSecurity_CommandSafetyRedactionConcurrencyAndReadyz(t *testing.T) {
	st := memory.New()
	cf := newMockConfigFileBroker(map[string]string{
		"hosts.cfg": "define host { host_name web-01\n address 10.0.0.1\n }",
	})
	brk := &stubBroker{
		cfgObjs: map[string]any{
			"user_macros": map[string]string{
				"$USER1$": "/usr/lib/nagios/plugins",
				"$USER2$": "super-secret-db-pass",
			},
			"commands": []any{
				map[string]any{
					"command_name": "check_db",
					"command_line": "check_pg -H $HOSTADDRESS$ -P TopSecret123 --token=abc999 postgres://admin:pw123@db/app",
				},
			},
		},
		reloadErr: errors.New("syntax error in hosts.cfg"),
		readyErr:  errors.New("broker disconnected from arbiter"),
	}
	srv := NewServer(Options{
		Broker:         brk,
		ConfigFiles:    cf,
		Readiness:      brk,
		Store:          st,
		JWTSecret:      strings.Repeat("m", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	adminTok, opTok, viewerTok := seedTestUsers(t, srv, st)
	h := srv.Handler()

	// 1. /readyz checks broker readiness and sanitizes error details.
	rdyRec := doAPIReq(h, http.MethodGet, "/readyz", "", nil)
	if rdyRec.Code != http.StatusServiceUnavailable || strings.Contains(rdyRec.Body.String(), "disconnected from arbiter") {
		t.Fatalf("expected sanitized 503 from /readyz when broker not ready, got %d %s", rdyRec.Code, rdyRec.Body.String())
	}
	brk.readyErr = nil
	rdyRec2 := doAPIReq(h, http.MethodGet, "/readyz", "", nil)
	if rdyRec2.Code != http.StatusOK {
		t.Fatalf("expected 200 from /readyz when ready, got %d", rdyRec2.Code)
	}

	// 2. Raw external command forces cmd.Author = authenticated actor (blocks spoofing "admin").
	rawRec := doAPIReq(h, http.MethodPost, "/api/v1/commands/raw", opTok, map[string]string{
		"command": "[1700000000] ACKNOWLEDGE_HOST_PROBLEM;web-01;1;1;0;spoofed_admin;hijack attempt",
	})
	if rawRec.Code != http.StatusOK {
		t.Fatalf("raw command failed: %d %s", rawRec.Code, rawRec.Body.String())
	}
	brk.mu.Lock()
	lastCmd := brk.sentCmds[len(brk.sentCmds)-1]
	brk.mu.Unlock()
	if lastCmd.Author != "op1" {
		t.Fatalf("expected Author forced to authenticated actor 'op1', got %q", lastCmd.Author)
	}

	// 3. Schedule downtime rejects end_time <= start_time.
	now := time.Now().UTC()
	dtRec := doAPIReq(h, http.MethodPost, "/api/v1/commands/downtime", opTok, map[string]any{
		"host_name":  "web-01",
		"start_time": now.Add(2 * time.Hour),
		"end_time":   now.Add(1 * time.Hour),
	})
	if dtRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when downtime end_time <= start_time, got %d", dtRec.Code)
	}

	// 4. GET /api/v1/config redacts secrets for non-admin without mutating admin view.
	vCfg := doAPIReq(h, http.MethodGet, "/api/v1/config", viewerTok, nil)
	if vCfg.Code != http.StatusOK {
		t.Fatalf("viewer GET /config failed: %d", vCfg.Code)
	}
	vBody := vCfg.Body.String()
	for _, secret := range []string{"super-secret-db-pass", "TopSecret123", "abc999", "pw123"} {
		if strings.Contains(vBody, secret) {
			t.Fatalf("viewer GET /config leaked secret %q in body: %s", secret, vBody)
		}
	}
	aCfg := doAPIReq(h, http.MethodGet, "/api/v1/config", adminTok, nil)
	if !strings.Contains(aCfg.Body.String(), "TopSecret123") {
		t.Fatalf("admin GET /config should retain unredacted commands (must not mutate cache): %s", aCfg.Body.String())
	}
	if strings.Contains(aCfg.Body.String(), "super-secret-db-pass") || strings.Contains(aCfg.Body.String(), `"user_macros"`) {
		t.Fatalf("admin GET /config must NEVER expose raw user_macros: %s", aCfg.Body.String())
	}

	// 5. Optimistic concurrency on PUT /api/v1/config/file (expected_sha256 -> 409, If-Match -> 412).
	getRec := doAPIReq(h, http.MethodGet, "/api/v1/config/file?path=hosts.cfg", adminTok, nil)
	etag := getRec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag header on GET /api/v1/config/file")
	}

	conflictRec := doAPIReq(h, http.MethodPut, "/api/v1/config/file", adminTok, map[string]string{
		"path":            "hosts.cfg",
		"content":         "define host { host_name web-01 }",
		"expected_sha256": "deadbeef",
	})
	if conflictRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on expected_sha256 mismatch, got %d %s", conflictRec.Code, conflictRec.Body.String())
	}

	ifMatchReq := httptest.NewRequest(http.MethodPut, "/api/v1/config/file", strings.NewReader(`{"path":"hosts.cfg","content":"define host { host_name web-01 }"}`))
	ifMatchReq.Header.Set("Authorization", "Bearer "+adminTok)
	ifMatchReq.Header.Set("If-Match", `"deadbeef"`)
	ifMatchRec := httptest.NewRecorder()
	h.ServeHTTP(ifMatchRec, ifMatchReq)
	if ifMatchRec.Code != http.StatusPreconditionFailed {
		t.Fatalf("expected 412 on If-Match mismatch, got %d %s", ifMatchRec.Code, ifMatchRec.Body.String())
	}

	// Matching If-Match succeeds.
	ifMatchOK := httptest.NewRequest(http.MethodPut, "/api/v1/config/file", strings.NewReader(`{"path":"hosts.cfg","content":"define host { host_name web-01\n address 10.0.0.2\n }"}`))
	ifMatchOK.Header.Set("Authorization", "Bearer "+adminTok)
	ifMatchOK.Header.Set("If-Match", etag)
	ifMatchOKRec := httptest.NewRecorder()
	h.ServeHTTP(ifMatchOKRec, ifMatchOK)
	if ifMatchOKRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on matching If-Match, got %d %s", ifMatchOKRec.Code, ifMatchOKRec.Body.String())
	}

	// 6. Structured RFC 7807 422 Problem Details on save validation failure and reload failure.
	badSave := doAPIReq(h, http.MethodPut, "/api/v1/config/file", adminTok, map[string]string{
		"path":    "hosts.cfg",
		"content": "INVALID_CONFIG broken",
	})
	if badSave.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on invalid save, got %d", badSave.Code)
	}
	var prob ProblemDetails
	if err := json.Unmarshal(badSave.Body.Bytes(), &prob); err != nil {
		t.Fatalf("decode 422 ProblemDetails: %v", err)
	}
	if len(prob.Errors) == 0 || prob.Code != "validation_failed" || prob.RequestID == "" {
		t.Fatalf("expected structured 422 ProblemDetails with errors & request_id, got %+v", prob)
	}

	badReload := doAPIReq(h, http.MethodPost, "/api/v1/config/reload", adminTok, nil)
	if badReload.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on failed reload, got %d", badReload.Code)
	}
	var reloadProb ProblemDetails
	_ = json.Unmarshal(badReload.Body.Bytes(), &reloadProb)
	if len(reloadProb.Errors) == 0 || reloadProb.Code != "validation_failed" {
		t.Fatalf("expected structured 422 ProblemDetails on reload failure, got %+v", reloadProb)
	}
}

// --- DB Sub-Query Error Propagation, Audit Error Logging, Pagination & Impact Graph ---

type flakyDetailStore struct {
	store.Store
	failComments bool
	failAudit    bool
}

func (f *flakyDetailStore) ListComments(ctx context.Context, host, svc string) ([]domain.Comment, error) {
	if f.failComments {
		return nil, errors.New("pq: secret internal schema crash")
	}
	return f.Store.ListComments(ctx, host, svc)
}

func (f *flakyDetailStore) AppendAudit(ctx context.Context, actor, action, target string, details json.RawMessage) error {
	if f.failAudit {
		return errors.New("audit table read-only")
	}
	return f.Store.AppendAudit(ctx, actor, action, target, details)
}

func TestSecurity_DetailSubqueryErrorsAuditLogPaginationAndImpactSubgraph(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	now := time.Now().UTC()
	for i := 1; i <= 5; i++ {
		_ = base.UpsertHostStatus(ctx, domain.HostStatus{
			Name: fmt.Sprintf("host-%02d", i), State: domain.HostDown, IsProblem: i <= 3, UpdatedAt: now,
		})
	}
	_ = base.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "host-01", Description: "HTTP", State: domain.ServiceCritical, IsProblem: true, UpdatedAt: now,
	})

	flaky := &flakyDetailStore{Store: base, failComments: true, failAudit: true}
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	brk := &stubBroker{
		edges: []graph.Edge{
			{From: graph.HostNode("host-01"), To: graph.HostNode("host-02"), Kind: domain.EdgeKind("parent")},
			{From: graph.HostNode("host-02"), To: graph.HostNode("host-03"), Kind: domain.EdgeKind("parent")},
			{From: graph.HostNode("host-03"), To: graph.HostNode("host-04"), Kind: domain.EdgeKind("parent")},
		},
	}

	srv := NewServer(Options{
		Broker:         brk,
		Store:          flaky,
		JWTSecret:      strings.Repeat("p", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		Logger:         logger,
		OIDC:           &OIDCConfig{},
	})
	adminTok, _, viewerTok := seedTestUsers(t, srv, base)
	h := srv.Handler()

	// 1. handleGetHost and handleGetService fail with sanitized 500 when ANY sub-query fails!
	hRec := doAPIReq(h, http.MethodGet, "/api/v1/hosts/host-01", viewerTok, nil)
	if hRec.Code != http.StatusInternalServerError || strings.Contains(hRec.Body.String(), "secret internal schema crash") {
		t.Fatalf("expected sanitized 500 on host detail subquery error, got %d %s", hRec.Code, hRec.Body.String())
	}
	sRec := doAPIReq(h, http.MethodGet, "/api/v1/services/host-01/HTTP", viewerTok, nil)
	if sRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on service detail subquery error, got %d", sRec.Code)
	}

	// 2. AppendAudit failures are logged via slog.Warn (not silently dropped).
	_ = doAPIReq(h, http.MethodPost, "/api/v1/commands/force-check", adminTok, map[string]string{"host_name": "host-01"})
	if !strings.Contains(logBuf.String(), "audit log append failed") {
		t.Fatalf("expected slog.Warn on audit error, got logs: %s", logBuf.String())
	}

	// 3. Pagination with ?limit=, ?cursor=, X-Total-Count, X-Next-Cursor, and ?envelope=true.
	p1 := doAPIReq(h, http.MethodGet, "/api/v1/hosts?limit=2", viewerTok, nil)
	if p1.Code != http.StatusOK || p1.Header().Get("X-Total-Count") != "5" {
		t.Fatalf("unexpected page 1: code=%d total=%q", p1.Code, p1.Header().Get("X-Total-Count"))
	}
	nextCur := p1.Header().Get("X-Next-Cursor")
	if nextCur == "" {
		t.Fatal("expected X-Next-Cursor on page 1")
	}
	p2 := doAPIReq(h, http.MethodGet, "/api/v1/hosts?limit=2&envelope=true&cursor="+url.QueryEscape(nextCur), viewerTok, nil)
	if p2.Code != http.StatusOK {
		t.Fatalf("page 2 envelope failed: %d %s", p2.Code, p2.Body.String())
	}
	var env struct {
		Items      []domain.HostStatus `json:"items"`
		Total      int                 `json:"total"`
		NextCursor string              `json:"next_cursor"`
	}
	if err := json.Unmarshal(p2.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	// Page 2 with keyset cursor skips COUNT(*) (SkipCount: true -> X-Total-Count omitted, envelope total=0).
	if p2.Header().Get("X-Total-Count") != "" {
		t.Fatalf("expected X-Total-Count omitted on keyset page 2, got %q", p2.Header().Get("X-Total-Count"))
	}
	if env.Total != 0 || len(env.Items) != 2 || env.NextCursor == "" {
		t.Fatalf("unexpected page 2 envelope (expected total=0 with SkipCount): %+v", env)
	}

	// 4. Impact graph subgraph filtering (?root=host-01&radius=1 -> only host-01 and host-02).
	igRec := doAPIReq(h, http.MethodGet, "/api/v1/impact-graph?root=host-01&radius=1", viewerTok, nil)
	if igRec.Code != http.StatusOK {
		t.Fatalf("impact graph subgraph failed: %d %s", igRec.Code, igRec.Body.String())
	}
	var igResp struct {
		Nodes []map[string]any `json:"nodes"`
		Edges []map[string]any `json:"edges"`
	}
	_ = json.Unmarshal(igRec.Body.Bytes(), &igResp)
	if len(igResp.Nodes) != 2 || len(igResp.Edges) != 1 {
		t.Fatalf("expected 2 nodes & 1 edge within radius 1 of host-01, got nodes=%d edges=%d", len(igResp.Nodes), len(igResp.Edges))
	}
}

// --- SSE Tickets, Replay Ring Buffer, Resync, Perfdata Filter, Caps, Expiry ---

func TestSecurity_SSETicketsReplayResyncPerfdataCapsAndExpiry(t *testing.T) {
	st := memory.New()
	brk := &stubBroker{}
	srv := NewServer(Options{
		Broker:        brk,
		Store:         st,
		JWTSecret:     strings.Repeat("e", 32),
		MaxSSEPerUser: 2,
		MaxSSEGlobal:  4,
		OIDC:          &OIDCConfig{},
	})
	if err := srv.Auth().SeedDefaultAdmin(context.Background(), st, "admin", "adminpass"); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	tok := loginForToken(t, h, "admin", "adminpass")

	// 1. Issue single-use SSE ticket.
	tRec := doAPIReq(h, http.MethodPost, "/api/v1/stream/ticket", tok, nil)
	if tRec.Code != http.StatusOK {
		t.Fatalf("issue SSE ticket failed: %d %s", tRec.Code, tRec.Body.String())
	}
	var tResp struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(tRec.Body.Bytes(), &tResp)
	if tResp.Ticket == "" {
		t.Fatal("expected non-empty stream ticket")
	}

	// Pre-record 3 events (1 perfdata, 2 status updates) into hub ring buffer.
	id1 := srv.sseHub.Record(broker.StreamEvent{Type: "host_status", Source: "s1", Data: json.RawMessage(`{"h":"a"}`)})
	_ = srv.sseHub.Record(broker.StreamEvent{Type: "perfdata", Source: "s1", Data: json.RawMessage(`{"m":"cpu"}`)})
	id3 := srv.sseHub.Record(broker.StreamEvent{Type: "service_status", Source: "s1", Data: json.RawMessage(`{"s":"http"}`)})

	// 2. Connect with ticket + Last-Event-ID=<instanceID>:<id1> (default skips perfdata -> replays only id3!).
	ts := httptest.NewServer(h)
	defer ts.Close()

	reqCtx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL+"/api/v1/stream?ticket="+url.QueryEscape(tResp.Ticket), nil)
	req.Header.Set("Last-Event-ID", srv.sseHub.formatEventID(id1))
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("SSE connect with ticket failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on SSE stream with ticket, got %d", resp.StatusCode)
	}

	br := bufio.NewReader(resp.Body)
	var collected strings.Builder
	readUntil := func(substr string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			line, readErr := br.ReadString('\n')
			collected.WriteString(line)
			if strings.Contains(collected.String(), substr) {
				return
			}
			if readErr != nil {
				break
			}
		}
		t.Fatalf("timed out waiting for %q in SSE stream; got:\n%s", substr, collected.String())
	}
	readUntil("id: " + srv.sseHub.formatEventID(id3))
	cancel()
	_ = resp.Body.Close()

	streamOut := collected.String()
	if !strings.Contains(streamOut, "retry: 3000") || !strings.Contains(streamOut, "event: connected") {
		t.Fatalf("expected retry: 3000 and connected event, got:\n%s", streamOut)
	}
	if strings.Contains(streamOut, `"perfdata"`) {
		t.Fatalf("expected perfdata filtered out by default, got:\n%s", streamOut)
	}

	// 3. Replaying the same single-use ticket MUST fail with 401!
	replayResp, err := http.Get(ts.URL + "/api/v1/stream?ticket=" + url.QueryEscape(tResp.Ticket))
	if err != nil {
		t.Fatal(err)
	}
	_ = replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on replayed single-use SSE ticket, got %d", replayResp.StatusCode)
	}

	// 4. Overflow ring buffer (>4096 events) -> Last-Event-ID=<instanceID>:1 triggers event: resync.
	for range sseRingCapacity + 10 {
		srv.sseHub.Record(broker.StreamEvent{Type: "host_status", Source: "s1", Data: json.RawMessage(`{}`)})
	}
	resyncCtx, resyncCancel := context.WithCancel(context.Background())
	resyncReq, _ := http.NewRequestWithContext(resyncCtx, http.MethodGet, ts.URL+"/api/v1/stream", nil)
	resyncReq.Header.Set("Authorization", "Bearer "+tok)
	resyncReq.Header.Set("Last-Event-ID", srv.sseHub.formatEventID(1))
	resyncResp, err := ts.Client().Do(resyncReq)
	if err != nil {
		t.Fatal(err)
	}
	resyncReader := bufio.NewReader(resyncResp.Body)
	var resyncBuf strings.Builder
	for range 8 {
		line, rErr := resyncReader.ReadString('\n')
		resyncBuf.WriteString(line)
		if strings.Contains(resyncBuf.String(), "buffer_overflow") || rErr != nil {
			break
		}
	}
	resyncCancel()
	_ = resyncResp.Body.Close()
	if !strings.Contains(resyncBuf.String(), "event: resync") || !strings.Contains(resyncBuf.String(), "buffer_overflow") {
		t.Fatalf("expected event: resync buffer_overflow, got:\n%s", resyncBuf.String())
	}

	// Wait for the server handler to observe client disconnect and release its SSE slot.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		srv.sseHub.mu.Lock()
		active := srv.sseHub.byUser["admin"]
		srv.sseHub.mu.Unlock()
		if active == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 5. Per-user SSE connection cap (MaxSSEPerUser=2 -> 3rd returns 429).
	c1, u1, err1 := srv.sseHub.Subscribe("admin", false)
	c2, u2, err2 := srv.sseHub.Subscribe("admin", false)
	if c1 == nil || c2 == nil || err1 != "" || err2 != "" {
		t.Fatalf("first two subscriptions should succeed: err1=%q err2=%q", err1, err2)
	}
	defer u1()
	defer u2()
	capReq := httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil)
	capReq.Header.Set("Authorization", "Bearer "+tok)
	capRec := httptest.NewRecorder()
	h.ServeHTTP(capRec, capReq)
	if capRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when per-user SSE cap exceeded, got %d %s", capRec.Code, capRec.Body.String())
	}
	u1()
	u2()

	// 6. Stream terminates cleanly with event: session_expired when JWT exp elapses.
	// Use 2s so Unix() second-boundary truncation always leaves >1s for the
	// initial HTTP handshake before the SSE stream emits session_expired.
	shortAuth := NewAuthManager(string(srv.auth.secret), 2*time.Second)
	shortVer, err := st.GetUserTokenVersion(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	shortTok, _, err := shortAuth.IssueTokenWithVersion(&store.User{ID: 1, Username: "shortuser", Role: "viewer"}, shortVer)
	if err != nil {
		t.Fatal(err)
	}
	expCtx, expCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer expCancel()
	expReq, _ := http.NewRequestWithContext(expCtx, http.MethodGet, ts.URL+"/api/v1/stream", nil)
	expReq.Header.Set("Authorization", "Bearer "+shortTok)
	expResp, err := ts.Client().Do(expReq)
	if err != nil {
		t.Fatal(err)
	}
	expBody, _ := io.ReadAll(expResp.Body)
	_ = expResp.Body.Close()
	if !strings.Contains(string(expBody), "event: session_expired") {
		t.Fatalf("expected SSE stream to terminate with event: session_expired, got:\n%s", string(expBody))
	}
}

func TestSecurity_DiscoveryScanConcurrencyCap(t *testing.T) {
	st := memory.New()
	srv := NewServer(Options{
		Store:              st,
		JWTSecret:          strings.Repeat("d", 32),
		MaxConcurrentScans: 1,
		LoginRateLimit:     NewRateLimiter(100, time.Minute),
		OIDC:               &OIDCConfig{},
	})
	if err := srv.Auth().SeedDefaultAdmin(context.Background(), st, "admin", "adminpass"); err != nil {
		t.Fatal(err)
	}
	tok := loginForToken(t, srv.Handler(), "admin", "adminpass")

	// Occupy the single discovery semaphore slot and verify concurrent request gets 429.
	srv.discoverySem <- struct{}{}
	defer func() { <-srv.discoverySem }()

	rec := doAPIReq(srv.Handler(), http.MethodPost, "/api/v1/discovery/scan", tok, map[string]any{
		"targets": "127.0.0.1",
		"ports":   []int{80},
	})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when discovery scan concurrency cap busy, got %d %s", rec.Code, rec.Body.String())
	}
}

// Verify TrustedProxies option integrates end-to-end with Server rate limiters.
func TestSecurity_ServerTrustedProxiesOption(t *testing.T) {
	st := memory.New()
	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      strings.Repeat("t", 32),
		LoginRateLimit: NewRateLimiter(1, time.Minute),
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
		OIDC:           &OIDCConfig{},
	})
	h := srv.Handler()

	// Request 1 from trusted proxy for client 203.0.113.10 -> passes rate limiter (401 bad creds).
	r1 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"x","password":"y"}`))
	r1.Header.Set("Content-Type", "application/json")
	r1.RemoteAddr = "10.0.0.5:1234"
	r1.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.10, 10.0.0.9")
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, r1)
	if rec1.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on first login attempt, got %d", rec1.Code)
	}

	// Request 2 from same client 203.0.113.10 with different spoofed leftmost XFF -> 429!
	r2 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"x","password":"y"}`))
	r2.Header.Set("Content-Type", "application/json")
	r2.RemoteAddr = "10.0.0.6:5678"
	r2.Header.Set("X-Forwarded-For", "198.51.100.2, 203.0.113.10")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, r2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for repeated client behind trusted proxy, got %d", rec2.Code)
	}
}
