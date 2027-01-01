// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/store"
)

const (
	registerOpTimeout    = 3 * time.Second
	registerClaimTimeout = 2 * time.Second
	registerRetryDelay   = 5 * time.Second
	registerStopTimeout  = 3 * time.Second
	// maxQueuedRegisterOps bounds the TOTAL in-memory pending register ops during a long DB outage,
	// for a process of 1 GiB.
	maxQueuedRegisterOps = 65536
	maxRegisterOpTries   = 50
)

// errRegisterUnavailable means that nobody can tell whether an alert may be sent.
var errRegisterUnavailable = errors.New("alert register unavailable")

type registerOpKind int

const (
	opEnqueue registerOpKind = iota
	opDispatched
	opDelivered
	opRetry
	opUnconfirmed
	opReplaced
)

func (k registerOpKind) isTerminal(deadLetter bool) bool {
	switch k {
	case opDelivered, opUnconfirmed, opReplaced:
		return true
	case opRetry:
		return deadLetter
	default:
		return false
	}
}

// registerOp is a write to the register that does not hold anything up: it is retried until
// the register accepts it.
type registerOp struct {
	kind           registerOpKind
	id             string
	entry          *domain.OutboxEntry
	attempt        int
	reason         string
	nextAttempt    time.Time
	deadLetter     bool
	onJournal      bool // true only when this op was actually persisted to the local disk journal
	bypassHostTerm bool // true only for opDispatched recovered from a previous crashed process's journal
	tries          int
	failedAt       int64 // value of alertRegister.answers when the first try failed
}

// alertRegister is the Scheduler's side of the shared register. Claims are synchronous, since
// an alert must not leave before it is recorded. Everything else goes through a queue written
// in the background, so a slow or stopped database never delays checks.
type alertRegister struct {
	outbox  store.NotificationOutboxStore
	ownerID string
	clk     clock.Clock
	logger  *slog.Logger
	journal *alertJournal
	bgCtx   context.Context
	maxOps  int

	// journalMu makes "write to the journal and queue the same thing" and "empty the journal
	// when nothing is queued" exclude each other.
	journalMu    sync.Mutex
	journaled    bool
	recoveredIDs map[string]bool

	mu      sync.Mutex
	ops     []registerOp
	touched map[string]bool // alerts updated since beginSweep, nil outside a sweep
	flushMu sync.Mutex

	wake               chan struct{}
	running            atomic.Bool
	retryAt            atomic.Int64 // unix nanoseconds, 0 while the register answers
	answers            atomic.Int64
	journaledCnt       atomic.Bool
	journalOverflow    atomic.Bool
	journalOverflowGen atomic.Uint64
	opsDropped         atomic.Int64
	warnedCap          atomic.Bool
}

func newAlertRegister(outbox store.NotificationOutboxStore, ownerID string, clk clock.Clock, logger *slog.Logger) *alertRegister {
	return &alertRegister{
		outbox:  outbox,
		ownerID: ownerID,
		clk:     clk,
		logger:  logger,
		bgCtx:   context.Background(),
		maxOps:  memlimit.Scale(maxQueuedRegisterOps),
		wake:    make(chan struct{}, 1),
	}
}

func (r *alertRegister) effectiveMaxOps() int {
	if r.maxOps > 0 {
		return r.maxOps
	}
	return memlimit.Scale(maxQueuedRegisterOps)
}

// available reports whether the register answered last time, or is due for another try.
func (r *alertRegister) available() bool {
	at := r.retryAt.Load()
	return at == 0 || r.clk.Now().UnixNano() >= at
}

func (r *alertRegister) markDown(err error) {
	if r.retryAt.Swap(r.clk.Now().Add(registerRetryDelay).UnixNano()) == 0 {
		r.logger.Warn("alert register unreachable: checks go on, alerts are kept until it answers", "err", err)
	}
}

