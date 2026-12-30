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
	if ctx.EnableNotifications != nil && !*ctx.EnableNotifications {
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
	stateChanged         bool
	prevHardProblem      bool
	prevNotifNumber      int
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
	lastHardStateChange  *time.Time
	problemStartedAt     *time.Time
	lastNotification     **time.Time
	notificationNumber   *int
}

func appendEscalationTargets(targets []string, esc *escalationSpec, cgs map[string]*domain.ContactGroup) []string {
	for _, c := range esc.contacts {
		if c != "" {
			targets = appendUniqueString(targets, c)
		}
	}
	if cgs != nil {
		for _, cgName := range esc.contactGroups {
			if cg := cgs[cgName]; cg != nil {
				for _, member := range cg.Members {
					if member != "" {
						targets = appendUniqueString(targets, member)
					}
				}
			}
		}
	}
	return targets
}

type escalationList struct {
	host []domain.HostEscalation
	svc  []domain.ServiceEscalation
}

func (el escalationList) len() int {
	if len(el.host) > 0 {
		return len(el.host)
	}
	return len(el.svc)
}

func (el escalationList) at(i int) escalationSpec {
	if len(el.host) > 0 {
		esc := &el.host[i]
		return escalationSpec{
			firstNotification:    esc.FirstNotification,
			lastNotification:     esc.LastNotification,
			notificationInterval: esc.NotificationInterval,
			escalationPeriod:     esc.EscalationPeriod,
			escalationOptions:    esc.EscalationOptions,
			contacts:             esc.Contacts,
			contactGroups:        esc.ContactGroups,
		}
	}
	esc := &el.svc[i]
	return escalationSpec{
		firstNotification:    esc.FirstNotification,
		lastNotification:     esc.LastNotification,
		notificationInterval: esc.NotificationInterval,
		escalationPeriod:     esc.EscalationPeriod,
		escalationOptions:    esc.EscalationOptions,
		contacts:             esc.Contacts,
		contactGroups:        esc.ContactGroups,
	}
}

// escalationMatch is what the escalations in force for one notification ask for.
type escalationMatch struct {
	any      bool
	mask     uint64 // which of the first 64 escalations match
	rest     []int  // the others that match
	interval time.Duration
}

// match finds the escalations that apply to notification number num.
func (el escalationList) match(num int, optCode string, ctx EvalContext, now time.Time) escalationMatch {
	var m escalationMatch
	for i := range el.len() {
		esc := el.at(i)
		if !matchesEscalation(num, esc.firstNotification, esc.lastNotification, esc.escalationPeriod, esc.escalationOptions, optCode, ctx, now) {
			continue
		}
		m.any = true
		if i < 64 {
			m.mask |= 1 << i
		} else {
			m.rest = append(m.rest, i)
		}
		if esc.notificationInterval > 0 && (m.interval == 0 || esc.notificationInterval < m.interval) {
			m.interval = esc.notificationInterval
		}
	}
	return m
}

// reminderInterval returns the time between two notifications of the same problem, 0 for no
// reminder. Escalations without any interval notify once.
func (m escalationMatch) reminderInterval(base time.Duration) time.Duration {
	if m.any {
		return m.interval
	}
	return base
}

