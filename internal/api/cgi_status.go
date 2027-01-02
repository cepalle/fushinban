// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"os"
	"slices"
	"strconv"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/nagfmt"
	"github.com/cepalle/fushinban/internal/nagjson"
	"github.com/cepalle/fushinban/internal/store"
)

var (
	cgiPeriodOptions = []string{"starttime", "endtime"}

	cgiHostOptions = slices.Concat(cgiOnHost, cgiOnObject,
		[]string{"hoststatus", "hostnotificationtimeperiod", "hosttimefield"}, cgiPeriodOptions)
	cgiServiceOptions = slices.Concat(cgiOnHost, cgiOnService, cgiOnObject,
		[]string{"hostname", "servicedescription", "hoststatus", "servicestatus", "servicenotificationtimeperiod", "servicetimefield"}, cgiPeriodOptions)
	cgiCommentOptions = slices.Concat(
		[]string{"hostname", "servicedescription", "commenttypes", "entrytypes", "persistence", "expiring", "commenttimefield"}, cgiPeriodOptions)
	cgiDowntimeOptions = slices.Concat(
		[]string{"hostname", "servicedescription", "downtimeobjecttypes", "downtimetypes", "triggered", "triggeredby", "ineffect", "downtimetimefield"},
		cgiPeriodOptions)
)

// statusJSON is statusjson.cgi: the present state.
var statusJSON = &nagiosCGI{name: "statusjson.cgi", queries: map[string]cgiQuery{
	"hostcount":       {"The number of hosts in each state", nil, cgiHostOptions, (*Server).cgiHostCount},
	"hostlist":        {"The hosts and their states", nil, cgiHostOptions, (*Server).cgiHostList},
	"host":            {"The state of a host", []string{"hostname"}, nil, (*Server).cgiHost},
	"servicecount":    {"The number of services in each state", nil, cgiServiceOptions, (*Server).cgiServiceCount},
	"servicelist":     {"The services and their states", nil, cgiServiceOptions, (*Server).cgiServiceList},
	"service":         {"The state of a service", []string{"hostname", "servicedescription"}, nil, (*Server).cgiService},
	"commentcount":    {"The number of comments", nil, cgiCommentOptions, (*Server).cgiCommentCount},
	"commentlist":     {"The comments", nil, cgiCommentOptions, (*Server).cgiCommentList},
	"comment":         {"A comment", []string{"commentid"}, nil, (*Server).cgiComment},
	"downtimecount":   {"The number of downtimes", nil, cgiDowntimeOptions, (*Server).cgiDowntimeCount},
	"downtimelist":    {"The downtimes", nil, cgiDowntimeOptions, (*Server).cgiDowntimeList},
	"downtime":        {"A downtime", []string{"downtimeid"}, nil, (*Server).cgiDowntime},
	"programstatus":   {"What is enabled for the whole installation", nil, nil, (*Server).cgiProgramStatus},
	"performancedata": {"How the checks perform", nil, nil, (*Server).cgiPerformance},
}}

// cgiSettings returns what the configuration says of hosts and services, with what operators
// changed on these hosts. It is nil while the configuration is not known.
func (s *Server) cgiSettings(r *cgiRequest, changedOn ...string) (*nagfmt.State, error) {
	if s.config == nil {
		return nil, nil
	}
	snap, err := s.cgiConfiguration(r)
	if err != nil {
		return nil, err
	}
	state := &nagfmt.State{Catalog: snap.catalog}
	if state.Settings, err = snap.objectSettings(); err != nil {
		return nil, err
	}
	if len(changedOn) > 0 && s.store != nil {
		state.Overrides, err = s.store.ListObjectOverrides(r.Context(), changedOn)
	}
	return state, err
}

