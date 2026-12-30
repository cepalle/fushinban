// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/fsm"
	"github.com/cepalle/shinken-go/internal/macro"
)

// ProgramStatus exposes live mutable engine toggle flags and global commands
// (for Livestatus status table, diagnostics, and tests).
type ProgramStatus struct {
	EnableNotifications        bool          `json:"enable_notifications"`
	EnableEventHandlers        bool          `json:"enable_event_handlers"`
	EnableFlapDetection        bool          `json:"enable_flap_detection"`
	ExecuteHostChecks          bool          `json:"execute_host_checks"`
	ExecuteServiceChecks       bool          `json:"execute_service_checks"`
	AcceptPassiveHostChecks    bool          `json:"accept_passive_host_checks"`
	AcceptPassiveServiceChecks bool          `json:"accept_passive_service_checks"`
	CheckHostFreshness         bool          `json:"check_host_freshness"`
	CheckServiceFreshness      bool          `json:"check_service_freshness"`
	ProcessPerformanceData     bool          `json:"process_performance_data"`
	ObsessOverHosts            bool          `json:"obsess_over_hosts"`
	ObsessOverServices         bool          `json:"obsess_over_services"`
	EnableEnvironmentMacros    bool          `json:"enable_environment_macros"`
	PassiveHostChecksAreSoft   bool          `json:"passive_host_checks_are_soft"`
	TranslatePassiveHostChecks bool          `json:"translate_passive_host_checks"`
	HostCheckTimeout           time.Duration `json:"host_check_timeout,omitempty"`
	ServiceCheckTimeout        time.Duration `json:"service_check_timeout,omitempty"`
	ServiceCheckTimeoutState   string        `json:"service_check_timeout_state,omitempty"`
	NotificationTimeout        time.Duration `json:"notification_timeout,omitempty"`
	EventHandlerTimeout        time.Duration `json:"event_handler_timeout,omitempty"`
	CachedHostCheckHorizon     time.Duration `json:"cached_host_check_horizon,omitempty"`
	IllegalMacroOutputChars    string        `json:"illegal_macro_output_chars,omitempty"`
	GlobalHostEventHandler     string        `json:"global_host_event_handler,omitempty"`
	GlobalServiceEventHandler  string        `json:"global_service_event_handler,omitempty"`
	OCSPCommand                string        `json:"ocsp_command,omitempty"`
	OCHPCommand                string        `json:"ochp_command,omitempty"`
	IntervalLength             int           `json:"interval_length"`
	LastCommandCheck           time.Time     `json:"last_command_check,omitempty"`
}

