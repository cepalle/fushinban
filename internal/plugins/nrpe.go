// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"syscall"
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
	nrpePacketVersion3  = 3
	nrpePacketQuery     = 1
	nrpePacketResponse  = 2
	nrpeBufferSize      = 1024
	nrpePacketSizeV2    = 1036 // 2(ver) + 2(type) + 4(crc32) + 2(result) + 1024(buf) + 2(pad)
	nrpeHeaderSizeV3    = 16   // 2(ver) + 2(type) + 4(crc32) + 2(result) + 2(align) + 4(buf_len)
	nrpeMaxV3BufferSize = 65536
	nrpeDefaultPort     = 5666
	nrpeDefaultCommand  = "_NRPE_CHECK"
	nrpeDefaultDeadline = 10 * time.Second
)

var (
	errNRPEVersionMismatch = errors.New("NRPE response version mismatch")
	errNRPEProtocol        = errors.New("NRPE protocol error")
)

func isNRPEFallbackError(err error) bool {
	if errors.Is(err, errNRPEVersionMismatch) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "forcibly closed") || strings.Contains(msg, "connection reset")
}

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
		return pkt, fmt.Errorf("%w: invalid NRPE CRC32 (got 0x%08x, expected 0x%08x)", errNRPEProtocol, gotCRC, wantCRC)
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

// encodeNRPEv3Packet encodes a variable-length NRPE v3/v4 packet:
//
//	[0:2]   int16   packet_version (=3)
//	[2:4]   int16   packet_type (1=query, 2=response)
//	[4:8]   uint32  crc32 IEEE over full packet with [4:8] zeroed
//	[8:10]  int16   result_code
//	[10:12] int16   alignment (0)
//	[12:16] int32   buffer_length
//	[16:]   bytes   buffer (NUL-terminated payload)
func encodeNRPEv3Packet(pkt nrpePacketV2) ([]byte, error) {
	bufLen := len(pkt.Buffer) + 1 // include NUL terminator
	if bufLen > nrpeMaxV3BufferSize {
		return nil, fmt.Errorf("NRPE v3 payload exceeds %d bytes", nrpeMaxV3BufferSize-1)
	}
	raw := make([]byte, nrpeHeaderSizeV3+bufLen)
	binary.BigEndian.PutUint16(raw[0:2], uint16(nrpePacketVersion3))
	binary.BigEndian.PutUint16(raw[2:4], uint16(pkt.Type))
	// Bytes 4..8 zeroed during CRC32 calculation.
	binary.BigEndian.PutUint16(raw[8:10], uint16(pkt.ResultCode))
	// Bytes 10..12 alignment zero.
	binary.BigEndian.PutUint32(raw[12:16], uint32(bufLen))
	copy(raw[nrpeHeaderSizeV3:], pkt.Buffer)
	raw[nrpeHeaderSizeV3+len(pkt.Buffer)] = 0

	sum := crc32.ChecksumIEEE(raw)
	binary.BigEndian.PutUint32(raw[4:8], sum)
	return raw, nil
}

func readNRPEv3Packet(conn net.Conn) (nrpePacketV2, error) {
	var hdr [nrpeHeaderSizeV3]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return nrpePacketV2{}, err
	}
	version := int16(binary.BigEndian.Uint16(hdr[0:2]))
	if version != nrpePacketVersion3 {
		return nrpePacketV2{Version: version}, fmt.Errorf("%w: got %d, want %d", errNRPEVersionMismatch, version, nrpePacketVersion3)
	}
	pktType := int16(binary.BigEndian.Uint16(hdr[2:4]))
	gotCRC := binary.BigEndian.Uint32(hdr[4:8])
	resultCode := int16(binary.BigEndian.Uint16(hdr[8:10]))
	bufLen := binary.BigEndian.Uint32(hdr[12:16])
	if bufLen == 0 || bufLen > nrpeMaxV3BufferSize {
		return nrpePacketV2{}, fmt.Errorf("invalid NRPE v3 buffer_length %d", bufLen)
	}

	payload := make([]byte, bufLen)
	if _, err := io.ReadFull(conn, payload); err != nil {
		return nrpePacketV2{}, err
	}

	full := make([]byte, nrpeHeaderSizeV3+len(payload))
	copy(full[:nrpeHeaderSizeV3], hdr[:])
	full[4], full[5], full[6], full[7] = 0, 0, 0, 0
	copy(full[nrpeHeaderSizeV3:], payload)
	wantCRC := crc32.ChecksumIEEE(full)
	if gotCRC != wantCRC {
		return nrpePacketV2{}, fmt.Errorf("%w: invalid NRPE v3 CRC32 (got 0x%08x, expected 0x%08x)", errNRPEProtocol, gotCRC, wantCRC)
	}

	if nul := bytes.IndexByte(payload, 0); nul >= 0 {
		payload = payload[:nul]
	}
	return nrpePacketV2{
		Version:    version,
		Type:       pktType,
		ResultCode: resultCode,
		Buffer:     strings.TrimRight(textenc.DecodeBytes(payload), "\r\n"),
	}, nil
}

