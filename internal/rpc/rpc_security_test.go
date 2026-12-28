// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
)

func TestAuthMiddleware_FailClosedAndOptions(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	t.Run("AuthMiddlewareWithOptions empty token fails closed even on loopback", func(t *testing.T) {
		h := AuthMiddlewareWithOptions("", AuthOptions{}, okHandler)
		req := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
		req.RemoteAddr = "127.0.0.1:44444"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 fail-closed, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("RequireAuth empty token fails closed", func(t *testing.T) {
		h := RequireAuth("", okHandler)
		req := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
		req.RemoteAddr = "127.0.0.1:44444"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 fail-closed from RequireAuth, got %d", rec.Code)
		}
	})

	t.Run("AuthMiddlewareWithOptions AllowInsecure allows unauthenticated", func(t *testing.T) {
		h := AuthMiddlewareWithOptions("", AuthOptions{AllowInsecure: true}, okHandler)
		req := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
		req.RemoteAddr = "10.0.0.5:12345"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 with AllowInsecure, got %d", rec.Code)
		}
	})

	t.Run("AuthMiddleware empty token blocks non-loopback and allows loopback", func(t *testing.T) {
		h := AuthMiddleware("", okHandler)

		nonLoop := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
		nonLoop.RemoteAddr = "10.20.30.40:5555"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, nonLoop)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for non-loopback with empty token, got %d", rec.Code)
		}

		loopV4 := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
		loopV4.RemoteAddr = "127.0.0.1:5555"
		recV4 := httptest.NewRecorder()
		h.ServeHTTP(recV4, loopV4)
		if recV4.Code != http.StatusOK {
			t.Fatalf("expected 200 for IPv4 loopback, got %d", recV4.Code)
		}

		loopV6 := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
		loopV6.RemoteAddr = "[::1]:5555"
		recV6 := httptest.NewRecorder()
		h.ServeHTTP(recV6, loopV6)
		if recV6.Code != http.StatusOK {
			t.Fatalf("expected 200 for IPv6 loopback, got %d", recV6.Code)
		}

		t.Setenv("SHINKEN_ALLOW_INSECURE_RPC", "true")
		recEnv := httptest.NewRecorder()
		h.ServeHTTP(recEnv, nonLoop)
		if recEnv.Code != http.StatusOK {
			t.Fatalf("expected 200 when SHINKEN_ALLOW_INSECURE_RPC=true, got %d", recEnv.Code)
		}
	})

	t.Run("httptest synthetic default address no longer bypasses auth", func(t *testing.T) {
		h := AuthMiddleware("", okHandler)
		req := httptest.NewRequest(http.MethodGet, "http://example.com/rpc/ping", nil)
		// Explicit default used by httptest.NewRequest; must fail closed now that testing.Testing() bypass is removed.
		req.RemoteAddr = "192.0.2.1:1234"
		req.Host = "example.com"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 without testing.Testing() bypass, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("pure mTLS authenticates with empty tokens", func(t *testing.T) {
		verifiedTLS := &tls.ConnectionState{
			VerifiedChains: [][]*x509.Certificate{{
				{Subject: pkix.Name{CommonName: "shinken-scheduler"}},
			}},
		}
		for name, h := range map[string]http.Handler{
			"AuthMiddleware":            AuthMiddleware("", okHandler),
			"AuthMiddlewareWithOptions": AuthMiddlewareWithOptions("", AuthOptions{}, okHandler),
			"RequireAuth":               RequireAuth("", okHandler),
		} {
			req := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
			req.RemoteAddr = "10.20.30.40:5555"
			req.TLS = verifiedTLS
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: expected 200 for pure mTLS with empty tokens, got %d: %s", name, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("RequireMTLS enforces client cert and allows tokenless verified peers", func(t *testing.T) {
		h := AuthMiddlewareWithOptions("shared-secret", AuthOptions{
			RequireMTLS:  true,
			AllowedRoles: []string{"arbiter"},
		}, okHandler)

		// No TLS verified chain -> 401 even with valid token.
		noTLS := httptest.NewRequest(http.MethodPost, "/rpc/config", nil)
		noTLS.RemoteAddr = "127.0.0.1:1234"
		noTLS.Header.Set(TokenHeader, "shared-secret")
		noTLS.Header.Set(RoleHeader, "arbiter")
		recNoTLS := httptest.NewRecorder()
		h.ServeHTTP(recNoTLS, noTLS)
		if recNoTLS.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 without verified mTLS chain, got %d", recNoTLS.Code)
		}

		// Verified chain with SAN URI role and no bearer token -> 200.
		spiffeURI, err := url.Parse("spiffe://shinken.local/ns/prod/role/arbiter")
		if err != nil {
			t.Fatal(err)
		}
		mtlsNoTok := httptest.NewRequest(http.MethodPost, "/rpc/config", nil)
		mtlsNoTok.RemoteAddr = "10.20.30.40:5555"
		mtlsNoTok.TLS = &tls.ConnectionState{
			VerifiedChains: [][]*x509.Certificate{{
				{URIs: []*url.URL{spiffeURI}},
			}},
		}
		recOK := httptest.NewRecorder()
		h.ServeHTTP(recOK, mtlsNoTok)
		if recOK.Code != http.StatusOK {
			t.Fatalf("expected 200 for verified mTLS peer without token, got %d: %s", recOK.Code, recOK.Body.String())
		}

		// Verified chain with invalid bearer token -> 401.
		mtlsBadTok := httptest.NewRequest(http.MethodPost, "/rpc/config", nil)
		mtlsBadTok.RemoteAddr = "10.20.30.40:5555"
		mtlsBadTok.Header.Set(TokenHeader, "wrong-secret")
		mtlsBadTok.TLS = mtlsNoTok.TLS
		recBadTok := httptest.NewRecorder()
		h.ServeHTTP(recBadTok, mtlsBadTok)
		if recBadTok.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for verified mTLS peer supplying invalid token, got %d", recBadTok.Code)
		}
	})
}

