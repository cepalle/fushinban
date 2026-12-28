// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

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
