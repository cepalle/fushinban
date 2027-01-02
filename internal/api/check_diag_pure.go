// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/macro"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/perfdata"
	"github.com/cepalle/fushinban/internal/redact"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

const (
	defaultCheckTestTimeoutSec = 10
	maxCheckTestTimeoutSec     = 15
	maxCheckCommandOverrideLen = 4096
	maxCheckTargetNameLen      = 512
	minScrubSecretLen          = 4
	maxNagiosArgIndex          = 32
)

var (
	errCheckUnknownCommand = errors.New("unknown check command")
	errCheckInvalidCmdLine = errors.New("invalid check command line")
)

// CheckInspectRequest requests non-mutating check command and macro resolution
// for a monitored host or service (with optional unsaved command_override).
type CheckInspectRequest struct {
	HostName        string `json:"host_name"`
	ServiceDesc     string `json:"service_desc,omitempty"`
	CommandOverride string `json:"command_override,omitempty"`
}

// CheckMacroResolution records one expanded macro token together with its
// provenance source and safely redacted value.
type CheckMacroResolution struct {
	Token    string `json:"token"`
	Source   string `json:"source"`
	Value    string `json:"value"`
	Redacted bool   `json:"redacted"`
}

// CheckInspectResponse summarizes effective check execution parameters,
// tokenized & redacted argv, macro provenance, and built-in testability.
type CheckInspectResponse struct {
	HostName             string                 `json:"host_name"`
	ServiceDesc          string                 `json:"service_desc,omitempty"`
	ObjectType           domain.ObjectType      `json:"object_type"`
	CommandName          string                 `json:"command_name"`
	CommandLineRedacted  string                 `json:"command_line_redacted"`
	ResolvedArgvRedacted []string               `json:"resolved_argv_redacted"`
	Macros               []CheckMacroResolution `json:"macros"`
	IsBuiltin            bool                   `json:"is_builtin"`
	BuiltinPlugin        string                 `json:"builtin_plugin,omitempty"`
	CanTestBuiltin       bool                   `json:"can_test_builtin"`
	CheckInterval        string                 `json:"check_interval"`
	RetryInterval        string                 `json:"retry_interval"`
	MaxCheckAttempts     int                    `json:"max_check_attempts"`
	CheckPeriod          string                 `json:"check_period"`
	ActiveChecksEnabled  bool                   `json:"active_checks_enabled"`
	PassiveChecksEnabled bool                   `json:"passive_checks_enabled"`
	PollerTag            string                 `json:"poller_tag,omitempty"`
	Realm                string                 `json:"realm"`
}

// CheckTestRequest requests an admin-only non-mutating one-shot built-in probe.
type CheckTestRequest struct {
	HostName        string `json:"host_name"`
	ServiceDesc     string `json:"service_desc,omitempty"`
	CommandOverride string `json:"command_override,omitempty"`
	TimeoutSec      int    `json:"timeout_sec,omitempty"`
}

// CheckPerfdataMetric represents one parsed Nagios perfdata metric evaluated
// against its warn/crit threshold ranges.
type CheckPerfdataMetric struct {
	Label  string   `json:"label"`
	Value  float64  `json:"value"`
	UOM    string   `json:"uom,omitempty"`
	Warn   *float64 `json:"warn,omitempty"`
	Crit   *float64 `json:"crit,omitempty"`
	Min    *float64 `json:"min,omitempty"`
	Max    *float64 `json:"max,omitempty"`
	Status string   `json:"status"`
}

// CheckTestResponse returns the safely redacted outcome of a non-mutating built-in probe.
type CheckTestResponse struct {
	OK              bool                  `json:"ok"`
	ExitCode        int                   `json:"exit_code"`
	State           string                `json:"state"`
	BlockedByPolicy bool                  `json:"blocked_by_policy,omitempty"`
	DurationMs      float64               `json:"duration_ms"`
	Output          string                `json:"output"`
	LongOutput      string                `json:"long_output"`
	ResolvedArgv    []string              `json:"resolved_argv"`
	CommandName     string                `json:"command_name"`
	BuiltinPlugin   string                `json:"builtin_plugin"`
	Perfdata        []CheckPerfdataMetric `json:"perfdata"`
}

type checkDiagInput struct {
	Host            *domain.Host
	HostStatus      *domain.HostStatus
	Service         *domain.Service
	ServiceStatus   *domain.ServiceStatus
	CommandOverride string
	Commands        map[string]*domain.Command
	CheckMods       map[string]*domain.CheckModulation
	MacroMods       map[string]*domain.MacroModulation
	TimePeriods     *timeperiod.Evaluator
	GlobalSettings  *domain.GlobalSettings
	UserMacros      map[string]string
	OnDemand        macro.OnDemandLookup
	Now             time.Time
	IsAdmin         bool
	HasBuiltin      func(cmdName string) bool
}

type checkDiagPlan struct {
	Inspect      CheckInspectResponse
	ExecArgv     []string
	CheckTimeout time.Duration
	SecretValues []string
}

type scannedMacroRef struct {
	token      string
	sensitive  bool
	argIndex   int // 1-based for $ARGn$, 0 otherwise
	fromNested bool
}