func TestRoleAuthMiddleware_TokensHeadersAndMTLS(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	t.Run("per-role tokens enforce ACLs and prevent header spoofing", func(t *testing.T) {
		h := AuthMiddlewareWithOptions("", AuthOptions{
			RoleTokens: map[string]string{
				"arbiter": "tok-arbiter",
				"poller":  "tok-poller",
			},
			AllowedRoles: []string{"arbiter"},
		}, okHandler)

		// Arbiter token succeeds.
		req1 := httptest.NewRequest(http.MethodPost, "/rpc/config", nil)
		req1.Header.Set(TokenHeader, "tok-arbiter")
		rec1 := httptest.NewRecorder()
		h.ServeHTTP(rec1, req1)
		if rec1.Code != http.StatusOK {
			t.Fatalf("expected 200 for arbiter role token, got %d", rec1.Code)
		}

		// Poller token rejected with 403 even if spoofing X-Shinken-Role: arbiter.
		req2 := httptest.NewRequest(http.MethodPost, "/rpc/config", nil)
		req2.Header.Set(TokenHeader, "tok-poller")
		req2.Header.Set(RoleHeader, "arbiter")
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for poller token even with spoofed header, got %d", rec2.Code)
		}
	})

	t.Run("mTLS cert OU and CN enforce role ACLs", func(t *testing.T) {
		h := RoleAuthMiddleware("scheduler", "arbiter")(okHandler)

		allowedCert := &x509.Certificate{
			Subject: pkix.Name{
				CommonName:         "scheduler-eu-1",
				OrganizationalUnit: []string{"scheduler"},
			},
		}
		deniedCert := &x509.Certificate{
			Subject: pkix.Name{
				CommonName:         "poller-1",
				OrganizationalUnit: []string{"poller"},
			},
			DNSNames: []string{"poller-1.internal"},
		}

		reqOK := httptest.NewRequest(http.MethodPost, "/rpc/command", nil)
		reqOK.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{allowedCert}}}
		recOK := httptest.NewRecorder()
		h.ServeHTTP(recOK, reqOK)
		if recOK.Code != http.StatusOK {
			t.Fatalf("expected 200 for scheduler mTLS cert, got %d", recOK.Code)
		}

		reqDeny := httptest.NewRequest(http.MethodPost, "/rpc/command", nil)
		reqDeny.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{deniedCert}}}
		reqDeny.Header.Set(RoleHeader, "arbiter") // must not override verified mTLS cert
		recDeny := httptest.NewRecorder()
		h.ServeHTTP(recDeny, reqDeny)
		if recDeny.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for poller mTLS cert, got %d", recDeny.Code)
		}
	})

	t.Run("mTLS SAN URI, shinken-role CN, prefix boundary, and role-less fallback", func(t *testing.T) {
		h := RoleAuthMiddleware("arbiter", "scheduler")(okHandler)

		arbiterURI, _ := url.Parse("spiffe://shinken.local/role/arbiter")
		pollerURI, _ := url.Parse("spiffe://shinken.local/role/poller")

		cases := []struct {
			name   string
			cert   *x509.Certificate
			header string
			want   int
		}{
			{
				name: "spiffe URI allowed",
				cert: &x509.Certificate{URIs: []*url.URL{arbiterURI}},
				want: http.StatusOK,
			},
			{
				name:   "spiffe URI denied cannot be overridden by header",
				cert:   &x509.Certificate{URIs: []*url.URL{pollerURI}},
				header: "arbiter",
				want:   http.StatusForbidden,
			},
			{
				name: "shinken-scheduler CN allowed",
				cert: &x509.Certificate{Subject: pkix.Name{CommonName: "shinken-scheduler"}},
				want: http.StatusOK,
			},
			{
				name:   "shinken-arbiterx CN does not match arbiter role",
				cert:   &x509.Certificate{Subject: pkix.Name{CommonName: "shinken-arbiterx"}},
				header: "",
				want:   http.StatusForbidden,
			},
			{
				name:   "generic mTLS cert falls back to RoleHeader",
				cert:   &x509.Certificate{Subject: pkix.Name{CommonName: "shinken-test-client"}},
				header: "arbiter",
				want:   http.StatusOK,
			},
			{
				name:   "generic mTLS cert with disallowed RoleHeader rejected",
				cert:   &x509.Certificate{Subject: pkix.Name{CommonName: "shinken-test-client"}},
				header: "poller",
				want:   http.StatusForbidden,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/rpc/config", nil)
				req.RemoteAddr = "127.0.0.1:1234"
				req.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{tc.cert}}}
				if tc.header != "" {
					req.Header.Set(RoleHeader, tc.header)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != tc.want {
					t.Fatalf("%s: expected %d, got %d (%s)", tc.name, tc.want, rec.Code, rec.Body.String())
				}
			})
		}
	})
}

