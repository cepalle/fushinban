// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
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

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestWave6_CheckResultPath_Nagios4MetadataAndMaxAge(t *testing.T) {
	content := strings.Join([]string{
		"### Nagios 4 Check Result File ###",
		"host_name=web-01",
		"service_description=HTTP",
		"check_type=1",
		"scheduled_check=1",
		"reschedule_check=1",
		"latency=0.125",
		"start_time=1700000000.25",
		"finish_time=1700000002.50",
		"early_timeout=0",
		"exited_ok=1",
		"return_code=0",
		"output=OK - healthy",
		"",
		"host_name=web-02",
		"service_description=Slow",
		"early_timeout=1",
		"exited_ok=0",
		"return_code=0",
		"output=partial",
		"",
		"host_name=web-03",
		"service_description=Crash",
		"early_timeout=0",
		"exited_ok=0",
		"return_code=0",
		"output=segfault",
		"",
	}, "\n")

	entries, err := parseCheckResultSpoolEntries(content)
	if err != nil {
		t.Fatalf("parseCheckResultSpoolEntries: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(entries))
	}

	e0 := entries[0]
	if e0.CheckType != 1 || !e0.ScheduledCheck || !e0.RescheduleCheck || e0.Latency != 0.125 || !e0.ExitedOK || e0.EarlyTimeout {
		t.Fatalf("unexpected metadata on entry 0: %+v", e0)
	}
	if e0.StartTime.Unix() != 1700000000 || e0.FinishTime.Unix() != 1700000002 {
		t.Fatalf("unexpected timestamps on entry 0: start=%v finish=%v", e0.StartTime, e0.FinishTime)
	}
	if entries[1].ExitCode != 2 || !strings.Contains(entries[1].Output, "early_timeout=1") {
		t.Fatalf("expected early_timeout=1 -> CRITICAL, got %+v", entries[1])
	}
	if entries[2].ExitCode != 3 || !strings.Contains(entries[2].Output, "exited_ok=0") {
		t.Fatalf("expected exited_ok=0 -> UNKNOWN, got %+v", entries[2])
	}

	// Verify finish_time is forwarded via /rpc/command with Timestamp, and stale files are dropped.
	var (
		mu   sync.Mutex
		cmds []rpc.CommandRequest
	)
	sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rpc/command" {
			var req rpc.CommandRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			cmds = append(cmds, req)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer sched.Close()

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	d, err := New(Options{
		Name:                  "recv-w6",
		Token:                 "tok",
		MaxCheckResultFileAge: 60 * time.Second,
		Clock:                 clock.NewFake(now),
	})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(sched.URL)
	d.mu.Lock()
	d.schedulers = []rpc.PeerEndpoint{{Name: "s1", Address: u.Hostname(), Port: mustAtoi(u.Port()), Active: true}}
	d.rebuildRoutingSnapshotLocked()
	d.mu.Unlock()

	dir := t.TempDir()
	// 1. Fresh file with finish_time -> forwarded to /rpc/command with exact Timestamp.
	fresh := filepath.Join(dir, "c000001")
	freshBody := "host_name=web-01\nfinish_time=1700000002.0\nreturn_code=0\noutput=UP\n"
	if err := os.WriteFile(fresh, []byte(freshBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fresh+".ok", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(fresh, now.Add(-10*time.Second), now.Add(-10*time.Second))

	// 2. Stale file older than MaxCheckResultFileAge -> discarded and removed.
	stale := filepath.Join(dir, "c000002")
	if err := os.WriteFile(stale, []byte(freshBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale+".ok", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(stale, now.Add(-5*time.Minute), now.Add(-5*time.Minute))

	d.pollCheckResultPath(context.Background(), dir)

	for _, p := range []string{fresh, fresh + ".ok", stale, stale + ".ok"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", p, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(cmds) != 1 || cmds[0].Timestamp.Unix() != 1700000002 {
		t.Fatalf("expected exactly 1 forwarded command with finish_time=1700000002, got %+v", cmds)
	}
}
