// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/fsm"
	"github.com/cepalle/fushinban/internal/macro"
	"github.com/cepalle/fushinban/internal/redact"
)

const (
	defaultTestNotifyHost    = "fushinban-test-host"
	defaultTestNotifyMessage = "Synthetic notification delivery diagnostic"
	testNotifyPrefix         = "[FUSHINBAN TEST]"
	maxDepMasterLookups      = 64
	maxSimProblemDurationSec = 30 * 24 * 3600 // 30 days
)

var testNotifyURLRe = regexp.MustCompile(`(?i)\b(https?|webhook)://[^\s"'<>()\[\]{},;]+`)

// NotificationSimulateRequest models the input payload for POST /api/v1/notifications/simulate.
type NotificationSimulateRequest struct {
	HostName           string                  `json:"host_name"`
	ServiceDesc        string                  `json:"service_desc,omitempty"`
	State              string                  `json:"state,omitempty"`
	NotificationType   domain.NotificationType `json:"notification_type,omitempty"`
	NotificationNumber int                     `json:"notification_number,omitempty"`
	ProblemDurationSec *int64                  `json:"problem_duration_sec,omitempty"`
	Timestamp          *time.Time              `json:"timestamp,omitempty"`
}

// NotificationTestRequest models the admin input payload for POST /api/v1/admin/notifications/test.
type NotificationTestRequest struct {
	ContactName string `json:"contact_name"`
	CommandName string `json:"command_name,omitempty"`
	Channel     string `json:"channel,omitempty"`
	HostName    string `json:"host_name,omitempty"`
	ServiceDesc string `json:"service_desc,omitempty"`
	Message     string `json:"message,omitempty"`
}

// NotificationTestResponse reports the redacted delivery result of a synthetic test notification.
type NotificationTestResponse struct {
	OK          bool    `json:"ok"`
	ContactName string  `json:"contact_name"`
	Command     string  `json:"command"`
	Channel     string  `json:"channel"`
	LatencyMs   float64 `json:"latency_ms"`
	Output      string  `json:"output"`
	Error       string  `json:"error,omitempty"`
}

func validateNotificationSimulateRequest(req NotificationSimulateRequest) (hostName, serviceDesc string, objType domain.ObjectType, notifType domain.NotificationType, errMsg string) {
	hostName = strings.TrimSpace(req.HostName)
	serviceDesc = strings.TrimSpace(req.ServiceDesc)
	if hostName == "" {
		return "", "", "", "", "host_name is required"
	}
	if serviceDesc != "" {
		objType = domain.ObjectService
	} else {
		objType = domain.ObjectHost
	}

	if req.NotificationNumber < 0 {
		return "", "", "", "", "notification_number must be non-negative"
	}
	if req.ProblemDurationSec != nil {
		if *req.ProblemDurationSec < 0 {
			return "", "", "", "", "problem_duration_sec must be non-negative"
		}
		if *req.ProblemDurationSec > maxSimProblemDurationSec {
			return "", "", "", "", fmt.Sprintf("problem_duration_sec must not exceed %d (30 days)", maxSimProblemDurationSec)
		}
	}

	if rawState := strings.TrimSpace(req.State); rawState != "" {
		if objType == domain.ObjectService {
			if _, ok := domain.ParseServiceState(rawState); !ok {
				return "", "", "", "", fmt.Sprintf("invalid service state %q", req.State)
			}
		} else {
			if _, ok := domain.ParseHostState(rawState); !ok {
				return "", "", "", "", fmt.Sprintf("invalid host state %q", req.State)
			}
		}
	}

	notifType = strings.ToUpper(strings.TrimSpace(req.NotificationType))
	switch notifType {
	case "",
		domain.NotificationProblem,
		domain.NotificationRecovery,
		domain.NotificationFlappingStart,
		domain.NotificationFlappingStop,
		domain.NotificationFlappingDisabled,
		domain.NotificationDowntimeStart,
		domain.NotificationDowntimeEnd,
		domain.NotificationDowntimeCancelled,
		domain.NotificationAcknowledgement,
		domain.NotificationCustom:
	default:
		return "", "", "", "", fmt.Sprintf("invalid notification_type %q", req.NotificationType)
	}

	return hostName, serviceDesc, objType, notifType, ""
}