func TestDecodeJSONWithLimit_GzipAndBombProtection(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}

	// Valid gzipped JSON body decodes cleanly.
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write([]byte(`{"name":"scheduler-1"}`))
	_ = gw.Close()

	req := httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader(gzBuf.Bytes()))
	req.Header.Set("Content-Encoding", "gzip")
	rec := httptest.NewRecorder()
	var got payload
	if err := DecodeJSONWithLimit(rec, req, &got, 1024); err != nil {
		t.Fatalf("DecodeJSONWithLimit gzip failed: %v", err)
	}
	if got.Name != "scheduler-1" {
		t.Fatalf("unexpected decoded payload: %+v", got)
	}

	// Gzip bomb (small compressed payload expanding beyond limit) is rejected.
	var bombBuf bytes.Buffer
	gwBomb := gzip.NewWriter(&bombBuf)
	_, _ = gwBomb.Write([]byte(`{"name":"` + strings.Repeat("A", 16384) + `"}`))
	_ = gwBomb.Close()
	if bombBuf.Len() >= 512 {
		t.Fatalf("expected highly compressible bomb payload <512 bytes, got %d", bombBuf.Len())
	}

	reqBomb := httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader(bombBuf.Bytes()))
	reqBomb.Header.Set("Content-Encoding", "gzip")
	recBomb := httptest.NewRecorder()
	var bombOut payload
	if err := DecodeJSONWithLimit(recBomb, reqBomb, &bombOut, 1024); err == nil {
		t.Fatal("expected gzip bomb exceeding decompressed limit to be rejected")
	}

	// Uncompressed payload exceeding limit is rejected.
	bigJSON := `{"name":"` + strings.Repeat("B", 2048) + `"}`
	reqBig := httptest.NewRequest(http.MethodPost, "/rpc/config", strings.NewReader(bigJSON))
	recBig := httptest.NewRecorder()
	if err := DecodeJSONWithLimit(recBig, reqBig, &bombOut, 512); err == nil {
		t.Fatal("expected oversized plain JSON body to be rejected")
	}
}

