// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	// ingestWarnEvery limits how often the same reading problem is logged.
	ingestWarnEvery = 30 * time.Second
	// notableIngestLag is the lag after which the end of a delay is worth a log.
	notableIngestLag = 5 * time.Second
	// maxTrackedUnknownBrokTypes caps the set of distinct unknown brok types remembered for warning deduplication.
	maxTrackedUnknownBrokTypes = 64
)

// ingestWatch follows how old the data stored from each Scheduler is.
type ingestWatch struct {
	mu     sync.Mutex
	scheds map[string]*ingestDelay
	// unknown lists the event types already reported as unknown.
	unknown map[domain.BrokType]bool
}

type ingestDelay struct {
	upToDate time.Time // the last time everything was stored, or when reading started
	problem  string
	loggedAt time.Time
}

func (w *ingestWatch) delayLocked(sched string, now time.Time) *ingestDelay {
	s := w.scheds[sched]
	if s == nil {
		s = &ingestDelay{upToDate: now}
		if w.scheds == nil {
			w.scheds = make(map[string]*ingestDelay)
		}
		w.scheds[sched] = s
	}
	return s
}

// start is called before each read of a Scheduler.
func (w *ingestWatch) start(sched string, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.delayLocked(sched, now)
}

// caughtUp notes that all the events of a Scheduler are stored. It returns the lag that ends.
func (w *ingestWatch) caughtUp(sched string, now time.Time) time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.delayLocked(sched, now)
	lag := now.Sub(s.upToDate)
	*s = ingestDelay{upToDate: now}
	return lag
}

// forget is called when this Broker no longer reads a Scheduler, or when another Broker does.
func (w *ingestWatch) forget(sched string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.scheds, sched)
}

// shouldLog reports whether a problem is new for this Scheduler, or was last logged a while ago.
func (w *ingestWatch) shouldLog(sched, problem string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.delayLocked(sched, now)
	if s.problem == problem && now.Sub(s.loggedAt) < ingestWarnEvery {
		return false
	}
	s.problem, s.loggedAt = problem, now
	return true
}

// lag is the age of the oldest data among the Schedulers this Broker reads.
func (w *ingestWatch) lag(now time.Time) (oldest time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range w.scheds {
		oldest = max(oldest, now.Sub(s.upToDate))
	}
	return oldest
}

func (w *ingestWatch) firstUnknown(t domain.BrokType) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.unknown[t] {
		return false
	}
	if len(w.unknown) >= maxTrackedUnknownBrokTypes {
		return false
	}
	if w.unknown == nil {
		w.unknown = make(map[domain.BrokType]bool)
	}
	w.unknown[t] = true
	return true
}

// IngestLag is how old the data this Broker stores may be. It grows while a Scheduler or the
// database does not answer.
func (d *Daemon) IngestLag() time.Duration { return d.ingest.lag(d.clk.Now()) }

// UnknownBroks returns the number of events skipped because this version does not know them.
func (d *Daemon) UnknownBroks() int64 { return d.unknownBroks.Load() }

// warnIngest logs a problem met while reading a Scheduler, without repeating it at every read.
func (d *Daemon) warnIngest(sched, problem string, args ...any) {
	if d.ingest.shouldLog(sched, problem, d.clk.Now()) {
		d.logger.Warn(problem, append([]any{"scheduler", sched}, args...)...)
	}
}

// countProcessed counts stored events. The ones of a more recent Scheduler are skipped by the
// store: the operator must know, for they will not be read again.
func (d *Daemon) countProcessed(broks ...domain.Brok) {
	d.processed.Add(int64(len(broks)))
	for _, b := range broks {
		if b.Type.Known() {
			continue
		}
		d.unknownBroks.Add(1)
		if d.ingest.firstUnknown(b.Type) {
			d.logger.Warn("skipping events of a type this version does not know; update this broker", "type", b.Type, "source", b.Source)
		}
	}
}
