// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/api"
	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/daemon/arbiter"
	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/daemon/cluster"
	"github.com/cepalle/shinken-go/internal/daemon/poller"
	"github.com/cepalle/shinken-go/internal/daemon/reactionner"
	"github.com/cepalle/shinken-go/internal/daemon/receiver"
	"github.com/cepalle/shinken-go/internal/daemon/scheduler"
	"github.com/cepalle/shinken-go/internal/plugins"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
	"github.com/cepalle/shinken-go/internal/store/postgres"
)

const version = "1.0.0"

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}

	sub := os.Args[1]
	args := os.Args[2:]
	var err error

	switch sub {
	case "all-in-one":
		err = runAllInOne(args, logger)
	case "arbiter":
		err = runArbiter(args, logger)
	case "scheduler":
		err = runScheduler(args, logger)
	case "poller":
		err = runPoller(args, logger)
	case "reactionner":
		err = runReactionner(args, logger)
	case "receiver":
		err = runReceiver(args, logger)
	case "broker":
		err = runBroker(args, logger)
	case "check-config":
		err = runCheckConfig(args)
	case "migrate":
		err = runMigrate(args, logger)
	case "version":
		fmt.Printf("shinken-go %s\n", version)
	case "-h", "--help", "help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n\n", sub)
		printUsage()
		os.Exit(2)
	}

	if err != nil {
		logger.Error("fatal error", "subcommand", sub, "err", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`shinken-go — Distributed monitoring framework (clean-room Go rewrite)

Usage:
  shinken <subcommand> [flags]

Subcommands:
  all-in-one     Run all 6 daemons + HTTP API in one process (real loopback RPC)
  arbiter        Run Arbiter daemon (config compiler, dispatch, failover, hot reload)
  scheduler      Run Scheduler daemon (scheduling queues, FSM, bp_rule, impact graph)
  poller         Run Poller daemon (concurrent check execution workers)
  reactionner    Run Reactionner daemon (alert notification dispatcher)
  receiver       Run Receiver daemon (passive check & command ingestion)
  broker         Run Broker daemon (brok persistence, SSE stream, HTTP API)
  check-config   Validate Nagios/Shinken configuration directory and print summary
  migrate        Apply embedded PostgreSQL schema migrations
  version        Print version`)
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func envStr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	if v := strings.ToLower(strings.TrimSpace(os.Getenv(key))); v != "" {
		return v == "1" || v == "true" || v == "yes"
	}
	return fallback
}

