// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bufio"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

// Item 1: Non-admin operator (scoped or unscoped) gets 403 for CHANGE_* and program commands
// across /api/v1/commands/raw, /api/v1/livestatus, and cmd.cgi.
func TestSecurity_ChangeAttributeAndProgramCommandsRequireAdmin(t *testing.T) {
	srv, st, br, tokens := setupContactScopeTestServer(t)
	addUser(t, st, "scoped_op", "operator", "alice")
	addUser(t, st, "global_op", "operator", "")
	addUser(t, st, "root_admin", "admin", "")

	changeRawCommands := []string{
		"CHANGE_HOST_CHECK_COMMAND;host-a;check_dummy",
		"CHANGE_SVC_CHECK_COMMAND;host-a;HTTP;check_dummy",
		"CHANGE_HOST_EVENT_HANDLER;host-a;check_dummy",
		"CHANGE_GLOBAL_HOST_EVENT_HANDLER;check_dummy",
		"STOP_EXECUTING_SVC_CHECKS",
		"DISABLE_NOTIFICATIONS",
	}

	for _, tokName := range []string{"alice_op", "op_global"} {
		for _, rawCmd := range changeRawCommands {
			// (a) POST /api/v1/commands/raw
			rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/raw", tokens[tokName], map[string]string{
				"command": rawCmd,
			})
			if rec.Code != http.StatusForbidden {
				t.Errorf("/commands/raw %s as %s: got %d (%s), want 403", rawCmd, tokName, rec.Code, rec.Body.String())
			}

			// (b) POST /api/v1/livestatus
			lsRec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/livestatus", tokens[tokName], map[string]string{
				"query": "COMMAND [1700000000] " + rawCmd + "\n",
			})
			if lsRec.Code != http.StatusForbidden {
				t.Errorf("/livestatus %s as %s: got %d (%s), want 403", rawCmd, tokName, lsRec.Code, lsRec.Body.String())
			}
		}
	}

	// (c) cmd.cgi for scoped and unscoped operators
	cgiForms := map[string]url.Values{
		"CHANGE_HOST_CHECK_COMMAND":        {"cmd_mod": {"2"}, "cmd_typ": {"127"}, "host": {"host-a"}, "check_command": {"check_dummy"}},
		"CHANGE_SVC_CHECK_COMMAND":         {"cmd_mod": {"2"}, "cmd_typ": {"128"}, "host": {"host-a"}, "service": {"HTTP"}, "check_command": {"check_dummy"}},
		"CHANGE_HOST_EVENT_HANDLER":        {"cmd_mod": {"2"}, "cmd_typ": {"125"}, "host": {"host-a"}, "event_handler_command": {"check_dummy"}},
		"CHANGE_GLOBAL_HOST_EVENT_HANDLER": {"cmd_mod": {"2"}, "cmd_typ": {"123"}, "event_handler_command": {"check_dummy"}},
	}
	for _, user := range []string{"scoped_op", "global_op"} {
		for name, form := range cgiForms {
			rec := postForm(t, srv, user, "secret-"+user, "cmd.cgi", form)
			if rec.Code != http.StatusForbidden {
				t.Errorf("cmd.cgi %s as %s: got %d, want 403", name, user, rec.Code)
			}
		}
	}

	// Even with cgi.cfg authorized_for_system_commands, a non-admin cannot execute CHANGE_GLOBAL_HOST_EVENT_HANDLER.
	cgiCfg := filepath.Join(t.TempDir(), "cgi.cfg")
	if err := os.WriteFile(cgiCfg, []byte("authorized_for_system_commands=scoped_op\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.cgiConfig.path = cgiCfg
	if rec := postForm(t, srv, "scoped_op", "secret-scoped_op", "cmd.cgi", cgiForms["CHANGE_GLOBAL_HOST_EVENT_HANDLER"]); rec.Code != http.StatusForbidden {
		t.Errorf("cgi.cfg system_commands escalated to CHANGE_GLOBAL_HOST_EVENT_HANDLER: got %d, want 403", rec.Code)
	}
	srv.cgiConfig.path = ""

	br.mu.Lock()
	if len(br.cmds) != 0 {
		t.Fatalf("expected 0 commands dispatched for non-admin CHANGE_*/program attempts, got %+v", br.cmds)
	}
	br.mu.Unlock()

	// Admin CAN execute CHANGE_HOST_CHECK_COMMAND and CHANGE_GLOBAL_HOST_EVENT_HANDLER.
	if rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/raw", tokens["admin"], map[string]string{
		"command": "CHANGE_HOST_CHECK_COMMAND;host-a;check_dummy",
	}); rec.Code != http.StatusOK {
		t.Fatalf("admin CHANGE_HOST_CHECK_COMMAND failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postForm(t, srv, "root_admin", "secret-root_admin", "cmd.cgi", cgiForms["CHANGE_GLOBAL_HOST_EVENT_HANDLER"]); rec.Code != http.StatusOK {
		t.Fatalf("admin cmd.cgi CHANGE_GLOBAL_HOST_EVENT_HANDLER failed: %d", rec.Code)
	}
}

