// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/macro"
)

// MigrateOptions controls automatic legacy Shinken 2.x / Nagios 3/4 conversion.
type MigrateOptions struct {
	ConvertPlugins        bool   // Rewrite known Nagios plugins to pure-Go builtin:// equivalents.
	IncludeSatellites     bool   // Preserve arbiter/scheduler/poller/reactionner/broker/receiver blocks.
	SkipDefaultTimePeriod bool   // Do not synthesize a default 24x7 timeperiod (e.g. when importing into a live Arbiter).
	TargetMode            string // "all-in-one" (default) or "cluster".
}

// DefaultMigrateOptions returns recommended defaults for migrating legacy configs.
func DefaultMigrateOptions() MigrateOptions {
	return MigrateOptions{
		ConvertPlugins:    true,
		IncludeSatellites: false,
		TargetMode:        "all-in-one",
	}
}

// MigrationItem records a single conversion, mapping, drop, or manual-review warning.
type MigrationItem struct {
	Severity string `json:"severity"` // "converted" | "mapped" | "warning" | "dropped"
	Category string `json:"category"` // "plugin" | "directive" | "module" | "bp_rule" | "interval" | "trigger" | "macro" | "timeperiod" | "service"
	Object   string `json:"object"`
	Before   string `json:"before,omitempty"`
	After    string `json:"after,omitempty"`
	Message  string `json:"message"`
}

// MigratedFile holds one generated canonical Shinken-Go .cfg file.
type MigratedFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// MigrationReport summarizes an automated legacy Shinken/Nagios migration run.
type MigrationReport struct {
	SourceFormat   string                  `json:"source_format"` // "shinken-2.x" | "nagios" | "shinken-go"
	IntervalLength int                     `json:"interval_length"`
	FilesRead      int                     `json:"files_read"`
	BlocksRead     int                     `json:"blocks_read"`
	Conversions    []MigrationItem         `json:"conversions"`
	Warnings       []MigrationItem         `json:"warnings"`
	Files          []MigratedFile          `json:"files"`
	CombinedCfg    string                  `json:"combined_cfg"`
	Validation     config.ValidationResult `json:"validation"`
	ObjectCounts   map[string]int          `json:"object_counts"`
}

// MigrateLegacyDirectory loads a legacy Shinken 2.x / Nagios 3/4 directory and
// produces canonical Shinken-Go .cfg files plus a structured migration report.
func MigrateLegacyDirectory(dir string, opts MigrateOptions) (*MigrationReport, error) {
	raw, err := config.LoadRawDirectory(dir)
	if err != nil {
		return nil, err
	}
	return migrateRaw(raw, opts), nil
}

// MigrateLegacyText parses and converts inline legacy .cfg text.
func MigrateLegacyText(filename, content string, opts MigrateOptions) (*MigrationReport, error) {
	if strings.TrimSpace(filename) == "" {
		filename = "legacy.cfg"
	}
	raw, err := config.ParseText(filename, content)
	if err != nil {
		return nil, err
	}
	return migrateRaw(raw, opts), nil
}

// MigrateLegacyFiles parses and converts a virtual multi-file legacy .cfg bundle.
func MigrateLegacyFiles(files map[string]string, opts MigrateOptions) (*MigrationReport, error) {
	if len(files) == 0 {
		return nil, fmt.Errorf("at least one .cfg file is required")
	}
	raw, err := config.ParseFiles(files)
	if err != nil {
		return nil, err
	}
	return migrateRaw(raw, opts), nil
}

// WriteMigratedDirectory writes all generated canonical .cfg files from report into outDir
// and verifies the written directory via config.LoadDirectory.
func WriteMigratedDirectory(outDir string, report *MigrationReport) (config.ValidationResult, error) {
	if report == nil || len(report.Files) == 0 {
		return config.ValidationResult{}, fmt.Errorf("migration report contains no output files")
	}
	if err := os.MkdirAll(outDir, 0o750); err != nil {
		return config.ValidationResult{}, fmt.Errorf("create output directory %s: %w", outDir, err)
	}
	for _, f := range report.Files {
		target := filepath.Join(outDir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return config.ValidationResult{}, fmt.Errorf("create directory for %s: %w", f.Path, err)
		}
		if err := os.WriteFile(target, []byte(f.Content), 0o600); err != nil {
			return config.ValidationResult{}, fmt.Errorf("write %s: %w", f.Path, err)
		}
	}
	// Ensure empty packs/ directory exists so cfg_dir=packs loads cleanly.
	if err := os.MkdirAll(filepath.Join(outDir, "packs"), 0o750); err != nil {
		return config.ValidationResult{}, fmt.Errorf("create packs directory: %w", err)
	}
	_, val, err := config.LoadDirectory(outDir)
	return val, err
}

