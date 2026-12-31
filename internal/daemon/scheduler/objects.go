// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// checkKey designates a host or a service.
type checkKey struct {
	objectType domain.ObjectType
	hostName   string
	svcDesc    string
}

func makeCheckKey(obj domain.ObjectType, hostName, svcDesc string) checkKey {
	return checkKey{objectType: obj, hostName: hostName, svcDesc: svcDesc}
}

func hostCheckKey(name string) checkKey {
	return checkKey{objectType: domain.ObjectHost, hostName: name}
}

func serviceCheckKey(k domain.ServiceKey) checkKey {
	return checkKey{objectType: domain.ObjectService, hostName: k.HostName, svcDesc: k.Description}
}

func (k checkKey) isHost() bool { return k.objectType == domain.ObjectHost }

func (k checkKey) service() domain.ServiceKey {
	return domain.ServiceKey{HostName: k.hostName, Description: k.svcDesc}
}

func (k checkKey) String() string {
	if k.isHost() {
		return "host " + k.hostName
	}
	return "service " + k.service().String()
}

// objectConfig is the part of the configuration that hosts and services have in common, with
// the changes made by operators.
type objectConfig struct {
	realm               string
	route               workRoute
	command             string // "" when no Poller runs anything: passive objects and business rules
	businessRule        bool
	ruleOptions         *domain.BusinessRuleOptions
	snapshot            *domain.Snapshot
	maintenanceCheck    *domain.MaintenanceCheck
	maintenancePeriod   string
	interval            time.Duration
	retryInterval       time.Duration
	checkTimeout        time.Duration
	checkPeriod         string
	maxAttempts         int
	checkModulations    []string
	resultModulations   []string
	biModulations       []string
	triggers            []string
	businessImpact      domain.BusinessImpact
	handlerCommand      string
	handlerPeriod       string
	contacts            []string
	contactGroups       []string
	importance          int
	notificationPeriod  string
	notificationOptions []string
	stalkingOptions     []string
	processPerfdata     *bool
	obsess              bool
	flapDetection       bool
	notifications       bool
	activeChecks        bool
	passiveChecks       bool
	eventHandler        bool
}

func (d *Daemon) configLocked(key checkKey) (objectConfig, bool) {
	if key.isHost() {
		h, ok := d.hostCfg[key.hostName]
		c := objectConfig{
			realm:               h.Realm,
			route:               newWorkRoute(h.Realm, h.PollerTag),
			command:             h.CheckCommand,
			businessRule:        h.BPRule != "",
			ruleOptions:         h.BusinessRuleOptions,
			snapshot:            h.Snapshot,
			maintenanceCheck:    h.MaintenanceCheck,
			maintenancePeriod:   h.MaintenancePeriod,
			interval:            h.CheckInterval,
			retryInterval:       h.RetryInterval,
			checkTimeout:        h.CheckTimeout,
			checkPeriod:         h.CheckPeriod,
			checkModulations:    h.CheckModulations,
			maxAttempts:         h.MaxCheckAttempts,
			resultModulations:   h.ResultModulations,
			biModulations:       h.BIModulations,
			handlerCommand:      h.EventHandler,
			handlerPeriod:       h.EventHandlerPeriod,
			triggers:            h.Triggers,
			businessImpact:      h.BusinessImpact,
			contacts:            h.Contacts,
			contactGroups:       h.ContactGroups,
			importance:          h.Importance,
			notificationPeriod:  h.NotificationPeriod,
			notificationOptions: h.NotificationOptions,
			stalkingOptions:     h.StalkingOptions,
			processPerfdata:     h.ProcessPerformanceData,
			obsess:              h.ObsessOver,
			flapDetection:       h.FlapDetectionEnabled,
			notifications:       h.NotificationsEnabled,
			activeChecks:        h.ActiveChecksEnabled,
			passiveChecks:       h.PassiveChecksEnabled,
			eventHandler:        h.EventHandlerEnabled,
		}
		if c.businessRule {
			c.command = ""
		}
		return c, ok
	}
	s, ok := d.svcCfg[key.service()]
	c := objectConfig{
		realm:               s.Realm,
		route:               newWorkRoute(s.Realm, s.PollerTag),
		command:             s.CheckCommand,
		businessRule:        s.BPRule != "",
		ruleOptions:         s.BusinessRuleOptions,
		snapshot:            s.Snapshot,
		maintenanceCheck:    s.MaintenanceCheck,
		maintenancePeriod:   s.MaintenancePeriod,
		interval:            s.CheckInterval,
		retryInterval:       s.RetryInterval,
		checkTimeout:        s.CheckTimeout,
		checkPeriod:         s.CheckPeriod,
		checkModulations:    s.CheckModulations,
		maxAttempts:         s.MaxCheckAttempts,
		resultModulations:   s.ResultModulations,
		biModulations:       s.BIModulations,
		handlerCommand:      s.EventHandler,
		handlerPeriod:       s.EventHandlerPeriod,
		triggers:            s.Triggers,
		businessImpact:      s.BusinessImpact,
		contacts:            s.Contacts,
		contactGroups:       s.ContactGroups,
		importance:          s.Importance,
		notificationPeriod:  s.NotificationPeriod,
		notificationOptions: s.NotificationOptions,
		stalkingOptions:     s.StalkingOptions,
		processPerfdata:     s.ProcessPerformanceData,
		obsess:              s.ObsessOver,
		flapDetection:       s.FlapDetectionEnabled,
		notifications:       s.NotificationsEnabled,
		activeChecks:        s.ActiveChecksEnabled,
		passiveChecks:       s.PassiveChecksEnabled,
		eventHandler:        s.EventHandlerEnabled,
	}
	if c.businessRule {
		c.command = ""
	}
	return c, ok
}

