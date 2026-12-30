// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof" //nolint:gosec // G108: pprof handlers are mounted only on a dedicated, opt-in, loopback-enforced ServeMux (DefaultServeMux is never served)
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/livestatus"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
	"github.com/cepalle/shinken-go/internal/store/postgres"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

// daemonDrainTimeout bounds Phase 2 shutdown waiting on daemon loops.
var daemonDrainTimeout = 10 * time.Second

// --- Hardened HTTP Server & Ordered Graceful Shutdown ---

func newHTTPServer(addr string, handler http.Handler, tlsCfg *tls.Config) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      0, // SSE streams and large RPC responses use per-request deadlines / context timeouts
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

func newPprofServer(addr string) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      0, // CPU profile & trace endpoints stream for caller-selected durations
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

func setupPprofServer(ctx context.Context, cfg *pprofFlags, logger *slog.Logger) (*managedHTTPServer, error) {
	if cfg == nil || strings.TrimSpace(cfg.Addr) == "" {
		return nil, nil
	}
	ln, err := listenTCP(ctx, cfg.Addr)
	if err != nil {
		return nil, fmt.Errorf("listen pprof %s: %w", cfg.Addr, err)
	}
	addr := ln.Addr().String()
	return &managedHTTPServer{
		srv: newPprofServer(cfg.Addr),
		ln:  ln,
		onListen: func() {
			if logger != nil {
				logger.Info("pprof HTTP server listening", "addr", addr)
			}
		},
	}, nil
}

func shutdownServersConcurrently(parentCtx context.Context, timeout time.Duration, srvs ...*http.Server) {
	if timeout <= 0 {
		timeout = defaultShutdownTimeout
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parentCtx), timeout)
	defer cancel()

	var wg sync.WaitGroup
	for _, srv := range srvs {
		if srv == nil {
			continue
		}
		s := srv
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Shutdown(ctx); err != nil {
				_ = s.Close()
			}
		}()
	}
	wg.Wait()
}