func migrateRaw(raw *config.RawConfig, opts MigrateOptions) *MigrationReport {
	if strings.TrimSpace(opts.TargetMode) == "" {
		opts.TargetMode = "all-in-one"
	}
	if opts.TargetMode == "cluster" {
		opts.IncludeSatellites = true
	}

	report := &MigrationReport{
		SourceFormat:   detectSourceFormat(raw),
		IntervalLength: raw.IntervalLength,
		FilesRead:      len(raw.Files),
		BlocksRead:     len(raw.Blocks),
		Conversions:    []MigrationItem{},
		Warnings:       []MigrationItem{},
		Files:          []MigratedFile{},
		ObjectCounts:   map[string]int{},
	}

	intervalScale := 1
	if raw.IntervalLength > 1 {
		intervalScale = raw.IntervalLength
		report.Conversions = append(report.Conversions, MigrationItem{
			Severity: "converted",
			Category: "interval",
			Object:   "global",
			Before:   fmt.Sprintf("interval_length=%d", raw.IntervalLength),
			After:    "explicit durations (e.g. 5m, 60s)",
			Message:  fmt.Sprintf("Normalized numeric check/retry/notification intervals by interval_length=%ds into explicit Shinken-Go durations.", raw.IntervalLength),
		})
	}

	// Copy user macros.
	userMacros := copyMap(raw.UserMacros)

	// Categorize converted blocks into clean canonical files.
	buckets := map[string][]string{
		"timeperiods.cfg":  nil,
		"commands.cfg":     nil,
		"contacts.cfg":     nil,
		"realms.cfg":       nil,
		"templates.cfg":    nil,
		"hosts.cfg":        nil,
		"services.cfg":     nil,
		"dependencies.cfg": nil,
		"advanced.cfg":     nil,
		"satellites.cfg":   nil,
	}

	needExternalPluginNote := false
	has24x7 := false

	for _, b := range raw.Blocks {
		if b.Type == "timeperiod" && strings.EqualFold(getStr(b, "timeperiod_name"), "24x7") {
			has24x7 = true
		}
	}

	for _, b := range raw.Blocks {
		switch b.Type {
		case "module":
			handleLegacyModule(b, report)
			continue

		case "arbiter", "scheduler", "poller", "reactionner", "broker", "receiver":
			if !opts.IncludeSatellites {
				name := defaultStr(getStr(b, b.Type+"_name"), b.Type)
				report.Conversions = append(report.Conversions, MigrationItem{
					Severity: "mapped",
					Category: "module",
					Object:   b.Type + ":" + name,
					Before:   fmt.Sprintf("define %s { %s_name %s }", b.Type, b.Type, name),
					After:    "shinken all-in-one (automatic loopback 6-daemon wiring)",
					Message:  fmt.Sprintf("Omitted legacy %s daemon block for all-in-one mode (pass --target-mode=cluster to retain distributed satellites).", b.Type),
				})
				continue
			}
			rendered := renderNormalizedBlock(b, intervalScale, opts, report, &needExternalPluginNote)
			buckets["satellites.cfg"] = append(buckets["satellites.cfg"], rendered)

		case "timeperiod":
			rendered := renderNormalizedBlock(b, intervalScale, opts, report, &needExternalPluginNote)
			buckets["timeperiods.cfg"] = append(buckets["timeperiods.cfg"], rendered)

		case "command":
			rendered := renderNormalizedBlock(b, intervalScale, opts, report, &needExternalPluginNote)
			buckets["commands.cfg"] = append(buckets["commands.cfg"], rendered)

		case "contact", "contactgroup", "notificationway":
			rendered := renderNormalizedBlock(b, intervalScale, opts, report, &needExternalPluginNote)
			buckets["contacts.cfg"] = append(buckets["contacts.cfg"], rendered)

		case "realm":
			rendered := renderNormalizedBlock(b, intervalScale, opts, report, &needExternalPluginNote)
			buckets["realms.cfg"] = append(buckets["realms.cfg"], rendered)

		case "host", "hostgroup":
			rendered := renderNormalizedBlock(b, intervalScale, opts, report, &needExternalPluginNote)
			if isTemplate(b) {
				buckets["templates.cfg"] = append(buckets["templates.cfg"], rendered)
			} else {
				buckets["hosts.cfg"] = append(buckets["hosts.cfg"], rendered)
			}

		case "service", "servicegroup":
			rendered := renderNormalizedBlock(b, intervalScale, opts, report, &needExternalPluginNote)
			if isTemplate(b) {
				buckets["templates.cfg"] = append(buckets["templates.cfg"], rendered)
			} else {
				buckets["services.cfg"] = append(buckets["services.cfg"], rendered)
			}

		case "hostdependency", "servicedependency", "hostescalation", "serviceescalation":
			rendered := renderNormalizedBlock(b, intervalScale, opts, report, &needExternalPluginNote)
			buckets["dependencies.cfg"] = append(buckets["dependencies.cfg"], rendered)

		case "checkmodulation", "resultmodulation", "businessimpactmodulation", "macromodulation", "trigger", "discoveryrule", "hostextinfo", "serviceextinfo":
			rendered := renderNormalizedBlock(b, intervalScale, opts, report, &needExternalPluginNote)
			buckets["advanced.cfg"] = append(buckets["advanced.cfg"], rendered)

		default:
			report.Warnings = append(report.Warnings, MigrationItem{
				Severity: "warning",
				Category: "directive",
				Object:   b.Type,
				Message:  fmt.Sprintf("Legacy object type %q (from %s:%d) is not used by Shinken-Go and was omitted.", b.Type, filepath.Base(b.File), b.Line),
			})
		}
	}

	if !has24x7 && !opts.SkipDefaultTimePeriod && len(buckets["timeperiods.cfg"]) == 0 && (len(buckets["hosts.cfg"]) > 0 || len(buckets["services.cfg"]) > 0) {
		buckets["timeperiods.cfg"] = append(buckets["timeperiods.cfg"], strings.TrimSpace(`
define timeperiod {
    timeperiod_name 24x7
    alias           24 Hours A Day, 7 Days A Week (auto-generated)
    sunday          00:00-24:00
    monday          00:00-24:00
    tuesday         00:00-24:00
    wednesday       00:00-24:00
    thursday        00:00-24:00
    friday          00:00-24:00
    saturday        00:00-24:00
}`)+"\n")
		report.Conversions = append(report.Conversions, MigrationItem{
			Severity: "converted",
			Category: "timeperiod",
			Object:   "timeperiod:24x7",
			After:    "define timeperiod { timeperiod_name 24x7 ... }",
			Message:  "Added default 24x7 timeperiod because none was defined in the legacy bundle.",
		})
	}

	if needExternalPluginNote {
		report.Warnings = append(report.Warnings, MigrationItem{
			Severity: "warning",
			Category: "plugin",
			Object:   "poller",
			Message:  "One or more custom external plugin commands were preserved unchanged. Run Shinken-Go with --allow-external-plugins --plugin-dir <dir> (or replace them with builtin:// checks) so pollers can execute them.",
		})
	}

	// Build modular files and combined single-file representation.
	orderedNames := []string{
		"timeperiods.cfg",
		"commands.cfg",
		"contacts.cfg",
		"realms.cfg",
		"templates.cfg",
		"hosts.cfg",
		"services.cfg",
		"dependencies.cfg",
		"advanced.cfg",
		"satellites.cfg",
	}

	var mainBuf strings.Builder
	fmt.Fprintf(&mainBuf, "# Shinken-Go configuration (auto-migrated from %s)\n", report.SourceFormat)
	macroKeys := make([]string, 0, len(userMacros))
	for k := range userMacros {
		macroKeys = append(macroKeys, k)
	}
	sort.Strings(macroKeys)
	for _, k := range macroKeys {
		fmt.Fprintf(&mainBuf, "%s=%s\n", k, userMacros[k])
	}
	if len(macroKeys) > 0 {
		mainBuf.WriteString("\n")
	}

	var combinedBuf strings.Builder
	fmt.Fprintf(&combinedBuf, "# Shinken-Go converted configuration (source format: %s)\n", report.SourceFormat)
	for _, k := range macroKeys {
		fmt.Fprintf(&combinedBuf, "%s=%s\n", k, userMacros[k])
	}
	if len(macroKeys) > 0 {
		combinedBuf.WriteString("\n")
	}

	var outFiles []MigratedFile
	for _, fname := range orderedNames {
		blocks := buckets[fname]
		if len(blocks) == 0 {
			continue
		}
		fmt.Fprintf(&mainBuf, "cfg_file=%s\n", fname)
		content := fmt.Sprintf("# Auto-migrated %s\n\n%s", fname, strings.Join(blocks, "\n"))
		outFiles = append(outFiles, MigratedFile{Path: fname, Content: content})
		fmt.Fprintf(&combinedBuf, "# === %s ===\n%s\n", fname, strings.Join(blocks, "\n"))
	}
	mainBuf.WriteString("cfg_dir=packs\n")

	report.Files = append([]MigratedFile{{Path: "shinken.cfg", Content: mainBuf.String()}}, outFiles...)
	report.CombinedCfg = strings.TrimSpace(combinedBuf.String()) + "\n"

	// Validate the converted configuration immediately using the real Shinken-Go compiler!
	valMap := make(map[string]string, len(outFiles)+1)
	if len(macroKeys) > 0 {
		var mBuf strings.Builder
		for _, k := range macroKeys {
			fmt.Fprintf(&mBuf, "%s=%s\n", k, userMacros[k])
		}
		valMap["00-macros.cfg"] = mBuf.String()
	}
	for _, f := range outFiles {
		valMap[f.Path] = f.Content
	}
	parsedOut, parseErr := config.ParseFiles(valMap)
	if parseErr != nil {
		report.Validation = config.ValidationResult{
			Valid:  false,
			Errors: []config.ValidationIssue{{Severity: "error", Object: "migrator", Message: parseErr.Error()}},
		}
	} else {
		_, valRes, compileErr := config.Compile(parsedOut)
		if compileErr != nil && len(valRes.Errors) == 0 {
			valRes.Valid = false
			valRes.Errors = append(valRes.Errors, config.ValidationIssue{
				Severity: "error",
				Object:   "migrator",
				Message:  compileErr.Error(),
			})
		}
		report.Validation = valRes
		report.ObjectCounts = valRes.Counts
	}
	return report
}

