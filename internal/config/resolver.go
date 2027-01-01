// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

// ValidationIssue aliases domain.ValidationIssue so RPC and config share one definition.
type ValidationIssue = domain.ValidationIssue

// ValidationResult summarizes config compilation and validation.
type ValidationResult struct {
	Valid    bool              `json:"valid"`
	Errors   []ValidationIssue `json:"errors"`
	Warnings []ValidationIssue `json:"warnings"`
	Counts   map[string]int    `json:"counts"`
	Hash     string            `json:"hash,omitempty"`
}

// objectBuilder coordinates multi-pass resolution of flattened RawBlocks into a
// CompiledConfig across standalone objects, hosts, services, extinfo overlays,
// and relational definitions (dependencies and escalations).
type objectBuilder struct {
	cfg          *CompiledConfig
	intervalUnit time.Duration
	defaultTP    string
	issues       []ValidationIssue
	warns        []ValidationIssue

	// Staged blocks collected during Pass 1 for ordered downstream passes.
	hostBlocks []*RawBlock
	svcBlocks  []*RawBlock
	// serviceParents holds the parents directives until every service is known.
	serviceParents map[domain.ServiceKey][]string
	hdepBlocks     []*RawBlock
	sdepBlocks     []*RawBlock
	hescBlocks     []*RawBlock
	sescBlocks     []*RawBlock
	escBlocks      []*RawBlock
	hostExtBlocks  []*RawBlock
	svcExtBlocks   []*RawBlock

	seenDiscoveryRules   map[string]bool
	seenCollectorSources map[string]bool
	seenSatellites       map[string]bool
	targetIdx            *hostTargetIndex

	flap commonFlapThresholds
	// commandDefaults are what objects take from their check_command.
	commandDefaults map[string]commandDefaults
	// serviceRules are what hosts ask for their services.
	serviceRules map[string]*hostServiceRules
	// hostEscalations and serviceEscalations are the escalations that objects name.
	hostEscalations    map[string][]string
	serviceEscalations map[domain.ServiceKey][]string
	// serviceOrigins tells which definition gave each service.
	serviceOrigins map[domain.ServiceKey]*serviceOrigin
	// serviceMasters holds the service_dependencies directives.
	serviceMasters map[domain.ServiceKey][]string
	// ruleOptions are the notification options that business rules give to their objects.
	ruleOptions map[domain.ServiceKey]ruleNotificationOptions
	// hostGroupRealms are the realms that host groups give to their members.
	hostGroupRealms map[string]string
	// hasServiceSLA records whether any service configured fushinban_sla_target > 0.
	hasServiceSLA bool
}

// commonFlapThresholds are the flap thresholds of the objects that have none.
type commonFlapThresholds struct{ hostLow, hostHigh, serviceLow, serviceHigh float64 }

type commandDefaults struct {
	pollerTag string
	timeout   time.Duration
}

func extractHostTemplates(blocks []*RawBlock) map[string]bool {
	templates := make(map[string]bool)
	for _, blk := range blocks {
		if blk.Type == "host" {
			if tname := getStr(blk, "name"); tname != "" {
				templates[tname] = true
			}
		}
	}
	return templates
}

func buildObjectsWithTemplates(raw *RawConfig, blocks []*RawBlock, hostTemplates map[string]bool) (*CompiledConfig, []ValidationIssue, []ValidationIssue) {
	b := newObjectBuilder(raw, hostTemplates)
	return b.build(blocks)
}

