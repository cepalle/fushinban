// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/nsca"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestWave2_CheckResultPathAndWSArbiter(t *testing.T) {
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

	// Parse scheduler port for PeerEndpoint.
	d, err := New(Options{Name: "recv-w2", Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(sched.URL)
	d.mu.Lock()
	d.schedulers = []rpc.PeerEndpoint{{Name: "s1", Address: u.Hostname(), Port: mustAtoi(u.Port()), Active: true}}
	d.rebuildRoutingSnapshotLocked()
	d.mu.Unlock()

	// 1. check_result_path spool ingestion (cXXXXXX + .ok)
	spoolDir := t.TempDir()
	spoolContent := "### Active Check Result File ###\n" +
		"host_name=web-01\n" +
		"service_description=HTTP\n" +
		"check_type=1\n" +
		"return_code=1\n" +
		"output=WARNING - slow | time=450ms;200;1000;0\n\n" +
		"host_name=web-02\n" +
		"return_code=0\n" +
		"output=UP - ping ok\n"
	cPath := filepath.Join(spoolDir, "c123456")
	if err := os.WriteFile(cPath, []byte(spoolContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cPath+".ok", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d.pollCheckResultPath(context.Background(), spoolDir)

	if _, err := os.Stat(cPath); !os.IsNotExist(err) {
		t.Fatalf("expected spool file removed after ingestion, err=%v", err)
	}
	if _, err := os.Stat(cPath + ".ok"); !os.IsNotExist(err) {
		t.Fatalf("expected .ok marker removed after ingestion, err=%v", err)
	}

	// 2. ws-arbiter HTTP compatibility endpoints (JSON & form)
	h := d.Handler()
	reqJSON := httptest.NewRequest(http.MethodPost, "/push_check_result", bytes.NewBufferString(`{"host_name":"api-01","service_description":"Ping","return_code":0,"output":"OK - fast"}`))
	reqJSON.Header.Set("Authorization", "Bearer tok")
	reqJSON.Header.Set("X-Shinken-Role", "broker")
	reqJSON.Header.Set("Content-Type", "application/json")
	recJSON := httptest.NewRecorder()
	h.ServeHTTP(recJSON, reqJSON)
	if recJSON.Code != http.StatusOK {
		t.Fatalf("ws-arbiter JSON failed: %d %s", recJSON.Code, recJSON.Body.String())
	}

	form := url.Values{
		"host_name":   {"api-02"},
		"return_code": {"2"},
		"output":      {"DOWN - timeout"},
	}
	reqForm := httptest.NewRequest(http.MethodPost, "/push_host_status", strings.NewReader(form.Encode()))
	reqForm.Header.Set("Authorization", "Bearer tok")
	reqForm.Header.Set("X-Shinken-Role", "broker")
	reqForm.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recForm := httptest.NewRecorder()
	h.ServeHTTP(recForm, reqForm)
	if recForm.Code != http.StatusOK {
		t.Fatalf("ws-arbiter form failed: %d %s", recForm.Code, recForm.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 4 {
		t.Fatalf("expected 4 passive checks received (2 spool + 2 ws-arbiter), got %d: %+v", len(received), received)
	}
	if received[0].PerfdataRaw != "time=450ms;200;1000;0" || received[1].ServiceDesc != "" {
		t.Fatalf("unexpected spool parsed results: %+v", received[:2])
	}
	if received[2].Author != "ws-arbiter" || received[3].ExitCode != 2 {
		t.Fatalf("unexpected ws-arbiter results: %+v", received[2:])
	}
}

func mustAtoi(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		n = n*10 + int(s[i]-'0')
	}
	return n
}

func TestWave4_ReceiverPropagatesLegacyStaticXORIV(t *testing.T) {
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
	d.schedulers = []rpc.PeerEndpoint{{Name: "s1", Address: u.Hostname(), Port: mustAtoi(u.Port()), Active: true}}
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
	if err := nsca.SendBatchCompat(ctx, d.NSCAAddr(), "legacy-secret", nsca.EncryptXOR, batch); err != nil {
		t.Fatalf("SendBatchCompat failed: %v", err)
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
		t.Fatalf("expected 2 compat XOR checks forwarded through receiver, got %d", len(received))
	}
}
