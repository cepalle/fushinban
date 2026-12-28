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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

func TestReceiver_RoutingPassiveBatchAndCommands(t *testing.T) {
	const tok = "recv-secret"

	type capture struct {
		mu       sync.Mutex
		passives []rpc.PassiveCheckRequest
		commands []domain.ExternalCommand
	}
	capA := &capture{}
	capB := &capture{}

	makeSched := func(c *capture) *httptest.Server {
		return httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

	d := New(Options{
		Name:    "receiver-1",
		Realm:   "All",
		Address: "127.0.0.1",
		Port:    7773,
		Token:   tok,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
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
	cli := rpc.NewClient(tok, 5*time.Second)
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
	capA.mu.Unlock()

	capB.mu.Lock()
	if len(capB.passives) != 1 || capB.passives[0].HostName != "host-b" || len(capB.commands) != 1 || capB.commands[0].Kind != domain.CmdAcknowledge {
		t.Fatalf("unexpected sched-b captures: passives=%+v commands=%+v", capB.passives, capB.commands)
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
	d := New(Options{
		Name:           "receiver-nsca",
		Token:          tok,
		NSCAAddr:       "127.0.0.1:0",
		NSCAPassword:   nscaPass,
		NSCAEncryption: nsca.EncryptXOR,
		CommandFile:    cmdFile,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	recvSrv := httptest.NewServer(d.Handler())
	defer recvSrv.Close()

	ah, ap := hostPortOf(t, schedA)
	bh, bp := hostPortOf(t, schedB)
	cli := rpc.NewClient(tok, 5*time.Second)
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