func detectSourceFormat(raw *config.RawConfig) string {
	hasShinkenMarker := false
	hasBuiltin := false
	hasLegacyMarker := raw.IntervalLength > 1

	for _, f := range raw.Files {
		base := strings.ToLower(filepath.Base(f))
		if strings.Contains(base, "shinken-specific") {
			hasShinkenMarker = true
			hasLegacyMarker = true
		}
	}

	for _, b := range raw.Blocks {
		switch b.Type {
		case "module":
			hasShinkenMarker = true
			hasLegacyMarker = true
		case "arbiter", "scheduler", "poller", "reactionner", "broker", "receiver",
			"realm", "notificationway", "checkmodulation", "resultmodulation",
			"businessimpactmodulation", "macromodulation", "discoveryrule":
			hasShinkenMarker = true
		}
		for k, d := range b.Directives {
			lk := strings.ToLower(k)
			lv := strings.ToLower(d.Value)
			switch lk {
			case "criticity", "criticity_modulations", "poller_tag", "reactionner_tag", "duplicate_foreach", "trigger_name":
				hasShinkenMarker = true
				hasLegacyMarker = true
			case "business_impact", "bp_rule", "notificationways":
				hasShinkenMarker = true
			case "normal_check_interval", "retry_check_interval":
				hasLegacyMarker = true
			case "check_command":
				if strings.HasPrefix(lv, "bp_rule!") {
					hasShinkenMarker = true
					hasLegacyMarker = true
				}
			case "command_line":
				if strings.Contains(lv, "builtin://") {
					hasBuiltin = true
				}
			}
		}
	}

	if hasBuiltin && !hasLegacyMarker {
		return "shinken-go"
	}
	if hasShinkenMarker {
		return "shinken-2.x"
	}
	return "nagios"
}

