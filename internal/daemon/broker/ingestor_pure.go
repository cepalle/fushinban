// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

type brokFailureState struct {
	seq   uint64
	count int
}

// schedIngestState holds all per-scheduler brok ingestion state tracked by the Broker.
// Consolidating cursor, epoch, lease ownership, cold-start, and poison-pill retry
// tracking into a single value struct keyed by scheduler name ensures updates and
// resets are atomic and can never drift across parallel maps.
type schedIngestState struct {
	lastSeq        uint64
	schedulerEpoch int64
	cursorLoaded   bool
	coldStart      bool
	heldLease      string
	brokFailure    brokFailureState
}

// schedulerWorkerDiff describes the poller lifecycle transitions needed to converge
// currently active scheduler pollers to the desired configuration.
type schedulerWorkerDiff struct {
	// Stop lists active worker names that are no longer desired (removed, inactive,
	// or broker in standby) and should exit via a bounded final drain.
	Stop []string
	// Restart lists active workers whose endpoint changed (address, port, scheme, or
	// realm); the existing poller is canceled immediately and replaced.
	Restart []rpc.PeerEndpoint
	// Start lists newly desired schedulers that have no currently active worker.
	Start []rpc.PeerEndpoint
}

func schedulerEndpointChanged(a, b rpc.PeerEndpoint) bool {
	return a.Address != b.Address ||
		a.Port != b.Port ||
		a.Scheme != b.Scheme ||
		a.Realm != b.Realm
}

// filterSchedulersByRealm returns a copy of schedulers eligible for ingestion by a Broker
// assigned to realm. Filtering is opt-in (enabled == true) so default Brokers continue
// consuming all active Schedulers regardless of realm metadata.
func filterSchedulersByRealm(realm string, enabled bool, schedulers []rpc.PeerEndpoint) []rpc.PeerEndpoint {
	r := strings.TrimSpace(realm)
	if !enabled || r == "" || strings.EqualFold(r, "All") {
		return append([]rpc.PeerEndpoint(nil), schedulers...)
	}
	var out []rpc.PeerEndpoint
	for _, s := range schedulers {
		sr := strings.TrimSpace(s.Realm)
		if strings.EqualFold(sr, r) {
			out = append(out, s)
			continue
		}
		for _, hr := range s.HostedRealms {
			if strings.EqualFold(strings.TrimSpace(hr), r) {
				out = append(out, s)
				break
			}
		}
	}
	return out
}

// diffSchedulerWorkers computes which scheduler pollers to stop, restart, and start
// given the currently active worker endpoints, the broker's standby flag, and the
// configured scheduler peer list. Output slices are sorted by scheduler name.
func diffSchedulerWorkers(activeWorkers map[string]rpc.PeerEndpoint, standby bool, schedulers []rpc.PeerEndpoint) schedulerWorkerDiff {
	desired := make(map[string]rpc.PeerEndpoint, len(schedulers))
	if !standby {
		for _, s := range schedulers {
			if !s.Active || s.Name == "" || s.BaseURL() == "" {
				continue
			}
			desired[s.Name] = s
		}
	}

	var diff schedulerWorkerDiff
	for name, cur := range activeWorkers {
		ep, stillActive := desired[name]
		if !stillActive {
			diff.Stop = append(diff.Stop, name)
			continue
		}
		if schedulerEndpointChanged(cur, ep) {
			diff.Restart = append(diff.Restart, ep)
		}
	}
	for name, ep := range desired {
		if _, exists := activeWorkers[name]; !exists {
			diff.Start = append(diff.Start, ep)
		}
	}

	slices.Sort(diff.Stop)
	slices.SortFunc(diff.Restart, func(a, b rpc.PeerEndpoint) int {
		return strings.Compare(a.Name, b.Name)
	})
	slices.SortFunc(diff.Start, func(a, b rpc.PeerEndpoint) int {
		return strings.Compare(a.Name, b.Name)
	})
	return diff
}

// ingestStep tells what to do after a batch of events.
type ingestStep int

const (
	ingestRetry    ingestStep = iota // not all of it could be stored: try again at the next poll
	ingestMore                       // stored, and the Scheduler has more
	ingestUpToDate                   // stored, and that was all
	ingestOneByOne                   // could not be stored at once
)

