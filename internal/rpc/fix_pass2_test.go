// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestReloadableTLS_ReloadsCAEvenWhenKeypairFails(t *testing.T) {
	pki := generateTestPKI(t)
	rt, err := NewReloadableTLSConfig(TLSConfig{
		CertFile: pki.serverCertFile,
		KeyFile:  pki.serverKeyFile,
		CAFile:   pki.caFile,
	})
	if err != nil {
		t.Fatalf("NewReloadableTLS: %v", err)
	}
	// Replace server cert with garbage so keypair reload fails.
	if err := os.WriteFile(pki.serverCertFile, []byte("not-a-cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Rotate CA to a fresh CA pool.
	pki2 := generateTestPKI(t)
	ca2Bytes, err := os.ReadFile(pki2.caFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pki.caFile, ca2Bytes, 0o600); err != nil {
		t.Fatal(err)
	}

	prevCA := rt.caPool
	if err := rt.Reload(); err == nil {
		t.Fatal("expected Reload error for corrupt cert")
	}
	if rt.caPool == prevCA {
		t.Fatal("expected CA pool to reload even when cert/key reload failed")
	}
	if rt.lastCACheck.IsZero() {
		t.Fatal("expected lastCACheck updated when CA reload ran")
	}
}

func TestAuthMiddlewareWithOptions_DeterministicRoleTokenSort(t *testing.T) {
	const sharedTok = "dup-token-123"
	h := AuthMiddlewareWithOptions("", AuthOptions{
		RoleTokens: map[string]string{
			string(domain.RoleScheduler): sharedTok,
			string(domain.RoleArbiter):   sharedTok,
		},
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vr, _ := r.Context().Value(rpcVerifiedRoleKey).(verifiedRole)
		WriteJSON(w, http.StatusOK, map[string]string{"role": vr.name})
	}))

	// Sorted alphabetically, "arbiter" must always win deterministically.
	for range 20 {
		req := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
		req.Header.Set(TokenHeader, sharedTok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != "{\"role\":\"arbiter\"}\n" {
			t.Fatalf("expected deterministic role=arbiter, got %d %q", rec.Code, rec.Body.String())
		}
	}
}
