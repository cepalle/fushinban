// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"slices"
	"strconv"
	"strings"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/graph"
)

const (
	defaultImpactMaxNodes = 500
	maxImpactMaxNodes     = 1000
	defaultImpactRadius   = 2
	maxImpactRadius       = 10
)

type impactNodeDTO struct {
	ID                      string `json:"id"`
	ObjectType              string `json:"object_type"`
	HostName                string `json:"host_name"`
	ServiceDesc             string `json:"service_desc,omitempty"`
	Label                   string `json:"label"`
	State                   string `json:"state"`
	IsProblem               bool   `json:"is_problem"`
	IsImpact                bool   `json:"is_impact"`
	IsBPRule                bool   `json:"is_bp_rule"`
	BusinessImpact          int    `json:"business_impact"`
	EffectiveBusinessImpact int    `json:"effective_business_impact"`
	Realm                   string `json:"realm"`
}

type impactEdgeDTO struct {
	From string `json:"from"`
	To   string `json:"to"`
	Kind string `json:"kind"`
}

func impactEdgeNodeID(obj, host, svc string) string {
	if obj == "service" {
		return "service:" + host + "/" + svc
	}
	return "host:" + host
}

func parseImpactGraphQueryParams(rawRoot, rawRadius, rawMaxNodes string) (rootParam string, radius, maxNodes int, errMsg string) {
	rootParam = strings.TrimSpace(rawRoot)

	radius = defaultImpactRadius
	if rawR := strings.TrimSpace(rawRadius); rawR != "" {
		parsed, err := strconv.Atoi(rawR)
		if err != nil || parsed < 0 {
			return "", 0, 0, "radius must be a non-negative integer"
		}
		if parsed > maxImpactRadius {
			parsed = maxImpactRadius
		}
		radius = parsed
	}

	maxNodes = defaultImpactMaxNodes
	if rawMax := strings.TrimSpace(rawMaxNodes); rawMax != "" {
		parsed, err := strconv.Atoi(rawMax)
		if err != nil || parsed <= 0 {
			return "", 0, 0, "max_nodes must be a positive integer"
		}
		if parsed > maxImpactMaxNodes {
			parsed = maxImpactMaxNodes
		}
		maxNodes = parsed
	}
	return rootParam, radius, maxNodes, ""
}

func buildImpactNodeDTOs(hosts []domain.HostStatus, services []domain.ServiceStatus) ([]impactNodeDTO, map[string]int) {
	nodes := make([]impactNodeDTO, 0, len(hosts)+len(services))
	nodeIndex := make(map[string]int, len(hosts)+len(services))
	for _, h := range hosts {
		id := "host:" + h.Name
		nodeIndex[id] = len(nodes)
		nodes = append(nodes, impactNodeDTO{
			ID:                      id,
			ObjectType:              "host",
			HostName:                h.Name,
			Label:                   h.Name,
			State:                   h.State.String(),
			IsProblem:               h.IsProblem,
			IsImpact:                h.IsImpact,
			BusinessImpact:          int(h.BusinessImpact),
			EffectiveBusinessImpact: int(h.EffectiveBusinessImpact),
			Realm:                   h.Realm,
		})
	}
	for _, svc := range services {
		id := "service:" + svc.HostName + "/" + svc.Description
		nodeIndex[id] = len(nodes)
		nodes = append(nodes, impactNodeDTO{
			ID:                      id,
			ObjectType:              "service",
			HostName:                svc.HostName,
			ServiceDesc:             svc.Description,
			Label:                   svc.Description,
			State:                   svc.State.String(),
			IsProblem:               svc.IsProblem,
			IsImpact:                svc.IsImpact,
			IsBPRule:                svc.BPRule != "",
			BusinessImpact:          int(svc.BusinessImpact),
			EffectiveBusinessImpact: int(svc.EffectiveBusinessImpact),
			Realm:                   svc.Realm,
		})
	}
	return nodes, nodeIndex
}

