// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bufio"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

type blockingOverviewStore struct {
	*memory.Store
	started chan struct{}
	release chan struct{}
	once    sync.Once
	calls   atomic.Int32
}

func (b *blockingOverviewStore) GetOverview(ctx context.Context) (store.OverviewStats, error) {
	b.calls.Add(1)
	b.once.Do(func() { close(b.started) })
	select {
	case <-b.release:
		return b.Store.GetOverview(ctx)
	case <-ctx.Done():
		return store.OverviewStats{}, ctx.Err()
	}
}

func TestWave3_SingleflightCallerCancelDoesNotPoisonSibling(t *testing.T) {
	base := memory.New()
	st := &blockingOverviewStore{
		Store:   base,
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	srv := NewServer(Options{
		Store:     st,
		JWTSecret: strings.Repeat("s", 32),
		OIDC:      &OIDCConfig{},
	})

	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2 := context.Background()

	err1Ch := make(chan error, 1)
	go func() {
		_, err := srv.getOverviewSingleflight(ctx1)
		err1Ch <- err
	}()
	<-st.started

	entered2 := make(chan struct{})
	err2Ch := make(chan error, 1)
	go func() {
		close(entered2)
		_, err := srv.getOverviewSingleflight(ctx2)
		err2Ch <- err
	}()
	<-entered2
	runtime.Gosched()

	// Cancel caller 1; sibling caller 2 must still succeed cleanly.
	cancel1()
	if err := <-err1Ch; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected caller 1 context.Canceled, got %v", err)
	}
	close(st.release)
	if err := <-err2Ch; err != nil {
		t.Fatalf("expected sibling caller 2 to succeed without poisoning, got %v", err)
	}
	if st.calls.Load() != 1 {
		t.Fatalf("expected 1 coalesced store call, got %d", st.calls.Load())
	}
}

