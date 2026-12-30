// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/rpc"
)

const (
	DefaultDrainTimeout         = 5 * time.Second
	SubmitRPCTimeout            = 10 * time.Second
	OneShotSubmitTimeout        = 3 * time.Second
	MaxOneShotSubmits           = 16
	minFlushGrace               = 250 * time.Millisecond
	maxFlushGrace               = 2 * time.Second
	defaultIdleBackoffThreshold = 3
)

var (
	TransientSubmitBackoffs       = []time.Duration{100 * time.Millisecond, 300 * time.Millisecond}
	ActionTransientSubmitBackoffs = []time.Duration{200 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second}
)

// JitterBackoff applies +/-25% random jitter to d to avoid synchronized retry storms.
func JitterBackoff(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	factor := 0.75 + rand.Float64()*0.5 // #nosec G404 -- non-cryptographic retry backoff jitter
	jittered := time.Duration(float64(d) * factor)
	if jittered <= 0 {
		return 1
	}
	return jittered
}

// LongPollWait returns a bounded long-poll hint derived from pollInterval.
// When pollInterval < 100ms (e.g. fast unit tests), it returns 0 so mock-server tests stay instant.
func LongPollWait(pollInterval time.Duration) time.Duration {
	if pollInterval < 100*time.Millisecond {
		return 0
	}
	return min(pollInterval, 500*time.Millisecond)
}

// AdaptivePollBackoff smoothly expands an idle polling interval up to maxInterval
// after a small number of consecutive idle ticks, resetting immediately to base
// as soon as work is observed.
type AdaptivePollBackoff struct {
	base        time.Duration
	maxInterval time.Duration
	current     time.Duration
	idleTicks   int
	threshold   int
}

// NewAdaptivePollBackoff creates an AdaptivePollBackoff starting at base and capping at maxInterval.
// When maxInterval <= 0, it defaults to min(4*base, 2*time.Second) (never less than base).
func NewAdaptivePollBackoff(base, maxInterval time.Duration) *AdaptivePollBackoff {
	if base <= 0 {
		base = 200 * time.Millisecond
	}
	if maxInterval <= 0 {
		maxInterval = min(4*base, 2*time.Second)
	}
	if maxInterval < base {
		maxInterval = base
	}
	return &AdaptivePollBackoff{
		base:        base,
		maxInterval: maxInterval,
		current:     base,
		threshold:   defaultIdleBackoffThreshold,
	}
}

// Current returns the active poll delay.
func (b *AdaptivePollBackoff) Current() time.Duration {
	return b.current
}

// Reset restores the poll delay immediately to base upon observing work.
func (b *AdaptivePollBackoff) Reset() time.Duration {
	b.idleTicks = 0
	b.current = b.base
	return b.current
}

// RecordIdle notes an idle poll cycle and increases the delay once consecutive
// idle polls reach the threshold, capping smoothly at maxInterval.
func (b *AdaptivePollBackoff) RecordIdle() time.Duration {
	b.idleTicks++
	if b.idleTicks >= b.threshold && b.current < b.maxInterval {
		next := b.current * 2
		if next > b.maxInterval || next <= 0 {
			next = b.maxInterval
		}
		b.current = next
	}
	return b.current
}

// IsTransientSubmitError reports whether err represents a retryable RPC transport
// or server-side failure when submitting check or action results.
func IsTransientSubmitError(err error) bool {
	if err == nil {
		return false
	}
	code := rpc.HTTPStatusCode(err)
	if code == 0 {
		return true
	}
	return code >= http.StatusInternalServerError ||
		code == http.StatusRequestTimeout ||
		code == http.StatusTooManyRequests
}

// WriteDecodeError maps request decoding errors to HTTP 413 (body too large) or 400.
func WriteDecodeError(w http.ResponseWriter, err error) {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		rpc.WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
		return
	}
	rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
}

