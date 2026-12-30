// SPDX-License-Identifier: AGPL-3.0-or-later

package nsca

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/textenc"
)

const (
	// DefaultListenAddr is the loopback-safe default Nagios/Shinken NSCA TCP port.
	// Non-loopback bindings must enable TLS (TLSConfig) to protect check traffic.
	DefaultListenAddr = "127.0.0.1:5667"

	// PacketVersion2 is the legacy NSCA v2 protocol version (service checks only).
	PacketVersion2 = 2

	// PacketVersion3 is the standard NSCA v3 protocol version.
	PacketVersion3 = 3

	// IVSize is the length of the server initialization vector sent on connect.
	IVSize = 128

	// InitPacketSize is the 132-byte server init packet (128-byte IV + uint32 timestamp).
	InitPacketSize = IVSize + 4

	// DataPacketSize is the 720-byte NSCA v2/v3 binary check packet.
	// Layout (matches aligned C struct data_packet on 32/64-bit platforms):
	//   [0:2]     int16   packet_version (2 or 3)
	//   [2:4]     2 bytes alignment padding
	//   [4:8]     uint32  crc32 (IEEE over full 720 bytes with [4:8] zeroed)
	//   [8:12]    uint32  timestamp (big-endian Unix seconds)
	//   [12:14]   int16   return_code (0..3)
	//   [14:78]   64B     host_name (NUL-terminated)
	//   [78:206]  128B    svc_description (NUL-terminated; empty for host check)
	//   [206:718] 512B    plugin_output (NUL-terminated)
	//   [718:720] 2 bytes trailing struct alignment padding
	DataPacketSize = 720
	// PackedDataPacketSize is the 716-byte packed NSCA v2/v3 binary check packet
	// (no alignment padding before crc32 or after plugin_output).
	PackedDataPacketSize = 716
	HostNameSize         = 64
	ServiceDescSize      = 128
	PluginOutputSize     = 512

	// Encryption modes supported by NSCA.
	EncryptNone = 0
	EncryptXOR  = 1

	// DefaultMaxPacketAge is the default replay-window tolerance for packet timestamps.
	DefaultMaxPacketAge = 30 * time.Second

	// DefaultConnTimeout is the default per-connection I/O deadline.
	DefaultConnTimeout = 15 * time.Second

	// DefaultMaxConnections bounds concurrent NSCA TCP client handlers.
	DefaultMaxConnections = 2048

	// DefaultMaxConnsPerIP bounds concurrent NSCA connections from a single client IP.
	DefaultMaxConnsPerIP = 64

	// DefaultMaxConnLifetime bounds total wall-clock lifetime of a single NSCA TCP connection.
	DefaultMaxConnLifetime = 5 * time.Minute

	// DefaultMaxPacketsPerConn bounds packets processed per single NSCA TCP connection.
	DefaultMaxPacketsPerConn = 1000

	// DefaultHandlerTimeout bounds per-packet OnCheck handler execution duration.
	DefaultHandlerTimeout = 10 * time.Second

	// DefaultReplayCacheSize caps entries tracked in the anti-replay cache.
	DefaultReplayCacheSize = 16384
)

var (
	ErrUnsupportedEncryption = errors.New("nsca: unsupported encryption mode")
	ErrInvalidMaxPacketAge   = errors.New("nsca: max packet age must not be negative")
	ErrInvalidVersion        = errors.New("nsca: invalid packet version")
	ErrInvalidCRC            = errors.New("nsca: invalid packet CRC32")
	ErrTimestampOutOfRange   = errors.New("nsca: packet timestamp outside allowed replay window")
	ErrReplayedPacket        = errors.New("nsca: duplicate/replayed packet rejected")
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
	Accepted          uint64 `json:"accepted"`
	Rejected          uint64 `json:"rejected"`
	Replayed          uint64 `json:"replayed"`
	BadCRC            uint64 `json:"bad_crc"`
	StaleTimestamp    uint64 `json:"stale_timestamp"`
	TLSErrors         uint64 `json:"tls_errors"`
	ActiveConnections int64  `json:"active_connections"`
	TotalConnections  uint64 `json:"total_connections"`
	TLSEnabled        bool   `json:"tls_enabled"`
}

