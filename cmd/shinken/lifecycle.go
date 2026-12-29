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
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/daemon/scheduler"
	"github.com/cepalle/shinken-go/internal/livestatus"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
	"github.com/cepalle/shinken-go/internal/store/postgres"
)

// daemonDrainTimeout bounds Phase 2 shutdown waiting on daemon loops.
var daemonDrainTimeout = 10 * time.Second

// --- Hardened HTTP Server & Ordered Graceful Shutdown ---

func newHTTPServer(addr string, handler http.Handler, tlsCfg *tls.Config, _ bool) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

func shutdownServersConcurrently(timeout time.Duration, srvs ...*http.Server) {
	if timeout <= 0 {
		timeout = defaultShutdownTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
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

// runOrderedLifecycle coordinates startup and deterministic 2-phase shutdown
// (with caller-deferred DB/resource cleanup running strictly as Phase 3):
//
//	Phase 1: Stop all public HTTP/RPC listeners concurrently (with Close fallback)
//	         and stop auxiliary TCP listeners (Livestatus, NSCA TLS).
//	Phase 2: Cancel daemonCtx and wait for daemon loops, in-flight drains, and
//	         distributed lease releases to complete cleanly.
func runOrderedLifecycle(
	sigCtx context.Context,
	httpServers []managedHTTPServer,
	auxListeners []managedAuxListener,
	daemonRun func(context.Context) error,
	shutdownTimeout time.Duration,
) error {
	runCtx, cancelRun := context.WithCancel(sigCtx)
	defer cancelRun()

	// baseCtx is wired into http.Server.BaseContext and canceled at the start of Phase 1
	// so long-lived SSE handlers exit immediately instead of stalling until shutdownTimeout.
	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()

	auxCtx, cancelAux := context.WithCancel(context.Background())
	defer cancelAux()

	daemonCtx, cancelDaemon := context.WithCancel(context.Background())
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

	// Phase 1: Cancel request base context & auxiliary listeners, then stop HTTP/RPC servers concurrently.
	cancelBase()
	cancelAux()
	shutdownServersConcurrently(shutdownTimeout, srvs...)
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
		ListenAddr:   lsCfg.Addr,
		Store:        st,
		Logger:       logger,
		TLSConfig:    lsTLS,
		AllowedCIDRs: allowedCIDRs,
	})
	aux := &managedAuxListener{
		run: func(auxCtx context.Context) error {
			return lsSrv.Serve(auxCtx, lsLn)
		},
	}
	return lsLn, aux, nil
}

func serveDaemonWithContext(
	ctx context.Context,
	addr string,
	handler http.Handler,
	serverTLS *tls.Config,
	auxListeners []managedAuxListener,
	runFn func(context.Context) error,
	logger *slog.Logger,
	role, name string,
) error {
	ln, err := listenTCP(ctx, addr)
	if err != nil {
		return err
	}
	srv := newHTTPServer(addr, handler, serverTLS, false)
	return runOrderedLifecycle(
		ctx,
		[]managedHTTPServer{{
			srv: srv,
			ln:  ln,
			onListen: func() {
				logger.Info("daemon listening", "role", role, "name", name, "addr", addr, "tls", serverTLS != nil)
			},
		}},
		auxListeners,
		runFn,
		defaultShutdownTimeout,
	)
}

// --- Store & Outbox Adapter Helpers ---

func openStoreWithOptions(ctx context.Context, cfg dbFlags, logger *slog.Logger) (store.Store, error) {
	if strings.TrimSpace(cfg.DatabaseURL) == "" {
		logger.Warn("SHINKEN_DATABASE_URL is empty; running with ephemeral in-memory store")
		return memory.New(), nil
	}
	return openPostgresWithRetry(ctx, cfg.DatabaseURL, cfg.AutoMigrate, logger)
}

func openPostgresWithRetry(ctx context.Context, dbURL string, autoMigrate bool, logger *slog.Logger) (*postgres.Store, error) {
	var lastErr error
	for attempt := range 15 {
		st, err := postgres.OpenWithOptions(ctx, dbURL, postgres.OpenOptions{AutoMigrate: autoMigrate})
		if err == nil {
			logger.Info("connected to PostgreSQL", "auto_migrate", autoMigrate)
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

// outboxAdapter adapts store.NotificationOutboxStore to scheduler.NotificationOutbox.
type outboxAdapter struct {
	store store.NotificationOutboxStore
}

func wrapOutbox(st any) scheduler.NotificationOutbox {
	if st == nil {
		return nil
	}
	ob, ok := st.(store.NotificationOutboxStore)
	if !ok {
		return nil
	}
	return &outboxAdapter{store: ob}
}

func toStoreOutboxEntry(e scheduler.OutboxEntry) store.OutboxEntry {
	return store.OutboxEntry{
		ID:             e.ID,
		IdempotencyKey: e.IdempotencyKey,
		SchedulerName:  e.SchedulerName,
		Request:        e.Request,
		Attempts:       e.Attempts,
		MaxAttempts:    e.MaxAttempts,
		NextAttemptAt:  e.NextAttemptAt,
		Status:         e.Status,
		LastError:      e.LastError,
		CreatedAt:      e.CreatedAt,
		UpdatedAt:      e.UpdatedAt,
	}
}

func toSchedulerOutboxEntry(e store.OutboxEntry) scheduler.OutboxEntry {
	return scheduler.OutboxEntry{
		ID:             e.ID,
		IdempotencyKey: e.IdempotencyKey,
		SchedulerName:  e.SchedulerName,
		Request:        e.Request,
		Attempts:       e.Attempts,
		MaxAttempts:    e.MaxAttempts,
		NextAttemptAt:  e.NextAttemptAt,
		Status:         e.Status,
		LastError:      e.LastError,
		CreatedAt:      e.CreatedAt,
		UpdatedAt:      e.UpdatedAt,
	}
}

func toSchedulerOutboxEntries(entries []store.OutboxEntry) []scheduler.OutboxEntry {
	if len(entries) == 0 {
		return nil
	}
	out := make([]scheduler.OutboxEntry, len(entries))
	for i, e := range entries {
		out[i] = toSchedulerOutboxEntry(e)
	}
	return out
}

func (a *outboxAdapter) EnqueueOutbox(ctx context.Context, entry scheduler.OutboxEntry) error {
	return a.store.EnqueueOutbox(ctx, toStoreOutboxEntry(entry))
}

func (a *outboxAdapter) MarkOutboxDelivered(ctx context.Context, id string) error {
	return a.store.MarkOutboxDelivered(ctx, id)
}

func (a *outboxAdapter) MarkOutboxRetry(ctx context.Context, id, lastErr string, nextAttempt time.Time, deadLetter bool) error {
	return a.store.MarkOutboxRetry(ctx, id, lastErr, nextAttempt, deadLetter)
}

func (a *outboxAdapter) LoadPendingOutbox(ctx context.Context, schedulerName string, limit int) ([]scheduler.OutboxEntry, error) {
	entries, err := a.store.LoadPendingOutbox(ctx, schedulerName, limit)
	if err != nil {
		return nil, err
	}
	return toSchedulerOutboxEntries(entries), nil
}

func (a *outboxAdapter) LoadPendingOutboxForHosts(ctx context.Context, hostNames []string, limit int) ([]scheduler.OutboxEntry, error) {
	entries, err := a.store.LoadPendingOutboxForHosts(ctx, hostNames, limit)
	if err != nil {
		return nil, err
	}
	return toSchedulerOutboxEntries(entries), nil
}
