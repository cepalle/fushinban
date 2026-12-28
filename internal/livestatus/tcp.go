// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/store"
)

const (
	defaultListenAddr   = ":6557"
	defaultReadTimeout  = 15 * time.Second
	defaultWriteTimeout = 15 * time.Second
	defaultMaxQuerySize = 64 * 1024
)

// TCPServer serves the native Nagios/MK-Livestatus TCP protocol over a TCP socket.
type TCPServer struct {
	ListenAddr   string
	Store        store.Store
	Logger       *slog.Logger
	ReadTimeout  time.Duration
	WriteTimeout time.Duration
	MaxQuerySize int
}

// ListenAndServe opens a TCP listener on ListenAddr (default ":6557") and serves until ctx is cancelled.
func (s *TCPServer) ListenAndServe(ctx context.Context) error {
	addr := s.ListenAddr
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

// Serve accepts connections on ln until ctx is cancelled, then shuts down gracefully.
func (s *TCPServer) Serve(ctx context.Context, ln net.Listener) error {
	logger := s.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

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

	logger.Info("livestatus tcp server listening", "addr", ln.Addr().String())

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

		mu.Lock()
		conns[conn] = struct{}{}
		mu.Unlock()

		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			defer func() {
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
				_, _ = conn.Write(FormatError(http.StatusBadRequest, err.Error(), true))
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

// readQueryBlock reads lines until a blank line (\n or \r\n) or EOF.
func readQueryBlock(r *bufio.Reader, maxSize int) (string, bool, error) {
	var sb strings.Builder
	for {
		line, err := r.ReadString('\n')
		if len(line) > 0 {
			if sb.Len()+len(line) > maxSize {
				return "", false, errQueryTooLarge
			}
			trimmed := strings.TrimRight(line, "\r\n")
			if trimmed == "" {
				if sb.Len() == 0 {
					// Ignore leading blank lines before a query unless EOF.
					if errors.Is(err, io.EOF) {
						return "", true, nil
					}
					continue
				}
				return sb.String(), errors.Is(err, io.EOF), nil
			}
			sb.WriteString(trimmed)
			sb.WriteByte('\n')
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if sb.Len() > 0 {
					return sb.String(), true, nil
				}
				return "", true, io.EOF
			}
			return "", false, err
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
			if val == "off" {
				fixed16 = false
			} else if val == "fixed16" {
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
