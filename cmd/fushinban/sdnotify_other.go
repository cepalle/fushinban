// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build windows

package main

import (
	"context"
	"log/slog"
)

func sdNotifyReady(context.Context) error    { return nil }
func sdNotifyStopping(context.Context) error { return nil }

func startSDWatchdog(_ context.Context, _ *slog.Logger) func() {
	return func() {}
}
