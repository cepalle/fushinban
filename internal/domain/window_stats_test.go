// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"math"
	"sync"
	"testing"
	"time"
)

func TestLatencyWindow_P95AccuracyAndExpiry(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name      string
		samples   []float64
		advance   time.Duration
		wantMin   float64
		wantMax   float64
		wantCount int64
	}{
		{
			name:      "empty window returns zero",
			samples:   nil,
			wantMin:   0,
			wantMax:   0,
			wantCount: 0,
		},
		{
			name:      "zero-only samples",
			samples:   []float64{0, 0, 0},
			wantMin:   0,
			wantMax:   0,
			wantCount: 3,
		},
		{
			name:      "sub-millisecond samples",
			samples:   []float64{0.1, 0.2, 0.3, 0.5, 0.8},
			wantMin:   0.65,
			wantMax:   0.95,
			wantCount: 5,
		},
		{
			name: "uniform 1..100ms has p95 near 95ms",
			samples: func() []float64 {
				out := make([]float64, 100)
				for i := range out {
					out[i] = float64(i + 1)
				}
				return out
			}(),
			wantMin:   91,
			wantMax:   99,
			wantCount: 100,
		},
		{
			name:      "large outlier tail",
			samples:   []float64{10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 2500},
			wantMin:   10,
			wantMax:   2700,
			wantCount: 20,
		},
		{
			name:      "samples expire after 60 seconds",
			samples:   []float64{50, 100, 200},
			advance:   60 * time.Second,
			wantMin:   0,
			wantMax:   0,
			wantCount: 0,
		},
		{
			name:      "samples remain active at 59 seconds",
			samples:   []float64{50, 100, 200},
			advance:   59 * time.Second,
			wantMin:   180,
			wantMax:   220,
			wantCount: 3,
		},
		{
			name:      "overflow beyond 2^20ms clamps to max",
			samples:   []float64{latencyMaxMs * 2},
			wantMin:   latencyMaxMs,
			wantMax:   latencyMaxMs,
			wantCount: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := NewLatencyWindow(1)
			for _, v := range tc.samples {
				w.Record(base, v)
			}
			now := base.Add(tc.advance)
			if got := w.Count(now); got != tc.wantCount {
				t.Fatalf("Count = %d, want %d", got, tc.wantCount)
			}
			p95 := w.P95(now)
			if p95 < tc.wantMin || p95 > tc.wantMax {
				t.Fatalf("P95 = %.3f, want in [%.3f, %.3f]", p95, tc.wantMin, tc.wantMax)
			}
		})
	}
}

func TestDualLatencyWindow_1mAnd5mRollover(t *testing.T) {
	var d DualLatencyWindow
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// Record 20 slow samples (500ms) at t=0.
	for range 20 {
		d.Record(base, 500)
	}
	// Advance 90s: expired from 1m window, still present in 5m window.
	t90 := base.Add(90 * time.Second)
	for range 20 {
		d.Record(t90, 20)
	}
	if p1 := d.P951m(t90); p1 < 18 || p1 > 24 {
		t.Fatalf("expected 1m p95 near 20ms after 90s, got %.2f", p1)
	}
	if p5 := d.P955m(t90); p5 < 460 || p5 > 540 {
		t.Fatalf("expected 5m p95 near 500ms after 90s, got %.2f", p5)
	}

	// Advance 6 minutes past t=0 (4m30s past t=90s): 500ms samples expired from 5m too.
	t360 := base.Add(6 * time.Minute)
	if p1 := d.P951m(t360); p1 != 0 {
		t.Fatalf("expected 1m p95 == 0 after idle period, got %.2f", p1)
	}
	if p5 := d.P955m(t360); p5 < 18 || p5 > 24 {
		t.Fatalf("expected 5m p95 near 20ms after t=0 expired, got %.2f", p5)
	}
}

func TestCounterWindow_Sliding1m(t *testing.T) {
	var c CounterWindow
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	c.Inc(base)
	c.Add(base.Add(10*time.Second), 4)
	c.Add(base.Add(59*time.Second), 2)

	if got := c.Sum(base.Add(59 * time.Second)); got != 7 {
		t.Fatalf("Sum at +59s = %d, want 7", got)
	}
	if got := c.Sum(base.Add(60 * time.Second)); got != 6 {
		t.Fatalf("Sum at +60s = %d, want 6 (t=0 expired)", got)
	}
	if got := c.Sum(base.Add(70 * time.Second)); got != 2 {
		t.Fatalf("Sum at +70s = %d, want 2 (t=10s expired)", got)
	}
	if got := c.Sum(base.Add(120 * time.Second)); got != 0 {
		t.Fatalf("Sum at +120s = %d, want 0", got)
	}
}

