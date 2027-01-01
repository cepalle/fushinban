// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

type mockOIDCIdP struct {
	server *httptest.Server

	rsaKey *rsa.PrivateKey
	rsaKid string
	ecKey  *ecdsa.PrivateKey
	ecKid  string
	hmacK  string

	mu            sync.Mutex
	signAlg       string // "RS256" | "ES256" | "HS256" | "none"
	tamperSig     bool
	nextClaims    map[string]any
	challenges    map[string]string // code -> expected code_challenge
	discoveryHits int
	jwksHits      int
}

func newMockOIDCIdP(t *testing.T, clientSecret string) *mockOIDCIdP {
	t.Helper()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA-2048 key: %v", err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-256 EC key: %v", err)
	}
	idp := &mockOIDCIdP{
		rsaKey:     rsaKey,
		rsaKid:     "rsa-key-1",
		ecKey:      ecKey,
		ecKid:      "ec-key-1",
		hmacK:      clientSecret,
		signAlg:    "RS256",
		challenges: make(map[string]string),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", idp.handleDiscovery)
	mux.HandleFunc("GET /jwks.json", idp.handleJWKS)
	mux.HandleFunc("POST /token", idp.handleToken)
	idp.server = httptest.NewServer(mux)
	t.Cleanup(idp.server.Close)
	return idp
}

func (m *mockOIDCIdP) handleDiscovery(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	m.discoveryHits++
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                 m.server.URL,
		"authorization_endpoint": m.server.URL + "/authorize",
		"token_endpoint":         m.server.URL + "/token",
		"jwks_uri":               m.server.URL + "/jwks.json",
	})
}

func (m *mockOIDCIdP) handleJWKS(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	m.jwksHits++
	m.mu.Unlock()

	eBytes := big.NewInt(int64(m.rsaKey.E)).Bytes()
	ecPubBytes, err := m.ecKey.PublicKey.Bytes()
	if err != nil || len(ecPubBytes) != 65 {
		http.Error(w, "invalid EC public key", http.StatusInternalServerError)
		return
	}
	xBuf := ecPubBytes[1:33]
	yBuf := ecPubBytes[33:65]

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"keys": []map[string]any{
			{
				"kty": "RSA",
				"use": "sig",
				"kid": m.rsaKid,
				"alg": "RS256",
				"n":   base64.RawURLEncoding.EncodeToString(m.rsaKey.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(eBytes),
			},
			{
				"kty": "EC",
				"use": "sig",
				"kid": m.ecKid,
				"alg": "ES256",
				"crv": "P-256",
				"x":   base64.RawURLEncoding.EncodeToString(xBuf),
				"y":   base64.RawURLEncoding.EncodeToString(yBuf),
			},
		},
	})
}

func (m *mockOIDCIdP) registerCode(code, challenge string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.challenges[code] = challenge
}

func (m *mockOIDCIdP) handleToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	code := r.FormValue("code")
	verifier := r.FormValue("code_verifier")

	m.mu.Lock()
	expectedChallenge, ok := m.challenges[code]
	delete(m.challenges, code)
	alg := m.signAlg
	tamper := m.tamperSig
	claims := make(map[string]any, len(m.nextClaims))
	maps.Copy(claims, m.nextClaims)
	m.mu.Unlock()

	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "unknown code"})
		return
	}
	if expectedChallenge != "" && pkceS256Challenge(verifier) != expectedChallenge {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "PKCE code_verifier mismatch"})
		return
	}

	idToken, err := m.signJWT(alg, claims, tamper)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "mock-access-token",
		"token_type":   "Bearer",
		"expires_in":   3600,
		"id_token":     idToken,
	})
}