func (r *alertRegister) markUp() {
	r.answers.Add(1)
	if r.retryAt.Swap(0) != 0 {
		r.logger.Info("alert register reachable again")
	}
}

// refused tells the answers of a working register from the failures to reach it.
func refused(err error) bool {
	return errors.Is(err, store.ErrNotOwner) || errors.Is(err, store.ErrNotFound) ||
		errors.Is(err, store.ErrValidation) || errors.Is(err, store.ErrStaleEpoch)
}

// claim asks for the right to hand entries over. When the register does not answer, a
// Scheduler known to be alone records them on its own disk instead.
func (r *alertRegister) claim(ctx context.Context, entries []domain.OutboxEntry, alone bool) (domain.OutboxClaims, error) {
	if r.available() {
		cctx, cancel := context.WithTimeout(ctx, registerClaimTimeout)
		claims, err := r.outbox.ClaimOutboxDispatch(cctx, r.ownerID, entries)
		cancel()
		if err == nil {
			r.markUp()
			return claims, nil
		}
		if refused(err) {
			return domain.OutboxClaims{}, err
		}
		if ctx.Err() == nil {
			r.markDown(err)
		}
	}
	if !alone || r.journal == nil {
		return domain.OutboxClaims{}, errRegisterUnavailable
	}
	r.journalMu.Lock()
	defer r.journalMu.Unlock()
	records := make([]journalRecord, len(entries))
	ops := make([]registerOp, len(entries))
	granted := make([]string, len(entries))
	for i := range entries {
		e := &entries[i]
		records[i] = journalRecord{Dispatch: e}
		ops[i] = registerOp{kind: opDispatched, id: e.ID, entry: e, onJournal: true}
		granted[i] = e.ID
	}
	if err := r.journal.append(true, records...); err != nil {
		r.logger.Error("cannot write the local alert journal, alerts are kept", "path", r.journal.path, "err", err)
		return domain.OutboxClaims{}, errRegisterUnavailable
	}
	r.journaled = true
	r.journaledCnt.Store(true)
	r.add(ops...)
	return domain.OutboxClaims{Granted: granted}, nil
}

// canClaim reports whether trying to send alerts makes sense right now.
func (r *alertRegister) canClaim(alone bool) bool {
	return r.available() || (alone && r.journal != nil)
}

func (r *alertRegister) add(ops ...registerOp) {
	if len(ops) == 0 {
		return
	}
	limit := r.effectiveMaxOps()
	journalSafe := r.journaledCnt.Load()
	var (
		hitHardCap bool
		droppedCap int64
	)
	r.mu.Lock()
	for _, op := range ops {
		if r.touched != nil {
			r.touched[op.id] = true
		}
		if op.kind == opEnqueue && len(r.ops) >= limit {
			r.opsDropped.Add(1)
			continue
		}
		r.ops = append(r.ops, op)
		if len(r.ops) > limit {
			dropped, capped := r.compactOpsLocked(limit, journalSafe)
			if capped {
				hitHardCap = true
				droppedCap += dropped
			}
		}
	}
	r.mu.Unlock()
	if hitHardCap {
		r.warnHardCap(limit, droppedCap, journalSafe)
	}
}

// compactRegisterOps compacts ops in place to at most limit entries using four passes:
//  1. Coalescing redundant ops per alert ID (opEnqueue superseded by opDispatched/opReplaced,
//     repeated opRetry collapsed to the latest attempt).
//  2. Dropping oldest opEnqueue ops (claiming records them anyway).
//  3. Dropping oldest terminal ops that were actually persisted to the local disk journal
//     (never dropping pre-outage unjournaled terminal ops).
//  4. Trimming oldest ops as a last-resort hard memory ceiling.
//
// Dropped backing-array tail slots are cleared after every shrinking pass so dropped pointers
// become immediately eligible for garbage collection.
func compactRegisterOps(ops []registerOp, limit int, journalSafe bool) (compacted []registerOp, dropped int64, hitHardCap bool) {
	compacted, dropped, _, hitHardCap = compactRegisterOpsTracked(ops, limit, journalSafe)
	return compacted, dropped, hitHardCap
}

