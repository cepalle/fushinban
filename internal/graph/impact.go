// SPDX-License-Identifier: AGPL-3.0-or-later

package graph

import (
	"cmp"
	"math/bits"
	"slices"
	"sync"
	"time"

	"github.com/cepalle/fushinban/internal/bprule"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/timeperiod"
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

func compareNodeID(a, b GraphNodeID) int {
	if c := cmp.Compare(a.ObjectType, b.ObjectType); c != 0 {
		return c
	}
	if c := cmp.Compare(a.HostName, b.HostName); c != 0 {
		return c
	}
	return cmp.Compare(a.ServiceDesc, b.ServiceDesc)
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

type depEdgeCond struct {
	period          string
	failureCriteria []string
}

type tarjanFrame struct {
	node    uint32
	edgePos int
}

const (
	edgeMaskParent uint8 = 1 << iota
	edgeMaskHostService
	edgeMaskHostDep
	edgeMaskSvcDep
	edgeMaskBPRule

	edgeMaskUnconditional = edgeMaskParent | edgeMaskHostService | edgeMaskBPRule
	edgeMaskConditional   = edgeMaskHostDep | edgeMaskSvcDep

	scratchShrinkThreshold = 4096

	// MaxStoredImpacts bounds materialized HostStatus.Impacts / ServiceStatus.Impacts slices
	// per root problem so large core-router outages (e.g. 250k services) cannot attach huge
	// []string slices to status records while keeping IsProblem, IsImpact, and
	// EffectiveBusinessImpact 100% exact.
	MaxStoredImpacts = 512

	// MaxStoredSourceProblems bounds materialized SourceProblems slices per impacted node.
	MaxStoredSourceProblems = 512
)

func edgeKindToMask(kind domain.EdgeKind) uint8 {
	switch kind {
	case domain.EdgeKindParent:
		return edgeMaskParent
	case domain.EdgeKindHostService:
		return edgeMaskHostService
	case domain.EdgeKindHostDependency:
		return edgeMaskHostDep
	case domain.EdgeKindServiceDependency:
		return edgeMaskSvcDep
	case domain.EdgeKindBPRule:
		return edgeMaskBPRule
	default:
		return 0
	}
}

func edgePairKey(u, v uint32) uint64 {
	return (uint64(u) << 32) | uint64(v)
}

// DependencyGraph stores dense integer-indexed upstream and downstream adjacency
// lists compiled once at configuration load for O(U + E_U) impact analysis.
// Hosts occupy contiguous indices [0..numHosts) before services so host-only
// reachability structures scale with host count rather than total node count.
// Reusable scratch buffers are guarded by mu for concurrent Analyze/AnalyzeAt calls.
type DependencyGraph struct {
	nodeIndex         map[GraphNodeID]uint32
	nodeIDs           []GraphNodeID
	nodeStrs          []string
	nodeSvcKeys       []domain.ServiceKey // valid when nodeIDs[i].ObjectType == ObjectService
	numHosts          int                 // hosts occupy dense indices [0..numHosts)
	upIdx             [][]uint32          // dense upstream adjacency (node -> incoming nodes)
	downIdx           [][]uint32          // dense downstream adjacency (node -> outgoing nodes)
	depEdgeMeta       map[uint64]int32    // sparse (u<<32|v) -> index into depMeta for conditional-only edges
	depMeta           [][]depEdgeCond     // OR-list of dependency edge conditions per conditional (u, v)
	hasDepMeta        bool
	edgeKindOverrides map[uint64]uint8    // sparse (u<<32|v) -> edgeKindMask when actual kinds differ from default
	edgeCount         int                 // total directed edges across all kinds (for Edges() preallocation)
	parents           map[string][]string // child host -> parent hosts
	parentsIdx        [][]uint32          // dense host [0..numHosts) -> parent host node indices
	childrenIdx       [][]uint32          // dense host [0..numHosts) -> child host node indices
	depPeriodNodes    map[uint32]struct{} // endpoints of conditional dep edges with non-empty DependencyPeriod
	softStateDeps     *bool               // when explicitly false, evaluate conditional dep edges and parent reachability on LastHardState

	// Reusable scratch state protected by mu.
	mu               sync.Mutex
	lastFilterMinute int64
	isProbNode       []bool
	isRoot           []bool
	reachable        []bool
	inCycleCand      []bool
	visitedGen       []uint32
	gen              uint32
	hostReachQueue   []uint32
	hostReachGen     []uint32 // sized to numHosts
	hostReachStamp   uint32
	unhealthy        []uint32
	roots            []uint32
	queue            []uint32
	impactedBuf      []uint32
	cycleCand        []uint32
	// Lazily allocated Tarjan SCC buffers (only touched when pure cycles exist).
	sccIndex   []int32
	sccLow     []int32
	sccOnStack []bool
	sccStack   []uint32
	sccID      []int32
	sccFrames  []tarjanFrame
}

// hostImpacts reports whether a service suffers from the problems of its host.
func hostImpacts(s *domain.Service) bool { return s.BPRule == "" && !s.IgnoresHost }

// New builds a DependencyGraph from compiled config objects and parsed bp_rule dependencies. The
// key of the rule of a host has no description.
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
	}

	// Phase 1: Intern all HostNodes contiguously into [0..numHosts) before any ServiceNode
	// so parentsIdx, childrenIdx, and hostReachGen are sized to numHosts rather than nNodes.
	for _, h := range hosts {
		g.internNode(HostNode(h.Name))
		for _, p := range h.Parents {
			if p != h.Name {
				g.internNode(HostNode(p))
			}
		}
	}
	for _, s := range services {
		if hostImpacts(&s) {
			g.internNode(HostNode(s.HostName))
		}
	}
	for _, hd := range hostDeps {
		if hd.HostName != hd.DependentHostName {
			g.internNode(HostNode(hd.HostName))
			g.internNode(HostNode(hd.DependentHostName))
		}
	}
	for key, refs := range bpDeps {
		if key.Description == "" {
			g.internNode(HostNode(key.HostName))
		}
		for _, ref := range refs {
			if !ref.IsService() {
				g.internNode(HostNode(ref.HostName))
			}
		}
	}
	g.numHosts = len(g.nodeIDs)

	// Construction-only map tracking edge kinds per directed pair (u, v); freed on return.
	pairMask := make(map[uint64]uint8, estNodes)

	for _, h := range hosts {
		id := HostNode(h.Name)
		if len(h.Parents) > 0 {
			g.parents[h.Name] = append(g.parents[h.Name], h.Parents...)
			for _, p := range h.Parents {
				g.addEdge(pairMask, HostNode(p), id, domain.EdgeKindParent, nil)
			}
		}
	}

	for _, s := range services {
		sid := ServiceNode(s.HostName, s.Description)
		g.internNode(sid)
		if hostImpacts(&s) {
			g.addEdge(pairMask, HostNode(s.HostName), sid, domain.EdgeKindHostService, nil)
		}
		for _, p := range s.Parents {
			pid := ServiceNode(p.HostName, p.Description)
			if pid != sid {
				g.addEdge(pairMask, pid, sid, domain.EdgeKindParent, nil)
			}
		}
	}

	for _, hd := range hostDeps {
		cond := depEdgeCond{
			period:          hd.DependencyPeriod,
			failureCriteria: slices.Clone(hd.NotificationFailureCriteria),
		}
		g.addEdge(pairMask, HostNode(hd.HostName), HostNode(hd.DependentHostName), domain.EdgeKindHostDependency, &cond)
	}

	for _, sd := range svcDeps {
		cond := depEdgeCond{
			period:          sd.DependencyPeriod,
			failureCriteria: slices.Clone(sd.NotificationFailureCriteria),
		}
		g.addEdge(
			pairMask,
			ServiceNode(sd.HostName, sd.ServiceDescription),
			ServiceNode(sd.DependentHostName, sd.DependentServiceDescription),
			domain.EdgeKindServiceDependency,
			&cond,
		)
	}

	for key, refs := range bpDeps {
		target := HostNode(key.HostName)
		if key.Description != "" {
			target = ServiceNode(key.HostName, key.Description)
		}
		for _, ref := range refs {
			var src GraphNodeID
			if ref.IsService() {
				src = ServiceNode(ref.HostName, ref.ServiceDesc)
			} else {
				src = HostNode(ref.HostName)
			}
			g.addEdge(pairMask, src, target, domain.EdgeKindBPRule, nil)
		}
	}

	g.hasDepMeta = len(g.depEdgeMeta) > 0
	if !g.hasDepMeta {
		g.depEdgeMeta = nil
		g.depMeta = nil
	} else {
		for pk, metaIdx := range g.depEdgeMeta {
			for k := range g.depMeta[metaIdx] {
				if g.depMeta[metaIdx][k].period != "" {
					if g.depPeriodNodes == nil {
						g.depPeriodNodes = make(map[uint32]struct{})
					}
					g.depPeriodNodes[uint32(pk>>32)] = struct{}{}
					g.depPeriodNodes[uint32(pk)] = struct{}{}
					break
				}
			}
		}
	}

	// Compactly record only directed pairs whose edge kind bitmask differs from defaultEdgeMask
	// so Edges() can reconstruct exact edges on demand without retaining a dense []Edge slice.
	edgeCount := 0
	for pk, mask := range pairMask {
		edgeCount += bits.OnesCount8(mask)
		u := uint32(pk >> 32)
		v := uint32(pk)
		if mask != g.defaultEdgeMask(u, v) {
			if g.edgeKindOverrides == nil {
				g.edgeKindOverrides = make(map[uint64]uint8)
			}
			g.edgeKindOverrides[pk] = mask
		}
	}
	g.edgeCount = edgeCount

	nNodes := len(g.nodeIDs)
	g.isProbNode = make([]bool, nNodes)
	g.isRoot = make([]bool, nNodes)
	g.reachable = make([]bool, nNodes)
	g.visitedGen = make([]uint32, nNodes)
	g.hostReachGen = make([]uint32, g.numHosts)
	g.parentsIdx = make([][]uint32, g.numHosts)
	g.childrenIdx = make([][]uint32, g.numHosts)
	for child, ps := range g.parents {
		cIdx, ok := g.nodeIndex[HostNode(child)]
		if !ok || int(cIdx) >= g.numHosts {
			continue
		}
		for _, p := range ps {
			if pIdx, okP := g.nodeIndex[HostNode(p)]; okP && int(pIdx) < g.numHosts {
				g.parentsIdx[cIdx] = append(g.parentsIdx[cIdx], pIdx)
				g.childrenIdx[pIdx] = append(g.childrenIdx[pIdx], cIdx)
			}
		}
	}
	return g
}

