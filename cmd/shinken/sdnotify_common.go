// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"strconv"
	"strings"
	"time"
)

// parseWatchdogInterval converts a systemd WATCHDOG_USEC value into a keepalive
// ping interval (half of the configured watchdog period, minimum 10ms).
func parseWatchdogInterval(raw string) (time.Duration, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	usec, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || usec <= 0 {
		return 0, false
	}
	half := (time.Duration(usec) * time.Microsecond) / 2
	if half < 10*time.Millisecond {
		half = 10 * time.Millisecond
	}
	return half, true
}

// normalizeNotifySocketAddr translates systemd abstract socket notation (@name)
// into Linux's NUL-prefixed abstract Unix socket address.
func normalizeNotifySocketAddr(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "@") {
		return "\x00" + raw[1:]
	}
	return raw
}
