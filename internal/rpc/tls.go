// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"sync"
	"time"
)

// TLSConfig configures optional TLS and mutual TLS (mTLS) for inter-daemon RPC.
type TLSConfig struct {
	CertFile           string
	KeyFile            string
	CAFile             string
	InsecureSkipVerify bool
}

// Enabled reports whether any TLS parameters are configured.
func (c TLSConfig) Enabled() bool {
	return c.CertFile != "" || c.KeyFile != "" || c.CAFile != "" || c.InsecureSkipVerify
}

type fileStamp struct {
	modTime time.Time
	size    int64
}

func statStamp(path string) (fileStamp, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, err
	}
	return fileStamp{modTime: info.ModTime(), size: info.Size()}, nil
}

// ReloadableTLS manages hot-reloadable X.509 keypairs and CA pools backed by
// file mtime/size checks as well as explicit Reload() calls so certificates rotate
// without restarting daemons.
type ReloadableTLS struct {
	cfg TLSConfig

	mu        sync.RWMutex
	cert      *tls.Certificate
	certStamp fileStamp
	keyStamp  fileStamp
	caPool    *x509.CertPool
	caStamp   fileStamp
}

// NewReloadableTLSConfig validates and loads initial TLS material from cfg and
// returns a ReloadableTLS handle that transparently reloads certificates when
// rotated on disk.
func NewReloadableTLSConfig(cfg TLSConfig) (*ReloadableTLS, error) {
	if (cfg.CertFile != "") != (cfg.KeyFile != "") {
		return nil, fmt.Errorf("rpc tls: both cert_file and key_file must be set together")
	}
	r := &ReloadableTLS{cfg: cfg}
	if err := r.Reload(); err != nil {
		return nil, err
	}
	return r, nil
}

// Reload unconditionally reloads keypair and CA files from disk. If a reload fails,
// any previously loaded credentials remain active and the error is returned.
func (r *ReloadableTLS) Reload() error {
	var (
		newCert      *tls.Certificate
		newCertStamp fileStamp
		newKeyStamp  fileStamp
		newCAPool    *x509.CertPool
		newCAStamp   fileStamp
		err          error
	)

	if r.cfg.CertFile != "" && r.cfg.KeyFile != "" {
		newCertStamp, err = statStamp(r.cfg.CertFile)
		if err != nil {
			return fmt.Errorf("rpc tls: stat cert file: %w", err)
		}
		newKeyStamp, err = statStamp(r.cfg.KeyFile)
		if err != nil {
			return fmt.Errorf("rpc tls: stat key file: %w", err)
		}
		c, loadErr := tls.LoadX509KeyPair(r.cfg.CertFile, r.cfg.KeyFile)
		if loadErr != nil {
			return fmt.Errorf("rpc tls: load keypair: %w", loadErr)
		}
		newCert = &c
	}

	if r.cfg.CAFile != "" {
		newCAStamp, err = statStamp(r.cfg.CAFile)
		if err != nil {
			return fmt.Errorf("rpc tls: stat CA file: %w", err)
		}
		newCAPool, err = loadCertPool(r.cfg.CAFile)
		if err != nil {
			return fmt.Errorf("rpc tls: load CA: %w", err)
		}
	}

	r.mu.Lock()
	if newCert != nil {
		r.cert = newCert
		r.certStamp = newCertStamp
		r.keyStamp = newKeyStamp
	}
	if newCAPool != nil {
		r.caPool = newCAPool
		r.caStamp = newCAStamp
	}
	r.mu.Unlock()
	return nil
}

func (r *ReloadableTLS) getCert() (*tls.Certificate, error) {
	if r.cfg.CertFile == "" || r.cfg.KeyFile == "" {
		return nil, fmt.Errorf("rpc tls: no keypair configured")
	}

	r.mu.RLock()
	curCert := r.cert
	cs, ks := r.certStamp, r.keyStamp
	r.mu.RUnlock()

	curCS, errC := statStamp(r.cfg.CertFile)
	curKS, errK := statStamp(r.cfg.KeyFile)
	if errC == nil && errK == nil && (curCS != cs || curKS != ks || curCert == nil) {
		if err := r.Reload(); err == nil {
			r.mu.RLock()
			curCert = r.cert
			r.mu.RUnlock()
		}
	}
	if curCert == nil {
		return nil, fmt.Errorf("rpc tls: certificate unavailable")
	}
	return curCert, nil
}

func (r *ReloadableTLS) getCAPool() *x509.CertPool {
	if r.cfg.CAFile == "" {
		return nil
	}
	r.mu.RLock()
	curPool := r.caPool
	stamp := r.caStamp
	r.mu.RUnlock()

	if curStamp, err := statStamp(r.cfg.CAFile); err == nil && (curStamp != stamp || curPool == nil) {
		if err := r.Reload(); err == nil {
			r.mu.RLock()
			curPool = r.caPool
			r.mu.RUnlock()
		}
	}
	return curPool
}