func boolOrDefault(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

func newProgramStatus(gs domain.GlobalSettings, intervalLength int) ProgramStatus {
	if intervalLength <= 0 {
		intervalLength = 1
	}
	return ProgramStatus{
		EnableNotifications:        boolOrDefault(gs.EnableNotifications, true),
		EnableEventHandlers:        boolOrDefault(gs.EnableEventHandlers, true),
		EnableFlapDetection:        boolOrDefault(gs.EnableFlapDetection, true),
		ExecuteHostChecks:          boolOrDefault(gs.ExecuteHostChecks, true),
		ExecuteServiceChecks:       boolOrDefault(gs.ExecuteServiceChecks, true),
		AcceptPassiveHostChecks:    boolOrDefault(gs.AcceptPassiveHostChecks, true),
		AcceptPassiveServiceChecks: boolOrDefault(gs.AcceptPassiveServiceChecks, true),
		CheckHostFreshness:         boolOrDefault(gs.CheckHostFreshness, true),
		CheckServiceFreshness:      boolOrDefault(gs.CheckServiceFreshness, true),
		ProcessPerformanceData:     boolOrDefault(gs.ProcessPerformanceData, true),
		ObsessOverHosts:            boolOrDefault(gs.ObsessOverHosts, false),
		ObsessOverServices:         boolOrDefault(gs.ObsessOverServices, false),
		EnableEnvironmentMacros:    boolOrDefault(gs.EnableEnvironmentMacros, false),
		PassiveHostChecksAreSoft:   boolOrDefault(gs.PassiveHostChecksAreSoft, false),
		TranslatePassiveHostChecks: boolOrDefault(gs.TranslatePassiveHostChecks, false),
		HostCheckTimeout:           gs.HostCheckTimeout,
		ServiceCheckTimeout:        gs.ServiceCheckTimeout,
		ServiceCheckTimeoutState:   gs.ServiceCheckTimeoutState,
		NotificationTimeout:        gs.NotificationTimeout,
		EventHandlerTimeout:        gs.EventHandlerTimeout,
		CachedHostCheckHorizon:     gs.CachedHostCheckHorizon,
		IllegalMacroOutputChars:    gs.IllegalMacroOutputChars,
		GlobalHostEventHandler:     gs.GlobalHostEventHandler,
		GlobalServiceEventHandler:  gs.GlobalServiceEventHandler,
		OCSPCommand:                gs.OCSPCommand,
		OCHPCommand:                gs.OCHPCommand,
		IntervalLength:             intervalLength,
	}
}

// ProgramStatus returns a thread-safe snapshot of the Scheduler's live global engine settings.
func (d *Daemon) ProgramStatus() ProgramStatus {
	d.mu.Lock()
	ps := d.programStatusLocked()
	d.mu.Unlock()
	return ps
}

func (d *Daemon) programStatusLocked() ProgramStatus {
	if !d.programStatusInit {
		return newProgramStatus(d.globalSettings, d.intervalLength)
	}
	ps := d.programStatus
	if ps.IntervalLength <= 0 {
		ps.IntervalLength = max(d.intervalLength, 1)
	}
	return ps
}

func (d *Daemon) ensureProgramStatusLocked() *ProgramStatus {
	if !d.programStatusInit {
		d.programStatus = newProgramStatus(d.globalSettings, d.intervalLength)
		d.programStatusInit = true
	}
	return &d.programStatus
}

func (d *Daemon) effectiveHostCheckTimeoutLocked(cfg domain.Host) time.Duration {
	if cfg.CheckTimeout > 0 {
		return cfg.CheckTimeout
	}
	if ps := d.programStatusLocked(); ps.HostCheckTimeout > 0 {
		return ps.HostCheckTimeout
	}
	return 0
}

func (d *Daemon) effectiveSvcCheckTimeoutLocked(cfg domain.Service) time.Duration {
	if cfg.CheckTimeout > 0 {
		return cfg.CheckTimeout
	}
	if ps := d.programStatusLocked(); ps.ServiceCheckTimeout > 0 {
		return ps.ServiceCheckTimeout
	}
	return 0
}

func (d *Daemon) effectiveNotifTimeoutLocked() time.Duration {
	if ps := d.programStatusLocked(); ps.NotificationTimeout > 0 {
		return ps.NotificationTimeout
	}
	return 10 * time.Second
}

func (d *Daemon) effectiveEventHandlerTimeoutLocked(fallback time.Duration) time.Duration {
	if ps := d.programStatusLocked(); ps.EventHandlerTimeout > 0 {
		return ps.EventHandlerTimeout
	}
	if fallback > 0 {
		return fallback
	}
	return 10 * time.Second
}

func (d *Daemon) shouldProcessPerfdataLocked(objPref *bool) bool {
	if !d.programStatusLocked().ProcessPerformanceData {
		return false
	}
	if objPref != nil {
		return *objPref
	}
	return true
}

func (d *Daemon) sanitizeMacroOutputLocked(s string) string {
	illegal := d.programStatusLocked().IllegalMacroOutputChars
	if illegal == "" || s == "" {
		return s
	}
	return macro.StripIllegalChars(s, illegal)
}

func isSensitiveEnvKey(k string) bool {
	u := strings.ToUpper(k)
	for _, needle := range []string{"SECRET", "PASSWORD", "PASSWD", "TOKEN", "AUTH", "CRED", "DATABASE_URL", "DSN", "PRIVATE_KEY", "API_KEY"} {
		if strings.Contains(u, needle) {
			return true
		}
	}
	return false
}

// buildSafeEnvMacrosLocked returns sanitized NAGIOS_* dynamic environment macros
// when EnableEnvironmentMacros is enabled, stripping any secret-like keys before RPC transit.
func (d *Daemon) buildSafeEnvMacrosLocked(
	host *domain.Host,
	hostSt *domain.HostStatus,
	svc *domain.Service,
	svcSt *domain.ServiceStatus,
	contact *domain.Contact,
	notifType, notifComment, notifAuthor string,
	now time.Time,
) map[string]string {
	if !d.programStatusLocked().EnableEnvironmentMacros {
		return nil
	}
	raw := macro.BuildEnvMacros(macro.Context{
		Host:                host,
		HostStatus:          d.materializedHostCopyLocked(hostSt, true, true),
		Service:             svc,
		ServiceStatus:       d.materializedSvcCopyLocked(svcSt, true, true),
		Contact:             contact,
		OnDemand:            lockedOnDemandLookup{d: d},
		NotificationType:    notifType,
		NotificationComment: d.sanitizeMacroOutputLocked(notifComment),
		NotificationAuthor:  notifAuthor,
		UserMacros:          d.userMacros,
		Now:                 now,
	}, "NAGIOS_")
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		if isSensitiveEnvKey(k) {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// applyCheckModulationLocked resolves the first active CheckModulation matching now,
// returning the full modulation struct so command, check_interval, retry_interval,
// max_check_attempts, and check_period can all be applied.
func (d *Daemon) activeCheckModulationLocked(modNames []string, now time.Time) (domain.CheckModulation, bool) {
	for _, name := range modNames {
		cm, ok := d.checkMods[name]
		if !ok {
			continue
		}
		if cm.CheckPeriod == "" || d.periods == nil || d.periods.IsActive(cm.CheckPeriod, now) {
			return cm, true
		}
	}
	return domain.CheckModulation{}, false
}

// matchesTag reports whether a worker carrying workerTags is allowed to execute
// an item labeled with itemTag, following Shinken poller_tag/reactionner_tag rules:
//   - itemTag == "" or "None" -> matches workers with no tags (or "None" / "Any")
//   - itemTag == "Any" -> matches any worker
//   - otherwise -> matches workers containing the exact tag (case-insensitive) or "Any"
func matchesTag(itemTag string, workerTags []string) bool {
	tag := strings.TrimSpace(itemTag)
	if strings.EqualFold(tag, "any") {
		return true
	}
	untagged := tag == "" || strings.EqualFold(tag, "none")
	if len(workerTags) == 0 {
		return untagged
	}
	for _, wt := range workerTags {
		w := strings.TrimSpace(wt)
		if strings.EqualFold(w, "any") {
			return true
		}
		if untagged && (w == "" || strings.EqualFold(w, "none")) {
			return true
		}
		if !untagged && strings.EqualFold(w, tag) {
			return true
		}
	}
	return false
}

// maybeScheduleOnDemandHostCheckLocked triggers an active host check when one of
// its services reports a problem and the host's last check is older than
// CachedHostCheckHorizon.
func (d *Daemon) maybeScheduleOnDemandHostCheckLocked(hostName string, now time.Time) {
	ps := d.programStatusLocked()
	if !ps.ExecuteHostChecks {
		return
	}
	cfg, okC := d.hostCfg[hostName]
	st, okS := d.hosts[hostName]
	if !okC || !okS || !st.ActiveChecksEnabled || cfg.CheckCommand == "" {
		return
	}
	if st.LastCheck != nil && ps.CachedHostCheckHorizon > 0 && now.Sub(*st.LastCheck) < ps.CachedHostCheckHorizon {
		return
	}
	if st.LastCheck != nil && now.Sub(*st.LastCheck) < 5*time.Second && ps.CachedHostCheckHorizon == 0 {
		return
	}
	key := makeCheckKey(domain.ObjectHost, hostName, "")
	if q, exists := d.queuedKeys[key]; exists && !q.dueAt.After(now) {
		return
	}
	for _, lease := range d.inflight {
		if lease.req.ObjectType == domain.ObjectHost && lease.req.HostName == hostName {
			return
		}
	}
	d.scheduleItemLocked(domain.ObjectHost, hostName, "", cfg.Realm, now, false)
	d.notifyCheckWaitersLocked()
}

func (d *Daemon) enqueueGlobalHostEventHandlerForOutcomeLocked(cfg domain.Host, st *domain.HostStatus, outcome fsm.CheckOutcome, now time.Time, raised *[]*queuedAlert) {
	ps := d.programStatusLocked()
	if !ps.EnableEventHandlers || !st.EventHandlerEnabled || ps.GlobalHostEventHandler == "" {
		return
	}
	isProblem := st.State.IsProblem()
	softProblem := isProblem && st.StateType == domain.StateSoft
	hardProblem := isProblem && st.StateType == domain.StateHard && outcome.HardChange
	recovery := !isProblem && outcome.StateChanged && outcome.PrevState != int(domain.HostPending) && outcome.PrevState != int(domain.HostUp)
	if !softProblem && !hardProblem && !recovery {
		return
	}
	ev := &fsm.EventHandlerEvent{
		CommandSpec: ps.GlobalHostEventHandler,
		ObjectType:  domain.ObjectHost,
		HostName:    cfg.Name,
		State:       st.State.String(),
		StateType:   st.StateType,
		Attempt:     st.Attempt,
		Output:      d.hostOutputLocked(cfg.Name, st),
	}
	d.enqueueHostEventHandlerLocked(cfg, st, ev, now, raised)
}

func (d *Daemon) enqueueGlobalServiceEventHandlerForOutcomeLocked(cfg domain.Service, st *domain.ServiceStatus, outcome fsm.CheckOutcome, now time.Time, raised *[]*queuedAlert) {
	ps := d.programStatusLocked()
	if !ps.EnableEventHandlers || !st.EventHandlerEnabled || ps.GlobalServiceEventHandler == "" {
		return
	}
	isProblem := st.State.IsProblem()
	softProblem := isProblem && st.StateType == domain.StateSoft
	hardProblem := isProblem && st.StateType == domain.StateHard && outcome.HardChange
	recovery := !isProblem && outcome.StateChanged && outcome.PrevState != int(domain.ServicePending) && outcome.PrevState != int(domain.ServiceOK)
	if !softProblem && !hardProblem && !recovery {
		return
	}
	ev := &fsm.EventHandlerEvent{
		CommandSpec: ps.GlobalServiceEventHandler,
		ObjectType:  domain.ObjectService,
		HostName:    cfg.HostName,
		ServiceDesc: cfg.Description,
		State:       st.State.String(),
		StateType:   st.StateType,
		Attempt:     st.Attempt,
		Output:      d.svcOutputLocked(cfg.Key(), st),
	}
	d.enqueueServiceEventHandlerLocked(cfg, st, ev, now, raised)
}

func (d *Daemon) enqueueHostObsessLocked(cfg domain.Host, st *domain.HostStatus, now time.Time, raised *[]*queuedAlert) {
	ps := d.programStatusLocked()
	if !ps.ObsessOverHosts || !cfg.ObsessOver || ps.OCHPCommand == "" {
		return
	}
	ev := &fsm.EventHandlerEvent{
		CommandSpec: ps.OCHPCommand,
		ObjectType:  domain.ObjectHost,
		HostName:    cfg.Name,
		State:       st.State.String(),
		StateType:   st.StateType,
		Attempt:     st.Attempt,
		Output:      d.hostOutputLocked(cfg.Name, st),
	}
	d.enqueueHostEventHandlerLocked(cfg, st, ev, now, raised)
}

func (d *Daemon) enqueueServiceObsessLocked(cfg domain.Service, st *domain.ServiceStatus, now time.Time, raised *[]*queuedAlert) {
	ps := d.programStatusLocked()
	if !ps.ObsessOverServices || !cfg.ObsessOver || ps.OCSPCommand == "" {
		return
	}
	ev := &fsm.EventHandlerEvent{
		CommandSpec: ps.OCSPCommand,
		ObjectType:  domain.ObjectService,
		HostName:    cfg.HostName,
		ServiceDesc: cfg.Description,
		State:       st.State.String(),
		StateType:   st.StateType,
		Attempt:     st.Attempt,
		Output:      d.svcOutputLocked(cfg.Key(), st),
	}
	d.enqueueServiceEventHandlerLocked(cfg, st, ev, now, raised)
}

// checkNotificationTimersLocked re-evaluates HARD problem hosts and services whose
// first_notification_delay or notification_interval reminder has elapsed even
// when no new check result arrived.
func (d *Daemon) checkNotificationTimersLocked(now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert) {
	ps := d.programStatusLocked()
	if !ps.EnableNotifications {
		return
	}
	if !d.lastNotifTimerCheck.IsZero() && now.Sub(d.lastNotifTimerCheck) < time.Second {
		return
	}
	d.lastNotifTimerCheck = now

	for hName := range d.dirtyGraphHosts {
		cfg, okC := d.hostCfg[hName]
		st, okS := d.hosts[hName]
		if !okC || !okS || !st.State.IsProblem() || st.StateType != domain.StateHard || st.Acknowledged || st.InDowntime || st.Flapping || !st.NotificationsEnabled {
			continue
		}
		if until, ok := d.hostNotifDelayUntil[hName]; ok && now.Before(until) {
			continue
		}
		due := false
		if st.NotificationNumber == 0 && cfg.FirstNotifDelay > 0 {
			ref := st.LastHardStateChange
			if ref == nil || ref.IsZero() {
				ref = st.ProblemStartedAt
			}
			if ref != nil && !ref.IsZero() && now.Sub(*ref) >= cfg.FirstNotifDelay {
				due = true
			}
		} else if st.NotificationNumber > 0 && st.LastNotification != nil && !st.LastNotification.IsZero() {
			interval := cfg.NotificationInterval
			if len(d.hostEscs[hName]) > 0 {
				interval = effectiveMinCheckInterval(interval, d.hostEscs[hName], st.NotificationNumber+1, now, d.periods)
			}
			if interval > 0 && now.Sub(*st.LastNotification) >= interval {
				due = true
			}
		}
		if !due {
			continue
		}
		clearOut := false
		if st.Output == "" {
			if c, ok := d.hostOutputs[hName]; ok && !c.IsEmpty() {
				st.Output = c.String()
				clearOut = true
			}
		}
		ctx := d.buildFSMEvalContextLocked(now, nil, nil)
		events := fsm.EvaluateHostNotifications(st, cfg, fsm.CheckOutcome{Now: now}, d.hostEscs[hName], ctx)
		if clearOut {
			st.Output = ""
		}
		if len(events) > 0 {
			for _, ev := range events {
				d.enqueueHostNotificationsLocked(cfg, st, ev, "", "", now, raised)
			}
			*pending = append(*pending, d.prepareHostBrokLocked(st, now))
		}
	}

	for key := range d.dirtyGraphSvcs {
		cfg, okC := d.svcCfg[key]
		st, okS := d.svcs[key]
		if !okC || !okS || !st.State.IsProblem() || st.StateType != domain.StateHard || st.Acknowledged || st.InDowntime || st.Flapping || !st.NotificationsEnabled {
			continue
		}
		if until, ok := d.svcNotifDelayUntil[key]; ok && now.Before(until) {
			continue
		}
		due := false
		if st.NotificationNumber == 0 && cfg.FirstNotifDelay > 0 {
			ref := st.LastHardStateChange
			if ref == nil || ref.IsZero() {
				ref = st.ProblemStartedAt
			}
			if ref != nil && !ref.IsZero() && now.Sub(*ref) >= cfg.FirstNotifDelay {
				due = true
			}
		} else if st.NotificationNumber > 0 && st.LastNotification != nil && !st.LastNotification.IsZero() {
			interval := cfg.NotificationInterval
			if len(d.svcEscs[key]) > 0 {
				interval = effectiveMinSvcEscInterval(interval, d.svcEscs[key], st.NotificationNumber+1, now, d.periods)
			}
			if interval > 0 && now.Sub(*st.LastNotification) >= interval {
				due = true
			}
		}
		if !due {
			continue
		}
		clearOut := false
		if st.Output == "" {
			if c, ok := d.svcOutputs[key]; ok && !c.IsEmpty() {
				st.Output = c.String()
				clearOut = true
			}
		}
		ctx := d.buildFSMEvalContextLocked(now, nil, nil)
		events := fsm.EvaluateServiceNotifications(st, cfg, fsm.CheckOutcome{Now: now}, d.svcEscs[key], ctx)
		if clearOut {
			st.Output = ""
		}
		if len(events) > 0 {
			for _, ev := range events {
				d.enqueueServiceNotificationsLocked(cfg, st, ev, "", "", now, raised)
			}
			*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
		}
	}
}

func effectiveMinCheckInterval(base time.Duration, escs []domain.HostEscalation, notifNum int, now time.Time, periods interface{ IsActive(string, time.Time) bool }) time.Duration {
	best := time.Duration(0)
	matched := false
	for i := range escs {
		e := &escs[i]
		if e.FirstNotification > 0 && notifNum < e.FirstNotification {
			continue
		}
		if e.LastNotification > 0 && notifNum > e.LastNotification {
			continue
		}
		if periods != nil && e.EscalationPeriod != "" && !periods.IsActive(e.EscalationPeriod, now) {
			continue
		}
		matched = true
		if e.NotificationInterval > 0 && (best == 0 || e.NotificationInterval < best) {
			best = e.NotificationInterval
		}
	}
	if matched {
		return best
	}
	return base
}

func effectiveMinSvcEscInterval(base time.Duration, escs []domain.ServiceEscalation, notifNum int, now time.Time, periods interface{ IsActive(string, time.Time) bool }) time.Duration {
	best := time.Duration(0)
	matched := false
	for i := range escs {
		e := &escs[i]
		if e.FirstNotification > 0 && notifNum < e.FirstNotification {
			continue
		}
		if e.LastNotification > 0 && notifNum > e.LastNotification {
			continue
		}
		if periods != nil && e.EscalationPeriod != "" && !periods.IsActive(e.EscalationPeriod, now) {
			continue
		}
		matched = true
		if e.NotificationInterval > 0 && (best == 0 || e.NotificationInterval < best) {
			best = e.NotificationInterval
		}
	}
	if matched {
		return best
	}
	return base
}

func (d *Daemon) emitDowntimeNotificationLocked(dt domain.Downtime, notifType domain.NotificationType, now time.Time, raised *[]*queuedAlert) {
	if !d.programStatusLocked().EnableNotifications {
		return
	}
	if dt.ObjectType == domain.ObjectHost {
		cfg, okC := d.hostCfg[dt.HostName]
		st, okS := d.hosts[dt.HostName]
		if !okC || !okS || !st.NotificationsEnabled {
			return
		}
		if !fsm.OptionAllowed(cfg.NotificationOptions, "s") {
			return
		}
		if d.periods != nil && !d.periods.IsActive(cfg.NotificationPeriod, now) {
			return
		}
		ev := fsm.NotificationEvent{
			Type:   notifType,
			State:  st.State.String(),
			Output: dt.Comment,
		}
		d.enqueueHostNotificationsLocked(cfg, st, ev, dt.Author, dt.Comment, now, raised)
		return
	}
	key := domain.ServiceKey{HostName: dt.HostName, Description: dt.ServiceDesc}
	cfg, okC := d.svcCfg[key]
	st, okS := d.svcs[key]
	if !okC || !okS || !st.NotificationsEnabled {
		return
	}
	if !fsm.OptionAllowed(cfg.NotificationOptions, "s") {
		return
	}
	if d.periods != nil && !d.periods.IsActive(cfg.NotificationPeriod, now) {
		return
	}
	ev := fsm.NotificationEvent{
		Type:   notifType,
		State:  st.State.String(),
		Output: dt.Comment,
	}
	d.enqueueServiceNotificationsLocked(cfg, st, ev, dt.Author, dt.Comment, now, raised)
}

func (d *Daemon) clearAcksOnRecoveryLocked(obj domain.ObjectType, hostName, svcDesc string, now time.Time, pending *[]pendingBrok) {
	k := makeCheckKey(obj, hostName, svcDesc)
	for id := range d.acksByObj[k] {
		a, ok := d.acks[id]
		if !ok {
			d.deleteAckLocked(id)
			continue
		}
		if a.Active {
			a.Active = false
			*pending = append(*pending, pendingBrok{typ: domain.BrokAcknowledgement, ts: now, payload: a})
		}
		// Nagios/Shinken semantics: acknowledgement itself clears on recovery;
		// persistent=1 preserves the comment as a persistent Comment entry.
		if a.Persistent && strings.TrimSpace(a.Comment) != "" {
			c := domain.Comment{
				ID:          uuid.NewString(),
				ObjectType:  a.ObjectType,
				HostName:    a.HostName,
				ServiceDesc: a.ServiceDesc,
				Author:      a.Author,
				Content:     a.Comment,
				Persistent:  true,
				CreatedAt:   now,
			}
			d.comments[c.ID] = c
			*pending = append(*pending, pendingBrok{typ: domain.BrokComment, ts: now, payload: c})
		}
		d.deleteAckLocked(id)
	}
	if obj == domain.ObjectHost {
		if st := d.hosts[hostName]; st != nil {
			st.AckType = 0
			st.AckAuthor = ""
			st.AckComment = ""
		}
	} else {
		if st := d.svcs[domain.ServiceKey{HostName: hostName, Description: svcDesc}]; st != nil {
			st.AckType = 0
			st.AckAuthor = ""
			st.AckComment = ""
		}
	}
}

func (d *Daemon) buildBPPerfdataLocked(deps []bprule.NodeID) (string, []domain.PerfMetric) {
	if len(deps) == 0 {
		return "", nil
	}
	var okCnt, warnCnt, critCnt, unkCnt int
	for _, dep := range deps {
		if dep.IsService() {
			s := d.svcs[domain.ServiceKey{HostName: dep.HostName, Description: dep.ServiceDesc}]
			if s == nil {
				unkCnt++
				continue
			}
			switch s.State {
			case domain.ServiceOK:
				okCnt++
			case domain.ServiceWarning:
				warnCnt++
			case domain.ServiceCritical:
				critCnt++
			default:
				unkCnt++
			}
		} else {
			h := d.hosts[dep.HostName]
			if h == nil {
				unkCnt++
				continue
			}
			switch h.State {
			case domain.HostUp:
				okCnt++
			case domain.HostDown, domain.HostUnreachable:
				critCnt++
			default:
				unkCnt++
			}
		}
	}
	raw := fmt.Sprintf("ok=%d warn=%d crit=%d unk=%d", okCnt, warnCnt, critCnt, unkCnt)
	metrics := []domain.PerfMetric{
		{Label: "ok", Value: float64(okCnt)},
		{Label: "warn", Value: float64(warnCnt)},
		{Label: "crit", Value: float64(critCnt)},
		{Label: "unk", Value: float64(unkCnt)},
	}
	return raw, metrics
}

func (d *Daemon) summaryStatsLocked() *macro.SummaryStats {
	var ss macro.SummaryStats
	for _, h := range d.hosts {
		switch h.State {
		case domain.HostUp:
			ss.TotalHostsUp++
		case domain.HostDown:
			ss.TotalHostsDown++
		case domain.HostUnreachable:
			ss.TotalHostsUnreachable++
		}
	}
	for _, s := range d.svcs {
		switch s.State {
		case domain.ServiceOK:
			ss.TotalServicesOK++
		case domain.ServiceWarning:
			ss.TotalServicesWarning++
		case domain.ServiceCritical:
			ss.TotalServicesCritical++
		case domain.ServiceUnknown:
			ss.TotalServicesUnknown++
		}
	}
	return &ss
}

func (d *Daemon) childHostsLocked(rootHost string) []string {
	if d.depGraph == nil {
		return nil
	}
	// Build reverse parent->children index over owned hosts for BFS propagation.
	children := make(map[string][]string)
	for hName, cfg := range d.hostCfg {
		for _, p := range cfg.Parents {
			children[p] = append(children[p], hName)
		}
	}
	seen := map[string]bool{rootHost: true}
	queue := []string{rootHost}
	var out []string
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, ch := range children[cur] {
			if seen[ch] {
				continue
			}
			seen[ch] = true
			out = append(out, ch)
			queue = append(queue, ch)
		}
	}
	sort.Strings(out)
	return out
}

func (d *Daemon) cmdScheduleAndPropagateHostDowntimeLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert) error {
	if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
		return err
	}
	start, end, winErr := downtimeWindow(cmd, now)
	if winErr != nil {
		return winErr
	}
	fixed := true
	if cmd.Fixed != nil {
		fixed = *cmd.Fixed
	}
	dur := cmd.Duration
	if !fixed && dur <= 0 {
		dur = end.Sub(start)
	}
	parentID := strings.TrimSpace(cmd.TargetID)
	if parentID == "" {
		parentID = uuid.NewString()
	}
	parentActive := fixed && !now.Before(start) && now.Before(end)
	parentDT := domain.Downtime{
		ID:         parentID,
		ObjectType: domain.ObjectHost,
		HostName:   cmd.HostName,
		Author:     cmd.Author,
		Comment:    cmd.Comment,
		StartTime:  start,
		EndTime:    end,
		Fixed:      fixed,
		Duration:   dur,
		TriggerID:  d.downtimeTriggerSeq.Add(1),
		Active:     parentActive,
		CreatedAt:  now,
	}
	if parentActive {
		ts := now
		parentDT.StartedAt = &ts
	}
	d.putDowntimeLocked(parentDT)
	*pending = append(*pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: parentDT})
	if parentActive {
		d.emitDowntimeNotificationLocked(parentDT, domain.NotificationDowntimeStart, now, raised)
	}

	triggered := cmd.Propagate && cmd.TriggerID != ""
	for _, child := range d.childHostsLocked(cmd.HostName) {
		chDT := domain.Downtime{
			ID:         parentID + ":child:" + child,
			ObjectType: domain.ObjectHost,
			HostName:   child,
			Author:     cmd.Author,
			Comment:    cmd.Comment,
			StartTime:  start,
			EndTime:    end,
			Fixed:      fixed && !triggered,
			Duration:   dur,
			TriggerID:  d.downtimeTriggerSeq.Add(1),
			Propagated: true,
			Active:     parentActive && !triggered,
			CreatedAt:  now,
		}
		if triggered {
			chDT.TriggeredBy = parentID
		}
		if chDT.Active {
			ts := now
			chDT.StartedAt = &ts
		}
		d.putDowntimeLocked(chDT)
		*pending = append(*pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: chDT})
		if chDT.Active {
			d.emitDowntimeNotificationLocked(chDT, domain.NotificationDowntimeStart, now, raised)
		}
	}
	d.hasActiveDowntime = true
	d.refreshDowntimesWithAlertsLocked(now, pending, raised)
	return nil
}

