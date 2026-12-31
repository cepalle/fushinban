// SPDX-License-Identifier: AGPL-3.0-or-later

package nagjson

import (
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/nagfmt"
)

// The statuses of statusjson.cgi, in the order of the states of the domain.
var (
	hostStatuses    = names{{"up", 2}, {"down", 4}, {"unreachable", 8}, {"pending", 1}}
	serviceStatuses = names{{"ok", 2}, {"warning", 4}, {"critical", 16}, {"unknown", 8}, {"pending", 1}}

	hostStates       = names{{"up", 0}, {"down", 1}, {"unreachable", 2}}
	serviceStates    = names{{"ok", 0}, {"warning", 1}, {"critical", 2}, {"unknown", 3}}
	stateTypes       = names{{"soft", 0}, {"hard", 1}}
	checkTypes       = names{{"active", 0}, {"passive", 1}}
	acknowledgements = names{{"none", 0}, {"normal", 1}, {"sticky", 2}}
	commentTypes     = names{{"host", 1}, {"service", 2}}
	entryTypes       = names{{"user", 1}, {"downtime", 2}, {"flapping", 3}, {"acknowledgement", 4}}
	downtimeTypes    = names{{"service", 1}, {"host", 2}, {"any", 3}}
)

func statusOf(state int, of names) (name string, code int) {
	if state < 0 || state >= len(of) {
		state = len(of) - 1 // pending
	}
	return of[state].name, of[state].value
}

// HostStatusCode returns the number of the status of a host.
func HostStatusCode(s domain.HostState) int {
	_, code := statusOf(int(s), hostStatuses)
	return code
}

// ServiceStatusCode returns the number of the status of a service.
func ServiceStatusCode(s domain.ServiceState) int {
	_, code := statusOf(int(s), serviceStatuses)
	return code
}

// HostStatus returns the status of a host.
func (f Format) HostStatus(s domain.HostState) any { return f.enum(HostStatusCode(s), hostStatuses) }

// ServiceStatus returns the status of a service.
func (f Format) ServiceStatus(s domain.ServiceState) any {
	return f.enum(ServiceStatusCode(s), serviceStatuses)
}

// CountHosts returns the number of hosts in each status.
func CountHosts(hosts []domain.HostStatus) map[string]int {
	counts := make(map[string]int, len(hostStatuses))
	for _, status := range hostStatuses {
		counts[status.name] = 0
	}
	for i := range hosts {
		name, _ := statusOf(int(hosts[i].State), hostStatuses)
		counts[name]++
	}
	return counts
}

// CountServices returns the number of services in each status.
func CountServices(services []domain.ServiceStatus) map[string]int {
	counts := make(map[string]int, len(serviceStatuses))
	for _, status := range serviceStatuses {
		counts[status.name] = 0
	}
	for i := range services {
		name, _ := statusOf(int(services[i].State), serviceStatuses)
		counts[name]++
	}
	return counts
}

// Host returns the state of a host. settings adds what the configuration says of it, unless it is
// nil.
func (f Format) Host(h *domain.HostStatus, settings *nagfmt.State) Object {
	o := f.checked(h.AsService(), domain.ServiceKey{HostName: h.Name}, settings, hostStates)
	o["name"] = h.Name
	o["status"] = f.HostStatus(h.State)
	return o
}

// Service returns the state of a service. settings adds what the configuration says of it, unless
// it is nil.
func (f Format) Service(s *domain.ServiceStatus, settings *nagfmt.State) Object {
	o := f.checked(s, s.Key(), settings, serviceStates)
	o["host_name"] = s.HostName
	o["description"] = s.Description
	o["status"] = f.ServiceStatus(s.State)
	return o
}