// buildCheckDiagPlan resolves the effective check command, macro provenance table,
// redacted argv, and built-in execution argv purely without I/O or locks.
func buildCheckDiagPlan(in checkDiagInput) (checkDiagPlan, error) {
	isService := in.Service != nil || in.ServiceStatus != nil
	host := effectiveHostForDiag(in.Host, in.HostStatus)
	var svc *domain.Service
	if isService {
		svc = effectiveServiceForDiag(in.Service, in.ServiceStatus)
	}

	// Apply active MacroModulations on cloned Host/Service copies so callers' config is never mutated.
	var hostModKeys, svcModKeys map[string]bool
	if host != nil {
		cp := *host
		cp.CustomVars, hostModKeys = applyDiagMacroMods(cp.CustomVars, cp.MacroModulations, in.MacroMods, in.TimePeriods, in.Now)
		host = &cp
	}
	if svc != nil {
		cp := *svc
		cp.CustomVars, svcModKeys = applyDiagMacroMods(cp.CustomVars, cp.MacroModulations, in.MacroMods, in.TimePeriods, in.Now)
		svc = &cp
	}

	resp := CheckInspectResponse{
		ResolvedArgvRedacted: []string{},
		Macros:               []CheckMacroResolution{},
	}

	var (
		effectiveSpec string
		bpRule        string
		checkInterval time.Duration
		retryInterval time.Duration
		maxAttempts   int
		checkTimeout  time.Duration
		checkPeriod   string
		activeEnabled bool
		passiveOn     bool
		pollerTag     string
		realm         string
		checkModNames []string
	)
	if isService && svc != nil {
		resp.ObjectType = domain.ObjectService
		resp.HostName = svc.HostName
		resp.ServiceDesc = svc.Description
		effectiveSpec = svc.CheckCommand
		bpRule = svc.BPRule
		checkInterval = svc.CheckInterval
		retryInterval = svc.RetryInterval
		maxAttempts = svc.MaxCheckAttempts
		checkTimeout = svc.CheckTimeout
		checkPeriod = svc.CheckPeriod
		activeEnabled = svc.ActiveChecksEnabled
		passiveOn = svc.PassiveChecksEnabled
		if in.ServiceStatus != nil {
			activeEnabled = in.ServiceStatus.ActiveChecksEnabled
			passiveOn = in.ServiceStatus.PassiveChecksEnabled
			if bpRule == "" {
				bpRule = in.ServiceStatus.BPRule
			}
		}
		pollerTag = svc.PollerTag
		realm = svc.Realm
		if realm == "" && host != nil {
			realm = host.Realm
		}
		checkModNames = svc.CheckModulations
	} else if host != nil {
		resp.ObjectType = domain.ObjectHost
		resp.HostName = host.Name
		effectiveSpec = host.CheckCommand
		bpRule = host.BPRule
		checkInterval = host.CheckInterval
		retryInterval = host.RetryInterval
		maxAttempts = host.MaxCheckAttempts
		checkTimeout = host.CheckTimeout
		checkPeriod = host.CheckPeriod
		activeEnabled = host.ActiveChecksEnabled
		passiveOn = host.PassiveChecksEnabled
		if in.HostStatus != nil {
			activeEnabled = in.HostStatus.ActiveChecksEnabled
			passiveOn = in.HostStatus.PassiveChecksEnabled
		}
		pollerTag = host.PollerTag
		realm = host.Realm
		checkModNames = host.CheckModulations
	}

	if cm, ok := activeDiagCheckMod(checkModNames, in.CheckMods, in.TimePeriods, in.Now); ok {
		if cm.CheckCommand != "" {
			effectiveSpec = cm.CheckCommand
		}
		if cm.CheckInterval > 0 {
			checkInterval = cm.CheckInterval
		}
		if cm.RetryInterval > 0 {
			retryInterval = cm.RetryInterval
		}
		if cm.MaxCheckAttempts > 0 {
			maxAttempts = cm.MaxCheckAttempts
		}
	}

	override := strings.TrimSpace(in.CommandOverride)
	usedOverride := override != ""
	if usedOverride {
		effectiveSpec = override
	}

	resp.CheckInterval = formatDiagDuration(checkInterval)
	resp.RetryInterval = formatDiagDuration(retryInterval)
	resp.MaxCheckAttempts = maxAttempts
	resp.CheckPeriod = checkPeriod
	resp.ActiveChecksEnabled = activeEnabled
	resp.PassiveChecksEnabled = passiveOn
	resp.PollerTag = pollerTag
	resp.Realm = realm

	effectiveSpec = strings.TrimSpace(effectiveSpec)
	if before, after, ok := strings.Cut(effectiveSpec, "!"); ok && strings.EqualFold(strings.TrimSpace(before), "bp_rule") {
		bpRule = strings.TrimSpace(after)
		effectiveSpec = ""
	}
	if effectiveSpec == "" {
		if trimmedBP := strings.TrimSpace(bpRule); trimmedBP != "" {
			secretSet := make(map[string]struct{})
			recordSecret := makeSecretRecorder(secretSet)
			collectBaseDiagSecrets(in, host, svc, recordSecret)
			baseSecrets := sortedSecretList(secretSet)
			resp.CommandName = "bp_rule"
			resp.CommandLineRedacted = "bp_rule: " + redactCheckText(trimmedBP, baseSecrets)
		}
		return checkDiagPlan{Inspect: resp, CheckTimeout: checkTimeout}, nil
	}

	cmdName, callArgs, rawLine, err := resolveCheckCommandSpec(effectiveSpec, in.Commands)
	if err != nil {
		return checkDiagPlan{}, err
	}
	resp.CommandName = cmdName

	tokens, err := macro.SplitCommandLine(rawLine)
	if err != nil {
		return checkDiagPlan{}, fmt.Errorf("%w: %w", errCheckInvalidCmdLine, err)
	}
	if len(tokens) == 0 {
		return checkDiagPlan{}, fmt.Errorf("%w: empty command line", errCheckInvalidCmdLine)
	}
	if resp.CommandName == "" {
		resp.CommandName = tokens[0]
	}

	var illegalChars string
	if in.GlobalSettings != nil {
		illegalChars = in.GlobalSettings.IllegalMacroOutputChars
	}
	realCtx := macro.Context{
		GlobalSettings: in.GlobalSettings,
		Host:           host,
		HostStatus:     in.HostStatus,
		Service:        svc,
		ServiceStatus:  in.ServiceStatus,
		OnDemand:       in.OnDemand,
		TimePeriods:    in.TimePeriods,
		Args:           callArgs,
		UserMacros:     in.UserMacros,
		Now:            in.Now,
		IllegalChars:   illegalChars,
	}

	// Tokenize-before-expand via macro.ResolveArgs (zero shell invocation).
	execArgv, err := macro.ResolveArgs(rawLine, realCtx)
	if err != nil {
		return checkDiagPlan{}, fmt.Errorf("%w: %w", errCheckInvalidCmdLine, err)
	}

	isBuiltin, builtinPlugin := detectBuiltinPlugin(execArgv, in.HasBuiltin)
	resp.IsBuiltin = isBuiltin
	resp.BuiltinPlugin = builtinPlugin
	resp.CanTestBuiltin = isBuiltin

	// Hide saved !args for non-admins (matching GET /api/v1/config and GET /api/v1/hosts redaction)
	// while letting delegated editors see benign args they supplied themselves in command_override.
	redactAllArgs := !in.IsAdmin && !usedOverride

	secretSet := make(map[string]struct{})
	recordSecret := makeSecretRecorder(secretSet)
	collectBaseDiagSecrets(in, host, svc, recordSecret)

	var redactedOnDemand macro.OnDemandLookup
	if realCtx.OnDemand != nil {
		redactedOnDemand = &redactedDiagOnDemand{
			inner:        realCtx.OnDemand,
			recordSecret: recordSecret,
		}
	}

	keepTrue := true
	keepFalse := false
	realKeep := realCtx
	realKeep.KeepUnknownMacros = &keepTrue
	realStrip := realCtx
	realStrip.KeepUnknownMacros = &keepFalse
	keepUnknown := diagKeepUnknownMacros(&realCtx)

	refs := scanCommandMacroRefs(tokens, callArgs, &realKeep, &realStrip, keepUnknown)
	redactedArgs := slices.Clone(callArgs)
	if redactAllArgs {
		for i := range redactedArgs {
			if redactedArgs[i] != "" {
				redactedArgs[i] = "[REDACTED]"
			}
		}
	}
	redactedCtx := buildRedactedMacroContext(&realCtx, redactedArgs, redactedOnDemand)
	redactedKeep := redactedCtx
	redactedKeep.KeepUnknownMacros = &keepTrue

	macros, redactedArgs := resolveMacroProvenance(
		refs, &realKeep, &realStrip, &redactedKeep, callArgs, redactedArgs, hostModKeys, svcModKeys, in.IsAdmin, redactAllArgs, keepUnknown, recordSecret,
	)
	redactedCtx.Args = redactedArgs
	redactedArgv, err := macro.ResolveArgs(rawLine, redactedCtx)
	if err != nil {
		return checkDiagPlan{}, fmt.Errorf("%w: %w", errCheckInvalidCmdLine, err)
	}

	// Finalize secrets AFTER both provenance and redactedArgv resolution so secrets from
	// all referenced on-demand objects are included in defense-in-depth scrubbing.
	secrets := sortedSecretList(secretSet)
	for i := range macros {
		scrubbed := redactCheckText(macros[i].Value, secrets)
		if scrubbed != macros[i].Value {
			macros[i].Value = scrubbed
			macros[i].Redacted = true
		}
	}
	resp.Macros = nonNilSlice(macros)
	resp.ResolvedArgvRedacted = nonNilSlice(redactResolvedArgv(tokens, redactedArgv, secrets))
	resp.CommandLineRedacted = redactCheckCommandLine(rawLine, secrets)

	return checkDiagPlan{
		Inspect:      resp,
		ExecArgv:     execArgv,
		CheckTimeout: checkTimeout,
		SecretValues: secrets,
	}, nil
}

func effectiveHostForDiag(cfg *domain.Host, st *domain.HostStatus) *domain.Host {
	if cfg != nil {
		return cfg
	}
	if st == nil {
		return nil
	}
	return &domain.Host{
		Name:                 st.Name,
		DisplayName:          st.DisplayName,
		Alias:                st.Alias,
		Address:              st.Address,
		Realm:                st.Realm,
		HostGroups:           st.HostGroups,
		Parents:              st.Parents,
		CheckCommand:         st.CheckCommand,
		MaxCheckAttempts:     st.MaxAttempts,
		ActiveChecksEnabled:  st.ActiveChecksEnabled,
		PassiveChecksEnabled: st.PassiveChecksEnabled,
		Notes:                st.Notes,
		NotesURL:             st.NotesURL,
		ActionURL:            st.ActionURL,
		CustomVars:           st.CustomVars,
	}
}