func handleLegacyModule(b *config.RawBlock, report *MigrationReport) {
	name := defaultStr(getStr(b, "module_name"), "unnamed-module")
	modType := strings.ToLower(defaultStr(getStr(b, "module_type"), name))
	lowerName := strings.ToLower(name)

	var mapped string
	switch {
	case strings.Contains(modType, "livestatus") || strings.Contains(lowerName, "livestatus"):
		mapped = "Built-in Broker Livestatus (HTTP POST /api/v1/livestatus + TCP :6557)"
	case strings.Contains(modType, "webui") || strings.Contains(lowerName, "webui") || strings.Contains(lowerName, "thruk"):
		mapped = "Built-in React 19 + TypeScript NOC Console (web :8085)"
	case strings.Contains(modType, "retention") || strings.Contains(modType, "pickle") || strings.Contains(modType, "sqlite") || strings.Contains(modType, "mongodb"):
		mapped = "Built-in PostgreSQL 16 state & Scheduler retention hydration (SHINKEN_DATABASE_URL)"
	case strings.Contains(modType, "nsca") || strings.Contains(lowerName, "nsca"):
		mapped = "Built-in Receiver binary NSCA v3 server (--nsca-addr :5667)"
	case strings.Contains(modType, "named_pipe") || strings.Contains(modType, "named-pipe") || strings.Contains(lowerName, "commandfile"):
		mapped = "Built-in Receiver --command-file watcher & POST /api/v1/commands/raw"
	case strings.Contains(modType, "graphite") || strings.Contains(modType, "influx") || strings.Contains(modType, "npcd") || strings.Contains(modType, "pnp"):
		mapped = "Built-in PostgreSQL perfdata_points + hourly rollups (perfdata_hourly) + Prometheus /metrics"
	case strings.Contains(modType, "log") || strings.Contains(modType, "syslog"):
		mapped = "Built-in structured slog + PostgreSQL state_history & audit_log"
	case strings.Contains(modType, "ldap") || strings.Contains(modType, "active_directory") || strings.Contains(modType, "auth"):
		mapped = "Built-in JWT/RBAC Users CRUD + OIDC/OAuth2 SSO (SHINKEN_OIDC_*)"
	}

	if mapped != "" {
		report.Conversions = append(report.Conversions, MigrationItem{
			Severity: "mapped",
			Category: "module",
			Object:   "module:" + name,
			Before:   fmt.Sprintf("define module { module_name %s; module_type %s }", name, modType),
			After:    mapped,
			Message:  fmt.Sprintf("Replaced legacy Shinken Python module %q with native Shinken-Go capability.", name),
		})
		return
	}

	report.Warnings = append(report.Warnings, MigrationItem{
		Severity: "warning",
		Category: "module",
		Object:   "module:" + name,
		Before:   fmt.Sprintf("define module { module_name %s; module_type %s }", name, modType),
		Message:  fmt.Sprintf("Custom legacy Python module %q has no direct built-in equivalent and was omitted.", name),
	})
}

var legacyNoopDirectives = map[string]bool{
	"retain_status_information":      true,
	"retain_nonstatus_information":   true,
	"process_perf_data":              true,
	"failure_prediction_enabled":     true,
	"obsess_over_host":               true,
	"obsess_over_service":            true,
	"check_freshness":                true,
	"freshness_threshold":            true,
	"flap_detection_options":         true,
	"stalking_options":               true,
	"parallelize_check":              true,
	"can_submit_commands":            true,
	"is_admin":                       true,
	"password":                       true,
	"pager":                          true,
	"icon_set":                       true,
	"poller_tag":                     true,
	"reactionner_tag":                true,
	"max_plugins_output_length":      true,
	"manage_sub_realms":              true,
	"manage_arbiters":                true,
	"modules":                        true,
	"use_ssl":                        true,
	"hard_ssl_name_check":            true,
	"data_timeout":                   true,
	"check_interval_in_seconds":      true,
	"status_update_interval":         true,
	"high_flap_threshold_percentage": true,
}

