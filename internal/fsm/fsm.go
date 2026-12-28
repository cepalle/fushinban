// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

const maxFlapSamples = 21

// EvalContext provides deterministic time, period evaluator, contact groups,
// dependencies, and cluster policies for FSM evaluation.
// When HostDepsByDependent / SvcDepsByDependent are non-nil, dependency
// suppression uses O(deg) indexed lookups instead of scanning the flat slices.
type EvalContext struct {
	Now                  time.Time
	Periods              *timeperiod.Evaluator
	SuppressImpactAlerts bool
	ResultModulations    []domain.ResultModulation
	BIModulations        []domain.BusinessImpactModulation
	ContactGroups        map[string]*domain.ContactGroup
	HostDependencies     []domain.HostDependency
	ServiceDependencies  []domain.ServiceDependency
	HostDepsByDependent  map[string][]domain.HostDependency
	SvcDepsByDependent   map[domain.ServiceKey][]domain.ServiceDependency
	HostStates           map[string]*domain.HostStatus
	ServiceStates        map[domain.ServiceKey]*domain.ServiceStatus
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

// OptionAllowed reports whether code is permitted by Nagios/Shinken option tokens
// (e.g. notification_options, escalation_options, or dependency failure criteria).
// An empty options slice defaults to allowed; any "n"/"none" token anywhere in
// opts denies all; otherwise "a"/"all" or a case-insensitive code match allows.
func OptionAllowed(opts []string, code string) bool {
	if len(opts) == 0 {
		return true
	}
	allowed := false
	for _, o := range opts {
		s := strings.TrimSpace(o)
		if strings.EqualFold(s, "n") || strings.EqualFold(s, "none") {
			return false
		}
		if strings.EqualFold(s, "a") || strings.EqualFold(s, "all") || strings.EqualFold(s, code) {
			allowed = true
		}
	}
	return allowed
}

type transitionFields struct {
	state               *int
	stateType           *domain.StateType
	attempt             *int
	lastHardState       *int
	lastStateChange     **time.Time
	lastHardStateChange **time.Time
	problemStartedAt    **time.Time
	notificationNumber  *int
	acknowledged        *bool
}

// applyStateTransition executes the shared Nagios/Shinken SOFT/HARD state machine
// for both hosts (isVolatile=false) and services.
func applyStateTransition(
	f transitionFields,
	newState, pendingState, healthyState int,
	newIsProblem, isVolatile, passive bool,
	maxAttempts int,
	now time.Time,
) (stateChanged, hardChange, clearAck bool) {
	prevState := *f.state
	prevStateType := *f.stateType

	if prevState == pendingState {
		*f.state = newState
		*f.lastStateChange = &now
		if newState == healthyState || maxAttempts == 1 || passive || isVolatile {
			*f.stateType = domain.StateHard
			*f.attempt = 1
			*f.lastHardState = newState
			*f.lastHardStateChange = &now
			if newIsProblem {
				*f.problemStartedAt = &now
			}
		} else {
			*f.stateType = domain.StateSoft
			*f.attempt = 1
			*f.problemStartedAt = &now
		}
		return true, *f.stateType == domain.StateHard, false
	}

	if newState == healthyState {
		*f.state = healthyState
		if prevState != healthyState {
			stateChanged = true
			*f.lastStateChange = &now
			if prevStateType == domain.StateHard {
				hardChange = true
				*f.lastHardState = healthyState
				*f.lastHardStateChange = &now
				clearAck = true
				*f.acknowledged = false
			}
			*f.stateType = domain.StateHard
			*f.attempt = 1
			*f.problemStartedAt = nil
			*f.notificationNumber = 0
		} else {
			*f.stateType = domain.StateHard
			*f.attempt = 1
		}
		return stateChanged, hardChange, clearAck
	}

	// Problem state.
	if isVolatile {
		*f.stateType = domain.StateHard
		*f.attempt = maxAttempts
		*f.lastStateChange = &now
		*f.lastHardState = newState
		*f.lastHardStateChange = &now
		if *f.problemStartedAt == nil {
			*f.problemStartedAt = &now
		}
		stateChanged = true
		hardChange = true
	} else if prevState == healthyState {
		stateChanged = true
		*f.lastStateChange = &now
		*f.problemStartedAt = &now
		if passive || maxAttempts == 1 {
			*f.stateType = domain.StateHard
			*f.attempt = maxAttempts
			*f.lastHardState = newState
			*f.lastHardStateChange = &now
			hardChange = true
		} else {
			*f.stateType = domain.StateSoft
			*f.attempt = 1
		}
	} else if prevStateType == domain.StateSoft {
		if prevState != newState {
			stateChanged = true
			*f.lastStateChange = &now
		}
		if passive || *f.attempt+1 >= maxAttempts {
			*f.stateType = domain.StateHard
			*f.attempt = maxAttempts
			*f.lastHardState = newState
			*f.lastHardStateChange = &now
			hardChange = true
		} else {
			*f.attempt++
		}
	} else {
		// Already HARD problem.
		*f.attempt = maxAttempts
		if prevState != newState {
			stateChanged = true
			hardChange = true
			*f.lastStateChange = &now
			*f.lastHardState = newState
			*f.lastHardStateChange = &now
		}
	}
	*f.state = newState
	return stateChanged, hardChange, clearAck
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

	prevHardState := status.LastHardState

	exitCode, bi, activeMods := applyModulations(res.ExitCode, cfg.BusinessImpact, cfg.ResultModulations, cfg.BIModulations, ctx, now)
	res.ExitCode = exitCode
	status.BusinessImpact = bi
	status.ActiveModulations = activeMods

	newState := domain.HostStateFromExitCode(res.ExitCode)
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

	stateInt := int(status.State)
	lastHardInt := int(status.LastHardState)
	out.StateChanged, out.HardChange, out.ClearAck = applyStateTransition(
		transitionFields{
			state:               &stateInt,
			stateType:           &status.StateType,
			attempt:             &status.Attempt,
			lastHardState:       &lastHardInt,
			lastStateChange:     &status.LastStateChange,
			lastHardStateChange: &status.LastHardStateChange,
			problemStartedAt:    &status.ProblemStartedAt,
			notificationNumber:  &status.NotificationNumber,
			acknowledged:        &status.Acknowledged,
		},
		int(newState),
		int(domain.HostPending),
		int(domain.HostUp),
		newState.IsProblem(),
		false,
		res.Passive,
		maxAttempts,
		now,
	)
	status.State = domain.HostState(stateInt)
	status.LastHardState = domain.HostState(lastHardInt)

	// Update flapping detector.
	if cfg.FlapDetectionEnabled {
		flapEvt := updateFlapState(&status.StateHistory, int(status.State), &status.Flapping, &status.PercentStateChange, cfg.LowFlapThreshold, cfg.HighFlapThreshold)
		if flapEvt != "" && canSendBaseNotification(status.NotificationsEnabled, status.InDowntime, cfg.NotificationPeriod, ctx, now) {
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

	prevHardState := status.LastHardState

	exitCode, bi, activeMods := applyModulations(res.ExitCode, cfg.BusinessImpact, cfg.ResultModulations, cfg.BIModulations, ctx, now)
	res.ExitCode = exitCode
	status.BusinessImpact = bi
	status.ActiveModulations = activeMods

	newState := domain.ServiceStateFromExitCode(res.ExitCode)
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

	stateInt := int(status.State)
	lastHardInt := int(status.LastHardState)
	out.StateChanged, out.HardChange, out.ClearAck = applyStateTransition(
		transitionFields{
			state:               &stateInt,
			stateType:           &status.StateType,
			attempt:             &status.Attempt,
			lastHardState:       &lastHardInt,
			lastStateChange:     &status.LastStateChange,
			lastHardStateChange: &status.LastHardStateChange,
			problemStartedAt:    &status.ProblemStartedAt,
			notificationNumber:  &status.NotificationNumber,
			acknowledged:        &status.Acknowledged,
		},
		int(newState),
		int(domain.ServicePending),
		int(domain.ServiceOK),
		newState.IsProblem(),
		cfg.IsVolatile,
		res.Passive,
		maxAttempts,
		now,
	)
	status.State = domain.ServiceState(stateInt)
	status.LastHardState = domain.ServiceState(lastHardInt)

	if cfg.FlapDetectionEnabled {
		flapEvt := updateFlapState(&status.StateHistory, int(status.State), &status.Flapping, &status.PercentStateChange, cfg.LowFlapThreshold, cfg.HighFlapThreshold)
		if flapEvt != "" && canSendBaseNotification(status.NotificationsEnabled, status.InDowntime, cfg.NotificationPeriod, ctx, now) {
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
		return domain.NotificationFlappingStart
	}
	if *flapping && *percent < low {
		*flapping = false
		return domain.NotificationFlappingStop
	}
	return ""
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