func compactRegisterOpsTracked(ops []registerOp, limit int, journalSafe bool) (compacted []registerOp, dropped int64, droppedJournaled bool, hitHardCap bool) {
	if limit < 0 {
		limit = 0
	}
	if len(ops) <= limit {
		return ops, 0, false, false
	}

	// Pass 1: coalesce redundant per-ID ops.
	hasLaterDispatchOrReplace := make(map[string]bool)
	lastRetryIdx := make(map[string]int)
	for i := range ops {
		op := &ops[i]
		switch op.kind {
		case opDispatched, opReplaced:
			hasLaterDispatchOrReplace[op.id] = true
		case opRetry:
			lastRetryIdx[op.id] = i
		default:
		}
	}
	out := ops[:0]
	for i := range ops {
		op := &ops[i]
		if op.kind == opEnqueue && hasLaterDispatchOrReplace[op.id] {
			continue
		}
		if op.kind == opRetry && lastRetryIdx[op.id] != i {
			continue
		}
		out = append(out, ops[i])
	}
	clear(ops[len(out):])
	ops = out
	if len(ops) <= limit {
		return ops, dropped, false, false
	}

	// Pass 2: drop opEnqueue entries first.
	excess := len(ops) - limit
	out = ops[:0]
	for i := range ops {
		if excess > 0 && ops[i].kind == opEnqueue {
			excess--
			dropped++
			continue
		}
		out = append(out, ops[i])
	}
	clear(ops[len(out):])
	ops = out
	if len(ops) <= limit {
		return ops, dropped, false, false
	}

	// Pass 3: drop oldest terminal ops ONLY if they were actually persisted to the disk journal.
	if journalSafe {
		excess = len(ops) - limit
		out = ops[:0]
		for i := range ops {
			if excess > 0 && ops[i].onJournal && ops[i].kind.isTerminal(ops[i].deadLetter) {
				excess--
				dropped++
				droppedJournaled = true
				continue
			}
			out = append(out, ops[i])
		}
		clear(ops[len(out):])
		ops = out
		if len(ops) <= limit {
			return ops, dropped, droppedJournaled, false
		}
	}

	// Pass 4: hard ceiling so in-memory ops never grow unbounded during extreme outages.
	drop := len(ops) - limit
	if drop > 0 {
		for i := range drop {
			if ops[i].onJournal {
				droppedJournaled = true
				break
			}
		}
		copy(ops, ops[drop:])
		clear(ops[len(ops)-drop:])
		ops = ops[:limit]
		dropped += int64(drop)
		return ops, dropped, droppedJournaled, true
	}
	return ops, dropped, droppedJournaled, false
}

// compactOpsLocked runs compactRegisterOpsTracked under r.mu and records dropped counts.
// Callers emit the hard-capacity warning via warnHardCap after releasing r.mu.
func (r *alertRegister) compactOpsLocked(limit int, journalSafe bool) (dropped int64, hitHardCap bool) {
	var droppedJournaled bool
	r.ops, dropped, droppedJournaled, hitHardCap = compactRegisterOpsTracked(r.ops, limit, journalSafe)
	if dropped > 0 {
		r.opsDropped.Add(dropped)
	}
	if droppedJournaled {
		r.journalOverflow.Store(true)
		r.journalOverflowGen.Add(1)
	}
	return dropped, hitHardCap
}

func (r *alertRegister) warnHardCap(limit int, dropped int64, journalSafe bool) {
	if r.warnedCap.CompareAndSwap(false, true) {
		r.logger.Warn("alert register queue reached hard capacity; trimmed oldest ops",
			"limit", limit, "dropped", dropped, "journaled", journalSafe)
	}
}

