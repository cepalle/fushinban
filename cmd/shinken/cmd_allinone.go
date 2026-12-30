// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"

	"github.com/cepalle/shinken-go/internal/daemon/cluster"
	"github.com/cepalle/shinken-go/internal/netguard"
	"github.com/cepalle/shinken-go/internal/nsca"
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func runAllInOne(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("all-in-one", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", "./configs/demo"), "config directory")
	stateDir := fs.String("state-dir", envStr("SHINKEN_STATE_DIR", ""), "directory recording the alerts sent while the database is unreachable (default <config-dir>/.shinken)")
	dbCfg := addDBFlags(fs, true)
	apiCfg := addAPIFlags(fs)
	arbURLsRaw := fs.String("arbiter-urls", envStr("SHINKEN_ARBITER_URLS", ""), "comma-separated primary+spare arbiter RPC URLs")
	modCfg := addBrokerModuleFlags(fs)
	readOnlyCfg := fs.Bool("read-only-config", envBool("SHINKEN_READ_ONLY_CONFIG", false), "reject runtime config writes (GitOps / read-only ConfigMap mode)")
	lsCfg := addLivestatusFlags(fs)
	nscaCfg := addNSCAFlags(fs)
	notifierCfg := addNotifierFlags(fs)
	cmdFile := fs.String("command-file", envStr("SHINKEN_COMMAND_FILE", ""), "optional Nagios external command file path to watch")
	rpcBase := fs.Int("rpc-base-port", envInt("SHINKEN_RPC_BASE_PORT", 17770), "base loopback RPC port (0=ephemeral)")
	rpcSec := addRPCTokenAndTLSFlags(fs)
	retCfg := addRetentionFlags(fs)
	workers := fs.Int("workers", envInt("SHINKEN_POLLER_WORKERS", 16), "poller worker count")
	allowExt := fs.Bool("allow-external-plugins", envBool("SHINKEN_ALLOW_EXTERNAL_PLUGINS", false), "allow external plugin binaries")
	pluginDir := fs.String("plugin-dir", envStr("SHINKEN_PLUGIN_DIR", ""), "allowed external plugin directory")
	allowLoopbackProbes := fs.Bool("allow-loopback-probes", envBool("SHINKEN_ALLOW_LOOPBACK_PROBES", false), "allow built-in checks to probe loopback addresses (auto-enabled with --dev-mode)")
	outputMut := fs.Bool("output-mutualization", envBool("SHINKEN_OUTPUT_MUTUALIZATION", true), "enable cross-check output mutualization and Zstd sidecars")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}
	rpcSec.DevMode = apiCfg.DevMode
	rpcSec.AllowInsecureRPC = apiCfg.AllowInsecureRPC
	apiCfg.MetricsToken = rpcSec.MetricsToken

	logger, err := buildLogger(logCfg.Format, logCfg.Level, stdout)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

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
	var notifierNetPolicy *netguard.Policy
	if notifierConfigured {
		notifierNetPolicy = &notifierPolicy
	}
	warnIfUnconfinedExternalPlugins(*allowExt, *pluginDir, logger, "all-in-one")

	ctx, cancel := signalContext()
	defer cancel()

	st, err := openStoreWithCodecOption(ctx, *dbCfg, !*outputMut, logger)
	if err != nil {
		return err
	}
	defer st.Close()

	nscaEnc := resolveNSCAEncryption(nscaCfg.Encryption, nscaCfg.Password)
	aio, err := cluster.NewAllInOne(cluster.AllInOneOptions{
		ConfigDir:                  *cfgDir,
		StateDir:                   *stateDir,
		Token:                      rpcSec.Token,
		TLS:                        *rpcSec.TLS,
		AuthOptions:                authOpts,
		LivestatusAddr:             "", // managed below via livestatus.NewTCPServer with AllowedCIDRs & optional TLS
		NSCAAddr:                   "", // managed below via nsca.NewServer with AllowedCIDRs & optional TLS/mTLS
		NSCAPassword:               nscaCfg.Password,
		NSCAEncryption:             nscaEnc,
		NSCATLSConfig:              nscaTLS,
		CommandFile:                *cmdFile,
		ArbiterURLs:                splitCSV(*arbURLsRaw),
		EnabledModules:             enabledModules,
		ModuleConfigs:              moduleConfigs,
		ReadOnlyConfig:             *readOnlyCfg,
		RetentionPolicy:            retCfg.Policy(),
		RetentionInterval:          retCfg.Interval,
		Version:                    version,
		RPCBasePort:                *rpcBase,
		Workers:                    *workers,
		AllowExternalPlugins:       *allowExt,
		AllowedPluginDir:           *pluginDir,
		AllowLoopbackProbes:        *allowLoopbackProbes || apiCfg.DevMode,
		NotifierNetPolicy:          notifierNetPolicy,
		SuppressImpactAlerts:       true,
		DisableOutputMutualization: !*outputMut,
		Store:                      st,
		Logger:                     logger,
	})
	if err != nil {
		return err
	}

	apiSrv := apiCfg.buildServer(aio.Broker, st, trustedProxies, packReg, logger)
	defer apiSrv.Close()
	if err := apiCfg.seedAdmin(ctx, apiSrv, st, logger); err != nil {
		return err
	}

	apiLn, err := listenTCP(ctx, apiCfg.Addr)
	if err != nil {
		return fmt.Errorf("listen API %s: %w", apiCfg.Addr, err)
	}
	cleanupListeners := []net.Listener{apiLn}
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			for _, ln := range cleanupListeners {
				_ = ln.Close()
			}
		}
	}()

	var auxListeners []managedAuxListener
	if lsLn, lsAux, err := setupLivestatusAuxListener(ctx, lsCfg, lsAllowedCIDRs, lsTLS, st, logger); err != nil {
		return err
	} else if lsAux != nil {
		cleanupListeners = append(cleanupListeners, lsLn)
		auxListeners = append(auxListeners, *lsAux)
	}
	if strings.TrimSpace(nscaCfg.Addr) != "" {
		nscaLn, err := listenTCP(ctx, nscaCfg.Addr)
		if err != nil {
			return fmt.Errorf("listen NSCA %s: %w", nscaCfg.Addr, err)
		}
		cleanupListeners = append(cleanupListeners, nscaLn)
		nscaSrv := nsca.NewServer(nsca.Options{
			ListenAddr:   nscaCfg.Addr,
			Password:     nscaCfg.Password,
			Encryption:   nscaEnc,
			AllowedCIDRs: nscaAllowedCIDRs,
			TLSConfig:    nscaTLS,
			Logger:       logger,
			OnCheck: func(checkCtx context.Context, pkt nsca.Packet) error {
				output, _, perfRaw, _ := perfdata.SplitOutput(pkt.PluginOutput)
				return aio.Receiver.SubmitPassive(checkCtx, rpc.PassiveCheckRequest{
					HostName:    pkt.HostName,
					ServiceDesc: pkt.ServiceDesc,
					ExitCode:    pkt.ReturnCode,
					Output:      output,
					PerfdataRaw: perfRaw,
					Author:      "nsca",
				})
			},
		})
		auxListeners = append(auxListeners, managedAuxListener{
			run: func(auxCtx context.Context) error {
				logger.Info("Shinken all-in-one NSCA v3 listener started", "addr", nscaLn.Addr().String(), "encryption", nscaEnc, "tls", nscaTLS != nil)
				return nscaSrv.Serve(auxCtx, nscaLn)
			},
		})
	}

	httpSrv := newHTTPServer(apiCfg.Addr, apiSrv.Handler(), apiTLS)
	cleanupOnErr = false

	return runOrderedLifecycle(
		ctx,
		[]managedHTTPServer{{
			srv: httpSrv,
			ln:  apiLn,
			onListen: func() {
				logger.Info("Shinken all-in-one HTTP API listening",
					"addr", apiCfg.Addr,
					"tls", apiTLS != nil,
					"config_dir", *cfgDir,
					"livestatus_addr", lsCfg.Addr,
					"nsca_addr", nscaCfg.Addr,
					"nsca_tls", nscaTLS != nil,
				)
			},
		}},
		auxListeners,
		aio.Run,
		defaultShutdownTimeout,
	)
}
