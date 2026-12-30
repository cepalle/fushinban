// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/discovery"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsutil"
	"github.com/cepalle/shinken-go/internal/migration"
	"github.com/cepalle/shinken-go/internal/store"
)

func runVersion(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("version", stderr)
	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}
	fmt.Fprintf(stdout, "shinken-go %s\n", version)
	return nil
}

func runCheckConfig(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("check-config", stderr)
	cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", "./configs/demo"), "config directory")
	schedInfo := fs.Bool("s", false, "print Nagios-style scheduling info summary")
	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	compiled, res, err := config.LoadDirectory(*cfgDir)
	fmt.Fprintf(stdout, "Configuration directory: %s\n", *cfgDir)
	fmt.Fprintf(stdout, "Config SHA-256 hash:     %s\n", res.Hash)
	if len(res.Counts) > 0 {
		fmt.Fprintf(stdout, "Objects: hosts=%d services=%d commands=%d contacts=%d timeperiods=%d realms=%d satellites=%d bp_deps=%d\n",
			res.Counts["hosts"], res.Counts["services"], res.Counts["commands"],
			res.Counts["contacts"], res.Counts["time_periods"], res.Counts["realms"],
			res.Counts["satellites"], res.Counts["service_deps"])
		fmt.Fprintf(stdout, "Modulations: check=%d result=%d bi=%d macro=%d discovery_rules=%d notification_ways=%d triggers=%d\n",
			res.Counts["check_modulations"], res.Counts["result_modulations"],
			res.Counts["business_impact_modulations"], res.Counts["macro_modulations"],
			res.Counts["discovery_rules"], res.Counts["notification_ways"], res.Counts["triggers"])
	}
	if *schedInfo && compiled != nil {
		printSchedulingSummary(stdout, compiled)
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(stdout, "WARNING [%s] %s\n", w.Object, w.Message)
	}
	for _, e := range res.Errors {
		fmt.Fprintf(stdout, "ERROR   [%s] %s\n", e.Object, e.Message)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Configuration OK — zero errors.")
	return nil
}

func printSchedulingSummary(w io.Writer, compiled *config.CompiledConfig) {
	var (
		activeHosts, activeSvcs   int
		hostMin, hostMax, hostSum time.Duration
		svcMin, svcMax, svcSum    time.Duration
		checksPerMin              float64
	)
	for _, h := range compiled.Hosts {
		if !h.ActiveChecksEnabled || h.CheckInterval <= 0 {
			continue
		}
		activeHosts++
		if hostMin == 0 || h.CheckInterval < hostMin {
			hostMin = h.CheckInterval
		}
		if h.CheckInterval > hostMax {
			hostMax = h.CheckInterval
		}
		hostSum += h.CheckInterval
		checksPerMin += 60.0 / h.CheckInterval.Seconds()
	}
	for _, s := range compiled.Services {
		if !s.ActiveChecksEnabled || s.CheckInterval <= 0 {
			continue
		}
		activeSvcs++
		if svcMin == 0 || s.CheckInterval < svcMin {
			svcMin = s.CheckInterval
		}
		if s.CheckInterval > svcMax {
			svcMax = s.CheckInterval
		}
		svcSum += s.CheckInterval
		checksPerMin += 60.0 / s.CheckInterval.Seconds()
	}
	var hostAvg, svcAvg time.Duration
	if activeHosts > 0 {
		hostAvg = hostSum / time.Duration(activeHosts)
	}
	if activeSvcs > 0 {
		svcAvg = svcSum / time.Duration(activeSvcs)
	}
	fmt.Fprintln(w, "Scheduling Info Summary:")
	fmt.Fprintf(w, "  Total hosts:             %d (active: %d)\n", len(compiled.Hosts), activeHosts)
	fmt.Fprintf(w, "  Total services:          %d (active: %d)\n", len(compiled.Services), activeSvcs)
	fmt.Fprintf(w, "  Host check interval:     min=%s avg=%s max=%s\n", hostMin, hostAvg, hostMax)
	fmt.Fprintf(w, "  Service check interval:  min=%s avg=%s max=%s\n", svcMin, svcAvg, svcMax)
	fmt.Fprintf(w, "  Estimated checks/minute: %.2f\n", checksPerMin)
}

func runObjectsCache(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("objects-cache", stderr)
	cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", "./configs/demo"), "config directory")
	outPath := fs.String("output", envStr("SHINKEN_OBJECTS_CACHE", ""), "output path for Nagios 4 objects.cache file (required)")
	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}
	if strings.TrimSpace(*outPath) == "" {
		return newUsageError("--output <path> is required")
	}
	compiled, _, err := config.LoadDirectory(*cfgDir)
	if err != nil {
		return err
	}
	obj := compiledToObjectsMap(compiled)
	data := broker.RenderObjectsCache(obj)
	if err := broker.WriteObjectsCache(*outPath, data); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Wrote objects.cache (%d bytes) to %s (hosts=%d services=%d)\n",
		len(data), *outPath, len(compiled.Hosts), len(compiled.Services))
	return nil
}

