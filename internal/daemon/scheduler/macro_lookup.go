// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"slices"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
)

// lockedOnDemandLookup finds the objects and the totals that macros name, with d.mu held.
type lockedOnDemandLookup struct {
	d *Daemon
}

func (l lockedOnDemandLookup) LookupHost(name string) (*domain.Host, *domain.HostStatus) {
	st := l.d.materializedHostCopyLocked(l.d.hosts[name], true, true)
	if h, ok := l.d.hostCfg[name]; ok {
		return &h, st
	}
	return nil, st
}

func (l lockedOnDemandLookup) LookupService(host, desc string) (*domain.Service, *domain.ServiceStatus) {
	key := domain.ServiceKey{HostName: host, Description: desc}
	st := l.d.materializedSvcCopyLocked(l.d.svcs[key], true, true)
	if s, ok := l.d.svcCfg[key]; ok {
		return &s, st
	}
	return nil, st
}

func (l lockedOnDemandLookup) LookupHostGroup(name string) (*domain.HostGroup, []*domain.HostStatus) {
	hg, ok := l.d.hostGroups[name]
	if !ok {
		return nil, nil
	}
	statuses := make([]*domain.HostStatus, 0, len(hg.Members))
	for _, m := range hg.Members {
		if st := l.d.hosts[m]; st != nil {
			statuses = append(statuses, st)
		}
	}
	return &hg, statuses
}

func (l lockedOnDemandLookup) LookupServiceGroup(name string) (*domain.ServiceGroup, []*domain.ServiceStatus) {
	sg, ok := l.d.svcGroups[name]
	if !ok {
		return nil, nil
	}
	statuses := make([]*domain.ServiceStatus, 0, len(sg.Members))
	for _, m := range sg.Members {
		if st := l.d.svcs[m]; st != nil {
			statuses = append(statuses, st)
		}
	}
	return &sg, statuses
}

func (l lockedOnDemandLookup) GetSummary() *macro.SummaryStats {
	return l.d.summaryStatsLocked()
}

func (l lockedOnDemandLookup) LookupContact(name string) *domain.Contact {
	if c, ok := l.d.contacts[name]; ok {
		return &c
	}
	return nil
}

func (l lockedOnDemandLookup) LookupContactGroup(name string) *domain.ContactGroup {
	if cg, ok := l.d.contactGrps[name]; ok {
		return &cg
	}
	return nil
}

func (l lockedOnDemandLookup) ContactGroupsOf(contact string) []string {
	var names []string
	for name, group := range l.d.contactGrps {
		if slices.Contains(group.Members, contact) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (l lockedOnDemandLookup) HostServices(host string) macro.HostServices {
	var n macro.HostServices
	for _, desc := range l.d.hostServices[host] {
		key := domain.ServiceKey{HostName: host, Description: desc}
		n.Total++
		n.Importance += l.d.svcCfg[key].Importance
		st := l.d.svcs[key]
		if st == nil {
			continue
		}
		switch st.State {
		case domain.ServiceOK:
			n.OK++
		case domain.ServiceWarning:
			n.Warning++
		case domain.ServiceCritical:
			n.Critical++
		case domain.ServiceUnknown:
			n.Unknown++
		case domain.ServicePending:
		}
	}
	return n
}

func (l lockedOnDemandLookup) SummaryOf(contact string) *macro.SummaryStats {
	return l.d.contactSummaryLocked(contact)
}

// contactSummaryAge is how old the totals told to a contact may be: counting them means looking
// at every object.
const contactSummaryAge = 10 * time.Second

// contactSummaries are the totals of the objects of each contact.
type contactSummaries struct {
	at time.Time
	of map[string]*macro.SummaryStats
}

func (d *Daemon) contactSummaryLocked(contact string) *macro.SummaryStats {
	now := d.clk.Now()
	if d.contactSums.of == nil || now.Sub(d.contactSums.at).Abs() >= contactSummaryAge {
		d.contactSums = contactSummaries{at: now, of: d.countForContactsLocked()}
	}
	if s := d.contactSums.of[contact]; s != nil {
		return s
	}
	return &macro.SummaryStats{}
}

// countForContactsLocked counts, for each contact, the objects it is a contact of.
func (d *Daemon) countForContactsLocked() map[string]*macro.SummaryStats {
	of := make(map[string]*macro.SummaryStats)
	seen := make(map[string]struct{})
	count := func(contacts, groups []string, add func(*macro.SummaryStats)) {
		clear(seen)
		one := func(name string) {
			if _, done := seen[name]; done {
				return
			}
			seen[name] = struct{}{}
			s := of[name]
			if s == nil {
				s = &macro.SummaryStats{}
				of[name] = s
			}
			add(s)
		}
		for _, name := range contacts {
			one(name)
		}
		for _, group := range groups {
			for _, name := range d.contactGrps[group].Members {
				one(name)
			}
		}
	}
	for name, st := range d.hosts {
		h := d.hostCfg[name]
		count(h.Contacts, h.ContactGroups, func(s *macro.SummaryStats) { countHost(s, st) })
	}
	for key, st := range d.svcs {
		cfg := d.svcCfg[key]
		host := d.hosts[key.HostName]
		hostProblem := host != nil && host.State.IsProblem()
		count(cfg.Contacts, cfg.ContactGroups, func(s *macro.SummaryStats) { countService(s, st, hostProblem) })
	}
	return of
}

func countHost(s *macro.SummaryStats, st *domain.HostStatus) {
	unhandled := 0
	if !st.InDowntime && !st.Acknowledged && st.ActiveChecksEnabled {
		unhandled = 1
	}
	switch st.State {
	case domain.HostUp:
		s.TotalHostsUp++
		return
	case domain.HostDown:
		s.TotalHostsDown++
		s.TotalHostsDownUnhandled += unhandled
	case domain.HostUnreachable:
		s.TotalHostsUnreachable++
		s.TotalHostsUnreachableUnhandled += unhandled
	case domain.HostPending:
		return
	}
	s.TotalHostProblems++
	s.TotalHostProblemsUnhandled += unhandled
}

func countService(s *macro.SummaryStats, st *domain.ServiceStatus, hostProblem bool) {
	unhandled := 0
	if !hostProblem && !st.InDowntime && !st.Acknowledged && st.ActiveChecksEnabled {
		unhandled = 1
	}
	switch st.State {
	case domain.ServiceOK:
		s.TotalServicesOK++
		return
	case domain.ServiceWarning:
		s.TotalServicesWarning++
		s.TotalServicesWarningUnhandled += unhandled
	case domain.ServiceCritical:
		s.TotalServicesCritical++
		s.TotalServicesCriticalUnhandled += unhandled
	case domain.ServiceUnknown:
		s.TotalServicesUnknown++
		s.TotalServicesUnknownUnhandled += unhandled
	case domain.ServicePending:
		return
	}
	s.TotalServiceProblems++
	s.TotalServiceProblemsUnhandled += unhandled
}
