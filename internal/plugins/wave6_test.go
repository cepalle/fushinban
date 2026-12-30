// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func buildSNMPGetResponsePacket(version int64, community string, reqID int64, vbs []struct {
	oid string
	tlv []byte
}) ([]byte, error) {
	var vbItems []byte
	for _, vb := range vbs {
		oidTLV, err := encodeBEROID(vb.oid)
		if err != nil {
			return nil, err
		}
		vbItems = append(vbItems, encodeBERTLV(asn1Sequence, append(oidTLV, vb.tlv...))...)
	}
	var pduBody []byte
	pduBody = append(pduBody, encodeBERInt(reqID)...)
	pduBody = append(pduBody, encodeBERInt(0)...)
	pduBody = append(pduBody, encodeBERInt(0)...)
	pduBody = append(pduBody, encodeBERTLV(asn1Sequence, vbItems)...)
	pdu := encodeBERTLV(snmpPDUGetResponse, pduBody)

	var msgBody []byte
	msgBody = append(msgBody, encodeBERInt(version)...)
	msgBody = append(msgBody, encodeBERTLV(asn1OctetString, []byte(community))...)
	msgBody = append(msgBody, pdu...)
	return encodeBERTLV(asn1Sequence, msgBody), nil
}

func startMockSNMPMultiAgent(t *testing.T, values map[string][]byte) (string, int) {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 4096)
		for {
			n, addr, rErr := pc.ReadFrom(buf)
			if rErr != nil {
				return
			}
			msgBody, _, err := expectTLV(buf[:n], asn1Sequence, "outer")
			if err != nil {
				continue
			}
			verB, rest, err := expectTLV(msgBody, asn1Integer, "ver")
			if err != nil {
				continue
			}
			ver, _ := decodeBERInt(verB)
			commB, rest, err := expectTLV(rest, asn1OctetString, "comm")
			if err != nil {
				continue
			}
			pduBody, _, err := expectTLV(rest, snmpPDUGetRequest, "pdu")
			if err != nil {
				continue
			}
			reqIDB, pduRest, err := expectTLV(pduBody, asn1Integer, "reqid")
			if err != nil {
				continue
			}
			reqID, _ := decodeBERInt(reqIDB)
			_, pduRest, err = expectTLV(pduRest, asn1Integer, "es")
			if err != nil {
				continue
			}
			_, pduRest, err = expectTLV(pduRest, asn1Integer, "ei")
			if err != nil {
				continue
			}
			vbList, _, err := expectTLV(pduRest, asn1Sequence, "vblist")
			if err != nil {
				continue
			}
			var outVBs []struct {
				oid string
				tlv []byte
			}
			for len(vbList) > 0 {
				var vbBody []byte
				vbBody, vbList, err = expectTLV(vbList, asn1Sequence, "vb")
				if err != nil {
					break
				}
				oidB, _, err := expectTLV(vbBody, asn1ObjectID, "oid")
				if err != nil {
					break
				}
				oidStr, err := decodeBEROID(oidB)
				if err != nil {
					break
				}
				valTLV, ok := values[oidStr]
				if !ok {
					valTLV = encodeBERTLV(asn1NoSuchObject, nil)
				}
				outVBs = append(outVBs, struct {
					oid string
					tlv []byte
				}{oid: oidStr, tlv: valTLV})
			}
			respPkt, err := buildSNMPGetResponsePacket(ver, string(commB), reqID, outVBs)
			if err != nil {
				continue
			}
			_, _ = pc.WriteTo(respPkt, addr)
		}
	}()
	h, pStr, _ := net.SplitHostPort(pc.LocalAddr().String())
	p, _ := strconv.Atoi(pStr)
	return h, p
}