// Item 2: GET /api/v1/events redacts secrets across problems, state history, and notifications for viewer.
func TestSecurity_EventConsoleRedactsSecretsForViewer(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()
	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      strings.Repeat("e", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
	})
	defer srv.Close()
	adminTok, _, viewerTok := seedTestUsers(t, srv, st)

	now := time.Now().UTC().Truncate(time.Second)
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "db-sec", State: domain.HostDown, StateType: domain.StateHard, IsProblem: true,
		Output: "CRITICAL login failed password=probsecretval", ProblemStartedAt: &now, LastCheck: &now,
	})
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectHost, HostName: "db-sec", State: "DOWN", StateType: domain.StateHard,
		Output: "FAIL token=histsecretval", OccurredAt: now.Add(-time.Minute),
	})
	_ = st.AppendNotification(ctx, store.NotificationLogEntry{
		ObjectType: domain.ObjectHost, HostName: "db-sec", NotificationType: domain.NotificationProblem,
		ContactName: "oncall", State: "DOWN",
		Output: "alert https://bot:notifsecretval@hooks.example.com/x", OccurredAt: now.Add(-2 * time.Minute),
	})

	h := srv.Handler()
	vRec := doAPIReq(h, http.MethodGet, "/api/v1/events", viewerTok, nil)
	if vRec.Code != http.StatusOK {
		t.Fatalf("viewer GET /api/v1/events failed: %d %s", vRec.Code, vRec.Body.String())
	}
	vBody := vRec.Body.String()
	for _, secret := range []string{"probsecretval", "histsecretval", "notifsecretval"} {
		if strings.Contains(vBody, secret) {
			t.Fatalf("viewer GET /api/v1/events leaked %q: %s", secret, vBody)
		}
		// Search oracle check: querying ?q=<secret> must return 0 events for viewer.
		qRec := doAPIReq(h, http.MethodGet, "/api/v1/events?q="+secret, viewerTok, nil)
		if qRec.Code != http.StatusOK {
			t.Fatalf("viewer search failed: %d", qRec.Code)
		}
		var qResp struct {
			Total int `json:"total"`
		}
		_ = json.Unmarshal(qRec.Body.Bytes(), &qResp)
		if qResp.Total != 0 {
			t.Fatalf("viewer search oracle for %q returned %d events: %s", secret, qResp.Total, qRec.Body.String())
		}
	}
	if !strings.Contains(vBody, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] markers in viewer /events response, got %s", vBody)
	}

	// Admin still sees raw outputs.
	aRec := doAPIReq(h, http.MethodGet, "/api/v1/events", adminTok, nil)
	if aRec.Code != http.StatusOK {
		t.Fatalf("admin GET /api/v1/events failed: %d", aRec.Code)
	}
	for _, secret := range []string{"probsecretval", "histsecretval", "notifsecretval"} {
		if !strings.Contains(aRec.Body.String(), secret) {
			t.Fatalf("admin GET /api/v1/events missing %q: %s", secret, aRec.Body.String())
		}
	}
}

