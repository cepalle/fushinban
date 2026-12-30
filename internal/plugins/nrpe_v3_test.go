// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestCheckNRPE_V3VariableLengthAndFallbackToV2(t *testing.T) {
	longOutput := "OK - large NRPE v3 payload: " + strings.Repeat("X", 2500) + " | metric=42;50;80;0"

	// 1. Mock NRPE v3 server returning a >2.5 KiB response.
	lnV3, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lnV3.Close()
	go func() {
		for {
			c, err := lnV3.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				req, err := readNRPEv3Packet(conn)
				if err != nil || req.Version != nrpePacketVersion3 || req.Type != nrpePacketQuery {
					return
				}
				resp, err := encodeNRPEv3Packet(nrpePacketV2{
					Version:    nrpePacketVersion3,
					Type:       nrpePacketResponse,
					ResultCode: 0,
					Buffer:     longOutput,
				})
				if err != nil {
					return
				}
				_, _ = conn.Write(resp)
			}(c)
		}
	}()

	h3, p3, _ := net.SplitHostPort(lnV3.Addr().String())
	r := loopbackRunner()
	res := r.Execute(context.Background(), domain.CheckRequest{
		CommandArgs: []string{"builtin://check_nrpe", "-3", "-n", "-H", h3, "-p", p3, "-c", "check_big"},
	})
	if res.ExitCode != 0 || !strings.Contains(res.Output, strings.Repeat("X", 2500)) || res.PerfdataRaw != "metric=42;50;80;0" {
		t.Fatalf("expected full >2.5 KiB NRPE v3 output, got code=%d len=%d perf=%q", res.ExitCode, len(res.Output), res.PerfdataRaw)
	}

	// 2. Mock legacy NRPE v2-only server: -3 must fall back cleanly to v2!
	lnV2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lnV2.Close()
	go func() {
		for {
			c, err := lnV2.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				var peek [2]byte
				if _, err := io.ReadFull(conn, peek[:]); err != nil {
					return
				}
				ver := binary.BigEndian.Uint16(peek[:])
				if ver == nrpePacketVersion3 {
					// Simulate legacy v2 daemon rejecting v3 header with EOF.
					return
				}
				var rest [nrpePacketSizeV2 - 2]byte
				if _, err := io.ReadFull(conn, rest[:]); err != nil {
					return
				}
				resp, _ := encodeNRPEv2Packet(nrpePacketV2{
					Version:    nrpePacketVersion2,
					Type:       nrpePacketResponse,
					ResultCode: 1,
					Buffer:     "WARNING - v2 fallback worked",
				})
				_, _ = conn.Write(resp[:])
			}(c)
		}
	}()

	h2, p2, _ := net.SplitHostPort(lnV2.Addr().String())
	res = r.Execute(context.Background(), domain.CheckRequest{
		CommandArgs: []string{"builtin://check_nrpe", "-3", "-n", "-H", h2, "-p", p2, "-c", "check_legacy"},
	})
	if res.ExitCode != 1 || !strings.Contains(res.Output, "v2 fallback worked") {
		t.Fatalf("expected NRPE v3 -> v2 fallback WARNING, got %+v", res)
	}
}
