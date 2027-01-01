// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func mustNew(t *testing.T, opts Options) *Daemon {
	t.Helper()
	d, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return d
}

func newRoleClient(token string, role domain.DaemonRole) *rpc.Client {
	cli := rpc.NewClient(token, 5*time.Second)
	cli.SetRole(string(role))
	return cli
}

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

func TestBroker_BrokPollingPersistenceAndSSEFanout(t *testing.T) {
	const tok = "broker-secret"
	now := time.Now().UTC().Truncate(time.Second)

	initPayload, _ := json.Marshal(domain.InitialSyncPayload{
		SchedulerName: "sched-1",
		Hosts: []domain.HostStatus{
			{Name: "web-01", Alias: "Web 01", Address: "10.0.0.1", State: domain.HostUp, StateType: domain.StateHard, UpdatedAt: now},
		},
		Services: []domain.ServiceStatus{
			{HostName: "web-01", Description: "HTTP", State: domain.ServiceOK, StateType: domain.StateHard, UpdatedAt: now},
		},
	})
	svcDownPayload, _ := json.Marshal(domain.ServiceStatus{
		HostName:    "web-01",
		Description: "HTTP",
		State:       domain.ServiceCritical,
		StateType:   domain.StateHard,
		Output:      "CRITICAL - HTTP 503",
		IsProblem:   true,
		UpdatedAt:   now.Add(time.Second),
	})

	var (
		mu       sync.Mutex
		reqAfter []uint64
	)
	broks := []domain.Brok{
		{Seq: 1, Type: domain.BrokInitialSync, Timestamp: now, Source: "sched-1", Payload: initPayload},
		{Seq: 2, Type: domain.BrokServiceStatus, Timestamp: now.Add(time.Second), Source: "sched-1", Payload: svcDownPayload},
	}

	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rpc/broks" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
		mu.Lock()
		reqAfter = append(reqAfter, after)
		mu.Unlock()
		var out []domain.Brok
		for _, b := range broks {
			if b.Seq > after {
				out = append(out, b)
			}
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{Broks: out, LastSeq: 2})
	})))
	defer schedSrv.Close()

	st := memory.New()
	brk := mustNew(t, Options{
		Name:   "broker-1",
		Token:  tok,
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	sh, sp := hostPortOf(t, schedSrv)
	client := newRoleClient(tok, domain.RoleArbiter)
	if err := client.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "cfg-1",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp, Active: true},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	sub1, cancel1 := brk.Subscribe()
	defer cancel1()
	sub2, cancel2 := brk.Subscribe()
	cancel2() // Cancelled subscriber must be removed cleanly.

	// Verify cancelled subscriber channel is closed.
	if _, open := <-sub2; open {
		t.Fatal("expected cancelled subscriber channel to be closed")
	}

	brk.pollBroks(context.Background())

	// Second poll must advance cursor to after=2 and return no new broks.
	brk.pollBroks(context.Background())

	mu.Lock()
	if len(reqAfter) != 2 || reqAfter[0] != 0 || reqAfter[1] != 2 {
		t.Fatalf("unexpected brok cursor sequence: %v", reqAfter)
	}
	mu.Unlock()

	h, err := st.GetHost(context.Background(), "web-01")
	if err != nil || h.State != domain.HostUp {
		t.Fatalf("expected persisted web-01 UP, got %+v err=%v", h, err)
	}
	svc, err := st.GetService(context.Background(), "web-01", "HTTP")
	if err != nil || svc.State != domain.ServiceCritical || svc.Output != "CRITICAL - HTTP 503" {
		t.Fatalf("expected persisted web-01/HTTP CRITICAL, got %+v err=%v", svc, err)
	}

	var gotEvents []StreamEvent
	for range 2 {
		select {
		case ev := <-sub1:
			gotEvents = append(gotEvents, ev)
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for SSE StreamEvent")
		}
	}
	if gotEvents[0].Type != string(domain.BrokInitialSync) || gotEvents[1].Type != string(domain.BrokServiceStatus) {
		t.Fatalf("unexpected SSE event types: %+v", gotEvents)
	}
	if info := brk.Info(); info.Stats.BroksProcessed != 2 || info.Stats.Errors != 0 {
		t.Fatalf("unexpected broker stats: %+v", info.Stats)
	}
}

