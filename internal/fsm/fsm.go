// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

const maxFlapSamples = 21

// EvalContext provides deterministic time, period evaluator, contact groups,
// dependencies, and cluster policies for FSM evaluation.
// When HostDepsByDependent / SvcDepsByDependent are non-nil, dependency
// suppression uses O(deg) indexed lookups instead of scanning the flat slices.
type EvalContext struct {
	Now                        time.Time
	Periods                    *timeperiod.Evaluator
	SuppressImpactAlerts       bool
	ResultModulations          []domain.ResultModulation
	BIModulations              []domain.BusinessImpactModulation
	ResultModulationsByName    map[string]domain.ResultModulation
	BIModulationsByName        map[string]domain.BusinessImpactModulation
	ContactGroups              map[string]*domain.ContactGroup
	HostDependencies           []domain.HostDependency
	ServiceDependencies        []domain.ServiceDependency
	HostDepsByDependent        map[string][]domain.HostDependency
	SvcDepsByDependent         map[domain.ServiceKey][]domain.ServiceDependency
	HostStates                 map[string]*domain.HostStatus
	ServiceStates              map[domain.ServiceKey]*domain.ServiceStatus
	AckSticky                  bool                                      // true when the target's active acknowledgement is sticky
	EnableFlapDetection        *bool                                     // optional global override
	EnableEventHandlers        *bool                                     // optional global override
	EnableNotifications        *bool                                     // optional global override
	PassiveHostChecksAreSoft   bool                                      // when true, passive host checks follow SOFT/HARD retry transitions
	Certain                    bool                                      // when true, a problem is HARD at once: there is nothing to try again
	TranslatePassiveHostChecks bool                                      // when true, passive host DOWN translates to UNREACHABLE if all parents are down
	SoftStateDependencies      *bool                                     // when explicitly false, evaluate dependencies on LastHardState only
	ServiceParents             map[domain.ServiceKey][]domain.ServiceKey // Nagios 4.0 service parent links
	ProblemsHeldUntil          time.Time                                 // no PROBLEM notification before that time (DELAY_*_NOTIFICATION)
	HoldProblems               bool                                      // no PROBLEM notification at all for now
}

// NotificationEvent describes a notification emitted by a state evaluation.
type NotificationEvent struct {
	Type        string // PROBLEM, RECOVERY, FLAPPING_START, FLAPPING_STOP
	State       string
	Output      string
	Number      int
	Logged      bool     // the change of state it tells about is in the log already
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

// CheckOutcome captures the Phase 1 check evaluation result before graph.Analyze
// runs and before Phase 2 notification evaluation.
type CheckOutcome struct {
	Now               time.Time
	PrevState         int
	PrevHardProblem   bool
	PrevNotifNumber   int
	PrevProblemSince  *time.Time // when the problem that ends, if any, began
	StateChanged      bool
	HardChange        bool
	ClearAck          bool
	ClearNonStickyAck bool
	FlapEvent         string
	HistoryEntry      *domain.StateHistoryEntry
	// EventHandlerDue tells that this transition is one event handlers react to; EventHandler is
	// the one of the object itself, if it has any.
	EventHandlerDue bool
	EventHandler    *EventHandlerEvent
	// SoftRecovery is the attempt that found an object healthy again before its problem was
	// certain, 0 without one. The log and the event handlers are told of a SOFT state.
	SoftRecovery int
}

// softRecovery returns SoftRecovery for an object that was at an attempt of a problem.
func softRecovery(wasProblem bool, wasType domain.StateType, attempt int, isProblem bool) int {
	if !wasProblem || isProblem || wasType != domain.StateSoft {
		return 0
	}
	return attempt + 1
}

// TransitionResult summarizes what changed during a check evaluation.
type TransitionResult struct {
	StateChanged      bool
	HardChange        bool
	HistoryEntry      *domain.StateHistoryEntry
	Notifications     []NotificationEvent
	EventHandler      *EventHandlerEvent
	ClearAck          bool
	ClearNonStickyAck bool
}

// OptionAllowed reports whether code is permitted by Nagios/Shinken option tokens
// (e.g. notification_options, escalation_options, or dependency failure criteria).
// Delegates to domain.OptionAllowed.
func OptionAllowed(opts []string, code string) bool {
	return domain.OptionAllowed(opts, code)
}

func hostStateOptionCode(s domain.HostState) string {
	switch s {
	case domain.HostUp:
		return "o"
	case domain.HostDown:
		return "d"
	case domain.HostUnreachable:
		return "u"
	default:
		return ""
	}
}

func serviceStateOptionCode(s domain.ServiceState) string {
	switch s {
	case domain.ServiceOK:
		return "o"
	case domain.ServiceWarning:
		return "w"
	case domain.ServiceCritical:
		return "c"
	case domain.ServiceUnknown:
		return "u"
	default:
		return ""
	}
}

// InitialHostState parses a Nagios/Shinken host initial_state token (o/d/u).
func InitialHostState(raw string) (domain.HostState, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "o", "up", "ok":
		return domain.HostUp, true
	case "d", "down":
		return domain.HostDown, true
	case "u", "unreachable":
		return domain.HostUnreachable, true
	default:
		return domain.HostPending, false
	}
}

