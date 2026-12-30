// SPDX-License-Identifier: AGPL-3.0-or-later

package nsca

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
)

func generateTestCertPair(t *testing.T) (serverTLS, clientTLS *tls.Config) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)

	serverTLS = &tls.Config{
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{der},
			PrivateKey:  priv,
		}},
	}
	clientTLS = &tls.Config{
		RootCAs:    pool,
		ServerName: "127.0.0.1",
	}
	return serverTLS, clientTLS
}

func TestNSCA_TLSWrappedServerAndClient(t *testing.T) {
	serverTLS, clientTLS := generateTestCertPair(t)
	received := make(chan Packet, 4)

	srv := NewServer(Options{
		Password:    "tls-nsca-secret",
		Encryption:  EncryptXOR,
		ConnTimeout: 2 * time.Second,
		TLSConfig:   serverTLS,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, pkt Packet) error {
			received <- pkt
			return nil
		},
	})
	addr, _ := startTestServer(t, srv)

	if !srv.Stats().TLSEnabled {
		t.Fatal("expected Stats().TLSEnabled == true")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Valid TLS 1.2+ client succeeds.
	want := Packet{
		HostName:     "tls-host-01",
		ServiceDesc:  "Disk",
		ReturnCode:   0,
		PluginOutput: "OK - TLS passive check",
	}
	if err := SendWithTLS(ctx, addr, "tls-nsca-secret", EncryptXOR, clientTLS, want); err != nil {
		t.Fatalf("SendWithTLS failed: %v", err)
	}
	select {
	case got := <-received:
		if got.HostName != want.HostName || got.PluginOutput != want.PluginOutput {
			t.Fatalf("unexpected TLS packet: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for TLS packet")
	}

	// 2. Non-TLS plaintext client sending garbage fails TLS handshake and increments TLSErrors.
	rawConn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial raw: %v", err)
	}
	_ = rawConn.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = rawConn.Write([]byte("NOT-TLS-CLIENT-HELLO\r\n"))
	_, _ = io.ReadAll(rawConn)
	_ = rawConn.Close()

	// 3. Deprecated TLS 1.0 client is rejected (server enforces MinVersion TLS 1.2).
	oldTLS := clientTLS.Clone()
	oldTLS.MaxVersion = tls.VersionTLS10
	oldTLS.MinVersion = tls.VersionTLS10
	if err := SendWithTLS(ctx, addr, "tls-nsca-secret", EncryptXOR, oldTLS, Packet{HostName: "old-tls"}); err == nil {
		t.Fatal("expected TLS 1.0 client to be rejected by server enforcing TLS 1.2")
	}

	deadline := time.Now().Add(2 * time.Second)
	for srv.Stats().TLSErrors < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	st := srv.Stats()
	if st.Accepted != 1 || st.TLSErrors < 2 || st.Rejected < 2 {
		t.Fatalf("unexpected TLS stats: %+v", st)
	}
}

