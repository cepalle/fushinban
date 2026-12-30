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

func sdNotifyTo(socketAddr, state string) error {
	addr := normalizeNotifySocketAddr(socketAddr)
	if addr == "" || state == "" {
		return nil
	}
	conn, err := net.DialTimeout("unixgram", addr, time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	_, err = conn.Write([]byte(state))
	return err
}

func sdNotify(state string) error {
	sock := strings.TrimSpace(os.Getenv("NOTIFY_SOCKET"))
	if sock == "" {
		return nil
	}
	return sdNotifyTo(sock, state)
}

func sdNotifyReady() error     { return sdNotify("READY=1") }
func sdNotifyReloading() error { return sdNotify("RELOADING=1") }
func sdNotifyStopping() error  { return sdNotify("STOPPING=1") }
func sdNotifyWatchdog() error  { return sdNotify("WATCHDOG=1") }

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
				if err := sdNotifyWatchdog(); err != nil && logger != nil {
					logger.Debug("systemd watchdog notify failed", "err", err)
				}
			}
		}
	}()
	return func() { <-done }
}
