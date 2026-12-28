// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

const maxFlapSamples = 21

// EvalContext provides deterministic time, period evaluator, and cluster policies.
type EvalContext struct {
	Now                  time.Time
	Periods              *timeperiod.Evaluator
	SuppressImpactAlerts bool
	ResultModulations    []domain.ResultModulation
	BIModulations        []domain.BusinessImpactModulation
}

// NotificationEvent describes a notification emitted by a state evaluation.
type NotificationEvent struct {
	Type        string // PROBLEM, RECOVERY, FLAPPING_START, FLAPPING_STOP
	State       string
	Output      string
	Number      int
	Targets     []string // resolved contact names if escalations matched
	UseEsc      bool
	EscInterval time.Duration
}

// EventHandlerEvent describes an event handler remediation triggered by a check transition.
type EventHandlerEvent struct {
	CommandSpec string
	ObjectType  domain.ObjectType
	HostName    string
	ServiceDesc string
	State       string
	StateType   domain.StateType
	Attempt     int
	Output      string
}

// TransitionResult summarizes what changed during a check evaluation.
type TransitionResult struct {
	StateChanged  bool
	HardChange    bool
	HistoryEntry  *domain.StateHistoryEntry
	Notifications []NotificationEvent
	EventHandler  *EventHandlerEvent
	ClearAck      bool
}

// EvaluateHostCheck applies a check result to status using Nagios/Shinken FSM rules.
func EvaluateHostCheck(
	status *domain.HostStatus,
	cfg domain.Host,
	res domain.CheckResult,
	escalations []domain.HostEscalation,
	ctx EvalContext,
) TransitionResult {
	var out TransitionResult
	now := res.CheckTime
	if now.IsZero() {
		now = ctx.Now
	}

	prevState := status.State
	prevStateType := status.StateType
	prevHardState := status.LastHardState

	exitCode, bi, activeMods := applyModulations(res.ExitCode, cfg.BusinessImpact, cfg.ResultModulations, cfg.BIModulations, ctx, now)
	res.ExitCode = exitCode
	status.BusinessImpact = bi
	status.ActiveModulations = activeMods

	newState := mapHostExitCode(res.ExitCode)
	maxAttempts := cfg.MaxCheckAttempts
	if maxAttempts < 1 {
		maxAttempts = 1
	}

	status.Output = res.Output
	status.LongOutput = res.LongOutput
	status.Perfdata = res.Perfdata
	status.PerfdataRaw = res.PerfdataRaw
	status.ExecutionTimeMs = res.ExecutionTimeMs
	status.LatencyMs = res.LatencyMs
	status.LastCheck = &now
	status.UpdatedAt = now

	if prevState == domain.HostPending {
		status.State = newState
		status.LastStateChange = &now
		if newState == domain.HostUp || maxAttempts == 1 || res.Passive {
			status.StateType = domain.StateHard
			status.Attempt = 1
			status.LastHardState = newState
			status.LastHardStateChange = &now
			if newState.IsProblem() {
				status.ProblemStartedAt = &now
			}
		} else {
			status.StateType = domain.StateSoft
			status.Attempt = 1
			status.ProblemStartedAt = &now
		}
		out.StateChanged = true
		out.HardChange = status.StateType == domain.StateHard
	} else if newState == domain.HostUp {
		status.State = domain.HostUp
		if prevState != domain.HostUp {
			out.StateChanged = true
			status.LastStateChange = &now
			if prevStateType == domain.StateHard {
				out.HardChange = true
				status.LastHardState = domain.HostUp
				status.LastHardStateChange = &now
				out.ClearAck = true
				status.Acknowledged = false
			}
			status.StateType = domain.StateHard
			status.Attempt = 1
			status.ProblemStartedAt = nil
			status.NotificationNumber = 0
		} else {
			status.StateType = domain.StateHard
			status.Attempt = 1
		}
	} else {
		// Problem state (DOWN or UNREACHABLE).
		if prevState == domain.HostUp {
			out.StateChanged = true
			status.LastStateChange = &now
			status.ProblemStartedAt = &now
			if res.Passive || maxAttempts == 1 {
				status.StateType = domain.StateHard
				status.Attempt = maxAttempts
				status.LastHardState = newState
				status.LastHardStateChange = &now
				out.HardChange = true
			} else {
				status.StateType = domain.StateSoft
				status.Attempt = 1
			}
		} else if prevStateType == domain.StateSoft {
			if prevState != newState {
				out.StateChanged = true
				status.LastStateChange = &now
			}
			if res.Passive || status.Attempt+1 >= maxAttempts {
				status.StateType = domain.StateHard
				status.Attempt = maxAttempts
				status.LastHardState = newState
				status.LastHardStateChange = &now
				out.HardChange = true
			} else {
				status.Attempt++
			}
		} else {
			// Already HARD problem.
			status.Attempt = maxAttempts
			if prevState != newState {
				out.StateChanged = true
				out.HardChange = true
				status.LastStateChange = &now
				status.LastHardState = newState
				status.LastHardStateChange = &now
			}
		}
		status.State = newState
	}

	// Update flapping detector.
	if cfg.FlapDetectionEnabled {
		flapEvt := updateFlapState(&status.StateHistory, int(status.State), &status.Flapping, &status.PercentStateChange, cfg.LowFlapThreshold, cfg.HighFlapThreshold)
		if flapEvt != "" && canSendBaseNotification(status.NotificationsEnabled, status.InDowntime, cfg.NotificationPeriod, ctx) {
			out.Notifications = append(out.Notifications, NotificationEvent{
				Type:   flapEvt,
				State:  status.State.String(),
				Output: status.Output,
			})
		}
	}

	if out.StateChanged || out.HardChange {
		out.HistoryEntry = &domain.StateHistoryEntry{
			ObjectType: domain.ObjectHost,
			HostName:   cfg.Name,
			State:      status.State.String(),
			StateType:  status.StateType,
			Attempt:    status.Attempt,
			Output:     status.Output,
			OccurredAt: now,
		}
	}

	if shouldTriggerEventHandler(cfg.EventHandlerEnabled, cfg.EventHandler, status.State.IsProblem(), status.StateType, out.HardChange, prevHardState.IsProblem()) {
		out.EventHandler = &EventHandlerEvent{
			CommandSpec: cfg.EventHandler,
			ObjectType:  domain.ObjectHost,
			HostName:    cfg.Name,
			State:       status.State.String(),
			StateType:   status.StateType,
			Attempt:     status.Attempt,
			Output:      status.Output,
		}
	}

	// Notification evaluation.
	if notif := evalHostNotification(status, cfg, prevHardState, out.HardChange, escalations, ctx, now); notif != nil {
		out.Notifications = append(out.Notifications, *notif)
	}

	return out
}