// UpdateMaxEpoch monotonically advances target to candidate using a CAS loop so
// concurrent PushConfig RPCs can never regress a higher epoch back to a lower one.
func UpdateMaxEpoch(target *atomic.Int64, candidate int64) int64 {
	for {
		cur := target.Load()
		if candidate <= cur {
			return cur
		}
		if target.CompareAndSwap(cur, candidate) {
			return candidate
		}
	}
}

// DistributeSlots splits freeSlots across n targets so sum(quotas) <= freeSlots,
// distributing the remainder starting at a rotating round-robin offset so all
// schedulers get fair turns when freeSlots < n.
func DistributeSlots(freeSlots, workers, n int, offset uint64) []int {
	if freeSlots <= 0 || n <= 0 {
		return nil
	}
	base := freeSlots / n
	rem := freeSlots % n
	start := int(offset % uint64(n))
	quotas := make([]int, n)
	for i := 0; i < n; i++ {
		idx := (start + i) % n
		q := base
		if i < rem {
			q++
		}
		if workers > 0 && q > workers {
			q = workers
		}
		quotas[idx] = q
	}
	return quotas
}

func schedulerMatchesRealm(s rpc.PeerEndpoint, realm string) bool {
	r := strings.TrimSpace(realm)
	if r == "" || strings.EqualFold(r, "All") {
		return true
	}
	sr := strings.TrimSpace(s.Realm)
	if sr == "" || strings.EqualFold(sr, "All") || strings.EqualFold(sr, r) {
		return true
	}
	for _, hr := range s.HostedRealms {
		h := strings.TrimSpace(hr)
		if strings.EqualFold(h, r) || strings.EqualFold(h, "All") {
			return true
		}
	}
	return false
}

// ActivePollTargets returns the base URLs of active schedulers eligible for realm.
func ActivePollTargets(active bool, schedulers []rpc.PeerEndpoint, realm string) []string {
	if !active || len(schedulers) == 0 {
		return nil
	}
	targets := make([]string, 0, len(schedulers))
	for _, s := range schedulers {
		if !s.Active {
			continue
		}
		if !schedulerMatchesRealm(s, realm) {
			continue
		}
		targets = append(targets, s.BaseURL())
	}
	return targets
}

// EpochsForSchedulerURL resolves the leader and scheduler epochs for schedURL.
func EpochsForSchedulerURL(leaderEpoch int64, schedulers []rpc.PeerEndpoint, schedURL string) (int64, int64) {
	var schedEpoch int64
	for _, s := range schedulers {
		if s.BaseURL() == schedURL {
			schedEpoch = s.SchedulerEpoch
			if s.LeaderEpoch > leaderEpoch {
				leaderEpoch = s.LeaderEpoch
			}
			break
		}
	}
	return leaderEpoch, schedEpoch
}

// PollState tracks in-flight asynchronous lease RPC reservations per scheduler URL.
type PollState struct {
	mu       sync.Mutex
	inFlight map[string]int
	reserved int
	wg       sync.WaitGroup
}

// NewPollState initializes a PollState tracker.
func NewPollState() *PollState {
	return &PollState{inFlight: make(map[string]int)}
}

// Dispatch launches bounded non-blocking lease RPCs per idle active scheduler so
// a single blackholed Scheduler cannot stall healthy peers.
func (ps *PollState) Dispatch(
	ctx context.Context,
	freeSlots int,
	workers int,
	targets []string,
	cursor *atomic.Uint64,
	pollFn func(ctx context.Context, schedURL string, maxLease int),
) {
	if ctx.Err() != nil || len(targets) == 0 {
		return
	}
	ps.mu.Lock()
	idleTargets := make([]string, 0, len(targets))
	for _, u := range targets {
		if ps.inFlight[u] == 0 {
			idleTargets = append(idleTargets, u)
		}
	}
	available := freeSlots - ps.reserved
	if available <= 0 || len(idleTargets) == 0 {
		ps.mu.Unlock()
		return
	}
	quotas := DistributeSlots(available, workers, len(idleTargets), cursor.Add(1)-1)
	for i, u := range idleTargets {
		maxLease := quotas[i]
		if maxLease <= 0 {
			continue
		}
		schedURL := u
		ps.inFlight[schedURL] = maxLease
		ps.reserved += maxLease
		ps.wg.Add(1)
		go func() {
			defer ps.wg.Done()
			defer func() {
				ps.mu.Lock()
				ps.reserved -= maxLease
				delete(ps.inFlight, schedURL)
				ps.mu.Unlock()
			}()
			pollFn(ctx, schedURL, maxLease)
		}()
	}
	ps.mu.Unlock()
}

