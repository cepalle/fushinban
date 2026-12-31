// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestUpdateMaxEpoch(t *testing.T) {
	var epoch atomic.Int64
	if got := UpdateMaxEpoch(&epoch, 5); got != 5 || epoch.Load() != 5 {
		t.Fatalf("expected 5, got ret=%d load=%d", got, epoch.Load())
	}
	if got := UpdateMaxEpoch(&epoch, 3); got != 5 || epoch.Load() != 5 {
		t.Fatalf("expected monotonic hold at 5, got ret=%d load=%d", got, epoch.Load())
	}
	if got := UpdateMaxEpoch(&epoch, 0); got != 5 || epoch.Load() != 5 {
		t.Fatalf("expected monotonic hold at 5 for 0, got ret=%d load=%d", got, epoch.Load())
	}

	var wg sync.WaitGroup
	for i := int64(1); i <= 64; i++ {
		wg.Add(1)
		go func(v int64) {
			defer wg.Done()
			UpdateMaxEpoch(&epoch, v)
		}(i)
	}
	wg.Wait()
	if got := epoch.Load(); got != 64 {
		t.Fatalf("expected concurrent max epoch 64, got %d", got)
	}
}

func TestWriteDecodeError(t *testing.T) {
	t.Run("max bytes returns 413", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteDecodeError(rec, &http.MaxBytesError{Limit: 16})
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413, got %d body=%s", rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if body["error"] != "request body too large" {
			t.Fatalf("unexpected error body: %+v", body)
		}
	})

	t.Run("other error returns 400", func(t *testing.T) {
		rec := httptest.NewRecorder()
		WriteDecodeError(rec, errors.New("bad json"))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d body=%s", rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if body["error"] != "bad json" {
			t.Fatalf("unexpected error body: %+v", body)
		}
	})
}

func TestRunWorkerPool_DrainsQueuedAndCancelsOnTimeout(t *testing.T) {
	t.Run("executes jobs and closes flusher cleanly", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		jobs := make(chan int, 8)
		var executed atomic.Int64
		var closed atomic.Bool
		var execCanceled atomic.Bool
		var flushCanceled atomic.Bool
		done := make(chan struct{})

		go func() {
			defer close(done)
			RunWorkerPool(
				ctx,
				jobs,
				2,
				5*time.Millisecond,
				200*time.Millisecond,
				func(_ context.Context, ch chan int, _ *PollState) {
					select {
					case ch <- 1:
					default:
					}
				},
				func(_ context.Context, _ int) {
					executed.Add(1)
					cancel()
				},
				func(int) {},
				func() { closed.Store(true) },
				func() { flushCanceled.Store(true) },
				func() { execCanceled.Store(true) },
			)
		}()

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("RunWorkerPool did not shut down in time")
		}
		if executed.Load() == 0 {
			t.Fatal("expected at least one job executed")
		}
		if !closed.Load() {
			t.Fatal("expected closeFlusher called")
		}
		if execCanceled.Load() {
			t.Fatal("did not expect cancelExec when workers exited before drain timeout")
		}
		if flushCanceled.Load() {
			t.Fatal("did not expect cancelFlush before closeFlusher completed")
		}
	})

	t.Run("cancels stuck worker after drain timeout", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		execCtx, execCancel := context.WithCancel(context.Background())
		defer execCancel()

		jobs := make(chan int, 4)
		started := make(chan struct{})
		var closed atomic.Bool
		done := make(chan struct{})

		go func() {
			defer close(done)
			RunWorkerPool(
				ctx,
				jobs,
				1,
				5*time.Millisecond,
				30*time.Millisecond,
				func(_ context.Context, ch chan int, _ *PollState) {
					select {
					case ch <- 1:
					default:
					}
				},
				func(_ context.Context, _ int) {
					close(started)
					<-execCtx.Done()
				},
				func(int) {},
				func() { closed.Store(true) },
				func() {},
				execCancel,
			)
		}()

		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("worker did not start")
		}
		cancel()

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("RunWorkerPool did not cancel stuck worker")
		}
		if execCtx.Err() == nil {
			t.Fatal("expected execCtx canceled after drain timeout")
		}
		if !closed.Load() {
			t.Fatal("expected closeFlusher called")
		}
	})
}