func compiledToObjectsMap(c *config.CompiledConfig) map[string]any {
	hosts := make([]domain.Host, 0, len(c.Hosts))
	for _, h := range c.Hosts {
		hosts = append(hosts, h)
	}
	services := make([]domain.Service, 0, len(c.Services))
	for _, s := range c.Services {
		services = append(services, s)
	}
	commands := make([]domain.Command, 0, len(c.Commands))
	for _, cmd := range c.Commands {
		commands = append(commands, cmd)
	}
	contacts := make([]domain.Contact, 0, len(c.Contacts))
	for _, ct := range c.Contacts {
		contacts = append(contacts, ct)
	}
	contactGroups := make([]domain.ContactGroup, 0, len(c.ContactGrp))
	for _, g := range c.ContactGrp {
		contactGroups = append(contactGroups, g)
	}
	hostGroups := make([]domain.HostGroup, 0, len(c.HostGrp))
	for _, g := range c.HostGrp {
		hostGroups = append(hostGroups, g)
	}
	serviceGroups := make([]domain.ServiceGroup, 0, len(c.ServiceGrp))
	for _, g := range c.ServiceGrp {
		serviceGroups = append(serviceGroups, g)
	}
	periods := make([]domain.TimePeriod, 0, len(c.TimePeriod))
	for _, p := range c.TimePeriod {
		periods = append(periods, p)
	}
	return map[string]any{
		"hash":                 c.Hash,
		"source":               c.Source,
		"hosts":                hosts,
		"services":             services,
		"commands":             commands,
		"contacts":             contacts,
		"contact_groups":       contactGroups,
		"host_groups":          hostGroups,
		"service_groups":       serviceGroups,
		"time_periods":         periods,
		"host_dependencies":    c.HostDeps,
		"service_dependencies": c.ServiceDeps,
		"host_escalations":     c.HostEscs,
		"service_escalations":  c.ServiceEscs,
	}
}

func runStatusDat(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("status-dat", stderr)
	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}
	fmt.Fprintln(stdout, `status.dat is emitted live by the Broker built-in "status-dat" module.

Enable it on broker or all-in-one:
  shinken broker --modules status-dat --module-config status-dat.path=/var/lib/shinken/status.dat --module-config status-dat.interval=5s
  shinken all-in-one --modules status-dat --module-config status-dat.path=/var/lib/shinken/status.dat

Related Nagios 4.5 Broker modules:
  retention-dat  (--modules retention-dat --module-config retention-dat.path=/var/lib/shinken/retention.dat)
  objects-cache  (--modules objects-cache --module-config objects-cache.path=/var/lib/shinken/objects.cache)
  nagios-log     (--modules nagios-log --module-config nagios-log.path=/var/log/shinken/nagios.log --module-config nagios-log.log_rotation_method=d)`)
	return nil
}