func effectiveServiceForDiag(cfg *domain.Service, st *domain.ServiceStatus) *domain.Service {
	if cfg != nil {
		return cfg
	}
	if st == nil {
		return nil
	}
	return &domain.Service{
		HostName:             st.HostName,
		Description:          st.Description,
		DisplayName:          st.DisplayName,
		Realm:                st.Realm,
		ServiceGroups:        st.ServiceGroups,
		CheckCommand:         st.CheckCommand,
		BPRule:               st.BPRule,
		MaxCheckAttempts:     st.MaxAttempts,
		ActiveChecksEnabled:  st.ActiveChecksEnabled,
		PassiveChecksEnabled: st.PassiveChecksEnabled,
		Notes:                st.Notes,
		NotesURL:             st.NotesURL,
		ActionURL:            st.ActionURL,
		CustomVars:           st.CustomVars,
	}
}

func activeDiagCheckMod(names []string, mods map[string]*domain.CheckModulation, tp *timeperiod.Evaluator, now time.Time) (domain.CheckModulation, bool) {
	if len(names) == 0 || len(mods) == 0 || tp == nil {
		return domain.CheckModulation{}, false
	}
	for _, name := range names {
		if cm := mods[name]; cm != nil && tp.IsActive(cm.CheckPeriod, now) {
			return *cm, true
		}
	}
	return domain.CheckModulation{}, false
}

func applyDiagMacroMods(
	base map[string]string,
	modNames []string,
	mods map[string]*domain.MacroModulation,
	tp *timeperiod.Evaluator,
	now time.Time,
) (map[string]string, map[string]bool) {
	if len(modNames) == 0 || len(mods) == 0 || tp == nil {
		return base, nil
	}
	var merged map[string]string
	var modKeys map[string]bool
	for _, name := range modNames {
		mm := mods[name]
		if mm == nil || len(mm.Macros) == 0 || !tp.IsActive(mm.ModulationPeriod, now) {
			continue
		}
		if merged == nil {
			merged = make(map[string]string, len(base)+len(mm.Macros))
			maps.Copy(merged, base)
			modKeys = make(map[string]bool, len(mm.Macros))
		}
		for k, v := range mm.Macros {
			target := strings.ToUpper(strings.TrimPrefix(k, "_"))
			for existingKey := range merged {
				if strings.EqualFold(strings.TrimPrefix(existingKey, "_"), target) {
					delete(merged, existingKey)
				}
			}
			merged[k] = v
			modKeys[target] = true
		}
	}
	if merged == nil {
		return base, nil
	}
	return merged, modKeys
}

func formatDiagDuration(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return d.String()
}

func resolveCheckCommandSpec(spec string, commands map[string]*domain.Command) (cmdName string, callArgs []string, rawLine string, err error) {
	name, args := macro.SplitCommandCall(spec)
	if commands != nil {
		if cmd := commands[name]; cmd != nil {
			return cmd.Name, args, cmd.CommandLine, nil
		}
	}
	trimmed := strings.TrimSpace(spec)
	if strings.HasPrefix(strings.ToLower(trimmed), "builtin://") {
		tokens, tokErr := macro.SplitCommandLine(trimmed)
		if tokErr != nil {
			return "", nil, "", fmt.Errorf("%w: %w", errCheckInvalidCmdLine, tokErr)
		}
		first := trimmed
		if len(tokens) > 0 {
			first = tokens[0]
		}
		return first, nil, trimmed, nil
	}
	return "", nil, "", fmt.Errorf("%w: %q", errCheckUnknownCommand, sanitizeUnknownCommandName(name))
}

func sanitizeUnknownCommandName(name string) string {
	if before, _, ok := strings.Cut(name, "!"); ok {
		name = before
	}
	if fields := strings.Fields(name); len(fields) > 0 {
		name = fields[0]
	}
	name = redact.SecretString(strings.TrimSpace(name))
	if len(name) > 128 {
		name = name[:128]
	}
	return name
}

func detectBuiltinPlugin(argv []string, hasBuiltin func(string) bool) (isBuiltin bool, plugin string) {
	if len(argv) == 0 {
		return false, ""
	}
	lower := strings.ToLower(strings.TrimSpace(argv[0]))
	after, ok := strings.CutPrefix(lower, "builtin://")
	if !ok || after == "" {
		return false, ""
	}
	if hasBuiltin != nil {
		if !hasBuiltin("builtin://" + after) {
			return false, ""
		}
		return true, after
	}
	if strings.HasPrefix(after, "check_") {
		return true, after
	}
	return false, ""
}

// isUserMacroKey reports whether an uppercased macro key (without surrounding '$')
// is a Nagios/Shinken $USERn$ resource macro.
func isUserMacroKey(upper string) bool {
	if len(upper) <= 4 || !strings.HasPrefix(upper, "USER") {
		return false
	}
	for i := 4; i < len(upper); i++ {
		if upper[i] < '0' || upper[i] > '9' {
			return false
		}
	}
	return true
}

// isSecretMacro reports whether a $MACRO$ token names a secret variable ($USERn$
// or a custom/standard variable matching internal/redact.IsSecretKey).
func isSecretMacro(token string) bool {
	if len(token) < 3 || token[0] != '$' || token[len(token)-1] != '$' {
		return false
	}
	key := token[1 : len(token)-1]
	if before, _, ok := strings.Cut(key, ":"); ok {
		key = before
	}
	upper := strings.ToUpper(strings.TrimSpace(key))
	if upper == "" {
		return false
	}
	if isUserMacroKey(upper) {
		return true
	}
	for _, prefix := range []string{"_HOST", "_SERVICE", "_CONTACT"} {
		if rest, ok := strings.CutPrefix(upper, prefix); ok && rest != "" {
			if redact.IsSecretKey(rest) {
				return true
			}
		}
	}
	return redact.IsSecretKey(upper)
}

func isMacroNameByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_'
}

func scanMacroOnDemandEnd(s string, start int) int {
	j := start
	for j < len(s) {
		b := s[j]
		if b < utf8.RuneSelf {
			if b < 0x20 || b == 0x7f || b == '$' {
				break
			}
			j++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[j:])
		if r == utf8.RuneError && size == 1 {
			break
		}
		j += size
	}
	return j
}

type macroSpan struct {
	token string
	start int
	end   int
}

// scanMacroSpans finds all $MACRO$ and $MACRO:target$ spans in s while skipping
// Nagios literal dollar escapes ($$).
func scanMacroSpans(s string) []macroSpan {
	return scanMacroSpansWithContext(s, nil, nil, true, true)
}

func diagKeepUnknownMacros(ctx *macro.Context) bool {
	if ctx == nil {
		return true
	}
	if ctx.KeepUnknownMacros != nil {
		return *ctx.KeepUnknownMacros
	}
	if ctx.GlobalSettings != nil && ctx.GlobalSettings.KeepUnknownMacros != nil {
		return *ctx.GlobalSettings.KeepUnknownMacros
	}
	return true
}

func macroTokenResolves(token string, ctxKeep, ctxStrip *macro.Context, allowArgs bool) bool {
	if !allowArgs && parseArgMacroIndex(token) > 0 {
		return false
	}
	valKeep := macro.Resolve(token, *ctxKeep)
	valStrip := macro.Resolve(token, *ctxStrip)
	return valKeep != token || valStrip != ""
}