// liveStatus gives access to the fields that hosts and services have in common. Exactly one of
// host and svc is set. Plain fields are as of the call to statusLocked.
type liveStatus struct {
	host *domain.HostStatus
	svc  *domain.ServiceStatus

	state               string
	code                int
	pending             bool // never checked
	problem             bool
	soft                bool
	impactOnly          bool // suppressed: the root cause is elsewhere
	rootProblem         bool
	businessImpact      domain.BusinessImpact
	attempt             int
	lastCheck           *time.Time
	lastHardStateChange *time.Time

	output             *string
	activeChecks       *bool
	passiveChecks      *bool
	notifications      *bool
	eventHandler       *bool
	flapping           *bool
	percentStateChange *float64
	stateHistory       *[]int
	acknowledged       *bool
	ackType            *int
	ackAuthor          *string
	ackComment         *string
	inDowntime         *bool
	downtimeDepth      *int
	notificationNumber *int
	notificationID     *uint64
	lastNotification   **time.Time
	problemStartedAt   **time.Time
	modifiedAttributes *uint64
	activeModulations  *[]string
	checkType          *int
	checkSource        *string
	nextCheck          **time.Time
	eventID            *uint64
	lastEventID        *uint64
	problemID          *uint64
	lastProblemID      *uint64
}

func (d *Daemon) statusLocked(key checkKey) (liveStatus, bool) {
	if key.isHost() {
		if h := d.hosts[key.hostName]; h != nil {
			return hostLiveStatus(h), true
		}
		return liveStatus{}, false
	}
	if s := d.svcs[key.service()]; s != nil {
		return serviceLiveStatus(s), true
	}
	return liveStatus{}, false
}

func hostLiveStatus(h *domain.HostStatus) liveStatus {
	return liveStatus{
		host:                h,
		state:               h.State.String(),
		code:                int(h.State),
		problem:             h.State.IsProblem(),
		soft:                h.StateType == domain.StateSoft,
		impactOnly:          h.IsImpact && !h.IsProblem,
		rootProblem:         h.State.IsProblem() && h.IsProblem && !h.IsImpact,
		businessImpact:      impactOf(h.BusinessImpact, h.EffectiveBusinessImpact, h.Impacts),
		attempt:             h.Attempt,
		pending:             h.State == domain.HostPending,
		lastCheck:           h.LastCheck,
		lastHardStateChange: h.LastHardStateChange,
		output:              &h.Output,
		activeChecks:        &h.ActiveChecksEnabled,
		passiveChecks:       &h.PassiveChecksEnabled,
		notifications:       &h.NotificationsEnabled,
		eventHandler:        &h.EventHandlerEnabled,
		flapping:            &h.Flapping,
		percentStateChange:  &h.PercentStateChange,
		stateHistory:        &h.StateHistory,
		acknowledged:        &h.Acknowledged,
		ackType:             &h.AckType,
		ackAuthor:           &h.AckAuthor,
		ackComment:          &h.AckComment,
		inDowntime:          &h.InDowntime,
		downtimeDepth:       &h.DowntimeDepth,
		notificationNumber:  &h.NotificationNumber,
		notificationID:      &h.NotificationID,
		lastNotification:    &h.LastNotification,
		problemStartedAt:    &h.ProblemStartedAt,
		modifiedAttributes:  &h.ModifiedAttributes,
		activeModulations:   &h.ActiveModulations,
		checkType:           &h.CheckType,
		checkSource:         &h.CheckSource,
		nextCheck:           &h.NextCheck,
		eventID:             &h.EventID,
		lastEventID:         &h.LastEventID,
		problemID:           &h.ProblemID,
		lastProblemID:       &h.LastProblemID,
	}
}