func TestBroker_RetentionRPC(t *testing.T) {
	const tok = "ret-token"
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	st := memory.New()
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-01", State: domain.HostDown, StateType: domain.StateHard,
		Output: "DOWN - packet loss", Acknowledged: true, InDowntime: true, DowntimeDepth: 1,
		ActiveChecksEnabled: true, NotificationsEnabled: true, UpdatedAt: now,
	})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "db-01", State: domain.HostUp, StateType: domain.StateHard, Output: "UP", UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "web-01", Description: "HTTP", State: domain.ServiceCritical, StateType: domain.StateHard,
		Output: "CRITICAL", UpdatedAt: now,
	})
	_ = st.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-1", ObjectType: domain.ObjectHost, HostName: "web-01", Author: "alice",
		Comment: "patching", StartTime: now.Add(-time.Minute), EndTime: now.Add(time.Hour), Active: true,
	})
	_ = st.UpsertAcknowledgement(ctx, domain.Acknowledgement{
		ID: "ack-1", ObjectType: domain.ObjectHost, HostName: "web-01", Author: "alice",
		Comment: "investigating", Active: true, CreatedAt: now,
	})
	_ = st.UpsertComment(ctx, domain.Comment{
		ID: "c-1", ObjectType: domain.ObjectHost, HostName: "web-01", Author: "alice",
		Content: "note", Persistent: true, CreatedAt: now,
	})

	brk := mustNew(t, Options{
		Name:   "broker-1",
		Token:  tok,
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	srv := httptest.NewServer(brk.Handler())
	defer srv.Close()

	// Wrong token rejected.
	badCli := newRoleClient("wrong", domain.RoleScheduler)
	if _, err := badCli.FetchRetention(ctx, srv.URL, rpc.RetentionRequest{SchedulerName: "sched-1", HostNames: []string{"web-01"}}); err == nil {
		t.Fatal("expected 401 for wrong RPC token on /rpc/retention")
	}

	// Valid token returns filtered retention snapshot for web-01 only.
	cli := newRoleClient(tok, domain.RoleScheduler)
	snap, err := cli.FetchRetention(ctx, srv.URL, rpc.RetentionRequest{
		SchedulerName: "sched-spare",
		HostNames:     []string{"web-01"},
	})
	if err != nil {
		t.Fatalf("FetchRetention: %v", err)
	}
	if snap.SchedulerName != "sched-spare" {
		t.Fatalf("expected SchedulerName sched-spare, got %q", snap.SchedulerName)
	}
	if len(snap.Hosts) != 1 || snap.Hosts[0].Name != "web-01" || snap.Hosts[0].State != domain.HostDown {
		t.Fatalf("unexpected retained hosts: %+v", snap.Hosts)
	}
	if len(snap.Services) != 1 || snap.Services[0].Description != "HTTP" {
		t.Fatalf("unexpected retained services: %+v", snap.Services)
	}
	if len(snap.Downtimes) != 1 || snap.Downtimes[0].ID != "dt-1" {
		t.Fatalf("unexpected retained downtimes: %+v", snap.Downtimes)
	}
	if len(snap.Acknowledgements) != 1 || snap.Acknowledgements[0].ID != "ack-1" {
		t.Fatalf("unexpected retained acks: %+v", snap.Acknowledgements)
	}
	if len(snap.Comments) != 1 || snap.Comments[0].ID != "c-1" {
		t.Fatalf("unexpected retained comments: %+v", snap.Comments)
	}
}

func TestBroker_CommandAndPassiveForwarding(t *testing.T) {
	const tok = "fwd-token"
	var (
		mu        sync.Mutex
		schedACmd []domain.ExternalCommand
		schedBCmd []domain.ExternalCommand
		recvPass  []rpc.PassiveCheckRequest
		schedAPas []rpc.PassiveCheckRequest
	)

	makeSched := func(cmds *[]domain.ExternalCommand, pass *[]rpc.PassiveCheckRequest) *httptest.Server {
		return httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/rpc/command":
				var c domain.ExternalCommand
				_ = rpc.DecodeJSON(r, &c)
				mu.Lock()
				*cmds = append(*cmds, c)
				mu.Unlock()
				rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
			case "/rpc/passive":
				var p rpc.PassiveCheckRequest
				_ = rpc.DecodeJSON(r, &p)
				mu.Lock()
				*pass = append(*pass, p)
				mu.Unlock()
				rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})))
	}

	schedA := makeSched(&schedACmd, &schedAPas)
	defer schedA.Close()
	schedB := makeSched(&schedBCmd, &schedAPas)
	defer schedB.Close()

	recvSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rpc/passive" {
			var p rpc.PassiveCheckRequest
			_ = rpc.DecodeJSON(r, &p)
			mu.Lock()
			recvPass = append(recvPass, p)
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})))
	defer recvSrv.Close()

	brk := mustNew(t, Options{
		Name:   "broker-1",
		Token:  tok,
		Store:  memory.New(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	ah, ap := hostPortOf(t, schedA)
	bh, bp := hostPortOf(t, schedB)
	rh, rp := hostPortOf(t, recvSrv)

	cli := newRoleClient(tok, domain.RoleArbiter)
	ctx := context.Background()
	if err := cli.PushConfig(ctx, brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "h1",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-a", Role: domain.RoleScheduler, Address: ah, Port: ap, Active: true},
				{Name: "sched-b", Role: domain.RoleScheduler, Address: bh, Port: bp, Active: true},
			},
			Receivers: []rpc.PeerEndpoint{
				{Name: "recv-1", Role: domain.RoleReceiver, Address: rh, Port: rp, Active: true},
			},
			HostRoutes: map[string]string{
				"host-a": schedA.URL,
				"host-b": schedB.URL,
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	if err := brk.SendCommand(ctx, domain.ExternalCommand{Kind: domain.CmdForceCheck, ObjectType: domain.ObjectHost, HostName: "host-a"}); err != nil {
		t.Fatalf("SendCommand host-a: %v", err)
	}
	if err := brk.SendCommand(ctx, domain.ExternalCommand{Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectHost, HostName: "host-b"}); err != nil {
		t.Fatalf("SendCommand host-b: %v", err)
	}
	if err := brk.SubmitPassive(ctx, rpc.PassiveCheckRequest{HostName: "host-a", ExitCode: 1, Output: "WARN"}); err != nil {
		t.Fatalf("SubmitPassive via receiver: %v", err)
	}

	mu.Lock()
	if len(schedACmd) != 1 || schedACmd[0].HostName != "host-a" {
		t.Fatalf("expected sched-a command for host-a, got %+v", schedACmd)
	}
	if len(schedBCmd) != 1 || schedBCmd[0].HostName != "host-b" {
		t.Fatalf("expected sched-b command for host-b, got %+v", schedBCmd)
	}
	if len(recvPass) != 1 || recvPass[0].HostName != "host-a" {
		t.Fatalf("expected passive routed via receiver, got %+v", recvPass)
	}
	mu.Unlock()

	// Without active receiver, passive falls back directly to owning scheduler.
	if err := cli.PushConfig(ctx, brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "h2",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{Name: "sched-a", Role: domain.RoleScheduler, Address: ah, Port: ap, Active: true}},
			HostRoutes: map[string]string{"host-a": schedA.URL},
		},
	}); err != nil {
		t.Fatalf("PushConfig without receiver: %v", err)
	}
	if err := brk.SubmitPassive(ctx, rpc.PassiveCheckRequest{HostName: "host-a", ExitCode: 0, Output: "OK"}); err != nil {
		t.Fatalf("SubmitPassive fallback to scheduler: %v", err)
	}
	mu.Lock()
	if len(schedAPas) != 1 || schedAPas[0].Output != "OK" {
		t.Fatalf("expected passive fallback to sched-a, got %+v", schedAPas)
	}
	mu.Unlock()
}

