// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestReceiver_IngestRoutesRejectPollerRole(t *testing.T) {
	d, err := New(Options{
		Name:   "recv-acl",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		AuthOptions: rpc.AuthOptions{
			RoleTokens: map[string]string{
				string(domain.RolePoller): "tok-poller",
				string(domain.RoleBroker): "tok-broker",
			},
		},
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	h := d.Handler()

	dMTLS, err := New(Options{
		Name:   "recv-acl-mtls",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		AuthOptions: rpc.AuthOptions{
			RequireMTLS: true,
		},
	})
	if err != nil {
		t.Fatalf("receiver.New mTLS: %v", err)
	}
	hMTLS := dMTLS.Handler()

	routes := []struct {
		path string
		ct   string
		body string
	}{
		{"/passive/check", "application/json", `{"host_name":"h1","exit_code":0,"output":"OK"}`},
		{"/passive/batch", "application/json", `[{"host_name":"h1","exit_code":0,"output":"OK"}]`},
		{"/command/raw", "text/plain", "[1700000001] SCHEDULE_FORCED_HOST_CHECK;h1"},
	}

	pollerCert := &x509.Certificate{
		Subject: pkix.Name{
			CommonName:         "poller-1",
			OrganizationalUnit: []string{string(domain.RolePoller)},
		},
	}

	for _, tc := range routes {
		t.Run("role_token_"+strings.TrimPrefix(tc.path, "/"), func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.ct)
			req.Header.Set(rpc.TokenHeader, "tok-poller")
			req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker)) // spoof must not bypass role token
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected 403 for poller role token on %s, got %d: %s", tc.path, rec.Code, rec.Body.String())
			}
		})

		t.Run("mtls_cert_"+strings.TrimPrefix(tc.path, "/"), func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.ct)
			req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker)) // spoof must not bypass mTLS cert role
			req.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{pollerCert}}}
			rec := httptest.NewRecorder()
			hMTLS.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected 403 for poller mTLS cert on %s, got %d: %s", tc.path, rec.Code, rec.Body.String())
			}
		})
	}
}
