// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/nsca"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func hostPortOf(t *testing.T, srv *httptest.Server) (string, int) {
	t.Helper()
	h, p, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort: %v", err)
	}
	port, err := strconv.Atoi(p)
	if err != nil {
		t.Fatalf("Atoi port: %v", err)
	}
	return h, port
}

func TestReceiver_FailClosedTLS(t *testing.T) {
	_, err := New(Options{
		Name:   "receiver-tls-fail",
		Token:  "tok",
		TLS:    rpc.TLSConfig{CertFile: "/nonexistent/cert.pem", KeyFile: "/nonexistent/key.pem"},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err == nil {
		t.Fatal("expected receiver.New to fail closed with invalid TLS config, got nil error")
	}

	_, err = New(Options{
		Name:   "receiver-tls-ca-fail",
		Token:  "tok",
		TLS:    rpc.TLSConfig{CAFile: "/nonexistent/ca.pem"},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err == nil {
		t.Fatal("expected receiver.New to fail closed with missing CA file, got nil error")
	}
}

func TestReceiver_RoutingPassiveBatchAndCommands(t *testing.T) {
	const tok = "recv-secret"

	type capture struct {
		mu       sync.Mutex
		passives []rpc.PassiveCheckRequest
		commands []domain.ExternalCommand
		roles    []string
	}
	capA := &capture{}
	capB := &capture{}

	makeSched := func(c *capture) *httptest.Server {
		return httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c.mu.Lock()
			c.roles = append(c.roles, r.Header.Get(rpc.RoleHeader))
			c.mu.Unlock()
			switch r.URL.Path {
			case "/rpc/passive":
				var req rpc.PassiveCheckRequest
				if err := rpc.DecodeJSON(r, &req); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				c.mu.Lock()
				c.passives = append(c.passives, req)
				c.mu.Unlock()
				rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
			case "/rpc/command":
				var cmd domain.ExternalCommand
				if err := rpc.DecodeJSON(r, &cmd); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				c.mu.Lock()
				c.commands = append(c.commands, cmd)
				c.mu.Unlock()
				rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})))
	}

	schedA := makeSched(capA)
	defer schedA.Close()
	schedB := makeSched(capB)
	defer schedB.Close()

	d, err := New(Options{
		Name:    "receiver-1",
		Realm:   "All",
		Address: "127.0.0.1",
		Port:    7773,
		Token:   tok,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	if _, ok := d.NSCAStats(); ok {
		t.Fatal("expected NSCAStats() == false when NSCA server is not started")
	}

	recvSrv := httptest.NewServer(d.Handler())
	defer recvSrv.Close()

	postJSON := func(path, authTok string, body any) *http.Response {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequest(http.MethodPost, recvSrv.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if authTok != "" {
			req.Header.Set(rpc.TokenHeader, authTok)
			req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// Unauthenticated request rejected.
	resp := postJSON("/passive/check", "", rpc.PassiveCheckRequest{HostName: "host-a", ExitCode: 0, Output: "OK"})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// Before any scheduler configured -> 502 Bad Gateway.
	resp = postJSON("/passive/check", tok, rpc.PassiveCheckRequest{HostName: "host-a", ExitCode: 0, Output: "OK"})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 when no schedulers available, got %d", resp.StatusCode)
	}

	// Push host routing table to receiver.
	ah, ap := hostPortOf(t, schedA)
	bh, bp := hostPortOf(t, schedB)
	cli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	if err := cli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "hash-recv",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-a", Role: domain.RoleScheduler, Realm: "Europe", Address: ah, Port: ap, Active: true},
				{Name: "sched-b", Role: domain.RoleScheduler, Realm: "US", Address: bh, Port: bp, Active: true},
			},
			HostRoutes: map[string]string{
				"host-a": schedA.URL,
				"host-b": schedB.URL,
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	// Single /passive/check routing.
	resp = postJSON("/passive/check", tok, rpc.PassiveCheckRequest{
		HostName: "host-a", ServiceDesc: "CPU", ExitCode: 1, Output: "WARN - load high",
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for /passive/check host-a, got %d", resp.StatusCode)
	}

	// Batch /passive/batch split across both schedulers.
	resp = postJSON("/passive/batch", tok, []rpc.PassiveCheckRequest{
		{HostName: "host-a", ServiceDesc: "Disk", ExitCode: 0, Output: "OK"},
		{HostName: "host-b", ServiceDesc: "Queue", ExitCode: 2, Output: "CRIT"},
	})
	var batchOut struct {
		Accepted int `json:"accepted"`
		Total    int `json:"total"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&batchOut)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || batchOut.Accepted != 2 || batchOut.Total != 2 {
		t.Fatalf("unexpected /passive/batch response: status=%d body=%+v", resp.StatusCode, batchOut)
	}

	// /rpc/command routed to host-b's scheduler.
	resp = postJSON("/rpc/command", tok, domain.ExternalCommand{
		Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectHost, HostName: "host-b",
		Author: "ops", Comment: "ack via receiver",
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for /rpc/command host-b, got %d", resp.StatusCode)
	}

	capA.mu.Lock()
	if len(capA.passives) != 2 || capA.passives[0].ServiceDesc != "CPU" || capA.passives[1].ServiceDesc != "Disk" || len(capA.commands) != 0 {
		t.Fatalf("unexpected sched-a captures: passives=%+v commands=%+v", capA.passives, capA.commands)
	}
	for _, role := range capA.roles {
		if role != "receiver" {
			t.Fatalf("expected X-Shinken-Role=receiver on sched-a, got %q", role)
		}
	}
	capA.mu.Unlock()

	capB.mu.Lock()
	if len(capB.passives) != 1 || capB.passives[0].HostName != "host-b" || len(capB.commands) != 1 || capB.commands[0].Kind != domain.CmdAcknowledge {
		t.Fatalf("unexpected sched-b captures: passives=%+v commands=%+v", capB.passives, capB.commands)
	}
	for _, role := range capB.roles {
		if role != "receiver" {
			t.Fatalf("expected X-Shinken-Role=receiver on sched-b, got %q", role)
		}
	}
	capB.mu.Unlock()

	ping, err := cli.Ping(context.Background(), recvSrv.URL)
	if err != nil {
		t.Fatalf("Ping receiver: %v", err)
	}
	if ping.ConfigHash != "hash-recv" || ping.Stats.PassiveReceived != 3 || ping.Stats.Errors != 1 {
		t.Fatalf("unexpected receiver stats: %+v", ping)
	}
}

func TestReceiver_NSCAv3AndRawCommands(t *testing.T) {
	const tok = "nsca-recv-tok"
	const nscaPass = "shared-nsca-key"

	var (
		mu        sync.Mutex
		schedAPas []rpc.PassiveCheckRequest
		schedACmd []domain.ExternalCommand
		schedBCmd []domain.ExternalCommand
	)
	makeSched := func(pas *[]rpc.PassiveCheckRequest, cmds *[]domain.ExternalCommand) *httptest.Server {
		return httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/rpc/passive":
				var req rpc.PassiveCheckRequest
				_ = rpc.DecodeJSON(r, &req)
				mu.Lock()
				*pas = append(*pas, req)
				mu.Unlock()
				rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
			case "/rpc/command":
				var cmd domain.ExternalCommand
				_ = rpc.DecodeJSON(r, &cmd)
				mu.Lock()
				*cmds = append(*cmds, cmd)
				mu.Unlock()
				rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})))
	}

	var dummyBPas []rpc.PassiveCheckRequest
	schedA := makeSched(&schedAPas, &schedACmd)
	defer schedA.Close()
	schedB := makeSched(&dummyBPas, &schedBCmd)
	defer schedB.Close()

	cmdFile := filepath.Join(t.TempDir(), "shinken.cmd")
	d, err := New(Options{
		Name:           "receiver-nsca",
		Token:          tok,
		NSCAAddr:       "127.0.0.1:0",
		NSCAPassword:   nscaPass,
		NSCAEncryption: nsca.EncryptXOR,
		CommandFile:    cmdFile,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	recvSrv := httptest.NewServer(d.Handler())
	defer recvSrv.Close()

	ah, ap := hostPortOf(t, schedA)
	bh, bp := hostPortOf(t, schedB)
	cli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	if err := cli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "h-nsca",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-a", Role: domain.RoleScheduler, Address: ah, Port: ap, Active: true},
				{Name: "sched-b", Role: domain.RoleScheduler, Address: bh, Port: bp, Active: true},
			},
			HostRoutes: map[string]string{
				"host-a": schedA.URL,
				"host-b": schedB.URL,
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- d.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && d.NSCAAddr() == "" {
		time.Sleep(15 * time.Millisecond)
	}
	if d.NSCAAddr() == "" {
		cancel()
		t.Fatal("NSCA listener did not start")
	}

	// 1. Binary NSCA v3 packet (XOR encrypted) -> Receiver -> mock Scheduler /rpc/passive.
	if err := nsca.Send(ctx, d.NSCAAddr(), nscaPass, nsca.EncryptXOR, nsca.Packet{
		HostName:     "host-a",
		ServiceDesc:  "Disk",
		ReturnCode:   2,
		PluginOutput: "CRITICAL - /var full | used=98%;80;90",
	}); err != nil {
		t.Fatalf("nsca.Send: %v", err)
	}

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(schedAPas)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	if len(schedAPas) != 1 || schedAPas[0].HostName != "host-a" || schedAPas[0].ServiceDesc != "Disk" ||
		schedAPas[0].ExitCode != 2 || schedAPas[0].Output != "CRITICAL - /var full" ||
		schedAPas[0].PerfdataRaw != "used=98%;80;90" || schedAPas[0].Author != "nsca" {
		t.Fatalf("unexpected NSCA passive delivery: %+v", schedAPas)
	}
	mu.Unlock()

	// 2. POST /command/raw with JSON payload.
	jsonBody := `{"command":"[1700000000] ACKNOWLEDGE_HOST_PROBLEM;host-a;1;1;0;ops;ack via json"}`
	req, _ := http.NewRequest(http.MethodPost, recvSrv.URL+"/command/raw", strings.NewReader(jsonBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(rpc.TokenHeader, tok)
	req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /command/raw json: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for JSON /command/raw, got %d", resp.StatusCode)
	}

	// 3. POST /command/raw with text/plain multi-line Nagios commands routed to both schedulers.
	plainBody := strings.Join([]string{
		"# comment line ignored",
		"[1700000001] SCHEDULE_FORCED_HOST_CHECK;host-a",
		"[1700000002] PROCESS_SERVICE_CHECK_RESULT;host-b;Queue;2;CRIT - depth=99 | depth=99",
	}, "\n")
	req, _ = http.NewRequest(http.MethodPost, recvSrv.URL+"/command/raw", strings.NewReader(plainBody))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set(rpc.TokenHeader, tok)
	req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /command/raw text/plain: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for text/plain /command/raw, got %d", resp.StatusCode)
	}

	// 4. Malformed command returns 400.
	req, _ = http.NewRequest(http.MethodPost, recvSrv.URL+"/command/raw", strings.NewReader("UNKNOWN_NAGIOS_CMD;foo"))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set(rpc.TokenHeader, tok)
	req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /command/raw invalid: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed /command/raw, got %d", resp.StatusCode)
	}

	// 5. CommandFile watcher picks up Nagios external command (including UTF-16LE BOM + CRLF from Windows PowerShell) and forwards it.
	u16Cmd := utf16.Encode([]rune("[1700000003] DISABLE_HOST_NOTIFICATIONS;host-b\r\n"))
	utf16Buf := []byte{0xFF, 0xFE}
	for _, r := range u16Cmd {
		var b [2]byte
		binary.LittleEndian.PutUint16(b[:], r)
		utf16Buf = append(utf16Buf, b[:]...)
	}
	if err := os.WriteFile(cmdFile, utf16Buf, 0o600); err != nil {
		t.Fatal(err)
	}
	// 6. POST /command/raw with Windows-1252 body (accented French comment).
	win1252Cmd := []byte{'[', '1', '7', '0', '0', '0', '0', '0', '0', '0', '4', ']', ' ', 'A', 'D', 'D', '_', 'H', 'O', 'S', 'T', '_', 'C', 'O', 'M', 'M', 'E', 'N', 'T', ';', 'h', 'o', 's', 't', '-', 'a', ';', '1', ';', 'o', 'p', 's', ';', 'V', 0xE9, 'r', 'i', 'f', 'i', 0xE9, ' ', '1', '0', 0x80, '\r', '\n'}
	req, _ = http.NewRequest(http.MethodPost, recvSrv.URL+"/command/raw", bytes.NewReader(win1252Cmd))
	req.Header.Set("Content-Type", "text/plain; charset=windows-1252")
	req.Header.Set(rpc.TokenHeader, tok)
	req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /command/raw win1252: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for win1252 /command/raw, got %d", resp.StatusCode)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(schedBCmd)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	mu.Lock()
	if len(schedACmd) != 3 || schedACmd[0].Kind != domain.CmdAcknowledge || schedACmd[1].Kind != domain.CmdForceCheck ||
		schedACmd[2].Kind != domain.CmdAddComment || schedACmd[2].Comment != "Vérifié 10€" {
		t.Fatalf("unexpected sched-a raw commands: %+v", schedACmd)
	}
	if len(schedBCmd) != 2 || schedBCmd[0].Kind != domain.CmdPassiveCheckResult ||
		schedBCmd[0].PerfdataRaw != "depth=99" || schedBCmd[1].Kind != domain.CmdDisableNotifications {
		t.Fatalf("unexpected sched-b raw/cmdfile commands: %+v", schedBCmd)
	}
	mu.Unlock()

	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("receiver Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("receiver Run shutdown timed out")
	}
}

func TestReceiver_AtomicSpoolAndPartialFailureRetry(t *testing.T) {
	const tok = "spool-tok"

	var (
		mu         sync.Mutex
		schedACmds []domain.ExternalCommand
		schedBCmds []domain.ExternalCommand
		schedBDown atomic.Bool
	)
	schedBDown.Store(true)

	schedA := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var cmd domain.ExternalCommand
		_ = rpc.DecodeJSON(r, &cmd)
		if cmd.HostName != "host-a" {
			rpc.WriteJSON(w, http.StatusMisdirectedRequest, map[string]string{"error": "wrong scheduler"})
			return
		}
		mu.Lock()
		schedACmds = append(schedACmds, cmd)
		mu.Unlock()
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer schedA.Close()

	schedB := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if schedBDown.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var cmd domain.ExternalCommand
		_ = rpc.DecodeJSON(r, &cmd)
		mu.Lock()
		schedBCmds = append(schedBCmds, cmd)
		mu.Unlock()
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer schedB.Close()

	d, err := New(Options{
		Name:   "recv-spool",
		Token:  tok,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	recvSrv := httptest.NewServer(d.Handler())
	defer recvSrv.Close()

	ah, ap := hostPortOf(t, schedA)
	bh, bp := hostPortOf(t, schedB)
	cli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	if err := cli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "spool-h1",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-a", Role: domain.RoleScheduler, Address: ah, Port: ap, Active: true},
				{Name: "sched-b", Role: domain.RoleScheduler, Address: bh, Port: bp, Active: true},
			},
			HostRoutes: map[string]string{
				"host-a": schedA.URL,
				"host-b": schedB.URL,
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	dir := t.TempDir()
	cmdFile := filepath.Join(dir, "shinken.cmd")
	procFile := cmdFile + ".processing"

	// 1. Leftover .processing file from prior crash must be picked up and removed once forwarded.
	if err := os.WriteFile(procFile, []byte("[1700000010] SCHEDULE_FORCED_HOST_CHECK;host-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.pollCommandFile(context.Background(), cmdFile)
	if _, err := os.Stat(procFile); !os.IsNotExist(err) {
		t.Fatalf("expected leftover %s to be deleted after successful forward, stat err=%v", procFile, err)
	}
	mu.Lock()
	if len(schedACmds) != 1 || schedACmds[0].Kind != domain.CmdForceCheck {
		t.Fatalf("expected leftover command forwarded to sched-a, got %+v", schedACmds)
	}
	mu.Unlock()

	// 2. Partial failure: host-a succeeds while host-b fails (sched-b down).
	// Spool file must be renamed to .processing, host-a forwarded once, and ONLY host-b retained!
	content := strings.Join([]string{
		"[1700000011] ENABLE_HOST_NOTIFICATIONS;host-a",
		"[1700000012] DISABLE_HOST_NOTIFICATIONS;host-b",
	}, "\n") + "\n"
	if err := os.WriteFile(cmdFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	d.pollCommandFile(context.Background(), cmdFile)

	if _, err := os.Stat(cmdFile); !os.IsNotExist(err) {
		t.Fatalf("expected %s to have been atomically renamed, stat err=%v", cmdFile, err)
	}
	remBytes, err := os.ReadFile(procFile)
	if err != nil {
		t.Fatalf("expected %s to retain failed host-b line, got err=%v", procFile, err)
	}
	remText := strings.TrimSpace(string(remBytes))
	if !strings.Contains(remText, "DISABLE_HOST_NOTIFICATIONS;host-b") || strings.Contains(remText, "host-a") {
		t.Fatalf("expected ONLY failed host-b line in .processing, got %q", remText)
	}

	// 3. Concurrent write to shinken.cmd while .processing holds host-b retry:
	// healthy host-a command must forward immediately without overwriting or duplicating!
	if err := os.WriteFile(cmdFile, []byte("[1700000013] ADD_HOST_COMMENT;host-a;1;ops;concurrent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.pollCommandFile(context.Background(), cmdFile)

	mu.Lock()
	if len(schedACmds) != 3 || schedACmds[1].Kind != domain.CmdEnableNotifications || schedACmds[2].Kind != domain.CmdAddComment {
		t.Fatalf("expected 3 non-duplicated commands on sched-a, got %+v", schedACmds)
	}
	if len(schedBCmds) != 0 {
		t.Fatalf("expected 0 commands on down sched-b, got %+v", schedBCmds)
	}
	mu.Unlock()

	// 4. Bring sched-b back up -> next poll retries host-b and deletes .processing cleanly.
	schedBDown.Store(false)
	d.pollCommandFile(context.Background(), cmdFile)
	if _, err := os.Stat(procFile); !os.IsNotExist(err) {
		t.Fatalf("expected %s deleted after retry succeeded, stat err=%v", procFile, err)
	}
	mu.Lock()
	if len(schedBCmds) != 1 || schedBCmds[0].Kind != domain.CmdDisableNotifications || schedBCmds[0].HostName != "host-b" {
		t.Fatalf("expected retried host-b command on sched-b, got %+v", schedBCmds)
	}
	if len(schedACmds) != 3 {
		t.Fatalf("expected NO replay of host-a commands, got %d", len(schedACmds))
	}
	mu.Unlock()
}

func TestReceiver_CommandStreamPipeContinuousAndCancel(t *testing.T) {
	const tok = "pipe-tok"
	got := make(chan domain.ExternalCommand, 8)
	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var cmd domain.ExternalCommand
		_ = rpc.DecodeJSON(r, &cmd)
		got <- cmd
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer sched.Close()

	d, err := New(Options{
		Name:   "recv-pipe",
		Token:  tok,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	recvSrv := httptest.NewServer(d.Handler())
	defer recvSrv.Close()

	sh, sp := hostPortOf(t, sched)
	cli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	if err := cli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "pipe-h1",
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

	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := d.consumeCommandStream(ctx, pr)
		done <- err
	}()

	// Write two lines incrementally without closing the pipe: both must stream immediately.
	if _, err := io.WriteString(pw, "[1700000020] SCHEDULE_FORCED_HOST_CHECK;host-a\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-got:
		if c.Kind != domain.CmdForceCheck {
			t.Fatalf("unexpected first pipe command: %+v", c)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first streamed pipe command")
	}

	if _, err := io.WriteString(pw, "[1700000021] DISABLE_HOST_NOTIFICATIONS;host-a\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-got:
		if c.Kind != domain.CmdDisableNotifications {
			t.Fatalf("unexpected second pipe command: %+v", c)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second streamed pipe command")
	}

	cancel()
	_ = pw.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("consumeCommandStream returned unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("consumeCommandStream did not stop cleanly on cancel")
	}
}

func TestReceiver_PassiveBatchSemaphoreAndFailureStatuses(t *testing.T) {
	const tok = "batch-sem-tok"
	const maxConc = 4

	var (
		inFlight atomic.Int64
		peak     atomic.Int64
		failAll  atomic.Bool
	)

	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failAll.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		cur := inFlight.Add(1)
		for {
			prev := peak.Load()
			if cur <= prev || peak.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
		inFlight.Add(-1)
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer sched.Close()

	d, err := New(Options{
		Name:                  "recv-batch-sem",
		Token:                 tok,
		MaxConcurrentForwards: maxConc,
		Logger:                slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	recvSrv := httptest.NewServer(d.Handler())
	defer recvSrv.Close()

	sh, sp := hostPortOf(t, sched)
	cli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	if err := cli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "sem-1",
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

	postBatch := func(items []rpc.PassiveCheckRequest) (int, map[string]any) {
		raw, _ := json.Marshal(items)
		req, _ := http.NewRequest(http.MethodPost, recvSrv.URL+"/passive/batch", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(rpc.TokenHeader, tok)
		req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /passive/batch: %v", err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// 1. Concurrent /passive/batch requests must respect global MaxConcurrentForwards=4.
	var wg sync.WaitGroup
	var errCh = make(chan string, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			items := make([]rpc.PassiveCheckRequest, 6)
			for i := range items {
				items[i] = rpc.PassiveCheckRequest{HostName: "host-a", ServiceDesc: "S", ExitCode: 0, Output: "OK"}
			}
			code, body := postBatch(items)
			if code != http.StatusOK || body["accepted"] != float64(6) {
				errCh <- "unexpected batch result"
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
	if p := peak.Load(); p > maxConc {
		t.Fatalf("global semaphore breached: peak concurrent forwards=%d > max=%d", p, maxConc)
	}

	// 2. All-invalid batch returns HTTP 422 Unprocessable Entity with accepted=0 and error.
	code, body := postBatch([]rpc.PassiveCheckRequest{
		{HostName: "", ExitCode: 0, Output: "missing host"},
		{HostName: "host-a", ExitCode: 9, Output: "bad exit code"},
	})
	if code != http.StatusUnprocessableEntity || body["accepted"] != float64(0) || body["total"] != float64(2) || body["error"] == nil {
		t.Fatalf("expected 422 for all-invalid batch, got status=%d body=%+v", code, body)
	}

	// 3. All-failed upstream forwarding returns HTTP 502 Bad Gateway with accepted=0 and error.
	failAll.Store(true)
	code, body = postBatch([]rpc.PassiveCheckRequest{
		{HostName: "host-a", ServiceDesc: "CPU", ExitCode: 0, Output: "OK"},
		{HostName: "host-a", ServiceDesc: "Mem", ExitCode: 0, Output: "OK"},
	})
	if code != http.StatusBadGateway || body["accepted"] != float64(0) || body["total"] != float64(2) || body["error"] == nil {
		t.Fatalf("expected 502 when accepted==0 due to upstream failure, got status=%d body=%+v", code, body)
	}
}

func TestReceiver_Misdirected421EvictionAndRouteUpdate(t *testing.T) {
	const tok = "misdir-tok"

	var (
		schedAHits atomic.Int64
		schedBHits atomic.Int64
		schedB421  atomic.Bool
	)

	schedA := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		schedAHits.Add(1)
		rpc.WriteJSON(w, http.StatusMisdirectedRequest, map[string]string{"error": "host moved to another scheduler"})
	})))
	defer schedA.Close()

	schedB := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		schedBHits.Add(1)
		if schedB421.Load() {
			rpc.WriteJSON(w, http.StatusMisdirectedRequest, map[string]string{"error": "unknown host"})
			return
		}
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer schedB.Close()

	d, err := New(Options{
		Name:   "recv-421",
		Token:  tok,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	recvSrv := httptest.NewServer(d.Handler())
	defer recvSrv.Close()

	ah, ap := hostPortOf(t, schedA)
	bh, bp := hostPortOf(t, schedB)
	cli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	if err := cli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "h-421",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-a", Role: domain.RoleScheduler, Address: ah, Port: ap, Active: true},
				{Name: "sched-b", Role: domain.RoleScheduler, Address: bh, Port: bp, Active: true},
			},
			// Stale routes pointing host-a and host-c to sched-a even though sched-b owns them.
			HostRoutes: map[string]string{
				"host-a": schedA.URL,
				"host-c": schedA.URL,
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	// 1. SubmitPassive hits stale sched-a (421), evicts route, fails over to sched-b (200), updates cache.
	if err := d.SubmitPassive(context.Background(), rpc.PassiveCheckRequest{
		HostName: "host-a", ServiceDesc: "Disk", ExitCode: 0, Output: "OK",
	}); err != nil {
		t.Fatalf("expected 421 failover to succeed on sched-b, got err=%v", err)
	}
	if schedAHits.Load() != 1 || schedBHits.Load() != 1 {
		t.Fatalf("expected 1 hit on sched-a and 1 on sched-b, got a=%d b=%d", schedAHits.Load(), schedBHits.Load())
	}

	// 2. Subsequent SubmitPassive for host-a must go directly to sched-b (zero extra hits on sched-a).
	if err := d.SubmitPassive(context.Background(), rpc.PassiveCheckRequest{
		HostName: "host-a", ServiceDesc: "Disk", ExitCode: 0, Output: "OK2",
	}); err != nil {
		t.Fatalf("second SubmitPassive failed: %v", err)
	}
	if schedAHits.Load() != 1 || schedBHits.Load() != 2 {
		t.Fatalf("expected updated route to bypass sched-a, got a=%d b=%d", schedAHits.Load(), schedBHits.Load())
	}

	// 3. ForwardCommand also handles 421, evicts stale host-c route, and caches sched-b.
	if err := d.ForwardCommand(context.Background(), domain.ExternalCommand{
		Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectHost, HostName: "host-c", Author: "ops",
	}); err != nil {
		t.Fatalf("expected ForwardCommand 421 failover to succeed on sched-b, got err=%v", err)
	}
	if err := d.ForwardCommand(context.Background(), domain.ExternalCommand{
		Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectHost, HostName: "host-c", Author: "ops",
	}); err != nil {
		t.Fatalf("second ForwardCommand failed: %v", err)
	}
	if schedAHits.Load() != 2 || schedBHits.Load() != 4 {
		t.Fatalf("expected host-c cached on sched-b after 421, got a=%d b=%d", schedAHits.Load(), schedBHits.Load())
	}
	if d.Info().Stats.Errors != 0 {
		t.Fatalf("expected 0 errors when 421 failover succeeded, got %d", d.Info().Stats.Errors)
	}

	// 4. If ALL schedulers return 421, SubmitPassive and ForwardCommand MUST return an error (never blackhole).
	schedB421.Store(true)
	if err := d.SubmitPassive(context.Background(), rpc.PassiveCheckRequest{
		HostName: "host-a", ExitCode: 0, Output: "OK",
	}); err == nil {
		t.Fatal("expected error when all schedulers return 421 for SubmitPassive")
	}
	if err := d.ForwardCommand(context.Background(), domain.ExternalCommand{
		Kind: domain.CmdForceCheck, ObjectType: domain.ObjectHost, HostName: "host-c",
	}); err == nil {
		t.Fatal("expected error when all schedulers return 421 for ForwardCommand")
	}
	if d.Info().Stats.Errors != 2 {
		t.Fatalf("expected 2 errors when all schedulers returned 421, got %d", d.Info().Stats.Errors)
	}
}

func TestReceiver_NSCAStatsWiredIntoInfoNoDoubleCount(t *testing.T) {
	const tok = "nsca-stats-tok"
	const nscaPass = "stats-key"

	var failHost atomic.Bool
	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpc.PassiveCheckRequest
		_ = rpc.DecodeJSON(r, &req)
		if failHost.Load() && req.HostName == "host-fail" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer sched.Close()

	d, err := New(Options{
		Name:           "recv-nsca-stats",
		Token:          tok,
		NSCAAddr:       "127.0.0.1:0",
		NSCAPassword:   nscaPass,
		NSCAEncryption: nsca.EncryptNone,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	recvSrv := httptest.NewServer(d.Handler())
	defer recvSrv.Close()

	sh, sp := hostPortOf(t, sched)
	cli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 5 * time.Second, Role: string(domain.RoleArbiter)})
	if err := cli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "ns-1",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true},
			},
			HostRoutes: map[string]string{"host-ok": sched.URL, "host-fail": sched.URL},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && d.NSCAAddr() == "" {
		time.Sleep(15 * time.Millisecond)
	}
	addr := d.NSCAAddr()
	if addr == "" {
		cancel()
		t.Fatal("NSCA listener did not start")
	}

	// 1. Valid packet.
	validTS := time.Now().UTC().Truncate(time.Second)
	validPkt := nsca.Packet{
		HostName:     "host-ok",
		ServiceDesc:  "HTTP",
		ReturnCode:   0,
		PluginOutput: "OK",
		Timestamp:    validTS,
	}
	if err := nsca.Send(ctx, addr, nscaPass, nsca.EncryptNone, validPkt); err != nil {
		t.Fatalf("nsca.Send valid: %v", err)
	}

	// 2. Replay exact same packet (same timestamp + CRC + payload) -> Replayed++.
	if err := nsca.Send(ctx, addr, nscaPass, nsca.EncryptNone, validPkt); err != nil {
		t.Fatalf("nsca.Send replay: %v", err)
	}

	// 3. Stale timestamp packet -> StaleTimestamp++.
	if err := nsca.Send(ctx, addr, nscaPass, nsca.EncryptNone, nsca.Packet{
		HostName:     "host-ok",
		ReturnCode:   0,
		PluginOutput: "stale",
		Timestamp:    time.Now().UTC().Add(-10 * time.Minute),
	}); err != nil {
		t.Fatalf("nsca.Send stale: %v", err)
	}

	// 4. Corrupted CRC raw packet -> BadCRC++.
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial nsca: %v", err)
	}
	var initPkt [nsca.InitPacketSize]byte
	if _, err := io.ReadFull(conn, initPkt[:]); err != nil {
		_ = conn.Close()
		t.Fatalf("read init: %v", err)
	}
	rawPkt, err := nsca.MarshalDataPacket(nsca.Packet{
		HostName:     "host-ok",
		ReturnCode:   0,
		PluginOutput: "bad-crc",
		Timestamp:    time.Now().UTC(),
	})
	if err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	rawPkt[4] ^= 0xFF // corrupt CRC32
	_, _ = conn.Write(rawPkt[:])
	_ = conn.Close()

	// 5. Valid NSCA packet whose OnCheck fails upstream (HTTP 500) -> increments d.errors ONCE, must NOT double-count!
	failHost.Store(true)
	if err := nsca.Send(ctx, addr, nscaPass, nsca.EncryptNone, nsca.Packet{
		HostName:     "host-fail",
		ReturnCode:   2,
		PluginOutput: "CRIT",
		Timestamp:    time.Now().UTC(),
	}); err != nil {
		t.Fatalf("nsca.Send host-fail: %v", err)
	}

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ns, ok := d.NSCAStats()
		if ok && ns.Accepted == 1 && ns.Replayed == 1 && ns.StaleTimestamp == 1 && ns.BadCRC == 1 && d.errors.Load() == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	ns, ok := d.NSCAStats()
	if !ok {
		t.Fatal("expected NSCAStats() to return ok=true")
	}
	if ns.Accepted != 1 || ns.Replayed != 1 || ns.StaleTimestamp != 1 || ns.BadCRC != 1 {
		t.Fatalf("unexpected NSCA stats: %+v", ns)
	}
	info := d.Info()
	// Expected total errors = 1 (d.errors from OnCheck failure) + 1 (Replayed) + 1 (StaleTimestamp) + 1 (BadCRC) = 4.
	if info.Stats.PassiveReceived != 1 || info.Stats.Errors != 4 {
		t.Fatalf("expected PassiveReceived=1 and Errors=4 (no OnCheck double-count), got %+v (nsca=%+v)", info.Stats, ns)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("receiver Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("receiver shutdown timed out")
	}
}

func TestReceiver_AuthFailClosedAndLeaderEpochZeroRejected(t *testing.T) {
	const tok = "recv-acl-tok"
	d, err := New(Options{
		Name:   "recv-acl",
		Token:  tok,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	srv := httptest.NewServer(d.Handler())
	defer srv.Close()

	noRoleCli := rpc.NewClient(tok, 3*time.Second)
	if err := noRoleCli.PushConfig(context.Background(), srv.URL, rpc.PushConfigRequest{ConfigHash: "h1", Active: true, LeaderEpoch: 2}); !rpc.IsHTTPStatus(err, http.StatusForbidden) {
		t.Fatalf("expected 403 without X-Shinken-Role on /rpc/config, got %v", err)
	}
	if err := noRoleCli.SubmitPassive(context.Background(), srv.URL, rpc.PassiveCheckRequest{HostName: "h", ExitCode: 0}); !rpc.IsHTTPStatus(err, http.StatusForbidden) {
		t.Fatalf("expected 403 without X-Shinken-Role on /rpc/passive, got %v", err)
	}
	if err := noRoleCli.SendCommandRequest(context.Background(), srv.URL, rpc.CommandRequest{ExternalCommand: domain.ExternalCommand{Kind: domain.CmdForceCheck, HostName: "h"}}); !rpc.IsHTTPStatus(err, http.StatusForbidden) {
		t.Fatalf("expected 403 without X-Shinken-Role on /rpc/command, got %v", err)
	}

	arbCli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 3 * time.Second, Role: string(domain.RoleArbiter)})
	if err := arbCli.PushConfig(context.Background(), srv.URL, rpc.PushConfigRequest{
		ConfigHash:  "h1",
		Active:      true,
		LeaderEpoch: 2,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "s1", Role: domain.RoleScheduler, Address: "127.0.0.1", Port: 7771, Active: true, SchedulerEpoch: 9},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig with arbiter role failed: %v", err)
	}

	ping, err := arbCli.Ping(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if ping.LeaderEpoch != 2 || ping.SchedulerEpoch != 9 {
		t.Fatalf("expected LeaderEpoch=2 SchedulerEpoch=9 in ping, got %+v", ping)
	}

	if err := arbCli.PushConfig(context.Background(), srv.URL, rpc.PushConfigRequest{ConfigHash: "h2", Active: true, LeaderEpoch: 0}); !rpc.IsHTTPStatus(err, http.StatusConflict) {
		t.Fatalf("expected 409 for LeaderEpoch=0 once promoted, got %v", err)
	}
}

func TestReceiver_StandbyReturns503AndSkipsIngest(t *testing.T) {
	const tok = "recv-standby-tok"
	var schedHits atomic.Int64
	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		schedHits.Add(1)
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer sched.Close()

	cmdFile := filepath.Join(t.TempDir(), "shinken.cmd")
	d, err := New(Options{
		Name:        "recv-standby",
		Token:       tok,
		NSCAAddr:    "127.0.0.1:0",
		CommandFile: cmdFile,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	recvSrv := httptest.NewServer(d.Handler())
	defer recvSrv.Close()

	sh, sp := hostPortOf(t, sched)
	arbCli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 3 * time.Second, Role: string(domain.RoleArbiter)})
	if err := arbCli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "sb-1",
		Active:     false,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
			HostRoutes: map[string]string{"host-a": sched.URL},
		},
	}); err != nil {
		t.Fatalf("PushConfig standby: %v", err)
	}

	doPost := func(path, ct, body string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, recvSrv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", ct)
		req.Header.Set(rpc.TokenHeader, tok)
		req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	for _, tc := range []struct{ path, ct, body string }{
		{"/rpc/passive", "application/json", `{"host_name":"host-a","exit_code":0,"output":"OK"}`},
		{"/passive/check", "application/json", `{"host_name":"host-a","exit_code":0,"output":"OK"}`},
		{"/passive/batch", "application/json", `[{"host_name":"host-a","exit_code":0,"output":"OK"}]`},
		{"/rpc/command", "application/json", `{"kind":"force_check","host_name":"host-a"}`},
		{"/command/raw", "text/plain", "[1700000001] SCHEDULE_FORCED_HOST_CHECK;host-a"},
	} {
		if code := doPost(tc.path, tc.ct, tc.body); code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 on standby %s, got %d", tc.path, code)
		}
	}

	if err := os.WriteFile(cmdFile, []byte("[1700000001] SCHEDULE_FORCED_HOST_CHECK;host-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.pollCommandFile(context.Background(), cmdFile)
	if _, err := os.Stat(cmdFile); err != nil {
		t.Fatalf("expected standby pollCommandFile to leave spool file untouched, stat err=%v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- d.Run(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && d.NSCAAddr() == "" {
		time.Sleep(15 * time.Millisecond)
	}
	if err := nsca.Send(ctx, d.NSCAAddr(), "", nsca.EncryptNone, nsca.Packet{
		HostName: "host-a", ReturnCode: 0, PluginOutput: "OK", Timestamp: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("nsca.Send: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if schedHits.Load() != 0 {
		cancel()
		<-runDone
		t.Fatalf("expected standby receiver to skip all ingests, got %d scheduler hits", schedHits.Load())
	}
	cancel()
	<-runDone
}

func TestReceiver_ContactDowntimeSharedTargetID(t *testing.T) {
	const tok = "recv-dt-tok"
	var (
		mu   sync.Mutex
		reqs []rpc.CommandRequest
	)
	makeSched := func() *httptest.Server {
		return httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req rpc.CommandRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		})))
	}
	schedA := makeSched()
	defer schedA.Close()
	schedB := makeSched()
	defer schedB.Close()

	d, err := New(Options{Name: "recv-dt", Token: tok, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	recvSrv := httptest.NewServer(d.Handler())
	defer recvSrv.Close()

	ah, ap := hostPortOf(t, schedA)
	bh, bp := hostPortOf(t, schedB)
	arbCli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 3 * time.Second, Role: string(domain.RoleArbiter)})
	if err := arbCli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash:  "dt-1",
		Active:      true,
		LeaderEpoch: 4,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-a", Role: domain.RoleScheduler, Address: ah, Port: ap, Active: true, SchedulerEpoch: 11},
				{Name: "sched-b", Role: domain.RoleScheduler, Address: bh, Port: bp, Active: true, SchedulerEpoch: 12},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	if err := d.ForwardCommand(context.Background(), domain.ExternalCommand{
		Kind:        domain.CmdScheduleContactDowntime,
		ContactName: "oncall",
		Author:      "ops",
		Comment:     "planned maintenance",
	}); err != nil {
		t.Fatalf("ForwardCommand contact downtime: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 broadcast command requests, got %d", len(reqs))
	}
	if reqs[0].TargetID == "" || reqs[0].TargetID != reqs[1].TargetID {
		t.Fatalf("expected shared non-empty TargetID across schedulers, got %q and %q", reqs[0].TargetID, reqs[1].TargetID)
	}
	if reqs[0].LeaderEpoch != 4 || reqs[1].LeaderEpoch != 4 {
		t.Fatalf("expected LeaderEpoch=4 forwarded, got %d and %d", reqs[0].LeaderEpoch, reqs[1].LeaderEpoch)
	}
	epochs := map[int64]bool{reqs[0].SchedulerEpoch: true, reqs[1].SchedulerEpoch: true}
	if !epochs[11] || !epochs[12] {
		t.Fatalf("expected per-scheduler epochs 11 and 12 forwarded, got %+v", epochs)
	}
}

func TestReceiver_HostgroupDowntimeAndHostlessBroadcast(t *testing.T) {
	const tok = "recv-hg-tok"
	var (
		mu   sync.Mutex
		reqs []rpc.CommandRequest
	)
	makeSched := func(cancelStatus int) *httptest.Server {
		return httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req rpc.CommandRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()
			if req.Kind == domain.CmdCancelDowntime && cancelStatus != http.StatusOK {
				rpc.WriteJSON(w, cancelStatus, map[string]string{"error": "unknown downtime"})
				return
			}
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		})))
	}
	schedA := makeSched(http.StatusBadRequest)
	defer schedA.Close()
	schedB := makeSched(http.StatusOK)
	defer schedB.Close()

	d, err := New(Options{Name: "recv-hg", Token: tok, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	recvSrv := httptest.NewServer(d.Handler())
	defer recvSrv.Close()

	ah, ap := hostPortOf(t, schedA)
	bh, bp := hostPortOf(t, schedB)
	arbCli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 3 * time.Second, Role: string(domain.RoleArbiter)})
	if err := arbCli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash:  "hg-1",
		Active:      true,
		LeaderEpoch: 2,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-a", Role: domain.RoleScheduler, Address: ah, Port: ap, Active: true, SchedulerEpoch: 5},
				{Name: "sched-b", Role: domain.RoleScheduler, Address: bh, Port: bp, Active: true, SchedulerEpoch: 6},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	// Hostgroup downtime broadcasts with shared non-empty TargetID.
	if err := d.ForwardCommand(context.Background(), domain.ExternalCommand{
		Kind:      domain.CmdScheduleHostgroupDowntime,
		HostGroup: "web",
		Author:    "ops",
	}); err != nil {
		t.Fatalf("ForwardCommand hostgroup downtime: %v", err)
	}
	mu.Lock()
	if len(reqs) != 2 || reqs[0].TargetID == "" || reqs[0].TargetID != reqs[1].TargetID {
		t.Fatalf("expected 2 broadcasts with identical TargetID, got %+v", reqs)
	}
	reqs = nil
	mu.Unlock()

	// Hostless CmdCancelDowntime succeeds if owning scheduler returns 200 and non-owning returns 400.
	if err := d.ForwardCommand(context.Background(), domain.ExternalCommand{
		Kind:     domain.CmdCancelDowntime,
		TargetID: "dt-7",
	}); err != nil {
		t.Fatalf("ForwardCommand hostless cancel downtime: %v", err)
	}
	mu.Lock()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 cancel broadcasts, got %d", len(reqs))
	}
	reqs = nil
	mu.Unlock()

	// Hostless CmdDeleteComment broadcasts to all active schedulers.
	if err := d.ForwardCommand(context.Background(), domain.ExternalCommand{
		Kind:     domain.CmdDeleteComment,
		TargetID: "cmt-7",
	}); err != nil {
		t.Fatalf("ForwardCommand hostless delete comment: %v", err)
	}
	mu.Lock()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 delete comment broadcasts, got %d", len(reqs))
	}
	mu.Unlock()
}

func TestReceiver_CommandFileDeadLettersPermanentErrors(t *testing.T) {
	const tok = "recv-dl-tok"
	statusByHost := map[string]int{
		"h-400": http.StatusBadRequest,
		"h-404": http.StatusNotFound,
		"h-409": http.StatusConflict,
		"h-421": http.StatusMisdirectedRequest,
		"h-503": http.StatusServiceUnavailable,
	}
	sched := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpc.CommandRequest
		_ = rpc.DecodeJSON(r, &req)
		code := statusByHost[req.HostName]
		if code == 0 {
			code = http.StatusOK
		}
		rpc.WriteJSON(w, code, map[string]string{"error": req.HostName})
	})))
	defer sched.Close()

	d, err := New(Options{Name: "recv-dl", Token: tok, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	recvSrv := httptest.NewServer(d.Handler())
	defer recvSrv.Close()

	sh, sp := hostPortOf(t, sched)
	arbCli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 3 * time.Second, Role: string(domain.RoleArbiter)})
	if err := arbCli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "dl-1",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	cmdFile := filepath.Join(t.TempDir(), "shinken.cmd")
	lines := []string{
		"[1700000001] SCHEDULE_FORCED_HOST_CHECK;h-400",
		"[1700000002] SCHEDULE_FORCED_HOST_CHECK;h-404",
		"[1700000003] SCHEDULE_FORCED_HOST_CHECK;h-409",
		"[1700000004] SCHEDULE_FORCED_HOST_CHECK;h-421",
		"[1700000005] SCHEDULE_FORCED_HOST_CHECK;h-503",
	}
	if err := os.WriteFile(cmdFile, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.pollCommandFile(context.Background(), cmdFile)

	procPath := cmdFile + ".processing"
	rem, err := os.ReadFile(procPath)
	if err != nil {
		t.Fatalf("expected %s to retain 409/421/503 lines, err=%v", procPath, err)
	}
	remText := string(rem)
	for _, wantRetry := range []string{"h-409", "h-421", "h-503"} {
		if !strings.Contains(remText, wantRetry) {
			t.Fatalf("expected %s retained in %s for failover/transient retry, got %q", wantRetry, procPath, remText)
		}
	}
	for _, notRetry := range []string{"h-400", "h-404"} {
		if strings.Contains(remText, notRetry) {
			t.Fatalf("did NOT expect permanent error %s retained for retry, got %q", notRetry, remText)
		}
	}
	dl, err := os.ReadFile(procPath + ".deadletter")
	if err != nil {
		t.Fatalf("expected dead-letter file written, err=%v", err)
	}
	dlText := string(dl)
	for _, want := range []string{"h-400", "h-404"} {
		if !strings.Contains(dlText, want) {
			t.Fatalf("expected %s in dead-letter file, got %q", want, dlText)
		}
	}
	for _, notDL := range []string{"h-409", "h-421", "h-503"} {
		if strings.Contains(dlText, notDL) {
			t.Fatalf("did NOT expect retryable %s in dead-letter file, got %q", notDL, dlText)
		}
	}
}

func TestReceiver_InputValidationLimitsAnd503_409Failover(t *testing.T) {
	const tok = "recv-lim-tok"
	var (
		schedAStatus atomic.Int32
		schedBHit    atomic.Int64
		gotCmdReq    rpc.CommandRequest
		mu           sync.Mutex
	)
	schedAStatus.Store(http.StatusServiceUnavailable)

	schedA := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpc.WriteJSON(w, int(schedAStatus.Load()), map[string]string{"error": "failover"})
	})))
	defer schedA.Close()

	schedB := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		schedBHit.Add(1)
		if r.URL.Path == "/rpc/command" {
			var req rpc.CommandRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			gotCmdReq = req
			mu.Unlock()
		}
		rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))
	defer schedB.Close()

	d, err := New(Options{
		Name:             "recv-lim",
		Token:            tok,
		NSCAAddr:         "127.0.0.1:0",
		NSCAAllowedCIDRs: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")},
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("receiver.New: %v", err)
	}
	recvSrv := httptest.NewServer(d.Handler())
	defer recvSrv.Close()

	ah, ap := hostPortOf(t, schedA)
	bh, bp := hostPortOf(t, schedB)
	arbCli, _ := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Timeout: 3 * time.Second, Role: string(domain.RoleArbiter)})
	if err := arbCli.PushConfig(context.Background(), recvSrv.URL, rpc.PushConfigRequest{
		ConfigHash:  "lim-1",
		Active:      true,
		LeaderEpoch: 2,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-a", Role: domain.RoleScheduler, Address: ah, Port: ap, Active: true, SchedulerEpoch: 3},
				{Name: "sched-b", Role: domain.RoleScheduler, Address: bh, Port: bp, Active: true, SchedulerEpoch: 4},
			},
			HostRoutes: map[string]string{"h-503": schedA.URL, "h-409": schedA.URL},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	doPost := func(path, ct string, body []byte) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, recvSrv.URL+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", ct)
		req.Header.Set(rpc.TokenHeader, tok)
		req.Header.Set(rpc.RoleHeader, string(domain.RoleBroker))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	// 1. handlePassive validates host_name and exit_code -> 422.
	if code := doPost("/passive/check", "application/json", []byte(`{"host_name":"","exit_code":0}`)); code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for missing host_name in handlePassive, got %d", code)
	}
	if code := doPost("/passive/check", "application/json", []byte(`{"host_name":"h-503","exit_code":9}`)); code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for bad exit_code in handlePassive, got %d", code)
	}

	// 2. Oversized body (> 4 MiB) returns 413 on /rpc/command and /command/raw.
	oversizedJSON := append([]byte(`{"kind":"force_check","host_name":"`), bytes.Repeat([]byte("a"), (4<<20)+16)...)
	oversizedJSON = append(oversizedJSON, []byte(`"}`)...)
	if code := doPost("/rpc/command", "application/json", oversizedJSON); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized /rpc/command body, got %d", code)
	}
	oversizedRaw := bytes.Repeat([]byte("a"), (4<<20)+16)
	if code := doPost("/command/raw", "text/plain", oversizedRaw); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized /command/raw body, got %d", code)
	}

	// 3. > 500 lines rejected on /command/raw.
	var sb strings.Builder
	for i := 0; i < 501; i++ {
		sb.WriteString("[1700000001] SCHEDULE_FORCED_HOST_CHECK;h-503\n")
	}
	if code := doPost("/command/raw", "text/plain", []byte(sb.String())); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for 501 lines on /command/raw, got %d", code)
	}

	// 4. Failover on HTTP 503 (SubmitPassive) and HTTP 409 (handleCommand decoding rpc.CommandRequest).
	if err := d.SubmitPassive(context.Background(), rpc.PassiveCheckRequest{HostName: "h-503", ExitCode: 0, Output: "OK"}); err != nil {
		t.Fatalf("expected 503 failover to succeed on schedB, got %v", err)
	}
	schedAStatus.Store(http.StatusConflict)
	if code := doPost("/rpc/command", "application/json", []byte(`{"kind":"force_check","host_name":"h-409","leader_epoch":99,"scheduler_epoch":88}`)); code != http.StatusOK {
		t.Fatalf("expected 200 after 409 failover on /rpc/command, got %d", code)
	}
	mu.Lock()
	if gotCmdReq.LeaderEpoch != 99 || gotCmdReq.SchedulerEpoch != 4 {
		t.Fatalf("expected decoded LeaderEpoch=99 and refreshed alternate SchedulerEpoch=4, got %+v", gotCmdReq)
	}
	mu.Unlock()
	if schedBHit.Load() != 2 {
		t.Fatalf("expected 2 failover hits on schedB, got %d", schedBHit.Load())
	}

	// 5. NSCAAllowedCIDRs wired into nsca.Server: loopback rejected when only 192.0.2.0/24 allowed.
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- d.Run(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && d.NSCAAddr() == "" {
		time.Sleep(15 * time.Millisecond)
	}
	if err := nsca.Send(ctx, d.NSCAAddr(), "", nsca.EncryptNone, nsca.Packet{
		HostName: "h-503", ReturnCode: 0, PluginOutput: "OK", Timestamp: time.Now().UTC(),
	}); err == nil {
		cancel()
		<-runDone
		t.Fatal("expected NSCA loopback connection rejected by NSCAAllowedCIDRs=192.0.2.0/24")
	}
	cancel()
	<-runDone
}