// EvaluateServiceCheck applies a check result to status using Nagios/Shinken FSM rules.
func EvaluateServiceCheck(
	status *domain.ServiceStatus,
	cfg domain.Service,
	res domain.CheckResult,
	escalations []domain.ServiceEscalation,
	ctx EvalContext,
) TransitionResult {
	var out TransitionResult
	now := res.CheckTime
	if now.IsZero() {
		now = ctx.Now
	}

	prevState := status.State
	prevStateType := status.StateType
	prevHardState := status.LastHardState

	exitCode, bi, activeMods := applyModulations(res.ExitCode, cfg.BusinessImpact, cfg.ResultModulations, cfg.BIModulations, ctx, now)
	res.ExitCode = exitCode
	status.BusinessImpact = bi
	status.ActiveModulations = activeMods

	newState := mapServiceExitCode(res.ExitCode)
	maxAttempts := cfg.MaxCheckAttempts
	if maxAttempts < 1 {
		maxAttempts = 1
	}

	status.Output = res.Output
	status.LongOutput = res.LongOutput
	status.Perfdata = res.Perfdata
	status.PerfdataRaw = res.PerfdataRaw
	status.ExecutionTimeMs = res.ExecutionTimeMs
	status.LatencyMs = res.LatencyMs
	status.LastCheck = &now
	status.UpdatedAt = now

	if prevState == domain.ServicePending {
		status.State = newState
		status.LastStateChange = &now
		if newState == domain.ServiceOK || maxAttempts == 1 || res.Passive || cfg.IsVolatile {
			status.StateType = domain.StateHard
			status.Attempt = 1
			status.LastHardState = newState
			status.LastHardStateChange = &now
			if newState.IsProblem() {
				status.ProblemStartedAt = &now
			}
		} else {
			status.StateType = domain.StateSoft
			status.Attempt = 1
			status.ProblemStartedAt = &now
		}
		out.StateChanged = true
		out.HardChange = status.StateType == domain.StateHard
	} else if newState == domain.ServiceOK {
		status.State = domain.ServiceOK
		if prevState != domain.ServiceOK {
			out.StateChanged = true
			status.LastStateChange = &now
			if prevStateType == domain.StateHard {
				out.HardChange = true
				status.LastHardState = domain.ServiceOK
				status.LastHardStateChange = &now
				out.ClearAck = true
				status.Acknowledged = false
			}
			status.StateType = domain.StateHard
			status.Attempt = 1
			status.ProblemStartedAt = nil
			status.NotificationNumber = 0
		} else {
			status.StateType = domain.StateHard
			status.Attempt = 1
		}
	} else {
		if cfg.IsVolatile {
			status.State = newState
			status.StateType = domain.StateHard
			status.Attempt = maxAttempts
			status.LastStateChange = &now
			status.LastHardState = newState
			status.LastHardStateChange = &now
			if status.ProblemStartedAt == nil {
				status.ProblemStartedAt = &now
			}
			out.StateChanged = true
			out.HardChange = true
		} else if prevState == domain.ServiceOK {
			out.StateChanged = true
			status.LastStateChange = &now
			status.ProblemStartedAt = &now
			if res.Passive || maxAttempts == 1 {
				status.StateType = domain.StateHard
				status.Attempt = maxAttempts
				status.LastHardState = newState
				status.LastHardStateChange = &now
				out.HardChange = true
			} else {
				status.StateType = domain.StateSoft
				status.Attempt = 1
			}
		} else if prevStateType == domain.StateSoft {
			if prevState != newState {
				out.StateChanged = true
				status.LastStateChange = &now
			}
			if res.Passive || status.Attempt+1 >= maxAttempts {
				status.StateType = domain.StateHard
				status.Attempt = maxAttempts
				status.LastHardState = newState
				status.LastHardStateChange = &now
				out.HardChange = true
			} else {
				status.Attempt++
			}
		} else {
			status.Attempt = maxAttempts
			if prevState != newState {
				out.StateChanged = true
				out.HardChange = true
				status.LastStateChange = &now
				status.LastHardState = newState
				status.LastHardStateChange = &now
			}
		}
		status.State = newState
	}

	if cfg.FlapDetectionEnabled {
		flapEvt := updateFlapState(&status.StateHistory, int(status.State), &status.Flapping, &status.PercentStateChange, cfg.LowFlapThreshold, cfg.HighFlapThreshold)
		if flapEvt != "" && canSendBaseNotification(status.NotificationsEnabled, status.InDowntime, cfg.NotificationPeriod, ctx) {
			out.Notifications = append(out.Notifications, NotificationEvent{
				Type:   flapEvt,
				State:  status.State.String(),
				Output: status.Output,
			})
		}
	}

	if out.StateChanged || out.HardChange {
		out.HistoryEntry = &domain.StateHistoryEntry{
			ObjectType:  domain.ObjectService,
			HostName:    cfg.HostName,
			ServiceDesc: cfg.Description,
			State:       status.State.String(),
			StateType:   status.StateType,
			Attempt:     status.Attempt,
			Output:      status.Output,
			OccurredAt:  now,
		}
	}

	if shouldTriggerEventHandler(cfg.EventHandlerEnabled, cfg.EventHandler, status.State.IsProblem(), status.StateType, out.HardChange, prevHardState.IsProblem()) {
		out.EventHandler = &EventHandlerEvent{
			CommandSpec: cfg.EventHandler,
			ObjectType:  domain.ObjectService,
			HostName:    cfg.HostName,
			ServiceDesc: cfg.Description,
			State:       status.State.String(),
			StateType:   status.StateType,
			Attempt:     status.Attempt,
			Output:      status.Output,
		}
	}

	if notif := evalServiceNotification(status, cfg, prevHardState, out.HardChange, escalations, ctx, now); notif != nil {
		out.Notifications = append(out.Notifications, *notif)
	}

	return out
}