// ServerTLSConfig returns a hot-reloadable server *tls.Config enforcing TLS >= 1.2.
// When CAFile is configured, mutual TLS (RequireAndVerifyClientCert) is enforced
// and ClientCAs hot-reloads on handshake via GetConfigForClient.
func (r *ReloadableTLS) ServerTLSConfig() (*tls.Config, error) {
	if r.cfg.CertFile == "" || r.cfg.KeyFile == "" {
		return nil, fmt.Errorf("rpc tls: cert_file and key_file are required for server TLS")
	}
	clientAuth := tls.NoClientCert
	if r.cfg.CAFile != "" {
		clientAuth = tls.RequireAndVerifyClientCert
	}
	nextProtos := []string{"h2", "http/1.1"}
	base := &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: nextProtos,
		ClientCAs:  r.getCAPool(),
		ClientAuth: clientAuth,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return r.getCert()
		},
		// Always serve via GetConfigForClient so hot-reloading works even for
		// IP-literal handshakes (empty SNI) and test harnesses like httptest.StartTLS.
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			return &tls.Config{
				MinVersion: tls.VersionTLS12,
				NextProtos: []string{"h2", "http/1.1"},
				ClientCAs:  r.getCAPool(),
				ClientAuth: clientAuth,
				GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
					return r.getCert()
				},
			}, nil
		},
	}
	return base, nil
}

// ClientTLSConfig returns a hot-reloadable client *tls.Config enforcing TLS >= 1.2.
// When CAFile is configured (and InsecureSkipVerify is false), server certificates
// are verified on every connection (including session resumption) via VerifyConnection
// against the dynamically hot-reloaded CA pool.
func (r *ReloadableTLS) ClientTLSConfig() (*tls.Config, error) {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
	}
	if r.cfg.InsecureSkipVerify {
		cfg.InsecureSkipVerify = true // #nosec G402 -- explicit opt-in via TLSConfig.InsecureSkipVerify
	} else if r.cfg.CAFile != "" {
		// InsecureSkipVerify disables only Go's static RootCAs check; VerifyConnection
		// below performs full x509 chain, expiry, EKU, and hostname verification against
		// the hot-reloadable CA pool on every connection.
		cfg.InsecureSkipVerify = true // #nosec G402 -- paired with strict VerifyConnection using dynamic r.getCAPool()
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			return verifyServerCertificateForHost(cs, cs.ServerName, r.getCAPool())
		}
	}
	if r.cfg.CertFile != "" && r.cfg.KeyFile != "" {
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return r.getCert()
		}
	}
	return cfg, nil
}

func verifyServerCertificateForHost(cs tls.ConnectionState, host string, roots *x509.CertPool) error {
	if len(cs.PeerCertificates) == 0 {
		return fmt.Errorf("rpc tls: server presented no certificates")
	}
	if roots == nil {
		return fmt.Errorf("rpc tls: CA pool unavailable")
	}
	if host == "" {
		return fmt.Errorf("rpc tls: missing server name for certificate verification")
	}
	intermediates := x509.NewCertPool()
	for _, cert := range cs.PeerCertificates[1:] {
		intermediates.AddCert(cert)
	}
	opts := x509.VerifyOptions{
		Roots:         roots,
		Intermediates: intermediates,
		DNSName:       host,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if _, err := cs.PeerCertificates[0].Verify(opts); err != nil {
		return fmt.Errorf("rpc tls: verify server certificate: %w", err)
	}
	return nil
}

// ServerTLSConfig builds a hot-reloadable server *tls.Config requiring TLS >= 1.2.
// When CAFile is non-empty, mutual TLS (mTLS) is enforced via RequireAndVerifyClientCert.
func (c TLSConfig) ServerTLSConfig() (*tls.Config, error) {
	if c.CertFile == "" || c.KeyFile == "" {
		return nil, fmt.Errorf("rpc tls: cert_file and key_file are required for server TLS")
	}
	rel, err := NewReloadableTLSConfig(c)
	if err != nil {
		return nil, err
	}
	return rel.ServerTLSConfig()
}

// ClientTLSConfig builds a hot-reloadable client *tls.Config requiring TLS >= 1.2.
// It loads CAFile into RootCAs if set, loads CertFile+KeyFile for mTLS via
// GetClientCertificate if set, and honors InsecureSkipVerify.
func (c TLSConfig) ClientTLSConfig() (*tls.Config, error) {
	if (c.CertFile != "") != (c.KeyFile != "") {
		return nil, fmt.Errorf("rpc tls: both cert_file and key_file must be set for client mTLS")
	}
	rel, err := NewReloadableTLSConfig(c)
	if err != nil {
		return nil, err
	}
	return rel.ClientTLSConfig()
}

func loadCertPool(caFile string) (*x509.CertPool, error) {
	pemData, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemData) {
		return nil, fmt.Errorf("no valid PEM certificates found in %s", caFile)
	}
	return pool, nil
}