func (g *DependencyGraph) nodeStateInfo(
	idx uint32,
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
	hardOnly bool,
) (isProb, isDirty bool) {
	id := g.nodeIDs[idx]
	if id.ObjectType == domain.ObjectHost {
		h, ok := hosts[id.HostName]
		if !ok || h == nil {
			return false, false
		}
		isProb = h.State.IsProblem()
		isDirty = isProb || (hardOnly && h.LastHardState.IsProblem()) ||
			h.IsProblem || h.IsImpact || len(h.SourceProblems) > 0 ||
			len(h.Impacts) > 0 || h.EffectiveBusinessImpact != h.BusinessImpact
		return isProb, isDirty
	}
	s, ok := services[g.nodeSvcKeys[idx]]
	if !ok || s == nil {
		return false, false
	}
	isProb = s.State.IsProblem()
	isDirty = isProb || (hardOnly && s.LastHardState.IsProblem()) ||
		s.IsProblem || s.IsImpact || len(s.SourceProblems) > 0 ||
		len(s.Impacts) > 0 || s.EffectiveBusinessImpact != s.BusinessImpact
	return isProb, isDirty
}

// AnalyzeAffected incrementally re-analyzes only the dirty-connected subgraph reachable from
// changedHosts/changedSvcs (plus any dirty endpoints of period-gated dependency edges when
// crossing a minute boundary), stopping traversal at healthy clean nodes so leaf changes in
// large rooted parent trees run in O(deg(changed)) instead of scanning the entire tree.
func AnalyzeAffected(
	g *DependencyGraph,
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
	periods *timeperiod.Evaluator,
	now time.Time,
	changedHosts []string,
	changedSvcs []domain.ServiceKey,
	activeDirtyHosts map[string]struct{},
	activeDirtySvcs map[domain.ServiceKey]struct{},
) AnalysisResult {
	if g == nil {
		return AnalysisResult{}
	}
	if periods != nil && now.IsZero() {
		now = time.Now().UTC()
	}
	filterDeps := periods != nil || !now.IsZero()
	if len(changedHosts) == 0 && len(changedSvcs) == 0 && len(activeDirtyHosts) == 0 && len(activeDirtySvcs) == 0 {
		return AnalysisResult{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()

	curMin := int64(0)
	minuteFlipped := false
	if filterDeps && !now.IsZero() {
		sec := now.Unix()
		if sec >= 0 {
			curMin = sec / 60
		} else {
			curMin = (sec - 59) / 60
		}
		if curMin != g.lastFilterMinute {
			minuteFlipped = true
			g.lastFilterMinute = curMin
		}
	}

	g.gen++
	if g.gen == 0 {
		clear(g.visitedGen)
		g.gen = 1
	}
	gen := g.gen
	g.queue = g.queue[:0]
	enqueue := func(idx uint32) {
		if g.visitedGen[idx] != gen {
			g.visitedGen[idx] = gen
			g.queue = append(g.queue, idx)
		}
	}

	for _, name := range changedHosts {
		if idx, ok := g.nodeIndex[HostNode(name)]; ok {
			enqueue(idx)
		}
	}
	for _, k := range changedSvcs {
		if idx, ok := g.nodeIndex[ServiceNode(k.HostName, k.Description)]; ok {
			enqueue(idx)
		}
	}
	if minuteFlipped && len(g.depPeriodNodes) > 0 {
		for name := range activeDirtyHosts {
			if idx, ok := g.nodeIndex[HostNode(name)]; ok {
				if _, hasP := g.depPeriodNodes[idx]; hasP {
					enqueue(idx)
				}
			}
		}
		for k := range activeDirtySvcs {
			if idx, ok := g.nodeIndex[ServiceNode(k.HostName, k.Description)]; ok {
				if _, hasP := g.depPeriodNodes[idx]; hasP {
					enqueue(idx)
				}
			}
		}
	}
	if len(g.queue) == 0 {
		return AnalysisResult{}
	}

	hardOnly := g.softStateDeps != nil && !*g.softStateDeps
	var unhealthyHostNames []string
	var touchedHosts map[string]hostImpactSnap
	var touchedSvcs map[domain.ServiceKey]svcImpactSnap
	hasAnyUnhealthySvc := false

	for head := 0; head < len(g.queue); head++ {
		u := g.queue[head]
		isProb, isDirty := g.nodeStateInfo(u, hosts, services, hardOnly)
		if isDirty {
			id := g.nodeIDs[u]
			if id.ObjectType == domain.ObjectHost {
				h := hosts[id.HostName]
				if touchedHosts == nil {
					touchedHosts = make(map[string]hostImpactSnap, 8)
				}
				touchedHosts[id.HostName] = hostImpactSnap{
					state:         h.State,
					lastHardState: h.LastHardState,
					isProb:        h.IsProblem,
					isImp:         h.IsImpact,
					effBI:         h.EffectiveBusinessImpact,
					sources:       h.SourceProblems,
					impacts:       h.Impacts,
				}
				if isProb {
					unhealthyHostNames = append(unhealthyHostNames, id.HostName)
				}
			} else {
				k := g.nodeSvcKeys[u]
				s := services[k]
				if touchedSvcs == nil {
					touchedSvcs = make(map[domain.ServiceKey]svcImpactSnap, 16)
				}
				touchedSvcs[k] = svcImpactSnap{
					isProb:  s.IsProblem,
					isImp:   s.IsImpact,
					effBI:   s.EffectiveBusinessImpact,
					sources: s.SourceProblems,
					impacts: s.Impacts,
				}
				if isProb {
					hasAnyUnhealthySvc = true
				}
			}
		}

		// Expand across active-or-dirty neighbors only (clean healthy nodes cannot
		// propagate impact or reachability and act as locality barriers).
		for _, v := range g.upIdx[u] {
			if g.visitedGen[v] == gen {
				continue
			}
			if _, vDirty := g.nodeStateInfo(v, hosts, services, hardOnly); vDirty {
				g.visitedGen[v] = gen
				g.queue = append(g.queue, v)
			}
		}
		for _, v := range g.downIdx[u] {
			if g.visitedGen[v] == gen {
				continue
			}
			if _, vDirty := g.nodeStateInfo(v, hosts, services, hardOnly); vDirty {
				g.visitedGen[v] = gen
				g.queue = append(g.queue, v)
			}
		}
	}

	if len(touchedHosts) == 0 && len(touchedSvcs) == 0 {
		g.queue = shrinkSlice(g.queue, len(g.queue))
		return AnalysisResult{}
	}
	return g.analyzeTouchedLocked(hosts, services, periods, now, filterDeps, unhealthyHostNames, touchedHosts, touchedSvcs, hasAnyUnhealthySvc)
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

func (g *DependencyGraph) defaultEdgeMask(u, v uint32) uint8 {
	uHost := int(u) < g.numHosts
	vHost := int(v) < g.numHosts
	if uHost && vHost {
		if g.hasDepMeta {
			if _, ok := g.depEdgeMeta[edgePairKey(u, v)]; ok {
				return edgeMaskHostDep
			}
		}
		return edgeMaskParent
	}
	if uHost && !vHost {
		if g.nodeIDs[u].HostName == g.nodeIDs[v].HostName {
			return edgeMaskHostService
		}
		return edgeMaskBPRule
	}
	if g.hasDepMeta {
		if _, ok := g.depEdgeMeta[edgePairKey(u, v)]; ok {
			return edgeMaskSvcDep
		}
	}
	return edgeMaskBPRule
}

func (g *DependencyGraph) addEdge(pairMask map[uint64]uint8, from, to GraphNodeID, kind domain.EdgeKind, cond *depEdgeCond) {
	if from == to {
		return
	}
	u := g.internNode(from)
	v := g.internNode(to)
	pk := edgePairKey(u, v)
	prevMask := pairMask[pk]
	bit := edgeKindToMask(kind)
	if prevMask == 0 {
		g.downIdx[u] = append(g.downIdx[u], v)
		g.upIdx[v] = append(g.upIdx[v], u)
	}
	pairMask[pk] = prevMask | bit

	if bit&edgeMaskUnconditional != 0 {
		// Unconditional edge (parent, host_service, bp_rule) always propagates impact,
		// dominating any conditional host/service dependency on the same (u, v) pair.
		if prevMask&edgeMaskConditional != 0 {
			delete(g.depEdgeMeta, pk)
		}
		return
	}
	if cond == nil {
		return
	}
	// If an unconditional edge already exists for (u, v), impact propagation is already always active.
	if prevMask&edgeMaskUnconditional != 0 {
		return
	}
	if g.depEdgeMeta == nil {
		g.depEdgeMeta = make(map[uint64]int32)
	}
	if metaIdx, exists := g.depEdgeMeta[pk]; exists {
		g.depMeta[metaIdx] = append(g.depMeta[metaIdx], *cond)
		return
	}
	metaIdx := int32(len(g.depMeta))
	g.depMeta = append(g.depMeta, []depEdgeCond{*cond})
	g.depEdgeMeta[pk] = metaIdx
}

// Edges reconstructs and returns a copy of all directed edges in the graph.
func (g *DependencyGraph) Edges() []Edge {
	out := make([]Edge, 0, g.edgeCount)
	for u, downs := range g.downIdx {
		if len(downs) == 0 {
			continue
		}
		from := g.nodeIDs[u]
		for _, v := range downs {
			pk := edgePairKey(uint32(u), v)
			mask, overridden := g.edgeKindOverrides[pk]
			if !overridden {
				mask = g.defaultEdgeMask(uint32(u), v)
			}
			to := g.nodeIDs[v]
			if mask&edgeMaskParent != 0 {
				out = append(out, Edge{From: from, To: to, Kind: domain.EdgeKindParent})
			}
			if mask&edgeMaskHostService != 0 {
				out = append(out, Edge{From: from, To: to, Kind: domain.EdgeKindHostService})
			}
			if mask&edgeMaskHostDep != 0 {
				out = append(out, Edge{From: from, To: to, Kind: domain.EdgeKindHostDependency})
			}
			if mask&edgeMaskSvcDep != 0 {
				out = append(out, Edge{From: from, To: to, Kind: domain.EdgeKindServiceDependency})
			}
			if mask&edgeMaskBPRule != 0 {
				out = append(out, Edge{From: from, To: to, Kind: domain.EdgeKindBPRule})
			}
		}
	}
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
	// ReachabilityChanged lists the hosts of ChangedHosts that went from DOWN to UNREACHABLE, or back.
	ReachabilityChanged []string
}

// Analyze updates IsProblem, IsImpact, SourceProblems, Impacts, EffectiveBusinessImpact,
// and host UNREACHABLE reachability across all hosts and services without filtering
// dependency edges by DependencyPeriod or NotificationFailureCriteria.
func Analyze(
	g *DependencyGraph,
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
) AnalysisResult {
	return AnalyzeAt(g, hosts, services, nil, time.Time{})
}

// AnalyzeAt updates reachability and impact analysis while honoring DependencyPeriod
// and NotificationFailureCriteria on host_dependency and service_dependency edges.
func AnalyzeAt(
	g *DependencyGraph,
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
	periods *timeperiod.Evaluator,
	now time.Time,
) AnalysisResult {
	if g == nil {
		return AnalysisResult{}
	}
	if periods != nil && now.IsZero() {
		now = time.Now().UTC()
	}
	filterDeps := periods != nil || !now.IsZero()
	return g.analyze(hosts, services, periods, now, filterDeps)
}

// SetSoftStateDependencies configures whether conditional dependency edges in
// AnalyzeAt/AnalyzeAffected evaluate live SOFT/HARD state (nil/true) or only
// LastHardState (false, Nagios default).
func (g *DependencyGraph) SetSoftStateDependencies(v *bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	if v == nil {
		g.softStateDeps = nil
	} else {
		cp := *v
		g.softStateDeps = &cp
	}
	g.mu.Unlock()
}

func (g *DependencyGraph) nodeCriteriaCode(idx uint32, hosts map[string]*domain.HostStatus, services map[domain.ServiceKey]*domain.ServiceStatus) string {
	hardOnly := g.softStateDeps != nil && !*g.softStateDeps
	id := g.nodeIDs[idx]
	if id.ObjectType == domain.ObjectHost {
		if h, ok := hosts[id.HostName]; ok && h != nil {
			st := h.State
			if hardOnly {
				st = h.LastHardState
			}
			switch st {
			case domain.HostUp:
				return "o"
			case domain.HostDown:
				return "d"
			case domain.HostUnreachable:
				return "u"
			default:
				return "p"
			}
		}
		return "p"
	}
	if s, ok := services[g.nodeSvcKeys[idx]]; ok && s != nil {
		st := s.State
		if hardOnly {
			st = s.LastHardState
		}
		switch st {
		case domain.ServiceOK:
			return "o"
		case domain.ServiceWarning:
			return "w"
		case domain.ServiceCritical:
			return "c"
		case domain.ServiceUnknown:
			return "u"
		default:
			return "p"
		}
	}
	return "p"
}

func (g *DependencyGraph) edgeActivePair(
	u, v uint32,
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
	periods *timeperiod.Evaluator,
	now time.Time,
	filterDeps bool,
) bool {
	if !g.hasDepMeta {
		return true
	}
	metaIdx, ok := g.depEdgeMeta[edgePairKey(u, v)]
	if !ok {
		return true
	}
	return g.edgeActive(metaIdx, u, hosts, services, periods, now, filterDeps)
}

func (g *DependencyGraph) edgeActive(
	metaIdx int32,
	srcIdx uint32,
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
	periods *timeperiod.Evaluator,
	now time.Time,
	filterDeps bool,
) bool {
	if !g.hasDepMeta || metaIdx < 0 {
		return true
	}
	conds := g.depMeta[metaIdx]
	if len(conds) == 0 {
		return false
	}
	if !filterDeps && (g.softStateDeps == nil || *g.softStateDeps) {
		// Execution-only dependencies (empty NotificationFailureCriteria) never mark
		// dependents as impacted even when period/state filtering is disabled.
		for i := range conds {
			if len(conds[i].failureCriteria) > 0 {
				return true
			}
		}
		return false
	}
	code := g.nodeCriteriaCode(srcIdx, hosts, services)
	for i := range conds {
		c := &conds[i]
		if c.period != "" && periods != nil && !now.IsZero() && !periods.IsActive(c.period, now) {
			continue
		}
		// Empty notification_failure_criteria (e.g. execution-only dependency) never suppresses notifications.
		if len(c.failureCriteria) == 0 {
			continue
		}
		if domain.OptionAllowed(c.failureCriteria, code) {
			return true
		}
	}
	return false
}

type hostImpactSnap struct {
	state         domain.HostState
	lastHardState domain.HostState
	isProb        bool
	isImp         bool
	effBI         domain.BusinessImpact
	sources       []string
	impacts       []string
}

type svcImpactSnap struct {
	isProb  bool
	isImp   bool
	effBI   domain.BusinessImpact
	sources []string
	impacts []string
}

func (g *DependencyGraph) analyze(
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
	periods *timeperiod.Evaluator,
	now time.Time,
	filterDeps bool,
) AnalysisResult {
	g.mu.Lock()
	defer g.mu.Unlock()

	unhealthyHostNames, touchedHosts, touchedSvcs, hasAnyUnhealthySvc := collectDirtyAndUnhealthy(hosts, services)

	// Zero-allocation steady-state exit when everything is healthy and already clean.
	if len(touchedHosts) == 0 && len(touchedSvcs) == 0 {
		return AnalysisResult{}
	}
	return g.analyzeTouchedLocked(hosts, services, periods, now, filterDeps, unhealthyHostNames, touchedHosts, touchedSvcs, hasAnyUnhealthySvc)
}

func (g *DependencyGraph) analyzeTouchedLocked(
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
	periods *timeperiod.Evaluator,
	now time.Time,
	filterDeps bool,
	unhealthyHostNames []string,
	touchedHosts map[string]hostImpactSnap,
	touchedSvcs map[domain.ServiceKey]svcImpactSnap,
	hasAnyUnhealthySvc bool,
) AnalysisResult {
	var peakUnhealthy, peakRoots, peakQueue, peakImpacted, peakHostReach, peakCycleCand int
	g.unhealthy = g.unhealthy[:0]
	g.roots = g.roots[:0]
	g.queue = g.queue[:0]
	g.cycleCand = g.cycleCand[:0]
	// Ensure scratch flags are cleared and oversized peak buffers are shrunk before returning.
	defer func() {
		g.clearScratchFlags()
		g.shrinkScratchBuffers(peakUnhealthy, peakRoots, peakQueue, peakImpacted, peakHostReach, peakCycleCand)
	}()

	peakHostReach = g.updateHostReachability(hosts, unhealthyHostNames, now)
	resetTouchedNodes(hosts, services, touchedHosts, touchedSvcs)

	if len(unhealthyHostNames) > 0 || hasAnyUnhealthySvc {
		g.collectUnhealthyIndices(services, unhealthyHostNames, touchedSvcs)
		peakUnhealthy = len(g.unhealthy)

		g.findDirectRootsAndBFS(hosts, services, periods, now, filterDeps)
		if len(g.queue) > peakQueue {
			peakQueue = len(g.queue)
		}

		// Deterministic Tarjan SCC condensation for pure cycles (nodes unreachable
		// from any direct root). Elect the lexicographically smallest node in each source SCC.
		for _, u := range g.unhealthy {
			if !g.reachable[u] {
				g.cycleCand = append(g.cycleCand, u)
			}
		}
		peakCycleCand = len(g.cycleCand)
		if len(g.cycleCand) > 0 {
			g.electCycleRoots(hosts, services, periods, now, filterDeps)
		}
		peakRoots = len(g.roots)

		slices.SortFunc(g.roots, func(a, b uint32) int {
			return cmp.Compare(g.nodeStrs[a], g.nodeStrs[b])
		})

		qPeak, impPeak := g.propagateRootImpacts(hosts, services, touchedHosts, touchedSvcs, periods, now, filterDeps)
		if qPeak > peakQueue {
			peakQueue = qPeak
		}
		peakImpacted = impPeak
	}

	return diffTouchedNodes(hosts, services, touchedHosts, touchedSvcs)
}

func shrinkSlice[T any](s []T, used int) []T {
	if cap(s) > scratchShrinkThreshold && used*4 < cap(s) {
		if used == 0 {
			return nil
		}
		newCap := max(used*2, 256)
		if newCap < cap(s) {
			return make([]T, 0, newCap)
		}
	}
	return s[:0]
}

func (g *DependencyGraph) shrinkScratchBuffers(peakUnhealthy, peakRoots, peakQueue, peakImpacted, peakHostReach, peakCycleCand int) {
	g.unhealthy = shrinkSlice(g.unhealthy, peakUnhealthy)
	g.roots = shrinkSlice(g.roots, peakRoots)
	g.queue = shrinkSlice(g.queue, peakQueue)
	g.impactedBuf = shrinkSlice(g.impactedBuf, peakImpacted)
	g.hostReachQueue = shrinkSlice(g.hostReachQueue, peakHostReach)
	g.cycleCand = shrinkSlice(g.cycleCand, peakCycleCand)
	g.sccStack = shrinkSlice(g.sccStack, peakCycleCand)
	g.sccFrames = shrinkSlice(g.sccFrames, peakCycleCand)
	if peakCycleCand == 0 && cap(g.inCycleCand) > scratchShrinkThreshold {
		g.inCycleCand = nil
		g.sccIndex = nil
		g.sccLow = nil
		g.sccOnStack = nil
		g.sccID = nil
	}
}

func collectDirtyAndUnhealthy(
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
) ([]string, map[string]hostImpactSnap, map[domain.ServiceKey]svcImpactSnap, bool) {
	var unhealthyHostNames []string
	var touchedHosts map[string]hostImpactSnap
	var touchedSvcs map[domain.ServiceKey]svcImpactSnap
	hasAnyUnhealthySvc := false

	for name, h := range hosts {
		isProb := h.State.IsProblem()
		isDirty := isProb || h.IsProblem || h.IsImpact || len(h.SourceProblems) > 0 ||
			len(h.Impacts) > 0 || h.EffectiveBusinessImpact != h.BusinessImpact
		if isDirty {
			if touchedHosts == nil {
				touchedHosts = make(map[string]hostImpactSnap, 16)
			}
			touchedHosts[name] = hostImpactSnap{
				state:         h.State,
				lastHardState: h.LastHardState,
				isProb:        h.IsProblem,
				isImp:         h.IsImpact,
				effBI:         h.EffectiveBusinessImpact,
				sources:       h.SourceProblems,
				impacts:       h.Impacts,
			}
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
			if touchedSvcs == nil {
				touchedSvcs = make(map[domain.ServiceKey]svcImpactSnap, 32)
			}
			touchedSvcs[k] = svcImpactSnap{
				isProb:  s.IsProblem,
				isImp:   s.IsImpact,
				effBI:   s.EffectiveBusinessImpact,
				sources: s.SourceProblems,
				impacts: s.Impacts,
			}
		}
		if isProb {
			hasAnyUnhealthySvc = true
		}
	}
	return unhealthyHostNames, touchedHosts, touchedSvcs, hasAnyUnhealthySvc
}

// updateHostReachability detects host UNREACHABLE state ONLY when ALL listed parents
// are present in hosts and DOWN/UNREACHABLE (honoring g.softStateDeps when false by checking
// LastHardState; absent parents may live on another scheduler).
// Uses a worklist BFS over parent->child edges so acyclic propagation runs in O(U + E_U).
// Preserves Nagios/Shinken SOFT vs HARD invariants: flips between DOWN and UNREACHABLE update
// State, LastState, LastStateChange, StateTimes, and (on HARD hosts) LastHardState, while
// preserving LastHardStateChange so first_notification_delay and time-based escalations are
// never reset by flapping parents.
func (g *DependencyGraph) updateHostReachability(hosts map[string]*domain.HostStatus, unhealthyHostNames []string, now time.Time) int {
	if len(unhealthyHostNames) == 0 {
		return 0
	}
	hardOnly := g.softStateDeps != nil && !*g.softStateDeps
	g.hostReachStamp++
	if g.hostReachStamp == 0 {
		clear(g.hostReachGen)
		g.hostReachStamp = 1
	}
	stamp := g.hostReachStamp
	g.hostReachQueue = g.hostReachQueue[:0]
	for _, name := range unhealthyHostNames {
		idx, ok := g.nodeIndex[HostNode(name)]
		if !ok || int(idx) >= g.numHosts || g.hostReachGen[idx] == stamp {
			continue
		}
		g.hostReachGen[idx] = stamp
		g.hostReachQueue = append(g.hostReachQueue, idx)
	}
	for head := 0; head < len(g.hostReachQueue); head++ {
		idx := g.hostReachQueue[head]
		g.hostReachGen[idx] = 0
		name := g.nodeIDs[idx].HostName
		h := hosts[name]
		if h == nil || !h.State.IsProblem() {
			continue
		}
		parents := g.parentsIdx[idx]
		desired := domain.HostDown
		if len(parents) > 0 {
			allParentsDown := true
			for _, pIdx := range parents {
				ps, ok := hosts[g.nodeIDs[pIdx].HostName]
				if !ok || ps == nil {
					allParentsDown = false
					break
				}
				parentDown := ps.State.IsProblem()
				if hardOnly {
					parentDown = ps.LastHardState.IsProblem()
				}
				if !parentDown {
					allParentsDown = false
					break
				}
			}
			if allParentsDown {
				desired = domain.HostUnreachable
			}
		}
		if h.State == desired {
			if h.StateType == domain.StateHard && h.LastHardState != desired {
				h.LastHardState = desired
			}
			continue
		}
		h.LastState = h.State
		h.State = desired
		if !now.IsZero() {
			ts := now
			h.LastStateChange = &ts
			if int(desired) >= 0 && int(desired) < len(h.StateTimes) {
				h.StateTimes[int(desired)] = now.Unix()
			}
		}
		if h.StateType == domain.StateHard {
			h.LastHardState = desired
		}
		for _, cIdx := range g.childrenIdx[idx] {
			if g.hostReachGen[cIdx] == stamp {
				continue
			}
			if cs := hosts[g.nodeIDs[cIdx].HostName]; cs != nil && cs.State.IsProblem() {
				g.hostReachGen[cIdx] = stamp
				g.hostReachQueue = append(g.hostReachQueue, cIdx)
			}
		}
	}
	return len(g.hostReachQueue)
}

func resetTouchedNodes(
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
	touchedHosts map[string]hostImpactSnap,
	touchedSvcs map[domain.ServiceKey]svcImpactSnap,
) {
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
}

func (g *DependencyGraph) collectUnhealthyIndices(
	services map[domain.ServiceKey]*domain.ServiceStatus,
	unhealthyHostNames []string,
	touchedSvcs map[domain.ServiceKey]svcImpactSnap,
) {
	for _, name := range unhealthyHostNames {
		if idx, ok := g.nodeIndex[HostNode(name)]; ok && !g.isProbNode[idx] {
			g.isProbNode[idx] = true
			g.unhealthy = append(g.unhealthy, idx)
		}
	}
	for k := range touchedSvcs {
		if s := services[k]; s != nil && s.State.IsProblem() {
			if idx, ok := g.nodeIndex[ServiceNode(k.HostName, k.Description)]; ok && !g.isProbNode[idx] {
				g.isProbNode[idx] = true
				g.unhealthy = append(g.unhealthy, idx)
			}
		}
	}
}

func (g *DependencyGraph) clearScratchFlags() {
	for _, u := range g.unhealthy {
		g.isProbNode[u] = false
		g.isRoot[u] = false
		g.reachable[u] = false
	}
	for _, u := range g.cycleCand {
		if g.inCycleCand != nil {
			g.inCycleCand[u] = false
		}
	}
}

func (g *DependencyGraph) findDirectRootsAndBFS(
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
	periods *timeperiod.Evaluator,
	now time.Time,
	filterDeps bool,
) {
	for _, u := range g.unhealthy {
		hasUpProb := false
		for _, up := range g.upIdx[u] {
			if !g.isProbNode[up] {
				continue
			}
			if g.edgeActivePair(up, u, hosts, services, periods, now, filterDeps) {
				hasUpProb = true
				break
			}
		}
		if !hasUpProb {
			g.isRoot[u] = true
			g.roots = append(g.roots, u)
			g.reachable[u] = true
			g.queue = append(g.queue, u)
		}
	}

	for head := 0; head < len(g.queue); head++ {
		cur := g.queue[head]
		for _, nxt := range g.downIdx[cur] {
			if !g.isProbNode[nxt] || g.reachable[nxt] {
				continue
			}
			if !g.edgeActivePair(cur, nxt, hosts, services, periods, now, filterDeps) {
				continue
			}
			g.reachable[nxt] = true
			g.queue = append(g.queue, nxt)
		}
	}
}

func (g *DependencyGraph) propagateRootImpacts(
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
	touchedHosts map[string]hostImpactSnap,
	touchedSvcs map[domain.ServiceKey]svcImpactSnap,
	periods *timeperiod.Evaluator,
	now time.Time,
	filterDeps bool,
) (peakQueue, peakImpacted int) {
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

	for _, root := range g.roots {
		g.gen++
		if g.gen == 0 {
			clear(g.visitedGen)
			g.gen = 1
		}
		gen := g.gen
		g.visitedGen[root] = gen
		g.queue = g.queue[:0]
		g.queue = append(g.queue, root)
		g.impactedBuf = g.impactedBuf[:0]

		for head := 0; head < len(g.queue); head++ {
			cur := g.queue[head]
			for _, nxt := range g.downIdx[cur] {
				if g.visitedGen[nxt] == gen || !g.isProbNode[nxt] {
					continue
				}
				if !g.edgeActivePair(cur, nxt, hosts, services, periods, now, filterDeps) {
					continue
				}
				g.visitedGen[nxt] = gen
				if g.isRoot[nxt] {
					continue
				}
				g.impactedBuf = append(g.impactedBuf, nxt)
				g.queue = append(g.queue, nxt)
			}
		}
		if len(g.queue) > peakQueue {
			peakQueue = len(g.queue)
		}
		if len(g.impactedBuf) > peakImpacted {
			peakImpacted = len(g.impactedBuf)
		}

		rootStr := g.nodeStrs[root]
		maxBI := baseBI(root)
		var impactNames []string
		if len(g.impactedBuf) > 0 {
			capped := len(g.impactedBuf) > MaxStoredImpacts
			capSize := min(len(g.impactedBuf), MaxStoredImpacts)
			impactNames = make([]string, 0, capSize)
			for _, imp := range g.impactedBuf {
				name := g.nodeStrs[imp]
				if !capped {
					impactNames = append(impactNames, name)
				} else {
					pushBoundedSmallest(&impactNames, name, MaxStoredImpacts)
				}
				if bi := baseBI(imp); bi > maxBI {
					maxBI = bi
				}
				impID := g.nodeIDs[imp]
				if impID.ObjectType == domain.ObjectHost {
					if h, ok := hosts[impID.HostName]; ok {
						h.IsImpact = true
						if n := len(h.SourceProblems); n < MaxStoredSourceProblems && (n == 0 || h.SourceProblems[n-1] != rootStr) {
							h.SourceProblems = append(h.SourceProblems, rootStr)
						}
					}
				} else if s, ok := services[g.nodeSvcKeys[imp]]; ok {
					s.IsImpact = true
					if n := len(s.SourceProblems); n < MaxStoredSourceProblems && (n == 0 || s.SourceProblems[n-1] != rootStr) {
						s.SourceProblems = append(s.SourceProblems, rootStr)
					}
				}
			}
			slices.Sort(impactNames)
		}

		rootID := g.nodeIDs[root]
		if rootID.ObjectType == domain.ObjectHost {
			if h, ok := hosts[rootID.HostName]; ok {
				h.IsProblem = true
				h.IsImpact = false
				h.SourceProblems = nil
				h.Impacts = impactNames
				h.EffectiveBusinessImpact = maxBI
			}
		} else if s, ok := services[g.nodeSvcKeys[root]]; ok {
			s.IsProblem = true
			s.IsImpact = false
			s.SourceProblems = nil
			s.Impacts = impactNames
			s.EffectiveBusinessImpact = maxBI
		}
	}
	return peakQueue, peakImpacted
}

func diffTouchedNodes(
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
	touchedHosts map[string]hostImpactSnap,
	touchedSvcs map[domain.ServiceKey]svcImpactSnap,
) AnalysisResult {
	var res AnalysisResult
	for name, prev := range touchedHosts {
		h := hosts[name]
		if prev.state != h.State || prev.lastHardState != h.LastHardState || prev.isProb != h.IsProblem || prev.isImp != h.IsImpact ||
			prev.effBI != h.EffectiveBusinessImpact || !slices.Equal(prev.sources, h.SourceProblems) ||
			!slices.Equal(prev.impacts, h.Impacts) {
			res.ChangedHosts = append(res.ChangedHosts, name)
		}
		if prev.state != h.State {
			res.ReachabilityChanged = append(res.ReachabilityChanged, name)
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
	slices.Sort(res.ChangedHosts)
	slices.Sort(res.ReachabilityChanged)
	slices.SortFunc(res.ChangedServices, func(a, b domain.ServiceKey) int {
		if c := cmp.Compare(a.HostName, b.HostName); c != 0 {
			return c
		}
		return cmp.Compare(a.Description, b.Description)
	})
	return res
}

// electCycleRoots computes Tarjan SCC condensation over g.cycleCand and elects the
// lexicographically smallest node in every source SCC as a deterministic root problem.
func (g *DependencyGraph) electCycleRoots(
	hosts map[string]*domain.HostStatus,
	services map[domain.ServiceKey]*domain.ServiceStatus,
	periods *timeperiod.Evaluator,
	now time.Time,
	filterDeps bool,
) {
	nNodes := len(g.nodeIDs)
	if len(g.inCycleCand) < nNodes {
		g.inCycleCand = make([]bool, nNodes)
		g.sccIndex = make([]int32, nNodes)
		g.sccLow = make([]int32, nNodes)
		g.sccOnStack = make([]bool, nNodes)
		g.sccID = make([]int32, nNodes)
	}
	for _, u := range g.cycleCand {
		g.inCycleCand[u] = true
		g.sccIndex[u] = -1
		g.sccLow[u] = -1
		g.sccOnStack[u] = false
		g.sccID[u] = -1
	}

	g.sccStack = g.sccStack[:0]
	var nextIndex int32
	var sccCount int32
	var sccMinNode []uint32

	// Sort candidates deterministically by canonical GraphNodeID before Tarjan traversal.
	slices.SortFunc(g.cycleCand, func(a, b uint32) int {
		return compareNodeID(g.nodeIDs[a], g.nodeIDs[b])
	})

	for _, start := range g.cycleCand {
		if g.sccIndex[start] != -1 {
			continue
		}
		g.sccIndex[start] = nextIndex
		g.sccLow[start] = nextIndex
		nextIndex++
		g.sccStack = append(g.sccStack, start)
		g.sccOnStack[start] = true
		g.sccFrames = append(g.sccFrames[:0], tarjanFrame{node: start, edgePos: 0})

		for len(g.sccFrames) > 0 {
			top := &g.sccFrames[len(g.sccFrames)-1]
			u := top.node
			downs := g.downIdx[u]
			advanced := false
			for top.edgePos < len(downs) {
				ei := top.edgePos
				top.edgePos++
				v := downs[ei]
				if !g.inCycleCand[v] {
					continue
				}
				if !g.edgeActivePair(u, v, hosts, services, periods, now, filterDeps) {
					continue
				}
				if g.sccIndex[v] == -1 {
					g.sccIndex[v] = nextIndex
					g.sccLow[v] = nextIndex
					nextIndex++
					g.sccStack = append(g.sccStack, v)
					g.sccOnStack[v] = true
					g.sccFrames = append(g.sccFrames, tarjanFrame{node: v, edgePos: 0})
					advanced = true
					break
				} else if g.sccOnStack[v] && g.sccIndex[v] < g.sccLow[u] {
					g.sccLow[u] = g.sccIndex[v]
				}
			}
			if advanced {
				continue
			}

			// Finished exploring u.
			if g.sccLow[u] == g.sccIndex[u] {
				id := sccCount
				sccCount++
				minNode := u
				for {
					w := g.sccStack[len(g.sccStack)-1]
					g.sccStack = g.sccStack[:len(g.sccStack)-1]
					g.sccOnStack[w] = false
					g.sccID[w] = id
					if compareNodeID(g.nodeIDs[w], g.nodeIDs[minNode]) < 0 {
						minNode = w
					}
					if w == u {
						break
					}
				}
				sccMinNode = append(sccMinNode, minNode)
			}

			g.sccFrames = g.sccFrames[:len(g.sccFrames)-1]
			if len(g.sccFrames) > 0 {
				parent := g.sccFrames[len(g.sccFrames)-1].node
				if g.sccLow[u] < g.sccLow[parent] {
					g.sccLow[parent] = g.sccLow[u]
				}
			}
		}
	}

	// Mark SCCs that have an incoming active edge from a different SCC in cycleCand.
	hasIncoming := make([]bool, sccCount)
	for _, u := range g.cycleCand {
		su := g.sccID[u]
		for _, v := range g.downIdx[u] {
			if !g.inCycleCand[v] {
				continue
			}
			sv := g.sccID[v]
			if su == sv {
				continue
			}
			if g.edgeActivePair(u, v, hosts, services, periods, now, filterDeps) {
				hasIncoming[sv] = true
			}
		}
	}

	for id := int32(0); id < sccCount; id++ {
		if hasIncoming[id] {
			continue
		}
		r := sccMinNode[id]
		if !g.isRoot[r] {
			g.isRoot[r] = true
			g.roots = append(g.roots, r)
		}
	}
}

// pushBoundedSmallest maintains a max-heap of at most limit lexicographically smallest
// strings so capping Impacts[] allocates O(limit) strings instead of O(N) while staying
// 100% deterministic regardless of BFS traversal order.
func pushBoundedSmallest(heap *[]string, s string, limit int) {
	h := *heap
	if len(h) < limit {
		i := len(h)
		h = append(h, s)
		for i > 0 {
			p := (i - 1) / 2
			if h[p] >= h[i] {
				break
			}
			h[p], h[i] = h[i], h[p]
			i = p
		}
		*heap = h
		return
	}
	if limit <= 0 || s >= h[0] {
		return
	}
	h[0] = s
	i := 0
	for {
		left := 2*i + 1
		if left >= limit {
			break
		}
		largest := left
		if right := left + 1; right < limit && h[right] > h[left] {
			largest = right
		}
		if h[i] >= h[largest] {
			break
		}
		h[i], h[largest] = h[largest], h[i]
		i = largest
	}
	*heap = h
}