func runMigrateConfig(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("migrate-config", stderr)
	fromDir := fs.String("from", "", "source legacy Shinken 2.x / Nagios 3/4 config directory (required)")
	toDir := fs.String("to", "", "destination directory to write canonical Shinken-Go .cfg files")
	convertPlugins := fs.Bool("convert-plugins", true, "auto-convert standard Nagios plugins (check_http/tcp/dns/icmp/ping/snmp/nrpe/ssl_cert/dummy & mail) to pure-Go builtin://")
	targetMode := fs.String("target-mode", "all-in-one", "target deployment mode: all-in-one | cluster")
	dryRun := fs.Bool("dry-run", false, "analyze and print migration report without writing files")
	jsonOut := fs.Bool("json", false, "output structured JSON migration report")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	if strings.TrimSpace(*fromDir) == "" {
		return newUsageError("--from <legacy-dir> is required")
	}
	mode := strings.ToLower(strings.TrimSpace(*targetMode))
	if mode != "all-in-one" && mode != "cluster" {
		return newUsageError("invalid --target-mode %q (expected all-in-one or cluster)", *targetMode)
	}

	opts := migration.MigrateOptions{
		ConvertPlugins:    *convertPlugins,
		IncludeSatellites: mode == "cluster",
		TargetMode:        mode,
	}
	report, err := migration.MigrateLegacyDirectory(*fromDir, opts)
	if err != nil {
		return err
	}

	var valErr error
	if *toDir != "" && !*dryRun {
		val, writeErr := migration.WriteMigratedDirectory(*toDir, report)
		report.Validation = val
		if writeErr != nil {
			valErr = fmt.Errorf("wrote migrated files to %s, but validation reported errors: %w", *toDir, writeErr)
		}
	}

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
		return valErr
	}
	if valErr != nil {
		return valErr
	}

	fmt.Fprintf(stdout, "Legacy Migration Report (%s -> Shinken-Go)\n", report.SourceFormat)
	fmt.Fprintf(stdout, "  Source directory:  %s (%d files, %d blocks)\n", *fromDir, report.FilesRead, report.BlocksRead)
	if report.IntervalLength > 0 {
		fmt.Fprintf(stdout, "  Interval length:   %ds (normalized to explicit durations)\n", report.IntervalLength)
	}
	fmt.Fprintf(stdout, "  Conversions:       %d automatic conversion(s)\n", len(report.Conversions))
	fmt.Fprintf(stdout, "  Warnings:          %d warning(s)\n", len(report.Warnings))
	fmt.Fprintf(stdout, "  Validation:        valid=%v hash=%s\n", report.Validation.Valid, report.Validation.Hash)

	if len(report.Conversions) > 0 {
		fmt.Fprintln(stdout, "\nAutomatic conversions:")
		for _, c := range report.Conversions {
			fmt.Fprintf(stdout, "  [%s/%s] %s: %s\n", c.Severity, c.Category, c.Object, c.Message)
		}
	}
	if len(report.Warnings) > 0 {
		fmt.Fprintln(stdout, "\nWarnings / Manual review:")
		for _, w := range report.Warnings {
			fmt.Fprintf(stdout, "  [%s] %s: %s\n", w.Category, w.Object, w.Message)
		}
	}
	if *toDir != "" && !*dryRun {
		fmt.Fprintf(stdout, "\nMigrated %d canonical .cfg files to %s (ready for `shinken all-in-one --config-dir %s`).\n", len(report.Files), *toDir, *toDir)
	} else {
		fmt.Fprintln(stdout, "\nDry-run complete (pass --to <dir> to write the converted Shinken-Go configuration).")
	}
	return nil
}

