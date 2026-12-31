// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// testPool completes cfg so that a test only sets what it looks at.
func testPool(cfg PoolConfig[int]) *Pool[int] {
	if cfg.TakesSlot == nil {
		cfg.TakesSlot = func(int) bool { return true }
	}
	if cfg.Targets == nil {
		cfg.Targets = func() []string { return []string{"http://sched"} }
	}
	if cfg.Discard == nil {
		cfg.Discard = func(int) {}
	}
	for _, f := range []*func(){&cfg.CancelRun, &cfg.CloseFlusher, &cfg.CancelFlush} {
		if *f == nil {
			*f = func() {}
		}
	}
	cfg.PollPeriod = 200 * time.Millisecond
	cfg.DrainTimeout = time.Second
	return NewPool(cfg)
}

func endlessJobs(_ context.Context, _ string, most int) []int { return make([]int, most) }

func TestPoolRunsOneGoroutinePerJobWithinItsLimits(t *testing.T) {
	const slots, others = 4, 100
	for name, tc := range map[string]struct {
		takesSlot bool
		want      int
	}{
		"plugins only":  {true, slots},
		"built-in only": {false, others + JobsPerSlot*slots},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				var (
					mu            sync.Mutex
					running, peak int
				)
				testPool(PoolConfig[int]{
					Slots: slots, Others: others,
					TakesSlot: func(int) bool { return tc.takesSlot },
					Lease:     endlessJobs,
					Run: func(int) {
						mu.Lock()
						running++
						peak = max(peak, running)
						mu.Unlock()
						time.Sleep(time.Second)
						mu.Lock()
						running--
						mu.Unlock()
					},
				}).Run(ctx)
				if peak != tc.want {
					t.Errorf("%d jobs at the same time, want %d", peak, tc.want)
				}
			})
		})
	}
}

// Slow plugins must not take the place of the built-in checks, nor the reverse.
func TestPoolKeepsBuiltInChecksGoingBesidePlugins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		var next, plugins, builtins atomic.Int64
		testPool(PoolConfig[int]{
			Slots: 4, Others: 100,
			// 40 checks per second, and one in ten is a plugin of 0.5 s.
			TakesSlot: func(j int) bool { return j%10 == 0 },
			Lease: func(context.Context, string, int) []int {
				time.Sleep(25 * time.Millisecond)
				return []int{int(next.Add(1))}
			},
			Run: func(j int) {
				time.Sleep(500 * time.Millisecond)
				if j%10 == 0 {
					plugins.Add(1)
				} else {
					builtins.Add(1)
				}
			},
		}).Run(ctx)
		if done := plugins.Load() + builtins.Load(); done < next.Load()-5 || plugins.Load() == 0 {
			t.Errorf("%d plugins and %d built-in checks done out of %d", plugins.Load(), builtins.Load(), next.Load())
		}
	})
}

// What a Scheduler hands over waits here instead of being run by another daemon.
func TestPoolDoesNotHoardJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		var got atomic.Int64
		testPool(PoolConfig[int]{
			Slots: 4, Others: 1000,
			Lease: func(ctx context.Context, url string, most int) []int {
				got.Add(int64(most))
				return endlessJobs(ctx, url, most)
			},
			Run: func(int) { <-ctx.Done() },
		}).Run(ctx)
		if want := int64(JobsPerSlot * 4); got.Load() != want {
			t.Errorf("%d jobs fetched for 4 slots, want %d", got.Load(), want)
		}
	})
}

func TestPoolRunsWaitingJobsInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		var (
			sent bool
			ran  []int
		)
		testPool(PoolConfig[int]{
			Slots: 1,
			Lease: func(context.Context, string, int) []int {
				if sent {
					return nil
				}
				sent = true
				return []int{1, 2, 3}
			},
			Run: func(j int) { ran = append(ran, j); time.Sleep(time.Second) },
		}).Run(ctx)
		if !slices.Equal(ran, []int{1, 2, 3}) {
			t.Errorf("ran %v", ran)
		}
	})
}

func TestPoolAsksForMoreAsSoonAsQuickJobsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		var ran atomic.Int64
		testPool(PoolConfig[int]{Slots: 10, Lease: endlessJobs, Run: func(int) { ran.Add(1) }}).Run(ctx)
		// Regular rounds alone, every 200 ms, would give 300 of them.
		if got := ran.Load(); got < 2500 {
			t.Errorf("%d jobs in 2 s", got)
		}
	})
}

