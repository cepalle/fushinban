// SPDX-License-Identifier: AGPL-3.0-or-later

package graph

import (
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
	From GraphNodeID `json:"from"`
	To   GraphNodeID `json:"to"`
	Kind string      `json:"kind"` // "parent", "host_service", "host_dependency", "service_dependency", "bp_rule"
}

// DependencyGraph stores upstream and downstream adjacency lists.
type DependencyGraph struct {
	nodes      map[GraphNodeID]bool
	upstream   map[GraphNodeID][]Edge // node -> edges where edge.To == node
	downstream map[GraphNodeID][]Edge // node -> edges where edge.From == node
	parents    map[string][]string    // child host -> parent hosts
	edges      []Edge
	edgeSet    map[Edge]bool
}

// New builds a DependencyGraph from compiled config objects and parsed bp_rule dependencies.
func New(
	hosts []domain.Host,
	services []domain.Service,
	hostDeps []domain.HostDependency,
	svcDeps []domain.ServiceDependency,
	bpDeps map[domain.ServiceKey][]bprule.NodeID,
) *DependencyGraph {
	g := &DependencyGraph{
		nodes:      make(map[GraphNodeID]bool),
		upstream:   make(map[GraphNodeID][]Edge),
		downstream: make(map[GraphNodeID][]Edge),
		parents:    make(map[string][]string),
		edgeSet:    make(map[Edge]bool),
	}

	for _, h := range hosts {
		id := HostNode(h.Name)
		g.nodes[id] = true
		for _, p := range h.Parents {
			g.parents[h.Name] = append(g.parents[h.Name], p)
			g.addEdge(HostNode(p), id, "parent")
		}
	}

	for _, s := range services {
		sid := ServiceNode(s.HostName, s.Description)
		g.nodes[sid] = true
		if s.BPRule == "" {
			g.addEdge(HostNode(s.HostName), sid, "host_service")
		}
	}

	for _, hd := range hostDeps {
		g.addEdge(HostNode(hd.HostName), HostNode(hd.DependentHostName), "host_dependency")
	}

	for _, sd := range svcDeps {
		g.addEdge(
			ServiceNode(sd.HostName, sd.ServiceDescription),
			ServiceNode(sd.DependentHostName, sd.DependentServiceDescription),
			"service_dependency",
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
			g.addEdge(src, target, "bp_rule")
		}
	}

	return g
}

func (g *DependencyGraph) addEdge(from, to GraphNodeID, kind string) {
	if from == to {
		return
	}
	e := Edge{From: from, To: to, Kind: kind}
	if g.edgeSet[e] {
		return
	}
	g.edgeSet[e] = true
	g.nodes[from] = true
	g.nodes[to] = true
	g.edges = append(g.edges, e)
	g.downstream[from] = append(g.downstream[from], e)
	g.upstream[to] = append(g.upstream[to], e)
}

// Edges returns a copy of all directed edges in the graph.
func (g *DependencyGraph) Edges() []Edge {
	out := make([]Edge, len(g.edges))
	copy(out, g.edges)
	return out
}

// ParentsOf returns parent host names for hostName.
func (g *DependencyGraph) ParentsOf(hostName string) []string {
	return g.parents[hostName]
}

// AnalysisResult reports nodes modified by reachability and impact analysis.
type AnalysisResult struct {
	ChangedHosts    []string
	ChangedServices []domain.ServiceKey
}

