// SPDX-License-Identifier: AGPL-3.0-or-later

package poller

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

const (
	resultBatchMaxSize   = 64
	resultBatchFlushTime = 35 * time.Millisecond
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
// Schedulers concurrently with strict capacity accounting, executes them across
// a bounded goroutine pool, and returns results in micro-batched RPCs.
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
		opts.Workers = 32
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

type job struct {
	schedURL string
	req      domain.CheckRequest
}

type completedResult struct {
	schedURL string
	res      domain.CheckResult
}

func (d *Daemon) Run(ctx context.Context) error {
	jobs := make(chan job, d.opts.Workers*2)
	resultsCh := make(chan completedResult, d.opts.Workers*4)

	// Dedicated micro-batching flusher reduces SubmitResults RPCs by up to 64x
	// and keeps worker goroutines completely non-blocking on Scheduler RPC latency.
	var flusherWG sync.WaitGroup
	flusherWG.Add(1)
	go func() {
		defer flusherWG.Done()
		d.runResultFlusher(ctx, resultsCh)
	}()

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
				resultsCh <- completedResult{schedURL: j.schedURL, res: res}
			}
		}()
	}

	ticker := time.NewTicker(200 * time.Millisecond)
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

func (d *Daemon) runResultFlusher(ctx context.Context, resultsCh <-chan completedResult) {
	pending := make(map[string][]domain.CheckResult)
	ticker := time.NewTicker(resultBatchFlushTime)
	defer ticker.Stop()

	flushURL := func(url string, batch []domain.CheckResult) {
		if len(batch) == 0 {
			return
		}
		submitCtx := ctx
		var cancel context.CancelFunc
		if submitCtx.Err() != nil {
			// Best-effort final drain on graceful shutdown.
			submitCtx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
		}
		if err := d.client.SubmitResults(submitCtx, url, rpc.SubmitResultsRequest{
			PollerName: d.opts.Name,
			Results:    batch,
		}); err != nil && ctx.Err() == nil {
			d.errors.Add(1)
			d.logger.Warn("submit check result batch failed", "scheduler", url, "count", len(batch), "err", err)
		}
	}

	flushAll := func() {
		if len(pending) == 0 {
			return
		}
		if len(pending) == 1 {
			for url, batch := range pending {
				flushURL(url, batch)
				delete(pending, url)
			}
			return
		}
		var wg sync.WaitGroup
		for url, batch := range pending {
			u := url
			b := batch
			delete(pending, u)
			wg.Add(1)
			go func() {
				defer wg.Done()
				flushURL(u, b)
			}()
		}
		wg.Wait()
	}

	for {
		select {
		case item, ok := <-resultsCh:
			if !ok {
				flushAll()
				return
			}
			b := append(pending[item.schedURL], item.res)
			if len(b) >= resultBatchMaxSize {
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

func (d *Daemon) pollOnce(ctx context.Context, jobs chan job) {
	d.mu.RLock()
	active := d.active
	scheds := append([]rpc.PeerEndpoint(nil), d.schedulers...)
	d.mu.RUnlock()
	if !active || len(scheds) == 0 {
		return
	}

	// Capacity-aware leasing: never lease more checks than free channel buffer slots,
	// preventing over-leasing and 30s lease expiration duplicate storms.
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

	// Poll all active schedulers concurrently with a bounded 3s lease timeout so one
	// stalled scheduler never head-of-line blocks healthy peers.
	var g errgroup.Group
	g.SetLimit(16)
	for _, u := range targets {
		schedURL := u
		g.Go(func() error {
			leaseCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			resp, err := d.client.LeaseChecks(leaseCtx, schedURL, rpc.LeaseChecksRequest{
				PollerName: d.opts.Name,
				Realm:      d.opts.Realm,
				Max:        perSched,
			})
			if err != nil {
				if ctx.Err() == nil {
					d.errors.Add(1)
					d.logger.Debug("lease checks failed", "scheduler", schedURL, "err", err)
				}
				return nil
			}
			for _, chk := range resp.Checks {
				select {
				case jobs <- job{schedURL: schedURL, req: chk}:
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
