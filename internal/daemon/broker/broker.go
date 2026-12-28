// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

// Options configures a Broker daemon.
type Options struct {
	Name       string
	Realm      string
	Address    string
	Port       int
	Token      string
	TLS        rpc.TLSConfig
	Version    string
	ArbiterURL string
	Store      store.Store
	Clock      clock.Clock
	Logger     *slog.Logger
}

// StreamEvent is pushed to SSE subscribers in real time.
type StreamEvent struct {
	Type      string          `json:"type"`
	Source    string          `json:"source"`
	Timestamp time.Time       `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
}

// Daemon implements the Shinken Broker role: consumes Broks from all active
// Schedulers, persists them into PostgreSQL, tracks topology from Arbiter,
// fans out live events over SSE, and routes operator commands back to Schedulers.
type Daemon struct {
	opts      Options
	clk       clock.Clock
	logger    *slog.Logger
	store     store.Store
	client    *rpc.Client
	startedAt time.Time

	mu          sync.RWMutex
	active      bool
	configHash  string
	arbiterURL  string
	schedulers  []rpc.PeerEndpoint
	receivers   []rpc.PeerEndpoint
	hostRoutes  map[string]string
	lastSeq     map[string]uint64
	savedConfig string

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
	logger := opts.Logger.With("daemon", opts.Name, "role", "broker")
	client := rpc.NewClient(opts.Token, 10*time.Second)
	if opts.TLS.Enabled() {
		if c, err := rpc.NewClientWithTLS(opts.Token, 10*time.Second, opts.TLS); err != nil {
			logger.Error("failed to initialize RPC TLS client, falling back to plain client", "err", err)
		} else {
			client = c
		}
	}
	return &Daemon{
		opts:        opts,
		clk:         opts.Clock,
		logger:      logger,
		store:       opts.Store,
		client:      client,
		startedAt:   opts.Clock.Now(),
		arbiterURL:  opts.ArbiterURL,
		hostRoutes:  make(map[string]string),
		lastSeq:     make(map[string]uint64),
		subscribers: make(map[chan StreamEvent]struct{}),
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
	ch := make(chan StreamEvent, 64)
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

func (d *Daemon) publish(ev StreamEvent) {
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

// Run polls broks from Schedulers and topology from Arbiter until ctx is cancelled.
func (d *Daemon) Run(ctx context.Context) error {
	brokTicker := time.NewTicker(300 * time.Millisecond)
	topoTicker := time.NewTicker(2 * time.Second)
	defer brokTicker.Stop()
	defer topoTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-brokTicker.C:
			d.pollBroks(ctx)
		case <-topoTicker.C:
			d.pollTopology(ctx)
		}
	}
}

func (d *Daemon) pollBroks(ctx context.Context) {
	d.mu.RLock()
	scheds := append([]rpc.PeerEndpoint(nil), d.schedulers...)
	d.mu.RUnlock()

	for _, s := range scheds {
		if !s.Active {
			continue
		}
		d.mu.RLock()
		after := d.lastSeq[s.Name]
		d.mu.RUnlock()

		resp, err := d.client.FetchBroks(ctx, s.BaseURL(), after, 200)
		if err != nil {
			if ctx.Err() == nil {
				d.errors.Add(1)
			}
			continue
		}
		if len(resp.Broks) == 0 {
			if resp.Reset || resp.LastSeq < after {
				d.mu.Lock()
				d.lastSeq[s.Name] = resp.LastSeq
				d.mu.Unlock()
			}
			continue
		}
		maxSeq := after
		if resp.Reset {
			maxSeq = 0
		}
		for _, b := range resp.Broks {
			if err := d.store.ApplyBrok(ctx, b); err != nil {
				d.errors.Add(1)
				d.logger.Warn("apply brok failed", "type", b.Type, "source", b.Source, "err", err)
				continue
			}
			d.processed.Add(1)
			if b.Seq > maxSeq {
				maxSeq = b.Seq
			}
			d.publish(StreamEvent{
				Type:      string(b.Type),
				Source:    b.Source,
				Timestamp: b.Timestamp,
				Data:      b.Payload,
			})
		}
		if resp.Reset {
			nextSeq := maxSeq
			if nextSeq == 0 {
				nextSeq = resp.LastSeq
			}
			d.mu.Lock()
			d.lastSeq[s.Name] = nextSeq
			d.mu.Unlock()
		} else if maxSeq > after {
			d.mu.Lock()
			d.lastSeq[s.Name] = maxSeq
			d.mu.Unlock()
		}
	}
}

func (d *Daemon) pollTopology(ctx context.Context) {
	d.mu.RLock()
	arbURL := d.arbiterURL
	saved := d.savedConfig
	d.mu.RUnlock()
	if arbURL == "" {
		return
	}
	topo, err := d.client.GetTopology(ctx, arbURL)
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
	d.mu.RLock()
	arbURL := d.arbiterURL
	d.mu.RUnlock()
	if arbURL != "" {
		if topo, err := d.client.GetTopology(ctx, arbURL); err == nil {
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

// GetEdges fetches compiled dependency edges from Arbiter.
func (d *Daemon) GetEdges(ctx context.Context) ([]graph.Edge, error) {
	d.mu.RLock()
	arbURL := d.arbiterURL
	d.mu.RUnlock()
	if arbURL == "" {
		return nil, nil
	}
	var body struct {
		Edges []graph.Edge `json:"edges"`
	}
	if err := d.client.GetJSON(ctx, arbURL+"/rpc/impact-graph", &body); err != nil {
		return nil, err
	}
	return body.Edges, nil
}

// GetConfigObjects fetches compiled objects from Arbiter for the Config Browser UI.
func (d *Daemon) GetConfigObjects(ctx context.Context) (map[string]any, error) {
	d.mu.RLock()
	arbURL := d.arbiterURL
	d.mu.RUnlock()
	if arbURL == "" {
		return map[string]any{}, nil
	}
	var body map[string]any
	if err := d.client.GetJSON(ctx, arbURL+"/rpc/config-objects", &body); err != nil {
		return nil, err
	}
	return body, nil
}

// GetDiscoveryRules fetches compiled discovery rules from Arbiter.
func (d *Daemon) GetDiscoveryRules(ctx context.Context) ([]domain.DiscoveryRule, error) {
	d.mu.RLock()
	arbURL := d.arbiterURL
	d.mu.RUnlock()
	if arbURL == "" {
		return nil, nil
	}
	var body struct {
		Rules []domain.DiscoveryRule `json:"rules"`
	}
	if err := d.client.GetJSON(ctx, arbURL+"/rpc/discovery-rules", &body); err != nil {
		return nil, err
	}
	return body.Rules, nil
}

// TriggerReload instructs the Arbiter to hot-reload configuration.
func (d *Daemon) TriggerReload(ctx context.Context) (rpc.ReloadResponse, error) {
	d.mu.RLock()
	arbURL := d.arbiterURL
	d.mu.RUnlock()
	if arbURL == "" {
		return rpc.ReloadResponse{OK: false, Message: "arbiter URL not configured"}, fmt.Errorf("arbiter URL not configured")
	}
	return d.client.TriggerReload(ctx, arbURL)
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
		d.arbiterURL = req.Peers.ArbiterURL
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