// redactSimulationResultForRole removes command arguments and secret tokens from
// simulated contact routes for non-admin callers while preserving contact names,
// eligibility, notification ways, and suppression reasons.
func redactSimulationResultForRole(res fsm.NotificationSimulationResult, role string) fsm.NotificationSimulationResult {
	res.SuppressionReasons = nonNilSlice(res.SuppressionReasons)
	res.MatchedEscalations = nonNilSlice(res.MatchedEscalations)
	res.Contacts = nonNilSlice(res.Contacts)
	if isAdminRole(role) {
		for i := range res.Contacts {
			res.Contacts[i].Commands = nonNilSlice(res.Contacts[i].Commands)
			res.Contacts[i].NotificationWays = nonNilSlice(res.Contacts[i].NotificationWays)
		}
		return res
	}
	out := res
	out.Contacts = make([]fsm.SimulatedContactRoute, len(res.Contacts))
	for i, c := range res.Contacts {
		cp := c
		cp.NotificationWays = nonNilSlice(append([]string(nil), c.NotificationWays...))
		cmds := make([]string, 0, len(c.Commands))
		for _, spec := range c.Commands {
			cmdName, _ := macro.SplitCommandCall(spec)
			cmds = append(cmds, redactSecretString(cmdName))
		}
		cp.Commands = cmds
		out.Contacts[i] = cp
	}
	return out
}

// collectDependencyMasterKeys returns the bounded set of master host names and service
// keys needed to evaluate dependency suppression for a single target host or service.
func collectDependencyMasterKeys(
	objType domain.ObjectType,
	hostName, serviceDesc string,
	hostDeps []domain.HostDependency,
	svcDeps []domain.ServiceDependency,
	svcParents []domain.ServiceKey,
) (hostNames []string, svcKeys []domain.ServiceKey) {
	if objType == domain.ObjectHost {
		byDep := make(map[string][]domain.HostDependency)
		for _, d := range hostDeps {
			byDep[d.DependentHostName] = append(byDep[d.DependentHostName], d)
		}
		visited := map[string]bool{hostName: true}
		queue := []string{hostName}
		for len(queue) > 0 && len(hostNames) < maxDepMasterLookups {
			cur := queue[0]
			queue = queue[1:]
			for _, d := range byDep[cur] {
				if d.HostName == "" || visited[d.HostName] {
					continue
				}
				visited[d.HostName] = true
				hostNames = append(hostNames, d.HostName)
				if d.InheritsParent && len(hostNames) < maxDepMasterLookups {
					queue = append(queue, d.HostName)
				}
			}
		}
		return hostNames, nil
	}

	byDep := make(map[domain.ServiceKey][]domain.ServiceDependency)
	for _, d := range svcDeps {
		k := domain.ServiceKey{HostName: d.DependentHostName, Description: d.DependentServiceDescription}
		byDep[k] = append(byDep[k], d)
	}
	root := domain.ServiceKey{HostName: hostName, Description: serviceDesc}
	visited := map[domain.ServiceKey]bool{root: true}
	queue := []domain.ServiceKey{root}
	for _, p := range svcParents {
		if p.HostName != "" && p.Description != "" && !visited[p] && len(svcKeys) < maxDepMasterLookups {
			visited[p] = true
			svcKeys = append(svcKeys, p)
		}
	}
	for len(queue) > 0 && len(svcKeys) < maxDepMasterLookups {
		cur := queue[0]
		queue = queue[1:]
		for _, d := range byDep[cur] {
			mk := domain.ServiceKey{HostName: d.HostName, Description: d.ServiceDescription}
			if mk.HostName == "" || mk.Description == "" || visited[mk] {
				continue
			}
			visited[mk] = true
			svcKeys = append(svcKeys, mk)
			if d.InheritsParent && len(svcKeys) < maxDepMasterLookups {
				queue = append(queue, mk)
			}
		}
	}
	return nil, svcKeys
}

func normalizeRequestedNotifierChannel(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "builtin://")
	switch s {
	case "":
		return ""
	case "host":
		return "host"
	case "service":
		return "service"
	case "log", "notify_log", "notify-log":
		return "notify_log"
	case "webhook", "notify_webhook", "notify-webhook":
		return "notify_webhook"
	case "smtp", "email", "mail", "notify_smtp", "notify-smtp":
		return "notify_smtp"
	default:
		return s
	}
}

func classifyNotifierToken(rawToken string) string {
	lower := strings.ToLower(strings.TrimSpace(rawToken))
	if lower == "" {
		return "notify_log"
	}
	if strings.HasPrefix(lower, "webhook://") {
		return "notify_webhook"
	}
	key := strings.TrimPrefix(lower, "builtin://")
	switch key {
	case "log", "notify_log", "notify-log":
		return "notify_log"
	case "notify_webhook":
		return "notify_webhook"
	case "notify_smtp", "notify-smtp":
		return "notify_smtp"
	default:
		return "external"
	}
}

