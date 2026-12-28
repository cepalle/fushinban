// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"regexp"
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
	maxImpactMaxNodes     = 5000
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

func (s *Server) handleImpactGraph(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rootParam := strings.TrimSpace(q.Get("root"))

	radius := defaultImpactRadius
	if rawR := strings.TrimSpace(q.Get("radius")); rawR != "" {
		parsed, err := strconv.Atoi(rawR)
		if err != nil || parsed < 0 {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "radius must be a non-negative integer")
			return
		}
		if parsed > maxImpactRadius {
			parsed = maxImpactRadius
		}
		radius = parsed
	}

	maxNodes := defaultImpactMaxNodes
	if rawMax := strings.TrimSpace(q.Get("max_nodes")); rawMax != "" {
		parsed, err := strconv.Atoi(rawMax)
		if err != nil || parsed <= 0 {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "max_nodes must be a positive integer")
			return
		}
		if parsed > maxImpactMaxNodes {
			parsed = maxImpactMaxNodes
		}
		maxNodes = parsed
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
	if ks, ok := s.stateStore.(store.KeysetStateStore); ok {
		hosts, services, err = ks.ListImpactSubgraph(r.Context(), rootParam, maxNodes)
		if err != nil {
			s.writeInternalError(w, r, "impact graph subgraph query failed", err)
			return
		}
		if rootParam != "" && len(edges) > 0 && len(hosts)+len(services) < maxNodes {
			hosts, services = s.expandRootedSubgraphFromEdges(r, rootParam, radius, maxNodes, edges, hosts, services)
		}
	} else {
		hosts, err = s.stateStore.ListHosts(r.Context(), store.HostFilter{})
		if err != nil {
			s.writeInternalError(w, r, "impact graph list hosts failed", err)
			return
		}
		services, err = s.stateStore.ListServices(r.Context(), store.ServiceFilter{})
		if err != nil {
			s.writeInternalError(w, r, "impact graph list services failed", err)
			return
		}
	}

	type nodeDTO struct {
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

	nodes := make([]nodeDTO, 0, len(hosts)+len(services))
	nodeIndex := make(map[string]int, len(hosts)+len(services))
	for _, h := range hosts {
		id := "host:" + h.Name
		nodeIndex[id] = len(nodes)
		nodes = append(nodes, nodeDTO{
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
		nodes = append(nodes, nodeDTO{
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

	type edgeDTO struct {
		From string `json:"from"`
		To   string `json:"to"`
		Kind string `json:"kind"`
	}
	edgeID := func(obj, host, svc string) string {
		if obj == "service" {
			return "service:" + host + "/" + svc
		}
		return "host:" + host
	}
	edgeList := make([]edgeDTO, 0, len(edges))
	for _, e := range edges {
		edgeList = append(edgeList, edgeDTO{
			From: edgeID(string(e.From.ObjectType), e.From.HostName, e.From.ServiceDesc),
			To:   edgeID(string(e.To.ObjectType), e.To.HostName, e.To.ServiceDesc),
			Kind: e.Kind,
		})
	}

	totalNodes := len(nodes)
	w.Header().Set("X-Total-Count", strconv.Itoa(totalNodes))

	truncated := false
	if rootParam != "" {
		rootID := rootParam
		if _, ok := nodeIndex[rootID]; !ok {
			if _, okHost := nodeIndex["host:"+rootParam]; okHost {
				rootID = "host:" + rootParam
			} else if _, okSvc := nodeIndex["service:"+rootParam]; okSvc {
				rootID = "service:" + rootParam
			}
		}

		if _, ok := nodeIndex[rootID]; !ok {
			nodes = []nodeDTO{}
			edgeList = []edgeDTO{}
		} else {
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
			kept := make([]nodeDTO, 0, min(maxNodes, len(nodes)))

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
					if !visited[nb] {
						visited[nb] = true
						if len(kept)+len(queue) >= maxNodes {
							truncated = true
							continue
						}
						queue = append(queue, bfsItem{id: nb, depth: cur.depth + 1})
					}
				}
			}

			keptSet := make(map[string]bool, len(kept))
			for _, n := range kept {
				keptSet[n.ID] = true
			}
			filteredEdges := make([]edgeDTO, 0)
			for _, e := range edgeList {
				if keptSet[e.From] && keptSet[e.To] {
					filteredEdges = append(filteredEdges, e)
				}
			}
			nodes = kept
			edgeList = filteredEdges
		}
	} else if len(nodes) > maxNodes {
		truncated = true
		// Prioritize active problems and impacted nodes when truncating large graphs.
		kept := make([]nodeDTO, 0, maxNodes)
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
		keptSet := make(map[string]bool, len(kept))
		for _, n := range kept {
			keptSet[n.ID] = true
		}
		filteredEdges := make([]edgeDTO, 0)
		for _, e := range edgeList {
			if keptSet[e.From] && keptSet[e.To] {
				filteredEdges = append(filteredEdges, e)
			}
		}
		nodes = kept
		edgeList = filteredEdges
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

var (
	secretFlagRe     = regexp.MustCompile(`(?i)(\s|^)(-[PuAa]|--(?:password|passwd|pass|token|secret|api-key|apikey|auth-token|auth-pass|priv-pass|auth|bearer|community))(\s+|=)([^\s'"]+|'[^']*'|"[^"]*")`)
	snmpSecretFlagRe = regexp.MustCompile(`(\s|^)(-[CAX])(\s+|=)([^\s'"]+|'[^']*'|"[^"]*")`)
	secretKVRe       = regexp.MustCompile(`(?i)\b(password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|client_secret|auth[_-]?token|passphrase|community|webhook|x-api-key|x-auth-token)\s*([:=])\s*([^\s,'";]+)`)
	secretURLCreds   = regexp.MustCompile(`(://[^/\s:@]+:)([^/\s@]+)(@)`)
	bearerTokenRe    = regexp.MustCompile(`(?i)(bearer\s+)([A-Za-z0-9._~+/=-]{6,})`)
	basicAuthRe      = regexp.MustCompile(`(?i)(basic\s+)([A-Za-z0-9+/=]{4,})`)
	nagiosBangArgsRe = regexp.MustCompile(`^([A-Za-z0-9_.:/-]+)(![^\r\n]+)$`)
	secretPassKeyRe  = regexp.MustCompile(`(?i)(?:^|[^a-z])pass(?:[^a-z]|$)|pass(?:wd|word|phrase)|[a-z0-9]Pass(?:$|[A-Z_])`)
	secretAuthKeyRe  = regexp.MustCompile(`(?i)auth`)
)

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

func isViewerRole(role string) bool {
	return role != "admin" && role != "operator"
}

func isSecretKey(k string) bool {
	lk := strings.ToLower(strings.TrimSpace(k))
	if lk == "" {
		return false
	}
	for _, marker := range []string{
		"community", "password", "passwd", "pwd", "secret", "token",
		"webhook", "access_key", "accesskey", "private_key", "privatekey",
		"api_key", "apikey", "passphrase", "credential", "authorization",
	} {
		if strings.Contains(lk, marker) {
			return true
		}
	}
	if secretPassKeyRe.MatchString(strings.TrimSpace(k)) {
		return true
	}
	if secretAuthKeyRe.MatchString(lk) && lk != "author" && lk != "authority" {
		return true
	}
	return false
}

func redactSecretString(s string) string {
	if s == "" {
		return s
	}
	if m := nagiosBangArgsRe.FindStringSubmatch(s); len(m) == 3 {
		parts := strings.Split(m[2], "!")
		var b strings.Builder
		b.WriteString(m[1])
		for _, part := range parts[1:] {
			b.WriteByte('!')
			if part != "" {
				b.WriteString("[REDACTED]")
			}
		}
		return b.String()
	}
	out := secretURLCreds.ReplaceAllString(s, "${1}[REDACTED]${3}")
	out = snmpSecretFlagRe.ReplaceAllString(out, "${1}${2}${3}[REDACTED]")
	out = secretFlagRe.ReplaceAllString(out, "${1}${2}${3}[REDACTED]")
	out = secretKVRe.ReplaceAllString(out, "${1}${2}[REDACTED]")
	out = bearerTokenRe.ReplaceAllString(out, "${1}[REDACTED]")
	out = basicAuthRe.ReplaceAllString(out, "${1}[REDACTED]")
	return out
}

func redactCustomVars(vars map[string]string) map[string]string {
	if len(vars) == 0 {
		return vars
	}
	cp := make(map[string]string, len(vars))
	for k, v := range vars {
		if isSecretKey(k) || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(k)), "$USER") {
			cp[k] = "[REDACTED]"
		} else {
			cp[k] = redactSecretString(v)
		}
	}
	return cp
}

func redactHostForRole(h domain.HostStatus, role string) domain.HostStatus {
	if !isViewerRole(role) {
		return h
	}
	if h.CheckCommand != "" {
		h.CheckCommand = "[REDACTED]"
	}
	if h.EventHandler != "" {
		h.EventHandler = "[REDACTED]"
	}
	if len(h.CustomVars) > 0 {
		h.CustomVars = redactCustomVars(h.CustomVars)
	}
	return h
}

func redactHostsForRole(hosts []domain.HostStatus, role string) []domain.HostStatus {
	if !isViewerRole(role) || len(hosts) == 0 {
		return hosts
	}
	out := make([]domain.HostStatus, len(hosts))
	for i, h := range hosts {
		out[i] = redactHostForRole(h, role)
	}
	return out
}

func redactServiceForRole(svc domain.ServiceStatus, role string) domain.ServiceStatus {
	if !isViewerRole(role) {
		return svc
	}
	if svc.CheckCommand != "" {
		svc.CheckCommand = "[REDACTED]"
	}
	if svc.EventHandler != "" {
		svc.EventHandler = "[REDACTED]"
	}
	if len(svc.CustomVars) > 0 {
		svc.CustomVars = redactCustomVars(svc.CustomVars)
	}
	return svc
}

func redactServicesForRole(svcs []domain.ServiceStatus, role string) []domain.ServiceStatus {
	if !isViewerRole(role) || len(svcs) == 0 {
		return svcs
	}
	out := make([]domain.ServiceStatus, len(svcs))
	for i, svc := range svcs {
		out[i] = redactServiceForRole(svc, role)
	}
	return out
}

func redactStreamValue(key string, v any) any {
	lk := strings.ToLower(strings.TrimSpace(key))
	if lk == "check_command" || lk == "event_handler" {
		if s, ok := v.(string); ok && s != "" {
			return "[REDACTED]"
		}
	}
	if lk == "custom_vars" {
		if m, ok := v.(map[string]any); ok {
			cp := make(map[string]any, len(m))
			for mk, mv := range m {
				if isSecretKey(mk) || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(mk)), "$USER") {
					cp[mk] = "[REDACTED]"
				} else if s, ok := mv.(string); ok {
					cp[mk] = redactSecretString(s)
				} else {
					cp[mk] = redactStreamValue(mk, mv)
				}
			}
			return cp
		}
	}
	if isSecretKey(key) {
		return "[REDACTED]"
	}
	switch val := v.(type) {
	case map[string]any:
		cp := make(map[string]any, len(val))
		for k, item := range val {
			cp[k] = redactStreamValue(k, item)
		}
		return cp
	case []any:
		cp := make([]any, len(val))
		for i, item := range val {
			cp[i] = redactStreamValue("", item)
		}
		return cp
	case string:
		return redactSecretString(val)
	default:
		return v
	}
}

func redactStreamEventJSON(raw []byte) []byte {
	var ev domain.StreamEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return raw
	}
	if len(ev.Data) == 0 {
		return raw
	}
	var payload any
	if err := json.Unmarshal(ev.Data, &payload); err != nil {
		return raw
	}
	ev.Data = mustJSON(redactStreamValue("", payload))
	out, err := json.Marshal(ev)
	if err != nil {
		return raw
	}
	return out
}