// cgiTimeOf returns one of the times of a host or of a service.
func cgiTimeOf(field int, st *domain.ServiceStatus, settings *nagfmt.State, key domain.ServiceKey) *time.Time {
	seen := func(state int) *time.Time {
		if st.StateTimes[state] == 0 {
			return nil
		}
		return new(time.Unix(st.StateTimes[state], 0))
	}
	switch field {
	case cgiLastUpdate:
		return &st.UpdatedAt
	case cgiLastCheck:
		return st.LastCheck
	case cgiNextCheck:
		return st.NextCheck
	case cgiLastStateChange:
		return st.LastStateChange
	case cgiLastHardStateChange:
		return st.LastHardStateChange
	case cgiLastTimeUp, cgiLastTimeOK:
		return seen(int(domain.HostUp))
	case cgiLastTimeDown, cgiLastTimeWarning:
		return seen(int(domain.HostDown))
	case cgiLastTimeUnreachable, cgiLastTimeCritical:
		return seen(int(domain.HostUnreachable))
	case cgiLastTimeUnknown:
		return seen(int(domain.ServiceUnknown))
	case cgiLastNotification:
		return st.LastNotification
	case cgiNextNotification:
		if settings == nil {
			return nil
		}
		if d, known := settings.Of(key); known {
			next, _ := d.NextNotification(st)
			return next
		}
	}
	return nil
}

// cgiHosts returns the hosts that the options select, sorted by name.
func (s *Server) cgiHosts(r *cgiRequest) ([]domain.HostStatus, error) {
	if s.stateStore == nil {
		return nil, errCGINoStore
	}
	statuses, err := r.mask("hoststatus")
	if err != nil {
		return nil, err
	}
	window, err := r.window("hosttimefield")
	if err != nil {
		return nil, err
	}
	chosen, err := s.cgiObjects(r)
	if err != nil {
		return nil, err
	}
	var settings *nagfmt.State
	if window.field == cgiNextNotification {
		if settings, err = s.cgiSettings(r); err != nil {
			return nil, err
		}
	}
	hosts, err := s.stateStore.ListHosts(r.Context(), store.HostFilter{AllowedHosts: r.scope.Hosts(), OmitLongOutput: !r.details})
	if err != nil {
		return nil, err
	}
	hosts = slices.DeleteFunc(hosts, func(h domain.HostStatus) bool {
		return !statuses.has(nagjson.HostStatusCode(h.State)) || !chosen.hasHost(h.Name) ||
			window.field != 0 && !window.has(cgiTimeOf(window.field, h.AsService(), settings, domain.ServiceKey{HostName: h.Name}))
	})
	return redactHostsForRole(hosts, r.role), nil
}

func (s *Server) cgiHostCount(r *cgiRequest) (nagjson.Object, error) {
	hosts, err := s.cgiHosts(r)
	if err != nil {
		return nil, err
	}
	return nagjson.Object{"count": nagjson.CountHosts(hosts)}, nil
}

func (s *Server) cgiHostList(r *cgiRequest) (nagjson.Object, error) {
	hosts, err := s.cgiHosts(r)
	if err != nil {
		return nil, err
	}
	hosts = nagjson.Paged(r.page, hosts)
	list := make(nagjson.Object, len(hosts))
	if !r.details {
		for i := range hosts {
			list[hosts[i].Name] = r.format.HostStatus(hosts[i].State)
		}
		return nagjson.Object{"hostlist": list}, nil
	}
	names := make([]string, len(hosts))
	for i := range hosts {
		names[i] = hosts[i].Name
	}
	settings, err := s.cgiSettings(r, names...)
	if err != nil {
		return nil, err
	}
	for i := range hosts {
		list[hosts[i].Name] = r.format.Host(&hosts[i], settings)
	}
	return nagjson.Object{"hostlist": list}, nil
}

func (s *Server) cgiHost(r *cgiRequest) (nagjson.Object, error) {
	name := r.get("hostname")
	switch {
	case s.stateStore == nil:
		return nil, errCGINoStore
	case !r.scope.AllowsHost(name):
		return nil, errCGIScope
	}
	h, err := s.stateStore.GetHost(r.Context(), name)
	if err != nil {
		return nil, cgiNotFound(err)
	}
	settings, err := s.cgiSettings(r, name)
	if err != nil {
		return nil, err
	}
	visible := redactHostForRole(*h, r.role)
	return nagjson.Object{"host": r.format.Host(&visible, settings)}, nil
}