func serveHTTPOnListener(srv *http.Server, ln net.Listener) error {
	var err error
	if srv.TLSConfig != nil {
		err = srv.ServeTLS(ln, "", "")
	} else {
		err = srv.Serve(ln)
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type managedHTTPServer struct {
	srv      *http.Server
	ln       net.Listener
	onListen func()
}

type managedAuxListener struct {
	run func(ctx context.Context) error
}

// runOrderedLifecycle coordinates startup and deterministic phased shutdown
// (with caller-deferred DB/resource cleanup running strictly as the final phase):
//
//	Pre-shutdown: Optional preShutdownDrain hook runs BEFORE closing HTTP/RPC
//	              listeners so daemons (e.g. Scheduler/Broker) can stop leasing
//	              new work while draining buffered broks and in-flight results.
//	Phase 1: Stop all public HTTP/RPC listeners concurrently (with Close fallback)
//	         and stop auxiliary TCP listeners (Livestatus, NSCA TLS).
//	Phase 2: Cancel daemonCtx and wait for daemon loops, in-flight drains, and
//	         distributed lease releases to complete cleanly.
func runOrderedLifecycle(
	sigCtx context.Context,
	httpServers []managedHTTPServer,
	auxListeners []managedAuxListener,
	daemonRun func(context.Context) error,
	preShutdownDrain func(context.Context),
	shutdownTimeout time.Duration,
) error {
	runCtx, cancelRun := context.WithCancel(sigCtx)
	defer cancelRun()

	// baseCtx is wired into http.Server.BaseContext and canceled at the start of Phase 1
	// so long-lived SSE handlers exit immediately instead of stalling until shutdownTimeout.
	baseCtx, cancelBase := context.WithCancel(context.WithoutCancel(sigCtx))
	defer cancelBase()

	auxCtx, cancelAux := context.WithCancel(context.WithoutCancel(sigCtx))
	defer cancelAux()

	daemonCtx, cancelDaemon := context.WithCancel(context.WithoutCancel(sigCtx))
	defer cancelDaemon()

	var (
		errMu    sync.Mutex
		firstErr error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
		cancelRun()
	}

	var daemonWG sync.WaitGroup
	stopWatchdog := startSDWatchdog(daemonCtx, slog.Default())
	if err := sdNotifyReady(); err != nil {
		slog.Debug("systemd READY notify failed", "err", err)
	}
	if daemonRun != nil {
		daemonWG.Add(1)
		go func() {
			defer daemonWG.Done()
			defer cancelRun()
			if err := daemonRun(daemonCtx); err != nil {
				recordErr(err)
			}
		}()
	}

	var srvWG sync.WaitGroup
	srvs := make([]*http.Server, 0, len(httpServers))
	for _, item := range httpServers {
		if item.srv == nil || item.ln == nil {
			continue
		}
		if item.srv.BaseContext == nil {
			item.srv.BaseContext = func(net.Listener) context.Context { return baseCtx }
		}
		srvs = append(srvs, item.srv)
		it := item
		srvWG.Add(1)
		go func() {
			defer srvWG.Done()
			if it.onListen != nil {
				it.onListen()
			}
			if err := serveHTTPOnListener(it.srv, it.ln); err != nil {
				recordErr(err)
			}
		}()
	}

	for _, aux := range auxListeners {
		if aux.run == nil {
			continue
		}
		a := aux
		srvWG.Add(1)
		go func() {
			defer srvWG.Done()
			defer cancelRun()
			if err := a.run(auxCtx); err != nil {
				recordErr(err)
			}
		}()
	}

	<-runCtx.Done()
	if err := sdNotifyStopping(); err != nil {
		slog.Debug("systemd STOPPING notify failed", "err", err)
	}
	stopWatchdog()

	// Pre-shutdown drain: give the daemon a bounded window to stop leasing new work
	// and flush buffered broks/results while HTTP/RPC endpoints remain reachable.
	if preShutdownDrain != nil {
		preBudget := shutdownTimeout
		if preBudget <= 0 {
			preBudget = defaultShutdownTimeout
		}
		preCtx, cancelPre := context.WithTimeout(context.WithoutCancel(sigCtx), preBudget)
		preShutdownDrain(preCtx)
		cancelPre()
	}

	// Phase 1: Cancel request base context & auxiliary listeners, then stop HTTP/RPC servers concurrently.
	cancelBase()
	cancelAux()
	shutdownServersConcurrently(sigCtx, shutdownTimeout, srvs...)
	srvWG.Wait()

	// Phase 2: Cancel daemon background loops and wait (bounded) for graceful drain & lease release.
	cancelDaemon()
	daemonDone := make(chan struct{})
	go func() {
		daemonWG.Wait()
		close(daemonDone)
	}()
	drainTimeout := daemonDrainTimeout
	if shutdownTimeout > drainTimeout {
		drainTimeout = shutdownTimeout
	}
	drainTimer := time.NewTimer(drainTimeout)
	defer drainTimer.Stop()
	select {
	case <-daemonDone:
	case <-drainTimer.C:
		slog.Warn("daemon shutdown drain timed out; forcing exit", "timeout", drainTimeout)
		errMu.Lock()
		if firstErr == nil {
			firstErr = fmt.Errorf("daemon shutdown timed out after %s", drainTimeout)
		}
		errMu.Unlock()
	}

	errMu.Lock()
	defer errMu.Unlock()
	return firstErr
}

func setupLivestatusAuxListener(
	ctx context.Context,
	lsCfg *livestatusFlags,
	allowedCIDRs []netip.Prefix,
	lsTLS *tls.Config,
	st livestatus.QueryStore,
	cmdExec livestatus.CommandExecutor,
	logger *slog.Logger,
) (net.Listener, *managedAuxListener, error) {
	if lsCfg == nil || strings.TrimSpace(lsCfg.Addr) == "" {
		return nil, nil, nil
	}
	lsLn, err := listenTCP(ctx, lsCfg.Addr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen livestatus %s: %w", lsCfg.Addr, err)
	}
	lsSrv := livestatus.NewTCPServer(livestatus.TCPServerOptions{
		ListenAddr:      lsCfg.Addr,
		Store:           st,
		CommandExecutor: cmdExec,
		Logger:          logger,
		TLSConfig:       lsTLS,
		AllowedCIDRs:    allowedCIDRs,
	})
	aux := &managedAuxListener{
		run: func(auxCtx context.Context) error {
			return lsSrv.Serve(auxCtx, lsLn)
		},
	}
	return lsLn, aux, nil
}

func setupLivestatusUnixAuxListener(
	lsCfg *livestatusFlags,
	st livestatus.QueryStore,
	cmdExec livestatus.CommandExecutor,
	logger *slog.Logger,
) *managedAuxListener {
	if lsCfg == nil || strings.TrimSpace(lsCfg.SocketPath) == "" {
		return nil
	}
	sockPath := strings.TrimSpace(lsCfg.SocketPath)
	lsSrv := livestatus.NewTCPServer(livestatus.TCPServerOptions{
		Store:           st,
		CommandExecutor: cmdExec,
		Logger:          logger,
		Role:            "admin",
	})
	return &managedAuxListener{
		run: func(auxCtx context.Context) error {
			if logger != nil {
				logger.Info("livestatus Unix socket listening", "socket", sockPath)
			}
			return lsSrv.ListenAndServeUnix(auxCtx, sockPath)
		},
	}
}

func setupQueryHandlerAuxListener(sockPath string, brk *broker.Daemon, logger *slog.Logger) *managedAuxListener {
	sockPath = strings.TrimSpace(sockPath)
	if sockPath == "" || brk == nil {
		return nil
	}
	qh := broker.NewQueryHandler(brk)
	return &managedAuxListener{
		run: func(auxCtx context.Context) error {
			if logger != nil {
				logger.Info("query handler Unix socket listening", "socket", sockPath)
			}
			return qh.ListenAndServeUnix(auxCtx, sockPath)
		},
	}
}

func applyTimezoneOverride(tz string, logger *slog.Logger) error {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return nil
	}
	loc, err := timeperiod.ResolveTimezone(tz)
	if err != nil {
		return fmt.Errorf("invalid --use-timezone %q: %w", tz, err)
	}
	time.Local = loc
	if logger != nil {
		logger.Info("applied timezone override", "use_timezone", loc.String())
	}
	return nil
}

func serveDaemonWithContext(
	ctx context.Context,
	addr string,
	handler http.Handler,
	serverTLS *tls.Config,
	pprofCfg *pprofFlags,
	auxListeners []managedAuxListener,
	runFn func(context.Context) error,
	preShutdownDrain func(context.Context),
	logger *slog.Logger,
	role, name string,
) error {
	ln, err := listenTCP(ctx, addr)
	if err != nil {
		return err
	}
	httpServers := []managedHTTPServer{{
		srv: newHTTPServer(addr, handler, serverTLS),
		ln:  ln,
		onListen: func() {
			logger.Info("daemon listening", "role", role, "name", name, "addr", addr, "tls", serverTLS != nil)
		},
	}}
	if pprofSrv, err := setupPprofServer(ctx, pprofCfg, logger); err != nil {
		_ = ln.Close()
		return err
	} else if pprofSrv != nil {
		httpServers = append(httpServers, *pprofSrv)
	}
	return runOrderedLifecycle(
		ctx,
		httpServers,
		auxListeners,
		runFn,
		preShutdownDrain,
		defaultShutdownTimeout,
	)
}

// --- Store & Outbox Adapter Helpers ---

func openStoreWithCodecOption(ctx context.Context, cfg dbFlags, role dbRoleDefaults, disableOutputCodec bool, logger *slog.Logger) (store.Store, error) {
	pgOpts, err := cfg.openOptions(role, disableOutputCodec)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.DatabaseURL) == "" {
		logger.Warn("SHINKEN_DATABASE_URL is empty; running with ephemeral in-memory store")
		return memory.NewWithOptions(memory.Options{DisableOutputCodec: disableOutputCodec}), nil //nolint:contextcheck // in-memory store lifecycle is bound to Store.Close(), not open ctx
	}
	return openPostgresWithRetryOpts(ctx, cfg.DatabaseURL, pgOpts, logger)
}

func openPostgresWithRetry(ctx context.Context, dbURL string, autoMigrate bool, logger *slog.Logger) (*postgres.Store, error) {
	return openPostgresWithRetryOpts(ctx, dbURL, postgres.OpenOptions{AutoMigrate: autoMigrate}, logger)
}

func openPostgresWithRetryOpts(ctx context.Context, dbURL string, opts postgres.OpenOptions, logger *slog.Logger) (*postgres.Store, error) {
	var lastErr error
	for attempt := range 15 {
		st, err := postgres.OpenWithOptions(ctx, dbURL, opts)
		if err == nil {
			manageParts := opts.ManagePartitions == nil || *opts.ManagePartitions
			logger.Info("connected to PostgreSQL",
				"auto_migrate", opts.AutoMigrate,
				"max_conns", opts.MaxConns,
				"min_conns", opts.MinConns,
				"manage_partitions", manageParts,
				"pgbouncer_tx_pool", opts.PgBouncerTransactionPool,
			)
			return st, nil
		}
		lastErr = err
		logger.Warn("waiting for PostgreSQL", "attempt", attempt+1, "err", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil, lastErr
}

func listenTCP(ctx context.Context, addr string) (net.Listener, error) {
	return (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
}