func TestDecodeJSON_SmallVsLargeBodyCaps(t *testing.T) {
	if SmallMaxRPCBodyBytes != 4<<20 {
		t.Fatalf("expected SmallMaxRPCBodyBytes=4 MiB, got %d", SmallMaxRPCBodyBytes)
	}
	if LargeMaxRPCBodyBytes != 128<<20 {
		t.Fatalf("expected LargeMaxRPCBodyBytes=128 MiB, got %d", LargeMaxRPCBodyBytes)
	}
	if DefaultMaxRPCBodyBytes != LargeMaxRPCBodyBytes {
		t.Fatalf("expected DefaultMaxRPCBodyBytes=%d, got %d", LargeMaxRPCBodyBytes, DefaultMaxRPCBodyBytes)
	}

	type payload struct {
		Data string `json:"data"`
	}
	// ~5 MiB payload: rejected by DecodeJSON (4 MiB cap), accepted by DecodeJSONWithLimit(..., LargeMaxRPCBodyBytes).
	fiveMiB := `{"data":"` + strings.Repeat("x", (5<<20)) + `"}`

	reqSmall := httptest.NewRequest(http.MethodPost, "/rpc/passive", strings.NewReader(fiveMiB))
	var outSmall payload
	if err := DecodeJSON(reqSmall, &outSmall); err == nil {
		t.Fatal("expected DecodeJSON to reject 5 MiB payload exceeding SmallMaxRPCBodyBytes")
	}

	reqLarge := httptest.NewRequest(http.MethodPost, "/rpc/config", strings.NewReader(fiveMiB))
	recLarge := httptest.NewRecorder()
	var outLarge payload
	if err := DecodeJSONWithLimit(recLarge, reqLarge, &outLarge, LargeMaxRPCBodyBytes); err != nil {
		t.Fatalf("expected DecodeJSONWithLimit with LargeMaxRPCBodyBytes to accept 5 MiB payload, got: %v", err)
	}
	if len(outLarge.Data) != 5<<20 {
		t.Fatalf("unexpected decoded data length: %d", len(outLarge.Data))
	}
}

func TestRequestIDMiddleware_AndClientTracePropagation(t *testing.T) {
	var seenReqID, seenTraceparent, seenRole string
	srv := httptest.NewServer(RequestIDMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenReqID = RequestIDFromContext(r.Context())
		seenTraceparent = TraceparentFromContext(r.Context())
		seenRole = r.Header.Get(RoleHeader)
		WriteJSON(w, http.StatusOK, PingResponse{BootID: "boot-1", Draining: true})
	})))
	defer srv.Close()

	cli, err := NewClientWithOptions(ClientOptions{
		Token:   "tok",
		Role:    "broker",
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	const wantReqID = "req-abc-123"
	const wantTP = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	ctx := WithTraceparent(WithRequestID(context.Background(), wantReqID), wantTP)

	resp, err := cli.Ping(ctx, srv.URL)
	if err != nil {
		t.Fatalf("Ping failed: %v", err)
	}
	if seenReqID != wantReqID || seenTraceparent != wantTP || seenRole != "broker" {
		t.Fatalf("unexpected propagated headers: reqID=%q traceparent=%q role=%q", seenReqID, seenTraceparent, seenRole)
	}
	if resp.BootID != "boot-1" || !resp.Draining {
		t.Fatalf("unexpected PingResponse fields: %+v", resp)
	}

	// Absent or invalid (control-char / oversized) X-Request-ID triggers fresh ID generation and response echo.
	reqBad := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
	reqBad.Header.Set(RequestIDHeader, "bad\r\nid")
	reqBad.Header.Set(TraceparentHeader, strings.Repeat("a", 200))
	recBad := httptest.NewRecorder()
	var ctxID, ctxTP string
	RequestIDMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctxID = RequestIDFromContext(r.Context())
		ctxTP = TraceparentFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recBad, reqBad)
	if ctxID == "" || ctxID == "bad\r\nid" || recBad.Header().Get(RequestIDHeader) != ctxID {
		t.Fatalf("expected sanitized generated request ID echoed on response, got ctx=%q hdr=%q", ctxID, recBad.Header().Get(RequestIDHeader))
	}
	if ctxTP != "" {
		t.Fatalf("expected oversized traceparent to be dropped, got %q", ctxTP)
	}
}

