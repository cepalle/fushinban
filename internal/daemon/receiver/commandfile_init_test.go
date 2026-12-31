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
	"runtime"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestReceiver_CommandFileCreatedOnStartupAndRecreatedAfterPoll(t *testing.T) {
	const tok = "cmd-init-tok"
	got := make(chan domain.ExternalCommand, 4)
	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var cmd domain.ExternalCommand
		_ = rpc.DecodeJSON(r, &cmd)
		got <- cmd
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer sched.Close()

	cmdPath := filepath.Join(t.TempDir(), "rw", "nagios.cmd")
	if err := os.MkdirAll(filepath.Dir(cmdPath), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	d, err := New(Options{
		Name:        "recv-init",
		Token:       tok,
		CommandFile: cmdPath,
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
		ConfigHash: "cmd-init-1",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true},
			},
			HostRoutes: map[string]string{"web-01": sched.URL},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.watchCommandFile(ctx, cmdPath)
	}()

	// Wait until command_file exists on startup (FIFO on Unix, empty regular file on Windows).
	deadline := time.Now().Add(5 * time.Second)
	for {
		info, err := os.Lstat(cmdPath)
		if err == nil {
			if runtime.GOOS == "windows" && !info.Mode().IsRegular() {
				t.Fatalf("expected regular file on Windows, got mode %v", info.Mode())
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("command file %s was not created on startup", cmdPath)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Append a command and verify it is ingested.
	f, err := os.OpenFile(cmdPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatalf("open command file for append: %v", err)
	}
	if _, err := f.WriteString("[1700000000] ADD_HOST_COMMENT;web-01;1;admin;startup-placeholder\n"); err != nil {
		_ = f.Close()
		t.Fatalf("write command: %v", err)
	}
	_ = f.Close()

	select {
	case cmd := <-got:
		if cmd.Kind != domain.CmdAddComment || cmd.HostName != "web-01" {
			t.Fatalf("unexpected command: %+v", cmd)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for command from command file")
	}

	// After ingestion on Windows, the placeholder file should be recreated on the next tick.
	deadline = time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Lstat(cmdPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("command file %s was not recreated after ingestion", cmdPath)
		}
		time.Sleep(25 * time.Millisecond)
	}

	cancel()
	<-done
}