// Wait blocks until all in-flight asynchronous lease RPCs finish.
func (ps *PollState) Wait() {
	ps.wg.Wait()
}

// PollOnce performs a bounded parallel lease sweep across targets.
func PollOnce(
	ctx context.Context,
	freeSlots int,
	workers int,
	targets []string,
	cursor *atomic.Uint64,
	logger *slog.Logger,
	waitErrMsg string,
	pollFn func(ctx context.Context, schedURL string, maxLease int),
) {
	if ctx.Err() != nil || freeSlots <= 0 || len(targets) == 0 {
		return
	}
	quotas := DistributeSlots(freeSlots, workers, len(targets), cursor.Add(1)-1)
	var g errgroup.Group
	g.SetLimit(16)
	for i, u := range targets {
		maxLease := quotas[i]
		if maxLease <= 0 {
			continue
		}
		schedURL := u
		g.Go(func() error {
			pollFn(ctx, schedURL, maxLease)
			return nil
		})
	}
	if err := g.Wait(); err != nil && logger != nil {
		logger.Warn(waitErrMsg, "err", err)
	}
}

// RunWorkerPool runs workers consuming jobs until ctx is canceled, then drains
// unstarted queued items into discardFn, waits up to drainTimeout for in-flight work before
// canceling execCtx, and finally flushes results with a bounded grace window.
func RunWorkerPool[J any](
	ctx context.Context,
	jobs chan J,
	workers int,
	pollPeriod time.Duration,
	drainTimeout time.Duration,
	tickFn func(ctx context.Context, jobs chan J, ps *PollState),
	execFn func(execCtx context.Context, job J),
	discardFn func(job J),
	closeFlusher func(),
	cancelFlush func(),
	cancelExec func(),
) {
	refillCh := make(chan struct{}, 1)
	halfWorkers := workers / 2
	var jobsConsumed atomic.Uint64
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if ctx.Err() != nil {
					return
				}
				select {
				case <-ctx.Done():
					return
				case j, ok := <-jobs:
					if !ok {
						return
					}
					// Re-check ctx because select chooses pseudo-randomly when
					// both ctx.Done() and jobs are ready simultaneously.
					if ctx.Err() != nil {
						discardFn(j)
						return
					}
					jobsConsumed.Add(1)
					execFn(ctx, j)
					if len(jobs) <= halfWorkers {
						select {
						case refillCh <- struct{}{}:
						default:
						}
					}
				}
			}
		}()
	}

	ps := NewPollState()
	backoff := NewAdaptivePollBackoff(pollPeriod, 0)
	timer := time.NewTimer(backoff.Current())
	defer timer.Stop()

	resetTimer := func(d time.Duration) {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(d)
	}

	const minRefillGap = 20 * time.Millisecond
	var (
		lastTick     time.Time
		lastConsumed uint64
	)

loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-timer.C:
			consumed := jobsConsumed.Load()
			hadWork := consumed != lastConsumed || len(jobs) > 0
			lastConsumed = consumed
			if hadWork {
				backoff.Reset()
			} else {
				backoff.RecordIdle()
			}
			lastTick = time.Now()
			tickFn(ctx, jobs, ps)
			timer.Reset(backoff.Current())
		case <-refillCh:
			lastConsumed = jobsConsumed.Load()
			backoff.Reset()
			if now := time.Now(); now.Sub(lastTick) >= minRefillGap {
				lastTick = now
				tickFn(ctx, jobs, ps)
				resetTimer(backoff.Current())
			}
		}
	}

	ps.Wait()

	// Discard any unstarted queued jobs so shutdown never starts fresh work.
