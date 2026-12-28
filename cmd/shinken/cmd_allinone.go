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
	"github.com/cepalle/shinken-go/internal/livestatus"
)

func runAllInOne(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("all-in-one", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", "./configs/demo"), "config directory")
	dbCfg := addDBFlags(fs, true)
	apiCfg := addAPIFlags(fs)
	arbURLsRaw := fs.String("arbiter-urls", envStr("SHINKEN_ARBITER_URLS", ""), "comma-separated primary+spare arbiter RPC URLs")
	modulesRaw := fs.String("modules", envStr("SHINKEN_BROKER_MODULES", ""), "comma-separated BrokerModule names to enable")
	lsCfg := addLivestatusFlags(fs)
	nscaCfg := addNSCAFlags(fs)
	cmdFile := fs.String("command-file", envStr("SHINKEN_COMMAND_FILE", ""), "optional Nagios external command file path to watch")
	rpcBase := fs.Int("rpc-base-port", envInt("SHINKEN_RPC_BASE_PORT", 17770), "base loopback RPC port (0=ephemeral)")
	rpcSec := addRPCTokenAndTLSFlags(fs)
	retCfg := addRetentionFlags(fs)
	workers := fs.Int("workers", envInt("SHINKEN_POLLER_WORKERS", 16), "poller worker count")
	allowExt := fs.Bool("allow-external-plugins", envBool("SHINKEN_ALLOW_EXTERNAL_PLUGINS", false), "allow external plugin binaries")
	pluginDir := fs.String("plugin-dir", envStr("SHINKEN_PLUGIN_DIR", ""), "allowed external plugin directory")
	allowLoopbackProbes := fs.Bool("allow-loopback-probes", envBool("SHINKEN_ALLOW_LOOPBACK_PROBES", false), "allow built-in checks to probe loopback addresses (auto-enabled with --dev-mode)")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}
	rpcSec.DevMode = apiCfg.DevMode
	rpcSec.AllowInsecureRPC = apiCfg.AllowInsecureRPC

	logger, err := buildLogger(logCfg.Format, logCfg.Level, stdout)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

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
	nscaTLS, err := nscaCfg.prepareTLS()
	if err != nil {
		return err
	}

	ctx, cancel := signalContext()
	defer cancel()

	st, err := openStoreWithOptions(ctx, *dbCfg, logger)
	if err != nil {
		return err
	}
	defer st.Close()

	aio, err := cluster.NewAllInOne(cluster.AllInOneOptions{
		ConfigDir:            *cfgDir,
		Token:                rpcSec.Token,
		TLS:                  *rpcSec.TLS,
		AuthOptions:          authOpts,
		LivestatusAddr:       "", // managed below via livestatus.NewTCPServer with AllowedCIDRs & optional TLS
		NSCAAddr:             nscaCfg.Addr,
		NSCAPassword:         nscaCfg.Password,
		NSCAEncryption:       resolveNSCAEncryption(nscaCfg.Encryption, nscaCfg.Password),
		NSCATLSConfig:        nscaTLS,
		CommandFile:          *cmdFile,
		ArbiterURLs:          splitCSV(*arbURLsRaw),
		EnabledModules:       splitCSV(*modulesRaw),
		RetentionPolicy:      retCfg.Policy(),
		RetentionInterval:    retCfg.Interval,
		Version:              version,
		RPCBasePort:          *rpcBase,
		Workers:              *workers,
		AllowExternalPlugins: *allowExt,
		AllowedPluginDir:     *pluginDir,
		AllowLoopbackProbes:  *allowLoopbackProbes || apiCfg.DevMode,
		SuppressImpactAlerts: true,
		Outbox:               wrapOutbox(st),
		Store:                st,
		Logger:               logger,
	})
	if err != nil {
		return err
	}

	apiSrv := apiCfg.buildServer(aio.Broker, st, trustedProxies, packReg, logger)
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
	if strings.TrimSpace(lsCfg.Addr) != "" {
		lsLn, err := listenTCP(ctx, lsCfg.Addr)
		if err != nil {
			return fmt.Errorf("listen livestatus %s: %w", lsCfg.Addr, err)
		}
		cleanupListeners = append(cleanupListeners, lsLn)
		lsSrv := livestatus.NewTCPServer(livestatus.TCPServerOptions{
			ListenAddr:   lsCfg.Addr,
			Store:        st,
			Logger:       logger,
			TLSConfig:    lsTLS,
			AllowedCIDRs: lsAllowedCIDRs,
		})
		auxListeners = append(auxListeners, managedAuxListener{
			run: func(auxCtx context.Context) error {
				return lsSrv.Serve(auxCtx, lsLn)
			},
		})
	}

	httpSrv := newHTTPServer(apiCfg.Addr, apiSrv.Handler(), apiTLS, true)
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