func newObjectBuilder(raw *RawConfig, hostTemplates map[string]bool) *objectBuilder {
	if hostTemplates == nil {
		hostTemplates = extractHostTemplates(raw.Blocks)
	}
	cfg := &CompiledConfig{
		Source:                 raw.Source,
		IntervalLength:         1,
		UserMacros:             copyMap(raw.UserMacros),
		Commands:               make(map[string]domain.Command),
		Contacts:               make(map[string]domain.Contact),
		NotificationWays:       make(map[string]domain.NotificationWay),
		ContactGrp:             make(map[string]domain.ContactGroup),
		HostGrp:                make(map[string]domain.HostGroup),
		ServiceGrp:             make(map[string]domain.ServiceGroup),
		TimePeriod:             make(map[string]domain.TimePeriod),
		Realms:                 make(map[string]domain.Realm),
		Hosts:                  make(map[string]domain.Host),
		Services:               make(map[domain.ServiceKey]domain.Service),
		CheckMods:              make(map[string]domain.CheckModulation),
		ResultMods:             make(map[string]domain.ResultModulation),
		BIMods:                 make(map[string]domain.BusinessImpactModulation),
		MacroMods:              make(map[string]domain.MacroModulation),
		Triggers:               make(map[string]domain.Trigger),
		HostTemplates:          hostTemplates,
		HostInheritedTemplates: make(map[string]map[string]bool),
	}

	b := &objectBuilder{
		cfg:                  cfg,
		intervalUnit:         time.Second,
		seenDiscoveryRules:   make(map[string]bool),
		seenCollectorSources: make(map[string]bool),
		seenSatellites:       make(map[string]bool),
		commandDefaults:      make(map[string]commandDefaults),
		serviceRules:         make(map[string]*hostServiceRules),
		hostEscalations:      make(map[string][]string),
		serviceEscalations:   make(map[domain.ServiceKey][]string),
		serviceMasters:       make(map[domain.ServiceKey][]string),
		ruleOptions:          make(map[domain.ServiceKey]ruleNotificationOptions),
		hostGroupRealms:      make(map[string]string),
	}

	if raw.IntervalLength > 0 {
		cfg.IntervalLength = raw.IntervalLength
		b.intervalUnit = time.Duration(raw.IntervalLength) * time.Second
	} else if rawIL := strings.TrimSpace(raw.GlobalSettings["interval_length"]); rawIL != "" {
		b.issues = append(b.issues, ValidationIssue{
			Severity: "error",
			Object:   "global",
			Message:  fmt.Sprintf("invalid interval_length %q (must be a positive integer)", rawIL),
		})
	} else {
		if raw.assumed.length > 0 {
			cfg.IntervalLength = raw.assumed.length
			b.intervalUnit = time.Duration(raw.assumed.length) * time.Second
		}
		if raw.assumed.warning != "" {
			b.warns = append(b.warns, ValidationIssue{Severity: "warning", Object: "global", Message: raw.assumed.warning})
		}
	}

	globalErr := func(msg string) {
		b.issues = append(b.issues, ValidationIssue{
			Severity: "error",
			Object:   "global",
			Message:  msg,
		})
	}
	cfg.GlobalSettings = parseGlobalSettings(raw.GlobalSettings, globalErr)
	cfg.GlobalSettings.Files.MainConfig, cfg.GlobalSettings.Files.InUse = raw.MainFile, raw.UseMainFiles
	b.flap = commonFlapThresholds{
		hostLow:     parseGlobalFloat(raw.GlobalSettings, "low_host_flap_threshold", 5, globalErr),
		hostHigh:    parseGlobalFloat(raw.GlobalSettings, "high_host_flap_threshold", 20, globalErr),
		serviceLow:  parseGlobalFloat(raw.GlobalSettings, "low_service_flap_threshold", 5, globalErr),
		serviceHigh: parseGlobalFloat(raw.GlobalSettings, "high_service_flap_threshold", 20, globalErr),
	}
	for _, msg := range globalSettingsWithoutEffect(raw.GlobalSettings, globalErr) {
		b.warns = append(b.warns, ValidationIssue{Severity: "warning", Object: "global", Message: msg})
	}

	b.warns = append(b.warns, checkGlobalDirectives(raw.GlobalSettings)...)
	return b
}

