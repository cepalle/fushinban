// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"math"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func appendBroks(b *brokLog, n int) {
	b.brokMu.Lock()
	defer b.brokMu.Unlock()
	for range n {
		b.appendBrokLocked(domain.Brok{Type: domain.BrokPerfdata})
	}
}

func TestEventsWaitForALateBroker(t *testing.T) {
	const burst = 5 * keptBroks
	slice := &domain.RealmConfigSlice{Realm: "All", Hosts: []domain.Host{{Name: "web", Realm: "All"}}}
	s, _ := newLoadedScheduler(t, time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC), slice, nil)
	first := s.LastBrokSeq()
	appendBroks(&s.brokLog, 1)
	appendBroks(&s.brokLog, burst)

	after := first + 1
	for range burst / 2000 {
		resp := s.FetchBroks(after, 2000)
		if resp.Reset || len(resp.Broks) != 2000 || resp.Broks[0].Seq != after+1 {
			t.Fatalf("events after %d were lost: %d read, reset=%v", after, len(resp.Broks), resp.Reset)
		}
		after += 2000
	}

	// Once read, only the usual number of events remains, and the memory is given back.
	s.FetchBroks(s.LastBrokSeq(), 1)
	for range 5 {
		appendBroks(&s.brokLog, 1)
	}
	if s.brokCount > keptBroks || s.brokCount < keptBroks/2 {
		t.Errorf("%d events kept", s.brokCount)
	}
	if len(s.brokRing) > 4*keptBroks {
		t.Errorf("a buffer of %d events remains", len(s.brokRing))
	}
	if got := s.FetchBroks(s.LastBrokSeq()-10, 100); got.Reset || len(got.Broks) != 10 {
		t.Errorf("recent events are gone: %d read, reset=%v", len(got.Broks), got.Reset)
	}
}

func TestLateEventsStayWithinTheirLimits(t *testing.T) {
	b := newBrokLog(3*keptBroks, 0, time.Now())
	appendBroks(&b, 4*keptBroks)
	if b.brokCount != 3*keptBroks {
		t.Errorf("%d events for a limit of %d", b.brokCount, 3*keptBroks)
	}
	b = newBrokLog(0, 1<<20, time.Now())
	appendBroks(&b, keptBroks)
	if b.brokBytes > 1<<20 {
		t.Errorf("%d bytes for a limit of 1 MiB", b.brokBytes)
	}
}

func TestLateEventsTakeAPartOfTheMemory(t *testing.T) {
	for limit, want := range map[int64]int64{
		math.MaxInt64: 512 << 20,
		1 << 30:       256 << 20,
		100 << 20:     64 << 20,
	} {
		if got := brokBytesWithin(limit); got != want {
			t.Errorf("limit of %d: got %d, want %d", limit, got, want)
		}
	}
}

func TestStartupDelay(t *testing.T) {
	for _, tc := range []struct {
		i, count       int
		interval, want time.Duration
	}{
		{0, 1, time.Minute, 0},
		{5, 10, time.Minute, 1500 * time.Millisecond},
		{3000, 6000, time.Minute, 1500 * time.Millisecond},
		{125_000, 250_000, 5 * time.Minute, 62500 * time.Millisecond},
		{249_999, 250_000, 5 * time.Minute, 124999500 * time.Microsecond},
		{249_999, 250_000, time.Minute, 4999500 * time.Microsecond},
		{249_999, 250_000, 0, 124999500 * time.Microsecond},
	} {
		if got := startupDelay(tc.i, tc.count, tc.interval); got != tc.want {
			t.Errorf("%d of %d every %s: got %s, want %s", tc.i, tc.count, tc.interval, got, tc.want)
		}
	}
}