func (d *Daemon) putDowntimeLocked(dt domain.Downtime) {
	d.downtimes[dt.ID] = dt
	if dt.TriggerID > 0 {
		if d.downtimeByTriggerID == nil {
			d.downtimeByTriggerID = make(map[int64]string)
		}
		d.downtimeByTriggerID[dt.TriggerID] = dt.ID
	}
	d.noteDowntimesPeakLocked()
}

func (d *Daemon) cmdDelDowntimesFilteredLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert) error {
	hgHosts := make(map[string]bool)
	if cmd.Kind == domain.CmdDelDowntimeByHostgroupName {
		hg := strings.TrimSpace(cmd.HostGroup)
		if hg == "" {
			return fmt.Errorf("host_group is required")
		}
		for _, hName := range d.sortedHosts {
			if cfg, ok := d.hostCfg[hName]; ok && slices.Contains(cfg.HostGroups, hg) {
				hgHosts[hName] = true
			}
		}
	}
	var ids []string
	for id, dt := range d.downtimes {
		if dt.Cancelled {
			continue
		}
		switch cmd.Kind {
		case domain.CmdDelDowntimeByHostName:
			if dt.HostName != cmd.HostName {
				continue
			}
			if cmd.ServiceDesc != "" && dt.ServiceDesc != cmd.ServiceDesc {
				continue
			}
			if cmd.StartTime != nil && !dt.StartTime.Equal(cmd.StartTime.UTC()) {
				continue
			}
			if cmd.Comment != "" && dt.Comment != cmd.Comment {
				continue
			}
		case domain.CmdDelDowntimeByHostgroupName:
			if !hgHosts[dt.HostName] {
				continue
			}
			if cmd.ServiceDesc != "" && dt.ServiceDesc != cmd.ServiceDesc {
				continue
			}
			if cmd.StartTime != nil && !dt.StartTime.Equal(cmd.StartTime.UTC()) {
				continue
			}
			if cmd.Comment != "" && dt.Comment != cmd.Comment {
				continue
			}
		case domain.CmdDelDowntimeByStartTimeComment:
			if cmd.StartTime != nil && !dt.StartTime.Equal(cmd.StartTime.UTC()) {
				continue
			}
			if cmd.Comment != "" && dt.Comment != cmd.Comment {
				continue
			}
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		dt := d.downtimes[id]
		wasActive := dt.Active
		dt.Cancelled = true
		dt.Active = false
		d.downtimes[id] = dt
		*pending = append(*pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: dt})
		if wasActive {
			d.emitDowntimeNotificationLocked(dt, domain.NotificationDowntimeCancelled, now, raised)
		}
	}
	if len(ids) > 0 {
		d.refreshDowntimesWithAlertsLocked(now, pending, raised)
	}
	return nil
}

