// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"
	_ "time/tzdata" // use_timezone means the same on every machine, whatever is installed there

	"github.com/cepalle/fushinban/internal/formername"
)

// version is injected at build time via -ldflags "-X main.version=...".
var version = "dev"

const (
	defaultShutdownTimeout = 5 * time.Second
	defaultAdminPassword   = "fushinban-admin" // #nosec G101 -- published, and refused outside dev mode
	defaultLivestatusAddr  = "127.0.0.1:6557"
)

type usageError struct {
	err error
}

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

func newUsageError(format string, args ...any) error {
	return usageError{err: fmt.Errorf(format, args...)}
}

func main() {
	if err := formername.CheckEnv(slog.Default()); err != nil {
		slog.Default().Error("fatal error", "err", err)
		os.Exit(1)
	}
	args := calledAs(os.Args[0], os.Args[1:])
	if handled, err := runAsWindowsServiceIfNeeded(args, os.Stdout, os.Stderr); handled {
		if err != nil {
			slog.Default().Error("service fatal error", "err", err)
			os.Exit(1)
		}
		return
	}
	if err := run(args, os.Stdout, os.Stderr); err != nil {
		if _, ok := errors.AsType[usageError](err); ok {
			os.Exit(2)
		}
		slog.Default().Error("fatal error", "err", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	if len(args) > 0 && (args[0] == "-v" || args[0] == "--verify-config") {
		return runCheckConfig(args[1:], stdout, stderr)
	}

	globalFS := newFlagSet("fushinban", stderr)
	globalFS.Usage = func() { printUsage(stderr) }
	logDefaults := addLogFlags(globalFS, envStr("FUSHINBAN_LOG_FORMAT", "text"), envStr("FUSHINBAN_LOG_LEVEL", "info"))
	if err := globalFS.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return usageError{err: err}
	}

	rest := globalFS.Args()
	if len(rest) == 0 {
		printUsage(stderr)
		return newUsageError("missing subcommand")
	}

	sub := rest[0]
	subArgs := rest[1:]

	switch sub {
	case "all-in-one":
		return runAllInOne(subArgs, *logDefaults, stdout, stderr)
	case "arbiter":
		return runArbiter(subArgs, *logDefaults, stdout, stderr)
	case "scheduler":
		return runScheduler(subArgs, *logDefaults, stdout, stderr)
	case "poller":
		return runPoller(subArgs, *logDefaults, stdout, stderr)
	case "reactionner":
		return runReactionner(subArgs, *logDefaults, stdout, stderr)
	case "receiver":
		return runReceiver(subArgs, *logDefaults, stdout, stderr)
	case "broker":
		return runBroker(subArgs, *logDefaults, stdout, stderr)
	case "check-config":
		return runCheckConfig(subArgs, stdout, stderr)
	case "objects-cache":
		return runObjectsCache(subArgs, stdout, stderr)
	case "status-dat":
		return runStatusDat(subArgs, stdout, stderr)
	case "nagios":
		return runNagios(subArgs, *logDefaults, stdout, stderr)
	case "nagiostats":
		return runNagiostats(subArgs, stdout, stderr)
	case "migrate-config":
		return runMigrateConfig(subArgs, stdout, stderr)
	case "import-legacy-data":
		return runImportLegacyData(subArgs, *logDefaults, stdout, stderr)
	case "discover":
		return runDiscover(subArgs, stdout, stderr)
	case "packs":
		return runPacks(subArgs, stdout, stderr)
	case "migrate":
		return runMigrate(subArgs, *logDefaults, stdout, stderr)
	case "db-copy":
		return runDBCopy(subArgs, *logDefaults, stdout, stderr)
	case "db-encrypt":
		return runDBEncrypt(subArgs, *logDefaults, stdout, stderr)
	case "version":
		return runVersion(subArgs, stdout, stderr)
	case "help":
		if len(subArgs) > 0 {
			err := newUsageError("unexpected positional argument(s) for help: %s", strings.Join(subArgs, " "))
			fmt.Fprintln(stderr, err)
			return err
		}
		printUsage(stdout)
		return nil
	default:
		err := newUsageError("unknown subcommand %q", sub)
		fmt.Fprintf(stderr, "%v\n\n", err)
		printUsage(stderr)
		return err
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `fushinban — Distributed monitoring framework (clean-room Go rewrite)

Usage:
  fushinban [--log-format text|json] [--log-level debug|info|warn|error] <subcommand> [flags]

Subcommands:
  all-in-one         Run all 6 daemons + HTTP API + TCP Livestatus in one process (real loopback RPC)
  arbiter            Run Arbiter daemon (config compiler, dispatch, failover, hot reload)
  scheduler          Run Scheduler daemon (scheduling queues, FSM, bp_rule, impact graph)
  poller             Run Poller daemon (runs the checks)
  reactionner        Run Reactionner daemon (alert notification & event handler dispatcher)
  receiver           Run Receiver daemon (passive check & command ingestion)
  broker             Run Broker daemon (brok persistence, SSE stream, HTTP API, TCP Livestatus)
  check-config       Validate Nagios/Shinken configuration directory and print summary (-s for scheduling stats)
  objects-cache      Compile configuration and write Nagios 4 objects.cache file
  status-dat         Print instructions for enabling the Broker status-dat module
  migrate-config     Auto-convert legacy Shinken 2.x / Nagios 3/4 .cfg directory into canonical Fushinban config
  import-legacy-data Import legacy retention.dat/status.dat, nagios.log archives, and perfdata logs into the database
  discover           Scan network targets for open services and generate Nagios/Shinken .cfg
  packs              List or install built-in monitoring packs into a config directory
  migrate            Create or update the tables of the database
  db-copy            Copy data between any two supported databases (e.g. SQLite -> PostgreSQL)
  db-encrypt         Encrypt existing plaintext rows or rotate database encryption keys in place
  version            Print version

Programs of Nagios, also run through a link that has their name:
  nagios             Same arguments: [-v] [-s] [-p] [-d] <nagios.cfg>
  nagiostats         Same arguments: [-c <nagios.cfg>] [-s <status.dat>] [-m -d <variables>]

Nagios 4 CLI aliases:
  -v, --verify-config [flags]  Alias for check-config`)
}

func signalContext() (context.Context, context.CancelFunc) {
	return serviceStopContext()
}