// scanMacroSpansWithContext mirrors internal/macro's resolvePtr scanner exactly:
// when keepUnknown is enabled and a candidate token does not resolve in ctx, its
// closing '$' is left unconsumed so adjacent tokens like $FOO$_HOSTDB_PASSWORD:priv-b$
// cannot bypass secret macro detection.
func scanMacroSpansWithContext(s string, ctxKeep, ctxStrip *macro.Context, keepUnknown, allowArgs bool) []macroSpan {
	if strings.IndexByte(s, '$') < 0 {
		return nil
	}
	var out []macroSpan
	n := len(s)
	for i := 0; i < n; {
		rel := strings.IndexByte(s[i:], '$')
		if rel < 0 {
			break
		}
		dollar := i + rel
		if dollar+1 < n && s[dollar+1] == '$' {
			i = dollar + 2
			continue
		}
		j := dollar + 1
		for j < n && isMacroNameByte(s[j]) {
			j++
		}
		if j > dollar+1 && j < n && s[j] == ':' {
			j = scanMacroOnDemandEnd(s, j+1)
		}
		if j > dollar+1 && j < n && s[j] == '$' {
			tok := s[dollar : j+1]
			out = append(out, macroSpan{
				token: tok,
				start: dollar,
				end:   j + 1,
			})
			if ctxKeep == nil || ctxStrip == nil || !keepUnknown || macroTokenResolves(tok, ctxKeep, ctxStrip, allowArgs) {
				i = j + 1
			} else {
				i = j
			}
			continue
		}
		i = dollar + 1
	}
	return out
}

func parseArgMacroIndex(token string) int {
	if len(token) < 6 || token[0] != '$' || token[len(token)-1] != '$' {
		return 0
	}
	upper := strings.ToUpper(token[1 : len(token)-1])
	if !strings.HasPrefix(upper, "ARG") {
		return 0
	}
	n, err := strconv.Atoi(upper[3:])
	if err != nil || n < 1 {
		return 0
	}
	return n
}

// isNumericPort reports whether s is a pure decimal TCP/UDP port number in 1..65535.
func isNumericPort(s string) bool {
	if len(s) == 0 || len(s) > 5 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}

func isAttachedNumericPortFlag(tok string) bool {
	if len(tok) < 3 || tok[0] != '-' || tok[1] != 'p' {
		return false
	}
	rest := tok[2:]
	if rest[0] == '=' {
		rest = rest[1:]
	}
	return isNumericPort(rest)
}

func isSensitiveMacroInToken(prevTok, tok, resolvedTok string, start int) bool {
	if prevTok != "" && redact.IsSecretFlagArg(prevTok) {
		if strings.TrimSpace(prevTok) == "-p" && isNumericPort(resolvedTok) {
			return false
		}
		return true
	}
	// Check inline flag=value or key=value / key:value before macro position.
	if eq := strings.IndexByte(tok[:start], '='); eq > 0 {
		lhs := strings.TrimSpace(tok[:eq])
		if lhs == "-p" && isAttachedNumericPortFlag(resolvedTok) {
			return false
		}
		if redact.IsSecretFlagArg(lhs) || redact.IsSecretKey(strings.TrimLeft(lhs, "-")) {
			return true
		}
	}
	if colon := strings.LastIndexByte(tok[:start], ':'); colon > 0 {
		lhs := strings.TrimSpace(tok[:colon])
		if redact.IsSecretKey(lhs) {
			return true
		}
	}
	// Attached short secret flag like -p$ARG1$, -C$_HOSTCOMM$, -A$ARG2$, -X$ARG3$.
	if start >= 2 && tok[0] == '-' {
		switch tok[:2] {
		case "-p":
			if isAttachedNumericPortFlag(resolvedTok) {
				return false
			}
			return true
		case "-C", "-A", "-X":
			return true
		}
	}
	// URL credential password segment: scheme://user:$MACRO$@host
	if schemeIdx := strings.Index(tok, "://"); schemeIdx >= 0 && start > schemeIdx+3 {
		atIdx := strings.IndexByte(tok[start:], '@')
		if atIdx >= 0 {
			userInfo := tok[schemeIdx+3 : start]
			if strings.IndexByte(userInfo, ':') >= 0 && strings.IndexByte(userInfo, '/') < 0 {
				return true
			}
		}
	}
	return false
}

func scanCommandMacroRefs(tokens, callArgs []string, realKeep, realStrip *macro.Context, keepUnknown bool) []scannedMacroRef {
	var refs []scannedMacroRef
	byToken := make(map[string]int)

	addRef := func(ref scannedMacroRef) {
		canon := canonicalMacroKey(ref.token)
		if idx, exists := byToken[canon]; exists {
			if ref.sensitive {
				refs[idx].sensitive = true
			}
			return
		}
		byToken[canon] = len(refs)
		refs = append(refs, ref)
	}

	for i, tok := range tokens {
		prev := ""
		if i > 0 {
			prev = tokens[i-1]
		}
		spans := scanMacroSpansWithContext(tok, realKeep, realStrip, keepUnknown, true)
		if len(spans) == 0 {
			continue
		}
		resolvedTok := tok
		if realKeep != nil {
			resolvedTok = macro.Resolve(tok, *realKeep)
		}
		for _, sp := range spans {
			sensitive := isSensitiveMacroInToken(prev, tok, resolvedTok, sp.start)
			argIdx := parseArgMacroIndex(sp.token)
			addRef(scannedMacroRef{
				token:     sp.token,
				sensitive: sensitive,
				argIndex:  argIdx,
			})
			// Recursively inspect nested macros inside $ARGn$ values (macro.ResolveArgs expands them).
			if argIdx >= 1 && argIdx <= len(callArgs) {
				argVal := callArgs[argIdx-1]
				nestedSpans := scanMacroSpansWithContext(argVal, realKeep, realStrip, keepUnknown, false)
				if len(nestedSpans) == 0 {
					continue
				}
				resolvedArg := argVal
				if realKeep != nil {
					resolvedArg = macro.Resolve(sp.token, *realKeep)
				}
				for _, nested := range nestedSpans {
					if parseArgMacroIndex(nested.token) > 0 {
						continue // macro.go disables $ARGn$ expansion inside $ARGn$
					}
					nestedSensitive := sensitive || isSensitiveMacroInToken("", argVal, resolvedArg, nested.start)
					addRef(scannedMacroRef{
						token:      nested.token,
						sensitive:  nestedSensitive,
						fromNested: true,
					})
				}
			}
		}
	}
	return refs
}

func canonicalMacroKey(token string) string {
	if len(token) < 3 {
		return token
	}
	inner := token[1 : len(token)-1]
	if before, after, ok := strings.Cut(inner, ":"); ok {
		return "$" + strings.ToUpper(before) + ":" + after + "$"
	}
	return "$" + strings.ToUpper(inner) + "$"
}

func makeSecretRecorder(secretSet map[string]struct{}) func(string) {
	return func(val string) {
		if len(val) < minScrubSecretLen {
			return
		}
		if strings.EqualFold(val, "builtin://") {
			return
		}
		secretSet[val] = struct{}{}
	}
}

func isSafePluginPathUserMacro(key, val string) bool {
	if strings.EqualFold(val, "builtin://") {
		return true
	}
	normKey := strings.ToUpper(strings.Trim(strings.TrimSpace(key), "$"))
	if normKey != "USER1" {
		return false
	}
	return strings.HasPrefix(val, "/") &&
		!strings.ContainsAny(val, " \t\r\n:@=") &&
		redact.SecretOutputString(val) == val
}

func collectSecretCustomVars(vars map[string]string, record func(string)) {
	for k, v := range vars {
		if isSecretVarKey(k) {
			record(v)
		}
	}
}

