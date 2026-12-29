// SPDX-License-Identifier: AGPL-3.0-or-later

package cluster

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/daemon/arbiter"
	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/daemon/poller"
	"github.com/cepalle/shinken-go/internal/daemon/reactionner"
	"github.com/cepalle/shinken-go/internal/daemon/receiver"
	"github.com/cepalle/shinken-go/internal/daemon/scheduler"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/livestatus"
	"github.com/cepalle/shinken-go/internal/netguard"
	"github.com/cepalle/shinken-go/internal/plugins"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

// AllInOneOptions configures a local 6-daemon Shinken cluster running over real loopback RPC.
type AllInOneOptions struct {
	ConfigDir            string
	Token                string
	TLS                  rpc.TLSConfig
	AuthOptions          rpc.AuthOptions
	LivestatusAddr       string
	NSCAAddr             string
	NSCAPassword         string
	NSCAEncryption       int
	NSCATLSConfig        *tls.Config
	CommandFile          string
	ArbiterURLs          []string
	RetentionPolicy      store.RetentionPolicy
	RetentionInterval    time.Duration
	EnabledModules       []string
	ModuleConfigs        map[string]map[string]any
	Outbox               scheduler.NotificationOutbox
	Version              string
	RPCBasePort          int // 0 selects ephemeral free ports automatically
	Workers              int
	AllowExternalPlugins bool
	AllowedPluginDir     string
	AllowLoopbackProbes  bool
	SuppressImpactAlerts bool
	Store                store.Store
	Logger               *slog.Logger
}

// AllInOne composes all six real Shinken daemons communicating via HTTP/HTTPS RPC.
type AllInOne struct {
	Arbiter     *arbiter.Daemon
	Scheduler   *scheduler.Daemon
	Poller      *poller.Daemon
	Reactionner *reactionner.Daemon
	Receiver    *receiver.Daemon
	Broker      *broker.Daemon

	runner        *plugins.HybridRunner
	notifier      *plugins.MultiNotifier
	servers       []*http.Server
	addrs         []net.Listener
	livestatusSrv *livestatus.TCPServer
	livestatusLn  net.Listener
	logger        *slog.Logger
}

// LivestatusAddr returns the bound TCP address of the Livestatus server, or empty if disabled.
func (a *AllInOne) LivestatusAddr() string {
	if a.livestatusLn == nil {
		return ""
	}
	return a.livestatusLn.Addr().String()
}

// NSCAAddr returns the bound TCP address of the Receiver NSCA server, or empty if disabled.
func (a *AllInOne) NSCAAddr() string {
	if a.Receiver == nil {
		return ""
	}
	return a.Receiver.NSCAAddr()
}