func redactConfigValue(key string, v any) any {
	if strings.EqualFold(key, "user_macros") {
		if m, ok := v.(map[string]any); ok {
			cp := make(map[string]any, len(m))
			for mk := range m {
				cp[mk] = "[REDACTED]"
			}
			return cp
		}
		if m, ok := v.(map[string]string); ok {
			cp := make(map[string]string, len(m))
			for mk := range m {
				cp[mk] = "[REDACTED]"
			}
			return cp
		}
	}
	if isSecretKey(key) {
		return "[REDACTED]"
	}
	switch val := v.(type) {
	case map[string]any:
		cp := make(map[string]any, len(val))
		for k, item := range val {
			cp[k] = redactConfigValue(k, item)
		}
		return cp
	case map[string]string:
		cp := make(map[string]string, len(val))
		for k, item := range val {
			if isSecretKey(k) || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(k)), "$USER") {
				cp[k] = "[REDACTED]"
			} else {
				cp[k] = redactSecretString(item)
			}
		}
		return cp
	case []any:
		cp := make([]any, len(val))
		for i, item := range val {
			cp[i] = redactConfigValue("", item)
		}
		return cp
	case string:
		return redactSecretString(val)
	case nil, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return val
	default:
		rv := reflect.ValueOf(val)
		if rv.Kind() == reflect.Pointer && rv.IsNil() {
			return nil
		}
		switch rv.Kind() {
		case reflect.Struct, reflect.Slice, reflect.Array, reflect.Map, reflect.Pointer:
			raw, err := json.Marshal(val)
			if err != nil {
				return "[REDACTED]"
			}
			var normalized any
			if err := json.Unmarshal(raw, &normalized); err != nil {
				return "[REDACTED]"
			}
			return redactConfigValue("", normalized)
		default:
			return val
		}
	}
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
	objs, err := s.config.GetConfigObjects(r.Context())
	if err != nil {
		s.writeBadGatewayError(w, r, "get config objects failed", err)
		return
	}
	claims := currentClaims(r)
	if claims == nil || claims.Role != "admin" {
		redacted := redactConfigValue("", objs)
		writeJSON(w, http.StatusOK, redacted)
		return
	}
	writeJSON(w, http.StatusOK, objs)
}

func (s *Server) handleValidateConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Filename string `json:"filename"`
		Content  string `json:"content"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_json", "invalid request body")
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
