// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"strings"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
)

// ungrouped is the group of what belongs to none, and defaultRealm the realm of what names none.
const (
	ungrouped    = "ungrouped"
	defaultRealm = "default"
)

// stateIndex finds the objects of a snapshot by name and pre-indexes root problems.
type stateIndex struct {
	hosts    map[string]int32
	services map[domain.ServiceKey]int32
	// hostOf gives the position of the host of each service, or -1.
	hostOf []int32
	// rootHostProblems and rootServiceProblems list the indices of objects with
	// IsProblem && State.IsProblem(), computed once per snapshot so problem selection
	// and diagnosis run in O(P) instead of scanning all 250k services.
	rootHostProblems    []int32
	rootServiceProblems []int32
}

func newStateIndex(hosts []domain.HostStatus, services []domain.ServiceStatus) *stateIndex {
	idx := &stateIndex{
		hosts:    make(map[string]int32, len(hosts)),
		services: make(map[domain.ServiceKey]int32, len(services)),
		hostOf:   make([]int32, len(services)),
	}
	for i := range hosts {
		idx.hosts[hosts[i].Name] = int32(i) //nolint:gosec // far fewer hosts than an int32 counts
		if hosts[i].IsProblem && hosts[i].State.IsProblem() {
			idx.rootHostProblems = append(idx.rootHostProblems, int32(i)) //nolint:gosec // as above
		}
	}
	for i := range services {
		idx.services[services[i].Key()] = int32(i) //nolint:gosec // as above
		idx.hostOf[i] = -1
		if at, ok := idx.hosts[services[i].HostName]; ok {
			idx.hostOf[i] = at
		}
		if services[i].IsProblem && services[i].State.IsProblem() {
			idx.rootServiceProblems = append(idx.rootServiceProblems, int32(i)) //nolint:gosec // as above
		}
	}
	return idx
}

// stateView is the state of the installation as one caller may see it. Nothing is copied: each
// object is checked against the scope when it is read.
type stateView struct {
	hosts    []domain.HostStatus
	services []domain.ServiceStatus
	index    *stateIndex
	scope    *catalog.Scope
}

func (s *liveStateSnapshot) view(scope *catalog.Scope) *stateView {
	s.indexOnce.Do(func() { s.index = newStateIndex(s.hosts, s.services) })
	return &stateView{hosts: s.hosts, services: s.services, index: s.index, scope: scope}
}

// newStateView makes a view out of statuses held by no snapshot.
func newStateView(hosts []domain.HostStatus, services []domain.ServiceStatus, scope *catalog.Scope) *stateView {
	return &stateView{hosts: hosts, services: services, index: newStateIndex(hosts, services), scope: scope}
}

// host returns a host within reach, or nil.
func (v *stateView) host(name string) *domain.HostStatus {
	at, ok := v.index.hosts[name]
	if !ok || !v.scope.AllowsHost(name) {
		return nil
	}
	return &v.hosts[at]
}

// service returns a service within reach, or nil.
func (v *stateView) service(host, desc string) *domain.ServiceStatus {
	at, ok := v.index.services[domain.ServiceKey{HostName: host, Description: desc}]
	if !ok || !v.scope.AllowsService(host, desc) {
		return nil
	}
	return &v.services[at]
}

// object returns what a name of source_problems or impacts stands for: "host" or "host/service".
func (v *stateView) object(name string) (*domain.HostStatus, *domain.ServiceStatus) {
	if h := v.host(name); h != nil {
		return h, nil
	}
	host, desc, ok := strings.Cut(name, "/")
	if !ok {
		return nil, nil
	}
	return nil, v.service(host, desc)
}

// hostGroupsOf returns the host groups of the host of a service.
func (v *stateView) hostGroupsOf(service int) []string {
	if at := v.index.hostOf[service]; at >= 0 {
		return v.hosts[at].HostGroups
	}
	return nil
}

func (v *stateView) hasSeveralRealms() bool {
	for i := range v.hosts {
		if v.hosts[i].Realm != v.hosts[0].Realm {
			return true
		}
	}
	return false
}

// objectFilter chooses objects by where they belong. An empty field lets everything through.
type objectFilter struct {
	Realm        string
	HostGroup    string
	ServiceGroup string
	Host         string
	Check        string // description of the service
	Impact       string // effective business impact, as a number
}

// aboutServices reports whether the filter only speaks of services: hosts have no check and
// belong to no service group.
func (f *objectFilter) aboutServices() bool { return f.ServiceGroup != "" || f.Check != "" }

