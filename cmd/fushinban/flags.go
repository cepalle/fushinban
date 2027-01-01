// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/daemon/reactionner"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/packs"
)

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func parseFlagsNoPositional(fs *flag.FlagSet, args []string, stderr io.Writer) (helpShown bool, err error) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return true, nil
		}
		return false, usageError{err: err}
	}
	if fs.NArg() > 0 {
		err := newUsageError("unexpected positional argument(s) for %s: %s", fs.Name(), strings.Join(fs.Args(), " "))
		fmt.Fprintln(stderr, err)
		return false, err
	}
	return false, nil
}

func writePrettyJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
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

func envInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		n, err := strconv.Atoi(v)
		if err == nil {
			return n
		}
		slog.Warn("invalid integer environment variable; using default", "key", key, "value", v, "default", fallback, "err", err)
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		switch strings.ToLower(v) {
		case "yes", "on":
			return true
		case "no", "off":
			return false
		}
		b, err := strconv.ParseBool(v)
		if err == nil {
			return b
		}
		slog.Warn("invalid boolean environment variable; using default", "key", key, "value", v, "default", fallback, "err", err)
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		d, err := time.ParseDuration(v)
		if err == nil {
			return d
		}
		slog.Warn("invalid duration environment variable; using default", "key", key, "value", v, "default", fallback, "err", err)
	}
	return fallback
}

func envFloat(key string, fallback float64) float64 {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
		slog.Warn("invalid float environment variable; using default", "key", key, "value", v, "default", fallback, "err", err)
	}
	return fallback
}

func applyRuntimeMemLimit(logger *slog.Logger) {
	memlimit.Apply(memlimit.Config{
		Auto:   envBool("FUSHINBAN_AUTO_MEMLIMIT", true),
		Ratio:  envFloat("FUSHINBAN_MEMLIMIT_RATIO", 0),
		Logger: logger,
	})
	logger.Info("default limits follow this machine", "memory_mib", memlimit.Budget()>>20, "processors", runtime.GOMAXPROCS(0))
}

// addMaxPluginsFlag also accepts the former name of the option, so that an upgrade keeps the value.
func addMaxPluginsFlag(fs *flag.FlagSet) *int {
	most := fs.Int("max-plugins", envInt("FUSHINBAN_MAX_PLUGINS", envInt("FUSHINBAN_POLLER_WORKERS", 0)), "external plugins run at the same time (0=from the processors and the memory)")
	fs.IntVar(most, "workers", *most, "former name of --max-plugins")
	return most
}

func addMaxAlertsFlag(fs *flag.FlagSet) *int {
	return fs.Int("max-alerts", envInt("FUSHINBAN_MAX_ALERTS", envInt("FUSHINBAN_REACTIONNER_WORKERS", reactionner.DefaultMaxAlerts)), "alerts sent at the same time")
}

type lateEventsFlag struct{ mib int }

func addLateEventsFlag(fs *flag.FlagSet) *lateEventsFlag {
	f := &lateEventsFlag{}
	fs.IntVar(&f.mib, "late-events-memory", envInt("FUSHINBAN_LATE_EVENTS_MEMORY", 0), "memory for the results that wait for a late broker or database, in MiB (0=a quarter of what the process may use)")
	return f
}

func (f *lateEventsFlag) bytes() (int64, error) {
	if f.mib < 0 {
		return 0, fmt.Errorf("invalid --late-events-memory %d: must be >= 0", f.mib)
	}
	return int64(f.mib) << 20, nil
}

type pprofFlags struct {
	Addr               string
	AllowInsecurePprof bool
}

func addPprofFlags(fs *flag.FlagSet) *pprofFlags {
	cfg := &pprofFlags{}
	fs.StringVar(&cfg.Addr, "pprof-addr", envStr("FUSHINBAN_PPROF_ADDR", ""), "opt-in Go pprof HTTP listen address (empty disables; loopback-only unless --allow-insecure-pprof or --dev-mode)")
	fs.BoolVar(&cfg.AllowInsecurePprof, "allow-insecure-pprof", envBool("FUSHINBAN_ALLOW_INSECURE_PPROF", false), "allow opt-in pprof HTTP server on non-loopback addresses (unsafe in production)")
	return cfg
}

