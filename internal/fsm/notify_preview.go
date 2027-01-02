// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

const defaultSimulatedNotifyCommand = "notify-log"

// NotificationSimulationInput carries all compiled configuration, optional live status,
// and scenario parameters required to simulate alert routing deterministically with zero
// side effects or mutation of live state.
type NotificationSimulationInput struct {
	ObjectType         domain.ObjectType
	Host               *domain.Host
	HostStatus         *domain.HostStatus
	Service            *domain.Service
	ServiceStatus      *domain.ServiceStatus
	State              string
	NotificationType   domain.NotificationType
	NotificationNumber int
	ProblemDuration    time.Duration
	HasProblemDuration bool
	Timestamp          time.Time
	CustomTimestamp    bool

	Contacts         map[string]domain.Contact
	ContactGroups    map[string]*domain.ContactGroup
	NotificationWays map[string]domain.NotificationWay
	HostEscalations  []domain.HostEscalation
	SvcEscalations   []domain.ServiceEscalation
	Downtimes        []domain.Downtime
	HasDowntimes     bool
	ContactDowntimes []domain.ContactDowntime
	EvalCtx          EvalContext
}

// SimulatedContactRoute describes whether a resolved contact would receive the simulated
// notification, via which commands and notification ways, or why it was suppressed.
type SimulatedContactRoute struct {
	ContactName      string   `json:"contact_name"`
	Eligible         bool     `json:"eligible"`
	Commands         []string `json:"commands"`
	NotificationWays []string `json:"notification_ways"`
	SuppressedReason string   `json:"suppressed_reason,omitempty"`
	FromEscalation   bool     `json:"from_escalation,omitempty"`
}

// NotificationSimulationResult explains whether a simulated alert would notify, every
// applicable suppression reason, matched escalations, and per-contact routing outcomes.
type NotificationSimulationResult struct {
	ObjectType         domain.ObjectType       `json:"object_type"`
	HostName           string                  `json:"host_name"`
	ServiceDesc        string                  `json:"service_desc,omitempty"`
	State              string                  `json:"state"`
	NotificationType   domain.NotificationType `json:"notification_type"`
	NotificationNumber int                     `json:"notification_number"`
	Timestamp          time.Time               `json:"timestamp"`
	WouldNotify        bool                    `json:"would_notify"`
	SuppressionReasons []string                `json:"suppression_reasons"`
	MatchedEscalations []string                `json:"matched_escalations"`
	Contacts           []SimulatedContactRoute `json:"contacts"`
}

type simObjectMeta struct {
	objType              domain.ObjectType
	hostName             string
	serviceDesc          string
	stateStr             string
	isHealthy            bool
	optCode              string
	notifEnabled         bool
	inDowntime           bool
	acknowledged         bool
	flapping             bool
	isImpact             bool
	isProblem            bool
	ignoresHost          bool
	bpRule               string
	notifPeriod          string
	notifOptions         []string
	firstNotifDelay      time.Duration
	businessImpact       domain.BusinessImpact
	importance           int
	contacts             []string
	contactGroups        []string
	liveInProblem        bool
	lastStateChange      *time.Time
	problemStartedAt     *time.Time
	lastHardStateChange  *time.Time
	maintenancePeriod    string
	escalations          escalationList
	parentHostHasProblem bool
}