// NewAllInOne allocates listeners and wires all six daemons together, failing closed on any
// TLS or daemon initialization error.
func NewAllInOne(opts AllInOneOptions) (*AllInOne, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Workers <= 0 {
		opts.Workers = 16
	}
	if opts.Version == "" {
		opts.Version = "1.0.0"
	}

	var serverTLS *tls.Config
	scheme := "http"
	if opts.TLS.Enabled() {
		var err error
		serverTLS, err = opts.TLS.ServerTLSConfig()
		if err != nil {
			return nil, fmt.Errorf("init cluster rpc tls: %w", err)
		}
		scheme = "https"
	}

	listeners := make([]net.Listener, 6)
	ports := make([]int, 6)
	var lsLn net.Listener
	var runner *plugins.HybridRunner
	var notifier *plugins.MultiNotifier

	cleanup := func() {
		for _, ln := range listeners {
			if ln != nil {
				_ = ln.Close()
			}
		}
		if lsLn != nil {
			_ = lsLn.Close()
		}
		if runner != nil {
			runner.Close()
		}
		if notifier != nil {
			notifier.Close()
		}
	}

	lc := &net.ListenConfig{}
	for i := range 6 {
		addr := "127.0.0.1:0"
		if opts.RPCBasePort > 0 {
			addr = fmt.Sprintf("127.0.0.1:%d", opts.RPCBasePort+i)
		}
		ln, err := lc.Listen(context.Background(), "tcp", addr)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("listen %s: %w", addr, err)
		}
		listeners[i] = ln
		ports[i] = ln.Addr().(*net.TCPAddr).Port
	}

	var lsSrv *livestatus.TCPServer
	if opts.LivestatusAddr != "" {
		ln, err := lc.Listen(context.Background(), "tcp", opts.LivestatusAddr)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("listen livestatus %s: %w", opts.LivestatusAddr, err)
		}
		lsLn = ln
		lsSrv = &livestatus.TCPServer{
			ListenAddr: opts.LivestatusAddr,
			Store:      opts.Store,
			Logger:     opts.Logger,
		}
	}

	sats := []domain.SatelliteConfig{
		{Name: "scheduler-1", Role: domain.RoleScheduler, Realm: "All", Address: "127.0.0.1", Port: ports[1]},
		{Name: "poller-1", Role: domain.RolePoller, Realm: "All", Address: "127.0.0.1", Port: ports[2]},
		{Name: "reactionner-1", Role: domain.RoleReactionner, Realm: "All", Address: "127.0.0.1", Port: ports[3]},
		{Name: "broker-1", Role: domain.RoleBroker, Realm: "All", Address: "127.0.0.1", Port: ports[4]},
		{Name: "receiver-1", Role: domain.RoleReceiver, Realm: "All", Address: "127.0.0.1", Port: ports[5]},
	}

	tokenForRole := func(role domain.DaemonRole) string {
		want := strings.ToLower(string(role))
		for k, tok := range opts.AuthOptions.RoleTokens {
			if strings.ToLower(strings.TrimSpace(k)) == want && tok != "" {
				return tok
			}
		}
		return opts.Token
	}

	arb, err := arbiter.New(arbiter.Options{
		Name:              "arbiter-1",
		ConfigDir:         opts.ConfigDir,
		Address:           "127.0.0.1",
		Port:              ports[0],
		Token:             tokenForRole(domain.RoleArbiter),
		TLS:               opts.TLS,
		AuthOptions:       opts.AuthOptions,
		Version:           opts.Version,
		HeartbeatInterval: 2 * time.Second,
		MaxMissed:         3,
		Satellites:        sats,
		Store:             opts.Store,
		Logger:            opts.Logger,
	})
	if err != nil {
		cleanup()
		return nil, err
	}

	runnerOpts := []plugins.Option{plugins.WithAllowExternal(opts.AllowExternalPlugins)}
	if opts.AllowedPluginDir != "" {
		runnerOpts = append(runnerOpts, plugins.WithAllowedPluginDir(opts.AllowedPluginDir))
	}
	if opts.AllowLoopbackProbes {
		p := netguard.MonitoringPolicy()
		p.AllowLoopback = true
		runnerOpts = append(runnerOpts, plugins.WithNetPolicy(p))
	}
	notifierOpts := []plugins.NotifierOption{plugins.WithNotifierAllowExternal(opts.AllowExternalPlugins)}
	if opts.AllowedPluginDir != "" {
		notifierOpts = append(notifierOpts, plugins.WithNotifierAllowedPluginDir(opts.AllowedPluginDir))
	}
	runner = plugins.NewHybridRunner(runnerOpts...)
	notifier = plugins.NewMultiNotifier(opts.Logger, notifierOpts...)

	outbox := opts.Outbox
	if outbox == nil && opts.Store != nil {
		if obStore, ok := opts.Store.(store.NotificationOutboxStore); ok {
			outbox = storeOutboxAdapter{store: obStore}
		}
	}

	sched, err := scheduler.New(scheduler.Options{
		Name:                 "scheduler-1",
		Realm:                "All",
		Address:              "127.0.0.1",
		Port:                 ports[1],
		Token:                tokenForRole(domain.RoleScheduler),
		TLS:                  opts.TLS,
		AuthOptions:          opts.AuthOptions,
		Version:              opts.Version,
		SuppressImpactAlerts: opts.SuppressImpactAlerts,
		Outbox:               outbox,
		Logger:               opts.Logger,
	})
	if err != nil {
		cleanup()
		return nil, err
	}

	poll, err := poller.New(poller.Options{
		Name:        "poller-1",
		Realm:       "All",
		Address:     "127.0.0.1",
		Port:        ports[2],
		Token:       tokenForRole(domain.RolePoller),
		TLS:         opts.TLS,
		AuthOptions: opts.AuthOptions,
		Version:     opts.Version,
		Workers:     opts.Workers,
		Runner:      runner,
		Logger:      opts.Logger,
	})
	if err != nil {
		cleanup()
		return nil, err
	}

	react, err := reactionner.New(reactionner.Options{
		Name:        "reactionner-1",
		Realm:       "All",
		Address:     "127.0.0.1",
		Port:        ports[3],
		Token:       tokenForRole(domain.RoleReactionner),
		TLS:         opts.TLS,
		AuthOptions: opts.AuthOptions,
		Version:     opts.Version,
		Notifier:    notifier,
		Logger:      opts.Logger,
	})
	if err != nil {
		cleanup()
		return nil, err
	}

	brk, err := broker.New(broker.Options{
		Name:              "broker-1",
		Realm:             "All",
		Address:           "127.0.0.1",
		Port:              ports[4],
		Token:             tokenForRole(domain.RoleBroker),
		TLS:               opts.TLS,
		AuthOptions:       opts.AuthOptions,
		Version:           opts.Version,
		ArbiterURL:        rpc.FormatBaseURLWithScheme(scheme, "127.0.0.1", ports[0]),
		ArbiterURLs:       opts.ArbiterURLs,
		RetentionPolicy:   opts.RetentionPolicy,
		RetentionInterval: opts.RetentionInterval,
		EnabledModules:    opts.EnabledModules,
		ModuleConfigs:     opts.ModuleConfigs,
		Store:             opts.Store,
		Logger:            opts.Logger,
	})
	if err != nil {
		cleanup()
		return nil, err
	}

	recv, err := receiver.New(receiver.Options{
		Name:           "receiver-1",
		Realm:          "All",
		Address:        "127.0.0.1",
		Port:           ports[5],
		Token:          tokenForRole(domain.RoleReceiver),
		TLS:            opts.TLS,
		AuthOptions:    opts.AuthOptions,
		Version:        opts.Version,
		NSCAAddr:       opts.NSCAAddr,
		NSCAPassword:   opts.NSCAPassword,
		NSCAEncryption: opts.NSCAEncryption,
		NSCATLSConfig:  opts.NSCATLSConfig,
		CommandFile:    opts.CommandFile,
		Logger:         opts.Logger,
	})
	if err != nil {
		cleanup()
		return nil, err
	}

	handlers := []http.Handler{
		arb.Handler(),
		sched.Handler(),
		poll.Handler(),
		react.Handler(),
		brk.Handler(),
		recv.Handler(),
	}
	servers := make([]*http.Server, 6)
	for i, h := range handlers {
		var tlsCopy *tls.Config
		if serverTLS != nil {
			tlsCopy = serverTLS.Clone()
		}
		servers[i] = &http.Server{
			Handler:           h,
			TLSConfig:         tlsCopy,
			ReadHeaderTimeout: 5 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    1 << 20,
		}
	}

	return &AllInOne{
		Arbiter:       arb,
		Scheduler:     sched,
		Poller:        poll,
		Reactionner:   react,
		Receiver:      recv,
		Broker:        brk,
		runner:        runner,
		notifier:      notifier,
		servers:       servers,
		addrs:         listeners,
		livestatusSrv: lsSrv,
		livestatusLn:  lsLn,
		logger:        opts.Logger,
	}, nil
}

