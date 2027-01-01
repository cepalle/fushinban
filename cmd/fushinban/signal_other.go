// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build windows

package main

import (
	"context"
	"log/slog"
)

// startSIGHUPReloader is a no-op on Windows (SIGHUP is not supported).
func startSIGHUPReloader(_ context.Context, _ *slog.Logger, _ func(context.Context) (string, error)) func() {
	return func() {}
}
