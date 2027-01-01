// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/fsutil"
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

// MigratedFile holds one generated canonical Fushinban .cfg file.
type MigratedFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// MigrationReport summarizes an automated legacy Shinken/Nagios migration run.
type MigrationReport struct {
	SourceFormat   string                  `json:"source_format"` // "shinken-2.x" | "nagios" | "fushinban"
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
// produces canonical Fushinban .cfg files plus a structured migration report.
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

// WriteMigratedDirectory stages all generated canonical .cfg files from report into a
// temporary directory, validates the staged bundle via config.LoadDirectory, and only
// commits files into outDir (using os.OpenRoot, symlink rejection, and atomic writes)
// once validation succeeds so failed migrations never leave partial garbage in outDir.
func WriteMigratedDirectory(outDir string, report *MigrationReport) (config.ValidationResult, error) {
	if report == nil || len(report.Files) == 0 {
		return config.ValidationResult{}, fmt.Errorf("migration report contains no output files")
	}
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		return config.ValidationResult{}, fmt.Errorf("resolve output directory %s: %w", outDir, err)
	}

	type stagedFile struct {
		origPath string
		relPath  string
		content  []byte
	}
	staged := make([]stagedFile, 0, len(report.Files))
	for _, f := range report.Files {
		relPath, err := confinedRelativePath(absOut, f.Path)
		if err != nil {
			return config.ValidationResult{}, err
		}
		staged = append(staged, stagedFile{
			origPath: f.Path,
			relPath:  relPath,
			content:  []byte(f.Content),
		})
	}

	// Stage into a temporary directory and validate via config.LoadDirectory before
	// creating or modifying anything inside outDir.
	stageDir, err := os.MkdirTemp("", "fushinban-migrate-stage-*")
	if err != nil {
		return config.ValidationResult{}, fmt.Errorf("create migration staging dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(stageDir) }()

	if err := func() error {
		stageRoot, openErr := os.OpenRoot(stageDir)
		if openErr != nil {
			return fmt.Errorf("open migration staging root: %w", openErr)
		}
		defer func() { _ = stageRoot.Close() }()

		for _, sf := range staged {
			if err := ensureRootDir(stageRoot, filepath.Dir(sf.relPath)); err != nil {
				return fmt.Errorf("stage directory for %s: %w", sf.origPath, err)
			}
			if err := writeRootFileAtomic(stageRoot, sf.relPath, sf.content, 0o600); err != nil {
				return fmt.Errorf("stage %s: %w", sf.origPath, err)
			}
		}
		if err := ensureRootDir(stageRoot, "packs"); err != nil {
			return fmt.Errorf("stage packs directory: %w", err)
		}
		return nil
	}(); err != nil {
		return config.ValidationResult{}, err
	}

	_, val, err := config.LoadDirectory(stageDir)
	if err != nil {
		return val, err
	}

	// Validation succeeded: pre-flight destination targets inside outDir (rejecting
	// any symlink or directory collision before committing any file), then commit atomically.
	if err := os.MkdirAll(outDir, 0o750); err != nil {
		return val, fmt.Errorf("create output directory %s: %w", outDir, err)
	}
	if resolved, evalErr := filepath.EvalSymlinks(absOut); evalErr == nil {
		absOut = resolved
	}
	absOut = filepath.Clean(absOut)

	root, err := os.OpenRoot(absOut)
	if err != nil {
		return val, fmt.Errorf("open output root %s: %w", absOut, err)
	}
	defer func() { _ = root.Close() }()

	for _, sf := range staged {
		if err := checkRootDirNoSymlink(root, filepath.Dir(sf.relPath)); err != nil {
			return val, fmt.Errorf("validate directory for %s: %w", sf.origPath, err)
		}
		if info, lerr := root.Lstat(sf.relPath); lerr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return val, fmt.Errorf("migrated output path %q is a symlink", sf.origPath)
			}
			if info.IsDir() {
				return val, fmt.Errorf("migrated output path %q is a directory", sf.origPath)
			}
		} else if !errors.Is(lerr, os.ErrNotExist) {
			return val, fmt.Errorf("stat %s: %w", sf.origPath, lerr)
		}
	}
	if err := checkRootDirNoSymlink(root, "packs"); err != nil {
		return val, fmt.Errorf("validate packs directory: %w", err)
	}

	for _, sf := range staged {
		if err := ensureRootDir(root, filepath.Dir(sf.relPath)); err != nil {
			return val, fmt.Errorf("create directory for %s: %w", sf.origPath, err)
		}
		if err := writeRootFileAtomic(root, sf.relPath, sf.content, 0o600); err != nil {
			return val, fmt.Errorf("write %s: %w", sf.origPath, err)
		}
	}
	if err := ensureRootDir(root, "packs"); err != nil {
		return val, fmt.Errorf("create packs directory: %w", err)
	}
	return val, nil
}