drainJobs:
	for {
		select {
		case j := <-jobs:
			discardFn(j)
		default:
			break drainJobs
		}
	}
	close(jobs)

	workersDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(workersDone)
	}()

	drainTimer := time.NewTimer(drainTimeout)
	select {
	case <-workersDone:
		drainTimer.Stop()
	case <-drainTimer.C:
		cancelExec()
		<-workersDone
	}

	flushGrace := drainTimeout
	if flushGrace > maxFlushGrace {
		flushGrace = maxFlushGrace
	}
	if flushGrace < minFlushGrace {
		flushGrace = minFlushGrace
	}
	flushTimer := time.AfterFunc(flushGrace, cancelFlush)
	closeFlusher()
	flushTimer.Stop()
}

// ResultHubConfig parameterizes a generic per-scheduler micro-batching ResultHub.
type ResultHubConfig[T any] struct {
	RunCtx         context.Context
	FlushCtx       context.Context
	QueueCap       int
	MinQueueCap    int
	BatchMaxSize   int
	BatchMaxBytes  int
	BatchFlushTime time.Duration
	OneShotCap     int
	OneShotTimeout time.Duration
	OneShotRetries int
	SubmitTimeout  time.Duration
	RetryBackoffs  []time.Duration
	JitterFn       func(time.Duration) time.Duration
	FlushWorkers   int
	Logger         *slog.Logger
	Errors         *atomic.Int64
	Configured     bool
	ActiveURLs     map[string]bool
	QueueFullMsg   string
	OneShotFullMsg string
	OneShotErrMsg  string
	BatchErrMsg    string
	RequestID      func(T) string
	ItemSize       func(T) int
	Submit         func(ctx context.Context, schedURL string, batch []T) error
}

// ResultHub manages independent bounded queues and flush goroutines per
// scheduler URL so a slow or degraded scheduler never head-of-line blocks
// healthy peers or wedges worker goroutines.
type ResultHub[T any] struct {
	cfg        ResultHubConfig[T]
	oneShotSem chan struct{}

	mu         sync.RWMutex
	closed     bool
	pruned     bool
	activeURLs map[string]bool
	queues     map[string]chan T
	wg         sync.WaitGroup
}

// NewResultHub creates a ResultHub initialized from cfg.
func NewResultHub[T any](cfg ResultHubConfig[T]) *ResultHub[T] {
	if cfg.QueueCap < cfg.MinQueueCap {
		cfg.QueueCap = cfg.MinQueueCap
	}
	if cfg.OneShotCap <= 0 {
		cfg.OneShotCap = MaxOneShotSubmits
	}
	if cfg.OneShotTimeout <= 0 {
		cfg.OneShotTimeout = OneShotSubmitTimeout
	}
	if cfg.SubmitTimeout <= 0 {
		cfg.SubmitTimeout = SubmitRPCTimeout
	}
	if cfg.FlushWorkers <= 0 {
		cfg.FlushWorkers = 1
	}
	if len(cfg.RetryBackoffs) > 0 {
		cfg.RetryBackoffs = slices.Clone(cfg.RetryBackoffs)
	}
	if cfg.JitterFn == nil {
		cfg.JitterFn = JitterBackoff
	}
	activeCopy := make(map[string]bool, len(cfg.ActiveURLs))
	for u, ok := range cfg.ActiveURLs {
		if ok {
			activeCopy[u] = true
		}
	}
	return &ResultHub[T]{
		cfg:        cfg,
		oneShotSem: make(chan struct{}, cfg.OneShotCap),
		pruned:     cfg.Configured,
		activeURLs: activeCopy,
		queues:     make(map[string]chan T),
	}
}

