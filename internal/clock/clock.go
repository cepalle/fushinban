// SPDX-License-Identifier: AGPL-3.0-or-later

package clock

import (
	"math"
	"sync"
	"time"
)

// Ticker abstracts time.Ticker for deterministic tests.
type Ticker interface {
	C() <-chan time.Time
	Stop()
}

// Clock abstracts wall-clock operations for deterministic scheduling and FSM tests.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
	NewTicker(d time.Duration) Ticker
}

// RealClock uses the standard library time package.
type RealClock struct{}

func (RealClock) Now() time.Time                         { return time.Now().UTC() }
func (RealClock) After(d time.Duration) <-chan time.Time { return time.After(d) }
func (RealClock) NewTicker(d time.Duration) Ticker       { return realTicker{t: time.NewTicker(d)} }

type realTicker struct{ t *time.Ticker }

func (r realTicker) C() <-chan time.Time { return r.t.C }
func (r realTicker) Stop()               { r.t.Stop() }

type fakeWaiter struct {
	deadline time.Time
	ch       chan time.Time
}

type fakeTicker struct {
	parent   *FakeClock
	interval time.Duration
	next     time.Time
	ch       chan time.Time
	stopped  bool
}

func (f *fakeTicker) C() <-chan time.Time { return f.ch }

func (f *fakeTicker) Stop() {
	f.parent.mu.Lock()
	defer f.parent.mu.Unlock()
	f.stopped = true
}

// FakeClock is a thread-safe controllable clock for deterministic tests.
type FakeClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []*fakeWaiter
	tickers []*fakeTicker
}

// NewFake creates a FakeClock initialized at t (converted to UTC).
func NewFake(t time.Time) *FakeClock {
	return &FakeClock{now: t.UTC()}
}

func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *FakeClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	defer c.mu.Unlock()
	if d <= 0 {
		ch <- c.now
		return ch
	}
	c.waiters = append(c.waiters, &fakeWaiter{deadline: c.now.Add(d), ch: ch})
	return ch
}

func (c *FakeClock) NewTicker(d time.Duration) Ticker {
	if d <= 0 {
		d = time.Millisecond
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ft := &fakeTicker{
		parent:   c,
		interval: d,
		next:     c.now.Add(d),
		ch:       make(chan time.Time, 1),
	}
	c.tickers = append(c.tickers, ft)
	return ft
}

// Advance moves the clock forward by d and fires elapsed waiters and tickers.
func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.fireLocked()
}

// Set sets the clock to t (UTC) and fires any elapsed waiters and tickers.
func (c *FakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t.UTC()
	c.fireLocked()
}

func (c *FakeClock) fireLocked() {
	remWaiters := c.waiters[:0]
	for _, w := range c.waiters {
		if !w.deadline.After(c.now) {
			w.ch <- c.now
			close(w.ch)
			continue
		}
		remWaiters = append(remWaiters, w)
	}
	c.waiters = remWaiters

	remTickers := c.tickers[:0]
	for _, t := range c.tickers {
		if t.stopped {
			continue
		}
		if !t.next.After(c.now) {
			select {
			case t.ch <- t.next:
			default:
			}
			// Advance t.next past c.now in O(1) arithmetic instead of stepping one tick at a time
			// (outer loop only repeats if the jump exceeds ~292 years, avoiding int64 overflow).
			maxSteps := int64(math.MaxInt64) / int64(t.interval)
			if maxSteps < 1 {
				maxSteps = 1
			}
			for !t.next.After(c.now) {
				diff := c.now.Sub(t.next)
				steps := int64(diff/t.interval) + 1
				if steps > maxSteps {
					steps = maxSteps
				}
				t.next = t.next.Add(time.Duration(steps * int64(t.interval)))
			}
		}
		remTickers = append(remTickers, t)
	}
	c.tickers = remTickers
}