func (d *Daemon) hostsInGroupLocked(groupName string) []string {
	var out []string
	for _, hName := range d.sortedHosts {
		if cfg, ok := d.hostCfg[hName]; ok && slices.Contains(cfg.HostGroups, groupName) {
			out = append(out, hName)
		}
	}
	return out
}

func (d *Daemon) servicesInGroupLocked(groupName string) []domain.ServiceKey {
	var out []domain.ServiceKey
	for _, hName := range d.sortedHosts {
		for _, desc := range d.hostServices[hName] {
			k := domain.ServiceKey{HostName: hName, Description: desc}
			if cfg, ok := d.svcCfg[k]; ok && slices.Contains(cfg.ServiceGroups, groupName) {
				out = append(out, k)
			}
		}
	}
	return out
}

func (d *Daemon) dispatchExtendedCommandLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok, raised *[]*queuedAlert, outcomes *[]pendingOutcome) (handled bool, err error) {
	ps := d.ensureProgramStatusLocked()
	ps.LastCommandCheck = now

	switch cmd.Kind {
	// Global toggles
	case domain.CmdEnableGlobalNotifications:
		ps.EnableNotifications = true
		return true, nil
	case domain.CmdDisableGlobalNotifications:
		ps.EnableNotifications = false
		return true, nil
	case domain.CmdStartExecutingSvcChecks:
		ps.ExecuteServiceChecks = true
		return true, nil
	case domain.CmdStopExecutingSvcChecks:
		ps.ExecuteServiceChecks = false
		return true, nil
	case domain.CmdStartExecutingHostChecks:
		ps.ExecuteHostChecks = true
		return true, nil
	case domain.CmdStopExecutingHostChecks:
		ps.ExecuteHostChecks = false
		return true, nil
	case domain.CmdStartAcceptingPassiveSvcChecks:
		ps.AcceptPassiveServiceChecks = true
		return true, nil
	case domain.CmdStopAcceptingPassiveSvcChecks:
		ps.AcceptPassiveServiceChecks = false
		return true, nil
	case domain.CmdStartAcceptingPassiveHostChecks:
		ps.AcceptPassiveHostChecks = true
		return true, nil
	case domain.CmdStopAcceptingPassiveHostChecks:
		ps.AcceptPassiveHostChecks = false
		return true, nil
	case domain.CmdEnableGlobalEventHandlers:
		ps.EnableEventHandlers = true
		return true, nil
	case domain.CmdDisableGlobalEventHandlers:
		ps.EnableEventHandlers = false
		return true, nil
	case domain.CmdEnableGlobalFlapDetection:
		ps.EnableFlapDetection = true
		return true, nil
	case domain.CmdDisableGlobalFlapDetection:
		ps.EnableFlapDetection = false
		return true, nil
	case domain.CmdEnablePerformanceData:
		ps.ProcessPerformanceData = true
		return true, nil
	case domain.CmdDisablePerformanceData:
		ps.ProcessPerformanceData = false
		return true, nil
	case domain.CmdEnableHostFreshnessChecks:
		ps.CheckHostFreshness = true
		return true, nil
	case domain.CmdDisableHostFreshnessChecks:
		ps.CheckHostFreshness = false
		return true, nil
	case domain.CmdEnableServiceFreshnessChecks:
		ps.CheckServiceFreshness = true
		return true, nil
	case domain.CmdDisableServiceFreshnessChecks:
		ps.CheckServiceFreshness = false
		return true, nil
	case domain.CmdStartObsessingSvcChecks:
		ps.ObsessOverServices = true
		return true, nil
	case domain.CmdStopObsessingSvcChecks:
		ps.ObsessOverServices = false
		return true, nil
	case domain.CmdStartObsessingHostChecks:
		ps.ObsessOverHosts = true
		return true, nil
	case domain.CmdStopObsessingHostChecks:
		ps.ObsessOverHosts = false
		return true, nil

	// Hostgroup / Servicegroup bulk commands
	case domain.CmdScheduleHostgroupChecks:
		due := now
		if cmd.StartTime != nil && !cmd.StartTime.IsZero() {
			due = cmd.StartTime.UTC()
		}
		for _, hName := range d.hostsInGroupLocked(cmd.HostGroup) {
			if cmd.IncludeServices || cmd.ObjectType == domain.ObjectService {
				for _, desc := range d.hostServices[hName] {
					k := domain.ServiceKey{HostName: hName, Description: desc}
					if cfg, ok := d.svcCfg[k]; ok && cfg.BPRule == "" {
						d.scheduleItemLocked(domain.ObjectService, hName, desc, cfg.Realm, due, cmd.Forced)
						if st := d.svcs[k]; st != nil {
							dCopy := due
							st.NextCheck = &dCopy
							st.UpdatedAt = now
							*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
						}
					}
				}
			} else if cfg, ok := d.hostCfg[hName]; ok {
				d.scheduleItemLocked(domain.ObjectHost, hName, "", cfg.Realm, due, cmd.Forced)
				if st := d.hosts[hName]; st != nil {
					dCopy := due
					st.NextCheck = &dCopy
					st.UpdatedAt = now
					*pending = append(*pending, d.prepareHostBrokLocked(st, now))
				}
			}
		}
		d.notifyCheckWaitersLocked()
		return true, nil

	case domain.CmdEnableHostgroupChecks, domain.CmdDisableHostgroupChecks:
		enabled := cmd.Kind == domain.CmdEnableHostgroupChecks
		for _, hName := range d.hostsInGroupLocked(cmd.HostGroup) {
			if cmd.IncludeServices || cmd.ObjectType == domain.ObjectService {
				for _, desc := range d.hostServices[hName] {
					k := domain.ServiceKey{HostName: hName, Description: desc}
					if st := d.svcs[k]; st != nil {
						st.ActiveChecksEnabled = enabled
						st.UpdatedAt = now
						if enabled && d.svcCfg[k].CheckCommand != "" && d.svcCfg[k].BPRule == "" {
							d.scheduleItemLocked(domain.ObjectService, hName, desc, d.svcCfg[k].Realm, now, false)
						}
						*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
					}
				}
			} else if st := d.hosts[hName]; st != nil {
				st.ActiveChecksEnabled = enabled
				st.UpdatedAt = now
				if enabled && d.hostCfg[hName].CheckCommand != "" {
					d.scheduleItemLocked(domain.ObjectHost, hName, "", d.hostCfg[hName].Realm, now, false)
				}
				*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			}
		}
		if enabled {
			d.notifyCheckWaitersLocked()
		}
		return true, nil

	case domain.CmdEnableHostgroupNotifications, domain.CmdDisableHostgroupNotifications:
		enabled := cmd.Kind == domain.CmdEnableHostgroupNotifications
		for _, hName := range d.hostsInGroupLocked(cmd.HostGroup) {
			if cmd.IncludeServices || cmd.ObjectType == domain.ObjectService {
				for _, desc := range d.hostServices[hName] {
					if st := d.svcs[domain.ServiceKey{HostName: hName, Description: desc}]; st != nil {
						st.NotificationsEnabled = enabled
						st.UpdatedAt = now
						*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
					}
				}
			} else if st := d.hosts[hName]; st != nil {
				st.NotificationsEnabled = enabled
				st.UpdatedAt = now
				*pending = append(*pending, d.prepareHostBrokLocked(st, now))
			}
		}
		return true, nil

	case domain.CmdScheduleServicegroupChecks:
		due := now
		if cmd.StartTime != nil && !cmd.StartTime.IsZero() {
			due = cmd.StartTime.UTC()
		}
		for _, k := range d.servicesInGroupLocked(cmd.ServiceGroup) {
			if cfg, ok := d.svcCfg[k]; ok && cfg.BPRule == "" {
				d.scheduleItemLocked(domain.ObjectService, k.HostName, k.Description, cfg.Realm, due, cmd.Forced)
				if st := d.svcs[k]; st != nil {
					dCopy := due
					st.NextCheck = &dCopy
					st.UpdatedAt = now
					*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
				}
			}
		}
		d.notifyCheckWaitersLocked()
		return true, nil

	case domain.CmdScheduleServicegroupDowntime:
		start, end, winErr := downtimeWindow(cmd, now)
		if winErr != nil {
			return true, winErr
		}
		baseID := strings.TrimSpace(cmd.TargetID)
		if baseID == "" {
			baseID = uuid.NewString()
		}
		active := !now.Before(start) && now.Before(end)
		for _, k := range d.servicesInGroupLocked(cmd.ServiceGroup) {
			dt := domain.Downtime{
				ID:          baseID + ":svc:" + k.HostName + ":" + k.Description,
				ObjectType:  domain.ObjectService,
				HostName:    k.HostName,
				ServiceDesc: k.Description,
				Author:      cmd.Author,
				Comment:     cmd.Comment,
				StartTime:   start,
				EndTime:     end,
				Fixed:       true,
				Active:      active,
				CreatedAt:   now,
			}
			d.putDowntimeLocked(dt)
			*pending = append(*pending, pendingBrok{typ: domain.BrokDowntime, ts: now, payload: dt})
			if active {
				d.emitDowntimeNotificationLocked(dt, domain.NotificationDowntimeStart, now, raised)
			}
		}
		d.hasActiveDowntime = true
		d.refreshDowntimesWithAlertsLocked(now, pending, raised)
		return true, nil

	case domain.CmdEnableServicegroupChecks, domain.CmdDisableServicegroupChecks:
		enabled := cmd.Kind == domain.CmdEnableServicegroupChecks
		for _, k := range d.servicesInGroupLocked(cmd.ServiceGroup) {
			if st := d.svcs[k]; st != nil {
				st.ActiveChecksEnabled = enabled
				st.UpdatedAt = now
				if enabled && d.svcCfg[k].CheckCommand != "" && d.svcCfg[k].BPRule == "" {
					d.scheduleItemLocked(domain.ObjectService, k.HostName, k.Description, d.svcCfg[k].Realm, now, false)
				}
				*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
			}
		}
		if enabled {
			d.notifyCheckWaitersLocked()
		}
		return true, nil

	case domain.CmdEnableServicegroupNotifications, domain.CmdDisableServicegroupNotifications:
		enabled := cmd.Kind == domain.CmdEnableServicegroupNotifications
		for _, k := range d.servicesInGroupLocked(cmd.ServiceGroup) {
			if st := d.svcs[k]; st != nil {
				st.NotificationsEnabled = enabled
				st.UpdatedAt = now
				*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
			}
		}
		return true, nil

	// Propagated & filtered downtimes
	case domain.CmdScheduleAndPropagateHostDowntime:
		return true, d.cmdScheduleAndPropagateHostDowntimeLocked(cmd, now, pending, raised)
	case domain.CmdDelDowntimeByHostName, domain.CmdDelDowntimeByHostgroupName, domain.CmdDelDowntimeByStartTimeComment:
		return true, d.cmdDelDowntimesFilteredLocked(cmd, now, pending, raised)

	// Adaptive monitoring commands
	case domain.CmdChangeRetryCheckInterval:
		return true, d.cmdChangeRetryIntervalLocked(cmd, now, pending)
	case domain.CmdChangeMaxCheckAttempts:
		return true, d.cmdChangeMaxAttemptsLocked(cmd, now, pending)
	case domain.CmdChangeCustomVar:
		return true, d.cmdChangeCustomVarLocked(cmd, now, pending)
	case domain.CmdChangeEventHandler:
		return true, d.cmdChangeEventHandlerLocked(cmd, now, pending)
	case domain.CmdChangeGlobalEventHandler:
		if cmd.ObjectType == domain.ObjectService {
			ps.GlobalServiceEventHandler = strings.TrimSpace(cmd.CommandName)
		} else {
			ps.GlobalHostEventHandler = strings.TrimSpace(cmd.CommandName)
		}
		return true, nil
	case domain.CmdDelayNotification:
		return true, d.cmdDelayNotificationLocked(cmd, now)
	case domain.CmdSetNotificationNumber:
		return true, d.cmdSetNotificationNumberLocked(cmd, now, pending)

	// Lifecycle hooks (invoked outside Daemon.mu by ExecuteCommand)
	case domain.CmdRestartProgram, domain.CmdShutdownProgram:
		return true, nil
	}

	return false, nil
}

