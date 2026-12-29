// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"context"
	"testing"
	"time"
)

// Every job accepted by the pool is either executed or handed to discardFn on shutdown.
func TestRunWorkerPool_ShutdownAccountsForEveryJob(t *testing.T) {
	const total = 50
	ctx, cancel := context.WithCancel(context.Background())
	jobs := make(chan int, total)
	for i := range total {
		jobs <- i
	}
	seen := make(chan int, total)
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunWorkerPool(ctx, jobs, 3, time.Millisecond, time.Second,
			func(context.Context, chan int, *PollState) {},
			func(_ context.Context, j int) {
				if j == 10 {
					cancel()
				}
				seen <- j
			},
			func(j int) { seen <- j },
			func() {}, func() {}, func() {})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("pool did not stop")
	}
	close(seen)
	got := make(map[int]bool)
	for j := range seen {
		if got[j] {
			t.Fatalf("job %d was reported twice", j)
		}
		got[j] = true
	}
	if len(got) != total {
		t.Fatalf("%d jobs accounted for, want %d", len(got), total)
	}
}
