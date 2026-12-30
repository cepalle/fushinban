// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"crypto/sha1" // #nosec G505 -- testing legacy Apache {SHA} compatibility
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestHTPasswd_FormatsAndRejections(t *testing.T) {
	pw := "myPassword"

	bcryptA, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("generate bcrypt: %v", err)
	}
	bcryptY := "$2y$" + string(bcryptA[4:])
	bcryptB := "$2b$" + string(bcryptA[4:])

	// Official Apache httpd documentation vector for: htpasswd -nbm myName myPassword
	const apr1Vector = "$apr1$r31.....$HqJZimcKQFAMYayBlzkrA/"

	shaSum := sha1.Sum([]byte(pw)) // #nosec G401 -- testing legacy {SHA} format
	shaHash := "{SHA}" + base64.StdEncoding.EncodeToString(shaSum[:])

	content := strings.Join([]string{
		"# comment line",
		"",
		"user_a:" + string(bcryptA),
		"user_b:" + bcryptB,
		"user_y:" + bcryptY,
		"user_apr1:" + apr1Vector,
		"user_sha:" + shaHash,
		"user_crypt:aaQSqAReePlq6",
		"user_plain:supersecretplaintext",
		"user_malformed_apr1:$apr1$bad",
		"user_malformed_sha:{SHA}not-valid-base64!!!",
		"user_dup:" + string(bcryptA),
		"user_dup:plaintextoverride",
		"malformed_no_colon",
	}, "\r\n") + "\r\n"

	dir := t.TempDir()
	path := filepath.Join(dir, ".htpasswd")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write htpasswd: %v", err)
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	hf := newHTPasswdFile(path, logger)

	for _, user := range []string{"user_a", "user_b", "user_y", "user_apr1", "user_sha"} {
		if !hf.Verify(user, pw) {
			t.Errorf("expected %s to verify valid password (apr1 computed=%s)", user, apr1Crypt(pw, "r31....."))
		}
		if hf.Verify(user, "wrongPassword") {
			t.Errorf("expected %s to reject wrong password", user)
		}
	}

	for _, rejected := range []string{
		"user_crypt",
		"user_plain",
		"user_malformed_apr1",
		"user_malformed_sha",
		"user_dup",
		"nonexistent",
		"",
	} {
		if hf.Verify(rejected, pw) || hf.Verify(rejected, "supersecretplaintext") || hf.Verify(rejected, "plaintextoverride") {
			t.Errorf("expected %q to be rejected (fail-closed)", rejected)
		}
	}

	logs := logBuf.String()
	for _, want := range []string{"user_crypt", "user_plain", "user_dup", "malformed entry ignored"} {
		if !strings.Contains(logs, want) {
			t.Errorf("expected warning log containing %q, got:\n%s", want, logs)
		}
	}
}

