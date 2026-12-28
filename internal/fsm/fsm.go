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
type EvalContext struct {
	Now                  time.Time
	Periods              *timeperiod.Evaluator
	SuppressImpactAlerts bool
	ResultModulations    []domain.ResultModulation
	BIModulations        []domain.BusinessImpactModulation
	ContactGroups        map[string]*domain.ContactGroup
	HostDependencies     []domain.HostDependency
	ServiceDependencies  []domain.ServiceDependency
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
// An empty options slice defaults to allowed; "n"/"none" denies all; "a"/"all" allows all.
func OptionAllowed(opts []string, code string) bool {
	if len(opts) == 0 {
		return true
	}
	for _, o := range opts {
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

// IsExecutionSuppressed reports whether active check execution for the target host
// or service should be suppressed because a master dependency matches
// ExecutionFailureCriteria during its DependencyPeriod (including InheritsParent).
func (ctx EvalContext) IsExecutionSuppressed(objType domain.ObjectType, hostName, serviceDesc string, now time.Time) bool {
	if now.IsZero() {
		now = ctx.Now
	}
	var stackBuf [8]string
	return ctx.isDependencySuppressed(objType, hostName, serviceDesc, now, false, stackBuf[:0])
}

// IsNotificationSuppressed reports whether notifications for the target host
// or service should be suppressed because a master dependency matches
// NotificationFailureCriteria during its DependencyPeriod (including InheritsParent).
func (ctx EvalContext) IsNotificationSuppressed(objType domain.ObjectType, hostName, serviceDesc string, now time.Time) bool {
	if now.IsZero() {
		now = ctx.Now
	}
	var stackBuf [8]string
	return ctx.isDependencySuppressed(objType, hostName, serviceDesc, now, true, stackBuf[:0])
}

func (ctx EvalContext) isDependencySuppressed(
	objType domain.ObjectType,
	hostName, serviceDesc string,
	now time.Time,
	forNotif bool,
	visited []string,
) bool {
	key := domain.ObjectID(objType, hostName, serviceDesc)
	for _, seen := range visited {
		if seen == key {
			return false
		}
	}
	visited = append(visited, key)

	if objType == domain.ObjectHost {
		if len(ctx.HostDependencies) == 0 || len(ctx.HostStates) == 0 {
			return false
		}
		for i := range ctx.HostDependencies {
			dep := &ctx.HostDependencies[i]
			if dep.DependentHostName != hostName {
				continue
			}
			criteria := dep.ExecutionFailureCriteria
			if forNotif {
				criteria = dep.NotificationFailureCriteria
			}
			if len(criteria) == 0 {
				continue
			}
			if dep.DependencyPeriod != "" && ctx.Periods != nil && !ctx.Periods.IsActive(dep.DependencyPeriod, now) {
				continue
			}
			master := ctx.HostStates[dep.HostName]
			if master == nil {
				continue
			}
			if OptionAllowed(criteria, hostStateCriteriaCode(master.State)) {
				return true
			}
			if dep.InheritsParent && ctx.isDependencySuppressed(domain.ObjectHost, dep.HostName, "", now, forNotif, visited) {
				return true
			}
		}
		return false
	}

	if len(ctx.ServiceDependencies) == 0 || len(ctx.ServiceStates) == 0 {
		return false
	}
	for i := range ctx.ServiceDependencies {
		dep := &ctx.ServiceDependencies[i]
		if dep.DependentHostName != hostName || dep.DependentServiceDescription != serviceDesc {
			continue
		}
		criteria := dep.ExecutionFailureCriteria
		if forNotif {
			criteria = dep.NotificationFailureCriteria
		}
		if len(criteria) == 0 {
			continue
		}
		if dep.DependencyPeriod != "" && ctx.Periods != nil && !ctx.Periods.IsActive(dep.DependencyPeriod, now) {
			continue
		}
		master := ctx.ServiceStates[domain.ServiceKey{HostName: dep.HostName, Description: dep.ServiceDescription}]
		if master == nil {
			continue
		}
		if OptionAllowed(criteria, serviceStateCriteriaCode(master.State)) {
			return true
		}
		if dep.InheritsParent && ctx.isDependencySuppressed(domain.ObjectService, dep.HostName, dep.ServiceDescription, now, forNotif, visited) {
			return true
		}
	}
	return false
}

func hostStateCriteriaCode(s domain.HostState) string {
	switch s {
	case domain.HostUp:
		return "o"
	case domain.HostDown:
		return "d"
	case domain.HostUnreachable:
		return "u"
	default:
		return "p"
	}
}

func serviceStateCriteriaCode(s domain.ServiceState) string {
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
		return "p"
	}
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

func canSendBaseNotification(enabled, inDowntime bool, period string, ctx EvalContext, now time.Time) bool {
	if !enabled || inDowntime {
		return false
	}
	if ctx.Periods != nil && !ctx.Periods.IsActive(period, now) {
		return false
	}
	return true
}

type escalationSpec struct {
	firstNotification    int
	lastNotification     int
	notificationInterval time.Duration
	escalationPeriod     string
	escalationOptions    []string
	contacts             []string
	contactGroups        []string
}

type notifEvalInput struct {
	objectType           domain.ObjectType
	hostName             string
	serviceDesc          string
	stateStr             string
	isHealthy            bool
	prevHardProblem      bool
	hardChange           bool
	stateType            domain.StateType
	optCode              string
	output               string
	notificationsEnabled bool
	inDowntime           bool
	flapping             bool
	acknowledged         bool
	isImpact             bool
	isProblem            bool
	notificationOptions  []string
	notificationPeriod   string
	notificationInterval time.Duration
	firstNotifDelay      time.Duration
	problemStartedAt     *time.Time
	lastNotification     **time.Time
	notificationNumber   *int
}

func evalNotification(
	in notifEvalInput,
	escalations []escalationSpec,
	ctx EvalContext,
	now time.Time,
) *NotificationEvent {
	// Cheap O(1) fast-path guards BEFORE timeperiod evaluation (skips 99%+ of healthy checks).
	if !in.notificationsEnabled || in.inDowntime || in.flapping {
		return nil
	}
	if in.isHealthy {
		if !in.hardChange || !in.prevHardProblem || *in.lastNotification == nil {
			return nil
		}
		if !OptionAllowed(in.notificationOptions, "r") {
			return nil
		}
		if !canSendBaseNotification(in.notificationsEnabled, in.inDowntime, in.notificationPeriod, ctx, now) {
			return nil
		}
		*in.lastNotification = &now
		return &NotificationEvent{
			Type:   domain.NotificationRecovery,
			State:  in.stateStr,
			Output: in.output,
		}
	}

	// Problem notification requires HARD state, not acked, not suppressed impact or dependency.
	if in.stateType != domain.StateHard || in.acknowledged {
		return nil
	}
	if ctx.SuppressImpactAlerts && in.isImpact && !in.isProblem {
		return nil
	}
	if ctx.IsNotificationSuppressed(in.objectType, in.hostName, in.serviceDesc, now) {
		return nil
	}
	if !OptionAllowed(in.notificationOptions, in.optCode) {
		return nil
	}
	if in.firstNotifDelay > 0 && in.problemStartedAt != nil && now.Sub(*in.problemStartedAt) < in.firstNotifDelay {
		return nil
	}
	if !canSendBaseNotification(in.notificationsEnabled, in.inDowntime, in.notificationPeriod, ctx, now) {
		return nil
	}

	nextNum := *in.notificationNumber + 1
	interval := in.notificationInterval
	var escTargets []string
	var useEsc bool
	var escInterval time.Duration
	for i := range escalations {
		esc := &escalations[i]
		if !matchesEscalation(nextNum, esc.firstNotification, esc.lastNotification, esc.escalationPeriod, esc.escalationOptions, in.optCode, ctx, now) {
			continue
		}
		useEsc = true
		if esc.notificationInterval > 0 && (escInterval == 0 || esc.notificationInterval < escInterval) {
			escInterval = esc.notificationInterval
			interval = esc.notificationInterval
		}
		for _, c := range esc.contacts {
			if c != "" {
				escTargets = appendUniqueString(escTargets, c)
			}
		}
		if ctx.ContactGroups != nil {
			for _, cgName := range esc.contactGroups {
				if cg := ctx.ContactGroups[cgName]; cg != nil {
					for _, member := range cg.Members {
						if member != "" {
							escTargets = appendUniqueString(escTargets, member)
						}
					}
				}
			}
		}
	}

	if *in.notificationNumber == 0 || in.hardChange {
		*in.notificationNumber = nextNum
		*in.lastNotification = &now
		return &NotificationEvent{
			Type:        domain.NotificationProblem,
			State:       in.stateStr,
			Output:      in.output,
			Number:      nextNum,
			Targets:     escTargets,
			UseEsc:      useEsc,
			EscInterval: escInterval,
		}
	}
	if interval > 0 && *in.lastNotification != nil && now.Sub(**in.lastNotification) >= interval {
		*in.notificationNumber = nextNum
		*in.lastNotification = &now
		return &NotificationEvent{
			Type:        domain.NotificationProblem,
			State:       in.stateStr,
			Output:      in.output,
			Number:      nextNum,
			Targets:     escTargets,
			UseEsc:      useEsc,
			EscInterval: escInterval,
		}
	}
	return nil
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
	optCode := "d"
	if status.State == domain.HostUnreachable {
		optCode = "u"
	}
	var specs []escalationSpec
	if len(escalations) > 0 {
		specs = make([]escalationSpec, len(escalations))
		for i, esc := range escalations {
			specs[i] = escalationSpec{
				firstNotification:    esc.FirstNotification,
				lastNotification:     esc.LastNotification,
				notificationInterval: esc.NotificationInterval,
				escalationPeriod:     esc.EscalationPeriod,
				escalationOptions:    esc.EscalationOptions,
				contacts:             esc.Contacts,
				contactGroups:        esc.ContactGroups,
			}
		}
	}
	return evalNotification(notifEvalInput{
		objectType:           domain.ObjectHost,
		hostName:             cfg.Name,
		stateStr:             status.State.String(),
		isHealthy:            status.State == domain.HostUp,
		prevHardProblem:      prevHardState.IsProblem(),
		hardChange:           hardChange,
		stateType:            status.StateType,
		optCode:              optCode,
		output:               status.Output,
		notificationsEnabled: status.NotificationsEnabled,
		inDowntime:           status.InDowntime,
		flapping:             status.Flapping,
		acknowledged:         status.Acknowledged,
		isImpact:             status.IsImpact,
		isProblem:            status.IsProblem,
		notificationOptions:  cfg.NotificationOptions,
		notificationPeriod:   cfg.NotificationPeriod,
		notificationInterval: cfg.NotificationInterval,
		firstNotifDelay:      cfg.FirstNotifDelay,
		problemStartedAt:     status.ProblemStartedAt,
		lastNotification:     &status.LastNotification,
		notificationNumber:   &status.NotificationNumber,
	}, specs, ctx, now)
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
	optCode := "w"
	switch status.State {
	case domain.ServiceCritical:
		optCode = "c"
	case domain.ServiceUnknown:
		optCode = "u"
	}
	var specs []escalationSpec
	if len(escalations) > 0 {
		specs = make([]escalationSpec, len(escalations))
		for i, esc := range escalations {
			specs[i] = escalationSpec{
				firstNotification:    esc.FirstNotification,
				lastNotification:     esc.LastNotification,
				notificationInterval: esc.NotificationInterval,
				escalationPeriod:     esc.EscalationPeriod,
				escalationOptions:    esc.EscalationOptions,
				contacts:             esc.Contacts,
				contactGroups:        esc.ContactGroups,
			}
		}
	}
	return evalNotification(notifEvalInput{
		objectType:           domain.ObjectService,
		hostName:             cfg.HostName,
		serviceDesc:          cfg.Description,
		stateStr:             status.State.String(),
		isHealthy:            status.State == domain.ServiceOK,
		prevHardProblem:      prevHardState.IsProblem(),
		hardChange:           hardChange,
		stateType:            status.StateType,
		optCode:              optCode,
		output:               status.Output,
		notificationsEnabled: status.NotificationsEnabled,
		inDowntime:           status.InDowntime,
		flapping:             status.Flapping,
		acknowledged:         status.Acknowledged,
		isImpact:             status.IsImpact,
		isProblem:            status.IsProblem,
		notificationOptions:  cfg.NotificationOptions,
		notificationPeriod:   cfg.NotificationPeriod,
		notificationInterval: cfg.NotificationInterval,
		firstNotifDelay:      cfg.FirstNotifDelay,
		problemStartedAt:     status.ProblemStartedAt,
		lastNotification:     &status.LastNotification,
		notificationNumber:   &status.NotificationNumber,
	}, specs, ctx, now)
}

func matchesEscalation(notifNum, first, last int, period string, options []string, code string, ctx EvalContext, now time.Time) bool {
	if first > 0 && notifNum < first {
		return false
	}
	if last > 0 && notifNum > last {
		return false
	}
	if ctx.Periods != nil && !ctx.Periods.IsActive(period, now) {
		return false
	}
	return OptionAllowed(options, code)
}

func applyModulations(
	exitCode int,
	baseBI domain.BusinessImpact,
	allowedResultMods []string,
	allowedBIMods []string,
	ctx EvalContext,
	now time.Time,
) (int, domain.BusinessImpact, []string) {
	if len(allowedResultMods) == 0 && len(allowedBIMods) == 0 {
		return exitCode, baseBI, nil
	}

	var activeMods []string

	if len(allowedResultMods) > 0 && len(ctx.ResultModulations) > 0 {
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
doneResultMods:

	bi := baseBI
	if len(allowedBIMods) > 0 && len(ctx.BIModulations) > 0 {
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
