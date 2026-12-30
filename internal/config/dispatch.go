// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"cmp"
	"fmt"
	"iter"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	consistentHashVNodes = 128
	// maxLoadPercent is the share of the average load a Scheduler may get before its next
	// hosts go to another one.
	maxLoadPercent = 125
	// minWarnedLoad is the number of checks below which an uneven load does not matter.
	minWarnedLoad = 100
)

type ringNode struct {
	hash uint64
	name string
}

type consistentRing struct {
	nodes []ringNode
}

func newConsistentRing(pool []domain.SatelliteConfig) *consistentRing {
	if len(pool) <= 1 {
		return nil
	}
	nodes := make([]ringNode, 0, len(pool)*consistentHashVNodes)
	for _, s := range pool {
		for vn := range consistentHashVNodes {
			nodes = append(nodes, ringNode{
				hash: fnv64a(s.Name + "#" + strconv.Itoa(vn)),
				name: s.Name,
			})
		}
	}
	slices.SortFunc(nodes, func(a, b ringNode) int {
		if c := cmp.Compare(a.hash, b.hash); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})
	return &consistentRing{nodes: nodes}
}

// from yields every Scheduler once, in the order a key prefers them.
func (r *consistentRing) from(key string) iter.Seq[string] {
	return func(yield func(string) bool) {
		h := fnv64a(key)
		first := sort.Search(len(r.nodes), func(i int) bool { return r.nodes[i].hash >= h })
		seen := make(map[string]bool)
		for i := range r.nodes {
			name := r.nodes[(first+i)%len(r.nodes)].name
			if seen[name] {
				continue
			}
			seen[name] = true
			if !yield(name) {
				return
			}
		}
	}
}

func fnv64a(s string) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= prime64
	}
	// Murmur3 fmix64 finalizer eliminates FNV-1a clustering on short sequential
	// host names ("host-001", "host-002", ...) and virtual-node ring keys.
	h ^= h >> 33
	h *= 0xff51afd7ed558ccd
	h ^= h >> 33
	h *= 0xc4ceb9fe1a85ec53
	h ^= h >> 33
	return h
}

// schedulerPool is a set of Schedulers sharing the hosts of one or several realms.
type schedulerPool struct {
	members []domain.SatelliteConfig
	groups  []*hostGroup
}

// hostGroup is a set of hosts that must be monitored by the same Scheduler, because the state
// of one matters to the checks or alerts of another.
type hostGroup struct {
	root   string // its first host in alphabetical order
	hosts  int
	checks int
}

// placement decides which Scheduler monitors each host.
type placement struct {
	schedulers []domain.SatelliteConfig
	hostNames  []string
	owner      map[string]string
	pools      []*schedulerPool
	// split maps an object to a host it depends on but that other Schedulers monitor.
	split map[string]string
	// unassigned maps hosts whose realm and ancestor realms have no active Scheduler to their realm.
	unassigned map[string]string
}

func newPlacement(c *CompiledConfig, active []domain.SatelliteConfig) *placement {
	p := &placement{
		schedulers: slices.SortedFunc(slices.Values(active), func(a, b domain.SatelliteConfig) int { return cmp.Compare(a.Name, b.Name) }),
		hostNames:  slices.Sorted(maps.Keys(c.Hosts)),
		owner:      make(map[string]string, len(c.Hosts)),
		split:      make(map[string]string),
		unassigned: make(map[string]string),
	}
	poolOf := p.resolvePools(c)
	root := p.groupHosts(c, poolOf)

	checks := make(map[string]int, len(c.Hosts))
	for k := range c.Services {
		checks[k.HostName]++
	}
	groups := make(map[string]*hostGroup)
	for _, name := range p.hostNames {
		hRealm := cmp.Or(c.Hosts[name].Realm, c.DefaultRealm)
		pool := poolOf(hRealm)
		if pool == nil {
			p.unassigned[name] = hRealm
			continue
		}
		r := root(name)
		g := groups[r]
		if g == nil {
			g = &hostGroup{root: r}
			groups[r] = g
			pool.groups = append(pool.groups, g)
		}
		g.hosts++
		g.checks += 1 + checks[name]
	}
	groupOwner := make(map[string]string, len(groups))
	for _, pool := range p.pools {
		pool.place(groupOwner)
	}
	for _, name := range p.hostNames {
		if _, isUnassigned := p.unassigned[name]; isUnassigned {
			continue
		}
		if owner := groupOwner[root(name)]; owner != "" {
			p.owner[name] = owner
		}
	}
	return p
}