// Run starts all six daemon HTTP servers, optional TCP Livestatus, and background loops.
// On ctx cancellation (or fatal daemon error), it executes a phased ordered shutdown:
//  1. Stop Receiver, Poller, and Reactionner (stop leasing/ingesting new work)
//  2. Drain in-flight check/action flushes while Scheduler & Broker remain live
//  3. Drain final Broker broks and close all SSE subscriber streams
//  4. Stop Scheduler, Arbiter, and TCP Livestatus
//  5. Shut down all 6 HTTP servers concurrently with srv.Close() fallback
func (a *AllInOne) Run(ctx context.Context) error {
	defer func() {
		if a.runner != nil {
			a.runner.Close()
		}
		if a.notifier != nil {
			a.notifier.Close()
		}
	}()

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	edgeCtx, cancelEdge := context.WithCancel(context.Background())
	brokerCtx, cancelBroker := context.WithCancel(context.Background())
	coreCtx, cancelCore := context.WithCancel(context.Background())
	defer func() {
		cancelEdge()
		cancelBroker()
		cancelCore()
	}()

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

	var srvWG sync.WaitGroup
	for i := range len(a.servers) {
		srv, ln := a.servers[i], a.addrs[i]
		srvWG.Add(1)
		go func() {
			defer srvWG.Done()
			var err error
			if srv.TLSConfig != nil {
				err = srv.ServeTLS(ln, "", "")
			} else {
				err = srv.Serve(ln)
			}
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				recordErr(err)
			}
		}()
	}

	var lsWG sync.WaitGroup
	if a.livestatusSrv != nil && a.livestatusLn != nil {
		lsWG.Add(1)
		go func() {
			defer lsWG.Done()
			if err := a.livestatusSrv.Serve(coreCtx, a.livestatusLn); err != nil {
				recordErr(err)
			}
		}()
	}

	var coreWG sync.WaitGroup
	coreWG.Add(2)
	go func() {
		defer coreWG.Done()
		if err := a.Scheduler.Run(coreCtx); err != nil {
			recordErr(err)
		}
	}()
	go func() {
		defer coreWG.Done()
		// Context-aware yield ensures satellite listeners accept immediately without blocking cancellation.
		select {
		case <-coreCtx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
		if err := a.Arbiter.Run(coreCtx); err != nil {
			recordErr(err)
		}
	}()

	var brokerWG sync.WaitGroup
	brokerWG.Add(1)
	go func() {
		defer brokerWG.Done()
		if err := a.Broker.Run(brokerCtx); err != nil {
			recordErr(err)
		}
	}()

	var edgeWG sync.WaitGroup
	edgeWG.Add(3)
	go func() {
		defer edgeWG.Done()
		if err := a.Poller.Run(edgeCtx); err != nil {
			recordErr(err)
		}
	}()
	go func() {
		defer edgeWG.Done()
		if err := a.Reactionner.Run(edgeCtx); err != nil {
			recordErr(err)
		}
	}()
	go func() {
		defer edgeWG.Done()
		if err := a.Receiver.Run(edgeCtx); err != nil {
			recordErr(err)
		}
	}()

	<-runCtx.Done()

	// Phase 1 & 2: Stop Receiver, Poller, Reactionner and wait for in-flight check/action flushes.
	cancelEdge()
	edgeWG.Wait()

	// Phase 3: Explicitly wait for Broker to drain buffered Scheduler broks (bounded),
	// then stop Broker & close SSE streams.
	a.waitForBrokerDrain(2 * time.Second)
	cancelBroker()
	brokerWG.Wait()

	// Phase 4: Stop Scheduler, Arbiter, and TCP Livestatus.
	cancelCore()
	coreWG.Wait()
	lsWG.Wait()

	// Phase 5: Shut down all 6 HTTP servers concurrently with srv.Close() fallback.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	var stopSrvWG sync.WaitGroup
	for _, srv := range a.servers {
		s := srv
		stopSrvWG.Add(1)
		go func() {
			defer stopSrvWG.Done()
			if err := s.Shutdown(shutdownCtx); err != nil {
				_ = s.Close()
			}
		}()
	}
	stopSrvWG.Wait()
	srvWG.Wait()

	errMu.Lock()
	defer errMu.Unlock()
	return firstErr
}