// Options configures a new NSCA Server.
type Options struct {
	ListenAddr        string
	Password          string
	Encryption        int
	MaxPacketAge      time.Duration
	ConnTimeout       time.Duration
	MaxConnections    int
	MaxConnsPerIP     int
	MaxConnLifetime   time.Duration
	MaxPacketsPerConn int
	HandlerTimeout    time.Duration
	AllowedCIDRs      []netip.Prefix
	ReplayCacheSize   int
	TLSConfig         *tls.Config
	// LegacyStaticXORIV reuses the connection's base init IV for every XOR packet
	// instead of deriving per-packet IVs via SHA-256. Enable only when interoperating
	// with standard multi-packet Nagios send_nsca clients over XOR; prefer TLS with EncryptNone.
	LegacyStaticXORIV bool
	OnCheck           func(ctx context.Context, pkt Packet) error
	Clock             clock.Clock
	Logger            *slog.Logger
}

// NewServer constructs an NSCA v3 Server from Options.
func NewServer(opts Options) *Server {
	return &Server{
		ListenAddr:        opts.ListenAddr,
		Password:          opts.Password,
		Encryption:        opts.Encryption,
		MaxPacketAge:      opts.MaxPacketAge,
		ConnTimeout:       opts.ConnTimeout,
		MaxConnections:    opts.MaxConnections,
		MaxConnsPerIP:     opts.MaxConnsPerIP,
		MaxConnLifetime:   opts.MaxConnLifetime,
		MaxPacketsPerConn: opts.MaxPacketsPerConn,
		HandlerTimeout:    opts.HandlerTimeout,
		AllowedCIDRs:      append([]netip.Prefix(nil), opts.AllowedCIDRs...),
		ReplayCacheSize:   opts.ReplayCacheSize,
		TLSConfig:         opts.TLSConfig,
		LegacyStaticXORIV: opts.LegacyStaticXORIV,
		OnCheck:           opts.OnCheck,
		Clock:             opts.Clock,
		Logger:            opts.Logger,
	}
}

type replayKey struct {
	timestamp   uint32
	payloadHash [sha256.Size]byte
}

type replayEntry struct {
	key       replayKey
	expiresAt time.Time
}

// replayCache is a bounded FIFO ring+map deduplication window rejecting replayed
// (timestamp, payloadHash) packets in O(1) amortized time per operation.
type replayCache struct {
	mu      sync.Mutex
	maxSize int
	entries map[replayKey]time.Time
	ring    []replayEntry
	head    int
	count   int
}

func newReplayCache(maxSize int) *replayCache {
	if maxSize <= 0 {
		maxSize = DefaultReplayCacheSize
	}
	initCap := min(maxSize, 1024)
	return &replayCache{
		maxSize: maxSize,
		entries: make(map[replayKey]time.Time, initCap),
		ring:    make([]replayEntry, initCap),
	}
}

func (c *replayCache) popFront() replayEntry {
	e := c.ring[c.head]
	c.ring[c.head] = replayEntry{}
	c.head++
	if c.head == len(c.ring) {
		c.head = 0
	}
	c.count--
	return e
}

func (c *replayCache) pushBack(e replayEntry) {
	if c.count == len(c.ring) {
		newCap := min(max(len(c.ring)*2, 1), c.maxSize)
		grown := make([]replayEntry, newCap)
		n := copy(grown, c.ring[c.head:])
		copy(grown[n:], c.ring[:c.head])
		c.ring = grown
		c.head = 0
	}
	idx := c.head + c.count
	if idx >= len(c.ring) {
		idx -= len(c.ring)
	}
	c.ring[idx] = e
	c.count++
}

// checkAndRecord returns true if key was already seen and has not expired.
func (c *replayCache) checkAndRecord(key replayKey, now time.Time, window time.Duration) bool {
	replayed, _ := c.checkAndReserve(key, now, window)
	return replayed
}

// checkAndReserve returns (true, zero) if key was already seen and has not expired.
// Otherwise it records key and returns (false, recordedExp) so callers can roll back
// on transient handler failure without creating a TOCTOU race.
func (c *replayCache) checkAndReserve(key replayKey, now time.Time, window time.Duration) (bool, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Evict expired entries from the front of the FIFO ring in O(1) each.
	for c.count > 0 && !now.Before(c.ring[c.head].expiresAt) {
		e := c.popFront()
		if curExp, ok := c.entries[e.key]; ok && curExp.Equal(e.expiresAt) {
			delete(c.entries, e.key)
		}
	}

	if exp, exists := c.entries[key]; exists && now.Before(exp) {
		return true, time.Time{}
	}

	// Enforce hard memory cap by evicting oldest entries in O(1) each.
	for (len(c.entries) >= c.maxSize || c.count >= c.maxSize) && c.count > 0 {
		oldest := c.popFront()
		if curExp, ok := c.entries[oldest.key]; ok && curExp.Equal(oldest.expiresAt) {
			delete(c.entries, oldest.key)
		}
	}

	exp := now.Add(window)
	c.entries[key] = exp
	c.pushBack(replayEntry{key: key, expiresAt: exp})
	return false, exp
}

