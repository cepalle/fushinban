// SPDX-License-Identifier: AGPL-3.0-or-later

package graph

import (
	"cmp"
	"slices"
	"sort"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
)

// GraphNodeID canonically identifies a host ("host:<name>") or service ("service:<host>/<desc>").
type GraphNodeID struct {
	ObjectType  domain.ObjectType `json:"object_type"`
	HostName    string            `json:"host_name"`
	ServiceDesc string            `json:"service_desc,omitempty"`
}

func HostNode(name string) GraphNodeID {
	return GraphNodeID{ObjectType: domain.ObjectHost, HostName: name}
}

func ServiceNode(host, desc string) GraphNodeID {
	return GraphNodeID{ObjectType: domain.ObjectService, HostName: host, ServiceDesc: desc}
}

func (id GraphNodeID) String() string {
	if id.ObjectType == domain.ObjectService {
		return id.HostName + "/" + id.ServiceDesc
	}
	return id.HostName
}

// Edge describes a directed causal dependency: From impacts To.
type Edge struct {
	From GraphNodeID     `json:"from"`
	To   GraphNodeID     `json:"to"`
	Kind domain.EdgeKind `json:"kind"` // "parent", "host_service", "host_dependency", "service_dependency", "bp_rule"
}

// DependencyGraph stores dense integer-indexed upstream and downstream adjacency
// lists compiled once at configuration load for O(U + E_U) impact analysis.
type DependencyGraph struct {
	nodeIndex   map[GraphNodeID]uint32
	nodeIDs     []GraphNodeID
	nodeStrs    []string
	nodeSvcKeys []domain.ServiceKey // valid when nodeIDs[i].ObjectType == ObjectService
	upIdx       [][]uint32          // dense upstream adjacency (node -> incoming nodes)
	downIdx     [][]uint32          // dense downstream adjacency (node -> outgoing nodes)
	parents     map[string][]string // child host -> parent hosts
	edges       []Edge
	edgeSet     map[Edge]struct{}
}

// New builds a DependencyGraph from compiled config objects and parsed bp_rule dependencies.
func New(
	hosts []domain.Host,
	services []domain.Service,
	hostDeps []domain.HostDependency,
	svcDeps []domain.ServiceDependency,
	bpDeps map[domain.ServiceKey][]bprule.NodeID,
) *DependencyGraph {
	estNodes := len(hosts) + len(services) + 16
	g := &DependencyGraph{
		nodeIndex:   make(map[GraphNodeID]uint32, estNodes),
		nodeIDs:     make([]GraphNodeID, 0, estNodes),
		nodeStrs:    make([]string, 0, estNodes),
		nodeSvcKeys: make([]domain.ServiceKey, 0, estNodes),
		upIdx:       make([][]uint32, 0, estNodes),
		downIdx:     make([][]uint32, 0, estNodes),
		parents:     make(map[string][]string, len(hosts)),
		edges:       make([]Edge, 0, estNodes),
		edgeSet:     make(map[Edge]struct{}, estNodes),
	}

	for _, h := range hosts {
		id := HostNode(h.Name)
		g.internNode(id)
		if len(h.Parents) > 0 {
			g.parents[h.Name] = append(g.parents[h.Name], h.Parents...)
			for _, p := range h.Parents {
				g.addEdge(HostNode(p), id, domain.EdgeKindParent)
			}
		}
	}

	for _, s := range services {
		sid := ServiceNode(s.HostName, s.Description)
		g.internNode(sid)
		if s.BPRule == "" {
			g.addEdge(HostNode(s.HostName), sid, domain.EdgeKindHostService)
		}
	}

	for _, hd := range hostDeps {
		g.addEdge(HostNode(hd.HostName), HostNode(hd.DependentHostName), domain.EdgeKindHostDependency)
	}

	for _, sd := range svcDeps {
		g.addEdge(
			ServiceNode(sd.HostName, sd.ServiceDescription),
			ServiceNode(sd.DependentHostName, sd.DependentServiceDescription),
			domain.EdgeKindServiceDependency,
		)
	}

	for key, refs := range bpDeps {
		target := ServiceNode(key.HostName, key.Description)
		for _, ref := range refs {
			var src GraphNodeID
			if ref.IsService() {
				src = ServiceNode(ref.HostName, ref.ServiceDesc)
			} else {
				src = HostNode(ref.HostName)
			}
			g.addEdge(src, target, domain.EdgeKindBPRule)
		}
	}

	// Free edgeSet after construction; edges slice holds canonical edge list.
	g.edgeSet = nil
	return g
}