// cgiServices returns the services that the options select, sorted by host and description.
func (s *Server) cgiServices(r *cgiRequest) ([]domain.ServiceStatus, error) {
	if s.stateStore == nil {
		return nil, errCGINoStore
	}
	var hostStatuses, statuses cgiMask
	if err := r.masks(map[string]*cgiMask{"hoststatus": &hostStatuses, "servicestatus": &statuses}); err != nil {
		return nil, err
	}
	window, err := r.window("servicetimefield")
	if err != nil {
		return nil, err
	}
	chosen, err := s.cgiObjects(r)
	if err != nil {
		return nil, err
	}
	var settings *nagfmt.State
	if window.field == cgiNextNotification {
		if settings, err = s.cgiSettings(r); err != nil {
			return nil, err
		}
	}
	services, err := s.stateStore.ListServices(r.Context(), store.ServiceFilter{
		HostName:     r.get("hostname"),
		AllowedHosts: r.scope.Hosts(), AllowedServices: r.scope.Services(), OmitLongOutput: !r.details,
	})
	if err != nil {
		return nil, err
	}
	onHosts := make(map[string]bool)
	if hostStatuses.given {
		hosts, err := s.stateStore.ListHosts(r.Context(), store.HostFilter{AllowedHosts: r.scope.Hosts(), OmitLongOutput: true})
		if err != nil {
			return nil, err
		}
		for i := range hosts {
			onHosts[hosts[i].Name] = hostStatuses.has(nagjson.HostStatusCode(hosts[i].State))
		}
	}
	services = slices.DeleteFunc(services, func(svc domain.ServiceStatus) bool {
		return !statuses.has(nagjson.ServiceStatusCode(svc.State)) || hostStatuses.given && !onHosts[svc.HostName] ||
			!chosen.hasService(svc.HostName, svc.Description) ||
			window.field != 0 && !window.has(cgiTimeOf(window.field, &svc, settings, svc.Key()))
	})
	return redactServicesForRole(services, r.role), nil
}

func (s *Server) cgiServiceCount(r *cgiRequest) (nagjson.Object, error) {
	services, err := s.cgiServices(r)
	if err != nil {
		return nil, err
	}
	return nagjson.Object{"count": nagjson.CountServices(services)}, nil
}

func (s *Server) cgiServiceList(r *cgiRequest) (nagjson.Object, error) {
	services, err := s.cgiServices(r)
	if err != nil {
		return nil, err
	}
	services = nagjson.Paged(r.page, services)
	var settings *nagfmt.State
	if r.details {
		var names []string // sorted, like the services
		for i := range services {
			names = append(names, services[i].HostName)
		}
		if settings, err = s.cgiSettings(r, slices.Compact(names)...); err != nil {
			return nil, err
		}
	}
	hosts := make(map[string]nagjson.Object)
	for _, svc := range services {
		if hosts[svc.HostName] == nil {
			hosts[svc.HostName] = make(nagjson.Object)
		}
		if r.details {
			hosts[svc.HostName][svc.Description] = r.format.Service(&svc, settings)
		} else {
			hosts[svc.HostName][svc.Description] = r.format.ServiceStatus(svc.State)
		}
	}
	return nagjson.Object{"servicelist": hosts}, nil
}

func (s *Server) cgiService(r *cgiRequest) (nagjson.Object, error) {
	host, description := r.get("hostname"), r.get("servicedescription")
	switch {
	case s.stateStore == nil:
		return nil, errCGINoStore
	case !r.scope.AllowsService(host, description):
		return nil, errCGIScope
	}
	svc, err := s.stateStore.GetService(r.Context(), host, description)
	if err != nil {
		return nil, cgiNotFound(err)
	}
	settings, err := s.cgiSettings(r, host)
	if err != nil {
		return nil, err
	}
	visible := redactServiceForRole(*svc, r.role)
	return nagjson.Object{"service": r.format.Service(&visible, settings)}, nil
}

