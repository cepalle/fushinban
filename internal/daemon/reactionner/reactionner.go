// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/plugins"
	"github.com/cepalle/shinken-go/internal/rpc"
)

// Options configures a Reactionner daemon.
type Options struct {
	Name     string
	Realm    string
	Address  string
	Port     int
	Token    string
	TLS      rpc.TLSConfig
	Version  string
	Notifier plugins.Notifier
	Clock    clock.Clock
	Logger   *slog.Logger
}

// Daemon implements the Shinken Reactionner role: leases notification actions
// from active Schedulers and dispatches alerts.
type Daemon struct {
	opts      Options
	clk       clock.Clock
	logger    *slog.Logger
	notifier  plugins.Notifier
	client    *rpc.Client
	startedAt time.Time

	mu         sync.RWMutex
	active     bool
	configHash string
	schedulers []rpc.PeerEndpoint

	sent   atomic.Int64
	errors atomic.Int64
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
	if opts.Notifier == nil {
		opts.Notifier = plugins.NewMultiNotifier(opts.Logger)
	}
	logger := opts.Logger.With("daemon", opts.Name, "role", "reactionner")
	client := rpc.NewClient(opts.Token, 10*time.Second)
	if opts.TLS.Enabled() {
		if c, err := rpc.NewClientWithTLS(opts.Token, 10*time.Second, opts.TLS); err != nil {
			logger.Error("failed to initialize RPC TLS client, falling back to plain client", "err", err)
		} else {
			client = c
		}
	}
	return &Daemon{
		opts:      opts,
		clk:       opts.Clock,
		logger:    logger,
		notifier:  opts.Notifier,
		client:    client,
		startedAt: opts.Clock.Now(),
	}
}

func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rpc/ping", d.handlePing)
	mux.HandleFunc("POST /rpc/config", d.handlePushConfig)
	return rpc.AuthMiddleware(d.opts.Token, mux)
}

func (d *Daemon) Run(ctx context.Context) error {
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			d.pollOnce(ctx)
		}
	}
}

func (d *Daemon) pollOnce(ctx context.Context) {
	d.mu.RLock()
	active := d.active
	scheds := append([]rpc.PeerEndpoint(nil), d.schedulers...)
	d.mu.RUnlock()
	if !active || len(scheds) == 0 {
		return
	}
	for _, s := range scheds {
		if !s.Active {
			continue
		}
		if d.opts.Realm != "All" && s.Realm != "" && s.Realm != "All" && s.Realm != d.opts.Realm {
			continue
		}
		url := s.BaseURL()
		resp, err := d.client.LeaseActions(ctx, url, rpc.LeaseActionsRequest{
			ReactionnerName: d.opts.Name,
			Realm:           d.opts.Realm,
			Max:             16,
		})
		if err != nil {
			if ctx.Err() == nil {
				d.errors.Add(1)
			}
			continue
		}
		if len(resp.Actions) == 0 {
			continue
		}
		results := make([]domain.NotificationResult, 0, len(resp.Actions))
		for _, act := range resp.Actions {
			res := d.notifier.Send(ctx, act)
			res.ReactionnerName = d.opts.Name
			if res.Success {
				d.sent.Add(1)
			} else {
				d.errors.Add(1)
			}
			results = append(results, res)
		}
		if err := d.client.SubmitActionResults(ctx, url, rpc.SubmitActionResultsRequest{
			ReactionnerName: d.opts.Name,
			Results:         results,
		}); err != nil && ctx.Err() == nil {
			d.errors.Add(1)
			d.logger.Warn("submit action results failed", "scheduler", url, "err", err)
		}
	}
}

func (d *Daemon) Info() domain.DaemonInfo {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RoleReactionner,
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
			ActionsSent: d.sent.Load(),
			Errors:      d.errors.Load(),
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
	d.mu.Unlock()
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
