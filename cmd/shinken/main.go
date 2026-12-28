// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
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
	"github.com/cepalle/shinken-go/internal/discovery"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/livestatus"
	"github.com/cepalle/shinken-go/internal/nsca"
	"github.com/cepalle/shinken-go/internal/packs"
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
	case "migrate-config":
		err = runMigrateConfig(args)
	case "import-legacy-data":
		err = runImportLegacyData(args, logger)
	case "discover":
		err = runDiscover(args)
	case "packs":
		err = runPacks(args)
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
  all-in-one     Run all 6 daemons + HTTP API + TCP Livestatus in one process (real loopback RPC)
  arbiter        Run Arbiter daemon (config compiler, dispatch, failover, hot reload)
  scheduler      Run Scheduler daemon (scheduling queues, FSM, bp_rule, impact graph)
  poller         Run Poller daemon (concurrent check execution workers)
  reactionner    Run Reactionner daemon (alert notification & event handler dispatcher)
  receiver       Run Receiver daemon (passive check & command ingestion)
  broker         Run Broker daemon (brok persistence, SSE stream, HTTP API, TCP Livestatus)
  check-config   Validate Nagios/Shinken configuration directory and print summary
  migrate-config Auto-convert legacy Shinken 2.x / Nagios 3/4 .cfg directory into canonical Shinken-Go config
  import-legacy-data Import legacy retention.dat/status.dat, nagios.log archives, and perfdata logs into PostgreSQL
  discover       Scan network targets for open services and generate Nagios/Shinken .cfg
  packs          List or install built-in monitoring packs into a config directory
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

func envStrAllowEmpty(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return strings.TrimSpace(v)
	}
	return fallback
}

func addTLSFlags(fs *flag.FlagSet) *rpc.TLSConfig {
	cfg := &rpc.TLSConfig{}
	fs.StringVar(&cfg.CertFile, "rpc-tls-cert", envStr("SHINKEN_RPC_TLS_CERT", ""), "path to inter-daemon RPC TLS certificate PEM")
	fs.StringVar(&cfg.KeyFile, "rpc-tls-key", envStr("SHINKEN_RPC_TLS_KEY", ""), "path to inter-daemon RPC TLS private key PEM")
	fs.StringVar(&cfg.CAFile, "rpc-tls-ca", envStr("SHINKEN_RPC_TLS_CA", ""), "path to inter-daemon RPC TLS CA PEM (enables mTLS when set)")
	return cfg
}

