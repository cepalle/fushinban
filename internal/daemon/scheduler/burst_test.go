// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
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
	if s.broks.n > keptBroks || s.broks.n < keptBroks/2 {
		t.Errorf("%d events kept", s.broks.n)
	}
	if got := len(s.broks.blocks) * brokBlock; got > keptBroks+2*brokBlock {
		t.Errorf("a buffer of %d events remains", got)
	}
	if got := s.FetchBroks(s.LastBrokSeq()-10, 100); got.Reset || len(got.Broks) != 10 {
		t.Errorf("recent events are gone: %d read, reset=%v", len(got.Broks), got.Reset)
	}
}

func TestLateEventsStayWithinTheirLimits(t *testing.T) {
	b := newBrokLog(3*keptBroks, 0, time.Now())
	appendBroks(&b, 4*keptBroks)
	if b.broks.n != 3*keptBroks {
		t.Errorf("%d events for a limit of %d", b.broks.n, 3*keptBroks)
	}
	b = newBrokLog(0, 1<<20, time.Now())
	appendBroks(&b, keptBroks)
	if b.brokBytes > 1<<20 {
		t.Errorf("%d bytes for a limit of 1 MiB", b.brokBytes)
	}
}

func TestLateEventsTakeAPartOfTheMemory(t *testing.T) {
	for budget, want := range map[int64]int64{
		128 << 30: 32 << 30,
		1 << 30:   256 << 20,
		100 << 20: 64 << 20,
	} {
		if got := lateBrokBytes(budget); got != want {
			t.Errorf("budget of %d: got %d, want %d", budget, got, want)
		}
	}
}

// drain reads all the events after the given one, as a Broker does. It returns the numbers of the
// measurements, and how many snapshots came.
func drain(t *testing.T, s *Daemon, after uint64) (seqs []uint64, snapshots int) {
	t.Helper()
	s.lastBrokDone = nil // appendBroks numbers events without it
	for range 1000 {
		resp := s.FetchBroks(after, 2000)
		if len(resp.Broks) == 0 {
			return seqs, snapshots
		}
		for _, b := range resp.Broks {
			switch b.Type {
			case domain.BrokPerfdata:
				seqs = append(seqs, b.Seq)
			case domain.BrokInitialSync:
				snapshots++
			default:
			}
		}
		after = resp.Broks[len(resp.Broks)-1].Seq
	}
	t.Fatal("the Broker never catches up")
	return nil, 0
}

func TestALateBrokerLosesNothingWhenTheConfigurationChanges(t *testing.T) {
	const n = 7500
	slice := &domain.RealmConfigSlice{Realm: "All", Hosts: []domain.Host{{Name: "web", Realm: "All"}}}
	s, _ := newLoadedScheduler(t, time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC), slice, nil)
	first := s.LastBrokSeq()
	appendBroks(&s.brokLog, n)
	s.brokMu.Lock()
	s.brokSeq++
	s.syncResetSeq = s.brokSeq
	s.brokMu.Unlock()
	appendBroks(&s.brokLog, n)

	if seqs, snapshots := drain(t, s, first); len(seqs) != 2*n || snapshots != 1 {
		t.Errorf("%d measurements read out of %d, and %d snapshots", len(seqs), 2*n, snapshots)
	}
}

func TestOnlyTheOldestEventsAreLostWhenTheBufferIsFull(t *testing.T) {
	const kept = 9000
	slice := &domain.RealmConfigSlice{Realm: "All", Hosts: []domain.Host{{Name: "web", Realm: "All"}}}
	s, _ := newLoadedScheduler(t, time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC), slice, nil)
	first := s.LastBrokSeq()
	s.maxBroks = kept
	appendBroks(&s.brokLog, 3*kept)

	seqs, snapshots := drain(t, s, first+1)
	if len(seqs) != kept || seqs[0] != s.LastBrokSeq()-kept+1 || snapshots != 1 {
		t.Errorf("%d measurements read out of %d, and %d snapshots", len(seqs), kept, snapshots)
	}
}

func TestBrokQueue(t *testing.T) {
	var q brokQueue
	next, want := uint64(1), uint64(1)
	for round := range 50 {
		for range 700 + round {
			q.push(domain.Brok{Seq: next})
			next++
		}
		for range 650 {
			if got := q.pop().Seq; got != want {
				t.Fatalf("got event %d, want %d", got, want)
			}
			want++
		}
		if i := q.after(want + 3); q.at(i).Seq != want+4 {
			t.Fatalf("event %d found instead of %d", q.at(i).Seq, want+4)
		}
	}
	for q.n > 0 {
		q.pop()
	}
	if len(q.blocks) > 1 {
		t.Errorf("%d blocks remain for no event", len(q.blocks))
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