func stepAfter(stored, limit int) ingestStep {
	if stored >= limit {
		return ingestMore
	}
	return ingestUpToDate
}

type brokFetchMode int

const (
	brokFetchStandard brokFetchMode = iota
	brokFetchColdStart
	brokFetchLongPoll
)

// selectBrokFetchMode chooses which FetchBroks RPC variant to use for a poll round.
func selectBrokFetchMode(state schedIngestState, round int, wait time.Duration) brokFetchMode {
	if state.lastSeq == 0 && state.coldStart {
		return brokFetchColdStart
	}
	if round == 0 && wait > 0 {
		return brokFetchLongPoll
	}
	return brokFetchStandard
}

// isStaleBrokResponse reports whether respEpoch is missing (<= 0 when curEpoch > 0)
// or regressed below curEpoch.
func isStaleBrokResponse(curEpoch, respEpoch int64) bool {
	return (curEpoch > 0 && respEpoch <= 0) || respEpoch < curEpoch
}

func applyLoadedBrokCursor(state schedIngestState, cur *store.BrokCursor) schedIngestState {
	if cur != nil {
		if cur.LastSeq > 0 {
			state.lastSeq = uint64(cur.LastSeq)
		} else {
			state.lastSeq = 0
		}
		state.schedulerEpoch = cur.SchedulerEpoch
		state.coldStart = false
	} else {
		state.coldStart = true
	}
	state.cursorLoaded = true
	return state
}

func applyAuthoritativeCursorOnStaleEpoch(state schedIngestState, cur *store.BrokCursor) schedIngestState {
	if cur == nil {
		return state
	}
	if cur.SchedulerEpoch > state.schedulerEpoch {
		state.schedulerEpoch = cur.SchedulerEpoch
		if cur.LastSeq >= 0 {
			state.lastSeq = uint64(cur.LastSeq)
		}
		state.brokFailure = brokFailureState{}
	} else if cur.SchedulerEpoch == state.schedulerEpoch && cur.LastSeq > 0 && uint64(cur.LastSeq) > state.lastSeq {
		state.lastSeq = uint64(cur.LastSeq)
	}
	return state
}

func applyFastBatchSuccess(state schedIngestState, batchLastSeq uint64, respEpoch int64) schedIngestState {
	state.lastSeq = batchLastSeq
	if respEpoch > state.schedulerEpoch {
		state.schedulerEpoch = respEpoch
	}
	state.coldStart = false
	state.brokFailure = brokFailureState{}
	return state
}

func applyLongOutputDesync(state schedIngestState) schedIngestState {
	state.lastSeq = 0
	state.coldStart = false
	return state
}

func applyIndividualCursorAdvance(state schedIngestState, nextSeq uint64, nextEpoch int64) schedIngestState {
	state.lastSeq = nextSeq
	if nextEpoch > 0 {
		state.schedulerEpoch = nextEpoch
	}
	state.coldStart = false
	return state
}

type emptyBrokBatchAction int

const (
	emptyBatchUpToDate emptyBrokBatchAction = iota
	emptyBatchForceInitialSync
	emptyBatchPersistResetCursor
)

type emptyBrokBatchDecision struct {
	action    emptyBrokBatchAction
	nextState schedIngestState
	nextEpoch int64
	nextSeq   uint64
	step      ingestStep
}