func checkRootDirNoSymlink(root *os.Root, relDir string) error {
	clean := filepath.Clean(relDir)
	if clean == "." || clean == "" {
		return nil
	}
	parts := strings.Split(clean, string(os.PathSeparator))
	cur := ""
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if cur == "" {
			cur = p
		} else {
			cur = filepath.Join(cur, p)
		}
		if info, err := root.Lstat(cur); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("directory %q is a symlink", cur)
			}
			if !info.IsDir() {
				return fmt.Errorf("path %q is not a directory", cur)
			}
			continue
		} else if errors.Is(err, os.ErrNotExist) {
			return nil
		} else {
			return err
		}
	}
	return nil
}

func confinedRelativePath(absOut, relPath string) (string, error) {
	trimmed := strings.TrimSpace(relPath)
	if trimmed == "" || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) {
		return "", fmt.Errorf("invalid migrated output path %q", relPath)
	}
	native := filepath.FromSlash(trimmed)
	if filepath.IsAbs(native) {
		return "", fmt.Errorf("migrated output path %q must be relative", relPath)
	}
	target := filepath.Clean(filepath.Join(absOut, native))
	rel, err := filepath.Rel(absOut, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("migrated output path %q escapes output directory", relPath)
	}
	return rel, nil
}

func ensureRootDir(root *os.Root, relDir string) error {
	clean := filepath.Clean(relDir)
	if clean == "." || clean == "" {
		return nil
	}
	parts := strings.Split(clean, string(os.PathSeparator))
	cur := ""
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if cur == "" {
			cur = p
		} else {
			cur = filepath.Join(cur, p)
		}
		if info, err := root.Lstat(cur); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("directory %q is a symlink", cur)
			}
			if !info.IsDir() {
				return fmt.Errorf("path %q is not a directory", cur)
			}
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := root.Mkdir(cur, 0o750); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return nil
}

func writeRootFileAtomic(root *os.Root, relPath string, data []byte, perm os.FileMode) error {
	return fsutil.WriteFileAtomicInRoot(root, relPath, data, perm)
}