func evalNotification(
	in notifEvalInput,
	escalations escalationList,
	ctx EvalContext,
	now time.Time,
) *NotificationEvent {
	// On recovery, always reset NotificationNumber (moved out of Phase 1 so
	// ApplyHostCheck/ApplyServiceCheck never mutate NotificationNumber).
	if in.isHealthy && in.stateChanged {
		*in.notificationNumber = 0
	}

	// Cheap O(1) fast-path guards BEFORE timeperiod evaluation (skips 99%+ of healthy checks).
	if !in.notificationsEnabled || in.inDowntime || in.flapping || (ctx.EnableNotifications != nil && !*ctx.EnableNotifications) {
		return nil
	}
	if in.isHealthy {
		// Ghost-recovery guard: only emit RECOVERY when a problem notification
		// was actually sent for this incident (prevNotifNumber > 0).
		if !in.hardChange || !in.prevHardProblem || in.prevNotifNumber <= 0 {
			return nil
		}
		if !OptionAllowed(in.notificationOptions, "r") {
			return nil
		}
		if !canSendBaseNotification(in.notificationsEnabled, in.inDowntime, in.notificationPeriod, ctx, now) {
			return nil
		}
		*in.lastNotification = &now

		var escTargets []string
		var useEsc bool
		n := escalations.len()
		for i := range n {
			esc := escalations.at(i)
			if !matchesEscalation(in.prevNotifNumber, esc.firstNotification, esc.lastNotification, esc.escalationPeriod, esc.escalationOptions, "r", ctx, now) {
				continue
			}
			useEsc = true
			escTargets = appendEscalationTargets(escTargets, &esc, ctx.ContactGroups)
		}
		return &NotificationEvent{
			Type:    domain.NotificationRecovery,
			State:   in.stateStr,
			Output:  in.output,
			Number:  in.prevNotifNumber,
			Targets: escTargets,
			UseEsc:  useEsc,
		}
	}

	// Problem notification requires HARD state, not acked, not suppressed impact or dependency.
	if in.stateType != domain.StateHard || in.acknowledged || now.Before(ctx.ProblemsHeldUntil) {
		return nil
	}
	if ctx.SuppressImpactAlerts && in.isImpact && !in.isProblem {
		return nil
	}
	if in.objectType == domain.ObjectService && ctx.HostStates != nil {
		if hs := ctx.HostStates[in.hostName]; hs != nil && hs.State.IsProblem() {
			return nil
		}
	}
	if ctx.IsNotificationSuppressed(in.objectType, in.hostName, in.serviceDesc, now) {
		return nil
	}
	if !OptionAllowed(in.notificationOptions, in.optCode) {
		return nil
	}
	if in.firstNotifDelay > 0 && *in.notificationNumber == 0 {
		if since := in.problemSince(); since != nil && now.Sub(*since) < in.firstNotifDelay {
			return nil
		}
	}
	if !canSendBaseNotification(in.notificationsEnabled, in.inDowntime, in.notificationPeriod, ctx, now) {
		return nil
	}

	nextNum := *in.notificationNumber + 1
	match := escalations.match(nextNum, in.optCode, ctx, now)
	interval := match.reminderInterval(in.notificationInterval)

	shouldSend := *in.notificationNumber == 0 || in.hardChange ||
		(interval > 0 && *in.lastNotification != nil && now.Sub(**in.lastNotification) >= interval)
	if !shouldSend {
		return nil
	}

	var escTargets []string
	if match.any {
		for i := range min(escalations.len(), 64) {
			if match.mask&(1<<i) != 0 {
				esc := escalations.at(i)
				escTargets = appendEscalationTargets(escTargets, &esc, ctx.ContactGroups)
			}
		}
		for _, i := range match.rest {
			esc := escalations.at(i)
			escTargets = appendEscalationTargets(escTargets, &esc, ctx.ContactGroups)
		}
	}
	*in.notificationNumber = nextNum
	*in.lastNotification = &now
	return &NotificationEvent{
		Type:        domain.NotificationProblem,
		State:       in.stateStr,
		Output:      in.output,
		Number:      nextNum,
		Targets:     escTargets,
		UseEsc:      match.any,
		EscInterval: match.interval,
	}
}

// HostReminderDue reports whether the problem notification of a host is due because of the time
// that passed: a first_notification_delay that is over or the next reminder.
func HostReminderDue(status *domain.HostStatus, cfg domain.Host, escalations []domain.HostEscalation, ctx EvalContext) bool {
	return reminderDue(&notifEvalInput{
		optCode:              hostStateOptionCode(status.State),
		notificationInterval: cfg.NotificationInterval,
		firstNotifDelay:      cfg.FirstNotifDelay,
		lastHardStateChange:  status.LastHardStateChange,
		problemStartedAt:     status.ProblemStartedAt,
		lastNotification:     &status.LastNotification,
		notificationNumber:   &status.NotificationNumber,
	}, escalationList{host: escalations}, ctx)
}

// ServiceReminderDue is HostReminderDue for a service.
func ServiceReminderDue(status *domain.ServiceStatus, cfg domain.Service, escalations []domain.ServiceEscalation, ctx EvalContext) bool {
	return reminderDue(&notifEvalInput{
		optCode:              serviceStateOptionCode(status.State),
		notificationInterval: cfg.NotificationInterval,
		firstNotifDelay:      cfg.FirstNotifDelay,
		lastHardStateChange:  status.LastHardStateChange,
		problemStartedAt:     status.ProblemStartedAt,
		lastNotification:     &status.LastNotification,
		notificationNumber:   &status.NotificationNumber,
	}, escalationList{svc: escalations}, ctx)
}