func (c *replayCache) rollback(key replayKey, exp time.Time) {
	c.mu.Lock()
	if curExp, ok := c.entries[key]; ok && curExp.Equal(exp) {
		delete(c.entries, key)
	}
	c.mu.Unlock()
}

// Server implements the Nagios/Shinken NSCA v3 binary TCP passive check daemon,
// supporting optional TLS transport wrapping, per-packet IV derivation on
// multi-packet connections, and bounded replay deduplication.
type Server struct {
	ListenAddr        string
	Password          string
	Encryption        int
	MaxPacketAge      time.Duration
	ConnTimeout       time.Duration
	MaxConnections    int
	MaxConnsPerIP     int
	MaxConnLifetime   time.Duration
	MaxPacketsPerConn int
	HandlerTimeout    time.Duration
	AllowedCIDRs      []netip.Prefix
	ReplayCacheSize   int
	TLSConfig         *tls.Config
	// LegacyStaticXORIV reuses the connection's base init IV for every XOR packet
	// for multi-packet compatibility with legacy Nagios send_nsca clients.
	LegacyStaticXORIV bool
	OnCheck           func(ctx context.Context, pkt Packet) error
	Clock             clock.Clock
	Logger            *slog.Logger

	replayOnce sync.Once
	replay     *replayCache

	accepted       atomic.Uint64
	rejected       atomic.Uint64
	replayed       atomic.Uint64
	badCRC         atomic.Uint64
	staleTimestamp atomic.Uint64
	tlsErrors      atomic.Uint64
	activeConns    atomic.Int64
	totalConns     atomic.Uint64
}

// Stats returns the current thread-safe NSCA server runtime counters.
func (s *Server) Stats() Stats {
	return Stats{
		Accepted:          s.accepted.Load(),
		Rejected:          s.rejected.Load(),
		Replayed:          s.replayed.Load(),
		BadCRC:            s.badCRC.Load(),
		StaleTimestamp:    s.staleTimestamp.Load(),
		TLSErrors:         s.tlsErrors.Load(),
		ActiveConnections: s.activeConns.Load(),
		TotalConnections:  s.totalConns.Load(),
		TLSEnabled:        s.TLSConfig != nil,
	}
}

func (s *Server) clockOrReal() clock.Clock {
	if s.Clock != nil {
		return s.Clock
	}
	return clock.RealClock{}
}

func (s *Server) replayGuard() *replayCache {
	s.replayOnce.Do(func() {
		s.replay = newReplayCache(s.ReplayCacheSize)
	})
	return s.replay
}

var discardLogger = slog.New(slog.NewTextHandler(io.Discard, nil))

func (s *Server) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return discardLogger
}

func (s *Server) connTimeout() time.Duration {
	if s.ConnTimeout > 0 {
		return s.ConnTimeout
	}
	return DefaultConnTimeout
}

func (s *Server) maxPacketAge() time.Duration {
	if s.MaxPacketAge <= 0 {
		return DefaultMaxPacketAge
	}
	return s.MaxPacketAge
}

func (s *Server) maxConnsPerIP() int {
	if s.MaxConnsPerIP <= 0 {
		return DefaultMaxConnsPerIP
	}
	return s.MaxConnsPerIP
}

func (s *Server) maxConnLifetime() time.Duration {
	if s.MaxConnLifetime <= 0 {
		return DefaultMaxConnLifetime
	}
	return s.MaxConnLifetime
}

func (s *Server) maxPacketsPerConn() int {
	if s.MaxPacketsPerConn <= 0 {
		return DefaultMaxPacketsPerConn
	}
	return s.MaxPacketsPerConn
}

func (s *Server) handlerTimeout() time.Duration {
	if s.HandlerTimeout <= 0 {
		return DefaultHandlerTimeout
	}
	return s.HandlerTimeout
}

func (s *Server) validateConfig() error {
	if err := validateEncryption(s.Encryption); err != nil {
		return err
	}
	if s.MaxPacketAge < 0 {
		return fmt.Errorf("%w: %v", ErrInvalidMaxPacketAge, s.MaxPacketAge)
	}
	return nil
}