func TestWave3_SSETicketSessionExpEnforcedOnDBBackedStream(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      strings.Repeat("t", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	if err := srv.Auth().SeedDefaultAdmin(ctx, st, "admin", "adminpass"); err != nil {
		t.Fatal(err)
	}
	ver, err := st.GetUserTokenVersion(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Use +2s so Unix() second-boundary truncation always leaves >1s for the
	// initial HTTP handshake before the SSE stream terminates with session_expired.
	shortClaims := &Claims{
		Sub:          1,
		Username:     "admin",
		Role:         "admin",
		TokenVersion: ver,
		Exp:          time.Now().UTC().Add(2 * time.Second).Unix(),
	}
	ticket, _, err := srv.sseTickets.Issue(ctx, shortClaims)
	if err != nil {
		t.Fatal(err)
	}

	rCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(rCtx, http.MethodGet, ts.URL+"/api/v1/stream?ticket="+url.QueryEscape(ticket), nil)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.Header.Get("Connection") != "" {
		t.Fatalf("expected no Connection header on SSE (HTTP/2 incompatible), got %q", resp.Header.Get("Connection"))
	}
	if !strings.Contains(string(body), "event: session_expired") {
		t.Fatalf("expected DB-backed SSE ticket with SessionExp to terminate with session_expired, got:\n%s", string(body))
	}
}

func TestWave3_RateLimiterLRUMoveToFrontAndXFFNoRealIPFallback(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	rl := NewRateLimiterWithClock(1, time.Minute, func() time.Time { return now })
	rl.maxBuckets = rateLimiterShards * 2
	rl.maxPerShard = 2

	// Pick 3 keys that collide into the same shard.
	target := "198.51.100.1"
	targetShard := rl.shardFor(target)
	var peers []string
	for i := 2; len(peers) < 2 && i < 10000; i++ {
		cand := fmt.Sprintf("198.51.%d.%d", i/250, i%250+1)
		if rl.shardFor(cand) == targetShard {
			peers = append(peers, cand)
		}
	}
	if len(peers) < 2 {
		t.Fatal("failed to find colliding IPs for LRU test")
	}

	if ok, _ := rl.Allow(target); !ok {
		t.Fatal("target initial hit should pass")
	}
	if ok, _ := rl.Allow(peers[0]); !ok {
		t.Fatal("peer0 initial hit should pass")
	}
	// Hit target again (denied): MoveToFront must promote target ahead of peer0.
	if ok, _ := rl.Allow(target); ok {
		t.Fatal("target second hit should be denied")
	}
	// Inserting peer1 must evict peer0 (LRU), NOT hot target!
	if ok, _ := rl.Allow(peers[1]); !ok {
		t.Fatal("peer1 initial hit should pass")
	}
	if ok, _ := rl.Allow(target); ok {
		t.Fatal("hot target was evicted under IP flood; LRU MoveToFront broken")
	}

	// XFF present with only invalid tokens must NOT fall back to X-Real-IP.
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	req.Header.Add("X-Forwarded-For", "garbage")
	req.Header.Add("X-Forwarded-For", "also-bad")
	req.Header.Set("X-Real-IP", "203.0.113.55")
	if got := ClientIPWithTrustedProxies(req, trusted); got != "10.0.0.1" {
		t.Fatalf("expected RemoteAddr 10.0.0.1 (no X-Real-IP fallback when XFF present), got %q", got)
	}
	// Multiple X-Forwarded-For header lines are joined and walked right-to-left.
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.RemoteAddr = "10.0.0.1:1234"
	req2.Header.Add("X-Forwarded-For", "198.51.100.9")
	req2.Header.Add("X-Forwarded-For", "203.0.113.42, 10.0.0.2")
	if got := ClientIPWithTrustedProxies(req2, trusted); got != "203.0.113.42" {
		t.Fatalf("expected 203.0.113.42 from joined X-Forwarded-For headers, got %q", got)
	}
}

func TestWave3_CSRFSchemeCORSPrecheckAndHostCookie(t *testing.T) {
	st := memory.New()
	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      strings.Repeat("c", 32),
		CORSOrigins:    []string{"https://console.corp.example"},
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	_ = srv.Auth().SeedDefaultAdmin(context.Background(), st, "admin", "adminpass")

	// 1. Scheme mismatch (http Origin against https request) MUST be rejected.
	schemeMismatch := httptest.NewRequest(http.MethodPost, "https://fushinban.local/api/v1/auth/logout", nil)
	schemeMismatch.Header.Set("Origin", "http://fushinban.local")
	if err := srv.verifyCookieCSRF(schemeMismatch); err == nil {
		t.Fatal("expected CSRF rejection on scheme mismatch (http vs https)")
	}

	// 2. Explicit CORS origin evaluated BEFORE Sec-Fetch-Site: cross-site.
	corsCross := httptest.NewRequest(http.MethodPost, "https://fushinban.local/api/v1/auth/logout", nil)
	corsCross.Header.Set("Origin", "https://console.corp.example")
	corsCross.Header.Set("Sec-Fetch-Site", "cross-site")
	if err := srv.verifyCookieCSRF(corsCross); err != nil {
		t.Fatalf("expected explicit CORS origin to bypass Sec-Fetch-Site rejection, got %v", err)
	}

	// 3. Disallowed Origin with Sec-Fetch-Site: cross-site still rejected.
	evilCross := httptest.NewRequest(http.MethodPost, "https://fushinban.local/api/v1/auth/logout", nil)
	evilCross.Header.Set("Origin", "https://evil.example")
	evilCross.Header.Set("Sec-Fetch-Site", "cross-site")
	if err := srv.verifyCookieCSRF(evilCross); err == nil {
		t.Fatal("expected CSRF rejection for disallowed cross-site origin")
	}

	// 4. Rightmost hop of X-Forwarded-Host is authoritative.
	xfhReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	xfhReq.RemoteAddr = "10.0.0.5:1234"
	xfhReq.Header.Set("X-Forwarded-Proto", "https")
	xfhReq.Header.Set("X-Forwarded-Host", "evil.example, app.corp.example")
	xfhReq.Header.Set("Origin", "https://evil.example")
	if err := srv.verifyCookieCSRF(xfhReq); err == nil {
		t.Fatal("expected spoofed leftmost X-Forwarded-Host to be rejected")
	}
	xfhReq.Header.Set("Origin", "https://app.corp.example")
	if err := srv.verifyCookieCSRF(xfhReq); err != nil {
		t.Fatalf("expected rightmost X-Forwarded-Host to be accepted, got %v", err)
	}

	// 5. HTTPS login sets __Host-fushinban_session + Cache-Control: no-store, and extractAuthToken prefers it.
	loginReq := httptest.NewRequest(http.MethodPost, "https://fushinban.local/api/v1/auth/login", strings.NewReader(`{"username":"admin","password":"adminpass"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.TLS = &tls.ConnectionState{}
	loginRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK || loginRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected 200 with Cache-Control: no-store, got %d cc=%q", loginRec.Code, loginRec.Header().Get("Cache-Control"))
	}
	var hostCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == HostSessionCookieName {
			hostCookie = c
		}
	}
	if hostCookie == nil || !hostCookie.Secure || !hostCookie.HttpOnly || hostCookie.Path != "/" {
		t.Fatalf("expected %s cookie on HTTPS login, got %+v", HostSessionCookieName, loginRec.Result().Cookies())
	}

	extractReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	extractReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "legacy-tok"})
	extractReq.AddCookie(&http.Cookie{Name: HostSessionCookieName, Value: "host-tok"})
	if tok, src := extractAuthToken(extractReq); tok != "host-tok" || src != authSourceCookie {
		t.Fatalf("expected %s preferred over %s, got tok=%q src=%v", HostSessionCookieName, SessionCookieName, tok, src)
	}

	// 6. CORS exposes headers and allows Last-Event-ID, X-Metrics-Token, traceparent.
	corsRec := httptest.NewRecorder()
	corsReq := httptest.NewRequest(http.MethodOptions, "/api/v1/hosts", nil)
	corsReq.Header.Set("Origin", "https://console.corp.example")
	srv.Handler().ServeHTTP(corsRec, corsReq)
	expose := corsRec.Header().Get("Access-Control-Expose-Headers")
	allow := corsRec.Header().Get("Access-Control-Allow-Headers")
	for _, want := range []string{"X-Request-ID", "X-Total-Count", "X-Next-Cursor", "ETag", "Retry-After"} {
		if !strings.Contains(expose, want) {
			t.Fatalf("Access-Control-Expose-Headers missing %q: %q", want, expose)
		}
	}
	for _, want := range []string{"Last-Event-ID", "X-Metrics-Token", "traceparent"} {
		if !strings.Contains(allow, want) {
			t.Fatalf("Access-Control-Allow-Headers missing %q: %q", want, allow)
		}
	}
}

func TestWave3_JWTKeyRotationAndTokenVersionDefaultAndDBError503(t *testing.T) {
	oldSecret := strings.Repeat("1", 32)
	newSecret := strings.Repeat("2", 32)

	oldMgr := NewAuthManager(oldSecret, time.Hour)
	tok, _, err := oldMgr.IssueToken(&store.User{ID: 42, Username: "alice", Role: "viewer"})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := oldMgr.VerifyToken(tok)
	if err != nil || claims.TokenVersion != 1 {
		t.Fatalf("expected IssueToken to default TokenVersion=1, got claims=%+v err=%v", claims, err)
	}

	newMgr := NewAuthManager(newSecret, time.Hour)
	if _, err := newMgr.VerifyToken(tok); err == nil {
		t.Fatal("expected old token rejected before configuring PreviousSecret")
	}
	newMgr.SetPreviousSecret(oldSecret)
	if _, err := newMgr.VerifyToken(tok); err != nil {
		t.Fatalf("expected old token accepted with PreviousSecret rotation, got %v", err)
	}

	// verifyTokenVersion transient DB error returns 503 (NOT 401 token_revoked).
	base := memory.New()
	tv := &failingTVStore{Store: base}
	srv := NewServer(Options{Store: tv, JWTSecret: newSecret, OIDC: &OIDCConfig{}})
	adminTok, _, _ := seedTestUsers(t, srv, base)
	tv.fail = true
	rec := doAPIReq(srv.Handler(), http.MethodGet, "/api/v1/auth/me", adminTok, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on transient DB error in verifyTokenVersion, got %d %s", rec.Code, rec.Body.String())
	}
	tv.fail = false
	if rec := doAPIReq(srv.Handler(), http.MethodGet, "/api/v1/auth/me", adminTok, nil); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 after DB recovers, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestWave3_RedactionFailClosedWebhooksSNMPAndQuotedKV(t *testing.T) {
	// 1. Fail-closed on corrupt JSON (and secret redaction on valid JSON string data).
	corrupt := []byte(`{"not-valid-json": "SuperSecretValue"`)
	out := redactStreamEventJSON(corrupt)
	if strings.Contains(string(out), "SuperSecretValue") || !strings.Contains(string(out), `"redacted":true`) {
		t.Fatalf("expected fail-closed redacted envelope, got %s", string(out))
	}
	corruptData := []byte(`{"type":"host_status","source":"s1","data":{not-valid-json}}`)
	out2 := redactStreamEventJSON(corruptData)
	if strings.Contains(string(out2), "not-valid-json") || !strings.Contains(string(out2), `"redacted":true`) {
		t.Fatalf("expected fail-closed redacted envelope on bad nested data, got %s", string(out2))
	}
	stringData := []byte(`{"type":"host_status","source":"s1","data":"password=InnerStringSecret"}`)
	out3 := redactStreamEventJSON(stringData)
	if strings.Contains(string(out3), "InnerStringSecret") || !strings.Contains(string(out3), "[REDACTED]") {
		t.Fatalf("expected secret redacted in valid JSON string data, got %s", string(out3))
	}

	// 2. Quoted KV with spaces, SNMPv3 flags, OAuth flags, webhook URLs.
	raw := strings.Join([]string{
		`password="my secret with spaces"`,
		`check_snmp --authpasswd authS3cret --privpassword privS3cret --client-secret cliS3cret --access-token tokS3cret`,
		`https://hooks.slack.com/services/T00/B00/SlackTok`,
		`https://discord.com/api/webhooks/123456/DiscordTok`,
		`https://contoso.webhook.office.com/webhookb2/TeamsTok`,
		`https://events.pagerduty.com/v2/enqueue/PDTok`,
		`https://example.org/webhooks/GenTok`,
	}, " ")
	redacted := redactSecretString(raw)
	for _, secret := range []string{
		"my secret with spaces", "authS3cret", "privS3cret", "cliS3cret", "tokS3cret",
		"SlackTok", "DiscordTok", "TeamsTok", "PDTok", "GenTok",
	} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("redactSecretString leaked %q in: %s", secret, redacted)
		}
	}

	// 3. Viewer redaction on overview.top_impacts, problems, history, and host Output/NotesURL/ActionURL.
	ctx := context.Background()
	st := memory.New()
	now := time.Now().UTC()
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "db-sec", State: domain.HostDown, StateType: domain.StateHard, IsProblem: true,
		Output:      "CRITICAL password=\"space secret!\"",
		LongOutput:  "token=LongSecret",
		PerfdataRaw: "key=val client_secret=PerfSecret",
		NotesURL:    "https://hooks.slack.com/services/T1/B1/NotesSecret",
		ActionURL:   "https://user:ActionSecret@ops.local/run",
		UpdatedAt:   now,
	})
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectHost, HostName: "db-sec", State: "DOWN",
		Output: "DOWN --authpassword HistSecret", OccurredAt: now,
	})
	_ = st.AppendNotification(ctx, domain.NotificationLogEntry{
		ObjectType: domain.ObjectHost, HostName: "db-sec", ContactName: "oncall",
		CommandName: "notify_slack!SlackCmdSecret", Output: "sent https://discord.com/api/webhooks/1/NotifSecret", OccurredAt: now,
	})
	srv := NewServer(Options{Store: st, JWTSecret: strings.Repeat("r", 32), LoginRateLimit: NewRateLimiter(100, time.Minute), OIDC: &OIDCConfig{}})
	adminTok, _, viewerTok := seedTestUsers(t, srv, st)
	h := srv.Handler()

	for _, path := range []string{"/api/v1/overview", "/api/v1/problems", "/api/v1/hosts/db-sec", "/api/v1/history?type=state", "/api/v1/history?type=notification"} {
		rec := doAPIReq(h, http.MethodGet, path, viewerTok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d %s", path, rec.Code, rec.Body.String())
		}
		for _, secret := range []string{"space secret!", "LongSecret", "PerfSecret", "NotesSecret", "ActionSecret", "HistSecret", "SlackCmdSecret", "NotifSecret"} {
			if strings.Contains(rec.Body.String(), secret) {
				t.Fatalf("viewer GET %s leaked %q in %s", path, secret, rec.Body.String())
			}
		}
	}
	// Concurrent/subsequent admin call must still see unredacted overview.
	adminOv := doAPIReq(h, http.MethodGet, "/api/v1/overview", adminTok, nil)
	if !strings.Contains(adminOv.Body.String(), "space secret!") {
		t.Fatalf("admin overview was mutated/redacted by viewer call: %s", adminOv.Body.String())
	}
}

