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
	RetentionPolicy   store.RetentionPolicy
	RetentionInterval time.Duration
	Store             store.Store
	Clock             clock.Clock
	Logger            *slog.Logger
}

// StreamEvent is pushed to SSE subscribers in real time.
type StreamEvent struct {
	Type      string          `json:"type"`
	Source    string          `json:"source"`
	Timestamp time.Time       `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
}

type busEventEnvelope struct {
	Origin string      `json:"origin"`
	Event  StreamEvent `json:"event"`
}

// batchBrokApplier is an optional high-throughput bulk persistence extension
// implemented by the PostgreSQL store.
type batchBrokApplier interface {
	ApplyBroksBatch(ctx context.Context, broks []domain.Brok) error
}

// Daemon implements the Shinken Broker role: consumes Broks concurrently from all
// active Schedulers, persists them in coalesced batches into PostgreSQL, tracks
// topology from Arbiter, fans out live events over SSE (including multi-Broker
// EventBus sync), and routes operator commands back to Schedulers.
type Daemon struct {
	opts            Options
	instanceID      string
	retentionPolicy store.RetentionPolicy
	clk             clock.Clock
	logger          *slog.Logger
	store           store.Store
	client          *rpc.Client
	startedAt       time.Time

	mu             sync.RWMutex
	active         bool
	configHash     string
	arbiterURL     string
	arbiterURLs    []string
	schedulers     []rpc.PeerEndpoint
	receivers      []rpc.PeerEndpoint
	hostRoutes     map[string]string
	lastSeq        map[string]uint64
	savedConfig    string
	edgesCacheHash string
	edgesCache     []graph.Edge
	cfgCacheHash   string
	cfgCache       map[string]any
	sfGroup        singleflight.Group

	subMu       sync.RWMutex
	subscribers map[chan StreamEvent]struct{}

	processed atomic.Int64
	errors    atomic.Int64
}

func New(opts Options) *Daemon {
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
	retPolicy := opts.RetentionPolicy
	if retPolicy == (store.RetentionPolicy{}) {
		retPolicy = store.DefaultRetentionPolicy()
	}
	logger := opts.Logger.With("daemon", opts.Name, "role", "broker")
	client := rpc.NewClient(opts.Token, 10*time.Second)
	if opts.TLS.Enabled() {
		if c, err := rpc.NewClientWithTLS(opts.Token, 10*time.Second, opts.TLS); err != nil {
			logger.Error("failed to initialize RPC TLS client, falling back to plain client", "err", err)
		} else {
			client = c
		}
	}

	arbURLs := mergeArbiterURLs(nil, opts.ArbiterURL, opts.ArbiterURLs...)
	primaryArb := strings.TrimRight(strings.TrimSpace(opts.ArbiterURL), "/")
	if primaryArb == "" && len(arbURLs) > 0 {
		primaryArb = arbURLs[0]
	}

	return &Daemon{
		opts:            opts,
		instanceID:      uuid.NewString(),
		retentionPolicy: retPolicy,
		clk:             opts.Clock,
		logger:          logger,
		store:           opts.Store,
		client:          client,
		startedAt:       opts.Clock.Now(),
		arbiterURL:      primaryArb,
		arbiterURLs:     arbURLs,
		hostRoutes:      make(map[string]string),
		lastSeq:         make(map[string]uint64),
		subscribers:     make(map[chan StreamEvent]struct{}),
	}
}

func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rpc/ping", d.handlePing)
	mux.HandleFunc("POST /rpc/config", d.handlePushConfig)
	mux.HandleFunc("POST /rpc/retention", d.handleRetention)
	return rpc.AuthMiddleware(d.opts.Token, mux)
}

func (d *Daemon) Store() store.Store { return d.store }

// Subscribe registers a live SSE event stream channel. Call the returned cancel func when done.
func (d *Daemon) Subscribe() (<-chan StreamEvent, func()) {
	ch := make(chan StreamEvent, 256)
	d.subMu.Lock()
	d.subscribers[ch] = struct{}{}
	d.subMu.Unlock()
	return ch, func() {
		d.subMu.Lock()
		if _, ok := d.subscribers[ch]; ok {
			delete(d.subscribers, ch)
			close(ch)
		}
		d.subMu.Unlock()
	}
}

func (d *Daemon) fanoutLocal(ev StreamEvent) {
	d.subMu.RLock()
	defer d.subMu.RUnlock()
	for ch := range d.subscribers {
		select {
		case ch <- ev:
		default:
			// Drop for slow consumers rather than blocking Broker ingestion.
		}
	}
}

func (d *Daemon) publish(ctx context.Context, ev StreamEvent) {
	d.fanoutLocal(ev)
	if d.store == nil {
		return
	}
	raw, err := json.Marshal(busEventEnvelope{
		Origin: d.instanceID,
		Event:  ev,
	})
	if err != nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := d.store.PublishEvent(ctx, raw); err != nil && ctx.Err() == nil {
		d.logger.Debug("event bus publish skipped", "type", ev.Type, "err", err)
	}
}

// Run polls broks from Schedulers, syncs multi-Broker SSE events via EventBus,
// polls topology from Arbiter, and runs periodic retention maintenance on isolated
// goroutines so slow retention or Arbiter timeouts never stall brok ingestion.
func (d *Daemon) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	if d.store != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d.runEventBusSubscriber(ctx)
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

	brokTicker := time.NewTicker(200 * time.Millisecond)
	defer brokTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return nil
		case <-brokTicker.C:
			d.pollBroks(ctx)
		}
	}
}

func (d *Daemon) runEventBusSubscriber(ctx context.Context) {
	for ctx.Err() == nil {
		err := d.store.SubscribeEvents(ctx, func(payload []byte) {
			var env busEventEnvelope
			if unmarshalErr := json.Unmarshal(payload, &env); unmarshalErr != nil {
				return
			}
			if env.Origin == "" || env.Origin == d.instanceID {
				return
			}
			d.fanoutLocal(env.Event)
		})
		if err == nil || ctx.Err() != nil {
			return
		}
		d.logger.Warn("event bus subscription interrupted; retrying", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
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
	_ = g.Wait()
}

func (d *Daemon) drainSchedulerBroks(ctx context.Context, s rpc.PeerEndpoint) {
	const (
		fetchLimit = 1000
		maxRounds  = 8
	)
	batchApplier, hasBatch := d.store.(batchBrokApplier)

	for range maxRounds {
		if ctx.Err() != nil {
			return
		}
		d.mu.RLock()
		after := d.lastSeq[s.Name]
		d.mu.RUnlock()

		resp, err := d.client.FetchBroks(ctx, s.BaseURL(), after, fetchLimit)
		if err != nil {
			if ctx.Err() == nil {
				d.errors.Add(1)
			}
			return
		}
		if len(resp.Broks) == 0 {
			if resp.Reset || resp.LastSeq < after {
				d.mu.Lock()
				d.lastSeq[s.Name] = resp.LastSeq
				d.mu.Unlock()
			}
			return
		}

		// Fast path: bulk coalesced persistence via ApplyBroksBatch (PostgreSQL COPY + pgx.Batch).
		if hasBatch && len(resp.Broks) > 1 {
			if err := batchApplier.ApplyBroksBatch(ctx, resp.Broks); err == nil {
				d.processed.Add(int64(len(resp.Broks)))
				lastSeq := resp.Broks[len(resp.Broks)-1].Seq
				d.mu.Lock()
				d.lastSeq[s.Name] = lastSeq
				d.mu.Unlock()
				for _, b := range resp.Broks {
					d.publish(ctx, StreamEvent{
						Type:      string(b.Type),
						Source:    b.Source,
						Timestamp: b.Timestamp,
						Data:      b.Payload,
					})
				}
				if len(resp.Broks) < fetchLimit {
					return
				}
				continue
			}
			// Fall back to individual brok application on partial batch failure.
		}

		contiguousSeq := after
		if resp.Reset {
			contiguousSeq = 0
		}
		failedEarlier := false
		for _, b := range resp.Broks {
			if err := d.store.ApplyBrok(ctx, b); err != nil {
				d.errors.Add(1)
				failedEarlier = true
				d.logger.Warn("apply brok failed", "type", b.Type, "source", b.Source, "err", err)
				continue
			}
			d.processed.Add(1)
			if !failedEarlier && b.Seq > contiguousSeq {
				contiguousSeq = b.Seq
			}
			d.publish(ctx, StreamEvent{
				Type:      string(b.Type),
				Source:    b.Source,
				Timestamp: b.Timestamp,
				Data:      b.Payload,
			})
		}
		if resp.Reset {
			nextSeq := contiguousSeq
			if nextSeq == 0 && !failedEarlier {
				nextSeq = resp.LastSeq
			}
			d.mu.Lock()
			d.lastSeq[s.Name] = nextSeq
			d.mu.Unlock()
		} else if contiguousSeq > after {
			d.mu.Lock()
			d.lastSeq[s.Name] = contiguousSeq
			d.mu.Unlock()
		}
		if len(resp.Broks) < fetchLimit || failedEarlier {
			return
		}
	}
}

func (d *Daemon) pollTopology(ctx context.Context) {
	if len(d.arbiterCandidates()) == 0 {
		return
	}
	d.mu.RLock()
	saved := d.savedConfig
	d.mu.RUnlock()

	var topo rpc.TopologySnapshot
	err := d.withArbiter(ctx, func(arbURL string) error {
		var callErr error
		topo, callErr = d.client.GetTopology(ctx, arbURL)
		return callErr
	})
	if err != nil {
		if ctx.Err() == nil {
			d.errors.Add(1)
		}
		return
	}
	for _, dm := range topo.Daemons {
		_ = d.store.UpsertDaemon(ctx, dm)
	}
	if topo.ConfigHash != "" && topo.ConfigHash != saved {
		raw, _ := json.Marshal(topo.Counts)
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
		if err := d.store.SaveConfigSnapshot(ctx, snap); err == nil {
			d.mu.Lock()
			d.savedConfig = topo.ConfigHash
			d.mu.Unlock()
		}
	}
}

// SendCommand routes an operator command to the owning Scheduler.
func (d *Daemon) SendCommand(ctx context.Context, cmd domain.ExternalCommand) error {
	url, err := d.schedulerForHost(cmd.HostName)
	if err != nil {
		return err
	}
	return d.client.SendCommand(ctx, url, cmd)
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
	_ = g.Wait()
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
	url, err := d.schedulerForHost(req.HostName)
	if err != nil {
		return err
	}
	return d.client.SubmitPassive(ctx, url, req)
}

// GetTopology fetches live cluster topology from Arbiter (falling back to Store).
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
	snap, _ := d.store.LatestConfigSnapshot(ctx)
	out := rpc.TopologySnapshot{Daemons: daemons}
	if snap != nil {
		out.ConfigHash = snap.Hash
		out.Source = snap.Source
	}
	return out, nil
}

// GetEdges fetches compiled dependency edges from Arbiter, cached per configHash
// with singleflight deduplication to prevent UI stampedes.
func (d *Daemon) GetEdges(ctx context.Context) ([]graph.Edge, error) {
	if len(d.arbiterCandidates()) == 0 {
		return nil, nil
	}
	d.mu.RLock()
	curHash := d.configHash
	if curHash != "" && curHash == d.edgesCacheHash && d.edgesCache != nil {
		cached := d.edgesCache
		d.mu.RUnlock()
		return cached, nil
	}
	d.mu.RUnlock()

	v, err, _ := d.sfGroup.Do("edges:"+curHash, func() (any, error) {
		var body struct {
			Edges []graph.Edge `json:"edges"`
		}
		if err := d.withArbiter(ctx, func(arbURL string) error {
			return d.client.GetJSON(ctx, arbURL+"/rpc/impact-graph", &body)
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
	if err != nil {
		return nil, err
	}
	return v.([]graph.Edge), nil
}

// GetConfigObjects fetches compiled objects from Arbiter for the Config Browser UI,
// cached per configHash with singleflight deduplication.
func (d *Daemon) GetConfigObjects(ctx context.Context) (map[string]any, error) {
	if len(d.arbiterCandidates()) == 0 {
		return map[string]any{}, nil
	}
	d.mu.RLock()
	curHash := d.configHash
	if curHash != "" && curHash == d.cfgCacheHash && d.cfgCache != nil {
		cached := d.cfgCache
		d.mu.RUnlock()
		return cached, nil
	}
	d.mu.RUnlock()

	v, err, _ := d.sfGroup.Do("cfg:"+curHash, func() (any, error) {
		var body map[string]any
		if err := d.withArbiter(ctx, func(arbURL string) error {
			return d.client.GetJSON(ctx, arbURL+"/rpc/config-objects", &body)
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
	if err != nil {
		return nil, err
	}
	return v.(map[string]any), nil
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

func (d *Daemon) activeArbiterURL(ctx context.Context) (string, error) {
	candidates := d.arbiterCandidates()
	if len(candidates) == 0 {
		return "", fmt.Errorf("arbiter URL not configured")
	}

	var firstHealthy string
	var lastErr error
	for _, u := range candidates {
		resp, err := d.client.Ping(ctx, u)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.Info.Active {
			d.mu.Lock()
			d.arbiterURL = u
			d.mu.Unlock()
			return u, nil
		}
		if firstHealthy == "" {
			firstHealthy = u
		}
	}
	if firstHealthy != "" {
		d.mu.Lock()
		d.arbiterURL = firstHealthy
		d.mu.Unlock()
		return firstHealthy, nil
	}
	return "", lastErr
}

func (d *Daemon) withArbiter(ctx context.Context, fn func(arbURL string) error) error {
	// Fast path: try the currently cached active Arbiter URL directly (0 extra Ping RPCs).
	d.mu.RLock()
	cached := d.arbiterURL
	multi := len(d.arbiterURLs) > 1
	d.mu.RUnlock()

	if cached != "" && !multi {
		return fn(cached)
	}
	if cached != "" {
		if err := fn(cached); err == nil {
			return nil
		}
	}
	if arbURL, err := d.activeArbiterURL(ctx); err == nil {
		return fn(arbURL)
	}
	candidates := d.arbiterCandidates()
	if len(candidates) == 0 {
		return fmt.Errorf("arbiter URL not configured")
	}
	var lastErr error
	for _, u := range candidates {
		err := fn(u)
		if err == nil {
			d.mu.Lock()
			d.arbiterURL = u
			d.mu.Unlock()
			return nil
		}
		lastErr = err
	}
	return lastErr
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
	d.configHash = req.ConfigHash
	d.schedulers = req.Peers.Schedulers
	d.receivers = req.Peers.Receivers
	if req.Peers.ArbiterURL != "" {
		d.arbiterURL = strings.TrimRight(strings.TrimSpace(req.Peers.ArbiterURL), "/")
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
