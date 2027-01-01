// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func TestFixPass2_OIDCSecurityAndValidation(t *testing.T) {
	ctx := context.Background()
	idp := newMockOIDCIdP(t, "oidc-fp2-secret")
	st := memory.New()
	auth := NewAuthManager(strings.Repeat("k", 32), time.Hour)

	var (
		uiMu     sync.Mutex
		uiStatus = http.StatusOK
		uiSub    = "wrong-sub"
	)
	uiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		uiMu.Lock()
		code, sub := uiStatus, uiSub
		uiMu.Unlock()
		if code != http.StatusOK {
			w.WriteHeader(code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sub":    sub,
			"groups": []string{"sre-admins"},
		})
	}))
	defer uiSrv.Close()

	provider := NewOIDCProvider(OIDCConfig{
		IssuerURL:         idp.server.URL,
		ClientID:          "fushinban-web",
		ClientSecret:      "oidc-fp2-secret",
		RedirectURL:       "https://fushinban.local/api/v1/auth/oidc/callback",
		AdminGroups:       []string{"sre-admins"},
		DefaultRole:       "operator",
		AllowInsecureHTTP: true,
		HTTPClient:        idp.server.Client(),
	}, st, auth, nil)
	doc, err := provider.getDiscovery(ctx)
	if err != nil {
		t.Fatalf("getDiscovery: %v", err)
	}
	docCopy := *doc
	docCopy.UserInfoEndpoint = uiSrv.URL
	provider.discovery = &docCopy
	provider.discoveryExp = time.Now().UTC().Add(time.Hour)

	// 1. Missing state/code must NOT clear the fushinban_oidc_state cookie.
	missRec := httptest.NewRecorder()
	missReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback", nil)
	provider.HandleCallback(missRec, missReq)
	if missRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on missing state/code, got %d", missRec.Code)
	}
	for _, c := range missRec.Result().Cookies() {
		if c.Name == OIDCStateCookieName && c.MaxAge < 0 {
			t.Fatalf("must not clear %s cookie when state/code are missing", OIDCStateCookieName)
		}
	}

	// 2. Echoed error query param must be sanitized of control chars and capped at 64 bytes.
	longErr := "access\r\ndenied\x1b_" + strings.Repeat("x", 120)
	errRec := httptest.NewRecorder()
	provider.HandleCallback(errRec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?error="+url.QueryEscape(longErr), nil))
	if errRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on provider error, got %d", errRec.Code)
	}
	var prob ProblemDetails
	if err := json.Unmarshal(errRec.Body.Bytes(), &prob); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(prob.Detail, "\r\n\x1b") {
		t.Fatalf("expected control chars stripped from error detail, got %q", prob.Detail)
	}
	echoed := strings.TrimPrefix(prob.Detail, "OIDC provider error: ")
	if len(echoed) > 64 {
		t.Fatalf("expected echoed error capped to 64 bytes, got %d (%q)", len(echoed), echoed)
	}

	// 3. Future iat beyond clock skew rejected with 401.
	t.Run("future_iat_rejected", func(t *testing.T) {
		state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)
		idp.registerCode("code-future-iat", challenge)
		idp.mu.Lock()
		idp.signAlg = "RS256"
		idp.tamperSig = false
		idp.nextClaims = map[string]any{
			"iss":   idp.server.URL,
			"sub":   "future-sub",
			"aud":   "fushinban-web",
			"iat":   time.Now().UTC().Add(5 * time.Minute).Unix(),
			"exp":   time.Now().UTC().Add(10 * time.Minute).Unix(),
			"nonce": nonce,
		}
		idp.mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-future-iat&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"code":"invalid_id_token"`) {
			t.Fatalf("expected 401 invalid_id_token for future iat, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	// 4. UserInfo subject mismatch fails closed (401) and never provisions the user.
	t.Run("userinfo_subject_mismatch_fails_closed", func(t *testing.T) {
		uiMu.Lock()
		uiStatus = http.StatusOK
		uiSub = "attacker-sub"
		uiMu.Unlock()

		state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)
		idp.registerCode("code-ui-mismatch", challenge)
		idp.mu.Lock()
		idp.signAlg = "RS256"
		idp.tamperSig = false
		idp.nextClaims = map[string]any{
			"iss":                idp.server.URL,
			"sub":                "victim-sub",
			"preferred_username": "victim-user",
			"aud":                "fushinban-web",
			"iat":                time.Now().UTC().Unix(),
			"exp":                time.Now().UTC().Add(10 * time.Minute).Unix(),
			"nonce":              nonce,
		}
		idp.mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-ui-mismatch&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"code":"oidc_subject_mismatch"`) {
			t.Fatalf("expected 401 oidc_subject_mismatch on userinfo subject mismatch, got %d: %s", rec.Code, rec.Body.String())
		}
		if _, err := st.GetUserByUsername(ctx, "victim-user"); err == nil {
			t.Fatal("user must not be provisioned on userinfo subject mismatch")
		}
	})

	// 5. UserInfo lookup failure fails closed when DefaultRole != "viewer".
	t.Run("userinfo_error_fails_closed_for_elevated_default_role", func(t *testing.T) {
		uiMu.Lock()
		uiStatus = http.StatusInternalServerError
		uiMu.Unlock()

		state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, provider)
		idp.registerCode("code-ui-err", challenge)
		idp.mu.Lock()
		idp.signAlg = "RS256"
		idp.tamperSig = false
		idp.nextClaims = map[string]any{
			"iss":                idp.server.URL,
			"sub":                "err-sub",
			"preferred_username": "err-user",
			"aud":                "fushinban-web",
			"iat":                time.Now().UTC().Unix(),
			"exp":                time.Now().UTC().Add(10 * time.Minute).Unix(),
			"nonce":              nonce,
		}
		idp.mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-ui-err&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		provider.HandleCallback(rec, req)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":"oidc_userinfo_failed"`) {
			t.Fatalf("expected 502 oidc_userinfo_failed on userinfo failure with elevated default role, got %d: %s", rec.Code, rec.Body.String())
		}
		if _, err := st.GetUserByUsername(ctx, "err-user"); err == nil {
			t.Fatal("user must not be provisioned when userinfo fails with elevated DefaultRole")
		}
	})

	// 6. UserInfo lookup failure also fails closed when DefaultRole == "viewer".
	t.Run("userinfo_error_fails_closed_for_viewer_default_role", func(t *testing.T) {
		viewerProv := NewOIDCProvider(OIDCConfig{
			IssuerURL:         idp.server.URL,
			ClientID:          "fushinban-web",
			ClientSecret:      "oidc-fp2-secret",
			RedirectURL:       "https://fushinban.local/api/v1/auth/oidc/callback",
			AdminGroups:       []string{"sre-admins"},
			DefaultRole:       "viewer",
			AllowInsecureHTTP: true,
			HTTPClient:        idp.server.Client(),
		}, st, auth, nil)
		viewerDoc, dErr := viewerProv.getDiscovery(ctx)
		if dErr != nil {
			t.Fatalf("viewerProv.getDiscovery: %v", dErr)
		}
		vDocCopy := *viewerDoc
		vDocCopy.UserInfoEndpoint = uiSrv.URL
		viewerProv.discovery = &vDocCopy
		viewerProv.discoveryExp = time.Now().UTC().Add(time.Hour)

		uiMu.Lock()
		uiStatus = http.StatusInternalServerError
		uiMu.Unlock()

		state, challenge, nonce, stateCookie := startLoginAndExtractAuthParams(t, viewerProv)
		idp.registerCode("code-ui-err-viewer", challenge)
		idp.mu.Lock()
		idp.signAlg = "RS256"
		idp.tamperSig = false
		idp.nextClaims = map[string]any{
			"iss":                idp.server.URL,
			"sub":                "err-viewer-sub",
			"preferred_username": "err-viewer-user",
			"aud":                "fushinban-web",
			"iat":                time.Now().UTC().Unix(),
			"exp":                time.Now().UTC().Add(10 * time.Minute).Unix(),
			"nonce":              nonce,
		}
		idp.mu.Unlock()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback?code=code-ui-err-viewer&state="+url.QueryEscape(state), nil)
		req.AddCookie(stateCookie)
		viewerProv.HandleCallback(rec, req)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":"oidc_userinfo_failed"`) {
			t.Fatalf("expected 502 oidc_userinfo_failed on userinfo failure with viewer default role, got %d: %s", rec.Code, rec.Body.String())
		}
		if _, err := st.GetUserByUsername(ctx, "err-viewer-user"); err == nil {
			t.Fatal("user must not be provisioned when userinfo fails with viewer DefaultRole")
		}
	})
}

