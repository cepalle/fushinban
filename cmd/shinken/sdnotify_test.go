// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"testing"
	"time"
)

func TestWave5_ParseWatchdogInterval(t *testing.T) {
	if _, ok := parseWatchdogInterval(""); ok {
		t.Fatal("expected empty WATCHDOG_USEC to return ok=false")
	}
	if _, ok := parseWatchdogInterval("0"); ok {
		t.Fatal("expected 0 WATCHDOG_USEC to return ok=false")
	}
	if _, ok := parseWatchdogInterval("-1000"); ok {
		t.Fatal("expected negative WATCHDOG_USEC to return ok=false")
	}
	if _, ok := parseWatchdogInterval("invalid"); ok {
		t.Fatal("expected invalid WATCHDOG_USEC to return ok=false")
	}
	d, ok := parseWatchdogInterval("30000000")
	if !ok || d != 15*time.Second {
		t.Fatalf("got (%v, %v), want (15s, true)", d, ok)
	}
	// Very small values clamp to 10ms minimum.
	d, ok = parseWatchdogInterval("100")
	if !ok || d != 10*time.Millisecond {
		t.Fatalf("got (%v, %v), want (10ms, true)", d, ok)
	}
}

func TestWave5_NormalizeNotifySocketAddr(t *testing.T) {
	if got := normalizeNotifySocketAddr("/run/systemd/notify"); got != "/run/systemd/notify" {
		t.Fatalf("got %q", got)
	}
	if got := normalizeNotifySocketAddr("@org.freedesktop.systemd1/notify"); got != "\x00org.freedesktop.systemd1/notify" {
		t.Fatalf("got %q", got)
	}
}