func remoteAddrIP(addr net.Addr) (netip.Addr, bool) {
	if addr == nil {
		return netip.Addr{}, false
	}
	if ta, ok := addr.(*net.TCPAddr); ok {
		if ip, ok := netip.AddrFromSlice(ta.IP); ok {
			return ip.WithZone("").Unmap(), true
		}
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		host = addr.String()
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return ip.WithZone("").Unmap(), true
}

func (s *Server) isIPAllowed(addr net.Addr) bool {
	if len(s.AllowedCIDRs) == 0 {
		return true
	}
	ip, ok := remoteAddrIP(addr)
	if !ok {
		return false
	}
	for _, pfx := range s.AllowedCIDRs {
		if pfx.Contains(ip) {
			return true
		}
	}
	return false
}

// ListenAndServe opens a TCP listener on ListenAddr (default "127.0.0.1:5667") and serves
// NSCA v3 clients (optionally wrapped in TLS when TLSConfig is set) until ctx is canceled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	if err := s.validateConfig(); err != nil {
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
// connections and waits for all handlers to exit cleanly. When s.TLSConfig is set,
// accepted connections are wrapped with TLS >= 1.2.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	if err := s.validateConfig(); err != nil {
		return err
	}

	if s.TLSConfig != nil {
		tlsCfg := s.TLSConfig.Clone()
		if tlsCfg.MinVersion < tls.VersionTLS12 {
			tlsCfg.MinVersion = tls.VersionTLS12
		}
		ln = tls.NewListener(ln, tlsCfg)
	} else if s.Encryption == EncryptNone || s.Encryption == EncryptXOR {
		mode := "none"
		if s.Encryption == EncryptXOR {
			mode = "xor"
		}
		s.logger().Warn("nsca server running without TLS; traffic is not strongly encrypted", "encryption", mode, "legacy_static_xor_iv", s.LegacyStaticXORIV)
	}

	maxConns := s.MaxConnections
	if maxConns <= 0 {
		maxConns = DefaultMaxConnections
	}
	maxPerIP := s.maxConnsPerIP()
	sem := make(chan struct{}, maxConns)

	var (
		mu      sync.Mutex
		conns   = make(map[net.Conn]struct{})
		perIP   = make(map[string]int)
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

	var acceptDelay time.Duration
	for {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			if closing.Load() || ctx.Err() != nil || errors.Is(acceptErr, net.ErrClosed) {
				break
			}
			if acceptDelay == 0 {
				acceptDelay = 5 * time.Millisecond
			} else {
				acceptDelay = min(acceptDelay*2, time.Second)
			}
			s.logger().Warn("nsca transient accept error; retrying", "err", acceptErr, "backoff", acceptDelay)
			timer := time.NewTimer(acceptDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
			case <-timer.C:
			}
			if ctx.Err() != nil {
				break
			}
			continue
		}
		acceptDelay = 0

		if !s.isIPAllowed(conn.RemoteAddr()) {
			s.rejected.Add(1)
			s.logger().Warn("nsca connection rejected by CIDR allowlist", "remote", conn.RemoteAddr())
			_ = conn.Close()
			continue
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

		ipKey := ""
		if ip, ok := remoteAddrIP(conn.RemoteAddr()); ok {
			ipKey = ip.String()
		} else if conn.RemoteAddr() != nil {
			ipKey = conn.RemoteAddr().String()
		}

		mu.Lock()
		if closing.Load() {
			mu.Unlock()
			<-sem
			_ = conn.Close()
			break
		}
		if perIP[ipKey] >= maxPerIP {
			mu.Unlock()
			<-sem
			s.rejected.Add(1)
			s.logger().Warn("nsca connection rejected by per-IP limit", "remote", conn.RemoteAddr(), "limit", maxPerIP)
			_ = conn.Close()
			continue
		}
		perIP[ipKey]++
		conns[conn] = struct{}{}
		mu.Unlock()

		s.totalConns.Add(1)
		s.activeConns.Add(1)
		wg.Add(1)
		go func(c net.Conn, key string) {
			defer wg.Done()
			defer func() {
				s.activeConns.Add(-1)
				<-sem
				mu.Lock()
				delete(conns, c)
				perIP[key]--
				if perIP[key] <= 0 {
					delete(perIP, key)
				}
				mu.Unlock()
				_ = c.Close()
			}()
			s.handleConn(ctx, c)
		}(conn, ipKey)
	}

	close(serveDone)
	<-stopDone
	wg.Wait()
	return nil //nolint:nilerr // accept loop returns cleanly after context cancellation and listener shutdown
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	timeout := s.connTimeout()
	// net.Conn deadlines always compare against OS wall time, not an injected fake clock.
	lifetimeDeadline := time.Now().Add(s.maxConnLifetime())
	setBoundedDeadline := func() bool {
		now := time.Now()
		if !now.Before(lifetimeDeadline) {
			return false
		}
		dl := now.Add(timeout)
		if lifetimeDeadline.Before(dl) {
			dl = lifetimeDeadline
		}
		_ = conn.SetDeadline(dl)
		return true
	}
	if !setBoundedDeadline() {
		return
	}

	// Explicitly drive TLS handshake under timeout so non-TLS or invalid clients fail fast.
	if tlsConn, ok := conn.(*tls.Conn); ok {
		hsCtx, cancel := context.WithTimeout(ctx, timeout)
		err := tlsConn.HandshakeContext(hsCtx)
		cancel()
		if err != nil {
			s.tlsErrors.Add(1)
			s.rejected.Add(1)
			s.logger().Warn("nsca TLS handshake failed", "remote", conn.RemoteAddr(), "err", err)
			return
		}
	}

	var initPkt [InitPacketSize]byte
	if _, err := rand.Read(initPkt[:IVSize]); err != nil {
		s.logger().Error("nsca failed to generate IV", "err", err)
		return
	}
	now := s.clockOrReal().Now()
	serverTS := uint32(now.Unix())
	binary.BigEndian.PutUint32(initPkt[IVSize:InitPacketSize], serverTS)

	if _, err := conn.Write(initPkt[:]); err != nil {
		return
	}

	baseIV := initPkt[:IVSize]
	maxAge := s.maxPacketAge()
	// The timestamp check accepts |now - ts| <= maxAge (a full 2*maxAge span),
	// so replay entries must live for 2*maxAge to prevent replays at T+maxAge+1s.
	replayWindow := 2 * maxAge
	maxPackets := uint64(s.maxPacketsPerConn())
	handlerTimeout := s.handlerTimeout()

	for pktIdx := uint64(0); pktIdx < maxPackets; pktIdx++ {
		if !setBoundedDeadline() {
			return
		}
		var raw [DataPacketSize]byte
		nRead, readErr := io.ReadFull(conn, raw[:])
		isPacked := false
		if readErr != nil {
			if errors.Is(readErr, io.ErrUnexpectedEOF) && nRead == PackedDataPacketSize {
				isPacked = true
			} else {
				if !errors.Is(readErr, io.EOF) && !errors.Is(readErr, net.ErrClosed) {
					s.rejected.Add(1)
					s.logger().Warn("nsca packet read failed", "remote", conn.RemoteAddr(), "err", readErr)
				}
				return
			}
		}

		var (
			pkt    Packet
			err    error
			wireTS uint32
		)
		if isPacked {
			packed := raw[:PackedDataPacketSize]
			if s.Encryption != EncryptNone {
				ivToUse := baseIV
				if !s.LegacyStaticXORIV {
					d := derivePacketIV(baseIV, pktIdx)
					ivToUse = d[:]
				}
				if decErr := decryptPacketBytes(s.Encryption, packed, ivToUse, s.Password); decErr != nil {
					s.rejected.Add(1)
					s.logger().Warn("nsca packet decrypt failed", "remote", conn.RemoteAddr(), "err", decErr)
					return
				}
			}
			var pArr [PackedDataPacketSize]byte
			copy(pArr[:], packed)
			pkt, err = UnmarshalPackedDataPacket(pArr)
			wireTS = binary.BigEndian.Uint32(pArr[6:10])
		} else {
			if s.Encryption != EncryptNone {
				ivToUse := baseIV
				if !s.LegacyStaticXORIV {
					d := derivePacketIV(baseIV, pktIdx)
					ivToUse = d[:]
				}
				if decErr := decryptPacketBytes(s.Encryption, raw[:], ivToUse, s.Password); decErr != nil {
					s.rejected.Add(1)
					s.logger().Warn("nsca packet decrypt failed", "remote", conn.RemoteAddr(), "err", decErr)
					return
				}
			}
			pkt, err = UnmarshalDataPacket(raw)
			wireTS = binary.BigEndian.Uint32(raw[8:12])
		}
		if err != nil {
			if errors.Is(err, ErrInvalidCRC) {
				s.badCRC.Add(1)
			}
			s.rejected.Add(1)
			s.logger().Warn("nsca packet rejected", "remote", conn.RemoteAddr(), "err", err)
			return
		}

		pktNow := s.clockOrReal().Now()
		delta := pktNow.Sub(pkt.Timestamp)
		if delta < 0 {
			delta = -delta
		}
		if delta > maxAge {
			s.staleTimestamp.Add(1)
			s.rejected.Add(1)
			s.logger().Warn("nsca packet outside replay window",
				"remote", conn.RemoteAddr(),
				"delta", delta,
				"max_age", maxAge,
				"err", ErrTimestampOutOfRange,
			)
			return
		}

		// Hash canonical decoded fields so padding/post-NUL byte tampering cannot bypass replay protection.
		rKey := computeReplayKey(pkt, wireTS)
		replayed, recordedExp := s.replayGuard().checkAndReserve(rKey, pktNow, replayWindow)
		if replayed {
			s.replayed.Add(1)
			s.rejected.Add(1)
			s.logger().Warn("nsca duplicate/replayed packet rejected",
				"remote", conn.RemoteAddr(),
				"host", pkt.HostName,
				"service", pkt.ServiceDesc,
				"err", ErrReplayedPacket,
			)
			return
		}

		if s.OnCheck != nil {
			hCtx, hCancel := context.WithTimeout(ctx, handlerTimeout)
			err := s.OnCheck(hCtx, pkt)
			hCancel()
			if err != nil {
				s.replayGuard().rollback(rKey, recordedExp)
				s.rejected.Add(1)
				s.logger().Warn("nsca OnCheck handler failed", "host", pkt.HostName, "service", pkt.ServiceDesc, "err", err)
				if isPacked {
					return
				}
				continue
			}
		}
		s.accepted.Add(1)
		if isPacked {
			return
		}
	}
}