const default24x7TimeperiodBlock = `define timeperiod {
    timeperiod_name 24x7
    alias           24 Hours A Day, 7 Days A Week (auto-generated)
    sunday          00:00-24:00
    monday          00:00-24:00
    tuesday         00:00-24:00
    wednesday       00:00-24:00
    thursday        00:00-24:00
    friday          00:00-24:00
    saturday        00:00-24:00
}
`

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
			Message:  fmt.Sprintf("Normalized numeric check/retry/notification intervals by interval_length=%ds into explicit Fushinban durations.", raw.IntervalLength),
		})
	} else if raw.IntervalLength == 0 && report.SourceFormat != "fushinban" {
		// Legacy Nagios/Shinken configs default interval_length to 60 seconds when omitted.
		intervalScale = 60
		report.IntervalLength = 60
		report.Conversions = append(report.Conversions, MigrationItem{
			Severity: "converted",
			Category: "interval",
			Object:   "global",
			Before:   "interval_length (omitted; Nagios default=60)",
			After:    "explicit durations scaled by 60s",
			Message:  "Defaulted omitted legacy interval_length to 60s and normalized numeric intervals into explicit Fushinban durations.",
		})
	}

	userMacros := copyMap(raw.UserMacros)
	buckets := make(map[string][]string)

	needExternalPluginNote := false
	has24x7 := false
	for _, b := range raw.Blocks {
		if b.Type == "timeperiod" && strings.EqualFold(getStr(b, "timeperiod_name"), "24x7") {
			has24x7 = true
		}
	}

	for _, b := range raw.Blocks {
		if name, renamed := config.CurrentType(b); renamed {
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "converted",
				Category: "directive",
				Object:   blockLabel(b),
				Before:   "define " + b.Type,
				After:    "define " + name,
				Message:  fmt.Sprintf("Renamed `define %s`: this object only exists in Fushinban.", b.Type),
			})
			own := *b
			own.Type = name
			b = &own
		}
		spec, known := config.LookupObjectSpec(b.Type)
		if !known {
			report.Warnings = append(report.Warnings, MigrationItem{
				Severity: "warning",
				Category: "directive",
				Object:   b.Type,
				Message:  fmt.Sprintf("Legacy object type %q (from %s:%d) is not used by Fushinban and was omitted.", b.Type, filepath.Base(b.File), b.Line),
			})
			continue
		}

		if spec.LegacyOnly {
			switch b.Type {
			case "module":
				handleLegacyModule(b, report)
			case "trigger":
				report.Warnings = append(report.Warnings, MigrationItem{
					Severity: "warning",
					Category: "trigger",
					Object:   blockLabel(b),
					Before:   "define trigger (Python)",
					After:    "define fushinban_trigger",
					Message:  "Code in Python cannot run here: write a declarative `define fushinban_trigger { condition ...; action ... }` instead.",
				})
			}
			continue
		}

		if spec.Category == config.ObjectCategorySatellite && !opts.IncludeSatellites {
			name := defaultStr(getStr(b, b.Type+"_name"), b.Type)
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "mapped",
				Category: "module",
				Object:   b.Type + ":" + name,
				Before:   fmt.Sprintf("define %s { %s_name %s }", b.Type, b.Type, name),
				After:    "fushinban all-in-one (automatic loopback 6-daemon wiring)",
				Message:  fmt.Sprintf("Omitted legacy %s daemon block for all-in-one mode (pass --target-mode=cluster to retain distributed satellites).", b.Type),
			})
			continue
		}

		bucket, ok := config.CanonicalFileFor(b.Type, isTemplate(b))
		if !ok || bucket == "" {
			report.Warnings = append(report.Warnings, MigrationItem{
				Severity: "warning",
				Category: "directive",
				Object:   b.Type,
				Message:  fmt.Sprintf("Object type %q (from %s:%d) has no canonical output bucket and was omitted.", b.Type, filepath.Base(b.File), b.Line),
			})
			continue
		}
		rendered := renderNormalizedBlock(b, intervalScale, opts, report, &needExternalPluginNote)
		buckets[bucket] = append(buckets[bucket], rendered)
	}

	if !has24x7 && !opts.SkipDefaultTimePeriod && len(buckets["timeperiods.cfg"]) == 0 && (len(buckets["hosts.cfg"]) > 0 || len(buckets["services.cfg"]) > 0) {
		buckets["timeperiods.cfg"] = append(buckets["timeperiods.cfg"], default24x7TimeperiodBlock)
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
			Message:  "One or more custom external plugin commands were preserved unchanged. Run Fushinban with --allow-external-plugins --plugin-dir <dir> (or replace them with builtin:// checks) so pollers can execute them.",
		})
	}

	// Deterministic canonical ordering derived from config.AllObjectSpecs.
	orderedNames := canonicalOutputOrder(buckets)

	var mainBuf strings.Builder
	fmt.Fprintf(&mainBuf, "# Fushinban configuration (auto-migrated from %s)\n", report.SourceFormat)
	var globalKeys []string
	for k, v := range raw.GlobalSettings {
		if supportedRuntimeGlobalDirectives[k] && strings.TrimSpace(v) != "" {
			globalKeys = append(globalKeys, k)
		}
	}
	sort.Strings(globalKeys)
	for _, k := range globalKeys {
		fmt.Fprintf(&mainBuf, "%s=%s\n", k, raw.GlobalSettings[k])
	}
	if len(globalKeys) > 0 {
		mainBuf.WriteString("\n")
	}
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
	fmt.Fprintf(&combinedBuf, "# Fushinban converted configuration (source format: %s)\n", report.SourceFormat)
	for _, k := range globalKeys {
		fmt.Fprintf(&combinedBuf, "%s=%s\n", k, raw.GlobalSettings[k])
	}
	if len(globalKeys) > 0 {
		combinedBuf.WriteString("\n")
	}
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

	// Validate the converted configuration immediately using the real Fushinban compiler.
	valMap := make(map[string]string, len(outFiles)+2)
	if len(globalKeys) > 0 || len(macroKeys) > 0 {
		var mBuf strings.Builder
		for _, k := range globalKeys {
			fmt.Fprintf(&mBuf, "%s=%s\n", k, raw.GlobalSettings[k])
		}
		for _, k := range macroKeys {
			fmt.Fprintf(&mBuf, "%s=%s\n", k, userMacros[k])
		}
		valMap["00-macros.cfg"] = mBuf.String()
	}
	if opts.SkipDefaultTimePeriod && !has24x7 {
		// Seed a stub 24x7 timeperiod only in validation input when caller intentionally omitted it
		// (e.g., importing into a live Arbiter that already supplies 24x7).
		valMap["__stub_24x7.cfg"] = default24x7TimeperiodBlock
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

var supportedRuntimeGlobalDirectives = map[string]bool{
	"enable_notifications":                        true,
	"enable_event_handlers":                       true,
	"enable_flap_detection":                       true,
	"execute_host_checks":                         true,
	"execute_service_checks":                      true,
	"accept_passive_host_checks":                  true,
	"accept_passive_service_checks":               true,
	"check_host_freshness":                        true,
	"check_service_freshness":                     true,
	"host_freshness_check_interval":               true,
	"service_freshness_check_interval":            true,
	"additional_freshness_latency":                true,
	"process_performance_data":                    true,
	"obsess_over_hosts":                           true,
	"obsess_over_services":                        true,
	"host_check_timeout":                          true,
	"service_check_timeout":                       true,
	"service_check_timeout_state":                 true,
	"notification_timeout":                        true,
	"event_handler_timeout":                       true,
	"cached_host_check_horizon":                   true,
	"host_down_disable_service_checks":            true,
	"service_skip_check_dependency_status":        true,
	"service_skip_check_parent_status":            true,
	"service_skip_check_host_down_status":         true,
	"host_skip_check_dependency_status":           true,
	"allow_empty_hostgroup_assignment":            true,
	"soft_state_dependencies":                     true,
	"auto_reschedule_checks":                      true,
	"auto_rescheduling_interval":                  true,
	"auto_rescheduling_window":                    true,
	"enable_predictive_host_dependency_checks":    true,
	"enable_predictive_service_dependency_checks": true,
	"max_concurrent_checks":                       true,
	"max_check_result_file_age":                   true,
	"use_retained_program_state":                  true,
	"use_retained_scheduling_info":                true,
	"retained_host_attribute_mask":                true,
	"retained_service_attribute_mask":             true,
	"illegal_object_name_chars":                   true,
	"illegal_macro_output_chars":                  true,
	"use_regexp_matching":                         true,
	"use_true_regexp_matching":                    true,
	"enable_environment_macros":                   true,
	"keep_unknown_macros":                         true,
	"use_timezone":                                true,
	"date_format":                                 true,
	"admin_email":                                 true,
	"admin_pager":                                 true,
	"passive_host_checks_are_soft":                true,
	"translate_passive_host_checks":               true,
	"global_host_event_handler":                   true,
	"global_service_event_handler":                true,
	"ocsp_command":                                true,
	"ochp_command":                                true,
	"log_rotation_method":                         true,
	"log_notifications":                           true,
	"log_service_retries":                         true,
	"log_host_retries":                            true,
	"log_event_handlers":                          true,
	"log_initial_states":                          true,
	"log_external_commands":                       true,
	"log_passive_checks":                          true,
	"log_long_plugin_output":                      true,
	"escape_html_tags":                            true,
}

func canonicalOutputOrder(buckets map[string][]string) []string {
	seen := make(map[string]bool)
	var order []string
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		if len(buckets[name]) > 0 {
			order = append(order, name)
		}
	}
	for _, spec := range config.AllObjectSpecs() {
		if spec.Type == "host" && spec.TemplateFile != "" {
			add(spec.TemplateFile)
		}
		add(spec.CanonicalFile)
		if spec.TemplateFile != "" {
			add(spec.TemplateFile)
		}
	}
	var extras []string
	for name := range buckets {
		if !seen[name] && len(buckets[name]) > 0 {
			extras = append(extras, name)
		}
	}
	sort.Strings(extras)
	return append(order, extras...)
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
		if spec, ok := config.LookupObjectSpec(b.Type); ok {
			if spec.LegacyOnly {
				hasShinkenMarker = true
				hasLegacyMarker = true
			} else if spec.Category == config.ObjectCategorySatellite || spec.Category == config.ObjectCategoryModulation || b.Type == "realm" || b.Type == "notificationway" || b.Type == "discoveryrule" {
				hasShinkenMarker = true
			}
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
		return "fushinban"
	}
	if hasShinkenMarker {
		return "shinken-2.x"
	}
	return "nagios"
}

