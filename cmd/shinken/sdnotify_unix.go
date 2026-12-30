// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

package main

import (
	"context"
	"log/slog"
	"net"
	"os"
	"strings"
	"time"
)

// sdNotifyTo sends a state to systemd. A daemon that stops has a canceled context, and still has
// to say so.
func sdNotifyTo(ctx context.Context, socketAddr, state string) error {
	addr := normalizeNotifySocketAddr(socketAddr)
	if addr == "" || state == "" {
		return nil
	}
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(context.WithoutCancel(ctx), "unixgram", addr) // #nosec G704 -- local datagram socket given by systemd in NOTIFY_SOCKET
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	_, err = conn.Write([]byte(state))
	return err
}

func sdNotify(ctx context.Context, state string) error {
	sock := strings.TrimSpace(os.Getenv("NOTIFY_SOCKET"))
	if sock == "" {
		return nil
	}
	return sdNotifyTo(ctx, sock, state)
}

func sdNotifyReady(ctx context.Context) error     { return sdNotify(ctx, "READY=1") }
func sdNotifyReloading(ctx context.Context) error { return sdNotify(ctx, "RELOADING=1") }
func sdNotifyStopping(ctx context.Context) error  { return sdNotify(ctx, "STOPPING=1") }
func sdNotifyWatchdog(ctx context.Context) error  { return sdNotify(ctx, "WATCHDOG=1") }

// startSDWatchdog periodically sends WATCHDOG=1 when both NOTIFY_SOCKET and
// WATCHDOG_USEC are configured by systemd.
func startSDWatchdog(ctx context.Context, logger *slog.Logger) func() {
	if strings.TrimSpace(os.Getenv("NOTIFY_SOCKET")) == "" {
		return func() {}
	}
	interval, ok := parseWatchdogInterval(os.Getenv("WATCHDOG_USEC"))
	if !ok {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := sdNotifyWatchdog(ctx); err != nil && logger != nil {
					logger.Debug("systemd watchdog notify failed", "err", err)
				}
			}
		}
	}()
	return func() { <-done }
}
