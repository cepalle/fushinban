// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	ledgerTTL        = time.Hour
	ledgerSweepEvery = time.Minute
)

// ledger remembers which alerts this process received. The Scheduler hands an alert over again
// when it did not hear back, because either its answer or our report may have been lost on the
// network. The ledger tells the two apart, so the alert is sent exactly once in both cases.
type ledger struct {
	clk       clock.Clock
	mu        sync.Mutex
	entries   map[string]ledgerEntry
	lastSweep time.Time
}

type ledgerEntry struct {
	at     time.Time
	result *domain.NotificationResult // nil while the alert is queued or being sent
}

func newLedger(clk clock.Clock) *ledger {
	return &ledger{clk: clk, entries: make(map[string]ledgerEntry), lastSweep: clk.Now()}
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
		l.lastSweep = now
		for k, e := range l.entries {
			if e.result != nil && now.Sub(e.at) >= ledgerTTL {
				delete(l.entries, k)
			}
		}
	}
	l.entries[id] = ledgerEntry{at: now}
	return true, nil
}

// finish records the outcome of an alert. One that never left is forgotten: receiving it
// again is a new attempt.
func (l *ledger) finish(id string, res domain.NotificationResult) {
	if id == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !res.Success && res.NotSent {
		delete(l.entries, id)
		return
	}
	l.entries[id] = ledgerEntry{at: l.clk.Now(), result: &res}
}