func TestWave6_CheckSNMP_MultiOIDUnitRegexMIB(t *testing.T) {
	host, port := startMockSNMPMultiAgent(t, map[string][]byte{
		"1.3.6.1.2.1.1.3.0": encodeBERTLV(asn1Integer, []byte{42}),
		"1.3.6.1.2.1.1.5.0": encodeBERTLV(asn1Integer, []byte{85}),
		"1.3.6.1.2.1.1.1.0": encodeBERTLV(asn1OctetString, []byte("Linux router 6.6")),
	})
	r := loopbackRunner()
	ctx := context.Background()

	// Comma-separated multi-OID with -u unit and threshold warning on 85 >= 80
	res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{
			"builtin://check_snmp", "-H", host, "-p", strconv.Itoa(port),
			"-P", "2c", "-C", "public",
			"-o", "1.3.6.1.2.1.1.3.0,1.3.6.1.2.1.1.5.0",
			"-l", "cpu", "-u", "%", "-w", "80", "-c", "95", "-r", "1",
		},
		Timeout: 3 * time.Second,
	})
	if res.ExitCode != 1 || !strings.Contains(res.PerfdataRaw, "cpu_1=42%;80;95;;") || !strings.Contains(res.PerfdataRaw, "cpu_2=85%;80;95;;") {
		t.Fatalf("unexpected multi-OID result: %+v", res)
	}

	// Repeated -o flags
	resRep := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{
			"builtin://check_snmp", "-H", host, "-p", strconv.Itoa(port),
			"-o", "1.3.6.1.2.1.1.3.0", "-o", "1.3.6.1.2.1.1.5.0",
			"-u", "ms",
		},
		Timeout: 3 * time.Second,
	})
	if resRep.ExitCode != 0 || !strings.Contains(resRep.Output, "42ms") || !strings.Contains(resRep.Output, "85ms") {
		t.Fatalf("unexpected repeated -o result: %+v", resRep)
	}

	// --regex match and mismatch
	resReOK := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{
			"builtin://check_snmp", "-H", host, "-p", strconv.Itoa(port),
			"-o", "1.3.6.1.2.1.1.1.0", "--regex", `Linux\s+router\s+\d+`,
		},
		Timeout: 3 * time.Second,
	})
	if resReOK.ExitCode != 0 {
		t.Fatalf("expected --regex OK, got %+v", resReOK)
	}
	resReFail := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{
			"builtin://check_snmp", "-H", host, "-p", strconv.Itoa(port),
			"-o", "1.3.6.1.2.1.1.1.0", "--regex", `linux\s+router`,
		},
		Timeout: 3 * time.Second,
	})
	if resReFail.ExitCode != 2 {
		t.Fatalf("expected case-sensitive --regex CRITICAL, got %+v", resReFail)
	}

	// --eregex case-insensitive match
	resERe := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{
			"builtin://check_snmp", "-H", host, "-p", strconv.Itoa(port),
			"-o", "1.3.6.1.2.1.1.1.0", "--eregex", `linux\s+router`,
		},
		Timeout: 3 * time.Second,
	})
	if resERe.ExitCode != 0 {
		t.Fatalf("expected --eregex OK, got %+v", resERe)
	}

	// Mutual exclusion --regex + --eregex
	resBoth := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{
			"builtin://check_snmp", "-H", host, "-p", strconv.Itoa(port),
			"-o", "1.3.6.1.2.1.1.1.0", "--regex", "a", "--eregex", "b",
		},
		Timeout: 3 * time.Second,
	})
	if resBoth.ExitCode != 3 {
		t.Fatalf("expected UNKNOWN for --regex + --eregex, got %+v", resBoth)
	}

	// -m MIB hint when non-numeric value compared to threshold
	resMIB := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{
			"builtin://check_snmp", "-H", host, "-p", strconv.Itoa(port),
			"-o", "1.3.6.1.2.1.1.1.0", "-m", "SNMPv2-MIB", "-w", "10",
		},
		Timeout: 3 * time.Second,
	})
	if resMIB.ExitCode != 3 || !strings.Contains(resMIB.Output, "SNMPv2-MIB") {
		t.Fatalf("expected UNKNOWN with MIB hint, got %+v", resMIB)
	}
}

