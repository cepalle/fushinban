// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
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
	AuthOptions       rpc.AuthOptions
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
// LeaseStore, persists broks & durable cursors in single fenced transactions, tracks topology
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
	leaderEpoch       atomic.Int64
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

	subMu           sync.RWMutex
	subscribers     map[chan StreamEvent]struct{}
	subsClosed      bool
	localSSEDropped atomic.Int64

	busQueue        chan StreamEvent
	busDropped      atomic.Int64
	busResyncNeeded atomic.Bool

	modMu           sync.RWMutex
	modCtx          context.Context
	modCancel       context.CancelFunc
	modClosed       bool
	moduleFactories map[string]func() BrokerModule
	modules         map[string]*moduleRunner
	dispatchDropped atomic.Int64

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
	client, err := rpc.NewClientWithOptions(rpc.ClientOptions{
		Token:   opts.Token,
		Timeout: 10 * time.Second,
		TLS:     opts.TLS,
		Role:    string(domain.RoleBroker),
	})
	if err != nil {
		return nil, fmt.Errorf("initialize broker RPC TLS client: %w", err)
	}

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

func (d *Daemon) Store() store.Store { return d.store }

// DeadLettered returns the number of poison-pill broks skipped after exhausting retries.
func (d *Daemon) DeadLettered() int64 { return d.deadLettered.Load() }

// DroppedPublish returns the number of EventBus events dropped due to queue saturation.
func (d *Daemon) DroppedPublish() int64 { return d.busDropped.Load() }

// DroppedDispatch returns the number of brok batches dropped when a BrokerModule queue was full.
func (d *Daemon) DroppedDispatch() int64 { return d.dispatchDropped.Load() }

// DroppedLocalSSE returns the number of SSE events dropped for slow local subscribers.
func (d *Daemon) DroppedLocalSSE() int64 { return d.localSSEDropped.Load() }

// Ready checks whether the Broker is ready to serve traffic (satisfies api.BrokerReadiness).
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
// from the active Arbiter, and runs periodic retention maintenance.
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

		var replacedDone map[string]chan struct{}
		for name, handle := range workers {
			ep, stillActive := desired[name]
			if !stillActive {
				handle.cancel()
				delete(workers, name)
				continue
			}
			if handle.endpoint.Address != ep.Address ||
				handle.endpoint.Port != ep.Port ||
				handle.endpoint.Scheme != ep.Scheme ||
				handle.endpoint.Realm != ep.Realm {
				handle.cancel()
				if replacedDone == nil {
					replacedDone = make(map[string]chan struct{})
				}
				replacedDone[name] = handle.done
				delete(workers, name)
			}
		}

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