func TestResultHub_BatchMaxBytesSplitsAndDeliversAll(t *testing.T) {
	const (
		totalItems  = 64
		itemPayload = 100 << 10 // 100 KiB
		maxBytes    = 2 << 20   // 2 MiB
	)
	var (
		mu         sync.Mutex
		batchSizes []int
		batchBytes []int
		got        = make(map[string]int, totalItems)
	)
	hub := NewResultHub(ResultHubConfig[string]{
		RunCtx:         context.Background(),
		FlushCtx:       context.Background(),
		QueueCap:       128,
		MinQueueCap:    128,
		BatchMaxSize:   64,
		BatchMaxBytes:  maxBytes,
		BatchFlushTime: 500 * time.Millisecond,
		ItemSize:       func(s string) int { return len(s) },
		Submit: func(_ context.Context, _ string, batch []string) error {
			sum := 0
			mu.Lock()
			for _, s := range batch {
				sum += len(s)
				id, _, _ := strings.Cut(s, ":")
				got[id] = len(s)
			}
			batchSizes = append(batchSizes, len(batch))
			batchBytes = append(batchBytes, sum)
			mu.Unlock()
			return nil
		},
	})

	for i := range totalItems {
		prefix := fmt.Sprintf("item-%02d:", i)
		item := prefix + strings.Repeat("A", itemPayload-len(prefix))
		if !hub.Enqueue("http://sched-1", item) {
			t.Fatalf("failed to enqueue item %d", i)
		}
	}
	hub.CloseAndWait()

	mu.Lock()
	defer mu.Unlock()
	if len(got) != totalItems {
		t.Fatalf("expected %d delivered items, got %d", totalItems, len(got))
	}
	if len(batchSizes) < 4 {
		t.Fatalf("expected 64 x 100 KiB to split into at least 4 batches under 2 MiB, got %v", batchSizes)
	}
	for i, b := range batchBytes {
		if b > maxBytes {
			t.Fatalf("batch %d exceeded maxBytes: %d > %d (size=%d)", i, b, maxBytes, batchSizes[i])
		}
	}
}

func TestResultHub413BisectsBatch(t *testing.T) {
	var (
		mu        sync.Mutex
		delivered []string
		attempts  int
	)
	hub := NewResultHub(ResultHubConfig[string]{
		RunCtx:         context.Background(),
		FlushCtx:       context.Background(),
		QueueCap:       32,
		MinQueueCap:    32,
		BatchMaxSize:   8,
		BatchFlushTime: 50 * time.Millisecond,
		Submit: func(_ context.Context, _ string, batch []string) error {
			mu.Lock()
			attempts++
			mu.Unlock()
			total := 0
			for _, item := range batch {
				total += len(item)
			}
			// Simulate HTTP 413 whenever encoded batch exceeds 100 bytes.
			if total > 100 {
				return &rpc.HTTPError{StatusCode: http.StatusRequestEntityTooLarge, Method: http.MethodPost, URL: "http://sched-1/rpc/checks/results", Body: "too large"}
			}
			mu.Lock()
			delivered = append(delivered, batch...)
			mu.Unlock()
			return nil
		},
	})

	// 4 normal items (40 B each -> bisected into single items <= 100 B) + 1 oversized single item (150 B -> dropped cleanly).
	hub.SubmitBatchWithRetry("http://sched-1", []string{
		"a:" + strings.Repeat("1", 38),
		"b:" + strings.Repeat("2", 38),
		"huge:" + strings.Repeat("X", 145),
		"c:" + strings.Repeat("3", 38),
		"d:" + strings.Repeat("4", 38),
	})

	mu.Lock()
	defer mu.Unlock()
	if len(delivered) != 4 {
		t.Fatalf("expected 4 normal items delivered after 413 bisection, got %d (%v)", len(delivered), delivered)
	}
	if attempts < 5 {
		t.Fatalf("expected bisected retry attempts >= 5, got %d", attempts)
	}
}

func TestActivePollTargets_HostedRealms(t *testing.T) {
	scheds := []rpc.PeerEndpoint{
		{
			Name:         "sched-eu",
			Realm:        "Europe",
			HostedRealms: []string{"Europe", "France", "Paris"},
			Address:      "10.0.0.1",
			Port:         7768,
			Active:       true,
		},
		{
			Name:         "sched-us",
			Realm:        "Americas",
			HostedRealms: []string{"Americas", "US-East"},
			Address:      "10.0.0.2",
			Port:         7768,
			Active:       true,
		},
		{
			Name:         "sched-inactive",
			Realm:        "Europe",
			HostedRealms: []string{"Europe", "France"},
			Address:      "10.0.0.3",
			Port:         7768,
			Active:       false,
		},
		{
			Name:    "sched-legacy",
			Realm:   "Asia",
			Address: "10.0.0.4",
			Port:    7768,
			Active:  true,
		},
	}

	// Sub-realm match via HostedRealms (case-insensitive).
	got := ActivePollTargets(true, scheds, "france")
	if len(got) != 1 || got[0] != "http://10.0.0.1:7768" {
		t.Fatalf("expected sched-eu for france via HostedRealms, got %v", got)
	}
	got = ActivePollTargets(true, scheds, "PARIS")
	if len(got) != 1 || got[0] != "http://10.0.0.1:7768" {
		t.Fatalf("expected sched-eu for PARIS via HostedRealms, got %v", got)
	}

	// Legacy scheduler with empty HostedRealms matches primary Realm case-insensitively.
	got = ActivePollTargets(true, scheds, "asia")
	if len(got) != 1 || got[0] != "http://10.0.0.4:7768" {
		t.Fatalf("expected sched-legacy for asia, got %v", got)
	}

	// Non-matching realm returns empty.
	got = ActivePollTargets(true, scheds, "Germany")
	if len(got) != 0 {
		t.Fatalf("expected 0 targets for Germany, got %v", got)
	}

	// All matches every active scheduler (excluding inactive).
	got = ActivePollTargets(true, scheds, "All")
	if len(got) != 3 {
		t.Fatalf("expected 3 active targets for All, got %v", got)
	}

	// Standby satellite returns nil.
	if got := ActivePollTargets(false, scheds, "France"); got != nil {
		t.Fatalf("expected nil when satellite inactive, got %v", got)
	}
}

