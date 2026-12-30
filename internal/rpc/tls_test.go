// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

type testPKIFiles struct {
	caFile            string
	serverCertFile    string
	serverKeyFile     string
	clientCertFile    string
	clientKeyFile     string
	untrustedCertFile string
	untrustedKeyFile  string
}

func generateTestPKI(t *testing.T) testPKIFiles {
	t.Helper()
	dir := t.TempDir()

	writeCertAndKey := func(prefix string, der []byte, key *ecdsa.PrivateKey) (string, string) {
		t.Helper()
		certPath := filepath.Join(dir, prefix+".crt")
		keyPath := filepath.Join(dir, prefix+".key")

		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
			t.Fatalf("write %s: %v", certPath, err)
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatalf("marshal key %s: %v", prefix, err)
		}
		keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
		if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
			t.Fatalf("write %s: %v", keyPath, err)
		}
		return certPath, keyPath
	}

	makeCA := func(cn string, serial int64) (*x509.Certificate, []byte, *ecdsa.PrivateKey) {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("generate CA key: %v", err)
		}
		tmpl := &x509.Certificate{
			SerialNumber:          big.NewInt(serial),
			Subject:               pkix.Name{CommonName: cn},
			NotBefore:             time.Now().Add(-time.Hour),
			NotAfter:              time.Now().Add(time.Hour),
			KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
			BasicConstraintsValid: true,
			IsCA:                  true,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatalf("create CA cert: %v", err)
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatalf("parse CA cert: %v", err)
		}
		return cert, der, key
	}

	caCert, caDER, caKey := makeCA("shinken-test-ca", 1)
	caFile := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatalf("write ca.crt: %v", err)
	}

	// Server certificate with SAN 127.0.0.1.
	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate server key: %v", err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create server cert: %v", err)
	}
	srvCertFile, srvKeyFile := writeCertAndKey("server", srvDER, srvKey)

	// Valid client certificate signed by the same CA.
	cliKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}
	cliTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "shinken-test-client"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	cliDER, err := x509.CreateCertificate(rand.Reader, cliTmpl, caCert, &cliKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create client cert: %v", err)
	}
	cliCertFile, cliKeyFile := writeCertAndKey("client", cliDER, cliKey)

	// Untrusted client certificate signed by a rogue CA.
	rogueCACert, _, rogueCAKey := makeCA("rogue-ca", 10)
	rogueCliKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate rogue client key: %v", err)
	}
	rogueCliTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(11),
		Subject:      pkix.Name{CommonName: "rogue-client"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	rogueCliDER, err := x509.CreateCertificate(rand.Reader, rogueCliTmpl, rogueCACert, &rogueCliKey.PublicKey, rogueCAKey)
	if err != nil {
		t.Fatalf("create rogue client cert: %v", err)
	}
	untrustedCertFile, untrustedKeyFile := writeCertAndKey("rogue-client", rogueCliDER, rogueCliKey)

	return testPKIFiles{
		caFile:            caFile,
		serverCertFile:    srvCertFile,
		serverKeyFile:     srvKeyFile,
		clientCertFile:    cliCertFile,
		clientKeyFile:     cliKeyFile,
		untrustedCertFile: untrustedCertFile,
		untrustedKeyFile:  untrustedKeyFile,
	}
}