func (m *mockOIDCIdP) signJWT(alg string, claims map[string]any, tamper bool) (string, error) {
	hdrMap := map[string]any{"alg": alg, "typ": "JWT"}
	switch alg {
	case "RS256":
		hdrMap["kid"] = m.rsaKid
	case "ES256":
		hdrMap["kid"] = m.ecKid
	}
	hdrRaw, err := json.Marshal(hdrMap)
	if err != nil {
		return "", err
	}
	payloadRaw, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hdrRaw) + "." + base64.RawURLEncoding.EncodeToString(payloadRaw)

	var sig []byte
	switch alg {
	case "RS256":
		digest := sha256.Sum256([]byte(signingInput))
		sig, err = rsa.SignPKCS1v15(rand.Reader, m.rsaKey, crypto.SHA256, digest[:])
		if err != nil {
			return "", err
		}
	case "ES256":
		digest := sha256.Sum256([]byte(signingInput))
		rVal, sVal, signErr := ecdsa.Sign(rand.Reader, m.ecKey, digest[:])
		if signErr != nil {
			return "", signErr
		}
		sig = make([]byte, 64)
		rVal.FillBytes(sig[:32])
		sVal.FillBytes(sig[32:])
	case "HS256":
		mac := hmac.New(sha256.New, []byte(m.hmacK))
		mac.Write([]byte(signingInput))
		sig = mac.Sum(nil)
	case "none":
		sig = nil
	}

	if tamper && len(sig) > 0 {
		sig[0] ^= 0xFF
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func startLoginAndExtractAuthParams(t *testing.T, provider *OIDCProvider) (state, challenge, nonce string, stateCookie *http.Cookie) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/login", nil)
	provider.HandleLogin(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect on HandleLogin, got %d: %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	parsed, err := url.Parse(loc)
	if err != nil {
		t.Fatalf("parse login redirect %q: %v", loc, err)
	}
	q := parsed.Query()
	if q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("unexpected OIDC authorize query params: %v", q)
	}
	state = q.Get("state")
	challenge = q.Get("code_challenge")
	nonce = q.Get("nonce")
	if state == "" || challenge == "" {
		t.Fatalf("expected non-empty state and PKCE code_challenge, got state=%q challenge=%q", state, challenge)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == OIDCStateCookieName {
			stateCookie = c
			break
		}
	}
	if stateCookie == nil || stateCookie.Value == "" || !stateCookie.HttpOnly || stateCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("expected HttpOnly SameSite=Lax %s cookie, got %+v", OIDCStateCookieName, stateCookie)
	}
	return state, challenge, nonce, stateCookie
}