func (c *pprofFlags) validate(devMode bool, logger *slog.Logger) error {
	if c == nil || strings.TrimSpace(c.Addr) == "" {
		return nil
	}
	if netguard.IsLoopbackListenAddr(c.Addr) {
		return nil
	}
	if c.AllowInsecurePprof || devMode {
		if logger != nil {
			logger.Warn("starting opt-in pprof HTTP server on non-loopback address (explicitly permitted)",
				"addr", c.Addr, "allow_insecure_pprof", c.AllowInsecurePprof, "dev_mode", devMode)
		}
		return nil
	}
	return fmt.Errorf("refusing to start pprof HTTP server on non-loopback address %q without --allow-insecure-pprof / FUSHINBAN_ALLOW_INSECURE_PPROF=true or --dev-mode", c.Addr)
}

func splitCSV(raw string) []string {
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

type multiStringFlag []string

func (m *multiStringFlag) String() string {
	return strings.Join(*m, ",")
}

func (m *multiStringFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

type brokerModuleFlags struct {
	ModulesRaw   string
	ConfigsEnv   string
	ConfigsCLI   multiStringFlag
	JSONFilePath string
}

func addBrokerModuleFlags(fs *flag.FlagSet) *brokerModuleFlags {
	cfg := &brokerModuleFlags{
		ConfigsEnv: envStr("FUSHINBAN_BROKER_MODULE_CONFIGS", ""),
	}
	fs.StringVar(&cfg.ModulesRaw, "modules", envStr("FUSHINBAN_BROKER_MODULES", ""), "comma-separated BrokerModule names to enable")
	fs.Var(&cfg.ConfigsCLI, "module-config", "broker module config entry module.key=value (repeatable; env: FUSHINBAN_BROKER_MODULE_CONFIGS)")
	fs.StringVar(&cfg.JSONFilePath, "json-file-path", envStr("FUSHINBAN_BROKER_JSON_FILE_PATH", ""), "output path for built-in json-file broker module")
	return cfg
}

func applyModuleConfigKV(dst map[string]map[string]any, entry string) error {
	lhs, val, ok := strings.Cut(entry, "=")
	if !ok {
		return fmt.Errorf("invalid broker module config %q (expected module.key=value)", entry)
	}
	modName, key, ok := strings.Cut(strings.TrimSpace(lhs), ".")
	if !ok {
		return fmt.Errorf("invalid broker module config %q (expected module.key=value)", entry)
	}
	modName = strings.TrimSpace(modName)
	key = strings.TrimSpace(key)
	if modName == "" || key == "" {
		return fmt.Errorf("invalid broker module config %q: empty module or key", entry)
	}
	if dst[modName] == nil {
		dst[modName] = make(map[string]any)
	}
	dst[modName][key] = strings.TrimSpace(val)
	return nil
}

func (c *brokerModuleFlags) parse() (enabled []string, configs map[string]map[string]any, err error) {
	enabled = splitCSV(c.ModulesRaw)
	configs = make(map[string]map[string]any)

	rawEnv := strings.TrimSpace(c.ConfigsEnv)
	if rawEnv != "" {
		if strings.HasPrefix(rawEnv, "{") {
			var parsed map[string]map[string]any
			if err := json.Unmarshal([]byte(rawEnv), &parsed); err != nil {
				return nil, nil, fmt.Errorf("parse FUSHINBAN_BROKER_MODULE_CONFIGS JSON: %w", err)
			}
			for modName, kvs := range parsed {
				modName = strings.TrimSpace(modName)
				if modName == "" {
					continue
				}
				if configs[modName] == nil {
					configs[modName] = make(map[string]any, len(kvs))
				}
				maps.Copy(configs[modName], kvs)
			}
		} else {
			for part := range strings.SplitSeq(rawEnv, ",") {
				entry := strings.TrimSpace(part)
				if entry == "" {
					continue
				}
				if err := applyModuleConfigKV(configs, entry); err != nil {
					return nil, nil, err
				}
			}
		}
	}

	for _, raw := range c.ConfigsCLI {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if err := applyModuleConfigKV(configs, entry); err != nil {
			return nil, nil, err
		}
	}

	if p := strings.TrimSpace(c.JSONFilePath); p != "" {
		if configs["json-file"] == nil {
			configs["json-file"] = make(map[string]any)
		}
		configs["json-file"]["path"] = p
	}
	if len(configs) == 0 {
		configs = nil
	}
	return enabled, configs, nil
}

// --- Structured Logging ---

type logFlags struct {
	Format string
	Level  string
}

func addLogFlags(fs *flag.FlagSet, defaultFormat, defaultLevel string) *logFlags {
	cfg := &logFlags{}
	fs.StringVar(&cfg.Format, "log-format", defaultFormat, "log output format: text | json (env: FUSHINBAN_LOG_FORMAT)")
	fs.StringVar(&cfg.Level, "log-level", defaultLevel, "log verbosity: debug | info | warn | error (env: FUSHINBAN_LOG_LEVEL)")
	return cfg
}

func buildLogger(format, level string, out io.Writer) (*slog.Logger, error) {
	if out == nil {
		out = io.Discard
	}
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "", "info":
		lvl = slog.LevelInfo
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		return nil, fmt.Errorf("invalid log level %q (expected debug, info, warn, or error)", level)
	}

	opts := &slog.HandlerOptions{Level: lvl}
	var handler slog.Handler
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "text":
		handler = slog.NewTextHandler(out, opts)
	case "json":
		handler = slog.NewJSONHandler(out, opts)
	default:
		return nil, fmt.Errorf("invalid log format %q (expected text or json)", format)
	}
	return slog.New(handler), nil
}