// cgiComments returns the comments that the options select: those of users, and those of the
// acknowledgements in force.
func (s *Server) cgiComments(r *cgiRequest) ([]nagfmt.Comment, error) {
	if s.opStore == nil {
		return nil, errCGINoStore
	}
	var types, entries, persistence, expiring cgiMask
	if err := r.masks(map[string]*cgiMask{
		"commenttypes": &types, "entrytypes": &entries, "persistence": &persistence, "expiring": &expiring,
	}); err != nil {
		return nil, err
	}
	window, err := r.window("commenttimefield")
	if err != nil {
		return nil, err
	}
	host, description := r.get("hostname"), r.get("servicedescription")
	var state domain.RetentionSnapshot
	comments, err := s.opStore.ListCommentsFiltered(r.Context(), store.CommentFilter{
		HostName:        host,
		ServiceDesc:     description,
		AllowedHosts:    r.scope.Hosts(),
		AllowedServices: r.scope.Services(),
	})
	if err != nil {
		return nil, err
	}
	state.Comments = redactCommentsForRole(commentsInScope(r.scope, comments), r.role)
	acks, err := s.opStore.ListAcknowledgementsFiltered(r.Context(), store.AckFilter{
		HostName:        host,
		ServiceDesc:     description,
		ActiveOnly:      true,
		AllowedHosts:    r.scope.Hosts(),
		AllowedServices: r.scope.Services(),
	})
	if err != nil {
		return nil, err
	}
	state.Acknowledgements = redactAcknowledgementsForRole(slices.DeleteFunc(acks, func(a domain.Acknowledgement) bool {
		return !r.scope.Allows(a.ObjectType, a.HostName, a.ServiceDesc)
	}), r.role)
	return slices.DeleteFunc(nagfmt.CommentsOf(&state), func(c nagfmt.Comment) bool {
		at := c.ExpiresAt
		if window.field == cgiEntryTime {
			at = &c.At
		}
		return !types.has(cgiObjectCode(c.ObjectType, c.ServiceDesc)) || !entries.has(1<<(c.Entry-1)) ||
			!persistence.yes(c.Persistent) || !expiring.yes(c.ExpiresAt != nil) || !window.has(at)
	}), nil
}

func cgiObjectCode(objType domain.ObjectType, description string) int {
	if objType == domain.ObjectService || description != "" {
		return cgiAboutService
	}
	return cgiAboutHost
}

func (s *Server) cgiCommentCount(r *cgiRequest) (nagjson.Object, error) {
	comments, err := s.cgiComments(r)
	if err != nil {
		return nil, err
	}
	return nagjson.Object{"count": len(comments)}, nil
}

func (s *Server) cgiCommentList(r *cgiRequest) (nagjson.Object, error) {
	comments, err := s.cgiComments(r)
	if err != nil {
		return nil, err
	}
	comments = nagjson.Paged(r.page, comments)
	return nagjson.Object{"commentlist": cgiNumbered(r, comments, func(c *nagfmt.Comment) int64 { return c.Number }, r.format.Comment)}, nil
}

func (s *Server) cgiComment(r *cgiRequest) (nagjson.Object, error) {
	comments, err := s.cgiComments(r)
	if err != nil {
		return nil, err
	}
	for i := range comments {
		if c := &comments[i]; domain.Designates(r.get("commentid"), c.ID, c.Number) {
			return nagjson.Object{"comment": r.format.Comment(c)}, nil
		}
	}
	return nil, errCGINotFound
}

// cgiNumbered returns the numbers of the items, or their details by number.
func cgiNumbered[T any](r *cgiRequest, items []T, number func(*T) int64, details func(*T) nagjson.Object) any {
	if !r.details {
		numbers := make([]int64, len(items))
		for i := range items {
			numbers[i] = number(&items[i])
		}
		return numbers
	}
	out := make(nagjson.Object, len(items))
	for i := range items {
		out[strconv.FormatInt(number(&items[i]), 10)] = details(&items[i])
	}
	return out
}