// InitialServiceState parses a Nagios/Shinken service initial_state token (o/w/c/u).
func InitialServiceState(raw string) (domain.ServiceState, bool) {
	return domain.ServiceStateFromOption(raw)
}

// ApplyInitialHostState applies cfg.InitialState if status is still PENDING.
// It returns true when the status was updated.
func ApplyInitialHostState(status *domain.HostStatus, cfg domain.Host) bool {
	if status == nil || status.State != domain.HostPending {
		return false
	}
	initState, ok := InitialHostState(cfg.InitialState)
	if !ok {
		return false
	}
	status.State = initState
	status.LastHardState = initState
	status.StateType = domain.StateHard
	if initState == domain.HostUp || cfg.MaxCheckAttempts < 1 {
		status.Attempt = 1
	} else {
		status.Attempt = cfg.MaxCheckAttempts
	}
	return true
}

// ApplyInitialServiceState applies cfg.InitialState if status is still PENDING.
// It returns true when the status was updated.
func ApplyInitialServiceState(status *domain.ServiceStatus, cfg domain.Service) bool {
	if status == nil || status.State != domain.ServicePending {
		return false
	}
	initState, ok := InitialServiceState(cfg.InitialState)
	if !ok {
		return false
	}
	status.State = initState
	status.LastHardState = initState
	status.StateType = domain.StateHard
	if initState == domain.ServiceOK || cfg.MaxCheckAttempts < 1 {
		status.Attempt = 1
	} else {
		status.Attempt = cfg.MaxCheckAttempts
	}
	return true
}

// stateTimeIndex returns the place of a state in StateTimes. An object never checked counts as
// healthy, as it does for Nagios.
func stateTimeIndex(state, pending int) int {
	if state < 0 || state > 3 || state == pending {
		return 0
	}
	return state
}

// hostHasProblem reports whether a host is DOWN or UNREACHABLE. Retrying the checks of its
// services would tell nothing: their problems are HARD at once.
func (ctx *EvalContext) hostHasProblem(name string) bool {
	hs := ctx.HostStates[name]
	return hs != nil && hs.State.IsProblem()
}

type transitionFields struct {
	state               *int
	stateType           *domain.StateType
	attempt             *int
	lastHardState       *int
	lastStateChange     **time.Time
	lastHardStateChange **time.Time
	problemStartedAt    **time.Time
	acknowledged        *bool
}

