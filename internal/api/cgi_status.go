// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"slices"
	"strconv"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/nagjson"
	"github.com/cepalle/shinken-go/internal/store"
)

var (
	cgiHostOptions     = []string{"hostgroup", "hoststatus", "parenthost"}
	cgiServiceOptions  = []string{"hostname", "servicegroup", "servicedescription", "servicestatus"}
	cgiDowntimeOptions = []string{"hostname", "servicedescription", "ineffect"}
)

// statusJSON is statusjson.cgi: the present state.
var statusJSON = &nagiosCGI{name: "statusjson.cgi", queries: map[string]cgiQuery{
	"hostcount":       {cgiHostOptions, (*Server).cgiHostCount},
	"hostlist":        {cgiHostOptions, (*Server).cgiHostList},
	"host":            {[]string{"hostname"}, (*Server).cgiHost},
	"servicecount":    {cgiServiceOptions, (*Server).cgiServiceCount},
	"servicelist":     {cgiServiceOptions, (*Server).cgiServiceList},
	"service":         {[]string{"hostname", "servicedescription"}, (*Server).cgiService},
	"commentcount":    {[]string{"hostname", "servicedescription"}, (*Server).cgiCommentCount},
	"commentlist":     {[]string{"hostname", "servicedescription"}, (*Server).cgiCommentList},
	"comment":         {[]string{"commentid"}, (*Server).cgiComment},
	"downtimecount":   {cgiDowntimeOptions, (*Server).cgiDowntimeCount},
	"downtimelist":    {cgiDowntimeOptions, (*Server).cgiDowntimeList},
	"downtime":        {[]string{"downtimeid"}, (*Server).cgiDowntime},
	"programstatus":   {nil, (*Server).cgiProgramStatus},
	"performancedata": {nil, (*Server).cgiPerformance},
}}