// resolvePools returns the function that gives the pool of a realm: its own Schedulers, else
// those of its closest ancestor realm (walking realm_members up the hierarchy, and falling back
// to the global catch-all "All" realm when active). When neither the realm nor any ancestor has
// an active Scheduler, it fails closed and returns nil rather than stranding hosts on an
// unrelated disjoint sibling-realm Scheduler whose Pollers cannot reach them.
func (p *placement) resolvePools(c *CompiledConfig) func(realm string) *schedulerPool {
	byRealm := make(map[string][]domain.SatelliteConfig)
	for _, s := range p.schedulers {
		byRealm[cmp.Or(s.Realm, c.DefaultRealm)] = append(byRealm[cmp.Or(s.Realm, c.DefaultRealm)], s)
	}
	parents := make(map[string][]string, len(c.Realms))
	for _, parent := range slices.Sorted(maps.Keys(c.Realms)) {
		for _, child := range c.Realms[parent].RealmMembers {
			parents[child] = append(parents[child], parent)
		}
	}
	servingCache := make(map[string]string, len(c.Realms)+1)
	serving := func(realm string) string {
		target := cmp.Or(realm, c.DefaultRealm)
		if cached, ok := servingCache[target]; ok {
			return cached
		}
		visited := map[string]bool{}
		ans := ""
		for queue := []string{target}; len(queue) > 0; queue = queue[1:] {
			r := queue[0]
			if visited[r] {
				continue
			}
			visited[r] = true
			if len(byRealm[r]) > 0 {
				ans = r
				break
			}
			queue = append(queue, parents[r]...)
		}
		if ans == "" {
			// In Shinken, the built-in "All" root realm is the implicit catch-all ancestor
			// of every realm even if realm_members omits a child realm. Custom non-"All"
			// default realms only catch realms that descend from them via realm_members.
			if strings.EqualFold(c.DefaultRealm, "All") && len(byRealm[c.DefaultRealm]) > 0 {
				ans = c.DefaultRealm
			} else if len(byRealm["All"]) > 0 {
				ans = "All"
			}
		}
		servingCache[target] = ans
		return ans
	}
	pools := make(map[string]*schedulerPool) // by realm of the Schedulers
	return func(realm string) *schedulerPool {
		r := serving(realm)
		if r == "" {
			return nil
		}
		pool := pools[r]
		if pool == nil {
			members := byRealm[r]
			if len(members) == 0 {
				return nil
			}
			pool = &schedulerPool{members: members}
			pools[r] = pool
			p.pools = append(p.pools, pool)
		}
		return pool
	}
}