// Analyze updates IsProblem, IsImpact, SourceProblems, Impacts, EffectiveBusinessImpact,
// and host UNREACHABLE reachability across all hosts and services.
func Analyze(
	g *DependencyGraph,
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
) AnalysisResult {
	if g == nil {
		return AnalysisResult{}
	}

	// Capture old snapshots to report precisely which entities changed.
	type hostSnap struct {
		state   domain.HostState
		isProb  bool
		isImp   bool
		effBI   domain.BusinessImpact
		sources string
		impacts string
	}
	oldHosts := make(map[string]hostSnap, len(hosts))
	for name, h := range hosts {
		oldHosts[name] = hostSnap{
			state: h.State, isProb: h.IsProblem, isImp: h.IsImpact,
			effBI:   h.EffectiveBusinessImpact,
			sources: joinKey(h.SourceProblems),
			impacts: joinKey(h.Impacts),
		}
	}
	type svcSnap struct {
		isProb  bool
		isImp   bool
		effBI   domain.BusinessImpact
		sources string
		impacts string
	}
	oldSvcs := make(map[domain.ServiceKey]svcSnap, len(services))
	for k, s := range services {
		oldSvcs[k] = svcSnap{
			isProb: s.IsProblem, isImp: s.IsImpact,
			effBI:   s.EffectiveBusinessImpact,
			sources: joinKey(s.SourceProblems),
			impacts: joinKey(s.Impacts),
		}
	}

	// Step 1: Detect host UNREACHABLE state when all parents are DOWN or UNREACHABLE.
	// Iterate until fixed point so multi-hop chains propagate cleanly.
	for range len(hosts) + 1 {
		changed := false
		for name, h := range hosts {
			if h.State == domain.HostUp || h.State == domain.HostPending {
				continue
			}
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

	// Reset impact fields before recomputing.
	for _, h := range hosts {
		h.IsProblem = false
		h.IsImpact = false
		h.SourceProblems = nil
		h.Impacts = nil
		h.EffectiveBusinessImpact = h.BusinessImpact
	}
	for _, s := range services {
		s.IsProblem = false
		s.IsImpact = false
		s.SourceProblems = nil
		s.Impacts = nil
		s.EffectiveBusinessImpact = s.BusinessImpact
	}

	isNodeProblem := func(id GraphNodeID) bool {
		if id.ObjectType == domain.ObjectHost {
			if h, ok := hosts[id.HostName]; ok {
				return h.State.IsProblem()
			}
			return false
		}
		if s, ok := services[domain.ServiceKey{HostName: id.HostName, Description: id.ServiceDesc}]; ok {
			return s.State.IsProblem()
		}
		return false
	}

	baseBI := func(id GraphNodeID) domain.BusinessImpact {
		if id.ObjectType == domain.ObjectHost {
			if h, ok := hosts[id.HostName]; ok {
				return h.BusinessImpact
			}
		} else if s, ok := services[domain.ServiceKey{HostName: id.HostName, Description: id.ServiceDesc}]; ok {
			return s.BusinessImpact
		}
		return domain.ImpactMinimal
	}

	// Step 2: Classify every unhealthy node as Root Problem vs Impact.
	// A node is a Root Problem iff no upstream problem node can reach it via problem edges.
	rootProblems := make(map[GraphNodeID]bool)
	unhealthyNodes := make([]GraphNodeID, 0)
	for id := range g.nodes {
		if isNodeProblem(id) {
			unhealthyNodes = append(unhealthyNodes, id)
		}
	}

	for _, id := range unhealthyNodes {
		if !hasUpstreamProblem(g, id, isNodeProblem) {
			rootProblems[id] = true
		}
	}
	// Collect cycle nodes lacking any external root before mutating rootProblems
	// so behavior is deterministic regardless of map iteration order.
	var cycleRoots []GraphNodeID
	for _, id := range unhealthyNodes {
		if rootProblems[id] {
			continue
		}
		sources := findUpstreamRoots(g, id, isNodeProblem, rootProblems)
		if len(sources) == 0 {
			cycleRoots = append(cycleRoots, id)
		}
	}
	for _, id := range cycleRoots {
		rootProblems[id] = true
	}

	// Step 3: Populate SourceProblems on Impacts, Impacts on Root Problems, and propagate EffectiveBusinessImpact.
	for root := range rootProblems {
		impacted := collectDownstreamProblems(g, root, isNodeProblem)
		maxBI := baseBI(root)
		impactNames := make([]string, 0, len(impacted))

		for _, imp := range impacted {
			impactNames = append(impactNames, imp.String())
			if bi := baseBI(imp); bi > maxBI {
				maxBI = bi
			}
			// Append root as source problem on impacted node.
			if imp.ObjectType == domain.ObjectHost {
				if h, ok := hosts[imp.HostName]; ok {
					h.IsImpact = true
					h.SourceProblems = appendUnique(h.SourceProblems, root.String())
				}
			} else if s, ok := services[domain.ServiceKey{HostName: imp.HostName, Description: imp.ServiceDesc}]; ok {
				s.IsImpact = true
				s.SourceProblems = appendUnique(s.SourceProblems, root.String())
			}
		}
		sort.Strings(impactNames)

		if root.ObjectType == domain.ObjectHost {
			if h, ok := hosts[root.HostName]; ok {
				h.IsProblem = true
				h.IsImpact = false
				h.Impacts = impactNames
				h.EffectiveBusinessImpact = maxBI
			}
		} else if s, ok := services[domain.ServiceKey{HostName: root.HostName, Description: root.ServiceDesc}]; ok {
			s.IsProblem = true
			s.IsImpact = false
			s.Impacts = impactNames
			s.EffectiveBusinessImpact = maxBI
		}
	}

	// Sort SourceProblems for deterministic JSON/diff comparisons.
	for _, h := range hosts {
		if len(h.SourceProblems) > 1 {
			sort.Strings(h.SourceProblems)
		}
	}
	for _, s := range services {
		if len(s.SourceProblems) > 1 {
			sort.Strings(s.SourceProblems)
		}
	}

	var res AnalysisResult
	for name, h := range hosts {
		prev := oldHosts[name]
		if prev.state != h.State || prev.isProb != h.IsProblem || prev.isImp != h.IsImpact ||
			prev.effBI != h.EffectiveBusinessImpact || prev.sources != joinKey(h.SourceProblems) ||
			prev.impacts != joinKey(h.Impacts) {
			res.ChangedHosts = append(res.ChangedHosts, name)
		}
	}
	for k, s := range services {
		prev := oldSvcs[k]
		if prev.isProb != s.IsProblem || prev.isImp != s.IsImpact ||
			prev.effBI != s.EffectiveBusinessImpact || prev.sources != joinKey(s.SourceProblems) ||
			prev.impacts != joinKey(s.Impacts) {
			res.ChangedServices = append(res.ChangedServices, k)
		}
	}
	sort.Strings(res.ChangedHosts)
	return res
}

func hasUpstreamProblem(g *DependencyGraph, start GraphNodeID, isProblem func(GraphNodeID) bool) bool {
	visited := map[GraphNodeID]bool{start: true}
	queue := []GraphNodeID{start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, edge := range g.upstream[cur] {
			if visited[edge.From] {
				continue
			}
			visited[edge.From] = true
			if isProblem(edge.From) {
				return true
			}
		}
	}
	return false
}

func findUpstreamRoots(g *DependencyGraph, start GraphNodeID, isProblem func(GraphNodeID) bool, roots map[GraphNodeID]bool) []GraphNodeID {
	visited := map[GraphNodeID]bool{start: true}
	queue := []GraphNodeID{start}
	var out []GraphNodeID
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, edge := range g.upstream[cur] {
			if visited[edge.From] {
				continue
			}
			visited[edge.From] = true
			if !isProblem(edge.From) {
				continue
			}
			if roots[edge.From] {
				out = append(out, edge.From)
			}
			queue = append(queue, edge.From)
		}
	}
	return out
}

func collectDownstreamProblems(g *DependencyGraph, root GraphNodeID, isProblem func(GraphNodeID) bool) []GraphNodeID {
	visited := map[GraphNodeID]bool{root: true}
	queue := []GraphNodeID{root}
	var out []GraphNodeID
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, edge := range g.downstream[cur] {
			if visited[edge.To] {
				continue
			}
			visited[edge.To] = true
			if !isProblem(edge.To) {
				continue
			}
			out = append(out, edge.To)
			queue = append(queue, edge.To)
		}
	}
	return out
}

func appendUnique(slice []string, item string) []string {
	for _, s := range slice {
		if s == item {
			return slice
		}
	}
	return append(slice, item)
}

func joinKey(items []string) string {
	if len(items) == 0 {
		return ""
	}
	out := items[0]
	for i := 1; i < len(items); i++ {
		out += "|" + items[i]
	}
	return out
}
