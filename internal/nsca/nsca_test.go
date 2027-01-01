// SPDX-License-Identifier: AGPL-3.0-or-later

package nsca

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"
)

func startTestServer(t *testing.T, srv *Server) (addr string, shutdown func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx, ln)
	}()

	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("server Serve error: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Errorf("timed out waiting for NSCA server shutdown")
			}
		})
	}
	t.Cleanup(stop)
	return ln.Addr().String(), stop
}

// waitStats waits until the counters of srv satisfy want. The server updates them after OnCheck
// returns, so a test that has just received a packet can still read the old values.
func waitStats(t *testing.T, srv *Server, want func(Stats) bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for st := srv.Stats(); !want(st); st = srv.Stats() {
		if time.Now().After(deadline) {
			t.Fatalf("unexpected stats: %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestNSCA_EncryptionNone_HostAndService(t *testing.T) {
	received := make(chan Packet, 4)
	srv := &Server{
		Encryption: EncryptNone,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, pkt Packet) error {
			received <- pkt
			return nil
		},
	}
	addr, _ := startTestServer(t, srv)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hostPkt := Packet{
		HostName:     "edge-gw-01",
		ServiceDesc:  "",
		ReturnCode:   0,
		PluginOutput: "PING OK - rta 1.2ms | rta=1.2ms;100;500;0",
	}
	if err := Send(ctx, addr, "", EncryptNone, hostPkt); err != nil {
		t.Fatalf("Send host check: %v", err)
	}

	svcPkt := Packet{
		HostName:     "db-primary-01",
		ServiceDesc:  "PostgreSQL Connections",
		ReturnCode:   2,
		PluginOutput: "CRITICAL - 198/200 connections active | active=198;150;180;0;200",
	}
	if err := Send(ctx, addr, "", EncryptNone, svcPkt); err != nil {
		t.Fatalf("Send service check: %v", err)
	}

	expected := map[string]Packet{
		hostPkt.HostName: hostPkt,
		svcPkt.HostName:  svcPkt,
	}
	for range 2 {
		select {
		case got := <-received:
			want, ok := expected[got.HostName]
			if !ok {
				t.Fatalf("unexpected packet: %+v", got)
			}
			if got.HostName != want.HostName || got.ServiceDesc != want.ServiceDesc ||
				got.ReturnCode != want.ReturnCode || got.PluginOutput != want.PluginOutput {
				t.Fatalf("packet mismatch:\n got: %+v\nwant: %+v", got, want)
			}
			if got.Timestamp.IsZero() {
				t.Fatalf("expected non-zero server timestamp on %+v", got)
			}
			delete(expected, got.HostName)
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for remaining packets: %+v", expected)
		}
	}

	// Wait briefly until accepted counter reflects both packets.
	deadline := time.Now().Add(2 * time.Second)
	for srv.Stats().Accepted < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	st := srv.Stats()
	if st.Accepted != 2 || st.Rejected != 0 {
		t.Fatalf("unexpected stats: %+v", st)
	}
}

func TestNSCA_EncryptionXOR_WithPassword(t *testing.T) {
	const password = "fushinban-nsca-xor-secret!"
	received := make(chan Packet, 4)
	srv := &Server{
		Password:   password,
		Encryption: EncryptXOR,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, pkt Packet) error {
			received <- pkt
			return nil
		},
	}
	addr, _ := startTestServer(t, srv)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	want := Packet{
		HostName:     "app-worker-07",
		ServiceDesc:  "Queue Depth",
		ReturnCode:   1,
		PluginOutput: "WARNING - queue depth 412 | depth=412;300;600;0",
	}
	if err := Send(ctx, addr, password, EncryptXOR, want); err != nil {
		t.Fatalf("Send XOR: %v", err)
	}

	select {
	case got := <-received:
		if got.HostName != want.HostName || got.ServiceDesc != want.ServiceDesc ||
			got.ReturnCode != want.ReturnCode || got.PluginOutput != want.PluginOutput {
			t.Fatalf("XOR packet mismatch:\n got: %+v\nwant: %+v", got, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for XOR packet")
	}

	// Verify XOR encryption actually scrambles wire payload.
	raw, err := MarshalDataPacket(Packet{
		HostName:     want.HostName,
		ServiceDesc:  want.ServiceDesc,
		ReturnCode:   want.ReturnCode,
		PluginOutput: want.PluginOutput,
		Timestamp:    time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("MarshalDataPacket: %v", err)
	}
	encrypted := raw
	iv := bytes.Repeat([]byte{0x5a, 0xa5, 0x3c, 0xc3}, IVSize/4)
	xorCrypt(encrypted[:], iv, password)
	if bytes.Contains(encrypted[:], []byte(want.HostName)) {
		t.Fatalf("expected XOR ciphertext not to contain plaintext hostname")
	}
	xorCrypt(encrypted[:], iv, password)
	if encrypted != raw {
		t.Fatalf("XOR decryption did not recover original packet")
	}
}

func TestNSCA_BadCRC_Rejected(t *testing.T) {
	called := make(chan Packet, 1)
	srv := &Server{
		Encryption: EncryptNone,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, pkt Packet) error {
			called <- pkt
			return nil
		},
	}
	addr, _ := startTestServer(t, srv)

	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	var initPkt [InitPacketSize]byte
	if _, err := io.ReadFull(conn, initPkt[:]); err != nil {
		t.Fatalf("read init: %v", err)
	}
	serverTS := binary.BigEndian.Uint32(initPkt[IVSize:InitPacketSize])

	raw, err := MarshalDataPacket(Packet{
		HostName:     "corrupted-host",
		ServiceDesc:  "Disk",
		ReturnCode:   2,
		PluginOutput: "CRITICAL - tampered",
		Timestamp:    time.Unix(int64(serverTS), 0).UTC(),
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// Flip a byte inside pluginOutput to invalidate the CRC32.
	raw[210] ^= 0xff

	if _, err := UnmarshalDataPacket(raw); !errors.Is(err, ErrInvalidCRC) {
		t.Fatalf("expected ErrInvalidCRC locally, got %v", err)
	}

	if _, err := conn.Write(raw[:]); err != nil {
		t.Fatalf("write bad packet: %v", err)
	}
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		_ = tcpConn.CloseWrite()
	}
	// Wait for the server to finish rejecting and close the connection.
	_, _ = io.ReadAll(conn)

	select {
	case pkt := <-called:
		t.Fatalf("expected bad CRC packet to be rejected, but OnCheck received %+v", pkt)
	default:
	}
	st := srv.Stats()
	if st.Rejected != 1 || st.Accepted != 0 {
		t.Fatalf("expected 1 rejected and 0 accepted, got %+v", st)
	}
}

func TestNSCA_WrongPassword_Rejected(t *testing.T) {
	called := make(chan Packet, 2)
	srv := &Server{
		Password:   "correct-nsca-password",
		Encryption: EncryptXOR,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, pkt Packet) error {
			called <- pkt
			return nil
		},
	}
	addr, _ := startTestServer(t, srv)

	// Send with wrong password over raw TCP so we can synchronize on connection close.
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	var initPkt [InitPacketSize]byte
	if _, err := io.ReadFull(conn, initPkt[:]); err != nil {
		t.Fatalf("read init: %v", err)
	}
	serverTS := binary.BigEndian.Uint32(initPkt[IVSize:InitPacketSize])
	raw, err := MarshalDataPacket(Packet{
		HostName:     "rogue-host",
		ServiceDesc:  "HTTP",
		ReturnCode:   0,
		PluginOutput: "OK",
		Timestamp:    time.Unix(int64(serverTS), 0).UTC(),
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	xorCrypt(raw[:], initPkt[:IVSize], "wrong-password")
	if _, err := conn.Write(raw[:]); err != nil {
		t.Fatalf("write: %v", err)
	}
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		_ = tcpConn.CloseWrite()
	}
	_, _ = io.ReadAll(conn)
	_ = conn.Close()

	select {
	case pkt := <-called:
		t.Fatalf("expected wrong-password packet to be rejected, got %+v", pkt)
	default:
	}
	st := srv.Stats()
	if st.Rejected != 1 || st.Accepted != 0 {
		t.Fatalf("expected 1 rejected and 0 accepted, got %+v", st)
	}

	// Confirm server still accepts a valid check with the right password.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := Send(ctx, addr, "correct-nsca-password", EncryptXOR, Packet{
		HostName:     "legit-host",
		ServiceDesc:  "HTTP",
		ReturnCode:   0,
		PluginOutput: "HTTP OK",
	}); err != nil {
		t.Fatalf("valid Send after rejection failed: %v", err)
	}
	select {
	case got := <-called:
		if got.HostName != "legit-host" {
			t.Fatalf("unexpected host: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for valid packet")
	}

	// Send a Windows-1252 encoded French output (simulating Windows send_nsca.exe) and verify valid UTF-8 decoding.
	win1252Out := string([]byte{'O', 'K', ' ', '-', ' ', 'D', 'i', 's', 'q', 'u', 'e', ' ', 'C', ':', '\\', ' ', 'u', 't', 'i', 'l', 'i', 's', 0xE9, ' ', '8', '0', '%'})
	if err := Send(ctx, addr, "correct-nsca-password", EncryptXOR, Packet{
		HostName:     "win-srv-01",
		ServiceDesc:  string([]byte{'M', 0xE9, 'm', 'o', 'i', 'r', 'e'}),
		ReturnCode:   0,
		PluginOutput: win1252Out,
	}); err != nil {
		t.Fatalf("Send Windows-1252 packet failed: %v", err)
	}
	select {
	case got := <-called:
		if got.ServiceDesc != "Mémoire" || got.PluginOutput != `OK - Disque C:\ utilisé 80%` {
			t.Fatalf("expected clean UTF-8 decoded NSCA packet, got svc=%q out=%q", got.ServiceDesc, got.PluginOutput)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for Windows-1252 NSCA packet")
	}
}

func TestNSCA_StaleTimestamp_Rejected(t *testing.T) {
	called := make(chan Packet, 1)
	srv := &Server{
		Password:     "replay-secret",
		Encryption:   EncryptXOR,
		MaxPacketAge: 10 * time.Second,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, pkt Packet) error {
			called <- pkt
			return nil
		},
	}
	addr, _ := startTestServer(t, srv)

	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	var initPkt [InitPacketSize]byte
	if _, err := io.ReadFull(conn, initPkt[:]); err != nil {
		t.Fatalf("read init: %v", err)
	}
	raw, err := MarshalDataPacket(Packet{
		HostName:     "replay-host",
		ServiceDesc:  "CPU",
		ReturnCode:   0,
		PluginOutput: "OK",
		Timestamp:    time.Now().UTC().Add(-2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	xorCrypt(raw[:], initPkt[:IVSize], "replay-secret")
	if _, err := conn.Write(raw[:]); err != nil {
		t.Fatalf("write: %v", err)
	}
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		_ = tcpConn.CloseWrite()
	}
	_, _ = io.ReadAll(conn)

	select {
	case pkt := <-called:
		t.Fatalf("expected stale packet to be rejected, got %+v", pkt)
	default:
	}
	if st := srv.Stats(); st.Rejected != 1 || st.Accepted != 0 {
		t.Fatalf("expected 1 rejected, got %+v", st)
	}
}

func TestNSCA_ConcurrentSubmissions_Race(t *testing.T) {
	const (
		workers       = 16
		perWorker     = 5
		totalExpected = workers * perWorker
		password      = "concurrent-race-pass"
	)

	var (
		mu   sync.Mutex
		seen = make(map[string]Packet, totalExpected)
	)
	doneAll := make(chan struct{})

	srv := &Server{
		Password:   password,
		Encryption: EncryptXOR,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, pkt Packet) error {
			mu.Lock()
			seen[pkt.HostName+"/"+pkt.ServiceDesc] = pkt
			if len(seen) == totalExpected {
				close(doneAll)
			}
			mu.Unlock()
			return nil
		},
	}
	addr, shutdown := startTestServer(t, srv)

	var wg sync.WaitGroup
	errCh := make(chan error, totalExpected)
	for w := range workers {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := range perWorker {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				pkt := Packet{
					HostName:     fmt.Sprintf("node-%02d", workerID),
					ServiceDesc:  fmt.Sprintf("svc-%02d", i),
					ReturnCode:   i % 4,
					PluginOutput: fmt.Sprintf("check %d-%d ok | val=%d;;;", workerID, i, workerID*10+i),
				}
				err := Send(ctx, addr, password, EncryptXOR, pkt)
				cancel()
				if err != nil {
					errCh <- err
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent Send failed: %v", err)
	}

	select {
	case <-doneAll:
	case <-time.After(5 * time.Second):
		mu.Lock()
		gotCount := len(seen)
		mu.Unlock()
		t.Fatalf("timed out waiting for %d concurrent checks; received %d", totalExpected, gotCount)
	}

	shutdown()
	st := srv.Stats()
	if st.Accepted != totalExpected || st.Rejected != 0 {
		t.Fatalf("expected %d accepted / 0 rejected, got %+v", totalExpected, st)
	}
}

func TestNSCA_ValidationErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if err := Send(ctx, "127.0.0.1:1", "", 99, Packet{HostName: "h1"}); !errors.Is(err, ErrUnsupportedEncryption) {
		t.Fatalf("expected ErrUnsupportedEncryption, got %v", err)
	}
	if err := Send(ctx, "127.0.0.1:1", "", EncryptNone, Packet{HostName: ""}); !errors.Is(err, ErrEmptyHostName) {
		t.Fatalf("expected ErrEmptyHostName, got %v", err)
	}
	if err := Send(ctx, "127.0.0.1:1", "", EncryptNone, Packet{HostName: "h1", ReturnCode: 4}); !errors.Is(err, ErrInvalidReturnCode) {
		t.Fatalf("expected ErrInvalidReturnCode, got %v", err)
	}

	badSrv := &Server{Encryption: 42}
	if err := badSrv.ListenAndServe(ctx); !errors.Is(err, ErrUnsupportedEncryption) {
		t.Fatalf("expected server ErrUnsupportedEncryption, got %v", err)
	}
}

func TestReplayCache_RingEvictionAndExpiry(t *testing.T) {
	rc := newReplayCache(4)
	t0 := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	mk := func(id uint32) replayKey {
		var h [sha256.Size]byte
		binary.BigEndian.PutUint32(h[:4], id)
		return replayKey{timestamp: uint32(t0.Unix()), payloadHash: h}
	}

	// Fill to capacity (4).
	for i := uint32(1); i <= 4; i++ {
		if rc.checkAndRecord(mk(i), t0, 30*time.Second) {
			t.Fatalf("unexpected replay for fresh key %d", i)
		}
	}
	if !rc.checkAndRecord(mk(2), t0.Add(time.Second), 30*time.Second) {
		t.Fatal("expected key 2 to be detected as replay")
	}

	// Insert keys 5 and 6 to force FIFO wrap-around eviction of keys 1 and 2.
	for i := uint32(5); i <= 6; i++ {
		if rc.checkAndRecord(mk(i), t0.Add(2*time.Second), 30*time.Second) {
			t.Fatalf("unexpected replay for fresh key %d", i)
		}
	}
	if len(rc.entries) != 4 || rc.count != 4 {
		t.Fatalf("expected bounded cache size 4, got entries=%d count=%d", len(rc.entries), rc.count)
	}
	// Keys 3, 4, 5, 6 remain cached; key 1 was evicted.
	if !rc.checkAndRecord(mk(6), t0.Add(3*time.Second), 30*time.Second) {
		t.Fatal("expected key 6 to remain cached as replay")
	}
	if rc.checkAndRecord(mk(1), t0.Add(4*time.Second), 30*time.Second) {
		t.Fatal("expected evicted key 1 to be accepted again")
	}

	// Advancing past expiry clears all entries in O(1) each.
	if rc.checkAndRecord(mk(6), t0.Add(60*time.Second), 30*time.Second) {
		t.Fatal("expected expired key 6 to be accepted again")
	}
	if len(rc.entries) != 1 || rc.count != 1 {
		t.Fatalf("expected 1 entry after expiry sweep, got entries=%d count=%d", len(rc.entries), rc.count)
	}
}