// decideEmptyBrokBatch decides how to transition per-scheduler state when a
// Scheduler returns zero broks:
//   - If the Scheduler advanced its epoch without setting Reset and LastSeq >= after
//     (e.g. fast restart where the new seq reached or passed the old cursor), force a
//     fresh after=0 initial sync on the next round instead of skipping new-epoch state.
//   - If Reset is set or LastSeq rewound below after, persist the fenced reset cursor.
//   - Otherwise, the broker is up to date.
func decideEmptyBrokBatch(state schedIngestState, after uint64, resp rpc.BrokBatchResponse) emptyBrokBatchDecision {
	curEpoch := state.schedulerEpoch
	if !resp.Reset && resp.LastSeq >= after && resp.SchedulerEpoch > 0 && curEpoch > 0 && resp.SchedulerEpoch > curEpoch {
		next := state
		next.lastSeq = 0
		next.schedulerEpoch = resp.SchedulerEpoch
		next.coldStart = false
		next.brokFailure = brokFailureState{}
		return emptyBrokBatchDecision{
			action:    emptyBatchForceInitialSync,
			nextState: next,
			nextEpoch: resp.SchedulerEpoch,
			nextSeq:   0,
			step:      ingestMore,
		}
	}
	if resp.Reset || resp.LastSeq < after {
		nextEpoch := max(curEpoch, resp.SchedulerEpoch)
		next := state
		next.lastSeq = resp.LastSeq
		if nextEpoch > 0 {
			next.schedulerEpoch = nextEpoch
		}
		next.coldStart = false
		next.brokFailure = brokFailureState{}
		return emptyBrokBatchDecision{
			action:    emptyBatchPersistResetCursor,
			nextState: next,
			nextEpoch: nextEpoch,
			nextSeq:   resp.LastSeq,
			step:      ingestUpToDate,
		}
	}
	return emptyBrokBatchDecision{
		action:    emptyBatchUpToDate,
		nextState: state,
		step:      ingestUpToDate,
	}
}

type fastBatchErrorAction int

const (
	fastBatchLeaseLost fastBatchErrorAction = iota
	fastBatchStaleEpoch
	fastBatchLongOutputDesync
	fastBatchContextCanceled
	fastBatchTransientRetry
	fastBatchPoisonFallback
)

// decideFastBatchError classifies a failed transactional brok batch write into its
// recovery action, prioritizing HA fencing and long_output healing ahead of
// cancellation, transient retries, and poison-pill one-by-one isolation.
func decideFastBatchError(err, ctxErr error) fastBatchErrorAction {
	if errors.Is(err, store.ErrLeaseNotHeld) {
		return fastBatchLeaseLost
	}
	if errors.Is(err, store.ErrStaleEpoch) {
		return fastBatchStaleEpoch
	}
	if errors.Is(err, store.ErrLongOutputDesync) {
		return fastBatchLongOutputDesync
	}
	if ctxErr != nil || isContextErr(err) {
		return fastBatchContextCanceled
	}
	if isTransientDBError(err) {
		return fastBatchTransientRetry
	}
	return fastBatchPoisonFallback
}

type individualBrokFailureAction int

const (
	individualFailLeaseLost individualBrokFailureAction = iota
	individualFailStaleEpoch
	individualFailLongOutputDesync
	individualFailContextCanceled
	individualFailTransientHalt
	individualFailRetryHalt
	individualFailDeadLetterAdvance
)

type individualBrokFailureDecision struct {
	action    individualBrokFailureAction
	nextState schedIngestState
	attempts  int
}

// decideIndividualBrokFailure classifies a single-brok persistence error during
// one-by-one fallback and computes the resulting per-scheduler state transition.
func decideIndividualBrokFailure(state schedIngestState, seq uint64, err, ctxErr error, maxRetries int) individualBrokFailureDecision {
	if errors.Is(err, store.ErrLeaseNotHeld) {
		return individualBrokFailureDecision{
			action:    individualFailLeaseLost,
			nextState: schedIngestState{},
		}
	}
	if errors.Is(err, store.ErrStaleEpoch) {
		return individualBrokFailureDecision{
			action:    individualFailStaleEpoch,
			nextState: state,
		}
	}
	if errors.Is(err, store.ErrLongOutputDesync) {
		return individualBrokFailureDecision{
			action:    individualFailLongOutputDesync,
			nextState: applyLongOutputDesync(state),
		}
	}
	if ctxErr != nil || isContextErr(err) {
		return individualBrokFailureDecision{
			action:    individualFailContextCanceled,
			nextState: state,
		}
	}
	if isTransientDBError(err) {
		return individualBrokFailureDecision{
			action:    individualFailTransientHalt,
			nextState: state,
		}
	}

	st := state.brokFailure
	if st.seq == seq {
		st.count++
	} else {
		st = brokFailureState{seq: seq, count: 1}
	}
	if st.count >= maxRetries {
		state.brokFailure = brokFailureState{}
		return individualBrokFailureDecision{
			action:    individualFailDeadLetterAdvance,
			nextState: state,
			attempts:  st.count,
		}
	}
	state.brokFailure = st
	return individualBrokFailureDecision{
		action:    individualFailRetryHalt,
		nextState: state,
		attempts:  st.count,
	}
}

