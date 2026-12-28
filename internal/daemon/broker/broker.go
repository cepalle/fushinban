// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

const (
	defaultIngestLeaseTTL = 10 * time.Second
	defaultBrokPollPeriod = 200 * time.Millisecond
	defaultArbiterVerify  = 5 * time.Second
	maxBrokRetries        = 3
	leaseReleaseTimeout   = 2 * time.Second
)

// Options configures a Broker daemon.
type Options struct {
	Name              string
	Realm             string
	Address           string
	Port              int
	Token             string
	TLS               rpc.TLSConfig
	Version           string
	ArbiterURL        string
	ArbiterURLs       []string
	IngestLeaseTTL    time.Duration
	RetentionPolicy   store.RetentionPolicy
	RetentionInterval time.Duration
	Modules           []BrokerModule
	EnabledModules    []string
	ModuleConfigs     map[string]map[string]any
	Store             store.Store
	Clock             clock.Clock
	Logger            *slog.Logger
}

// batchBrokApplier is a legacy optional bulk persistence extension without
// transactional cursor advancement. Stores implementing store.BrokBatchStore
// are preferred whenever available.
type batchBrokApplier interface {
	ApplyBroksBatch(ctx context.Context, broks []domain.Brok) error
}

type brokFailureState struct {
	seq   uint64
	count int
}

type schedPollerHandle struct {
	endpoint rpc.PeerEndpoint
	cancel   context.CancelFunc
	done     chan struct{}
}

// Daemon implements the Shinken Broker role: consumes Broks concurrently from all
// active Schedulers on independent loops, elects a single ingestor per Scheduler via
// LeaseStore, persists broks & durable cursors in single transactions, tracks topology
// from the active Arbiter, fans out live events over SSE (including coalesced multi-Broker
// EventBus sync), dispatches broks to isolated BrokerModules, and routes operator commands.
type Daemon struct {
	opts            Options
	instanceID      string
	retentionPolicy store.RetentionPolicy
	clk             clock.Clock
	logger          *slog.Logger
	store           store.Store
	client          *rpc.Client
	startedAt       time.Time

	mu                sync.RWMutex
	active            bool
	configPushed      bool
	configHash        string
	arbiterURL        string
	arbiterURLs       []string
	arbiterVerifiedAt time.Time
	arbiterVerifyTTL  time.Duration
	schedulers        []rpc.PeerEndpoint
	receivers         []rpc.PeerEndpoint
	hostRoutes        map[string]string
	lastSeq           map[string]uint64
	schedulerEpoch    map[string]int64
	cursorLoaded      map[string]bool
	heldLeases        map[string]string
	brokFailures      map[string]brokFailureState
	schedLocks        map[string]*sync.Mutex
	savedConfig       string
	edgesCacheHash    string
	edgesCache        []graph.Edge
	cfgCacheHash      string
	cfgCache          map[string]any
	sfGroup           singleflight.Group

	schedCh chan struct{}

	subMu       sync.RWMutex
	subscribers map[chan StreamEvent]struct{}
	subsClosed  bool

	busQueue   chan StreamEvent
	busDropped atomic.Int64

	modMu           sync.RWMutex
	modCtx          context.Context
	modCancel       context.CancelFunc
	modClosed       bool
	moduleFactories map[string]func() BrokerModule
	modules         map[string]*moduleRunner

	topoSynced   atomic.Bool
	processed    atomic.Int64
	errors       atomic.Int64
	deadLettered atomic.Int64
}