func collectBaseDiagSecrets(in checkDiagInput, host *domain.Host, svc *domain.Service, record func(string)) {
	for k, v := range in.UserMacros {
		if !isSafePluginPathUserMacro(k, v) {
			record(v)
		}
	}
	if in.Host != nil {
		collectSecretCustomVars(in.Host.CustomVars, record)
	}
	if host != nil {
		collectSecretCustomVars(host.CustomVars, record)
		for _, modName := range host.MacroModulations {
			if mm := in.MacroMods[modName]; mm != nil {
				collectSecretCustomVars(mm.Macros, record)
			}
		}
	}
	if in.HostStatus != nil {
		collectSecretCustomVars(in.HostStatus.CustomVars, record)
	}
	if in.Service != nil {
		collectSecretCustomVars(in.Service.CustomVars, record)
	}
	if svc != nil {
		collectSecretCustomVars(svc.CustomVars, record)
		for _, modName := range svc.MacroModulations {
			if mm := in.MacroMods[modName]; mm != nil {
				collectSecretCustomVars(mm.Macros, record)
			}
		}
	}
	if in.ServiceStatus != nil {
		collectSecretCustomVars(in.ServiceStatus.CustomVars, record)
	}
}

func sortedSecretList(secretSet map[string]struct{}) []string {
	secrets := make([]string, 0, len(secretSet))
	for s := range secretSet {
		secrets = append(secrets, s)
	}
	// Longest-first replacement prevents shorter secret substrings from breaking longer matches.
	slices.SortFunc(secrets, func(a, b string) int {
		if len(a) != len(b) {
			return cmp.Compare(len(b), len(a))
		}
		return cmp.Compare(a, b)
	})
	return secrets
}

func resolveMacroProvenance(
	refs []scannedMacroRef,
	realKeep, realStrip, redactedKeep *macro.Context,
	callArgs, redactedArgs []string,
	hostModKeys, svcModKeys map[string]bool,
	isAdmin, redactAllArgs, keepUnknown bool,
	recordSecret func(string),
) ([]CheckMacroResolution, []string) {
	resolutions := make([]CheckMacroResolution, 0, len(refs))

	for _, ref := range refs {
		res, rawVal, wasSecret := resolveSingleMacro(
			ref, realKeep, realStrip, redactedKeep, callArgs, hostModKeys, svcModKeys, isAdmin, redactAllArgs, keepUnknown,
		)
		resolutions = append(resolutions, res)
		if wasSecret {
			recordSecret(rawVal)
		}
		if ref.argIndex >= 1 && ref.argIndex <= len(redactedArgs) {
			if res.Redacted {
				redactedArgs[ref.argIndex-1] = res.Value
				if ref.argIndex <= len(redactedKeep.Args) {
					redactedKeep.Args[ref.argIndex-1] = res.Value
				}
			}
		}
	}

	if redactAllArgs {
		for i := range redactedArgs {
			if redactedArgs[i] != "" {
				redactedArgs[i] = "[REDACTED]"
			}
		}
	}

	return resolutions, redactedArgs
}

func normalizeRedactedURLPlaceholder(s string) string {
	if strings.Contains(s, "%5BREDACTED%5D") {
		return strings.ReplaceAll(s, "%5BREDACTED%5D", "[REDACTED]")
	}
	return s
}

func resolveSingleMacro(
	ref scannedMacroRef,
	realKeep, realStrip, redactedKeep *macro.Context,
	callArgs []string,
	hostModKeys, svcModKeys map[string]bool,
	isAdmin, redactAllArgs, keepUnknown bool,
) (res CheckMacroResolution, rawVal string, wasSecret bool) {
	token := ref.token
	inner := token[1 : len(token)-1]
	if before, _, hasColon := strings.Cut(inner, ":"); hasColon {
		valKeep := macro.Resolve(token, *realKeep)
		valStrip := macro.Resolve(token, *realStrip)
		resolved := valKeep != token || valStrip != ""
		source := "on_demand"
		if !resolved {
			source = "unresolved"
			valKeep = ""
		}
		secret := ref.sensitive || isSecretMacro("$"+before+"$")
		if secret {
			return CheckMacroResolution{Token: token, Source: source, Value: "[REDACTED]", Redacted: true}, valKeep, resolved && valKeep != ""
		}
		if !resolved {
			return CheckMacroResolution{Token: token, Source: source, Value: "", Redacted: false}, "", false
		}
		valRedacted := normalizeRedactedURLPlaceholder(macro.Resolve(token, *redactedKeep))
		upperBefore := strings.ToUpper(strings.TrimSpace(before))
		if upperBefore == "HOSTCHECKCOMMAND" || upperBefore == "SERVICECHECKCOMMAND" {
			valRedacted = redact.SecretString(valRedacted)
		}
		cleaned := redact.SecretOutputString(valRedacted)
		wasRedacted := cleaned != valKeep
		return CheckMacroResolution{Token: token, Source: source, Value: cleaned, Redacted: wasRedacted}, valKeep, false
	}

	upper := strings.ToUpper(inner)

	// 1. $USERn$ macros are ALWAYS redacted for every role.
	if isUserMacroKey(upper) {
		valKeep := macro.Resolve(token, *realKeep)
		valStrip := macro.Resolve(token, *realStrip)
		resolved := valKeep != token || valStrip != ""
		source := "user_macro"
		if !resolved {
			valKeep = ""
			if isAdmin {
				source = "unresolved"
			}
		}
		scrub := resolved && valKeep != "" && !isSafePluginPathUserMacro(token, valKeep)
		return CheckMacroResolution{Token: token, Source: source, Value: "[REDACTED]", Redacted: true}, valKeep, scrub
	}

	// 2. $ARGn$ positional command arguments.
	if ref.argIndex > 0 {
		if ref.argIndex > maxNagiosArgIndex {
			return CheckMacroResolution{Token: token, Source: "unresolved", Value: "", Redacted: false}, "", false
		}
		if ref.argIndex > len(callArgs) {
			return CheckMacroResolution{Token: token, Source: "arg", Value: "", Redacted: false}, "", false
		}
		rawArg := callArgs[ref.argIndex-1]
		expanded := macro.Resolve(token, *realKeep)
		nestedSecret := false
		for _, sp := range scanMacroSpansWithContext(rawArg, realKeep, realStrip, keepUnknown, false) {
			if parseArgMacroIndex(sp.token) > 0 {
				continue
			}
			if isSecretMacro(sp.token) || isSensitiveMacroInToken("", rawArg, expanded, sp.start) {
				nestedSecret = true
				break
			}
		}
		if redactAllArgs || ref.sensitive || nestedSecret {
			scrub := ref.sensitive && expanded != ""
			return CheckMacroResolution{Token: token, Source: "arg", Value: "[REDACTED]", Redacted: true}, expanded, scrub
		}
		expandedRedacted := normalizeRedactedURLPlaceholder(macro.Resolve(token, *redactedKeep))
		cleaned := redact.SecretOutputString(expandedRedacted)
		if cleaned != expanded {
			return CheckMacroResolution{Token: token, Source: "arg", Value: cleaned, Redacted: true}, "", false
		}
		return CheckMacroResolution{Token: token, Source: "arg", Value: expanded, Redacted: false}, "", false
	}

	// 3. Custom variables ($_HOST...$, $_SERVICE...$, $_CONTACT...$).
	if strings.HasPrefix(upper, "_") {
		return resolveCustomVarMacro(token, upper, ref.sensitive, realKeep, hostModKeys, svcModKeys)
	}

	// 4. Standard Nagios/Shinken macros (evaluated through redactedKeep so nested
	// notes/action_url/notes_url/check_command never leak secret custom vars or $USERn$).
	valKeep := macro.Resolve(token, *realKeep)
	valStrip := macro.Resolve(token, *realStrip)
	resolved := valKeep != token || valStrip != ""
	source := classifyStandardMacroSource(upper)
	if !resolved {
		return CheckMacroResolution{Token: token, Source: "unresolved", Value: "", Redacted: false}, "", false
	}
	if ref.sensitive || isSecretMacro(token) {
		return CheckMacroResolution{Token: token, Source: source, Value: "[REDACTED]", Redacted: true}, valKeep, valKeep != ""
	}
	valRedacted := normalizeRedactedURLPlaceholder(macro.Resolve(token, *redactedKeep))
	if upper == "HOSTCHECKCOMMAND" || upper == "SERVICECHECKCOMMAND" {
		valRedacted = redact.SecretString(valRedacted)
	}
	cleaned := redact.SecretOutputString(valRedacted)
	return CheckMacroResolution{Token: token, Source: source, Value: cleaned, Redacted: cleaned != valKeep}, valKeep, false
}

