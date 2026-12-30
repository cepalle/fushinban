// SPDX-License-Identifier: AGPL-3.0-or-later

package nsca

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"
)

func TestNSCA_AES_Modes_RoundTripAndBadKey(t *testing.T) {
	modes := []struct {
		name string
		mode int
	}{
		{"aes128-cfb", EncryptRijndael128},
		{"aes192-cfb", EncryptRijndael192},
		{"aes256-cfb", EncryptRijndael256},
	}

	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			const password = "nsca-aes-strong-passphrase-123456"
			received := make(chan Packet, 4)
			srv := NewServer(Options{
				Password:   password,
				Encryption: tc.mode,
				Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
				OnCheck: func(_ context.Context, pkt Packet) error {
					received <- pkt
					return nil
				},
			})
			addr, _ := startTestServer(t, srv)

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			// 1. Multi-packet v3 batch with valid key succeeds.
			batch := []Packet{
				{HostName: "aes-host-1", ServiceDesc: "CPU", ReturnCode: 0, PluginOutput: "OK - AES check 1"},
				{HostName: "aes-host-2", ServiceDesc: "MEM", ReturnCode: 1, PluginOutput: "WARN - AES check 2"},
			}
			if err := SendBatch(ctx, addr, password, tc.mode, batch); err != nil {
				t.Fatalf("SendBatch(%s): %v", tc.name, err)
			}
			for i, want := range batch {
				select {
				case got := <-received:
					if got.HostName != want.HostName || got.ServiceDesc != want.ServiceDesc || got.ReturnCode != want.ReturnCode || got.PluginOutput != want.PluginOutput {
						t.Fatalf("packet %d mismatch: got=%+v want=%+v", i, got, want)
					}
				case <-time.After(3 * time.Second):
					t.Fatalf("timed out waiting for %s packet %d", tc.name, i)
				}
			}

			// Verify ciphertext actually scrambles plaintext hostname.
			sampleRaw, err := MarshalDataPacket(Packet{
				HostName: "secret-hostname-xyz", ReturnCode: 0, PluginOutput: "OK", Timestamp: time.Now().UTC(),
			})
			if err != nil {
				t.Fatal(err)
			}
			ct := sampleRaw
			iv := bytes.Repeat([]byte{0x42}, IVSize)
			if err := encryptPacketBytes(tc.mode, ct[:], iv, password); err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(ct[:], []byte("secret-hostname-xyz")) {
				t.Fatalf("%s ciphertext leaked plaintext hostname", tc.name)
			}

			// 2. Wrong password is rejected.
			if err := Send(ctx, addr, "wrong-key", tc.mode, Packet{
				HostName: "bad-key-host", ReturnCode: 0, PluginOutput: "nope",
			}); err != nil {
				t.Fatalf("wrong-key Send write error: %v", err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for srv.Stats().BadCRC < 1 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if st := srv.Stats(); st.BadCRC < 1 || st.Accepted != 2 {
				t.Fatalf("%s expected wrong key rejected (bad_crc>=1, accepted=2), got %+v", tc.name, st)
			}

			// 3. Packed NSCA v2 packet encrypted with AES mode also succeeds.
			conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			var initPkt [InitPacketSize]byte
			if _, err := io.ReadFull(conn, initPkt[:]); err != nil {
				t.Fatal(err)
			}
			ts := time.Unix(int64(binary.BigEndian.Uint32(initPkt[IVSize:InitPacketSize])), 0).UTC()
			v2Raw, err := MarshalPackedDataPacket(Packet{
				HostName: "aes-v2-packed", ServiceDesc: "HTTP", ReturnCode: 0, PluginOutput: "OK v2", Timestamp: ts,
			}, PacketVersion2)
			if err != nil {
				t.Fatal(err)
			}
			if err := encryptPacketBytes(tc.mode, v2Raw[:], initPkt[:IVSize], password); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Write(v2Raw[:]); err != nil {
				t.Fatal(err)
			}
			if tcConn, ok := conn.(*net.TCPConn); ok {
				_ = tcConn.CloseWrite()
			}
			_, _ = io.ReadAll(conn)

			select {
			case got := <-received:
				if got.HostName != "aes-v2-packed" {
					t.Fatalf("expected aes-v2-packed, got %+v", got)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("timed out waiting for %s packed v2 packet", tc.name)
			}
		})
	}
}