func TestFixPass2_MonitoringDetailRedactsOpTextsForViewer(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      strings.Repeat("r", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
	})
	_, opTok, viewerTok := seedTestUsers(t, srv, st)
	now := time.Now().UTC()

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "web-01", State: domain.HostUp})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "web-01", Description: "HTTP", State: domain.ServiceOK})
	for _, svc := range []string{"", "HTTP"} {
		obj := domain.ObjectHost
		if svc != "" {
			obj = domain.ObjectService
		}
		_ = st.UpsertDowntime(ctx, domain.Downtime{
			ID: "dt-" + svc, ObjectType: obj, HostName: "web-01", ServiceDesc: svc,
			Author: "ops", Comment: "maint password=dtsecret", StartTime: now, EndTime: now.Add(time.Hour), Active: true,
		})
		_ = st.UpsertAcknowledgement(ctx, domain.Acknowledgement{
			ID: "ack-" + svc, ObjectType: obj, HostName: "web-01", ServiceDesc: svc,
			Author: "ops", Comment: "fixing token=acksecret", Active: true, CreatedAt: now,
		})
		_ = st.UpsertComment(ctx, domain.Comment{
			ID: "cm-" + svc, ObjectType: obj, HostName: "web-01", ServiceDesc: svc,
			Author: "ops", Content: "note https://user:urlsecret@example.com", CreatedAt: now,
		})
	}

	h := srv.Handler()
	for _, path := range []string{"/api/v1/hosts/web-01", "/api/v1/services/web-01/HTTP"} {
		vRec := doAPIReq(h, http.MethodGet, path, viewerTok, nil)
		if vRec.Code != http.StatusOK {
			t.Fatalf("viewer GET %s failed: %d %s", path, vRec.Code, vRec.Body.String())
		}
		vBody := vRec.Body.String()
		for _, secret := range []string{"dtsecret", "acksecret", "urlsecret"} {
			if strings.Contains(vBody, secret) {
				t.Fatalf("viewer GET %s leaked secret %q: %s", path, secret, vBody)
			}
		}

		opRec := doAPIReq(h, http.MethodGet, path, opTok, nil)
		if opRec.Code != http.StatusOK {
			t.Fatalf("operator GET %s failed: %d %s", path, opRec.Code, opRec.Body.String())
		}
		opBody := opRec.Body.String()
		for _, secret := range []string{"dtsecret", "acksecret", "urlsecret"} {
			if !strings.Contains(opBody, secret) {
				t.Fatalf("operator GET %s missing operational detail %q: %s", path, secret, opBody)
			}
		}
	}
}