func serviceLiveStatus(s *domain.ServiceStatus) liveStatus {
	return liveStatus{
		svc:                 s,
		state:               s.State.String(),
		code:                int(s.State),
		problem:             s.State.IsProblem(),
		soft:                s.StateType == domain.StateSoft,
		impactOnly:          s.IsImpact && !s.IsProblem,
		rootProblem:         s.State.IsProblem() && s.IsProblem && !s.IsImpact,
		businessImpact:      impactOf(s.BusinessImpact, s.EffectiveBusinessImpact, s.Impacts),
		attempt:             s.Attempt,
		pending:             s.State == domain.ServicePending,
		lastCheck:           s.LastCheck,
		lastHardStateChange: s.LastHardStateChange,
		output:              &s.Output,
		activeChecks:        &s.ActiveChecksEnabled,
		passiveChecks:       &s.PassiveChecksEnabled,
		notifications:       &s.NotificationsEnabled,
		eventHandler:        &s.EventHandlerEnabled,
		flapping:            &s.Flapping,
		percentStateChange:  &s.PercentStateChange,
		stateHistory:        &s.StateHistory,
		acknowledged:        &s.Acknowledged,
		ackType:             &s.AckType,
		ackAuthor:           &s.AckAuthor,
		ackComment:          &s.AckComment,
		inDowntime:          &s.InDowntime,
		downtimeDepth:       &s.DowntimeDepth,
		notificationNumber:  &s.NotificationNumber,
		notificationID:      &s.NotificationID,
		lastNotification:    &s.LastNotification,
		problemStartedAt:    &s.ProblemStartedAt,
		modifiedAttributes:  &s.ModifiedAttributes,
		activeModulations:   &s.ActiveModulations,
		checkType:           &s.CheckType,
		checkSource:         &s.CheckSource,
		nextCheck:           &s.NextCheck,
		eventID:             &s.EventID,
		lastEventID:         &s.LastEventID,
		problemID:           &s.ProblemID,
		lastProblemID:       &s.LastProblemID,
	}
}

// stateType tells whether the state is certain.
func (st *liveStatus) stateType() domain.StateType {
	if st.soft {
		return domain.StateSoft
	}
	return domain.StateHard
}

func (st *liveStatus) stateAttempt() (*domain.StateType, *int) {
	if st.host != nil {
		return &st.host.StateType, &st.host.Attempt
	}
	return &st.svc.StateType, &st.svc.Attempt
}

func (st *liveStatus) perfdata() string {
	if st.host != nil {
		return st.host.PerfdataRaw
	}
	return st.svc.PerfdataRaw
}

// flags returns the on/off flags in the order of objectFlags.
func (st *liveStatus) flags() [4]*bool {
	return [4]*bool{st.notifications, st.activeChecks, st.passiveChecks, st.eventHandler}
}

// sourceProblems names the causes of the state of the object.
func (st *liveStatus) sourceProblems() []string {
	if st.host != nil {
		return st.host.SourceProblems
	}
	return st.svc.SourceProblems
}

// impactOf returns the business impact that counts for an object: its own one, or the one it
// gets from what depends on it.
func impactOf[T any](own, effective domain.BusinessImpact, impacts []T) domain.BusinessImpact {
	if len(impacts) == 0 || own > effective {
		return own
	}
	return effective
}

// hasProblemLocked reports whether the object is in a problem state.
func (d *Daemon) hasProblemLocked(key checkKey) bool {
	st, ok := d.statusLocked(key)
	return ok && st.problem
}

// outputLocked returns the short plugin output of the object.
func (d *Daemon) outputLocked(key checkKey) string {
	if key.isHost() {
		return d.hostOutputLocked(key.hostName, d.hosts[key.hostName])
	}
	return d.svcOutputLocked(key.service(), d.svcs[key.service()])
}

// publishStatusLocked tells the Brokers the current status of the object. Whatever changes a
// status ends with it.
func (d *Daemon) publishStatusLocked(key checkKey, fx *effects) {
	st, ok := d.statusLocked(key)
	if !ok {
		return
	}
	d.countStateLocked(key, &st)
	if st.host != nil {
		st.host.UpdatedAt = fx.now
		fx.pending = append(fx.pending, d.prepareHostBrokLocked(st.host, fx.now))
		return
	}
	st.svc.UpdatedAt = fx.now
	fx.pending = append(fx.pending, d.prepareServiceBrokLocked(st.svc, fx.now))
}

// objectsLocked lists every host and service of this Scheduler.
func (d *Daemon) objectsLocked() []checkKey {
	keys := make([]checkKey, 0, len(d.hosts)+len(d.svcs))
	for name := range d.hosts {
		keys = append(keys, hostCheckKey(name))
	}
	for k := range d.svcs {
		keys = append(keys, serviceCheckKey(k))
	}
	return keys
}