func TestWave3_MaxBytes413CrossModeCursorHistoryPassiveAndRevisions(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	now := time.Now().UTC()
	for i := range 5 {
		_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: fmt.Sprintf("h-%02d", i), State: domain.HostUp, UpdatedAt: now})
		_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{ObjectType: domain.ObjectHost, HostName: fmt.Sprintf("h-%02d", i), State: "UP", OccurredAt: now.Add(time.Duration(i) * time.Minute)})
	}
	brk := &stubBroker{}
	srv := NewServer(Options{Broker: brk, Store: st, JWTSecret: strings.Repeat("m", 32), LoginRateLimit: NewRateLimiter(100, time.Minute), OIDC: &OIDCConfig{}})
	adminTok, opTok, viewerTok := seedTestUsers(t, srv, st)
	h := srv.Handler()

	// 1. Oversized JSON body -> 413 payload_too_large.
	huge := `{"query":"` + strings.Repeat("a", maxAPIRequestBodyBytes+1024) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/livestatus", strings.NewReader(huge))
	req.Header.Set("Authorization", "Bearer "+viewerTok)
	req.Header.Set("Content-Type", "application/json")
	rec413 := httptest.NewRecorder()
	h.ServeHTTP(rec413, req)
	if rec413.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 payload_too_large, got %d %s", rec413.Code, rec413.Body.String())
	}

	// 2. Offset mode on keyset-capable store does NOT emit incompatible o:<offset> cursor.
	offRec := doAPIReq(h, http.MethodGet, "/api/v1/hosts?offset=0&limit=2", viewerTok, nil)
	if offRec.Code != http.StatusOK || offRec.Header().Get("X-Next-Cursor") != "" {
		t.Fatalf("expected no X-Next-Cursor in offset mode on keyset store, got code=%d cursor=%q", offRec.Code, offRec.Header().Get("X-Next-Cursor"))
	}
	// Passing a legacy o:2 cursor is still accepted cleanly without 400.
	legacyCur := encodeCursor(2)
	legRec := doAPIReq(h, http.MethodGet, "/api/v1/hosts?limit=2&cursor="+url.QueryEscape(legacyCur), viewerTok, nil)
	if legRec.Code != http.StatusOK {
		t.Fatalf("expected legacy o: cursor accepted cleanly, got %d %s", legRec.Code, legRec.Body.String())
	}

	// 3. History offset mode supports ?envelope=true.
	histEnv := doAPIReq(h, http.MethodGet, "/api/v1/history?offset=0&limit=2&envelope=true", viewerTok, nil)
	if histEnv.Code != http.StatusOK || !strings.Contains(histEnv.Body.String(), `"items"`) || !strings.Contains(histEnv.Body.String(), `"limit":2`) {
		t.Fatalf("expected history offset envelope response, got %d %s", histEnv.Code, histEnv.Body.String())
	}

	// 4. Config revisions limit rejects non-positive/non-numeric with 400.
	if rec := doAPIReq(h, http.MethodGet, "/api/v1/config/revisions?limit=0", adminTok, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for limit=0 on config/revisions, got %d", rec.Code)
	}
	if rec := doAPIReq(h, http.MethodGet, "/api/v1/config/revisions?limit=abc", adminTok, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for limit=abc on config/revisions, got %d", rec.Code)
	}

	// 5. Passive check validates exit_code in [0..3] and non-empty output.
	if rec := doAPIReq(h, http.MethodPost, "/api/v1/passive", opTok, map[string]any{"host_name": "h-00", "exit_code": 4, "output": "bad"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for exit_code=4, got %d", rec.Code)
	}
	if rec := doAPIReq(h, http.MethodPost, "/api/v1/passive", opTok, map[string]any{"host_name": "h-00", "exit_code": 0, "output": "   "}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty output, got %d", rec.Code)
	}
	if rec := doAPIReq(h, http.MethodPost, "/api/v1/passive", opTok, map[string]any{"host_name": "h-00", "exit_code": 2, "output": "CRIT"}); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid passive check, got %d %s", rec.Code, rec.Body.String())
	}

	// 6. Nil-store Server returns 503 cleanly instead of panicking.
	nilSrv := NewServer(Options{JWTSecret: strings.Repeat("n", 32), OIDC: &OIDCConfig{}})
	if rec := doAPIReq(nilSrv.Handler(), http.MethodGet, "/metrics", "", nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on nil-store /metrics, got %d", rec.Code)
	}
	if rec := doAPIReq(nilSrv.Handler(), http.MethodPost, "/api/v1/auth/login", "", map[string]string{"username": "a", "password": "b"}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on nil-store /login, got %d", rec.Code)
	}
}

