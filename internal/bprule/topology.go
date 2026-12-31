// SPDX-License-Identifier: AGPL-3.0-or-later

package bprule

import (
	"iter"
	"slices"

	"github.com/cepalle/shinken-go/internal/domain"
)

// Topology indexes the objects of a configuration for the selectors of the rules. It knows no
// state: use it to compile rules, or embed it in a StateLookup that does.
type Topology struct {
	hosts         []string
	services      map[string][]string
	hostGroups    map[string]domain.HostGroup
	serviceGroups map[string]domain.ServiceGroup
	templates     map[string][]string
	hostLabels    map[string][]string
	serviceLabels map[string][]NodeID
}

// NewTopology indexes a configuration. The groups are those of the caller, not copies.
func NewTopology(hosts iter.Seq[domain.Host], services iter.Seq[domain.Service], hostGroups map[string]domain.HostGroup, serviceGroups map[string]domain.ServiceGroup) *Topology {
	t := &Topology{
		services:      make(map[string][]string),
		hostGroups:    hostGroups,
		serviceGroups: serviceGroups,
		templates:     make(map[string][]string),
		hostLabels:    make(map[string][]string),
		serviceLabels: make(map[string][]NodeID),
	}
	for h := range hosts {
		t.hosts = append(t.hosts, h.Name)
		for _, tpl := range h.Templates {
			t.templates[tpl] = append(t.templates[tpl], h.Name)
		}
		for _, l := range h.Labels {
			t.hostLabels[l] = append(t.hostLabels[l], h.Name)
		}
	}
	for s := range services {
		t.services[s.HostName] = append(t.services[s.HostName], s.Description)
		for _, l := range s.Labels {
			t.serviceLabels[l] = append(t.serviceLabels[l], NodeID{HostName: s.HostName, ServiceDesc: s.Description})
		}
	}
	slices.Sort(t.hosts)
	for _, names := range t.services {
		slices.Sort(names)
	}
	for _, index := range []map[string][]string{t.templates, t.hostLabels} {
		for _, names := range index {
			slices.Sort(names)
		}
	}
	for _, ids := range t.serviceLabels {
		slices.SortFunc(ids, compareNodeIDs)
	}
	return t
}

func compareNodeIDs(a, b NodeID) int {
	return cmpServiceKey(domain.ServiceKey{HostName: a.HostName, Description: a.ServiceDesc}, domain.ServiceKey{HostName: b.HostName, Description: b.ServiceDesc})
}

func (t *Topology) Hosts() []string                        { return t.hosts }
func (t *Topology) Services(hostName string) []string      { return t.services[hostName] }
func (t *Topology) HostGroupMembers(group string) []string { return t.hostGroups[group].Members }

func (t *Topology) ServiceGroupMembers(group string) []NodeID {
	members := t.serviceGroups[group].Members
	out := make([]NodeID, len(members))
	for i, m := range members {
		out[i] = NodeID{HostName: m.HostName, ServiceDesc: m.Description}
	}
	return out
}

func (t *Topology) HostsWithTemplate(template string) []string { return t.templates[template] }
func (t *Topology) HostsWithLabel(label string) []string       { return t.hostLabels[label] }
func (t *Topology) ServicesWithLabel(label string) []NodeID    { return t.serviceLabels[label] }

// HostState and ServiceState know nothing: see Topology.
func (t *Topology) HostState(string) (domain.HostState, bool) { return domain.HostPending, false }
func (t *Topology) ServiceState(string, string) (domain.ServiceState, bool) {
	return domain.ServicePending, false
}