// groupHosts links the hosts that depend on each other through parents, dependencies or
// business rules, and returns the function that gives the root of the group of a host.
func (p *placement) groupHosts(c *CompiledConfig, poolOf func(string) *schedulerPool) func(string) string {
	n := len(p.hostNames)
	hostIdx := make(map[string]int, n)
	pools := make([]*schedulerPool, n)
	up := make([]int, n)
	for i, name := range p.hostNames {
		hostIdx[name] = i
		pools[i] = poolOf(c.Hosts[name].Realm)
		up[i] = i
	}
	rootIdx := func(x int) int {
		for up[x] != x {
			up[x] = up[up[x]]
			x = up[x]
		}
		return x
	}
	link := func(objectFn func() string, host, needed string) {
		if host == needed {
			return
		}
		hi, okH := hostIdx[host]
		ni, okN := hostIdx[needed]
		if !okH || !okN || pools[hi] == nil || pools[ni] == nil {
			return
		}
		if pools[hi] != pools[ni] {
			object := objectFn()
			if known, ok := p.split[object]; !ok || needed < known {
				p.split[object] = needed
			}
			return
		}
		a, b := rootIdx(hi), rootIdx(ni)
		up[max(a, b)] = min(a, b)
	}

	for _, name := range p.hostNames {
		hName := name
		for _, parent := range c.Hosts[name].Parents {
			link(func() string { return "host:" + hName }, hName, parent)
		}
	}
	for _, hd := range c.HostDeps {
		hdCopy := hd
		link(func() string { return fmt.Sprintf("hostdependency:%s->%s", hdCopy.HostName, hdCopy.DependentHostName) }, hdCopy.DependentHostName, hdCopy.HostName)
	}
	for _, sd := range c.ServiceDeps {
		sdCopy := sd
		link(func() string {
			return fmt.Sprintf("servicedependency:%s/%s->%s/%s", sdCopy.HostName, sdCopy.ServiceDescription, sdCopy.DependentHostName, sdCopy.DependentServiceDescription)
		}, sdCopy.DependentHostName, sdCopy.HostName)
	}
	for _, svc := range c.Services {
		for _, parent := range svc.Parents {
			link(func() string { return "service:" + svc.Key().String() }, svc.HostName, parent.HostName)
		}
		if strings.TrimSpace(svc.BPRule) == "" {
			continue
		}
		rule, err := bprule.Parse(svc.BPRule)
		if err != nil {
			continue
		}
		svcKey := svc.Key()
		svcObj := func() string { return "service:" + svcKey.String() }
		for pattern := range ruleHosts(rule) {
			if !strings.ContainsAny(pattern, "*?") {
				link(svcObj, svc.HostName, pattern)
				continue
			}
			for _, name := range p.hostNames {
				if bprule.MatchGlob(pattern, name) {
					link(svcObj, svc.HostName, name)
				}
			}
		}
	}
	return func(x string) string {
		if idx, ok := hostIdx[x]; ok {
			return p.hostNames[rootIdx(idx)]
		}
		return x
	}
}

// ruleHosts yields the host names and patterns a business rule refers to.
func ruleHosts(node bprule.Node) iter.Seq[string] {
	return func(yield func(string) bool) { walkRuleHosts(node, yield) }
}

func walkRuleHosts(node bprule.Node, yield func(string) bool) bool {
	var items []bprule.Node
	switch n := node.(type) {
	case bprule.RefNode:
		return yield(n.HostPattern)
	case bprule.NotNode:
		items = []bprule.Node{n.Inner}
	case bprule.AndNode:
		items = n.Items
	case bprule.OrNode:
		items = n.Items
	case bprule.ThresholdNode:
		items = n.Items
	}
	for _, it := range items {
		if !walkRuleHosts(it, yield) {
			return false
		}
	}
	return true
}

// place gives each group of hosts to the Scheduler that a consistent hash prefers, so that few
// hosts move when a Scheduler comes or goes, unless this one has its share already.
func (p *schedulerPool) place(owner map[string]string) {
	if len(p.members) == 1 {
		for _, g := range p.groups {
			owner[g.root] = p.members[0].Name
		}
		return
	}
	slices.SortFunc(p.groups, func(a, b *hostGroup) int {
		return cmp.Or(cmp.Compare(b.checks, a.checks), cmp.Compare(a.root, b.root))
	})
	ring, limit := newConsistentRing(p.members), p.maxLoad()
	load := make(map[string]int, len(p.members))
	for _, g := range p.groups {
		chosen := ""
		for name := range ring.from(g.root) {
			if load[name]+g.checks <= limit {
				chosen = name
				break
			}
			if chosen == "" || load[name] < load[chosen] {
				chosen = name // no one has room so far, this one has the most
			}
		}
		owner[g.root] = chosen
		load[chosen] += g.checks
	}
}