func TestWave3_SSEPerfdataExcludedAndSlowConsumerResyncAndMetrics(t *testing.T) {
	st := memory.New()
	_ = st.UpsertDaemon(context.Background(), domain.DaemonInfo{
		Name: "sched-1", Role: domain.RoleScheduler, Healthy: true,
		Stats: domain.DaemonStats{ChecksExecuted: 42, Errors: 3},
	})
	srv := NewServer(Options{Store: st, JWTSecret: strings.Repeat("p", 32), OIDC: &OIDCConfig{}})
	_, _, viewerTok := seedTestUsers(t, srv, st)

	// 1. Perfdata floods must NOT evict state events from the 4096-entry state replay ring.
	id1 := srv.sseHub.Record(domain.StreamEvent{Type: string(domain.BrokHostStatus), Source: "s1", Data: json.RawMessage(`{"name":"h1"}`)})
	for range sseRingCapacity + 100 {
		if pid := srv.sseHub.Record(domain.StreamEvent{Type: string(domain.BrokPerfdata), Source: "s1", Data: json.RawMessage(`{"m":"cpu"}`)}); pid != 0 {
			t.Fatalf("expected perfdata excluded from state ring (id=0), got %d", pid)
		}
	}
	id2 := srv.sseHub.Record(domain.StreamEvent{Type: string(domain.BrokServiceStatus), Source: "s1", Data: json.RawMessage(`{"name":"s1"}`)})
	replayed, need, reason, _, _ := srv.sseHub.Replay(srv.sseHub.formatEventID(id1))
	if need || reason != "" || len(replayed) != 1 || replayed[0].ID != id2 {
		t.Fatalf("perfdata flood evicted state event: need=%v reason=%q replayed=%d", need, reason, len(replayed))
	}

	// 2. Slow consumer overflow marks needsResync, increments DroppedClients, and emits event: resync.
	slowCli, unsubSlow, errStr := srv.sseHub.Subscribe("slow-user", false)
	if errStr != "" {
		t.Fatal(errStr)
	}
	beforeDrops := srv.sseHub.DroppedClients()
	for range cap(slowCli.ch) + 1 {
		srv.sseHub.Record(domain.StreamEvent{Type: string(domain.BrokHostStatus), Source: "s1", Data: json.RawMessage(`{}`)})
	}
	if !slowCli.needsResync.Load() || srv.sseHub.DroppedClients() <= beforeDrops {
		unsubSlow()
		t.Fatalf("expected slow consumer overflow to set needsResync and increment drops (needsResync=%v before=%d after=%d)", slowCli.needsResync.Load(), beforeDrops, srv.sseHub.DroppedClients())
	}
	unsubSlow()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	rCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(rCtx, http.MethodGet, ts.URL+"/api/v1/stream", nil)
	req.Header.Set("Authorization", "Bearer "+viewerTok)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(resp.Body)
	for {
		line, rErr := br.ReadString('\n')
		if strings.Contains(line, "connected") || rErr != nil {
			break
		}
	}
	// Signal slow-consumer resync deterministically on the live stream client.
	srv.sseHub.mu.Lock()
	for cli := range srv.sseHub.clients {
		cli.needsResync.Store(true)
		select {
		case cli.resyncCh <- struct{}{}:
		default:
		}
	}
	srv.sseHub.mu.Unlock()
	var buf strings.Builder
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		line, rErr := br.ReadString('\n')
		buf.WriteString(line)
		if strings.Contains(buf.String(), "slow_consumer") || rErr != nil {
			break
		}
	}
	cancel()
	_ = resp.Body.Close()
	if !strings.Contains(buf.String(), "event: resync") || !strings.Contains(buf.String(), "slow_consumer") {
		t.Fatalf("expected slow_consumer resync event on client overflow, got:\n%s", buf.String())
	}

	// 3. /metrics includes # HELP, SSE gauges/drops, daemon counters, and HTTP request counters.
	mRec := doAPIReq(srv.Handler(), http.MethodGet, "/metrics", "", nil)
	if mRec.Code != http.StatusOK {
		t.Fatalf("GET /metrics failed: %d", mRec.Code)
	}
	mBody := mRec.Body.String()
	for _, want := range []string{
		"# HELP fushinban_root_problems",
		"# HELP fushinban_sse_active_connections",
		"# HELP fushinban_sse_client_drops_total",
		"fushinban_daemon_checks_executed_total 42",
		"fushinban_daemon_errors_total 3",
		"fushinban_http_requests_total",
		"fushinban_http_request_duration_seconds_sum",
	} {
		if !strings.Contains(mBody, want) {
			t.Fatalf("/metrics missing %q:\n%s", want, mBody)
		}
	}
}