func resolveCustomVarMacro(
	token, upper string,
	sensitive bool,
	ctxKeep *macro.Context,
	hostModKeys, svcModKeys map[string]bool,
) (CheckMacroResolution, string, bool) {
	var (
		source  string
		varName string
		found   bool
		val     string
	)
	switch {
	case strings.HasPrefix(upper, "_HOST") && len(upper) > len("_HOST"):
		varName = upper[len("_HOST"):]
		source = "host_custom_var"
		if hostModKeys[varName] {
			source = "macro_modulation"
		}
		if ctxKeep.Host != nil {
			val, found = lookupCustomVarFold(ctxKeep.Host.CustomVars, varName)
		}
		if !found && ctxKeep.HostStatus != nil {
			val, found = lookupCustomVarFold(ctxKeep.HostStatus.CustomVars, varName)
		}
	case strings.HasPrefix(upper, "_SERVICE") && len(upper) > len("_SERVICE"):
		varName = upper[len("_SERVICE"):]
		source = "service_custom_var"
		if svcModKeys[varName] {
			source = "macro_modulation"
		}
		if ctxKeep.Service != nil {
			val, found = lookupCustomVarFold(ctxKeep.Service.CustomVars, varName)
		}
		if !found && ctxKeep.ServiceStatus != nil {
			val, found = lookupCustomVarFold(ctxKeep.ServiceStatus.CustomVars, varName)
		}
	case strings.HasPrefix(upper, "_CONTACT") && len(upper) > len("_CONTACT"):
		varName = upper[len("_CONTACT"):]
		source = "contact_custom_var"
		if ctxKeep.Contact != nil {
			val, found = lookupCustomVarFold(ctxKeep.Contact.CustomVars, varName)
		}
	default:
		return CheckMacroResolution{Token: token, Source: "unresolved", Value: "", Redacted: false}, "", false
	}

	secret := sensitive || isSecretMacro(token)
	if !found {
		if secret {
			return CheckMacroResolution{Token: token, Source: "unresolved", Value: "[REDACTED]", Redacted: true}, "", false
		}
		return CheckMacroResolution{Token: token, Source: "unresolved", Value: "", Redacted: false}, "", false
	}
	if secret {
		return CheckMacroResolution{Token: token, Source: source, Value: "[REDACTED]", Redacted: true}, val, val != ""
	}
	cleaned := redact.SecretString(val)
	if cleaned != val {
		return CheckMacroResolution{Token: token, Source: source, Value: cleaned, Redacted: true}, val, false
	}
	return CheckMacroResolution{Token: token, Source: source, Value: val, Redacted: false}, val, false
}

func lookupCustomVarFold(vars map[string]string, upperName string) (string, bool) {
	if len(vars) == 0 {
		return "", false
	}
	if v, ok := vars["_"+upperName]; ok {
		return v, true
	}
	if v, ok := vars[upperName]; ok {
		return v, true
	}
	for k, v := range vars {
		if strings.EqualFold(strings.TrimPrefix(k, "_"), upperName) {
			return v, true
		}
	}
	return "", false
}

func classifyStandardMacroSource(upper string) string {
	switch {
	case strings.HasPrefix(upper, "TOTAL"):
		if strings.HasPrefix(upper, "TOTALHOSTSERVICES") {
			return "host"
		}
		return "global"
	case strings.HasPrefix(upper, "NOTIFICATION"), strings.HasSuffix(upper, "PERFDATAFILE"):
		return "global"
	case strings.HasPrefix(upper, "HOSTGROUP") && upper != "HOSTGROUPNAMES":
		return "hostgroup"
	case strings.HasPrefix(upper, "SERVICEGROUP") && upper != "SERVICEGROUPNAMES":
		return "servicegroup"
	case strings.HasPrefix(upper, "CONTACTGROUP") && upper != "CONTACTGROUPNAMES":
		return "contactgroup"
	case strings.HasPrefix(upper, "CONTACT"):
		return "contact"
	case strings.Contains(upper, "HOST"):
		return "host"
	case strings.Contains(upper, "SERVICE"):
		return "service"
	default:
		return "global"
	}
}

// redactedDiagOnDemand wraps a macro.OnDemandLookup so every host, service,
// group, and contact object returned during redacted macro expansion has its
// custom vars, notes, URLs, and check_command !args scrubbed BEFORE expansion,
// while recording raw secret custom vars for defense-in-depth scrubbing.
type redactedDiagOnDemand struct {
	inner        macro.OnDemandLookup
	recordSecret func(string)
}

func (r *redactedDiagOnDemand) LookupHost(name string) (*domain.Host, *domain.HostStatus) {
	if r == nil || r.inner == nil {
		return nil, nil
	}
	h, st := r.inner.LookupHost(name)
	if r.recordSecret != nil {
		if h != nil {
			collectSecretCustomVars(h.CustomVars, r.recordSecret)
		}
		if st != nil {
			collectSecretCustomVars(st.CustomVars, r.recordSecret)
		}
	}
	return redactHostForDiag(h), redactHostStatusForDiag(st)
}

func (r *redactedDiagOnDemand) LookupService(host, desc string) (*domain.Service, *domain.ServiceStatus) {
	if r == nil || r.inner == nil {
		return nil, nil
	}
	s, st := r.inner.LookupService(host, desc)
	if r.recordSecret != nil {
		if s != nil {
			collectSecretCustomVars(s.CustomVars, r.recordSecret)
		}
		if st != nil {
			collectSecretCustomVars(st.CustomVars, r.recordSecret)
		}
	}
	return redactServiceForDiag(s), redactServiceStatusForDiag(st)
}

func (r *redactedDiagOnDemand) LookupHostGroup(name string) (*domain.HostGroup, []*domain.HostStatus) {
	if r == nil || r.inner == nil {
		return nil, nil
	}
	gl, ok := r.inner.(macro.GroupLookup)
	if !ok {
		return nil, nil
	}
	hg, members := gl.LookupHostGroup(name)
	var outMembers []*domain.HostStatus
	if len(members) > 0 {
		outMembers = make([]*domain.HostStatus, len(members))
		for i, m := range members {
			if m != nil && r.recordSecret != nil {
				collectSecretCustomVars(m.CustomVars, r.recordSecret)
			}
			outMembers[i] = redactHostStatusForDiag(m)
		}
	}
	return redactHostGroupForDiag(hg), outMembers
}

func (r *redactedDiagOnDemand) LookupServiceGroup(name string) (*domain.ServiceGroup, []*domain.ServiceStatus) {
	if r == nil || r.inner == nil {
		return nil, nil
	}
	gl, ok := r.inner.(macro.GroupLookup)
	if !ok {
		return nil, nil
	}
	sg, members := gl.LookupServiceGroup(name)
	var outMembers []*domain.ServiceStatus
	if len(members) > 0 {
		outMembers = make([]*domain.ServiceStatus, len(members))
		for i, m := range members {
			if m != nil && r.recordSecret != nil {
				collectSecretCustomVars(m.CustomVars, r.recordSecret)
			}
			outMembers[i] = redactServiceStatusForDiag(m)
		}
	}
	return redactServiceGroupForDiag(sg), outMembers
}

func (r *redactedDiagOnDemand) LookupContact(name string) *domain.Contact {
	if r == nil || r.inner == nil {
		return nil
	}
	cl, ok := r.inner.(macro.ContactLookup)
	if !ok {
		return nil
	}
	c := cl.LookupContact(name)
	if c != nil && r.recordSecret != nil {
		collectSecretCustomVars(c.CustomVars, r.recordSecret)
	}
	return redactContactForDiag(c)
}

