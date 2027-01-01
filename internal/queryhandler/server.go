// SPDX-License-Identifier: AGPL-3.0-or-later

// Package queryhandler speaks the Query Handler protocol of Nagios 4 on a Unix socket. A query
// names a handler, then says what is wanted from it, and ends with a null byte: "@core loadctl".
// It begins with "#" when it is the only one of the connection.
package queryhandler

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/fushinban/internal/unixsocket"
)

const (
	maxQueryBytes     = 64 << 10
	maxConns          = 256
	maxStreamingConns = 64
	// queryTimeout is how long a non-streaming client may sit idle between queries, or take to read an answer.
	queryTimeout = 10 * time.Second
)

// Answers of a handler, as in Nagios: from 100 the client is told, from 300 the connection ends.
const (
	Answered   = 0
	OK         = http.StatusOK
	BadRequest = http.StatusBadRequest
	// TakenOver tells that Serve used the connection as long as it wanted: it ends.
	TakenOver = -1
)

// Handler answers the queries made to a name.
type Handler struct {
	Name        string
	Description string
	// Serve answers query, "help" included.
	Serve func(ctx context.Context, c *Conn, query string) int
}

// Conn is the connection of a client. Several goroutines may write to it.
type Conn struct {
	net.Conn
	in *bufio.Reader

	mu sync.Mutex
}

// Reply sends an answer, which a null byte ends.
func (c *Conn) Reply(text string) int {
	_ = c.Send(append([]byte(text), 0)) //nolint:errcheck // a client that left learns nothing
	return Answered
}

// Send writes data whole, or fails.
func (c *Conn) Send(data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.SetWriteDeadline(time.Now().Add(queryTimeout)); err != nil {
		return err
	}
	_, err := c.Write(data)
	return err
}

// Read gives first what came with the last query.
func (c *Conn) Read(p []byte) (int, error) { return c.in.Read(p) }

// Server answers with the handlers it was given, plus "echo" and "help".
type Server struct {
	handlers    map[string]Handler
	streamSlots chan struct{}
	idleTimeout time.Duration
}

// New returns a Server.
func New(handlers ...Handler) *Server {
	s := &Server{
		handlers:    make(map[string]Handler, len(handlers)+2),
		streamSlots: make(chan struct{}, maxStreamingConns),
		idleTimeout: queryTimeout,
	}
	for _, h := range append(handlers,
		Handler{Name: "echo", Description: "The Echo Service - What You Put Is What You Get", Serve: echo},
		Handler{Name: "help", Description: "Help for the query handler", Serve: s.help},
	) {
		s.handlers[h.Name] = h
	}
	return s
}

func (s *Server) readIdleTimeout() time.Duration {
	if s != nil && s.idleTimeout > 0 {
		return s.idleTimeout
	}
	return queryTimeout
}

func echo(_ context.Context, c *Conn, query string) int {
	if query == "" || query == "help" {
		return c.Reply("Query handler that simply echoes back what you send it.")
	}
	_ = c.Send([]byte(query)) //nolint:errcheck // a client that left learns nothing
	return Answered
}

func (s *Server) help(ctx context.Context, c *Conn, query string) int {
	switch query {
	case "", "help":
		return c.Reply("  help <name>   show help for handler <name>\n  help list     list registered handlers\n")
	case "list":
		var out strings.Builder
		for _, h := range slices.SortedFunc(func(yield func(Handler) bool) {
			for _, h := range s.handlers {
				if !yield(h) {
					return
				}
			}
		}, func(a, b Handler) int { return cmp.Compare(a.Name, b.Name) }) {
			fmt.Fprintf(&out, "%-10s %s\n", h.Name, h.Description)
		}
		return c.Reply(out.String())
	}
	h, ok := s.handlers[query]
	if !ok {
		return c.Reply("No handler named '" + query + "' is registered\n")
	}
	if h.Serve(ctx, c, "help") > OK {
		return c.Reply("The handler " + query + " doesn't have any help yet.")
	}
	return Answered
}