func openStore(ctx context.Context, dbURL string, logger *slog.Logger) (store.Store, error) {
	if dbURL == "" {
		logger.Warn("SHINKEN_DATABASE_URL is empty; running with ephemeral in-memory store")
		return memory.New(), nil
	}
	var lastErr error
	for attempt := range 15 {
		st, err := postgres.Open(ctx, dbURL)
		if err == nil {
			logger.Info("connected to PostgreSQL and verified migrations")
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

func runAllInOne(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("all-in-one", flag.ExitOnError)
	cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", "./configs/demo"), "config directory")
	dbURL := fs.String("database-url", envStr("SHINKEN_DATABASE_URL", ""), "PostgreSQL connection string")
	apiAddr := fs.String("api-addr", envStr("SHINKEN_API_ADDR", ":8090"), "HTTP API listen address")
	rpcBase := fs.Int("rpc-base-port", envInt("SHINKEN_RPC_BASE_PORT", 17770), "base loopback RPC port (0=ephemeral)")
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared inter-daemon RPC token")
	jwtSecret := fs.String("jwt-secret", envStr("SHINKEN_JWT_SECRET", ""), "JWT signing secret")
	adminUser := fs.String("admin-user", envStr("SHINKEN_ADMIN_USER", "admin"), "initial admin username")
	adminPass := fs.String("admin-password", envStr("SHINKEN_ADMIN_PASSWORD", "shinken-admin"), "initial admin password")
	workers := fs.Int("workers", envInt("SHINKEN_POLLER_WORKERS", 16), "poller worker count")
	allowExt := fs.Bool("allow-external-plugins", envBool("SHINKEN_ALLOW_EXTERNAL_PLUGINS", false), "allow external plugin binaries")
	pluginDir := fs.String("plugin-dir", envStr("SHINKEN_PLUGIN_DIR", ""), "allowed external plugin directory")
	cors := fs.String("cors-origins", envStr("SHINKEN_CORS_ORIGINS", ""), "comma-separated CORS origins")
	_ = fs.Parse(args)

	ctx, cancel := signalContext()
	defer cancel()

	st, err := openStore(ctx, *dbURL, logger)
	if err != nil {
		return err
	}
	defer st.Close()

	aio, err := cluster.NewAllInOne(cluster.AllInOneOptions{
		ConfigDir:            *cfgDir,
		Token:                *token,
		Version:              version,
		RPCBasePort:          *rpcBase,
		Workers:              *workers,
		AllowExternalPlugins: *allowExt,
		AllowedPluginDir:     *pluginDir,
		SuppressImpactAlerts: true,
		Store:                st,
		Logger:               logger,
	})
	if err != nil {
		return err
	}

	var corsOrigins []string
	if *cors != "" {
		for _, o := range strings.Split(*cors, ",") {
			corsOrigins = append(corsOrigins, strings.TrimSpace(o))
		}
	}
	apiSrv := api.NewServer(api.Options{
		Broker:      aio.Broker,
		Store:       st,
		JWTSecret:   *jwtSecret,
		CORSOrigins: corsOrigins,
		Logger:      logger,
	})
	if err := apiSrv.Auth().SeedDefaultAdmin(ctx, st, *adminUser, *adminPass); err != nil {
		return fmt.Errorf("seed default admin: %w", err)
	}
	if *adminPass == "shinken-admin" {
		logger.Info("default admin account ready (change password in production)", "username", *adminUser)
	}

	httpSrv := &http.Server{Addr: *apiAddr, Handler: apiSrv.Handler(), ReadHeaderTimeout: 5 * time.Second}

	g, gCtx := errgroup.WithContext(ctx)
	g.Go(func() error { return aio.Run(gCtx) })
	g.Go(func() error {
		logger.Info("Shinken all-in-one HTTP API listening", "addr", *apiAddr, "config_dir", *cfgDir)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			return err
		}
		return nil
	})
	g.Go(func() error {
		<-gCtx.Done()
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer sCancel()
		return httpSrv.Shutdown(sCtx)
	})
	return g.Wait()
}

func runArbiter(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("arbiter", flag.ExitOnError)
	name := fs.String("name", envStr("SHINKEN_NAME", "arbiter-1"), "daemon name")
	cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", "./configs/cluster"), "config directory")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7770"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "arbiter"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7770), "advertised port")
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared RPC token")
	hb := fs.Duration("heartbeat-interval", 3*time.Second, "heartbeat interval")
	maxMissed := fs.Int("max-missed", 3, "missed heartbeats before failover")
	_ = fs.Parse(args)

	arb, err := arbiter.New(arbiter.Options{
		Name: *name, ConfigDir: *cfgDir, Address: *advAddr, Port: *advPort,
		Token: *token, Version: version, HeartbeatInterval: *hb, MaxMissed: *maxMissed, Logger: logger,
	})
	if err != nil {
		return err
	}
	return serveDaemon(*listen, arb.Handler(), arb.Run, logger, "arbiter", *name)
}

func runScheduler(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("scheduler", flag.ExitOnError)
	name := fs.String("name", envStr("SHINKEN_NAME", "scheduler-1"), "daemon name")
	realm := fs.String("realm", envStr("SHINKEN_REALM", "All"), "realm")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7768"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "scheduler-1"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7768), "advertised port")
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared RPC token")
	_ = fs.Parse(args)

	sched := scheduler.New(scheduler.Options{
		Name: *name, Realm: *realm, Address: *advAddr, Port: *advPort,
		Token: *token, Version: version, SuppressImpactAlerts: true, Logger: logger,
	})
	return serveDaemon(*listen, sched.Handler(), sched.Run, logger, "scheduler", *name)
}