func TestNSCA_ServerEnforcesTLS12WhenCallerSetsLowerMinVersion(t *testing.T) {
	serverTLS, clientTLS := generateTestCertPair(t)
	serverTLS.MinVersion = tls.VersionTLS10
	srv := NewServer(Options{
		Password:    "tls12-floor",
		Encryption:  EncryptXOR,
		ConnTimeout: 2 * time.Second,
		TLSConfig:   serverTLS,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	addr, _ := startTestServer(t, srv)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tls11Client := clientTLS.Clone()
	tls11Client.MinVersion = tls.VersionTLS11
	tls11Client.MaxVersion = tls.VersionTLS11
	if err := SendWithTLS(ctx, addr, "tls12-floor", EncryptXOR, tls11Client, Packet{HostName: "tls11-host"}); err == nil {
		t.Fatal("expected server to enforce TLS 1.2 even when Options.TLSConfig.MinVersion is TLS 1.0")
	}
	deadline := time.Now().Add(2 * time.Second)
	for srv.Stats().TLSErrors < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if st := srv.Stats(); st.TLSErrors < 1 || st.Accepted != 0 {
		t.Fatalf("expected >=1 TLS error and 0 accepted, got %+v", st)
	}
}

func TestNSCA_MultiPacketPerPacketIVDerivation_AndStaticIVReuseRejected(t *testing.T) {
	// Verify derivePacketIV preserves packet 0 compatibility and produces distinct IVs for subsequent packets.
	baseIV := bytes.Repeat([]byte{0x12, 0x34, 0x56, 0x78}, IVSize/4)
	iv0 := derivePacketIV(baseIV, 0)
	iv1 := derivePacketIV(baseIV, 1)
	iv2 := derivePacketIV(baseIV, 2)
	if !bytes.Equal(iv0[:], baseIV) {
		t.Fatal("packet 0 IV must match baseIV for legacy single-packet compatibility")
	}
	if iv1 == iv0 || iv2 == iv0 || iv1 == iv2 {
		t.Fatal("derived per-packet IVs must be unique across packet indices")
	}

	const password = "batch-xor-password"
	received := make(chan Packet, 10)
	srv := NewServer(Options{
		Password:   password,
		Encryption: EncryptXOR,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, pkt Packet) error {
			received <- pkt
			return nil
		},
	})
	addr, _ := startTestServer(t, srv)

	// 1. SendBatch transmits 5 distinct packets on a single connection with derived per-packet IVs.
	batch := []Packet{
		{HostName: "batch-1", ServiceDesc: "CPU", ReturnCode: 0, PluginOutput: "OK 1"},
		{HostName: "batch-2", ServiceDesc: "MEM", ReturnCode: 1, PluginOutput: "WARN 2"},
		{HostName: "batch-3", ServiceDesc: "DISK", ReturnCode: 2, PluginOutput: "CRIT 3"},
		{HostName: "batch-4", ServiceDesc: "NET", ReturnCode: 0, PluginOutput: "OK 4"},
		{HostName: "batch-5", ServiceDesc: "APP", ReturnCode: 3, PluginOutput: "UNK 5"},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := SendBatch(ctx, addr, password, EncryptXOR, batch); err != nil {
		t.Fatalf("SendBatch failed: %v", err)
	}
	for i := range batch {
		select {
		case got := <-received:
			if got.HostName != batch[i].HostName || got.PluginOutput != batch[i].PluginOutput {
				t.Fatalf("batch[%d] mismatch: got=%+v want=%+v", i, got, batch[i])
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for batch packet %d", i)
		}
	}

	// 2. Raw client reusing static baseIV for packet #2 on the same connection must have packet #2 rejected.
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	var initPkt [InitPacketSize]byte
	if _, err := io.ReadFull(conn, initPkt[:]); err != nil {
		t.Fatalf("read init: %v", err)
	}
	serverTS := time.Unix(int64(binary.BigEndian.Uint32(initPkt[IVSize:InitPacketSize])), 0).UTC()
	raw1, _ := MarshalDataPacket(Packet{HostName: "static-1", ServiceDesc: "S1", ReturnCode: 0, PluginOutput: "first", Timestamp: serverTS})
	raw2, _ := MarshalDataPacket(Packet{HostName: "static-2", ServiceDesc: "S2", ReturnCode: 0, PluginOutput: "second-reused-iv", Timestamp: serverTS})
	xorCrypt(raw1[:], initPkt[:IVSize], password)
	xorCrypt(raw2[:], initPkt[:IVSize], password) // intentionally reuses static IV!

	if _, err := conn.Write(raw1[:]); err != nil {
		t.Fatalf("write raw1: %v", err)
	}
	if _, err := conn.Write(raw2[:]); err != nil {
		t.Fatalf("write raw2: %v", err)
	}
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		_ = tcpConn.CloseWrite()
	}
	_, _ = io.ReadAll(conn)

	select {
	case got := <-received:
		if got.HostName != "static-1" {
			t.Fatalf("expected static-1 accepted, got %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected first packet static-1 to be accepted")
	}

	deadline := time.Now().Add(2 * time.Second)
	for srv.Stats().BadCRC < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case extra := <-received:
		t.Fatalf("expected packet #2 reusing static IV to be rejected, but got %+v", extra)
	default:
	}

	st := srv.Stats()
	if st.Accepted != 6 || st.BadCRC != 1 || st.Rejected != 1 {
		t.Fatalf("expected 6 accepted / 1 bad_crc / 1 rejected, got %+v", st)
	}
}

func TestNSCA_ReplayCache_RejectsDuplicateWithinWindowAndBoundsMemory(t *testing.T) {
	baseTime := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	fakeClk := clock.NewFake(baseTime)

	received := make(chan Packet, 10)
	srv := NewServer(Options{
		Password:        "replay-cache-secret",
		Encryption:      EncryptXOR,
		MaxPacketAge:    30 * time.Second,
		ReplayCacheSize: 3,
		Clock:           fakeClk,
		Logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, pkt Packet) error {
			received <- pkt
			return nil
		},
	})
	addr, _ := startTestServer(t, srv)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	dupPkt := Packet{
		HostName:     "db-01",
		ServiceDesc:  "Replication",
		ReturnCode:   0,
		PluginOutput: "OK - lag 0ms",
		Timestamp:    baseTime,
	}

	// First submission succeeds.
	if err := Send(ctx, addr, "replay-cache-secret", EncryptXOR, dupPkt); err != nil {
		t.Fatalf("first Send: %v", err)
	}
	select {
	case got := <-received:
		if got.HostName != "db-01" {
			t.Fatalf("unexpected packet: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first packet")
	}

	// Exact replay within 30s window is rejected (even on a brand-new TCP connection).
	fakeClk.Advance(5 * time.Second)
	if err := Send(ctx, addr, "replay-cache-secret", EncryptXOR, dupPkt); err != nil {
		t.Fatalf("second Send write: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for srv.Stats().Replayed < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case extra := <-received:
		t.Fatalf("expected replayed packet to be blocked, got %+v", extra)
	default:
	}

	st := srv.Stats()
	if st.Accepted != 1 || st.Replayed != 1 || st.Rejected != 1 {
		t.Fatalf("expected 1 accepted / 1 replayed / 1 rejected, got %+v", st)
	}

	// Verify bounded replayCache capacity evicts oldest entries cleanly without unbounded growth.
	rc := newReplayCache(3)
	now := baseTime
	for i := 0; i < 10; i++ {
		k := replayKey{timestamp: uint32(100 + i), payloadHash: [sha256.Size]byte{byte(i)}}
		if rc.checkAndRecord(k, now, 30*time.Second) {
			t.Fatalf("unexpected replay for fresh key %d", i)
		}
	}
	if len(rc.entries) > 3 {
		t.Fatalf("replayCache exceeded maxSize 3: got %d", len(rc.entries))
	}
	// After advancing past window, expired entries are evicted and key can be accepted again.
	latestKey := replayKey{timestamp: 109, payloadHash: [sha256.Size]byte{9}}
	if !rc.checkAndRecord(latestKey, now.Add(10*time.Second), 30*time.Second) {
		t.Fatal("expected recent key to be detected as replay within window")
	}
	if rc.checkAndRecord(latestKey, now.Add(31*time.Second), 30*time.Second) {
		t.Fatal("expected expired key not to be treated as replay after window")
	}
}

func TestNSCA_ReplayAtTPlus31sWithMaxAge30s_AndCanonicalHash(t *testing.T) {
	baseTime := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	fakeClk := clock.NewFake(baseTime)
	received := make(chan Packet, 4)

	srv := NewServer(Options{
		Password:     "ttl-secret",
		Encryption:   EncryptXOR,
		MaxPacketAge: 30 * time.Second,
		Clock:        fakeClk,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, pkt Packet) error {
			received <- pkt
			return nil
		},
	})
	addr, _ := startTestServer(t, srv)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Packet stamped at T+30s is accepted at T (|delta| == 30s <= maxAge).
	futurePkt := Packet{
		HostName:     "edge-01",
		ServiceDesc:  "HTTP",
		ReturnCode:   0,
		PluginOutput: "OK - future skew",
		Timestamp:    baseTime.Add(30 * time.Second),
	}
	if err := Send(ctx, addr, "ttl-secret", EncryptXOR, futurePkt); err != nil {
		t.Fatalf("first Send: %v", err)
	}
	select {
	case <-received:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial packet")
	}

	// At T+31s, |(T+30s) - (T+31s)| == 1s <= maxAge, so only 2*maxAge (60s) TTL catches the replay.
	fakeClk.Advance(31 * time.Second)
	if err := Send(ctx, addr, "ttl-secret", EncryptXOR, futurePkt); err != nil {
		t.Fatalf("replay Send write: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for srv.Stats().Replayed < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if st := srv.Stats(); st.Replayed != 1 || st.Accepted != 1 {
		t.Fatalf("expected replay blocked at T+31s with maxAge=30s, got %+v", st)
	}

	// Canonical replay hash: mutating padding & post-NUL bytes with recomputed CRC32 must still match.
	raw, err := MarshalDataPacket(futurePkt)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	mutated := raw
	mutated[2] = 0xaa   // alignment padding
	mutated[719] = 0xbb // trailing padding
	mutated[77] = 0xcc  // post-NUL byte in host buffer
	binary.BigEndian.PutUint32(mutated[4:8], 0)
	binary.BigEndian.PutUint32(mutated[4:8], crc32.ChecksumIEEE(mutated[:]))

	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial mutated: %v", err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	var initPkt [InitPacketSize]byte
	if _, err := io.ReadFull(conn, initPkt[:]); err != nil {
		t.Fatalf("read init: %v", err)
	}
	xorCrypt(mutated[:], initPkt[:IVSize], "ttl-secret")
	if _, err := conn.Write(mutated[:]); err != nil {
		t.Fatalf("write mutated: %v", err)
	}
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		_ = tcpConn.CloseWrite()
	}
	_, _ = io.ReadAll(conn)

	if st := srv.Stats(); st.Replayed != 2 || st.Accepted != 1 {
		t.Fatalf("expected padding/post-NUL mutated replay to be rejected, got %+v", st)
	}
}

func TestNSCA_NegativeMaxPacketAgeRejected(t *testing.T) {
	srv := NewServer(Options{MaxPacketAge: -5 * time.Second})
	if err := srv.ListenAndServe(context.Background()); !errors.Is(err, ErrInvalidMaxPacketAge) {
		t.Fatalf("expected ErrInvalidMaxPacketAge from ListenAndServe, got %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	if err := srv.Serve(context.Background(), ln); !errors.Is(err, ErrInvalidMaxPacketAge) {
		t.Fatalf("expected ErrInvalidMaxPacketAge from Serve, got %v", err)
	}
}

func TestNSCA_AllowedCIDRsAndPerIPCapAndLimits(t *testing.T) {
	// 1. CIDR allowlist rejects 127.0.0.1 when only 10.0.0.0/8 is permitted.
	srvDeny := NewServer(Options{
		AllowedCIDRs: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	denyAddr, stopDeny := startTestServer(t, srvDeny)
	conn, err := net.DialTimeout("tcp", denyAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial deny: %v", err)
	}
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.ReadAll(conn)
	_ = conn.Close()
	stopDeny()
	if st := srvDeny.Stats(); st.Rejected != 1 || st.TotalConnections != 0 {
		t.Fatalf("expected CIDR deny to reject connection before handler, got %+v", st)
	}

	// 2. Per-IP cap (MaxConnsPerIP=2) + CIDR allow (127.0.0.0/8) + MaxPacketsPerConn=2.
	srvAllow := NewServer(Options{
		AllowedCIDRs:      []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		MaxConnsPerIP:     2,
		MaxPacketsPerConn: 2,
		ConnTimeout:       3 * time.Second,
		HandlerTimeout:    50 * time.Millisecond,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	allowAddr, _ := startTestServer(t, srvAllow)

	c1, err := net.DialTimeout("tcp", allowAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial c1: %v", err)
	}
	defer func() { _ = c1.Close() }()
	c2, err := net.DialTimeout("tcp", allowAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial c2: %v", err)
	}
	defer func() { _ = c2.Close() }()

	// Read init packets so both connections are definitely registered.
	var init1, init2 [InitPacketSize]byte
	if _, err := io.ReadFull(c1, init1[:]); err != nil {
		t.Fatalf("init1: %v", err)
	}
	if _, err := io.ReadFull(c2, init2[:]); err != nil {
		t.Fatalf("init2: %v", err)
	}

	// Third concurrent connection from 127.0.0.1 must be rejected.
	c3, err := net.DialTimeout("tcp", allowAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial c3: %v", err)
	}
	_ = c3.SetDeadline(time.Now().Add(2 * time.Second))
	if n, err := io.ReadAll(c3); err != nil || len(n) != 0 {
		t.Fatalf("expected 3rd per-IP connection closed immediately with 0 bytes, got n=%d err=%v", len(n), err)
	}
	_ = c3.Close()

	// Closing c1 frees a slot for a new connection that enforces MaxPacketsPerConn=2.
	_ = c1.Close()
	deadline := time.Now().Add(2 * time.Second)
	for srvAllow.Stats().ActiveConnections > 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	batch := []Packet{
		{HostName: "lim-1", ReturnCode: 0, PluginOutput: "ok1"},
		{HostName: "lim-2", ReturnCode: 0, PluginOutput: "ok2"},
		{HostName: "lim-3", ReturnCode: 0, PluginOutput: "ok3"},
	}
	// SendBatch sends 3 packets; server should accept at most 2.
	_ = SendBatch(ctx, allowAddr, "", EncryptNone, batch)
	deadline = time.Now().Add(2 * time.Second)
	for (srvAllow.Stats().Accepted < 2 || srvAllow.Stats().ActiveConnections > 1) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if st := srvAllow.Stats(); st.Accepted != 2 {
		t.Fatalf("expected MaxPacketsPerConn=2 to accept exactly 2 packets, got %+v", st)
	}
}

type flakyAcceptListener struct {
	inner     net.Listener
	fails     atomic.Int32
	readyOnce sync.Once
	ready     chan struct{}
}

func (f *flakyAcceptListener) Accept() (net.Conn, error) {
	if f.fails.Add(1) <= 2 {
		return nil, errors.New("simulated transient accept error")
	}
	f.readyOnce.Do(func() { close(f.ready) })
	return f.inner.Accept()
}
func (f *flakyAcceptListener) Close() error   { return f.inner.Close() }
func (f *flakyAcceptListener) Addr() net.Addr { return f.inner.Addr() }

func TestNSCA_TransientAcceptErrorRetries(t *testing.T) {
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	flaky := &flakyAcceptListener{inner: rawLn, ready: make(chan struct{})}
	received := make(chan Packet, 1)
	srv := NewServer(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, pkt Packet) error {
			received <- pkt
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx, flaky)
	}()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-flaky.ready:
		case <-time.After(3 * time.Second):
			t.Error("timed out waiting for flaky listener to enter real Accept")
			return
		}
		sCtx, sCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer sCancel()
		if err := Send(sCtx, rawLn.Addr().String(), "", EncryptNone, Packet{HostName: "after-flake", ReturnCode: 0, PluginOutput: "ok"}); err != nil {
			t.Errorf("Send after transient accept error failed: %v", err)
		}
	}()

	select {
	case got := <-received:
		if got.HostName != "after-flake" {
			t.Fatalf("unexpected packet: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for server to recover from transient accept errors")
	}
	cancel()
	wg.Wait()
	if err := <-done; err != nil {
		t.Fatalf("expected clean shutdown after transient accept errors, got %v", err)
	}
}

func TestNSCA_DefaultListenAddrIsLoopback(t *testing.T) {
	if DefaultListenAddr != "127.0.0.1:5667" {
		t.Fatalf("expected loopback DefaultListenAddr 127.0.0.1:5667, got %q", DefaultListenAddr)
	}
}