// Item 3a & 3b: Stateless SSE ticket preserves ContactName for htpasswd users AND accepts PreviousJWTSecret.
func TestSecurity_SSETicketContactNameAndSecretRotation(t *testing.T) {
	ctx := context.Background()
	oldSecret := strings.Repeat("a", 32)
	newSecret := strings.Repeat("b", 32)

	// 1. Unit check: stateless SSE ticket round-trips ContactName & AuthSource, and verifies across rotation.
	tOld := newSSETicketStore(nil, []byte(oldSecret), nil)
	tok, _, err := tOld.Issue(ctx, &Claims{
		Sub: 0, Username: "alice", Role: "viewer", ContactName: "alice", AuthSource: htpasswdAuthSource,
		Exp: time.Now().UTC().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	tNew := newSSETicketStore(nil, []byte(newSecret), nil)
	tNew.SetPreviousSecret([]byte(oldSecret))
	gotClaims, ok := tNew.Consume(ctx, tok)
	if !ok || gotClaims == nil {
		t.Fatal("expected stateless SSE ticket signed with previous secret to verify after rotation")
	}
	if gotClaims.ContactName != "alice" || gotClaims.AuthSource != htpasswdAuthSource {
		t.Fatalf("expected ContactName=alice AuthSource=htpasswd, got %+v", gotClaims)
	}

	// 2. End-to-end SSE with htpasswd user + stateless ticket store: alice must NOT see host-b events.
	htHash, err := bcrypt.GenerateFromPassword([]byte("ht-pass-123"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	htPath := filepath.Join(t.TempDir(), ".htpasswd")
	if err := os.WriteFile(htPath, []byte("alice:"+string(htHash)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	br := newContactScopeBroker()
	srv := NewServer(Options{
		Broker:              br,
		JWTSecret:           newSecret,
		PreviousJWTSecret:   oldSecret,
		HTPasswdFile:        htPath,
		HTPasswdDefaultRole: "viewer",
	})
	defer srv.Close()

	// Login via htpasswd -> get JWT -> issue stateless SSE ticket -> connect /api/v1/stream?ticket=...
	loginRec := doAPIReq(srv.Handler(), http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"username": "alice", "password": "ht-pass-123",
	})
	if loginRec.Code != http.StatusOK {
		t.Fatalf("htpasswd login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)

	tickRec := doAPIReq(srv.Handler(), http.MethodPost, "/api/v1/stream/ticket", loginResp.Token, nil)
	if tickRec.Code != http.StatusOK {
		t.Fatalf("issue stream ticket failed: %d %s", tickRec.Code, tickRec.Body.String())
	}
	var tickResp struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(tickRec.Body.Bytes(), &tickResp)

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL+"/api/v1/stream?ticket="+url.QueryEscape(tickResp.Ticket), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE connect failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on SSE stream with ticket, got %d", resp.StatusCode)
	}
	reader := bufio.NewReader(resp.Body)
	for range 4 {
		if _, err := reader.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
	}
	br.Publish(domain.StreamEvent{Type: string(domain.BrokHostStatus), Source: "sched", Timestamp: time.Now().UTC(), Data: json.RawMessage(`{"name":"host-b","output":"secret-bob"}`)})
	br.Publish(domain.StreamEvent{Type: string(domain.BrokHostStatus), Source: "sched", Timestamp: time.Now().UTC(), Data: json.RawMessage(`{"name":"host-a","output":"visible-alice"}`)})

	var received strings.Builder
	for !strings.Contains(received.String(), "visible-alice") {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("%v; received=%s", err, received.String())
		}
		received.WriteString(line)
	}
	if strings.Contains(received.String(), "secret-bob") {
		t.Fatalf("htpasswd SSE ticket lost ContactName and leaked host-b: %s", received.String())
	}

	// 3. DB-backed SSE ticket store (Store != nil): htpasswd user must succeed (no 401 token_revoked)
	// AND preserve ContactName scope enforcement.
	dbStore := memory.New()
	defer dbStore.Close()
	brDB := newContactScopeBroker()
	srvDB := NewServer(Options{
		Store:               dbStore,
		Broker:              brDB,
		JWTSecret:           newSecret,
		PreviousJWTSecret:   oldSecret,
		HTPasswdFile:        htPath,
		HTPasswdDefaultRole: "viewer",
	})
	defer srvDB.Close()

	dbLogin := doAPIReq(srvDB.Handler(), http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"username": "alice", "password": "ht-pass-123",
	})
	if dbLogin.Code != http.StatusOK {
		t.Fatalf("db-backed htpasswd login failed: %d %s", dbLogin.Code, dbLogin.Body.String())
	}
	var dbLoginResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(dbLogin.Body.Bytes(), &dbLoginResp)

	dbTick := doAPIReq(srvDB.Handler(), http.MethodPost, "/api/v1/stream/ticket", dbLoginResp.Token, nil)
	if dbTick.Code != http.StatusOK {
		t.Fatalf("db-backed stream ticket failed: %d %s", dbTick.Code, dbTick.Body.String())
	}
	var dbTickResp struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(dbTick.Body.Bytes(), &dbTickResp)

	tsDB := httptest.NewServer(srvDB.Handler())
	defer tsDB.Close()
	dbReqCtx, dbCancel := context.WithTimeout(ctx, 5*time.Second)
	defer dbCancel()
	dbReq, _ := http.NewRequestWithContext(dbReqCtx, http.MethodGet, tsDB.URL+"/api/v1/stream?ticket="+url.QueryEscape(dbTickResp.Ticket), nil)
	dbResp, err := http.DefaultClient.Do(dbReq)
	if err != nil {
		t.Fatalf("db-backed SSE connect failed: %v", err)
	}
	defer dbResp.Body.Close()
	if dbResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on db-backed SSE stream for htpasswd user, got %d", dbResp.StatusCode)
	}
	dbReader := bufio.NewReader(dbResp.Body)
	for range 4 {
		if _, err := dbReader.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
	}
	brDB.Publish(domain.StreamEvent{Type: string(domain.BrokHostStatus), Source: "sched", Timestamp: time.Now().UTC(), Data: json.RawMessage(`{"name":"host-b","output":"db-secret-bob"}`)})
	brDB.Publish(domain.StreamEvent{Type: string(domain.BrokHostStatus), Source: "sched", Timestamp: time.Now().UTC(), Data: json.RawMessage(`{"name":"host-a","output":"db-visible-alice"}`)})

	var dbReceived strings.Builder
	for !strings.Contains(dbReceived.String(), "db-visible-alice") {
		line, err := dbReader.ReadString('\n')
		if err != nil {
			t.Fatalf("%v; received=%s", err, dbReceived.String())
		}
		dbReceived.WriteString(line)
	}
	if strings.Contains(dbReceived.String(), "db-secret-bob") {
		t.Fatalf("db-backed htpasswd SSE ticket leaked host-b: %s", dbReceived.String())
	}
}

// Item 3c: OIDC __Host-fushinban_oidc_state over HTTPS + extended JWS verification (RS384/RS512/PS256/PS384/PS512/ES384/ES512/EdDSA).
func TestSecurity_OIDCHostCookieOverHTTPSAndJWSAlgorithms(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()
	auth := NewAuthManager(strings.Repeat("o", 32), time.Hour)

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ec384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ec521, err := ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edPub, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	padCoord := func(b []byte, size int) string {
		out := make([]byte, size)
		copy(out[size-len(b):], b)
		return base64.RawURLEncoding.EncodeToString(out)
	}
	eBytes := big.NewInt(int64(rsaKey.E)).Bytes()

	jwks := oidcJWKS{
		Keys: []oidcJWK{
			{Kty: "RSA", Use: "sig", Kid: "rsa-multi", N: base64.RawURLEncoding.EncodeToString(rsaKey.N.Bytes()), E: base64.RawURLEncoding.EncodeToString(eBytes)},
			{Kty: "EC", Use: "sig", Kid: "ec-384", Crv: "P-384", X: padCoord(ec384.X.Bytes(), 48), Y: padCoord(ec384.Y.Bytes(), 48)},
			{Kty: "EC", Use: "sig", Kid: "ec-521", Crv: "P-521", X: padCoord(ec521.X.Bytes(), 66), Y: padCoord(ec521.Y.Bytes(), 66)},
			{Kty: "OKP", Use: "sig", Kid: "ed-1", Crv: "Ed25519", X: base64.RawURLEncoding.EncodeToString(edPub)},
		},
	}

	var idpURL string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 idpURL,
			"authorization_endpoint": idpURL + "/authorize",
			"token_endpoint":         idpURL + "/token",
			"jwks_uri":               idpURL + "/jwks.json",
		})
	})
	mux.HandleFunc("GET /jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jwks)
	})
	idpSrv := httptest.NewServer(mux)
	defer idpSrv.Close()
	idpURL = idpSrv.URL

	prov := NewOIDCProvider(OIDCConfig{
		IssuerURL:         idpURL,
		ClientID:          "fushinban-web",
		RedirectURL:       "https://fushinban.example/api/v1/auth/oidc/callback",
		AllowInsecureHTTP: true,
		HTTPClient:        idpSrv.Client(),
	}, st, auth, nil)
	doc, err := prov.getDiscovery(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// 1. HTTPS HandleLogin sets __Host-fushinban_oidc_state with Path=/ and Secure=true.
	httpsReq := httptest.NewRequest(http.MethodGet, "https://fushinban.example/api/v1/auth/oidc/login", nil)
	httpsReq.TLS = &tls.ConnectionState{}
	loginRec := httptest.NewRecorder()
	prov.HandleLogin(loginRec, httpsReq)
	if loginRec.Code != http.StatusFound {
		t.Fatalf("HTTPS login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var hostCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == HostOIDCStateCookieName {
			hostCookie = c
		}
	}
	if hostCookie == nil || hostCookie.Path != "/" || !hostCookie.Secure || !hostCookie.HttpOnly {
		t.Fatalf("expected %s cookie with Path=/ Secure=true HttpOnly=true, got %+v", HostOIDCStateCookieName, hostCookie)
	}
	// Subdomain-planted plain cookie over HTTPS must be rejected by HandleCallback.
	loc, _ := url.Parse(loginRec.Header().Get("Location"))
	cbReq := httptest.NewRequest(http.MethodGet, "https://fushinban.example/api/v1/auth/oidc/callback?code=c1&state="+url.QueryEscape(loc.Query().Get("state")), nil)
	cbReq.TLS = &tls.ConnectionState{}
	cbReq.AddCookie(&http.Cookie{Name: OIDCStateCookieName, Value: hostCookie.Value})
	cbRec := httptest.NewRecorder()
	prov.HandleCallback(cbRec, cbReq)
	if cbRec.Code != http.StatusBadRequest || !strings.Contains(cbRec.Body.String(), "oidc_csrf") {
		t.Fatalf("expected 400 oidc_csrf when plain cookie presented over HTTPS, got %d %s", cbRec.Code, cbRec.Body.String())
	}

	// 2. Verify all newly supported JWS algorithms: RS384, RS512, PS256, PS384, PS512, ES384, ES512, EdDSA.
	signToken := func(alg, kid string, signFn func(input []byte) ([]byte, error)) string {
		t.Helper()
		hdr, _ := json.Marshal(map[string]string{"alg": alg, "typ": "JWT", "kid": kid})
		pay, _ := json.Marshal(map[string]any{
			"iss":   idpURL,
			"sub":   "user-" + alg,
			"aud":   "fushinban-web",
			"exp":   time.Now().UTC().Add(10 * time.Minute).Unix(),
			"iat":   time.Now().UTC().Unix(),
			"nonce": "n-" + alg,
		})
		si := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pay)
		sig, sErr := signFn([]byte(si))
		if sErr != nil {
			t.Fatalf("sign %s: %v", alg, sErr)
		}
		return si + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	signEC := func(key *ecdsa.PrivateKey, hashFn func([]byte) []byte, coordLen int) func([]byte) ([]byte, error) {
		return func(in []byte) ([]byte, error) {
			r, s, err := ecdsa.Sign(rand.Reader, key, hashFn(in))
			if err != nil {
				return nil, err
			}
			sig := make([]byte, 2*coordLen)
			r.FillBytes(sig[:coordLen])
			s.FillBytes(sig[coordLen:])
			return sig, nil
		}
	}

	cases := []struct {
		alg  string
		kid  string
		sign func([]byte) ([]byte, error)
	}{
		{"RS384", "rsa-multi", func(in []byte) ([]byte, error) {
			h := sha512.Sum384(in)
			return rsa.SignPKCS1v15(rand.Reader, rsaKey, crypto.SHA384, h[:])
		}},
		{"RS512", "rsa-multi", func(in []byte) ([]byte, error) {
			h := sha512.Sum512(in)
			return rsa.SignPKCS1v15(rand.Reader, rsaKey, crypto.SHA512, h[:])
		}},
		{"PS256", "rsa-multi", func(in []byte) ([]byte, error) {
			h := sha256.Sum256(in)
			return rsa.SignPSS(rand.Reader, rsaKey, crypto.SHA256, h[:], &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
		}},
		{"PS384", "rsa-multi", func(in []byte) ([]byte, error) {
			h := sha512.Sum384(in)
			return rsa.SignPSS(rand.Reader, rsaKey, crypto.SHA384, h[:], &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
		}},
		{"PS512", "rsa-multi", func(in []byte) ([]byte, error) {
			h := sha512.Sum512(in)
			return rsa.SignPSS(rand.Reader, rsaKey, crypto.SHA512, h[:], &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
		}},
		{"ES384", "ec-384", signEC(ec384, func(b []byte) []byte { h := sha512.Sum384(b); return h[:] }, 48)},
		{"ES512", "ec-521", signEC(ec521, func(b []byte) []byte { h := sha512.Sum512(b); return h[:] }, 66)},
		{"EdDSA", "ed-1", func(in []byte) ([]byte, error) {
			return ed25519.Sign(edPriv, in), nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.alg, func(t *testing.T) {
			tok := signToken(tc.alg, tc.kid, tc.sign)
			claims, err := prov.verifyIDToken(ctx, doc, tok, "n-"+tc.alg)
			if err != nil || claims.Sub != "user-"+tc.alg {
				t.Fatalf("verifyIDToken(%s) failed: claims=%+v err=%v", tc.alg, claims, err)
			}
			// Tampering the signature must fail.
			if _, err := prov.verifyIDToken(ctx, doc, tok+"A", "n-"+tc.alg); err == nil {
				t.Fatalf("expected tampered %s token to fail verification", tc.alg)
			}
		})
	}
}

// Item 3d: basicAuthCache invalidates htpasswd entries immediately when the htpasswd file changes.
func TestSecurity_BasicAuthCacheInvalidatesChangedOrDeletedHTPasswd(t *testing.T) {
	htPath := filepath.Join(t.TempDir(), ".htpasswd")
	h1, _ := bcrypt.GenerateFromPassword([]byte("old-pass-1"), bcrypt.MinCost)
	if err := os.WriteFile(htPath, []byte("alice:"+string(h1)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	st := memory.New()
	defer st.Close()
	br := newContactScopeBroker()
	srv := NewServer(Options{
		Broker:              br,
		Store:               st,
		JWTSecret:           strings.Repeat("h", 32),
		HTPasswdFile:        htPath,
		HTPasswdDefaultRole: "viewer",
	})
	defer srv.Close()

	callCGI := func(pass string) int {
		req := httptest.NewRequest(http.MethodGet, "/cgi-bin/status.cgi", nil)
		req.SetBasicAuth("alice", pass)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec.Code
	}

	if code := callCGI("old-pass-1"); code != http.StatusOK {
		t.Fatalf("initial htpasswd Basic auth failed: %d", code)
	}

	// Change password in htpasswd file (with bumped mtime): old password MUST fail immediately (not cached 60s).
	h2, _ := bcrypt.GenerateFromPassword([]byte("new-pass-2"), bcrypt.MinCost)
	if err := os.WriteFile(htPath, []byte("alice:"+string(h2)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(5 * time.Second)
	_ = os.Chtimes(htPath, future, future)

	if code := callCGI("old-pass-1"); code != http.StatusUnauthorized {
		t.Fatalf("old htpasswd password was still accepted from basicAuthCache: got %d, want 401", code)
	}
	if code := callCGI("new-pass-2"); code != http.StatusOK {
		t.Fatalf("new htpasswd password rejected: got %d, want 200", code)
	}

	// Remove user from htpasswd file: must fail immediately.
	if err := os.WriteFile(htPath, []byte("# empty\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	future2 := time.Now().Add(10 * time.Second)
	_ = os.Chtimes(htPath, future2, future2)
	if code := callCGI("new-pass-2"); code != http.StatusUnauthorized {
		t.Fatalf("deleted htpasswd user was still accepted from basicAuthCache: got %d, want 401", code)
	}
}

// Item 4: s.discoveryPolicy wired in NewServer, reusable collectorReg/HTTPClient (no transport leak), and RFC 7807 uniformity.
func TestSecurity_DiscoveryPolicyWiringAndRFC7807Errors(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	customPol := netguard.Policy{AllowPrivate: true, AllowLoopback: false}
	broker := &lot2BrokerStub{
		stubEnterpriseBroker: stubEnterpriseBroker{savedFiles: map[string]string{
			"shinken.cfg":  "",
			"team-web.cfg": "define host { host_name web-01 }\n",
		}},
		objects: map[string]any{
			"hash": "rfc7807",
			"collector_sources": []domain.CollectorSource{{
				Name:       "broken-src",
				SourceType: "http_json",
				Address:    "http://127.0.0.1:1/unreachable", // blocked by AllowLoopback: false
				Interval:   15 * time.Minute,
				Enabled:    true,
			}},
		},
	}

	srv := NewServer(Options{
		Broker:          broker,
		ConfigFiles:     broker,
		Store:           st,
		JWTSecret:       strings.Repeat("d", 32),
		DiscoveryPolicy: &customPol,
	})
	defer srv.Close()

	if !srv.discoveryPolicy.AllowPrivate || srv.discoveryPolicy.AllowLoopback {
		t.Fatalf("opts.DiscoveryPolicy was not wired onto srv.discoveryPolicy: %+v", srv.discoveryPolicy)
	}
	r1 := srv.collectorsRegistry()
	r2 := srv.collectorsRegistry()
	if r1 == nil || r1 != r2 || r1.HTTPClient == nil || r1.HTTPClient != r2.HTTPClient {
		t.Fatalf("expected reusable collectorReg and HTTPClient across calls, got %p vs %p", r1, r2)
	}
	if !r1.Policy.AllowPrivate || r1.Policy.AllowLoopback {
		t.Fatalf("collectorReg did not receive opts.DiscoveryPolicy: %+v", r1.Policy)
	}

	adminTok, _, _ := seedTestUsers(t, srv, st)

	// 1. handleApplyConfigDraft returns RFC 7807 application/problem+json on 422 validation failure.
	badDraft, err := st.SaveConfigDraft(ctx, store.ConfigDraft{
		ID: "draft-bad-rfc7807", Title: "Broken", Author: "admin", Status: "draft",
		Changes: []store.ConfigDraftChange{{Path: "broken.cfg", Action: "upsert", Content: "define host { broken"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	applyRec := doAPIReq(srv.Handler(), http.MethodPost, "/api/v1/config/drafts/"+badDraft.ID+"/apply", adminTok, nil)
	if applyRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for broken draft apply, got %d %s", applyRec.Code, applyRec.Body.String())
	}
	if !strings.Contains(applyRec.Header().Get("Content-Type"), "application/problem+json") {
		t.Fatalf("expected application/problem+json on draft apply 422, got %q", applyRec.Header().Get("Content-Type"))
	}
	var prob ProblemDetails
	if err := json.Unmarshal(applyRec.Body.Bytes(), &prob); err != nil || prob.Code != "draft_validation_failed" || prob.Status != 422 || len(prob.Errors) == 0 {
		t.Fatalf("expected RFC 7807 ProblemDetails on draft apply 422, got %+v (%s)", prob, applyRec.Body.String())
	}

	// 2. handleRunSource returns RFC 7807 application/problem+json on 502 sync failure.
	runRec := doAPIReq(srv.Handler(), http.MethodPost, "/api/v1/sources/broken-src/run", adminTok, nil)
	if runRec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for failed collector sync, got %d %s", runRec.Code, runRec.Body.String())
	}
	if !strings.Contains(runRec.Header().Get("Content-Type"), "application/problem+json") {
		t.Fatalf("expected application/problem+json on run source 502, got %q", runRec.Header().Get("Content-Type"))
	}
	var srcProb ProblemDetails
	if err := json.Unmarshal(runRec.Body.Bytes(), &srcProb); err != nil || srcProb.Code != "collector_sync_failed" || srcProb.Status != 502 {
		t.Fatalf("expected RFC 7807 ProblemDetails on run source 502, got %+v (%s)", srcProb, runRec.Body.String())
	}
}

// Item 6: POST /api/v1/passive blocks can_submit_commands 0, showlog.cgi restricts RAW_EXTERNAL_COMMAND
// audit entries to admin, and withCGIRights handles AllHosts-only widening accurately.
func TestSecurity_PassiveCanSubmitZeroShowLogAuditAndAllHostsOnlyCGI(t *testing.T) {
	srv, st, br, tokens := setupContactScopeTestServer(t)
	ctx := context.Background()

	// 1. Contact with can_submit_commands 0 cannot submit passive checks via /api/v1/passive.
	no := false
	br.objs["contacts"] = []domain.Contact{
		{Name: "alice", Alias: "Alice", ContactGroups: []string{"team-a"}},
		{Name: "bob", Alias: "Bob", ContactGroups: []string{"team-b"}},
		{Name: "readonly_op", CanSubmitCommands: &no},
	}
	br.objs["hosts"] = []domain.Host{
		{Name: "host-a", Contacts: []string{"alice", "readonly_op"}},
		{Name: "host-a-grp", ContactGroups: []string{"team-a"}},
		{Name: "host-b", Contacts: []string{"bob"}},
	}
	roUser, err := st.CreateUser(ctx, store.User{Username: "ro_op", Role: "operator", ContactName: "readonly_op"})
	if err != nil {
		t.Fatal(err)
	}
	roTok, _, err := srv.issueSessionToken(ctx, roUser)
	if err != nil {
		t.Fatal(err)
	}
	passRec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/passive", roTok, map[string]any{
		"host_name": "host-a", "exit_code": 0, "output": "spoofed",
	})
	if passRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on /api/v1/passive for can_submit_commands=0 contact, got %d %s", passRec.Code, passRec.Body.String())
	}

	// 2. showlog.cgi restricts RAW_EXTERNAL_COMMAND audit entries to admin users.
	_ = st.AppendAudit(ctx, "admin", rawCommandAction, "host-b", mustJSON(map[string]any{
		"parsed_kind": "FORCE_CHECK",
		"command":     "SCHEDULE_FORCED_HOST_CHECK;host-b;1700000000",
	}))
	// Unscoped operator (op_global) has SystemInformation=true on showlog.cgi, but must NOT see audit commands!
	opLog := getPage(t, srv, tokens["op_global"], "showlog.cgi")
	if opLog.Code != http.StatusOK {
		t.Fatalf("op_global showlog.cgi failed: %d", opLog.Code)
	}
	if strings.Contains(opLog.Body.String(), "SCHEDULE_FORCED_HOST_CHECK;host-b") {
		t.Fatalf("showlog.cgi leaked RAW_EXTERNAL_COMMAND audit entry to non-admin operator")
	}
	adminLog := getPage(t, srv, tokens["admin"], "showlog.cgi")
	if adminLog.Code != http.StatusOK || !strings.Contains(adminLog.Body.String(), "SCHEDULE_FORCED_HOST_CHECK;host-b") {
		t.Fatalf("admin showlog.cgi did not show RAW_EXTERNAL_COMMAND audit entry: %d", adminLog.Code)
	}

	// 3. cgi.cfg authorized_for_all_hosts ONLY (without authorized_for_all_services):
	// reader sees host-b (down-b) in host pages/JSON, but does NOT see host-b/DB (crit-b) in service pages/JSON.
	addUser(t, st, "hostviewer", "viewer", "alice")
	cgiPath := filepath.Join(t.TempDir(), "cgi.cfg")
	if err := os.WriteFile(cgiPath, []byte("authorized_for_all_hosts=hostviewer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.cgiConfig.path = cgiPath
	reqBasic := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetBasicAuth("hostviewer", "secret-hostviewer")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	hostDetail := reqBasic("/nagios/cgi-bin/status.cgi?hostgroup=all&style=hostdetail")
	if hostDetail.Code != http.StatusOK || !strings.Contains(hostDetail.Body.String(), "down-b") {
		t.Fatalf("AllHosts-only viewer did not see host-b on hostdetail: %d", hostDetail.Code)
	}
	svcDetail := reqBasic("/nagios/cgi-bin/status.cgi")
	if svcDetail.Code != http.StatusOK || strings.Contains(svcDetail.Body.String(), "crit-b") || !strings.Contains(svcDetail.Body.String(), "crit-a") {
		t.Fatalf("AllHosts-only viewer saw unauthorized service host-b/DB or lost own service: %d", svcDetail.Code)
	}
	hostJSON := reqBasic("/cgi-bin/statusjson.cgi?query=hostlist")
	if hostJSON.Code != http.StatusOK || !strings.Contains(hostJSON.Body.String(), "host-b") {
		t.Fatalf("AllHosts-only viewer did not see host-b in statusjson hostlist: %d %s", hostJSON.Code, hostJSON.Body.String())
	}
	svcJSON := reqBasic("/cgi-bin/statusjson.cgi?query=servicelist")
	if svcJSON.Code != http.StatusOK || strings.Contains(svcJSON.Body.String(), `"DB"`) || !strings.Contains(svcJSON.Body.String(), `"HTTP"`) {
		t.Fatalf("AllHosts-only viewer leaked unauthorized service DB in statusjson servicelist: %d %s", svcJSON.Code, svcJSON.Body.String())
	}
}

type outOfOrderSaveBroker struct {
	lot4ConfigBroker
}

func (b *outOfOrderSaveBroker) SaveConfigFiles(ctx context.Context, req rpc.SaveConfigFilesRequest) (rpc.SaveConfigFilesResponse, error) {
	resp, err := b.lot4ConfigBroker.SaveConfigFiles(ctx, req)
	if err != nil {
		return resp, err
	}
	// Reverse order and append an extra synthesized path to verify handleApplyConfigDraft never panics or misindexes.
	for i, j := 0, len(resp.Files)-1; i < j; i, j = i+1, j-1 {
		resp.Files[i], resp.Files[j] = resp.Files[j], resp.Files[i]
	}
	resp.Files = append(resp.Files, rpc.SavedConfigFile{Path: "extra-generated.cfg", SHA256: "extra-sha"})
	return resp, nil
}

// Item 8: Saved Views authorization + fresh contactOf, Delegated Draft pending_review/schema/apply guard,
// Rollback revision ID oracle elimination, and SLA error propagation.
func TestSecurity_ViewsDraftsRollbackAndSLA(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	broker := &outOfOrderSaveBroker{}
	broker.savedFiles = map[string]string{
		"base.cfg": `
define timeperiod {
    timeperiod_name 24x7
    alias           24x7
    monday          00:00-24:00
}
define command {
    command_name    check_icmp
    command_line    builtin://check_icmp -H $HOSTADDRESS$
}
define contact {
    contact_name    alice-c
    contactgroups   team-web
}
define contact {
    contact_name    charlie-c
    contactgroups   team-db
}
define contactgroup {
    contactgroup_name team-web
    members           alice-c
}
define contactgroup {
    contactgroup_name team-db
    members           charlie-c
}
define host {
    name                linux-base
    register            0
    check_command       check_icmp
    check_interval      60s
    max_check_attempts  3
    check_period        24x7
    notification_period 24x7
}
define host {
    name                secret-db-tpl
    register            0
    check_command       check_icmp
    check_interval      60s
    max_check_attempts  3
    check_period        24x7
    notification_period 24x7
}
define contact {
    name                global-contact-tpl
    register            0
}
define host {
    use        secret-db-tpl
    host_name  db-01
    address    10.0.2.10
    contacts   charlie-c
}
`,
		"team-web.cfg": `
define host {
    use        linux-base
    host_name  web-01
    address    10.0.1.10
    contacts   alice-c
}
`,
	}

	// Provide compiled config objects matching the files so catalog/groups work.
	wrappedBroker := &lot2BrokerStub{
		stubEnterpriseBroker: stubEnterpriseBroker{savedFiles: broker.savedFiles},
		objects: map[string]any{
			"hash": "item8",
			"contacts": []map[string]any{
				{"name": "alice-c", "contact_groups": []string{"team-web"}},
				{"name": "charlie-c", "contact_groups": []string{"team-db"}},
			},
			"contact_groups": []map[string]any{
				{"name": "team-web", "members": []string{"alice-c"}},
				{"name": "team-db", "members": []string{"charlie-c"}},
			},
			"hosts": []map[string]any{
				{"name": "web-01", "contacts": []string{"alice-c"}, "sla_target": 99.9},
				{"name": "db-01", "contacts": []string{"charlie-c"}},
			},
		},
	}

	srv := NewServer(Options{
		Broker:      wrappedBroker,
		ConfigFiles: broker,
		Store:       st,
		JWTSecret:   strings.Repeat("v", 32),
	})
	defer srv.Close()

	adminU, _ := st.CreateUser(ctx, store.User{Username: "admin", Role: "admin"})
	aliceOp, _ := st.CreateUser(ctx, store.User{Username: "alice", Role: "operator", ContactName: "alice-c", CanManageConfig: true})
	aliceViewer, _ := st.CreateUser(ctx, store.User{Username: "alice_v", Role: "viewer", ContactName: "alice-c"})
	adminTok, _, _ := srv.Auth().IssueToken(adminU)
	aliceOpTok, _, _ := srv.Auth().IssueToken(aliceOp)
	aliceViewerTok, _, _ := srv.Auth().IssueToken(aliceViewer)

	// --- 8a. Saved Views authorization & fresh contactOf ---
	// Non-admin cannot create share_scope: "all".
	if rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/views", aliceOpTok, map[string]any{
		"name": "Global Hijack", "kind": "portal", "share_scope": "all",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin share_scope=all, got %d %s", rec.Code, rec.Body.String())
	}
	// Non-admin cannot share with a group they do not belong to (team-db).
	if rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/views", aliceOpTok, map[string]any{
		"name": "Cross-Team Spam", "kind": "portal", "share_scope": "groups", "share_groups": []string{"team-web", "team-db"},
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-member share_groups, got %d %s", rec.Code, rec.Body.String())
	}
	// Viewer cannot set default_for_team=true.
	if rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/views", aliceViewerTok, map[string]any{
		"name": "Viewer Default", "kind": "portal", "share_scope": "groups", "share_groups": []string{"team-web"}, "default_for_team": true,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer setting default_for_team=true, got %d %s", rec.Code, rec.Body.String())
	}
	// Fresh contact lookup via s.contactOf: create a team-web view, then reassign aliceViewer's contact in DB
	// without re-issuing JWT; aliceViewer must immediately lose access to team-web's group view!
	vCreate := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/views", aliceOpTok, map[string]any{
		"name": "Team Web View", "kind": "portal", "share_scope": "groups", "share_groups": []string{"team-web"},
	})
	if vCreate.Code != http.StatusCreated {
		t.Fatalf("create team-web view failed: %d %s", vCreate.Code, vCreate.Body.String())
	}
	var tv store.SavedView
	_ = json.Unmarshal(vCreate.Body.Bytes(), &tv)
	if rec := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/views/"+tv.ID, aliceViewerTok, nil); rec.Code != http.StatusOK {
		t.Fatalf("expected team-web viewer to access team-web view before reassignment, got %d", rec.Code)
	}
	if _, err := st.SetUserContactName(ctx, aliceViewer.ID, "charlie-c"); err != nil {
		t.Fatal(err)
	}
	if rec := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/views/"+tv.ID, aliceViewerTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected stale JWT ContactName to be ignored in favor of DB contactOf (403), got %d", rec.Code)
	}

	// --- 8b. Delegated Config Drafts: object-schema scoping, no self-apply of pending_review, out-of-order SaveConfigFiles ---
	schemaRec := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/config/object-schema", aliceOpTok, nil)
	if schemaRec.Code != http.StatusOK {
		t.Fatalf("delegated object-schema failed: %d %s", schemaRec.Code, schemaRec.Body.String())
	}
	schemaBody := schemaRec.Body.String()
	if !strings.Contains(schemaBody, "linux-base") || !strings.Contains(schemaBody, "alice-c") || !strings.Contains(schemaBody, "team-web") {
		t.Fatalf("delegated object-schema missing in-scope items: %s", schemaBody)
	}
	for _, forbidden := range []string{"secret-db-tpl", "global-contact-tpl", "charlie-c", "team-db"} {
		if strings.Contains(schemaBody, forbidden) {
			t.Fatalf("delegated object-schema leaked out-of-scope item %q: %s", forbidden, schemaBody)
		}
	}

	// Delegated user creates, submits (pending_review), then tries to self-apply -> 403!
	draftRec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/config/drafts", aliceOpTok, map[string]any{
		"title": "Add web-02",
		"changes": []map[string]any{
			{"path": "team-web.cfg", "action": "upsert", "content": broker.savedFiles["team-web.cfg"] + "\ndefine host {\n use linux-base\n host_name web-02\n address 10.0.1.11\n contacts alice-c\n}\n"},
			{"path": "team-web-extra.cfg", "action": "upsert", "content": "define host {\n use linux-base\n host_name web-03\n address 10.0.1.12\n contacts alice-c\n}\n"},
		},
	})
	if draftRec.Code != http.StatusCreated {
		t.Fatalf("create draft failed: %d %s", draftRec.Code, draftRec.Body.String())
	}
	var d store.ConfigDraft
	_ = json.Unmarshal(draftRec.Body.Bytes(), &d)

	if subRec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/config/drafts/"+d.ID+"/submit", aliceOpTok, nil); subRec.Code != http.StatusOK {
		t.Fatalf("submit draft failed: %d %s", subRec.Code, subRec.Body.String())
	}
	if selfApply := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/config/drafts/"+d.ID+"/apply", aliceOpTok, nil); selfApply.Code != http.StatusForbidden {
		t.Fatalf("delegated non-admin self-applied pending_review draft: got %d (%s), want 403", selfApply.Code, selfApply.Body.String())
	}
	// Admin applies the draft even when broker returns resp.Files out-of-order and longer than req.Changes (no panic!).
	if adminApply := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/config/drafts/"+d.ID+"/apply", adminTok, nil); adminApply.Code != http.StatusOK {
		t.Fatalf("admin apply with out-of-order SaveConfigFiles failed: %d %s", adminApply.Code, adminApply.Body.String())
	}

	// --- 8c. Rollback revision ID existence oracle eliminated for delegated editors ---
	savedRev, err := st.SaveConfigRevision(ctx, domain.ConfigRevision{
		Path: "base.cfg", Content: broker.savedFiles["base.cfg"], Author: "admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	rbMissing := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/config/revisions/999999/rollback", aliceOpTok, nil)
	rbForbidden := doAuthedJSON(t, srv, http.MethodPost, fmt.Sprintf("/api/v1/config/revisions/%d/rollback", savedRev.ID), aliceOpTok, map[string]string{
		"expected_sha256": "wrong-sha-probe",
	})
	if rbMissing.Code != http.StatusForbidden || rbForbidden.Code != http.StatusForbidden {
		t.Fatalf("expected uniform 403 on missing & out-of-scope rollback, got missing=%d forbidden=%d", rbMissing.Code, rbForbidden.Code)
	}
	var pMiss, pForb ProblemDetails
	_ = json.Unmarshal(rbMissing.Body.Bytes(), &pMiss)
	_ = json.Unmarshal(rbForbidden.Body.Bytes(), &pForb)
	if pMiss.Code != pForb.Code || pMiss.Detail != pForb.Detail {
		t.Fatalf("rollback existence oracle: missing=(%q,%q) vs out-of-scope=(%q,%q)", pMiss.Code, pMiss.Detail, pForb.Code, pForb.Detail)
	}

	// --- 8d. SLA compliance propagates store errors instead of silently swallowing aErr ---
	failSt := &slaFailingStore{Store: st}
	slaSrv := NewServer(Options{
		Broker:    wrappedBroker,
		Store:     failSt,
		JWTSecret: strings.Repeat("s", 32),
	})
	defer slaSrv.Close()
	slaTok, _, _ := slaSrv.Auth().IssueToken(adminU)
	failSt.failHistory = true
	slaRec := doAuthedJSON(t, slaSrv, http.MethodGet, "/api/v1/reports/sla-compliance", slaTok, nil)
	if slaRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when SLA compliance store fails, got %d %s", slaRec.Code, slaRec.Body.String())
	}
}

type slaFailingStore struct {
	*memory.Store
	failHistory bool
}

func (s *slaFailingStore) EachStateChange(ctx context.Context, f store.HistoryFilter, fn func(*domain.StateHistoryEntry) error) error {
	if s.failHistory {
		return errors.New("history db failure")
	}
	return s.Store.EachStateChange(ctx, f, fn)
}

func (s *slaFailingStore) LastStateChanges(ctx context.Context, f store.HistoryFilter, before time.Time) ([]domain.StateHistoryEntry, error) {
	if s.failHistory {
		return nil, errors.New("history db failure")
	}
	return s.Store.LastStateChanges(ctx, f, before)
}