func mapHostExitCode(code int) domain.HostState {
	switch code {
	case 0:
		return domain.HostUp
	case 2:
		return domain.HostDown
	default:
		if code == 1 {
			return domain.HostDown
		}
		return domain.HostDown
	}
}

func mapServiceExitCode(code int) domain.ServiceState {
	switch code {
	case 0:
		return domain.ServiceOK
	case 1:
		return domain.ServiceWarning
	case 2:
		return domain.ServiceCritical
	default:
		return domain.ServiceUnknown
	}
}

// updateFlapState computes Nagios/Shinken weighted 21-sample percent state change.
// Older transitions weigh 0.75 and newest transitions weigh 1.25.
func updateFlapState(history *[]int, stateVal int, flapping *bool, percent *float64, low, high float64) string {
	if low <= 0 {
		low = 5.0
	}
	if high <= 0 {
		high = 20.0
	}
	h := *history
	if len(h) < maxFlapSamples {
		if cap(h) < maxFlapSamples {
			grown := make([]int, len(h), maxFlapSamples)
			copy(grown, h)
			h = grown
		}
		h = append(h, stateVal)
	} else {
		// In-place shift avoids repeated slice reallocation churn once at steady-state 21 samples.
		copy(h, h[len(h)-maxFlapSamples+1:])
		h = h[:maxFlapSamples]
		h[maxFlapSamples-1] = stateVal
	}
	*history = h

	if len(h) < 2 {
		*percent = 0
		return ""
	}

	transitions := len(h) - 1
	var weightedChanges float64
	var maxWeight float64
	for i := 0; i < transitions; i++ {
		weight := 0.75 + 0.5*float64(i)/float64(transitions)
		maxWeight += weight
		if h[i] != h[i+1] {
			weightedChanges += weight
		}
	}
	if maxWeight > 0 {
		*percent = (weightedChanges / maxWeight) * 100.0
	}

	if !*flapping && *percent >= high {
		*flapping = true
		return "FLAPPING_START"
	}
	if *flapping && *percent < low {
		*flapping = false
		return "FLAPPING_STOP"
	}
	return ""
}