func (g *DependencyGraph) internNode(id GraphNodeID) uint32 {
	if idx, ok := g.nodeIndex[id]; ok {
		return idx
	}
	idx := uint32(len(g.nodeIDs))
	g.nodeIndex[id] = idx
	g.nodeIDs = append(g.nodeIDs, id)
	g.nodeStrs = append(g.nodeStrs, id.String())
	if id.ObjectType == domain.ObjectService {
		g.nodeSvcKeys = append(g.nodeSvcKeys, domain.ServiceKey{HostName: id.HostName, Description: id.ServiceDesc})
	} else {
		g.nodeSvcKeys = append(g.nodeSvcKeys, domain.ServiceKey{})
	}
	g.upIdx = append(g.upIdx, nil)
	g.downIdx = append(g.downIdx, nil)
	return idx
}

func (g *DependencyGraph) addEdge(from, to GraphNodeID, kind domain.EdgeKind) {
	if from == to {
		return
	}
	e := Edge{From: from, To: to, Kind: kind}
	if _, exists := g.edgeSet[e]; exists {
		return
	}
	g.edgeSet[e] = struct{}{}
	u := g.internNode(from)
	v := g.internNode(to)
	g.edges = append(g.edges, e)
	g.downIdx[u] = append(g.downIdx[u], v)
	g.upIdx[v] = append(g.upIdx[v], u)
}

// Edges returns a copy of all directed edges in the graph.
func (g *DependencyGraph) Edges() []Edge {
	out := make([]Edge, len(g.edges))
	copy(out, g.edges)
	return out
}

// ParentsOf returns a defensive copy of parent host names for hostName.
func (g *DependencyGraph) ParentsOf(hostName string) []string {
	parents := g.parents[hostName]
	if len(parents) == 0 {
		return nil
	}
	out := make([]string, len(parents))
	copy(out, parents)
	return out
}

// AnalysisResult reports nodes modified by reachability and impact analysis.
type AnalysisResult struct {
	ChangedHosts    []string
	ChangedServices []domain.ServiceKey
}

