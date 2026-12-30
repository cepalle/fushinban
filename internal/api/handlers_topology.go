// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/store"
)

const (
	defaultImpactMaxNodes = 500
	maxImpactMaxNodes     = 1000
	defaultImpactRadius   = 2
	maxImpactRadius       = 10
)

func (s *Server) handleTopology(w http.ResponseWriter, r *http.Request) {
	if s.topology == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "broker is not configured")
		return
	}
	topo, err := s.topology.GetTopology(r.Context())
	if err != nil {
		s.writeInternalError(w, r, "get topology failed", err)
		return
	}
	topo.Realms = nonNilSlice(topo.Realms)
	topo.Daemons = nonNilSlice(topo.Daemons)
	writeJSON(w, http.StatusOK, topo)
}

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

func parseImpactGraphParams(r *http.Request) (rootParam string, radius, maxNodes int, errMsg string) {
	q := r.URL.Query()
	rootParam = strings.TrimSpace(q.Get("root"))

	radius = defaultImpactRadius
	if rawR := strings.TrimSpace(q.Get("radius")); rawR != "" {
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
	if rawMax := strings.TrimSpace(q.Get("max_nodes")); rawMax != "" {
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

func buildImpactGraphDTOs(hosts []domain.HostStatus, services []domain.ServiceStatus, edges []graph.Edge) ([]impactNodeDTO, map[string]int, []impactEdgeDTO) {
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
	edgeList := make([]impactEdgeDTO, 0, len(edges))
	for _, e := range edges {
		edgeList = append(edgeList, impactEdgeDTO{
			From: impactEdgeNodeID(string(e.From.ObjectType), e.From.HostName, e.From.ServiceDesc),
			To:   impactEdgeNodeID(string(e.To.ObjectType), e.To.HostName, e.To.ServiceDesc),
			Kind: e.Kind,
		})
	}
	return nodes, nodeIndex, edgeList
}

func filterEdgesByNodes(edgeList []impactEdgeDTO, kept []impactNodeDTO) []impactEdgeDTO {
	keptSet := make(map[string]bool, len(kept))
	for _, n := range kept {
		keptSet[n.ID] = true
	}
	filtered := make([]impactEdgeDTO, 0)
	for _, e := range edgeList {
		if keptSet[e.From] && keptSet[e.To] {
			filtered = append(filtered, e)
		}
	}
	return filtered
}

func resolveImpactRootID(rootParam string, nodeIndex map[string]int) (string, bool) {
	if _, ok := nodeIndex[rootParam]; ok {
		return rootParam, true
	}
	if _, ok := nodeIndex["host:"+rootParam]; ok {
		return "host:" + rootParam, true
	}
	if _, ok := nodeIndex["service:"+rootParam]; ok {
		return "service:" + rootParam, true
	}
	return "", false
}

func selectRootedImpactSubgraph(
	rootParam string,
	radius, maxNodes int,
	nodes []impactNodeDTO,
	nodeIndex map[string]int,
	edgeList []impactEdgeDTO,
) ([]impactNodeDTO, []impactEdgeDTO, bool) {
	rootID, ok := resolveImpactRootID(rootParam, nodeIndex)
	if !ok {
		return []impactNodeDTO{}, []impactEdgeDTO{}, false
	}
	adj := make(map[string][]string, len(edgeList))
	for _, e := range edgeList {
		adj[e.From] = append(adj[e.From], e.To)
		adj[e.To] = append(adj[e.To], e.From)
	}
	type bfsItem struct {
		id    string
		depth int
	}
	visited := map[string]bool{rootID: true}
	queue := []bfsItem{{id: rootID, depth: 0}}
	kept := make([]impactNodeDTO, 0, min(maxNodes, len(nodes)))
	truncated := false

	for len(queue) > 0 && len(kept) < maxNodes {
		cur := queue[0]
		queue = queue[1:]
		if idx, exists := nodeIndex[cur.id]; exists {
			kept = append(kept, nodes[idx])
		}
		if cur.depth >= radius {
			continue
		}
		for _, nb := range adj[cur.id] {
			if visited[nb] {
				continue
			}
			visited[nb] = true
			if len(kept)+len(queue) >= maxNodes {
				truncated = true
				continue
			}
			queue = append(queue, bfsItem{id: nb, depth: cur.depth + 1})
		}
	}
	if len(queue) > 0 && len(kept) >= maxNodes {
		truncated = true
	}
	return kept, filterEdgesByNodes(edgeList, kept), truncated
}

func truncateUnrootedImpactGraph(maxNodes int, nodes []impactNodeDTO, edgeList []impactEdgeDTO) ([]impactNodeDTO, []impactEdgeDTO) {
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
	return kept, filterEdgesByNodes(edgeList, kept)
}

func (s *Server) handleImpactGraph(w http.ResponseWriter, r *http.Request) {
	if s.stateStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	rootParam, radius, maxNodes, errMsg := parseImpactGraphParams(r)
	if errMsg != "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", errMsg)
		return
	}

	var edges []graph.Edge
	if s.topology != nil {
		if fetched, edgeErr := s.topology.GetEdges(r.Context()); edgeErr != nil {
			s.logger.Warn("impact graph get edges failed; returning nodes without edges", "request_id", RequestIDFromContext(r.Context()), "err", edgeErr)
		} else {
			edges = fetched
		}
	}

	var (
		hosts    []domain.HostStatus
		services []domain.ServiceStatus
		err      error
	)
	if ks, ok := s.stateStore.(store.ImpactSubgraphStore); ok {
		fetchLimit := maxNodes + 1
		hosts, services, err = ks.ListImpactSubgraph(r.Context(), rootParam, fetchLimit)
		if err != nil {
			s.writeInternalError(w, r, "impact graph subgraph query failed", err)
			return
		}
		if rootParam != "" && len(edges) > 0 && len(hosts)+len(services) < fetchLimit {
			hosts, services = s.expandRootedSubgraphFromEdges(r, rootParam, radius, fetchLimit, edges, hosts, services)
		}
	} else {
		hosts, err = s.stateStore.ListHosts(r.Context(), store.HostFilter{OmitLongOutput: true})
		if err != nil {
			s.writeInternalError(w, r, "impact graph list hosts failed", err)
			return
		}
		services, err = s.stateStore.ListServices(r.Context(), store.ServiceFilter{OmitLongOutput: true})
		if err != nil {
			s.writeInternalError(w, r, "impact graph list services failed", err)
			return
		}
	}

	nodes, nodeIndex, edgeList := buildImpactGraphDTOs(hosts, services, edges)
	totalNodes := len(nodes)
	w.Header().Set("X-Total-Count", strconv.Itoa(totalNodes))

	truncated := false
	if rootParam != "" {
		nodes, edgeList, truncated = selectRootedImpactSubgraph(rootParam, radius, maxNodes, nodes, nodeIndex, edgeList)
	} else if len(nodes) > maxNodes {
		truncated = true
		nodes, edgeList = truncateUnrootedImpactGraph(maxNodes, nodes, edgeList)
	}

	resp := map[string]any{
		"nodes": nodes,
		"edges": edgeList,
	}
	if truncated {
		resp["truncated"] = true
		resp["total_nodes"] = totalNodes
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) expandRootedSubgraphFromEdges(
	r *http.Request,
	rootParam string,
	radius, maxNodes int,
	edges []graph.Edge,
	hosts []domain.HostStatus,
	services []domain.ServiceStatus,
) ([]domain.HostStatus, []domain.ServiceStatus) {
	edgeNodeID := func(obj, host, svc string) string {
		if obj == "service" {
			return "service:" + host + "/" + svc
		}
		return "host:" + host
	}
	haveHost := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		haveHost[h.Name] = true
	}
	haveSvc := make(map[string]bool, len(services))
	for _, svc := range services {
		haveSvc[svc.HostName+"/"+svc.Description] = true
	}
	adj := make(map[string][]string, len(edges))
	for _, e := range edges {
		from := edgeNodeID(string(e.From.ObjectType), e.From.HostName, e.From.ServiceDesc)
		to := edgeNodeID(string(e.To.ObjectType), e.To.HostName, e.To.ServiceDesc)
		adj[from] = append(adj[from], to)
		adj[to] = append(adj[to], from)
	}
	rootID := rootParam
	if _, ok := adj[rootID]; !ok {
		switch {
		case haveHost[rootParam]:
			rootID = "host:" + rootParam
		case haveSvc[rootParam]:
			rootID = "service:" + rootParam
		case len(adj["host:"+rootParam]) > 0:
			rootID = "host:" + rootParam
		case len(adj["service:"+rootParam]) > 0:
			rootID = "service:" + rootParam
		}
	}
	type bfsItem struct {
		id    string
		depth int
	}
	visited := map[string]bool{rootID: true}
	queue := []bfsItem{{id: rootID, depth: 0}}
	for len(queue) > 0 && len(hosts)+len(services) < maxNodes {
		cur := queue[0]
		queue = queue[1:]
		if strings.HasPrefix(cur.id, "host:") {
			name := strings.TrimPrefix(cur.id, "host:")
			if !haveHost[name] {
				if h, err := s.stateStore.GetHost(r.Context(), name); err == nil && h != nil {
					hosts = append(hosts, *h)
					haveHost[name] = true
				} else if err != nil && !errors.Is(err, store.ErrNotFound) {
					break
				}
			}
		} else if strings.HasPrefix(cur.id, "service:") {
			rest := strings.TrimPrefix(cur.id, "service:")
			if host, desc, ok := strings.Cut(rest, "/"); ok && !haveSvc[rest] {
				if svc, err := s.stateStore.GetService(r.Context(), host, desc); err == nil && svc != nil {
					services = append(services, *svc)
					haveSvc[rest] = true
				} else if err != nil && !errors.Is(err, store.ErrNotFound) {
					break
				}
			}
		}
		if cur.depth >= radius {
			continue
		}
		for _, nb := range adj[cur.id] {
			if !visited[nb] {
				visited[nb] = true
				queue = append(queue, bfsItem{id: nb, depth: cur.depth + 1})
			}
		}
	}
	return hosts, services
}

func extractContactNames(raw any) []string {
	seen := make(map[string]bool)
	var names []string
	add := func(name string) {
		n := strings.TrimSpace(name)
		if n != "" && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	switch items := raw.(type) {
	case nil:
		return []string{}
	case []domain.Contact:
		for _, c := range items {
			add(c.Name)
		}
	case []any:
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				if n, ok := m["contact_name"].(string); ok {
					add(n)
				} else if n, ok := m["name"].(string); ok {
					add(n)
				}
			} else if s, ok := item.(string); ok {
				add(s)
			}
		}
	default:
		if b, err := json.Marshal(raw); err == nil {
			var normalized []map[string]any
			if err := json.Unmarshal(b, &normalized); err == nil {
				for _, m := range normalized {
					if n, ok := m["contact_name"].(string); ok {
						add(n)
					} else if n, ok := m["name"].(string); ok {
						add(n)
					}
				}
			}
		}
	}
	sort.Strings(names)
	if names == nil {
		return []string{}
	}
	return names
}

