//go:build unix

// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestReceiver_POSIXFIFOWatcherStreamsAndReopensOnEOF(t *testing.T) {
	const tok = "fifo-unix-tok"
	got := make(chan domain.ExternalCommand, 8)
	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var cmd domain.ExternalCommand
		_ = rpc.DecodeJSON(r, &cmd)
		got <- cmd
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer sched.Close()

	fifoPath := filepath.Join(t.TempDir(), "shinken.cmd")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}

	d, err := New(Options{
		Name:        "recv-fifo",
		Token:       tok,
		CommandFile: fifoPath,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	recvSrv := httptest.NewServer(d.Handler())
	defer recvSrv.Close()

	sh, sp := hostPortOf(t, sched)
	cli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	if err := cli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "fifo-1",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true},
			},
			HostRoutes: map[string]string{"host-a": sched.URL},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()

	// Writer 1 opens FIFO, writes 1 line, closes (causing EOF on reader).
	writeFIFO := func(line string) {
		t.Helper()
		f, err := os.OpenFile(fifoPath, os.O_WRONLY, 0)
		if err != nil {
			t.Fatalf("open FIFO writer: %v", err)
		}
		if _, err := io.WriteString(f, line); err != nil {
			_ = f.Close()
			t.Fatalf("write FIFO: %v", err)
		}
		_ = f.Close()
	}

	writeFIFO("[1700000100] SCHEDULE_FORCED_HOST_CHECK;host-a\n")
	select {
	case c := <-got:
		if c.Kind != domain.CmdForceCheck {
			t.Fatalf("unexpected first FIFO command: %+v", c)
		}
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("timed out waiting for first FIFO command")
	}

	// Writer 2 opens FIFO after EOF re-open and writes a second command.
	writeFIFO("[1700000101] ENABLE_HOST_NOTIFICATIONS;host-a\n")
	select {
	case c := <-got:
		if c.Kind != domain.CmdEnableNotifications {
			t.Fatalf("unexpected second FIFO command: %+v", c)
		}
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("timed out waiting for second FIFO command after EOF reopen")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("receiver Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("receiver FIFO watcher shutdown timed out")
	}
}