func TestTLS_MutualTLSAndAuth(t *testing.T) {
	pki := generateTestPKI(t)
	const rpcToken = "super-secret-rpc-token"

	serverTLSCfg := TLSConfig{
		CertFile: pki.serverCertFile,
		KeyFile:  pki.serverKeyFile,
		CAFile:   pki.caFile,
	}
	if !serverTLSCfg.Enabled() {
		t.Fatal("expected server TLSConfig to be enabled")
	}
	srvTLS, err := serverTLSCfg.ServerTLSConfig()
	if err != nil {
		t.Fatalf("ServerTLSConfig failed: %v", err)
	}
	if srvTLS.MinVersion < tls.VersionTLS12 {
		t.Fatalf("expected MinVersion >= TLS 1.2, got %#x", srvTLS.MinVersion)
	}
	if srvTLS.ClientAuth != tls.VerifyClientCertIfGiven {
		t.Fatalf("expected ClientAuth VerifyClientCertIfGiven, got %v", srvTLS.ClientAuth)
	}

	mux := http.NewServeMux()
	RegisterHealthEndpoints(mux, nil)
	mtlsAuth := DaemonAuthMiddleware(rpcToken, AuthOptions{RequireMTLS: true})
	mux.Handle("GET /rpc/ping", mtlsAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, PingResponse{
			Info:       domain.DaemonInfo{Name: "broker-1", Role: domain.RoleBroker, Healthy: true},
			ConfigHash: "sha256:abc123",
		})
	})))
	mux.Handle("POST /rpc/retention", mtlsAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req RetentionRequest
		if err := DecodeJSON(r, &req); err != nil {
			WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		WriteJSON(w, http.StatusOK, domain.RetentionSnapshot{
			SchedulerName: req.SchedulerName,
			Hosts: []domain.HostStatus{
				{Name: "web-01", State: domain.HostUp},
			},
		})
	})))
	mux.Handle("GET /metrics", MetricsHandler(rpcToken, AuthOptions{RequireMTLS: true, MetricsToken: "scrape-secret"}, func() domain.DaemonInfo {
		return domain.DaemonInfo{Name: "broker-1", Role: domain.RoleBroker, Healthy: true}
	}))

	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = srvTLS
	srv.StartTLS()
	defer srv.Close()

	ctx := context.Background()

	t.Run("valid mTLS client and token succeeds on ping and retention", func(t *testing.T) {
		client, err := NewClientWithTLS(rpcToken, 5*time.Second, TLSConfig{
			CertFile: pki.clientCertFile,
			KeyFile:  pki.clientKeyFile,
			CAFile:   pki.caFile,
		})
		if err != nil {
			t.Fatalf("NewClientWithTLS failed: %v", err)
		}

		pingResp, err := client.Ping(ctx, srv.URL)
		if err != nil {
			t.Fatalf("mTLS Ping failed: %v", err)
		}
		if pingResp.Info.Name != "broker-1" || pingResp.ConfigHash != "sha256:abc123" {
			t.Fatalf("unexpected PingResponse: %+v", pingResp)
		}

		snap, err := client.FetchRetention(ctx, srv.URL, RetentionRequest{
			SchedulerName: "sched-1",
			HostNames:     []string{"web-01"},
		})
		if err != nil {
			t.Fatalf("mTLS FetchRetention failed: %v", err)
		}
		if snap.SchedulerName != "sched-1" || len(snap.Hosts) != 1 || snap.Hosts[0].Name != "web-01" {
			t.Fatalf("unexpected RetentionSnapshot: %+v", snap)
		}
	})

	t.Run("client without client cert succeeds on healthz/readyz but gets 401 on rpc and metrics", func(t *testing.T) {
		client, err := NewClientWithTLS(rpcToken, 5*time.Second, TLSConfig{
			CAFile: pki.caFile,
		})
		if err != nil {
			t.Fatalf("NewClientWithTLS failed: %v", err)
		}
		// Kubelet-style HTTPS probes (no client cert, no token) succeed on /healthz and /readyz.
		probeClient, err := NewClientWithTLS("", 5*time.Second, TLSConfig{CAFile: pki.caFile})
		if err != nil {
			t.Fatalf("probe client failed: %v", err)
		}
		var hBody map[string]string
		if err := probeClient.GetJSON(ctx, srv.URL+"/healthz", &hBody); err != nil || hBody["status"] != "ok" {
			t.Fatalf("HTTPS /healthz without client cert failed: body=%+v err=%v", hBody, err)
		}
		var rBody map[string]string
		if err := probeClient.GetJSON(ctx, srv.URL+"/readyz", &rBody); err != nil || rBody["status"] != "ok" {
			t.Fatalf("HTTPS /readyz without client cert failed: body=%+v err=%v", rBody, err)
		}

		// RPC route fails closed with HTTP 401 even when valid RPC token is provided.
		_, err = client.Ping(ctx, srv.URL)
		if !IsHTTPStatus(err, http.StatusUnauthorized) {
			t.Fatalf("expected HTTP 401 when client presents no certificate on /rpc/ping, got: %v", err)
		}

		// /metrics also fails closed with HTTP 401 even with valid MetricsToken when RequireMTLS=true.
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/metrics", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer scrape-secret")
		resp, err := probeClient.httpClient.Do(req)
		if err != nil {
			t.Fatalf("GET /metrics failed: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected HTTP 401 on /metrics without client cert when RequireMTLS=true, got %d", resp.StatusCode)
		}
	})

	t.Run("StrictServerTLSConfig rejects client without cert at TLS handshake", func(t *testing.T) {
		strictTLS, err := serverTLSCfg.StrictServerTLSConfig()
		if err != nil {
			t.Fatalf("StrictServerTLSConfig failed: %v", err)
		}
		if strictTLS.ClientAuth != tls.RequireAndVerifyClientCert {
			t.Fatalf("expected RequireAndVerifyClientCert, got %v", strictTLS.ClientAuth)
		}
		strictSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			WriteOK(w)
		}))
		strictSrv.TLS = strictTLS
		strictSrv.StartTLS()
		defer strictSrv.Close()

		client, err := NewClientWithTLS(rpcToken, 5*time.Second, TLSConfig{CAFile: pki.caFile})
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.Ping(ctx, strictSrv.URL)
		if err == nil || strings.Contains(err.Error(), "returned HTTP") {
			t.Fatalf("expected TLS handshake failure without client cert on StrictServerTLSConfig, got: %v", err)
		}
	})

	t.Run("client with untrusted client cert fails TLS handshake", func(t *testing.T) {
		client, err := NewClientWithTLS(rpcToken, 5*time.Second, TLSConfig{
			CertFile: pki.untrustedCertFile,
			KeyFile:  pki.untrustedKeyFile,
			CAFile:   pki.caFile,
		})
		if err != nil {
			t.Fatalf("NewClientWithTLS failed: %v", err)
		}
		_, err = client.Ping(ctx, srv.URL)
		if err == nil {
			t.Fatal("expected TLS handshake failure for client cert signed by untrusted CA")
		}
		if strings.Contains(err.Error(), "returned HTTP") {
			t.Fatalf("expected transport/TLS handshake error, got HTTP error: %v", err)
		}
	})

	t.Run("mTLS client with wrong token gets HTTP 401", func(t *testing.T) {
		client, err := NewClientWithTLS("wrong-token", 5*time.Second, TLSConfig{
			CertFile: pki.clientCertFile,
			KeyFile:  pki.clientKeyFile,
			CAFile:   pki.caFile,
		})
		if err != nil {
			t.Fatalf("NewClientWithTLS failed: %v", err)
		}
		_, err = client.Ping(ctx, srv.URL)
		if err == nil {
			t.Fatal("expected HTTP 401 error for wrong token")
		}
		if !strings.Contains(err.Error(), "HTTP 401") {
			t.Fatalf("expected HTTP 401 error, got: %v", err)
		}
	})
}

