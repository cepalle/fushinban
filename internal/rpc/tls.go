// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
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

const (
	defaultTLSStatInterval = time.Second
	tlsReloadWarnInterval  = time.Minute
)

// ReloadableTLS manages hot-reloadable X.509 keypairs and CA pools backed by
// debounced file mtime/size checks as well as explicit Reload() calls so
// certificates rotate without restarting daemons or hammering os.Stat.
type ReloadableTLS struct {
	cfg          TLSConfig
	statInterval time.Duration
	nowFn        func() time.Time

	reloadMu sync.Mutex // serializes disk reads/parses and prevents thundering-herd reloads

	mu              sync.RWMutex
	cert            *tls.Certificate
	certStamp       fileStamp
	keyStamp        fileStamp
	lastCertCheck   time.Time
	caPool          *x509.CertPool
	caStamp         fileStamp
	lastCACheck     time.Time
	lastCertWarnAt  time.Time
	lastCAWarnAt    time.Time
	serverCfg       *tls.Config
	strictServerCfg *tls.Config
}

func (r *ReloadableTLS) now() time.Time {
	if r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

func (r *ReloadableTLS) effectiveStatInterval() time.Duration {
	if r.statInterval > 0 {
		return r.statInterval
	}
	return defaultTLSStatInterval
}

// NewReloadableTLSConfig validates and loads initial TLS material from cfg and
// returns a ReloadableTLS handle that transparently reloads certificates when
// rotated on disk.
func NewReloadableTLSConfig(cfg TLSConfig) (*ReloadableTLS, error) {
	if (cfg.CertFile != "") != (cfg.KeyFile != "") {
		return nil, fmt.Errorf("rpc tls: both cert_file and key_file must be set together")
	}
	r := &ReloadableTLS{
		cfg:          cfg,
		statInterval: defaultTLSStatInterval,
	}
	if err := r.Reload(); err != nil {
		return nil, err
	}
	return r, nil
}

// Reload unconditionally reloads keypair and CA files from disk. If a reload fails,
// any previously loaded credentials remain active and the error is returned.
func (r *ReloadableTLS) Reload() error {
	r.reloadMu.Lock()
	defer r.reloadMu.Unlock()

	checkedAt := r.now()
	var (
		newCert      *tls.Certificate
		newCertStamp fileStamp
		newKeyStamp  fileStamp
		newCAPool    *x509.CertPool
		newCAStamp   fileStamp
		certChecked  bool
		caChecked    bool
		certErr      error
		caErr        error
	)

	if r.cfg.CertFile != "" && r.cfg.KeyFile != "" {
		certChecked = true
		var err error
		if newCertStamp, err = statStamp(r.cfg.CertFile); err != nil {
			certErr = fmt.Errorf("rpc tls: stat cert file: %w", err)
		} else if newKeyStamp, err = statStamp(r.cfg.KeyFile); err != nil {
			certErr = fmt.Errorf("rpc tls: stat key file: %w", err)
		} else if c, loadErr := tls.LoadX509KeyPair(r.cfg.CertFile, r.cfg.KeyFile); loadErr != nil {
			certErr = fmt.Errorf("rpc tls: load keypair: %w", loadErr)
		} else {
			newCert = &c
		}
	}

	if r.cfg.CAFile != "" {
		caChecked = true
		var err error
		if newCAStamp, err = statStamp(r.cfg.CAFile); err != nil {
			caErr = fmt.Errorf("rpc tls: stat CA file: %w", err)
		} else if newCAPool, err = loadCertPool(r.cfg.CAFile); err != nil {
			caErr = fmt.Errorf("rpc tls: load CA: %w", err)
		}
	}

	r.mu.Lock()
	if certChecked {
		r.lastCertCheck = checkedAt
	}
	if caChecked {
		r.lastCACheck = checkedAt
	}
	updated := false
	if newCert != nil {
		r.cert = newCert
		r.certStamp = newCertStamp
		r.keyStamp = newKeyStamp
		updated = true
	}
	if newCAPool != nil {
		r.caPool = newCAPool
		r.caStamp = newCAStamp
		updated = true
	}
	if (updated || r.serverCfg == nil || r.strictServerCfg == nil) && r.cert != nil {
		r.rebuildServerConfigsLocked()
	}
	r.mu.Unlock()
	return errors.Join(certErr, caErr)
}

func (r *ReloadableTLS) rebuildServerConfigsLocked() {
	build := func(mtlsAuth tls.ClientAuthType) *tls.Config {
		clientAuth := tls.NoClientCert
		if r.cfg.CAFile != "" {
			clientAuth = mtlsAuth
		}
		return &tls.Config{
			MinVersion:   tls.VersionTLS12,
			NextProtos:   []string{"h2", "http/1.1"},
			Certificates: []tls.Certificate{*r.cert},
			ClientCAs:    r.caPool,
			ClientAuth:   clientAuth,
		}
	}
	r.serverCfg = build(tls.VerifyClientCertIfGiven)
	r.strictServerCfg = build(tls.RequireAndVerifyClientCert)
}

func (r *ReloadableTLS) getServerConfig(mtlsAuth tls.ClientAuthType) (*tls.Config, error) {
	if _, err := r.getCert(); err != nil {
		return nil, err
	}
	if r.cfg.CAFile != "" {
		_ = r.getCAPool()
	}
	r.mu.RLock()
	var cfg *tls.Config
	if mtlsAuth == tls.RequireAndVerifyClientCert {
		cfg = r.strictServerCfg
	} else {
		cfg = r.serverCfg
	}
	r.mu.RUnlock()
	if cfg != nil {
		return cfg, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cert == nil {
		return nil, fmt.Errorf("rpc tls: certificate unavailable")
	}
	if r.serverCfg == nil || r.strictServerCfg == nil {
		r.rebuildServerConfigsLocked()
	}
	if mtlsAuth == tls.RequireAndVerifyClientCert {
		return r.strictServerCfg, nil
	}
	return r.serverCfg, nil
}

func (r *ReloadableTLS) getCert() (*tls.Certificate, error) {
	if r.cfg.CertFile == "" || r.cfg.KeyFile == "" {
		return nil, fmt.Errorf("rpc tls: no keypair configured")
	}

	now := r.now()
	interval := r.effectiveStatInterval()

	r.mu.RLock()
	curCert := r.cert
	due := curCert == nil || r.lastCertCheck.IsZero() || now.Sub(r.lastCertCheck) >= interval
	r.mu.RUnlock()

	if due {
		// Claim the stat check slot under write lock so concurrent handshakes
		// debounce instead of all calling os.Stat simultaneously.
		shouldStat := false
		var cs, ks fileStamp
		r.mu.Lock()
		if r.cert == nil || r.lastCertCheck.IsZero() || now.Sub(r.lastCertCheck) >= interval {
			r.lastCertCheck = now
			shouldStat = true
		}
		curCert = r.cert
		cs, ks = r.certStamp, r.keyStamp
		r.mu.Unlock()

		if shouldStat {
			curCS, errC := statStamp(r.cfg.CertFile)
			curKS, errK := statStamp(r.cfg.KeyFile)
			if errC == nil && errK == nil && (curCS != cs || curKS != ks || curCert == nil) {
				if err := r.Reload(); err == nil {
					r.mu.RLock()
					curCert = r.cert
					r.mu.RUnlock()
				} else {
					r.warnReloadError(true, now, err)
				}
			}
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

	now := r.now()
	interval := r.effectiveStatInterval()

	r.mu.RLock()
	curPool := r.caPool
	due := curPool == nil || r.lastCACheck.IsZero() || now.Sub(r.lastCACheck) >= interval
	r.mu.RUnlock()

	if due {
		shouldStat := false
		var stamp fileStamp
		r.mu.Lock()
		if r.caPool == nil || r.lastCACheck.IsZero() || now.Sub(r.lastCACheck) >= interval {
			r.lastCACheck = now
			shouldStat = true
		}
		curPool = r.caPool
		stamp = r.caStamp
		r.mu.Unlock()

		if shouldStat {
			if curStamp, err := statStamp(r.cfg.CAFile); err == nil && (curStamp != stamp || curPool == nil) {
				if err := r.Reload(); err == nil {
					r.mu.RLock()
					curPool = r.caPool
					r.mu.RUnlock()
				} else {
					r.warnReloadError(false, now, err)
				}
			}
		}
	}
	return curPool
}

func (r *ReloadableTLS) warnReloadError(isCert bool, now time.Time, err error) {
	r.mu.Lock()
	var last *time.Time
	kind := "ca"
	if isCert {
		last = &r.lastCertWarnAt
		kind = "cert"
	} else {
		last = &r.lastCAWarnAt
	}
	shouldWarn := last.IsZero() || now.Sub(*last) >= tlsReloadWarnInterval
	if shouldWarn {
		*last = now
	}
	r.mu.Unlock()
	if shouldWarn {
		slog.Warn("rpc tls hot-reload failed; retaining previous credentials", "kind", kind, "err", err)
	}
}

// ServerTLSConfig returns a hot-reloadable server *tls.Config enforcing TLS >= 1.2.
// When CAFile is configured, client certificates are verified if presented
// (VerifyClientCertIfGiven) so unauthenticated HTTPS liveness/readiness probes
// (/healthz, /readyz) succeed while AuthMiddleware (RequireMTLS: true) fails
// closed on all RPC routes and /metrics. ClientCAs hot-reloads on handshake via
// GetConfigForClient.
func (r *ReloadableTLS) ServerTLSConfig() (*tls.Config, error) {
	return r.serverTLSConfig(tls.VerifyClientCertIfGiven)
}

// StrictServerTLSConfig returns a hot-reloadable server *tls.Config that enforces
// tls.RequireAndVerifyClientCert at the TLS handshake layer when CAFile is set.
// Use this for non-HTTP TCP listeners (such as Livestatus or NSCA) that do not
// enforce RequireMTLS via HTTP middleware.
func (r *ReloadableTLS) StrictServerTLSConfig() (*tls.Config, error) {
	return r.serverTLSConfig(tls.RequireAndVerifyClientCert)
}

func (r *ReloadableTLS) serverTLSConfig(mtlsAuth tls.ClientAuthType) (*tls.Config, error) {
	if r.cfg.CertFile == "" || r.cfg.KeyFile == "" {
		return nil, fmt.Errorf("rpc tls: cert_file and key_file are required for server TLS")
	}
	clientAuth := tls.NoClientCert
	if r.cfg.CAFile != "" {
		clientAuth = mtlsAuth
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
		// The returned *tls.Config is cached and only rebuilt inside Reload().
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			return r.getServerConfig(mtlsAuth)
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
		MinVersion:         tls.VersionTLS12,
		ClientSessionCache: tls.NewLRUClientSessionCache(1024),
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
// When CAFile is non-empty, VerifyClientCertIfGiven is used so kubelet HTTPS
// health probes (/healthz, /readyz) succeed while AuthMiddleware (RequireMTLS)
// enforces mTLS fail-closed on all RPC routes and /metrics.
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

// StrictServerTLSConfig builds a hot-reloadable server *tls.Config enforcing
// RequireAndVerifyClientCert at the TLS handshake layer when CAFile is set.
func (c TLSConfig) StrictServerTLSConfig() (*tls.Config, error) {
	if c.CertFile == "" || c.KeyFile == "" {
		return nil, fmt.Errorf("rpc tls: cert_file and key_file are required for server TLS")
	}
	rel, err := NewReloadableTLSConfig(c)
	if err != nil {
		return nil, err
	}
	return rel.StrictServerTLSConfig()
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