func TestWave6_CheckHTTP_Nagios24Flags(t *testing.T) {
	freshDate := time.Now().UTC().Add(-10 * time.Second).Format(http.TimeFormat)
	staleDate := time.Now().UTC().Add(-2 * time.Hour).Format(http.TimeFormat)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/nobody":
			if r.Method != http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/redir":
			http.Redirect(w, r, "/dest", http.StatusFound)
		case "/dest":
			_, _ = w.Write([]byte("arrived"))
		case "/fresh":
			w.Header().Set("Last-Modified", freshDate)
			_, _ = w.Write([]byte("ok status"))
		case "/stale":
			w.Header().Set("Last-Modified", staleDate)
			_, _ = w.Write([]byte("old status"))
		case "/proxy":
			want := "Basic " + base64.StdEncoding.EncodeToString([]byte("pxuser:pxpass"))
			if r.Header.Get("Proxy-Authorization") != want {
				w.WriteHeader(http.StatusProxyAuthRequired)
				return
			}
			_, _ = w.Write([]byte("proxy-ok"))
		}
	}))
	defer srv.Close()

	r := loopbackRunner()
	ctx := context.Background()

	// -N sends HEAD and ignores -s
	resNoBody := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", srv.URL + "/nobody", "-N", "-s", "ignored-body", "-v", "-4"},
		Timeout:     3 * time.Second,
	})
	if resNoBody.ExitCode != 0 || !strings.Contains(resNoBody.Output, "HEAD ") {
		t.Fatalf("expected -N -v -4 OK with HEAD in output, got %+v", resNoBody)
	}

	// -f ok / warning / critical / follow / false
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", srv.URL + "/redir", "-f", "ok"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected -f ok -> 0, got %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", srv.URL + "/redir", "-f", "warning"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 1 {
		t.Fatalf("expected -f warning -> 1, got %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", srv.URL + "/redir", "-f", "critical", "-v"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 2 || !strings.Contains(res.Output, "Location=") {
		t.Fatalf("expected -f critical -v -> 2 with Location, got %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", srv.URL + "/redir", "-f", "follow", "-s", "arrived"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected -f follow -> 0, got %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", srv.URL + "/redir", "-f=false", "-e", "302"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected -f=false -e 302 -> 0, got %+v", res)
	}

	// -M max-age
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", srv.URL + "/fresh", "-M", "60"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected fresh -M 60 -> 0, got %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", srv.URL + "/stale", "--max-age", "30m"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 2 || !strings.Contains(res.Output, "exceeds max-age") {
		t.Fatalf("expected stale --max-age 30m -> 2, got %+v", res)
	}

	// --invert-regex
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", srv.URL + "/fresh", "-r", "error", "--invert-regex"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected --invert-regex without match -> 0, got %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", srv.URL + "/fresh", "-r", "ok status", "--invert-regex"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 2 {
		t.Fatalf("expected --invert-regex with match -> 2, got %+v", res)
	}

	// -b Proxy-Authorization
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_http", "-u", srv.URL + "/proxy", "-b", "pxuser:pxpass", "-s", "proxy-ok"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected -b proxy auth -> 0, got %+v", res)
	}
}

func makeSelfSignedCert(t *testing.T, notAfter time.Time) tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
}