// checked returns the fields that hosts and services share.
func (f Format) checked(s *domain.ServiceStatus, key domain.ServiceKey, settings *nagfmt.State, states names) Object {
	lastHardState := int(s.LastHardState)
	if s.LastHardState == domain.ServicePending {
		lastHardState = 0
	}
	ack := s.AckType
	if ack == 0 && s.Acknowledged {
		ack = 1
	}
	o := Object{
		"check_options":                 f.mask(0, nil), // those of a check that is forced are not kept
		"plugin_output":                 s.Output,
		"long_plugin_output":            s.LongOutput,
		"perf_data":                     s.PerfdataRaw,
		"last_update":                   Time(&s.UpdatedAt),
		"has_been_checked":              s.LastCheck != nil && !s.LastCheck.IsZero(),
		"should_be_scheduled":           s.ActiveChecksEnabled && s.NextCheck != nil,
		"current_attempt":               s.Attempt,
		"max_attempts":                  s.MaxAttempts,
		"last_check":                    Time(s.LastCheck),
		"next_check":                    Time(s.NextCheck),
		"check_type":                    f.enum(s.CheckType, checkTypes),
		"last_state_change":             Time(s.LastStateChange),
		"last_hard_state_change":        Time(s.LastHardStateChange),
		"last_hard_state":               f.enum(lastHardState, states),
		"state_type":                    f.enum(int(s.StateType), stateTypes),
		"last_notification":             Time(s.LastNotification),
		"notifications_enabled":         s.NotificationsEnabled,
		"problem_has_been_acknowledged": s.Acknowledged,
		"acknowledgement_type":          f.enum(ack, acknowledgements),
		"current_notification_number":   s.NotificationNumber,
		"accept_passive_checks":         s.PassiveChecksEnabled,
		"event_handler_enabled":         s.EventHandlerEnabled,
		"checks_enabled":                s.ActiveChecksEnabled,
		"is_flapping":                   s.Flapping,
		"percent_state_change":          s.PercentStateChange,
		"latency":                       s.LatencyMs / 1000,
		"execution_time":                s.ExecutionTimeMs / 1000,
		"scheduled_downtime_depth":      s.DowntimeDepth,
	}
	const milliseconds = 1000
	for _, state := range states {
		o["last_time_"+state.name] = s.StateTimes[state.value] * milliseconds
	}
	if settings == nil {
		return o
	}
	if d, known := settings.Of(key); known {
		next, never := d.NextNotification(s)
		o["next_notification"], o["no_more_notifications"] = Time(next), never
		o["flap_detection_enabled"], o["process_performance_data"], o["obsess"] = d.FlapDetection, d.PerfData, d.Obsess
	}
	return o
}

// Comment returns a comment.
func (f Format) Comment(c *nagfmt.Comment) Object {
	o := Object{
		"comment_id":   c.Number,
		"comment_type": f.enum(1, commentTypes),
		"entry_type":   f.enum(int(c.Entry), entryTypes),
		"source":       c.Source(),
		"persistent":   c.Persistent,
		"entry_time":   Time(&c.At),
		"expires":      c.ExpiresAt != nil,
		"expire_time":  Time(c.ExpiresAt),
		"host_name":    c.HostName,
		"author":       c.Author,
		"comment_data": c.Text,
	}
	if isService(c.ObjectType, c.ServiceDesc) {
		o["comment_type"] = f.enum(2, commentTypes)
		o["service_description"] = c.ServiceDesc
	}
	return o
}

// Downtime returns a downtime. triggeredBy is the number of the downtime that starts it, or 0.
func (f Format) Downtime(d *domain.Downtime, triggeredBy int64) Object {
	length := d.Duration
	var flexStart *time.Time
	if d.Flexible() {
		flexStart = d.StartedAt
	} else if length <= 0 {
		length = d.EndTime.Sub(d.StartTime)
	}
	o := Object{
		"downtime_id":         d.Number(),
		"type":                f.enum(2, downtimeTypes),
		"host_name":           d.HostName,
		"entry_time":          Time(&d.CreatedAt),
		"start_time":          Time(&d.StartTime),
		"flex_downtime_start": Time(flexStart),
		"end_time":            Time(&d.EndTime),
		"fixed":               !d.Flexible(),
		"triggered_by":        triggeredBy,
		"duration":            int64(length / time.Second),
		"is_in_effect":        d.Active,
		"author":              d.Author,
		"comment":             d.Comment,
	}
	if isService(d.ObjectType, d.ServiceDesc) {
		o["type"] = f.enum(1, downtimeTypes)
		o["service_description"] = d.ServiceDesc
	}
	return o
}

