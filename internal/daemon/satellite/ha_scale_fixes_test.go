// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func spoolDiskSize(sp *CheckResultSpool) int64 {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.diskSize
}

func TestCheckResultSpool_QuarantinesPoisonedBatchWithoutWedgingFIFO(t *testing.T) {
	dir := t.TempDir()
	sp, err := OpenCheckResultSpool(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"poison-1", "good-2", "good-3"} {
		if err := sp.Push("http://sched-1:7768", []domain.CheckResult{{RequestID: id, HostName: "h1"}}); err != nil {
			t.Fatal(err)
		}
	}
	if sp.Pending() != 3 {
		t.Fatalf("expected 3 pending, got %d", sp.Pending())
	}

	var delivered []string
	n, err := sp.Drain(func(_ string, batch []domain.CheckResult) error {
		if batch[0].RequestID == "poison-1" {
			return fmt.Errorf("%w: HTTP 400", ErrQuarantineBatch)
		}
		delivered = append(delivered, batch[0].RequestID)
		return nil
	})
	if err != nil {
		t.Fatalf("expected Drain to continue past quarantined batch without error, got %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 delivered results, got %d", n)
	}
	if sp.Pending() != 0 || spoolDiskSize(sp) != 0 {
		t.Fatalf("expected empty spool after quarantine+drain, got pending=%d disk=%d", sp.Pending(), spoolDiskSize(sp))
	}
	if len(delivered) != 2 || delivered[0] != "good-2" || delivered[1] != "good-3" {
		t.Fatalf("unexpected delivered FIFO order: %v", delivered)
	}

	qEntries, err := os.ReadDir(filepath.Join(dir, "quarantine"))
	if err != nil {
		t.Fatalf("read quarantine dir: %v", err)
	}
	if len(qEntries) != 1 {
		t.Fatalf("expected 1 quarantined batch file, got %d", len(qEntries))
	}
}

func TestCheckResultSpool_ConcurrentPushEvictionDoesNotRaceOrCorruptInFlightDrain(t *testing.T) {
	dir := t.TempDir()
	// Tiny byte budget forces continuous FIFO eviction on Push while Drain holds an in-flight file.
	sp, err := OpenCheckResultSpool(dir, 900)
	if err != nil {
		t.Fatal(err)
	}

	for i := range 5 {
		if err := sp.Push("http://sched-1:7768", []domain.CheckResult{{
			RequestID: fmt.Sprintf("seed-%d", i),
			HostName:  "h1",
			Output:    "seed payload padding for eviction test",
		}}); err != nil {
			t.Fatal(err)
		}
	}

	var stop atomic.Bool
	var wg sync.WaitGroup

	// Producer goroutine pushing continuously to trigger evictions.
	wg.Go(func() {
		for i := 0; !stop.Load(); i++ {
			_ = sp.Push("http://sched-1:7768", []domain.CheckResult{{
				RequestID: fmt.Sprintf("push-%d", i),
				HostName:  "h1",
				Output:    "concurrent push payload padding for eviction test",
			}})
			if i >= 60 {
				break
			}
		}
	})

	// Drainer goroutine with artificial in-flight send latency so Push eviction runs mid-send.
	wg.Go(func() {
		for range 12 {
			_, _ = sp.Drain(func(_ string, batch []domain.CheckResult) error {
				time.Sleep(2 * time.Millisecond)
				return nil
			})
		}
		stop.Store(true)
	})

	wg.Wait()

	// Final drain must cleanly empty whatever remains without negative counts or missing files.
	if _, err := sp.Drain(func(_ string, _ []domain.CheckResult) error { return nil }); err != nil {
		t.Fatalf("final Drain failed: %v", err)
	}
	if sp.Pending() != 0 || spoolDiskSize(sp) != 0 {
		t.Fatalf("expected pending=0 disk=0 after final drain, got pending=%d disk=%d", sp.Pending(), spoolDiskSize(sp))
	}
}