func runPoller(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("poller", flag.ExitOnError)
	name := fs.String("name", envStr("SHINKEN_NAME", "poller-1"), "daemon name")
	realm := fs.String("realm", envStr("SHINKEN_REALM", "All"), "realm")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7771"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "poller-1"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7771), "advertised port")
	workers := fs.Int("workers", envInt("SHINKEN_POLLER_WORKERS", 16), "worker count")
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared RPC token")
	allowExt := fs.Bool("allow-external-plugins", envBool("SHINKEN_ALLOW_EXTERNAL_PLUGINS", false), "allow external plugin binaries")
	pluginDir := fs.String("plugin-dir", envStr("SHINKEN_PLUGIN_DIR", ""), "allowed plugin dir")
	_ = fs.Parse(args)

	rOpts := []plugins.Option{plugins.WithAllowExternal(*allowExt)}
	if *pluginDir != "" {
		rOpts = append(rOpts, plugins.WithAllowedPluginDir(*pluginDir))
	}
	poll := poller.New(poller.Options{
		Name: *name, Realm: *realm, Address: *advAddr, Port: *advPort,
		Token: *token, Version: version, Workers: *workers, Runner: plugins.NewHybridRunner(rOpts...), Logger: logger,
	})
	return serveDaemon(*listen, poll.Handler(), poll.Run, logger, "poller", *name)
}

func runReactionner(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("reactionner", flag.ExitOnError)
	name := fs.String("name", envStr("SHINKEN_NAME", "reactionner-1"), "daemon name")
	realm := fs.String("realm", envStr("SHINKEN_REALM", "All"), "realm")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7769"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "reactionner-1"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7769), "advertised port")
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared RPC token")
	_ = fs.Parse(args)

	react := reactionner.New(reactionner.Options{
		Name: *name, Realm: *realm, Address: *advAddr, Port: *advPort,
		Token: *token, Version: version, Logger: logger,
	})
	return serveDaemon(*listen, react.Handler(), react.Run, logger, "reactionner", *name)
}

func runReceiver(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("receiver", flag.ExitOnError)
	name := fs.String("name", envStr("SHINKEN_NAME", "receiver-1"), "daemon name")
	realm := fs.String("realm", envStr("SHINKEN_REALM", "All"), "realm")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7773"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "receiver-1"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7773), "advertised port")
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared RPC token")
	_ = fs.Parse(args)

	recv := receiver.New(receiver.Options{
		Name: *name, Realm: *realm, Address: *advAddr, Port: *advPort,
		Token: *token, Version: version, Logger: logger,
	})
	return serveDaemon(*listen, recv.Handler(), func(ctx context.Context) error { <-ctx.Done(); return nil }, logger, "receiver", *name)
}