func (a *AllInOne) waitForBrokerDrain(timeout time.Duration) {
	if a.Broker == nil || a.Scheduler == nil {
		return
	}
	if !a.Broker.Info().Active {
		return
	}
	targetSeq := a.Scheduler.FetchBroks(0, 1).LastSeq
	if targetSeq == 0 {
		return
	}

	deadline := time.Now().Add(timeout)
	cursorStore, hasCursorStore := a.Broker.Store().(store.BrokCursorStore)
	var lastProcessed int64 = -1
	stableTicks := 0

	for time.Now().Before(deadline) {
		if hasCursorStore {
			drainCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			cur, err := cursorStore.GetBrokCursor(drainCtx, "scheduler-1")
			cancel()
			if err == nil && cur != nil && uint64(cur.LastSeq) >= targetSeq {
				return
			}
		} else {
			curProcessed := a.Broker.Info().Stats.BroksProcessed
			if curProcessed == lastProcessed && curProcessed > 0 {
				stableTicks++
				if stableTicks >= 2 {
					return
				}
			} else {
				lastProcessed = curProcessed
				stableTicks = 0
			}
		}
		timer := time.NewTimer(25 * time.Millisecond)
		<-timer.C
		timer.Stop()
	}
}

type storeOutboxAdapter struct {
	store store.NotificationOutboxStore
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

func (a storeOutboxAdapter) EnqueueOutbox(ctx context.Context, e scheduler.OutboxEntry) error {
	return a.store.EnqueueOutbox(ctx, toStoreOutboxEntry(e))
}

func (a storeOutboxAdapter) MarkOutboxDelivered(ctx context.Context, id string) error {
	return a.store.MarkOutboxDelivered(ctx, id)
}

func (a storeOutboxAdapter) MarkOutboxRetry(ctx context.Context, id, lastErr string, nextAttempt time.Time, deadLetter bool) error {
	return a.store.MarkOutboxRetry(ctx, id, lastErr, nextAttempt, deadLetter)
}

func (a storeOutboxAdapter) LoadPendingOutbox(ctx context.Context, schedulerName string, limit int) ([]scheduler.OutboxEntry, error) {
	items, err := a.store.LoadPendingOutbox(ctx, schedulerName, limit)
	if err != nil {
		return nil, err
	}
	return convertOutboxEntries(items), nil
}

func (a storeOutboxAdapter) LoadPendingOutboxForHosts(ctx context.Context, hostNames []string, limit int) ([]scheduler.OutboxEntry, error) {
	items, err := a.store.LoadPendingOutboxForHosts(ctx, hostNames, limit)
	if err != nil {
		return nil, err
	}
	return convertOutboxEntries(items), nil
}

func convertOutboxEntries(items []store.OutboxEntry) []scheduler.OutboxEntry {
	if len(items) == 0 {
		return nil
	}
	out := make([]scheduler.OutboxEntry, len(items))
	for i, e := range items {
		out[i] = toSchedulerOutboxEntry(e)
	}
	return out
}