func TestFixPass2_ImpactGraphTruncatedUsesPlusOneProbe(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      strings.Repeat("g", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
	})
	_, _, viewerTok := seedTestUsers(t, srv, st)
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "h1", State: domain.HostUp})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "h2", State: domain.HostUp})

	h := srv.Handler()
	// Exact fit (2 nodes, max_nodes=2): truncated must NOT be true.
	recExact := doAPIReq(h, http.MethodGet, "/api/v1/impact-graph?max_nodes=2", viewerTok, nil)
	if recExact.Code != http.StatusOK {
		t.Fatalf("exact impact-graph failed: %d %s", recExact.Code, recExact.Body.String())
	}
	var exactResp map[string]any
	if err := json.Unmarshal(recExact.Body.Bytes(), &exactResp); err != nil {
		t.Fatal(err)
	}
	if trunc, _ := exactResp["truncated"].(bool); trunc {
		t.Fatalf("expected truncated=false when total == max_nodes, got %+v", exactResp)
	}

	// Overflow (3 nodes, max_nodes=2): truncated must be true and nodes sliced to 2.
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "h3", State: domain.HostUp})
	recOver := doAPIReq(h, http.MethodGet, "/api/v1/impact-graph?max_nodes=2", viewerTok, nil)
	if recOver.Code != http.StatusOK {
		t.Fatalf("overflow impact-graph failed: %d %s", recOver.Code, recOver.Body.String())
	}
	var overResp struct {
		Nodes     []map[string]any `json:"nodes"`
		Truncated bool             `json:"truncated"`
	}
	if err := json.Unmarshal(recOver.Body.Bytes(), &overResp); err != nil {
		t.Fatal(err)
	}
	if !overResp.Truncated || len(overResp.Nodes) != 2 {
		t.Fatalf("expected truncated=true and len(nodes)=2, got %+v", overResp)
	}
}

