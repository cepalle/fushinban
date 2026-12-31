// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"context"
	"slices"
	"sync"
	"time"
)

const (
	// JobsPerSlot is how many jobs a Pool keeps for each slot: the one that runs, and the next
	// ones, so that a slot never waits for a Scheduler. More would wait here for too long, while
	// another daemon could run them.
	JobsPerSlot = 3

	maxLease     = 512                   // jobs asked to one Scheduler at once
	minSlotShare = 1.0 / 8               // jobs that take a slot are never assumed rarer than this
	minPollGap   = 20 * time.Millisecond // between two rounds of requests
)

// PoolConfig tells a Pool where its jobs come from and how to run them.
type PoolConfig[J any] struct {
	// Slots is how many of the jobs for which TakesSlot is true run at the same time. The next
	// ones wait for their turn, in order. Others is how many of the other jobs run at the same time.
	Slots     int
	Others    int
	TakesSlot func(J) bool

	PollPeriod   time.Duration
	DrainTimeout time.Duration

	Targets func() []string // the Schedulers to ask, in a slice the Pool may change
	Lease   func(ctx context.Context, schedURL string, most int) []J
	Run     func(J)
	Discard func(J) // gets each job that a shutdown keeps from running

	CancelRun    func() // cuts short the jobs still running after DrainTimeout
	CloseFlusher func()
	CancelFlush  func()
}

// Pool fetches jobs from the Schedulers and runs each one in its own goroutine.
type Pool[J any] struct {
	cfg    PoolConfig[J]
	wake   chan struct{}
	leases sync.WaitGroup
	jobs   sync.WaitGroup

	mu       sync.Mutex
	asked    map[string]bool // the Schedulers that have not answered yet
	reserved int             // jobs their answers may bring
	turn     uint64
	received uint64
	others   int // running jobs without a slot
	busy     int // running jobs with a slot
	waiting  []J // jobs waiting for a slot
	// Decaying counts of the jobs received, and of those that take a slot. All of them are
	// expected to take one until the first answers tell otherwise.
	recent, recentSlots float64
}

// NewPool returns a Pool to be started with Run.
func NewPool[J any](cfg PoolConfig[J]) *Pool[J] {
	return &Pool[J]{
		cfg:         cfg,
		wake:        make(chan struct{}, 1),
		asked:       make(map[string]bool),
		recent:      1,
		recentSlots: 1,
	}
}

// Run fetches and runs jobs until ctx is canceled. It then discards the jobs not started, leaves
// DrainTimeout to the others, and flushes the results within a bounded time.
func (p *Pool[J]) Run(ctx context.Context) {
	p.fetch(ctx)
	p.leases.Wait()

	p.mu.Lock()
	unstarted := p.waiting
	p.waiting = nil
	p.mu.Unlock()
	for _, job := range unstarted {
		p.cfg.Discard(job)
	}

	drain := time.AfterFunc(p.cfg.DrainTimeout, p.cfg.CancelRun)
	p.jobs.Wait()
	drain.Stop()

	flush := time.AfterFunc(max(min(p.cfg.DrainTimeout, maxFlushGrace), minFlushGrace), p.cfg.CancelFlush)
	p.cfg.CloseFlusher()
	flush.Stop()
}

func (p *Pool[J]) fetch(ctx context.Context) {
	backoff := NewAdaptivePollBackoff(p.cfg.PollPeriod, 0)
	timer := time.NewTimer(backoff.Current())
	defer timer.Stop()
	var (
		last time.Time
		seen uint64
	)
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if received, idle := p.activity(); idle && received == seen {
				backoff.RecordIdle()
			} else {
				seen = received
				backoff.Reset()
			}
		case <-p.wake:
			backoff.Reset()
			if early := minPollGap - time.Since(last); early > 0 {
				timer.Reset(early) // quick jobs must not wait for the next regular round
				continue
			}
		}
		last = time.Now()
		p.poll(ctx)
		timer.Reset(backoff.Current())
	}
}

func (p *Pool[J]) activity() (received uint64, idle bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.received, p.others+p.busy == 0
}

// poll asks for jobs to every Scheduler that has answered the previous request, without waiting:
// one that does not answer must not delay the others.
func (p *Pool[J]) poll(ctx context.Context) {
	targets := p.cfg.Targets()
	p.mu.Lock()
	defer p.mu.Unlock()
	targets = slices.DeleteFunc(targets, func(u string) bool { return p.asked[u] })
	quotas := DistributeSlots(p.roomLocked(), maxLease, len(targets), p.turn)
	if quotas == nil {
		return
	}
	p.turn++
	for i, schedURL := range targets {
		most := quotas[i]
		if most <= 0 {
			continue
		}
		p.asked[schedURL] = true
		p.reserved += most
		p.leases.Go(func() {
			jobs := p.cfg.Lease(ctx, schedURL, most)
			p.accept(ctx, schedURL, most, jobs)
		})
	}
}

// roomLocked returns how many jobs to ask for. Which ones take a slot is only known once they are
// here, so their share among the recent ones tells how many will.
func (p *Pool[J]) roomLocked() int {
	slots := JobsPerSlot*p.cfg.Slots - p.busy - len(p.waiting)
	total := JobsPerSlot*p.cfg.Slots + p.cfg.Others - p.busy - len(p.waiting) - p.others
	share := max(p.recentSlots/p.recent, minSlotShare)
	return min(total, int(float64(slots)/share)) - p.reserved
}

// accept starts the jobs a Scheduler answered with, or queues them for a slot.
func (p *Pool[J]) accept(ctx context.Context, schedURL string, most int, jobs []J) {
	takesSlot := make([]bool, len(jobs)) // found out of the lock: it may read the disk
	for i, job := range jobs {
		takesSlot[i] = p.cfg.TakesSlot(job)
	}
	p.mu.Lock()
	p.reserved -= most
	delete(p.asked, schedURL)
	if len(jobs) == 0 {
		p.mu.Unlock()
		return
	}
	p.received += uint64(len(jobs))
	p.recent = p.recent*0.9 + float64(len(jobs))
	p.recentSlots *= 0.9
	for i, job := range jobs {
		switch {
		case !takesSlot[i]:
			p.others++
			p.jobs.Go(func() { p.runOther(ctx, job) })
			continue
		case p.busy < p.cfg.Slots:
			p.busy++
			p.jobs.Go(func() { p.runInSlot(ctx, job) })
		default:
			p.waiting = append(p.waiting, job)
		}
		p.recentSlots++
	}
	p.mu.Unlock()
	if len(jobs) >= most {
		p.askMore() // the Scheduler probably has others
	}
}

func (p *Pool[J]) runOther(ctx context.Context, job J) {
	p.run(ctx, job)
	p.mu.Lock()
	p.others--
	p.mu.Unlock()
	p.askMore()
}

// runInSlot runs a job, then those that wait, until none is left.
func (p *Pool[J]) runInSlot(ctx context.Context, job J) {
	for more := true; more; {
		p.run(ctx, job)
		p.mu.Lock()
		if more = len(p.waiting) > 0 && ctx.Err() == nil; more {
			var none J
			job, p.waiting[0] = p.waiting[0], none
			p.waiting = p.waiting[1:]
		} else {
			p.busy--
		}
		p.mu.Unlock()
		p.askMore()
	}
}

func (p *Pool[J]) run(ctx context.Context, job J) {
	if ctx.Err() != nil {
		p.cfg.Discard(job)
		return
	}
	p.cfg.Run(job)
}

func (p *Pool[J]) askMore() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}