func TestJitterBackoffAndAdaptivePollBackoff(t *testing.T) {
	if got := JitterBackoff(0); got != 0 {
		t.Fatalf("expected 0 for 0 input, got %v", got)
	}
	if got := JitterBackoff(-time.Second); got != 0 {
		t.Fatalf("expected 0 for negative input, got %v", got)
	}
	base := 100 * time.Millisecond
	minWant := 75 * time.Millisecond
	maxWant := 125 * time.Millisecond
	for range 100 {
		j := JitterBackoff(base)
		if j < minWant || j > maxWant {
			t.Fatalf("JitterBackoff(%v) = %v outside [%v, %v]", base, j, minWant, maxWant)
		}
	}

	if w := LongPollWait(50 * time.Millisecond); w != 0 {
		t.Fatalf("expected 0 LongPollWait for tiny test interval, got %v", w)
	}
	if w := LongPollWait(200 * time.Millisecond); w != 200*time.Millisecond {
		t.Fatalf("expected 200ms LongPollWait, got %v", w)
	}
	if w := LongPollWait(2 * time.Second); w != 500*time.Millisecond {
		t.Fatalf("expected 500ms capped LongPollWait, got %v", w)
	}

	b := NewAdaptivePollBackoff(200*time.Millisecond, 0)
	if b.Current() != 200*time.Millisecond {
		t.Fatalf("initial interval = %v, want 200ms", b.Current())
	}
	// First two idle ticks hold at base so short bursty gaps stay snappy.
	if got := b.RecordIdle(); got != 200*time.Millisecond {
		t.Fatalf("idle 1 = %v, want 200ms", got)
	}
	if got := b.RecordIdle(); got != 200*time.Millisecond {
		t.Fatalf("idle 2 = %v, want 200ms", got)
	}
	// Third idle tick steps up to 400ms, fourth to 800ms (cap = min(4*200ms, 2s) = 800ms).
	if got := b.RecordIdle(); got != 400*time.Millisecond {
		t.Fatalf("idle 3 = %v, want 400ms", got)
	}
	if got := b.RecordIdle(); got != 800*time.Millisecond {
		t.Fatalf("idle 4 = %v, want 800ms", got)
	}
	if got := b.RecordIdle(); got != 800*time.Millisecond {
		t.Fatalf("idle 5 = %v, want cap 800ms", got)
	}
	// Work resets immediately back to base.
	if got := b.Reset(); got != 200*time.Millisecond {
		t.Fatalf("after Reset = %v, want 200ms", got)
	}
}

