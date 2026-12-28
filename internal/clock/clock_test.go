// SPDX-License-Identifier: AGPL-3.0-or-later

package clock

import (
	"testing"
	"time"
)

func TestFakeClock_BasicWaitersAndTickers(t *testing.T) {
	start := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	clk := NewFake(start)

	if !clk.Now().Equal(start) {
		t.Fatalf("Now() = %v, want %v", clk.Now(), start)
	}

	// Zero/negative After fires immediately.
	select {
	case ts := <-clk.After(0):
		if !ts.Equal(start) {
			t.Fatalf("After(0) = %v, want %v", ts, start)
		}
	default:
		t.Fatal("After(0) did not fire immediately")
	}

	w := clk.After(5 * time.Second)
	tk := clk.NewTicker(2 * time.Second)
	defer tk.Stop()

	clk.Advance(1 * time.Second)
	select {
	case <-w:
		t.Fatal("waiter fired early")
	case <-tk.C():
		t.Fatal("ticker fired early")
	default:
	}

	clk.Advance(2 * time.Second) // t = +3s
	select {
	case ts := <-tk.C():
		if !ts.Equal(start.Add(2 * time.Second)) {
			t.Fatalf("first tick = %v, want +2s", ts)
		}
	default:
		t.Fatal("expected ticker tick at +3s")
	}

	clk.Advance(2 * time.Second) // t = +5s -> waiter fires and next tick (+4s) fires
	select {
	case ts := <-w:
		if !ts.Equal(start.Add(5 * time.Second)) {
			t.Fatalf("waiter = %v, want +5s", ts)
		}
	default:
		t.Fatal("expected waiter to fire at +5s")
	}
	select {
	case ts := <-tk.C():
		if !ts.Equal(start.Add(4 * time.Second)) {
			t.Fatalf("second tick = %v, want +4s", ts)
		}
	default:
		t.Fatal("expected second tick at +5s")
	}

	// Stop prevents future ticks.
	tk.Stop()
	clk.Advance(10 * time.Second)
	select {
	case ts := <-tk.C():
		t.Fatalf("stopped ticker unexpectedly fired %v", ts)
	default:
	}
}

func TestFakeClock_AdvanceLargeJumpO1(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clk := NewFake(start)

	// Sub-millisecond ticker with a multi-year advance must complete instantaneously in O(1).
	tk := clk.NewTicker(100 * time.Microsecond)
	defer tk.Stop()

	realStart := time.Now()
	jump := 365 * 24 * time.Hour // 1 year = 315,360,000,000 ticks if looped!
	clk.Advance(jump)
	elapsed := time.Since(realStart)
	if elapsed > 200*time.Millisecond {
		t.Fatalf("Advance(1 year) with 100us ticker took %v, expected O(1) (<200ms)", elapsed)
	}

	// Drain the coalesced tick.
	select {
	case <-tk.C():
	default:
		t.Fatal("expected tick after 1-year advance")
	}

	// Verify next tick aligns strictly on interval boundary after clk.Now().
	clk.Advance(50 * time.Microsecond)
	select {
	case ts := <-tk.C():
		t.Fatalf("ticker fired early after 50us: %v", ts)
	default:
	}
	clk.Advance(50 * time.Microsecond)
	select {
	case ts := <-tk.C():
		want := start.Add(jump + 100*time.Microsecond)
		if !ts.Equal(want) {
			t.Fatalf("aligned tick = %v, want %v", ts, want)
		}
	default:
		t.Fatal("expected aligned tick after +100us")
	}

	// Also verify >300-year Set() does not overflow int64.
	clk.Set(start.AddDate(400, 0, 0))
	select {
	case <-tk.C():
	default:
		t.Fatal("expected tick after 400-year Set()")
	}
}