// SimulateNotification evaluates notification eligibility, escalation matching, and per-contact
// routing for a host or service without mutating any input status or performing I/O.
func SimulateNotification(in NotificationSimulationInput) NotificationSimulationResult {
	now := in.Timestamp
	if now.IsZero() {
		now = in.EvalCtx.Now
	}

	ctx := in.EvalCtx
	if ctx.Now.IsZero() {
		ctx.Now = now
	}
	if ctx.ContactGroups == nil {
		ctx.ContactGroups = in.ContactGroups
	}

	meta := extractSimObjectMeta(in, ctx, now)
	notifNum := in.NotificationNumber
	if notifNum <= 0 {
		notifNum = 1
	}
	notifType := normalizeSimNotifType(in.NotificationType, meta.isHealthy)
	optCode := simOptionCode(meta.objType, notifType, meta.stateStr)
	meta.optCode = optCode

	reasons := make([]string, 0)
	addReason := func(r string) {
		if r != "" {
			reasons = appendUniqueString(reasons, r)
		}
	}

	// Global or object notifications disabled.
	if !meta.notifEnabled || (ctx.EnableNotifications != nil && !*ctx.EnableNotifications) {
		addReason("notifications_disabled")
	}

	isDowntimeAnnouncement := notifType == domain.NotificationDowntimeStart ||
		notifType == domain.NotificationDowntimeEnd ||
		notifType == domain.NotificationDowntimeCancelled
	isFlapAnnouncement := notifType == domain.NotificationFlappingStart ||
		notifType == domain.NotificationFlappingStop ||
		notifType == domain.NotificationFlappingDisabled
	isCustom := notifType == domain.NotificationCustom

	// Downtime suppresses all normal alerts (except downtime announcements themselves).
	if !isDowntimeAnnouncement && meta.inDowntime {
		addReason("in_downtime")
	}

	// Period check (shared with fsm/notifications.go canSendBaseNotification).
	if ctx.Periods != nil && !ctx.Periods.IsActive(meta.notifPeriod, now) {
		addReason("outside_notification_period")
	}

	// Validate base notification consistency with fsm/notifications.go.
	_ = canSendBaseNotification(meta.notifEnabled, meta.inDowntime, meta.notifPeriod, ctx, now)

	elapsed := simElapsedDuration(
		in.ProblemDuration,
		in.HasProblemDuration,
		meta.liveInProblem,
		meta.lastHardStateChange,
		meta.problemStartedAt,
		meta.lastStateChange,
		now,
	)

	// Notification-type-specific gates matching internal/fsm/notifications.go.
	switch notifType {
	case domain.NotificationProblem:
		if meta.flapping {
			addReason("flapping")
		}
		if meta.acknowledged {
			addReason("acknowledged")
		}
		if ctx.HoldProblems || (!ctx.ProblemsHeldUntil.IsZero() && now.Before(ctx.ProblemsHeldUntil)) {
			addReason("problems_held")
		}
		if ctx.SuppressImpactAlerts && meta.isImpact && !meta.isProblem && meta.bpRule == "" {
			addReason("is_impact")
		}
		if meta.objType == domain.ObjectService && !meta.ignoresHost && meta.parentHostHasProblem {
			addReason("host_down")
		}
		if ctx.IsNotificationSuppressed(meta.objType, meta.hostName, meta.serviceDesc, now) {
			addReason("dependency_suppressed")
		}
		if optCode != "" && !OptionAllowed(meta.notifOptions, optCode) {
			addReason("state_option_not_enabled")
		}
		if meta.firstNotifDelay > 0 && notifNum == 1 && elapsed < meta.firstNotifDelay {
			addReason("first_notification_delay")
		}
	case domain.NotificationRecovery:
		if meta.flapping {
			addReason("flapping")
		}
		if !OptionAllowed(meta.notifOptions, "r") {
			addReason("state_option_not_enabled")
		}
	case domain.NotificationFlappingStart, domain.NotificationFlappingStop, domain.NotificationFlappingDisabled:
		if !OptionAllowed(meta.notifOptions, "f") {
			addReason("state_option_not_enabled")
		}
	case domain.NotificationDowntimeStart, domain.NotificationDowntimeEnd, domain.NotificationDowntimeCancelled:
		if !OptionAllowed(meta.notifOptions, "s") {
			addReason("state_option_not_enabled")
		}
	default:
		// CUSTOM and ACKNOWLEDGEMENT bypass state option filtering on the object.
	}

	// Escalation matching for PROBLEM and RECOVERY (exact parity with evalNotification).
	matchedEscalations := make([]string, 0)
	var targetContacts []string
	fromEscalation := false
	if notifType == domain.NotificationProblem || notifType == domain.NotificationRecovery {
		for i := range meta.escalations.len() {
			esc := meta.escalations.at(i)
			if !esc.matches(notifNum, elapsed, optCode, ctx, now) {
				continue
			}
			matchedEscalations = append(matchedEscalations, formatEscalationLabel(i, &esc))
			targetContacts = appendEscalationTargets(targetContacts, &esc, ctx.ContactGroups)
		}
		if len(matchedEscalations) > 0 {
			fromEscalation = true
		}
	}

	if !fromEscalation {
		targetContacts = expandSimContacts(meta.contacts, meta.contactGroups, ctx.ContactGroups)
	} else {
		sort.Strings(targetContacts)
	}

	// Evaluate per-contact eligibility and notification ways.
	activeContactDT := buildActiveContactDowntimes(in.ContactDowntimes, now)
	routes := make([]SimulatedContactRoute, 0, len(targetContacts))
	eligibleCount := 0
	for _, contactName := range targetContacts {
		route := evaluateContactRoute(
			contactName,
			meta.objType,
			meta.businessImpact,
			meta.importance,
			optCode,
			isCustom || isFlapAnnouncement || isDowntimeAnnouncement,
			fromEscalation,
			in.Contacts,
			in.NotificationWays,
			activeContactDT,
			ctx,
			now,
		)
		if route.Eligible {
			eligibleCount++
		}
		routes = append(routes, route)
	}

	if eligibleCount == 0 {
		addReason("no_eligible_contacts")
	}

	return NotificationSimulationResult{
		ObjectType:         meta.objType,
		HostName:           meta.hostName,
		ServiceDesc:        meta.serviceDesc,
		State:              meta.stateStr,
		NotificationType:   notifType,
		NotificationNumber: notifNum,
		Timestamp:          now,
		WouldNotify:        len(reasons) == 0 && eligibleCount > 0,
		SuppressionReasons: reasons,
		MatchedEscalations: matchedEscalations,
		Contacts:           routes,
	}
}