func TestFixPass2_RateLimiterPreservesResetAtLRUOrder(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	rl := NewRateLimiterWithClock(5, time.Minute, func() time.Time { return now })
	rl.Allow("10.0.0.1")
	now = now.Add(30 * time.Second)
	rl.Allow("10.0.0.2")
	// Hit 10.0.0.1 again while active: resetAt did NOT change, so 10.0.0.1 must stay at tail!
	rl.Allow("10.0.0.1")

	sh := rl.shardFor("10.0.0.1")
	sh2 := rl.shardFor("10.0.0.2")
	if sh == sh2 {
		back := sh.lru.Back().Value.(*rateBucket)
		if back.key != "10.0.0.1" {
			t.Fatalf("expected earliest-expiring 10.0.0.1 at LRU tail, got %q", back.key)
		}
	} else {
		// Deterministically pick two keys mapping to the same shard.
		k1 := "10.0.0.1"
		sh = rl.shardFor(k1)
		k2 := ""
		for i := 2; i < 1000; i++ {
			cand := "10.0.0." + strconv.Itoa(i)
			if rl.shardFor(cand) == sh && cand != k1 {
				k2 = cand
				break
			}
		}
		if k2 == "" {
			t.Fatal("failed to find colliding shard key")
		}
		now = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
		rl = NewRateLimiterWithClock(5, time.Minute, func() time.Time { return now })
		rl.Allow(k1)
		now = now.Add(30 * time.Second)
		rl.Allow(k2)
		rl.Allow(k1)
		back := rl.shardFor(k1).lru.Back().Value.(*rateBucket)
		if back.key != k1 {
			t.Fatalf("expected earliest-expiring %q at LRU tail, got %q", k1, back.key)
		}
	}
}

type blockingSSEWriter struct {
	mu            sync.Mutex
	header        http.Header
	status        int
	frames        []string
	connectedOnce sync.Once
	connectedCh   chan struct{}
	releaseCh     chan struct{}
}

func newBlockingSSEWriter() *blockingSSEWriter {
	return &blockingSSEWriter{
		header:      make(http.Header),
		connectedCh: make(chan struct{}),
		releaseCh:   make(chan struct{}),
	}
}

func (w *blockingSSEWriter) Header() http.Header { return w.header }
func (w *blockingSSEWriter) WriteHeader(code int) {
	w.mu.Lock()
	w.status = code
	w.mu.Unlock()
}
func (w *blockingSSEWriter) Flush() {}
func (w *blockingSSEWriter) Write(p []byte) (int, error) {
	s := string(p)
	w.mu.Lock()
	w.frames = append(w.frames, s)
	w.mu.Unlock()
	if strings.Contains(s, "event: connected") {
		w.connectedOnce.Do(func() { close(w.connectedCh) })
		<-w.releaseCh
	}
	return len(p), nil
}