func reminderDue(in *notifEvalInput, escalations escalationList, ctx EvalContext) bool {
	if *in.notificationNumber == 0 {
		since := in.problemSince()
		return in.firstNotifDelay > 0 && since != nil && ctx.Now.Sub(*since) >= in.firstNotifDelay
	}
	last := *in.lastNotification
	if last == nil || last.IsZero() {
		return false
	}
	interval := escalations.match(*in.notificationNumber+1, in.optCode, ctx, ctx.Now).reminderInterval(in.notificationInterval)
	return interval > 0 && ctx.Now.Sub(*last) >= interval
}

// problemSince returns when the problem became certain, or else when it began.
func (in *notifEvalInput) problemSince() *time.Time {
	for _, t := range []*time.Time{in.lastHardStateChange, in.problemStartedAt} {
		if t != nil && !t.IsZero() {
			return t
		}
	}
	return nil
}

// EvaluateHostNotifications executes Phase 2 of host check evaluation (called after graph.Analyze).
func EvaluateHostNotifications(
	status *domain.HostStatus,
	cfg domain.Host,
	outcome CheckOutcome,
	escalations []domain.HostEscalation,
	ctx EvalContext,
) []NotificationEvent {
	now := outcome.Now
	if now.IsZero() {
		now = ctx.Now
	}

	var notifs []NotificationEvent
	if outcome.FlapEvent != "" && OptionAllowed(cfg.NotificationOptions, "f") &&
		canSendBaseNotification(status.NotificationsEnabled, status.InDowntime, cfg.NotificationPeriod, ctx, now) {
		notifs = append(notifs, NotificationEvent{
			Type:   outcome.FlapEvent,
			State:  status.State.String(),
			Output: status.Output,
		})
	}

	optCode := "d"
	if status.State == domain.HostUnreachable {
		optCode = "u"
	}
	if notif := evalNotification(notifEvalInput{
		objectType:           domain.ObjectHost,
		hostName:             cfg.Name,
		stateStr:             status.State.String(),
		isHealthy:            status.State == domain.HostUp,
		stateChanged:         outcome.StateChanged,
		prevHardProblem:      outcome.PrevHardProblem,
		prevNotifNumber:      outcome.PrevNotifNumber,
		hardChange:           outcome.HardChange,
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
		lastHardStateChange:  status.LastHardStateChange,
		problemStartedAt:     status.ProblemStartedAt,
		lastNotification:     &status.LastNotification,
		notificationNumber:   &status.NotificationNumber,
	}, escalationList{host: escalations}, ctx, now); notif != nil {
		notifs = append(notifs, *notif)
	}
	return notifs
}

// EvaluateServiceNotifications executes Phase 2 of service check evaluation (called after graph.Analyze).
func EvaluateServiceNotifications(
	status *domain.ServiceStatus,
	cfg domain.Service,
	outcome CheckOutcome,
	escalations []domain.ServiceEscalation,
	ctx EvalContext,
) []NotificationEvent {
	now := outcome.Now
	if now.IsZero() {
		now = ctx.Now
	}

	var notifs []NotificationEvent
	if outcome.FlapEvent != "" && OptionAllowed(cfg.NotificationOptions, "f") &&
		canSendBaseNotification(status.NotificationsEnabled, status.InDowntime, cfg.NotificationPeriod, ctx, now) {
		notifs = append(notifs, NotificationEvent{
			Type:   outcome.FlapEvent,
			State:  status.State.String(),
			Output: status.Output,
		})
	}

	optCode := "w"
	switch status.State {
	case domain.ServiceCritical:
		optCode = "c"
	case domain.ServiceUnknown:
		optCode = "u"
	default:
	}
	if notif := evalNotification(notifEvalInput{
		objectType:           domain.ObjectService,
		hostName:             cfg.HostName,
		serviceDesc:          cfg.Description,
		stateStr:             status.State.String(),
		isHealthy:            status.State == domain.ServiceOK,
		stateChanged:         outcome.StateChanged,
		prevHardProblem:      outcome.PrevHardProblem,
		prevNotifNumber:      outcome.PrevNotifNumber,
		hardChange:           outcome.HardChange,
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
		lastHardStateChange:  status.LastHardStateChange,
		problemStartedAt:     status.ProblemStartedAt,
		lastNotification:     &status.LastNotification,
		notificationNumber:   &status.NotificationNumber,
	}, escalationList{svc: escalations}, ctx, now); notif != nil {
		notifs = append(notifs, *notif)
	}
	return notifs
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