func parseGlobalBool(settings map[string]string, key string, onErr func(msg string)) *bool {
	raw, ok := settings[key]
	if !ok {
		return nil
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var v bool
	switch strings.ToLower(raw) {
	case "1", "true", "yes", "on":
		v = true
	case "0", "false", "no", "off":
		v = false
	default:
		if onErr != nil {
			onErr(fmt.Sprintf("invalid boolean for global directive %s: %q", key, raw))
		}
		return nil
	}
	return &v
}

// parseGlobalTimeout parses a Nagios/Shinken global timeout directive.
// Per Nagios specification, numeric timeouts are always in seconds (never
// scaled by interval_length); Go duration strings (e.g. "30s", "2m") are also accepted.
// parseGlobalTimeoutPtr keeps an explicit zero apart from a directive left out.
func parseGlobalTimeoutPtr(settings map[string]string, key string, onErr func(msg string)) *time.Duration {
	if strings.TrimSpace(settings[key]) == "" {
		return nil
	}
	d := parseGlobalTimeout(settings, key, onErr)
	return &d
}

func parseGlobalTimeout(settings map[string]string, key string, onErr func(msg string)) time.Duration {
	raw := strings.TrimSpace(settings[key])
	if raw == "" {
		return 0
	}
	if strings.ContainsAny(raw, "smhuµn") {
		d, err := time.ParseDuration(raw)
		if err != nil || d < 0 {
			if onErr != nil {
				onErr(fmt.Sprintf("invalid duration for global directive %s: %q", key, raw))
			}
			return 0
		}
		return d
	}
	n, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
		if onErr != nil {
			onErr(fmt.Sprintf("invalid seconds value for global directive %s: %q", key, raw))
		}
		return 0
	}
	product := n * float64(time.Second)
	if math.IsNaN(product) || math.IsInf(product, 0) || product >= float64(math.MaxInt64) {
		if onErr != nil {
			onErr(fmt.Sprintf("duration overflow for global directive %s: %q", key, raw))
		}
		return 0
	}
	return time.Duration(product)
}

func parseGlobalInt(settings map[string]string, key string, onErr func(msg string)) *int {
	raw, ok := settings[key]
	if !ok {
		return nil
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		if onErr != nil {
			onErr(fmt.Sprintf("invalid integer for global directive %s: %q", key, raw))
		}
		return nil
	}
	return &n
}

func parseGlobalIntVal(settings map[string]string, key string, onErr func(msg string)) int {
	if p := parseGlobalInt(settings, key, onErr); p != nil {
		return *p
	}
	return 0
}