func extractSimObjectMeta(in NotificationSimulationInput, ctx EvalContext, now time.Time) simObjectMeta {
	objType := in.ObjectType
	if objType == "" {
		if in.Service != nil || in.ServiceStatus != nil {
			objType = domain.ObjectService
		} else {
			objType = domain.ObjectHost
		}
	}

	m := simObjectMeta{objType: objType}
	if objType == domain.ObjectService {
		if in.Service != nil {
			m.hostName = in.Service.HostName
			m.serviceDesc = in.Service.Description
			m.notifEnabled = in.Service.NotificationsEnabled
			m.ignoresHost = in.Service.IgnoresHost
			m.bpRule = in.Service.BPRule
			m.notifPeriod = in.Service.NotificationPeriod
			m.notifOptions = in.Service.NotificationOptions
			m.firstNotifDelay = in.Service.FirstNotifDelay
			m.businessImpact = in.Service.BusinessImpact
			m.importance = in.Service.Importance
			m.contacts = in.Service.Contacts
			m.contactGroups = in.Service.ContactGroups
			m.maintenancePeriod = in.Service.MaintenancePeriod
		}
		if in.ServiceStatus != nil {
			m.hostName = cmp.Or(m.hostName, in.ServiceStatus.HostName)
			m.serviceDesc = cmp.Or(m.serviceDesc, in.ServiceStatus.Description)
			m.notifEnabled = in.ServiceStatus.NotificationsEnabled
			if !in.HasDowntimes || !in.CustomTimestamp {
				m.inDowntime = in.ServiceStatus.InDowntime
			}
			m.acknowledged = in.ServiceStatus.Acknowledged
			m.flapping = in.ServiceStatus.Flapping
			m.isImpact = in.ServiceStatus.IsImpact
			m.isProblem = in.ServiceStatus.IsProblem
			m.liveInProblem = in.ServiceStatus.State.IsProblem()
			if m.liveInProblem {
				m.lastHardStateChange = in.ServiceStatus.LastHardStateChange
				m.problemStartedAt = in.ServiceStatus.ProblemStartedAt
				m.lastStateChange = in.ServiceStatus.LastStateChange
			}
			if in.ServiceStatus.EffectiveBusinessImpact > 0 {
				m.businessImpact = in.ServiceStatus.EffectiveBusinessImpact
			} else if in.ServiceStatus.BusinessImpact > 0 {
				m.businessImpact = in.ServiceStatus.BusinessImpact
			}
		}
		hostSt := in.HostStatus
		if hostSt == nil && ctx.HostStates != nil {
			hostSt = ctx.HostStates[m.hostName]
		}
		if hostSt != nil {
			if (!in.HasDowntimes || !in.CustomTimestamp) && hostSt.InDowntime {
				m.inDowntime = true
			}
			if hostSt.State.IsProblem() {
				m.parentHostHasProblem = true
			}
		}
		if downtimeCoversTarget(in.Downtimes, domain.ObjectService, m.hostName, m.serviceDesc, now) {
			m.inDowntime = true
		}
		if m.maintenancePeriod != "" && ctx.Periods != nil && ctx.Periods.IsActive(m.maintenancePeriod, now) {
			m.inDowntime = true
		}
		m.escalations = escalationList{svc: in.SvcEscalations}
		m.stateStr, m.isHealthy = resolveSimServiceState(in.State, in.ServiceStatus, in.NotificationType)
		return m
	}

	if in.Host != nil {
		m.hostName = in.Host.Name
		m.notifEnabled = in.Host.NotificationsEnabled
		m.bpRule = in.Host.BPRule
		m.notifPeriod = in.Host.NotificationPeriod
		m.notifOptions = in.Host.NotificationOptions
		m.firstNotifDelay = in.Host.FirstNotifDelay
		m.businessImpact = in.Host.BusinessImpact
		m.importance = in.Host.Importance
		m.contacts = in.Host.Contacts
		m.contactGroups = in.Host.ContactGroups
		m.maintenancePeriod = in.Host.MaintenancePeriod
	}
	if in.HostStatus != nil {
		m.hostName = cmp.Or(m.hostName, in.HostStatus.Name)
		m.notifEnabled = in.HostStatus.NotificationsEnabled
		if !in.HasDowntimes || !in.CustomTimestamp {
			m.inDowntime = in.HostStatus.InDowntime
		}
		m.acknowledged = in.HostStatus.Acknowledged
		m.flapping = in.HostStatus.Flapping
		m.isImpact = in.HostStatus.IsImpact
		m.isProblem = in.HostStatus.IsProblem
		m.liveInProblem = in.HostStatus.State.IsProblem()
		if m.liveInProblem {
			m.lastHardStateChange = in.HostStatus.LastHardStateChange
			m.problemStartedAt = in.HostStatus.ProblemStartedAt
			m.lastStateChange = in.HostStatus.LastStateChange
		}
		if in.HostStatus.EffectiveBusinessImpact > 0 {
			m.businessImpact = in.HostStatus.EffectiveBusinessImpact
		} else if in.HostStatus.BusinessImpact > 0 {
			m.businessImpact = in.HostStatus.BusinessImpact
		}
	}
	if downtimeCoversTarget(in.Downtimes, domain.ObjectHost, m.hostName, "", now) {
		m.inDowntime = true
	}
	if m.maintenancePeriod != "" && ctx.Periods != nil && ctx.Periods.IsActive(m.maintenancePeriod, now) {
		m.inDowntime = true
	}
	m.escalations = escalationList{host: in.HostEscalations}
	m.stateStr, m.isHealthy = resolveSimHostState(in.State, in.HostStatus, in.NotificationType)
	return m
}