// ListenAndServe answers on the Unix socket at path until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context, path string) error {
	ln, err := unixsocket.Listen(ctx, path)
	if err != nil {
		return fmt.Errorf("query handler: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	defer func() { _ = ln.Close() }()

	var clients sync.WaitGroup
	defer clients.Wait()
	slots := make(chan struct{}, maxConns)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("query handler: %w", err)
		}
		select {
		case slots <- struct{}{}:
			clients.Go(func() {
				defer func() { <-slots }()
				s.ServeConn(ctx, conn)
			})
		default:
			_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
			_, _ = io.WriteString(conn, "503: Server full") //nolint:errcheck // a client that left learns nothing
			_ = conn.Close()
		}
	}
}

// ServeConn answers the queries of a client until it leaves, or ctx is cancelled.
func (s *Server) ServeConn(ctx context.Context, conn net.Conn) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	defer func() { _ = conn.Close() }()

	c := &Conn{Conn: conn, in: bufio.NewReaderSize(conn, 4096)}
	streaming := false
	defer func() {
		if streaming && s.streamSlots != nil {
			<-s.streamSlots
		}
	}()
	for {
		// Refresh idle read deadline before every query on non-streaming connections so
		// idle clients cannot hold connection slots indefinitely and exhaust maxConns.
		if streaming {
			_ = conn.SetReadDeadline(time.Time{})
		} else {
			_ = conn.SetReadDeadline(time.Now().Add(s.readIdleTimeout()))
		}
		raw, err := readQuery(c.in)
		if errors.Is(err, bufio.ErrTooLong) {
			c.Reply("413: Query too large")
		}
		if err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Time{})
		once, answer, becameStreaming := s.query(ctx, c, raw, streaming)
		if becameStreaming {
			streaming = true
		}
		if answer >= 100 {
			c.Reply(fmt.Sprintf("%d: %s", answer, statusText(answer)))
		}
		if once || answer >= 300 || answer < 0 {
			return
		}
	}
}

// statusText words an answer as Nagios does, with a single capital letter.
func statusText(code int) string {
	first, rest, _ := strings.Cut(http.StatusText(code), " ")
	return strings.TrimSpace(first + " " + strings.ToLower(rest))
}

// readQuery returns the next query, without what ends it.
func readQuery(in *bufio.Reader) (string, error) {
	var query []byte
	for {
		part, err := in.ReadSlice(0)
		if len(query)+len(part) > maxQueryBytes {
			return "", bufio.ErrTooLong
		}
		query = append(query, part...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		// Some clients close their side instead of sending the null byte.
		if err != nil && (!errors.Is(err, io.EOF) || len(query) == 0) {
			return "", err
		}
		return string(bytes.TrimSuffix(query, []byte{0})), nil
	}
}

func (s *Server) query(ctx context.Context, c *Conn, raw string, alreadyStreaming bool) (once bool, answer int, becameStreaming bool) {
	once = strings.HasPrefix(raw, "#")
	if !once && !strings.HasPrefix(raw, "@") {
		return false, BadRequest, false
	}
	name, query, _ := strings.Cut(strings.TrimRight(raw[1:], "\r\n"), " ")
	h, ok := s.handlers[name]
	if !ok {
		c.Reply("404: " + name + ": No such handler")
		return true, Answered, false
	}
	wantsStream := !once && !alreadyStreaming && name == "nerd" && strings.HasPrefix(query, "subscribe ")
	reservedStream := false
	if wantsStream && s.streamSlots != nil {
		select {
		case s.streamSlots <- struct{}{}:
			reservedStream = true
		default:
			c.Reply("503: Too many streaming subscribers")
			return true, Answered, false
		}
	}
	answer = h.Serve(ctx, c, query)
	if wantsStream {
		if answer == Answered {
			becameStreaming = true
		} else if reservedStream {
			<-s.streamSlots
		}
	}
	return once, answer, becameStreaming
}