// Enqueue submits item into schedURL's independent bounded flush queue, or via a
// bounded one-shot goroutine if schedURL was already pruned while work was in flight.
func (h *ResultHub[T]) Enqueue(schedURL string, item T) bool {
	h.mu.RLock()
	if h.closed {
		h.mu.RUnlock()
		return false
	}
	if ch, ok := h.queues[schedURL]; ok {
		select {
		case ch <- item:
			h.mu.RUnlock()
			return true
		default:
			h.mu.RUnlock()
			h.recordDrop(h.cfg.QueueFullMsg, schedURL, item)
			return false
		}
	}
	h.mu.RUnlock()

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return false
	}
	ch, ok := h.queues[schedURL]
	if !ok {
		if h.pruned && !h.activeURLs[schedURL] {
			if h.cfg.FlushCtx.Err() != nil {
				h.mu.Unlock()
				return false
			}
			select {
			case h.oneShotSem <- struct{}{}:
				h.wg.Add(1)
				h.mu.Unlock()
				go h.submitOneShot(schedURL, item)
				return true
			default:
				h.mu.Unlock()
				h.recordDrop(h.cfg.OneShotFullMsg, schedURL, item)
				return false
			}
		}
		ch = make(chan T, h.cfg.QueueCap)
		h.queues[schedURL] = ch
		for range h.cfg.FlushWorkers {
			h.wg.Add(1)
			go h.runSchedulerFlusher(schedURL, ch)
		}
	}
	select {
	case ch <- item:
		h.mu.Unlock()
		return true
	default:
		h.mu.Unlock()
		h.recordDrop(h.cfg.QueueFullMsg, schedURL, item)
		return false
	}
}

func (h *ResultHub[T]) recordDrop(msg, schedURL string, item T) {
	if h.cfg.Errors != nil {
		h.cfg.Errors.Add(1)
	}
	if h.cfg.Logger != nil {
		h.cfg.Logger.Warn(msg, "scheduler", schedURL, "request_id", h.requestID(item))
	}
}

func (h *ResultHub[T]) requestID(item T) string {
	if h.cfg.RequestID == nil {
		return ""
	}
	return h.cfg.RequestID(item)
}

func (h *ResultHub[T]) retryBackoffs() []time.Duration {
	if len(h.cfg.RetryBackoffs) > 0 {
		return h.cfg.RetryBackoffs
	}
	return TransientSubmitBackoffs
}

func (h *ResultHub[T]) backoffDelay(backoffs []time.Duration, attempt int) time.Duration {
	if len(backoffs) == 0 {
		return 0
	}
	idx := attempt
	if idx >= len(backoffs) {
		idx = len(backoffs) - 1
	}
	base := backoffs[idx]
	if h.cfg.JitterFn != nil {
		return h.cfg.JitterFn(base)
	}
	return JitterBackoff(base)
}