// parseGlobalFloat reads a percentage. Like Nagios, 0 means the usual value.
func parseGlobalFloat(settings map[string]string, key string, fallback float64, onErr func(msg string)) float64 {
	raw := strings.TrimSpace(settings[key])
	if raw == "" {
		return fallback
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(f) || f < 0 || f > 100 {
		onErr(fmt.Sprintf("invalid percentage for global directive %s: %q", key, raw))
		return fallback
	}
	if f == 0 {
		return fallback
	}
	return f
}

func parseGlobalServiceState(settings map[string]string, key string, onErr func(msg string)) string {
	raw := strings.ToLower(strings.TrimSpace(settings[key]))
	if _, ok := domain.ServiceStateFromOption(raw); !ok && raw != "" {
		onErr(fmt.Sprintf("invalid state for global directive %s: %q (must be o, w, c or u)", key, raw))
		return ""
	}
	return raw
}

func parseGlobalTimezone(settings map[string]string, key string, onErr func(msg string)) string {
	raw := strings.TrimSpace(settings[key])
	if _, err := timeperiod.ResolveTimezone(raw); err != nil {
		onErr(fmt.Sprintf("invalid timezone for global directive %s: %q", key, raw))
		return ""
	}
	return raw
}

// globalSettingsWithoutEffect tells which directives ask for something that this program does not
// do. Existing configurations hold them: they are accepted, but not in silence.
func globalSettingsWithoutEffect(settings map[string]string, onErr func(msg string)) []string {
	var out []string
	report := func(asked bool, key, why string) {
		if asked {
			out = append(out, fmt.Sprintf("%s has no effect: %s", key, why))
		}
	}
	is := func(value bool, key string) bool {
		v := parseGlobalBool(settings, key, onErr)
		return v != nil && *v == value
	}
	report(parseGlobalIntVal(settings, "max_concurrent_checks", onErr) > 0, "max_concurrent_checks", workersOption)
	report(is(true, "log_long_plugin_output"), "log_long_plugin_output", "only the first line of an output is logged")
	report(is(false, "escape_html_tags"), "escape_html_tags", "the web console always escapes them")
	return out
}

func parseGlobalSettings(settings map[string]string, onErr func(msg string)) domain.GlobalSettings {
	if len(settings) == 0 {
		return domain.GlobalSettings{}
	}
	return domain.GlobalSettings{
		EnableNotifications:        parseGlobalBool(settings, "enable_notifications", onErr),
		EnableEventHandlers:        parseGlobalBool(settings, "enable_event_handlers", onErr),
		EnableFlapDetection:        parseGlobalBool(settings, "enable_flap_detection", onErr),
		ExecuteHostChecks:          parseGlobalBool(settings, "execute_host_checks", onErr),
		ExecuteServiceChecks:       parseGlobalBool(settings, "execute_service_checks", onErr),
		AcceptPassiveHostChecks:    parseGlobalBool(settings, "accept_passive_host_checks", onErr),
		AcceptPassiveServiceChecks: parseGlobalBool(settings, "accept_passive_service_checks", onErr),
		CheckHostFreshness:         parseGlobalBool(settings, "check_host_freshness", onErr),
		CheckServiceFreshness:      parseGlobalBool(settings, "check_service_freshness", onErr),
		HostFreshnessCheckInterval: parseGlobalTimeout(settings, "host_freshness_check_interval", onErr),
		ServiceFreshnessCheckInterval: cmp.Or(parseGlobalTimeout(settings, "service_freshness_check_interval", onErr),
			parseGlobalTimeout(settings, "freshness_check_interval", onErr)),
		AdditionalFreshnessLatency:       parseGlobalTimeout(settings, "additional_freshness_latency", onErr),
		ProcessPerformanceData:           parseGlobalBool(settings, "process_performance_data", onErr),
		ObsessOverHosts:                  parseGlobalBool(settings, "obsess_over_hosts", onErr),
		ObsessOverServices:               parseGlobalBool(settings, "obsess_over_services", onErr),
		HostCheckTimeout:                 parseGlobalTimeout(settings, "host_check_timeout", onErr),
		ServiceCheckTimeout:              parseGlobalTimeout(settings, "service_check_timeout", onErr),
		ServiceCheckTimeoutState:         parseGlobalServiceState(settings, "service_check_timeout_state", onErr),
		NotificationTimeout:              parseGlobalTimeout(settings, "notification_timeout", onErr),
		EventHandlerTimeout:              parseGlobalTimeout(settings, "event_handler_timeout", onErr),
		CachedServiceCheckHorizon:        parseGlobalTimeout(settings, "cached_service_check_horizon", onErr),
		CachedHostCheckHorizon:           parseGlobalTimeout(settings, "cached_host_check_horizon", onErr),
		HostDownDisableServiceChecks:     parseGlobalBool(settings, "host_down_disable_service_checks", onErr),
		ServiceSkipCheckDependencyStatus: parseGlobalInt(settings, "service_skip_check_dependency_status", onErr),
		ServiceSkipCheckParentStatus:     parseGlobalInt(settings, "service_skip_check_parent_status", onErr),
		ServiceSkipCheckHostDownStatus:   parseGlobalInt(settings, "service_skip_check_host_down_status", onErr),
		HostSkipCheckDependencyStatus:    parseGlobalInt(settings, "host_skip_check_dependency_status", onErr),
		AllowEmptyHostgroupAssignment:    parseGlobalBool(settings, "allow_empty_hostgroup_assignment", onErr),
		SoftStateDependencies:            parseGlobalBool(settings, "soft_state_dependencies", onErr),
		MaxCheckResultFileAge:            parseGlobalTimeoutPtr(settings, "max_check_result_file_age", onErr),
		UseRetainedProgramState:          parseGlobalBool(settings, "use_retained_program_state", onErr),
		UseRetainedSchedulingInfo:        parseGlobalBool(settings, "use_retained_scheduling_info", onErr),
		RetainedHostAttributeMask:        parseGlobalIntVal(settings, "retained_host_attribute_mask", onErr),
		RetainedProcessMasks: domain.AttributeMasks{
			Host:    parseGlobalIntVal(settings, "retained_process_host_attribute_mask", onErr),
			Service: parseGlobalIntVal(settings, "retained_process_service_attribute_mask", onErr),
		},
		RetainedContactMasks: domain.AttributeMasks{
			Host:    parseGlobalIntVal(settings, "retained_contact_host_attribute_mask", onErr),
			Service: parseGlobalIntVal(settings, "retained_contact_service_attribute_mask", onErr),
		},
		RetainedServiceAttributeMask:      parseGlobalIntVal(settings, "retained_service_attribute_mask", onErr),
		IllegalObjectNameChars:            settings["illegal_object_name_chars"],
		IllegalMacroOutputChars:           settings["illegal_macro_output_chars"],
		UseRegexpMatching:                 parseGlobalBool(settings, "use_regexp_matching", onErr),
		UseTrueRegexpMatching:             parseGlobalBool(settings, "use_true_regexp_matching", onErr),
		EnableEnvironmentMacros:           parseGlobalBool(settings, "enable_environment_macros", onErr),
		KeepUnknownMacros:                 parseGlobalBool(settings, "keep_unknown_macros", onErr),
		UseTimezone:                       parseGlobalTimezone(settings, "use_timezone", onErr),
		DateFormat:                        strings.ToLower(strings.TrimSpace(settings["date_format"])),
		AdminEmail:                        strings.TrimSpace(settings["admin_email"]),
		AdminPager:                        strings.TrimSpace(settings["admin_pager"]),
		PassiveHostChecksAreSoft:          parseGlobalBool(settings, "passive_host_checks_are_soft", onErr),
		TranslatePassiveHostChecks:        parseGlobalBool(settings, "translate_passive_host_checks", onErr),
		GlobalHostEventHandler:            strings.TrimSpace(settings["global_host_event_handler"]),
		GlobalServiceEventHandler:         strings.TrimSpace(settings["global_service_event_handler"]),
		OCSPCommand:                       strings.TrimSpace(settings["ocsp_command"]),
		OCHPCommand:                       strings.TrimSpace(settings["ochp_command"]),
		OCSPTimeout:                       parseGlobalTimeout(settings, "ocsp_timeout", onErr),
		OCHPTimeout:                       parseGlobalTimeout(settings, "ochp_timeout", onErr),
		PerfdataTimeout:                   parseGlobalTimeout(settings, "perfdata_timeout", onErr),
		HostPerfdata:                      parsePerfdataExport(settings, "host", onErr),
		ServicePerfdata:                   parsePerfdataExport(settings, "service", onErr),
		UseLargeInstallationTweaks:        parseGlobalBool(settings, "use_large_installation_tweaks", onErr),
		WebsiteURL:                        strings.TrimRight(strings.TrimSpace(settings["website_url"]), "/"),
		Files:                             mainFiles(settings, onErr),
		LogRotationMethod:                 strings.ToLower(strings.TrimSpace(settings["log_rotation_method"])),
		LogNotifications:                  parseGlobalBool(settings, "log_notifications", onErr),
		LogServiceRetries:                 parseGlobalBool(settings, "log_service_retries", onErr),
		LogHostRetries:                    parseGlobalBool(settings, "log_host_retries", onErr),
		LogEventHandlers:                  parseGlobalBool(settings, "log_event_handlers", onErr),
		LogInitialStates:                  parseGlobalBool(settings, "log_initial_states", onErr),
		LogCurrentStates:                  parseGlobalBool(settings, "log_current_states", onErr),
		TimeChangeThreshold:               parseGlobalTimeout(settings, "time_change_threshold", onErr),
		RetentionSchedulingHorizon:        parseGlobalTimeout(settings, "retention_scheduling_horizon", onErr),
		PredictiveHostDependencyChecks:    parseGlobalBool(settings, "enable_predictive_host_dependency_checks", onErr),
		PredictiveServiceDependencyChecks: parseGlobalBool(settings, "enable_predictive_service_dependency_checks", onErr),
		AutoRescheduleInterval:            autoReschedule(settings, "auto_rescheduling_interval", 30*time.Second, onErr),
		AutoRescheduleWindow:              autoReschedule(settings, "auto_rescheduling_window", 180*time.Second, onErr),
		LogExternalCommands:               parseGlobalBool(settings, "log_external_commands", onErr),
		LogPassiveChecks:                  parseGlobalBool(settings, "log_passive_checks", onErr),
		NoEventHandlersDuringDowntimes:    parseGlobalBool(settings, "no_event_handlers_during_downtimes", onErr),
		TimeoutExitStatus:                 parseGlobalInt(settings, "timeout_exit_status", onErr),
	}
}

// autoReschedule returns a duration that goes with auto_reschedule_checks, 0 when it is off.
func autoReschedule(settings map[string]string, key string, byDefault time.Duration, onErr func(msg string)) time.Duration {
	given := parseGlobalTimeout(settings, key, onErr)
	if on := parseGlobalBool(settings, "auto_reschedule_checks", nil); on == nil || !*on {
		return 0
	}
	return cmp.Or(given, byDefault)
}

func getBoolPtr(b *RawBlock, key string, onErr func(msg string)) *bool {
	raw := getStr(b, key)
	if raw == "" {
		return nil
	}
	var v bool
	switch strings.ToLower(raw) {
	case "1", "true", "yes", "on":
		v = true
	case "0", "false", "no", "off":
		v = false
	default:
		if onErr != nil {
			onErr(fmt.Sprintf("invalid boolean for %s: %q", key, raw))
		}
		return nil
	}
	return &v
}

func (b *objectBuilder) build(blocks []*RawBlock) (*CompiledConfig, []ValidationIssue, []ValidationIssue) {
	// Pass 1: Standalone core definitions, groups, satellites, modulations, triggers, discovery rules.
	b.buildCoreObjects(blocks)
	b.selectDefaultRealm()

	// Pass 2: Hosts, bidirectional group memberships, and parent-based host realm inheritance.
	b.buildHosts()
	b.hostBlocks = nil

	// Pre-index hosts & inherited templates once for O(1)/O(|matched|) target expansion,
	// then immediately release HostInheritedTemplates so compiled configs don't retain per-host template maps.
	b.targetIdx = newHostTargetIndex(b.cfg)
	b.targetIdx.onErr = func(msg string) {
		b.issues = append(b.issues, ValidationIssue{Severity: "error", Object: "target_matcher", Message: msg})
	}
	b.cfg.HostInheritedTemplates = nil

	// Pass 3: Services (target expansion, duplicate_foreach, bp_rule, servicegroup linking).
	b.buildServices()
	b.svcBlocks = nil
	b.reportUnusedOverrides()
	b.buildBusinessRules()
	b.addInternalCommands()

	// Pass 3.5: Non-destructive hostextinfo / serviceextinfo metadata overlays.
	b.applyExtInfo()
	b.hostExtBlocks = nil
	b.svcExtBlocks = nil

	// Pass 4: Dependencies and escalations.
	b.buildRelations()
	b.hdepBlocks = nil
	b.sdepBlocks = nil
	b.hescBlocks = nil
	b.sescBlocks = nil
	b.escBlocks = nil
	b.targetIdx = nil

	return b.cfg, b.issues, b.warns
}

func (b *objectBuilder) recordLoc(obj string, blk *RawBlock) {
	if blk == nil || (blk.File == "" && blk.Line == 0) {
		return
	}
	if b.cfg.locations == nil {
		b.cfg.locations = make(map[string]sourceLoc)
	}
	b.cfg.locations[obj] = sourceLoc{File: blk.File, Line: blk.Line}
}

func (b *objectBuilder) addErr(obj string, blk *RawBlock, msg string) {
	b.issues = append(b.issues, ValidationIssue{
		Severity: "error", Object: obj, File: blk.File, Line: blk.Line, Message: msg,
	})
}

func (b *objectBuilder) addWarn(obj string, blk *RawBlock, msg string) {
	b.warns = append(b.warns, ValidationIssue{
		Severity: "warning", Object: obj, File: blk.File, Line: blk.Line, Message: msg,
	})
}

func getStr(b *RawBlock, key string) string {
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

func getList(b *RawBlock, key string) []string {
	v := getStr(b, key)
	if v == "" {
		return nil
	}
	return splitList(v)
}

func defaultSlice(v, fallback []string) []string {
	if len(v) == 0 {
		return append([]string(nil), fallback...)
	}
	return v
}

func getBool(b *RawBlock, key string, fallback bool, onErr func(msg string)) bool {
	raw := getStr(b, key)
	if raw == "" {
		return fallback
	}
	switch strings.ToLower(raw) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		if onErr != nil {
			onErr(fmt.Sprintf("invalid boolean for %s: %q", key, raw))
		}
		return fallback
	}
}

// getRawList splits a list whose empty items mean something.
func getRawList(b *RawBlock, key string) []string {
	v := getStr(b, key)
	if v == "" {
		return nil
	}
	items := strings.Split(v, ",")
	for i := range items {
		items[i] = strings.TrimSpace(items[i])
	}
	return items
}

func parseIntDir(b *RawBlock, key string, fallback int, onErr func(msg string)) int {
	v := getStr(b, key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		if onErr != nil {
			onErr(fmt.Sprintf("invalid integer for %s: %q", key, v))
		}
		return fallback
	}
	return n
}

func parseFloatDir(b *RawBlock, key string, fallback float64, onErr func(msg string)) float64 {
	v := getStr(b, key)
	if v == "" {
		return fallback
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		if onErr != nil {
			onErr(fmt.Sprintf("invalid number for %s: %q", key, v))
		}
		return fallback
	}
	return f
}

func parseIntDirAny(b *RawBlock, keys []string, fallback int, onErr func(msg string)) int {
	for _, k := range keys {
		if v := getStr(b, k); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				if onErr != nil {
					onErr(fmt.Sprintf("invalid integer for %s: %q", k, v))
				}
				return fallback
			}
			return n
		}
	}
	return fallback
}

