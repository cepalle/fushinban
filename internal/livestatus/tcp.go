// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultListenAddr     = "127.0.0.1:6557"
	defaultReadTimeout    = 15 * time.Second
	defaultWriteTimeout   = 15 * time.Second
	defaultMaxQuerySize   = 64 * 1024
	defaultMaxConnections = 512
	defaultMaxConnsPerIP  = 32
	defaultTCPRole        = "viewer"
)

// TCPServerOptions configures a TCPServer via NewTCPServer.
type TCPServerOptions struct {
	ListenAddr     string
	Store          QueryStore
	Logger         *slog.Logger
	ReadTimeout    time.Duration
	WriteTimeout   time.Duration
	MaxQuerySize   int
	MaxConnections int
	MaxConnsPerIP  int
	Role           string
	TLSConfig      *tls.Config
	AllowedCIDRs   []netip.Prefix
}

// TCPServer serves the native Nagios/MK-Livestatus TCP protocol over a TCP (or TLS) socket.
type TCPServer struct {
	ListenAddr     string
	Store          QueryStore
	Logger         *slog.Logger
	ReadTimeout    time.Duration
	WriteTimeout   time.Duration
	MaxQuerySize   int
	MaxConnections int
	MaxConnsPerIP  int
	Role           string
	TLSConfig      *tls.Config
	AllowedCIDRs   []netip.Prefix
}

// NewTCPServer constructs a TCPServer from TCPServerOptions.
func NewTCPServer(opts TCPServerOptions) *TCPServer {
	return &TCPServer{
		ListenAddr:     opts.ListenAddr,
		Store:          opts.Store,
		Logger:         opts.Logger,
		ReadTimeout:    opts.ReadTimeout,
		WriteTimeout:   opts.WriteTimeout,
		MaxQuerySize:   opts.MaxQuerySize,
		MaxConnections: opts.MaxConnections,
		MaxConnsPerIP:  opts.MaxConnsPerIP,
		Role:           opts.Role,
		TLSConfig:      opts.TLSConfig,
		AllowedCIDRs:   append([]netip.Prefix(nil), opts.AllowedCIDRs...),
	}
}

// ListenAndServe opens a TCP listener on ListenAddr (default "127.0.0.1:6557") and serves until ctx is cancelled.
func (s *TCPServer) ListenAndServe(ctx context.Context) error {
	addr := strings.TrimSpace(s.ListenAddr)
	if addr == "" {
		addr = defaultListenAddr
	}
	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return s.Serve(ctx, ln)
}