func runImportLegacyData(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("import-legacy-data", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	dbCfg := addDBFlags(fs, true)
	retFile := fs.String("retention-file", "", "path to legacy Nagios/Shinken retention.dat or status.dat")
	logFiles := fs.String("log-files", "", "comma-separated Nagios/Shinken log files or archive directories (nagios.log, archives/)")
	perfFiles := fs.String("perfdata-files", "", "comma-separated Nagios/Shinken perfdata spool files or directories")
	whisperFiles := fs.String("whisper-files", "", "comma-separated Graphite Whisper (.wsp) files or directories")
	rrdXMLFiles := fs.String("rrd-xml-files", "", "comma-separated rrdtool dump (.xml) files or directories")
	dryRun := fs.Bool("dry-run", false, "parse inputs and print zero-loss counts without modifying PostgreSQL")
	rollups := fs.Bool("run-rollups", true, "trigger hourly perfdata rollups after importing metrics")
	jsonOut := fs.Bool("json", false, "output structured JSON import report")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	logOut := stdout
	if *jsonOut {
		logOut = stderr
	}
	logger, err := buildLogger(logCfg.Format, logCfg.Level, logOut)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	if strings.TrimSpace(*retFile) == "" && strings.TrimSpace(*logFiles) == "" && strings.TrimSpace(*perfFiles) == "" && strings.TrimSpace(*whisperFiles) == "" && strings.TrimSpace(*rrdXMLFiles) == "" {
		return newUsageError("specify at least one of --retention-file, --log-files, --perfdata-files, --whisper-files, or --rrd-xml-files")
	}

	ctx, cancel := signalContext()
	defer cancel()

	var st store.Store
	if !*dryRun {
		if strings.TrimSpace(dbCfg.DatabaseURL) == "" {
			return newUsageError("--database-url or SHINKEN_DATABASE_URL is required unless --dry-run is set")
		}
		pgOpts, err := dbCfg.openOptions(dbRoleAllInOne, false)
		if err != nil {
			return err
		}
		opened, err := openPostgresWithRetryOpts(ctx, dbCfg.DatabaseURL, pgOpts, logger)
		if err != nil {
			return err
		}
		defer opened.Close()
		st = opened
	}

	rep, err := migration.ImportLegacyData(ctx, st, migration.LegacyDataImportOptions{
		RetentionFile: *retFile,
		LogFiles:      splitCSV(*logFiles),
		PerfdataFiles: splitCSV(*perfFiles),
		WhisperFiles:  splitCSV(*whisperFiles),
		RRDXMLFiles:   splitCSV(*rrdXMLFiles),
		DryRun:        *dryRun,
		RunRollups:    *rollups,
	})
	if err != nil {
		return err
	}

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}

	mode := "IMPORTED"
	if rep.DryRun {
		mode = "DRY-RUN"
	}
	fmt.Fprintf(stdout, "Legacy Data Import (%s)\n", mode)
	fmt.Fprintf(stdout, "  Hosts:             %d\n", rep.HostsImported)
	fmt.Fprintf(stdout, "  Services:          %d\n", rep.ServicesImported)
	fmt.Fprintf(stdout, "  Acknowledgements:  %d\n", rep.Acknowledgements)
	fmt.Fprintf(stdout, "  Host/Svc Downtimes:%d\n", rep.Downtimes)
	fmt.Fprintf(stdout, "  Contact Downtimes: %d\n", rep.ContactDowntimes)
	fmt.Fprintf(stdout, "  Comments:          %d\n", rep.Comments)
	fmt.Fprintf(stdout, "  State History:     %d\n", rep.StateHistory)
	fmt.Fprintf(stdout, "  Notifications:     %d\n", rep.Notifications)
	fmt.Fprintf(stdout, "  Perfdata Points:   %d\n", rep.PerfdataPoints)
	if rep.RollupsCreated > 0 {
		fmt.Fprintf(stdout, "  Hourly Rollups:    %d\n", rep.RollupsCreated)
	}
	for _, w := range rep.Warnings {
		fmt.Fprintf(stdout, "  WARNING: %s\n", w)
	}
	return nil
}