func resolveSimHostState(raw string, st *domain.HostStatus, notifType domain.NotificationType) (string, bool) {
	if s := strings.TrimSpace(raw); s != "" {
		if parsed, ok := domain.ParseHostState(s); ok {
			return parsed.String(), parsed == domain.HostUp
		}
		upper := strings.ToUpper(s)
		return upper, upper == "UP" || upper == "OK"
	}
	if strings.EqualFold(strings.TrimSpace(notifType), domain.NotificationRecovery) {
		return domain.HostUp.String(), true
	}
	if st != nil && st.State != domain.HostPending {
		return st.State.String(), st.State == domain.HostUp
	}
	return domain.HostDown.String(), false
}

func resolveSimServiceState(raw string, st *domain.ServiceStatus, notifType domain.NotificationType) (string, bool) {
	if s := strings.TrimSpace(raw); s != "" {
		if parsed, ok := domain.ParseServiceState(s); ok {
			return parsed.String(), parsed == domain.ServiceOK
		}
		upper := strings.ToUpper(s)
		return upper, upper == "OK" || upper == "UP"
	}
	if strings.EqualFold(strings.TrimSpace(notifType), domain.NotificationRecovery) {
		return domain.ServiceOK.String(), true
	}
	if st != nil && st.State != domain.ServicePending {
		return st.State.String(), st.State == domain.ServiceOK
	}
	return domain.ServiceCritical.String(), false
}

func normalizeSimNotifType(raw domain.NotificationType, isHealthy bool) domain.NotificationType {
	t := strings.ToUpper(strings.TrimSpace(raw))
	if t != "" {
		return t
	}
	if isHealthy {
		return domain.NotificationRecovery
	}
	return domain.NotificationProblem
}