func TestOIDC_FullFlowRS256AutoProvisionAndRoleSync(t *testing.T) {
	ctx := context.Background()
	idp := newMockOIDCIdP(t, "oidc-test-secret")
	st := memory.New()
	auth := NewAuthManager("fushinban-jwt-secret", time.Hour)

	provider := NewOIDCProvider(OIDCConfig{
		IssuerURL:         idp.server.URL,
		ClientID:          "fushinban-web",
		ClientSecret:      "oidc-test-secret",
		RedirectURL:       "https://fushinban.local/api/v1/auth/oidc/callback",
		AdminGroups:       []string{"sre-admins"},
		OperatorGroups:    []string{"sre-operators"},
		DefaultRole:       "viewer",
		DisplayName:       "Corp Keycloak",
		AllowInsecureHTTP: true,
		HTTPClient:        idp.server.Client(),
	}, st, auth, nil)

	// 1. Config endpoint reports enabled provider metadata.
	cfgRec := httptest.NewRecorder()
	provider.HandleConfig(cfgRec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/config", nil))
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("HandleConfig failed: %d", cfgRec.Code)
	}
	var cfgResp struct {
		Enabled      bool   `json:"enabled"`
		ProviderName string `json:"provider_name"`
		LoginURL     string `json:"login_url"`
	}
	if err := json.Unmarshal(cfgRec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatal(err)
	}
	if !cfgResp.Enabled || cfgResp.ProviderName != "Corp Keycloak" || cfgResp.LoginURL != "/api/v1/auth/oidc/login" {
		t.Fatalf("unexpected HandleConfig payload: %+v", cfgResp)
	}

	// 2. Full RS256 login -> PKCE -> JWKS verify -> auto-provision admin -> HttpOnly cookie + redirect to /.
	state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)
	idp.registerCode("auth-code-admin", challenge)
	idp.mu.Lock()
	idp.signAlg = "RS256"
	idp.tamperSig = false
	idp.nextClaims = map[string]any{
		"iss":                idp.server.URL,
		"sub":                "user-sub-001",
		"aud":                "fushinban-web",
		"exp":                time.Now().UTC().Add(10 * time.Minute).Unix(),
		"iat":                time.Now().UTC().Unix(),
		"nonce":              nonce,
		"preferred_username": "alice.sre",
		"name":               "Alice SRE",
		"email":              "alice@example.com",
		"groups":             []string{"sre-admins", "platform"},
	}
	idp.mu.Unlock()

	cbRec := httptest.NewRecorder()
	cbReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=auth-code-admin&state="+url.QueryEscape(state), nil)
	cbReq.AddCookie(stateCookie)
	provider.HandleCallback(cbRec, cbReq)
	if cbRec.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect on callback, got %d: %s", cbRec.Code, cbRec.Body.String())
	}
	loc := cbRec.Header().Get("Location")
	if loc != "/" {
		t.Fatalf("expected redirect to /, got %q (must not leak token in URL)", loc)
	}
	var sessionCookie *http.Cookie
	for _, c := range cbRec.Result().Cookies() {
		if c.Name == SessionCookieName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" || !sessionCookie.HttpOnly || !sessionCookie.Secure || sessionCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("expected HttpOnly Secure SameSite=Lax %s cookie, got %+v", SessionCookieName, sessionCookie)
	}
	tokenStr := sessionCookie.Value

	// Verify issued Fushinban session JWT has admin role & correct user claims.
	claims, err := auth.VerifyToken(tokenStr)
	if err != nil {
		t.Fatalf("issued session JWT invalid: %v", err)
	}
	if claims.Username != "alice.sre" || claims.Role != "admin" || claims.DisplayName != "Alice SRE" {
		t.Fatalf("unexpected session JWT claims: %+v", claims)
	}

	// Verify user was persisted in store.Store with non-bcryptable placeholder password.
	u, err := st.GetUserByUsername(ctx, "alice.sre")
	if err != nil {
		t.Fatalf("expected auto-provisioned user in store: %v", err)
	}
	if u.Role != "admin" || u.DisplayName != "Alice SRE" {
		t.Fatalf("unexpected provisioned user: %+v", u)
	}

	// Verify OIDC_LOGIN audit log entry.
	audits, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	foundAudit := false
	for _, a := range audits {
		if a.Action == "OIDC_LOGIN" && a.Actor == "alice.sre" && a.Target == "alice.sre" {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Fatalf("expected OIDC_LOGIN audit entry, got %+v", audits)
	}

	// 3. Replaying the same state must be rejected.
	replayRec := httptest.NewRecorder()
	replayReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=auth-code-admin&state="+url.QueryEscape(state), nil)
	replayReq.AddCookie(stateCookie)
	provider.HandleCallback(replayRec, replayReq)
	if replayRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on replayed state, got %d", replayRec.Code)
	}

	// 4. Sole-admin protection: while alice.sre is the ONLY admin, OIDC group downgrade
	// must NOT 500 or lock out the last admin — it preserves admin role while syncing display_name.
	state2, challenge2, nonce2, stateCookie2 := startLoginAndExtractAuthParams(t, provider)
	idp.registerCode("auth-code-sole-admin", challenge2)
	idp.mu.Lock()
	idp.nextClaims = map[string]any{
		"iss":                idp.server.URL,
		"sub":                "user-sub-001",
		"aud":                []string{"fushinban-web", "extra-aud"},
		"azp":                "fushinban-web",
		"exp":                time.Now().UTC().Add(10 * time.Minute).Unix(),
		"nonce":              nonce2,
		"preferred_username": "alice.sre",
		"name":               "Alice Operations",
		"groups":             []string{"sre-operators"},
	}
	idp.mu.Unlock()

	soleRec := httptest.NewRecorder()
	soleReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=auth-code-sole-admin&state="+url.QueryEscape(state2), nil)
	soleReq.Header.Set("Accept", "application/json")
	soleReq.AddCookie(stateCookie2)
	provider.HandleCallback(soleRec, soleReq)
	if soleRec.Code != http.StatusOK {
		t.Fatalf("expected 200 preserving sole admin on OIDC downgrade attempt, got %d: %s", soleRec.Code, soleRec.Body.String())
	}
	var soleResp struct {
		Token string `json:"token"`
		User  struct {
			Username    string `json:"username"`
			Role        string `json:"role"`
			DisplayName string `json:"display_name"`
		} `json:"user"`
	}
	if err := json.Unmarshal(soleRec.Body.Bytes(), &soleResp); err != nil {
		t.Fatalf("decode sole-admin JSON callback response: %v", err)
	}
	if soleResp.Token == "" || soleResp.User.Username != "alice.sre" || soleResp.User.Role != "admin" || soleResp.User.DisplayName != "Alice Operations" {
		t.Fatalf("expected sole admin role preserved with updated display_name, got: %+v", soleResp)
	}

	// 5. Once a second admin exists, subsequent login with updated groups (operator) cleanly downgrades role.
	if _, err := st.CreateUser(ctx, store.User{
		Username:     "backup.admin",
		PasswordHash: oidcPasswordPlaceholder,
		Role:         "admin",
		DisplayName:  "Backup Admin",
	}); err != nil {
		t.Fatalf("seed second admin: %v", err)
	}
	state3, challenge3, nonce3, stateCookie3 := startLoginAndExtractAuthParams(t, provider)
	idp.registerCode("auth-code-op", challenge3)
	idp.mu.Lock()
	idp.nextClaims = map[string]any{
		"iss":                idp.server.URL,
		"sub":                "user-sub-001",
		"aud":                []string{"fushinban-web", "extra-aud"},
		"azp":                "fushinban-web",
		"exp":                time.Now().UTC().Add(10 * time.Minute).Unix(),
		"nonce":              nonce3,
		"preferred_username": "alice.sre",
		"name":               "Alice Operations",
		"groups":             []string{"sre-operators"},
	}
	idp.mu.Unlock()

	jsonRec := httptest.NewRecorder()
	jsonReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=auth-code-op&state="+url.QueryEscape(state3), nil)
	jsonReq.Header.Set("Accept", "application/json")
	jsonReq.AddCookie(stateCookie3)
	provider.HandleCallback(jsonRec, jsonReq)
	if jsonRec.Code != http.StatusOK {
		t.Fatalf("expected 200 JSON callback response, got %d: %s", jsonRec.Code, jsonRec.Body.String())
	}
	var jsonResp struct {
		Token string `json:"token"`
		User  struct {
			Username    string `json:"username"`
			Role        string `json:"role"`
			DisplayName string `json:"display_name"`
		} `json:"user"`
	}
	if err := json.Unmarshal(jsonRec.Body.Bytes(), &jsonResp); err != nil {
		t.Fatalf("decode JSON callback response: %v", err)
	}
	if jsonResp.Token == "" || jsonResp.User.Username != "alice.sre" || jsonResp.User.Role != "operator" || jsonResp.User.DisplayName != "Alice Operations" {
		t.Fatalf("unexpected JSON callback response: %+v", jsonResp)
	}

	// Verify discovery & JWKS were cached across both logins (only 1 hit each).
	idp.mu.Lock()
	discHits, jwksHits := idp.discoveryHits, idp.jwksHits
	idp.mu.Unlock()
	if discHits != 1 || jwksHits != 1 {
		t.Fatalf("expected discovery and JWKS cache hits (1 fetch each), got discovery=%d jwks=%d", discHits, jwksHits)
	}
}