func parseRemoteIP(remote net.Addr) (netip.Addr, bool) {
	if remote == nil {
		return netip.Addr{}, false
	}
	raw := strings.TrimSpace(remote.String())
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	raw = strings.TrimPrefix(raw, "[")
	raw = strings.TrimSuffix(raw, "]")
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func (s *TCPServer) isPeerAllowed(remote net.Addr) bool {
	if len(s.AllowedCIDRs) == 0 {
		return true
	}
	addr, ok := parseRemoteIP(remote)
	if !ok {
		return false
	}
	for _, pfx := range s.AllowedCIDRs {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

// Serve accepts connections on ln until ctx is cancelled, then shuts down gracefully.
func (s *TCPServer) Serve(ctx context.Context, ln net.Listener) error {
	logger := s.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if s.TLSConfig != nil {
		tlsCfg := s.TLSConfig.Clone()
		if tlsCfg.MinVersion < tls.VersionTLS12 {
			tlsCfg.MinVersion = tls.VersionTLS12
		}
		ln = tls.NewListener(ln, tlsCfg)
	}

	maxConns := s.MaxConnections
	if maxConns <= 0 {
		maxConns = defaultMaxConnections
	}
	maxConnsPerIP := s.MaxConnsPerIP
	if maxConnsPerIP <= 0 {
		maxConnsPerIP = defaultMaxConnsPerIP
	}
	sem := make(chan struct{}, maxConns)

	var (
		mu       sync.Mutex
		conns    = make(map[net.Conn]struct{})
		ipCounts = make(map[string]int)
		wg       sync.WaitGroup
		closing  atomic.Bool
	)

	// Close listener and active connections immediately on context cancellation.
	shutdownDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			closing.Store(true)
			_ = ln.Close()
			mu.Lock()
			for c := range conns {
				_ = c.Close()
			}
			mu.Unlock()
		case <-shutdownDone:
		}
	}()
	defer close(shutdownDone)

	logger.Info("livestatus tcp server listening",
		"addr", ln.Addr().String(),
		"tls", s.TLSConfig != nil,
		"max_connections", maxConns,
		"max_conns_per_ip", maxConnsPerIP,
	)

	var acceptDelay time.Duration
	for {
		conn, err := ln.Accept()
		if err != nil {
			if closing.Load() || ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				wg.Wait()
				return nil
			}
			if acceptDelay == 0 {
				acceptDelay = 5 * time.Millisecond
			} else {
				acceptDelay = min(acceptDelay*2, time.Second)
			}
			logger.Warn("livestatus tcp accept error; retrying", "err", err, "backoff", acceptDelay)
			timer := time.NewTimer(acceptDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				wg.Wait()
				return nil
			case <-timer.C:
			}
			continue
		}
		acceptDelay = 0

		if !s.isPeerAllowed(conn.RemoteAddr()) {
			logger.Warn("livestatus rejected unauthorized peer", "remote", conn.RemoteAddr().String())
			_ = conn.Close()
			continue
		}

		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			_ = conn.Close()
			wg.Wait()
			return nil
		default:
			logger.Warn("livestatus connection limit reached; rejecting client",
				"remote", conn.RemoteAddr().String(), "max_connections", maxConns)
			// Immediately close without writing synchronously on the accept goroutine:
			// writing to an unhandshaked *tls.Conn would trigger a blocking TLS handshake
			// on the accept loop and deadlock the listener under stalled TCP clients.
			_ = conn.Close()
			continue
		}

		ipKey := ""
		if addr, ok := parseRemoteIP(conn.RemoteAddr()); ok {
			ipKey = addr.String()
		}
		mu.Lock()
		if closing.Load() {
			mu.Unlock()
			<-sem
			_ = conn.Close()
			wg.Wait()
			return nil
		}
		if ipKey != "" && ipCounts[ipKey] >= maxConnsPerIP {
			mu.Unlock()
			<-sem
			logger.Warn("livestatus per-IP connection limit reached; rejecting client",
				"remote", conn.RemoteAddr().String(), "max_conns_per_ip", maxConnsPerIP)
			_ = conn.Close()
			continue
		}
		if ipKey != "" {
			ipCounts[ipKey]++
		}
		conns[conn] = struct{}{}
		mu.Unlock()

		wg.Add(1)
		go func(c net.Conn, key string) {
			defer wg.Done()
			defer func() {
				<-sem
				mu.Lock()
				delete(conns, c)
				if key != "" {
					if ipCounts[key] <= 1 {
						delete(ipCounts, key)
					} else {
						ipCounts[key]--
					}
				}
				mu.Unlock()
				_ = c.Close()
			}()
			s.handleConn(ctx, c, logger)
		}(conn, ipKey)
	}
}