func buildImpactAdjacency(edges []graph.Edge) map[string][]string {
	adj := make(map[string][]string, len(edges))
	for _, e := range edges {
		from := impactEdgeNodeID(string(e.From.ObjectType), e.From.HostName, e.From.ServiceDesc)
		to := impactEdgeNodeID(string(e.To.ObjectType), e.To.HostName, e.To.ServiceDesc)
		adj[from] = append(adj[from], to)
		adj[to] = append(adj[to], from)
	}
	return adj
}

func filterGraphEdgesByNodes(edges []graph.Edge, kept []impactNodeDTO) []impactEdgeDTO {
	if len(edges) == 0 || len(kept) == 0 {
		return []impactEdgeDTO{}
	}
	type svcKey struct {
		host string
		svc  string
	}
	keptHosts := make(map[string]struct{}, len(kept))
	keptSvcs := make(map[svcKey]struct{})
	for _, n := range kept {
		if n.ObjectType == "service" {
			keptSvcs[svcKey{host: n.HostName, svc: n.ServiceDesc}] = struct{}{}
		} else {
			keptHosts[n.HostName] = struct{}{}
		}
	}
	hasNode := func(n graph.GraphNodeID) bool {
		if string(n.ObjectType) == "service" {
			_, ok := keptSvcs[svcKey{host: n.HostName, svc: n.ServiceDesc}]
			return ok
		}
		_, ok := keptHosts[n.HostName]
		return ok
	}
	filtered := make([]impactEdgeDTO, 0)
	for _, e := range edges {
		if !hasNode(e.From) || !hasNode(e.To) {
			continue
		}
		filtered = append(filtered, impactEdgeDTO{
			From: impactEdgeNodeID(string(e.From.ObjectType), e.From.HostName, e.From.ServiceDesc),
			To:   impactEdgeNodeID(string(e.To.ObjectType), e.To.HostName, e.To.ServiceDesc),
			Kind: e.Kind,
		})
	}
	return filtered
}

// resolveImpactRootID resolves an exact or unprefixed host/service root parameter
// against a membership predicate.
func resolveImpactRootID(rootParam string, exists func(string) bool) (string, bool) {
	if exists(rootParam) {
		return rootParam, true
	}
	if exists("host:" + rootParam) {
		return "host:" + rootParam, true
	}
	if exists("service:" + rootParam) {
		return "service:" + rootParam, true
	}
	return "", false
}

// walkImpactBFS traverses adj breadth-first from rootID up to radius hops while
// shouldContinue returns true. canEnqueue returns false to suppress enqueuing
// additional neighbors (marking the walk truncated).
func walkImpactBFS(
	rootID string,
	radius int,
	adj map[string][]string,
	shouldContinue func() bool,
	onVisit func(id string),
	canEnqueue func(queued int) bool,
) (truncated bool) {
	type bfsItem struct {
		id    string
		depth int
	}
	visited := map[string]bool{rootID: true}
	queue := []bfsItem{{id: rootID, depth: 0}}

	for len(queue) > 0 && shouldContinue() {
		cur := queue[0]
		queue = queue[1:]
		onVisit(cur.id)
		if cur.depth >= radius {
			continue
		}
		for _, nb := range adj[cur.id] {
			if visited[nb] {
				continue
			}
			visited[nb] = true
			if canEnqueue != nil && !canEnqueue(len(queue)) {
				truncated = true
				continue
			}
			queue = append(queue, bfsItem{id: nb, depth: cur.depth + 1})
		}
	}
	if len(queue) > 0 && !shouldContinue() {
		truncated = true
	}
	return truncated
}

func selectRootedImpactSubgraph(
	rootParam string,
	radius, maxNodes int,
	nodes []impactNodeDTO,
	nodeIndex map[string]int,
	adj map[string][]string,
) ([]impactNodeDTO, bool) {
	rootID, ok := resolveImpactRootID(rootParam, func(id string) bool {
		_, exists := nodeIndex[id]
		return exists
	})
	if !ok {
		return []impactNodeDTO{}, false
	}
	kept := make([]impactNodeDTO, 0, min(maxNodes, len(nodes)))
	truncated := walkImpactBFS(
		rootID,
		radius,
		adj,
		func() bool { return len(kept) < maxNodes },
		func(id string) {
			if idx, exists := nodeIndex[id]; exists {
				kept = append(kept, nodes[idx])
			}
		},
		func(queued int) bool {
			return len(kept)+queued < maxNodes
		},
	)
	return kept, truncated
}

