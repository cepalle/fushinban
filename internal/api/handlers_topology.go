// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/graph"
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
	adj map[string][]string,
) ([]impactNodeDTO, bool) {
	rootID, ok := resolveImpactRootID(rootParam, nodeIndex)
	if !ok {
		return []impactNodeDTO{}, false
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
	return kept, truncated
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

type impactGraphPayload struct {
	body       []byte
	totalNodes int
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

func (s *Server) computeImpactGraph(ctx context.Context, reqID, rootParam string, radius, maxNodes int) (impactGraphPayload, error) {
	return s.computeImpactGraphScoped(ctx, reqID, rootParam, radius, maxNodes, nil)
}

func (s *Server) computeImpactGraphScoped(ctx context.Context, reqID, rootParam string, radius, maxNodes int, scope *contactScope) (impactGraphPayload, error) {
	var edges []graph.Edge
	if s.topology != nil {
		if fetched, edgeErr := s.topology.GetEdges(ctx); edgeErr != nil {
			s.logger.Warn("impact graph get edges failed; returning nodes without edges", "request_id", reqID, "err", edgeErr)
		} else {
			edges = fetched
		}
	}

	fetchLimit := maxNodes + 1
	hosts, services, err := s.store.ListImpactSubgraph(ctx, rootParam, fetchLimit)
	if err != nil {
		return impactGraphPayload{}, err
	}
	var adj map[string][]string
	if rootParam != "" && len(edges) > 0 {
		adj = buildImpactAdjacency(edges)
		if len(hosts)+len(services) < fetchLimit {
			hosts, services, err = s.expandRootedSubgraphFromEdges(ctx, rootParam, radius, fetchLimit, adj, hosts, services)
			if err != nil {
				return impactGraphPayload{}, err
			}
		}
	}
	if scope != nil {
		hosts = filterHostsByScope(hosts, scope)
		services = filterServicesByScope(services, scope)
	}

	nodes, nodeIndex := buildImpactNodeDTOs(hosts, services)
	totalNodes := len(nodes)

	truncated := false
	if rootParam != "" {
		nodes, truncated = selectRootedImpactSubgraph(rootParam, radius, maxNodes, nodes, nodeIndex, adj)
	} else if len(nodes) > maxNodes {
		truncated = true
		nodes = truncateUnrootedImpactGraph(maxNodes, nodes)
	}
	edgeList := filterGraphEdgesByNodes(edges, nodes)

	resp := map[string]any{
		"nodes": nodes,
		"edges": edgeList,
	}
	if truncated {
		resp["truncated"] = true
		resp["total_nodes"] = totalNodes
	}
	body, err := json.Marshal(resp)
	if err != nil {
		return impactGraphPayload{}, err
	}
	return impactGraphPayload{body: body, totalNodes: totalNodes}, nil
}

func (s *Server) handleImpactGraph(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	rootParam, radius, maxNodes, errMsg := parseImpactGraphParams(r)
	if errMsg != "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", errMsg)
		return
	}

	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	scopeKey := ""
	if scope != nil {
		scopeKey = scope.ContactName
	}
	sfKey := impactGraphRoleBucket(currentRole(r)) + "\x00" + scopeKey + "\x00" + rootParam + "\x00" + strconv.Itoa(radius) + "\x00" + strconv.Itoa(maxNodes)
	reqID := RequestIDFromContext(r.Context())
	sfBaseCtx := context.WithoutCancel(r.Context())
	ch := s.impactGraphSF.DoChan(sfKey, func() (any, error) {
		sfCtx, cancel := context.WithTimeout(sfBaseCtx, singleflightQueryTimeout)
		defer cancel()
		return s.computeImpactGraphScoped(sfCtx, reqID, rootParam, radius, maxNodes, scope)
	})

	var payload impactGraphPayload
	select {
	case res := <-ch:
		if res.Err != nil {
			s.writeInternalError(w, r, "impact graph query failed", res.Err)
			return
		}
		payload = res.Val.(impactGraphPayload)
	case <-r.Context().Done():
		s.writeInternalError(w, r, "impact graph request cancelled", r.Context().Err())
		return
	}

	w.Header().Set("X-Total-Count", strconv.Itoa(payload.totalNodes))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload.body) //nolint:errcheck // best-effort HTTP JSON response write after status sent
}

