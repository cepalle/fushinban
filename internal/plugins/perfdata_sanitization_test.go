// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/wire/ber"
)

func assertNoPerfInjection(t *testing.T, name string, res domain.CheckResult, forbiddenMetric string) {
	t.Helper()
	if strings.ContainsAny(res.Output, "|\r\n") {
		t.Errorf("%s Output contains unsanitized pipe or newline: %q", name, res.Output)
	}
	if res.LongOutput != "" {
		t.Errorf("%s unexpectedly injected LongOutput: %q", name, res.LongOutput)
	}
	if strings.Contains(res.PerfdataRaw, forbiddenMetric) {
		t.Errorf("%s PerfdataRaw contains injected metric %q: %q", name, forbiddenMetric, res.PerfdataRaw)
	}
	for _, m := range res.Perfdata {
		if m.Label == forbiddenMetric {
			t.Errorf("%s parsed injected perfdata metric %q: %+v", name, forbiddenMetric, res.Perfdata)
		}
	}
}

func TestProbePerfdataSanitization_HTTP_TLS_DNS_SNMP_TCP(t *testing.T) {
	ctx := context.Background()
	r := loopbackRunner()

	// 1. check_http: untrusted Location header & Last-Modified header with '|' and '\n'
	t.Run("http", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Last-Modified", "bad|injected=999")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}))
		defer srv.Close()

		res := r.Execute(ctx, domain.CheckRequest{
			CommandArgs: []string{"builtin://check_http", "-u", srv.URL, "-M", "60s"},
		})
		if res.ExitCode != 2 {
			t.Fatalf("expected CRITICAL on invalid Last-Modified, got %+v", res)
		}
		assertNoPerfInjection(t, "check_http", res, "injected")
		if !strings.Contains(res.Output, "bad¦injected=999") {
			t.Fatalf("expected pipe replaced with ¦ in check_http output, got %q", res.Output)
		}
		if !strings.Contains(res.PerfdataRaw, "time=") {
			t.Fatalf("expected real time perfdata preserved, got %q", res.PerfdataRaw)
		}
	})

	// 2. check_tls: untrusted certificate CommonName containing '|' and '\n'
	t.Run("tls", func(t *testing.T) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(1),
			Subject:      pkix.Name{CommonName: "evil.example|injected=999\nfake line"},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(90 * 24 * time.Hour),
			DNSNames:     []string{"127.0.0.1", "localhost"},
			IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
		ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func(conn net.Conn) {
					defer func() { _ = conn.Close() }()
					if tc, ok := conn.(*tls.Conn); ok {
						_ = tc.Handshake()
					}
				}(c)
			}
		}()

		h, p, _ := net.SplitHostPort(ln.Addr().String())
		res := r.Execute(ctx, domain.CheckRequest{
			CommandArgs: []string{"builtin://check_tls", "-H", h, "-p", p, "-k"},
		})
		if res.ExitCode != 0 {
			t.Fatalf("expected OK from check_tls, got %+v", res)
		}
		assertNoPerfInjection(t, "check_tls", res, "injected")
		if !strings.Contains(res.Output, "evil.example¦injected=999 fake line") {
			t.Fatalf("expected sanitized CN in check_tls output, got %q", res.Output)
		}
		if !strings.Contains(res.PerfdataRaw, "cert_days_left=") {
			t.Fatalf("expected real cert_days_left perfdata preserved, got %q", res.PerfdataRaw)
		}
	})

	// 3. check_dns: untrusted DNS TXT record containing '|' and '\n'
	t.Run("dns", func(t *testing.T) {
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = pc.Close() }()
		go func() {
			buf := make([]byte, 512)
			for {
				n, addr, err := pc.ReadFrom(buf)
				if err != nil || n < 12 {
					return
				}
				// Echo DNS query header with QR=1, ANCOUNT=1, and one TXT answer containing '|' and '\n'.
				resp := make([]byte, 0, n+64)
				resp = append(resp, buf[0], buf[1]) // ID
				resp = append(resp, 0x81, 0x80)     // QR=1, RD=1, RA=1, NOERROR
				resp = append(resp, 0x00, 0x01)     // QDCOUNT=1
				resp = append(resp, 0x00, 0x01)     // ANCOUNT=1
				resp = append(resp, 0x00, 0x00, 0x00, 0x00)
				resp = append(resp, buf[12:n]...) // Question section
				txt := "v=spf1 | injected=777\nsecond"
				rdata := append([]byte{byte(len(txt))}, []byte(txt)...)
				resp = append(resp, 0xc0, 0x0c) // Name pointer to offset 12
				var rrHead [10]byte
				binary.BigEndian.PutUint16(rrHead[0:2], dnsTypeTXT)
				binary.BigEndian.PutUint16(rrHead[2:4], 1) // IN
				binary.BigEndian.PutUint32(rrHead[4:8], 60)
				binary.BigEndian.PutUint16(rrHead[8:10], uint16(len(rdata)))
				resp = append(resp, rrHead[:]...)
				resp = append(resp, rdata...)
				_, _ = pc.WriteTo(resp, addr)
			}
		}()

		res := r.Execute(ctx, domain.CheckRequest{
			CommandArgs: []string{"builtin://check_dns", "-H", "example.test", "-s", pc.LocalAddr().String(), "-q", "TXT"},
		})
		if res.ExitCode != 0 {
			t.Fatalf("expected OK from check_dns TXT, got %+v", res)
		}
		assertNoPerfInjection(t, "check_dns", res, "injected")
		if !strings.Contains(res.Output, "v=spf1 ¦ injected=777 second") {
			t.Fatalf("expected sanitized TXT record in check_dns output, got %q", res.Output)
		}
		if !strings.Contains(res.PerfdataRaw, "time=") {
			t.Fatalf("expected real time perfdata preserved, got %q", res.PerfdataRaw)
		}
	})

	// 4. check_snmp: untrusted SNMP OCTET STRING containing '|' and '\n'
	t.Run("snmp", func(t *testing.T) {
		const oid = "1.3.6.1.2.1.1.1.0"
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = pc.Close() }()
		go func() {
			buf := make([]byte, 2048)
			for {
				n, addr, err := pc.ReadFrom(buf)
				if err != nil || n == 0 {
					return
				}
				msgBody, _, err := ber.ExpectTLV(buf[:n], ber.TagSequence, "seq")
				if err != nil {
					continue
				}
				_, rest, _ := ber.ExpectTLV(msgBody, ber.TagInteger, "ver")
				comm, rest, _ := ber.ExpectTLV(rest, ber.TagOctetString, "comm")
				pdu, _, _ := ber.ExpectTLV(rest, ber.PDUGetRequest, "pdu")
				reqIDB, _, _ := ber.ExpectTLV(pdu, ber.TagInteger, "reqid")
				reqID, _ := ber.DecodeInt(reqIDB)

				oidTLV, _ := ber.EncodeOID(oid)
				valTLV := ber.EncodeTLV(ber.TagOctetString, []byte("Linux|injected=42\nnext"))
				vb := ber.EncodeTLV(ber.TagSequence, append(oidTLV, valTLV...))
				vbList := ber.EncodeTLV(ber.TagSequence, vb)
				rp := append(ber.EncodeInt(reqID), ber.EncodeInt(0)...)
				rp = append(rp, ber.EncodeInt(0)...)
				rp = append(rp, vbList...)
				rm := append(ber.EncodeInt(ber.SNMPVersion2c), ber.EncodeTLV(ber.TagOctetString, comm)...)
				rm = append(rm, ber.EncodeTLV(ber.PDUGetResponse, rp)...)
				_, _ = pc.WriteTo(ber.EncodeTLV(ber.TagSequence, rm), addr)
			}
		}()

		h, p, _ := net.SplitHostPort(pc.LocalAddr().String())
		res := r.Execute(ctx, domain.CheckRequest{
			CommandArgs: []string{"builtin://check_snmp", "-H", h, "-p", p, "-C", "public", "-o", oid},
		})
		if res.ExitCode != 0 {
			t.Fatalf("expected OK from check_snmp, got %+v", res)
		}
		assertNoPerfInjection(t, "check_snmp", res, "injected")
		if !strings.Contains(res.Output, "Linux¦injected=42 next") {
			t.Fatalf("expected sanitized SNMP string, got %q", res.Output)
		}
	})

	// 5. check_tcp: expected string containing '|' and '\n' on mismatch must not inject perfdata
	t.Run("tcp", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				_, _ = c.Write([]byte("HELLO\r\n"))
				_ = c.Close()
			}
		}()
		h, p, _ := net.SplitHostPort(ln.Addr().String())
		res := r.Execute(ctx, domain.CheckRequest{
			CommandArgs: []string{"builtin://check_tcp", "-H", h, "-p", p, "-e", "WANT|injected=1\nline2"},
		})
		if res.ExitCode != 2 {
			t.Fatalf("expected CRITICAL from check_tcp mismatch, got %+v", res)
		}
		assertNoPerfInjection(t, "check_tcp", res, "injected")
		if !strings.Contains(res.PerfdataRaw, "time=") {
			t.Fatalf("expected real time perfdata preserved, got %q", res.PerfdataRaw)
		}
	})

	// 6. check_dummy and check_repeat remain raw pass-throughs (perfdata pipe untouched).
	t.Run("passthrough_untouched", func(t *testing.T) {
		resDummy := r.Execute(ctx, domain.CheckRequest{
			CommandArgs: []string{"builtin://check_dummy", "0", "OK - test | metric=5"},
		})
		if resDummy.ExitCode != 0 || resDummy.PerfdataRaw != "metric=5" {
			t.Fatalf("check_dummy should preserve raw perfdata pipe, got %+v", resDummy)
		}
		resRepeat := r.Execute(ctx, domain.CheckRequest{
			CommandArgs: []string{"builtin://check_repeat", "OK", "", "HOST OK | rta=1ms", ""},
		})
		if resRepeat.ExitCode != 0 || resRepeat.PerfdataRaw != "rta=1ms" {
			t.Fatalf("check_repeat should preserve raw perfdata pipe, got %+v", resRepeat)
		}
	})
}
