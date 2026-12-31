// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/plugins"
	"github.com/cepalle/shinken-go/internal/rpc"
)

const (
	trapLinkDown = "1.3.6.1.6.3.1.1.5.3"
	trapLinkUp   = "1.3.6.1.6.3.1.1.5.4"
)

// startTrapReceiver runs a Receiver whose Scheduler answers as decide tells.
func startTrapReceiver(t *testing.T, allowed []netip.Prefix, decide func(n int64) int) (*Daemon, *net.UDPConn, <-chan rpc.PassiveCheckRequest) {
	t.Helper()
	results := make(chan rpc.PassiveCheckRequest, 256)
	var calls atomic.Int64
	sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status := decide(calls.Add(1)); status != http.StatusOK {
			http.Error(w, `{"error":"no"}`, status)
			return
		}
		var req rpc.PassiveCheckRequest
		if err := rpc.DecodeJSON(r, &req); err != nil {
			t.Error(err)
		}
		results <- req
		rpc.WriteOK(w)
	}))
	t.Cleanup(sched.Close)
	u, err := url.Parse(sched.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}

	decoder, err := plugins.NewTrapDecoder([]string{"public"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	d, err := New(Options{Name: "recv", Token: "tok", SNMPTraps: SNMPTrapOptions{Addr: "127.0.0.1:0", Decoder: decoder, AllowedCIDRs: allowed}})
	if err != nil {
		t.Fatal(err)
	}
	push, err := json.Marshal(rpc.PushConfigRequest{
		Active: true, LeaderEpoch: 1,
		Peers: rpc.PeerDirectory{Schedulers: []rpc.PeerEndpoint{{Name: "s1", Address: u.Hostname(), Port: port, Active: true}}},
		SNMPTraps: &domain.SNMPTrapConfig{
			Senders: map[string][]string{"127.0.0.1": {"sw-1"}},
			Rules: []domain.SNMPTrapRule{
				{Name: "down", OID: trapLinkDown, ServiceDesc: "Network", ExitCode: 2, Output: "Port $1 is down"},
				{Name: "up", OID: trapLinkUp, ServiceDesc: "Network", Output: "Port $1 is up"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader(push))
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("X-Shinken-Role", "arbiter")
	rec := httptest.NewRecorder()
	d.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("push: %d %s", rec.Code, rec.Body)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	for deadline := time.Now().Add(5 * time.Second); d.SNMPTrapAddr() == ""; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the receiver does not listen")
		}
	}
	addr, err := net.ResolveUDPAddr("udp", d.SNMPTrapAddr())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialUDP("udp", nil, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return d, conn, results
}

func sendTrap(t *testing.T, conn *net.UDPConn, community, oid, port string) {
	t.Helper()
	packet, err := plugins.EncodeTrapV2(community, oid, []plugins.TrapVariable{{OID: "1.3.6.1.2.1.2.2.1.2.3", Value: port}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(packet); err != nil {
		t.Fatal(err)
	}
}

func nextResult(t *testing.T, results <-chan rpc.PassiveCheckRequest) rpc.PassiveCheckRequest {
	t.Helper()
	select {
	case res := <-results:
		return res
	case <-time.After(10 * time.Second):
		t.Fatal("no result")
		return rpc.PassiveCheckRequest{}
	}
}

func always(status int) func(int64) int { return func(int64) int { return status } }

func TestTrapsBecomeResultsInOrder(t *testing.T) {
	d, conn, results := startTrapReceiver(t, nil, always(http.StatusOK))
	sendTrap(t, conn, "wrong", trapLinkDown, "eth0")
	sendTrap(t, conn, "public", "1.3.6.1.4.1.9.1", "nobody cares")
	for i := range 50 {
		port := "eth" + strconv.Itoa(i)
		sendTrap(t, conn, "public", trapLinkDown, port)
		sendTrap(t, conn, "public", trapLinkUp, port)
		for _, want := range []rpc.PassiveCheckRequest{{ExitCode: 2, Output: "Port " + port + " is down"}, {Output: "Port " + port + " is up"}} {
			got := nextResult(t, results)
			if got.HostName != "sw-1" || got.ServiceDesc != "Network" || got.ExitCode != want.ExitCode || got.Output != want.Output {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		}
	}
	if d.traps.refused.Load() != 1 || d.traps.unmatched.Load() != 1 {
		t.Fatalf("refused %d, unmatched %d", d.traps.refused.Load(), d.traps.unmatched.Load())
	}
}

func TestTrapWaitsForAScheduler(t *testing.T) {
	_, conn, results := startTrapReceiver(t, nil, func(n int64) int {
		if n <= 2 {
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	})
	sendTrap(t, conn, "public", trapLinkDown, "eth0")
	if got := nextResult(t, results); got.Output != "Port eth0 is down" {
		t.Fatalf("got %+v", got)
	}
}

func TestInformRequestIsAnsweredOnceTaken(t *testing.T) {
	_, conn, results := startTrapReceiver(t, nil, always(http.StatusOK))
	packet, err := plugins.EncodeInformV2("public", trapLinkDown, []plugins.TrapVariable{{OID: "1.3.6.1.2.1.2.2.1.2.3", Value: "eth0"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(packet); err != nil {
		t.Fatal(err)
	}
	nextResult(t, results)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := conn.Read(make([]byte, 1500)); err != nil || n == 0 {
		t.Fatalf("no answer: %v", err)
	}
}

func TestTrapsOfOtherNetworksAreRefused(t *testing.T) {
	d, conn, _ := startTrapReceiver(t, []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, always(http.StatusOK))
	sendTrap(t, conn, "public", trapLinkDown, "eth0")
	for deadline := time.Now().Add(5 * time.Second); d.traps.refused.Load() == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("not refused")
		}
	}
	if d.traps.received.Load() != 0 {
		t.Fatal("it was read")
	}
}

func TestReceiverRefusesTrapsFromAnyone(t *testing.T) {
	if _, err := New(Options{Name: "recv", SNMPTraps: SNMPTrapOptions{Addr: ":0"}}); err == nil {
		t.Fatal("no community and no user: the receiver must not start")
	}
}