func canSendBaseNotification(enabled, inDowntime bool, period string, ctx EvalContext) bool {
	if !enabled || inDowntime {
		return false
	}
	if ctx.Periods != nil && !ctx.Periods.IsActive(period, ctx.Now) {
		return false
	}
	return true
}

func evalHostNotification(
	status *domain.HostStatus,
	cfg domain.Host,
	prevHardState domain.HostState,
	hardChange bool,
	escalations []domain.HostEscalation,
	ctx EvalContext,
	now time.Time,
) *NotificationEvent {
	// Cheap O(1) fast-path guards BEFORE timeperiod evaluation (skips 99%+ of healthy checks).
	if !status.NotificationsEnabled || status.InDowntime || status.Flapping {
		return nil
	}
	if status.State == domain.HostUp {
		if !hardChange || !prevHardState.IsProblem() || status.LastNotification == nil {
			return nil
		}
		if !optionAllowed(cfg.NotificationOptions, "r") {
			return nil
		}
		if !canSendBaseNotification(status.NotificationsEnabled, status.InDowntime, cfg.NotificationPeriod, ctx) {
			return nil
		}
		status.LastNotification = &now
		return &NotificationEvent{
			Type:   "RECOVERY",
			State:  status.State.String(),
			Output: status.Output,
		}
	}
	// Problem notification requires HARD state, not acked, not suppressed impact.
	if status.StateType != domain.StateHard || status.Acknowledged {
		return nil
	}
	if ctx.SuppressImpactAlerts && status.IsImpact && !status.IsProblem {
		return nil
	}
	optCode := "d"
	if status.State == domain.HostUnreachable {
		optCode = "u"
	}
	if !optionAllowed(cfg.NotificationOptions, optCode) {
		return nil
	}
	if cfg.FirstNotifDelay > 0 && status.ProblemStartedAt != nil && now.Sub(*status.ProblemStartedAt) < cfg.FirstNotifDelay {
		return nil
	}
	if !canSendBaseNotification(status.NotificationsEnabled, status.InDowntime, cfg.NotificationPeriod, ctx) {
		return nil
	}
	nextNum := status.NotificationNumber + 1
	interval := cfg.NotificationInterval
	var escTargets []string
	var useEsc bool
	var escInterval time.Duration
	for _, esc := range escalations {
		if matchesEscalation(nextNum, esc.FirstNotification, esc.LastNotification, esc.EscalationPeriod, esc.EscalationOptions, optCode, ctx) {
			useEsc = true
			escInterval = esc.NotificationInterval
			if esc.NotificationInterval > 0 {
				interval = esc.NotificationInterval
			}
			escTargets = append(escTargets, esc.Contacts...)
		}
	}

	if status.NotificationNumber == 0 || hardChange {
		status.NotificationNumber = nextNum
		status.LastNotification = &now
		return &NotificationEvent{
			Type:        "PROBLEM",
			State:       status.State.String(),
			Output:      status.Output,
			Number:      nextNum,
			Targets:     escTargets,
			UseEsc:      useEsc,
			EscInterval: escInterval,
		}
	}
	if interval > 0 && status.LastNotification != nil && now.Sub(*status.LastNotification) >= interval {
		status.NotificationNumber = nextNum
		status.LastNotification = &now
		return &NotificationEvent{
			Type:        "PROBLEM",
			State:       status.State.String(),
			Output:      status.Output,
			Number:      nextNum,
			Targets:     escTargets,
			UseEsc:      useEsc,
			EscInterval: escInterval,
		}
	}
	return nil
}