func (s *Server) handleListConfigContacts(w http.ResponseWriter, r *http.Request) {
	if s.config == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "broker is not configured")
		return
	}
	objs, err := s.config.GetConfigObjects(r.Context())
	if err != nil {
		s.writeBadGatewayError(w, r, "get config contacts failed", err)
		return
	}
	writeJSON(w, http.StatusOK, extractContactNames(objs["contacts"]))
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	if s.config == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "broker is not configured")
		return
	}
	claims := currentClaims(r)
	isAdmin := claims != nil && claims.Role == "admin"
	slot := 0
	if isAdmin {
		slot = 1
	}

	var configHash string
	if s.topology != nil {
		if topo, err := s.topology.GetTopology(r.Context()); err == nil {
			configHash = topo.ConfigHash
		}
	}
	if configHash != "" {
		s.configCacheMu.RLock()
		entry := s.configCache[slot]
		s.configCacheMu.RUnlock()
		if entry.valid && entry.hash == configHash {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(entry.body) //nolint:errcheck // best-effort HTTP JSON response write after status sent
			return
		}
	}

	objs, err := s.config.GetConfigObjects(r.Context())
	if err != nil {
		s.writeBadGatewayError(w, r, "get config objects failed", err)
		return
	}
	var payload any = objs
	if !isAdmin {
		payload = redactConfigValue("", objs)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		s.writeInternalError(w, r, "marshal config objects failed", err)
		return
	}
	if configHash != "" {
		s.configCacheMu.Lock()
		s.configCache[slot] = configCacheEntry{hash: configHash, body: body, valid: true}
		s.configCacheMu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body) //nolint:errcheck // best-effort HTTP JSON response write after status sent
}

func (s *Server) handleValidateConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Filename string `json:"filename"`
		Content  string `json:"content"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	if req.Filename == "" {
		req.Filename = "sandbox.cfg"
	}
	res := config.ValidateText(req.Filename, req.Content)
	res.Errors = nonNilSlice(res.Errors)
	res.Warnings = nonNilSlice(res.Warnings)
	if res.Counts == nil {
		res.Counts = map[string]int{}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleReloadConfig(w http.ResponseWriter, r *http.Request) {
	if s.config == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "broker is not configured")
		return
	}
	actor := currentClaims(r).Username
	resp, err := s.config.TriggerReload(r.Context())
	s.audit(r.Context(), actor, "RELOAD_CONFIG", "arbiter", mustJSON(resp))
	if err != nil || !resp.OK {
		s.writeConfigRPCError(w, r, "arbiter", err, resp.Message, false)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
