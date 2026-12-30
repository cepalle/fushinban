// SPDX-License-Identifier: AGPL-3.0-or-later

package nsca

import (
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"
)

func TestNSCA_LegacyStaticXORIV_MultiPacketCompat(t *testing.T) {
	const password = "compat-send-nsca-secret"
	received := make(chan Packet, 4)
	srv := NewServer(Options{
		Password:          password,
		Encryption:        EncryptXOR,
		LegacyStaticXORIV: true,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, pkt Packet) error {
			received <- pkt
			return nil
		},
	})
	addr, _ := startTestServer(t, srv)

	batch := []Packet{
		{HostName: "legacy-1", ServiceDesc: "CPU", ReturnCode: 0, PluginOutput: "OK 1"},
		{HostName: "legacy-2", ServiceDesc: "MEM", ReturnCode: 1, PluginOutput: "WARN 2"},
		{HostName: "legacy-3", ServiceDesc: "DISK", ReturnCode: 2, PluginOutput: "CRIT 3"},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := SendBatchCompat(ctx, addr, password, EncryptXOR, batch); err != nil {
		t.Fatalf("SendBatchCompat failed: %v", err)
	}
	for i, want := range batch {
		select {
		case got := <-received:
			if got.HostName != want.HostName || got.ServiceDesc != want.ServiceDesc || got.ReturnCode != want.ReturnCode || got.PluginOutput != want.PluginOutput {
				t.Fatalf("packet %d mismatch: got=%+v want=%+v", i, got, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for compat packet %d", i)
		}
	}
	if st := srv.Stats(); st.Accepted != 3 || st.Rejected != 0 {
		t.Fatalf("expected 3 accepted / 0 rejected, got %+v", st)
	}
}

func TestNSCA_V2AlignedAndPackedPackets(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	want := Packet{
		HostName:     "v2-host",
		ServiceDesc:  "HTTP",
		ReturnCode:   1,
		PluginOutput: "WARNING - slow",
		Timestamp:    now,
	}

	// 1. Aligned 720-byte v2 marshal/unmarshal round-trip.
	rawAligned, err := MarshalDataPacketV2(want)
	if err != nil {
		t.Fatalf("MarshalDataPacketV2: %v", err)
	}
	gotAligned, err := UnmarshalDataPacket(rawAligned)
	if err != nil {
		t.Fatalf("UnmarshalDataPacket(v2): %v", err)
	}
	if gotAligned != want {
		t.Fatalf("aligned v2 mismatch: got=%+v want=%+v", gotAligned, want)
	}

	// 2. Packed 716-byte v2 marshal/unmarshal round-trip.
	rawPacked, err := MarshalPackedDataPacket(want, PacketVersion2)
	if err != nil {
		t.Fatalf("MarshalPackedDataPacket: %v", err)
	}
	gotPacked, err := UnmarshalPackedDataPacket(rawPacked)
	if err != nil {
		t.Fatalf("UnmarshalPackedDataPacket(v2): %v", err)
	}
	if gotPacked != want {
		t.Fatalf("packed v2 mismatch: got=%+v want=%+v", gotPacked, want)
	}

	// 3. End-to-end TCP submission of both aligned v2 (720B) and packed v2 (716B) with XOR.
	const password = "v2-wire-password"
	received := make(chan Packet, 4)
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

	sendRaw := func(makePayload func(ts time.Time) []byte) {
		t.Helper()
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
		ts := time.Unix(int64(binary.BigEndian.Uint32(initPkt[IVSize:InitPacketSize])), 0).UTC()
		payload := makePayload(ts)
		xorCrypt(payload, initPkt[:IVSize], password)
		if _, err := conn.Write(payload); err != nil {
			t.Fatalf("write: %v", err)
		}
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		_, _ = io.ReadAll(conn)
	}

	sendRaw(func(ts time.Time) []byte {
		p := want
		p.HostName = "v2-aligned-wire"
		p.Timestamp = ts
		raw, err := MarshalDataPacketV2(p)
		if err != nil {
			t.Fatal(err)
		}
		return raw[:]
	})
	sendRaw(func(ts time.Time) []byte {
		p := want
		p.HostName = "v2-packed-wire"
		p.Timestamp = ts
		raw, err := MarshalPackedDataPacket(p, PacketVersion2)
		if err != nil {
			t.Fatal(err)
		}
		return raw[:]
	})

	seen := map[string]bool{}
	for range 2 {
		select {
		case got := <-received:
			seen[got.HostName] = true
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for v2 packets, seen=%v", seen)
		}
	}
	if !seen["v2-aligned-wire"] || !seen["v2-packed-wire"] {
		t.Fatalf("missing v2 packets: %v", seen)
	}
}