func TestSubmitBatchWithRetry_InvokesOnSubmitExhaustedOnlyAfterBisectAndRetry(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var errs atomic.Int64

	// 1. HTTP 413 on batch > 1 bisects cleanly and never invokes OnSubmitExhausted.
	var exhaustedCalls atomic.Int32
	var delivered atomic.Int32
	hBisect := NewResultHub(ResultHubConfig[domain.CheckResult]{
		RunCtx:        context.Background(),
		FlushCtx:      context.Background(),
		Logger:        logger,
		Errors:        &errs,
		RetryBackoffs: []time.Duration{time.Millisecond},
		RequestID:     func(r domain.CheckResult) string { return r.RequestID },
		Submit: func(_ context.Context, _ string, batch []domain.CheckResult) error {
			if len(batch) > 1 {
				return &rpc.HTTPError{StatusCode: http.StatusRequestEntityTooLarge}
			}
			delivered.Add(int32(len(batch)))
			return nil
		},
		OnSubmitExhausted: func(_ string, _ []domain.CheckResult, _ error) bool {
			exhaustedCalls.Add(1)
			return true
		},
	})
	hBisect.SubmitBatchWithRetry("http://sched:7768", []domain.CheckResult{
		{RequestID: "1"}, {RequestID: "2"}, {RequestID: "3"}, {RequestID: "4"},
	})
	if delivered.Load() != 4 || exhaustedCalls.Load() != 0 {
		t.Fatalf("expected 4 bisected deliveries and 0 exhausted callbacks, got delivered=%d exhausted=%d",
			delivered.Load(), exhaustedCalls.Load())
	}

	// 2. Transient 503 succeeds on retry without invoking OnSubmitExhausted.
	var attempts atomic.Int32
	hRetry := NewResultHub(ResultHubConfig[domain.CheckResult]{
		RunCtx:        context.Background(),
		FlushCtx:      context.Background(),
		Logger:        logger,
		Errors:        &errs,
		RetryBackoffs: []time.Duration{time.Millisecond, time.Millisecond},
		RequestID:     func(r domain.CheckResult) string { return r.RequestID },
		Submit: func(_ context.Context, _ string, _ []domain.CheckResult) error {
			if attempts.Add(1) == 1 {
				return &rpc.HTTPError{StatusCode: http.StatusServiceUnavailable}
			}
			return nil
		},
		OnSubmitExhausted: func(_ string, _ []domain.CheckResult, _ error) bool {
			exhaustedCalls.Add(1)
			return true
		},
	})
	hRetry.SubmitBatchWithRetry("http://sched:7768", []domain.CheckResult{{RequestID: "r1"}})
	if attempts.Load() != 2 || exhaustedCalls.Load() != 0 {
		t.Fatalf("expected 2 attempts and 0 exhausted callbacks, got attempts=%d exhausted=%d",
			attempts.Load(), exhaustedCalls.Load())
	}

	// 3. Exhausted transient error invokes OnSubmitExhausted with the failed batch.
	var captured []domain.CheckResult
	var capturedErr error
	hExhaust := NewResultHub(ResultHubConfig[domain.CheckResult]{
		RunCtx:        context.Background(),
		FlushCtx:      context.Background(),
		Logger:        logger,
		Errors:        &errs,
		RetryBackoffs: []time.Duration{time.Millisecond},
		RequestID:     func(r domain.CheckResult) string { return r.RequestID },
		Submit: func(_ context.Context, _ string, _ []domain.CheckResult) error {
			return &rpc.HTTPError{StatusCode: http.StatusServiceUnavailable}
		},
		OnSubmitExhausted: func(_ string, batch []domain.CheckResult, err error) bool {
			captured = append(captured, batch...)
			capturedErr = err
			return true
		},
	})
	hExhaust.SubmitBatchWithRetry("http://sched:7768", []domain.CheckResult{{RequestID: "x1"}, {RequestID: "x2"}})
	if len(captured) != 2 || !rpc.IsHTTPStatus(capturedErr, http.StatusServiceUnavailable) {
		t.Fatalf("expected OnSubmitExhausted with 2 items and 503, got len=%d err=%v", len(captured), capturedErr)
	}
}

func TestExtractActiveSchedulerTargets_And_CheckinOnce(t *testing.T) {
	maxEp, activeURLs := ExtractActiveSchedulerTargets(rpc.PushConfigRequest{
		Active:         true,
		SchedulerEpoch: 3,
		Peers: rpc.PeerDirectory{
			Schedulers: []rpc.PeerEndpoint{
				{Name: "s1", Address: "10.0.0.1", Port: 7768, Active: true, SchedulerEpoch: 7},
				{Name: "s2", Address: "10.0.0.2", Port: 7768, Active: false, SchedulerEpoch: 9},
				{Name: "s4", Address: "10.0.0.4", Port: 7769, Active: true, SchedulerEpoch: 5},
			},
		},
	})
	if maxEp != 9 {
		t.Fatalf("maxSchedEpoch = %d, want 9", maxEp)
	}
	if len(activeURLs) != 2 || !activeURLs["http://10.0.0.1:7768"] || !activeURLs["http://10.0.0.4:7769"] {
		t.Fatalf("unexpected activeURLs: %v", activeURLs)
	}

	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	alive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rpc/satellite/checkin" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.SatelliteCheckinResponse{
			Active: true,
			Config: &rpc.PushConfigRequest{ConfigHash: "h-new", Active: true},
		})
	}))
	defer alive.Close()

	cli, err := rpc.NewClientWithOptions(rpc.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var appliedHash string
	if err := CheckinOnce(
		context.Background(),
		cli,
		[]string{deadURL, alive.URL},
		domain.DaemonInfo{Name: "poller-1", Role: domain.RolePoller},
		func(cfg rpc.PushConfigRequest) bool {
			appliedHash = cfg.ConfigHash
			return true
		},
	); err != nil {
		t.Fatalf("CheckinOnce failover failed: %v", err)
	}
	if appliedHash != "h-new" {
		t.Fatalf("expected applied config hash h-new, got %q", appliedHash)
	}
}