func computeReplayKey(pkt Packet, wireTS uint32) replayKey {
	totalLen := 6 + 4 + len(pkt.HostName) + 4 + len(pkt.ServiceDesc) + 4 + len(pkt.PluginOutput)
	var stackBuf [1024]byte
	var buf []byte
	if totalLen <= len(stackBuf) {
		buf = stackBuf[:0]
	} else {
		buf = make([]byte, 0, totalLen)
	}
	buf = binary.BigEndian.AppendUint32(buf, wireTS)
	buf = binary.BigEndian.AppendUint16(buf, uint16(int16(pkt.ReturnCode)))
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(pkt.HostName)))
	buf = append(buf, pkt.HostName...)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(pkt.ServiceDesc)))
	buf = append(buf, pkt.ServiceDesc...)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(pkt.PluginOutput)))
	buf = append(buf, pkt.PluginOutput...)
	return replayKey{
		timestamp:   wireTS,
		payloadHash: sha256.Sum256(buf),
	}
}

// Send connects to an NSCA v3 server at addr, reads its 132-byte init packet,
// encrypts the 720-byte v3 packet, and transmits it.
func Send(ctx context.Context, addr, password string, encryption int, pkt Packet) error {
	return SendBatchWithTLS(ctx, addr, password, encryption, nil, []Packet{pkt})
}

