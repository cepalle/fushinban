// SPDX-License-Identifier: AGPL-3.0-or-later

package nsca

import (
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"
)

// version2 encodes a packet as the clients of NSCA 2 do: with the padding of the C structure, or
// without it.
func version2(t *testing.T, pkt Packet) (aligned [DataPacketSize]byte, packed [PackedDataPacketSize]byte) {
	t.Helper()
	aligned, err := MarshalDataPacket(pkt)
	if err != nil {
		t.Fatal(err)
	}
	binary.BigEndian.PutUint16(aligned[0:2], PacketVersion2)
	copy(packed[0:2], aligned[0:2])
	copy(packed[2:], aligned[4:])
	for _, p := range []struct{ raw, crc []byte }{{aligned[:], aligned[4:8]}, {packed[:], packed[2:6]}} {
		clear(p.crc)
		binary.BigEndian.PutUint32(p.crc, crc32.ChecksumIEEE(p.raw))
	}
	return aligned, packed
}

// startReceiving starts a server that uses XOR and returns the packets it accepts.
func startReceiving(t *testing.T, password string, legacyStaticIV bool) (*Server, string, <-chan Packet) {
	t.Helper()
	received := make(chan Packet, 4)
	srv := NewServer(Options{
		Password: password, Encryption: EncryptXOR, LegacyStaticXORIV: legacyStaticIV,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnCheck: func(_ context.Context, pkt Packet) error {
			received <- pkt
			return nil
		},
	})
	addr, _ := startTestServer(t, srv)
	return srv, addr, received
}

// sendLegacy sends what payloads returns for the time of the server on one connection, and
// encrypts everything with the same vector, as send_nsca does.
func sendLegacy(t *testing.T, addr, password string, payloads func(at time.Time) [][]byte) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	var hello [InitPacketSize]byte
	if _, err := io.ReadFull(conn, hello[:]); err != nil {
		t.Fatal(err)
	}
	for _, raw := range payloads(time.Unix(int64(binary.BigEndian.Uint32(hello[IVSize:])), 0).UTC()) {
		xorCrypt(raw, hello[:IVSize], password)
		if _, err := conn.Write(raw); err != nil {
			t.Fatal(err)
		}
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	}
	_, _ = io.ReadAll(conn)
}

func expectHosts(t *testing.T, received <-chan Packet, hosts ...string) {
	t.Helper()
	for _, want := range hosts {
		select {
		case got := <-received:
			if got.HostName != want {
				t.Errorf("received %q, want %q", got.HostName, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s was not received", want)
		}
	}
}

func TestSeveralPacketsWithTheSameVector(t *testing.T) {
	payloads := func(at time.Time) (out [][]byte) {
		for _, host := range []string{"h1", "h2", "h3"} {
			raw, err := MarshalDataPacket(Packet{HostName: host, ServiceDesc: "CPU", PluginOutput: "OK", Timestamp: at})
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, raw[:])
		}
		return out
	}
	srv, addr, received := startReceiving(t, "secret", true)
	sendLegacy(t, addr, "secret", payloads)
	expectHosts(t, received, "h1", "h2", "h3")
	if st := srv.Stats(); st.Accepted != 3 || st.Rejected != 0 {
		t.Errorf("stats: %+v", st)
	}

	srv, addr, received = startReceiving(t, "secret", false)
	sendLegacy(t, addr, "secret", payloads)
	expectHosts(t, received, "h1")
	if st := srv.Stats(); st.Accepted != 1 || st.Rejected == 0 {
		t.Errorf("stats without LegacyStaticXORIV: %+v", st)
	}
}

func TestPacketsOfVersion2(t *testing.T) {
	want := Packet{HostName: "web", ServiceDesc: "HTTP", ReturnCode: 1, PluginOutput: "WARNING - slow", Timestamp: time.Unix(1_700_000_000, 0).UTC()}
	aligned, packed := version2(t, want)
	if got, err := UnmarshalDataPacket(aligned); err != nil || got != want {
		t.Errorf("aligned: %+v, %v", got, err)
	}
	if got, err := UnmarshalPackedDataPacket(packed); err != nil || got != want {
		t.Errorf("packed: %+v, %v", got, err)
	}
	packed[20]++
	if _, err := UnmarshalPackedDataPacket(packed); !errors.Is(err, ErrInvalidCRC) {
		t.Errorf("altered: %v", err)
	}

	_, addr, received := startReceiving(t, "secret", false)
	for _, host := range []string{"aligned", "packed"} {
		sendLegacy(t, addr, "secret", func(at time.Time) [][]byte {
			aligned, packed := version2(t, Packet{HostName: host, Timestamp: at})
			if host == "packed" {
				return [][]byte{packed[:]}
			}
			return [][]byte{aligned[:]}
		})
	}
	expectHosts(t, received, "aligned", "packed")
}
