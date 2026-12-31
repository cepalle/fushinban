//go:build unix

// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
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

// As with Nagios, the command file is there as soon as the Receiver works, several programs can
// write to it at the same time, and nobody waits for a reader once the Receiver has stopped.
func TestReceiverMakesItsCommandFile(t *testing.T) {
	const token = "made-fifo-token"
	got := make(chan string, 200)
	sched := httptest.NewServer(rpc.AuthMiddleware(token, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var cmd domain.ExternalCommand
		_ = rpc.DecodeJSON(r, &cmd)
		got <- cmd.Output
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer sched.Close()
	path := filepath.Join(t.TempDir(), "nagios.cmd")
	d, err := New(Options{Name: "r", Token: token, CommandFile: path, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	recv := httptest.NewServer(d.Handler())
	defer recv.Close()
	host, port := hostPortOf(t, sched)
	client, err := rpc.NewClientWithOptions(rpc.ClientOptions{Token: token, Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.PushConfig(t.Context(), recv.URL, rpc.PushConfigRequest{ConfigHash: "1", Active: true, Peers: rpc.PeerDirectory{
		Schedulers: []rpc.PeerEndpoint{{Name: "s", Role: domain.RoleScheduler, Address: host, Port: port, Active: true}},
		HostRoutes: map[string]string{"h": sched.URL},
	}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()

	isFIFO := func() bool {
		info, err := os.Lstat(path)
		return err == nil && info.Mode()&os.ModeNamedPipe != 0
	}
	waitUntil(t, "the command file exists", isFIFO)
	command := func(output string) string { return "PROCESS_HOST_CHECK_RESULT;h;0;" + output + "\n" }
	receive := func(n int) map[string]bool {
		t.Helper()
		outputs := map[string]bool{}
		for range n {
			select {
			case o := <-got:
				outputs[o] = true
			case <-time.After(10 * time.Second):
				t.Fatalf("got %d commands of %d", len(outputs), n)
			}
		}
		return outputs
	}
	const writers = 50
	for i := range writers {
		go func() {
			// What `echo ... > nagios.cmd` does.
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC|os.O_CREATE, 0o600)
			if err == nil {
				_, _ = io.WriteString(f, command(strconv.Itoa(i)))
				_ = f.Close()
			}
		}()
	}
	if n := len(receive(writers)); n != writers {
		t.Fatalf("got %d different commands, want %d", n, writers)
	}

	// Another program puts its own file there.
	own := path + ".new"
	if err := os.WriteFile(own, []byte(command("moved")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(own, path); err != nil {
		t.Fatal(err)
	}
	if !receive(1)["moved"] {
		t.Fatal("the file put in place of the FIFO was not read")
	}
	waitUntil(t, "the FIFO is back", isFIFO)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the FIFO is still there: %v", err)
	}
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not yet: %s", what)
		}
	}
}