// SendWithTLS connects to a TLS-wrapped NSCA v3 server and transmits a single packet.
func SendWithTLS(ctx context.Context, addr, password string, encryption int, tlsCfg *tls.Config, pkt Packet) error {
	return SendBatchWithTLS(ctx, addr, password, encryption, tlsCfg, []Packet{pkt})
}

// SendBatch transmits multiple NSCA v3 packets over a single TCP connection using
// derived per-packet IVs so the XOR keystream is never reused.
func SendBatch(ctx context.Context, addr, password string, encryption int, pkts []Packet) error {
	return SendBatchWithTLS(ctx, addr, password, encryption, nil, pkts)
}

// SendBatchWithTLS transmits multiple NSCA v3 packets over TCP or TLS connections
// using derived per-packet IVs so the XOR keystream is never reused across packets.
// Batches larger than DefaultMaxPacketsPerConn are chunked across fresh connections.
func SendBatchWithTLS(ctx context.Context, addr, password string, encryption int, tlsCfg *tls.Config, pkts []Packet) error {
	return sendBatchWithOptions(ctx, addr, password, encryption, tlsCfg, pkts, false)
}

// SendBatchCompat transmits multiple NSCA v3 packets over a single TCP connection
// reusing the connection's base IV for every packet (matching legacy send_nsca behavior).
// Requires the server to run with LegacyStaticXORIV: true when encryption is EncryptXOR.
func SendBatchCompat(ctx context.Context, addr, password string, encryption int, pkts []Packet) error {
	return sendBatchWithOptions(ctx, addr, password, encryption, nil, pkts, true)
}

// SendBatchCompatWithTLS is like SendBatchCompat over an optional TLS connection.
func SendBatchCompatWithTLS(ctx context.Context, addr, password string, encryption int, tlsCfg *tls.Config, pkts []Packet) error {
	return sendBatchWithOptions(ctx, addr, password, encryption, tlsCfg, pkts, true)
}