func TestBroker_UnknownHostReturnsNotFoundNot502(t *testing.T) {
	const tok = "nf-tok"
	ctx := context.Background()

	schedA := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpc.WriteJSON(w, http.StatusMisdirectedRequest, map[string]string{"error": "host not owned"})
	})))
	defer schedA.Close()
	schedB := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpc.WriteJSON(w, http.StatusMisdirectedRequest, map[string]string{"error": "host not owned"})
	})))
	defer schedB.Close()
	recv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpc.WriteJSON(w, http.StatusMisdirectedRequest, map[string]string{"error": "host not owned"})
	})))
	defer recv.Close()

	brk := mustNew(t, Options{
		Name:   "broker-nf",
		Token:  tok,
		Store:  memory.New(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	ah, ap := hostPortOf(t, schedA)
	bh, bp := hostPortOf(t, schedB)
	rh, rp := hostPortOf(t, recv)

	cli, err := rpc.NewClientWithOptions(rpc.ClientOptions{Token: tok, Role: string(domain.RoleArbiter)})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}
	if err := cli.PushConfig(ctx, brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "h-nf",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-a", Role: domain.RoleScheduler, Address: ah, Port: ap, Active: true},
				{Name: "sched-b", Role: domain.RoleScheduler, Address: bh, Port: bp, Active: true},
			},
			Receivers: []rpc.PeerEndpoint{
				{Name: "recv-1", Role: domain.RoleReceiver, Address: rh, Port: rp, Active: true},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	if err := brk.SubmitPassive(ctx, rpc.PassiveCheckRequest{HostName: "ghost-host", ExitCode: 0, Output: "OK"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("SubmitPassive unknown host = %v, want domain.ErrNotFound", err)
	}
	if err := brk.SendCommand(ctx, domain.ExternalCommand{Kind: domain.CmdForceCheck, ObjectType: domain.ObjectHost, HostName: "ghost-host"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("SendCommand unknown host = %v, want domain.ErrNotFound", err)
	}
}

func TestBroker_TopologyFallbackAndDiscoveryRules(t *testing.T) {
	const tok = "topo-tok"
	ctx := context.Background()

	arbSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/topology":
			rpc.WriteJSON(w, http.StatusOK, rpc.TopologySnapshot{
				ConfigHash: "hash-live",
				Source:     "demo",
				Realms:     []domain.Realm{{Name: "All", Default: true}},
				Daemons: []domain.DaemonInfo{
					{Name: "arbiter-1", Role: domain.RoleArbiter, Healthy: true, Active: true},
					{Name: "scheduler-1", Role: domain.RoleScheduler, Healthy: true, Active: true},
				},
				Counts: map[string]int{"hosts": 5, "services": 12},
			})
		case "/rpc/discovery-rules":
			rpc.WriteJSON(w, http.StatusOK, map[string]any{
				"rules": []domain.DiscoveryRule{
					{Name: "http-web", MatchesPorts: []int{80, 443}, HostTemplate: "linux-server"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})))

	st := memory.New()
	brk := mustNew(t, Options{
		Name:       "broker-1",
		Token:      tok,
		ArbiterURL: arbSrv.URL,
		Store:      st,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	// Live fetch from Arbiter.
	topo, err := brk.GetTopology(ctx)
	if err != nil || topo.ConfigHash != "hash-live" || len(topo.Daemons) != 2 {
		t.Fatalf("expected live topology from arbiter, got %+v err=%v", topo, err)
	}

	rules, err := brk.GetDiscoveryRules(ctx)
	if err != nil || len(rules) != 1 || rules[0].Name != "http-web" {
		t.Fatalf("expected discovery rules from arbiter, got %+v err=%v", rules, err)
	}

	// Persist topology & config snapshot into store via pollTopology.
	brk.pollTopology(ctx)

	// Shut down Arbiter -> GetTopology must fall back cleanly to Store.
	arbSrv.Close()
	fallback, err := brk.GetTopology(ctx)
	if err != nil {
		t.Fatalf("GetTopology fallback error: %v", err)
	}
	if fallback.ConfigHash != "hash-live" || fallback.Source != "demo" || len(fallback.Daemons) != 2 {
		t.Fatalf("unexpected fallback topology: %+v", fallback)
	}

	// Empty ArbiterURL returns nil, nil for GetDiscoveryRules.
	brkNoArb := mustNew(t, Options{Name: "broker-no-arb", Store: memory.New(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	emptyRules, err := brkNoArb.GetDiscoveryRules(ctx)
	if err != nil || emptyRules != nil {
		t.Fatalf("expected nil, nil when arbiter URL empty, got %v, %v", emptyRules, err)
	}
}

func TestBroker_BrokCursorResetsAfterSchedulerRestart(t *testing.T) {
	const tok = "reset-secret"
	now := time.Now().UTC().Truncate(time.Second)

	initV1, _ := json.Marshal(domain.InitialSyncPayload{
		SchedulerName: "sched-1",
		Hosts:         []domain.HostStatus{{Name: "web-01", State: domain.HostUp, Output: "v1", UpdatedAt: now}},
	})
	initV2, _ := json.Marshal(domain.InitialSyncPayload{
		SchedulerName: "sched-1",
		Hosts:         []domain.HostStatus{{Name: "web-01", State: domain.HostDown, Output: "v2-restarted", UpdatedAt: now.Add(time.Second)}},
	})
	updateV3, _ := json.Marshal(domain.HostStatus{
		Name: "web-01", State: domain.HostUp, Output: "v3-after-reset", SchedulerName: "sched-1", UpdatedAt: now.Add(2 * time.Second),
	})

	var (
		mu        sync.Mutex
		pollCount int
		seenAfter []uint64
	)
	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
		mu.Lock()
		pollCount++
		call := pollCount
		seenAfter = append(seenAfter, after)
		mu.Unlock()

		switch call {
		case 1:
			// Initial run reaches high sequence number 100 at epoch 1.
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
				Broks:          []domain.Brok{{Seq: 100, Type: domain.BrokInitialSync, Timestamp: now, Source: "sched-1", Payload: initV1}},
				LastSeq:        100,
				SchedulerEpoch: 1,
			})
		case 2:
			// Scheduler restarted (BootID -> epoch 2) with brokSeq=0 before config push -> empty Reset=true.
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{Reset: true, LastSeq: 0, SchedulerEpoch: 2})
		case 3:
			// Next poll gets fresh broks starting at seq 1..2 at epoch 2.
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
				Reset:          true,
				Broks:          []domain.Brok{{Seq: 2, Type: domain.BrokInitialSync, Timestamp: now.Add(time.Second), Source: "sched-1", Payload: initV2}},
				LastSeq:        2,
				SchedulerEpoch: 2,
			})
		case 4:
			// Subsequent incremental brok after cursor reset to 2 at epoch 2.
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
				Broks:          []domain.Brok{{Seq: 3, Type: domain.BrokHostStatus, Timestamp: now.Add(2 * time.Second), Source: "sched-1", Payload: updateV3}},
				LastSeq:        3,
				SchedulerEpoch: 2,
			})
		default:
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{LastSeq: 3, SchedulerEpoch: 2})
		}
	})))
	defer schedSrv.Close()

	st := memory.New()
	brk := mustNew(t, Options{
		Name:   "broker-1",
		Token:  tok,
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	sh, sp := hostPortOf(t, schedSrv)
	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(context.Background(), brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "cfg-reset",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	ctx := context.Background()
	brk.pollBroks(ctx) // poll 1: after=0 -> lastSeq=100
	brk.pollBroks(ctx) // poll 2: after=100 -> Reset=true, LastSeq=0 -> lastSeq=0
	brk.pollBroks(ctx) // poll 3: after=0 -> Reset=true, LastSeq=2 -> lastSeq=2
	brk.pollBroks(ctx) // poll 4: after=2 -> Seq=3 -> lastSeq=3

	mu.Lock()
	wantAfter := []uint64{0, 100, 0, 2}
	if len(seenAfter) != len(wantAfter) {
		t.Fatalf("expected %d polls, got %v", len(wantAfter), seenAfter)
	}
	for i := range wantAfter {
		if seenAfter[i] != wantAfter[i] {
			t.Fatalf("poll %d: expected after=%d, got %d (all=%v)", i+1, wantAfter[i], seenAfter[i], seenAfter)
		}
	}
	mu.Unlock()

	h, err := st.GetHost(ctx, "web-01")
	if err != nil || h.Output != "v3-after-reset" {
		t.Fatalf("expected web-01 updated to v3-after-reset after scheduler restart, got %+v err=%v", h, err)
	}
}

func TestBroker_MultiBrokerEventBusSSEFanout(t *testing.T) {
	const tok = "eb-secret"
	now := time.Now().UTC().Truncate(time.Second)

	hostPayload, _ := json.Marshal(domain.HostStatus{
		Name:      "web-01",
		State:     domain.HostDown,
		StateType: domain.StateHard,
		Output:    "DOWN - cross broker event",
		UpdatedAt: now,
	})
	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseUint(r.URL.Query().Get("after"), 10, 64)
		if after == 0 {
			rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{
				Broks:   []domain.Brok{{Seq: 1, Type: domain.BrokHostStatus, Timestamp: now, Source: "sched-1", Payload: hostPayload}},
				LastSeq: 1,
			})
			return
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.BrokBatchResponse{LastSeq: 1})
	})))
	defer schedSrv.Close()

	// Shared store acts as the PostgreSQL LISTEN/NOTIFY EventBus between broker-1 and broker-2.
	st := memory.New()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	brk1 := mustNew(t, Options{Name: "broker-1", Token: tok, Store: st, RetentionInterval: -1, Logger: discard})
	brk2 := mustNew(t, Options{Name: "broker-2", Token: tok, Store: st, RetentionInterval: -1, Logger: discard})

	brk1Srv := httptest.NewServer(brk1.Handler())
	defer brk1Srv.Close()
	sh, sp := hostPortOf(t, schedSrv)
	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(context.Background(), brk1Srv.URL, rpc.PushConfigRequest{
		ConfigHash: "cfg-eb",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done1 := make(chan error, 1)
	done2 := make(chan error, 1)
	go func() { done1 <- brk1.Run(ctx) }()
	go func() { done2 <- brk2.Run(ctx) }()

	// Give SubscribeEvents goroutines a moment to register.
	time.Sleep(50 * time.Millisecond)

	sub1, cancel1 := brk1.Subscribe()
	defer cancel1()
	sub2, cancel2 := brk2.Subscribe()
	defer cancel2()

	brk1.pollBroks(ctx)

	// Broker-1 subscriber must receive the event locally (and NOT a duplicate echo from EventBus).
	select {
	case ev := <-sub1:
		if ev.Type != string(domain.BrokHostStatus) || ev.Source != "sched-1" {
			t.Fatalf("unexpected broker-1 event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for broker-1 SSE event")
	}

	// Broker-2 subscriber must receive the exact event fanned out over EventBus!
	select {
	case ev := <-sub2:
		if ev.Type != string(domain.BrokHostStatus) || ev.Source != "sched-1" {
			t.Fatalf("unexpected broker-2 fanned-out event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cross-broker EventBus SSE event on broker-2")
	}

	// Confirm broker-1 did NOT echo its own event back to sub1.
	select {
	case dup := <-sub1:
		t.Fatalf("unexpected duplicate self-echo event on broker-1: %+v", dup)
	case <-time.After(150 * time.Millisecond):
	}

	cancel()
	<-done1
	<-done2
}

func TestBroker_ArbiterFailoverConfigProxyAndGlobalCommand(t *testing.T) {
	const tok = "ha-arb-tok"
	ctx := context.Background()

	makeArb := func(name string, hash string) *httptest.Server {
		return httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/rpc/ping":
				rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
					Info:       domain.DaemonInfo{Name: name, Role: domain.RoleArbiter, Active: true, Healthy: true},
					ConfigHash: hash,
				})
			case "/rpc/topology":
				rpc.WriteJSON(w, http.StatusOK, rpc.TopologySnapshot{
					ConfigHash: hash,
					Source:     name,
					Daemons:    []domain.DaemonInfo{{Name: name, Role: domain.RoleArbiter, Active: true, Healthy: true}},
				})
			case "/rpc/files":
				switch r.Method {
				case http.MethodGet:
					if p := r.URL.Query().Get("path"); p != "" {
						rpc.WriteJSON(w, http.StatusOK, domain.ConfigFileEntry{Path: p, Content: "# from " + name, SHA256: "abc"})
						return
					}
					rpc.WriteJSON(w, http.StatusOK, rpc.ConfigFilesResponse{
						Files: []domain.ConfigFileEntry{{Path: "hosts.cfg", SHA256: "abc", Size: 12}},
					})
				case http.MethodPut:
					var req rpc.SaveConfigFileRequest
					_ = rpc.DecodeJSON(r, &req)
					rpc.WriteJSON(w, http.StatusOK, rpc.SaveConfigFileResponse{
						OK: true, Path: req.Path, SHA256: "def", PreviousContent: "# old", ConfigHash: hash, Message: "saved on " + name,
					})
				case http.MethodDelete:
					rpc.WriteJSON(w, http.StatusOK, rpc.ReloadResponse{OK: true, ConfigHash: hash, Message: "deleted on " + name})
				}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})))
	}

	arbPrimary := makeArb("arbiter-1", "hash-primary")
	arbSpare := makeArb("arbiter-spare", "hash-spare")
	defer arbSpare.Close()

	// Two active schedulers to test the broadcast of commands.
	var (
		mu      sync.Mutex
		gotIDs  []string
		gotCmds []domain.ExternalCommand
	)
	makeSched := func(cancelStatus int) *httptest.Server {
		return httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/rpc/command" {
				var cmd domain.ExternalCommand
				_ = rpc.DecodeJSON(r, &cmd)
				mu.Lock()
				gotIDs = append(gotIDs, cmd.TargetID)
				gotCmds = append(gotCmds, cmd)
				mu.Unlock()
				if cmd.Kind == domain.CmdCancelDowntime && cancelStatus != http.StatusOK {
					rpc.WriteJSON(w, cancelStatus, map[string]string{"error": "unknown downtime"})
					return
				}
				rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		})))
	}
	sched1 := makeSched(http.StatusNotFound)
	defer sched1.Close()
	sched2 := makeSched(http.StatusOK)
	defer sched2.Close()

	brk := mustNew(t, Options{
		Name:        "broker-ha",
		Token:       tok,
		ArbiterURL:  arbPrimary.URL,
		ArbiterURLs: []string{arbPrimary.URL, arbSpare.URL},
		Store:       memory.New(),
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	s1h, s1p := hostPortOf(t, sched1)
	s2h, s2p := hostPortOf(t, sched2)
	cli := newRoleClient(tok, domain.RoleArbiter)
	if err := cli.PushConfig(ctx, brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "h1",
		Active:     true,
		Peers: rpc.PeerDirectory{
			ArbiterURL: arbPrimary.URL,
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-1", Role: domain.RoleScheduler, Address: s1h, Port: s1p, Active: true},
				{Name: "sched-2", Role: domain.RoleScheduler, Address: s2h, Port: s2p, Active: true},
			},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	// 1. Primary healthy -> requests hit arbiter-1.
	topo, err := brk.GetTopology(ctx)
	if err != nil || topo.ConfigHash != "hash-primary" {
		t.Fatalf("expected primary topology, got %+v err=%v", topo, err)
	}
	files, err := brk.ListConfigFiles(ctx)
	if err != nil || len(files) != 1 || files[0].Path != "hosts.cfg" {
		t.Fatalf("ListConfigFiles: %+v err=%v", files, err)
	}
	entry, err := brk.GetConfigFile(ctx, "hosts.cfg")
	if err != nil || entry.Content != "# from arbiter-1" {
		t.Fatalf("GetConfigFile: %+v err=%v", entry, err)
	}
	saveResp, err := brk.SaveConfigFile(ctx, rpc.SaveConfigFileRequest{Path: "hosts.cfg", Content: "# new"})
	if err != nil || !saveResp.OK || saveResp.Message != "saved on arbiter-1" {
		t.Fatalf("SaveConfigFile: %+v err=%v", saveResp, err)
	}
	if err := brk.DeleteConfigFile(ctx, "extra.cfg"); err != nil {
		t.Fatalf("DeleteConfigFile: %v", err)
	}

	// 2. Stop primary Arbiter -> Broker automatically fails over to arbiter-spare!
	arbPrimary.Close()
	topo, err = brk.GetTopology(ctx)
	if err != nil || topo.ConfigHash != "hash-spare" {
		t.Fatalf("expected automatic failover to spare arbiter, got %+v err=%v", topo, err)
	}
	entry, err = brk.GetConfigFile(ctx, "hosts.cfg")
	if err != nil || entry.Content != "# from arbiter-spare" {
		t.Fatalf("expected GetConfigFile served by spare arbiter, got %+v err=%v", entry, err)
	}

	// 3. SendCommand broadcasts CmdScheduleContactDowntime to all active schedulers with shared ID.
	now := time.Now().UTC()
	end := now.Add(time.Hour)
	if err := brk.SendCommand(ctx, domain.ExternalCommand{
		Kind:        domain.CmdScheduleContactDowntime,
		ContactName: "oncall-sre",
		Author:      "admin",
		StartTime:   &now,
		EndTime:     &end,
	}); err != nil {
		t.Fatalf("SendCommand contact downtime: %v", err)
	}
	mu.Lock()
	if len(gotIDs) != 2 || gotIDs[0] == "" || gotIDs[0] != gotIDs[1] {
		t.Fatalf("expected both active schedulers to receive identical contact downtime ID, got %v", gotIDs)
	}
	gotIDs = nil
	gotCmds = nil
	mu.Unlock()

	// 4. SendCommand broadcasts CmdScheduleHostgroupDowntime with shared TargetID.
	if err := brk.SendCommand(ctx, domain.ExternalCommand{
		Kind:      domain.CmdScheduleHostgroupDowntime,
		HostGroup: "web",
		Author:    "admin",
		StartTime: &now,
		EndTime:   &end,
	}); err != nil {
		t.Fatalf("SendCommand hostgroup downtime: %v", err)
	}
	mu.Lock()
	if len(gotIDs) != 2 || gotIDs[0] == "" || gotIDs[0] != gotIDs[1] {
		t.Fatalf("expected both schedulers to receive identical hostgroup downtime TargetID, got %v", gotIDs)
	}
	gotCmds = nil
	mu.Unlock()

	// 5. Hostless CmdCancelDowntime succeeds when one scheduler owns it (200) and another does not know it (404).
	if err := brk.SendCommand(ctx, domain.ExternalCommand{
		Kind:     domain.CmdCancelDowntime,
		TargetID: "dt-42",
	}); err != nil {
		t.Fatalf("SendCommand hostless cancel downtime: %v", err)
	}
	mu.Lock()
	if len(gotCmds) != 2 {
		t.Fatalf("expected hostless CmdCancelDowntime broadcast to 2 schedulers, got %d", len(gotCmds))
	}
	gotCmds = nil
	mu.Unlock()

	// 6. Hostless CmdDeleteComment broadcasts to all active schedulers.
	if err := brk.SendCommand(ctx, domain.ExternalCommand{
		Kind:     domain.CmdDeleteComment,
		TargetID: "cmt-99",
	}); err != nil {
		t.Fatalf("SendCommand hostless delete comment: %v", err)
	}
	mu.Lock()
	if len(gotCmds) != 2 {
		t.Fatalf("expected hostless CmdDeleteComment broadcast to 2 schedulers, got %d", len(gotCmds))
	}
	mu.Unlock()
}

type fakeDictStore struct {
	store.Store
	dicts []outputcodec.Dictionary
}

func (f *fakeDictStore) SaveOutputDictionary(_ context.Context, d outputcodec.Dictionary) error {
	f.dicts = append(f.dicts, d)
	return nil
}

func (f *fakeDictStore) GetOutputDictionary(_ context.Context, id int32) (*outputcodec.Dictionary, error) {
	for i := range f.dicts {
		if f.dicts[i].ID == id {
			cp := f.dicts[i]
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (f *fakeDictStore) ListOutputDictionaries(_ context.Context) ([]outputcodec.Dictionary, error) {
	out := make([]outputcodec.Dictionary, len(f.dicts))
	copy(out, f.dicts)
	return out, nil
}

func (f *fakeDictStore) TouchOutputDictionary(_ context.Context, _ int32) error { return nil }

func (f *fakeDictStore) DeleteOutputDictionary(_ context.Context, id int32) error {
	for i := range f.dicts {
		if f.dicts[i].ID == id {
			f.dicts = append(f.dicts[:i], f.dicts[i+1:]...)
			return nil
		}
	}
	return store.ErrNotFound
}

type plainStoreWrapper struct {
	store.Store
}

func TestBroker_RetentionGzipAndOutputDictsRPC(t *testing.T) {
	const tok = "dict-rpc-tok"
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	longOut := strings.Repeat("line=ok detail=steady_state latency=1.2ms\n", 300)

	mem := memory.New()
	_ = mem.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-01", State: domain.HostUp, StateType: domain.StateHard,
		Output: "UP", LongOutput: longOut, UpdatedAt: now,
	})

	// 1. Store without OutputDictionaryStore returns empty non-nil slice.
	brkPlain := mustNew(t, Options{
		Name:   "broker-plain",
		Token:  tok,
		Store:  plainStoreWrapper{Store: mem},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	plainSrv := httptest.NewServer(brkPlain.Handler())
	defer plainSrv.Close()

	schedCli := newRoleClient(tok, domain.RoleScheduler)
	respPlain, err := schedCli.FetchOutputDictionaries(ctx, plainSrv.URL)
	if err != nil {
		t.Fatalf("FetchOutputDictionaries plain: %v", err)
	}
	if respPlain.Dictionaries == nil || len(respPlain.Dictionaries) != 0 {
		t.Fatalf("expected non-nil empty dictionary slice, got %#v", respPlain.Dictionaries)
	}

	// 2. Store implementing OutputDictionaryStore serves dicts with role auth + gzip on /rpc/retention.
	dictBytes := bytes.Repeat([]byte("shared-template-bytes-0123456789\n"), 200)
	ds := &fakeDictStore{
		Store: mem,
		dicts: []outputcodec.Dictionary{{
			ID:            42000,
			FamilyKey:     "cmd:check_app",
			Kind:          outputcodec.DictKindRaw,
			ContentSHA256: outputcodec.SHA256Hex(string(dictBytes)),
			Bytes:         dictBytes,
			SampleCount:   24,
			CreatedAt:     now,
			LastUsedAt:    now,
		}},
	}
	brk := mustNew(t, Options{
		Name:   "broker-dict",
		Token:  tok,
		Store:  ds,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	srv := httptest.NewServer(brk.Handler())
	defer srv.Close()

	// Poller role must be forbidden (403).
	pollerCli := newRoleClient(tok, domain.RolePoller)
	if _, err := pollerCli.FetchOutputDictionaries(ctx, srv.URL); rpc.HTTPStatusCode(err) != http.StatusForbidden {
		t.Fatalf("expected 403 for poller on /rpc/output-dicts, got %v", err)
	}

	// Scheduler and Broker roles are allowed.
	for _, role := range []domain.DaemonRole{domain.RoleScheduler, domain.RoleBroker} {
		cli := newRoleClient(tok, role)
		out, err := cli.FetchOutputDictionaries(ctx, srv.URL)
		if err != nil {
			t.Fatalf("FetchOutputDictionaries as %s: %v", role, err)
		}
		if len(out.Dictionaries) != 1 || out.Dictionaries[0].ID != 42000 || out.Dictionaries[0].FamilyKey != "cmd:check_app" {
			t.Fatalf("unexpected dicts for %s: %+v", role, out.Dictionaries)
		}
	}

	// /rpc/retention negotiates gzip when Accept-Encoding: gzip is advertised.
	bodyBytes, _ := json.Marshal(rpc.RetentionRequest{SchedulerName: "sched-1", HostNames: []string{"web-01"}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/rpc/retention", bytes.NewReader(bodyBytes))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(rpc.TokenHeader, tok)
	req.Header.Set(rpc.RoleHeader, string(domain.RoleScheduler))
	req.Header.Set("Accept-Encoding", "gzip")
	httpResp, err := (&http.Transport{}).RoundTrip(req)
	if err != nil {
		t.Fatalf("raw retention request: %v", err)
	}
	defer httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /rpc/retention, got %d", httpResp.StatusCode)
	}
	if !strings.EqualFold(httpResp.Header.Get("Content-Encoding"), "gzip") {
		t.Fatalf("expected Content-Encoding: gzip on large /rpc/retention response, got %q", httpResp.Header.Get("Content-Encoding"))
	}
	gz, err := gzip.NewReader(httpResp.Body)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gz.Close()
	var snap domain.RetentionSnapshot
	if err := json.NewDecoder(gz).Decode(&snap); err != nil {
		t.Fatalf("decode gzipped retention: %v", err)
	}
	if len(snap.Hosts) != 1 || snap.Hosts[0].LongOutput != longOut {
		t.Fatalf("gzipped retention host LongOutput mismatch (len=%d want=%d)", len(snap.Hosts[0].LongOutput), len(longOut))
	}

	// 3. active_only, realm isolation, dict_id lookup, and ETag/304 behavior.
	ds.dicts = append(ds.dicts,
		outputcodec.Dictionary{
			ID:            42001,
			FamilyKey:     "cmd:check_app",
			Kind:          outputcodec.DictKindRaw,
			ContentSHA256: outputcodec.SHA256Hex("newer-" + string(dictBytes)),
			Bytes:         dictBytes,
			SampleCount:   30,
			CreatedAt:     now.Add(time.Minute),
			LastUsedAt:    now.Add(time.Minute),
		},
		outputcodec.Dictionary{
			ID:            43000,
			FamilyKey:     "r:eu:cmd:check_app",
			Kind:          outputcodec.DictKindRaw,
			ContentSHA256: outputcodec.SHA256Hex("eu-" + string(dictBytes)),
			Bytes:         dictBytes,
			SampleCount:   12,
			CreatedAt:     now,
			LastUsedAt:    now,
		},
	)
	activeResp, etag1, notMod1, err := schedCli.FetchOutputDictionariesWithOptions(ctx, srv.URL, "All", true, "")
	if err != nil || notMod1 || etag1 == "" {
		t.Fatalf("active_only fetch failed: err=%v notMod=%v etag=%q", err, notMod1, etag1)
	}
	if len(activeResp.Dictionaries) != 2 {
		t.Fatalf("expected 2 active dicts (global + eu), got %+v", activeResp.Dictionaries)
	}
	var sawNewest bool
	for _, d := range activeResp.Dictionaries {
		if d.ID == 42001 {
			sawNewest = true
		}
		if d.ID == 42000 {
			t.Fatalf("stale dict 42000 must be omitted when active_only=true")
		}
	}
	if !sawNewest {
		t.Fatalf("expected newest dict 42001 in active_only response: %+v", activeResp.Dictionaries)
	}
	_, _, notMod2, err := schedCli.FetchOutputDictionariesWithOptions(ctx, srv.URL, "All", true, etag1)
	if err != nil || !notMod2 {
		t.Fatalf("expected HTTP 304 for matching ETag, got notMod=%v err=%v", notMod2, err)
	}
	// Changing dict ID with identical family/sha/kind MUST change ETag.
	ds.dicts[1].ID = 42002
	_, etag2, notMod3, err := schedCli.FetchOutputDictionariesWithOptions(ctx, srv.URL, "All", true, etag1)
	if err != nil || notMod3 || etag2 == "" || etag2 == etag1 {
		t.Fatalf("expected ETag change when dict.ID changes: etag1=%q etag2=%q notMod=%v err=%v", etag1, etag2, notMod3, err)
	}
	euResp, _, _, err := schedCli.FetchOutputDictionariesWithOptions(ctx, srv.URL, "EU", false, "")
	if err != nil || len(euResp.Dictionaries) != 1 || euResp.Dictionaries[0].ID != 43000 {
		t.Fatalf("realm EU isolation failed: resp=%+v err=%v", euResp.Dictionaries, err)
	}
	byID, err := schedCli.FetchOutputDictionaryByID(ctx, srv.URL, "EU", 43000)
	if err != nil || byID.ID != 43000 {
		t.Fatalf("FetchOutputDictionaryByID(EU, 43000): got %+v err=%v", byID, err)
	}
	if _, err := schedCli.FetchOutputDictionaryByID(ctx, srv.URL, "EU", 42000); err == nil {
		t.Fatal("expected cross-realm dict_id lookup to fail")
	}
	if _, err := schedCli.FetchOutputDictionaryByID(ctx, srv.URL, "", 99999); err == nil {
		t.Fatal("expected missing dict_id lookup to fail")
	}
	badReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/rpc/output-dicts?dict_id=abc", nil)
	badReq.Header.Set(rpc.TokenHeader, tok)
	badReq.Header.Set(rpc.RoleHeader, string(domain.RoleScheduler))
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid dict_id, got %d", badResp.StatusCode)
	}
}