func TestWave3_OIDCEnvFlagsSameKidRefreshBasicAuthAndUserInfo(t *testing.T) {
	t.Setenv("FUSHINBAN_OIDC_ALLOW_FORM_POST", "true")
	t.Setenv("FUSHINBAN_OIDC_ALLOW_HS256", "1")
	t.Setenv("FUSHINBAN_OIDC_ALLOW_INSECURE_HTTP", "yes")
	envCfg := OIDCConfigFromEnv()
	if !envCfg.AllowFormPost || !envCfg.AllowHS256 || !envCfg.AllowInsecureHTTP {
		t.Fatalf("expected OIDC env bool flags parsed true, got %+v", envCfg)
	}

	// Verify RSA key rotation under the SAME kid forces a throttled JWKS refresh,
	// token exchange falls back to client_secret_basic, and groups are fetched from userinfo.
	keyV1, _ := rsa.GenerateKey(rand.Reader, 2048)
	keyV2, _ := rsa.GenerateKey(rand.Reader, 2048)
	var mu sync.Mutex
	activeKey := keyV1
	var jwksHits atomic.Int32
	var basicAuthUsed atomic.Bool
	var userInfoHits atomic.Int32

	jwkFromRSA := func(k *rsa.PrivateKey, alg string) map[string]any {
		return map[string]any{
			"kty": "RSA", "use": "sig", "kid": "shared-kid", "alg": alg,
			"n": base64.RawURLEncoding.EncodeToString(k.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(k.E)).Bytes()),
		}
	}

	var srvURL string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 srvURL,
			"authorization_endpoint": srvURL + "/authorize",
			"token_endpoint":         srvURL + "/token",
			"userinfo_endpoint":      srvURL + "/userinfo",
			"jwks_uri":               srvURL + "/jwks",
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		jwksHits.Add(1)
		mu.Lock()
		k := activeKey
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{jwkFromRSA(k, "RS256")}})
	})
	now := time.Now().UTC()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client"})
			return
		}
		if user != "cid" || pass != "csec" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		basicAuthUsed.Store(true)
		_ = r.ParseForm()
		nonce := r.FormValue("code") // reuse code param to carry nonce cleanly in test
		hdr, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": "shared-kid", "typ": "JWT"})
		mu.Lock()
		tokenExp := now.Add(-30 * time.Second).Unix()
		k := activeKey
		mu.Unlock()
		pld, _ := json.Marshal(map[string]any{
			"iss": srvURL, "sub": "u-rotate", "aud": "cid",
			"exp":                tokenExp, // within 60s clock skew of prov.nowFn!
			"nonce":              nonce,
			"preferred_username": "rotuser",
		})
		si := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pld)
		digest := sha256.Sum256([]byte(si))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, digest[:])
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "tok-ui",
			"id_token":     si + "." + base64.RawURLEncoding.EncodeToString(sig),
		})
	})
	mux.HandleFunc("GET /userinfo", func(w http.ResponseWriter, r *http.Request) {
		userInfoHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"sub": "u-rotate", "groups": []string{"fushinban-admins"}})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	srvURL = ts.URL

	st := memory.New()
	auth := NewAuthManager(strings.Repeat("o", 32), time.Hour)
	prov := NewOIDCProvider(OIDCConfig{
		IssuerURL:         srvURL,
		ClientID:          "cid",
		ClientSecret:      "csec",
		RedirectURL:       "https://app/cb",
		AdminGroups:       []string{"fushinban-admins"},
		AllowInsecureHTTP: true,
		HTTPClient:        ts.Client(),
	}, st, auth, nil)
	prov.nowFn = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	// Warm JWKS cache with keyV1.
	if _, err := prov.getJWKS(context.Background(), srvURL+"/jwks", false); err != nil {
		t.Fatal(err)
	}
	// Rotate server key under the SAME kid and advance past 1-minute forced refresh throttle.
	mu.Lock()
	activeKey = keyV2
	now = now.Add(65 * time.Second)
	mu.Unlock()

	state, _, nonce, cookie := startLoginAndExtractAuthParams(t, prov)
	cbRec := httptest.NewRecorder()
	cbReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code="+url.QueryEscape(nonce)+"&state="+url.QueryEscape(state), nil)
	cbReq.AddCookie(cookie)
	cbReq.Header.Set("Accept", "application/json")
	prov.HandleCallback(cbRec, cbReq)
	if cbRec.Code != http.StatusOK {
		t.Fatalf("expected 200 after BasicAuth fallback + same-kid JWKS refresh + UserInfo + exp skew, got %d %s", cbRec.Code, cbRec.Body.String())
	}
	if cbRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store on OIDC callback, got %q", cbRec.Header().Get("Cache-Control"))
	}
	if !basicAuthUsed.Load() || userInfoHits.Load() != 1 || jwksHits.Load() != 2 {
		t.Fatalf("expected basicAuth=true userInfoHits=1 jwksHits=2, got basic=%v ui=%d jwks=%d", basicAuthUsed.Load(), userInfoHits.Load(), jwksHits.Load())
	}
	if !strings.Contains(cbRec.Body.String(), `"role":"admin"`) {
		t.Fatalf("expected admin role mapped from UserInfo groups, got %s", cbRec.Body.String())
	}

	// RSA < 2048 bits rejected.
	weakKey, _ := rsa.GenerateKey(rand.Reader, 1024)
	if _, err := parseRSAPublicKey(oidcJWK{
		Kty: "RSA",
		N:   base64.RawURLEncoding.EncodeToString(weakKey.N.Bytes()),
		E:   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(weakKey.E)).Bytes()),
	}); err == nil {
		t.Fatal("expected 1024-bit RSA JWK rejected")
	}

	// jwk.Alg mismatch rejected.
	if got := matchJWKs([]oidcJWK{{Kty: "RSA", Kid: "k", Alg: "RS512"}}, "RSA", "RS256", "k"); len(got) != 0 {
		t.Fatalf("expected mismatched jwk.Alg filtered out, got %+v", got)
	}
}