func renderNormalizedBlock(
	b *config.RawBlock,
	intervalScale int,
	opts MigrateOptions,
	report *MigrationReport,
	needExternalNote *bool,
) string {
	objLabel := blockLabel(b)

	type kv struct {
		key string
		val string
	}
	var entries []kv
	seen := make(map[string]int)

	setEntry := func(k, v string) {
		if idx, ok := seen[k]; ok {
			entries[idx].val = v
			return
		}
		seen[k] = len(entries)
		entries = append(entries, kv{key: k, val: v})
	}

	orderedDirs := b.Ordered
	if len(orderedDirs) == 0 && len(b.Directives) > 0 {
		orderedDirs = make([]config.Directive, 0, len(b.Directives))
		for _, d := range b.Directives {
			orderedDirs = append(orderedDirs, d)
		}
		sort.Slice(orderedDirs, func(i, j int) bool {
			if orderedDirs[i].Line != orderedDirs[j].Line {
				return orderedDirs[i].Line < orderedDirs[j].Line
			}
			return orderedDirs[i].Key < orderedDirs[j].Key
		})
	}

	for _, d := range orderedDirs {
		k := d.Key
		lk := strings.ToLower(k)
		v := strings.TrimSpace(d.Value)

		if b.Type == "command" && lk == "command_line" {
			if opts.ConvertPlugins {
				newCmd, item, warn := convertLegacyCommandLine(objLabel, v)
				if item != nil {
					report.Conversions = append(report.Conversions, *item)
				}
				if warn != nil {
					report.Warnings = append(report.Warnings, *warn)
					*needExternalNote = true
				}
				v = newCmd
			} else if !strings.HasPrefix(strings.ToLower(v), "builtin://") {
				*needExternalNote = true
			}
			setEntry("command_line", v)
			continue
		}

		// Legacy Python trigger reference on host/service (e.g. "triggers my_py_trigger" or "trigger_name").
		if (b.Type == "host" || b.Type == "service") && lk == "trigger_name" {
			report.Warnings = append(report.Warnings, MigrationItem{
				Severity: "warning",
				Category: "trigger",
				Object:   objLabel,
				Before:   fmt.Sprintf("trigger_name %s", v),
				After:    fmt.Sprintf("triggers %s (define a declarative `define trigger` block)", v),
				Message:  fmt.Sprintf("Legacy Python trigger_name %q requires a declarative `define trigger { condition ...; action ... }` block in Shinken-Go.", v),
			})
			continue
		}

		// Classic Shinken 2.x "check_command bp_rule!<expr>" -> canonical "bp_rule <expr>".
		if b.Type == "service" && lk == "check_command" && strings.HasPrefix(strings.ToLower(v), "bp_rule!") {
			expr := strings.TrimSpace(v[len("bp_rule!"):])
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "converted",
				Category: "bp_rule",
				Object:   objLabel,
				Before:   "check_command " + v,
				After:    "bp_rule " + expr,
				Message:  "Converted legacy Shinken `check_command bp_rule!...` into canonical `bp_rule` directive.",
			})
			setEntry("bp_rule", expr)
			continue
		}

		// Legacy directive aliases -> canonical Shinken-Go names.
		switch lk {
		case "normal_check_interval":
			nv := scaleIntervalValue(v, intervalScale)
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "converted", Category: "directive", Object: objLabel,
				Before: "normal_check_interval " + v, After: "check_interval " + nv,
				Message: "Renamed legacy Nagios `normal_check_interval` to `check_interval`.",
			})
			setEntry("check_interval", nv)
			continue
		case "retry_check_interval":
			nv := scaleIntervalValue(v, intervalScale)
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "converted", Category: "directive", Object: objLabel,
				Before: "retry_check_interval " + v, After: "retry_interval " + nv,
				Message: "Renamed legacy Nagios `retry_check_interval` to `retry_interval`.",
			})
			setEntry("retry_interval", nv)
			continue
		case "criticity":
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "converted", Category: "directive", Object: objLabel,
				Before: "criticity " + v, After: "business_impact " + v,
				Message: "Renamed legacy Shinken `criticity` to `business_impact`.",
			})
			setEntry("business_impact", v)
			continue
		case "criticity_modulations":
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "converted", Category: "directive", Object: objLabel,
				Before: "criticity_modulations " + v, After: "business_impact_modulations " + v,
				Message: "Renamed legacy Shinken `criticity_modulations` to `business_impact_modulations`.",
			})
			setEntry("business_impact_modulations", v)
			continue
		case "check_interval", "retry_interval", "notification_interval", "first_notification_delay":
			nv := scaleIntervalValue(v, intervalScale)
			setEntry(lk, nv)
			continue
		case "hostgroup_name":
			if b.Type == "host" {
				setEntry("hostgroups", v)
				continue
			}
		case "hostgroups":
			if b.Type == "service" || b.Type == "hostdependency" || b.Type == "servicedependency" || b.Type == "hostescalation" || b.Type == "serviceescalation" {
				setEntry("hostgroup_name", v)
				continue
			}
		case "service_groups":
			setEntry("servicegroups", v)
			continue
		case "contactgroups":
			if b.Type == "host" || b.Type == "service" || b.Type == "hostescalation" || b.Type == "serviceescalation" {
				setEntry("contact_groups", v)
				continue
			}
		case "contact_groups":
			if b.Type == "contact" {
				setEntry("contactgroups", v)
				continue
			}
		}

		// Strip obsolete Nagios/Python-Shinken directives cleanly while preserving all supported ones.
		if b.Type != "timeperiod" && legacyNoopDirectives[lk] {
			if lk == "poller_tag" || lk == "reactionner_tag" {
				report.Warnings = append(report.Warnings, MigrationItem{
					Severity: "warning",
					Category: "directive",
					Object:   objLabel,
					Before:   fmt.Sprintf("%s %s", lk, v),
					Message:  fmt.Sprintf("Legacy `%s` is replaced by Realms in Shinken-Go; assign `realm` instead if pollers/reactionners need segmentation.", lk),
				})
			} else {
				report.Conversions = append(report.Conversions, MigrationItem{
					Severity: "dropped",
					Category: "directive",
					Object:   objLabel,
					Before:   fmt.Sprintf("%s %s", lk, v),
					Message:  fmt.Sprintf("Removed obsolete legacy directive `%s` (handled automatically by Shinken-Go).", lk),
				})
			}
			continue
		}

		// Keep original directive (preserving case for timeperiod keys & _CUSTOM_VARS).
		outKey := lk
		if b.Type == "timeperiod" || strings.HasPrefix(k, "_") {
			outKey = k
		}
		setEntry(outKey, v)
	}

	// Format block neatly with aligned columns.
	maxKey := 0
	for _, e := range entries {
		if len(e.key) > maxKey {
			maxKey = len(e.key)
		}
	}
	if maxKey > 32 {
		maxKey = 32
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "define %s {\n", b.Type)
	for _, e := range entries {
		pad := maxKey - len(e.key) + 1
		if pad < 1 {
			pad = 1
		}
		fmt.Fprintf(&sb, "    %s%s%s\n", e.key, strings.Repeat(" ", pad), e.val)
	}
	sb.WriteString("}\n")
	return sb.String()
}