func prepareServerTLS(tlsCfg rpc.TLSConfig) (*tls.Config, error) {
	if tlsCfg.CertFile == "" && tlsCfg.KeyFile == "" {
		return nil, nil
	}
	return tlsCfg.ServerTLSConfig()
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

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func addRetentionFlags(fs *flag.FlagSet) *store.RetentionPolicy {
	def := store.DefaultRetentionPolicy()
	p := &store.RetentionPolicy{}
	fs.IntVar(&p.PerfdataDays, "retention-perfdata-days", envInt("SHINKEN_RETENTION_PERFDATA_DAYS", def.PerfdataDays), "days to retain raw perfdata samples")
	fs.IntVar(&p.HourlyRollupDays, "retention-rollup-days", envInt("SHINKEN_RETENTION_ROLLUP_DAYS", def.HourlyRollupDays), "days to retain hourly perfdata rollups")
	fs.IntVar(&p.HistoryDays, "retention-history-days", envInt("SHINKEN_RETENTION_HISTORY_DAYS", def.HistoryDays), "days to retain state & notification history")
	fs.IntVar(&p.AuditDays, "retention-audit-days", envInt("SHINKEN_RETENTION_AUDIT_DAYS", def.AuditDays), "days to retain audit logs")
	return p
}

func resolveNSCAEncryption(flagVal int, password string) int {
	if flagVal >= 0 {
		return flagVal
	}
	if password != "" {
		return nsca.EncryptXOR
	}
	return nsca.EncryptNone
}

func validateAPITLS(certFile, keyFile string) error {
	if (certFile == "") != (keyFile == "") {
		return fmt.Errorf("both --api-tls-cert and --api-tls-key must be provided together")
	}
	return nil
}

func serveHTTPAPI(srv *http.Server, certFile, keyFile string) error {
	var err error
	if certFile != "" && keyFile != "" {
		err = srv.ListenAndServeTLS(certFile, keyFile)
	} else {
		err = srv.ListenAndServe()
	}
	if err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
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
	apiTLSCert := fs.String("api-tls-cert", envStr("SHINKEN_API_TLS_CERT", ""), "path to public API TLS certificate PEM")
	apiTLSKey := fs.String("api-tls-key", envStr("SHINKEN_API_TLS_KEY", ""), "path to public API TLS private key PEM")
	arbURLsRaw := fs.String("arbiter-urls", envStr("SHINKEN_ARBITER_URLS", ""), "comma-separated primary+spare arbiter RPC URLs")
	livestatusAddr := fs.String("livestatus-addr", envStrAllowEmpty("SHINKEN_LIVESTATUS_ADDR", ":6557"), "TCP Livestatus listen address (empty disables)")
	nscaAddr := fs.String("nsca-addr", envStrAllowEmpty("SHINKEN_NSCA_ADDR", ":5667"), "NSCA v3 TCP listen address (empty disables)")
	nscaPass := fs.String("nsca-password", envStr("SHINKEN_NSCA_PASSWORD", ""), "NSCA v3 shared password")
	nscaEnc := fs.Int("nsca-encryption", envInt("SHINKEN_NSCA_ENCRYPTION", -1), "NSCA v3 encryption mode (0=none, 1=XOR; default 1 when password set else 0)")
	cmdFile := fs.String("command-file", envStr("SHINKEN_COMMAND_FILE", ""), "optional Nagios external command file path to watch")
	rpcBase := fs.Int("rpc-base-port", envInt("SHINKEN_RPC_BASE_PORT", 17770), "base loopback RPC port (0=ephemeral)")
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared inter-daemon RPC token")
	tlsCfg := addTLSFlags(fs)
	retPolicy := addRetentionFlags(fs)
	jwtSecret := fs.String("jwt-secret", envStr("SHINKEN_JWT_SECRET", ""), "JWT signing secret")
	adminUser := fs.String("admin-user", envStr("SHINKEN_ADMIN_USER", "admin"), "initial admin username")
	adminPass := fs.String("admin-password", envStr("SHINKEN_ADMIN_PASSWORD", "shinken-admin"), "initial admin password")
	workers := fs.Int("workers", envInt("SHINKEN_POLLER_WORKERS", 16), "poller worker count")
	allowExt := fs.Bool("allow-external-plugins", envBool("SHINKEN_ALLOW_EXTERNAL_PLUGINS", false), "allow external plugin binaries")
	pluginDir := fs.String("plugin-dir", envStr("SHINKEN_PLUGIN_DIR", ""), "allowed external plugin directory")
	cors := fs.String("cors-origins", envStr("SHINKEN_CORS_ORIGINS", ""), "comma-separated CORS origins")
	_ = fs.Parse(args)

	if err := validateAPITLS(*apiTLSCert, *apiTLSKey); err != nil {
		return err
	}
	retPolicy.NotificationDays = retPolicy.HistoryDays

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
		TLS:                  *tlsCfg,
		LivestatusAddr:       *livestatusAddr,
		NSCAAddr:             *nscaAddr,
		NSCAPassword:         *nscaPass,
		NSCAEncryption:       resolveNSCAEncryption(*nscaEnc, *nscaPass),
		CommandFile:          *cmdFile,
		ArbiterURLs:          splitCSV(*arbURLsRaw),
		RetentionPolicy:      *retPolicy,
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

	corsOrigins := splitCSV(*cors)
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
		logger.Info("Shinken all-in-one HTTP API listening",
			"addr", *apiAddr,
			"tls", *apiTLSCert != "",
			"config_dir", *cfgDir,
			"livestatus_addr", *livestatusAddr,
			"nsca_addr", *nscaAddr,
		)
		return serveHTTPAPI(httpSrv, *apiTLSCert, *apiTLSKey)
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
	spare := fs.Bool("spare", envBool("SHINKEN_SPARE", false), "run as standby spare arbiter")
	peerArb := fs.String("peer-arbiter", envStr("SHINKEN_PEER_ARBITER", ""), "primary peer arbiter RPC URL to monitor when running as spare")
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared RPC token")
	tlsCfg := addTLSFlags(fs)
	hb := fs.Duration("heartbeat-interval", 3*time.Second, "heartbeat interval")
	maxMissed := fs.Int("max-missed", 3, "missed heartbeats before failover")
	_ = fs.Parse(args)

	arb, err := arbiter.New(arbiter.Options{
		Name: *name, ConfigDir: *cfgDir, Address: *advAddr, Port: *advPort,
		Spare: *spare, PeerArbiterURL: *peerArb,
		Token: *token, TLS: *tlsCfg, Version: version, HeartbeatInterval: *hb, MaxMissed: *maxMissed, Logger: logger,
	})
	if err != nil {
		return err
	}
	return serveDaemon(*listen, arb.Handler(), *tlsCfg, arb.Run, logger, "arbiter", *name)
}

func runScheduler(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("scheduler", flag.ExitOnError)
	name := fs.String("name", envStr("SHINKEN_NAME", "scheduler-1"), "daemon name")
	realm := fs.String("realm", envStr("SHINKEN_REALM", "All"), "realm")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7768"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "scheduler-1"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7768), "advertised port")
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared RPC token")
	tlsCfg := addTLSFlags(fs)
	_ = fs.Parse(args)

	sched := scheduler.New(scheduler.Options{
		Name: *name, Realm: *realm, Address: *advAddr, Port: *advPort,
		Token: *token, TLS: *tlsCfg, Version: version, SuppressImpactAlerts: true, Logger: logger,
	})
	return serveDaemon(*listen, sched.Handler(), *tlsCfg, sched.Run, logger, "scheduler", *name)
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
	tlsCfg := addTLSFlags(fs)
	allowExt := fs.Bool("allow-external-plugins", envBool("SHINKEN_ALLOW_EXTERNAL_PLUGINS", false), "allow external plugin binaries")
	pluginDir := fs.String("plugin-dir", envStr("SHINKEN_PLUGIN_DIR", ""), "allowed plugin dir")
	_ = fs.Parse(args)

	rOpts := []plugins.Option{plugins.WithAllowExternal(*allowExt)}
	if *pluginDir != "" {
		rOpts = append(rOpts, plugins.WithAllowedPluginDir(*pluginDir))
	}
	poll := poller.New(poller.Options{
		Name: *name, Realm: *realm, Address: *advAddr, Port: *advPort,
		Token: *token, TLS: *tlsCfg, Version: version, Workers: *workers, Runner: plugins.NewHybridRunner(rOpts...), Logger: logger,
	})
	return serveDaemon(*listen, poll.Handler(), *tlsCfg, poll.Run, logger, "poller", *name)
}

func runReactionner(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("reactionner", flag.ExitOnError)
	name := fs.String("name", envStr("SHINKEN_NAME", "reactionner-1"), "daemon name")
	realm := fs.String("realm", envStr("SHINKEN_REALM", "All"), "realm")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7769"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "reactionner-1"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7769), "advertised port")
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared RPC token")
	tlsCfg := addTLSFlags(fs)
	allowExt := fs.Bool("allow-external-plugins", envBool("SHINKEN_ALLOW_EXTERNAL_PLUGINS", false), "allow external notification/remediation binaries")
	pluginDir := fs.String("plugin-dir", envStr("SHINKEN_PLUGIN_DIR", ""), "allowed external plugin directory")
	_ = fs.Parse(args)

	nOpts := []plugins.NotifierOption{plugins.WithNotifierAllowExternal(*allowExt)}
	if *pluginDir != "" {
		nOpts = append(nOpts, plugins.WithNotifierAllowedPluginDir(*pluginDir))
	}
	react := reactionner.New(reactionner.Options{
		Name: *name, Realm: *realm, Address: *advAddr, Port: *advPort,
		Token: *token, TLS: *tlsCfg, Version: version, Notifier: plugins.NewMultiNotifier(logger, nOpts...), Logger: logger,
	})
	return serveDaemon(*listen, react.Handler(), *tlsCfg, react.Run, logger, "reactionner", *name)
}

func runReceiver(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("receiver", flag.ExitOnError)
	name := fs.String("name", envStr("SHINKEN_NAME", "receiver-1"), "daemon name")
	realm := fs.String("realm", envStr("SHINKEN_REALM", "All"), "realm")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7773"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "receiver-1"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7773), "advertised port")
	nscaAddr := fs.String("nsca-addr", envStrAllowEmpty("SHINKEN_NSCA_ADDR", ":5667"), "NSCA v3 TCP listen address (empty disables)")
	nscaPass := fs.String("nsca-password", envStr("SHINKEN_NSCA_PASSWORD", ""), "NSCA v3 shared password")
	nscaEnc := fs.Int("nsca-encryption", envInt("SHINKEN_NSCA_ENCRYPTION", -1), "NSCA v3 encryption mode (0=none, 1=XOR; default 1 when password set else 0)")
	cmdFile := fs.String("command-file", envStr("SHINKEN_COMMAND_FILE", ""), "optional Nagios external command file path to watch")
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared RPC token")
	tlsCfg := addTLSFlags(fs)
	_ = fs.Parse(args)

	recv := receiver.New(receiver.Options{
		Name: *name, Realm: *realm, Address: *advAddr, Port: *advPort,
		NSCAAddr: *nscaAddr, NSCAPassword: *nscaPass, NSCAEncryption: resolveNSCAEncryption(*nscaEnc, *nscaPass),
		CommandFile: *cmdFile,
		Token:       *token, TLS: *tlsCfg, Version: version, Logger: logger,
	})
	return serveDaemon(*listen, recv.Handler(), *tlsCfg, recv.Run, logger, "receiver", *name)
}

func runBroker(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("broker", flag.ExitOnError)
	name := fs.String("name", envStr("SHINKEN_NAME", "broker-1"), "daemon name")
	realm := fs.String("realm", envStr("SHINKEN_REALM", "All"), "realm")
	listen := fs.String("listen", envStr("SHINKEN_LISTEN", ":7772"), "RPC listen address")
	apiAddr := fs.String("api-addr", envStr("SHINKEN_API_ADDR", ":8090"), "public HTTP API address")
	apiTLSCert := fs.String("api-tls-cert", envStr("SHINKEN_API_TLS_CERT", ""), "path to public API TLS certificate PEM")
	apiTLSKey := fs.String("api-tls-key", envStr("SHINKEN_API_TLS_KEY", ""), "path to public API TLS private key PEM")
	livestatusAddr := fs.String("livestatus-addr", envStrAllowEmpty("SHINKEN_LIVESTATUS_ADDR", ":6557"), "TCP Livestatus listen address (empty disables)")
	advAddr := fs.String("advertise", envStr("SHINKEN_ADVERTISE_ADDR", "broker-1"), "advertised address")
	advPort := fs.Int("port", envInt("SHINKEN_PORT", 7772), "advertised port")
	arbURL := fs.String("arbiter-url", envStr("SHINKEN_ARBITER_URL", ""), "primary arbiter RPC URL")
	arbURLsRaw := fs.String("arbiter-urls", envStr("SHINKEN_ARBITER_URLS", ""), "comma-separated primary+spare arbiter RPC URLs")
	dbURL := fs.String("database-url", envStr("SHINKEN_DATABASE_URL", ""), "PostgreSQL connection string")
	token := fs.String("token", envStr("SHINKEN_RPC_TOKEN", ""), "shared RPC token")
	tlsCfg := addTLSFlags(fs)
	retPolicy := addRetentionFlags(fs)
	jwtSecret := fs.String("jwt-secret", envStr("SHINKEN_JWT_SECRET", ""), "JWT secret")
	adminUser := fs.String("admin-user", envStr("SHINKEN_ADMIN_USER", "admin"), "initial admin user")
	adminPass := fs.String("admin-password", envStr("SHINKEN_ADMIN_PASSWORD", "shinken-admin"), "initial admin password")
	_ = fs.Parse(args)

	if err := validateAPITLS(*apiTLSCert, *apiTLSKey); err != nil {
		return err
	}
	retPolicy.NotificationDays = retPolicy.HistoryDays

	serverTLS, err := prepareServerTLS(*tlsCfg)
	if err != nil {
		return err
	}
	arbURLs := splitCSV(*arbURLsRaw)
	if *arbURL == "" {
		if len(arbURLs) > 0 {
			*arbURL = arbURLs[0]
		} else {
			scheme := "http"
			if tlsCfg.Enabled() {
				scheme = "https"
			}
			*arbURL = rpc.FormatBaseURLWithScheme(scheme, "arbiter", 7770)
		}
	}

	ctx, cancel := signalContext()
	defer cancel()

	st, err := openStore(ctx, *dbURL, logger)
	if err != nil {
		return err
	}
	defer st.Close()

	brk := broker.New(broker.Options{
		Name: *name, Realm: *realm, Address: *advAddr, Port: *advPort,
		ArbiterURL: *arbURL, ArbiterURLs: arbURLs, RetentionPolicy: *retPolicy,
		Token: *token, TLS: *tlsCfg, Version: version, Store: st, Logger: logger,
	})
	apiSrv := api.NewServer(api.Options{Broker: brk, Store: st, JWTSecret: *jwtSecret, Logger: logger})
	if err := apiSrv.Auth().SeedDefaultAdmin(ctx, st, *adminUser, *adminPass); err != nil {
		return err
	}

	rpcLn, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	rpcSrv := &http.Server{Addr: *listen, Handler: brk.Handler(), TLSConfig: serverTLS, ReadHeaderTimeout: 5 * time.Second}
	httpSrv := &http.Server{Addr: *apiAddr, Handler: apiSrv.Handler(), ReadHeaderTimeout: 5 * time.Second}

	g, gCtx := errgroup.WithContext(ctx)
	g.Go(func() error { return brk.Run(gCtx) })
	g.Go(func() error {
		logger.Info("broker RPC listening", "addr", *listen, "tls", serverTLS != nil)
		var serveErr error
		if serverTLS != nil {
			serveErr = rpcSrv.ServeTLS(rpcLn, "", "")
		} else {
			serveErr = rpcSrv.Serve(rpcLn)
		}
		if serveErr != nil && serveErr != http.ErrServerClosed {
			return serveErr
		}
		return nil
	})
	g.Go(func() error {
		logger.Info("broker HTTP API listening", "addr", *apiAddr, "tls", *apiTLSCert != "")
		return serveHTTPAPI(httpSrv, *apiTLSCert, *apiTLSKey)
	})
	if *livestatusAddr != "" {
		lsSrv := &livestatus.TCPServer{
			ListenAddr: *livestatusAddr,
			Store:      st,
			Logger:     logger,
		}
		g.Go(func() error { return lsSrv.ListenAndServe(gCtx) })
	}
	g.Go(func() error {
		<-gCtx.Done()
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer sCancel()
		_ = rpcSrv.Shutdown(sCtx)
		return httpSrv.Shutdown(sCtx)
	})
	return g.Wait()
}

func serveDaemon(addr string, handler http.Handler, tlsCfg rpc.TLSConfig, runFn func(context.Context) error, logger *slog.Logger, role, name string) error {
	serverTLS, err := prepareServerTLS(tlsCfg)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}

	ctx, cancel := signalContext()
	defer cancel()

	srv := &http.Server{Addr: addr, Handler: handler, TLSConfig: serverTLS, ReadHeaderTimeout: 5 * time.Second}
	g, gCtx := errgroup.WithContext(ctx)
	g.Go(func() error {
		logger.Info("daemon listening", "role", role, "name", name, "addr", addr, "tls", serverTLS != nil)
		var serveErr error
		if serverTLS != nil {
			serveErr = srv.ServeTLS(ln, "", "")
		} else {
			serveErr = srv.Serve(ln)
		}
		if serveErr != nil && serveErr != http.ErrServerClosed {
			return serveErr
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
		fmt.Printf("Modulations: check=%d result=%d bi=%d macro=%d discovery_rules=%d notification_ways=%d triggers=%d\n",
			res.Counts["check_modulations"], res.Counts["result_modulations"],
			res.Counts["business_impact_modulations"], res.Counts["macro_modulations"],
			res.Counts["discovery_rules"], res.Counts["notification_ways"], res.Counts["triggers"])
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

func runMigrateConfig(args []string) error {
	fs := flag.NewFlagSet("migrate-config", flag.ExitOnError)
	fromDir := fs.String("from", "", "source legacy Shinken 2.x / Nagios 3/4 config directory (required)")
	toDir := fs.String("to", "", "destination directory to write canonical Shinken-Go .cfg files")
	convertPlugins := fs.Bool("convert-plugins", true, "auto-convert standard Nagios plugins (check_http/tcp/dns/icmp/ping/snmp/nrpe/ssl_cert/dummy & mail) to pure-Go builtin://")
	targetMode := fs.String("target-mode", "all-in-one", "target deployment mode: all-in-one | cluster")
	dryRun := fs.Bool("dry-run", false, "analyze and print migration report without writing files")
	jsonOut := fs.Bool("json", false, "output structured JSON migration report")
	_ = fs.Parse(args)

	if strings.TrimSpace(*fromDir) == "" {
		return fmt.Errorf("--from <legacy-dir> is required")
	}

	opts := config.MigrateOptions{
		ConvertPlugins:    *convertPlugins,
		IncludeSatellites: *targetMode == "cluster",
		TargetMode:        *targetMode,
	}
	report, err := config.MigrateLegacyDirectory(*fromDir, opts)
	if err != nil {
		return err
	}

	if *toDir != "" && !*dryRun {
		val, writeErr := config.WriteMigratedDirectory(*toDir, report)
		report.Validation = val
		if writeErr != nil {
			return fmt.Errorf("wrote migrated files to %s, but validation reported errors: %w", *toDir, writeErr)
		}
	}

	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}

	fmt.Printf("Legacy Migration Report (%s -> Shinken-Go)\n", report.SourceFormat)
	fmt.Printf("  Source directory:  %s (%d files, %d blocks)\n", *fromDir, report.FilesRead, report.BlocksRead)
	if report.IntervalLength > 0 {
		fmt.Printf("  Interval length:   %ds (normalized to explicit durations)\n", report.IntervalLength)
	}
	fmt.Printf("  Conversions:       %d automatic conversion(s)\n", len(report.Conversions))
	fmt.Printf("  Warnings:          %d warning(s)\n", len(report.Warnings))
	fmt.Printf("  Validation:        valid=%v hash=%s\n", report.Validation.Valid, report.Validation.Hash)

	if len(report.Conversions) > 0 {
		fmt.Println("\nAutomatic conversions:")
		for _, c := range report.Conversions {
			fmt.Printf("  [%s/%s] %s: %s\n", c.Severity, c.Category, c.Object, c.Message)
		}
	}
	if len(report.Warnings) > 0 {
		fmt.Println("\nWarnings / Manual review:")
		for _, w := range report.Warnings {
			fmt.Printf("  [%s] %s: %s\n", w.Category, w.Object, w.Message)
		}
	}
	if *toDir != "" && !*dryRun {
		fmt.Printf("\nMigrated %d canonical .cfg files to %s (ready for `shinken all-in-one --config-dir %s`).\n", len(report.Files), *toDir, *toDir)
	} else {
		fmt.Println("\nDry-run complete (pass --to <dir> to write the converted Shinken-Go configuration).")
	}
	return nil
}

func runImportLegacyData(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("import-legacy-data", flag.ExitOnError)
	dbURL := fs.String("database-url", envStr("SHINKEN_DATABASE_URL", ""), "PostgreSQL connection string (required unless --dry-run)")
	retFile := fs.String("retention-file", "", "path to legacy Nagios/Shinken retention.dat or status.dat")
	logFiles := fs.String("log-files", "", "comma-separated Nagios/Shinken log files or archive directories (nagios.log, archives/)")
	perfFiles := fs.String("perfdata-files", "", "comma-separated Nagios/Shinken perfdata spool files or directories")
	dryRun := fs.Bool("dry-run", false, "parse inputs and print zero-loss counts without modifying PostgreSQL")
	rollups := fs.Bool("run-rollups", true, "trigger hourly perfdata rollups after importing metrics")
	jsonOut := fs.Bool("json", false, "output structured JSON import report")
	_ = fs.Parse(args)

	if strings.TrimSpace(*retFile) == "" && strings.TrimSpace(*logFiles) == "" && strings.TrimSpace(*perfFiles) == "" {
		return fmt.Errorf("specify at least one of --retention-file, --log-files, or --perfdata-files")
	}

	ctx, cancel := signalContext()
	defer cancel()

	var st store.Store
	if !*dryRun {
		if strings.TrimSpace(*dbURL) == "" {
			return fmt.Errorf("--database-url or SHINKEN_DATABASE_URL is required unless --dry-run is set")
		}
		opened, err := openStore(ctx, *dbURL, logger)
		if err != nil {
			return err
		}
		defer opened.Close()
		st = opened
	}

	rep, err := config.ImportLegacyData(ctx, st, config.LegacyDataImportOptions{
		RetentionFile: *retFile,
		LogFiles:      splitCSV(*logFiles),
		PerfdataFiles: splitCSV(*perfFiles),
		DryRun:        *dryRun,
		RunRollups:    *rollups,
	})
	if err != nil {
		return err
	}

	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}

	mode := "IMPORTED"
	if rep.DryRun {
		mode = "DRY-RUN"
	}
	fmt.Printf("Legacy Data Import (%s)\n", mode)
	fmt.Printf("  Hosts:             %d\n", rep.HostsImported)
	fmt.Printf("  Services:          %d\n", rep.ServicesImported)
	fmt.Printf("  Acknowledgements:  %d\n", rep.Acknowledgements)
	fmt.Printf("  Host/Svc Downtimes:%d\n", rep.Downtimes)
	fmt.Printf("  Contact Downtimes: %d\n", rep.ContactDowntimes)
	fmt.Printf("  Comments:          %d\n", rep.Comments)
	fmt.Printf("  State History:     %d\n", rep.StateHistory)
	fmt.Printf("  Notifications:     %d\n", rep.Notifications)
	fmt.Printf("  Perfdata Points:   %d\n", rep.PerfdataPoints)
	if rep.RollupsCreated > 0 {
		fmt.Printf("  Hourly Rollups:    %d\n", rep.RollupsCreated)
	}
	for _, w := range rep.Warnings {
		fmt.Printf("  WARNING: %s\n", w)
	}
	return nil
}

func runDiscover(args []string) error {
	fs := flag.NewFlagSet("discover", flag.ExitOnError)
	targets := fs.String("targets", "", "comma-separated target IPs, hostnames, or CIDRs (max 256)")
	portsRaw := fs.String("ports", "", "comma-separated TCP ports (default: 22,80,443,5432,6379,8090)")
	cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", ""), "optional config directory to load discovery rules from")
	timeout := fs.Duration("timeout", discovery.DefaultTimeout, "per-probe dial/HTTP timeout")
	_ = fs.Parse(args)

	if strings.TrimSpace(*targets) == "" {
		return fmt.Errorf("--targets is required (e.g. --targets 127.0.0.1 or --targets 10.0.0.0/24)")
	}

	var ports []int
	if strings.TrimSpace(*portsRaw) != "" {
		for _, tok := range strings.Split(*portsRaw, ",") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			p, err := strconv.Atoi(tok)
			if err != nil || p < 1 || p > 65535 {
				return fmt.Errorf("invalid port %q", tok)
			}
			ports = append(ports, p)
		}
	}

	var rules []domain.DiscoveryRule
	if strings.TrimSpace(*cfgDir) != "" {
		compiled, _, err := config.LoadDirectory(*cfgDir)
		if err != nil {
			return fmt.Errorf("load discovery rules from %s: %w", *cfgDir, err)
		}
		rules = compiled.DiscoveryRules
	}

	ctx, cancel := signalContext()
	defer cancel()

	run, err := discovery.Scan(ctx, discovery.ScanRequest{
		Targets:     *targets,
		Ports:       ports,
		Timeout:     *timeout,
		Rules:       rules,
		TriggeredBy: "cli",
	})
	if err != nil {
		return err
	}

	fmt.Printf("Discovery scan %s completed in %s (%d host(s) found)\n",
		run.ID, run.CompletedAt.Sub(run.StartedAt).Round(time.Millisecond), run.HostsFound)
	for _, h := range run.Results {
		portStrs := make([]string, len(h.OpenPorts))
		for i, p := range h.OpenPorts {
			portStrs[i] = strconv.Itoa(p)
		}
		fmt.Printf("  - %s (%s) ports=[%s] template=%s", h.Hostname, h.Address, strings.Join(portStrs, ","), h.HostTemplate)
		if h.HTTPTitle != "" {
			fmt.Printf(" title=%q", h.HTTPTitle)
		}
		if len(h.MatchedRules) > 0 {
			fmt.Printf(" rules=[%s]", strings.Join(h.MatchedRules, ","))
		}
		if len(h.SuggestedService) > 0 {
			fmt.Printf(" services=[%s]", strings.Join(h.SuggestedService, ","))
		}
		fmt.Println()
	}
	fmt.Println()
	fmt.Print(run.GeneratedCfg)
	return nil
}

func runPacks(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: shinken packs <list|install> [flags]")
	}
	switch args[0] {
	case "list":
		list := packs.List()
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "NAME\tVERSION\tCATEGORY\tTAGS\tDESCRIPTION")
		for _, p := range list {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
				p.Name, p.Version, p.Category, strings.Join(p.Tags, ","), p.Description)
		}
		return tw.Flush()

	case "install":
		fs := flag.NewFlagSet("packs install", flag.ExitOnError)
		cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", "./configs/demo"), "target config directory")
		// Support both "packs install <name> --config-dir <dir>" and "packs install --config-dir <dir> <name>".
		var packName string
		var flagArgs []string
		for i := 1; i < len(args); i++ {
			a := args[i]
			if strings.HasPrefix(a, "-") {
				flagArgs = append(flagArgs, a)
				if !strings.Contains(a, "=") && i+1 < len(args) {
					i++
					flagArgs = append(flagArgs, args[i])
				}
			} else if packName == "" {
				packName = a
			}
		}
		_ = fs.Parse(flagArgs)
		if packName == "" && fs.NArg() > 0 {
			packName = fs.Arg(0)
		}
		if packName == "" {
			return fmt.Errorf("usage: shinken packs install <name> --config-dir <dir>")
		}

		filename, content, ok := packs.RenderPackFile(packName)
		if !ok {
			var names []string
			for _, p := range packs.List() {
				names = append(names, p.Name)
			}
			return fmt.Errorf("unknown monitoring pack %q (available: %s)", packName, strings.Join(names, ", "))
		}

		packsDir := filepath.Join(*cfgDir, "packs")
		if err := os.MkdirAll(packsDir, 0o755); err != nil {
			return fmt.Errorf("create packs directory %s: %w", packsDir, err)
		}
		targetPath := filepath.Join(packsDir, filename)
		prevBytes, prevErr := os.ReadFile(targetPath)
		existed := prevErr == nil
		if err := os.WriteFile(targetPath, []byte(content), 0o600); err != nil {
			return fmt.Errorf("write pack file %s: %w", targetPath, err)
		}

		_, res, err := config.LoadDirectory(*cfgDir)
		if err != nil {
			if existed {
				_ = os.WriteFile(targetPath, prevBytes, 0o600)
			} else {
				_ = os.Remove(targetPath)
			}
			return fmt.Errorf("installed pack failed validation (rolled back): %w", err)
		}
		fmt.Printf("Installed pack %q to %s (config hash: %s)\n", packName, targetPath, res.Hash)
		return nil

	default:
		return fmt.Errorf("unknown packs subcommand %q (expected list or install)", args[0])
	}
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