func evalServiceNotification(
	status *domain.ServiceStatus,
	cfg domain.Service,
	prevHardState domain.ServiceState,
	hardChange bool,
	escalations []domain.ServiceEscalation,
	ctx EvalContext,
	now time.Time,
) *NotificationEvent {
	// Cheap O(1) fast-path guards BEFORE timeperiod evaluation (skips 99%+ of healthy checks).
	if !status.NotificationsEnabled || status.InDowntime || status.Flapping {
		return nil
	}
	if status.State == domain.ServiceOK {
		if !hardChange || !prevHardState.IsProblem() || status.LastNotification == nil {
			return nil
		}
		if !optionAllowed(cfg.NotificationOptions, "r") {
			return nil
		}
		if !canSendBaseNotification(status.NotificationsEnabled, status.InDowntime, cfg.NotificationPeriod, ctx) {
			return nil
		}
		status.LastNotification = &now
		return &NotificationEvent{
			Type:   "RECOVERY",
			State:  status.State.String(),
			Output: status.Output,
		}
	}
	if status.StateType != domain.StateHard || status.Acknowledged {
		return nil
	}
	if ctx.SuppressImpactAlerts && status.IsImpact && !status.IsProblem {
		return nil
	}
	optCode := "w"
	switch status.State {
	case domain.ServiceCritical:
		optCode = "c"
	case domain.ServiceUnknown:
		optCode = "u"
	}
	if !optionAllowed(cfg.NotificationOptions, optCode) {
		return nil
	}
	if cfg.FirstNotifDelay > 0 && status.ProblemStartedAt != nil && now.Sub(*status.ProblemStartedAt) < cfg.FirstNotifDelay {
		return nil
	}
	if !canSendBaseNotification(status.NotificationsEnabled, status.InDowntime, cfg.NotificationPeriod, ctx) {
		return nil
	}
	nextNum := status.NotificationNumber + 1
	interval := cfg.NotificationInterval
	var escTargets []string
	var useEsc bool
	var escInterval time.Duration
	for _, esc := range escalations {
		if matchesEscalation(nextNum, esc.FirstNotification, esc.LastNotification, esc.EscalationPeriod, esc.EscalationOptions, optCode, ctx) {
			useEsc = true
			escInterval = esc.NotificationInterval
			if esc.NotificationInterval > 0 {
				interval = esc.NotificationInterval
			}
			escTargets = append(escTargets, esc.Contacts...)
		}
	}

	if status.NotificationNumber == 0 || hardChange {
		status.NotificationNumber = nextNum
		status.LastNotification = &now
		return &NotificationEvent{
			Type:        "PROBLEM",
			State:       status.State.String(),
			Output:      status.Output,
			Number:      nextNum,
			Targets:     escTargets,
			UseEsc:      useEsc,
			EscInterval: escInterval,
		}
	}
	if interval > 0 && status.LastNotification != nil && now.Sub(*status.LastNotification) >= interval {
		status.NotificationNumber = nextNum
		status.LastNotification = &now
		return &NotificationEvent{
			Type:        "PROBLEM",
			State:       status.State.String(),
			Output:      status.Output,
			Number:      nextNum,
			Targets:     escTargets,
			UseEsc:      useEsc,
			EscInterval: escInterval,
		}
	}
	return nil
}