func TestTLS_OneWayAndConfigValidation(t *testing.T) {
	pki := generateTestPKI(t)

	if (TLSConfig{}).Enabled() {
		t.Fatal("zero TLSConfig must report Enabled() == false")
	}
	if !(TLSConfig{CAFile: pki.caFile}).Enabled() {
		t.Fatal("TLSConfig with CAFile must report Enabled() == true")
	}
	if !(TLSConfig{InsecureSkipVerify: true}).Enabled() {
		t.Fatal("TLSConfig with InsecureSkipVerify must report Enabled() == true")
	}

	// ServerTLSConfig validation errors.
	if _, err := (TLSConfig{}).ServerTLSConfig(); err == nil {
		t.Fatal("expected error from ServerTLSConfig without cert/key")
	}
	if _, err := (TLSConfig{CertFile: pki.serverCertFile}).ServerTLSConfig(); err == nil {
		t.Fatal("expected error from ServerTLSConfig without key")
	}

	badCA := filepath.Join(t.TempDir(), "bad-ca.pem")
	if err := os.WriteFile(badCA, []byte("not-a-pem-cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (TLSConfig{
		CertFile: pki.serverCertFile,
		KeyFile:  pki.serverKeyFile,
		CAFile:   badCA,
	}).ServerTLSConfig(); err == nil {
		t.Fatal("expected error from ServerTLSConfig with invalid CA PEM")
	}

	// ClientTLSConfig validation errors.
	if _, err := (TLSConfig{CertFile: pki.clientCertFile}).ClientTLSConfig(); err == nil {
		t.Fatal("expected error from ClientTLSConfig when KeyFile missing")
	}
	if _, err := (TLSConfig{CAFile: badCA}).ClientTLSConfig(); err == nil {
		t.Fatal("expected error from ClientTLSConfig with invalid CA PEM")
	}

	// One-way TLS server (no CAFile -> ClientAuth == NoClientCert).
	srvTLS, err := (TLSConfig{
		CertFile: pki.serverCertFile,
		KeyFile:  pki.serverKeyFile,
	}).ServerTLSConfig()
	if err != nil {
		t.Fatalf("one-way ServerTLSConfig failed: %v", err)
	}
	if srvTLS.ClientAuth != tls.NoClientCert {
		t.Fatalf("expected NoClientCert when CAFile empty, got %v", srvTLS.ClientAuth)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /rpc/ping", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, PingResponse{ConfigHash: "ok"})
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = srvTLS
	srv.StartTLS()
	defer srv.Close()

	// Client verifying server via CAFile (no client cert).
	cliCA, err := NewClientWithTLS("", 5*time.Second, TLSConfig{CAFile: pki.caFile})
	if err != nil {
		t.Fatalf("NewClientWithTLS CA-only failed: %v", err)
	}
	if resp, err := cliCA.Ping(context.Background(), srv.URL); err != nil || resp.ConfigHash != "ok" {
		t.Fatalf("CA-verified ping failed: resp=%+v err=%v", resp, err)
	}

	// Client with InsecureSkipVerify succeeds without CAFile.
	cliInsecure, err := NewClientWithTLS("", 5*time.Second, TLSConfig{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("NewClientWithTLS insecure failed: %v", err)
	}
	if resp, err := cliInsecure.Ping(context.Background(), srv.URL); err != nil || resp.ConfigHash != "ok" {
		t.Fatalf("insecure ping failed: resp=%+v err=%v", resp, err)
	}

	// Plain HTTP still works with NewClientWithTLS when TLSConfig is empty.
	plainSrv := httptest.NewServer(mux)
	defer plainSrv.Close()
	plainCli, err := NewClientWithTLS("", 5*time.Second, TLSConfig{})
	if err != nil {
		t.Fatalf("NewClientWithTLS empty config failed: %v", err)
	}
	if resp, err := plainCli.Ping(context.Background(), plainSrv.URL); err != nil || resp.ConfigHash != "ok" {
		t.Fatalf("plain HTTP ping failed: resp=%+v err=%v", resp, err)
	}
}

func TestReloadableTLS_ServerNextProtosPreservesHTTP2(t *testing.T) {
	pki := generateTestPKI(t)
	rel, err := NewReloadableTLSConfig(TLSConfig{
		CertFile: pki.serverCertFile,
		KeyFile:  pki.serverKeyFile,
		CAFile:   pki.caFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvTLS, err := rel.ServerTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	checkProtos := func(label string, protos []string) {
		t.Helper()
		if len(protos) != 2 || protos[0] != "h2" || protos[1] != "http/1.1" {
			t.Fatalf("%s: expected NextProtos [h2 http/1.1], got %v", label, protos)
		}
	}
	checkProtos("base", srvTLS.NextProtos)
	if srvTLS.GetConfigForClient == nil {
		t.Fatal("expected GetConfigForClient to be configured")
	}
	perClient, err := srvTLS.GetConfigForClient(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatalf("GetConfigForClient failed: %v", err)
	}
	checkProtos("GetConfigForClient", perClient.NextProtos)

	// Verify real mTLS client negotiates HTTP/2 when server enables HTTP/2.
	var gotProto string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotProto = r.Proto
		WriteJSON(w, http.StatusOK, PingResponse{ConfigHash: "h2-ok"})
	}))
	srv.EnableHTTP2 = true
	srv.TLS = srvTLS
	srv.StartTLS()
	defer srv.Close()

	cli, err := NewClientWithTLS("", 5*time.Second, TLSConfig{
		CertFile: pki.clientCertFile,
		KeyFile:  pki.clientKeyFile,
		CAFile:   pki.caFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := cli.Ping(context.Background(), srv.URL); err != nil || resp.ConfigHash != "h2-ok" {
		t.Fatalf("HTTP/2 mTLS ping failed: resp=%+v err=%v", resp, err)
	}
	if gotProto != "HTTP/2.0" {
		t.Fatalf("expected HTTP/2.0 over mTLS, got %q", gotProto)
	}
}

func TestReloadableTLS_ClientCARotationAndStrictVerification(t *testing.T) {
	dir := t.TempDir()

	makeCA := func(cn string, serial int64) (*x509.Certificate, []byte, *ecdsa.PrivateKey) {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber:          big.NewInt(serial),
			Subject:               pkix.Name{CommonName: cn},
			NotBefore:             time.Now().Add(-time.Hour),
			NotAfter:              time.Now().Add(24 * time.Hour),
			KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
			BasicConstraintsValid: true,
			IsCA:                  true,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return cert, der, key
	}

	writeLeaf := func(prefix string, caCert *x509.Certificate, caKey *ecdsa.PrivateKey, serial int64, ip string, dns string, notBefore, notAfter time.Time) (string, string, *x509.Certificate) {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: dns},
			NotBefore:    notBefore,
			NotAfter:     notAfter,
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		if ip != "" {
			tmpl.IPAddresses = []net.IP{net.ParseIP(ip)}
		}
		if dns != "" {
			tmpl.DNSNames = []string{dns}
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		certPath := filepath.Join(dir, prefix+".crt")
		keyPath := filepath.Join(dir, prefix+".key")
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
			t.Fatal(err)
		}
		return certPath, keyPath, parsed
	}

	ca1, ca1DER, ca1Key := makeCA("ca-v1", 1)
	ca2, ca2DER, ca2Key := makeCA("ca-v2", 2)

	caFile := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca1DER}), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	srvCertFile, srvKeyFile, _ := writeLeaf("srv", ca1, ca1Key, 10, "127.0.0.1", "localhost", now.Add(-time.Hour), now.Add(24*time.Hour))
	srv2CertFile, srv2KeyFile, _ := writeLeaf("srv2", ca2, ca2Key, 20, "127.0.0.1", "localhost", now.Add(-time.Hour), now.Add(24*time.Hour))
	_, _, wrongHostCert := writeLeaf("wrong-host", ca1, ca1Key, 30, "", "other.internal", now.Add(-time.Hour), now.Add(24*time.Hour))
	_, _, expiredCert := writeLeaf("expired", ca1, ca1Key, 40, "127.0.0.1", "localhost", now.Add(-48*time.Hour), now.Add(-24*time.Hour))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /rpc/ping", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, PingResponse{ConfigHash: "rotated"})
	})

	srv1TLS, err := (TLSConfig{CertFile: srvCertFile, KeyFile: srvKeyFile}).ServerTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	srv1 := httptest.NewUnstartedServer(mux)
	srv1.TLS = srv1TLS
	srv1.StartTLS()
	defer srv1.Close()

	srv2TLS, err := (TLSConfig{CertFile: srv2CertFile, KeyFile: srv2KeyFile}).ServerTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	srv2 := httptest.NewUnstartedServer(mux)
	srv2.TLS = srv2TLS
	srv2.StartTLS()
	defer srv2.Close()

	cli, err := NewClientWithTLS("", 5*time.Second, TLSConfig{CAFile: caFile})
	if err != nil {
		t.Fatal(err)
	}
	var clockMu sync.Mutex
	fakeNow := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	cli.tlsRel.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return fakeNow
	}
	cli.tlsRel.mu.Lock()
	cli.tlsRel.lastCACheck = fakeNow
	cli.tlsRel.mu.Unlock()
	ctx := context.Background()

	// Initially trusts CA1 only.
	if resp, err := cli.Ping(ctx, srv1.URL); err != nil || resp.ConfigHash != "rotated" {
		t.Fatalf("expected initial CA1 ping success, got resp=%+v err=%v", resp, err)
	}
	if _, err := cli.Ping(ctx, srv2.URL); err == nil {
		t.Fatal("expected CA2 server to fail verification before CA rotation")
	}

	// Rotate CA file on disk to CA2 (bumped mtime). Within the 1s debounce window,
	// ReloadableTLS does not re-stat on every handshake; once the interval elapses,
	// the next connection automatically picks up CA2.
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca2DER}), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(5 * time.Second)
	_ = os.Chtimes(caFile, future, future)
	cli.CloseIdleConnections()

	if _, err := cli.Ping(ctx, srv2.URL); err == nil {
		t.Fatal("expected CA2 handshake to remain debounced immediately after rotation")
	}
	clockMu.Lock()
	fakeNow = fakeNow.Add(defaultTLSStatInterval + 100*time.Millisecond)
	clockMu.Unlock()

	if resp, err := cli.Ping(ctx, srv2.URL); err != nil || resp.ConfigHash != "rotated" {
		t.Fatalf("expected CA2 ping success after dynamic CA rotation, got resp=%+v err=%v", resp, err)
	}
	if _, err := cli.Ping(ctx, srv1.URL); err == nil {
		t.Fatal("expected old CA1 server to fail verification after rotating strictly to CA2")
	}

	// Direct VerifyConnection checks: hostname mismatch, expiry, and empty ServerName must fail.
	ca1Pool := x509.NewCertPool()
	ca1Pool.AddCert(ca1)
	if err := verifyServerCertificateForHost(tls.ConnectionState{PeerCertificates: []*x509.Certificate{wrongHostCert}}, "127.0.0.1", ca1Pool); err == nil {
		t.Fatal("expected wrong hostname cert to fail verification")
	}
	if err := verifyServerCertificateForHost(tls.ConnectionState{PeerCertificates: []*x509.Certificate{expiredCert}}, "127.0.0.1", ca1Pool); err == nil {
		t.Fatal("expected expired cert to fail verification")
	}
	if err := verifyServerCertificateForHost(tls.ConnectionState{PeerCertificates: []*x509.Certificate{expiredCert}}, "", ca1Pool); err == nil {
		t.Fatal("expected empty ServerName to fail verification")
	}
}

func TestReloadableTLS_ConcurrentReloadAndDebounce(t *testing.T) {
	pki := generateTestPKI(t)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	curNow := now

	rel, err := NewReloadableTLSConfig(TLSConfig{
		CertFile: pki.serverCertFile,
		KeyFile:  pki.serverKeyFile,
		CAFile:   pki.caFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	rel.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}

	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%4 == 0 {
				_ = rel.Reload()
				return
			}
			if _, err := rel.getCert(); err != nil {
				t.Errorf("getCert failed: %v", err)
			}
			if rel.getCAPool() == nil {
				t.Error("getCAPool returned nil")
			}
		}(i)
	}
	wg.Wait()

	// Advance clock past statInterval and confirm concurrent callers remain race-free.
	clockMu.Lock()
	curNow = curNow.Add(2 * time.Second)
	clockMu.Unlock()
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := rel.getCert(); err != nil {
				t.Errorf("getCert after advance failed: %v", err)
			}
			if rel.getCAPool() == nil {
				t.Error("getCAPool after advance returned nil")
			}
		}()
	}
	wg.Wait()
}