func (r *redactedDiagOnDemand) LookupContactGroup(name string) *domain.ContactGroup {
	if r == nil || r.inner == nil {
		return nil
	}
	cl, ok := r.inner.(macro.ContactLookup)
	if !ok {
		return nil
	}
	return cl.LookupContactGroup(name)
}

func (r *redactedDiagOnDemand) ContactGroupsOf(contact string) []string {
	if r == nil || r.inner == nil {
		return nil
	}
	cl, ok := r.inner.(macro.ContactLookup)
	if !ok {
		return nil
	}
	return cl.ContactGroupsOf(contact)
}

func (r *redactedDiagOnDemand) HostServices(host string) macro.HostServices {
	if r == nil || r.inner == nil {
		return macro.HostServices{}
	}
	hp, ok := r.inner.(macro.HostServicesProvider)
	if !ok {
		return macro.HostServices{}
	}
	return hp.HostServices(host)
}

func (r *redactedDiagOnDemand) GetSummary() *macro.SummaryStats {
	if r == nil || r.inner == nil {
		return nil
	}
	sp, ok := r.inner.(macro.SummaryProvider)
	if !ok {
		return nil
	}
	return sp.GetSummary()
}

func (r *redactedDiagOnDemand) SummaryOf(contact string) *macro.SummaryStats {
	if r == nil || r.inner == nil {
		return nil
	}
	if cp, ok := r.inner.(macro.ContactSummaryProvider); ok {
		return cp.SummaryOf(contact)
	}
	if sp, ok := r.inner.(macro.SummaryProvider); ok {
		return sp.GetSummary()
	}
	return nil
}

func redactHostForDiag(in *domain.Host) *domain.Host {
	if in == nil {
		return nil
	}
	h := *in
	h.CustomVars = redact.CustomVars(h.CustomVars)
	h.CheckCommand = redact.SecretString(h.CheckCommand)
	h.EventHandler = redact.SecretString(h.EventHandler)
	h.Notes = redact.SecretOutputString(h.Notes)
	h.NotesURL = redact.SecretOutputString(h.NotesURL)
	h.ActionURL = redact.SecretOutputString(h.ActionURL)
	return &h
}

func redactHostStatusForDiag(in *domain.HostStatus) *domain.HostStatus {
	if in == nil {
		return nil
	}
	hs := *in
	hs.CustomVars = redact.CustomVars(hs.CustomVars)
	hs.CheckCommand = redact.SecretString(hs.CheckCommand)
	hs.EventHandler = redact.SecretString(hs.EventHandler)
	hs.Notes = redact.SecretOutputString(hs.Notes)
	hs.NotesURL = redact.SecretOutputString(hs.NotesURL)
	hs.ActionURL = redact.SecretOutputString(hs.ActionURL)
	hs.Output = redact.SecretOutputString(hs.Output)
	hs.LongOutput = redact.SecretOutputString(hs.LongOutput)
	hs.PerfdataRaw = redact.SecretOutputString(hs.PerfdataRaw)
	hs.AckComment = redact.SecretOutputString(hs.AckComment)
	return &hs
}

func redactServiceForDiag(in *domain.Service) *domain.Service {
	if in == nil {
		return nil
	}
	svc := *in
	svc.CustomVars = redact.CustomVars(svc.CustomVars)
	svc.CheckCommand = redact.SecretString(svc.CheckCommand)
	svc.EventHandler = redact.SecretString(svc.EventHandler)
	svc.Notes = redact.SecretOutputString(svc.Notes)
	svc.NotesURL = redact.SecretOutputString(svc.NotesURL)
	svc.ActionURL = redact.SecretOutputString(svc.ActionURL)
	return &svc
}

func redactServiceStatusForDiag(in *domain.ServiceStatus) *domain.ServiceStatus {
	if in == nil {
		return nil
	}
	ss := *in
	ss.CustomVars = redact.CustomVars(ss.CustomVars)
	ss.CheckCommand = redact.SecretString(ss.CheckCommand)
	ss.EventHandler = redact.SecretString(ss.EventHandler)
	ss.Notes = redact.SecretOutputString(ss.Notes)
	ss.NotesURL = redact.SecretOutputString(ss.NotesURL)
	ss.ActionURL = redact.SecretOutputString(ss.ActionURL)
	ss.Output = redact.SecretOutputString(ss.Output)
	ss.LongOutput = redact.SecretOutputString(ss.LongOutput)
	ss.PerfdataRaw = redact.SecretOutputString(ss.PerfdataRaw)
	ss.AckComment = redact.SecretOutputString(ss.AckComment)
	return &ss
}

func redactContactForDiag(in *domain.Contact) *domain.Contact {
	if in == nil {
		return nil
	}
	c := *in
	c.CustomVars = redact.CustomVars(c.CustomVars)
	return &c
}

func redactHostGroupForDiag(in *domain.HostGroup) *domain.HostGroup {
	if in == nil {
		return nil
	}
	hg := *in
	hg.Notes = redact.SecretOutputString(hg.Notes)
	hg.NotesURL = redact.SecretOutputString(hg.NotesURL)
	hg.ActionURL = redact.SecretOutputString(hg.ActionURL)
	return &hg
}

func redactServiceGroupForDiag(in *domain.ServiceGroup) *domain.ServiceGroup {
	if in == nil {
		return nil
	}
	sg := *in
	sg.Notes = redact.SecretOutputString(sg.Notes)
	sg.NotesURL = redact.SecretOutputString(sg.NotesURL)
	sg.ActionURL = redact.SecretOutputString(sg.ActionURL)
	return &sg
}

func buildRedactedMacroContext(realCtx *macro.Context, redactedArgs []string, redactedOnDemand macro.OnDemandLookup) macro.Context {
	rc := *realCtx
	rc.Args = redactedArgs
	rc.OnDemand = redactedOnDemand
	if len(realCtx.UserMacros) > 0 {
		um := make(map[string]string, len(realCtx.UserMacros))
		for k := range realCtx.UserMacros {
			um[k] = "[REDACTED]"
		}
		rc.UserMacros = um
	}
	rc.Host = redactHostForDiag(realCtx.Host)
	rc.HostStatus = redactHostStatusForDiag(realCtx.HostStatus)
	rc.Service = redactServiceForDiag(realCtx.Service)
	rc.ServiceStatus = redactServiceStatusForDiag(realCtx.ServiceStatus)
	rc.Contact = redactContactForDiag(realCtx.Contact)
	rc.HostGroup = redactHostGroupForDiag(realCtx.HostGroup)
	rc.ServiceGroup = redactServiceGroupForDiag(realCtx.ServiceGroup)
	return rc
}

func redactResolvedArgv(rawTokens, expandedArgv, secrets []string) []string {
	out := make([]string, len(expandedArgv))
	prevSecretFlag := ""
	for i, arg := range expandedArgv {
		if prevSecretFlag != "" {
			if prevSecretFlag == "-p" && isNumericPort(arg) {
				out[i] = arg
			} else {
				out[i] = "[REDACTED]"
			}
			prevSecretFlag = ""
			continue
		}
		if isAttachedNumericPortFlag(arg) {
			out[i] = arg
		} else {
			out[i] = redactCheckText(normalizeRedactedURLPlaceholder(arg), secrets)
		}
		switch {
		case redact.IsSecretFlagArg(arg):
			prevSecretFlag = strings.TrimSpace(arg)
		case i < len(rawTokens) && redact.IsSecretFlagArg(rawTokens[i]):
			prevSecretFlag = strings.TrimSpace(rawTokens[i])
		}
	}
	return out
}