func TestWave4_HTTPMetricsAllowlistAndCardinalityCap(t *testing.T) {
	var m httpRequestMetrics
	m.record("PROPFIND", "/api/v1/hosts", 405, time.Millisecond)
	m.record("GET", "/api/v1/hosts", 200, 2*time.Millisecond)

	if m.counts[httpMetricKey{method: "OTHER", pattern: "/api/v1/hosts", status: 405}] != 1 {
		t.Fatalf("expected non-standard method normalized to OTHER, got %+v", m.counts)
	}
	if m.counts[httpMetricKey{method: "GET", pattern: "/api/v1/hosts", status: 200}] != 1 {
		t.Fatalf("expected GET preserved, got %+v", m.counts)
	}

	// Fill up to maxHTTPMetricKeys and verify extra distinct keys land in _overflow.
	for i := range maxHTTPMetricKeys + 25 {
		m.record("GET", fmt.Sprintf("/p/%d", i), 200, time.Millisecond)
	}
	if len(m.counts) != maxHTTPMetricKeys+1 {
		t.Fatalf("expected capped metric map size %d, got %d", maxHTTPMetricKeys+1, len(m.counts))
	}
	if got := m.counts[httpOverflowMetricKey]; got != 27 {
		t.Fatalf("expected 27 overflow samples (2 already present + 25 extra), got %d", got)
	}
	// Existing key continues incrementing normally even when map is at cap.
	m.record("GET", "/api/v1/hosts", 200, time.Millisecond)
	if got := m.counts[httpMetricKey{method: "GET", pattern: "/api/v1/hosts", status: 200}]; got != 2 {
		t.Fatalf("expected existing key to keep incrementing at cap, got %d", got)
	}
}

