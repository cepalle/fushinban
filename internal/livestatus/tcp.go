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
	"time"
)

const (
	defaultListenAddr     = "127.0.0.1:6557"
	defaultReadTimeout    = 15 * time.Second
	defaultWriteTimeout   = 15 * time.Second
	defaultMaxQuerySize   = 64 * 1024
	defaultMaxConnections = 512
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

func (s *TCPServer) isPeerAllowed(remote net.Addr) bool {
	if len(s.AllowedCIDRs) == 0 {
		return true
	}
	if remote == nil {
		return false
	}
	raw := strings.TrimSpace(remote.String())
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	raw = strings.TrimPrefix(raw, "[")
	raw = strings.TrimSuffix(raw, "]")
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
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
		ln = tls.NewListener(ln, s.TLSConfig)
	}

	maxConns := s.MaxConnections
	if maxConns <= 0 {
		maxConns = defaultMaxConnections
	}
	sem := make(chan struct{}, maxConns)

	var (
		mu    sync.Mutex
		conns = make(map[net.Conn]struct{})
		wg    sync.WaitGroup
	)

	// Close listener and interrupt idle connections immediately on context cancellation.
	shutdownDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = ln.Close()
			mu.Lock()
			for c := range conns {
				_ = c.SetReadDeadline(time.Now())
			}
			mu.Unlock()
		case <-shutdownDone:
		}
	}()
	defer close(shutdownDone)

	logger.Info("livestatus tcp server listening", "addr", ln.Addr().String(), "tls", s.TLSConfig != nil, "max_connections", maxConns)

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				wg.Wait()
				return nil
			}
			logger.Warn("livestatus tcp accept error", "err", err)
			continue
		}

		if !s.isPeerAllowed(conn.RemoteAddr()) {
			logger.Warn("livestatus rejected unauthorized peer", "remote", conn.RemoteAddr().String())
			_ = conn.Close()
			continue
		}

		select {
		case sem <- struct{}{}:
		default:
			logger.Warn("livestatus connection limit reached; rejecting client",
				"remote", conn.RemoteAddr().String(), "max_connections", maxConns)
			_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
			_, _ = conn.Write(FormatError(http.StatusServiceUnavailable, "livestatus connection limit reached", true)) //nolint:errcheck // best-effort error response before closing rejected connection
			_ = conn.Close()
			continue
		}

		mu.Lock()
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
			s.handleConn(ctx, c, logger)
		}(conn)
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

	lr := &io.LimitedReader{R: conn, N: int64(maxQuerySize) + 1}
	reader := bufio.NewReaderSize(lr, 8192)
	for {
		if ctx.Err() != nil {
			return
		}
		lr.N = int64(maxQuerySize) + 1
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
		res, execErr := Execute(reqCtx, s.Store, rawQuery)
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