func runBroker(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("broker", flag.ExitOnError)
	name := fs.String("name", envStr("SHINKEN_NAME", "broker-1"), "daemon name")
	realm := fs.String("realm", envStr("SHINKEN_REALM", "All"), "realm")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7772"), "RPC listen address")
	apiAddr := fs.String("api-addr", envStr("SHINKEN_API_ADDR", ":8090"), "public HTTP API address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "broker-1"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7772), "advertised port")
	arbURL := fs.String("arbiter-url", envStr("SHINKEN_ARBITER_URL", rpc.FormatBaseURL("arbiter", 7770)), "arbiter RPC URL")
	dbURL := fs.String("database-url", envStr("SHINKEN_DATABASE_URL", ""), "PostgreSQL connection string")
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared RPC token")
	jwtSecret := fs.String("jwt-secret", envStr("SHINKEN_JWT_SECRET", ""), "JWT secret")
	adminUser := fs.String("admin-user", envStr("SHINKEN_ADMIN_USER", "admin"), "initial admin user")
	adminPass := fs.String("admin-password", envStr("SHINKEN_ADMIN_PASSWORD", "shinken-admin"), "initial admin password")
	_ = fs.Parse(args)

	ctx, cancel := signalContext()
	defer cancel()

	st, err := openStore(ctx, *dbURL, logger)
	if err != nil {
		return err
	}
	defer st.Close()

	brk := broker.New(broker.Options{
		Name: *name, Realm: *realm, Address: *advAddr, Port: *advPort,
		ArbiterURL: *arbURL, Token: *token, Version: version, Store: st, Logger: logger,
	})
	apiSrv := api.NewServer(api.Options{Broker: brk, Store: st, JWTSecret: *jwtSecret, Logger: logger})
	if err := apiSrv.Auth().SeedDefaultAdmin(ctx, st, *adminUser, *adminPass); err != nil {
		return err
	}

	rpcSrv := &http.Server{Addr: *listen, Handler: brk.Handler(), ReadHeaderTimeout: 5 * time.Second}
	httpSrv := &http.Server{Addr: *apiAddr, Handler: apiSrv.Handler(), ReadHeaderTimeout: 5 * time.Second}

	g, gCtx := errgroup.WithContext(ctx)
	g.Go(func() error { return brk.Run(gCtx) })
	g.Go(func() error {
		logger.Info("broker RPC listening", "addr", *listen)
		if err := rpcSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			return err
		}
		return nil
	})
	g.Go(func() error {
		logger.Info("broker HTTP API listening", "addr", *apiAddr)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			return err
		}
		return nil
	})
	g.Go(func() error {
		<-gCtx.Done()
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer sCancel()
		_ = rpcSrv.Shutdown(sCtx)
		return httpSrv.Shutdown(sCtx)
	})
	return g.Wait()
}

func serveDaemon(addr string, handler http.Handler, runFn func(context.Context) error, logger *slog.Logger, role, name string) error {
	ctx, cancel := signalContext()
	defer cancel()

	srv := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	g, gCtx := errgroup.WithContext(ctx)
	g.Go(func() error {
		logger.Info("daemon listening", "role", role, "name", name, "addr", addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			return err
		}
		return nil
	})
	g.Go(func() error { return runFn(gCtx) })
	g.Go(func() error {
		<-gCtx.Done()
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer sCancel()
		return srv.Shutdown(sCtx)
	})
	return g.Wait()
}

func runCheckConfig(args []string) error {
	fs := flag.NewFlagSet("check-config", flag.ExitOnError)
	cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", "./configs/demo"), "config directory")
	_ = fs.Parse(args)

	_, res, err := config.LoadDirectory(*cfgDir)
	fmt.Printf("Configuration directory: %s\n", *cfgDir)
	fmt.Printf("Config SHA-256 hash:     %s\n", res.Hash)
	if len(res.Counts) > 0 {
		fmt.Printf("Objects: hosts=%d services=%d commands=%d contacts=%d realms=%d satellites=%d bp_deps=%d\n",
			res.Counts["hosts"], res.Counts["services"], res.Counts["commands"],
			res.Counts["contacts"], res.Counts["realms"], res.Counts["satellites"], res.Counts["service_deps"])
	}
	for _, w := range res.Warnings {
		fmt.Printf("WARNING [%s] %s\n", w.Object, w.Message)
	}
	for _, e := range res.Errors {
		fmt.Printf("ERROR   [%s] %s\n", e.Object, e.Message)
	}
	if err != nil {
		return err
	}
	fmt.Println("Configuration OK — zero errors.")
	return nil
}

func runMigrate(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("migrate", flag.ExitOnError)
	dbURL := fs.String("database-url", envStr("SHINKEN_DATABASE_URL", ""), "PostgreSQL connection string")
	_ = fs.Parse(args)
	if *dbURL == "" {
		return fmt.Errorf("--database-url or SHINKEN_DATABASE_URL required")
	}
	ctx, cancel := signalContext()
	defer cancel()
	st, err := postgres.Open(ctx, *dbURL)
	if err != nil {
		return err
	}
	defer st.Close()
	logger.Info("PostgreSQL migrations applied successfully")
	return nil
}
