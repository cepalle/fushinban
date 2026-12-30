// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

package main

import (
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestWave5_SDNotifyUnixGram(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "notify.sock")
	conn, err := net.ListenPacket("unixgram", sockPath)
	if err != nil {
		t.Fatalf("listen unixgram: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if err := sdNotifyTo(t.Context(), sockPath, "READY=1"); err != nil {
		t.Fatalf("sdNotifyTo: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 64)
	n, _, err := conn.ReadFrom(buf)
	if err != nil {
		t.Fatalf("read notify: %v", err)
	}
	if string(buf[:n]) != "READY=1" {
		t.Fatalf("got %q want READY=1", string(buf[:n]))
	}
}