func scaleIntervalValue(val string, intervalScale int) string {
	v := strings.TrimSpace(val)
	if v == "" || strings.EqualFold(v, "null") || strings.ContainsAny(v, "smh") {
		return v
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return v
	}
	totalSecs := int(n * float64(intervalScale))
	if intervalScale <= 1 {
		return v
	}
	if totalSecs == 0 {
		return "0s"
	}
	if totalSecs%3600 == 0 {
		return fmt.Sprintf("%dh", totalSecs/3600)
	}
	if totalSecs%60 == 0 {
		return fmt.Sprintf("%dm", totalSecs/60)
	}
	return fmt.Sprintf("%ds", totalSecs)
}

func blockLabel(b *config.RawBlock) string {
	for _, key := range []string{
		"host_name", "service_description", "command_name", "contact_name",
		"timeperiod_name", "hostgroup_name", "servicegroup_name", "contactgroup_name",
		"realm_name", "notificationway_name", "trigger_name", "discoveryrule_name",
		"checkmodulation_name", "resultmodulation_name", "businessimpactmodulation_name",
		"macromodulation_name", b.Type + "_name", "name",
	} {
		if v := getStr(b, key); v != "" {
			return b.Type + ":" + v
		}
	}
	return b.Type
}

// convertLegacyCommandLine rewrites common Nagios/Shinken plugin command lines into
// pure-Go Shinken-Go builtin:// invocations while preserving custom scripts safely.
func convertLegacyCommandLine(objLabel, cmdLine string) (string, *MigrationItem, *MigrationItem) {
	trimmed := strings.TrimSpace(cmdLine)
	if trimmed == "" || strings.HasPrefix(strings.ToLower(trimmed), "builtin://") {
		return trimmed, nil, nil
	}

	lower := strings.ToLower(trimmed)

	// Detect classic Nagios shell mail notification pipelines (printf ... | mail ...).
	if strings.Contains(lower, "|") && (strings.Contains(lower, "/mail") || strings.Contains(lower, " mail ") || strings.Contains(lower, "mailx") || strings.Contains(lower, "sendmail")) {
		converted := "builtin://notify_smtp"
		return converted, &MigrationItem{
			Severity: "converted",
			Category: "plugin",
			Object:   objLabel,
			Before:   trimmed,
			After:    converted,
			Message:  "Converted legacy shell mail pipeline to built-in Go SMTP notifier (configure SHINKEN_SMTP_HOST / SHINKEN_SMTP_FROM, or switch to builtin://notify_log).",
		}, nil
	}

	tokens, err := macro.SplitCommandLine(trimmed)
	if err != nil {
		return trimmed, nil, &MigrationItem{
			Severity: "warning",
			Category: "plugin",
			Object:   objLabel,
			Before:   trimmed,
			Message:  fmt.Sprintf("Could not tokenize legacy command line (%v); preserved unchanged.", err),
		}
	}
	if len(tokens) == 0 {
		return trimmed, nil, nil
	}

	execTok := tokens[0]
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(execTok, `\`, "/")))
	// Strip "$USER1$/" prefix if filepath.Base didn't split due to Windows/Unix mix.
	if idx := strings.LastIndexAny(base, "/$"); idx >= 0 && strings.HasPrefix(execTok, "$") {
		if slash := strings.LastIndex(execTok, "/"); slash >= 0 {
			base = strings.ToLower(execTok[slash+1:])
		}
	}
	args := tokens[1:]

	switch base {
	case "check_http":
		// If legacy check_http uses -C <days> (certificate expiry), convert to builtin://check_tls!
		if certArgs, isCert := convertCheckHTTPToTLS(args); isCert {
			after := strings.TrimSpace("builtin://check_tls " + formatCommandArgs(certArgs))
			return after, &MigrationItem{
				Severity: "converted", Category: "plugin", Object: objLabel,
				Before: trimmed, After: after,
				Message: "Converted legacy `check_http -C` TLS expiry check to pure-Go `builtin://check_tls`.",
			}, nil
		}
		clean := filterPluginFlags(args, map[string]flagSpec{
			"-H": {takeArg: true}, "--hostname": {rename: "-H", takeArg: true},
			"-I": {rename: "-H", takeArg: true}, "--IP-address": {rename: "-H", takeArg: true},
			"-u": {takeArg: true}, "--url": {rename: "-u", takeArg: true},
			"-p": {takeArg: true}, "--port": {rename: "-p", takeArg: true},
			"-e": {takeArg: true}, "--expect": {rename: "-e", takeArg: true},
			"-s": {takeArg: true}, "--string": {rename: "-s", takeArg: true},
			"-w": {takeArg: true}, "--warning": {rename: "-w", takeArg: true},
			"-c": {takeArg: true}, "--critical": {rename: "-c", takeArg: true},
			"-S": {takeArg: false}, "--ssl": {rename: "-S", takeArg: false},
			"-k": {takeArg: false},
		}, map[string]bool{"-t": true, "--timeout": true, "-f": true, "--onredirect": true})
		after := strings.TrimSpace("builtin://check_http " + formatCommandArgs(clean))
		return after, &MigrationItem{
			Severity: "converted", Category: "plugin", Object: objLabel,
			Before: trimmed, After: after,
			Message: "Converted legacy `check_http` plugin to pure-Go `builtin://check_http`.",
		}, nil

	case "check_tcp":
		clean := filterPluginFlags(args, map[string]flagSpec{
			"-H": {takeArg: true}, "--hostname": {rename: "-H", takeArg: true},
			"-p": {takeArg: true}, "--port": {rename: "-p", takeArg: true},
			"-w": {takeArg: true}, "--warning": {rename: "-w", takeArg: true},
			"-c": {takeArg: true}, "--critical": {rename: "-c", takeArg: true},
		}, map[string]bool{"-t": true, "--timeout": true})
		after := strings.TrimSpace("builtin://check_tcp " + formatCommandArgs(clean))
		return after, &MigrationItem{
			Severity: "converted", Category: "plugin", Object: objLabel,
			Before: trimmed, After: after,
			Message: "Converted legacy `check_tcp` plugin to pure-Go `builtin://check_tcp`.",
		}, nil

	case "check_dns":
		clean := filterPluginFlags(args, map[string]flagSpec{
			"-H": {takeArg: true}, "--hostname": {rename: "-H", takeArg: true},
			"-a": {takeArg: true}, "--expected-address": {rename: "-a", takeArg: true},
		}, map[string]bool{"-t": true, "--timeout": true, "-s": true, "--server": true})
		after := strings.TrimSpace("builtin://check_dns " + formatCommandArgs(clean))
		return after, &MigrationItem{
			Severity: "converted", Category: "plugin", Object: objLabel,
			Before: trimmed, After: after,
			Message: "Converted legacy `check_dns` plugin to pure-Go `builtin://check_dns`.",
		}, nil

	case "check_ping", "check_icmp":
		// Note: in check_ping, -p <count> means packets (map to -n <count>).
		specs := map[string]flagSpec{
			"-H": {takeArg: true}, "--hostname": {rename: "-H", takeArg: true},
			"-w": {takeArg: true}, "--warning": {rename: "-w", takeArg: true},
			"-c": {takeArg: true}, "--critical": {rename: "-c", takeArg: true},
			"-n": {takeArg: true},
			"-t": {takeArg: true}, "--timeout": {rename: "-t", takeArg: true},
		}
		if base == "check_ping" {
			specs["-p"] = flagSpec{rename: "-n", takeArg: true}
			specs["--packets"] = flagSpec{rename: "-n", takeArg: true}
		} else {
			specs["-p"] = flagSpec{takeArg: true}
		}
		clean := filterPluginFlags(args, specs, map[string]bool{"-4": false, "-6": false})
		after := strings.TrimSpace("builtin://check_icmp " + formatCommandArgs(clean))
		return after, &MigrationItem{
			Severity: "converted", Category: "plugin", Object: objLabel,
			Before: trimmed, After: after,
			Message: fmt.Sprintf("Converted legacy `%s` plugin to pure-Go `builtin://check_icmp`.", base),
		}, nil

	case "check_snmp":
		clean := filterPluginFlags(args, map[string]flagSpec{
			"-H": {takeArg: true}, "--hostname": {rename: "-H", takeArg: true},
			"-p": {takeArg: true}, "--port": {rename: "-p", takeArg: true},
			"-C": {takeArg: true}, "--community": {rename: "-C", takeArg: true},
			"-o": {takeArg: true}, "--oid": {rename: "-o", takeArg: true},
			"-w": {takeArg: true}, "--warning": {rename: "-w", takeArg: true},
			"-c": {takeArg: true}, "--critical": {rename: "-c", takeArg: true},
			"-s": {takeArg: true}, "--string": {rename: "-s", takeArg: true},
			"-l": {takeArg: true}, "--label": {rename: "-l", takeArg: true},
		}, map[string]bool{"-P": true, "--protocol": true, "-v": true, "-t": true, "--timeout": true})
		after := strings.TrimSpace("builtin://check_snmp " + formatCommandArgs(clean))
		return after, &MigrationItem{
			Severity: "converted", Category: "plugin", Object: objLabel,
			Before: trimmed, After: after,
			Message: "Converted legacy `check_snmp` plugin to pure-Go SNMPv2c `builtin://check_snmp`.",
		}, nil

	case "check_nrpe":
		clean := filterPluginFlags(args, map[string]flagSpec{
			"-H": {takeArg: true}, "--host": {rename: "-H", takeArg: true},
			"-p": {takeArg: true}, "--port": {rename: "-p", takeArg: true},
			"-c": {takeArg: true}, "--command": {rename: "-c", takeArg: true},
			"-a": {takeArg: true}, "--args": {rename: "-a", takeArg: true},
			"-n": {takeArg: false}, "--no-ssl": {rename: "-n", takeArg: false},
			"-S": {takeArg: false},
			"-k": {takeArg: false},
		}, map[string]bool{"-t": true, "--timeout": true, "-2": false, "-3": false})
		after := strings.TrimSpace("builtin://check_nrpe " + formatCommandArgs(clean))
		return after, &MigrationItem{
			Severity: "converted", Category: "plugin", Object: objLabel,
			Before: trimmed, After: after,
			Message: "Converted legacy `check_nrpe` plugin to pure-Go binary NRPE v2 `builtin://check_nrpe`.",
		}, nil

	case "check_ssl_cert":
		clean := filterPluginFlags(args, map[string]flagSpec{
			"-H": {takeArg: true}, "--host": {rename: "-H", takeArg: true},
			"-p": {takeArg: true}, "--port": {rename: "-p", takeArg: true},
			"-w": {takeArg: true}, "--warning": {rename: "-w", takeArg: true},
			"-c": {takeArg: true}, "--critical": {rename: "-c", takeArg: true},
		}, map[string]bool{"-t": true, "--timeout": true})
		after := strings.TrimSpace("builtin://check_tls " + formatCommandArgs(clean))
		return after, &MigrationItem{
			Severity: "converted", Category: "plugin", Object: objLabel,
			Before: trimmed, After: after,
			Message: "Converted legacy `check_ssl_cert` plugin to pure-Go `builtin://check_tls`.",
		}, nil

	case "check_dummy":
		after := strings.TrimSpace("builtin://check_dummy " + formatCommandArgs(args))
		return after, &MigrationItem{
			Severity: "converted", Category: "plugin", Object: objLabel,
			Before: trimmed, After: after,
			Message: "Converted legacy `check_dummy` plugin to pure-Go `builtin://check_dummy`.",
		}, nil
	}

	return trimmed, nil, &MigrationItem{
		Severity: "warning",
		Category: "plugin",
		Object:   objLabel,
		Before:   trimmed,
		Message:  fmt.Sprintf("Custom external plugin %q preserved as-is; enable --allow-external-plugins --plugin-dir or replace with a builtin:// check.", base),
	}
}

