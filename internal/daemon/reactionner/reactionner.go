// SPDX-License-Identifier: AGPL-3.0-or-later

package reactionner

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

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
	Workers  int
	Notifier plugins.Notifier
	Clock    clock.Clock
	Logger   *slog.Logger
}

// Daemon implements the Shinken Reactionner role: leases notification actions
// and event handlers concurrently from active Schedulers and dispatches them
// across a bounded worker pool so slow webhooks never block other alerts.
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
	if opts.Workers <= 0 {
		opts.Workers = 16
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

type actionJob struct {
	schedURL string
	act      domain.NotificationRequest
}

type completedAction struct {
	schedURL string
	res      domain.NotificationResult
}

func (d *Daemon) Run(ctx context.Context) error {
	jobs := make(chan actionJob, d.opts.Workers*2)
	resultsCh := make(chan completedAction, d.opts.Workers*4)

	var flusherWG sync.WaitGroup
	flusherWG.Add(1)
	go func() {
		defer flusherWG.Done()
		d.runActionFlusher(ctx, resultsCh)
	}()

	var wg sync.WaitGroup
	for range d.opts.Workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				res := d.notifier.Send(ctx, j.act)
				res.ReactionnerName = d.opts.Name
				if res.Success {
					d.sent.Add(1)
				} else {
					d.errors.Add(1)
				}
				resultsCh <- completedAction{schedURL: j.schedURL, res: res}
			}
		}()
	}

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-ticker.C:
			d.pollOnce(ctx, jobs)
		}
	}
	close(jobs)
	wg.Wait()
	close(resultsCh)
	flusherWG.Wait()
	return nil
}

func (d *Daemon) runActionFlusher(ctx context.Context, resultsCh <-chan completedAction) {
	pending := make(map[string][]domain.NotificationResult)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	flushURL := func(url string, batch []domain.NotificationResult) {
		if len(batch) == 0 {
			return
		}
		submitCtx := ctx
		var cancel context.CancelFunc
		if submitCtx.Err() != nil {
			submitCtx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
		}
		if err := d.client.SubmitActionResults(submitCtx, url, rpc.SubmitActionResultsRequest{
			ReactionnerName: d.opts.Name,
			Results:         batch,
		}); err != nil && ctx.Err() == nil {
			d.errors.Add(1)
			d.logger.Warn("submit action results failed", "scheduler", url, "count", len(batch), "err", err)
		}
	}

	flushAll := func() {
		for url, batch := range pending {
			flushURL(url, batch)
			delete(pending, url)
		}
	}

	for {
		select {
		case item, ok := <-resultsCh:
			if !ok {
				flushAll()
				return
			}
			b := append(pending[item.schedURL], item.res)
			if len(b) >= 32 {
				delete(pending, item.schedURL)
				flushURL(item.schedURL, b)
			} else {
				pending[item.schedURL] = b
			}
		case <-ticker.C:
			flushAll()
		}
	}
}

func (d *Daemon) pollOnce(ctx context.Context, jobs chan actionJob) {
	d.mu.RLock()
	active := d.active
	scheds := append([]rpc.PeerEndpoint(nil), d.schedulers...)
	d.mu.RUnlock()
	if !active || len(scheds) == 0 {
		return
	}

	freeSlots := cap(jobs) - len(jobs)
	if freeSlots <= 0 {
		return
	}

	targets := make([]string, 0, len(scheds))
	for _, s := range scheds {
		if !s.Active {
			continue
		}
		if d.opts.Realm != "All" && s.Realm != "" && s.Realm != "All" && s.Realm != d.opts.Realm {
			continue
		}
		targets = append(targets, s.BaseURL())
	}
	if len(targets) == 0 {
		return
	}

	perSched := (freeSlots + len(targets) - 1) / len(targets)
	if perSched > d.opts.Workers {
		perSched = d.opts.Workers
	}
	if perSched < 1 {
		perSched = 1
	}

	var g errgroup.Group
	g.SetLimit(16)
	for _, u := range targets {
		schedURL := u
		g.Go(func() error {
			leaseCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			resp, err := d.client.LeaseActions(leaseCtx, schedURL, rpc.LeaseActionsRequest{
				ReactionnerName: d.opts.Name,
				Realm:           d.opts.Realm,
				Max:             perSched,
			})
			if err != nil {
				if ctx.Err() == nil {
					d.errors.Add(1)
				}
				return nil
			}
			for _, act := range resp.Actions {
				select {
				case jobs <- actionJob{schedURL: schedURL, act: act}:
				case <-ctx.Done():
					return nil
				}
			}
			return nil
		})
	}
	_ = g.Wait()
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