func TestWave6_CheckTCP_MaxBytesAndCertExpiry(t *testing.T) {
	// Plain TCP banner server
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			_, _ = c.Write([]byte("HELLO_WORLD_TAIL"))
			_ = c.Close()
		}
	}()
	h, pStr, _ := net.SplitHostPort(ln.Addr().String())
	r := loopbackRunner()
	ctx := context.Background()

	// -m 5 truncates before WORLD
	resTrunc := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_tcp", "-H", h, "-p", pStr, "-4", "-m", "5", "-e", "WORLD"},
		Timeout:     3 * time.Second,
	})
	if resTrunc.ExitCode != 2 {
		t.Fatalf("expected truncated read to miss WORLD, got %+v", resTrunc)
	}
	resFull := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_tcp", "-H", h, "-p", pStr, "-4", "-m", "32", "-e", "WORLD"},
		Timeout:     3 * time.Second,
	})
	if resFull.ExitCode != 0 {
		t.Fatalf("expected full read to match WORLD, got %+v", resFull)
	}

	// TLS cert expiry with -S -k -D warn,crit (cert valid for 10 days)
	cert := makeSelfSignedCert(t, time.Now().Add(10*24*time.Hour))
	tln, err := tls.Listen("tcp4", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatalf("tls listen: %v", err)
	}
	defer func() { _ = tln.Close() }()
	go func() {
		for {
			c, aErr := tln.Accept()
			if aErr != nil {
				return
			}
			_ = c.(*tls.Conn).Handshake()
			_ = c.Close()
		}
	}()
	th, tpStr, _ := net.SplitHostPort(tln.Addr().String())

	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_tcp", "-H", th, "-p", tpStr, "-S", "-k", "-D", "30,5"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 1 || !strings.Contains(res.PerfdataRaw, "cert_days_left=") {
		t.Fatalf("expected WARNING for 10d cert with -D 30,5, got %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_tcp", "-H", th, "-p", tpStr, "-S", "-k", "-D", "30,15"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 2 {
		t.Fatalf("expected CRITICAL for 10d cert with -D 30,15, got %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_tcp", "-H", th, "-p", tpStr, "-S", "-k", "-D", "5,2"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected OK for 10d cert with -D 5,2, got %+v", res)
	}
}

func TestWave6_CheckDNS_TimeoutAndV4(t *testing.T) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	defer func() { _ = pc.Close() }()
	go func() {
		buf := make([]byte, 512)
		for {
			n, addr, rErr := pc.ReadFrom(buf)
			if rErr != nil {
				return
			}
			if n < 12 {
				continue
			}
			// Build minimal A response returning 93.184.216.34
			resp := make([]byte, 0, n+16)
			resp = append(resp, buf[0], buf[1]) // ID
			resp = append(resp, 0x85, 0x80)     // QR=1 AA=1 RD=1 RA=1
			resp = append(resp, 0x00, 0x01)     // QDCOUNT=1
			resp = append(resp, 0x00, 0x01)     // ANCOUNT=1
			resp = append(resp, 0x00, 0x00, 0x00, 0x00)
			resp = append(resp, buf[12:n]...)
			resp = append(resp, 0xC0, 0x0C) // pointer to question name
			resp = append(resp, 0x00, 0x01) // TYPE A
			resp = append(resp, 0x00, 0x01) // CLASS IN
			ttl := make([]byte, 4)
			binary.BigEndian.PutUint32(ttl, 60)
			resp = append(resp, ttl...)
			resp = append(resp, 0x00, 0x04) // RDLENGTH 4
			resp = append(resp, 93, 184, 216, 34)
			_, _ = pc.WriteTo(resp, addr)
		}
	}()

	r := loopbackRunner()
	ctx := context.Background()

	resOK := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_dns", "-H", "example.com", "-s", pc.LocalAddr().String(), "-4", "-t", "2", "-a", "93.184.216.34"},
		Timeout:     5 * time.Second,
	})
	if resOK.ExitCode != 0 {
		t.Fatalf("expected check_dns -4 -t 2 OK, got %+v", resOK)
	}

	resBoth := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_dns", "-H", "example.com", "-4", "-6"},
		Timeout:     3 * time.Second,
	})
	if resBoth.ExitCode != 3 {
		t.Fatalf("expected UNKNOWN for -4 -6, got %+v", resBoth)
	}
}