// redactCheckCommandLine redacts secrets in a raw command line template while
// preserving numeric TCP/UDP port arguments (-p 443, -p=8080, -p443 in 1..65535).
func redactCheckCommandLine(rawLine string, secrets []string) string {
	if rawLine == "" || !strings.Contains(rawLine, "-p") {
		return redactCheckText(rawLine, secrets)
	}
	var b strings.Builder
	b.Grow(len(rawLine))
	segStart := 0
	n := len(rawLine)
	for i := 0; i < n; {
		rel := strings.Index(rawLine[i:], "-p")
		if rel < 0 {
			break
		}
		pos := i + rel
		// Must start at beginning of string or after whitespace.
		if pos > 0 && rawLine[pos-1] != ' ' && rawLine[pos-1] != '\t' && rawLine[pos-1] != '\n' && rawLine[pos-1] != '\r' {
			i = pos + 2
			continue
		}
		j := pos + 2
		switch {
		case j < n && (rawLine[j] == ' ' || rawLine[j] == '\t'):
			for j < n && (rawLine[j] == ' ' || rawLine[j] == '\t') {
				j++
			}
		case j < n && rawLine[j] == '=':
			j++
		}
		numStart := j
		for j < n && rawLine[j] >= '0' && rawLine[j] <= '9' {
			j++
		}
		atBoundary := j == n || rawLine[j] == ' ' || rawLine[j] == '\t' || rawLine[j] == '\n' || rawLine[j] == '\r'
		if atBoundary && isNumericPort(rawLine[numStart:j]) {
			b.WriteString(redactCheckText(rawLine[segStart:pos], secrets))
			b.WriteString(rawLine[pos:j])
			segStart = j
			i = j
			continue
		}
		i = pos + 2
	}
	b.WriteString(redactCheckText(rawLine[segStart:], secrets))
	return b.String()
}

func redactCheckText(s string, secrets []string) string {
	if s == "" {
		return ""
	}
	out := redact.SecretOutputString(s)
	for _, sec := range secrets {
		if sec != "" && strings.Contains(out, sec) {
			out = strings.ReplaceAll(out, sec, "[REDACTED]")
		}
	}
	return out
}

// clampCheckTestTimeout computes the effective one-shot probe timeout clamped to <= 15s.
func clampCheckTestTimeout(reqTimeoutSec int, objTimeout time.Duration) time.Duration {
	if reqTimeoutSec > 0 {
		return time.Duration(min(reqTimeoutSec, maxCheckTestTimeoutSec)) * time.Second
	}
	if objTimeout > 0 {
		return min(objTimeout, time.Duration(maxCheckTestTimeoutSec)*time.Second)
	}
	return time.Duration(defaultCheckTestTimeoutSec) * time.Second
}

// ParseCheckPerfdata parses a raw Nagios perfdata string using internal/perfdata
// and evaluates each metric against its Nagios warn/crit threshold ranges.
func ParseCheckPerfdata(raw string) []CheckPerfdataMetric {
	return parseCheckPerfdataWithSecrets(raw, nil)
}

func parseCheckPerfdataWithSecrets(raw string, secrets []string) []CheckPerfdataMetric {
	if strings.TrimSpace(raw) == "" {
		return []CheckPerfdataMetric{}
	}
	parsed, _ := perfdata.Parse(raw) //nolint:errcheck // best-effort partial perfdata metrics are preserved alongside syntax warnings
	return evaluateCheckPerfdataWithSecrets(parsed, secrets)
}

// EvaluateCheckPerfdata converts parsed PerfMetrics into CheckPerfdataMetric DTOs
// with Nagios range threshold status ("ok", "warning", or "critical").
func EvaluateCheckPerfdata(metrics []domain.PerfMetric) []CheckPerfdataMetric {
	return evaluateCheckPerfdataWithSecrets(metrics, nil)
}

func evaluateCheckPerfdataWithSecrets(metrics []domain.PerfMetric, secrets []string) []CheckPerfdataMetric {
	out := make([]CheckPerfdataMetric, 0, len(metrics))
	for _, m := range metrics {
		if math.IsNaN(m.Value) || math.IsInf(m.Value, 0) {
			continue
		}
		out = append(out, CheckPerfdataMetric{
			Label:  redactCheckText(m.Label, secrets),
			Value:  m.Value,
			UOM:    redactCheckText(m.UOM, secrets),
			Warn:   cloneFloatPtr(m.Warn),
			Crit:   cloneFloatPtr(m.Crit),
			Min:    cloneFloatPtr(m.Min),
			Max:    cloneFloatPtr(m.Max),
			Status: evaluatePerfMetricStatus(m),
		})
	}
	return out
}

func cloneFloatPtr(v *float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return nil
	}
	c := *v
	return &c
}

func evaluatePerfMetricStatus(m domain.PerfMetric) string {
	if perfThresholdBreached(m.Value, m.Crit, m.CritRaw) {
		return "critical"
	}
	if perfThresholdBreached(m.Value, m.Warn, m.WarnRaw) {
		return "warning"
	}
	return "ok"
}

func perfThresholdBreached(value float64, scalar *float64, raw string) bool {
	if trimmed := strings.TrimSpace(raw); trimmed != "" {
		alert, err := perfdata.CheckRange(trimmed, value)
		if err != nil {
			return false
		}
		return alert
	}
	if scalar == nil {
		return false
	}
	return value > *scalar || value < 0
}

func isNetguardPolicyBlocked(res domain.CheckResult) bool {
	if res.ExitCode == 0 {
		return false
	}
	needle := netguard.ErrBlockedAddress.Error()
	return strings.Contains(res.Output, needle) || strings.Contains(res.LongOutput, needle)
}

func buildCheckTestResponse(plan checkDiagPlan, objType domain.ObjectType, res domain.CheckResult) CheckTestResponse {
	state := domain.HostStateFromExitCode(res.ExitCode).String()
	if objType == domain.ObjectService {
		state = domain.ServiceStateFromExitCode(res.ExitCode).String()
	}

	var metrics []CheckPerfdataMetric
	if strings.TrimSpace(res.PerfdataRaw) != "" {
		metrics = parseCheckPerfdataWithSecrets(res.PerfdataRaw, plan.SecretValues)
	} else {
		metrics = evaluateCheckPerfdataWithSecrets(res.Perfdata, plan.SecretValues)
	}

	durMs := res.ExecutionTimeMs
	if math.IsNaN(durMs) || math.IsInf(durMs, 0) || durMs < 0 {
		durMs = 0
	}

	output := redactCheckText(res.Output, plan.SecretValues)
	longOutput := redactCheckText(res.LongOutput, plan.SecretValues)
	blockedByPolicy := isNetguardPolicyBlocked(res)
	if blockedByPolicy {
		state = "BLOCKED"
		output = fmt.Sprintf(
			"Blocked by server network guard policy (configure FUSHINBAN_DISCOVERY_ALLOWED_CIDRS to allow this private/loopback target): %s",
			output,
		)
	}

	return CheckTestResponse{
		OK:              res.ExitCode == 0 && !blockedByPolicy,
		ExitCode:        res.ExitCode,
		State:           state,
		BlockedByPolicy: blockedByPolicy,
		DurationMs:      durMs,
		Output:          output,
		LongOutput:      longOutput,
		ResolvedArgv:    nonNilSlice(plan.Inspect.ResolvedArgvRedacted),
		CommandName:     plan.Inspect.CommandName,
		BuiltinPlugin:   plan.Inspect.BuiltinPlugin,
		Perfdata:        nonNilSlice(metrics),
	}
}

func validateCheckTargetInput(hostName, serviceDesc, commandOverride string) (errMsg string) {
	if hostName == "" {
		return "host_name is required"
	}
	if len(hostName) > maxCheckTargetNameLen || len(serviceDesc) > maxCheckTargetNameLen {
		return fmt.Sprintf("host_name and service_desc must not exceed %d characters", maxCheckTargetNameLen)
	}
	if strings.ContainsAny(hostName, "\x00\r\n") || strings.ContainsAny(serviceDesc, "\x00\r\n") {
		return "host_name and service_desc must not contain control characters"
	}
	if len(commandOverride) > maxCheckCommandOverrideLen {
		return fmt.Sprintf("command_override exceeds maximum length of %d characters", maxCheckCommandOverrideLen)
	}
	if strings.ContainsRune(commandOverride, '\x00') {
		return "command_override must not contain NUL bytes"
	}
	return ""
}