func TestWindowStats_InvalidValuesAndSnapshot(t *testing.T) {
	var ws WindowStats
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	ws.Exec.Record(now, math.NaN())
	ws.Exec.Record(now, math.Inf(1))
	ws.Exec.Record(now, -5)
	ws.Exec.Record(now, 42.5)
	ws.Latency.Record(now, 15.25)
	ws.Timeouts.Add(now, 3)
	ws.Overdue.Store(12)

	snap := ws.Snapshot(now)
	if snap.ExecP951mMs <= 0 || snap.ExecP955mMs <= 0 {
		t.Fatalf("expected positive exec p95, got %+v", snap)
	}
	if snap.LatencyP951mMs <= 0 || snap.LatencyP955mMs <= 0 {
		t.Fatalf("expected positive latency p95, got %+v", snap)
	}
	if snap.Timeouts1m != 3 || snap.OverdueChecks != 12 {
		t.Fatalf("unexpected counters in snapshot: %+v", snap)
	}
}

func TestWindowStats_ConcurrentZeroAlloc(t *testing.T) {
	var ws WindowStats
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// Verify zero heap allocations on hot path and snapshot.
	if allocs := testing.AllocsPerRun(200, func() {
		ws.Exec.Record(base, 12.34)
		ws.Latency.Record(base, 4.56)
		ws.Timeouts.Inc(base)
		_ = ws.Snapshot(base)
	}); allocs != 0 {
		t.Fatalf("expected 0 allocs/op on sliding window hot path + snapshot, got %.1f", allocs)
	}

	// Race stress across concurrent writers & readers advancing across slice rollovers.
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 500 {
				ts := base.Add(time.Duration((i+id)%120) * time.Second)
				ws.Exec.Record(ts, float64((i*7+id)%300))
				ws.Latency.Record(ts, float64((i*3+id)%150))
				if i%10 == 0 {
					ws.Timeouts.Inc(ts)
				}
				if i%25 == 0 {
					_ = ws.Snapshot(ts)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestWindowStats_BackwardClockStepResyncsCleanly(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 10, 0, 0, time.UTC)

	t.Run("5-minute backward jump landing on identical slice index", func(t *testing.T) {
		var ws WindowStats
		for range 10 {
			ws.Exec.Record(base, 500)
		}
		ws.Timeouts.Add(base, 4)

		// Step wall-clock backward by exactly 5 minutes (300s == 5 * 60s -> same slice index!).
		steppedBack := base.Add(-5 * time.Minute)
		ws.Exec.Record(steppedBack, 25)
		ws.Timeouts.Add(steppedBack, 2)

		if got := ws.Exec.Count1m(steppedBack); got != 1 {
			t.Fatalf("1m count after 5m backward step = %d, want 1", got)
		}
		if p1 := ws.Exec.P951m(steppedBack); p1 < 20 || p1 > 30 {
			t.Fatalf("1m p95 after 5m backward step = %.2f, want near 25ms", p1)
		}
		if got := ws.Exec.Count5m(steppedBack); got != 1 {
			t.Fatalf("5m count after 5m backward step = %d, want 1", got)
		}
		if p5 := ws.Exec.P955m(steppedBack); p5 < 20 || p5 > 30 {
			t.Fatalf("5m p95 after 5m backward step = %.2f, want near 25ms", p5)
		}
		if got := ws.Timeouts.Sum(steppedBack); got != 2 {
			t.Fatalf("Timeouts1m after 5m backward step = %d, want 2", got)
		}
	})

	t.Run("30-second backward jump clears future slices and preserves earlier window", func(t *testing.T) {
		w := NewLatencyWindow(1)
		var c CounterWindow

		w.Record(base.Add(-40*time.Second), 40)
		c.Add(base.Add(-40*time.Second), 1)

		// Advance to base and record a future sample before NTP steps clock back 30s.
		w.Record(base, 800)
		c.Add(base, 9)

		stepped := base.Add(-30 * time.Second)
		w.Record(stepped, 60)
		c.Add(stepped, 2)

		if got := w.Count(stepped); got != 2 {
			t.Fatalf("Count after 30s backward step = %d, want 2 (-40s preserved + -30s recorded)", got)
		}
		if p95 := w.P95(stepped); p95 < 50 || p95 > 70 {
			t.Fatalf("P95 after 30s backward step = %.2f, want near 60ms (future 800ms cleared)", p95)
		}
		if got := c.Sum(stepped); got != 3 {
			t.Fatalf("CounterWindow.Sum after 30s backward step = %d, want 3 (1 + 2)", got)
		}

		// When wall clock advances back to base, the stale pre-step 800ms/9-count slice must stay cleared.
		if got := w.Count(base); got != 2 {
			t.Fatalf("Count after catching up to base = %d, want 2", got)
		}
		if got := c.Sum(base); got != 3 {
			t.Fatalf("CounterWindow.Sum after catching up to base = %d, want 3", got)
		}
	})
}