func runDiscover(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("discover", stderr)
	targets := fs.String("targets", "", "comma-separated target IPs, hostnames, or CIDRs (max 256)")
	portsRaw := fs.String("ports", "", "comma-separated TCP ports (default: 22,80,443,5432,6379,8090)")
	cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", ""), "optional config directory to load discovery rules from")
	allowedCIDRsRaw := fs.String("allowed-cidrs", envStr("SHINKEN_DISCOVERY_ALLOWED_CIDRS", ""), "comma-separated CIDR prefixes/IPs permitted for discovery scans")
	allowLoopback := fs.Bool("allow-loopback", false, "allow discovery scans to probe loopback addresses (development/testing only)")
	timeout := fs.Duration("timeout", discovery.DefaultTimeout, "per-probe dial/HTTP timeout")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	if strings.TrimSpace(*targets) == "" {
		return newUsageError("--targets is required (e.g. --targets 127.0.0.1 or --targets 10.0.0.0/24)")
	}

	policy := discovery.DefaultPolicy()
	if strings.TrimSpace(*allowedCIDRsRaw) != "" {
		cidrs, err := parseCIDRList(*allowedCIDRsRaw)
		if err != nil {
			return newUsageError("parse --allowed-cidrs: %w", err)
		}
		policy.AllowedCIDRs = cidrs
	}
	if *allowLoopback {
		policy.AllowLoopback = true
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
				return newUsageError("invalid port %q", tok)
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

	scanner := discovery.NewScanner(discovery.ScannerOptions{Policy: &policy})
	run, err := scanner.Scan(ctx, discovery.ScanRequest{
		Targets:     *targets,
		Ports:       ports,
		Timeout:     *timeout,
		Rules:       rules,
		TriggeredBy: "cli",
	})
	if err != nil {
		return err
	}

	fmt.Fprintf(stdout, "Discovery scan %s completed in %s (%d host(s) found)\n",
		run.ID, run.CompletedAt.Sub(run.StartedAt).Round(time.Millisecond), run.HostsFound)
	for _, h := range run.Results {
		portStrs := make([]string, len(h.OpenPorts))
		for i, p := range h.OpenPorts {
			portStrs[i] = strconv.Itoa(p)
		}
		fmt.Fprintf(stdout, "  - %s (%s) ports=[%s] template=%s", h.Hostname, h.Address, strings.Join(portStrs, ","), h.HostTemplate)
		if h.HTTPTitle != "" {
			fmt.Fprintf(stdout, " title=%q", h.HTTPTitle)
		}
		if len(h.MatchedRules) > 0 {
			fmt.Fprintf(stdout, " rules=[%s]", strings.Join(h.MatchedRules, ","))
		}
		if len(h.SuggestedService) > 0 {
			fmt.Fprintf(stdout, " services=[%s]", strings.Join(h.SuggestedService, ","))
		}
		fmt.Fprintln(stdout)
	}
	fmt.Fprintln(stdout)
	fmt.Fprint(stdout, run.GeneratedCfg)
	return nil
}

func runPacks(args []string, stdout, stderr io.Writer) error {
	topFS := newFlagSet("packs", stderr)
	topFS.Usage = func() {
		fmt.Fprintln(stderr, "Usage: shinken packs <list|search|info|install|uninstall> [flags]")
	}
	if err := topFS.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return usageError{err: err}
	}
	rest := topFS.Args()
	if len(rest) == 0 {
		topFS.Usage()
		return newUsageError("usage: shinken packs <list|search|info|install|uninstall> [flags]")
	}

	switch rest[0] {
	case "list":
		fs := newFlagSet("packs list", stderr)
		packsDir := fs.String("packs-dir", envStr("SHINKEN_PACKS_DIR", ""), "optional directory of custom monitoring packs")
		if handled, err := parseFlagsNoPositional(fs, rest[1:], stderr); err != nil {
			return err
		} else if handled {
			return nil
		}
		reg, err := loadPacksRegistry(*packsDir)
		if err != nil {
			return err
		}
		list := reg.List()
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tVERSION\tCATEGORY\tTAGS\tDESCRIPTION")
		for _, p := range list {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
				p.Name, p.Version, p.Category, strings.Join(p.Tags, ","), p.Description)
		}
		return tw.Flush()

	case "install":
		fs := newFlagSet("packs install", stderr)
		cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", "./configs/demo"), "target config directory")
		packsDir := fs.String("packs-dir", envStr("SHINKEN_PACKS_DIR", ""), "optional directory of custom monitoring packs")
		fs.Usage = func() {
			fmt.Fprintln(stderr, "Usage: shinken packs install [flags] <pack-name>")
			fs.PrintDefaults()
		}

		// Two-pass flag.FlagSet parsing cleanly supports both:
		//   shinken packs install --config-dir <dir> <name>
		//   shinken packs install <name> --config-dir <dir>
		// while preserving standard -h/--help handling and rejecting stray positional args.
		if err := fs.Parse(rest[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return usageError{err: err}
		}
		var packName string
		if fs.NArg() > 0 {
			packName = fs.Arg(0)
			if tail := fs.Args()[1:]; len(tail) > 0 {
				if err := fs.Parse(tail); err != nil {
					if errors.Is(err, flag.ErrHelp) {
						return nil
					}
					return usageError{err: err}
				}
				if fs.NArg() > 0 {
					err := newUsageError("unexpected positional argument(s) for packs install: %s", strings.Join(fs.Args(), " "))
					fmt.Fprintln(stderr, err)
					return err
				}
			}
		}
		if strings.TrimSpace(packName) == "" {
			fs.Usage()
			return newUsageError("usage: shinken packs install [flags] <pack-name>")
		}

		reg, err := loadPacksRegistry(*packsDir)
		if err != nil {
			return err
		}

		destPacksDir := filepath.Join(*cfgDir, "packs")
		var (
			prevTarget string
			prevBytes  []byte
			existed    bool
		)
		if m, ok := reg.Get(packName); ok {
			prevTarget = filepath.Join(destPacksDir, fmt.Sprintf("pack-%s.cfg", m.Name))
			if info, lerr := os.Lstat(prevTarget); lerr == nil && info.Mode().IsRegular() {
				if b, rerr := os.ReadFile(prevTarget); rerr == nil {
					prevBytes = b
					existed = true
				}
			}
		}

		targetPath, err := reg.Install(packName, destPacksDir)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				var names []string
				for _, p := range reg.List() {
					names = append(names, p.Name)
				}
				return fmt.Errorf("%w (available: %s)", err, strings.Join(names, ", "))
			}
			return err
		}

		_, res, err := config.LoadDirectory(*cfgDir)
		if err != nil {
			if existed && prevTarget == targetPath {
				if rbErr := writeFileAtomic(targetPath, prevBytes, 0o600); rbErr != nil {
					return fmt.Errorf("installed pack failed validation (%w) and rollback failed: %w", err, rbErr)
				}
			} else if rbErr := os.Remove(targetPath); rbErr != nil && !errors.Is(rbErr, os.ErrNotExist) {
				return fmt.Errorf("installed pack failed validation (%w) and rollback removal failed: %w", err, rbErr)
			}
			return fmt.Errorf("installed pack failed validation (rolled back): %w", err)
		}
		fmt.Fprintf(stdout, "Installed pack %q to %s (config hash: %s)\n", packName, targetPath, res.Hash)
		return nil

	case "search":
		fs := newFlagSet("packs search", stderr)
		packsDir := fs.String("packs-dir", envStr("SHINKEN_PACKS_DIR", ""), "optional directory of custom monitoring packs")
		fs.Usage = func() {
			fmt.Fprintln(stderr, "Usage: shinken packs search [flags] <query>")
			fs.PrintDefaults()
		}
		query, err := parsePackSingleArg(fs, rest[1:], stderr, "packs search")
		if err != nil {
			return err
		}
		if query == "" {
			return nil
		}
		reg, err := loadPacksRegistry(*packsDir)
		if err != nil {
			return err
		}
		q := strings.ToLower(strings.TrimSpace(query))
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tVERSION\tCATEGORY\tTAGS\tDESCRIPTION")
		matches := 0
		for _, p := range reg.List() {
			if strings.Contains(strings.ToLower(p.Name), q) ||
				strings.Contains(strings.ToLower(p.Category), q) ||
				strings.Contains(strings.ToLower(p.Description), q) ||
				strings.Contains(strings.ToLower(strings.Join(p.Tags, " ")), q) {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
					p.Name, p.Version, p.Category, strings.Join(p.Tags, ","), p.Description)
				matches++
			}
		}
		if matches == 0 {
			fmt.Fprintf(stdout, "No packs matched %q.\n", query)
			return nil
		}
		return tw.Flush()

	case "info":
		fs := newFlagSet("packs info", stderr)
		packsDir := fs.String("packs-dir", envStr("SHINKEN_PACKS_DIR", ""), "optional directory of custom monitoring packs")
		fs.Usage = func() {
			fmt.Fprintln(stderr, "Usage: shinken packs info [flags] <pack-name>")
			fs.PrintDefaults()
		}
		packName, err := parsePackSingleArg(fs, rest[1:], stderr, "packs info")
		if err != nil {
			return err
		}
		if packName == "" {
			return nil
		}
		reg, err := loadPacksRegistry(*packsDir)
		if err != nil {
			return err
		}
		p, ok := reg.Get(packName)
		if !ok {
			return fmt.Errorf("%w: pack %q", domain.ErrNotFound, packName)
		}
		fmt.Fprintf(stdout, "Name:        %s\n", p.Name)
		fmt.Fprintf(stdout, "Version:     %s\n", p.Version)
		fmt.Fprintf(stdout, "Category:    %s\n", p.Category)
		fmt.Fprintf(stdout, "Tags:        %s\n", strings.Join(p.Tags, ", "))
		fmt.Fprintf(stdout, "Description: %s\n", p.Description)
		if len(p.Files) > 0 {
			keys := make([]string, 0, len(p.Files))
			for k := range p.Files {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			fmt.Fprintln(stdout, "Files:")
			for _, k := range keys {
				fmt.Fprintf(stdout, "  - %s\n", k)
			}
		}
		return nil

	case "uninstall":
		fs := newFlagSet("packs uninstall", stderr)
		cfgDir := fs.String("config-dir", envStr("SHINKEN_CONFIG_DIR", "./configs/demo"), "target config directory")
		fs.Usage = func() {
			fmt.Fprintln(stderr, "Usage: shinken packs uninstall [flags] <pack-name>")
			fs.PrintDefaults()
		}
		packName, err := parsePackSingleArg(fs, rest[1:], stderr, "packs uninstall")
		if err != nil {
			return err
		}
		if packName == "" {
			return nil
		}
		norm := strings.ToLower(strings.TrimSpace(packName))
		if strings.ContainsAny(norm, `/\`) || strings.Contains(norm, "..") || norm == "" {
			return newUsageError("invalid pack name %q", packName)
		}
		targetPath := filepath.Join(*cfgDir, "packs", fmt.Sprintf("pack-%s.cfg", norm))
		prevBytes, err := os.ReadFile(targetPath) // #nosec G304 -- sanitized pack name under cfgDir/packs
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%w: pack %q is not installed at %s", domain.ErrNotFound, norm, targetPath)
			}
			return err
		}
		if err := os.Remove(targetPath); err != nil {
			return err
		}
		_, res, valErr := config.LoadDirectory(*cfgDir)
		if valErr != nil {
			if rbErr := writeFileAtomic(targetPath, prevBytes, 0o600); rbErr != nil {
				return fmt.Errorf("uninstalling pack failed validation (%w) and rollback failed: %w", valErr, rbErr)
			}
			return fmt.Errorf("uninstalling pack failed validation (restored): %w", valErr)
		}
		fmt.Fprintf(stdout, "Uninstalled pack %q from %s (config hash: %s)\n", norm, targetPath, res.Hash)
		return nil

	default:
		err := newUsageError("unknown packs subcommand %q (expected list, search, info, install, or uninstall)", rest[0])
		fmt.Fprintln(stderr, err)
		return err
	}
}

func parsePackSingleArg(fs *flag.FlagSet, args []string, stderr io.Writer, label string) (string, error) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return "", nil
		}
		return "", usageError{err: err}
	}
	var arg string
	if fs.NArg() > 0 {
		arg = fs.Arg(0)
		if tail := fs.Args()[1:]; len(tail) > 0 {
			if err := fs.Parse(tail); err != nil {
				if errors.Is(err, flag.ErrHelp) {
					return "", nil
				}
				return "", usageError{err: err}
			}
			if fs.NArg() > 0 {
				err := newUsageError("unexpected positional argument(s) for %s: %s", label, strings.Join(fs.Args(), " "))
				fmt.Fprintln(stderr, err)
				return "", err
			}
		}
	}
	if strings.TrimSpace(arg) == "" {
		fs.Usage()
		return "", newUsageError("usage: shinken %s [flags] <arg>", label)
	}
	return arg, nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	return fsutil.WriteFileAtomic(path, data, perm)
}

func runMigrate(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("migrate", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	dbURL := fs.String("database-url", envStr("SHINKEN_DATABASE_URL", ""), "PostgreSQL connection string")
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

	if strings.TrimSpace(*dbURL) == "" {
		return newUsageError("--database-url or SHINKEN_DATABASE_URL required")
	}
	applyRuntimeMemLimit(logger)
	ctx, cancel := signalContext()
	defer cancel()
	st, err := openPostgresWithRetry(ctx, *dbURL, true, logger)
	if err != nil {
		return err
	}
	defer st.Close()
	logger.Info("PostgreSQL migrations applied successfully")
	return nil
}