func parseDurationDirAny(b *RawBlock, keys []string, fallback, unit time.Duration, onErr func(msg string)) time.Duration {
	if unit <= 0 {
		unit = time.Second
	}
	for _, k := range keys {
		v := getStr(b, k)
		if v == "" {
			continue
		}
		if strings.ContainsAny(v, "smhuµn") {
			d, err := time.ParseDuration(v)
			if err != nil || d < 0 {
				if onErr != nil {
					onErr(fmt.Sprintf("invalid duration for %s: %q", k, v))
				}
				return fallback
			}
			return d
		}
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
			if onErr != nil {
				onErr(fmt.Sprintf("invalid duration for %s: %q", k, v))
			}
			return fallback
		}
		product := n * float64(unit)
		if math.IsNaN(product) || math.IsInf(product, 0) || product >= float64(math.MaxInt64) {
			if onErr != nil {
				onErr(fmt.Sprintf("duration overflow for %s: %q", k, v))
			}
			return fallback
		}
		return time.Duration(product)
	}
	return fallback
}

// parseDurationSecDir interprets Nagios/Shinken intervals in seconds when a unit
// isn't supplied (supporting Go duration syntax like "30s" or "5m" as well).
func parseDurationSecDir(b *RawBlock, key string, fallback time.Duration, onErr func(msg string)) time.Duration {
	return parseDurationDirAny(b, []string{key}, fallback, time.Second, onErr)
}

func cloneStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func getCustomVars(b *RawBlock) map[string]string {
	var m map[string]string
	for k, d := range b.Directives {
		if strings.HasPrefix(k, "_") {
			if m == nil {
				m = make(map[string]string)
			}
			m[strings.ToUpper(k)] = d.Value
		}
	}
	return m
}

func copyMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	maps.Copy(out, in)
	return out
}

func parseIntList(raw string) ([]int, error) {
	parts := splitList(raw)
	if len(parts) == 0 {
		return nil, nil
	}
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, fmt.Errorf("invalid integer %q", p)
		}
		out = append(out, n)
	}
	return out, nil
}