// planImpactGraphExpansion walks adj from rootParam up to radius hops and returns
// the missing host names and service keys needed to expand the loaded subgraph
// up to maxNodes total objects.
func planImpactGraphExpansion(
	rootParam string,
	radius, maxNodes int,
	adj map[string][]string,
	haveHost map[string]bool,
	haveSvc map[string]bool,
) (missingHostNames []string, missingSvcKeys []domain.ServiceKey) {
	remaining := maxNodes - (len(haveHost) + len(haveSvc))
	if remaining <= 0 {
		return nil, nil
	}
	rootID, ok := resolveImpactRootID(rootParam, func(id string) bool {
		if _, inAdj := adj[id]; inAdj {
			return true
		}
		if name, isHost := strings.CutPrefix(id, "host:"); isHost {
			return haveHost[name]
		}
		if rest, isSvc := strings.CutPrefix(id, "service:"); isSvc {
			return haveSvc[rest]
		}
		return false
	})
	if !ok {
		rootID = rootParam
	}

	pendingHosts := make(map[string]bool)
	pendingSvcs := make(map[string]bool)
	walkImpactBFS(
		rootID,
		radius,
		adj,
		func() bool { return remaining > 0 },
		func(id string) {
			if name, isHost := strings.CutPrefix(id, "host:"); isHost {
				if !haveHost[name] && !pendingHosts[name] {
					pendingHosts[name] = true
					missingHostNames = append(missingHostNames, name)
					remaining--
				}
			} else if rest, isSvc := strings.CutPrefix(id, "service:"); isSvc {
				if host, desc, ok := strings.Cut(rest, "/"); ok && !haveSvc[rest] && !pendingSvcs[rest] {
					pendingSvcs[rest] = true
					missingSvcKeys = append(missingSvcKeys, domain.ServiceKey{HostName: host, Description: desc})
					remaining--
				}
			}
		},
		nil,
	)
	return missingHostNames, missingSvcKeys
}

func truncateUnrootedImpactGraph(maxNodes int, nodes []impactNodeDTO) []impactNodeDTO {
	// Prioritize active problems and impacted nodes when truncating large graphs.
	kept := make([]impactNodeDTO, 0, maxNodes)
	for _, n := range nodes {
		if (n.IsProblem || n.IsImpact) && len(kept) < maxNodes {
			kept = append(kept, n)
		}
	}
	if len(kept) < maxNodes {
		for _, n := range nodes {
			if !n.IsProblem && !n.IsImpact && len(kept) < maxNodes {
				kept = append(kept, n)
			}
		}
	}
	return kept
}

func impactGraphRoleBucket(role string) string {
	switch role {
	case "admin":
		return "admin"
	case "operator":
		return "operator"
	default:
		return "viewer"
	}
}

type scopedObjects struct {
	hosts    []domain.HostStatus
	services []domain.ServiceStatus
}

// selectScopedObjects extracts the hosts and services visible to v's contact scope
// without issuing uncached DB queries.
func selectScopedObjects(v *stateView) scopedObjects {
	var out scopedObjects
	v.eachHost(&objectFilter{}, func(h *domain.HostStatus) {
		out.hosts = append(out.hosts, *h)
	})
	v.eachService(&objectFilter{}, func(_ int, s *domain.ServiceStatus) {
		out.services = append(out.services, *s)
	})
	return out
}

func contactNames(c *catalog.Catalog) []string {
	contacts := c.Contacts()
	names := make([]string, 0, len(contacts))
	for i := range contacts {
		names = append(names, contacts[i].Name)
	}
	slices.Sort(names)
	return names
}