func (s *Server) expandRootedSubgraphFromEdges(
	ctx context.Context,
	rootParam string,
	radius, maxNodes int,
	adj map[string][]string,
	hosts []domain.HostStatus,
	services []domain.ServiceStatus,
) ([]domain.HostStatus, []domain.ServiceStatus, error) {
	haveHost := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		haveHost[h.Name] = true
	}
	haveSvc := make(map[string]bool, len(services))
	for _, svc := range services {
		haveSvc[svc.HostName+"/"+svc.Description] = true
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
	pendingHosts := make(map[string]bool)
	pendingSvcs := make(map[string]bool)
	var missingHostNames []string
	var missingSvcKeys []domain.ServiceKey
	remaining := maxNodes - (len(hosts) + len(services))

	for len(queue) > 0 && remaining > 0 {
		cur := queue[0]
		queue = queue[1:]
		if strings.HasPrefix(cur.id, "host:") {
			name := strings.TrimPrefix(cur.id, "host:")
			if !haveHost[name] && !pendingHosts[name] {
				pendingHosts[name] = true
				missingHostNames = append(missingHostNames, name)
				remaining--
			}
		} else if strings.HasPrefix(cur.id, "service:") {
			rest := strings.TrimPrefix(cur.id, "service:")
			if host, desc, ok := strings.Cut(rest, "/"); ok && !haveSvc[rest] && !pendingSvcs[rest] {
				pendingSvcs[rest] = true
				missingSvcKeys = append(missingSvcKeys, domain.ServiceKey{HostName: host, Description: desc})
				remaining--
			}
		}
		if cur.depth >= radius || remaining <= 0 {
			continue
		}
		for _, nb := range adj[cur.id] {
			if !visited[nb] {
				visited[nb] = true
				queue = append(queue, bfsItem{id: nb, depth: cur.depth + 1})
			}
		}
	}

	if len(missingHostNames) > 0 {
		fetched, err := s.store.GetHostsByNames(ctx, missingHostNames, true)
		if err != nil {
			return nil, nil, err
		}
		for _, h := range fetched {
			if !haveHost[h.Name] {
				hosts = append(hosts, h)
				haveHost[h.Name] = true
			}
		}
	}
	if len(missingSvcKeys) > 0 {
		fetched, err := s.store.GetServicesByKeys(ctx, missingSvcKeys, true)
		if err != nil {
			return nil, nil, err
		}
		for _, svc := range fetched {
			key := svc.HostName + "/" + svc.Description
			if !haveSvc[key] {
				services = append(services, svc)
				haveSvc[key] = true
			}
		}
	}
	return hosts, services, nil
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

// configSnapshot caches a compiled Arbiter config snapshot keyed by config hash.
// Admin and contacts JSON bodies are serialized eagerly on creation so the large raw
// objs map graph can be released immediately; redacted JSON is computed lazily from
// adminBody by unmarshaling and redacting in place.
type configSnapshot struct {
	hash string
	objs map[string]any // cleared to nil immediately after eager serialization in newConfigSnapshot

	scopeIndex *contactScopeIndex

	adminBody []byte
	adminErr  error

	redactedOnce sync.Once
	redactedBody []byte
	redactedErr  error

	contactsBody []byte
	contactsErr  error
}

func newConfigSnapshot(hash string, objs map[string]any) *configSnapshot {
	snap := &configSnapshot{
		hash:       hash,
		scopeIndex: extractContactScopeIndex(objs),
	}
	snap.adminBody, snap.adminErr = json.Marshal(objs)
	snap.contactsBody, snap.contactsErr = json.Marshal(extractContactNames(objs["contacts"]))
	snap.objs = nil
	return snap
}

func (c *configSnapshot) marshalAdmin() ([]byte, error) {
	return c.adminBody, c.adminErr
}

func (c *configSnapshot) marshalRedacted() ([]byte, error) {
	c.redactedOnce.Do(func() {
		if c.adminErr != nil {
			c.redactedErr = c.adminErr
			return
		}
		var parsed any
		if err := json.Unmarshal(c.adminBody, &parsed); err != nil {
			c.redactedErr = err
			return
		}
		c.redactedBody, c.redactedErr = json.Marshal(redactConfigValueInPlace("", parsed))
	})
	return c.redactedBody, c.redactedErr
}

func (c *configSnapshot) marshalContacts() ([]byte, error) {
	return c.contactsBody, c.contactsErr
}

func (s *Server) getConfigSnapshot(ctx context.Context) (*configSnapshot, error) {
	var configHash string
	if s.topology != nil {
		if topo, err := s.topology.GetTopology(ctx); err == nil {
			configHash = topo.ConfigHash
		}
	}
	if configHash != "" {
		s.configSnapMu.RLock()
		snap := s.configSnap
		s.configSnapMu.RUnlock()
		if snap != nil && snap.hash == configHash {
			return snap, nil
		}
	}

	ch := s.configSF.DoChan("config:"+configHash, func() (any, error) {
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), singleflightQueryTimeout)
		defer cancel()

		if configHash != "" {
			s.configSnapMu.RLock()
			snap := s.configSnap
			s.configSnapMu.RUnlock()
			if snap != nil && snap.hash == configHash {
				return snap, nil
			}
		}

		var snap *configSnapshot
		{
			objs, err := s.config.GetConfigObjects(sfCtx)
			if err != nil {
				return nil, err
			}
			snap = newConfigSnapshot(configHash, objs)
		}
		if configHash != "" {
			s.configSnapMu.Lock()
			s.configSnap = snap
			s.configSnapMu.Unlock()
		}
		return snap, nil
	})

	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*configSnapshot), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Server) handleListConfigContacts(w http.ResponseWriter, r *http.Request) {
	if s.config == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "broker is not configured")
		return
	}
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	if scope != nil {
		writeJSON(w, http.StatusOK, []string{scope.ContactName})
		return
	}
	snap, err := s.getConfigSnapshot(r.Context())
	if err != nil {
		s.writeBadGatewayError(w, r, "get config contacts failed", err)
		return
	}
	body, err := snap.marshalContacts()
	if err != nil {
		s.writeInternalError(w, r, "marshal config contacts failed", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body) //nolint:errcheck // best-effort HTTP JSON response write after status sent
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	if s.config == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "broker is not configured")
		return
	}
	snap, err := s.getConfigSnapshot(r.Context())
	if err != nil {
		s.writeBadGatewayError(w, r, "get config objects failed", err)
		return
	}
	claims := currentClaims(r)
	isAdmin := claims != nil && claims.Role == "admin"

	var body []byte
	if isAdmin {
		body, err = snap.marshalAdmin()
	} else {
		scope, sErr := s.resolveContactScope(r.Context(), claims)
		if sErr != nil {
			s.writeBadGatewayError(w, r, "failed to resolve contact visibility scope", sErr)
			return
		}
		if scope != nil {
			if scoped, ok := filterConfigObjectsByScope(snap.adminBody, scope); ok {
				body, err = json.Marshal(redactConfigValueInPlace("", scoped))
			} else {
				body, err = snap.marshalRedacted()
			}
		} else {
			body, err = snap.marshalRedacted()
		}
	}
	if err != nil {
		s.writeInternalError(w, r, "marshal config objects failed", err)
		return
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
