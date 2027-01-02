// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/daemon/arbiter"
	"github.com/cepalle/fushinban/internal/daemon/broker"
	"github.com/cepalle/fushinban/internal/daemon/poller"
	"github.com/cepalle/fushinban/internal/daemon/reactionner"
	"github.com/cepalle/fushinban/internal/daemon/receiver"
	"github.com/cepalle/fushinban/internal/daemon/scheduler"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/plugins"
	"github.com/cepalle/fushinban/internal/queryhandler"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
)

type satelliteFlags struct {
	Name      string
	Realm     string
	Listen    string
	Advertise string
	Port      int
}

func addSatelliteFlags(fs *flag.FlagSet, defaultName string, defaultPort int) *satelliteFlags {
	cfg := &satelliteFlags{}
	fs.StringVar(&cfg.Name, "name", envStr("FUSHINBAN_NAME", defaultName), "daemon name")
	fs.StringVar(&cfg.Realm, "realm", envStr("FUSHINBAN_REALM", "All"), "realm")
	fs.StringVar(&cfg.Listen, "listen", envStr("FUSHINBAN_LISTEN", fmt.Sprintf(":%d", defaultPort)), "RPC listen address")
	fs.StringVar(&cfg.Advertise, "advertise", envStr("FUSHINBAN_ADVERTISE_ADDR", defaultName), "advertised address")
	fs.IntVar(&cfg.Port, "port", envInt("FUSHINBAN_PORT", defaultPort), "advertised port")
	return cfg
}

type daemonRuntime struct {
	logger    *slog.Logger
	authOpts  rpc.AuthOptions
	serverTLS *tls.Config
}

func initDaemonRuntime(logCfg *logFlags, stdout io.Writer, rpcSec *rpcSecurityFlags, listenAddr string, noRPCListener bool, pprofCfg *pprofFlags) (*daemonRuntime, error) {
	logger, err := buildLogger(logCfg.Format, logCfg.Level, stdout)
	if err != nil {
		return nil, err
	}
	slog.SetDefault(logger)

	var (
		authOpts  rpc.AuthOptions
		serverTLS *tls.Config
	)
	if noRPCListener {
		authOpts, err = rpcSec.buildAuthOptions()
	} else {
		authOpts, serverTLS, err = rpcSec.prepare(listenAddr, logger)
	}
	if err != nil {
		return nil, err
	}
	if err := pprofCfg.validate(rpcSec.DevMode, logger); err != nil {
		return nil, err
	}
	return &daemonRuntime{
		logger:    logger,
		authOpts:  authOpts,
		serverTLS: serverTLS,
	}, nil
}

