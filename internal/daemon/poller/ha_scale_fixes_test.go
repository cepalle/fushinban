// SPDX-License-Identifier: AGPL-3.0-or-later

package poller

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func TestPoller_SpoolDirAllows413BisectionAndTransientRetryBeforeSpooling(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("413_bisects_without_spooling", func(t *testing.T) {
		var mu sync.Mutex
		var delivered []string
		sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req rpc.SubmitResultsRequest
			if err := rpc.DecodeJSON(r, &req); err != nil {
				rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if len(req.Results) > 1 {
				rpc.WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "too large"})
				return
			}
			mu.Lock()
			for _, res := range req.Results {
				delivered = append(delivered, res.RequestID)
			}
			mu.Unlock()
			rpc.WriteOK(w)
		}))
		defer sched.Close()

		d, err := New(Options{
			Name:     "poller-bisect",
			SpoolDir: t.TempDir(),
			Logger:   logger,
		})
		if err != nil {
			t.Fatal(err)
		}
		hub := newSchedulerResultHub(d, context.Background(), context.Background(), 64)
		hub.SubmitBatchWithRetry(sched.URL, []domain.CheckResult{
			{RequestID: "r1", HostName: "h1"},
			{RequestID: "r2", HostName: "h1"},
			{RequestID: "r3", HostName: "h1"},
			{RequestID: "r4", HostName: "h1"},
		})

		mu.Lock()
		got := len(delivered)
		mu.Unlock()
		if got != 4 {
			t.Fatalf("expected all 4 results delivered via 413 bisection, got %d", got)
		}
		if d.spool.Pending() != 0 {
			t.Fatalf("expected 0 spooled results after 413 bisection succeeded, got %d", d.spool.Pending())
		}
	})

	t.Run("transient_503_retries_before_spooling_and_spools_only_when_exhausted", func(t *testing.T) {
		var calls atomic.Int32
		var failAlways atomic.Bool
		sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if failAlways.Load() || calls.Add(1) == 1 {
				rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
				return
			}
			rpc.WriteOK(w)
		}))
		defer sched.Close()

		d, err := New(Options{
			Name:     "poller-retry",
			SpoolDir: t.TempDir(),
			Logger:   logger,
		})
		if err != nil {
			t.Fatal(err)
		}
		hub := newSchedulerResultHub(d, context.Background(), context.Background(), 64)

		// First attempt returns 503, second attempt returns 200 -> NOT spooled.
		hub.SubmitBatchWithRetry(sched.URL, []domain.CheckResult{{RequestID: "ok-on-retry", HostName: "h1"}})
		if d.spool.Pending() != 0 {
			t.Fatalf("expected transient retry success to keep spool empty, got %d", d.spool.Pending())
		}

		// Always 503 -> retries exhaust -> spooled!
		failAlways.Store(true)
		hub.SubmitBatchWithRetry(sched.URL, []domain.CheckResult{
			{RequestID: "outage-1", HostName: "h1"},
			{RequestID: "outage-2", HostName: "h1"},
		})
		if d.spool.Pending() != 2 {
			t.Fatalf("expected 2 spooled results after exhausted 503 retries, got %d", d.spool.Pending())
		}
	})

	t.Run("permanent_400_is_not_spooled", func(t *testing.T) {
		sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid payload"})
		}))
		defer sched.Close()

		d, err := New(Options{
			Name:     "poller-400",
			SpoolDir: t.TempDir(),
			Logger:   logger,
		})
		if err != nil {
			t.Fatal(err)
		}
		hub := newSchedulerResultHub(d, context.Background(), context.Background(), 64)
		hub.SubmitBatchWithRetry(sched.URL, []domain.CheckResult{{RequestID: "bad-1", HostName: "h1"}})
		if d.spool.Pending() != 0 {
			t.Fatalf("expected permanent 400 batch not to be spooled, got %d", d.spool.Pending())
		}
	})
}

func TestPoller_DrainSpoolOnce_Bisects413AndQuarantinesPoisoned4xx(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	var mu sync.Mutex
	var delivered []string
	sched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpc.SubmitResultsRequest
		if err := rpc.DecodeJSON(r, &req); err != nil {
			rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if len(req.Results) > 2 {
			rpc.WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "batch too big"})
			return
		}
		for _, res := range req.Results {
			switch res.RequestID {
			case "poison-400":
				rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "poison"})
				return
			case "poison-413-single":
				rpc.WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "single item too large"})
				return
			}
		}
		mu.Lock()
		for _, res := range req.Results {
			delivered = append(delivered, res.RequestID)
		}
		mu.Unlock()
		rpc.WriteOK(w)
	}))
	defer sched.Close()

	d, err := New(Options{
		Name:     "poller-drain",
		SpoolDir: t.TempDir(),
		Logger:   logger,
	})
	if err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	if err := d.spool.Push(sched.URL, []domain.CheckResult{{RequestID: "poison-400", HostName: "h1", CheckTime: t0}}); err != nil {
		t.Fatal(err)
	}
	if err := d.spool.Push(sched.URL, []domain.CheckResult{
		{RequestID: "bisect-1", HostName: "h1", CheckTime: t0},
		{RequestID: "bisect-2", HostName: "h1", CheckTime: t0},
		{RequestID: "bisect-3", HostName: "h1", CheckTime: t0},
		{RequestID: "bisect-4", HostName: "h1", CheckTime: t0},
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.spool.Push(sched.URL, []domain.CheckResult{{RequestID: "poison-413-single", HostName: "h1", CheckTime: t0}}); err != nil {
		t.Fatal(err)
	}
	if err := d.spool.Push(sched.URL, []domain.CheckResult{{RequestID: "tail-good", HostName: "h1", CheckTime: t0}}); err != nil {
		t.Fatal(err)
	}

	replayed, err := d.DrainSpoolOnce(context.Background())
	if err != nil {
		t.Fatalf("DrainSpoolOnce returned error: %v", err)
	}
	if replayed != 5 {
		t.Fatalf("expected 5 valid results replayed (4 bisected + 1 tail), got %d", replayed)
	}
	if d.spool.Pending() != 0 {
		t.Fatalf("expected spool completely drained (poisoned batches quarantined), got pending=%d", d.spool.Pending())
	}

	mu.Lock()
	got := append([]string(nil), delivered...)
	mu.Unlock()
	want := []string{"bisect-1", "bisect-2", "bisect-3", "bisect-4", "tail-good"}
	if len(got) != len(want) {
		t.Fatalf("delivered = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("delivered[%d] = %q, want %q (full=%v)", i, got[i], want[i], got)
		}
	}
}