func (h *ResultHub[T]) submitOneShot(schedURL string, item T) {
	defer h.wg.Done()
	defer func() { <-h.oneShotSem }()
	backoffs := h.retryBackoffs()
	var err error
	for attempt := 0; ; attempt++ {
		if h.cfg.FlushCtx.Err() != nil {
			return
		}
		rpcCtx, cancel := context.WithTimeout(h.cfg.FlushCtx, h.cfg.OneShotTimeout)
		err = h.cfg.Submit(rpcCtx, schedURL, []T{item})
		cancel()
		if err == nil {
			return
		}
		if !IsTransientSubmitError(err) || attempt >= h.cfg.OneShotRetries || h.cfg.FlushCtx.Err() != nil {
			break
		}
		delay := h.backoffDelay(backoffs, attempt)
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-h.cfg.FlushCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
	if err != nil && h.cfg.RunCtx.Err() == nil {
		if h.cfg.Errors != nil {
			h.cfg.Errors.Add(1)
		}
		if h.cfg.Logger != nil {
			h.cfg.Logger.Warn(h.cfg.OneShotErrMsg,
				"scheduler", schedURL, "request_id", h.requestID(item), "err", err)
		}
	}
}

// Prune closes and removes flush queues for schedulers no longer in activeURLs.
func (h *ResultHub[T]) Prune(activeURLs map[string]bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	cp := make(map[string]bool, len(activeURLs))
	for url, ok := range activeURLs {
		if ok {
			cp[url] = true
		}
	}
	h.pruned = true
	h.activeURLs = cp
	for url, ch := range h.queues {
		if !cp[url] {
			delete(h.queues, url)
			close(ch)
		}
	}
}

// HasQueue reports whether schedURL currently has an active flush queue entry.
func (h *ResultHub[T]) HasQueue(schedURL string) bool {
	h.mu.RLock()
	_, ok := h.queues[schedURL]
	h.mu.RUnlock()
	return ok
}

// CloseAndWait closes all scheduler queues and waits for pending flushes and one-shots.
func (h *ResultHub[T]) CloseAndWait() {
	h.mu.Lock()
	if !h.closed {
		h.closed = true
		for url, ch := range h.queues {
			delete(h.queues, url)
			close(ch)
		}
	}
	h.mu.Unlock()
	h.wg.Wait()
}

// SubmitBatchWithRetry sends send to schedURL retrying transient failures with jittered
// backoff and bisecting multi-item batches on HTTP 413 Request Entity Too Large.
func (h *ResultHub[T]) SubmitBatchWithRetry(schedURL string, send []T) {
	backoffs := h.retryBackoffs()
	var err error
	for attempt := 0; ; attempt++ {
		if h.cfg.FlushCtx.Err() != nil {
			return
		}
		rpcCtx, cancel := context.WithTimeout(h.cfg.FlushCtx, h.cfg.SubmitTimeout)
		err = h.cfg.Submit(rpcCtx, schedURL, send)
		cancel()
		if err == nil {
			return
		}
		if rpc.IsHTTPStatus(err, http.StatusRequestEntityTooLarge) && len(send) > 1 {
			mid := len(send) / 2
			h.SubmitBatchWithRetry(schedURL, send[:mid])
			h.SubmitBatchWithRetry(schedURL, send[mid:])
			return
		}
		if !IsTransientSubmitError(err) || attempt >= len(backoffs) || h.cfg.FlushCtx.Err() != nil {
			break
		}
		delay := h.backoffDelay(backoffs, attempt)
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-h.cfg.FlushCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
	if err != nil && h.cfg.RunCtx.Err() == nil {
		if h.cfg.Errors != nil {
			h.cfg.Errors.Add(1)
		}
		if h.cfg.Logger != nil {
			h.cfg.Logger.Warn(h.cfg.BatchErrMsg, "scheduler", schedURL, "count", len(send), "err", err)
		}
	}
}

func (h *ResultHub[T]) runSchedulerFlusher(schedURL string, ch <-chan T) {
	defer h.wg.Done()

	batch := make([]T, 0, h.cfg.BatchMaxSize)
	batchBytes := 0
	ticker := time.NewTicker(h.cfg.BatchFlushTime)
	defer ticker.Stop()

	flush := func() {
		if len(batch) == 0 {
			return
		}
		send := batch
		batch = make([]T, 0, h.cfg.BatchMaxSize)
		batchBytes = 0
		h.SubmitBatchWithRetry(schedURL, send)
	}

	for {
		select {
		case item, ok := <-ch:
			if !ok {
				flush()
				return
			}
			var sz int
			if h.cfg.BatchMaxBytes > 0 && h.cfg.ItemSize != nil {
				sz = h.cfg.ItemSize(item)
				if len(batch) > 0 && batchBytes+sz > h.cfg.BatchMaxBytes {
					flush()
				}
			}
			batch = append(batch, item)
			batchBytes += sz
			if len(batch) >= h.cfg.BatchMaxSize || (h.cfg.BatchMaxBytes > 0 && batchBytes >= h.cfg.BatchMaxBytes) {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}