// cgiDowntimes returns the downtimes in force and those to come, and the number each ID stands
// for.
func (s *Server) cgiDowntimes(r *cgiRequest) ([]domain.Downtime, map[string]int64, error) {
	if s.opStore == nil {
		return nil, nil, errCGINoStore
	}
	var types, kinds, triggered, inEffect cgiMask
	if err := r.masks(map[string]*cgiMask{
		"downtimeobjecttypes": &types, "downtimetypes": &kinds, "triggered": &triggered, "ineffect": &inEffect,
	}); err != nil {
		return nil, nil, err
	}
	window, err := r.window("downtimetimefield")
	if err != nil {
		return nil, nil, err
	}
	all, err := s.opStore.ListDowntimes(r.Context(), r.get("hostname"), r.get("servicedescription"), false)
	if err != nil {
		return nil, nil, err
	}
	numbers := make(map[string]int64, len(all))
	for i := range all {
		numbers[all[i].ID] = all[i].Number()
	}
	current := downtimesInScope(r.scope, all)
	trigger := r.get("triggeredby")
	if trigger != "" {
		i := slices.IndexFunc(current, func(d domain.Downtime) bool { return domain.Designates(trigger, d.ID, d.Number()) })
		if i < 0 {
			return nil, nil, cgiNoSuch("downtime", trigger)
		}
		trigger = current[i].ID
	}
	current = slices.DeleteFunc(current, func(d domain.Downtime) bool {
		var at *time.Time
		switch window.field {
		case cgiEntryTime:
			at = &d.CreatedAt
		case cgiStartTime:
			at = &d.StartTime
		case cgiEndTime:
			at = &d.EndTime
		case cgiFlexStart:
			if d.Flexible() {
				at = d.StartedAt
			}
		}
		return d.Cancelled || !d.ExpiresAt().After(r.at) || !window.has(at) ||
			!types.has(cgiObjectCode(d.ObjectType, d.ServiceDesc)) || !kinds.yes(!d.Flexible()) ||
			!triggered.yes(d.TriggeredBy != "") || trigger != "" && d.TriggeredBy != trigger || !inEffect.yes(d.Active)
	})
	return redactDowntimesForRole(current, r.role), numbers, nil
}

func (s *Server) cgiDowntimeCount(r *cgiRequest) (nagjson.Object, error) {
	downtimes, _, err := s.cgiDowntimes(r)
	if err != nil {
		return nil, err
	}
	return nagjson.Object{"count": len(downtimes)}, nil
}

func (s *Server) cgiDowntimeList(r *cgiRequest) (nagjson.Object, error) {
	downtimes, numbers, err := s.cgiDowntimes(r)
	if err != nil {
		return nil, err
	}
	downtimes = nagjson.Paged(r.page, downtimes)
	return nagjson.Object{"downtimelist": cgiNumbered(r, downtimes, (*domain.Downtime).Number, func(d *domain.Downtime) nagjson.Object {
		return r.format.Downtime(d, numbers[d.TriggeredBy])
	})}, nil
}

func (s *Server) cgiDowntime(r *cgiRequest) (nagjson.Object, error) {
	downtimes, numbers, err := s.cgiDowntimes(r)
	if err != nil {
		return nil, err
	}
	for i := range downtimes {
		if d := &downtimes[i]; domain.Designates(r.get("downtimeid"), d.ID, d.Number()) {
			return nagjson.Object{"downtime": r.format.Downtime(d, numbers[d.TriggeredBy])}, nil
		}
	}
	return nil, errCGINotFound
}

func (s *Server) cgiProgramStatus(r *cgiRequest) (nagjson.Object, error) {
	if s.store == nil {
		return nil, errCGINoStore
	}
	var cat *catalog.Catalog
	if s.config != nil {
		snap, err := s.getConfigSnapshot(r.Context())
		if err != nil {
			return nil, err
		}
		cat = snap.catalog
	}
	overrides, err := s.store.ListProgramOverrides(r.Context())
	if err != nil {
		return nil, err
	}
	settings := cat.ProgramSettings(overrides)
	if !isAdminRole(r.role) {
		settings.GlobalHostEventHandler = redactSecretString(settings.GlobalHostEventHandler)
		settings.GlobalServiceEventHandler = redactSecretString(settings.GlobalServiceEventHandler)
	}
	started, version := r.programStart, r.programVersion
	if started.IsZero() && version == "" {
		started, version = s.programIdentity(r.Context())
	}
	status := nagjson.Program(&settings, started, version)
	status["nagios_pid"] = os.Getpid()
	return nagjson.Object{"programstatus": status}, nil
}