func TestWave4_WebhookSlashlessQueryAndUserInfoEmptySubFailClosed(t *testing.T) {
	raw := strings.Join([]string{
		`https://hooks.slack.com?sig=SlashlessSecret`,
		`https://example.org/webhooks?token=QueryHookSecret`,
		`https://hooks.slack.com#FragSecret`,
	}, " ")
	redacted := redactSecretString(raw)
	for _, secret := range []string{"SlashlessSecret", "QueryHookSecret", "FragSecret"} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("redactSecretString leaked %q in: %s", secret, redacted)
		}
	}

	// fetchUserInfoGroups must fail closed when expectedSub is set and userinfo omits sub.
	var srvURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"groups": []string{"fushinban-admins"}})
	}))
	defer ts.Close()
	srvURL = ts.URL

	prov := NewOIDCProvider(OIDCConfig{
		IssuerURL:         srvURL,
		ClientID:          "cid",
		RedirectURL:       "https://app/cb",
		AllowInsecureHTTP: true,
		HTTPClient:        ts.Client(),
	}, memory.New(), NewAuthManager(strings.Repeat("u", 32), time.Hour), nil)

	if _, err := prov.fetchUserInfoGroups(context.Background(), srvURL+"/userinfo", "tok", "expected-sub"); err == nil || !strings.Contains(err.Error(), "subject mismatch") {
		t.Fatalf("expected fail-closed subject mismatch when userinfo omits sub, got %v", err)
	}
}

