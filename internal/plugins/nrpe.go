// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"flag"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/textenc"
)

var nrpeBufPool = sync.Pool{
	New: func() any {
		return new([nrpePacketSizeV2]byte)
	},
}

const (
	nrpePacketVersion2  = 2
	nrpePacketQuery     = 1
	nrpePacketResponse  = 2
	nrpeBufferSize      = 1024
	nrpePacketSizeV2    = 1036 // 2(ver) + 2(type) + 4(crc32) + 2(result) + 1024(buf) + 2(pad)
	nrpeDefaultPort     = 5666
	nrpeDefaultCommand  = "_NRPE_CHECK"
	nrpeDefaultDeadline = 10 * time.Second
)

type nrpePacketV2 struct {
	Version    int16
	Type       int16
	ResultCode int16
	Buffer     string
}

func encodeNRPEv2Packet(pkt nrpePacketV2) ([nrpePacketSizeV2]byte, error) {
	var raw [nrpePacketSizeV2]byte
	if len(pkt.Buffer) >= nrpeBufferSize {
		return raw, fmt.Errorf("NRPE payload exceeds %d bytes", nrpeBufferSize-1)
	}
	binary.BigEndian.PutUint16(raw[0:2], uint16(pkt.Version))
	binary.BigEndian.PutUint16(raw[2:4], uint16(pkt.Type))
	// Bytes 4..8 stay zero while computing IEEE CRC32.
	binary.BigEndian.PutUint16(raw[8:10], uint16(pkt.ResultCode))
	copy(raw[10:10+nrpeBufferSize], pkt.Buffer)
	// Trailing bytes 1034..1036 remain zero alignment padding.
	sum := crc32.ChecksumIEEE(raw[:])
	binary.BigEndian.PutUint32(raw[4:8], sum)
	return raw, nil
}

func decodeNRPEv2Packet(raw [nrpePacketSizeV2]byte) (nrpePacketV2, error) {
	var pkt nrpePacketV2
	gotCRC := binary.BigEndian.Uint32(raw[4:8])
	var checkCopy [nrpePacketSizeV2]byte
	copy(checkCopy[:], raw[:])
	binary.BigEndian.PutUint32(checkCopy[4:8], 0)
	wantCRC := crc32.ChecksumIEEE(checkCopy[:])
	if gotCRC != wantCRC {
		return pkt, fmt.Errorf("invalid NRPE CRC32 (got 0x%08x, expected 0x%08x)", gotCRC, wantCRC)
	}

	pkt.Version = int16(binary.BigEndian.Uint16(raw[0:2]))
	pkt.Type = int16(binary.BigEndian.Uint16(raw[2:4]))
	pkt.ResultCode = int16(binary.BigEndian.Uint16(raw[8:10]))

	bufSlice := raw[10 : 10+nrpeBufferSize]
	if nul := bytes.IndexByte(bufSlice, 0); nul >= 0 {
		bufSlice = bufSlice[:nul]
	}
	pkt.Buffer = strings.TrimRight(textenc.DecodeBytes(bufSlice), "\r\n")
	return pkt, nil
}

