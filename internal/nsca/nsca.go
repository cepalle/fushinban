// SPDX-License-Identifier: AGPL-3.0-or-later

package nsca

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/textenc"
)

const (
	// DefaultListenAddr is the standard Nagios/Shinken NSCA TCP port.
	DefaultListenAddr = ":5667"

	// PacketVersion3 is the standard NSCA v3 protocol version.
	PacketVersion3 = 3

	// IVSize is the length of the server initialization vector sent on connect.
	IVSize = 128

	// InitPacketSize is the 132-byte server init packet (128-byte IV + uint32 timestamp).
	InitPacketSize = IVSize + 4

	// DataPacketSize is the 720-byte NSCA v3 binary check packet.
	// Layout (matches C struct data_packet on 32/64-bit platforms):
	//   [0:2]     int16   packet_version (=3)
	//   [2:4]     2 bytes alignment padding
	//   [4:8]     uint32  crc32 (IEEE over full 720 bytes with [4:8] zeroed)
	//   [8:12]    uint32  timestamp (big-endian Unix seconds)
	//   [12:14]   int16   return_code (0..3)
	//   [14:78]   64B     host_name (NUL-terminated)
	//   [78:206]  128B    svc_description (NUL-terminated; empty for host check)
	//   [206:718] 512B    plugin_output (NUL-terminated)
	//   [718:720] 2 bytes trailing struct alignment padding
	DataPacketSize   = 720
	HostNameSize     = 64
	ServiceDescSize  = 128
	PluginOutputSize = 512

	// Encryption modes supported by NSCA.
	EncryptNone = 0
	EncryptXOR  = 1

	// DefaultMaxPacketAge is the default replay-window tolerance for packet timestamps.
	DefaultMaxPacketAge = 30 * time.Second

	// DefaultConnTimeout is the default per-connection I/O deadline.
	DefaultConnTimeout = 15 * time.Second
)

var (
	ErrUnsupportedEncryption = errors.New("nsca: unsupported encryption mode")
	ErrInvalidVersion        = errors.New("nsca: invalid packet version")
	ErrInvalidCRC            = errors.New("nsca: invalid packet CRC32")
	ErrTimestampOutOfRange   = errors.New("nsca: packet timestamp outside allowed replay window")
	ErrEmptyHostName         = errors.New("nsca: host name is required")
	ErrInvalidReturnCode     = errors.New("nsca: return code must be in 0..3")
)

// Packet represents a single decoded NSCA v3 passive host or service check.
type Packet struct {
	HostName     string
	ServiceDesc  string
	ReturnCode   int
	PluginOutput string
	Timestamp    time.Time
}

// Stats exposes thread-safe runtime counters for an NSCA Server.
type Stats struct {
	Accepted uint64
	Rejected uint64
}

// DefaultMaxConnections bounds concurrent NSCA TCP client handlers.
const DefaultMaxConnections = 2048

// Server implements the Nagios/Shinken NSCA v3 binary TCP passive check daemon.
type Server struct {
	ListenAddr     string
	Password       string
	Encryption     int
	MaxPacketAge   time.Duration
	ConnTimeout    time.Duration
	MaxConnections int
	OnCheck        func(ctx context.Context, pkt Packet) error
	Logger         *slog.Logger

	accepted atomic.Uint64
	rejected atomic.Uint64
}

// Stats returns the current accepted and rejected packet counts.
func (s *Server) Stats() Stats {
	return Stats{
		Accepted: s.accepted.Load(),
		Rejected: s.rejected.Load(),
	}
}

func (s *Server) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func (s *Server) connTimeout() time.Duration {
	if s.ConnTimeout > 0 {
		return s.ConnTimeout
	}
	return DefaultConnTimeout
}

func (s *Server) maxPacketAge() time.Duration {
	if s.MaxPacketAge == 0 {
		return DefaultMaxPacketAge
	}
	return s.MaxPacketAge
}

// ListenAndServe opens a TCP listener on ListenAddr (default ":5667") and serves
// NSCA v3 clients until ctx is canceled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	if err := validateEncryption(s.Encryption); err != nil {
		return err
	}
	addr := s.ListenAddr
	if addr == "" {
		addr = DefaultListenAddr
	}
	lc := &net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("nsca: listen %s: %w", addr, err)
	}
	return s.Serve(ctx, ln)
}