func TestHTPasswd_LazyReloadAndFailClosedOnDelete(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".htpasswd")
	h1, err := bcrypt.GenerateFromPassword([]byte("first-pass-1"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("alice:"+string(h1)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	hf := newHTPasswdFile(path, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if !hf.Verify("alice", "first-pass-1") {
		t.Fatal("expected initial password to pass")
	}

	// Update file with a new password and different mtime so reload triggers reliably.
	h2, err := bcrypt.GenerateFromPassword([]byte("second-password-2"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("alice:"+string(h2)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}

	if hf.Verify("alice", "first-pass-1") {
		t.Fatal("expected old password to be rejected after reload")
	}
	if !hf.Verify("alice", "second-password-2") {
		t.Fatal("expected new password to pass after reload")
	}

	// Removing the file must fail closed immediately (do not keep stale cache).
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if hf.Verify("alice", "second-password-2") {
		t.Fatal("expected deleted htpasswd file to deny login (fail-closed)")
	}
}

func TestHTPasswd_LoginFallbackContactScopeAndLocalPriority(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	broker := newContactScopeBroker()

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "host-a", State: domain.HostUp})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "host-b", State: domain.HostUp})

	// Seed local user "bob" (operator) and an OIDC-managed user "carol".
	localBobHash, err := bcrypt.GenerateFromPassword([]byte("local-bob-pass"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	localBob, err := st.CreateUser(ctx, store.User{
		Username:     "bob",
		PasswordHash: string(localBobHash),
		Role:         "operator",
		DisplayName:  "Local Bob",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(ctx, store.User{
		Username:     "carol",
		PasswordHash: oidcPasswordPlaceholder,
		Role:         "viewer",
		DisplayName:  "OIDC Carol",
		AuthSource:   "oidc",
	}); err != nil {
		t.Fatal(err)
	}

	// Write htpasswd entries for alice (contact in config), outsider (not in config),
	// bob (conflicts with local user), and carol (conflicts with OIDC user).
	htAliceHash, _ := bcrypt.GenerateFromPassword([]byte("ht-alice-pass"), bcrypt.MinCost)
	htOutsiderSum := sha1.Sum([]byte("ht-outsider-pass")) // #nosec G401 -- test fixture
	htBobHash, _ := bcrypt.GenerateFromPassword([]byte("ht-bob-pass"), bcrypt.MinCost)
	htCarolHash, _ := bcrypt.GenerateFromPassword([]byte("ht-carol-pass"), bcrypt.MinCost)

	htPath := filepath.Join(t.TempDir(), ".htpasswd")
	htContent := strings.Join([]string{
		"alice:" + string(htAliceHash),
		"outsider:{SHA}" + base64.StdEncoding.EncodeToString(htOutsiderSum[:]),
		"bob:" + string(htBobHash),
		"carol:" + string(htCarolHash),
	}, "\n") + "\n"
	if err := os.WriteFile(htPath, []byte(htContent), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Options{
		Broker:              broker,
		Store:               st,
		JWTSecret:           "test-htpasswd-secret-at-least-32-bytes-long",
		HTPasswdFile:        htPath,
		HTPasswdDefaultRole: "not-a-valid-role", // must safely fall back to "viewer"
	})
	defer srv.Close()
	h := srv.Handler()

	doLogin := func(username, password string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"username": username, "password": password})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. htpasswd user matching config contact "alice" gets viewer role + ContactName="alice" + scoped hosts.
	rec := doLogin("alice", "ht-alice-pass")
	if rec.Code != http.StatusOK {
		t.Fatalf("alice htpasswd login failed: %d %s", rec.Code, rec.Body.String())
	}
	var aliceResp struct {
		Token string `json:"token"`
		User  struct {
			ID          int64  `json:"id"`
			Username    string `json:"username"`
			Role        string `json:"role"`
			ContactName string `json:"contact_name"`
		} `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &aliceResp); err != nil {
		t.Fatal(err)
	}
	if aliceResp.User.ID != 0 || aliceResp.User.Username != "alice" || aliceResp.User.Role != "viewer" || aliceResp.User.ContactName != "alice" {
		t.Fatalf("unexpected alice login user: %+v", aliceResp.User)
	}

	// /api/v1/auth/me works without hitting store ErrNotFound for Sub=0.
	meReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+aliceResp.Token)
	meRec := httptest.NewRecorder()
	h.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("/me failed for htpasswd user: %d %s", meRec.Code, meRec.Body.String())
	}

	// /api/v1/hosts is scoped to alice's contacts (host-a, NOT host-b).
	hostsReq := httptest.NewRequest(http.MethodGet, "/api/v1/hosts", nil)
	hostsReq.Header.Set("Authorization", "Bearer "+aliceResp.Token)
	hostsRec := httptest.NewRecorder()
	h.ServeHTTP(hostsRec, hostsReq)
	if hostsRec.Code != http.StatusOK {
		t.Fatalf("/hosts failed for htpasswd user: %d %s", hostsRec.Code, hostsRec.Body.String())
	}
	if !strings.Contains(hostsRec.Body.String(), "host-a") || strings.Contains(hostsRec.Body.String(), "host-b") {
		t.Fatalf("expected alice to see only host-a, got: %s", hostsRec.Body.String())
	}

	// /api/v1/auth/logout succeeds cleanly for htpasswd sessions.
	logoutReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	logoutReq.Header.Set("Authorization", "Bearer "+aliceResp.Token)
	logoutRec := httptest.NewRecorder()
	h.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("/logout failed for htpasswd user: %d %s", logoutRec.Code, logoutRec.Body.String())
	}

	// 2. A user that is not a contact logs in but sees nothing, as in the CGIs of Nagios.
	rec = doLogin("outsider", "ht-outsider-pass")
	if rec.Code != http.StatusOK {
		t.Fatalf("outsider htpasswd login failed: %d %s", rec.Code, rec.Body.String())
	}
	var outResp struct {
		Token string `json:"token"`
		User  struct {
			Username    string `json:"username"`
			Role        string `json:"role"`
			ContactName string `json:"contact_name"`
		} `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &outResp); err != nil {
		t.Fatal(err)
	}
	if outResp.User.ContactName != "outsider" || outResp.User.Role != "viewer" {
		t.Fatalf("unexpected outsider user: %+v", outResp.User)
	}
	for _, path := range []string{"/api/v1/hosts", "/api/v1/services", "/api/v1/problems"} {
		if r := doAuthedJSON(t, srv, http.MethodGet, path, outResp.Token, nil); r.Code != http.StatusOK || strings.Contains(r.Body.String(), "host-") {
			t.Errorf("%s shows an outsider %d %s", path, r.Code, r.Body)
		}
	}

	// 3. Local store takes strict priority over htpasswd (wrong local password must NOT fall back).
	if r := doLogin("bob", "ht-bob-pass"); r.Code != http.StatusUnauthorized {
		t.Fatalf("expected htpasswd password for existing local user bob to be rejected (401), got %d %s", r.Code, r.Body.String())
	}
	rBob := doLogin("bob", "local-bob-pass")
	if rBob.Code != http.StatusOK {
		t.Fatalf("expected local password for bob to succeed, got %d %s", rBob.Code, rBob.Body.String())
	}
	var bobResp struct {
		User struct {
			ID   int64  `json:"id"`
			Role string `json:"role"`
		} `json:"user"`
	}
	if err := json.Unmarshal(rBob.Body.Bytes(), &bobResp); err != nil {
		t.Fatal(err)
	}
	if bobResp.User.ID != localBob.ID || bobResp.User.Role != "operator" {
		t.Fatalf("expected local bob identity, got %+v", bobResp.User)
	}

	// 4. Local OIDC account also blocks htpasswd fallback.
	if r := doLogin("carol", "ht-carol-pass"); r.Code != http.StatusUnauthorized {
		t.Fatalf("expected htpasswd password for existing OIDC user carol to be rejected (401), got %d %s", r.Code, r.Body.String())
	}

	// 5. Disabling htpasswd immediately revokes existing htpasswd JWTs.
	srvDisabled := NewServer(Options{
		Broker:    broker,
		Store:     st,
		JWTSecret: "test-htpasswd-secret-at-least-32-bytes-long",
	})
	defer srvDisabled.Close()
	meDisabledReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	meDisabledReq.Header.Set("Authorization", "Bearer "+aliceResp.Token)
	meDisabledRec := httptest.NewRecorder()
	srvDisabled.Handler().ServeHTTP(meDisabledRec, meDisabledReq)
	if meDisabledRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected htpasswd token to be revoked when HTPasswdFile is disabled, got %d %s", meDisabledRec.Code, meDisabledRec.Body.String())
	}
}