func TestOIDC_ES256AndHS256Verification(t *testing.T) {
	idp := newMockOIDCIdP(t, "hs256-shared-secret")
	st := memory.New()
	auth := NewAuthManager("fushinban-jwt-secret", time.Hour)

	provider := NewOIDCProvider(OIDCConfig{
		IssuerURL:         idp.server.URL,
		ClientID:          "fushinban-web",
		ClientSecret:      "hs256-shared-secret",
		RedirectURL:       "https://fushinban.local/api/v1/auth/oidc/callback",
		DefaultRole:       "viewer",
		AllowHS256:        true, // explicit opt-in tested here; default HS256 rejection tested separately
		AllowInsecureHTTP: true,
		HTTPClient:        idp.server.Client(),
	}, st, auth, nil)

	for _, tc := range []struct {
		name     string
		alg      string
		username string
	}{
		{name: "ES256", alg: "ES256", username: "ec.viewer"},
		{name: "HS256", alg: "HS256", username: "hmac.viewer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)
			code := "code-" + tc.alg
			idp.registerCode(code, challenge)
			idp.mu.Lock()
			idp.signAlg = tc.alg
			idp.tamperSig = false
			idp.nextClaims = map[string]any{
				"iss":                idp.server.URL,
				"sub":                "sub-" + tc.alg,
				"aud":                "fushinban-web",
				"exp":                time.Now().UTC().Add(5 * time.Minute).Unix(),
				"nonce":              nonce,
				"preferred_username": tc.username,
				"groups":             []string{"unrelated-group"},
			}
			idp.mu.Unlock()

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code="+code+"&state="+url.QueryEscape(state), nil)
			req.Header.Set("Accept", "application/json")
			req.AddCookie(stateCookie)
			provider.HandleCallback(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s callback failed: %d %s", tc.alg, rec.Code, rec.Body.String())
			}
			var resp struct {
				Token string `json:"token"`
				User  struct {
					Username string `json:"username"`
					Role     string `json:"role"`
				} `json:"user"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp.User.Username != tc.username || resp.User.Role != "viewer" {
				t.Fatalf("unexpected %s user: %+v", tc.alg, resp.User)
			}
			if _, err := auth.VerifyToken(resp.Token); err != nil {
				t.Fatalf("invalid session token from %s: %v", tc.alg, err)
			}
		})
	}
}

func TestOIDC_RejectionsAndDisabledProvider(t *testing.T) {
	idp := newMockOIDCIdP(t, "oidc-test-secret")
	st := memory.New()
	auth := NewAuthManager("fushinban-jwt-secret", time.Hour)

	// Disabled provider behavior.
	disabled := NewOIDCProvider(OIDCConfig{}, st, auth, nil)
	if disabled.Enabled() {
		t.Fatal("expected empty OIDCConfig to be disabled")
	}
	cfgRec := httptest.NewRecorder()
	disabled.HandleConfig(cfgRec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/config", nil))
	if cfgRec.Code != http.StatusOK || !strings.Contains(cfgRec.Body.String(), `"enabled":false`) {
		t.Fatalf("unexpected disabled HandleConfig response: %d %s", cfgRec.Code, cfgRec.Body.String())
	}
	loginRec := httptest.NewRecorder()
	disabled.HandleLogin(loginRec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/login", nil))
	if loginRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on disabled HandleLogin, got %d", loginRec.Code)
	}
	cbDisabledRec := httptest.NewRecorder()
	disabled.HandleCallback(cbDisabledRec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=a&state=b", nil))
	if cbDisabledRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on disabled HandleCallback, got %d", cbDisabledRec.Code)
	}

	provider := NewOIDCProvider(OIDCConfig{
		IssuerURL:         idp.server.URL,
		ClientID:          "fushinban-web",
		ClientSecret:      "oidc-test-secret",
		RedirectURL:       "https://fushinban.local/api/v1/auth/oidc/callback",
		AdminGroups:       []string{"sre-admins"},
		AllowInsecureHTTP: true,
		HTTPClient:        idp.server.Client(),
	}, st, auth, nil)
	if provider.Config().ClientID != "fushinban-web" {
		t.Fatalf("unexpected provider.Config(): %+v", provider.Config())
	}

	// 0. Provider error parameter returns 401.
	errRec := httptest.NewRecorder()
	provider.HandleCallback(errRec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?error=access_denied&error_description=user+canceled", nil))
	if errRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for IdP error callback, got %d", errRec.Code)
	}

	// 1. Invalid state rejected with 400.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=abc&state=does-not-exist", nil)
	req.AddCookie(&http.Cookie{Name: OIDCStateCookieName, Value: "dummy"})
	provider.HandleCallback(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid state, got %d", rec.Code)
	}

	// 2. Expired token rejected with 401.
	t.Run("expired_token", func(t *testing.T) {
		state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)
		idp.registerCode("code-expired", challenge)
		idp.mu.Lock()
		idp.signAlg = "RS256"
		idp.tamperSig = false
		idp.nextClaims = map[string]any{
			"iss":   idp.server.URL,
			"sub":   "user-exp",
			"aud":   "fushinban-web",
			"exp":   time.Now().UTC().Add(-2 * time.Minute).Unix(),
			"nonce": nonce,
		}
		idp.mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-expired&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for expired id_token, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	// 3. Bad RS256 signature rejected with 401.
	t.Run("bad_rs256_signature", func(t *testing.T) {
		state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)
		idp.registerCode("code-badsig", challenge)
		idp.mu.Lock()
		idp.signAlg = "RS256"
		idp.tamperSig = true
		idp.nextClaims = map[string]any{
			"iss":   idp.server.URL,
			"sub":   "user-tamper",
			"aud":   "fushinban-web",
			"exp":   time.Now().UTC().Add(5 * time.Minute).Unix(),
			"nonce": nonce,
		}
		idp.mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-badsig&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for bad RS256 signature, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	// 4. Bad ES256 signature rejected with 401.
	t.Run("bad_es256_signature", func(t *testing.T) {
		state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)
		idp.registerCode("code-bades256", challenge)
		idp.mu.Lock()
		idp.signAlg = "ES256"
		idp.tamperSig = true
		idp.nextClaims = map[string]any{
			"iss":   idp.server.URL,
			"sub":   "user-tamper-ec",
			"aud":   "fushinban-web",
			"exp":   time.Now().UTC().Add(5 * time.Minute).Unix(),
			"nonce": nonce,
		}
		idp.mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-bades256&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for bad ES256 signature, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	// 5. alg=none rejected with 401.
	t.Run("alg_none_rejected", func(t *testing.T) {
		state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)
		idp.registerCode("code-none", challenge)
		idp.mu.Lock()
		idp.signAlg = "none"
		idp.tamperSig = false
		idp.nextClaims = map[string]any{
			"iss":   idp.server.URL,
			"sub":   "user-none",
			"aud":   "fushinban-web",
			"exp":   time.Now().UTC().Add(5 * time.Minute).Unix(),
			"nonce": nonce,
		}
		idp.mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-none&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for alg=none, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	// 6. Wrong audience rejected with 401.
	t.Run("wrong_audience", func(t *testing.T) {
		state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)
		idp.registerCode("code-badaud", challenge)
		idp.mu.Lock()
		idp.signAlg = "RS256"
		idp.tamperSig = false
		idp.nextClaims = map[string]any{
			"iss":   idp.server.URL,
			"sub":   "user-badaud",
			"aud":   "different-client",
			"exp":   time.Now().UTC().Add(5 * time.Minute).Unix(),
			"nonce": nonce,
		}
		idp.mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-badaud&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for wrong audience, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	// 7. Wrong issuer rejected with 401.
	t.Run("wrong_issuer", func(t *testing.T) {
		state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)
		idp.registerCode("code-badiss", challenge)
		idp.mu.Lock()
		idp.signAlg = "RS256"
		idp.tamperSig = false
		idp.nextClaims = map[string]any{
			"iss":   "https://evil-issuer.example.com",
			"sub":   "user-badiss",
			"aud":   "fushinban-web",
			"exp":   time.Now().UTC().Add(5 * time.Minute).Unix(),
			"nonce": nonce,
		}
		idp.mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-badiss&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for wrong issuer, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	// 8. Expired state rejected with 400.
	t.Run("expired_state", func(t *testing.T) {
		now := time.Now().UTC()
		provider.nowFn = func() time.Time { return now }
		state, _, _, stateCookie := startLoginAndExtractAuthParams(t, provider)
		provider.nowFn = func() time.Time { return now.Add(11 * time.Minute) }
		t.Cleanup(func() { provider.nowFn = func() time.Time { return time.Now().UTC() } })

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=any&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for expired state, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestOIDC_ConfigFromEnv(t *testing.T) {
	t.Setenv("FUSHINBAN_OIDC_ISSUER_URL", "https://auth.example.com/realms/ops/")
	t.Setenv("FUSHINBAN_OIDC_CLIENT_ID", "fushinban")
	t.Setenv("FUSHINBAN_OIDC_CLIENT_SECRET", "top-secret")
	t.Setenv("FUSHINBAN_OIDC_REDIRECT_URL", "https://monitoring.example.com/api/v1/auth/oidc/callback")
	t.Setenv("FUSHINBAN_OIDC_ADMIN_GROUPS", "sre-admins, platform-leads")
	t.Setenv("FUSHINBAN_OIDC_OPERATOR_GROUPS", "oncall")
	t.Setenv("FUSHINBAN_OIDC_DEFAULT_ROLE", "viewer")
	t.Setenv("FUSHINBAN_OIDC_DISPLAY_NAME", "Keycloak")

	cfg := OIDCConfigFromEnv()
	if !cfg.Enabled() {
		t.Fatal("expected OIDCConfigFromEnv to be enabled")
	}
	if cfg.IssuerURL != "https://auth.example.com/realms/ops" {
		t.Fatalf("expected trimmed IssuerURL, got %q", cfg.IssuerURL)
	}
	if cfg.Scopes != defaultOIDCScopes {
		t.Fatalf("expected default scopes %q, got %q", defaultOIDCScopes, cfg.Scopes)
	}
	if len(cfg.AdminGroups) != 2 || cfg.AdminGroups[0] != "sre-admins" || cfg.AdminGroups[1] != "platform-leads" {
		t.Fatalf("unexpected AdminGroups: %v", cfg.AdminGroups)
	}
	if len(cfg.OperatorGroups) != 1 || cfg.OperatorGroups[0] != "oncall" {
		t.Fatalf("unexpected OperatorGroups: %v", cfg.OperatorGroups)
	}
	if cfg.DisplayName != "Keycloak" || cfg.DefaultRole != "viewer" {
		t.Fatalf("unexpected display/role: %+v", cfg)
	}
}
