// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build windows

package main

import (
	"context"
	"log/slog"
)

func sdNotify(_ string) error  { return nil }
func sdNotifyReady() error     { return nil }
func sdNotifyReloading() error { return nil }
func sdNotifyStopping() error  { return nil }
func sdNotifyWatchdog() error  { return nil }

func startSDWatchdog(_ context.Context, _ *slog.Logger) func() {
	return func() {}
}