func TestProtocolContract_NewFieldsRoundTrip(t *testing.T) {
	push := PushConfigRequest{
		ConfigHash: "h1",
		Active:     true,
		Drain:      true,
		Modules:    []string{"livestatus", "influxdb"},
		Peers: PeerDirectory{
			Brokers: []PeerEndpoint{{Name: "b1", Role: domain.RoleBroker, Modules: []string{"webui"}}},
		},
	}
	var pushOut PushConfigRequest
	raw, _ := json.Marshal(push)
	if err := json.Unmarshal(raw, &pushOut); err != nil {
		t.Fatal(err)
	}
	if !pushOut.Drain || len(pushOut.Modules) != 2 || len(pushOut.Peers.Brokers[0].Modules) != 1 {
		t.Fatalf("PushConfigRequest round-trip mismatch: %+v", pushOut)
	}

	broks := BrokBatchResponse{LastSeq: 7, Draining: true}
	var broksOut BrokBatchResponse
	raw, _ = json.Marshal(broks)
	if err := json.Unmarshal(raw, &broksOut); err != nil || !broksOut.Draining {
		t.Fatalf("BrokBatchResponse round-trip mismatch: %+v err=%v", broksOut, err)
	}

	save := SaveConfigFileRequest{Path: "hosts/a.cfg", Content: "x", ExpectedSHA256: "abc", LeaderEpoch: 9}
	var saveOut SaveConfigFileRequest
	raw, _ = json.Marshal(save)
	if err := json.Unmarshal(raw, &saveOut); err != nil || saveOut.LeaderEpoch != 9 {
		t.Fatalf("SaveConfigFileRequest round-trip mismatch: %+v err=%v", saveOut, err)
	}

	del := DeleteConfigFileRequest{Path: "hosts/a.cfg", Author: "admin", ExpectedSHA256: "abc", LeaderEpoch: 11}
	var delOut DeleteConfigFileRequest
	raw, _ = json.Marshal(del)
	if err := json.Unmarshal(raw, &delOut); err != nil || delOut != del {
		t.Fatalf("DeleteConfigFileRequest round-trip mismatch: %+v err=%v", delOut, err)
	}

	verr := ValidationErrorResponse{
		Error:  "validation failed",
		Code:   "validation_failed",
		Issues: []config.ValidationIssue{{Severity: "error", Object: "host/web-01", File: "hosts.cfg", Line: 12, Message: "missing check_command"}},
	}
	var verrOut ValidationErrorResponse
	raw, _ = json.Marshal(verr)
	if err := json.Unmarshal(raw, &verrOut); err != nil || len(verrOut.Issues) != 1 || verrOut.Code != "validation_failed" {
		t.Fatalf("ValidationErrorResponse round-trip mismatch: %+v err=%v", verrOut, err)
	}
}