func isEpochResetBatch(curEpoch int64, resp rpc.BrokBatchResponse) bool {
	return resp.Reset || (resp.SchedulerEpoch > 0 && curEpoch > 0 && resp.SchedulerEpoch > curEpoch)
}

func initialContiguousSeq(after uint64, curEpoch int64, resp rpc.BrokBatchResponse) uint64 {
	if isEpochResetBatch(curEpoch, resp) {
		return 0
	}
	return after
}

// decideIndividualBatchAdvance computes whether and where to advance the durable
// brok cursor and what ingestStep to return after an individual fallback pass.
func decideIndividualBatchAdvance(after uint64, curEpoch int64, resp rpc.BrokBatchResponse, contiguousSeq uint64, failed bool, fetchLimit int) (nextSeq uint64, nextEpoch int64, shouldAdvance bool, nextStep ingestStep) {
	epochReset := isEpochResetBatch(curEpoch, resp)
	nextSeq = contiguousSeq
	if epochReset {
		if nextSeq == 0 && !failed {
			nextSeq = resp.LastSeq
		}
		shouldAdvance = true
	} else if contiguousSeq > after {
		shouldAdvance = true
	}
	if shouldAdvance {
		nextEpoch = max(curEpoch, resp.SchedulerEpoch)
	}
	if failed {
		return nextSeq, nextEpoch, shouldAdvance, ingestRetry
	}
	return nextSeq, nextEpoch, shouldAdvance, stepAfter(len(resp.Broks), fetchLimit)
}

func brokToStreamEvent(b domain.Brok) StreamEvent {
	ev := StreamEvent{
		Type:      string(b.Type),
		Source:    b.Source,
		Timestamp: b.Timestamp,
		Data:      b.Payload,
	}
	if b.LongOutputSHA256 != "" {
		ev.LongOutputSHA256 = b.LongOutputSHA256
	}
	if b.LongOutputMode == domain.BrokLongOutputZstd {
		ev.LongOutputChanged = true
	}
	return ev
}

func isContextErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// isTransientDBError reports whether err represents a transient persistence failure
// (including store.IsRetryable errors such as disconnects, deadlocks, lock timeouts,
// or non-permanent DB failures) that should be retried as a whole batch without
// triggering poison-pill one-by-one fallback or dead-lettering.
func isTransientDBError(err error) bool {
	if err == nil || isContextErr(err) {
		return false
	}
	if store.IsRetryable(err) {
		return true
	}
	return !isPermanentBrokError(err)
}

// isPermanentBrokError classifies errors that will never succeed on retry
// (malformed JSON, domain/store validation failures, and PostgreSQL SQLSTATE
// classes 22xxx data exceptions / 23xxx integrity constraint violations).
// Transient errors (network, pool exhaustion, deadlocks, serialization/lock
// timeouts, failover, or unrecognized errors) return false so broks are never
// dead-lettered during outages.
func isPermanentBrokError(err error) bool {
	if err == nil || isContextErr(err) || store.IsRetryable(err) {
		return false
	}
	if errors.Is(err, domain.ErrValidation) || errors.Is(err, store.ErrValidation) {
		return true
	}
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	var unsupportedTypeErr *json.UnsupportedTypeError
	var unsupportedValErr *json.UnsupportedValueError
	if errors.As(err, &syntaxErr) ||
		errors.As(err, &typeErr) ||
		errors.As(err, &unsupportedTypeErr) ||
		errors.As(err, &unsupportedValErr) {
		return true
	}
	var sqlErr interface{ SQLState() string }
	if errors.As(err, &sqlErr) && sqlErr != nil {
		code := sqlErr.SQLState()
		if strings.HasPrefix(code, "22") || strings.HasPrefix(code, "23") {
			return true
		}
	}
	return false
}