type flagSpec struct {
	rename  string
	takeArg bool
}

func convertCheckHTTPToTLS(args []string) ([]string, bool) {
	hasCert := false
	var host, port, warnDays, critDays string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		switch tok {
		case "-C", "--certificate":
			hasCert = true
			if i+1 < len(args) {
				i++
				parts := strings.Split(args[i], ",")
				warnDays = strings.TrimSpace(parts[0])
				if len(parts) > 1 {
					critDays = strings.TrimSpace(parts[1])
				}
			}
		case "-H", "--hostname", "-I":
			if i+1 < len(args) {
				i++
				host = args[i]
			}
		case "-p", "--port":
			if i+1 < len(args) {
				i++
				port = args[i]
			}
		}
	}
	if !hasCert {
		return nil, false
	}
	var out []string
	if host != "" {
		out = append(out, "-H", host)
	}
	if port != "" {
		out = append(out, "-p", port)
	}
	if warnDays != "" {
		out = append(out, "-w", warnDays)
	}
	if critDays != "" {
		out = append(out, "-c", critDays)
	}
	return out, true
}

func filterPluginFlags(args []string, allowed map[string]flagSpec, dropWithArg map[string]bool) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		// Handle --flag=value form.
		flagName := tok
		inlineVal := ""
		hasInline := false
		if strings.HasPrefix(tok, "--") {
			if eq := strings.IndexByte(tok, '='); eq > 0 {
				flagName = tok[:eq]
				inlineVal = tok[eq+1:]
				hasInline = true
			}
		} else if len(tok) > 2 && strings.HasPrefix(tok, "-") {
			if spec, ok := allowed[tok[:2]]; ok && spec.takeArg {
				flagName = tok[:2]
				inlineVal = tok[2:]
				hasInline = true
			}
		}
		if spec, ok := allowed[flagName]; ok {
			name := flagName
			if spec.rename != "" {
				name = spec.rename
			}
			out = append(out, name)
			if spec.takeArg {
				if hasInline {
					out = append(out, inlineVal)
				} else if i+1 < len(args) {
					i++
					out = append(out, args[i])
				}
			}
			continue
		}
		if takesArg, drop := dropWithArg[flagName]; drop {
			if takesArg && !hasInline && i+1 < len(args) {
				i++
			}
			continue
		}
		// Keep positional arguments (e.g. $ARG1$ trailing args).
		if !strings.HasPrefix(tok, "-") {
			out = append(out, tok)
		}
	}
	return out
}

// formatCommandArgs joins argv tokens back into a command_line string, quoting
// only tokens that contain whitespace or quotes so macro.SplitCommandLine round-trips cleanly.
func formatCommandArgs(args []string) string {
	if len(args) == 0 {
		return ""
	}
	parts := make([]string, len(args))
	for i, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\r\n\"'") {
			escaped := strings.ReplaceAll(a, `"`, `\"`)
			parts[i] = `"` + escaped + `"`
		} else {
			parts[i] = a
		}
	}
	return strings.Join(parts, " ")
}

func getStr(b *config.RawBlock, key string) string {
	d, ok := b.Directives[key]
	if !ok {
		return ""
	}
	return strings.TrimSpace(d.Value)
}

func defaultStr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

func isTemplate(b *config.RawBlock) bool {
	reg, ok := b.Directives["register"]
	if !ok {
		return false
	}
	v := strings.TrimSpace(reg.Value)
	return v == "0" || strings.EqualFold(v, "false")
}

func copyMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
