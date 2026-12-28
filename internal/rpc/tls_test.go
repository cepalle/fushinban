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
	if srvTLS.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Fatalf("expected ClientAuth RequireAndVerifyClientCert, got %v", srvTLS.ClientAuth)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /rpc/ping", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, PingResponse{
			Info:       domain.DaemonInfo{Name: "broker-1", Role: domain.RoleBroker, Healthy: true},
			ConfigHash: "sha256:abc123",
		})
	})
	mux.HandleFunc("POST /rpc/retention", func(w http.ResponseWriter, r *http.Request) {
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
	})

	srv := httptest.NewUnstartedServer(AuthMiddleware(rpcToken, mux))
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

	t.Run("client without client cert fails TLS handshake", func(t *testing.T) {
		client, err := NewClientWithTLS(rpcToken, 5*time.Second, TLSConfig{
			CAFile: pki.caFile,
		})
		if err != nil {
			t.Fatalf("NewClientWithTLS failed: %v", err)
		}
		_, err = client.Ping(ctx, srv.URL)
		if err == nil {
			t.Fatal("expected TLS handshake failure when client presents no certificate")
		}
		if strings.Contains(err.Error(), "returned HTTP") {
			t.Fatalf("expected transport/TLS handshake error, got HTTP error: %v", err)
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