func TestWave6_CheckICMP_Flags(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			_ = c.Close()
		}
	}()
	h, pStr, _ := net.SplitHostPort(ln.Addr().String())
	r := loopbackRunner()
	ctx := context.Background()

	// Valid flags including -4, -s, -i, -m 2
	resOK := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_icmp", "-H", h, "-p", pStr, "-4", "-n", "2", "-s", "64", "-i", "5ms", "-m", "2"},
		Timeout:     3 * time.Second,
	})
	if resOK.ExitCode != 0 {
		t.Fatalf("expected check_icmp -4 -s 64 -i 5ms -m 2 OK, got %+v", resOK)
	}

	// -m 5 with only 2 probes -> CRITICAL
	resMin := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_icmp", "-H", h, "-p", pStr, "-4", "-n", "2", "-m", "5"},
		Timeout:     3 * time.Second,
	})
	if resMin.ExitCode != 2 {
		t.Fatalf("expected CRITICAL when received < -m, got %+v", resMin)
	}

	// Invalid -I, -4 -6, -s
	for name, args := range map[string][]string{
		"bad_I":     {"builtin://check_icmp", "-H", h, "-I", "not-an-ip"},
		"v4_and_v6": {"builtin://check_icmp", "-H", h, "-4", "-6"},
		"bad_s":     {"builtin://check_icmp", "-H", h, "-s", "2000"},
		"bad_i":     {"builtin://check_icmp", "-H", h, "-i", "-5ms"},
	} {
		if res := r.Execute(ctx, domain.CheckRequest{CommandArgs: args, Timeout: 3 * time.Second}); res.ExitCode != 3 {
			t.Fatalf("%s: expected UNKNOWN (3), got %+v", name, res)
		}
	}
}

