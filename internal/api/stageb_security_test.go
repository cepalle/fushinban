// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/netguard"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestStageB_ViewerRedactionAndAuditLockdown(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	now := time.Now().UTC()

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name:         "db-01",
		State:        domain.HostUp,
		CheckCommand: "check_pg!postgres!TopSecretPgPwd",
		EventHandler: "restart_pg!AdminPass",
		CustomVars: map[string]string{
			"_ENV":        "prod",
			"_DB_PASS":    "UltraSecret!",
			"_WEBHOOK":    "https://hooks.example/secret-token",
			"$USER2$":     "macro-secret",
			"_SNMP_TOKEN": "tok-123",
			"_CONN_URL":   "postgres://app:urlpw@db/prod",
		},
		UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName:     "db-01",
		Description:  "PG",
		State:        domain.ServiceOK,
		CheckCommand: "check_sql!-a user:pw123",
		EventHandler: "notify_ops!secret",
		CustomVars: map[string]string{
			"_API_KEY": "key-xyz",
			"_NOTE":    "Basic dXNlcjpwYXNz",
		},
		UpdatedAt: now,
	})
	_ = st.AppendAudit(ctx, "admin", "CREATE_USER", "bob", json.RawMessage(`{}`))

	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      strings.Repeat("v", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	adminTok, opTok, viewerTok := seedTestUsers(t, srv, st)
	h := srv.Handler()

	// 1. GET /api/v1/history?type=audit requires admin (403 for viewer and operator).
	for _, tc := range []struct {
		name string
		tok  string
	}{
		{"viewer", viewerTok},
		{"operator", opTok},
	} {
		rec := doAPIReq(h, http.MethodGet, "/api/v1/history?type=audit", tc.tok, nil)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for %s audit query, got %d %s", tc.name, rec.Code, rec.Body.String())
		}
	}
	adminAudit := doAPIReq(h, http.MethodGet, "/api/v1/history?type=audit", adminTok, nil)
	if adminAudit.Code != http.StatusOK || !strings.Contains(adminAudit.Body.String(), "CREATE_USER") {
		t.Fatalf("expected 200 audit log for admin, got %d %s", adminAudit.Code, adminAudit.Body.String())
	}

	// 2. Viewer receives redacted check_command, event_handler, and custom_vars on hosts & services.
	leaks := []string{"TopSecretPgPwd", "AdminPass", "UltraSecret!", "hooks.example/secret-token", "macro-secret", "tok-123", "urlpw", "pw123", "key-xyz", "dXNlcjpwYXNz"}
	for _, path := range []string{
		"/api/v1/hosts",
		"/api/v1/hosts/db-01",
		"/api/v1/services",
		"/api/v1/services/db-01/PG",
	} {
		rec := doAPIReq(h, http.MethodGet, path, viewerTok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("viewer GET %s failed: %d %s", path, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		for _, secret := range leaks {
			if strings.Contains(body, secret) {
				t.Fatalf("viewer GET %s leaked secret %q in body: %s", path, secret, body)
			}
		}
		if !strings.Contains(body, "[REDACTED]") {
			t.Fatalf("expected [REDACTED] markers in viewer GET %s: %s", path, body)
		}
	}
	// Operator secret boundary matches /api/v1/config (!isAdmin): secrets in custom_vars, $USERn$,
	// check_command, and event_handler are redacted, while command names and non-secret vars remain visible.
	for _, path := range []string{
		"/api/v1/hosts",
		"/api/v1/hosts/db-01",
		"/api/v1/services",
		"/api/v1/services/db-01/PG",
	} {
		opRec := doAPIReq(h, http.MethodGet, path, opTok, nil)
		if opRec.Code != http.StatusOK {
			t.Fatalf("operator GET %s failed: %d %s", path, opRec.Code, opRec.Body.String())
		}
		opBody := opRec.Body.String()
		for _, secret := range leaks {
			if strings.Contains(opBody, secret) {
				t.Fatalf("operator GET %s leaked secret %q in body: %s", path, secret, opBody)
			}
		}
		if !strings.Contains(opBody, "[REDACTED]") {
			t.Fatalf("expected [REDACTED] markers in operator GET %s: %s", path, opBody)
		}
	}
	opHost := doAPIReq(h, http.MethodGet, "/api/v1/hosts/db-01", opTok, nil)
	if !strings.Contains(opHost.Body.String(), `"check_command":"check_pg![REDACTED]![REDACTED]"`) || !strings.Contains(opHost.Body.String(), `"_ENV":"prod"`) {
		t.Fatalf("expected operator to retain command name and non-secret _ENV, got %s", opHost.Body.String())
	}
	// Admin retains full unredacted host check_command, event_handler, and custom_vars.
	adminHost := doAPIReq(h, http.MethodGet, "/api/v1/hosts/db-01", adminTok, nil)
	if adminHost.Code != http.StatusOK || !strings.Contains(adminHost.Body.String(), "TopSecretPgPwd") || !strings.Contains(adminHost.Body.String(), "UltraSecret!") {
		t.Fatalf("expected admin to retain unredacted host secrets, got %d %s", adminHost.Code, adminHost.Body.String())
	}

	// 3. Livestatus redacts secrets for viewer AND operator (and blocks filter oracle for both).
	lsViewer := doAPIReq(h, http.MethodPost, "/api/v1/livestatus", viewerTok, map[string]string{
		"query": "GET hosts\nColumns: name check_command event_handler\n",
	})
	if lsViewer.Code != http.StatusOK || strings.Contains(lsViewer.Body.String(), "TopSecretPgPwd") || !strings.Contains(lsViewer.Body.String(), "[REDACTED]") {
		t.Fatalf("expected viewer livestatus redaction, got %d %s", lsViewer.Code, lsViewer.Body.String())
	}
	lsOracle := doAPIReq(h, http.MethodPost, "/api/v1/livestatus", viewerTok, map[string]string{
		"query": "GET hosts\nColumns: name\nFilter: check_command ~ TopSecretPgPwd\n",
	})
	if lsOracle.Code != http.StatusOK || !strings.Contains(lsOracle.Body.String(), `"count":0`) {
		t.Fatalf("expected viewer livestatus blind oracle blocked (count=0), got %d %s", lsOracle.Code, lsOracle.Body.String())
	}
	// Operator Livestatus enforces the same non-admin secret boundary and blocks filter oracles.
	lsOp := doAPIReq(h, http.MethodPost, "/api/v1/livestatus", opTok, map[string]string{
		"query": "GET hosts\nColumns: name check_command event_handler custom_variables\n",
	})
	if lsOp.Code != http.StatusOK || !strings.Contains(lsOp.Body.String(), "check_pg![REDACTED]![REDACTED]") || !strings.Contains(lsOp.Body.String(), `"_ENV":"prod"`) {
		t.Fatalf("expected operator livestatus to redact secrets while keeping command name & _ENV, got %d %s", lsOp.Code, lsOp.Body.String())
	}
	for _, secret := range []string{"TopSecretPgPwd", "AdminPass", "UltraSecret!", "macro-secret", "tok-123", "urlpw"} {
		if strings.Contains(lsOp.Body.String(), secret) {
			t.Fatalf("operator livestatus leaked secret %q: %s", secret, lsOp.Body.String())
		}
	}
	lsOpOracle := doAPIReq(h, http.MethodPost, "/api/v1/livestatus", opTok, map[string]string{
		"query": "GET hosts\nColumns: name\nFilter: check_command ~ TopSecretPgPwd\n",
	})
	if lsOpOracle.Code != http.StatusOK || !strings.Contains(lsOpOracle.Body.String(), `"count":0`) {
		t.Fatalf("expected operator livestatus blind oracle blocked (count=0), got %d %s", lsOpOracle.Code, lsOpOracle.Body.String())
	}
	lsAdmin := doAPIReq(h, http.MethodPost, "/api/v1/livestatus", adminTok, map[string]string{
		"query": "GET hosts\nColumns: name check_command\n",
	})
	if lsAdmin.Code != http.StatusOK || !strings.Contains(lsAdmin.Body.String(), "TopSecretPgPwd") {
		t.Fatalf("expected admin livestatus unredacted, got %d %s", lsAdmin.Code, lsAdmin.Body.String())
	}

	// 4. SSE stream redacts viewer & operator secrets while leaving admin frames intact (same hub/event concurrently).
	ts := httptest.NewServer(h)
	defer ts.Close()
	openSSE := func(tok string) (*bufio.Reader, func()) {
		rCtx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(rCtx, http.MethodGet, ts.URL+"/api/v1/stream", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := ts.Client().Do(req)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		br := bufio.NewReader(resp.Body)
		// Drain initial retry/connected frames.
		deadline := time.Now().Add(2 * time.Second)
		var hdr strings.Builder
		for time.Now().Before(deadline) {
			line, rErr := br.ReadString('\n')
			hdr.WriteString(line)
			if strings.Contains(hdr.String(), "event: connected") && line == "\n" {
				break
			}
			if rErr != nil {
				break
			}
		}
		return br, func() {
			cancel()
			_ = resp.Body.Close()
		}
	}
	readSSEUpdate := func(br *bufio.Reader) string {
		var buf strings.Builder
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			line, rErr := br.ReadString('\n')
			buf.WriteString(line)
			if strings.Contains(buf.String(), "event: update") && strings.Contains(buf.String(), "db-01") {
				return buf.String()
			}
			if rErr != nil {
				break
			}
		}
		t.Fatalf("timed out waiting for SSE event; got:\n%s", buf.String())
		return ""
	}
	vBR, vClose := openSSE(viewerTok)
	defer vClose()
	opBR, opClose := openSSE(opTok)
	defer opClose()
	admBR, admClose := openSSE(adminTok)
	defer admClose()
	srv.sseHub.Record(domain.StreamEvent{
		Type:   "host_status",
		Source: "s1",
		Data:   json.RawMessage(`{"name":"db-01","output":"OK latency=12ms","check_command":"check_pg!u!SseSecret","event_handler":"ev!EvSecret","custom_vars":{"_API_KEY":"sse-key","$USER2$":"sse-macro","_ENV":"prod"}}`),
	})
	vSSE := readSSEUpdate(vBR)
	for _, secret := range []string{"SseSecret", "EvSecret", "sse-key", "sse-macro"} {
		if strings.Contains(vSSE, secret) {
			t.Fatalf("viewer SSE leaked %q:\n%s", secret, vSSE)
		}
	}
	if !strings.Contains(vSSE, `"_ENV":"prod"`) || !strings.Contains(vSSE, `"check_command":"[REDACTED]"`) {
		t.Fatalf("expected non-secret env preserved and full check_command redacted in viewer SSE:\n%s", vSSE)
	}
	opSSE := readSSEUpdate(opBR)
	for _, secret := range []string{"SseSecret", "EvSecret", "sse-key", "sse-macro"} {
		if strings.Contains(opSSE, secret) {
			t.Fatalf("operator SSE leaked %q:\n%s", secret, opSSE)
		}
	}
	if !strings.Contains(opSSE, `"check_command":"check_pg![REDACTED]![REDACTED]"`) || !strings.Contains(opSSE, `"_ENV":"prod"`) || !strings.Contains(opSSE, `"output":"OK latency=12ms"`) {
		t.Fatalf("expected operator SSE to redact secrets while keeping command name, _ENV, and output:\n%s", opSSE)
	}
	admSSE := readSSEUpdate(admBR)
	if !strings.Contains(admSSE, "SseSecret") || !strings.Contains(admSSE, "sse-macro") {
		t.Fatalf("admin SSE should remain unredacted (ring buffer must not mutate):\n%s", admSSE)
	}
}

func TestStageB_RedactConfigValueHardening(t *testing.T) {
	type customStruct struct {
		Host        string `json:"host"`
		Author      string `json:"author"`
		Passive     bool   `json:"passive_checks_enabled"`
		Community   string `json:"snmp_community"`
		DBPwd       string `json:"db_pwd"`
		WebhookURL  string `json:"webhook_url"`
		AccessKey   string `json:"aws_access_key"`
		PrivateKey  string `json:"private_key"`
		APIKey      string `json:"api_key"`
		HTTPAuth    string `json:"http_auth"`
		Pass        string `json:"smtp_pass"`
		CommandLine string `json:"command_line"`
		CheckCmd    string `json:"check_command"`
		SNMPLine    string `json:"snmp_line"`
		HeaderLine  string `json:"header_line"`
		BasicLine   string `json:"basic_line"`
	}

	input := map[string]any{
		"structs": []customStruct{{
			Host:        "web-01",
			Author:      "alice",
			Passive:     true,
			Community:   "public-comm",
			DBPwd:       "pwd-secret",
			WebhookURL:  "https://hooks.slack.com/secret",
			AccessKey:   "AKIAIOSFODNN7EXAMPLE",
			PrivateKey:  "-----BEGIN PRIVATE KEY-----",
			APIKey:      "apikey-1234",
			HTTPAuth:    "user:authsecret",
			Pass:        "smtppass",
			CommandLine: "check_http -a admin:basicpw -c 500",
			CheckCmd:    "check_pg!user!bangsecret",
			SNMPLine:    "check_snmp -C commStr -A authStr -X privStr -c 90",
			HeaderLine:  "curl -H 'X-API-Key: headersecret'",
			BasicLine:   "Authorization: Basic dXNlcjpzZWNyZXQ=",
		}},
	}

	redacted := redactConfigValue("", input)
	raw, err := json.Marshal(redacted)
	if err != nil {
		t.Fatal(err)
	}
	out := string(raw)
	for _, secret := range []string{
		"public-comm", "pwd-secret", "hooks.slack.com/secret", "AKIAIOSFODNN7EXAMPLE",
		"BEGIN PRIVATE KEY", "apikey-1234", "authsecret", "smtppass", "basicpw",
		"bangsecret", "commStr", "authStr", "privStr", "headersecret", "dXNlcjpzZWNyZXQ=",
	} {
		if strings.Contains(out, secret) {
			t.Fatalf("redactConfigValue leaked %q in %s", secret, out)
		}
	}
	for _, keep := range []string{"alice", `"passive_checks_enabled":true`, "-c 500", "-c 90", "check_pg![REDACTED]![REDACTED]"} {
		if !strings.Contains(out, keep) {
			t.Fatalf("redactConfigValue stripped non-secret %q in %s", keep, out)
		}
	}
}

func TestStageB_LogoutRevocationHeartbeatAndHASSE(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      strings.Repeat("h", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	srv.sseHeartbeatInterval = 30 * time.Millisecond
	adminTok, _, viewerTok := seedTestUsers(t, srv, st)
	h := srv.Handler()

	// 1. Logout bumps token version (immediately revoking old token) and writes LOGOUT audit.
	outRec := doAPIReq(h, http.MethodPost, "/api/v1/auth/logout", viewerTok, nil)
	if outRec.Code != http.StatusOK {
		t.Fatalf("logout failed: %d %s", outRec.Code, outRec.Body.String())
	}
	if rec := doAPIReq(h, http.MethodGet, "/api/v1/auth/me", viewerTok, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout revoked token version, got %d", rec.Code)
	}
	audits, _ := st.ListAudit(ctx, store.HistoryFilter{Limit: 20})
	foundLogout := false
	for _, a := range audits {
		if a.Action == "LOGOUT" && a.Actor == "viewer1" {
			foundLogout = true
		}
	}
	if !foundLogout {
		t.Fatalf("expected LOGOUT audit entry for viewer1, got %+v", audits)
	}
	// Unauthenticated logout still clears cookie cleanly with 200.
	unauthOut := doAPIReq(h, http.MethodPost, "/api/v1/auth/logout", "", nil)
	if unauthOut.Code != http.StatusOK {
		t.Fatalf("expected 200 on unauthenticated logout, got %d", unauthOut.Code)
	}

	// 2. Heartbeat re-verifies token version and emits session_expired on revocation.
	ts := httptest.NewServer(h)
	defer ts.Close()
	sCtx, sCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer sCancel()
	req, _ := http.NewRequestWithContext(sCtx, http.MethodGet, ts.URL+"/api/v1/stream", nil)
	req.Header.Set("Authorization", "Bearer "+adminTok)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(resp.Body)
	_, _ = br.ReadString('\n') // retry
	_, _ = br.ReadString('\n') // event: connected
	_, _ = br.ReadString('\n') // data
	_, _ = br.ReadString('\n') // blank
	if err := st.BumpUserTokenVersion(ctx, 1); err != nil {
		t.Fatal(err)
	}
	var tail strings.Builder
	for {
		line, rErr := br.ReadString('\n')
		tail.WriteString(line)
		if strings.Contains(tail.String(), "token_revoked") || rErr != nil {
			break
		}
	}
	_ = resp.Body.Close()
	if !strings.Contains(tail.String(), "event: session_expired") || !strings.Contains(tail.String(), "token_revoked") {
		t.Fatalf("expected heartbeat revocation session_expired, got:\n%s", tail.String())
	}

	// 3. Multi-Broker HA SSE: cross-instance prefix, legacy unprefixed ID, and gapEpoch resync.
	id1 := srv.sseHub.Record(domain.StreamEvent{Type: "host_status", Source: "s1", Data: json.RawMessage(`{}`)})
	if _, need, reason, _, _ := srv.sseHub.Replay("otherinst:" + fmt.Sprint(id1)); !need || reason != "instance_mismatch" {
		t.Fatalf("expected instance_mismatch resync, got need=%v reason=%q", need, reason)
	}
	if _, need, reason, _, _ := srv.sseHub.Replay(fmt.Sprint(id1)); !need || reason != "invalid_last_event_id" {
		t.Fatalf("expected invalid_last_event_id resync, got need=%v reason=%q", need, reason)
	}
	// Brief zero-client window (e.g., single user pressing F5) keeps replay alive without subscription_gap.
	_, unsub, errStr := srv.sseHub.Subscribe("u1", false)
	if errStr != "" {
		t.Fatal(errStr)
	}
	unsub()
	srv.sseHub.Record(domain.StreamEvent{Type: "host_status", Source: "s1", Data: json.RawMessage(`{}`)})
	replayed, need, reason, _, _ := srv.sseHub.Replay(srv.sseHub.formatEventID(id1))
	if need || reason != "" || len(replayed) != 1 {
		t.Fatalf("expected seamless replay across zero-client window, got need=%v reason=%q count=%d", need, reason, len(replayed))
	}
}

type recordingSSETicketStore struct {
	mu      sync.Mutex
	tickets map[string]store.SSETicket
}

func (r *recordingSSETicketStore) SaveSSETicket(_ context.Context, ticketHash string, t store.SSETicket) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tickets == nil {
		r.tickets = make(map[string]store.SSETicket)
	}
	r.tickets[ticketHash] = t
	return nil
}

func (r *recordingSSETicketStore) ConsumeSSETicket(_ context.Context, ticketHash string) (store.SSETicket, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.tickets[ticketHash]
	delete(r.tickets, ticketHash)
	return t, ok, nil
}

func TestStageB_SSETicketPersistenceAndHMACFallback(t *testing.T) {
	ctx := context.Background()
	claims := &Claims{Sub: 7, Username: "alice", Role: "viewer", TokenVersion: 3, Exp: time.Now().UTC().Add(time.Hour).Unix()}

	// 1. AuthSecurityStore-backed ticket stores SHA-256 hash (never raw token) and persists SessionExp.
	recStore := &recordingSSETicketStore{}
	ts := &sseTicketStore{secStore: recStore, hmacSecret: []byte(strings.Repeat("k", 32)), now: func() time.Time { return time.Now().UTC() }, consumed: map[string]time.Time{}}
	rawTok, _, err := ts.Issue(ctx, claims)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(rawTok))
	wantHash := hex.EncodeToString(sum[:])
	recStore.mu.Lock()
	_, hasRaw := recStore.tickets[rawTok]
	savedTicket, hasHash := recStore.tickets[wantHash]
	recStore.mu.Unlock()
	if hasRaw || !hasHash || savedTicket.SessionExp.Unix() != claims.Exp {
		t.Fatalf("expected hashed ticket %q with SessionExp=%d (raw=%v hash=%v got=%+v)", wantHash, claims.Exp, hasRaw, hasHash, savedTicket)
	}
	got, ok := ts.Consume(ctx, rawTok)
	if !ok || got.Username != "alice" || got.TokenVersion != 3 || got.Exp != claims.Exp {
		t.Fatalf("unexpected consumed HA ticket claims: ok=%v claims=%+v", ok, got)
	}
	if _, again := ts.Consume(ctx, rawTok); again {
		t.Fatal("expected HA ticket to be single-use")
	}

	// 2. Stateless HMAC fallback when no AuthSecurityStore is wired.
	now := time.Now().UTC()
	fb := newSSETicketStore(nil, []byte(strings.Repeat("s", 32)), func() time.Time { return now })
	hmacTok, _, err := fb.Issue(ctx, claims)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hmacTok, "v1.") {
		t.Fatalf("expected v1 HMAC ticket, got %q", hmacTok)
	}
	if _, ok := fb.Consume(ctx, hmacTok+"x"); ok {
		t.Fatal("expected tampered HMAC ticket rejected")
	}
	gotFB, ok := fb.Consume(ctx, hmacTok)
	if !ok || gotFB.Username != "alice" || gotFB.Exp != claims.Exp {
		t.Fatalf("unexpected consumed HMAC ticket claims: ok=%v claims=%+v", ok, gotFB)
	}
	if _, again := fb.Consume(ctx, hmacTok); again {
		t.Fatal("expected HMAC ticket single-use")
	}
	expTok, _, err := fb.Issue(ctx, claims)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(sseTicketTTL + time.Second)
	if _, ok := fb.Consume(ctx, expTok); ok {
		t.Fatal("expected expired HMAC ticket rejected")
	}
}

