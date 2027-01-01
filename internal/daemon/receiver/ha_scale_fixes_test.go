// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func pushReceiverConfig(t *testing.T, d *Daemon, req rpc.PushConfigRequest) {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	httpReq := httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader(raw))
	rec := httptest.NewRecorder()
	d.handlePushConfig(rec, httpReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("handlePushConfig HTTP %d: %s", rec.Code, rec.Body.String())
	}
}

func TestReceiver_SendToArbiterFailsOverOnDeadPrimaryConnectionRefused(t *testing.T) {
	deadPrimary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadHost, deadPort := hostPortOf(t, deadPrimary)
	deadPrimary.Close() // closed listener => transport/connection-refused error (HTTPStatusCode == 0)

	var spareHits atomic.Int32
	spareArb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rpc/command" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		spareHits.Add(1)
		rpc.WriteOK(w)
	}))
	defer spareArb.Close()
	spareHost, sparePort := hostPortOf(t, spareArb)

	sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpc.WriteOK(w)
	}))
	defer sched.Close()
	schedHost, schedPort := hostPortOf(t, sched)

	d, err := New(Options{
		Name:   "recv-arb-failover",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	pushReceiverConfig(t, d, rpc.PushConfigRequest{
		ConfigHash: "cfg-1",
		Active:     true,
		Peers: rpc.PeerDirectory{
			ArbiterURL: deadPrimary.URL,
			Arbiters: []rpc.PeerEndpoint{
				{Name: "arb-1", Role: domain.RoleArbiter, Address: deadHost, Port: deadPort, Active: true},
				{Name: "arb-2", Role: domain.RoleArbiter, Address: spareHost, Port: sparePort, Active: false},
			},
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: schedHost, Port: schedPort, Active: true},
			},
		},
	})

	// Program-scoped command routes through sendToArbiter and must fail over from dead primary to spare.
	if err := d.ForwardCommand(context.Background(), domain.ExternalCommand{
		Kind:  domain.CmdRestartProgram,
		Scope: domain.ScopeProgram,
	}); err != nil {
		t.Fatalf("ForwardCommand failed to fail over to spare Arbiter: %v", err)
	}
	if spareHits.Load() != 1 {
		t.Fatalf("expected 1 hit on spare Arbiter, got %d", spareHits.Load())
	}
}

func TestReceiver_SubmitPassiveAndForwardCommandFailOverOnDeadScheduler(t *testing.T) {
	deadSched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadHost, deadPort := hostPortOf(t, deadSched)
	deadSched.Close()

	var passiveHits, cmdHits atomic.Int32
	liveSched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/passive":
			passiveHits.Add(1)
			rpc.WriteOK(w)
		case "/rpc/command":
			cmdHits.Add(1)
			rpc.WriteOK(w)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer liveSched.Close()
	liveHost, livePort := hostPortOf(t, liveSched)

	d, err := New(Options{
		Name:   "recv-sched-failover",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	pushReceiverConfig(t, d, rpc.PushConfigRequest{
		ConfigHash: "cfg-2",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: deadHost, Port: deadPort, Active: true},
				{Name: "sched-2", Role: domain.RoleScheduler, Realm: "All", Address: liveHost, Port: livePort, Active: true},
			},
			// Point host explicitly at dead sched-1 first so both paths must fail over to sched-2.
			HostRoutes: map[string]string{"h1": deadSched.URL},
		},
	})

	if err := d.SubmitPassive(context.Background(), rpc.PassiveCheckRequest{
		HostName: "h1", ExitCode: 0, Output: "OK",
	}); err != nil {
		t.Fatalf("SubmitPassive failed to fail over from dead scheduler: %v", err)
	}
	if passiveHits.Load() != 1 {
		t.Fatalf("expected 1 passive hit on live scheduler, got %d", passiveHits.Load())
	}

	// Reset host route back to dead sched-1 to also verify ForwardCommand fails over independently.
	pushReceiverConfig(t, d, rpc.PushConfigRequest{
		ConfigHash: "cfg-2b",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: deadHost, Port: deadPort, Active: true},
				{Name: "sched-2", Role: domain.RoleScheduler, Realm: "All", Address: liveHost, Port: livePort, Active: true},
			},
			HostRoutes: map[string]string{"h1": deadSched.URL},
		},
	})
	if err := d.ForwardCommand(context.Background(), domain.ExternalCommand{
		Kind:       domain.CmdAcknowledge,
		ObjectType: domain.ObjectHost,
		HostName:   "h1",
		Author:     "ops",
		Comment:    "ack",
	}); err != nil {
		t.Fatalf("ForwardCommand failed to fail over from dead scheduler: %v", err)
	}
	if cmdHits.Load() != 1 {
		t.Fatalf("expected 1 command hit on live scheduler, got %d", cmdHits.Load())
	}
}

func TestReceiver_DoesNotFailOverOnCanceledContextOrPermanent4xx(t *testing.T) {
	var spareHits atomic.Int32
	primary400 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "bad command"})
	}))
	defer primary400.Close()
	pHost, pPort := hostPortOf(t, primary400)

	spare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		spareHits.Add(1)
		rpc.WriteOK(w)
	}))
	defer spare.Close()
	sHost, sPort := hostPortOf(t, spare)

	sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpc.WriteOK(w)
	}))
	defer sched.Close()
	schedHost, schedPort := hostPortOf(t, sched)

	d, err := New(Options{
		Name:   "recv-no-failover",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	pushReceiverConfig(t, d, rpc.PushConfigRequest{
		ConfigHash: "cfg-3",
		Active:     true,
		Peers: rpc.PeerDirectory{
			ArbiterURL: primary400.URL,
			Arbiters: []rpc.PeerEndpoint{
				{Name: "arb-1", Role: domain.RoleArbiter, Address: pHost, Port: pPort, Active: true},
				{Name: "arb-2", Role: domain.RoleArbiter, Address: sHost, Port: sPort, Active: false},
			},
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: schedHost, Port: schedPort, Active: true},
			},
		},
	})

	// Permanent 400 from primary must NOT fail over to spare.
	if err := d.ForwardCommand(context.Background(), domain.ExternalCommand{
		Kind:  domain.CmdRestartProgram,
		Scope: domain.ScopeProgram,
	}); err == nil {
		t.Fatal("expected HTTP 400 error from primary arbiter")
	}
	if spareHits.Load() != 0 {
		t.Fatalf("expected 0 spare hits on permanent 400, got %d", spareHits.Load())
	}

	// Canceled caller context must NOT probe spare either.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	dHost, dPort := hostPortOf(t, dead)
	dead.Close()
	pushReceiverConfig(t, d, rpc.PushConfigRequest{
		ConfigHash: "cfg-4",
		Active:     true,
		Peers: rpc.PeerDirectory{
			ArbiterURL: dead.URL,
			Arbiters: []rpc.PeerEndpoint{
				{Name: "arb-1", Role: domain.RoleArbiter, Address: dHost, Port: dPort, Active: true},
				{Name: "arb-2", Role: domain.RoleArbiter, Address: sHost, Port: sPort, Active: false},
			},
			Schedulers: []rpc.PeerEndpoint{
				{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: schedHost, Port: schedPort, Active: true},
			},
		},
	})
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.ForwardCommand(canceledCtx, domain.ExternalCommand{
		Kind:  domain.CmdRestartProgram,
		Scope: domain.ScopeProgram,
	}); err == nil {
		t.Fatal("expected context.Canceled error")
	}
	if spareHits.Load() != 0 {
		t.Fatalf("expected 0 spare hits on canceled context, got %d", spareHits.Load())
	}
}