func classifyNotifierCommandLine(cmdLine string) string {
	tokens, err := macro.SplitCommandLine(cmdLine)
	if err != nil {
		return "invalid"
	}
	if len(tokens) == 0 {
		return "notify_log"
	}
	return classifyNotifierToken(tokens[0])
}

func isSafeBuiltinNotifierChannel(ch string) bool {
	switch ch {
	case "notify_log", "notify_webhook", "notify_smtp":
		return true
	default:
		return false
	}
}

// sanitizeTestNotificationDiagnostic redacts secret tokens, credentials, and any
// webhook URL userinfo/paths/query parameters from live test-alert outputs and errors
// before returning them to callers or persisting them in the audit log.
func sanitizeTestNotificationDiagnostic(raw string) string {
	if raw == "" {
		return ""
	}
	out := testNotifyURLRe.ReplaceAllStringFunc(raw, func(match string) string {
		trimmed := strings.TrimRight(match, ".:")
		suffix := match[len(trimmed):]
		scheme, _, _ := strings.Cut(trimmed, "://")
		scheme = strings.ToLower(scheme)
		u, err := url.Parse(trimmed)
		if err != nil || u.Host == "" {
			if scheme == "webhook" {
				return "webhook://REDACTED" + suffix
			}
			return scheme + "://[REDACTED]" + suffix
		}
		if scheme == "webhook" {
			return "webhook://" + u.Host + "/REDACTED" + suffix
		}
		return scheme + "://" + u.Host + "/[REDACTED]" + suffix
	})
	return redact.SecretOutputString(out)
}

type selectedTestCommand struct {
	spec        string
	name        string
	args        []string
	commandLine string
	channel     string
}

func collectContactCommandSpecs(c domain.Contact, ways map[string]domain.NotificationWay, preferService bool) []string {
	var out []string
	add := func(list []string) {
		for _, spec := range list {
			s := strings.TrimSpace(spec)
			if s == "" {
				continue
			}
			dup := false
			for _, existing := range out {
				if existing == s {
					dup = true
					break
				}
			}
			if !dup {
				out = append(out, s)
			}
		}
	}
	if preferService {
		add(c.ServiceNotificationCommands)
		for _, wn := range c.NotificationWays {
			if w, ok := ways[wn]; ok {
				add(w.ServiceNotificationCommands)
			}
		}
		add(c.HostNotificationCommands)
		for _, wn := range c.NotificationWays {
			if w, ok := ways[wn]; ok {
				add(w.HostNotificationCommands)
			}
		}
		return out
	}
	add(c.HostNotificationCommands)
	for _, wn := range c.NotificationWays {
		if w, ok := ways[wn]; ok {
			add(w.HostNotificationCommands)
		}
	}
	add(c.ServiceNotificationCommands)
	for _, wn := range c.NotificationWays {
		if w, ok := ways[wn]; ok {
			add(w.ServiceNotificationCommands)
		}
	}
	return out
}

