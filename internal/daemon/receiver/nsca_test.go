// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/nsca"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestReceiverPropagatesLegacyStaticXORIV(t *testing.T) {
	var (
		mu       sync.Mutex
		received []rpc.PassiveCheckRequest
	)
	sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rpc/passive" {
			var req rpc.PassiveCheckRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			received = append(received, req)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer sched.Close()

	d, err := New(Options{
		Name:              "recv-w4",
		Token:             "tok",
		NSCAAddr:          "127.0.0.1:0",
		NSCAPassword:      "legacy-secret",
		NSCAEncryption:    nsca.EncryptXOR,
		LegacyStaticXORIV: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(sched.URL)
	d.mu.Lock()
	d.schedulers = []rpc.PeerEndpoint{{Name: "s1", Address: u.Hostname(), Port: mustAtoi(t, u.Port()), Active: true}}
	d.rebuildRoutingSnapshotLocked()
	d.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()

	deadline := time.Now().Add(2 * time.Second)
	for d.NSCAAddr() == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if d.NSCAAddr() == "" {
		t.Fatal("receiver NSCA server did not start")
	}
	if !d.nscaSrv.Load().LegacyStaticXORIV {
		t.Fatal("expected LegacyStaticXORIV=true propagated to nsca.Server")
	}

	batch := []nsca.Packet{
		{HostName: "h1", ServiceDesc: "CPU", ReturnCode: 0, PluginOutput: "OK 1"},
		{HostName: "h2", ServiceDesc: "MEM", ReturnCode: 1, PluginOutput: "WARN 2"},
	}
	for _, pkt := range batch {
		if err := nsca.Send(ctx, d.NSCAAddr(), "legacy-secret", nsca.EncryptXOR, pkt); err != nil {
			t.Fatalf("Send failed: %v", err)
		}
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(received)
		mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 2 {
		t.Fatalf("expected 2 XOR checks forwarded through receiver, got %d", len(received))
	}
}