func TestResultHub_JitteredRetryBackoffsAndOneShotRetries(t *testing.T) {
	t.Run("submitOneShot retries transient failures on pruned scheduler", func(t *testing.T) {
		var (
			attempts  atomic.Int32
			jittered  atomic.Int32
			errCount  atomic.Int64
			delivered = make(chan string, 1)
		)
		hub := NewResultHub(ResultHubConfig[string]{
			RunCtx:         context.Background(),
			FlushCtx:       context.Background(),
			QueueCap:       8,
			MinQueueCap:    8,
			BatchMaxSize:   4,
			BatchFlushTime: 20 * time.Millisecond,
			RetryBackoffs:  []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 15 * time.Millisecond},
			OneShotRetries: 3,
			JitterFn: func(d time.Duration) time.Duration {
				jittered.Add(1)
				return d
			},
			Errors:     &errCount,
			Configured: true,
			ActiveURLs: map[string]bool{"http://other-sched": true},
			Submit: func(_ context.Context, _ string, batch []string) error {
				if attempts.Add(1) <= 2 {
					return &rpc.HTTPError{StatusCode: http.StatusServiceUnavailable, Method: http.MethodPost, URL: "http://pruned-sched", Body: "draining"}
				}
				delivered <- batch[0]
				return nil
			},
		})
		defer hub.CloseAndWait()

		if !hub.Enqueue("http://pruned-sched", "action-1") {
			t.Fatal("expected one-shot enqueue accepted")
		}
		select {
		case got := <-delivered:
			if got != "action-1" {
				t.Fatalf("unexpected delivered item: %q", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for retried one-shot delivery")
		}
		if attempts.Load() != 3 {
			t.Fatalf("expected 3 attempts (1 initial + 2 retries), got %d", attempts.Load())
		}
		if jittered.Load() != 2 {
			t.Fatalf("expected JitterFn called 2 times, got %d", jittered.Load())
		}
		if errCount.Load() != 0 {
			t.Fatalf("expected 0 errors after retry success, got %d", errCount.Load())
		}
	})

	t.Run("submitOneShot does not retry non-transient 400 error", func(t *testing.T) {
		var (
			attempts atomic.Int32
			errCount atomic.Int64
		)
		hub := NewResultHub(ResultHubConfig[string]{
			RunCtx:         context.Background(),
			FlushCtx:       context.Background(),
			QueueCap:       8,
			MinQueueCap:    8,
			BatchMaxSize:   4,
			BatchFlushTime: 20 * time.Millisecond,
			RetryBackoffs:  []time.Duration{5 * time.Millisecond, 10 * time.Millisecond},
			OneShotRetries: 3,
			Errors:         &errCount,
			Configured:     true,
			ActiveURLs:     map[string]bool{"http://other-sched": true},
			Submit: func(_ context.Context, _ string, _ []string) error {
				attempts.Add(1)
				return &rpc.HTTPError{StatusCode: http.StatusBadRequest, Method: http.MethodPost, URL: "http://pruned-sched", Body: "bad request"}
			},
		})
		if !hub.Enqueue("http://pruned-sched", "bad-item") {
			t.Fatal("expected enqueue accepted")
		}
		hub.CloseAndWait()
		if attempts.Load() != 1 {
			t.Fatalf("expected 1 attempt for non-transient 400, got %d", attempts.Load())
		}
		if errCount.Load() != 1 {
			t.Fatalf("expected 1 error recorded, got %d", errCount.Load())
		}
	})

	t.Run("SubmitBatchWithRetry uses custom RetryBackoffs and JitterFn", func(t *testing.T) {
		var (
			attempts atomic.Int32
			delays   []time.Duration
			mu       sync.Mutex
		)
		hub := NewResultHub(ResultHubConfig[string]{
			RunCtx:         context.Background(),
			FlushCtx:       context.Background(),
			QueueCap:       8,
			MinQueueCap:    8,
			BatchMaxSize:   4,
			BatchFlushTime: 20 * time.Millisecond,
			RetryBackoffs:  []time.Duration{2 * time.Millisecond, 4 * time.Millisecond, 6 * time.Millisecond, 8 * time.Millisecond},
			JitterFn: func(d time.Duration) time.Duration {
				mu.Lock()
				delays = append(delays, d)
				mu.Unlock()
				return d
			},
			Submit: func(_ context.Context, _ string, _ []string) error {
				if attempts.Add(1) <= 4 {
					return &rpc.HTTPError{StatusCode: http.StatusServiceUnavailable, Method: http.MethodPost, URL: "http://sched-1", Body: "busy"}
				}
				return nil
			},
		})
		hub.SubmitBatchWithRetry("http://sched-1", []string{"item-1"})
		if attempts.Load() != 5 {
			t.Fatalf("expected 5 attempts (1 initial + 4 custom retries), got %d", attempts.Load())
		}
		mu.Lock()
		gotDelays := append([]time.Duration(nil), delays...)
		mu.Unlock()
		if len(gotDelays) != 4 || gotDelays[0] != 2*time.Millisecond || gotDelays[3] != 8*time.Millisecond {
			t.Fatalf("unexpected custom backoff sequence: %v", gotDelays)
		}
	})
}

func TestRunWorkerPoolAsksForMoreAsSoonAsQuickJobsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const workers = 10
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		var executed atomic.Int64
		RunWorkerPool(ctx, make(chan int, 2*workers), workers, 200*time.Millisecond, time.Second,
			func(_ context.Context, jobs chan int, _ *PollState) {
				for range workers {
					jobs <- 1
				}
			},
			func(context.Context, int) { executed.Add(1) },
			func(int) {}, func() {}, func() {}, func() {})
		// Regular ticks alone, every 200 ms, would give 100 of them.
		if got := executed.Load(); got < 500 {
			t.Errorf("%d jobs in 2 s", got)
		}
	})
}