func (p *schedulerPool) totalChecks() (total int) {
	for _, g := range p.groups {
		total += g.checks
	}
	return total
}

func (p *schedulerPool) maxLoad() int {
	return (p.totalChecks()*maxLoadPercent + 100*len(p.members) - 1) / (100 * len(p.members))
}

// primarySchedulers are the Schedulers that share the hosts when all of them are up.
func (c *CompiledConfig) primarySchedulers() []domain.SatelliteConfig {
	var out []domain.SatelliteConfig
	for _, s := range c.Satellites {
		if s.Role == domain.RoleScheduler && !s.Spare {
			out = append(out, s)
		}
	}
	return out
}

// HostOwners gives the name of the active Scheduler that monitors each host.
func (c *CompiledConfig) HostOwners(activeSchedulers []domain.SatelliteConfig) map[string]string {
	if c == nil || len(activeSchedulers) == 0 {
		return make(map[string]string)
	}
	return newPlacement(c, activeSchedulers).owner
}

// DispatchWarnings tells what sharing the hosts between schedulers cannot do well: realms with
// no serving scheduler, objects that depend on a host monitored elsewhere, and groups of linked
// hosts too big for one Scheduler.
func (c *CompiledConfig) DispatchWarnings(schedulers []domain.SatelliteConfig) []ValidationIssue {
	if c == nil || len(schedulers) == 0 {
		return nil
	}
	p := newPlacement(c, schedulers)
	var out []ValidationIssue
	if len(p.unassigned) > 0 {
		byRealm := make(map[string]int)
		for _, realm := range p.unassigned {
			byRealm[realm]++
		}
		for _, realm := range slices.Sorted(maps.Keys(byRealm)) {
			out = append(out, ValidationIssue{
				Severity: "warning",
				Object:   "realm:" + realm,
				Message: fmt.Sprintf(
					"realm %q has %d host(s) with no active scheduler serving it or any ancestor realm: hosts remain unassigned instead of failing over to disjoint realms",
					realm, byRealm[realm]),
			})
		}
	}
	for _, object := range slices.Sorted(maps.Keys(p.split)) {
		out = append(out, ValidationIssue{Severity: "warning", Object: object, Message: fmt.Sprintf(
			"depends on host %q, whose realm %q is monitored by other schedulers: they do not share its state",
			p.split[object], c.Hosts[p.split[object]].Realm)})
	}
	for _, pool := range p.pools {
		total := pool.totalChecks()
		for _, g := range pool.groups {
			if len(pool.members) > 1 && total >= minWarnedLoad && g.checks > pool.maxLoad() {
				out = append(out, ValidationIssue{Severity: "warning", Object: "host:" + g.root, Message: fmt.Sprintf(
					"%d hosts are linked together by parents, dependencies or business rules, so one scheduler monitors them all: %d%% of the checks shared by %d schedulers",
					g.hosts, 100*g.checks/total, len(pool.members))})
			}
		}
	}
	return out
}