// Serve accepts NSCA v3 connections on ln until ctx is canceled, then closes active
// connections and waits for all handlers to exit cleanly.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	if err := validateEncryption(s.Encryption); err != nil {
		return err
	}

	maxConns := s.MaxConnections
	if maxConns <= 0 {
		maxConns = DefaultMaxConnections
	}
	sem := make(chan struct{}, maxConns)

	var (
		mu      sync.Mutex
		conns   = make(map[net.Conn]struct{})
		wg      sync.WaitGroup
		closing atomic.Bool
	)

	stopDone := make(chan struct{})
	serveDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		select {
		case <-ctx.Done():
			closing.Store(true)
			_ = ln.Close()
			mu.Lock()
			for c := range conns {
				_ = c.Close()
			}
			mu.Unlock()
		case <-serveDone:
		}
	}()

	var serveErr error
	for {
		conn, err := ln.Accept()
		if err != nil {
			if closing.Load() || ctx.Err() != nil {
				break
			}
			serveErr = err
			break
		}

		// Bound active goroutines/FDs so cron-aligned passive storms never OOM the receiver.
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			_ = conn.Close()
			continue
		default:
			s.rejected.Add(1)
			_ = conn.Close()
			continue
		}

		mu.Lock()
		if closing.Load() {
			mu.Unlock()
			<-sem
			_ = conn.Close()
			break
		}
		conns[conn] = struct{}{}
		mu.Unlock()

		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			defer func() {
				<-sem
				mu.Lock()
				delete(conns, c)
				mu.Unlock()
				_ = c.Close()
			}()
			s.handleConn(ctx, c)
		}(conn)
	}

	close(serveDone)
	<-stopDone
	wg.Wait()
	return serveErr
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	timeout := s.connTimeout()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	var initPkt [InitPacketSize]byte
	if _, err := rand.Read(initPkt[:IVSize]); err != nil {
		s.logger().Error("nsca failed to generate IV", "err", err)
		return
	}
	serverTS := uint32(time.Now().Unix())
	binary.BigEndian.PutUint32(initPkt[IVSize:InitPacketSize], serverTS)

	if _, err := conn.Write(initPkt[:]); err != nil {
		return
	}

	iv := initPkt[:IVSize]
	maxAge := s.maxPacketAge()

	for {
		_ = conn.SetDeadline(time.Now().Add(timeout))
		var raw [DataPacketSize]byte
		if _, err := io.ReadFull(conn, raw[:]); err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				s.rejected.Add(1)
				s.logger().Warn("nsca packet read failed", "remote", conn.RemoteAddr(), "err", err)
			}
			return
		}

		if s.Encryption == EncryptXOR {
			xorCrypt(raw[:], iv, s.Password)
		}

		pkt, err := UnmarshalDataPacket(raw)
		if err != nil {
			s.rejected.Add(1)
			s.logger().Warn("nsca packet rejected", "remote", conn.RemoteAddr(), "err", err)
			return
		}

		if maxAge > 0 {
			delta := time.Since(pkt.Timestamp)
			if delta < 0 {
				delta = -delta
			}
			if delta > maxAge {
				s.rejected.Add(1)
				s.logger().Warn("nsca packet outside replay window",
					"remote", conn.RemoteAddr(),
					"delta", delta,
					"max_age", maxAge,
					"err", ErrTimestampOutOfRange,
				)
				return
			}
		}

		if s.OnCheck != nil {
			if err := s.OnCheck(ctx, pkt); err != nil {
				s.rejected.Add(1)
				s.logger().Warn("nsca OnCheck handler failed", "host", pkt.HostName, "service", pkt.ServiceDesc, "err", err)
				continue
			}
		}
		s.accepted.Add(1)
	}
}

// Send connects to an NSCA v3 server at addr, reads its 132-byte init packet,
// encrypts the 720-byte v3 packet, and transmits it.
func Send(ctx context.Context, addr, password string, encryption int, pkt Packet) error {
	if err := validateEncryption(encryption); err != nil {
		return err
	}
	if pkt.HostName == "" {
		return ErrEmptyHostName
	}
	if pkt.ReturnCode < 0 || pkt.ReturnCode > 3 {
		return ErrInvalidReturnCode
	}

	dialer := &net.Dialer{}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("nsca: dial %s: %w", addr, err)
	}
	defer conn.Close()

	deadline := time.Now().Add(DefaultConnTimeout)
	if dl, ok := ctx.Deadline(); ok {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)

	var initPkt [InitPacketSize]byte
	if _, err := io.ReadFull(conn, initPkt[:]); err != nil {
		return fmt.Errorf("nsca: read init packet: %w", err)
	}
	iv := initPkt[:IVSize]
	serverTS := binary.BigEndian.Uint32(initPkt[IVSize:InitPacketSize])

	wirePkt := pkt
	if wirePkt.Timestamp.IsZero() {
		wirePkt.Timestamp = time.Unix(int64(serverTS), 0).UTC()
	}

	raw, err := MarshalDataPacket(wirePkt)
	if err != nil {
		return err
	}
	if encryption == EncryptXOR {
		xorCrypt(raw[:], iv, password)
	}
	if _, err := conn.Write(raw[:]); err != nil {
		return fmt.Errorf("nsca: write data packet: %w", err)
	}
	return nil
}

