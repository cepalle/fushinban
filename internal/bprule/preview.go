// SPDX-License-Identifier: AGPL-3.0-or-later

package bprule

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cepalle/fushinban/internal/domain"
)

// BuildTopologyFromStatuses constructs a bprule.Topology from live HostStatus
// and ServiceStatus snapshots (used when compiled config topology is unavailable).
func BuildTopologyFromStatuses(hosts []domain.HostStatus, services []domain.ServiceStatus) *Topology {
	cfgHosts := make([]domain.Host, 0, len(hosts))
	cfgSvcs := make([]domain.Service, 0, len(services))
	hGroups := make(map[string]domain.HostGroup)
	sGroups := make(map[string]domain.ServiceGroup)

	for i := range hosts {
		h := &hosts[i]
		cfgHosts = append(cfgHosts, domain.Host{
			Name:       h.Name,
			HostGroups: h.HostGroups,
		})
		for _, g := range h.HostGroups {
			hg := hGroups[g]
			hg.Name = g
			hg.Members = append(hg.Members, h.Name)
			hGroups[g] = hg
		}
	}

	for i := range services {
		svc := &services[i]
		cfgSvcs = append(cfgSvcs, domain.Service{
			HostName:      svc.HostName,
			Description:   svc.Description,
			ServiceGroups: svc.ServiceGroups,
		})
		for _, g := range svc.ServiceGroups {
			sg := sGroups[g]
			sg.Name = g
			sg.Members = append(sg.Members, domain.ServiceKey{
				HostName:    svc.HostName,
				Description: svc.Description,
			})
			sGroups[g] = sg
		}
	}

	return NewTopology(slices.Values(cfgHosts), slices.Values(cfgSvcs), hGroups, sGroups)
}

// BuildScopedTopology filters configuration hosts, services, and group memberships
// through optional visibility predicates and indexes them into a bprule.Topology.
// A nil allowsHost or allowsService predicate allows all hosts or services respectively.
func BuildScopedTopology(
	hosts []domain.Host,
	services []domain.Service,
	hostGroups []domain.HostGroup,
	serviceGroups []domain.ServiceGroup,
	allowsHost func(string) bool,
	allowsService func(host, desc string) bool,
) *Topology {
	hostOK := func(name string) bool {
		return allowsHost == nil || allowsHost(name)
	}
	svcOK := func(host, desc string) bool {
		return allowsService == nil || allowsService(host, desc)
	}

	scopedHosts := make([]domain.Host, 0, len(hosts))
	for _, h := range hosts {
		if hostOK(h.Name) {
			scopedHosts = append(scopedHosts, h)
		}
	}

	scopedSvcs := make([]domain.Service, 0, len(services))
	for _, svc := range services {
		if svcOK(svc.HostName, svc.Description) {
			scopedSvcs = append(scopedSvcs, svc)
		}
	}

	hGroups := make(map[string]domain.HostGroup, len(hostGroups))
	for _, hg := range hostGroups {
		var members []string
		for _, m := range hg.Members {
			if hostOK(m) {
				members = append(members, m)
			}
		}
		if len(members) > 0 {
			hg.Members = members
			hGroups[hg.Name] = hg
		}
	}

	sGroups := make(map[string]domain.ServiceGroup, len(serviceGroups))
	for _, sg := range serviceGroups {
		var members []domain.ServiceKey
		for _, m := range sg.Members {
			if svcOK(m.HostName, m.Description) {
				members = append(members, m)
			}
		}
		if len(members) > 0 {
			sg.Members = members
			sGroups[sg.Name] = sg
		}
	}

	return NewTopology(slices.Values(scopedHosts), slices.Values(scopedSvcs), hGroups, sGroups)
}

// ResolveReferences expands every RefNode in node against lookup (binding hostless
// ",service" references to bound), returning a non-nil map keyed by each reference's
// canonical string (ref.String()) to its deduplicated concrete NodeIDs. It covers
// all bp_rule selectors (g:, h:, l:, t:, r:), glob wildcards (*, ?, [...], \), and
// exact host/service references.
func ResolveReferences(bound string, node Node, lookup StateLookup) map[string][]NodeID {
	out := make(map[string][]NodeID)
	if node == nil || lookup == nil {
		return out
	}
	var hosts []string
	var hostsLoaded bool
	hostsFn := func() []string {
		if !hostsLoaded {
			hosts = lookup.Hosts()
			hostsLoaded = true
		}
		return hosts
	}
	for _, ref := range References(node) {
		key := ref.String()
		if _, done := out[key]; done {
			continue
		}
		raw := expandRef(ref, lookup, bound, hostsFn)
		dedup := make([]NodeID, 0, len(raw))
		seen := make(map[NodeID]struct{}, len(raw))
		for _, id := range raw {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			dedup = append(dedup, id)
		}
		out[key] = dedup
	}
	return out
}

// RenderServiceConfig renders a Nagios/Shinken `define service` block for a
// bp_rule business indicator, applying sensible defaults when hostName,
// serviceDesc, businessImpact, or checkInterval are unset or out of bounds.
func RenderServiceConfig(hostName, serviceDesc, expr string, businessImpact, checkInterval int) string {
	hostName = strings.TrimSpace(hostName)
	if hostName == "" {
		hostName = "business-services"
	}
	serviceDesc = strings.TrimSpace(serviceDesc)
	if serviceDesc == "" {
		serviceDesc = "Business-Indicator"
	}
	expr = strings.TrimSpace(expr)
	if businessImpact < 0 || businessImpact > 5 {
		businessImpact = 5
	}
	if checkInterval <= 0 {
		checkInterval = 60
	}
	return fmt.Sprintf(`define service {
    use                     generic-service
    host_name               %s
    service_description     %s
    check_command           bp_rule!%s
    business_impact         %d
    check_interval          %d
}
`, hostName, serviceDesc, expr, businessImpact, checkInterval)
}