// BuildDispatchPlan shares hosts and services between the active Schedulers of each realm. Each
// slice is a deep copy, with the dependencies and escalations its hosts need.
func (c *CompiledConfig) BuildDispatchPlan(activeSchedulers []domain.SatelliteConfig) map[string]domain.RealmConfigSlice {
	plan := make(map[string]domain.RealmConfigSlice)
	if c == nil || len(activeSchedulers) == 0 {
		return plan
	}
	place := newPlacement(c, activeSchedulers)

	// Prepare canonical shared metadata template once; clone deeply per scheduler
	// so no two schedulers (or CompiledConfig) share mutable backing slices or maps.
	baseMeta := domain.RealmConfigSlice{
		ConfigHash:        c.Hash,
		IntervalLength:    c.IntervalLength,
		GlobalSettings:    c.GlobalSettings,
		Commands:          sortedMapValues(c.Commands),
		Contacts:          sortedMapValues(c.Contacts),
		ContactGroups:     sortedMapValues(c.ContactGrp),
		HostGroups:        sortedMapValues(c.HostGrp),
		ServiceGroups:     sortedMapValues(c.ServiceGrp),
		TimePeriods:       sortedMapValues(c.TimePeriod),
		CheckModulations:  sortedMapValues(c.CheckMods),
		ResultModulations: sortedMapValues(c.ResultMods),
		BIModulations:     sortedMapValues(c.BIMods),
		MacroModulations:  sortedMapValues(c.MacroMods),
		NotificationWays:  sortedMapValues(c.NotificationWays),
		Triggers:          sortedMapValues(c.Triggers),
		DiscoveryRules:    c.DiscoveryRules,
		UserMacros:        c.UserMacros,
	}

	planPtrs := make(map[string]*domain.RealmConfigSlice, len(place.schedulers))
	estHostsPerSched := (len(c.Hosts) / len(place.schedulers)) + 1
	estSvcsPerSched := (len(c.Services) / len(place.schedulers)) + 1
	for _, s := range place.schedulers {
		sl := baseMeta.Clone()
		sl.Realm = s.Realm
		if sl.Realm == "" {
			sl.Realm = c.DefaultRealm
		}
		sl.SchedulerName = s.Name
		sl.Hosts = make([]domain.Host, 0, estHostsPerSched)
		sl.Services = make([]domain.Service, 0, estSvcsPerSched)
		planPtrs[s.Name] = &sl
	}

	for _, name := range place.hostNames {
		owner := place.owner[name]
		if owner == "" {
			continue
		}
		sl := planPtrs[owner]
		sl.Hosts = append(sl.Hosts, c.Hosts[name].Clone())
	}

	svcKeys := make([]domain.ServiceKey, 0, len(c.Services))
	for k := range c.Services {
		svcKeys = append(svcKeys, k)
	}
	slices.SortFunc(svcKeys, compareServiceKeys)

	for _, k := range svcKeys {
		svc := c.Services[k]
		owner := place.owner[svc.HostName]
		if owner == "" {
			continue
		}
		sl := planPtrs[owner]
		sl.Services = append(sl.Services, svc.Clone())
	}

	// Route dependencies and escalations in a single O(D + E) pass using the owner of each host,
	// cloning each record so schedulers never share mutable criteria/contact slices.
	for _, hd := range c.HostDeps {
		o1 := place.owner[hd.HostName]
		o2 := place.owner[hd.DependentHostName]
		if o1 != "" {
			planPtrs[o1].HostDependencies = append(planPtrs[o1].HostDependencies, hd.Clone())
		}
		if o2 != "" && o2 != o1 {
			planPtrs[o2].HostDependencies = append(planPtrs[o2].HostDependencies, hd.Clone())
		}
	}
	for _, sd := range c.ServiceDeps {
		o1 := place.owner[sd.HostName]
		o2 := place.owner[sd.DependentHostName]
		if o1 != "" {
			planPtrs[o1].ServiceDependencies = append(planPtrs[o1].ServiceDependencies, sd.Clone())
		}
		if o2 != "" && o2 != o1 {
			planPtrs[o2].ServiceDependencies = append(planPtrs[o2].ServiceDependencies, sd.Clone())
		}
	}
	for _, he := range c.HostEscs {
		if o := place.owner[he.HostName]; o != "" {
			planPtrs[o].HostEscalations = append(planPtrs[o].HostEscalations, he.Clone())
		}
	}
	for _, se := range c.ServiceEscs {
		if o := place.owner[se.HostName]; o != "" {
			planPtrs[o].ServiceEscalations = append(planPtrs[o].ServiceEscalations, se.Clone())
		}
	}

	for owner, sl := range planPtrs {
		plan[owner] = *sl
	}

	return plan
}
