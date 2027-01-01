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
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/cepalle/fushinban/internal/daemon/arbiter"
	"github.com/cepalle/fushinban/internal/daemon/broker"
	"github.com/cepalle/fushinban/internal/daemon/poller"
	"github.com/cepalle/fushinban/internal/daemon/reactionner"
	"github.com/cepalle/fushinban/internal/daemon/receiver"
	"github.com/cepalle/fushinban/internal/daemon/scheduler"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/formername"
	"github.com/cepalle/fushinban/internal/livestatus"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/plugins"
	"github.com/cepalle/fushinban/internal/queryhandler"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

const (
	allInOneSingletonLeaseKey = "allinone:singleton"
	defaultAllInOneLeaseTTL   = 15 * time.Second
)

// ErrSingletonLeaseLost is returned by AllInOne.Run when another instance takes over
// the allinone:singleton lease on a shared database, triggering immediate shutdown
// to prevent split-brain duplicate alerting.
var ErrSingletonLeaseLost = errors.New("all-in-one singleton lease lost")

// AllInOneOptions configures a local 6-daemon Fushinban cluster running over real loopback RPC.
type AllInOneOptions struct {
	ConfigDir                  string
	StateDir                   string // where to record the alerts sent during a database outage, default <ConfigDir>/.fushinban
	Token                      string
	TLS                        rpc.TLSConfig
	AuthOptions                rpc.AuthOptions
	LivestatusAddr             string
	LivestatusRole             string // of TCP clients; viewer when empty
	LivestatusSocket           string
	LivestatusAllowedCIDRs     []netip.Prefix
	LivestatusTLSConfig        *tls.Config
	NSCAAddr                   string
	NSCAPassword               string
	NSCAEncryption             int
	NSCAAllowedCIDRs           []netip.Prefix
	NSCATLSConfig              *tls.Config
	NSCAAllowInsecure          bool
	NSCALegacyStaticXORIV      bool
	SNMPTraps                  receiver.SNMPTrapOptions
	CommandFile                string
	CheckResultPath            string
	NagiosFiles                bool                  // see arbiter.Options
	Stop                       func()                // see arbiter.Options
	QuerySocketServed          bool                  // see broker.Options
	Workers                    *queryhandler.Workers // see poller.Options
	ArbiterURLs                []string
	RetentionPolicy            store.RetentionPolicy
	RetentionInterval          time.Duration
	EnabledModules             []string
	ModuleConfigs              map[string]map[string]any
	Outbox                     store.NotificationOutboxStore
	Version                    string
	RPCBasePort                int // 0 selects ephemeral free ports automatically
	MaxPlugins                 int // see poller.Options
	MaxAlerts                  int // see reactionner.Options
	LateEventsBytes            int64
	PollerTags                 []string
	ReactionnerTags            []string
	AllowExternalPlugins       bool
	DiscoveryPolicy            netguard.Policy // of the scheduled sources, see broker.Options
	AllowedPluginDir           string
	CredentialsDir             string
	AllowLoopbackProbes        bool
	ReadOnlyConfig             bool
	NotifierNetPolicy          *netguard.Policy
	SuppressImpactAlerts       bool
	DisableOutputMutualization bool
	SingletonLeaseTTL          time.Duration
	Store                      store.Store
	Logger                     *slog.Logger
}