func sendBatchWithOptions(ctx context.Context, addr, password string, encryption int, tlsCfg *tls.Config, pkts []Packet, legacyStaticIV bool) error {
	if err := validateEncryption(encryption); err != nil {
		return err
	}
	for _, pkt := range pkts {
		if pkt.HostName == "" {
			return ErrEmptyHostName
		}
		if pkt.ReturnCode < 0 || pkt.ReturnCode > 3 {
			return ErrInvalidReturnCode
		}
	}
	if len(pkts) == 0 {
		return nil
	}

	for start := 0; start < len(pkts); start += DefaultMaxPacketsPerConn {
		end := min(start+DefaultMaxPacketsPerConn, len(pkts))
		if err := sendChunkWithTLS(ctx, addr, password, encryption, tlsCfg, pkts[start:end], legacyStaticIV); err != nil {
			return err
		}
	}
	return nil
}

func sendChunkWithTLS(ctx context.Context, addr, password string, encryption int, tlsCfg *tls.Config, pkts []Packet, legacyStaticIV bool) error {
	var (
		conn net.Conn
		err  error
	)
	if tlsCfg != nil {
		cfg := tlsCfg.Clone()
		if cfg.MinVersion == 0 {
			cfg.MinVersion = tls.VersionTLS12
		}
		dialer := &tls.Dialer{NetDialer: &net.Dialer{}, Config: cfg}
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	} else {
		dialer := &net.Dialer{}
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("nsca: dial %s: %w", addr, err)
	}
	defer func() { _ = conn.Close() }()

	deadline := time.Now().Add(DefaultConnTimeout)
	if dl, ok := ctx.Deadline(); ok {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)

	var initPkt [InitPacketSize]byte
	if _, err := io.ReadFull(conn, initPkt[:]); err != nil {
		return fmt.Errorf("nsca: read init packet: %w", err)
	}
	baseIV := initPkt[:IVSize]
	serverTS := binary.BigEndian.Uint32(initPkt[IVSize:InitPacketSize])

	for idx, pkt := range pkts {
		wirePkt := pkt
		if wirePkt.Timestamp.IsZero() {
			wirePkt.Timestamp = time.Unix(int64(serverTS), 0).UTC()
		}
		raw, err := MarshalDataPacket(wirePkt)
		if err != nil {
			return err
		}
		if encryption != EncryptNone {
			ivToUse := baseIV
			if !legacyStaticIV {
				d := derivePacketIV(baseIV, uint64(idx))
				ivToUse = d[:]
			}
			if encErr := encryptPacketBytes(encryption, raw[:], ivToUse, password); encErr != nil {
				return encErr
			}
		}
		if _, err := conn.Write(raw[:]); err != nil {
			return fmt.Errorf("nsca: write data packet %d: %w", idx, err)
		}
	}
	return nil
}

// derivePacketIV returns a unique 128-byte IV for packet index pktIdx on a connection.
// Packet 0 uses baseIV verbatim for full wire compatibility with standard single-packet
// Nagios send_nsca clients; subsequent packets (pktIdx >= 1) derive an independent
// 128-byte IV via SHA-256(baseIV || pktIdx || blockIdx) so XOR keystream is never reused.
// Standard Nagios send_nsca clients sending multiple checks should send one packet per
// connection or connect over TLS with EncryptNone.
func derivePacketIV(baseIV []byte, pktIdx uint64) [IVSize]byte {
	var out [IVSize]byte
	if pktIdx == 0 {
		copy(out[:], baseIV)
		return out
	}
	var stackBuf [IVSize + 12]byte
	var in []byte
	if len(baseIV) <= IVSize {
		in = stackBuf[:len(baseIV)+12]
	} else {
		in = make([]byte, len(baseIV)+12)
	}
	copy(in, baseIV)
	counterOff := len(baseIV)
	binary.BigEndian.PutUint64(in[counterOff:counterOff+8], pktIdx)
	for blk := uint32(0); blk < IVSize/sha256.Size; blk++ {
		binary.BigEndian.PutUint32(in[counterOff+8:counterOff+12], blk)
		sum := sha256.Sum256(in)
		off := int(blk) * sha256.Size
		copy(out[off:off+sha256.Size], sum[:])
	}
	return out
}

// MarshalDataPacket serializes a Packet into the 720-byte NSCA v3 wire format
// with a valid IEEE CRC32 checksum.
func MarshalDataPacket(pkt Packet) ([DataPacketSize]byte, error) {
	return marshalDataPacketVersion(pkt, PacketVersion3)
}

// MarshalDataPacketV2 serializes a Packet into the 720-byte aligned NSCA v2 wire format
// with a valid IEEE CRC32 checksum.
func MarshalDataPacketV2(pkt Packet) ([DataPacketSize]byte, error) {
	return marshalDataPacketVersion(pkt, PacketVersion2)
}