func optionAllowed(options []string, code string) bool {
	if len(options) == 0 {
		return true
	}
	for _, o := range options {
		s := strings.TrimSpace(o)
		if strings.EqualFold(s, "n") || strings.EqualFold(s, "none") {
			return false
		}
		if strings.EqualFold(s, "a") || strings.EqualFold(s, "all") || strings.EqualFold(s, code) {
			return true
		}
	}
	return false
}

func matchesEscalation(notifNum, first, last int, period string, options []string, code string, ctx EvalContext) bool {
	if first > 0 && notifNum < first {
		return false
	}
	if last > 0 && notifNum > last {
		return false
	}
	if ctx.Periods != nil && !ctx.Periods.IsActive(period, ctx.Now) {
		return false
	}
	return optionAllowed(options, code)
}

func applyModulations(
	exitCode int,
	baseBI domain.BusinessImpact,
	allowedResultMods []string,
	allowedBIMods []string,
	ctx EvalContext,
	now time.Time,
) (int, domain.BusinessImpact, []string) {
	var activeMods []string

	if len(ctx.ResultModulations) > 0 {
		if len(allowedResultMods) == 0 {
			for i := range ctx.ResultModulations {
				m := &ctx.ResultModulations[i]
				if ctx.Periods.IsActive(m.ModulationPeriod, now) && intInSlice(exitCode, m.ExitCodesMatch) {
					exitCode = m.ExitCodeModulation
					if m.Name != "" {
						activeMods = appendUniqueString(activeMods, m.Name)
					}
					break
				}
			}
		} else {
			for _, name := range allowedResultMods {
				for i := range ctx.ResultModulations {
					m := &ctx.ResultModulations[i]
					if m.Name == name {
						if ctx.Periods.IsActive(m.ModulationPeriod, now) && intInSlice(exitCode, m.ExitCodesMatch) {
							exitCode = m.ExitCodeModulation
							if m.Name != "" {
								activeMods = appendUniqueString(activeMods, m.Name)
							}
							goto doneResultMods
						}
						break
					}
				}
			}
		}
	}
doneResultMods:

	bi := baseBI
	if len(ctx.BIModulations) > 0 {
		if len(allowedBIMods) == 0 {
			for i := range ctx.BIModulations {
				m := &ctx.BIModulations[i]
				if ctx.Periods.IsActive(m.ModulationPeriod, now) {
					bi = m.BusinessImpact.Clamp()
					if m.Name != "" {
						activeMods = appendUniqueString(activeMods, m.Name)
					}
					break
				}
			}
		} else {
			for _, name := range allowedBIMods {
				for i := range ctx.BIModulations {
					m := &ctx.BIModulations[i]
					if m.Name == name {
						if ctx.Periods.IsActive(m.ModulationPeriod, now) {
							bi = m.BusinessImpact.Clamp()
							if m.Name != "" {
								activeMods = appendUniqueString(activeMods, m.Name)
							}
							goto doneBIMods
						}
						break
					}
				}
			}
		}
	}
doneBIMods:

	return exitCode, bi, activeMods
}

func intInSlice(v int, list []int) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

func appendUniqueString(list []string, s string) []string {
	for _, item := range list {
		if item == s {
			return list
		}
	}
	return append(list, s)
}

func shouldTriggerEventHandler(enabled bool, cmd string, isProblem bool, stateType domain.StateType, hardChange bool, prevHardProblem bool) bool {
	if !enabled || cmd == "" {
		return false
	}
	softProblem := isProblem && stateType == domain.StateSoft
	hardProblem := isProblem && stateType == domain.StateHard && hardChange
	hardRecovery := !isProblem && hardChange && prevHardProblem
	return softProblem || hardProblem || hardRecovery
}
