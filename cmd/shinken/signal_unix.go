// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

// startSIGHUPReloader listens for SIGHUP and invokes reloadFn to hot-reload
// configuration without interrupting active monitoring checks.
func startSIGHUPReloader(ctx context.Context, logger *slog.Logger, reloadFn func(context.Context) (string, error)) func() {
	if reloadFn == nil {
		return func() {}
	}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer signal.Stop(sigCh)
		for {
			select {
			case <-ctx.Done():
				return
			case <-sigCh:
				if logger != nil {
					logger.Info("received SIGHUP; triggering configuration hot reload")
				}
				_ = sdNotifyReloading(ctx) //nolint:errcheck // systemd being unreachable must not stop the reload
				msg, err := reloadFn(ctx)
				_ = sdNotifyReady(ctx) //nolint:errcheck // same as above
				if err != nil {
					if logger != nil {
						logger.Warn("SIGHUP configuration reload failed; keeping active config", "err", err)
					}
					continue
				}
				if logger != nil {
					logger.Info("SIGHUP configuration reload completed", "message", msg)
				}
			}
		}
	}()
	return func() {
		signal.Stop(sigCh)
		<-done
	}
}