// New constructs a Broker daemon, failing closed if RPC TLS configuration is invalid.
func New(opts Options) (*Daemon, error) {
	if opts.Clock == nil {
		opts.Clock = clock.RealClock{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Realm == "" {
		opts.Realm = "All"
	}
	if opts.Version == "" {
		opts.Version = "1.0.0"
	}
	if opts.RetentionInterval == 0 {
		opts.RetentionInterval = time.Hour
	}
	if opts.IngestLeaseTTL <= 0 {
		opts.IngestLeaseTTL = defaultIngestLeaseTTL
	}
	retPolicy := opts.RetentionPolicy
	if retPolicy == (store.RetentionPolicy{}) {
		retPolicy = store.DefaultRetentionPolicy()
	}
	logger := opts.Logger.With("daemon", opts.Name, "role", "broker")

	// Fail closed on TLS configuration errors; never fall back to plaintext HTTP.
	client, err := rpc.NewClientWithTLS(opts.Token, 10*time.Second, opts.TLS)
	if err != nil {
		return nil, fmt.Errorf("initialize broker RPC TLS client: %w", err)
	}
	client.SetRole(string(domain.RoleBroker))

	arbURLs := mergeArbiterURLs(nil, opts.ArbiterURL, opts.ArbiterURLs...)
	primaryArb := strings.TrimRight(strings.TrimSpace(opts.ArbiterURL), "/")
	if primaryArb == "" && len(arbURLs) > 0 {
		primaryArb = arbURLs[0]
	}

	modCtx, modCancel := context.WithCancel(context.Background())

	d := &Daemon{
		opts:             opts,
		instanceID:       uuid.NewString(),
		retentionPolicy:  retPolicy,
		clk:              opts.Clock,
		logger:           logger,
		store:            opts.Store,
		client:           client,
		startedAt:        opts.Clock.Now(),
		arbiterURL:       primaryArb,
		arbiterURLs:      arbURLs,
		arbiterVerifyTTL: defaultArbiterVerify,
		hostRoutes:       make(map[string]string),
		lastSeq:          make(map[string]uint64),
		schedulerEpoch:   make(map[string]int64),
		cursorLoaded:     make(map[string]bool),
		heldLeases:       make(map[string]string),
		brokFailures:     make(map[string]brokFailureState),
		schedLocks:       make(map[string]*sync.Mutex),
		schedCh:          make(chan struct{}, 1),
		subscribers:      make(map[chan StreamEvent]struct{}),
		busQueue:         make(chan StreamEvent, eventBusQueueCap),
		modCtx:           modCtx,
		modCancel:        modCancel,
		moduleFactories:  make(map[string]func() BrokerModule),
		modules:          make(map[string]*moduleRunner),
	}

	for _, mod := range opts.Modules {
		if regErr := d.RegisterModule(mod); regErr != nil {
			logger.Warn("skipping failed initial broker module", "err", regErr)
		}
	}
	if len(opts.EnabledModules) > 0 {
		if enErr := d.EnableModules(opts.EnabledModules); enErr != nil {
			logger.Warn("some enabled broker modules failed to initialize", "err", enErr)
		}
	}

	return d, nil
}

func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rpc/ping", d.handlePing)
	mux.HandleFunc("POST /rpc/config", d.handlePushConfig)
	mux.HandleFunc("POST /rpc/retention", d.handleRetention)
	return rpc.AuthMiddleware(d.opts.Token, mux)
}

func (d *Daemon) Store() store.Store { return d.store }

// DeadLettered returns the number of poison-pill broks skipped after exhausting retries.
func (d *Daemon) DeadLettered() int64 { return d.deadLettered.Load() }

// Ready checks whether the Broker is ready to serve traffic (satisfies api.BrokerReadiness).
// It verifies store connectivity (with a bounded timeout) and, when Arbiters or Schedulers
// are configured, confirms at least one config push or topology sync has succeeded (or active).
func (d *Daemon) Ready(ctx context.Context) error {
	if d.isStopped() {
		return errors.New("broker has shut down")
	}
	if d.store == nil {
		return errors.New("broker store not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := d.store.Ping(pingCtx); err != nil {
		return fmt.Errorf("broker store ping failed: %w", err)
	}

	d.mu.RLock()
	hasClusterTargets := len(d.arbiterURLs) > 0 || d.arbiterURL != "" || len(d.schedulers) > 0
	active := d.active
	configPushed := d.configPushed
	d.mu.RUnlock()

	if hasClusterTargets && !active && !configPushed && !d.topoSynced.Load() {
		return errors.New("broker awaiting initial config push or topology sync")
	}
	return nil
}

// Run polls broks from each active Scheduler on its own independent goroutine,
// runs the coalesced multi-Broker EventBus publisher & subscriber, polls topology
// from the active Arbiter, and runs periodic retention maintenance. On exit, it
// waits for workers, releases ingest leases, closes BrokerModules, closes all SSE
// subscribers, and closes idle HTTP client connections.
func (d *Daemon) Run(ctx context.Context) error {
	defer d.client.CloseIdleConnections()
	defer d.closeAllSubscribers()
	defer d.CloseModules()
	defer d.releaseAllHeldLeases()

	var wg sync.WaitGroup
	if d.store != nil {
		wg.Add(2)
		go func() {
			defer wg.Done()
			d.runEventBusSubscriber(ctx)
		}()
		go func() {
			defer wg.Done()
			d.runEventBusPublisher(ctx)
		}()
	}

	// Isolate topology polling onto its own goroutine.
	wg.Add(1)
	go func() {
		defer wg.Done()
		topoTicker := time.NewTicker(2 * time.Second)
		defer topoTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-topoTicker.C:
				d.pollTopology(ctx)
			}
		}
	}()

	// Isolate retention maintenance onto its own goroutine so hourly rollup/pruning
	// never freezes live brok ingestion.
	if d.store != nil && d.opts.RetentionInterval > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			retTicker := time.NewTicker(d.opts.RetentionInterval)
			defer retTicker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-retTicker.C:
					if stats, err := d.store.RunRetentionMaintenance(ctx, d.retentionPolicy); err != nil {
						if ctx.Err() == nil {
							d.logger.Warn("retention maintenance failed", "err", err)
						}
					} else {
						d.logger.Info("retention maintenance completed",
							"rolled_up", stats.RolledUpLastRun,
							"pruned", stats.PrunedLastRun,
							"perfdata_rows", stats.PerfdataRows,
						)
					}
				}
			}
		}()
	}

	// Independent per-scheduler polling loops reconciled dynamically on PushConfig.
	workers := make(map[string]*schedPollerHandle)
	reconcile := func() {
		d.mu.RLock()
		scheds := append([]rpc.PeerEndpoint(nil), d.schedulers...)
		d.mu.RUnlock()

		desired := make(map[string]rpc.PeerEndpoint, len(scheds))
		for _, s := range scheds {
			if !s.Active || s.Name == "" || s.BaseURL() == "" {
				continue
			}
			desired[s.Name] = s
		}

		// Stop workers whose scheduler was removed, deactivated, or changed endpoint.
		var replacedDone map[string]chan struct{}
		for name, handle := range workers {
			ep, stillActive := desired[name]
			if !stillActive {
				handle.cancel()
				delete(workers, name)
				continue
			}
			if handle.endpoint != ep {
				handle.cancel()
				if replacedDone == nil {
					replacedDone = make(map[string]chan struct{})
				}
				replacedDone[name] = handle.done
				delete(workers, name)
			}
		}

		// Spawn independent goroutines for new or updated active schedulers.
		for name, ep := range desired {
			if _, exists := workers[name]; exists {
				continue
			}
			wCtx, wCancel := context.WithCancel(ctx)
			done := make(chan struct{})
			prevDone := replacedDone[name]
			workers[name] = &schedPollerHandle{
				endpoint: ep,
				cancel:   wCancel,
				done:     done,
			}
			wg.Add(1)
			go func(target rpc.PeerEndpoint, wCtx context.Context, done, waitPrev chan struct{}) {
				defer close(done)
				defer wg.Done()
				if waitPrev != nil {
					select {
					case <-waitPrev:
					case <-wCtx.Done():
						return
					}
				}
				d.runSchedulerPoller(wCtx, target)
			}(ep, wCtx, done, prevDone)
		}
	}

	reconcile()

	for {
		select {
		case <-ctx.Done():
			for _, handle := range workers {
				handle.cancel()
			}
			wg.Wait()
			return nil
		case <-d.schedCh:
			reconcile()
		}
	}
}

