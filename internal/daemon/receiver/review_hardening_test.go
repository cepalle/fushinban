// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/nsca"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestReceiver_IngestRoutesRejectPollerRole(t *testing.T) {
	d, err := New(Options{
		Name:   "recv-acl",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		AuthOptions: rpc.AuthOptions{
			RoleTokens: map[string]string{
				string(domain.RolePoller): "tok-poller",
				string(domain.RoleBroker): "tok-broker",
			},
		},
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	h := d.Handler()

	dMTLS, err := New(Options{
		Name:   "recv-acl-mtls",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		AuthOptions: rpc.AuthOptions{
			RequireMTLS: true,
		},
	})
	if err != nil {
		t.Fatalf("receiver.New mTLS: %v", err)
	}
	hMTLS := dMTLS.Handler()

	routes := []struct {
		path string
		ct   string
		body string
	}{
		{"/passive/check", "application/json", `{"host_name":"h1","exit_code":0,"output":"OK"}`},
		{"/passive/batch", "application/json", `[{"host_name":"h1","exit_code":0,"output":"OK"}]`},
		{"/command/raw", "text/plain", "[1700000001] SCHEDULE_FORCED_HOST_CHECK;h1"},
	}

	pollerCert := &x509.Certificate{
		Subject: pkix.Name{
			CommonName:         "poller-1",
			OrganizationalUnit: []string{string(domain.RolePoller)},
		},
	}

	for _, tc := range routes {
		t.Run("role_token_"+strings.TrimPrefix(tc.path, "/"), func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.ct)
			req.Header.Set(rpc.TokenHeader, "tok-poller")
			req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker)) // spoof must not bypass role token
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected 403 for poller role token on %s, got %d: %s", tc.path, rec.Code, rec.Body.String())
			}
		})

		t.Run("mtls_cert_"+strings.TrimPrefix(tc.path, "/"), func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.ct)
			req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker)) // spoof must not bypass mTLS cert role
			req.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{pollerCert}}}
			rec := httptest.NewRecorder()
			hMTLS.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected 403 for poller mTLS cert on %s, got %d: %s", tc.path, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestReceiver_HealthEndpointsAndOutboundRoleToken(t *testing.T) {
	const (
		sharedTok = "shared-tok"
		recvTok   = "recv-role-tok"
	)
	var gotTok atomic.Value
	sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTok.Store(r.Header.Get(rpc.TokenHeader))
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
	defer sched.Close()

	d, err := New(Options{
		Name:   "recv-health-role",
		Token:  sharedTok,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		AuthOptions: rpc.AuthOptions{
			RoleTokens: map[string]string{
				string(domain.RoleReceiver): recvTok,
				string(domain.RoleArbiter):  "arb-role-tok",
			},
		},
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	h := d.Handler()
	for _, path := range []string{"/healthz", "/readyz"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on unauthenticated %s, got %d: %s", path, rec.Code, rec.Body.String())
		}
	}

	sh, sp := hostPortOf(t, sched)
	d.mu.Lock()
	d.schedulers = []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}}
	d.hostRoutes = map[string]string{"web-01": sched.URL}
	d.rebuildRoutingSnapshotLocked()
	d.mu.Unlock()

	if err := d.SubmitPassive(context.Background(), rpc.PassiveCheckRequest{
		HostName: "web-01",
		ExitCode: 0,
		Output:   "OK",
	}); err != nil {
		t.Fatalf("SubmitPassive: %v", err)
	}
	if tok, _ := gotTok.Load().(string); tok != recvTok {
		t.Fatalf("expected outbound receiver role token %q, got %q", recvTok, tok)
	}
}