// record queues the outcome of alerts. While the journal is in use it goes there FIRST so
// outcomes are safely on disk before any in-memory queue compaction/dropping.
func (r *alertRegister) record(ops []registerOp) {
	if len(ops) == 0 {
		return
	}
	r.journalMu.Lock()
	defer r.journalMu.Unlock()
	queued := append([]registerOp(nil), ops...)
	if r.journaled && r.journal != nil {
		records := make([]journalRecord, 0, len(queued))
		for _, op := range queued {
			rec := journalRecord{ID: op.id, Attempt: op.attempt, Error: op.reason, Status: domain.OutboxUnconfirmed}
			switch {
			case op.kind == opDelivered:
				rec.Status = domain.OutboxDelivered
			case op.kind == opRetry && op.deadLetter:
				rec.Status = domain.OutboxDeadLetter
			case op.kind == opRetry:
				rec.Status = domain.OutboxPending
			}
			records = append(records, rec)
		}
		if err := r.journal.append(false, records...); err != nil {
			r.logger.Warn("cannot note alert outcomes in the local journal", "err", err)
		} else {
			for i := range queued {
				queued[i].onJournal = true
			}
		}
	}
	r.add(queued...)
}

func (r *alertRegister) idle() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.ops) == 0
}

// beginSweep must precede reading pending alerts from the register, and endSweep follow it. What
// was read is only trustworthy when every update was written, and about the alerts that were
// not updated since.
func (r *alertRegister) beginSweep() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.ops) > 0 {
		return false
	}
	r.touched = make(map[string]bool)
	return true
}

func (r *alertRegister) endSweep() (touched map[string]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	touched, r.touched = r.touched, nil
	return touched
}

func (r *alertRegister) kick() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// flush writes the queued operations and reports whether none is left. Those that fail stay
// queued, and the later ones about the same alert wait behind them.
func (r *alertRegister) flush(ctx context.Context) bool {
	r.flushMu.Lock()
	defer r.flushMu.Unlock()
	if !r.available() {
		return r.idle()
	}
	r.mu.Lock()
	ops := r.ops
	r.ops = nil
	r.mu.Unlock()

	var (
		kept    []registerOp
		blocked = make(map[string]bool)
		inARow  int
	)
	for i := range ops {
		op := ops[i]
		if ctx.Err() != nil || !r.available() {
			kept = append(kept, ops[i:]...)
			break
		}
		if blocked[op.id] {
			kept = append(kept, op)
			continue
		}
		err := r.write(ctx, op)
		if err == nil || refused(err) {
			inARow = 0
			r.markUp()
			if err != nil {
				r.logRefusal(op, err)
			}
			continue
		}
		if op.tries++; op.tries == 1 {
			op.failedAt = r.answers.Load()
		}
		if op.tries >= maxRegisterOpTries && r.answers.Load() > op.failedAt {
			r.logger.Error("giving up on an alert register update", "id", op.id, "err", err)
			continue
		}
		blocked[op.id] = true
		kept = append(kept, op)
		if inARow++; ctx.Err() == nil && (inARow == 3 || errors.Is(err, context.DeadlineExceeded)) {
			r.markDown(err)
		}
	}
	var (
		limit       = r.effectiveMaxOps()
		journalSafe bool
		hitHardCap  bool
		droppedCap  int64
	)
	r.mu.Lock()
	r.ops = append(kept, r.ops...)
	if len(r.ops) > limit {
		journalSafe = r.journaledCnt.Load()
		droppedCap, hitHardCap = r.compactOpsLocked(limit, journalSafe)
	}
	empty := len(r.ops) == 0
	r.mu.Unlock()
	if hitHardCap {
		r.warnHardCap(limit, droppedCap, journalSafe)
	}
	if empty {
		if r.journalOverflow.Load() {
			if !r.replayJournal(ctx) {
				return false
			}
		}
		r.warnedCap.Store(false)
		r.clearJournal()
	}
	return empty
}