func TestWave6_CheckSMTP_And_CheckSSH(t *testing.T) {
	// Mock SMTP server recording commands
	var mu sync.Mutex
	var cmds []string
	smtpLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("smtp listen: %v", err)
	}
	defer func() { _ = smtpLn.Close() }()
	go func() {
		for {
			c, aErr := smtpLn.Accept()
			if aErr != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				_, _ = fmt.Fprint(conn, "220 mock.local ESMTP\r\n")
				br := bufio.NewReader(conn)
				for {
					line, rErr := br.ReadString('\n')
					if rErr != nil {
						return
					}
					trimmed := strings.TrimSpace(line)
					mu.Lock()
					cmds = append(cmds, trimmed)
					mu.Unlock()
					up := strings.ToUpper(trimmed)
					switch {
					case strings.HasPrefix(up, "EHLO"):
						_, _ = fmt.Fprint(conn, "250 mock.local\r\n")
					case strings.HasPrefix(up, "MAIL FROM:"):
						_, _ = fmt.Fprint(conn, "250 OK\r\n")
					case strings.HasPrefix(up, "RSET"):
						_, _ = fmt.Fprint(conn, "250 Reset\r\n")
					case strings.HasPrefix(up, "QUIT"):
						_, _ = fmt.Fprint(conn, "221 Bye\r\n")
						return
					default:
						_, _ = fmt.Fprint(conn, "250 OK\r\n")
					}
				}
			}(c)
		}
	}()
	sh, sp, _ := net.SplitHostPort(smtpLn.Addr().String())
	r := loopbackRunner()
	ctx := context.Background()

	// -f sends MAIL FROM + RSET
	resFrom := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_smtp", "-H", sh, "-p", sp, "-f", "probe@example.com"},
		Timeout:     3 * time.Second,
	})
	if resFrom.ExitCode != 0 {
		t.Fatalf("expected check_smtp -f OK, got %+v", resFrom)
	}
	mu.Lock()
	joined := strings.Join(cmds, "|")
	cmds = nil
	mu.Unlock()
	if !strings.Contains(joined, "MAIL FROM:<probe@example.com>") || !strings.Contains(joined, "RSET") {
		t.Fatalf("expected MAIL FROM + RSET in SMTP commands, got %q", joined)
	}

	// -f CRLF injection rejected
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_smtp", "-H", sh, "-p", sp, "-f", "a@b\r\nQUIT"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 3 {
		t.Fatalf("expected UNKNOWN on CRLF in -f, got %+v", res)
	}

	// -n skips EHLO
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_smtp", "-H", sh, "-p", sp, "-n"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected check_smtp -n OK, got %+v", res)
	}
	mu.Lock()
	joined = strings.Join(cmds, "|")
	mu.Unlock()
	if strings.Contains(joined, "EHLO") {
		t.Fatalf("expected -n to skip EHLO, got %q", joined)
	}

	// -D cert expiry alias on implicit TLS SMTP
	cert := makeSelfSignedCert(t, time.Now().Add(8*24*time.Hour))
	tln, err := tls.Listen("tcp4", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatalf("smtp tls listen: %v", err)
	}
	defer func() { _ = tln.Close() }()
	go func() {
		for {
			c, aErr := tln.Accept()
			if aErr != nil {
				return
			}
			_, _ = fmt.Fprint(c, "220 tls.local ESMTP\r\n")
			_ = c.Close()
		}
	}()
	tsh, tsp, _ := net.SplitHostPort(tln.Addr().String())
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_smtp", "-H", tsh, "-p", tsp, "--implicit-tls", "-k", "-D", "30,5"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 1 || !strings.Contains(res.PerfdataRaw, "cert_days_left=") {
		t.Fatalf("expected WARNING for -D 30,5 on 8d SMTP cert, got %+v", res)
	}

	// check_ssh -4 -t
	sshLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ssh listen: %v", err)
	}
	defer func() { _ = sshLn.Close() }()
	go func() {
		for {
			c, aErr := sshLn.Accept()
			if aErr != nil {
				return
			}
			_, _ = fmt.Fprint(c, "SSH-2.0-OpenSSH_9.6\r\n")
			_ = c.Close()
		}
	}()
	hh, hp, _ := net.SplitHostPort(sshLn.Addr().String())
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_ssh", "-H", hh, "-p", hp, "-4", "-t", "2", "-r", "OpenSSH_9.6"},
		Timeout:     5 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected check_ssh -4 -t 2 OK, got %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{
		CommandArgs: []string{"builtin://check_ssh", "-H", hh, "-p", hp, "-4", "-6"},
		Timeout:     3 * time.Second,
	}); res.ExitCode != 3 {
		t.Fatalf("expected UNKNOWN for check_ssh -4 -6, got %+v", res)
	}
}

func TestWave6_TimeoutExitCode(t *testing.T) {
	cases := map[string]int{"o": 0, "w": 1, "c": 2, "u": 3, "OK": 0, "warning": 1, "CRITICAL": 2, "unknown": 3}
	for in, want := range cases {
		got, err := ParseTimeoutState(in)
		if err != nil || got != want {
			t.Fatalf("ParseTimeoutState(%q) = (%d, %v), want (%d, nil)", in, got, err, want)
		}
	}
	if _, err := ParseTimeoutState("invalid"); err == nil {
		t.Fatal("expected error for invalid timeout state")
	}

	r := NewHybridRunner(
		WithTimeoutExitCode(3),
	)
	r.RegisterWithEnv("slow_builtin", func(ctx context.Context, _ PluginEnv, _ []string) (int, string) {
		<-ctx.Done()
		return 2, "timed out"
	})
	res := r.Execute(context.Background(), domain.CheckRequest{
		CommandArgs: []string{"builtin://slow_builtin"},
		Timeout:     25 * time.Millisecond,
	})
	if res.ExitCode != 3 || !strings.Contains(res.Output, "UNKNOWN") {
		t.Fatalf("expected exit 3 UNKNOWN on timeout with WithTimeoutExitCode(3), got %+v", res)
	}
}