func TestReceiver_NSCAv3PreservesLongOutput(t *testing.T) {
	const tok = "nsca-long-tok"
	gotCh := make(chan rpc.PassiveCheckRequest, 1)
	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpc.PassiveCheckRequest
		_ = rpc.DecodeJSON(r, &req)
		gotCh <- req
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer sched.Close()

	d, err := New(Options{
		Name:           "recv-nsca-long",
		Token:          tok,
		NSCAAddr:       "127.0.0.1:0",
		NSCAEncryption: nsca.EncryptNone,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	sh, sp := hostPortOf(t, sched)
	d.mu.Lock()
	d.schedulers = []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}}
	d.hostRoutes = map[string]string{"db-01": sched.URL}
	d.rebuildRoutingSnapshotLocked()
	d.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- d.Run(ctx) }()
	defer func() {
		cancel()
		<-runDone
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && d.NSCAAddr() == "" {
		time.Sleep(15 * time.Millisecond)
	}
	if d.NSCAAddr() == "" {
		t.Fatal("NSCA listener did not start")
	}

	pluginOut := "WARNING - replication lag | lag=12s;5;30\nreplica-1: 12s behind\nreplica-2: 0s behind | extra=1"
	if err := nsca.Send(ctx, d.NSCAAddr(), "", nsca.EncryptNone, nsca.Packet{
		HostName:     "db-01",
		ServiceDesc:  "Replication",
		ReturnCode:   1,
		PluginOutput: pluginOut,
	}); err != nil {
		t.Fatalf("nsca.Send: %v", err)
	}

	select {
	case req := <-gotCh:
		if req.Output != "WARNING - replication lag" {
			t.Fatalf("unexpected Output: %q", req.Output)
		}
		wantLong := "replica-1: 12s behind\nreplica-2: 0s behind"
		if req.LongOutput != wantLong {
			t.Fatalf("expected preserved LongOutput %q, got %q", wantLong, req.LongOutput)
		}
		if !strings.Contains(req.PerfdataRaw, "lag=12s;5;30") || !strings.Contains(req.PerfdataRaw, "extra=1") {
			t.Fatalf("unexpected PerfdataRaw: %q", req.PerfdataRaw)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for NSCA passive check")
	}
}

func TestReceiver_FIFOSpillToProcessingAndRetryRecovery(t *testing.T) {
	const tok = "fifo-spill-tok"
	var (
		schedStatus atomic.Int32
		delivered   []domain.ExternalCommand
		mu          sync.Mutex
	)
	schedStatus.Store(http.StatusServiceUnavailable)
	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := int(schedStatus.Load())
		if code != http.StatusOK {
			rpc.WriteJSON(w, code, map[string]string{"error": "failover"})
			return
		}
		var req rpc.CommandRequest
		_ = rpc.DecodeJSON(r, &req)
		mu.Lock()
		delivered = append(delivered, req.ExternalCommand)
		mu.Unlock()
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer sched.Close()

	cmdFile := filepath.Join(t.TempDir(), "nagios.cmd")
	d, err := New(Options{
		Name:        "recv-spill",
		Token:       tok,
		CommandFile: cmdFile,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	sh, sp := hostPortOf(t, sched)
	d.mu.Lock()
	d.schedulers = []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}}
	d.hostRoutes = map[string]string{"host-a": sched.URL, "host-b": sched.URL}
	d.rebuildRoutingSnapshotLocked()
	d.mu.Unlock()

	// Stream two commands while Scheduler returns 503 then 409: both must spill into .processing files.
	input := "[1700000100] SCHEDULE_FORCED_HOST_CHECK;host-a\n"
	if _, err := d.consumeCommandStream(context.Background(), strings.NewReader(input)); err != nil {
		t.Fatalf("consumeCommandStream 503: %v", err)
	}
	schedStatus.Store(http.StatusConflict)
	input2 := "[1700000101] ENABLE_HOST_NOTIFICATIONS;host-b\n"
	if _, err := d.consumeCommandStream(context.Background(), strings.NewReader(input2)); err != nil {
		t.Fatalf("consumeCommandStream 409: %v", err)
	}

	spilled := findProcessingFiles(cmdFile)
	if len(spilled) != 2 {
		t.Fatalf("expected 2 spilled .processing files, got %d (%v)", len(spilled), spilled)
	}

	// Scheduler recovers -> pollCommandFile retries spilled .processing files and delivers both!
	schedStatus.Store(http.StatusOK)
	d.pollCommandFile(context.Background(), cmdFile)

	mu.Lock()
	gotCount := len(delivered)
	mu.Unlock()
	if gotCount != 2 {
		t.Fatalf("expected both spilled FIFO commands delivered on retry, got %d", gotCount)
	}
	if rem := findProcessingFiles(cmdFile); len(rem) != 0 {
		t.Fatalf("expected all spilled .processing files cleaned up, remaining=%v", rem)
	}
}

func TestReceiver_StreamingSpoolAndDeadLetterRotation(t *testing.T) {
	const tok = "dl-rot-tok"
	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "permanent"})
	})))
	defer sched.Close()

	d, err := New(Options{
		Name:   "recv-rot",
		Token:  tok,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	d.maxDeadLetterBytes = 120
	sh, sp := hostPortOf(t, sched)
	d.mu.Lock()
	d.schedulers = []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}}
	d.rebuildRoutingSnapshotLocked()
	d.mu.Unlock()

	dir := t.TempDir()
	procPath := filepath.Join(dir, "shinken.cmd.processing")
	dlPath := procPath + ".deadletter"

	// Trigger multiple dead-letter writes exceeding 120 bytes so rotation to .deadletter.1 happens.
	for round := range 4 {
		line := fmt.Sprintf("[17000002%02d] SCHEDULE_FORCED_HOST_CHECK;host-deadletter-rotation-%02d\n", round, round)
		if err := os.WriteFile(procPath, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		d.processSpoolFile(context.Background(), procPath)
	}

	curInfo, err := os.Stat(dlPath)
	if err != nil {
		t.Fatalf("expected active deadletter file %s: %v", dlPath, err)
	}
	bakInfo, err := os.Stat(dlPath + ".1")
	if err != nil {
		t.Fatalf("expected rotated backup deadletter file %s.1: %v", dlPath, err)
	}
	if curInfo.Size() > d.maxDeadLetterBytes {
		t.Fatalf("active deadletter exceeded bound: %d > %d", curInfo.Size(), d.maxDeadLetterBytes)
	}
	if bakInfo.Size() > d.maxDeadLetterBytes {
		t.Fatalf("backup deadletter exceeded bound: %d > %d", bakInfo.Size(), d.maxDeadLetterBytes)
	}
}