// MarshalDataPacket serializes a Packet into the 720-byte NSCA v3 wire format
// with a valid IEEE CRC32 checksum.
func MarshalDataPacket(pkt Packet) ([DataPacketSize]byte, error) {
	var raw [DataPacketSize]byte
	if pkt.HostName == "" {
		return raw, ErrEmptyHostName
	}
	if pkt.ReturnCode < 0 || pkt.ReturnCode > 3 {
		return raw, ErrInvalidReturnCode
	}

	binary.BigEndian.PutUint16(raw[0:2], uint16(PacketVersion3))
	// Bytes [2:4] are alignment padding (zero).
	// Bytes [4:8] stay zero while computing CRC32.
	ts := uint32(pkt.Timestamp.Unix())
	binary.BigEndian.PutUint32(raw[8:12], ts)
	binary.BigEndian.PutUint16(raw[12:14], uint16(int16(pkt.ReturnCode)))

	copyNullTerminated(raw[14:14+HostNameSize], pkt.HostName)
	copyNullTerminated(raw[78:78+ServiceDescSize], pkt.ServiceDesc)
	copyNullTerminated(raw[206:206+PluginOutputSize], pkt.PluginOutput)
	// Bytes [718:720] are trailing struct padding (zero).

	sum := crc32.ChecksumIEEE(raw[:])
	binary.BigEndian.PutUint32(raw[4:8], sum)
	return raw, nil
}

// UnmarshalDataPacket validates version, CRC32, return code, and host name,
// returning the decoded Packet.
func UnmarshalDataPacket(raw [DataPacketSize]byte) (Packet, error) {
	var pkt Packet

	gotCRC := binary.BigEndian.Uint32(raw[4:8])
	var checkCopy [DataPacketSize]byte
	copy(checkCopy[:], raw[:])
	binary.BigEndian.PutUint32(checkCopy[4:8], 0)
	wantCRC := crc32.ChecksumIEEE(checkCopy[:])
	if gotCRC != wantCRC {
		return pkt, fmt.Errorf("%w: got 0x%08x, expected 0x%08x", ErrInvalidCRC, gotCRC, wantCRC)
	}

	version := int16(binary.BigEndian.Uint16(raw[0:2]))
	if version != PacketVersion3 {
		return pkt, fmt.Errorf("%w: got %d, want %d", ErrInvalidVersion, version, PacketVersion3)
	}

	ts := binary.BigEndian.Uint32(raw[8:12])
	retCode := int(int16(binary.BigEndian.Uint16(raw[12:14])))
	if retCode < 0 || retCode > 3 {
		return pkt, fmt.Errorf("%w: %d", ErrInvalidReturnCode, retCode)
	}

	host := readNullTerminated(raw[14 : 14+HostNameSize])
	if host == "" {
		return pkt, ErrEmptyHostName
	}

	pkt = Packet{
		HostName:     host,
		ServiceDesc:  readNullTerminated(raw[78 : 78+ServiceDescSize]),
		ReturnCode:   retCode,
		PluginOutput: readNullTerminated(raw[206 : 206+PluginOutputSize]),
		Timestamp:    time.Unix(int64(ts), 0).UTC(),
	}
	return pkt, nil
}

func validateEncryption(mode int) error {
	if mode != EncryptNone && mode != EncryptXOR {
		return fmt.Errorf("%w: %d", ErrUnsupportedEncryption, mode)
	}
	return nil
}

// xorCrypt applies the standard Nagios NSCA ENCRYPT_XOR cipher:
// first rotating XOR over the 128-byte IV, then rotating XOR over password.
func xorCrypt(buf, iv []byte, password string) {
	if len(iv) > 0 {
		for i := range buf {
			buf[i] ^= iv[i%len(iv)]
		}
	}
	if len(password) > 0 {
		pwLen := len(password)
		for i := range buf {
			buf[i] ^= password[i%pwLen]
		}
	}
}

func copyNullTerminated(dst []byte, s string) {
	if len(dst) == 0 {
		return
	}
	maxLen := len(dst) - 1
	if len(s) > maxLen {
		s = s[:maxLen]
	}
	copy(dst, s)
	dst[len(s)] = 0
}

func readNullTerminated(src []byte) string {
	if nul := bytes.IndexByte(src, 0); nul >= 0 {
		src = src[:nul]
	}
	return textenc.DecodeBytes(src)
}
