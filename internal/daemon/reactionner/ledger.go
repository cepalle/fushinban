// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"container/list"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
)

const (
	ledgerTTL             = time.Hour
	ledgerMinRetention    = 15 * time.Minute // >= scheduler maxAlertWait; protects offerAgainLocked dedup
	ledgerSweepEvery      = time.Minute
	ledgerMaxFinished     = 65536
	ledgerHardMaxFinished = 524288 // 8x memory-bounded safety ceiling during extreme alert storms
	ledgerShrinkThreshold = 4096
)

// ledger remembers which alerts this process received. The Scheduler hands an alert over again
// when it did not hear back, because either its answer or our report may have been lost on the
// network. The ledger tells the two apart, so the alert is sent exactly once in both cases.
type ledger struct {
	clk             clock.Clock
	logger          *slog.Logger
	mu              sync.Mutex
	entries         map[string]ledgerEntry
	finishedOrder   *list.List
	finished        int
	peak            int
	maxFinished     int
	hardMaxFinished int
	warnedSoftCap   bool
	warnedHardCap   bool
	lastSweep       time.Time
	nextSweepNano   atomic.Int64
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

func (l *ledger) effectiveHardMaxFinished() int {
	if l.hardMaxFinished > 0 {
		return max(l.hardMaxFinished, l.effectiveMaxFinished())
	}
	if l.maxFinished > 0 {
		return max(l.maxFinished*8, l.maxFinished)
	}
	return max(ledgerHardMaxFinished, ledgerMaxFinished)
}

type ledgerEvictWarning struct {
	soft      bool
	hard      bool
	finished  int
	softLimit int
	hardLimit int
}

func (l *ledger) emitWarning(w ledgerEvictWarning) {
	if !w.soft && !w.hard {
		return
	}
	log := l.logger
	if log == nil {
		log = slog.Default()
	}
	if w.hard {
		log.Warn("reactionner alert ledger reached hard safety ceiling; evicting entries younger than maxAlertWait",
			"finished", w.finished, "soft_limit", w.softLimit, "hard_limit", w.hardLimit, "min_retention", ledgerMinRetention)
		return
	}
	log.Warn("reactionner alert ledger exceeded soft capacity; retaining entries younger than maxAlertWait to prevent duplicate sends",
		"finished", w.finished, "soft_limit", w.softLimit, "hard_limit", w.hardLimit, "min_retention", ledgerMinRetention)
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

func (l *ledger) purgeFinishedOlderThanLocked(now time.Time, minAge time.Duration, stopAt int) {
	if l.finishedOrder == nil {
		return
	}
	for el := l.finishedOrder.Front(); el != nil && l.finished > stopAt; {
		next := el.Next()
		id := el.Value.(string)
		e, ok := l.entries[id]
		if !ok {
			l.finishedOrder.Remove(el)
			el = next
			continue
		}
		if e.result != nil && now.Sub(e.at) >= minAge {
			l.removeFinishedEntryLocked(id, e)
			el = next
			continue
		}
		break
	}
}

func (l *ledger) evictExcessFinishedLocked(now time.Time) ledgerEvictWarning {
	softLimit := l.effectiveMaxFinished()
	hardLimit := l.effectiveHardMaxFinished()
	if l.finished <= softLimit {
		l.warnedSoftCap = false
		l.warnedHardCap = false
		return ledgerEvictWarning{}
	}

	// 1. Purge expired entries (>= ledgerTTL) first.
	l.purgeFinishedOlderThanLocked(now, ledgerTTL, 0)
	if l.finished <= softLimit {
		l.warnedSoftCap = false
		l.warnedHardCap = false
		return ledgerEvictWarning{}
	}

	// 2. Evict entries older than maxAlertWait (ledgerMinRetention) down to softLimit.
	//    Entries older than maxAlertWait can no longer be re-offered by offerAgainLocked.
	l.purgeFinishedOlderThanLocked(now, ledgerMinRetention, softLimit)
	if l.finished <= softLimit {
		l.warnedSoftCap = false
		l.warnedHardCap = false
		return ledgerEvictWarning{}
	}

	// 3. Remaining entries above softLimit are younger than maxAlertWait: keep them up to
	//    hardLimit so offerAgainLocked cannot trigger duplicate sends within maxAlertWait.
	var warn ledgerEvictWarning
	if !l.warnedSoftCap {
		l.warnedSoftCap = true
		warn.soft = true
		warn.finished = l.finished
		warn.softLimit = softLimit
		warn.hardLimit = hardLimit
	}
	if l.finished > hardLimit && l.finishedOrder != nil {
		for l.finished > hardLimit && l.finishedOrder.Len() > 0 {
			front := l.finishedOrder.Front()
			id := front.Value.(string)
			if e, ok := l.entries[id]; ok {
				l.removeFinishedEntryLocked(id, e)
			} else {
				l.finishedOrder.Remove(front)
			}
		}
		if !l.warnedHardCap {
			l.warnedHardCap = true
			warn.hard = true
			warn.finished = l.finished
			warn.softLimit = softLimit
			warn.hardLimit = hardLimit
		}
	}
	return warn
}

func (l *ledger) sweepLocked(now time.Time) ledgerEvictWarning {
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
	warn := l.evictExcessFinishedLocked(now)
	l.maybeShrinkLocked()
	return warn
}

// sweep drops expired finished entries, enforces the finished-entry retention bounds, and recreates
// the map after storm peaks drain to zero.
func (l *ledger) sweep() {
	now := l.clk.Now()
	l.mu.Lock()
	warn := l.sweepLocked(now)
	l.mu.Unlock()
	l.emitWarning(warn)
}

// maybeSweep runs sweep at most once per ledgerSweepEvery using a lock-free fast path.
func (l *ledger) maybeSweep() {
	now := l.clk.Now()
	if now.UnixNano() < l.nextSweepNano.Load() {
		return
	}
	l.mu.Lock()
	if now.Sub(l.lastSweep) < ledgerSweepEvery {
		l.nextSweepNano.Store(l.lastSweep.Add(ledgerSweepEvery).UnixNano())
		l.mu.Unlock()
		return
	}
	warn := l.sweepLocked(now)
	l.mu.Unlock()
	l.emitWarning(warn)
}

// receive registers an alert. It returns true when the alert is new and must be sent. When it
// was already sent, previous is the outcome to report again; it is nil while still in progress.
func (l *ledger) receive(id string) (isNew bool, previous *domain.NotificationResult) {
	if id == "" {
		return true, nil
	}
	now := l.clk.Now()
	var warn ledgerEvictWarning
	l.mu.Lock()
	if e, ok := l.entries[id]; ok {
		l.mu.Unlock()
		return false, e.result
	}
	if now.Sub(l.lastSweep) >= ledgerSweepEvery {
		warn = l.sweepLocked(now)
	}
	l.entries[id] = ledgerEntry{at: now}
	l.notePeakLocked()
	l.mu.Unlock()
	l.emitWarning(warn)
	return true, nil
}

// finish records the outcome of an alert. One that never left is forgotten: receiving it
// again is a new attempt.
func (l *ledger) finish(id string, res domain.NotificationResult) {
	if id == "" {
		return
	}
	now := l.clk.Now()
	var warn ledgerEvictWarning
	l.mu.Lock()
	prev, existed := l.entries[id]
	if !res.Success && res.NotSent {
		if existed {
			l.removeFinishedEntryLocked(id, prev)
			l.maybeShrinkLocked()
		}
		l.mu.Unlock()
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
		warn = l.evictExcessFinishedLocked(now)
	}
	l.mu.Unlock()
	l.emitWarning(warn)
}
