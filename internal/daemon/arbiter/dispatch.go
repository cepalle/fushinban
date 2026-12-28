// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"cmp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
)

const consistentHashVNodes = 128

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

func (r *consistentRing) owner(key string) string {
	h := fnv64a(key)
	idx := sort.Search(len(r.nodes), func(i int) bool {
		return r.nodes[i].hash >= h
	})
	if idx >= len(r.nodes) {
		idx = 0
	}
	return r.nodes[idx].name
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

// buildConsistentDispatchPlan partitions hosts and services across active schedulers
// per realm using an FNV-1a virtual-node consistent-hash ring so scheduler failover
// and scaling minimize host reshuffling while keeping identical cloning, realm parent
// fallback, and dependency/escalation routing to config.CompiledConfig.BuildDispatchPlan.
func buildConsistentDispatchPlan(c *config.CompiledConfig, activeSchedulers []domain.SatelliteConfig) map[string]domain.RealmConfigSlice {
	plan := make(map[string]domain.RealmConfigSlice)
	if c == nil || len(activeSchedulers) == 0 {
		return plan
	}

	byRealm := make(map[string][]domain.SatelliteConfig)
	allSchedulers := make([]domain.SatelliteConfig, 0, len(activeSchedulers))
	for _, s := range activeSchedulers {
		r := s.Realm
		if r == "" {
			r = c.DefaultRealm
		}
		byRealm[r] = append(byRealm[r], s)
		allSchedulers = append(allSchedulers, s)
	}
	for r := range byRealm {
		sort.Slice(byRealm[r], func(i, j int) bool { return byRealm[r][i].Name < byRealm[r][j].Name })
	}
	sort.Slice(allSchedulers, func(i, j int) bool { return allSchedulers[i].Name < allSchedulers[j].Name })

	// Prepare canonical shared metadata template once; clone deeply per scheduler
	// so no two schedulers (or CompiledConfig) share mutable backing slices or maps.
	baseMeta := domain.RealmConfigSlice{
		ConfigHash:        c.Hash,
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

	planPtrs := make(map[string]*domain.RealmConfigSlice, len(allSchedulers))
	estHostsPerSched := (len(c.Hosts) / len(allSchedulers)) + 1
	estSvcsPerSched := (len(c.Services) / len(allSchedulers)) + 1
	for _, s := range allSchedulers {
		sl := baseMeta.Clone()
		sl.Realm = s.Realm
		sl.SchedulerName = s.Name
		sl.Hosts = make([]domain.Host, 0, estHostsPerSched)
		sl.Services = make([]domain.Service, 0, estSvcsPerSched)
		planPtrs[s.Name] = &sl
	}

	// Precompute realm -> scheduler pool and consistent ring with deterministic parent realm order.
	realmPool := make(map[string][]domain.SatelliteConfig, len(c.Realms)+2)
	poolRings := make(map[string]*consistentRing, len(c.Realms)+2)
	realmNames := make([]string, 0, len(c.Realms))
	for rn := range c.Realms {
		realmNames = append(realmNames, rn)
	}
	sort.Strings(realmNames)

	resolvePool := func(realm string) ([]domain.SatelliteConfig, *consistentRing) {
		if p, ok := realmPool[realm]; ok {
			return p, poolRings[poolKey(p)]
		}
		var p []domain.SatelliteConfig
		if direct := byRealm[realm]; len(direct) > 0 {
			p = direct
		} else {
			for _, parentName := range realmNames {
				r := c.Realms[parentName]
				for _, m := range r.RealmMembers {
					if m == realm {
						if parentPool := byRealm[parentName]; len(parentPool) > 0 {
							p = parentPool
							break
						}
					}
				}
				if len(p) > 0 {
					break
				}
			}
		}
		if len(p) == 0 {
			if defPool := byRealm[c.DefaultRealm]; len(defPool) > 0 {
				p = defPool
			} else {
				p = allSchedulers
			}
		}
		realmPool[realm] = p
		pk := poolKey(p)
		ring, ok := poolRings[pk]
		if !ok {
			ring = newConsistentRing(p)
			poolRings[pk] = ring
		}
		return p, ring
	}

	hostOwner := make(map[string]string, len(c.Hosts))
	hostNames := make([]string, 0, len(c.Hosts))
	for name := range c.Hosts {
		hostNames = append(hostNames, name)
	}
	sort.Strings(hostNames)

	for _, name := range hostNames {
		h := c.Hosts[name]
		pool, ring := resolvePool(h.Realm)
		var owner string
		if len(pool) == 1 || ring == nil {
			owner = pool[0].Name
		} else {
			owner = ring.owner(name)
		}
		hostOwner[name] = owner
		sl := planPtrs[owner]
		sl.Hosts = append(sl.Hosts, h.Clone())
	}

	svcKeys := make([]domain.ServiceKey, 0, len(c.Services))
	for k := range c.Services {
		svcKeys = append(svcKeys, k)
	}
	slices.SortFunc(svcKeys, compareServiceKeys)

	fallbackOwner := allSchedulers[0].Name
	for _, k := range svcKeys {
		svc := c.Services[k]
		owner := hostOwner[svc.HostName]
		if owner == "" {
			owner = fallbackOwner
		}
		sl := planPtrs[owner]
		sl.Services = append(sl.Services, svc.Clone())
	}

	// Route dependencies and escalations in a single O(D + E) pass using hostOwner,
	// cloning each record so schedulers never share mutable criteria/contact slices.
	for _, hd := range c.HostDeps {
		o1 := hostOwner[hd.HostName]
		o2 := hostOwner[hd.DependentHostName]
		if o1 != "" {
			planPtrs[o1].HostDependencies = append(planPtrs[o1].HostDependencies, hd.Clone())
		}
		if o2 != "" && o2 != o1 {
			planPtrs[o2].HostDependencies = append(planPtrs[o2].HostDependencies, hd.Clone())
		}
	}
	for _, sd := range c.ServiceDeps {
		o1 := hostOwner[sd.HostName]
		o2 := hostOwner[sd.DependentHostName]
		if o1 != "" {
			planPtrs[o1].ServiceDependencies = append(planPtrs[o1].ServiceDependencies, sd.Clone())
		}
		if o2 != "" && o2 != o1 {
			planPtrs[o2].ServiceDependencies = append(planPtrs[o2].ServiceDependencies, sd.Clone())
		}
	}
	for _, he := range c.HostEscs {
		if o := hostOwner[he.HostName]; o != "" {
			planPtrs[o].HostEscalations = append(planPtrs[o].HostEscalations, he.Clone())
		}
	}
	for _, se := range c.ServiceEscs {
		if o := hostOwner[se.HostName]; o != "" {
			planPtrs[o].ServiceEscalations = append(planPtrs[o].ServiceEscalations, se.Clone())
		}
	}

	for owner, sl := range planPtrs {
		plan[owner] = *sl
	}

	return plan
}

func poolKey(pool []domain.SatelliteConfig) string {
	if len(pool) == 1 {
		return pool[0].Name
	}
	var b strings.Builder
	for i, s := range pool {
		if i > 0 {
			b.WriteByte(0)
		}
		b.WriteString(s.Name)
	}
	return b.String()
}

func compareServiceKeys(a, b domain.ServiceKey) int {
	if c := cmp.Compare(a.HostName, b.HostName); c != 0 {
		return c
	}
	return cmp.Compare(a.Description, b.Description)
}

func sortedMapValues[T any](m map[string]T) []T {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]T, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}
