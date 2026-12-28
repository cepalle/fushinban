// SPDX-License-Identifier: AGPL-3.0-or-later

package cluster

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/daemon/arbiter"
	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/daemon/poller"
	"github.com/cepalle/shinken-go/internal/daemon/reactionner"
	"github.com/cepalle/shinken-go/internal/daemon/receiver"
	"github.com/cepalle/shinken-go/internal/daemon/scheduler"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/livestatus"
	"github.com/cepalle/shinken-go/internal/plugins"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

// AllInOneOptions configures a local 6-daemon Shinken cluster running over real loopback RPC.
type AllInOneOptions struct {
	ConfigDir            string
	Token                string
	TLS                  rpc.TLSConfig
	LivestatusAddr       string
	NSCAAddr             string
	NSCAPassword         string
	NSCAEncryption       int
	CommandFile          string
	ArbiterURLs          []string
	RetentionPolicy      store.RetentionPolicy
	RetentionInterval    time.Duration
	Version              string
	RPCBasePort          int // 0 selects ephemeral free ports automatically
	Workers              int
	AllowExternalPlugins bool
	AllowedPluginDir     string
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

// NewAllInOne allocates listeners and wires all six daemons together.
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
	closeListeners := func(extra ...net.Listener) {
		for _, ln := range listeners {
			if ln != nil {
				_ = ln.Close()
			}
		}
		for _, ln := range extra {
			if ln != nil {
				_ = ln.Close()
			}
		}
	}
	for i := range 6 {
		addr := "127.0.0.1:0"
		if opts.RPCBasePort > 0 {
			addr = fmt.Sprintf("127.0.0.1:%d", opts.RPCBasePort+i)
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			closeListeners()
			return nil, fmt.Errorf("listen %s: %w", addr, err)
		}
		listeners[i] = ln
		ports[i] = ln.Addr().(*net.TCPAddr).Port
	}

	var lsSrv *livestatus.TCPServer
	var lsLn net.Listener
	if opts.LivestatusAddr != "" {
		ln, err := net.Listen("tcp", opts.LivestatusAddr)
		if err != nil {
			closeListeners()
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

	arb, err := arbiter.New(arbiter.Options{
		Name:              "arbiter-1",
		ConfigDir:         opts.ConfigDir,
		Address:           "127.0.0.1",
		Port:              ports[0],
		Token:             opts.Token,
		TLS:               opts.TLS,
		Version:           opts.Version,
		HeartbeatInterval: 2 * time.Second,
		MaxMissed:         3,
		Satellites:        sats,
		Logger:            opts.Logger,
	})
	if err != nil {
		closeListeners(lsLn)
		return nil, err
	}

	runnerOpts := []plugins.Option{plugins.WithAllowExternal(opts.AllowExternalPlugins)}
	if opts.AllowedPluginDir != "" {
		runnerOpts = append(runnerOpts, plugins.WithAllowedPluginDir(opts.AllowedPluginDir))
	}
	notifierOpts := []plugins.NotifierOption{plugins.WithNotifierAllowExternal(opts.AllowExternalPlugins)}
	if opts.AllowedPluginDir != "" {
		notifierOpts = append(notifierOpts, plugins.WithNotifierAllowedPluginDir(opts.AllowedPluginDir))
	}

	sched := scheduler.New(scheduler.Options{
		Name:                 "scheduler-1",
		Realm:                "All",
		Address:              "127.0.0.1",
		Port:                 ports[1],
		Token:                opts.Token,
		TLS:                  opts.TLS,
		Version:              opts.Version,
		SuppressImpactAlerts: opts.SuppressImpactAlerts,
		Logger:               opts.Logger,
	})
	poll := poller.New(poller.Options{
		Name:    "poller-1",
		Realm:   "All",
		Address: "127.0.0.1",
		Port:    ports[2],
		Token:   opts.Token,
		TLS:     opts.TLS,
		Version: opts.Version,
		Workers: opts.Workers,
		Runner:  plugins.NewHybridRunner(runnerOpts...),
		Logger:  opts.Logger,
	})
	react := reactionner.New(reactionner.Options{
		Name:     "reactionner-1",
		Realm:    "All",
		Address:  "127.0.0.1",
		Port:     ports[3],
		Token:    opts.Token,
		TLS:      opts.TLS,
		Version:  opts.Version,
		Notifier: plugins.NewMultiNotifier(opts.Logger, notifierOpts...),
		Logger:   opts.Logger,
	})
	brk := broker.New(broker.Options{
		Name:              "broker-1",
		Realm:             "All",
		Address:           "127.0.0.1",
		Port:              ports[4],
		Token:             opts.Token,
		TLS:               opts.TLS,
		Version:           opts.Version,
		ArbiterURL:        rpc.FormatBaseURLWithScheme(scheme, "127.0.0.1", ports[0]),
		ArbiterURLs:       opts.ArbiterURLs,
		RetentionPolicy:   opts.RetentionPolicy,
		RetentionInterval: opts.RetentionInterval,
		Store:             opts.Store,
		Logger:            opts.Logger,
	})
	recv := receiver.New(receiver.Options{
		Name:           "receiver-1",
		Realm:          "All",
		Address:        "127.0.0.1",
		Port:           ports[5],
		Token:          opts.Token,
		TLS:            opts.TLS,
		Version:        opts.Version,
		NSCAAddr:       opts.NSCAAddr,
		NSCAPassword:   opts.NSCAPassword,
		NSCAEncryption: opts.NSCAEncryption,
		CommandFile:    opts.CommandFile,
		Logger:         opts.Logger,
	})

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
		servers[i] = &http.Server{Handler: h, TLSConfig: tlsCopy, ReadHeaderTimeout: 5 * time.Second}
	}

	return &AllInOne{
		Arbiter:       arb,
		Scheduler:     sched,
		Poller:        poll,
		Reactionner:   react,
		Receiver:      recv,
		Broker:        brk,
		servers:       servers,
		addrs:         listeners,
		livestatusSrv: lsSrv,
		livestatusLn:  lsLn,
		logger:        opts.Logger,
	}, nil
}

// Run starts all six daemon HTTP servers, optional TCP Livestatus, and background loops,
// shutting down cleanly on ctx cancellation.
func (a *AllInOne) Run(ctx context.Context) error {
	g, gCtx := errgroup.WithContext(ctx)
	for i := range 6 {
		srv, ln := a.servers[i], a.addrs[i]
		g.Go(func() error {
			var err error
			if srv.TLSConfig != nil {
				err = srv.ServeTLS(ln, "", "")
			} else {
				err = srv.Serve(ln)
			}
			if err != nil && err != http.ErrServerClosed {
				return err
			}
			return nil
		})
	}
	if a.livestatusSrv != nil && a.livestatusLn != nil {
		g.Go(func() error { return a.livestatusSrv.Serve(gCtx, a.livestatusLn) })
	}
	g.Go(func() error { return a.Scheduler.Run(gCtx) })
	g.Go(func() error { return a.Poller.Run(gCtx) })
	g.Go(func() error { return a.Reactionner.Run(gCtx) })
	g.Go(func() error { return a.Receiver.Run(gCtx) })
	g.Go(func() error { return a.Broker.Run(gCtx) })
	g.Go(func() error {
		// Small yield ensures satellite listeners accept immediately.
		time.Sleep(50 * time.Millisecond)
		return a.Arbiter.Run(gCtx)
	})
	g.Go(func() error {
		<-gCtx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, srv := range a.servers {
			_ = srv.Shutdown(shutdownCtx)
		}
		return nil
	})
	return g.Wait()
}