func TestPoolSharesItsRoomFairly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		urls := []string{"a", "b", "c"}
		var mu sync.Mutex
		asked := map[string]int{}
		p := testPool(PoolConfig[int]{
			Slots:   4,
			Targets: func() []string { return slices.Clone(urls) },
			Lease: func(_ context.Context, url string, most int) []int {
				mu.Lock()
				defer mu.Unlock()
				asked[url] += most
				return nil
			},
		})
		p.busy = 10 // leaves room for 2 jobs, for 3 Schedulers
		for round := 1; round <= 3; round++ {
			p.poll(t.Context())
			synctest.Wait()
			if sum := asked["a"] + asked["b"] + asked["c"]; sum != 2*round {
				t.Fatalf("round %d: %d jobs asked for, want %d", round, sum, 2*round)
			}
		}
		for _, url := range urls {
			if asked[url] != 2 {
				t.Fatalf("unfair rotation: %v", asked)
			}
		}
	})
}

func TestPoolDoesNotWaitForASilentScheduler(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		var ran atomic.Int64
		testPool(PoolConfig[int]{
			Slots:   4,
			Targets: func() []string { return []string{"silent", "healthy"} },
			Lease: func(ctx context.Context, url string, most int) []int {
				if url == "silent" {
					<-ctx.Done()
					return nil
				}
				return make([]int, most)
			},
			Run: func(int) { ran.Add(1) },
		}).Run(ctx)
		if ran.Load() < 100 {
			t.Errorf("%d jobs in 2 s", ran.Load())
		}
	})
}

// Each job is either run or discarded, once, whenever the shutdown comes.
func TestPoolShutdownAccountsForEveryJob(t *testing.T) {
	for _, stopAt := range []int{1, 10, 50, 200} {
		ctx, cancel := context.WithCancel(t.Context())
		var (
			mu     sync.Mutex
			next   int
			seen   = map[int]int{}
			record = func(j int) { mu.Lock(); seen[j]++; mu.Unlock() }
		)
		testPool(PoolConfig[int]{
			Slots: 3, Others: 20,
			TakesSlot: func(j int) bool { return j%2 == 0 },
			Lease: func(_ context.Context, _ string, most int) []int {
				jobs := make([]int, most)
				mu.Lock()
				defer mu.Unlock()
				for i := range jobs {
					next++
					jobs[i] = next
				}
				return jobs
			},
			Run: func(j int) {
				if j == stopAt {
					cancel()
				}
				record(j)
			},
			Discard: record,
		}).Run(ctx)
		cancel()
		if len(seen) != next {
			t.Errorf("stop at %d: %d jobs accounted for, want %d", stopAt, len(seen), next)
		}
		for j, n := range seen {
			if n != 1 {
				t.Errorf("stop at %d: job %d was reported %d times", stopAt, j, n)
			}
		}
	}
}

func TestPoolCutsShortAJobThatDoesNotEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		runCtx, cancelRun := context.WithCancel(t.Context())
		var closed, flushCut bool
		start := time.Now()
		testPool(PoolConfig[int]{
			Slots:        1,
			Lease:        endlessJobs,
			Run:          func(int) { <-runCtx.Done() },
			CancelRun:    cancelRun,
			CloseFlusher: func() { closed = true },
			CancelFlush:  func() { flushCut = true },
		}).Run(ctx)
		if took := time.Since(start); took != 2*time.Second {
			t.Errorf("stopped after %v, want 1 s of work and 1 s of patience", took)
		}
		if !closed || flushCut {
			t.Errorf("results flushed: %v, cut short: %v", closed, flushCut)
		}
	})
}

func TestDistributeSlots(t *testing.T) {
	for _, tc := range []struct{ free, most, n int }{
		{1, 8, 4}, {2, 8, 5}, {7, 8, 3}, {100, 16, 2},
	} {
		totals := make([]int, tc.n)
		for turn := range tc.n {
			sum := 0
			for i, v := range DistributeSlots(tc.free, tc.most, tc.n, uint64(turn)) {
				if v < 0 || v > tc.most {
					t.Fatalf("invalid quota %d for %+v", v, tc)
				}
				sum += v
				totals[i] += v
			}
			if sum > tc.free {
				t.Fatalf("%d slots given for %+v", sum, tc)
			}
		}
		if slices.Min(totals) != slices.Max(totals) {
			t.Fatalf("unfair rotation for %+v: %v", tc, totals)
		}
	}
}