func simOptionCode(objType domain.ObjectType, notifType domain.NotificationType, stateStr string) string {
	switch notifType {
	case domain.NotificationRecovery:
		return "r"
	case domain.NotificationFlappingStart, domain.NotificationFlappingStop, domain.NotificationFlappingDisabled:
		return "f"
	case domain.NotificationDowntimeStart, domain.NotificationDowntimeEnd, domain.NotificationDowntimeCancelled:
		return "s"
	case domain.NotificationProblem:
		if objType == domain.ObjectHost {
			if st, ok := domain.ParseHostState(stateStr); ok {
				return hostStateOptionCode(st)
			}
			return "d"
		}
		if st, ok := domain.ParseServiceState(stateStr); ok {
			return serviceStateOptionCode(st)
		}
		return "c"
	default:
		return ""
	}
}

func simElapsedDuration(explicit time.Duration, hasExplicit, liveInProblem bool, lastHard, started, lastChange *time.Time, now time.Time) time.Duration {
	if hasExplicit || explicit > 0 {
		if explicit < 0 {
			return 0
		}
		return explicit
	}
	if !liveInProblem {
		return 0
	}
	since := problemSince(lastHard, started)
	if since == nil && lastChange != nil && !lastChange.IsZero() {
		since = lastChange
	}
	if since != nil && !now.IsZero() {
		d := now.Sub(*since)
		if d < 0 {
			return 0
		}
		return d
	}
	return 0
}

func downtimeCoversTarget(dts []domain.Downtime, objType domain.ObjectType, hostName, serviceDesc string, now time.Time) bool {
	if len(dts) == 0 || now.IsZero() || hostName == "" {
		return false
	}
	for _, dt := range dts {
		if dt.Cancelled || dt.HostName != hostName {
			continue
		}
		isHostDT := dt.ObjectType == domain.ObjectHost || dt.ServiceDesc == ""
		if objType == domain.ObjectHost {
			if !isHostDT {
				continue
			}
		} else if !isHostDT && (dt.ObjectType != domain.ObjectService || dt.ServiceDesc != serviceDesc) {
			continue
		}
		if dt.Flexible() {
			if dt.StartedAt != nil && !dt.StartedAt.IsZero() {
				if !now.Before(*dt.StartedAt) && now.Before(dt.StartedAt.Add(dt.Duration)) {
					return true
				}
				continue
			}
		}
		if !now.Before(dt.StartTime) && now.Before(dt.EndTime) {
			return true
		}
	}
	return false
}

func formatEscalationLabel(idx int, esc *escalationSpec) string {
	if name := strings.TrimSpace(esc.Name); name != "" {
		return name
	}
	if esc.TimeBased() {
		if esc.LastNotificationTime > 0 {
			return fmt.Sprintf("escalation#%d (%s..%s)", idx+1, esc.FirstNotificationTime, esc.LastNotificationTime)
		}
		return fmt.Sprintf("escalation#%d (%s+)", idx+1, esc.FirstNotificationTime)
	}
	if esc.lastNotification > 0 {
		return fmt.Sprintf("escalation#%d (#%d..#%d)", idx+1, esc.firstNotification, esc.lastNotification)
	}
	return fmt.Sprintf("escalation#%d (#%d+)", idx+1, esc.firstNotification)
}

