// SPDX-License-Identifier: AGPL-3.0-or-later

package poller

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

// Options configures a Poller daemon.
type Options struct {
	Name    string
	Realm   string
	Address string
	Port    int
	Token   string
	TLS     rpc.TLSConfig
	Version string
	Workers int
	Runner  plugins.Runner
	Clock   clock.Clock
	Logger  *slog.Logger
}

// Daemon implements the Shinken Poller role: leases due checks from active
// Schedulers, executes them concurrently, and returns results.
type Daemon struct {
	opts      Options
	clk       clock.Clock
	logger    *slog.Logger
	runner    plugins.Runner
	client    *rpc.Client
	startedAt time.Time

	mu         sync.RWMutex
	active     bool
	configHash string
	schedulers []rpc.PeerEndpoint

	executed atomic.Int64
	inFlight atomic.Int64
	errors   atomic.Int64
	totalNs  atomic.Int64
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
	if opts.Runner == nil {
		opts.Runner = plugins.NewHybridRunner()
	}
	logger := opts.Logger.With("daemon", opts.Name, "role", "poller")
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
		runner:    opts.Runner,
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
	jobs := make(chan job, d.opts.Workers*2)
	var wg sync.WaitGroup
	for range d.opts.Workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				d.inFlight.Add(1)
				start := time.Now()
				res := d.runner.Execute(ctx, j.req)
				res.PollerName = d.opts.Name
				d.totalNs.Add(time.Since(start).Nanoseconds())
				d.executed.Add(1)
				d.inFlight.Add(-1)
				if err := d.client.SubmitResults(ctx, j.schedURL, rpc.SubmitResultsRequest{
					PollerName: d.opts.Name,
					Results:    []domain.CheckResult{res},
				}); err != nil && ctx.Err() == nil {
					d.errors.Add(1)
					d.logger.Warn("submit check result failed", "scheduler", j.schedURL, "err", err)
				}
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
	return nil
}

type job struct {
	schedURL string
	req      domain.CheckRequest
}

func (d *Daemon) pollOnce(ctx context.Context, jobs chan<- job) {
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
		resp, err := d.client.LeaseChecks(ctx, url, rpc.LeaseChecksRequest{
			PollerName: d.opts.Name,
			Realm:      d.opts.Realm,
			Max:        d.opts.Workers,
		})
		if err != nil {
			if ctx.Err() == nil {
				d.errors.Add(1)
				d.logger.Debug("lease checks failed", "scheduler", url, "err", err)
			}
			continue
		}
		for _, chk := range resp.Checks {
			select {
			case jobs <- job{schedURL: url, req: chk}:
			case <-ctx.Done():
				return
			}
		}
	}
}

func (d *Daemon) Info() domain.DaemonInfo {
	d.mu.RLock()
	defer d.mu.RUnlock()
	execCount := d.executed.Load()
	var avgMs float64
	if execCount > 0 {
		avgMs = float64(d.totalNs.Load()) / float64(execCount) / 1e6
	}
	return domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RolePoller,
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
			ChecksExecuted: execCount,
			ChecksInFlight: d.inFlight.Load(),
			AvgExecMs:      avgMs,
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
	d.mu.Unlock()
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