// replayJournal replays all folded records from the on-disk alert journal into the shared DB
// after in-memory compaction dropped journaled ops, ensuring clearJournal never truncates
// unapplied journaled state. Must be called under r.flushMu.
func (r *alertRegister) replayJournal(ctx context.Context) bool {
	if r.journal == nil {
		r.journalOverflow.Store(false)
		return true
	}
	r.journalMu.Lock()
	if !r.journaled {
		r.journalOverflow.Store(false)
		r.journalMu.Unlock()
		return true
	}
	snapGen := r.journalOverflowGen.Load()
	records, err := r.journal.readAll()
	recIDs := maps.Clone(r.recoveredIDs)
	r.journalMu.Unlock()
	if err != nil {
		r.logger.Warn("cannot read local alert journal for overflow replay", "err", err)
		return false
	}

	inARow := 0
	writeOp := func(op registerOp) bool {
		if ctx.Err() != nil || !r.available() {
			return false
		}
		err := r.write(ctx, op)
		if err == nil || refused(err) {
			inARow = 0
			r.markUp()
			if err != nil {
				r.logRefusal(op, err)
			}
			return true
		}
		if inARow++; ctx.Err() == nil && (inARow == 3 || errors.Is(err, context.DeadlineExceeded)) {
			r.markDown(err)
		}
		return false
	}

	for i := range records {
		rec := &records[i]
		if rec.Dispatch == nil {
			continue
		}
		if !writeOp(registerOp{
			kind:           opDispatched,
			id:             rec.Dispatch.ID,
			entry:          rec.Dispatch,
			bypassHostTerm: recIDs[rec.Dispatch.ID],
		}) {
			return false
		}
		var outcomeOp registerOp
		hasOutcome := true
		switch rec.Status {
		case domain.OutboxDelivered:
			outcomeOp = registerOp{kind: opDelivered, id: rec.Dispatch.ID, attempt: rec.Attempt, reason: rec.Error}
		case domain.OutboxPending, domain.OutboxDeadLetter:
			outcomeOp = registerOp{
				kind:       opRetry,
				id:         rec.Dispatch.ID,
				attempt:    rec.Attempt,
				reason:     rec.Error,
				deadLetter: rec.Status == domain.OutboxDeadLetter,
			}
		case domain.OutboxUnconfirmed:
			outcomeOp = registerOp{kind: opUnconfirmed, id: rec.Dispatch.ID, attempt: rec.Attempt, reason: rec.Error}
		default:
			// Still in-flight (OutboxDispatched) in this live process; do not close it prematurely.
			hasOutcome = false
		}
		if hasOutcome && !writeOp(outcomeOp) {
			return false
		}
	}

	r.journalMu.Lock()
	defer r.journalMu.Unlock()
	r.mu.Lock()
	canClear := len(r.ops) == 0 && r.journalOverflowGen.Load() == snapGen
	r.mu.Unlock()
	if !canClear {
		return false
	}
	if err := r.journal.clear(); err != nil {
		r.logger.Warn("cannot empty the local alert journal after overflow replay", "err", err)
		return false
	}
	r.journaled = false
	r.journaledCnt.Store(false)
	r.journalOverflow.Store(false)
	r.recoveredIDs = nil
	r.logger.Info("replayed overflowed local alert journal into the register", "alerts", len(records))
	return true
}

// logRefusal reports an alert that was decided, but recorded after its host changed hands: the
// new owner does not know it. It raises the problem again with the next reminder.
func (r *alertRegister) logRefusal(op registerOp, err error) {
	if op.kind == opEnqueue && errors.Is(err, store.ErrNotOwner) {
		req := &op.entry.Request
		r.logger.Warn("an alert was not sent: another scheduler got its host before it was recorded",
			"host", req.HostName, "service", req.ServiceDesc, "type", req.NotificationType, "contact", req.ContactName)
		return
	}
	r.logger.Debug("alert register refused an update", "id", op.id, "err", err)
}