func (d *Daemon) cmdChangeRetryIntervalLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok) error {
	cfg, err := d.requireOwnedHostLocked(cmd.HostName)
	if err != nil {
		return err
	}
	sec := cmd.RetryIntervalSec
	if sec <= 0 {
		sec = cmd.IntervalSec
	}
	if cmd.IntervalUnits > 0 {
		sec = cmd.IntervalUnits * float64(max(d.intervalLength, 1))
	}
	if math.IsNaN(sec) || math.IsInf(sec, 0) || sec <= 0 || sec > maxCheckIntervalSec {
		return fmt.Errorf("retry_interval must be between > 0 and %d seconds", maxCheckIntervalSec)
	}
	dur := time.Duration(sec * float64(time.Second))
	if cmd.ObjectType == domain.ObjectHost {
		cfg.RetryInterval = dur
		d.hostCfg[cmd.HostName] = cfg
		st := d.hosts[cmd.HostName]
		st.ModifiedAttributes |= modAttrRetryCheckInterval
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareHostBrokLocked(st, now))
		return nil
	}
	key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
	svcCfg, ok := d.svcCfg[key]
	st, okS := d.svcs[key]
	if !ok || !okS {
		return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
	}
	svcCfg.RetryInterval = dur
	d.svcCfg[key] = svcCfg
	st.ModifiedAttributes |= modAttrRetryCheckInterval
	st.UpdatedAt = now
	*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
	return nil
}