type failingTVStore struct {
	*memory.Store
	fail bool
}

func (f *failingTVStore) GetUserTokenVersion(ctx context.Context, userID int64) (int64, error) {
	if f.fail {
		return 0, errors.New("db unreachable")
	}
	return f.Store.GetUserTokenVersion(ctx, userID)
}

func TestStageB_OIDCHardeningPasswordsCSRFIPv6AndRequestID(t *testing.T) {
	ctx := context.Background()

	// 1. OIDCConfig.AllowedCIDRs permits 127.0.0.1/32 under netguard.
	if _, err := netguard.ParseCIDRs("127.0.0.1/32"); err != nil {
		t.Fatal(err)
	}
	idp := newMockOIDCIdP(t, "oidc-secret")
	baseStore := memory.New()
	tvStore := &failingTVStore{Store: baseStore}
	auth := NewAuthManager(strings.Repeat("o", 32), time.Hour)
	if err := auth.SeedDefaultAdmin(ctx, baseStore, "admin", "adminpass"); err != nil {
		t.Fatal(err)
	}

	// AllowFormPost sets SameSite=None; Secure on state cookie AND AllowedCIDRs lets netguard reach 127.0.0.1 mock IdP.
	formPostProv := NewOIDCProvider(OIDCConfig{
		IssuerURL:         idp.server.URL,
		ClientID:          "shinken-web",
		ClientSecret:      "oidc-secret",
		RedirectURL:       "https://shinken.local/api/v1/auth/oidc/callback",
		AllowInsecureHTTP: true,
		AllowFormPost:     true,
		AllowedCIDRs:      []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
	}, tvStore, auth, nil)
	fpRec := httptest.NewRecorder()
	formPostProv.HandleLogin(fpRec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/login", nil))
	if fpRec.Code != http.StatusFound {
		t.Fatalf("expected 302 from AllowFormPost login via AllowedCIDRs, got %d %s", fpRec.Code, fpRec.Body.String())
	}
	var fpCookie *http.Cookie
	for _, c := range fpRec.Result().Cookies() {
		if c.Name == OIDCStateCookieName {
			fpCookie = c
		}
	}
	if fpCookie == nil || fpCookie.SameSite != http.SameSiteNoneMode || !fpCookie.Secure {
		t.Fatalf("expected SameSite=None; Secure for AllowFormPost, got %+v", fpCookie)
	}

	provider := NewOIDCProvider(OIDCConfig{
		IssuerURL:         idp.server.URL,
		ClientID:          "shinken-web",
		ClientSecret:      "oidc-secret",
		RedirectURL:       "https://shinken.local/api/v1/auth/oidc/callback",
		AllowInsecureHTTP: true,
		AllowedCIDRs:      []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
	}, tvStore, auth, nil)

	state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)

	// Empty sub claim rejected.
	idp.registerCode("code-empty-sub", challenge)
	idp.mu.Lock()
	idp.nextClaims = map[string]any{
		"iss": idp.server.URL, "sub": "   ", "aud": "shinken-web",
		"exp": time.Now().UTC().Add(5 * time.Minute).Unix(), "nonce": nonce,
	}
	idp.mu.Unlock()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-empty-sub&state="+url.QueryEscape(state), nil)
	req.AddCookie(stateCookie)
	provider.HandleCallback(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for empty sub claim, got %d %s", rec.Code, rec.Body.String())
	}

	// 60s nbf clock skew allowed; GetUserTokenVersion failure fails closed with 500.
	state2, challenge2, nonce2, stateCookie2 := startLoginAndExtractAuthParams(t, provider)
	idp.registerCode("code-nbf-skew", challenge2)
	idp.mu.Lock()
	idp.nextClaims = map[string]any{
		"iss": idp.server.URL, "sub": "oidc-sub-skew", "aud": "shinken-web",
		"nbf":                time.Now().UTC().Add(30 * time.Second).Unix(),
		"exp":                time.Now().UTC().Add(5 * time.Minute).Unix(),
		"nonce":              nonce2,
		"preferred_username": "oidcuser",
	}
	idp.mu.Unlock()
	tvStore.fail = true
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-nbf-skew&state="+url.QueryEscape(state2), nil)
	req2.AddCookie(stateCookie2)
	provider.HandleCallback(rec2, req2)
	if rec2.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 fail-closed on GetUserTokenVersion error, got %d %s", rec2.Code, rec2.Body.String())
	}
	tvStore.fail = false

	// Forced JWKS refresh cooldown (>=10s) prevents IdP DoS on bogus kids.
	provider.cacheMu.Lock()
	provider.lastJWKSFetch = time.Time{}
	provider.cacheMu.Unlock()
	idp.mu.Lock()
	beforeHits := idp.jwksHits
	idp.mu.Unlock()
	if _, err := provider.getJWKS(ctx, idp.server.URL+"/jwks.json", true); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.getJWKS(ctx, idp.server.URL+"/jwks.json", true); err != nil {
		t.Fatal(err)
	}
	idp.mu.Lock()
	afterHits := idp.jwksHits
	idp.mu.Unlock()
	if afterHits-beforeHits != 1 {
		t.Fatalf("expected forced JWKS refresh cooldown to coalesce calls to 1 HTTP hit, got %d", afterHits-beforeHits)
	}

	// Strict discovery issuer mismatch rejected.
	mismatchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 "https://other.issuer.example",
			"authorization_endpoint": "https://other.issuer.example/auth",
			"token_endpoint":         "https://other.issuer.example/token",
		})
	}))
	defer mismatchSrv.Close()
	badIssProv := NewOIDCProvider(OIDCConfig{
		IssuerURL: mismatchSrv.URL, ClientID: "c", RedirectURL: "https://app/cb",
		AllowInsecureHTTP: true, HTTPClient: mismatchSrv.Client(),
	}, baseStore, auth, nil)
	if _, err := badIssProv.getDiscovery(ctx); err == nil {
		t.Fatal("expected discovery issuer mismatch to fail")
	}

	// 2. Password bounds (8..72 bytes), OIDC user password change forbidden, X-Forwarded-Host CSRF, Request-ID propagation.
	srv := NewServer(Options{
		Store:          baseStore,
		JWTSecret:      strings.Repeat("a", 32),
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	adminTok, _, _ := seedTestUsers(t, srv, baseStore)
	h := srv.Handler()

	if rec := doAPIReq(h, http.MethodPost, "/api/v1/users", adminTok, map[string]string{
		"username": "tooShort", "password": "1234567", "role": "viewer",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for 7-byte password, got %d", rec.Code)
	}
	if rec := doAPIReq(h, http.MethodPost, "/api/v1/users", adminTok, map[string]string{
		"username": "tooLong", "password": strings.Repeat("p", 73), "role": "viewer",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for 73-byte password, got %d", rec.Code)
	}
	if rec := doAPIReq(h, http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"username": "admin", "password": strings.Repeat("p", 80),
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for >72-byte login password, got %d", rec.Code)
	}
	oidcUser, _ := baseStore.GetUserByUsername(ctx, "oidcuser")
	if oidcUser == nil {
		t.Fatal("expected oidcuser created earlier")
	}
	if rec := doAPIReq(h, http.MethodPut, fmt.Sprintf("/api/v1/users/%d", oidcUser.ID), adminTok, map[string]string{
		"password": "ValidPassword123",
	}); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 forbidding password set on OIDC user, got %d %s", rec.Code, rec.Body.String())
	}

	// X-Forwarded-Host (rightmost hop) + X-Forwarded-Proto honored from trusted proxy in verifyCookieCSRF.
	csrfReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	csrfReq.Host = "internal-broker:8090"
	csrfReq.RemoteAddr = "10.1.2.3:4567"
	csrfReq.Header.Set("X-Forwarded-Proto", "https")
	csrfReq.Header.Set("X-Forwarded-Host", "spoofed.evil.example, monitor.corp.example")
	csrfReq.Header.Set("Origin", "https://monitor.corp.example")
	if err := srv.verifyCookieCSRF(csrfReq); err != nil {
		t.Fatalf("expected trusted rightmost X-Forwarded-Host to satisfy CSRF check, got: %v", err)
	}

	// IPv6 /64 prefix rate-limit normalization.
	rl := NewRateLimiter(1, time.Minute)
	if ok, _ := rl.Allow("2001:db8:1:2::1"); !ok {
		t.Fatal("first IPv6 request in /64 should be allowed")
	}
	if ok, _ := rl.Allow("2001:db8:1:2::ffff"); ok {
		t.Fatal("second IPv6 request in same /64 should be rate-limited")
	}
	if ok, _ := rl.Allow("2001:db8:1:3::1"); !ok {
		t.Fatal("request from different IPv6 /64 should be allowed")
	}

	// X-Request-ID propagates into rpc.RequestIDFromContext.
	var seenRPCReqID atomic.Value
	srv.mux.HandleFunc("GET /__reqid_probe", func(w http.ResponseWriter, r *http.Request) {
		seenRPCReqID.Store(rpc.RequestIDFromContext(r.Context()))
		w.WriteHeader(http.StatusOK)
	})
	probeReq := httptest.NewRequest(http.MethodGet, "/__reqid_probe", nil)
	probeReq.Header.Set(rpc.RequestIDHeader, "trace-req-42")
	probeRec := httptest.NewRecorder()
	h.ServeHTTP(probeRec, probeReq)
	if got, _ := seenRPCReqID.Load().(string); got != "trace-req-42" {
		t.Fatalf("expected rpc.RequestIDFromContext=trace-req-42, got %q", got)
	}

	// Rate limits active on /config/validate, /config/migrate, /auth/session, /impact-graph.
	rlSrv := NewServer(Options{Store: baseStore, JWTSecret: strings.Repeat("r", 32), OIDC: &OIDCConfig{}})
	rlSrv.configLimiter = NewRateLimiter(1, time.Minute)
	rlSrv.sessionLimiter = NewRateLimiter(1, time.Minute)
	rlSrv.impactLimiter = NewRateLimiter(1, time.Minute)
	rlSrv.mux = http.NewServeMux()
	rlSrv.routes()
	rlH := rlSrv.Handler()
	if rec := doAPIReq(rlH, http.MethodGet, "/api/v1/auth/session", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("session 1st expected 200, got %d", rec.Code)
	}
	if rec := doAPIReq(rlH, http.MethodGet, "/api/v1/auth/session", "", nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("session 2nd expected 429, got %d", rec.Code)
	}
	rlTok := loginForToken(t, rlH, "admin", "adminpass")
	if rec := doAPIReq(rlH, http.MethodPost, "/api/v1/config/validate", rlTok, map[string]string{"content": ""}); rec.Code != http.StatusOK {
		t.Fatalf("validate 1st expected 200, got %d", rec.Code)
	}
	if rec := doAPIReq(rlH, http.MethodPost, "/api/v1/config/migrate", rlTok, map[string]string{"content": "x"}); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("migrate after validate limit expected 429, got %d", rec.Code)
	}
	if rec := doAPIReq(rlH, http.MethodGet, "/api/v1/impact-graph", rlTok, nil); rec.Code != http.StatusOK {
		t.Fatalf("impact-graph 1st expected 200, got %d", rec.Code)
	}
	if rec := doAPIReq(rlH, http.MethodGet, "/api/v1/impact-graph", rlTok, nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("impact-graph 2nd expected 429, got %d", rec.Code)
	}
}

type shaConfigBroker struct {
	*mockConfigFileBroker
	lastDelAuthor string
	lastDelSHA    string
	saveErr       error
	delErr        error
}

func (s *shaConfigBroker) SaveConfigFile(ctx context.Context, req rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error) {
	if s.saveErr != nil {
		return rpc.SaveConfigFileResponse{OK: false}, s.saveErr
	}
	return s.mockConfigFileBroker.SaveConfigFile(ctx, req)
}

func (s *shaConfigBroker) DeleteConfigFileExpected(_ context.Context, relPath, author, expectedSHA256 string) error {
	s.lastDelAuthor = author
	s.lastDelSHA = expectedSHA256
	if s.delErr != nil {
		return s.delErr
	}
	return s.DeleteConfigFile(context.Background(), relPath)
}

type contactsBroker struct {
	*stubBroker
}

func TestStageB_KeysetContactsConfigStatusAndPerfdata(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	now := time.Now().UTC()
	for i := range 5 {
		_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectHost, HostName: fmt.Sprintf("h-%d", i),
			State: "DOWN", OccurredAt: now.Add(time.Duration(i) * time.Minute),
		})
	}
	cf := &shaConfigBroker{
		mockConfigFileBroker: newMockConfigFileBroker(map[string]string{
			"extra.cfg": "define host { host_name extra\n address 10.0.0.9\n }",
		}),
	}
	brk := &contactsBroker{stubBroker: &stubBroker{
		cfgObjs: map[string]any{
			"contacts": []any{
				map[string]any{"contact_name": "zoe", "email": "zoe@secret.example"},
				map[string]any{"contact_name": "alice", "email": "alice@secret.example"},
				map[string]any{"contact_name": "alice"},
			},
		},
	}}
	srv := NewServer(Options{
		Broker:         brk,
		ConfigFiles:    cf,
		Store:          st,
		JWTSecret:      strings.Repeat("q", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	adminTok, _, viewerTok := seedTestUsers(t, srv, st)
	h := srv.Handler()

	// 1. Keyset history pagination returns X-Next-Cursor and envelope next_cursor; invalid cursor -> 400.
	h1 := doAPIReq(h, http.MethodGet, "/api/v1/history?limit=2", viewerTok, nil)
	cur := h1.Header().Get("X-Next-Cursor")
	if h1.Code != http.StatusOK || cur == "" {
		t.Fatalf("expected X-Next-Cursor on history page 1, got code=%d cur=%q", h1.Code, cur)
	}
	h2 := doAPIReq(h, http.MethodGet, "/api/v1/history?limit=2&envelope=true&cursor="+url.QueryEscape(cur), viewerTok, nil)
	if h2.Code != http.StatusOK || !strings.Contains(h2.Body.String(), `"next_cursor"`) {
		t.Fatalf("expected envelope next_cursor on history page 2, got %d %s", h2.Code, h2.Body.String())
	}
	if badCur := doAPIReq(h, http.MethodGet, "/api/v1/history?cursor=not-a-valid-cursor", viewerTok, nil); badCur.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid history cursor, got %d", badCur.Code)
	}

	// 2. GET /api/v1/config/contacts returns sorted contact names only (no emails).
	cRec := doAPIReq(h, http.MethodGet, "/api/v1/config/contacts", viewerTok, nil)
	if cRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/config/contacts failed: %d %s", cRec.Code, cRec.Body.String())
	}
	if strings.Contains(cRec.Body.String(), "secret.example") {
		t.Fatalf("contacts endpoint leaked email: %s", cRec.Body.String())
	}
	var names []string
	if err := json.Unmarshal(cRec.Body.Bytes(), &names); err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0] != "alice" || names[1] != "zoe" {
		t.Fatalf("expected [alice zoe], got %+v", names)
	}

	// 3. Invalid perfdata timestamps return 400.
	if rec := doAPIReq(h, http.MethodGet, "/api/v1/perfdata?host=h-1&metric=rta&from=bogus", viewerTok, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid from timestamp, got %d", rec.Code)
	}
	if rec := doAPIReq(h, http.MethodGet, "/api/v1/perfdata?host=h-1&metric=rta&to=not-rfc3339", viewerTok, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid to timestamp, got %d", rec.Code)
	}
	future := now.Add(time.Hour).Format(time.RFC3339)
	past := now.Add(-time.Hour).Format(time.RFC3339)
	if rec := doAPIReq(h, http.MethodGet, "/api/v1/perfdata?host=h-1&metric=rta&from="+url.QueryEscape(future)+"&to="+url.QueryEscape(past), viewerTok, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when to < from, got %d", rec.Code)
	}

	// 4. Structured *rpc.HTTPError status codes preserved from Arbiter (403 read-only, 409 SHA, 422 structured issues, 502 transport).
	cf.saveErr = &rpc.HTTPError{StatusCode: http.StatusForbidden, Method: "PUT", URL: "http://arb:7770/rpc/files", Body: `{"error":"config is read-only","code":"read_only"}`}
	if rec := doAPIReq(h, http.MethodPut, "/api/v1/config/file", adminTok, map[string]string{"path": "extra.cfg", "content": "x"}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 read-only from PUT, got %d %s", rec.Code, rec.Body.String())
	}
	cf.saveErr = &rpc.HTTPError{StatusCode: http.StatusConflict, Method: "PUT", URL: "http://arb:7770/rpc/files", Body: `{"error":"sha mismatch","code":"sha256_mismatch"}`}
	if rec := doAPIReq(h, http.MethodPut, "/api/v1/config/file", adminTok, map[string]string{"path": "extra.cfg", "content": "x"}); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict from PUT, got %d %s", rec.Code, rec.Body.String())
	}
	verrBody, _ := json.Marshal(rpc.ValidationErrorResponse{
		Error: "arbiter rejected",
		Code:  "validation_failed",
		Issues: []config.ValidationIssue{{
			Severity: "error", Object: "host:db", File: "hosts.cfg", Line: 12, Message: "missing contact",
		}},
	})
	cf.saveErr = &rpc.HTTPError{StatusCode: http.StatusUnprocessableEntity, Method: "PUT", URL: "http://arb:7770/rpc/files", Body: string(verrBody)}
	rec422 := doAPIReq(h, http.MethodPut, "/api/v1/config/file", adminTok, map[string]string{"path": "extra.cfg", "content": "define host {}"})
	var p422 ProblemDetails
	_ = json.Unmarshal(rec422.Body.Bytes(), &p422)
	if rec422.Code != http.StatusUnprocessableEntity || len(p422.Errors) != 1 || p422.Errors[0].File != "hosts.cfg" || p422.Errors[0].Line != 12 {
		t.Fatalf("expected Arbiter ValidationIssue preserved (not ValidateText), got %d %+v", rec422.Code, p422)
	}
	cf.saveErr = errors.New("dial tcp 10.0.0.1:7770: connection refused")
	if rec := doAPIReq(h, http.MethodPut, "/api/v1/config/file", adminTok, map[string]string{"path": "extra.cfg", "content": "x"}); rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on transport failure, got %d %s", rec.Code, rec.Body.String())
	}
	cf.saveErr = nil

	// 5. DELETE /api/v1/config/file honors expected_sha256 & forwards to DeleteConfigFileExpected.
	entry, _ := cf.GetConfigFile(ctx, "extra.cfg")
	if rec := doAPIReq(h, http.MethodDelete, "/api/v1/config/file?path=extra.cfg&expected_sha256=wrong", adminTok, nil); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on DELETE expected_sha256 mismatch, got %d", rec.Code)
	}
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/config/file?path=extra.cfg", nil)
	delReq.Header.Set("Authorization", "Bearer "+adminTok)
	delReq.Header.Set("If-Match", `"`+entry.SHA256+`"`)
	delRec := httptest.NewRecorder()
	h.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK || cf.lastDelAuthor != "admin" || cf.lastDelSHA != entry.SHA256 {
		t.Fatalf("expected DELETE forwarded with author/sha (%q,%q), got code=%d author=%q sha=%q", "admin", entry.SHA256, delRec.Code, cf.lastDelAuthor, cf.lastDelSHA)
	}
}