func runArbiter(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("arbiter", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	name := fs.String("name", envStr("FUSHINBAN_NAME", "arbiter-1"), "daemon name")
	cfgDir := fs.String("config-dir", envStr("FUSHINBAN_CONFIG_DIR", "./configs/cluster"), "config directory")
	satellitesFile := fs.String("satellites-file", envStr("FUSHINBAN_SATELLITES_FILE", ""), "optional external satellites.cfg path loaded alongside --config-dir")
	excludeCanonical := fs.String("exclude-canonical-files", envStr("FUSHINBAN_EXCLUDE_CANONICAL_FILES", ""), "comma-separated filenames or relative paths excluded from canonical config sync and CRUD")
	listen := fs.String("listen", envStr("FUSHINBAN_LISTEN", ":7770"), "RPC listen address")
	advAddr := fs.String("advertise", envStr("FUSHINBAN_ADVERTISE_ADDR", "arbiter"), "advertised address")
	advPort := fs.Int("port", envInt("FUSHINBAN_PORT", 7770), "advertised port")
	spare := fs.Bool("spare", envBool("FUSHINBAN_SPARE", false), "run as standby spare arbiter")
	nagiosFiles := addNagiosFilesFlag(fs)
	readOnlyCfg := fs.Bool("read-only-config", envBool("FUSHINBAN_READ_ONLY_CONFIG", false), "reject runtime config writes (GitOps / read-only ConfigMap mode)")
	dbCfg := addDBFlags(fs, false)
	rpcSec := addRPCSecurityFlags(fs)
	pprofCfg := addPprofFlags(fs)
	hb := fs.Duration("heartbeat-interval", envDuration("FUSHINBAN_HEARTBEAT_INTERVAL", 3*time.Second), "heartbeat interval")
	maxMissed := fs.Int("max-missed", envInt("FUSHINBAN_MAX_MISSED", 3), "missed heartbeats before failover")
	leaseTTL := fs.Duration("lease-ttl", envDuration("FUSHINBAN_LEASE_TTL", 0), "distributed arbiter leader lease TTL (0=daemon default)")
	failoverDrainDelay := fs.Duration("failover-drain-delay", envDuration("FUSHINBAN_FAILOVER_DRAIN_DELAY", 0), "delay between Phase 1 drain and Phase 2 failover promotion (0=daemon default)")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	rt, err := initDaemonRuntime(logCfg, stdout, rpcSec, *listen, false, pprofCfg)
	if err != nil {
		return err
	}
	dbOpts, err := dbCfg.openOptions(dbRoleArbiter, true)
	if err != nil {
		return err
	}
	if *spare && strings.TrimSpace(dbCfg.DatabaseURL) == "" {
		return errors.New("spare arbiter HA requires --database-url (FUSHINBAN_DATABASE_URL): arbiters elect the active leader in the database that they share")
	}
	if *hb <= 0 {
		return fmt.Errorf("invalid --heartbeat-interval %s: must be > 0", *hb)
	}
	if *leaseTTL < 0 {
		return fmt.Errorf("invalid --lease-ttl %s: must be >= 0", *leaseTTL)
	}
	if *leaseTTL > 0 && *leaseTTL < 3*(*hb) {
		return fmt.Errorf("invalid --lease-ttl %s: must be at least 3x --heartbeat-interval (%s)", *leaseTTL, *hb)
	}
	applyRuntimeMemLimit(rt.logger)

	ctx, cancel := signalContext()
	defer cancel()

	var arbStore store.Store
	if strings.TrimSpace(dbCfg.DatabaseURL) != "" {
		st, err := openDatabase(ctx, dbCfg.DatabaseURL, dbOpts, true, rt.logger)
		if err != nil {
			return err
		}
		defer st.Close()
		arbStore = st
	}

	arb, err := arbiter.New(arbiter.Options{
		Name:                  *name,
		ConfigDir:             *cfgDir,
		SatellitesFile:        *satellitesFile,
		ExcludeCanonicalFiles: splitCSV(*excludeCanonical),
		Address:               *advAddr,
		Port:                  *advPort,
		Spare:                 *spare,
		ReadOnlyConfig:        *readOnlyCfg,
		NagiosFiles:           *nagiosFiles,
		Store:                 arbStore,
		Token:                 rpcSec.Token,
		TLS:                   *rpcSec.TLS,
		AuthOptions:           rt.authOpts,
		Version:               version,
		HeartbeatInterval:     *hb,
		MaxMissed:             *maxMissed,
		LeaseTTL:              *leaseTTL,
		FailoverDrainDelay:    *failoverDrainDelay,
		Logger:                rt.logger,
	})
	if err != nil {
		return err
	}
	return serveDaemonWithContext(ctx, *listen, arb.Handler(), rt.serverTLS, pprofCfg, nil, func(runCtx context.Context) error {
		stopSIGHUP := startSIGHUPReloader(runCtx, rt.logger, func(rCtx context.Context) (string, error) {
			resp, rErr := arb.Reload(rCtx)
			return resp.Message, rErr
		})
		defer stopSIGHUP()
		return arb.Run(runCtx)
	}, nil, rt.logger, "arbiter", *name)
}

func runScheduler(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("scheduler", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	sat := addSatelliteFlags(fs, "scheduler-1", 7768)
	heartbeatLeaseTTL := fs.Duration("heartbeat-lease-ttl", envDuration("FUSHINBAN_HEARTBEAT_LEASE_TTL", 0), "arbiter heartbeat lease TTL before passive step-down (0=daemon default)")
	outputMut := fs.Bool("output-mutualization", envBool("FUSHINBAN_OUTPUT_MUTUALIZATION", true), "enable cross-check output mutualization and Zstd sidecars")
	lateEvents := addLateEventsFlag(fs)
	dbCfg := addDBFlags(fs, false)
	rpcSec := addRPCSecurityFlags(fs)
	pprofCfg := addPprofFlags(fs)

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	rt, err := initDaemonRuntime(logCfg, stdout, rpcSec, sat.Listen, false, pprofCfg)
	if err != nil {
		return err
	}
	lateEventsBytes, err := lateEvents.bytes()
	if err != nil {
		return err
	}
	dbOpts, err := dbCfg.openOptions(dbRoleScheduler, true)
	if err != nil {
		return err
	}

	if strings.TrimSpace(dbCfg.DatabaseURL) == "" {
		return errors.New("scheduler needs --database-url: schedulers record there who sends each alert, so that none is sent twice")
	}
	applyRuntimeMemLimit(rt.logger)

	ctx, cancel := signalContext()
	defer cancel()

	st, err := openDatabase(ctx, dbCfg.DatabaseURL, dbOpts, true, rt.logger)
	if err != nil {
		return err
	}
	defer st.Close()

	sched, err := scheduler.New(scheduler.Options{
		Name:                       sat.Name,
		Realm:                      sat.Realm,
		Address:                    sat.Advertise,
		Port:                       sat.Port,
		Token:                      rpcSec.Token,
		TLS:                        *rpcSec.TLS,
		AuthOptions:                rt.authOpts,
		Version:                    version,
		HeartbeatLeaseTTL:          *heartbeatLeaseTTL,
		Outbox:                     st,
		SuppressImpactAlerts:       true,
		MaxBrokBytes:               lateEventsBytes,
		DisableOutputMutualization: !*outputMut,
		Logger:                     rt.logger,
	})
	if err != nil {
		return err
	}
	defer sched.Close()

	return serveDaemonWithContext(
		ctx,
		sat.Listen,
		sched.Handler(),
		rt.serverTLS,
		pprofCfg,
		nil,
		sched.Run,
		func(drainCtx context.Context) {
			sched.DrainForShutdown(drainCtx, 2*time.Second)
		},
		rt.logger,
		"scheduler",
		sat.Name,
	)
}

func runPoller(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("poller", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	sat := addSatelliteFlags(fs, "poller-1", 7771)
	maxPlugins := addMaxPluginsFlag(fs)
	tags := fs.String("tags", envStr("FUSHINBAN_TAGS", ""), "comma-separated poller_tag values (empty=untagged checks, Any=all)")
	passive := fs.Bool("passive", false, "enable passive DMZ pull mode (outbound check-in to Arbiter; no inbound ports required)")
	arbiterURL := fs.String("arbiter-url", envStr("FUSHINBAN_ARBITER_URL", ""), "comma-separated Arbiter URL(s) for passive DMZ outbound check-in")
	spoolDir := fs.String("spool-dir", "", "optional local disk spool directory for check results during center link outages")
	drainTimeout := fs.Duration("drain-timeout", envDuration("FUSHINBAN_DRAIN_TIMEOUT", 0), "graceful shutdown drain timeout (0=daemon default)")
	rpcSec := addRPCSecurityFlags(fs)
	plugCfg := addPluginExecutionFlags(fs)
	querySocket := fs.String("query-socket", envStr("FUSHINBAN_QUERY_SOCKET", ""), "optional Nagios 4 Query Handler Unix socket path, where workers register to run checks")
	pprofCfg := addPprofFlags(fs)

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	noRPCListener := *passive && isDisabledListenAddr(sat.Listen)
	rt, err := initDaemonRuntime(logCfg, stdout, rpcSec, sat.Listen, noRPCListener, pprofCfg)
	if err != nil {
		return err
	}
	applyRuntimeMemLimit(rt.logger)
	warnIfUnconfinedExternalPlugins(plugCfg.AllowExternal, plugCfg.PluginDir, rt.logger, "poller")

	rOpts := []plugins.Option{plugins.WithAllowExternal(plugCfg.AllowExternal)}
	if plugCfg.PluginDir != "" {
		rOpts = append(rOpts, plugins.WithAllowedPluginDir(plugCfg.PluginDir))
	}
	if strings.TrimSpace(plugCfg.CredentialsDir) != "" {
		rOpts = append(rOpts, plugins.WithCredentialsDir(plugCfg.CredentialsDir))
	}
	if plugCfg.AllowLoopbackProbes || rpcSec.DevMode {
		p := netguard.MonitoringPolicy()
		p.AllowLoopback = true
		rOpts = append(rOpts, plugins.WithNetPolicy(p))
	}
	runner := plugins.NewHybridRunner(rOpts...)
	defer runner.Close()

	workers := queryhandler.NewWorkers(rt.logger)
	poll, err := poller.New(poller.Options{
		Name:         sat.Name,
		Realm:        sat.Realm,
		Address:      sat.Advertise,
		Port:         sat.Port,
		Passive:      *passive,
		ArbiterURLs:  splitCSV(*arbiterURL),
		SpoolDir:     *spoolDir,
		Token:        rpcSec.Token,
		TLS:          *rpcSec.TLS,
		AuthOptions:  rt.authOpts,
		Version:      version,
		MaxPlugins:   *maxPlugins,
		Tags:         splitCSV(*tags),
		DrainTimeout: *drainTimeout,
		Runner:       runner,
		Workers:      workers,
		Logger:       rt.logger,
	})
	if err != nil {
		return err
	}
	noOthers := func(context.Context) string { return "" }
	var auxListeners []managedAuxListener
	if qh := setupQueryHandlerAuxListener(*querySocket, queryhandler.New(workers.Handler(noOthers)), rt.logger); qh != nil {
		auxListeners = append(auxListeners, *qh)
	}
	ctx, cancel := signalContext()
	defer cancel()
	if noRPCListener {
		rt.logger.Info("starting passive DMZ poller without inbound RPC listener", "name", sat.Name, "arbiters", splitCSV(*arbiterURL))
		return servePassiveDaemonWithContext(ctx, pprofCfg, auxListeners, poll.Run, nil, rt.logger, "poller", sat.Name)
	}
	return serveDaemonWithContext(ctx, sat.Listen, poll.Handler(), rt.serverTLS, pprofCfg, auxListeners, poll.Run, nil, rt.logger, "poller", sat.Name)
}

func runReactionner(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("reactionner", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	sat := addSatelliteFlags(fs, "reactionner-1", 7769)
	maxAlerts := addMaxAlertsFlag(fs)
	fs.IntVar(maxAlerts, "workers", *maxAlerts, "former name of --max-alerts")
	tags := fs.String("tags", envStr("FUSHINBAN_TAGS", ""), "comma-separated reactionner_tag values (empty=untagged actions, Any=all)")
	passive := fs.Bool("passive", false, "enable passive DMZ pull mode (outbound check-in to Arbiter; no inbound ports required)")
	arbiterURL := fs.String("arbiter-url", envStr("FUSHINBAN_ARBITER_URL", ""), "comma-separated Arbiter URL(s) for passive DMZ outbound check-in")
	drainTimeout := fs.Duration("drain-timeout", envDuration("FUSHINBAN_DRAIN_TIMEOUT", 0), "graceful shutdown drain timeout (0=daemon default)")
	rpcSec := addRPCSecurityFlags(fs)
	plugCfg := addExternalProgramFlags(fs)
	notifierCfg := addNotifierFlags(fs)
	pprofCfg := addPprofFlags(fs)

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	noRPCListener := *passive && isDisabledListenAddr(sat.Listen)
	rt, err := initDaemonRuntime(logCfg, stdout, rpcSec, sat.Listen, noRPCListener, pprofCfg)
	if err != nil {
		return err
	}
	notifierPolicy, notifierConfigured, err := notifierCfg.buildPolicy()
	if err != nil {
		return err
	}
	applyRuntimeMemLimit(rt.logger)
	warnIfUnconfinedExternalPlugins(plugCfg.AllowExternal, plugCfg.PluginDir, rt.logger, "reactionner")

	nOpts := []plugins.NotifierOption{plugins.WithNotifierAllowExternal(plugCfg.AllowExternal)}
	if plugCfg.PluginDir != "" {
		nOpts = append(nOpts, plugins.WithNotifierAllowedPluginDir(plugCfg.PluginDir))
	}
	if notifierConfigured {
		nOpts = append(nOpts, plugins.WithNotifierNetPolicy(notifierPolicy))
	}
	notifier := plugins.NewMultiNotifier(rt.logger, nOpts...)
	defer notifier.Close()

	react, err := reactionner.New(reactionner.Options{
		Name:         sat.Name,
		Realm:        sat.Realm,
		Address:      sat.Advertise,
		Port:         sat.Port,
		Passive:      *passive,
		ArbiterURLs:  splitCSV(*arbiterURL),
		Token:        rpcSec.Token,
		TLS:          *rpcSec.TLS,
		AuthOptions:  rt.authOpts,
		Version:      version,
		MaxAlerts:    *maxAlerts,
		Tags:         splitCSV(*tags),
		DrainTimeout: *drainTimeout,
		Notifier:     notifier,
		Logger:       rt.logger,
	})
	if err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	if noRPCListener {
		rt.logger.Info("starting passive DMZ reactionner without inbound RPC listener", "name", sat.Name, "arbiters", splitCSV(*arbiterURL))
		return servePassiveDaemonWithContext(ctx, pprofCfg, nil, react.Run, nil, rt.logger, "reactionner", sat.Name)
	}
	return serveDaemonWithContext(ctx, sat.Listen, react.Handler(), rt.serverTLS, pprofCfg, nil, react.Run, nil, rt.logger, "reactionner", sat.Name)
}

func runReceiver(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("receiver", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	sat := addSatelliteFlags(fs, "receiver-1", 7773)
	nscaCfg := addNSCAFlags(fs)
	trapCfg := addSNMPTrapFlags(fs)
	cmdFile := fs.String("command-file", envStr("FUSHINBAN_COMMAND_FILE", ""), "optional Nagios external command file path to watch")
	checkResultPath := fs.String("check-result-path", envStr("FUSHINBAN_CHECK_RESULT_PATH", ""), "optional Nagios check_result_path spool directory to watch")
	rpcSec := addRPCSecurityFlags(fs)
	pprofCfg := addPprofFlags(fs)

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	rt, err := initDaemonRuntime(logCfg, stdout, rpcSec, sat.Listen, false, pprofCfg)
	if err != nil {
		return err
	}
	nscaAllowedCIDRs, nscaTLS, err := nscaCfg.prepareWithLogger(rt.logger)
	if err != nil {
		return err
	}
	trapOpts, err := trapCfg.prepare()
	if err != nil {
		return err
	}
	applyRuntimeMemLimit(rt.logger)

	recv, err := receiver.New(receiver.Options{
		Name:              sat.Name,
		Realm:             sat.Realm,
		Address:           sat.Advertise,
		Port:              sat.Port,
		NSCAAddr:          nscaCfg.Addr,
		NSCAPassword:      nscaCfg.Password,
		NSCAEncryption:    resolveNSCAEncryption(nscaCfg.Encryption, nscaCfg.Password),
		NSCAAllowedCIDRs:  nscaAllowedCIDRs,
		NSCATLSConfig:     nscaTLS,
		LegacyStaticXORIV: nscaCfg.LegacyStaticXORIV,
		CommandFile:       *cmdFile,
		CheckResultPath:   *checkResultPath,
		SNMPTraps:         trapOpts,
		Token:             rpcSec.Token,
		TLS:               *rpcSec.TLS,
		AuthOptions:       rt.authOpts,
		Version:           version,
		Logger:            rt.logger,
	})
	if err != nil {
		return err
	}

	ctx, cancel := signalContext()
	defer cancel()
	return serveDaemonWithContext(ctx, sat.Listen, recv.Handler(), rt.serverTLS, pprofCfg, nil, recv.Run, nil, rt.logger, "receiver", sat.Name)
}

func runBroker(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("broker", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	sat := addSatelliteFlags(fs, "broker-1", 7772)
	realmFilter := fs.Bool("broker-realm-filter", envBool("FUSHINBAN_BROKER_REALM_FILTER", false), "restrict broker ingestion to schedulers matching --realm / HostedRealms")
	arbURL := fs.String("arbiter-url", envStr("FUSHINBAN_ARBITER_URL", ""), "primary arbiter RPC URL")
	arbURLsRaw := fs.String("arbiter-urls", envStr("FUSHINBAN_ARBITER_URLS", ""), "comma-separated primary+spare arbiter RPC URLs")
	modCfg := addBrokerModuleFlags(fs)
	ingestLeaseTTL := fs.Duration("ingest-lease-ttl", envDuration("FUSHINBAN_INGEST_LEASE_TTL", 0), "distributed broker ingestion lease TTL (0=daemon default)")
	outputMut := fs.Bool("output-mutualization", envBool("FUSHINBAN_OUTPUT_MUTUALIZATION", true), "enable cross-check output mutualization codec in the database")
	dbCfg := addDBFlags(fs, true)
	memCfg := addMemoryStoreFlags(fs)
	rpcSec, apiCfg := addRPCAndAPIFlags(fs)
	retCfg := addRetentionFlags(fs)
	lsCfg := addLivestatusFlags(fs)
	notifierCfg := addNotifierFlags(fs)
	querySocket := fs.String("query-socket", envStr("FUSHINBAN_QUERY_SOCKET", ""), "optional Nagios 4 Query Handler Unix socket path (nagios.qh)")
	plugCfg := addExternalProgramFlags(fs)
	pprofCfg := addPprofFlags(fs)

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	rt, err := initDaemonRuntime(logCfg, stdout, rpcSec, sat.Listen, false, pprofCfg)
	if err != nil {
		return err
	}

	enabledModules, moduleConfigs, err := modCfg.parse()
	if err != nil {
		return err
	}
	trustedProxies, apiTLS, packReg, err := apiCfg.validateAndPrepare(rt.logger)
	if err != nil {
		return err
	}
	lsAllowedCIDRs, lsTLS, err := lsCfg.prepareWithLogger(rt.logger)
	if err != nil {
		return err
	}
	notifierPolicy, notifierConfigured, err := notifierCfg.buildPolicy()
	if err != nil {
		return err
	}
	var notifierNetPolicy *netguard.Policy
	if notifierConfigured {
		notifierNetPolicy = &notifierPolicy
	}
	if err := memCfg.validate(); err != nil {
		return err
	}
	applyRuntimeMemLimit(rt.logger)
	memOpts, memAutoScaled, err := memCfg.options(!*outputMut, memlimit.Budget())
	if err != nil {
		return err
	}

	arbURLs := splitCSV(*arbURLsRaw)
	if *arbURL == "" {
		if len(arbURLs) > 0 {
			*arbURL = arbURLs[0]
		} else {
			scheme := "http"
			if rpcSec.TLS.Enabled() {
				scheme = "https"
			}
			*arbURL = rpc.FormatBaseURLWithScheme(scheme, "arbiter", 7770)
		}
	}

	ctx, cancel := signalContext()
	defer cancel()

	st, err := openStoreWithCodecOption(ctx, *dbCfg, memOpts, memAutoScaled, dbRoleBroker, true, !*outputMut, rt.logger)
	if err != nil {
		return err
	}
	defer st.Close()

	retPolicy := retCfg.PolicyForStore(strings.TrimSpace(dbCfg.DatabaseURL) != "")
	brk, err := broker.New(broker.Options{
		Name:                 sat.Name,
		Realm:                sat.Realm,
		RealmFilterEnabled:   *realmFilter,
		Address:              sat.Advertise,
		Port:                 sat.Port,
		ArbiterURL:           *arbURL,
		ArbiterURLs:          arbURLs,
		IngestLeaseTTL:       *ingestLeaseTTL,
		EnabledModules:       enabledModules,
		ModuleConfigs:        moduleConfigs,
		AllowExternalPlugins: plugCfg.AllowExternal,
		AllowedPluginDir:     plugCfg.PluginDir,
		DiscoveryPolicy:      apiCfg.discoveryPolicy(),
		QuerySocketServed:    strings.TrimSpace(*querySocket) != "",
		RetentionPolicy:      retPolicy,
		RetentionInterval:    retCfg.Interval,
		Token:                rpcSec.Token,
		TLS:                  *rpcSec.TLS,
		AuthOptions:          rt.authOpts,
		Version:              version,
		Store:                st,
		Logger:               rt.logger,
	})
	if err != nil {
		return err
	}

	apiSrv := apiCfg.buildServer(brk, st, trustedProxies, packReg, retPolicy, notifierNetPolicy, rt.logger)
	defer apiSrv.Close()
	if err := apiCfg.seedAdmin(ctx, apiSrv, st, rt.logger); err != nil {
		return err
	}

	var cleanupListeners []net.Listener
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			for _, ln := range cleanupListeners {
				_ = ln.Close()
			}
		}
	}()

	rpcLn, err := listenTCP(ctx, sat.Listen)
	if err != nil {
		return fmt.Errorf("listen broker RPC %s: %w", sat.Listen, err)
	}
	cleanupListeners = append(cleanupListeners, rpcLn)

	apiLn, err := listenTCP(ctx, apiCfg.Addr)
	if err != nil {
		return fmt.Errorf("listen broker API %s: %w", apiCfg.Addr, err)
	}
	cleanupListeners = append(cleanupListeners, apiLn)

	var auxListeners []managedAuxListener
	lsStore := brk.LivestatusStore()
	lsCmdExec := brk.LivestatusCommandExecutor()
	if lsLn, lsAux, err := setupLivestatusAuxListener(ctx, lsCfg, lsAllowedCIDRs, lsTLS, lsStore, lsCmdExec, rt.logger); err != nil {
		return err
	} else if lsAux != nil {
		cleanupListeners = append(cleanupListeners, lsLn)
		auxListeners = append(auxListeners, *lsAux)
	}
	if lsUnixAux := setupLivestatusUnixAuxListener(lsCfg, lsStore, lsCmdExec, rt.logger); lsUnixAux != nil {
		auxListeners = append(auxListeners, *lsUnixAux)
	}
	if qhAux := setupQueryHandlerAuxListener(*querySocket, broker.NewQueryHandler(brk, nil), rt.logger); qhAux != nil {
		auxListeners = append(auxListeners, *qhAux)
	}

	rpcSrv := newRPCServer(sat.Listen, brk.Handler(), rt.serverTLS)
	httpSrv := newHTTPServer(apiCfg.Addr, apiSrv.Handler(), apiTLS)
	httpServers := []managedHTTPServer{
		{
			srv: rpcSrv,
			ln:  rpcLn,
			onListen: func() {
				rt.logger.Info("broker RPC listening", "addr", sat.Listen, "tls", rt.serverTLS != nil)
			},
		},
		{
			srv: httpSrv,
			ln:  apiLn,
			onListen: func() {
				rt.logger.Info("broker HTTP API listening", "addr", apiCfg.Addr, "tls", apiTLS != nil)
			},
		},
	}
	if pprofSrv, err := setupPprofServer(ctx, pprofCfg, rt.logger); err != nil {
		return err
	} else if pprofSrv != nil {
		cleanupListeners = append(cleanupListeners, pprofSrv.ln)
		httpServers = append(httpServers, *pprofSrv)
	}
	cleanupOnErr = false

	return runOrderedLifecycle(
		ctx,
		httpServers,
		auxListeners,
		brk.Run,
		func(drainCtx context.Context) {
			if drainErr := brk.DrainForShutdown(drainCtx, 2*time.Second); drainErr != nil && !errors.Is(drainErr, context.Canceled) {
				rt.logger.Warn("broker shutdown drain did not complete cleanly", "err", drainErr)
			}
		},
		defaultShutdownTimeout,
	)
}