func dialNRPEConn(ctx context.Context, env PluginEnv, targetHost, addr string, noTLS, insecure bool) (net.Conn, error) {
	rawConn, err := env.dialerOrDefault().DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if noTLS {
		return rawConn, nil
	}
	tlsConn := tls.Client(rawConn, &tls.Config{
		ServerName:         targetHost,
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: insecure, // #nosec G402 -- explicit -k opt-in for self-signed NRPE agents
		ClientSessionCache: env.TLSSessionCache,
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = rawConn.Close()
		return nil, err
	}
	return tlsConn, nil
}

func runNRPEv3(ctx context.Context, env PluginEnv, targetHost, addr, payload string, noTLS, insecure bool) (nrpePacketV2, error) {
	queryBytes, err := encodeNRPEv3Packet(nrpePacketV2{
		Version: nrpePacketVersion3,
		Type:    nrpePacketQuery,
		Buffer:  payload,
	})
	if err != nil {
		return nrpePacketV2{}, err
	}
	conn, err := dialNRPEConn(ctx, env, targetHost, addr, noTLS, insecure)
	if err != nil {
		return nrpePacketV2{}, err
	}
	defer func() { _ = conn.Close() }()

	deadline := time.Now().Add(nrpeDefaultDeadline)
	if dl, ok := ctx.Deadline(); ok {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)

	if _, err := conn.Write(queryBytes); err != nil {
		return nrpePacketV2{}, err
	}
	return readNRPEv3Packet(conn)
}

func runNRPEv2(ctx context.Context, env PluginEnv, targetHost, addr, payload string, noTLS, insecure bool) (nrpePacketV2, error) {
	queryBytes, err := encodeNRPEv2Packet(nrpePacketV2{
		Version: nrpePacketVersion2,
		Type:    nrpePacketQuery,
		Buffer:  payload,
	})
	if err != nil {
		return nrpePacketV2{}, err
	}
	conn, err := dialNRPEConn(ctx, env, targetHost, addr, noTLS, insecure)
	if err != nil {
		return nrpePacketV2{}, err
	}
	defer func() { _ = conn.Close() }()

	deadline := time.Now().Add(nrpeDefaultDeadline)
	if dl, ok := ctx.Deadline(); ok {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)

	if _, err := conn.Write(queryBytes[:]); err != nil {
		return nrpePacketV2{}, err
	}
	respBuf := nrpeBufPool.Get().(*[nrpePacketSizeV2]byte)
	defer nrpeBufPool.Put(respBuf)
	if _, err := io.ReadFull(conn, respBuf[:]); err != nil {
		return nrpePacketV2{}, err
	}
	return decodeNRPEv2Packet(*respBuf)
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
	forceV2 := fs.Bool("2", false, "force NRPE protocol v2")
	useV3 := fs.Bool("3", false, "use NRPE protocol v3 (with automatic fallback to v2)")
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
	if *forceV2 && *useV3 {
		return 3, "NRPE UNKNOWN - cannot specify both -2 and -3"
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

	hsCtx := ctx
	var hsCancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		hsCtx, hsCancel = context.WithTimeout(ctx, nrpeDefaultDeadline)
	}
	if hsCancel != nil {
		defer hsCancel()
	}

	addr := net.JoinHostPort(targetHost, strconv.Itoa(*port))
	var (
		respPkt nrpePacketV2
		err     error
	)
	if *useV3 {
		respPkt, err = runNRPEv3(hsCtx, env, targetHost, addr, payload, *noTLS, *insecure)
		if err != nil && isNRPEFallbackError(err) {
			// Automatic fallback to NRPE v2 when peer rejects v3 header.
			respPkt, err = runNRPEv2(hsCtx, env, targetHost, addr, payload, *noTLS, *insecure)
		}
	} else {
		respPkt, err = runNRPEv2(hsCtx, env, targetHost, addr, payload, *noTLS, *insecure)
	}
	if err != nil {
		if errors.Is(err, errNRPEProtocol) {
			return 3, fmt.Sprintf("NRPE UNKNOWN - %s failed: %v", addr, err)
		}
		return 2, fmt.Sprintf("NRPE CRITICAL - %s failed: %v", addr, err)
	}
	if respPkt.Version != nrpePacketVersion2 && respPkt.Version != nrpePacketVersion3 {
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