// applyStateTransition executes the shared Nagios/Shinken SOFT/HARD state machine
// for both hosts (isVolatile=false) and services without mutating NotificationNumber
// or LastNotification (which are handled in Phase 2 notification evaluation). atOnce makes a
// problem HARD without waiting for max_check_attempts.
func applyStateTransition(
	f transitionFields,
	newState, pendingState, healthyState int,
	newIsProblem, isVolatile, atOnce, ackSticky bool,
	maxAttempts int,
	now time.Time,
) (stateChanged, hardChange, clearAck, clearNonStickyAck bool) {
	prevState := *f.state
	prevStateType := *f.stateType

	if prevState == pendingState {
		*f.state = newState
		*f.lastStateChange = &now
		if newState == healthyState || maxAttempts == 1 || atOnce || isVolatile {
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
		return true, *f.stateType == domain.StateHard, false, false
	}

	if newState == healthyState {
		*f.state = healthyState
		if prevState != healthyState {
			stateChanged = true
			*f.lastStateChange = &now
			// Clear both HARD- and SOFT-state acknowledgements on recovery.
			clearAck = true
			*f.acknowledged = false
			if prevStateType == domain.StateHard {
				hardChange = true
				*f.lastHardState = healthyState
				*f.lastHardStateChange = &now
			}
			*f.stateType = domain.StateHard
			*f.attempt = 1
			*f.problemStartedAt = nil
		} else {
			*f.stateType = domain.StateHard
			*f.attempt = 1
		}
		return stateChanged, hardChange, clearAck, false
	}

	// Problem state.
	if isVolatile {
		*f.stateType = domain.StateHard
		*f.attempt = maxAttempts
		if prevState != newState || *f.lastHardState != newState {
			*f.lastStateChange = &now
			*f.lastHardState = newState
			*f.lastHardStateChange = &now
		}
		if *f.problemStartedAt == nil {
			*f.problemStartedAt = &now
		}
		stateChanged = true
		hardChange = true
		if prevState != healthyState && prevState != newState {
			clearNonStickyAck = true
			if !ackSticky {
				clearAck = true
				*f.acknowledged = false
			}
		}
	} else if prevState == healthyState {
		stateChanged = true
		*f.lastStateChange = &now
		*f.problemStartedAt = &now
		*f.attempt = 1
		if atOnce || maxAttempts == 1 {
			*f.stateType = domain.StateHard
			*f.lastHardState = newState
			*f.lastHardStateChange = &now
			hardChange = true
		} else {
			*f.stateType = domain.StateSoft
		}
	} else if prevStateType == domain.StateSoft {
		if prevState != newState {
			stateChanged = true
			*f.lastStateChange = &now
			clearNonStickyAck = true
			if !ackSticky {
				clearAck = true
				*f.acknowledged = false
			}
		}
		if atOnce || *f.attempt+1 >= maxAttempts {
			*f.stateType = domain.StateHard
			*f.attempt = maxAttempts
			*f.lastHardState = newState
			*f.lastHardStateChange = &now
			hardChange = true
		} else {
			*f.attempt++
		}
	} else {
		// Already HARD problem. One that did not wait for its attempts stays at the first.
		if *f.attempt > 1 {
			*f.attempt = maxAttempts
		}
		if prevState != newState {
			stateChanged = true
			hardChange = true
			*f.lastStateChange = &now
			*f.lastHardState = newState
			*f.lastHardStateChange = &now
			clearNonStickyAck = true
			if !ackSticky {
				clearAck = true
				*f.acknowledged = false
			}
		}
	}
	*f.state = newState
	return stateChanged, hardChange, clearAck, clearNonStickyAck
}

// ApplyHostCheck executes Phase 1 of host check evaluation: modulations, SOFT/HARD
// transitions, flapping detection, history entry, and event handler trigger, without
// mutating NotificationNumber or LastNotification.
func ApplyHostCheck(
	status *domain.HostStatus,
	cfg domain.Host,
	res domain.CheckResult,
	ctx EvalContext,
) CheckOutcome {
	now := res.CheckTime
	if now.IsZero() {
		now = ctx.Now
	}

	outcome := CheckOutcome{
		Now:              now,
		PrevState:        int(status.State),
		PrevHardProblem:  status.LastHardState.IsProblem(),
		PrevNotifNumber:  status.NotificationNumber,
		PrevProblemSince: problemSince(status.LastHardStateChange, status.ProblemStartedAt),
	}

	exitCode, bi, activeMods := applyModulations(res.ExitCode, cfg.BusinessImpact, cfg.ResultModulations, cfg.BIModulations, ctx, now)
	res.ExitCode = exitCode
	status.BusinessImpact = bi
	status.ActiveModulations = activeMods

	newState := domain.HostStateFromExitCode(res.ExitCode)
	// A check only knows that the host does not answer. Behind dead parents that is UNREACHABLE,
	// and a host already UNREACHABLE stays so: reading DOWN at each check would be a new problem
	// each time, with its log entry, its event handler and the end of its acknowledgement.
	if newState == domain.HostDown && (!res.Passive || ctx.TranslatePassiveHostChecks || status.State == domain.HostUnreachable) &&
		ctx.allHostParentsDown(cfg.Parents) {
		newState = domain.HostUnreachable
	}
	maxAttempts := max(cfg.MaxCheckAttempts, 1)

	prevOutput := status.Output
	status.Output = res.Output
	status.LongOutput = res.LongOutput
	status.Perfdata = res.Perfdata
	status.PerfdataRaw = res.PerfdataRaw
	status.ExecutionTimeMs = res.ExecutionTimeMs
	status.LatencyMs = res.LatencyMs
	status.LastCheck = &now
	status.UpdatedAt = now

	wasProblem, wasType, wasAttempt := status.State.IsProblem(), status.StateType, status.Attempt
	stateInt := int(status.State)
	lastHardInt := int(status.LastHardState)
	outcome.StateChanged, outcome.HardChange, outcome.ClearAck, outcome.ClearNonStickyAck = applyStateTransition(
		transitionFields{
			state:               &stateInt,
			stateType:           &status.StateType,
			attempt:             &status.Attempt,
			lastHardState:       &lastHardInt,
			lastStateChange:     &status.LastStateChange,
			lastHardStateChange: &status.LastHardStateChange,
			problemStartedAt:    &status.ProblemStartedAt,
			acknowledged:        &status.Acknowledged,
		},
		int(newState),
		int(domain.HostPending),
		int(domain.HostUp),
		newState.IsProblem(),
		false,
		ctx.Certain || (res.Passive && !ctx.PassiveHostChecksAreSoft),
		ctx.AckSticky,
		maxAttempts,
		now,
	)
	status.State = domain.HostState(stateInt)
	status.LastHardState = domain.HostState(lastHardInt)
	if status.State != domain.HostState(outcome.PrevState) {
		status.LastState = domain.HostState(outcome.PrevState)
	}
	status.StateTimes[stateTimeIndex(int(status.State), int(domain.HostPending))] = now.Unix()
	if outcome.ClearAck {
		status.Acknowledged = false
		status.AckAuthor = ""
		status.AckComment = ""
		status.AckType = 0
	}
	outcome.SoftRecovery = softRecovery(wasProblem, wasType, wasAttempt, status.State.IsProblem())

	// Exclude non-recovery SOFT checks from flap history and honor FlapDetectionOptions.
	flapEnabled := cfg.FlapDetectionEnabled && (ctx.EnableFlapDetection == nil || *ctx.EnableFlapDetection)
	if flapEnabled && (!status.State.IsProblem() || status.StateType != domain.StateSoft) &&
		OptionAllowed(cfg.FlapDetectionOptions, hostStateOptionCode(status.State)) {
		outcome.FlapEvent = updateFlapState(&status.StateHistory, int(status.State), &status.Flapping, &status.PercentStateChange, cfg.LowFlapThreshold, cfg.HighFlapThreshold)
	}

	if outcome.StateChanged || outcome.HardChange {
		outcome.HistoryEntry = &domain.StateHistoryEntry{
			ObjectType: domain.ObjectHost,
			HostName:   cfg.Name,
			State:      status.State.String(),
			StateType:  status.StateType,
			Attempt:    status.Attempt,
			Output:     status.Output,
			OccurredAt: now,
			First:      outcome.PrevState == int(domain.HostPending) && !status.State.IsProblem(),
		}
	} else if len(cfg.StalkingOptions) > 0 && status.Output != prevOutput &&
		domain.StalkingOptionAllowed(cfg.StalkingOptions, hostStateOptionCode(status.State)) {
		outcome.HistoryEntry = &domain.StateHistoryEntry{
			ObjectType: domain.ObjectHost,
			HostName:   cfg.Name,
			State:      status.State.String(),
			StateType:  status.StateType,
			Attempt:    status.Attempt,
			Output:     status.Output,
			OccurredAt: now,
		}
	}

	if outcome.SoftRecovery > 0 && outcome.HistoryEntry != nil {
		outcome.HistoryEntry.StateType, outcome.HistoryEntry.Attempt = domain.StateSoft, outcome.SoftRecovery
	}

	ehEnabled := status.EventHandlerEnabled && (ctx.EnableEventHandlers == nil || *ctx.EnableEventHandlers)
	outcome.EventHandlerDue = shouldTriggerEventHandler(ehEnabled, status.State.IsProblem(), status.StateType, outcome.StateChanged, outcome.HardChange, outcome.PrevState, int(domain.HostPending), int(domain.HostUp))
	if outcome.EventHandlerDue && cfg.EventHandler != "" {
		outcome.EventHandler = &EventHandlerEvent{
			CommandSpec: cfg.EventHandler,
			ObjectType:  domain.ObjectHost,
			HostName:    cfg.Name,
			State:       status.State.String(),
			StateType:   status.StateType,
			Attempt:     status.Attempt,
			Output:      status.Output,
		}
	}

	return outcome
}

// EvaluateHostCheck applies a check result to status using Nagios/Shinken FSM rules.
// It runs ApplyHostCheck followed immediately by EvaluateHostNotifications.
func EvaluateHostCheck(
	status *domain.HostStatus,
	cfg domain.Host,
	res domain.CheckResult,
	escalations []domain.HostEscalation,
	ctx EvalContext,
) TransitionResult {
	outcome := ApplyHostCheck(status, cfg, res, ctx)
	notifs := EvaluateHostNotifications(status, cfg, outcome, escalations, ctx)
	return TransitionResult{
		StateChanged:      outcome.StateChanged,
		HardChange:        outcome.HardChange,
		HistoryEntry:      outcome.HistoryEntry,
		Notifications:     notifs,
		EventHandler:      outcome.EventHandler,
		ClearAck:          outcome.ClearAck,
		ClearNonStickyAck: outcome.ClearNonStickyAck,
	}
}

// ApplyServiceCheck executes Phase 1 of service check evaluation: modulations, SOFT/HARD
// transitions, flapping detection, history entry, and event handler trigger, without
// mutating NotificationNumber or LastNotification.
func ApplyServiceCheck(
	status *domain.ServiceStatus,
	cfg domain.Service,
	res domain.CheckResult,
	ctx EvalContext,
) CheckOutcome {
	now := res.CheckTime
	if now.IsZero() {
		now = ctx.Now
	}

	outcome := CheckOutcome{
		Now:              now,
		PrevState:        int(status.State),
		PrevHardProblem:  status.LastHardState.IsProblem(),
		PrevNotifNumber:  status.NotificationNumber,
		PrevProblemSince: problemSince(status.LastHardStateChange, status.ProblemStartedAt),
	}

	exitCode, bi, activeMods := applyModulations(res.ExitCode, cfg.BusinessImpact, cfg.ResultModulations, cfg.BIModulations, ctx, now)
	res.ExitCode = exitCode
	status.BusinessImpact = bi
	status.ActiveModulations = activeMods

	newState := domain.ServiceStateFromExitCode(res.ExitCode)
	maxAttempts := max(cfg.MaxCheckAttempts, 1)

	prevOutput := status.Output
	status.Output = res.Output
	status.LongOutput = res.LongOutput
	status.Perfdata = res.Perfdata
	status.PerfdataRaw = res.PerfdataRaw
	status.ExecutionTimeMs = res.ExecutionTimeMs
	status.LatencyMs = res.LatencyMs
	status.LastCheck = &now
	status.UpdatedAt = now

	wasProblem, wasType, wasAttempt := status.State.IsProblem(), status.StateType, status.Attempt
	stateInt := int(status.State)
	lastHardInt := int(status.LastHardState)
	outcome.StateChanged, outcome.HardChange, outcome.ClearAck, outcome.ClearNonStickyAck = applyStateTransition(
		transitionFields{
			state:               &stateInt,
			stateType:           &status.StateType,
			attempt:             &status.Attempt,
			lastHardState:       &lastHardInt,
			lastStateChange:     &status.LastStateChange,
			lastHardStateChange: &status.LastHardStateChange,
			problemStartedAt:    &status.ProblemStartedAt,
			acknowledged:        &status.Acknowledged,
		},
		int(newState),
		int(domain.ServicePending),
		int(domain.ServiceOK),
		newState.IsProblem(),
		cfg.IsVolatile,
		ctx.Certain || (!cfg.IgnoresHost && ctx.hostHasProblem(cfg.HostName)),
		ctx.AckSticky,
		maxAttempts,
		now,
	)
	status.State = domain.ServiceState(stateInt)
	status.LastHardState = domain.ServiceState(lastHardInt)
	if status.State != domain.ServiceState(outcome.PrevState) {
		status.LastState = domain.ServiceState(outcome.PrevState)
	}
	status.StateTimes[stateTimeIndex(int(status.State), int(domain.ServicePending))] = now.Unix()
	if outcome.ClearAck {
		status.Acknowledged = false
		status.AckAuthor = ""
		status.AckComment = ""
		status.AckType = 0
	}
	outcome.SoftRecovery = softRecovery(wasProblem, wasType, wasAttempt, status.State.IsProblem())

	// Exclude non-recovery SOFT checks from flap history and honor FlapDetectionOptions.
	flapEnabled := cfg.FlapDetectionEnabled && (ctx.EnableFlapDetection == nil || *ctx.EnableFlapDetection)
	if flapEnabled && (!status.State.IsProblem() || status.StateType != domain.StateSoft) &&
		OptionAllowed(cfg.FlapDetectionOptions, serviceStateOptionCode(status.State)) {
		outcome.FlapEvent = updateFlapState(&status.StateHistory, int(status.State), &status.Flapping, &status.PercentStateChange, cfg.LowFlapThreshold, cfg.HighFlapThreshold)
	}

	if outcome.StateChanged || outcome.HardChange {
		outcome.HistoryEntry = &domain.StateHistoryEntry{
			ObjectType:  domain.ObjectService,
			HostName:    cfg.HostName,
			ServiceDesc: cfg.Description,
			State:       status.State.String(),
			StateType:   status.StateType,
			Attempt:     status.Attempt,
			Output:      status.Output,
			OccurredAt:  now,
			First:       outcome.PrevState == int(domain.ServicePending) && !status.State.IsProblem(),
		}
	} else if len(cfg.StalkingOptions) > 0 && status.Output != prevOutput &&
		domain.StalkingOptionAllowed(cfg.StalkingOptions, serviceStateOptionCode(status.State)) {
		outcome.HistoryEntry = &domain.StateHistoryEntry{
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

	if outcome.SoftRecovery > 0 && outcome.HistoryEntry != nil {
		outcome.HistoryEntry.StateType, outcome.HistoryEntry.Attempt = domain.StateSoft, outcome.SoftRecovery
	}

	ehEnabled := status.EventHandlerEnabled && (ctx.EnableEventHandlers == nil || *ctx.EnableEventHandlers)
	outcome.EventHandlerDue = shouldTriggerEventHandler(ehEnabled, status.State.IsProblem(), status.StateType, outcome.StateChanged, outcome.HardChange, outcome.PrevState, int(domain.ServicePending), int(domain.ServiceOK))
	if outcome.EventHandlerDue && cfg.EventHandler != "" {
		outcome.EventHandler = &EventHandlerEvent{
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

	return outcome
}

// EvaluateServiceCheck applies a check result to status using Nagios/Shinken FSM rules.
// It runs ApplyServiceCheck followed immediately by EvaluateServiceNotifications.
func EvaluateServiceCheck(
	status *domain.ServiceStatus,
	cfg domain.Service,
	res domain.CheckResult,
	escalations []domain.ServiceEscalation,
	ctx EvalContext,
) TransitionResult {
	outcome := ApplyServiceCheck(status, cfg, res, ctx)
	notifs := EvaluateServiceNotifications(status, cfg, outcome, escalations, ctx)
	return TransitionResult{
		StateChanged:      outcome.StateChanged,
		HardChange:        outcome.HardChange,
		HistoryEntry:      outcome.HistoryEntry,
		Notifications:     notifs,
		EventHandler:      outcome.EventHandler,
		ClearAck:          outcome.ClearAck,
		ClearNonStickyAck: outcome.ClearNonStickyAck,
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
	if low > high {
		low = high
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

	// The checks not made yet count as unchanged. Dividing by the ones made instead would call
	// a new host unstable the first time it goes down, and suppress its alerts.
	const transitions = maxFlapSamples - 1
	missing := maxFlapSamples - len(h)
	var changes float64
	for i := 1; i < len(h); i++ {
		if h[i] != h[i-1] {
			changes += 0.75 + 0.5*float64(missing+i-1)/float64(transitions-1)
		}
	}
	*percent = changes / transitions * 100.0 // the weights add up to the number of transitions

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

func shouldTriggerEventHandler(enabled, isProblem bool, stateType domain.StateType, stateChanged, hardChange bool, prevState, pendingState, healthyState int) bool {
	if !enabled {
		return false
	}
	softProblem := isProblem && stateType == domain.StateSoft
	hardProblem := isProblem && stateType == domain.StateHard && hardChange
	recovery := !isProblem && stateChanged && prevState != pendingState && prevState != healthyState
	return softProblem || hardProblem || recovery
}