func TestClient_GzipProtocolHeaderAndEOFFailClosed(t *testing.T) {
	var seenVersion, seenRole, seenEncoding string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /rpc/config", func(w http.ResponseWriter, r *http.Request) {
		seenVersion = r.Header.Get(ProtocolVersionHeader)
		seenRole = r.Header.Get(RoleHeader)
		seenEncoding = r.Header.Get("Content-Encoding")
		var req PushConfigRequest
		if err := DecodeJSONWithLimit(w, r, &req, 0); err != nil {
			WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if req.LeaderEpoch != 7 || req.SchedulerEpoch != 3 {
			WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "missing epochs"})
			return
		}
		WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("GET /rpc/broks", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") == "99" {
			// Empty 200 OK body must NEVER decode silently as LastSeq=0!
			w.WriteHeader(http.StatusOK)
			return
		}
		// Gzipped JSON response.
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		gw := gzip.NewWriter(w)
		_ = json.NewEncoder(gw).Encode(BrokBatchResponse{LastSeq: 42, LeaderEpoch: 5, SchedulerEpoch: 2})
		_ = gw.Close()
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	cli, err := NewClientWithOptions(ClientOptions{
		Token:        "tok",
		Timeout:      5 * time.Second,
		Role:         "arbiter",
		GzipRequests: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := cli.PushConfig(context.Background(), srv.URL, PushConfigRequest{
		ConfigHash:     "abc",
		Active:         true,
		LeaderEpoch:    7,
		SchedulerEpoch: 3,
	}); err != nil {
		t.Fatalf("gzip PushConfig failed: %v", err)
	}
	if seenVersion != ProtocolVersion || seenRole != "arbiter" || seenEncoding != "gzip" {
		t.Fatalf("unexpected headers: version=%q role=%q encoding=%q", seenVersion, seenRole, seenEncoding)
	}

	// Gzipped response decodes cleanly including epoch fields.
	batch, err := cli.FetchBroks(context.Background(), srv.URL, 10, 100)
	if err != nil {
		t.Fatalf("FetchBroks gzip response failed: %v", err)
	}
	if batch.LastSeq != 42 || batch.LeaderEpoch != 5 || batch.SchedulerEpoch != 2 {
		t.Fatalf("unexpected BrokBatchResponse: %+v", batch)
	}

	// Empty 200 OK body when dst != nil MUST return an unexpected EOF error!
	_, err = cli.FetchBroks(context.Background(), srv.URL, 99, 100)
	if err == nil || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected io.ErrUnexpectedEOF on empty 200 OK body, got: %v", err)
	}
}

func TestReloadableTLS_HotRotatesCertWithoutRestart(t *testing.T) {
	dir := t.TempDir()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "rotate-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatal(err)
	}

	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")

	writeServerCert := func(serial int64, cn string) {
		t.Helper()
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: cn},
			IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
			DNSNames:     []string{"localhost"},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &k.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		keyDER, err := x509.MarshalECPrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeServerCert(100, "srv-v1")

	rel, err := NewReloadableTLSConfig(TLSConfig{CertFile: certFile, KeyFile: keyFile})
	if err != nil {
		t.Fatalf("NewReloadableTLSConfig: %v", err)
	}
	srvTLS, err := rel.ServerTLSConfig()
	if err != nil {
		t.Fatalf("ServerTLSConfig: %v", err)
	}
	if srvTLS.MinVersion < tls.VersionTLS12 {
		t.Fatalf("expected MinVersion >= TLS 1.2, got %#x", srvTLS.MinVersion)
	}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
	srv.TLS = srvTLS
	srv.StartTLS()
	defer srv.Close()

	caPool := x509.NewCertPool()
	caPool.AddCert(caCert)
	dialCN := func() string {
		t.Helper()
		conn, err := tls.Dial("tcp", srv.Listener.Addr().String(), &tls.Config{
			RootCAs:    caPool,
			ServerName: "127.0.0.1",
			MinVersion: tls.VersionTLS12,
		})
		if err != nil {
			t.Fatalf("tls.Dial: %v", err)
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0].Subject.CommonName
	}

	if cn := dialCN(); cn != "srv-v1" {
		t.Fatalf("expected initial server cert CN srv-v1, got %q", cn)
	}

	// Rotate certificate on disk with bumped mtime and verify live reload without restarting srv.
	writeServerCert(200, "srv-v2")
	future := time.Now().Add(5 * time.Second)
	_ = os.Chtimes(certFile, future, future)
	_ = os.Chtimes(keyFile, future, future)

	if cn := dialCN(); cn != "srv-v2" {
		t.Fatalf("expected rotated server cert CN srv-v2, got %q", cn)
	}
}