func (s *Server) cgiHosts(r *cgiRequest) ([]domain.HostStatus, error) {
	if s.stateStore == nil {
		return nil, errCGINoStore
	}
	states, err := cgiChoices(r, "hoststatus", map[string]domain.HostState{
		"up": domain.HostUp, "down": domain.HostDown, "unreachable": domain.HostUnreachable, "pending": domain.HostPending,
	})
	if err != nil {
		return nil, err
	}
	hosts, err := s.stateStore.ListHosts(r.Context(), store.HostFilter{
		HostGroup: r.get("hostgroup"), AllowedHosts: r.scope.Hosts(), OmitLongOutput: !r.details,
	})
	if err != nil {
		return nil, err
	}
	parent := r.get("parenthost")
	hosts = slices.DeleteFunc(hosts, func(h domain.HostStatus) bool {
		switch {
		case states != nil && !slices.Contains(states, h.State):
			return true
		case parent == "none": // reachable directly
			return len(h.Parents) > 0
		default:
			return parent != "" && !slices.Contains(h.Parents, parent)
		}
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
	list := make(nagjson.Object)
	for _, h := range nagjson.Paged(r.page, hosts) {
		if r.details {
			list[h.Name] = r.format.Host(&h)
		} else {
			list[h.Name] = r.format.HostStatus(h.State)
		}
	}
	return nagjson.Object{"hostlist": list}, nil
}

func (s *Server) cgiHost(r *cgiRequest) (nagjson.Object, error) {
	name, err := r.need("hostname")
	switch {
	case err != nil:
		return nil, err
	case s.stateStore == nil:
		return nil, errCGINoStore
	case !r.scope.AllowsHost(name):
		return nil, errCGIScope
	}
	h, err := s.stateStore.GetHost(r.Context(), name)
	if err != nil {
		return nil, cgiNotFound(err)
	}
	visible := redactHostForRole(*h, r.role)
	return nagjson.Object{"host": r.format.Host(&visible)}, nil
}

func (s *Server) cgiServices(r *cgiRequest) ([]domain.ServiceStatus, error) {
	if s.stateStore == nil {
		return nil, errCGINoStore
	}
	states, err := cgiChoices(r, "servicestatus", map[string]domain.ServiceState{
		"ok": domain.ServiceOK, "warning": domain.ServiceWarning, "critical": domain.ServiceCritical,
		"unknown": domain.ServiceUnknown, "pending": domain.ServicePending,
	})
	if err != nil {
		return nil, err
	}
	services, err := s.stateStore.ListServices(r.Context(), store.ServiceFilter{
		HostName: r.get("hostname"), ServiceGroup: r.get("servicegroup"),
		AllowedHosts: r.scope.Hosts(), AllowedServices: r.scope.Services(), OmitLongOutput: !r.details,
	})
	if err != nil {
		return nil, err
	}
	description := r.get("servicedescription")
	services = slices.DeleteFunc(services, func(svc domain.ServiceStatus) bool {
		return description != "" && svc.Description != description || states != nil && !slices.Contains(states, svc.State)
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
	hosts := make(map[string]nagjson.Object)
	for _, svc := range nagjson.Paged(r.page, services) {
		if hosts[svc.HostName] == nil {
			hosts[svc.HostName] = make(nagjson.Object)
		}
		if r.details {
			hosts[svc.HostName][svc.Description] = r.format.Service(&svc)
		} else {
			hosts[svc.HostName][svc.Description] = r.format.ServiceStatus(svc.State)
		}
	}
	return nagjson.Object{"servicelist": hosts}, nil
}

func (s *Server) cgiService(r *cgiRequest) (nagjson.Object, error) {
	host, err := r.need("hostname")
	if err != nil {
		return nil, err
	}
	description, err := r.need("servicedescription")
	switch {
	case err != nil:
		return nil, err
	case s.stateStore == nil:
		return nil, errCGINoStore
	case !r.scope.AllowsService(host, description):
		return nil, errCGIScope
	}
	svc, err := s.stateStore.GetService(r.Context(), host, description)
	if err != nil {
		return nil, cgiNotFound(err)
	}
	visible := redactServiceForRole(*svc, r.role)
	return nagjson.Object{"service": r.format.Service(&visible)}, nil
}

func (s *Server) cgiComments(r *cgiRequest) ([]domain.Comment, error) {
	if s.opStore == nil {
		return nil, errCGINoStore
	}
	comments, err := s.opStore.ListComments(r.Context(), r.get("hostname"), r.get("servicedescription"))
	if err != nil {
		return nil, err
	}
	return redactCommentsForRole(commentsInScope(r.scope, comments), r.role), nil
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
	return nagjson.Object{"commentlist": cgiNumbered(r, comments, (*domain.Comment).Number, r.format.Comment)}, nil
}

func (s *Server) cgiComment(r *cgiRequest) (nagjson.Object, error) {
	id, err := r.need("commentid")
	if err != nil {
		return nil, err
	}
	comments, err := s.cgiComments(r)
	if err != nil {
		return nil, err
	}
	for i := range comments {
		if c := &comments[i]; domain.Designates(id, c.ID, c.Number()) {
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
	inEffect, err := cgiChoices(r, "ineffect", map[string]bool{"yes": true, "no": false})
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
	current := slices.DeleteFunc(downtimesInScope(r.scope, all), func(d domain.Downtime) bool {
		return d.Cancelled || !d.ExpiresAt().After(r.at) || inEffect != nil && !slices.Contains(inEffect, d.Active)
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
	id, err := r.need("downtimeid")
	if err != nil {
		return nil, err
	}
	downtimes, numbers, err := s.cgiDowntimes(r)
	if err != nil {
		return nil, err
	}
	for i := range downtimes {
		if d := &downtimes[i]; domain.Designates(id, d.ID, d.Number()) {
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
	started, version := s.programIdentity(r.Context())
	return nagjson.Object{"programstatus": nagjson.Program(&settings, started, version)}, nil
}

// programIdentity returns when the installation started, and its version.
func (s *Server) programIdentity(ctx context.Context) (started time.Time, version string) {
	var daemons []domain.DaemonInfo
	if s.store != nil {
		var err error
		if daemons, err = s.store.ListDaemons(ctx); err != nil {
			s.logger.Debug("list daemons failed", "err", err)
		}
	}
	return domain.ProgramIdentity(daemons)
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
	started, _ := s.programIdentity(r.Context())
	return nagjson.Object{"performancedata": nagjson.Performance(hosts, services, started, r.at)}, nil
}