func TestReceiver_RawCommandBoundedByBatchSem(t *testing.T) {
	const (
		tok     = "raw-sem-tok"
		maxConc = 3
	)
	var (
		inFlight atomic.Int64
		peak     atomic.Int64
	)
	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			old := peak.Load()
			if cur <= old || peak.CompareAndSwap(old, cur) {
				break
			}
		}
		time.Sleep(35 * time.Millisecond)
		inFlight.Add(-1)
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer sched.Close()

	d, err := New(Options{
		Name:                  "recv-raw-sem",
		Token:                 tok,
		MaxConcurrentForwards: maxConc,
		Logger:                slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	sh, sp := hostPortOf(t, sched)
	d.mu.Lock()
	d.schedulers = []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}}
	d.rebuildRoutingSnapshotLocked()
	d.mu.Unlock()

	srv := httptest.NewServer(d.Handler())
	defer srv.Close()

	const totalReqs = 12
	var (
		wg       sync.WaitGroup
		failures atomic.Int64
	)
	for i := range totalReqs {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := fmt.Sprintf("[1700000300] SCHEDULE_FORCED_HOST_CHECK;host-%02d\n", idx)
			req, err := http.NewRequest(http.MethodPost, srv.URL+"/command/raw", strings.NewReader(body))
			if err != nil {
				failures.Add(1)
				return
			}
			req.Header.Set("Content-Type", "text/plain")
			req.Header.Set(rpc.TokenHeader, tok)
			req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				failures.Add(1)
				return
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				failures.Add(1)
			}
		}(i)
	}
	wg.Wait()

	if failures.Load() != 0 {
		t.Fatalf("expected all %d /command/raw requests to succeed, got %d failures", totalReqs, failures.Load())
	}
	if p := peak.Load(); p > maxConc {
		t.Fatalf("handleRawCommand exceeded MaxConcurrentForwards=%d: peak=%d", maxConc, p)
	}
	if peak.Load() < 2 {
		t.Fatalf("expected concurrent forwarding across requests (peak>=2), got peak=%d", peak.Load())
	}
}
