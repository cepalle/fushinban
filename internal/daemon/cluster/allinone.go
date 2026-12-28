// SPDX-License-Identifier: AGPL-3.0-or-later

package cluster

import (
	"context"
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
	"github.com/cepalle/shinken-go/internal/plugins"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

// AllInOneOptions configures a local 6-daemon Shinken cluster running over real loopback RPC.
type AllInOneOptions struct {
	ConfigDir            string
	Token                string
	Version              string
	RPCBasePort          int // 0 selects ephemeral free ports automatically
	Workers              int
	AllowExternalPlugins bool
	AllowedPluginDir     string
	SuppressImpactAlerts bool
	Store                store.Store
	Logger               *slog.Logger
}

// AllInOne composes all six real Shinken daemons communicating via HTTP RPC.
type AllInOne struct {
	Arbiter     *arbiter.Daemon
	Scheduler   *scheduler.Daemon
	Poller      *poller.Daemon
	Reactionner *reactionner.Daemon
	Receiver    *receiver.Daemon
	Broker      *broker.Daemon

	servers []*http.Server
	addrs   []net.Listener
	logger  *slog.Logger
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

	listeners := make([]net.Listener, 6)
	ports := make([]int, 6)
	for i := range 6 {
		addr := "127.0.0.1:0"
		if opts.RPCBasePort > 0 {
			addr = fmt.Sprintf("127.0.0.1:%d", opts.RPCBasePort+i)
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			for j := 0; j < i; j++ {
				_ = listeners[j].Close()
			}
			return nil, fmt.Errorf("listen %s: %w", addr, err)
		}
		listeners[i] = ln
		ports[i] = ln.Addr().(*net.TCPAddr).Port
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
		Version:           opts.Version,
		HeartbeatInterval: 2 * time.Second,
		MaxMissed:         3,
		Satellites:        sats,
		Logger:            opts.Logger,
	})
	if err != nil {
		for _, ln := range listeners {
			_ = ln.Close()
		}
		return nil, err
	}

	runnerOpts := []plugins.Option{plugins.WithAllowExternal(opts.AllowExternalPlugins)}
	if opts.AllowedPluginDir != "" {
		runnerOpts = append(runnerOpts, plugins.WithAllowedPluginDir(opts.AllowedPluginDir))
	}

	sched := scheduler.New(scheduler.Options{
		Name:                 "scheduler-1",
		Realm:                "All",
		Address:              "127.0.0.1",
		Port:                 ports[1],
		Token:                opts.Token,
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
		Version:  opts.Version,
		Notifier: plugins.NewMultiNotifier(opts.Logger),
		Logger:   opts.Logger,
	})
	brk := broker.New(broker.Options{
		Name:       "broker-1",
		Realm:      "All",
		Address:    "127.0.0.1",
		Port:       ports[4],
		Token:      opts.Token,
		Version:    opts.Version,
		ArbiterURL: rpc.FormatBaseURL("127.0.0.1", ports[0]),
		Store:      opts.Store,
		Logger:     opts.Logger,
	})
	recv := receiver.New(receiver.Options{
		Name:    "receiver-1",
		Realm:   "All",
		Address: "127.0.0.1",
		Port:    ports[5],
		Token:   opts.Token,
		Version: opts.Version,
		Logger:  opts.Logger,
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
		servers[i] = &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	}

	return &AllInOne{
		Arbiter:     arb,
		Scheduler:   sched,
		Poller:      poll,
		Reactionner: react,
		Receiver:    recv,
		Broker:      brk,
		servers:     servers,
		addrs:       listeners,
		logger:      opts.Logger,
	}, nil
}

// Run starts all six daemon HTTP servers and background loops and shuts down cleanly on ctx cancellation.
func (a *AllInOne) Run(ctx context.Context) error {
	g, gCtx := errgroup.WithContext(ctx)
	for i := range 6 {
		srv, ln := a.servers[i], a.addrs[i]
		g.Go(func() error {
			if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
				return err
			}
			return nil
		})
	}
	g.Go(func() error { return a.Scheduler.Run(gCtx) })
	g.Go(func() error { return a.Poller.Run(gCtx) })
	g.Go(func() error { return a.Reactionner.Run(gCtx) })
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