func (d *Daemon) runSchedulerPoller(ctx context.Context, s rpc.PeerEndpoint) {
	defer d.releaseSchedulerLease(s.Name)

	ticker := time.NewTicker(defaultBrokPollPeriod)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.drainSchedulerBroks(ctx, s)
		}
	}
}

func (d *Daemon) signalSchedulersChanged() {
	select {
	case d.schedCh <- struct{}{}:
	default:
	}
}

func (d *Daemon) ingestHolder() string {
	if h := strings.TrimSpace(d.opts.Name); h != "" {
		return h
	}
	return d.instanceID
}

func (d *Daemon) schedulerLock(name string) *sync.Mutex {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, ok := d.schedLocks[name]
	if !ok {
		m = &sync.Mutex{}
		d.schedLocks[name] = m
	}
	return m
}

func (d *Daemon) clearSchedulerState(name string) {
	d.mu.Lock()
	delete(d.lastSeq, name)
	delete(d.schedulerEpoch, name)
	delete(d.cursorLoaded, name)
	delete(d.heldLeases, name)
	delete(d.brokFailures, name)
	d.mu.Unlock()
}

func (d *Daemon) isCursorLoaded(name string) bool {
	d.mu.RLock()
	loaded := d.cursorLoaded[name]
	d.mu.RUnlock()
	return loaded
}

func (d *Daemon) recordBrokFailure(schedName string, seq uint64) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.brokFailures[schedName]
	if st.seq == seq {
		st.count++
	} else {
		st = brokFailureState{seq: seq, count: 1}
	}
	d.brokFailures[schedName] = st
	return st.count
}

func (d *Daemon) clearBrokFailure(schedName string) {
	d.mu.Lock()
	delete(d.brokFailures, schedName)
	d.mu.Unlock()
}

func (d *Daemon) releaseSchedulerLease(schedName string) {
	leaseStore, ok := d.store.(store.LeaseStore)
	if !ok {
		return
	}
	d.mu.Lock()
	leaseKey, held := d.heldLeases[schedName]
	delete(d.heldLeases, schedName)
	delete(d.lastSeq, schedName)
	delete(d.schedulerEpoch, schedName)
	delete(d.cursorLoaded, schedName)
	delete(d.brokFailures, schedName)
	d.mu.Unlock()
	if !held || leaseKey == "" {
		return
	}
	relCtx, cancel := context.WithTimeout(context.Background(), leaseReleaseTimeout)
	defer cancel()
	if err := leaseStore.ReleaseLease(relCtx, leaseKey, d.ingestHolder()); err != nil {
		d.logger.Warn("failed to release broker ingest lease", "scheduler", schedName, "key", leaseKey, "err", err)
	}
}

func (d *Daemon) releaseAllHeldLeases() {
	leaseStore, ok := d.store.(store.LeaseStore)
	if !ok {
		return
	}
	d.mu.Lock()
	if len(d.heldLeases) == 0 {
		d.mu.Unlock()
		return
	}
	keys := make(map[string]string, len(d.heldLeases))
	for schedName, key := range d.heldLeases {
		keys[schedName] = key
		delete(d.heldLeases, schedName)
		delete(d.lastSeq, schedName)
		delete(d.schedulerEpoch, schedName)
		delete(d.cursorLoaded, schedName)
		delete(d.brokFailures, schedName)
	}
	d.mu.Unlock()

	holder := d.ingestHolder()
	relCtx, cancel := context.WithTimeout(context.Background(), leaseReleaseTimeout)
	defer cancel()
	for schedName, key := range keys {
		if err := leaseStore.ReleaseLease(relCtx, key, holder); err != nil {
			d.logger.Warn("failed to release broker ingest lease on shutdown", "scheduler", schedName, "key", key, "err", err)
		}
	}
}

