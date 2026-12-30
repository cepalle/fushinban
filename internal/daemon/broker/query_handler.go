// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/unixsocket"
)

const (
	queryHandlerMaxBytes = 64 * 1024
	queryHandlerMaxConns = 64
	queryHandlerTimeout  = 10 * time.Second
)

// QueryHandler serves the Nagios Core 4 Query Handler (\0-terminated) protocol
// over a Unix domain socket for @echo, @core, @wproc, and @nerd.
type QueryHandler struct {
	broker *Daemon
}

// NewQueryHandler creates a QueryHandler backed by broker daemon d.
func NewQueryHandler(d *Daemon) *QueryHandler {
	return &QueryHandler{broker: d}
}

// Dispatch processes one raw Query Handler query (without the trailing \0)
// and returns the \0-terminated response payload.
func (qh *QueryHandler) Dispatch(ctx context.Context, raw string) string {
	raw = strings.TrimRight(raw, "\r\n")
	if !strings.HasPrefix(raw, "@") {
		return "400: query must start with '@handler'\x00"
	}
	target, body, _ := strings.Cut(raw[1:], " ")
	target = strings.ToLower(strings.TrimSpace(target))

	switch target {
	case "echo":
		return body + "\x00"

	case "core":
		return qh.handleCore(ctx, strings.TrimSpace(body)) + "\x00"

	case "wproc":
		return qh.handleWproc(ctx, strings.TrimSpace(body)) + "\x00"

	case "nerd":
		return qh.handleNerd(strings.TrimSpace(body)) + "\x00"

	default:
		return fmt.Sprintf("404: unknown handler @%s", target) + "\x00"
	}
}

func (qh *QueryHandler) handleCore(ctx context.Context, cmd string) string {
	cmd = strings.ToLower(cmd)
	if cmd == "" {
		cmd = "programstatus"
	}
	switch cmd {
	case "exit", "shutdown", "restart":
		return "403: lifecycle mutation disabled on read-only query handler"
	case "programstatus":
		info := qh.broker.Info()
		return fmt.Sprintf(
			"active=%s;healthy=%s;name=%s;realm=%s;version=%s;config_hash=%s;started_at=%d;broks_processed=%d;errors=%d",
			domain.BoolValue(info.Active),
			domain.BoolValue(info.Healthy),
			info.Name,
			info.Realm,
			info.Version,
			info.ConfigHash,
			info.StartedAt.UTC().Unix(),
			info.Stats.BroksProcessed,
			info.Stats.Errors,
		)
	case "sinfo":
		info := qh.broker.Info()
		return fmt.Sprintf("name=%s;role=broker;version=%s;active=%s;uptime_sec=%d",
			info.Name, info.Version, domain.BoolValue(info.Active), int64(time.Since(info.StartedAt).Seconds()))
	case "stats":
		var hostCount, svcCount int
		if qh.broker.store != nil {
			if ov, err := qh.broker.store.GetOverview(ctx); err == nil {
				hostCount = ov.TotalHosts
				svcCount = ov.TotalServices
			}
		}
		return fmt.Sprintf("hosts=%d;services=%d;broks_processed=%d;dead_lettered=%d;unknown_broks=%d;ingest_lag_ms=%.1f",
			hostCount, svcCount,
			qh.broker.processed.Load(),
			qh.broker.deadLettered.Load(),
			qh.broker.unknownBroks.Load(),
			qh.broker.IngestLag().Seconds()*1000.0,
		)
	case "loadctl":
		return "mode=distributed;load_control=poller-workers"
	default:
		return fmt.Sprintf("400: unknown @core command %q", cmd)
	}
}

func (qh *QueryHandler) handleWproc(ctx context.Context, _ string) string {
	topo, err := qh.broker.GetTopology(ctx)
	if err != nil {
		return fmt.Sprintf("500: topology unavailable: %v", err)
	}
	type wprocPeer struct {
		Name    string `json:"name"`
		Role    string `json:"role"`
		Realm   string `json:"realm"`
		Active  bool   `json:"active"`
		Healthy bool   `json:"healthy"`
	}
	var peers []wprocPeer
	for _, dm := range topo.Daemons {
		if dm.Role == domain.RolePoller || dm.Role == domain.RoleReactionner {
			peers = append(peers, wprocPeer{
				Name:    dm.Name,
				Role:    string(dm.Role),
				Realm:   dm.Realm,
				Active:  dm.Active,
				Healthy: dm.Healthy,
			})
		}
	}
	raw, err := json.Marshal(map[string]any{
		"workers": peers,
		"count":   len(peers),
	})
	if err != nil {
		return fmt.Sprintf("500: marshal wproc: %v", err)
	}
	return string(raw)
}

func (qh *QueryHandler) handleNerd(cmd string) string {
	cmd = strings.ToLower(cmd)
	switch cmd {
	case "", "list":
		return "hostchecks\tHost check results\nservicechecks\tService check results\nopathchecks\tHost and service check results"
	default:
		return fmt.Sprintf("400: unsupported @nerd command %q (use list)", cmd)
	}
}

// ListenAndServeUnix answers on a Unix domain socket until ctx is cancelled.
func (qh *QueryHandler) ListenAndServeUnix(ctx context.Context, path string) error {
	ln, err := unixsocket.Listen(ctx, path)
	if err != nil {
		return fmt.Errorf("query handler: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	defer func() { _ = ln.Close() }()

	slots := make(chan struct{}, queryHandlerMaxConns)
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
			go func() {
				defer func() { <-slots }()
				qh.serveConn(ctx, conn)
			}()
		default:
			_ = conn.Close() // too many clients
		}
	}
}

func (qh *QueryHandler) serveConn(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(queryHandlerTimeout)); err != nil {
		return
	}
	answer := "413: query too large\x00"
	raw, err := bufio.NewReader(io.LimitReader(conn, queryHandlerMaxBytes+1)).ReadString(0)
	if err != nil && raw == "" {
		return
	}
	if len(raw) <= queryHandlerMaxBytes {
		answer = qh.Dispatch(ctx, strings.TrimSuffix(raw, "\x00"))
	}
	if _, err := io.WriteString(conn, answer); err != nil {
		qh.broker.logger.Debug("query handler client left", "err", err)
	}
}