func TestFixPass2_SSEEmptyUsernameCapAndSlowConsumerDrainsStaleFrames(t *testing.T) {
	// 1. Per-session cap applies even when username == "".
	hub := newSSEHub(nil, 1, 10)
	_, unsub1, errMsg1 := hub.SubscribeWithRole("", "viewer", false)
	if errMsg1 != "" {
		t.Fatalf("first empty-username subscribe failed: %s", errMsg1)
	}
	defer unsub1()
	if _, _, errMsg2 := hub.SubscribeWithRole("", "viewer", false); errMsg2 == "" {
		t.Fatal("expected second empty-username subscribe rejected by maxPerUser=1")
	}

	// 2. Slow-consumer overflow drains stale buffered frames before emitting event: resync.
	st := memory.New()
	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      strings.Repeat("s", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
	})
	defer srv.Close()

	bw := newBlockingSSEWriter()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = context.WithValue(ctx, claimsKey, &Claims{
		Sub: 1, Username: "sse-u", Role: "admin", Exp: time.Now().UTC().Add(time.Hour).Unix(),
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil).WithContext(ctx)

	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.handleStream(bw, req)
	}()

	<-bw.connectedCh
	// Fill client's 256-slot buffer and overflow it while handler is paused right after connected.
	for range 300 {
		srv.sseHub.Record(domain.StreamEvent{Type: "host_status", Source: "poller", Timestamp: time.Now().UTC(), Data: json.RawMessage(`{"stale":true}`)})
	}
	close(bw.releaseCh)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		bw.mu.Lock()
		n := len(bw.frames)
		bw.mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done

	bw.mu.Lock()
	defer bw.mu.Unlock()
	if len(bw.frames) < 2 {
		t.Fatalf("expected connected + resync frames, got %v", bw.frames)
	}
	if !strings.Contains(bw.frames[1], "event: resync") {
		t.Fatalf("expected stale buffered frames drained before resync, got second frame %q", bw.frames[1])
	}
}

func TestFixPass2_MetricsTokenConstantTimeSHA256(t *testing.T) {
	st := memory.New()
	srv := NewServer(Options{
		Store:          st,
		JWTSecret:      strings.Repeat("m", 32),
		MetricsToken:   "super-secret-metrics-token",
		LoginRateLimit: NewRateLimiter(100, time.Minute),
	})
	h := srv.Handler()

	// Wrong length and wrong content both rejected with 401.
	for _, tok := range []string{"", "short", "super-secret-metrics-tokeX"} {
		rec := doAPIReq(h, http.MethodGet, "/metrics", tok, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("token=%q expected 401, got %d", tok, rec.Code)
		}
	}
	rec := doAPIReq(h, http.MethodGet, "/metrics", "super-secret-metrics-token", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid metrics token, got %d: %s", rec.Code, rec.Body.String())
	}
}

type zeroByteConfigBroker struct {
	entry *domain.ConfigFileEntry
}

func (b *zeroByteConfigBroker) ListConfigFiles(context.Context) ([]domain.ConfigFileEntry, error) {
	if b.entry == nil {
		return nil, nil
	}
	return []domain.ConfigFileEntry{*b.entry}, nil
}

func (b *zeroByteConfigBroker) GetConfigFile(context.Context, string) (*domain.ConfigFileEntry, error) {
	if b.entry == nil {
		return nil, store.ErrNotFound
	}
	cp := *b.entry
	return &cp, nil
}

func (b *zeroByteConfigBroker) SaveConfigFile(context.Context, rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error) {
	return rpc.SaveConfigFileResponse{}, nil
}

func (b *zeroByteConfigBroker) SaveConfigFiles(ctx context.Context, req rpc.SaveConfigFilesRequest) (rpc.SaveConfigFilesResponse, error) {
	return saveEach(ctx, b, req)
}

func (b *zeroByteConfigBroker) DeleteConfigFile(context.Context, string) error {
	b.entry = nil
	return nil
}

func TestFixPass2_DeleteZeroByteConfigFileSavesRevision(t *testing.T) {
	st := memory.New()
	cf := &zeroByteConfigBroker{
		entry: &domain.ConfigFileEntry{Path: "empty.cfg", Content: "", Size: 0, SHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
	}
	srv := NewServer(Options{
		Store:          st,
		ConfigFiles:    cf,
		JWTSecret:      strings.Repeat("z", 32),
		LoginRateLimit: NewRateLimiter(100, time.Minute),
	})
	adminTok, _, _ := seedTestUsers(t, srv, st)

	rec := doAPIReq(srv.Handler(), http.MethodDelete, "/api/v1/config/file?path=empty.cfg", adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete 0-byte file failed: %d %s", rec.Code, rec.Body.String())
	}
	revs, err := st.ListConfigRevisions(context.Background(), "empty.cfg", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(revs) != 1 || revs[0].Message != "Delete empty.cfg" {
		t.Fatalf("expected delete revision saved for 0-byte file, got %+v", revs)
	}
}