func (d *Daemon) cmdChangeMaxAttemptsLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok) error {
	cfg, err := d.requireOwnedHostLocked(cmd.HostName)
	if err != nil {
		return err
	}
	if cmd.MaxAttempts < 1 || cmd.MaxAttempts > 1000 {
		return fmt.Errorf("max_attempts must be between 1 and 1000")
	}
	if cmd.ObjectType == domain.ObjectHost {
		cfg.MaxCheckAttempts = cmd.MaxAttempts
		d.hostCfg[cmd.HostName] = cfg
		st := d.hosts[cmd.HostName]
		st.MaxAttempts = cmd.MaxAttempts
		st.ModifiedAttributes |= modAttrMaxCheckAttempts
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareHostBrokLocked(st, now))
		return nil
	}
	key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
	svcCfg, ok := d.svcCfg[key]
	st, okS := d.svcs[key]
	if !ok || !okS {
		return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
	}
	svcCfg.MaxCheckAttempts = cmd.MaxAttempts
	d.svcCfg[key] = svcCfg
	st.MaxAttempts = cmd.MaxAttempts
	st.ModifiedAttributes |= modAttrMaxCheckAttempts
	st.UpdatedAt = now
	*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
	return nil
}

func (d *Daemon) cmdChangeCustomVarLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok) error {
	cfg, err := d.requireOwnedHostLocked(cmd.HostName)
	if err != nil {
		return err
	}
	varName := strings.TrimSpace(cmd.VarName)
	if varName == "" {
		return fmt.Errorf("var_name is required")
	}
	if !strings.HasPrefix(varName, "_") {
		varName = "_" + varName
	}
	if cmd.ObjectType == domain.ObjectHost {
		if cfg.CustomVars == nil {
			cfg.CustomVars = make(map[string]string)
		}
		cfg.CustomVars[varName] = cmd.VarValue
		d.hostCfg[cmd.HostName] = cfg
		st := d.hosts[cmd.HostName]
		st.CustomVars = domain.CloneStringMap(cfg.CustomVars)
		st.ModifiedAttributes |= modAttrCustomVariable
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareHostBrokLocked(st, now))
		return nil
	}
	key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
	svcCfg, ok := d.svcCfg[key]
	st, okS := d.svcs[key]
	if !ok || !okS {
		return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
	}
	if svcCfg.CustomVars == nil {
		svcCfg.CustomVars = make(map[string]string)
	}
	svcCfg.CustomVars[varName] = cmd.VarValue
	d.svcCfg[key] = svcCfg
	st.CustomVars = domain.CloneStringMap(svcCfg.CustomVars)
	st.ModifiedAttributes |= modAttrCustomVariable
	st.UpdatedAt = now
	*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
	return nil
}