func marshalDataPacketVersion(pkt Packet, version uint16) ([DataPacketSize]byte, error) {
	var raw [DataPacketSize]byte
	if pkt.HostName == "" {
		return raw, ErrEmptyHostName
	}
	if pkt.ReturnCode < 0 || pkt.ReturnCode > 3 {
		return raw, ErrInvalidReturnCode
	}

	binary.BigEndian.PutUint16(raw[0:2], version)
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

// MarshalPackedDataPacket serializes a Packet into the 716-byte packed NSCA wire format
// (version 2 or 3, without C struct alignment padding).
func MarshalPackedDataPacket(pkt Packet, version int) ([PackedDataPacketSize]byte, error) {
	var raw [PackedDataPacketSize]byte
	if version != PacketVersion2 && version != PacketVersion3 {
		return raw, fmt.Errorf("%w: got %d, want %d or %d", ErrInvalidVersion, version, PacketVersion2, PacketVersion3)
	}
	if pkt.HostName == "" {
		return raw, ErrEmptyHostName
	}
	if pkt.ReturnCode < 0 || pkt.ReturnCode > 3 {
		return raw, ErrInvalidReturnCode
	}

	binary.BigEndian.PutUint16(raw[0:2], uint16(version))
	// Bytes [2:6] stay zero while computing CRC32.
	ts := uint32(pkt.Timestamp.Unix())
	binary.BigEndian.PutUint32(raw[6:10], ts)
	binary.BigEndian.PutUint16(raw[10:12], uint16(int16(pkt.ReturnCode)))

	copyNullTerminated(raw[12:12+HostNameSize], pkt.HostName)
	copyNullTerminated(raw[76:76+ServiceDescSize], pkt.ServiceDesc)
	copyNullTerminated(raw[204:204+PluginOutputSize], pkt.PluginOutput)

	sum := crc32.ChecksumIEEE(raw[:])
	binary.BigEndian.PutUint32(raw[2:6], sum)
	return raw, nil
}

// UnmarshalPackedDataPacket validates version (2 or 3), CRC32, return code, and host name
// for a 716-byte packed NSCA packet.
func UnmarshalPackedDataPacket(raw [PackedDataPacketSize]byte) (Packet, error) {
	var pkt Packet

	gotCRC := binary.BigEndian.Uint32(raw[2:6])
	var checkCopy [PackedDataPacketSize]byte
	copy(checkCopy[:], raw[:])
	binary.BigEndian.PutUint32(checkCopy[2:6], 0)
	wantCRC := crc32.ChecksumIEEE(checkCopy[:])
	if gotCRC != wantCRC {
		return pkt, fmt.Errorf("%w: got 0x%08x, expected 0x%08x", ErrInvalidCRC, gotCRC, wantCRC)
	}

	version := int16(binary.BigEndian.Uint16(raw[0:2]))
	if version != PacketVersion2 && version != PacketVersion3 {
		return pkt, fmt.Errorf("%w: got %d, want %d or %d", ErrInvalidVersion, version, PacketVersion2, PacketVersion3)
	}

	ts := binary.BigEndian.Uint32(raw[6:10])
	retCode := int(int16(binary.BigEndian.Uint16(raw[10:12])))
	if retCode < 0 || retCode > 3 {
		return pkt, fmt.Errorf("%w: %d", ErrInvalidReturnCode, retCode)
	}

	host := readNullTerminated(raw[12 : 12+HostNameSize])
	if host == "" {
		return pkt, ErrEmptyHostName
	}

	pkt = Packet{
		HostName:     host,
		ServiceDesc:  readNullTerminated(raw[76 : 76+ServiceDescSize]),
		ReturnCode:   retCode,
		PluginOutput: readNullTerminated(raw[204 : 204+PluginOutputSize]),
		Timestamp:    time.Unix(int64(ts), 0).UTC(),
	}
	return pkt, nil
}

// UnmarshalDataPacket validates version (2 or 3), CRC32, return code, and host name,
// returning the decoded Packet from a 720-byte aligned NSCA packet.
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
	if version != PacketVersion2 && version != PacketVersion3 {
		return pkt, fmt.Errorf("%w: got %d, want %d or %d", ErrInvalidVersion, version, PacketVersion2, PacketVersion3)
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
	if mode == EncryptNone || mode == EncryptXOR || isAESMode(mode) {
		return nil
	}
	return fmt.Errorf("%w: %d", ErrUnsupportedEncryption, mode)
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
		cut := maxLen
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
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