// AllInOne composes all six real Fushinban daemons communicating via HTTP/HTTPS RPC.
type AllInOne struct {
	Arbiter     *arbiter.Daemon
	Scheduler   *scheduler.Daemon
	Poller      *poller.Daemon
	Reactionner *reactionner.Daemon
	Receiver    *receiver.Daemon
	Broker      *broker.Daemon

	runner               *plugins.HybridRunner
	notifier             *plugins.MultiNotifier
	servers              []*http.Server
	addrs                []net.Listener
	livestatusSrv        *livestatus.TCPServer
	livestatusUnixSrv    *livestatus.TCPServer
	livestatusSocket     string
	livestatusLn         net.Listener
	singletonLeaseStore  store.LeaseStore
	singletonLeaseHolder string
	singletonLeaseTTL    time.Duration
	leaseReleaseOnce     sync.Once
	logger               *slog.Logger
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

// Close releases all listeners, plugin runners, Scheduler journal handles, and the singleton DB lease.
// Useful when NewAllInOne succeeds and the caller decides not to call Run.
func (a *AllInOne) Close() {
	if a == nil {
		return
	}
	a.ReleaseSingletonLease(context.Background())
	for _, ln := range a.addrs {
		if ln != nil {
			_ = ln.Close()
		}
	}
	if a.livestatusLn != nil {
		_ = a.livestatusLn.Close()
	}
	if a.Scheduler != nil {
		a.Scheduler.Close()
	}
	if a.runner != nil {
		a.runner.Close()
	}
	if a.notifier != nil {
		a.notifier.Close()
	}
}

// ReleaseSingletonLease releases the allinone:singleton DB lease if held.
// Run calls this automatically during graceful shutdown; callers constructing
// NewAllInOne without calling Run may call it explicitly.
func (a *AllInOne) ReleaseSingletonLease(ctx context.Context) {
	if a == nil || a.singletonLeaseStore == nil || a.singletonLeaseHolder == "" {
		return
	}
	a.leaseReleaseOnce.Do(func() {
		if ctx == nil {
			ctx = context.Background()
		}
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := a.singletonLeaseStore.ReleaseLease(rctx, allInOneSingletonLeaseKey, a.singletonLeaseHolder); err != nil {
			if a.logger != nil {
				a.logger.Warn("failed to release all-in-one singleton lease on shutdown", "key", allInOneSingletonLeaseKey, "err", err)
			}
		}
	})
}

func acquireAllInOneSingletonLease(opts AllInOneOptions) (store.LeaseStore, string, time.Duration, error) {
	ttl := opts.SingletonLeaseTTL
	if ttl <= 0 {
		ttl = defaultAllInOneLeaseTTL
	}
	_, isMemory := opts.Store.(*memory.Store)
	if opts.Store == nil || isMemory {
		return nil, "", ttl, nil
	}
	holder := "allinone-" + uuid.New().String()
	leaseCtx, leaseCancel := context.WithTimeout(context.Background(), 5*time.Second)
	lease, acquired, err := opts.Store.AcquireOrRenewLease(leaseCtx, allInOneSingletonLeaseKey, holder, ttl)
	leaseCancel()
	if err != nil {
		return nil, "", ttl, fmt.Errorf("acquire all-in-one singleton lease %q: %w", allInOneSingletonLeaseKey, err)
	}
	if !acquired {
		return nil, "", ttl, fmt.Errorf("another all-in-one instance (%s) already holds singleton lease %q on this database; use distributed cluster mode for multi-replica deployments", lease.Holder, allInOneSingletonLeaseKey)
	}
	return opts.Store, holder, ttl, nil
}

func allocateAllInOneListeners(rpcBasePort int, livestatusAddr string) (listeners []net.Listener, ports []int, lsLn net.Listener, err error) {
	listeners = make([]net.Listener, 6)
	ports = make([]int, 6)
	lc := &net.ListenConfig{}
	for i := range 6 {
		addr := "127.0.0.1:0"
		if rpcBasePort > 0 {
			addr = fmt.Sprintf("127.0.0.1:%d", rpcBasePort+i)
		}
		ln, lErr := lc.Listen(context.Background(), "tcp", addr)
		if lErr != nil {
			for _, open := range listeners {
				if open != nil {
					_ = open.Close()
				}
			}
			return nil, nil, nil, fmt.Errorf("listen %s: %w", addr, lErr)
		}
		listeners[i] = ln
		ports[i] = ln.Addr().(*net.TCPAddr).Port
	}
	if livestatusAddr != "" {
		ln, lErr := lc.Listen(context.Background(), "tcp", livestatusAddr)
		if lErr != nil {
			for _, open := range listeners {
				_ = open.Close()
			}
			return nil, nil, nil, fmt.Errorf("listen livestatus %s: %w", livestatusAddr, lErr)
		}
		lsLn = ln
	}
	return listeners, ports, lsLn, nil
}

func buildAllInOneRunners(opts AllInOneOptions) (*plugins.HybridRunner, *plugins.MultiNotifier) {
	runnerOpts := []plugins.Option{plugins.WithAllowExternal(opts.AllowExternalPlugins)}
	if opts.AllowedPluginDir != "" {
		runnerOpts = append(runnerOpts, plugins.WithAllowedPluginDir(opts.AllowedPluginDir))
	}
	if opts.CredentialsDir != "" {
		runnerOpts = append(runnerOpts, plugins.WithCredentialsDir(opts.CredentialsDir))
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
	if opts.NotifierNetPolicy != nil {
		notifierOpts = append(notifierOpts, plugins.WithNotifierNetPolicy(*opts.NotifierNetPolicy))
	}
	return plugins.NewHybridRunner(runnerOpts...), plugins.NewMultiNotifier(opts.Logger, notifierOpts...)
}

func buildAllInOneHTTPServers(handlers []http.Handler, serverTLS *tls.Config) []*http.Server {
	servers := make([]*http.Server, len(handlers))
	for i, h := range handlers {
		var tlsCopy *tls.Config
		if serverTLS != nil {
			tlsCopy = serverTLS.Clone()
		}
		servers[i] = &http.Server{
			Handler:           h,
			TLSConfig:         tlsCopy,
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       65 * time.Second,
			WriteTimeout:      0,
			IdleTimeout:       90 * time.Second,
			MaxHeaderBytes:    1 << 20,
		}
	}
	return servers
}

func buildAllInOneLivestatus(opts AllInOneOptions, brk *broker.Daemon, lsLn net.Listener) (tcpSrv, unixSrv *livestatus.TCPServer) {
	if lsLn != nil {
		tcpSrv = livestatus.NewTCPServer(livestatus.TCPServerOptions{
			ListenAddr:      opts.LivestatusAddr,
			Role:            opts.LivestatusRole,
			Store:           brk.LivestatusStore(),
			CommandExecutor: brk.LivestatusCommandExecutor(),
			Logger:          opts.Logger,
			AllowedCIDRs:    opts.LivestatusAllowedCIDRs,
			TLSConfig:       opts.LivestatusTLSConfig,
		})
	}
	if strings.TrimSpace(opts.LivestatusSocket) != "" {
		unixSrv = livestatus.NewTCPServer(livestatus.TCPServerOptions{
			Store:           brk.LivestatusStore(),
			CommandExecutor: brk.LivestatusCommandExecutor(),
			Logger:          opts.Logger,
			Role:            "admin",
		})
	}
	return tcpSrv, unixSrv
}

// NewAllInOne allocates listeners and wires all six daemons together, failing closed on any
// TLS, security, singleton-lease, or daemon initialization error.
func NewAllInOne(opts AllInOneOptions) (*AllInOne, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Version == "" {
		opts.Version = "1.0.0"
	}
	if opts.StateDir == "" {
		opts.StateDir = filepath.Join(opts.ConfigDir, formername.StateDir(opts.ConfigDir))
	}

	if strings.TrimSpace(opts.NSCAAddr) != "" && !netguard.IsLoopbackListenAddr(opts.NSCAAddr) && opts.NSCATLSConfig == nil && !opts.NSCAAllowInsecure {
		return nil, fmt.Errorf("refusing to bind NSCA on non-loopback address %q without TLS (set NSCATLSConfig or explicit NSCAAllowInsecure)", opts.NSCAAddr)
	}

	// H5: When running all-in-one against a shared non-memory store (e.g. PostgreSQL),
	// acquire the allinone:singleton DB lease BEFORE granting SingleInstance / SoleScheduler: true
	// so accidental multi-replica deployments (replicas: 2) fail fast instead of sending duplicate alerts.
	singletonLeaseStore, singletonLeaseHolder, singletonLeaseTTL, err := acquireAllInOneSingletonLease(opts)
	if err != nil {
		return nil, err
	}

	var (
		serverTLS *tls.Config
		scheme    = "http"
		listeners []net.Listener
		ports     []int
		lsLn      net.Listener
		runner    *plugins.HybridRunner
		notifier  *plugins.MultiNotifier
		sched     *scheduler.Daemon
	)

	cleanup := func() {
		for _, ln := range listeners {
			if ln != nil {
				_ = ln.Close()
			}
		}
		if lsLn != nil {
			_ = lsLn.Close()
		}
		if sched != nil {
			sched.Close()
		}
		if runner != nil {
			runner.Close()
		}
		if notifier != nil {
			notifier.Close()
		}
		if singletonLeaseStore != nil && singletonLeaseHolder != "" {
			rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
			if relErr := singletonLeaseStore.ReleaseLease(rctx, allInOneSingletonLeaseKey, singletonLeaseHolder); relErr != nil {
				opts.Logger.Warn("failed to release all-in-one singleton lease during cleanup", "err", relErr)
			}
			rcancel()
		}
	}

	if opts.TLS.Enabled() {
		serverTLS, err = opts.TLS.ServerTLSConfig()
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("init cluster rpc tls: %w", err)
		}
		scheme = "https"
	}

	listeners, ports, lsLn, err = allocateAllInOneListeners(opts.RPCBasePort, opts.LivestatusAddr)
	if err != nil {
		cleanup()
		return nil, err
	}

	sats := []domain.SatelliteConfig{
		{Name: "scheduler-1", Role: domain.RoleScheduler, Realm: "All", Address: "127.0.0.1", Port: ports[1]},
		{Name: "poller-1", Role: domain.RolePoller, Realm: "All", Address: "127.0.0.1", Port: ports[2]},
		{Name: "reactionner-1", Role: domain.RoleReactionner, Realm: "All", Address: "127.0.0.1", Port: ports[3]},
		{Name: "broker-1", Role: domain.RoleBroker, Realm: "All", Address: "127.0.0.1", Port: ports[4]},
		{Name: "receiver-1", Role: domain.RoleReceiver, Realm: "All", Address: "127.0.0.1", Port: ports[5]},
	}

	arb, err := arbiter.New(arbiter.Options{
		Name:              "arbiter-1",
		ConfigDir:         opts.ConfigDir,
		Address:           "127.0.0.1",
		Port:              ports[0],
		Token:             rpc.TokenForRole(opts.AuthOptions.RoleTokens, string(domain.RoleArbiter), opts.Token),
		TLS:               opts.TLS,
		AuthOptions:       opts.AuthOptions,
		Version:           opts.Version,
		HeartbeatInterval: 2 * time.Second,
		MaxMissed:         3,
		Satellites:        sats,
		ReadOnlyConfig:    opts.ReadOnlyConfig,
		NagiosFiles:       opts.NagiosFiles,
		Stop:              opts.Stop,
		SingleInstance:    true,
		Store:             opts.Store,
		Logger:            opts.Logger,
	})
	if err != nil {
		cleanup()
		return nil, err
	}

	runner, notifier = buildAllInOneRunners(opts)

	outbox := opts.Outbox
	if outbox == nil && opts.Store != nil {
		outbox = opts.Store
	}
	var sharedCodec *outputcodec.Codec
	if provider, ok := opts.Store.(store.OutputCodecProvider); ok {
		sharedCodec = provider.OutputCodec()
	}

	sched, err = scheduler.New(scheduler.Options{
		Name:                       "scheduler-1",
		Realm:                      "All",
		Address:                    "127.0.0.1",
		Port:                       ports[1],
		Token:                      rpc.TokenForRole(opts.AuthOptions.RoleTokens, string(domain.RoleScheduler), opts.Token),
		TLS:                        opts.TLS,
		AuthOptions:                opts.AuthOptions,
		Version:                    opts.Version,
		SuppressImpactAlerts:       opts.SuppressImpactAlerts,
		Outbox:                     outbox,
		StateDir:                   opts.StateDir,
		MaxBrokBytes:               opts.LateEventsBytes,
		OutputCodec:                sharedCodec,
		DisableOutputMutualization: opts.DisableOutputMutualization,
		Logger:                     opts.Logger,
	})
	if err != nil {
		cleanup()
		return nil, err
	}

	poll, err := poller.New(poller.Options{
		Workers:     opts.Workers,
		Name:        "poller-1",
		Realm:       "All",
		Address:     "127.0.0.1",
		Port:        ports[2],
		Token:       rpc.TokenForRole(opts.AuthOptions.RoleTokens, string(domain.RolePoller), opts.Token),
		TLS:         opts.TLS,
		AuthOptions: opts.AuthOptions,
		Version:     opts.Version,
		MaxPlugins:  opts.MaxPlugins,
		Tags:        append([]string(nil), opts.PollerTags...),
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
		Token:       rpc.TokenForRole(opts.AuthOptions.RoleTokens, string(domain.RoleReactionner), opts.Token),
		TLS:         opts.TLS,
		AuthOptions: opts.AuthOptions,
		Version:     opts.Version,
		MaxAlerts:   opts.MaxAlerts,
		Tags:        append([]string(nil), opts.ReactionnerTags...),
		Notifier:    notifier,
		Logger:      opts.Logger,
	})
	if err != nil {
		cleanup()
		return nil, err
	}

	brk, err := broker.New(broker.Options{
		Name:                 "broker-1",
		Realm:                "All",
		Address:              "127.0.0.1",
		Port:                 ports[4],
		Token:                rpc.TokenForRole(opts.AuthOptions.RoleTokens, string(domain.RoleBroker), opts.Token),
		TLS:                  opts.TLS,
		AuthOptions:          opts.AuthOptions,
		Version:              opts.Version,
		ArbiterURL:           rpc.FormatBaseURLWithScheme(scheme, "127.0.0.1", ports[0]),
		ArbiterURLs:          opts.ArbiterURLs,
		RetentionPolicy:      opts.RetentionPolicy,
		RetentionInterval:    opts.RetentionInterval,
		EnabledModules:       opts.EnabledModules,
		ModuleConfigs:        opts.ModuleConfigs,
		AllowExternalPlugins: opts.AllowExternalPlugins,
		AllowedPluginDir:     opts.AllowedPluginDir,
		DiscoveryPolicy:      opts.DiscoveryPolicy,
		QuerySocketServed:    opts.QuerySocketServed,
		Workers:              opts.Workers,
		Store:                opts.Store,
		Logger:               opts.Logger,
	})
	if err != nil {
		cleanup()
		return nil, err
	}

	recv, err := receiver.New(receiver.Options{
		Name:              "receiver-1",
		Realm:             "All",
		Address:           "127.0.0.1",
		Port:              ports[5],
		Token:             rpc.TokenForRole(opts.AuthOptions.RoleTokens, string(domain.RoleReceiver), opts.Token),
		TLS:               opts.TLS,
		AuthOptions:       opts.AuthOptions,
		Version:           opts.Version,
		NSCAAddr:          opts.NSCAAddr,
		NSCAPassword:      opts.NSCAPassword,
		NSCAEncryption:    opts.NSCAEncryption,
		NSCAAllowedCIDRs:  opts.NSCAAllowedCIDRs,
		NSCATLSConfig:     opts.NSCATLSConfig,
		LegacyStaticXORIV: opts.NSCALegacyStaticXORIV,
		SNMPTraps:         opts.SNMPTraps,
		CommandFile:       opts.CommandFile,
		CheckResultPath:   opts.CheckResultPath,
		Logger:            opts.Logger,
	})
	if err != nil {
		cleanup()
		return nil, err
	}

	servers := buildAllInOneHTTPServers([]http.Handler{
		arb.Handler(),
		sched.Handler(),
		poll.Handler(),
		react.Handler(),
		brk.Handler(),
		recv.Handler(),
	}, serverTLS)
	lsSrv, lsUnixSrv := buildAllInOneLivestatus(opts, brk, lsLn)

	return &AllInOne{
		Arbiter:              arb,
		Scheduler:            sched,
		Poller:               poll,
		Reactionner:          react,
		Receiver:             recv,
		Broker:               brk,
		runner:               runner,
		notifier:             notifier,
		servers:              servers,
		addrs:                listeners,
		livestatusSrv:        lsSrv,
		livestatusUnixSrv:    lsUnixSrv,
		livestatusSocket:     strings.TrimSpace(opts.LivestatusSocket),
		livestatusLn:         lsLn,
		singletonLeaseStore:  singletonLeaseStore,
		singletonLeaseHolder: singletonLeaseHolder,
		singletonLeaseTTL:    singletonLeaseTTL,
		logger:               opts.Logger,
	}, nil
}

// Run starts all six daemon HTTP servers, optional TCP Livestatus, singleton lease renewal,
// and background loops. On ctx cancellation (or fatal daemon error), it executes a phased
// ordered shutdown:
//  1. Stop Receiver, Poller, and Reactionner (stop leasing/ingesting new work)
//  2. Drain in-flight check/action flushes while Scheduler & Broker remain live
//  3. Drain final Broker broks and close all SSE subscriber streams
//  4. Stop Scheduler, Arbiter, TCP Livestatus, and singleton lease renewal
//  5. Shut down all 6 HTTP servers concurrently with srv.Close() fallback, then release singleton lease
func (a *AllInOne) Run(ctx context.Context) error {
	defer func() {
		a.ReleaseSingletonLease(context.WithoutCancel(ctx))
		if a.runner != nil {
			a.runner.Close()
		}
		if a.notifier != nil {
			a.notifier.Close()
		}
	}()

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	edgeCtx, cancelEdge := context.WithCancel(context.WithoutCancel(ctx))
	brokerCtx, cancelBroker := context.WithCancel(context.WithoutCancel(ctx))
	coreCtx, cancelCore := context.WithCancel(context.WithoutCancel(ctx))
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

	var leaseWG sync.WaitGroup
	if a.singletonLeaseStore != nil && a.singletonLeaseHolder != "" {
		leaseWG.Go(func() {
			renewEvery := max(a.singletonLeaseTTL/3, 20*time.Millisecond)
			ticker := time.NewTicker(renewEvery)
			defer ticker.Stop()
			warned := false
			for {
				select {
				case <-coreCtx.Done():
					return
				case <-ticker.C:
					rctx, rcancel := context.WithTimeout(coreCtx, min(5*time.Second, max(a.singletonLeaseTTL/2, 50*time.Millisecond)))
					lease, ok, err := a.singletonLeaseStore.AcquireOrRenewLease(rctx, allInOneSingletonLeaseKey, a.singletonLeaseHolder, a.singletonLeaseTTL)
					rcancel()
					if err != nil {
						if !warned && coreCtx.Err() == nil && a.logger != nil {
							warned = true
							a.logger.Warn("all-in-one singleton lease renewal failed during database outage; will retry",
								"key", allInOneSingletonLeaseKey, "err", err)
						}
						continue
					}
					if warned && a.logger != nil {
						warned = false
						a.logger.Info("all-in-one singleton lease renewed after database recovery", "key", allInOneSingletonLeaseKey)
					}
					if !ok {
						if a.logger != nil {
							a.logger.Error("all-in-one singleton lease lost to another instance; shutting down immediately to prevent duplicate alerts",
								"key", allInOneSingletonLeaseKey, "holder", lease.Holder)
						}
						recordErr(fmt.Errorf("%w: held by %q", ErrSingletonLeaseLost, lease.Holder))
						cancelCore()
						return
					}
				}
			}
		})
	}

	var srvWG sync.WaitGroup
	for i := range len(a.servers) {
		srv, ln := a.servers[i], a.addrs[i]
		srvWG.Go(func() {
			var err error
			if srv.TLSConfig != nil {
				err = srv.ServeTLS(ln, "", "")
			} else {
				err = srv.Serve(ln)
			}
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				recordErr(err)
			}
		})
	}

	var lsWG sync.WaitGroup
	if a.livestatusSrv != nil && a.livestatusLn != nil {
		lsWG.Go(func() {
			if err := a.livestatusSrv.Serve(coreCtx, a.livestatusLn); err != nil {
				recordErr(err)
			}
		})
	}
	if a.livestatusUnixSrv != nil && a.livestatusSocket != "" {
		lsWG.Go(func() {
			if err := a.livestatusUnixSrv.ListenAndServeUnix(coreCtx, a.livestatusSocket); err != nil {
				recordErr(err)
			}
		})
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
	brokerWG.Go(func() {
		if err := a.Broker.Run(brokerCtx); err != nil {
			recordErr(err)
		}
	})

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
	a.waitForBrokerDrain(context.WithoutCancel(ctx), 2*time.Second)
	cancelBroker()
	brokerWG.Wait()

	// Phase 4: Stop Scheduler, Arbiter, TCP Livestatus, and singleton lease renewal.
	cancelCore()
	coreWG.Wait()
	lsWG.Wait()
	leaseWG.Wait()

	// Phase 5: Shut down all 6 HTTP servers concurrently with srv.Close() fallback.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer shutdownCancel()
	var stopSrvWG sync.WaitGroup
	for _, srv := range a.servers {
		s := srv
		stopSrvWG.Go(func() {
			if err := s.Shutdown(shutdownCtx); err != nil {
				_ = s.Close()
			}
		})
	}
	stopSrvWG.Wait()
	srvWG.Wait()

	errMu.Lock()
	defer errMu.Unlock()
	return firstErr
}

func (a *AllInOne) waitForBrokerDrain(ctx context.Context, timeout time.Duration) {
	if a.Broker == nil || a.Scheduler == nil {
		return
	}
	if !a.Broker.Info().Active {
		return
	}
	targetSeq := a.Scheduler.LastBrokSeq()
	if targetSeq == 0 {
		return
	}

	deadline := time.Now().Add(timeout)
	cursorStore := a.Broker.Store()
	for time.Now().Before(deadline) {
		drainCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		cur, err := cursorStore.GetBrokCursor(drainCtx, a.Scheduler.Info().Name)
		cancel()
		if err == nil && cur != nil && uint64(cur.LastSeq) >= targetSeq {
			return
		}
		timer := time.NewTimer(25 * time.Millisecond)
		<-timer.C
		timer.Stop()
	}
}