func checkNRPE(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_nrpe", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	host := fs.String("H", "", "NRPE target host")
	port := fs.Int("p", nrpeDefaultPort, "NRPE TCP port")
	command := fs.String("c", nrpeDefaultCommand, "NRPE command name")
	cmdArgs := fs.String("a", "", "optional NRPE command arguments")
	noTLS := fs.Bool("n", false, "disable TLS (use plain TCP)")
	useTLS := fs.Bool("S", false, "use TLS (enabled by default unless -n is set)")
	insecure := fs.Bool("k", false, "skip TLS certificate verification")
	if err := fs.Parse(args); err != nil {
		return 3, fmt.Sprintf("NRPE UNKNOWN - invalid args: %v", err)
	}

	targetHost := strings.TrimSpace(*host)
	if targetHost == "" {
		return 3, "NRPE UNKNOWN - check_nrpe requires -H <host>"
	}
	if *port <= 0 || *port > 65535 {
		return 3, fmt.Sprintf("NRPE UNKNOWN - invalid port %d", *port)
	}
	if *noTLS && *useTLS {
		return 3, "NRPE UNKNOWN - cannot specify both -S (TLS) and -n (no-TLS)"
	}

	payload := strings.TrimSpace(*command)
	if payload == "" {
		payload = nrpeDefaultCommand
	}
	if strings.ContainsAny(payload, "\x00!") {
		return 3, "NRPE UNKNOWN - command contains forbidden character"
	}
	if *cmdArgs != "" || fs.NArg() > 0 {
		var argParts []string
		if *cmdArgs != "" {
			if strings.ContainsAny(*cmdArgs, "\x00!") {
				return 3, "NRPE UNKNOWN - argument contains forbidden character"
			}
			argParts = append(argParts, *cmdArgs)
		}
		for _, extra := range fs.Args() {
			if strings.ContainsAny(extra, "\x00!") {
				return 3, "NRPE UNKNOWN - argument contains forbidden character"
			}
			argParts = append(argParts, extra)
		}
		payload = payload + "!" + strings.Join(argParts, "!")
	}

	queryBytes, err := encodeNRPEv2Packet(nrpePacketV2{
		Version:    nrpePacketVersion2,
		Type:       nrpePacketQuery,
		ResultCode: 0,
		Buffer:     payload,
	})
	if err != nil {
		return 3, fmt.Sprintf("NRPE UNKNOWN - %v", err)
	}

	hsCtx := ctx
	var hsCancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		hsCtx, hsCancel = context.WithTimeout(ctx, nrpeDefaultDeadline)
	}
	if hsCancel != nil {
		defer hsCancel()
	}

	addr := net.JoinHostPort(targetHost, strconv.Itoa(*port))
	rawConn, err := env.dialerOrDefault().DialContext(hsCtx, "tcp", addr)
	if err != nil {
		return 2, fmt.Sprintf("NRPE CRITICAL - connect %s failed: %v", addr, err)
	}

	conn := rawConn
	if !*noTLS {
		tlsConn := tls.Client(rawConn, &tls.Config{
			ServerName:         targetHost,
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: *insecure, // #nosec G402 -- explicit -k opt-in for self-signed NRPE agents
			ClientSessionCache: env.TLSSessionCache,
		})
		if err := tlsConn.HandshakeContext(hsCtx); err != nil {
			_ = rawConn.Close()
			return 2, fmt.Sprintf("NRPE CRITICAL - connect %s failed: %v", addr, err)
		}
		conn = tlsConn
	}
	defer func() { _ = conn.Close() }()

	deadline := time.Now().Add(nrpeDefaultDeadline)
	if dl, ok := hsCtx.Deadline(); ok {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)

	if _, err := conn.Write(queryBytes[:]); err != nil {
		return 2, fmt.Sprintf("NRPE CRITICAL - send query to %s failed: %v", addr, err)
	}

	respBuf := nrpeBufPool.Get().(*[nrpePacketSizeV2]byte)
	defer nrpeBufPool.Put(respBuf)
	if _, err := io.ReadFull(conn, respBuf[:]); err != nil {
		return 2, fmt.Sprintf("NRPE CRITICAL - read response from %s failed: %v", addr, err)
	}

	respPkt, err := decodeNRPEv2Packet(*respBuf)
	if err != nil {
		return 3, fmt.Sprintf("NRPE UNKNOWN - %v", err)
	}
	if respPkt.Version != nrpePacketVersion2 {
		return 3, fmt.Sprintf("NRPE UNKNOWN - unsupported response version %d", respPkt.Version)
	}
	if respPkt.Type != nrpePacketResponse {
		return 3, fmt.Sprintf("NRPE UNKNOWN - unexpected packet type %d", respPkt.Type)
	}

	exitCode := int(respPkt.ResultCode)
	if exitCode < 0 || exitCode > 3 {
		exitCode = 3
	}
	return exitCode, respPkt.Buffer
}
