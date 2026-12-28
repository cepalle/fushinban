// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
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

// ServerTLSConfig builds a server *tls.Config requiring TLS >= 1.2.
// When CAFile is non-empty, mutual TLS (mTLS) is enforced via RequireAndVerifyClientCert.
func (c TLSConfig) ServerTLSConfig() (*tls.Config, error) {
	if c.CertFile == "" || c.KeyFile == "" {
		return nil, fmt.Errorf("rpc tls: cert_file and key_file are required for server TLS")
	}
	cert, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("rpc tls: load server keypair: %w", err)
	}
	cfg := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
	}
	if c.CAFile != "" {
		pool, err := loadCertPool(c.CAFile)
		if err != nil {
			return nil, fmt.Errorf("rpc tls: load client CA: %w", err)
		}
		cfg.ClientCAs = pool
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return cfg, nil
}

// ClientTLSConfig builds a client *tls.Config requiring TLS >= 1.2.
// It loads CAFile into RootCAs if set, loads CertFile+KeyFile for mTLS if set,
// and honors InsecureSkipVerify.
func (c TLSConfig) ClientTLSConfig() (*tls.Config, error) {
	if (c.CertFile != "") != (c.KeyFile != "") {
		return nil, fmt.Errorf("rpc tls: both cert_file and key_file must be set for client mTLS")
	}
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: c.InsecureSkipVerify,
	}
	if c.CAFile != "" {
		pool, err := loadCertPool(c.CAFile)
		if err != nil {
			return nil, fmt.Errorf("rpc tls: load root CA: %w", err)
		}
		cfg.RootCAs = pool
	}
	if c.CertFile != "" && c.KeyFile != "" {
		cert, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("rpc tls: load client keypair: %w", err)
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg, nil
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