func (r *alertRegister) clearJournal() {
	if r.journal == nil {
		return
	}
	r.journalMu.Lock()
	defer r.journalMu.Unlock()
	if !r.journaled || !r.idle() || r.journalOverflow.Load() {
		return
	}
	if err := r.journal.clear(); err != nil {
		r.logger.Warn("cannot empty the local alert journal", "err", err)
		return
	}
	r.journaled = false
	r.journaledCnt.Store(false)
	r.recoveredIDs = nil
	r.logger.Info("alerts sent while the register was unreachable are now recorded in it")
}

func (r *alertRegister) write(ctx context.Context, op registerOp) error {
	ctx, cancel := context.WithTimeout(ctx, registerOpTimeout)
	defer cancel()
	switch op.kind {
	case opEnqueue:
		return r.outbox.EnqueueOutbox(ctx, r.ownerID, *op.entry)
	case opDispatched:
		fact := *op.entry
		if op.bypassHostTerm || fact.HostTerm < 0 {
			fact.HostTerm = 0
		}
		claims, err := r.outbox.ClaimOutboxDispatch(ctx, r.ownerID, []domain.OutboxEntry{fact})
		if err != nil {
			return err
		}
		if len(claims.NotOwned) > 0 && len(claims.Granted) == 0 {
			return store.ErrNotOwner
		}
		return nil
	case opDelivered:
		return r.outbox.MarkOutboxDelivered(ctx, op.id)
	case opRetry:
		return r.outbox.MarkOutboxRetry(ctx, op.id, op.attempt, op.reason, op.nextAttempt, op.deadLetter)
	case opReplaced:
		// Only what was handed over can be closed, so the replaced alert is claimed first.
		if _, err := r.outbox.ClaimOutboxDispatch(ctx, r.ownerID, []domain.OutboxEntry{*op.entry}); err != nil {
			return err
		}
		return r.outbox.MarkOutboxRetry(ctx, op.id, op.entry.Attempts, "replaced by a more recent alert", time.Time{}, true)
	default:
		return r.outbox.MarkOutboxUnconfirmed(ctx, op.id, op.reason)
	}
}

// recover queues what a previous process wrote in its journal. An alert without an outcome may
// or may not have been sent: it is closed as unconfirmed and returned.
func (r *alertRegister) recover(left []journalRecord) (unconfirmed []domain.OutboxEntry) {
	if len(left) == 0 {
		return nil
	}
	r.journalMu.Lock()
	defer r.journalMu.Unlock()
	r.journaled = true
	r.journaledCnt.Store(true)
	if r.recoveredIDs == nil {
		r.recoveredIDs = make(map[string]bool, len(left))
	}
	for _, rec := range left {
		r.recoveredIDs[rec.Dispatch.ID] = true
		r.add(registerOp{kind: opDispatched, id: rec.Dispatch.ID, entry: rec.Dispatch, onJournal: true, bypassHostTerm: true})
		op := registerOp{id: rec.Dispatch.ID, attempt: rec.Attempt, reason: rec.Error, onJournal: true}
		switch rec.Status {
		case domain.OutboxDelivered:
			op.kind = opDelivered
		case domain.OutboxPending, domain.OutboxDeadLetter:
			op.kind = opRetry
			op.deadLetter = rec.Status == domain.OutboxDeadLetter
		case domain.OutboxUnconfirmed:
			op.kind = opUnconfirmed
		default:
			op.kind = opUnconfirmed
			op.reason = store.OutboxOwnerLostReason
			unconfirmed = append(unconfirmed, *rec.Dispatch)
		}
		r.add(op)
	}
	r.logger.Info("recovering alerts from the local journal", "alerts", len(left))
	return unconfirmed
}