func (s *TCPServer) handleConn(ctx context.Context, conn net.Conn, logger *slog.Logger) {
	readTimeout := s.ReadTimeout
	if readTimeout <= 0 {
		readTimeout = defaultReadTimeout
	}
	writeTimeout := s.WriteTimeout
	if writeTimeout <= 0 {
		writeTimeout = defaultWriteTimeout
	}
	maxQuerySize := s.MaxQuerySize
	if maxQuerySize <= 0 {
		maxQuerySize = defaultMaxQuerySize
	}
	role := strings.TrimSpace(s.Role)
	if role == "" {
		role = defaultTCPRole
	}

	// Explicitly bound TLS handshake under readTimeout in the per-connection goroutine
	// so stalled/non-TLS clients release their slot promptly.
	if tlsConn, ok := conn.(*tls.Conn); ok {
		hsCtx, cancel := context.WithTimeout(ctx, readTimeout)
		err := tlsConn.HandshakeContext(hsCtx)
		cancel()
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				logger.Debug("livestatus TLS handshake failed", "remote", conn.RemoteAddr().String(), "err", err)
			}
			return
		}
	}

	// Do not wrap conn in a shared io.LimitedReader under bufio.Reader: read-ahead
	// across KeepAlive boundaries corrupts the byte budget. readQueryBlock enforces
	// maxQuerySize independently per request using bounded line-by-line reads.
	reader := bufio.NewReaderSize(conn, 8192)
	for {
		if ctx.Err() != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))

		rawQuery, hitEOF, err := readQueryBlock(reader, maxQuerySize)
		if err != nil {
			if errors.Is(err, errQueryTooLarge) {
				_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
				_, _ = conn.Write(FormatError(http.StatusBadRequest, err.Error(), true)) //nolint:errcheck // best-effort error response before closing oversized request
				return
			}
			// Idle timeout or client closed cleanly.
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && ctx.Err() == nil {
				logger.Debug("livestatus read closed", "remote", conn.RemoteAddr().String(), "err", err)
			}
			return
		}
		if rawQuery == "" {
			if hitEOF {
				return
			}
			continue
		}

		reqCtx, cancel := context.WithTimeout(ctx, readTimeout)
		res, execErr := ExecuteWithOptions(reqCtx, s.Store, rawQuery, ExecuteOptions{Role: role})
		cancel()

		var (
			resp      []byte
			keepAlive bool
		)
		if execErr != nil {
			code := StatusCode(execErr)
			fixed16, hintKeepAlive := inspectRawHints(rawQuery)
			resp = FormatError(code, execErr.Error(), fixed16)
			keepAlive = hintKeepAlive && fixed16 && !hitEOF
		} else {
			resp = FormatResponse(res, res.OutputFormat, res.Fixed16)
			keepAlive = res.KeepAlive && !hitEOF
		}

		_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
		if _, err := conn.Write(resp); err != nil {
			logger.Debug("livestatus write error", "remote", conn.RemoteAddr().String(), "err", err)
			return
		}
		if !keepAlive {
			return
		}
	}
}

var errQueryTooLarge = errors.New("livestatus query exceeds maximum allowed size")

// readQueryBlock reads lines until a blank line (\n or \r\n) or EOF while strictly
// capping total bytes read to maxSize so multi-GB lines without '\n' cannot cause OOM.
func readQueryBlock(r *bufio.Reader, maxSize int) (string, bool, error) {
	if maxSize <= 0 {
		maxSize = defaultMaxQuerySize
	}
	var sb strings.Builder
	totalBytes := 0
	for {
		var lineBuf []byte
		var readErr error
		for {
			frag, err := r.ReadSlice('\n')
			totalBytes += len(frag)
			if totalBytes > maxSize {
				return "", false, errQueryTooLarge
			}
			lineBuf = append(lineBuf, frag...)
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			readErr = err
			break
		}
		if len(lineBuf) > 0 {
			trimmed := strings.TrimRight(string(lineBuf), "\r\n")
			if trimmed == "" {
				if sb.Len() == 0 {
					// Ignore leading blank lines before a query unless EOF.
					if errors.Is(readErr, io.EOF) {
						return "", true, nil
					}
					continue
				}
				return sb.String(), errors.Is(readErr, io.EOF), nil
			}
			sb.WriteString(trimmed)
			sb.WriteByte('\n')
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				if sb.Len() > 0 {
					return sb.String(), true, nil
				}
				return "", true, io.EOF
			}
			return "", false, readErr
		}
	}
}

// inspectRawHints scans raw query lines when parsing failed so error responses
// still honor ResponseHeader and KeepAlive preferences (defaulting to fixed16 on error).
func inspectRawHints(raw string) (fixed16 bool, keepAlive bool) {
	fixed16 = true
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		sep := strings.IndexByte(line, ':')
		if sep < 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:sep]))
		val := strings.ToLower(strings.TrimSpace(line[sep+1:]))
		switch key {
		case "responseheader":
			switch val {
			case "off":
				fixed16 = false
			case "fixed16":
				fixed16 = true
			}
		case "keepalive":
			if val == "on" {
				keepAlive = true
			}
		}
	}
	return fixed16, keepAlive
}