func (d *Daemon) cmdChangeEventHandlerLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok) error {
	cfg, err := d.requireOwnedHostLocked(cmd.HostName)
	if err != nil {
		return err
	}
	if cmd.ObjectType == domain.ObjectHost {
		cfg.EventHandler = strings.TrimSpace(cmd.CommandName)
		d.hostCfg[cmd.HostName] = cfg
		st := d.hosts[cmd.HostName]
		st.EventHandler = cfg.EventHandler
		st.ModifiedAttributes |= modAttrEventHandlerCommand
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareHostBrokLocked(st, now))
		return nil
	}
	key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
	svcCfg, ok := d.svcCfg[key]
	st, okS := d.svcs[key]
	if !ok || !okS {
		return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
	}
	svcCfg.EventHandler = strings.TrimSpace(cmd.CommandName)
	d.svcCfg[key] = svcCfg
	st.EventHandler = svcCfg.EventHandler
	st.ModifiedAttributes |= modAttrEventHandlerCommand
	st.UpdatedAt = now
	*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
	return nil
}

func (d *Daemon) cmdDelayNotificationLocked(cmd domain.ExternalCommand, now time.Time) error {
	if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
		return err
	}
	until := now
	if cmd.DelayUntil != nil && !cmd.DelayUntil.IsZero() {
		until = cmd.DelayUntil.UTC()
	} else if cmd.EndTime != nil && !cmd.EndTime.IsZero() {
		until = cmd.EndTime.UTC()
	} else if cmd.Duration > 0 {
		until = now.Add(cmd.Duration)
	}
	if cmd.ObjectType == domain.ObjectHost {
		if d.hostNotifDelayUntil == nil {
			d.hostNotifDelayUntil = make(map[string]time.Time)
		}
		d.hostNotifDelayUntil[cmd.HostName] = until
		return nil
	}
	key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
	if _, ok := d.svcCfg[key]; !ok {
		return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
	}
	if d.svcNotifDelayUntil == nil {
		d.svcNotifDelayUntil = make(map[domain.ServiceKey]time.Time)
	}
	d.svcNotifDelayUntil[key] = until
	return nil
}

func (d *Daemon) cmdSetNotificationNumberLocked(cmd domain.ExternalCommand, now time.Time, pending *[]pendingBrok) error {
	if _, err := d.requireOwnedHostLocked(cmd.HostName); err != nil {
		return err
	}
	if cmd.NotifNumber < 0 {
		return fmt.Errorf("notif_number must be >= 0")
	}
	if cmd.ObjectType == domain.ObjectHost {
		st := d.hosts[cmd.HostName]
		st.NotificationNumber = cmd.NotifNumber
		st.UpdatedAt = now
		*pending = append(*pending, d.prepareHostBrokLocked(st, now))
		return nil
	}
	key := domain.ServiceKey{HostName: cmd.HostName, Description: cmd.ServiceDesc}
	st, ok := d.svcs[key]
	if !ok {
		return fmt.Errorf("%w: unknown service %s", ErrNotFound, key.String())
	}
	st.NotificationNumber = cmd.NotifNumber
	st.UpdatedAt = now
	*pending = append(*pending, d.prepareServiceBrokLocked(st, now))
	return nil
}