func (d *Daemon) pollBroks(ctx context.Context) {
	d.mu.RLock()
	scheds := append([]rpc.PeerEndpoint(nil), d.schedulers...)
	d.mu.RUnlock()
	if len(scheds) == 0 {
		return
	}

	// Poll all active schedulers concurrently with adaptive draining and bulk batch persistence.
	var g errgroup.Group
	g.SetLimit(16)
	for _, s := range scheds {
		if !s.Active {
			continue
		}
		sched := s
		g.Go(func() error {
			d.drainSchedulerBroks(ctx, sched)
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		d.logger.Warn("poll broks wait error", "err", err)
	}
}

func (d *Daemon) drainSchedulerBroks(ctx context.Context, s rpc.PeerEndpoint) {
	const (
		fetchLimit = 1000
		maxRounds  = 8
	)
	if d.store == nil {
		return
	}

	schedLock := d.schedulerLock(s.Name)
	schedLock.Lock()
	defer schedLock.Unlock()

	leaseStore, hasLeaseStore := d.store.(store.LeaseStore)
	leaseKey := "broker:ingest:" + s.Name
	holder := d.ingestHolder()
	var lastLeaseRenew time.Time

	acquireOrRenew := func() bool {
		if !hasLeaseStore {
			return true
		}
		_, held, err := leaseStore.AcquireOrRenewLease(ctx, leaseKey, holder, d.opts.IngestLeaseTTL)
		if err != nil {
			if ctx.Err() == nil {
				d.errors.Add(1)
				d.logger.Warn("broker ingest lease acquire/renew failed", "scheduler", s.Name, "key", leaseKey, "err", err)
			}
			d.clearSchedulerState(s.Name)
			return false
		}
		if !held {
			d.clearSchedulerState(s.Name)
			return false
		}
		d.mu.Lock()
		d.heldLeases[s.Name] = leaseKey
		d.mu.Unlock()
		lastLeaseRenew = d.clk.Now()
		return true
	}

	if !acquireOrRenew() {
		return
	}

	cursorStore, hasCursorStore := d.store.(store.BrokCursorStore)
	if hasCursorStore && !d.isCursorLoaded(s.Name) {
		cur, err := cursorStore.GetBrokCursor(ctx, s.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			if ctx.Err() == nil {
				d.errors.Add(1)
				d.logger.Warn("load durable brok cursor failed", "scheduler", s.Name, "err", err)
			}
			return
		}
		d.mu.Lock()
		if cur != nil {
			if cur.LastSeq > 0 {
				d.lastSeq[s.Name] = uint64(cur.LastSeq)
			} else {
				d.lastSeq[s.Name] = 0
			}
			d.schedulerEpoch[s.Name] = cur.SchedulerEpoch
		}
		d.cursorLoaded[s.Name] = true
		d.mu.Unlock()
	}

	brokBatchStore, hasBrokBatchStore := d.store.(store.BrokBatchStore)
	legacyBatchApplier, hasLegacyBatch := d.store.(batchBrokApplier)

	for round := range maxRounds {
		if ctx.Err() != nil {
			return
		}
		if round > 0 && hasLeaseStore && d.clk.Now().Sub(lastLeaseRenew) >= d.opts.IngestLeaseTTL/3 {
			if !acquireOrRenew() {
				return
			}
		}

		d.mu.RLock()
		after := d.lastSeq[s.Name]
		curEpoch := d.schedulerEpoch[s.Name]
		d.mu.RUnlock()

		resp, err := d.client.FetchBroks(ctx, s.BaseURL(), after, fetchLimit)
		if err != nil {
			if ctx.Err() == nil {
				d.errors.Add(1)
			}
			return
		}

		if resp.SchedulerEpoch > 0 && curEpoch > 0 && resp.SchedulerEpoch < curEpoch {
			d.logger.Warn("ignoring stale scheduler epoch brok response",
				"scheduler", s.Name, "resp_epoch", resp.SchedulerEpoch, "cur_epoch", curEpoch)
			return
		}

		if len(resp.Broks) == 0 {
			if resp.Reset || resp.LastSeq < after {
				nextEpoch := curEpoch
				if resp.SchedulerEpoch > nextEpoch {
					nextEpoch = resp.SchedulerEpoch
				}
				if hasCursorStore {
					if cerr := cursorStore.SaveBrokCursor(ctx, store.BrokCursor{
						SchedulerName:  s.Name,
						SchedulerEpoch: nextEpoch,
						LastSeq:        int64(resp.LastSeq),
						UpdatedAt:      d.clk.Now(),
					}); cerr != nil {
						if errors.Is(cerr, store.ErrStaleEpoch) {
							d.handleStaleEpoch(ctx, s.Name, cursorStore)
							return
						}
						if ctx.Err() == nil {
							d.errors.Add(1)
							d.logger.Warn("save reset brok cursor failed", "scheduler", s.Name, "err", cerr)
						}
						return
					}
				}
				d.mu.Lock()
				d.lastSeq[s.Name] = resp.LastSeq
				if nextEpoch > 0 {
					d.schedulerEpoch[s.Name] = nextEpoch
				}
				delete(d.brokFailures, s.Name)
				d.mu.Unlock()
			}
			return
		}

		batchLastSeq := resp.Broks[len(resp.Broks)-1].Seq

		// Fast path 1: transactional bulk persistence + durable cursor in ONE DB transaction
		// (even for single-brok batches whenever BrokBatchStore is available).
		if hasBrokBatchStore {
			err := brokBatchStore.ApplyBroksBatchWithCursor(ctx, s.Name, resp.SchedulerEpoch, resp.Broks, int64(batchLastSeq))
			if err == nil {
				d.processed.Add(int64(len(resp.Broks)))
				d.mu.Lock()
				d.lastSeq[s.Name] = batchLastSeq
				if resp.SchedulerEpoch > d.schedulerEpoch[s.Name] {
					d.schedulerEpoch[s.Name] = resp.SchedulerEpoch
				}
				delete(d.brokFailures, s.Name)
				d.mu.Unlock()
				d.fanoutAndDispatch(resp.Broks)
				if len(resp.Broks) < fetchLimit {
					return
				}
				continue
			}
			if errors.Is(err, store.ErrStaleEpoch) {
				d.handleStaleEpoch(ctx, s.Name, cursorStore)
				return
			}
			if ctx.Err() != nil || isContextErr(err) {
				return
			}
			// Fall back to individual brok application to isolate poison-pill broks.
		} else if hasLegacyBatch && len(resp.Broks) > 1 {
			// Fast path 2: legacy bulk persistence without transactional cursor.
			if err := legacyBatchApplier.ApplyBroksBatch(ctx, resp.Broks); err == nil {
				nextEpoch := curEpoch
				if resp.SchedulerEpoch > nextEpoch {
					nextEpoch = resp.SchedulerEpoch
				}
				if hasCursorStore {
					if cerr := cursorStore.SaveBrokCursor(ctx, store.BrokCursor{
						SchedulerName:  s.Name,
						SchedulerEpoch: nextEpoch,
						LastSeq:        int64(batchLastSeq),
						UpdatedAt:      d.clk.Now(),
					}); cerr != nil {
						if errors.Is(cerr, store.ErrStaleEpoch) {
							d.handleStaleEpoch(ctx, s.Name, cursorStore)
							return
						}
						if ctx.Err() == nil {
							d.errors.Add(1)
							d.logger.Warn("save brok cursor failed after batch apply", "scheduler", s.Name, "err", cerr)
						}
					}
				}
				d.processed.Add(int64(len(resp.Broks)))
				d.mu.Lock()
				d.lastSeq[s.Name] = batchLastSeq
				if nextEpoch > 0 {
					d.schedulerEpoch[s.Name] = nextEpoch
				}
				delete(d.brokFailures, s.Name)
				d.mu.Unlock()
				d.fanoutAndDispatch(resp.Broks)
				if len(resp.Broks) < fetchLimit {
					return
				}
				continue
			}
		}

		// Individual fallback path: break immediately on failure (preventing poison-pill
		// amplification) and dead-letter after bounded retries so ingestion never wedges.
		epochReset := resp.Reset || (resp.SchedulerEpoch > 0 && curEpoch > 0 && resp.SchedulerEpoch > curEpoch)
		contiguousSeq := after
		if epochReset {
			contiguousSeq = 0
		}
		failed := false
		staleEpoch := false
		var appliedBroks []domain.Brok

		for _, b := range resp.Broks {
			if ctx.Err() != nil {
				failed = true
				break
			}
			if err := d.applySingleBrok(ctx, s.Name, resp.SchedulerEpoch, b); err != nil {
				if errors.Is(err, store.ErrStaleEpoch) {
					staleEpoch = true
					d.handleStaleEpoch(ctx, s.Name, cursorStore)
					break
				}
				if ctx.Err() != nil || isContextErr(err) {
					failed = true
					break
				}
				d.errors.Add(1)
				attempts := d.recordBrokFailure(s.Name, b.Seq)
				if attempts >= maxBrokRetries {
					d.clearBrokFailure(s.Name)
					d.deadLettered.Add(1)
					d.logger.Error("dead-lettering poison brok after max retries",
						"scheduler", s.Name, "seq", b.Seq, "type", b.Type, "source", b.Source,
						"attempts", attempts, "err", err)
					if b.Seq > contiguousSeq {
						contiguousSeq = b.Seq
					}
					continue
				}
				d.logger.Warn("apply brok failed; halting batch for retry",
					"scheduler", s.Name, "seq", b.Seq, "type", b.Type, "source", b.Source,
					"attempt", attempts, "max_retries", maxBrokRetries, "err", err)
				failed = true
				break
			}

			d.clearBrokFailure(s.Name)
			d.processed.Add(1)
			if b.Seq > contiguousSeq {
				contiguousSeq = b.Seq
			}
			d.publish(StreamEvent{
				Type:      string(b.Type),
				Source:    b.Source,
				Timestamp: b.Timestamp,
				Data:      b.Payload,
			})
			appliedBroks = append(appliedBroks, b)
		}

		if len(appliedBroks) > 0 {
			d.dispatchModules(appliedBroks)
		}

		if staleEpoch {
			return
		}

		nextSeq := contiguousSeq
		advance := false
		if epochReset {
			if nextSeq == 0 && !failed {
				nextSeq = resp.LastSeq
			}
			advance = true
		} else if contiguousSeq > after {
			advance = true
		}

		if advance {
			nextEpoch := curEpoch
			if resp.SchedulerEpoch > nextEpoch {
				nextEpoch = resp.SchedulerEpoch
			}
			if hasCursorStore {
				if cerr := cursorStore.SaveBrokCursor(ctx, store.BrokCursor{
					SchedulerName:  s.Name,
					SchedulerEpoch: nextEpoch,
					LastSeq:        int64(nextSeq),
					UpdatedAt:      d.clk.Now(),
				}); cerr != nil {
					if errors.Is(cerr, store.ErrStaleEpoch) {
						d.handleStaleEpoch(ctx, s.Name, cursorStore)
						return
					}
					if ctx.Err() == nil {
						d.errors.Add(1)
						d.logger.Warn("save brok cursor failed", "scheduler", s.Name, "seq", nextSeq, "err", cerr)
					}
				}
			}
			d.mu.Lock()
			d.lastSeq[s.Name] = nextSeq
			if nextEpoch > 0 {
				d.schedulerEpoch[s.Name] = nextEpoch
			}
			d.mu.Unlock()
		}

		if len(resp.Broks) < fetchLimit || failed {
			return
		}
	}
}

func (d *Daemon) fanoutAndDispatch(broks []domain.Brok) {
	for _, b := range broks {
		d.publish(StreamEvent{
			Type:      string(b.Type),
			Source:    b.Source,
			Timestamp: b.Timestamp,
			Data:      b.Payload,
		})
	}
	d.dispatchModules(broks)
}

func (d *Daemon) applySingleBrok(ctx context.Context, schedName string, epoch int64, b domain.Brok) error {
	if b.Type == domain.BrokInitialSync && epoch > 0 {
		if fenced, ok := d.store.(store.FencedStateStore); ok {
			var p domain.InitialSyncPayload
			if err := json.Unmarshal(b.Payload, &p); err != nil {
				return err
			}
			targetSched := p.SchedulerName
			if targetSched == "" {
				targetSched = schedName
			}
			if err := fenced.SyncSchedulerStateFenced(ctx, targetSched, epoch, p.Hosts, p.Services); err != nil {
				return err
			}
			for _, dt := range p.Downtimes {
				if err := d.store.UpsertDowntime(ctx, dt); err != nil {
					return err
				}
			}
			for _, a := range p.Acknowledgements {
				if err := d.store.UpsertAcknowledgement(ctx, a); err != nil {
					return err
				}
			}
			for _, c := range p.Comments {
				if err := d.store.UpsertComment(ctx, c); err != nil {
					return err
				}
			}
			for _, cd := range p.ContactDowntimes {
				if err := d.store.UpsertContactDowntime(ctx, cd); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return d.store.ApplyBrok(ctx, b)
}

func (d *Daemon) handleStaleEpoch(ctx context.Context, schedName string, cursorStore store.BrokCursorStore) {
	d.logger.Warn("stale scheduler epoch rejected; preserving cursor without regression", "scheduler", schedName)
	if cursorStore == nil {
		return
	}
	cur, err := cursorStore.GetBrokCursor(ctx, schedName)
	if err != nil || cur == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	curEpoch := d.schedulerEpoch[schedName]
	if cur.SchedulerEpoch > curEpoch {
		d.schedulerEpoch[schedName] = cur.SchedulerEpoch
		if cur.LastSeq >= 0 {
			d.lastSeq[schedName] = uint64(cur.LastSeq)
		}
		delete(d.brokFailures, schedName)
	} else if cur.SchedulerEpoch == curEpoch && cur.LastSeq > 0 && uint64(cur.LastSeq) > d.lastSeq[schedName] {
		d.lastSeq[schedName] = uint64(cur.LastSeq)
	}
}

func isContextErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (d *Daemon) pollTopology(ctx context.Context) {
	if d.store == nil || len(d.arbiterCandidates()) == 0 {
		return
	}
	d.mu.RLock()
	saved := d.savedConfig
	d.mu.RUnlock()

	rpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// Always verify the target Arbiter is Active before fetching topology so a
	// standby/demoted Arbiter never overwrites live daemons with healthy=false.
	arbURL, err := d.verifiedArbiterForTopology(rpcCtx)
	if err != nil {
		if ctx.Err() == nil {
			d.errors.Add(1)
			d.logger.Debug("topology poll skipped: no active arbiter", "err", err)
		}
		return
	}

	topo, err := d.client.GetTopology(rpcCtx, arbURL)
	if err != nil {
		d.invalidateArbiterVerification()
		if len(d.arbiterCandidates()) > 1 {
			if retryURL, retryErr := d.activeArbiterURL(rpcCtx); retryErr == nil && retryURL != arbURL {
				topo, err = d.client.GetTopology(rpcCtx, retryURL)
			}
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			d.errors.Add(1)
		}
		return
	}

	d.topoSynced.Store(true)
	for _, dm := range topo.Daemons {
		if err := d.store.UpsertDaemon(ctx, dm); err != nil && ctx.Err() == nil {
			d.errors.Add(1)
			d.logger.Warn("upsert daemon failed", "daemon_name", dm.Name, "role", dm.Role, "err", err)
		}
	}
	if topo.ConfigHash != "" && topo.ConfigHash != saved {
		raw, marshalErr := json.Marshal(topo.Counts)
		if marshalErr != nil {
			d.logger.Warn("marshal topology counts failed", "hash", topo.ConfigHash, "err", marshalErr)
			raw = json.RawMessage(`{}`)
		}
		snap := domain.ConfigSnapshot{
			Hash:         topo.ConfigHash,
			Source:       topo.Source,
			LoadedAt:     d.clk.Now(),
			HostCount:    topo.Counts["hosts"],
			ServiceCount: topo.Counts["services"],
			CommandCount: topo.Counts["commands"],
			ContactCount: topo.Counts["contacts"],
			RealmCount:   topo.Counts["realms"],
			RawSummary:   raw,
		}
		if err := d.store.SaveConfigSnapshot(ctx, snap); err != nil {
			if ctx.Err() == nil {
				d.errors.Add(1)
				d.logger.Warn("save config snapshot failed", "hash", topo.ConfigHash, "err", err)
			}
		} else {
			d.mu.Lock()
			d.savedConfig = topo.ConfigHash
			d.mu.Unlock()
		}
	}
}

// SendCommand routes an operator command to the owning Scheduler.
func (d *Daemon) SendCommand(ctx context.Context, cmd domain.ExternalCommand) error {
	targetURL, err := d.schedulerForHost(cmd.HostName)
	if err != nil {
		return err
	}
	return d.client.SendCommand(ctx, targetURL, cmd)
}

// SendGlobalCommand broadcasts a cluster-wide command (such as contact downtimes)
// to every active Scheduler so all realms enforce the change consistently.
func (d *Daemon) SendGlobalCommand(ctx context.Context, cmd domain.ExternalCommand) error {
	if cmd.Kind == domain.CmdScheduleContactDowntime && strings.TrimSpace(cmd.TargetID) == "" {
		cmd.TargetID = uuid.NewString()
	}
	d.mu.RLock()
	seen := make(map[string]bool)
	var urls []string
	for _, s := range d.schedulers {
		if !s.Active {
			continue
		}
		u := s.BaseURL()
		if u != "" && !seen[u] {
			seen[u] = true
			urls = append(urls, u)
		}
	}
	d.mu.RUnlock()
	if len(urls) == 0 {
		return fmt.Errorf("no active scheduler available")
	}
	var (
		mu   sync.Mutex
		errs []error
		g    errgroup.Group
	)
	g.SetLimit(16)
	for _, u := range urls {
		targetURL := u
		g.Go(func() error {
			if err := d.client.SendCommand(ctx, targetURL, cmd); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
			return nil
		})
	}
	if waitErr := g.Wait(); waitErr != nil {
		errs = append(errs, waitErr)
	}
	return errors.Join(errs...)
}

// SubmitPassive routes a passive check via a Receiver if available, else directly to Scheduler.
func (d *Daemon) SubmitPassive(ctx context.Context, req rpc.PassiveCheckRequest) error {
	d.mu.RLock()
	receivers := append([]rpc.PeerEndpoint(nil), d.receivers...)
	d.mu.RUnlock()
	for _, rv := range receivers {
		if rv.Active {
			return d.client.SubmitPassive(ctx, rv.BaseURL(), req)
		}
	}
	targetURL, err := d.schedulerForHost(req.HostName)
	if err != nil {
		return err
	}
	return d.client.SubmitPassive(ctx, targetURL, req)
}

// GetTopology fetches live cluster topology from the active Arbiter (falling back to Store).
func (d *Daemon) GetTopology(ctx context.Context) (rpc.TopologySnapshot, error) {
	if len(d.arbiterCandidates()) > 0 {
		var topo rpc.TopologySnapshot
		if err := d.withArbiter(ctx, func(arbURL string) error {
			var callErr error
			topo, callErr = d.client.GetTopology(ctx, arbURL)
			return callErr
		}); err == nil {
			return topo, nil
		}
	}
	daemons, err := d.store.ListDaemons(ctx)
	if err != nil {
		return rpc.TopologySnapshot{}, err
	}
	snap, snapErr := d.store.LatestConfigSnapshot(ctx)
	if snapErr != nil && !errors.Is(snapErr, store.ErrNotFound) {
		d.logger.Warn("load latest config snapshot failed during topology fallback", "err", snapErr)
	}
	out := rpc.TopologySnapshot{Daemons: daemons}
	if snap != nil {
		out.ConfigHash = snap.Hash
		out.Source = snap.Source
	}
	return out, nil
}

// GetEdges fetches compiled dependency edges from Arbiter, cached per configHash
// with singleflight deduplication and a detached RPC context so one caller
// disconnecting never cancels coalesced peers.
func (d *Daemon) GetEdges(ctx context.Context) ([]graph.Edge, error) {
	if len(d.arbiterCandidates()) == 0 {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	d.mu.RLock()
	curHash := d.configHash
	if curHash != "" && curHash == d.edgesCacheHash && d.edgesCache != nil {
		cached := d.edgesCache
		d.mu.RUnlock()
		return cached, nil
	}
	d.mu.RUnlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	ch := d.sfGroup.DoChan("edges:"+curHash, func() (any, error) {
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		var body struct {
			Edges []graph.Edge `json:"edges"`
		}
		if err := d.withArbiter(sfCtx, func(arbURL string) error {
			return d.client.GetJSON(sfCtx, arbURL+"/rpc/impact-graph", &body)
		}); err != nil {
			return nil, err
		}
		if curHash != "" {
			d.mu.Lock()
			d.edgesCacheHash = curHash
			d.edgesCache = body.Edges
			d.mu.Unlock()
		}
		return body.Edges, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.([]graph.Edge), nil
	}
}

// GetConfigObjects fetches compiled objects from Arbiter for the Config Browser UI,
// cached per configHash with singleflight deduplication and a detached RPC context
// so one caller disconnecting never fails coalesced peers.
func (d *Daemon) GetConfigObjects(ctx context.Context) (map[string]any, error) {
	if len(d.arbiterCandidates()) == 0 {
		return map[string]any{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	d.mu.RLock()
	curHash := d.configHash
	if curHash != "" && curHash == d.cfgCacheHash && d.cfgCache != nil {
		cached := d.cfgCache
		d.mu.RUnlock()
		return cached, nil
	}
	d.mu.RUnlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	ch := d.sfGroup.DoChan("cfg:"+curHash, func() (any, error) {
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		var body map[string]any
		if err := d.withArbiter(sfCtx, func(arbURL string) error {
			return d.client.GetJSON(sfCtx, arbURL+"/rpc/config-objects", &body)
		}); err != nil {
			return nil, err
		}
		if curHash != "" {
			d.mu.Lock()
			d.cfgCacheHash = curHash
			d.cfgCache = body
			d.mu.Unlock()
		}
		return body, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(map[string]any), nil
	}
}

// GetDiscoveryRules fetches compiled discovery rules from Arbiter.
func (d *Daemon) GetDiscoveryRules(ctx context.Context) ([]domain.DiscoveryRule, error) {
	if len(d.arbiterCandidates()) == 0 {
		return nil, nil
	}
	var body struct {
		Rules []domain.DiscoveryRule `json:"rules"`
	}
	if err := d.withArbiter(ctx, func(arbURL string) error {
		return d.client.GetJSON(ctx, arbURL+"/rpc/discovery-rules", &body)
	}); err != nil {
		return nil, err
	}
	return body.Rules, nil
}

// TriggerReload instructs the active Arbiter to hot-reload configuration.
func (d *Daemon) TriggerReload(ctx context.Context) (rpc.ReloadResponse, error) {
	if len(d.arbiterCandidates()) == 0 {
		return rpc.ReloadResponse{OK: false, Message: "arbiter URL not configured"}, fmt.Errorf("arbiter URL not configured")
	}
	var resp rpc.ReloadResponse
	err := d.withArbiter(ctx, func(arbURL string) error {
		var callErr error
		resp, callErr = d.client.TriggerReload(ctx, arbURL)
		return callErr
	})
	return resp, err
}

// ListConfigFiles lists editable .cfg files managed by the active Arbiter.
func (d *Daemon) ListConfigFiles(ctx context.Context) ([]domain.ConfigFileEntry, error) {
	if len(d.arbiterCandidates()) == 0 {
		return nil, fmt.Errorf("arbiter URL not configured")
	}
	var body rpc.ConfigFilesResponse
	if err := d.withArbiter(ctx, func(arbURL string) error {
		return d.client.GetJSON(ctx, arbURL+"/rpc/files", &body)
	}); err != nil {
		return nil, err
	}
	return body.Files, nil
}

// GetConfigFile retrieves a single editable .cfg file from the active Arbiter.
func (d *Daemon) GetConfigFile(ctx context.Context, relPath string) (*domain.ConfigFileEntry, error) {
	if len(d.arbiterCandidates()) == 0 {
		return nil, fmt.Errorf("arbiter URL not configured")
	}
	var entry domain.ConfigFileEntry
	if err := d.withArbiter(ctx, func(arbURL string) error {
		target := arbURL + "/rpc/files?path=" + url.QueryEscape(relPath)
		return d.client.GetJSON(ctx, target, &entry)
	}); err != nil {
		return nil, err
	}
	return &entry, nil
}

// SaveConfigFile validates and atomically writes a .cfg file on the active Arbiter.
func (d *Daemon) SaveConfigFile(ctx context.Context, req rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error) {
	if len(d.arbiterCandidates()) == 0 {
		return rpc.SaveConfigFileResponse{OK: false, Path: req.Path, Message: "arbiter URL not configured"}, fmt.Errorf("arbiter URL not configured")
	}
	var resp rpc.SaveConfigFileResponse
	err := d.withArbiter(ctx, func(arbURL string) error {
		return d.client.PutJSON(ctx, arbURL+"/rpc/files", req, &resp)
	})
	return resp, err
}

// DeleteConfigFile removes a .cfg file on the active Arbiter after staging validation.
func (d *Daemon) DeleteConfigFile(ctx context.Context, relPath string) error {
	if len(d.arbiterCandidates()) == 0 {
		return fmt.Errorf("arbiter URL not configured")
	}
	return d.withArbiter(ctx, func(arbURL string) error {
		target := arbURL + "/rpc/files?path=" + url.QueryEscape(relPath)
		return d.client.DeleteJSON(ctx, target, nil)
	})
}

func (d *Daemon) arbiterCandidates() []string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return mergeArbiterURLs(nil, d.arbiterURL, d.arbiterURLs...)
}

func (d *Daemon) invalidateArbiterVerification() {
	d.mu.Lock()
	d.arbiterVerifiedAt = time.Time{}
	d.mu.Unlock()
}

// activeArbiterURL probes configured Arbiter candidates and returns ONLY an Arbiter
// explicitly reporting Info.Active == true. It NEVER falls back to a standby Arbiter.
func (d *Daemon) activeArbiterURL(ctx context.Context) (string, error) {
	candidates := d.arbiterCandidates()
	if len(candidates) == 0 {
		return "", fmt.Errorf("arbiter URL not configured")
	}

	var (
		lastErr    error
		sawStandby bool
	)
	for _, u := range candidates {
		resp, err := d.client.Ping(ctx, u)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.Info.Active {
			d.mu.Lock()
			d.arbiterURL = u
			d.arbiterVerifiedAt = d.clk.Now()
			d.mu.Unlock()
			return u, nil
		}
		sawStandby = true
	}

	d.invalidateArbiterVerification()
	if sawStandby && lastErr == nil {
		return "", fmt.Errorf("no active arbiter available (all reachable arbiters are in standby)")
	}
	if lastErr != nil {
		return "", fmt.Errorf("no active arbiter available: %w", lastErr)
	}
	return "", fmt.Errorf("no active arbiter available")
}

func (d *Daemon) verifiedArbiterForTopology(ctx context.Context) (string, error) {
	candidates := d.arbiterCandidates()
	if len(candidates) == 0 {
		return "", fmt.Errorf("arbiter URL not configured")
	}
	arbURL, err := d.activeArbiterURL(ctx)
	if err == nil {
		return arbURL, nil
	}
	// Compatibility for minimal single-arbiter servers that do not expose /rpc/ping (HTTP 404).
	if len(candidates) == 1 && isHTTP404(err) {
		return candidates[0], nil
	}
	return "", err
}

func (d *Daemon) withArbiter(ctx context.Context, fn func(arbURL string) error) error {
	candidates := d.arbiterCandidates()
	if len(candidates) == 0 {
		return fmt.Errorf("arbiter URL not configured")
	}

	d.mu.RLock()
	cached := d.arbiterURL
	verifiedAt := d.arbiterVerifiedAt
	verifyTTL := d.arbiterVerifyTTL
	d.mu.RUnlock()

	if cached != "" && !verifiedAt.IsZero() && d.clk.Now().Sub(verifiedAt) < verifyTTL {
		if err := fn(cached); err == nil {
			return nil
		}
		d.invalidateArbiterVerification()
	}

	arbURL, err := d.activeArbiterURL(ctx)
	if err != nil {
		// Compatibility for minimal single-arbiter servers that do not expose /rpc/ping (HTTP 404).
		if len(candidates) == 1 && isHTTP404(err) {
			return fn(candidates[0])
		}
		return err
	}

	if err := fn(arbURL); err != nil {
		d.invalidateArbiterVerification()
		return err
	}
	return nil
}

func isHTTP404(err error) bool {
	return err != nil && strings.Contains(err.Error(), "HTTP 404")
}

func mergeArbiterURLs(existing []string, primary string, extras ...string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(raw string) {
		u := strings.TrimRight(strings.TrimSpace(raw), "/")
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		out = append(out, u)
	}
	add(primary)
	for _, u := range existing {
		add(u)
	}
	for _, u := range extras {
		add(u)
	}
	return out
}

func (d *Daemon) schedulerForHost(hostName string) (string, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if u, ok := d.hostRoutes[hostName]; ok && u != "" {
		return u, nil
	}
	for _, s := range d.schedulers {
		if s.Active {
			return s.BaseURL(), nil
		}
	}
	return "", fmt.Errorf("no active scheduler available for host %q", hostName)
}

func (d *Daemon) Info() domain.DaemonInfo {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RoleBroker,
		Realm:         d.opts.Realm,
		Address:       d.opts.Address,
		Port:          d.opts.Port,
		Active:        d.active,
		Healthy:       true,
		ConfigHash:    d.configHash,
		Version:       d.opts.Version,
		LastHeartbeat: d.clk.Now(),
		StartedAt:     d.startedAt,
		Stats: domain.DaemonStats{
			BroksProcessed: d.processed.Load(),
			Errors:         d.errors.Load(),
		},
	}
}

func (d *Daemon) handlePing(w http.ResponseWriter, _ *http.Request) {
	info := d.Info()
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{Info: info, ConfigHash: info.ConfigHash, Stats: info.Stats})
}

func (d *Daemon) handlePushConfig(w http.ResponseWriter, r *http.Request) {
	var req rpc.PushConfigRequest
	if err := rpc.DecodeJSON(r, &req); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	d.mu.Lock()
	d.active = req.Active
	d.configPushed = true
	d.configHash = req.ConfigHash
	d.schedulers = append([]rpc.PeerEndpoint(nil), req.Peers.Schedulers...)
	d.receivers = append([]rpc.PeerEndpoint(nil), req.Peers.Receivers...)
	if req.Peers.ArbiterURL != "" {
		newArb := strings.TrimRight(strings.TrimSpace(req.Peers.ArbiterURL), "/")
		if newArb != d.arbiterURL {
			d.arbiterURL = newArb
			d.arbiterVerifiedAt = time.Time{}
		}
		d.arbiterURLs = mergeArbiterURLs(d.arbiterURLs, d.arbiterURL)
	}
	if len(req.Peers.Arbiters) > 0 {
		var peerArbs []string
		for _, a := range req.Peers.Arbiters {
			peerArbs = append(peerArbs, a.BaseURL())
		}
		d.arbiterURLs = mergeArbiterURLs(d.arbiterURLs, d.arbiterURL, peerArbs...)
	}
	if req.Peers.HostRoutes != nil {
		d.hostRoutes = req.Peers.HostRoutes
	}
	d.mu.Unlock()
	d.signalSchedulersChanged()
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handleRetention(w http.ResponseWriter, r *http.Request) {
	var req rpc.RetentionRequest
	if err := rpc.DecodeJSON(r, &req); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if d.store == nil {
		rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "store not configured"})
		return
	}
	snap, err := d.store.LoadRetention(r.Context(), req.HostNames)
	if err != nil {
		d.errors.Add(1)
		rpc.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	snap.SchedulerName = req.SchedulerName
	rpc.WriteJSON(w, http.StatusOK, snap)
}
