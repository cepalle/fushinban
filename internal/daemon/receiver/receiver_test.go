// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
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
