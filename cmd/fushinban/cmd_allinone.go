// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/cepalle/fushinban/internal/daemon/broker"
	"github.com/cepalle/fushinban/internal/daemon/cluster"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/queryhandler"
)

func runAllInOne(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("all-in-one", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	cfgDir := fs.String("config-dir", envStr("FUSHINBAN_CONFIG_DIR", "./configs/demo"), "config directory")
	stateDir := fs.String("state-dir", envStr("FUSHINBAN_STATE_DIR", ""), "directory recording the alerts sent while the database is unreachable (default <config-dir>/.fushinban)")
	dbCfg := addDBFlags(fs, true)
	memCfg := addMemoryStoreFlags(fs)
	rpcSec, apiCfg := addRPCAndAPIFlags(fs)
	arbURLsRaw := fs.String("arbiter-urls", envStr("FUSHINBAN_ARBITER_URLS", ""), "comma-separated primary+spare arbiter RPC URLs")
	modCfg := addBrokerModuleFlags(fs)
	readOnlyCfg := fs.Bool("read-only-config", envBool("FUSHINBAN_READ_ONLY_CONFIG", false), "reject runtime config writes (GitOps / read-only ConfigMap mode)")
	lsCfg := addLivestatusFlags(fs)
	nscaCfg := addNSCAFlags(fs)
	trapCfg := addSNMPTrapFlags(fs)
	notifierCfg := addNotifierFlags(fs)
	cmdFile := fs.String("command-file", envStr("FUSHINBAN_COMMAND_FILE", ""), "optional Nagios external command file path to watch")
	checkResultPath := fs.String("check-result-path", envStr("FUSHINBAN_CHECK_RESULT_PATH", ""), "optional Nagios check_result_path spool directory to watch")
	querySocket := fs.String("query-socket", envStr("FUSHINBAN_QUERY_SOCKET", ""), "optional Nagios 4 Query Handler Unix socket path (nagios.qh)")
	nagiosFiles := addNagiosFilesFlag(fs)
	rpcBase := fs.Int("rpc-base-port", envInt("FUSHINBAN_RPC_BASE_PORT", 17770), "base loopback RPC port (0=ephemeral)")
	retCfg := addRetentionFlags(fs)
	maxPlugins := addMaxPluginsFlag(fs)
	maxAlerts := addMaxAlertsFlag(fs)
	lateEvents := addLateEventsFlag(fs)
	pollerTags := fs.String("poller-tags", envStr("FUSHINBAN_POLLER_TAGS", ""), "comma-separated poller_tag values for the embedded poller")
	reactionnerTags := fs.String("reactionner-tags", envStr("FUSHINBAN_REACTIONNER_TAGS", ""), "comma-separated reactionner_tag values for the embedded reactionner")
	plugCfg := addPluginExecutionFlags(fs)
	pprofCfg := addPprofFlags(fs)
	outputMut := fs.Bool("output-mutualization", envBool("FUSHINBAN_OUTPUT_MUTUALIZATION", true), "enable cross-check output mutualization and Zstd sidecars")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	logger, err := buildLogger(logCfg.Format, logCfg.Level, stdout)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)
	apiCfg.findCGIConfig(*cfgDir)

	enabledModules, moduleConfigs, err := modCfg.parse()
	if err != nil {
		return err
	}

	authOpts, err := rpcSec.buildAuthOptions()
	if err != nil {
		return err
	}
	trustedProxies, apiTLS, packReg, err := apiCfg.validateAndPrepare(logger)
	if err != nil {
		return err
	}
	lsAllowedCIDRs, lsTLS, err := lsCfg.prepareWithLogger(logger)
	if err != nil {
		return err
	}
	nscaAllowedCIDRs, nscaTLS, err := nscaCfg.prepareWithLogger(logger)
	if err != nil {
		return err
	}
	notifierPolicy, notifierConfigured, err := notifierCfg.buildPolicy()
	if err != nil {
		return err
	}
	if _, err := dbCfg.openOptions(dbRoleAllInOne, !*outputMut); err != nil {
		return err
	}
	if err := memCfg.validate(); err != nil {
		return err
	}
	if err := pprofCfg.validate(rpcSec.DevMode, logger); err != nil {
		return err
	}
	lateEventsBytes, err := lateEvents.bytes()
	if err != nil {
		return err
	}
	applyRuntimeMemLimit(logger)
	memOpts, memAutoScaled, err := memCfg.options(!*outputMut, memlimit.Budget())
	if err != nil {
		return err
	}
	var notifierNetPolicy *netguard.Policy
	if notifierConfigured {
		notifierNetPolicy = &notifierPolicy
	}
	warnIfUnconfinedExternalPlugins(plugCfg.AllowExternal, plugCfg.PluginDir, logger, "all-in-one")

	ctx, cancel := signalContext()
	defer cancel()

	st, err := openStoreWithCodecOption(ctx, *dbCfg, memOpts, memAutoScaled, dbRoleAllInOne, false, !*outputMut, logger)
	if err != nil {
		return err
	}
	defer st.Close()

	retPolicy := retCfg.PolicyForStore(strings.TrimSpace(dbCfg.DatabaseURL) != "")
	trapOpts, err := trapCfg.prepare()
	if err != nil {
		return err
	}
	nscaEnc := resolveNSCAEncryption(nscaCfg.Encryption, nscaCfg.Password)
	workers := queryhandler.NewWorkers(logger)
	aio, err := cluster.NewAllInOne(cluster.AllInOneOptions{
		ConfigDir:                  *cfgDir,
		StateDir:                   *stateDir,
		Token:                      rpcSec.Token,
		TLS:                        *rpcSec.TLS,
		AuthOptions:                authOpts,
		LivestatusAddr:             lsCfg.Addr,
		LivestatusRole:             lsCfg.Role,
		LivestatusSocket:           lsCfg.SocketPath,
		LivestatusAllowedCIDRs:     lsAllowedCIDRs,
		LivestatusTLSConfig:        lsTLS,
		NSCAAddr:                   nscaCfg.Addr,
		NSCAPassword:               nscaCfg.Password,
		NSCAEncryption:             nscaEnc,
		NSCAAllowedCIDRs:           nscaAllowedCIDRs,
		NSCATLSConfig:              nscaTLS,
		NSCAAllowInsecure:          nscaCfg.AllowInsecureNSCA,
		NSCALegacyStaticXORIV:      nscaCfg.LegacyStaticXORIV,
		SNMPTraps:                  trapOpts,
		CommandFile:                *cmdFile,
		CheckResultPath:            *checkResultPath,
		NagiosFiles:                *nagiosFiles,
		Stop:                       cancel,
		Workers:                    workers,
		QuerySocketServed:          strings.TrimSpace(*querySocket) != "",
		ArbiterURLs:                splitCSV(*arbURLsRaw),
		EnabledModules:             enabledModules,
		ModuleConfigs:              moduleConfigs,
		ReadOnlyConfig:             *readOnlyCfg,
		RetentionPolicy:            retPolicy,
		RetentionInterval:          retCfg.Interval,
		Version:                    version,
		RPCBasePort:                *rpcBase,
		MaxPlugins:                 *maxPlugins,
		MaxAlerts:                  *maxAlerts,
		LateEventsBytes:            lateEventsBytes,
		PollerTags:                 splitCSV(*pollerTags),
		ReactionnerTags:            splitCSV(*reactionnerTags),
		AllowExternalPlugins:       plugCfg.AllowExternal,
		DiscoveryPolicy:            apiCfg.discoveryPolicy(),
		AllowedPluginDir:           plugCfg.PluginDir,
		CredentialsDir:             plugCfg.CredentialsDir,
		AllowLoopbackProbes:        plugCfg.AllowLoopbackProbes || rpcSec.DevMode,
		NotifierNetPolicy:          notifierNetPolicy,
		SuppressImpactAlerts:       true,
		DisableOutputMutualization: !*outputMut,
		Store:                      st,
		Logger:                     logger,
	})
	if err != nil {
		return err
	}
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.WithoutCancel(ctx), defaultShutdownTimeout)
		defer shutdownCancel()
		aio.ReleaseSingletonLease(shutdownCtx)
		aio.Close() //nolint:contextcheck // singleton lease already released above with shutdownCtx; Close releases local resources
	}()

	apiSrv := apiCfg.buildServer(aio.Broker, st, trustedProxies, packReg, retPolicy, logger)
	defer apiSrv.Close()
	if err := apiCfg.seedAdmin(ctx, apiSrv, st, logger); err != nil {
		return err
	}

	apiLn, err := listenTCP(ctx, apiCfg.Addr)
	if err != nil {
		return fmt.Errorf("listen API %s: %w", apiCfg.Addr, err)
	}
	httpSrv := newHTTPServer(apiCfg.Addr, apiSrv.Handler(), apiTLS)
	httpServers := []managedHTTPServer{{
		srv: httpSrv,
		ln:  apiLn,
		onListen: func() {
			logger.Info("Fushinban all-in-one HTTP API listening",
				"addr", apiCfg.Addr,
				"tls", apiTLS != nil,
				"config_dir", *cfgDir,
				"livestatus_addr", aio.LivestatusAddr(),
				"nsca_addr", nscaCfg.Addr,
				"nsca_tls", nscaTLS != nil,
			)
		},
	}}
	if pprofSrv, err := setupPprofServer(ctx, pprofCfg, logger); err != nil {
		_ = apiLn.Close()
		return err
	} else if pprofSrv != nil {
		httpServers = append(httpServers, *pprofSrv)
	}

	var auxListeners []managedAuxListener
	if qhAux := setupQueryHandlerAuxListener(*querySocket, broker.NewQueryHandler(aio.Broker, workers), logger); qhAux != nil {
		auxListeners = append(auxListeners, *qhAux)
	}

	return runOrderedLifecycle(
		ctx,
		httpServers,
		auxListeners,
		func(runCtx context.Context) error {
			stopSIGHUP := startSIGHUPReloader(runCtx, logger, func(rCtx context.Context) (string, error) {
				resp, rErr := aio.Arbiter.Reload(rCtx)
				return resp.Message, rErr
			})
			defer stopSIGHUP()
			return aio.Run(runCtx)
		},
		nil,
		defaultShutdownTimeout,
	)
}