// --- Plugin Execution & Pack Registry Flags ---

type pluginExecutionFlags struct {
	AllowExternal       bool
	PluginDir           string
	CredentialsDir      string
	AllowLoopbackProbes bool
}

func addNagiosFilesFlag(fs *flag.FlagSet) *bool {
	return fs.Bool("nagios-files", envBool("FUSHINBAN_NAGIOS_FILES", false),
		"read and write the files that nagios.cfg names, as Nagios does: status_file, object_cache_file, log_file, state_retention_file, *_perfdata_file, command_file, check_result_path, query_socket, lock_file")
}

// addExternalProgramFlags is for the daemons that run programs but no checks.
func addExternalProgramFlags(fs *flag.FlagSet) *pluginExecutionFlags {
	cfg := &pluginExecutionFlags{}
	fs.BoolVar(&cfg.AllowExternal, "allow-external-plugins", envBool("FUSHINBAN_ALLOW_EXTERNAL_PLUGINS", false), "allow external plugin binaries")
	fs.StringVar(&cfg.PluginDir, "plugin-dir", envStr("FUSHINBAN_PLUGIN_DIR", ""), "allowed external plugin directory")
	return cfg
}

func addPluginExecutionFlags(fs *flag.FlagSet) *pluginExecutionFlags {
	cfg := addExternalProgramFlags(fs)
	fs.StringVar(&cfg.CredentialsDir, "credentials-dir", envStr("FUSHINBAN_CREDENTIALS_DIR", ""), "confined directory for file-based cloud plugin credentials (e.g. GCP service account JSON; disabled when empty)")
	fs.BoolVar(&cfg.AllowLoopbackProbes, "allow-loopback-probes", envBool("FUSHINBAN_ALLOW_LOOPBACK_PROBES", false), "allow built-in checks to probe loopback addresses (auto-enabled with --dev-mode)")
	return cfg
}

func warnIfUnconfinedExternalPlugins(allowExt bool, pluginDir string, logger *slog.Logger, component string) {
	if allowExt && strings.TrimSpace(pluginDir) == "" && logger != nil {
		logger.Warn("allow-external-plugins is set without --plugin-dir / FUSHINBAN_PLUGIN_DIR; external binary execution fails closed unless confined to a plugin directory",
			"component", component)
	}
}

func loadPacksRegistry(packsDir string) (*packs.Registry, error) {
	reg, err := packs.NewEmbeddedRegistry()
	if err != nil {
		return nil, err
	}
	if dir := strings.TrimSpace(packsDir); dir != "" {
		if err := reg.LoadDir(dir); err != nil {
			return nil, err
		}
	}
	return reg, nil
}