const programIdentityTTL = 5 * time.Second

type cachedDaemonInfo struct {
	started time.Time
	version string
	total   int
	healthy int
}

// cachedDaemonSummary loads the small daemons table at most once per
// programIdentityTTL (coalesced via singleflight) so CGI status and
// contact-scoped /api/v1/overview never run fleet-wide GetOverview SQL.
func (s *Server) cachedDaemonSummary(ctx context.Context) cachedDaemonInfo {
	if s.store == nil {
		st, ver := domain.ProgramIdentity(nil)
		return cachedDaemonInfo{started: st, version: ver}
	}
	now := s.nowTime()
	s.programIDMu.RLock()
	if now.Before(s.programIDExp) {
		info := cachedDaemonInfo{
			started: s.programIDStarted,
			version: s.programIDVersion,
			total:   s.programIDTotal,
			healthy: s.programIDHealthy,
		}
		s.programIDMu.RUnlock()
		return info
	}
	s.programIDMu.RUnlock()

	info, err := doSingleflight(ctx, &s.daemonSummarySF, "daemons", func(sfCtx context.Context) (cachedDaemonInfo, error) {
		daemons, dErr := s.store.ListDaemons(sfCtx)
		if dErr != nil {
			return cachedDaemonInfo{}, dErr
		}
		started, version := domain.ProgramIdentity(daemons)
		healthy := 0
		for _, dm := range daemons {
			if dm.Healthy {
				healthy++
			}
		}
		res := cachedDaemonInfo{
			started: started,
			version: version,
			total:   len(daemons),
			healthy: healthy,
		}
		s.programIDMu.Lock()
		s.programIDStarted = res.started
		s.programIDVersion = res.version
		s.programIDTotal = res.total
		s.programIDHealthy = res.healthy
		s.programIDExp = s.nowTime().Add(programIdentityTTL)
		s.programIDMu.Unlock()
		return res, nil
	})
	if err != nil {
		s.logger.Debug("list daemons failed", "err", err)
		st, ver := domain.ProgramIdentity(nil)
		return cachedDaemonInfo{started: st, version: ver}
	}
	return info
}

// programIdentity returns when the installation started, and its version,
// cached briefly to avoid redundant ListDaemons queries on every CGI request.
func (s *Server) programIdentity(ctx context.Context) (started time.Time, version string) {
	info := s.cachedDaemonSummary(ctx)
	return info.started, info.version
}

// cachedDaemonCounts returns the cached total and healthy daemon counts for
// contact-scoped overview requests without querying host_states/service_states.
func (s *Server) cachedDaemonCounts(ctx context.Context) (total, healthy int) {
	info := s.cachedDaemonSummary(ctx)
	return info.total, info.healthy
}

// cgiPerformance tells how the checks within reach perform.
func (s *Server) cgiPerformance(r *cgiRequest) (nagjson.Object, error) {
	if s.stateStore == nil {
		return nil, errCGINoStore
	}
	var (
		hosts    []domain.HostStatus
		services []domain.ServiceStatus
	)
	g, ctx := errgroup.WithContext(r.Context())
	g.Go(func() (err error) {
		hosts, err = s.stateStore.ListHosts(ctx, store.HostFilter{AllowedHosts: r.scope.Hosts(), OmitLongOutput: true})
		return err
	})
	g.Go(func() (err error) {
		services, err = s.stateStore.ListServices(ctx, store.ServiceFilter{
			AllowedHosts: r.scope.Hosts(), AllowedServices: r.scope.Services(), OmitLongOutput: true,
		})
		return err
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}
	started := r.programStart
	if started.IsZero() {
		started, _ = s.programIdentity(r.Context())
	}
	performance := nagjson.Performance(hosts, services, started, r.at)
	// Nagios itself uses the name of the other query.
	return nagjson.Object{"performancedata": performance, "programstatus": performance}, nil
}