func isDatabaseModule(modType string) bool {
	for _, kind := range []string{"retention", "pickle", "sqlite", "mongodb", "ndodb", "merlin", "couchdb", "redis", "memcache"} {
		if strings.Contains(modType, kind) {
			return true
		}
	}
	return false
}

// databaseFor tells which FUSHINBAN_DATABASE_URL replaces a module that kept data.
func databaseFor(modType string) string {
	switch {
	case strings.Contains(modType, "mongodb"):
		return "MongoDB, as a replica set (FUSHINBAN_DATABASE_URL=mongodb://...)"
	case strings.Contains(modType, "oracle"):
		return "Oracle (FUSHINBAN_DATABASE_URL=oracle://...)"
	case strings.Contains(modType, "mysql"), strings.Contains(modType, "merlin"), strings.Contains(modType, "ndodb"):
		return "MySQL or MariaDB (FUSHINBAN_DATABASE_URL=mysql://... or mariadb://...)"
	case strings.Contains(modType, "sqlite"):
		return "SQLite, for all-in-one only (FUSHINBAN_DATABASE_URL=sqlite:/path/to/file), or any other database"
	default:
		return "the database (FUSHINBAN_DATABASE_URL): PostgreSQL, MySQL, MariaDB, MongoDB, Oracle, or SQLite for all-in-one"
	}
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
	case isDatabaseModule(modType):
		mapped = "State, history and retention in " + databaseFor(modType)
	case strings.Contains(modType, "nsca") || strings.Contains(lowerName, "nsca"):
		mapped = "Built-in Receiver binary NSCA v3 server (--nsca-addr :5667)"
	case strings.Contains(modType, "named_pipe") || strings.Contains(modType, "named-pipe") || strings.Contains(lowerName, "commandfile"):
		mapped = "Built-in Receiver --command-file watcher & POST /api/v1/commands/raw"
	case strings.Contains(modType, "status_dat") || strings.Contains(modType, "status-dat") || strings.Contains(lowerName, "status-dat") || strings.Contains(lowerName, "status_dat"):
		mapped = "Built-in Broker module `status-dat` (enable via FUSHINBAN_BROKER_MODULES=status-dat)"
	case strings.Contains(modType, "nagios_log") || strings.Contains(modType, "nagios-log") || strings.Contains(lowerName, "nagios-log") || strings.Contains(lowerName, "nagios_log") || strings.Contains(modType, "simple_log") || strings.Contains(modType, "simple-log") || strings.Contains(lowerName, "simple-log"):
		mapped = "Built-in Broker module `nagios-log` / `simple-log` (enable via FUSHINBAN_BROKER_MODULES=nagios-log)"
	case strings.Contains(modType, "service_perfdata") || strings.Contains(modType, "service-perfdata") || strings.Contains(lowerName, "service-perfdata"):
		mapped = "Built-in Broker module `service-perfdata` (enable via FUSHINBAN_BROKER_MODULES=service-perfdata)"
	case strings.Contains(modType, "host_perfdata") || strings.Contains(modType, "host-perfdata") || strings.Contains(lowerName, "host-perfdata"):
		mapped = "Built-in Broker module `host-perfdata` (enable via FUSHINBAN_BROKER_MODULES=host-perfdata)"
	case strings.Contains(modType, "perfdata_file") || strings.Contains(modType, "perfdata-file") || strings.Contains(lowerName, "perfdata-file"):
		mapped = "Built-in Broker module `perfdata-file` (enable via FUSHINBAN_BROKER_MODULES=perfdata-file)"
	case strings.Contains(modType, "syslog") || strings.Contains(lowerName, "syslog"):
		mapped = "Built-in Broker module `syslog` (enable via FUSHINBAN_BROKER_MODULES=syslog)"
	case strings.Contains(modType, "graphite"):
		mapped = "Built-in Broker module `graphite` (enable via FUSHINBAN_BROKER_MODULES=graphite)"
	case strings.Contains(modType, "influx"):
		mapped = "Built-in Broker module `influxdb` (enable via FUSHINBAN_BROKER_MODULES=influxdb)"
	case strings.Contains(modType, "npcd") || strings.Contains(modType, "pnp"):
		mapped = "Built-in measurements and hourly averages in the database + Prometheus /metrics"
	case strings.Contains(modType, "log"):
		mapped = "Built-in structured slog + history and audit log in the database"
	case strings.Contains(modType, "ldap") || strings.Contains(modType, "active_directory") || strings.Contains(modType, "auth"):
		mapped = "Built-in JWT/RBAC Users CRUD + OIDC/OAuth2 SSO (FUSHINBAN_OIDC_*)"
	}

	if mapped != "" {
		report.Conversions = append(report.Conversions, MigrationItem{
			Severity: "mapped",
			Category: "module",
			Object:   "module:" + name,
			Before:   fmt.Sprintf("define module { module_name %s; module_type %s }", name, modType),
			After:    mapped,
			Message:  fmt.Sprintf("Replaced legacy Shinken Python module %q with native Fushinban capability.", name),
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