func TestWave4_NegativeRetentionAndCommandDecodeErrors(t *testing.T) {
	st := memory.New()
	brk := &stubBroker{}
	srv := NewServer(Options{
		Broker:         brk,
		Store:          st,
		JWTSecret:      strings.Repeat("q", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
		OIDC:           &OIDCConfig{},
	})
	adminTok, opTok, _ := seedTestUsers(t, srv, st)
	h := srv.Handler()

	// Negative retention overrides return HTTP 400.
	for _, field := range []string{"perfdata_days", "hourly_rollup_days", "history_days", "notification_days", "audit_days"} {
		rec := doAPIReq(h, http.MethodPost, "/api/v1/admin/maintenance/prune", adminTok, map[string]int{field: -1})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s=-1, got %d %s", field, rec.Code, rec.Body.String())
		}
	}

	// Malformed JSON on command endpoints returns "invalid JSON body", not "host_name is required".
	for _, path := range []string{
		"/api/v1/commands/force-check",
		"/api/v1/commands/acknowledge",
		"/api/v1/commands/remove-ack",
		"/api/v1/commands/downtime",
		"/api/v1/commands/comment",
		"/api/v1/commands/toggle",
		"/api/v1/passive",
	} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{bad"))
		req.Header.Set("Authorization", "Bearer "+opTok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid JSON body") {
			t.Fatalf("POST %s malformed JSON: want 400 'invalid JSON body', got %d %s", path, rec.Code, rec.Body.String())
		}
	}
}
