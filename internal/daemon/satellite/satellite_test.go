// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