// Analyze updates IsProblem, IsImpact, SourceProblems, Impacts, EffectiveBusinessImpact,
// and host UNREACHABLE reachability across all hosts and services in O(V + U + E_U) time
// (with an O(V) zero-allocation fast path when all nodes are healthy and clean).
func Analyze(
	g *DependencyGraph,
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
) AnalysisResult {
	if g == nil {
		return AnalysisResult{}
	}

	// Fast-path scan: collect only unhealthy hosts/services AND any objects that
	// currently hold stale impact/problem metadata needing cleanup or diffing.
	type hostSnap struct {
		state   domain.HostState
		isProb  bool
		isImp   bool
		effBI   domain.BusinessImpact
		sources []string
		impacts []string
	}
	type svcSnap struct {
		isProb  bool
		isImp   bool
		effBI   domain.BusinessImpact
		sources []string
		impacts []string
	}

	var unhealthyHostNames []string
	var touchedHosts map[string]hostSnap
	var touchedSvcs map[domain.ServiceKey]svcSnap

	recordHost := func(name string, h *domain.HostStatus) {
		if touchedHosts == nil {
			touchedHosts = make(map[string]hostSnap, 16)
		}
		if _, exists := touchedHosts[name]; !exists {
			touchedHosts[name] = hostSnap{
				state:   h.State,
				isProb:  h.IsProblem,
				isImp:   h.IsImpact,
				effBI:   h.EffectiveBusinessImpact,
				sources: h.SourceProblems,
				impacts: h.Impacts,
			}
		}
	}
	recordSvc := func(k domain.ServiceKey, s *domain.ServiceStatus) {
		if touchedSvcs == nil {
			touchedSvcs = make(map[domain.ServiceKey]svcSnap, 32)
		}
		if _, exists := touchedSvcs[k]; !exists {
			touchedSvcs[k] = svcSnap{
				isProb:  s.IsProblem,
				isImp:   s.IsImpact,
				effBI:   s.EffectiveBusinessImpact,
				sources: s.SourceProblems,
				impacts: s.Impacts,
			}
		}
	}

	hasAnyUnhealthySvc := false
	for name, h := range hosts {
		isProb := h.State.IsProblem()
		isDirty := isProb || h.IsProblem || h.IsImpact || len(h.SourceProblems) > 0 ||
			len(h.Impacts) > 0 || h.EffectiveBusinessImpact != h.BusinessImpact
		if isDirty {
			recordHost(name, h)
		}
		if isProb {
			unhealthyHostNames = append(unhealthyHostNames, name)
		}
	}
	for k, s := range services {
		isProb := s.State.IsProblem()
		isDirty := isProb || s.IsProblem || s.IsImpact || len(s.SourceProblems) > 0 ||
			len(s.Impacts) > 0 || s.EffectiveBusinessImpact != s.BusinessImpact
		if isDirty {
			recordSvc(k, s)
		}
		if isProb {
			hasAnyUnhealthySvc = true
		}
	}

	// Zero-allocation steady-state exit when everything is healthy and already clean.
	if len(touchedHosts) == 0 && len(touchedSvcs) == 0 {
		return AnalysisResult{}
	}

	// Step 1: Detect host UNREACHABLE state when all parents are DOWN or UNREACHABLE.
	// Only iterates over unhealthyHostNames (O(U_h * deg) instead of O(H^2)).
	if len(unhealthyHostNames) > 0 {
		for range len(unhealthyHostNames) + 1 {
			changed := false
			for _, name := range unhealthyHostNames {
				h := hosts[name]
				parents := g.parents[name]
				if len(parents) == 0 {
					if h.State == domain.HostUnreachable {
						h.State = domain.HostDown
						changed = true
					}
					continue
				}
				allParentsDown := true
				hasKnownParent := false
				for _, p := range parents {
					ps, ok := hosts[p]
					if !ok {
						continue
					}
					hasKnownParent = true
					if !ps.State.IsProblem() {
						allParentsDown = false
						break
					}
				}
				if hasKnownParent && allParentsDown && h.State != domain.HostUnreachable {
					h.State = domain.HostUnreachable
					changed = true
				} else if !allParentsDown && h.State == domain.HostUnreachable {
					h.State = domain.HostDown
					changed = true
				}
			}
			if !changed {
				break
			}
		}
	}

	// Reset impact fields ONLY on touched hosts/services.
	for name := range touchedHosts {
		h := hosts[name]
		h.IsProblem = false
		h.IsImpact = false
		h.SourceProblems = nil
		h.Impacts = nil
		h.EffectiveBusinessImpact = h.BusinessImpact
	}
	for k := range touchedSvcs {
		s := services[k]
		s.IsProblem = false
		s.IsImpact = false
		s.SourceProblems = nil
		s.Impacts = nil
		s.EffectiveBusinessImpact = s.BusinessImpact
	}

	if len(unhealthyHostNames) > 0 || hasAnyUnhealthySvc {
		nNodes := len(g.nodeIDs)
		// Bitset/byte-array flags over dense node indices (O(1) array lookup, zero map hashing).
		isProbNode := make([]bool, nNodes)
		unhealthyIdx := make([]uint32, 0, len(unhealthyHostNames)+len(touchedSvcs))

		for _, name := range unhealthyHostNames {
			if idx, ok := g.nodeIndex[HostNode(name)]; ok {
				isProbNode[idx] = true
				unhealthyIdx = append(unhealthyIdx, idx)
			}
		}
		for k := range touchedSvcs {
			if s := services[k]; s != nil && s.State.IsProblem() {
				if idx, ok := g.nodeIndex[ServiceNode(k.HostName, k.Description)]; ok {
					isProbNode[idx] = true
					unhealthyIdx = append(unhealthyIdx, idx)
				}
			}
		}

		// Step 2: Classify Root Problems vs Impacts in strict O(U + E_U) time.
		// Phase 2a: Direct roots = unhealthy nodes with no unhealthy direct upstream neighbor.
		isRoot := make([]bool, nNodes)
		var roots []uint32
		queue := make([]uint32, 0, len(unhealthyIdx))
		reachableFromRoot := make([]bool, nNodes)

		for _, u := range unhealthyIdx {
			hasUpProb := false
			for _, up := range g.upIdx[u] {
				if isProbNode[up] {
					hasUpProb = true
					break
				}
			}
			if !hasUpProb {
				isRoot[u] = true
				roots = append(roots, u)
				reachableFromRoot[u] = true
				queue = append(queue, u)
			}
		}

		// Phase 2b: Single multi-source forward BFS from direct roots in O(U + E_U).
		// Any unhealthy node NOT reached cannot reach any direct root upstream (i.e. pure cycle
		// or downstream of a pure cycle) — mathematically identical to len(findUpstreamRoots)==0!
		for head := 0; head < len(queue); head++ {
			cur := queue[head]
			for _, nxt := range g.downIdx[cur] {
				if isProbNode[nxt] && !reachableFromRoot[nxt] {
					reachableFromRoot[nxt] = true
					queue = append(queue, nxt)
				}
			}
		}
		for _, u := range unhealthyIdx {
			if !reachableFromRoot[u] {
				isRoot[u] = true
				roots = append(roots, u)
			}
		}

		// Step 3: Downstream propagation per root using generation-stamped scratch arrays (zero map allocs).
		baseBI := func(idx uint32) domain.BusinessImpact {
			id := g.nodeIDs[idx]
			if id.ObjectType == domain.ObjectHost {
				if h, ok := hosts[id.HostName]; ok {
					return h.BusinessImpact
				}
			} else if s, ok := services[g.nodeSvcKeys[idx]]; ok {
				return s.BusinessImpact
			}
			return domain.ImpactMinimal
		}

		visitedGen := make([]uint32, nNodes)
		var gen uint32
		impactedBuf := make([]uint32, 0, 32)

		for _, root := range roots {
			gen++
			visitedGen[root] = gen
			queue = queue[:0]
			queue = append(queue, root)
			impactedBuf = impactedBuf[:0]

			for head := 0; head < len(queue); head++ {
				cur := queue[head]
				for _, nxt := range g.downIdx[cur] {
					if visitedGen[nxt] == gen || !isProbNode[nxt] {
						continue
					}
					visitedGen[nxt] = gen
					impactedBuf = append(impactedBuf, nxt)
					queue = append(queue, nxt)
				}
			}

			rootStr := g.nodeStrs[root]
			maxBI := baseBI(root)
			var impactNames []string
			if len(impactedBuf) > 0 {
				impactNames = make([]string, 0, len(impactedBuf))
				for _, imp := range impactedBuf {
					impactNames = append(impactNames, g.nodeStrs[imp])
					if bi := baseBI(imp); bi > maxBI {
						maxBI = bi
					}
					impID := g.nodeIDs[imp]
					if impID.ObjectType == domain.ObjectHost {
						if h, ok := hosts[impID.HostName]; ok {
							h.IsImpact = true
							h.SourceProblems = appendUnique(h.SourceProblems, rootStr)
						}
					} else if s, ok := services[g.nodeSvcKeys[imp]]; ok {
						s.IsImpact = true
						s.SourceProblems = appendUnique(s.SourceProblems, rootStr)
					}
				}
				sort.Strings(impactNames)
			}

			rootID := g.nodeIDs[root]
			if rootID.ObjectType == domain.ObjectHost {
				if h, ok := hosts[rootID.HostName]; ok {
					h.IsProblem = true
					h.IsImpact = false
					h.Impacts = impactNames
					h.EffectiveBusinessImpact = maxBI
				}
			} else if s, ok := services[g.nodeSvcKeys[root]]; ok {
				s.IsProblem = true
				s.IsImpact = false
				s.Impacts = impactNames
				s.EffectiveBusinessImpact = maxBI
			}
		}

		// Sort SourceProblems only on touched objects that have >1 source.
		for name := range touchedHosts {
			if h := hosts[name]; len(h.SourceProblems) > 1 {
				sort.Strings(h.SourceProblems)
			}
		}
		for k := range touchedSvcs {
			if s := services[k]; len(s.SourceProblems) > 1 {
				sort.Strings(s.SourceProblems)
			}
		}
	}

	var res AnalysisResult
	for name, prev := range touchedHosts {
		h := hosts[name]
		if prev.state != h.State || prev.isProb != h.IsProblem || prev.isImp != h.IsImpact ||
			prev.effBI != h.EffectiveBusinessImpact || !slices.Equal(prev.sources, h.SourceProblems) ||
			!slices.Equal(prev.impacts, h.Impacts) {
			res.ChangedHosts = append(res.ChangedHosts, name)
		}
	}
	for k, prev := range touchedSvcs {
		s := services[k]
		if prev.isProb != s.IsProblem || prev.isImp != s.IsImpact ||
			prev.effBI != s.EffectiveBusinessImpact || !slices.Equal(prev.sources, s.SourceProblems) ||
			!slices.Equal(prev.impacts, s.Impacts) {
			res.ChangedServices = append(res.ChangedServices, k)
		}
	}
	sort.Strings(res.ChangedHosts)
	slices.SortFunc(res.ChangedServices, func(a, b domain.ServiceKey) int {
		if c := cmp.Compare(a.HostName, b.HostName); c != 0 {
			return c
		}
		return cmp.Compare(a.Description, b.Description)
	})
	return res
}

func appendUnique(slice []string, item string) []string {
	for _, s := range slice {
		if s == item {
			return slice
		}
	}
	return append(slice, item)
}