func (v *stateView) matchesHost(h *domain.HostStatus, f *objectFilter, impact domain.BusinessImpact, anyImpact, all bool) bool {
	return (f.Realm == "" || inRealm(h.Realm, f.Realm)) &&
		(f.Host == "" || h.Name == f.Host) &&
		(anyImpact || h.EffectiveBusinessImpact == impact) &&
		(f.HostGroup == "" || inGroup(h.HostGroups, f.HostGroup)) &&
		(all || v.scope.AllowsHost(h.Name))
}

func (v *stateView) matchesService(i int, s *domain.ServiceStatus, f *objectFilter, impact domain.BusinessImpact, anyImpact, all bool) bool {
	return (f.Realm == "" || inRealm(s.Realm, f.Realm)) &&
		(f.Host == "" || s.HostName == f.Host) &&
		(f.Check == "" || s.Description == f.Check) &&
		(anyImpact || s.EffectiveBusinessImpact == impact) &&
		(f.ServiceGroup == "" || inGroup(s.ServiceGroups, f.ServiceGroup)) &&
		(f.HostGroup == "" || inGroup(v.hostGroupsOf(i), f.HostGroup)) &&
		(all || v.scope.AllowsService(s.HostName, s.Description))
}

// eachHost calls fn with every host within reach that the filter lets through.
func (v *stateView) eachHost(f *objectFilter, fn func(*domain.HostStatus)) {
	if f.aboutServices() {
		return
	}
	impact, anyImpact := parseImpact(f.Impact)
	all := v.scope.Unrestricted()
	for i := range v.hosts {
		h := &v.hosts[i]
		if v.matchesHost(h, f, impact, anyImpact, all) {
			fn(h)
		}
	}
}

// eachService calls fn with every service within reach that the filter lets through, and its
// position.
func (v *stateView) eachService(f *objectFilter, fn func(int, *domain.ServiceStatus)) {
	impact, anyImpact := parseImpact(f.Impact)
	all := v.scope.Unrestricted()
	for i := range v.services {
		s := &v.services[i]
		if v.matchesService(i, s, f, impact, anyImpact, all) {
			fn(i, s)
		}
	}
}

// eachRootHostProblem calls fn with every pre-indexed root host problem within reach matching f.
func (v *stateView) eachRootHostProblem(f *objectFilter, fn func(*domain.HostStatus)) {
	if f.aboutServices() {
		return
	}
	impact, anyImpact := parseImpact(f.Impact)
	all := v.scope.Unrestricted()
	for _, at := range v.index.rootHostProblems {
		h := &v.hosts[at]
		if v.matchesHost(h, f, impact, anyImpact, all) {
			fn(h)
		}
	}
}

// eachRootServiceProblem calls fn with every pre-indexed root service problem within reach matching f.
func (v *stateView) eachRootServiceProblem(f *objectFilter, fn func(int, *domain.ServiceStatus)) {
	impact, anyImpact := parseImpact(f.Impact)
	all := v.scope.Unrestricted()
	for _, at := range v.index.rootServiceProblems {
		i := int(at)
		s := &v.services[i]
		if v.matchesService(i, s, f, impact, anyImpact, all) {
			fn(i, s)
		}
	}
}

// reach returns what a store filter must let through for the objects of f: hosts with their
// services, and single services. Both are nil when nothing is left out.
func (v *stateView) reach(f *objectFilter) ([]string, []domain.ServiceKey) {
	if *f == (objectFilter{}) {
		return v.scope.Hosts(), v.scope.Services()
	}
	hosts, services := []string{}, []domain.ServiceKey{}
	whole := make(map[string]bool)
	_, anyImpact := parseImpact(f.Impact)
	v.eachHost(f, func(h *domain.HostStatus) {
		if anyImpact {
			hosts, whole[h.Name] = append(hosts, h.Name), true
			return
		}
		// The impact of a host says nothing of its services: only the host itself goes through.
		services = append(services, domain.ServiceKey{HostName: h.Name})
	})
	v.eachService(f, func(_ int, s *domain.ServiceStatus) {
		if !whole[s.HostName] {
			services = append(services, s.Key())
		}
	})
	return hosts, services
}

func parseImpact(raw string) (impact domain.BusinessImpact, missing bool) {
	if len(raw) != 1 || raw[0] < '0' || raw[0] > '5' {
		return 0, true
	}
	return domain.BusinessImpact(raw[0] - '0'), false
}

func inRealm(realm, wanted string) bool {
	return strings.EqualFold(realmKey(realm), wanted)
}

func realmKey(realm string) string {
	if strings.TrimSpace(realm) == "" {
		return defaultRealm
	}
	return realm
}

func inGroup(groups []string, wanted string) bool {
	if len(groups) == 0 {
		return wanted == ungrouped
	}
	for _, g := range groups {
		if g == wanted {
			return true
		}
	}
	return false
}
