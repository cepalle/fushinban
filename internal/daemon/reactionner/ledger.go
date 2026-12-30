// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"container/list"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	ledgerTTL             = time.Hour
	ledgerSweepEvery      = time.Minute
	ledgerMaxFinished     = 65536
	ledgerShrinkThreshold = 4096
)

// ledger remembers which alerts this process received. The Scheduler hands an alert over again
// when it did not hear back, because either its answer or our report may have been lost on the
// network. The ledger tells the two apart, so the alert is sent exactly once in both cases.
type ledger struct {
	clk           clock.Clock
	mu            sync.Mutex
	entries       map[string]ledgerEntry
	finishedOrder *list.List
	finished      int
	peak          int
	maxFinished   int
	lastSweep     time.Time
	nextSweepNano atomic.Int64
}

type ledgerEntry struct {
	at     time.Time
	result *domain.NotificationResult // nil while the alert is queued or being sent
	finEl  *list.Element              // non-nil when result != nil and tracked in finishedOrder
}

func newLedger(clk clock.Clock) *ledger {
	now := clk.Now()
	l := &ledger{
		clk:           clk,
		entries:       make(map[string]ledgerEntry),
		finishedOrder: list.New(),
		maxFinished:   ledgerMaxFinished,
		lastSweep:     now,
	}
	l.nextSweepNano.Store(now.Add(ledgerSweepEvery).UnixNano())
	return l
}

func (l *ledger) effectiveMaxFinished() int {
	if l.maxFinished > 0 {
		return l.maxFinished
	}
	return ledgerMaxFinished
}

func (l *ledger) notePeakLocked() {
	if n := len(l.entries); n > l.peak {
		l.peak = n
	}
}

func (l *ledger) maybeShrinkLocked() {
	if len(l.entries) == 0 && l.peak > ledgerShrinkThreshold {
		l.entries = make(map[string]ledgerEntry)
		l.finishedOrder = list.New()
		l.finished = 0
		l.peak = 0
	}
}

func (l *ledger) removeFinishedEntryLocked(id string, e ledgerEntry) {
	if e.finEl != nil && l.finishedOrder != nil {
		l.finishedOrder.Remove(e.finEl)
	}
	if e.result != nil {
		l.finished--
		if l.finished < 0 {
			l.finished = 0
		}
	}
	delete(l.entries, id)
}

func (l *ledger) evictExcessFinishedLocked() {
	limit := l.effectiveMaxFinished()
	for l.finished > limit && l.finishedOrder != nil && l.finishedOrder.Len() > 0 {
		front := l.finishedOrder.Front()
		id := front.Value.(string)
		if e, ok := l.entries[id]; ok {
			l.removeFinishedEntryLocked(id, e)
		} else {
			l.finishedOrder.Remove(front)
		}
	}
}

func (l *ledger) sweepLocked(now time.Time) {
	l.lastSweep = now
	l.nextSweepNano.Store(now.Add(ledgerSweepEvery).UnixNano())
	if l.finishedOrder != nil {
		for el := l.finishedOrder.Front(); el != nil; {
			next := el.Next()
			id := el.Value.(string)
			e, ok := l.entries[id]
			if !ok {
				l.finishedOrder.Remove(el)
			} else if e.result != nil && now.Sub(e.at) >= ledgerTTL {
				l.removeFinishedEntryLocked(id, e)
			}
			el = next
		}
	}
	l.evictExcessFinishedLocked()
	l.maybeShrinkLocked()
}

// sweep drops expired finished entries, enforces the finished-entry hard cap, and recreates
// the map after storm peaks drain to zero.
func (l *ledger) sweep() {
	now := l.clk.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweepLocked(now)
}

// maybeSweep runs sweep at most once per ledgerSweepEvery using a lock-free fast path.
func (l *ledger) maybeSweep() {
	now := l.clk.Now()
	if now.UnixNano() < l.nextSweepNano.Load() {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastSweep) < ledgerSweepEvery {
		l.nextSweepNano.Store(l.lastSweep.Add(ledgerSweepEvery).UnixNano())
		return
	}
	l.sweepLocked(now)
}

// receive registers an alert. It returns true when the alert is new and must be sent. When it
// was already sent, previous is the outcome to report again; it is nil while still in progress.
func (l *ledger) receive(id string) (isNew bool, previous *domain.NotificationResult) {
	if id == "" {
		return true, nil
	}
	now := l.clk.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if e, ok := l.entries[id]; ok {
		return false, e.result
	}
	if now.Sub(l.lastSweep) >= ledgerSweepEvery {
		l.sweepLocked(now)
	}
	l.entries[id] = ledgerEntry{at: now}
	l.notePeakLocked()
	return true, nil
}

// finish records the outcome of an alert. One that never left is forgotten: receiving it
// again is a new attempt.
func (l *ledger) finish(id string, res domain.NotificationResult) {
	if id == "" {
		return
	}
	now := l.clk.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	prev, existed := l.entries[id]
	if !res.Success && res.NotSent {
		if existed {
			l.removeFinishedEntryLocked(id, prev)
			l.maybeShrinkLocked()
		}
		return
	}
	if l.finishedOrder == nil {
		l.finishedOrder = list.New()
	}
	var finEl *list.Element
	if existed && prev.finEl != nil {
		l.finishedOrder.MoveToBack(prev.finEl)
		finEl = prev.finEl
	} else {
		finEl = l.finishedOrder.PushBack(id)
		l.finished++
	}
	l.entries[id] = ledgerEntry{at: now, result: &res, finEl: finEl}
	l.notePeakLocked()
	if l.finished > l.effectiveMaxFinished() {
		// Evict expired entries from the oldest end first before dropping unexpired ones.
		for el := l.finishedOrder.Front(); el != nil && l.finished > l.effectiveMaxFinished(); {
			next := el.Next()
			eid := el.Value.(string)
			if e, ok := l.entries[eid]; ok && e.result != nil && now.Sub(e.at) >= ledgerTTL {
				l.removeFinishedEntryLocked(eid, e)
				el = next
				continue
			}
			break
		}
		l.evictExcessFinishedLocked()
	}
}