// selectTestNotificationCommand resolves a compiled, non-arbitrary notification command
// for a contact. User input may only select among configured commands or built-in notify_log;
// raw command lines or injected !ARG arguments are strictly rejected.
func selectTestNotificationCommand(
	c domain.Contact,
	requestedCmd string,
	requestedChannel string,
	serviceDesc string,
	commands map[string]domain.Command,
	ways map[string]domain.NotificationWay,
) (selectedTestCommand, int, string) {
	reqCmd := strings.TrimSpace(requestedCmd)
	reqChan := normalizeRequestedNotifierChannel(requestedChannel)
	preferService := strings.TrimSpace(serviceDesc) != "" || reqChan == "service"

	if reqChan != "" && reqChan != "host" && reqChan != "service" && !isSafeBuiltinNotifierChannel(reqChan) {
		return selectedTestCommand{}, http.StatusBadRequest, fmt.Sprintf("unsupported notification channel %q", requestedChannel)
	}

	contactSpecs := collectContactCommandSpecs(c, ways, preferService)

	resolveSpec := func(spec string) (selectedTestCommand, bool) {
		name, args := macro.SplitCommandCall(spec)
		if cmd, ok := commands[name]; ok && strings.TrimSpace(cmd.CommandLine) != "" {
			return selectedTestCommand{
				spec:        spec,
				name:        name,
				args:        args,
				commandLine: cmd.CommandLine,
				channel:     classifyNotifierCommandLine(cmd.CommandLine),
			}, true
		}
		if name == "notify-log" || name == "notify_log" {
			return selectedTestCommand{
				spec:        name,
				name:        name,
				commandLine: "builtin://notify_log",
				channel:     "notify_log",
			}, true
		}
		return selectedTestCommand{}, false
	}

	// Explicit command_name selection.
	if reqCmd != "" {
		// First try exact match against contact's configured command specs or command names.
		for _, spec := range contactSpecs {
			specName, _ := macro.SplitCommandCall(spec)
			if spec == reqCmd || specName == reqCmd {
				sel, ok := resolveSpec(spec)
				if !ok {
					return selectedTestCommand{}, http.StatusNotFound, fmt.Sprintf("configured command %q not found", specName)
				}
				if reqChan != "" && reqChan != "host" && reqChan != "service" && sel.channel != reqChan {
					return selectedTestCommand{}, http.StatusBadRequest, fmt.Sprintf("command %q uses channel %q, not %q", sel.name, sel.channel, reqChan)
				}
				if !isSafeBuiltinNotifierChannel(sel.channel) {
					return selectedTestCommand{}, http.StatusBadRequest, fmt.Sprintf("command %q uses external execution, which is disallowed by live test diagnostics (use a builtin:// channel)", sel.name)
				}
				return sel, 0, ""
			}
		}

		// Never accept caller-injected !ARG arguments on commands not attached to the contact.
		if strings.Contains(reqCmd, "!") {
			return selectedTestCommand{}, http.StatusBadRequest, "command_name must not include custom !arguments unless matching a configured contact command"
		}
		sel, ok := resolveSpec(reqCmd)
		if !ok {
			return selectedTestCommand{}, http.StatusNotFound, fmt.Sprintf("notification command %q not found in configuration", reqCmd)
		}
		if reqChan != "" && reqChan != "host" && reqChan != "service" && sel.channel != reqChan {
			return selectedTestCommand{}, http.StatusBadRequest, fmt.Sprintf("command %q uses channel %q, not %q", sel.name, sel.channel, reqChan)
		}
		if !isSafeBuiltinNotifierChannel(sel.channel) {
			return selectedTestCommand{}, http.StatusBadRequest, fmt.Sprintf("command %q uses external execution, which is disallowed by live test diagnostics (use a builtin:// channel)", sel.name)
		}
		return sel, 0, ""
	}

	// Channel-directed selection.
	if reqChan == "notify_log" {
		for _, spec := range contactSpecs {
			if sel, ok := resolveSpec(spec); ok && sel.channel == "notify_log" {
				return sel, 0, ""
			}
		}
		return selectedTestCommand{
			spec:        "notify-log",
			name:        "notify-log",
			commandLine: "builtin://notify_log",
			channel:     "notify_log",
		}, 0, ""
	}
	if reqChan != "" && reqChan != "host" && reqChan != "service" {
		for _, spec := range contactSpecs {
			if sel, ok := resolveSpec(spec); ok && sel.channel == reqChan {
				return sel, 0, ""
			}
		}
		return selectedTestCommand{}, http.StatusBadRequest, fmt.Sprintf("contact %q has no configured %s notification command", c.Name, reqChan)
	}

	// Automatic default selection from contact's configured commands.
	sawExternal := ""
	for _, spec := range contactSpecs {
		sel, ok := resolveSpec(spec)
		if !ok {
			continue
		}
		if isSafeBuiltinNotifierChannel(sel.channel) {
			return sel, 0, ""
		}
		if sawExternal == "" {
			sawExternal = sel.name
		}
	}
	if sawExternal != "" {
		return selectedTestCommand{}, http.StatusBadRequest, fmt.Sprintf("contact %q only configures external command %q, which is disallowed by live test diagnostics (specify channel=notify_log or configure a builtin:// channel)", c.Name, sawExternal)
	}
	return selectedTestCommand{
		spec:        "notify-log",
		name:        "notify-log",
		commandLine: "builtin://notify_log",
		channel:     "notify_log",
	}, 0, ""
}

func formatTestNotificationMessage(raw string) string {
	msg := strings.TrimSpace(raw)
	if msg == "" {
		msg = defaultTestNotifyMessage
	}
	if strings.HasPrefix(strings.ToUpper(msg), testNotifyPrefix) {
		return msg
	}
	return testNotifyPrefix + " " + msg
}

func testNotificationTarget(req NotificationTestRequest) (objType domain.ObjectType, hostName, serviceDesc, state string) {
	hostName = cmp.Or(strings.TrimSpace(req.HostName), defaultTestNotifyHost)
	serviceDesc = strings.TrimSpace(req.ServiceDesc)
	if serviceDesc != "" {
		return domain.ObjectService, hostName, serviceDesc, domain.ServiceOK.String()
	}
	return domain.ObjectHost, hostName, "", domain.HostUp.String()
}