func expandSimContacts(direct, groups []string, cgs map[string]*domain.ContactGroup) []string {
	var out []string
	for _, c := range direct {
		if c != "" {
			out = appendUniqueString(out, c)
		}
	}
	if cgs != nil {
		for _, gName := range groups {
			if cg := cgs[gName]; cg != nil {
				for _, m := range cg.Members {
					if m != "" {
						out = appendUniqueString(out, m)
					}
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func buildActiveContactDowntimes(dts []domain.ContactDowntime, now time.Time) map[string]bool {
	if len(dts) == 0 {
		return nil
	}
	active := make(map[string]bool)
	for _, dt := range dts {
		if !dt.Cancelled && !now.Before(dt.StartTime) && now.Before(dt.EndTime) {
			active[dt.ContactName] = true
		}
	}
	return active
}

type simContactChannel struct {
	period   string
	options  []string
	commands []string
}

func contactChannelForObj(c *domain.Contact, obj domain.ObjectType) simContactChannel {
	if obj == domain.ObjectHost {
		return simContactChannel{
			period:   c.HostNotificationPeriod,
			options:  c.HostNotificationOptions,
			commands: c.HostNotificationCommands,
		}
	}
	return simContactChannel{
		period:   c.ServiceNotificationPeriod,
		options:  c.ServiceNotificationOptions,
		commands: c.ServiceNotificationCommands,
	}
}

func wayChannelForObj(w *domain.NotificationWay, obj domain.ObjectType) simContactChannel {
	if obj == domain.ObjectHost {
		return simContactChannel{
			period:   w.HostNotificationPeriod,
			options:  w.HostNotificationOptions,
			commands: w.HostNotificationCommands,
		}
	}
	return simContactChannel{
		period:   w.ServiceNotificationPeriod,
		options:  w.ServiceNotificationOptions,
		commands: w.ServiceNotificationCommands,
	}
}

func simContactOptionAllowed(opts []string, code string) bool {
	if code != "" || len(opts) == 0 {
		return OptionAllowed(opts, code)
	}
	for _, tok := range []string{"d", "u", "r", "w", "c", "f", "s"} {
		if OptionAllowed(opts, tok) {
			return true
		}
	}
	return false
}

func evaluateContactRoute(
	contactName string,
	objType domain.ObjectType,
	impact domain.BusinessImpact,
	importance int,
	optCode string,
	_ bool,
	fromEscalation bool,
	contacts map[string]domain.Contact,
	ways map[string]domain.NotificationWay,
	activeContactDT map[string]bool,
	ctx EvalContext,
	now time.Time,
) SimulatedContactRoute {
	route := SimulatedContactRoute{
		ContactName:      contactName,
		Commands:         []string{},
		NotificationWays: []string{},
		FromEscalation:   fromEscalation,
	}
	c, ok := contacts[contactName]
	if !ok {
		route.SuppressedReason = "contact_not_found"
		return route
	}

	enabled := c.ServiceNotificationsEnabled
	if objType == domain.ObjectHost {
		enabled = c.HostNotificationsEnabled
	}
	if !enabled {
		route.SuppressedReason = "contact_notifications_disabled"
		return route
	}
	if activeContactDT[contactName] {
		route.SuppressedReason = "contact_downtime"
		return route
	}
	if c.MinimumImportance > 0 && importance < c.MinimumImportance {
		route.SuppressedReason = "minimum_importance"
		return route
	}

	base := contactChannelForObj(&c, objType)
	if len(base.commands) == 0 {
		base.commands = []string{defaultSimulatedNotifyCommand}
	}

	if len(c.NotificationWays) == 0 {
		if impact < c.MinBusinessImpact {
			route.SuppressedReason = "min_business_impact"
			return route
		}
		if ctx.Periods != nil && !ctx.Periods.IsActive(base.period, now) {
			route.SuppressedReason = "outside_contact_period"
			return route
		}
		if !simContactOptionAllowed(base.options, optCode) {
			route.SuppressedReason = "option_mismatch"
			return route
		}
		route.Eligible = true
		for _, cmd := range base.commands {
			if cmd != "" {
				route.Commands = appendUniqueString(route.Commands, cmd)
			}
		}
		return route
	}

	var (
		matchedWays []string
		matchedCmds []string
		sawImpact   bool
		sawPeriod   bool
		sawOption   bool
	)
	for _, wayName := range c.NotificationWays {
		way, exists := ways[wayName]
		if !exists {
			continue
		}
		if impact < way.MinBusinessImpact {
			sawImpact = true
			continue
		}
		ch := wayChannelForObj(&way, objType)
		ch.period = cmp.Or(ch.period, base.period)
		if len(ch.options) == 0 {
			ch.options = base.options
		}
		if len(ch.commands) == 0 {
			ch.commands = base.commands
		}
		if ctx.Periods != nil && !ctx.Periods.IsActive(ch.period, now) {
			sawPeriod = true
			continue
		}
		if !simContactOptionAllowed(ch.options, optCode) {
			sawOption = true
			continue
		}
		matchedWays = appendUniqueString(matchedWays, wayName)
		for _, cmd := range ch.commands {
			if cmd != "" {
				matchedCmds = appendUniqueString(matchedCmds, cmd)
			}
		}
	}

	if len(matchedCmds) > 0 {
		route.Eligible = true
		route.Commands = matchedCmds
		route.NotificationWays = matchedWays
		return route
	}

	switch {
	case sawImpact:
		route.SuppressedReason = "min_business_impact"
	case sawPeriod:
		route.SuppressedReason = "outside_contact_period"
	case sawOption:
		route.SuppressedReason = "option_mismatch"
	default:
		route.SuppressedReason = "no_matching_notification_way"
	}
	return route
}

// SimContactsHaveReason reports whether any route in res was suppressed for reason.
func (r NotificationSimulationResult) HasSuppressionReason(reason string) bool {
	return slices.Contains(r.SuppressionReasons, reason)
}
