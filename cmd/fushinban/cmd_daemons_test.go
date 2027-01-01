// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestRunArbiter_RejectsInvalidLeaseTTL(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := run([]string{
		"arbiter",
		"--listen", "127.0.0.1:0",
		"--heartbeat-interval", "5s",
		"--lease-ttl", "10s",
	}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "at least 3x --heartbeat-interval") {
		t.Fatalf("expected --lease-ttl >= 3x --heartbeat-interval error, got: %v", err)
	}
}

func TestPassiveListenNone_SkipsRPCAuthAndStartsAuxAndPprof(t *testing.T) {
	if !isDisabledListenAddr("") || !isDisabledListenAddr("none") || !isDisabledListenAddr(" NONE ") {
		t.Fatal("expected empty and 'none' to be recognized as disabled listen addresses")
	}
	if isDisabledListenAddr(":7771") || isDisabledListenAddr("127.0.0.1:0") {
		t.Fatal("expected real addresses not to be treated as disabled")
	}

	// Both poller and reactionner with --passive --listen=none and NO --token/--dev-mode must
	// skip RPC listener auth validation (reaching pprof validation instead of failing rpc auth).
	for _, daemon := range []string{"poller", "reactionner"} {
		t.Run(daemon+"_skips_rpc_auth", func(t *testing.T) {
			t.Setenv("FUSHINBAN_TOKEN", "")
			t.Setenv("FUSHINBAN_RPC_ROLE_TOKENS", "")
			t.Setenv("FUSHINBAN_ARBITER_URL", "")
			var stdout, stderr bytes.Buffer
			err := run([]string{daemon, "--passive", "--listen", "none", "--pprof-addr", "192.0.2.1:9999"}, &stdout, &stderr)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), "pprof") {
				t.Fatalf("%s --passive --listen none: expected pprof loopback error (proving RPC auth was skipped), got: %v", daemon, err)
			}
		})
	}

	// Verify servePassiveDaemonWithContext starts auxListeners and pprof alongside runFn and
	// stops everything cleanly when ctx is canceled.
	auxStarted := make(chan struct{})
	auxStopped := make(chan struct{})
	aux := managedAuxListener{
		run: func(auxCtx context.Context) error {
			close(auxStarted)
			<-auxCtx.Done()
			close(auxStopped)
			return nil
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	pprofCfg := &pprofFlags{Addr: "127.0.0.1:0"}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	go func() {
		runDone <- servePassiveDaemonWithContext(ctx, pprofCfg, []managedAuxListener{aux}, func(runCtx context.Context) error {
			<-runCtx.Done()
			return nil
		}, nil, logger, "poller", "poller-passive-test")
	}()

	select {
	case <-auxStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("auxListener did not start in servePassiveDaemonWithContext")
	}

	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("servePassiveDaemonWithContext returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("servePassiveDaemonWithContext did not shut down cleanly")
	}
	select {
	case <-auxStopped:
	case <-time.After(2 * time.Second):
		t.Fatal("auxListener was not closed during passive daemon shutdown")
	}
}

func TestNewRPCServer_TimeoutsAllowLargeConfigPush(t *testing.T) {
	srv := newRPCServer(":0", nil, nil)
	if srv.ReadHeaderTimeout != 5*time.Second {
		t.Fatalf("ReadHeaderTimeout = %v, want 5s", srv.ReadHeaderTimeout)
	}
	if srv.ReadTimeout != 65*time.Second {
		t.Fatalf("ReadTimeout = %v, want 65s", srv.ReadTimeout)
	}
	if srv.WriteTimeout != 0 {
		t.Fatalf("WriteTimeout = %v, want 0", srv.WriteTimeout)
	}
	if srv.IdleTimeout != 90*time.Second {
		t.Fatalf("IdleTimeout = %v, want 90s", srv.IdleTimeout)
	}
	if srv.MaxHeaderBytes != 1<<20 {
		t.Fatalf("MaxHeaderBytes = %d, want %d", srv.MaxHeaderBytes, 1<<20)
	}
}