func isService(t domain.ObjectType, description string) bool {
	return t == domain.ObjectService || description != ""
}

// Program returns what is enabled for the whole installation.
func Program(ps *domain.ProgramSettings, started time.Time, version string) Object {
	return Object{
		"version":                       version,
		"daemon_mode":                   true,
		"program_start":                 Time(&started),
		"enable_notifications":          ps.Notifications,
		"execute_service_checks":        ps.ExecuteServiceChecks,
		"accept_passive_service_checks": ps.AcceptPassiveServiceChecks,
		"execute_host_checks":           ps.ExecuteHostChecks,
		"accept_passive_host_checks":    ps.AcceptPassiveHostChecks,
		"enable_event_handlers":         ps.EventHandlers,
		"obsess_over_services":          ps.ObsessOverServices,
		"obsess_over_hosts":             ps.ObsessOverHosts,
		"check_service_freshness":       ps.CheckServiceFreshness,
		"check_host_freshness":          ps.CheckHostFreshness,
		"enable_flap_detection":         ps.FlapDetection,
		"process_performance_data":      ps.PerformanceData,
		"global_host_event_handler":     ps.GlobalHostEventHandler,
		"global_service_event_handler":  ps.GlobalServiceEventHandler,
	}
}

// Performance tells how many checks ran lately and how long they took.
func Performance(hosts []domain.HostStatus, services []domain.ServiceStatus, started, now time.Time) Object {
	var hostChecks, serviceChecks checkLoad
	for i := range hosts {
		hostChecks.add(hosts[i].AsService(), started, now)
	}
	for i := range services {
		serviceChecks.add(&services[i], started, now)
	}
	return Object{"host_checks": hostChecks.object(), "service_checks": serviceChecks.object()}
}

type checkLoad struct {
	active, passive struct {
		oneMin, fiveMin, quarter, hour, start int

		execution, latency, change spread
	}
}

func (l *checkLoad) add(s *domain.ServiceStatus, started, now time.Time) {
	kind := &l.active
	if s.CheckType == 1 {
		kind = &l.passive
	}
	kind.execution.add(s.ExecutionTimeMs / 1000)
	kind.latency.add(s.LatencyMs / 1000)
	kind.change.add(s.PercentStateChange)
	if s.LastCheck == nil || s.LastCheck.IsZero() {
		return
	}
	age := now.Sub(*s.LastCheck)
	for _, period := range []struct {
		count *int
		since time.Duration
	}{
		{&kind.oneMin, time.Minute}, {&kind.fiveMin, 5 * time.Minute}, {&kind.quarter, 15 * time.Minute},
		{&kind.hour, time.Hour}, {&kind.start, now.Sub(started)},
	} {
		if age <= period.since {
			*period.count++
		}
	}
}

func (l *checkLoad) object() Object {
	a, p := &l.active, &l.passive
	return Object{
		"active": Object{
			"checks": Object{"1min": a.oneMin, "5min": a.fiveMin, "15min": a.quarter, "1hour": a.hour, "start": a.start},
			"metrics": Object{
				"check_execution_time": a.execution.object(),
				"check_latency":        a.latency.object(),
				"percent_state_change": a.change.object(),
			},
		},
		"passive": Object{
			"checks":  Object{"1min": p.oneMin, "5min": p.fiveMin, "15min": p.quarter, "1hour": p.hour, "start": p.start},
			"metrics": Object{"percent_state_change": p.change.object()},
		},
	}
}

type spread struct {
	count            int
	least, most, sum float64
}

func (s *spread) add(v float64) {
	if s.count == 0 {
		s.least, s.most = v, v
	}
	s.count++
	s.sum += v
	s.least, s.most = min(s.least, v), max(s.most, v)
}

func (s *spread) object() Object {
	return Object{"min": s.least, "max": s.most, "average": s.sum / float64(max(s.count, 1))}
}
