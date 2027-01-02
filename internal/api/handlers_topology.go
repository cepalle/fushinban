// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/graph"
	"github.com/cepalle/fushinban/internal/nagfmt"
	"github.com/cepalle/fushinban/internal/rpc"
)

func redactTopologyForRole(topo rpc.TopologySnapshot, role string) rpc.TopologySnapshot {
	topo.Realms = nonNilSlice(topo.Realms)
	if isAdminRole(role) {
		topo.Daemons = nonNilSlice(topo.Daemons)
		return topo
	}
	daemons := make([]domain.DaemonInfo, len(topo.Daemons))
	for i, d := range topo.Daemons {
		d.LastPushError = ""
		daemons[i] = d
	}
	topo.Daemons = daemons
	return topo
}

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
	topo = redactTopologyForRole(topo, currentRole(r))
	writeJSON(w, http.StatusOK, topo)
}

func isArbiterUnavailableErr(err error) bool {
	if err == nil {
		return false
	}
	if rpc.IsHTTPStatus(err, http.StatusServiceUnavailable) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "arbiter url not configured") ||
		strings.Contains(msg, "no active arbiter available") ||
		strings.Contains(msg, "arbiter is in standby") ||
		strings.Contains(msg, "arbiter is not the active leader") ||
		isTransportError(err)
}

func (s *Server) handleResyncDaemon(w http.ResponseWriter, r *http.Request) {
	if s.daemonResync == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "arbiter_unavailable", "daemon resync broker is not configured")
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "daemon name is required")
		return
	}
	actor := currentActor(r)
	resp, err := s.daemonResync.ResyncDaemon(r.Context(), name)
	auditPayload := map[string]any{
		"daemon":      name,
		"ok":          err == nil && resp.OK,
		"config_hash": resp.ConfigHash,
	}
	if err != nil {
		auditPayload["error"] = redactSecretString(err.Error())
	} else if resp.Error != "" {
		auditPayload["error"] = redactSecretString(resp.Error)
	}
	s.audit(r.Context(), actor, "RESYNC_DAEMON", name, mustJSON(auditPayload))
	if err != nil {
		switch {
		case rpc.IsHTTPStatus(err, http.StatusNotFound) || isNotFoundErr(err):
			writeProblemReq(w, r, http.StatusNotFound, "not_found", extractErrorDetail(err, "daemon not found"))
		case rpc.IsHTTPStatus(err, http.StatusBadRequest):
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", extractErrorDetail(err, "daemon cannot be resynced"))
		case isArbiterUnavailableErr(err):
			writeProblemReq(w, r, http.StatusServiceUnavailable, "arbiter_unavailable", "active arbiter is unavailable")
		default:
			detail := resp.Error
			if detail == "" {
				detail = extractErrorDetail(err, "targeted daemon resync failed")
			}
			writeProblemReq(w, r, http.StatusBadGateway, "resync_failed", redactSecretString(detail))
		}
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func parseImpactGraphParams(r *http.Request) (impactGraphQuery, string) {
	q := r.URL.Query()
	return parseImpactGraphQueryParams(
		q.Get("root"),
		q.Get("radius"),
		q.Get("max_nodes"),
		q.Get("realm"),
		q.Get("problems_only"),
	)
}

type impactGraphPayload struct {
	body       []byte
	totalNodes int
}

func (s *Server) computeImpactGraph(ctx context.Context, reqID, rootParam string, radius, maxNodes int, scope *catalog.Scope) (impactGraphPayload, error) {
	return s.computeImpactGraphQuery(ctx, reqID, impactGraphQuery{
		root:     rootParam,
		radius:   radius,
		maxNodes: maxNodes,
	}, scope)
}

func (s *Server) computeImpactGraphQuery(ctx context.Context, reqID string, query impactGraphQuery, scope *catalog.Scope) (impactGraphPayload, error) {
	var edges []graph.Edge
	if s.topology != nil {
		if fetched, edgeErr := s.topology.GetEdges(ctx); edgeErr != nil {
			s.logger.Warn("impact graph get edges failed; returning nodes without edges", "request_id", reqID, "err", edgeErr)
		} else {
			edges = fetched
		}
	}

	var (
		nodes      []impactNodeDTO
		totalNodes int
		truncated  bool
	)
	if query.root == "" && (!scope.Unrestricted() || query.realm != "" || query.problemsOnly) {
		// Project directly from the cached state view with zero 250k struct copies.
		snap, err := s.stateCache.load(ctx, s.stateStore, s.nowTime().UTC())
		if err != nil {
			return impactGraphPayload{}, err
		}
		nodes, totalNodes, truncated = selectImpactNodesFromView(snap.view(scope), query)
	} else {
		fetchLimit := query.maxNodes + 1
		hosts, services, err := s.store.ListImpactSubgraph(ctx, query.root, fetchLimit)
		if err != nil {
			return impactGraphPayload{}, err
		}
		var adj map[string][]string
		if query.root != "" && len(edges) > 0 {
			adj = buildImpactAdjacency(edges)
			if len(hosts)+len(services) < fetchLimit {
				hosts, services, err = s.expandRootedSubgraphFromEdges(ctx, query.root, query.radius, fetchLimit, adj, hosts, services)
				if err != nil {
					return impactGraphPayload{}, err
				}
			}
		}
		hosts, services = hostsInScope(scope, hosts), servicesInScope(scope, services)

		var nodeIndex map[string]int
		nodes, nodeIndex = buildImpactNodeDTOs(hosts, services)
		if query.root != "" {
			nodes, totalNodes, truncated = selectFilteredRootedImpactSubgraph(
				query.root, query.radius, query.maxNodes, query.realm, query.problemsOnly, nodes, nodeIndex, adj,
			)
		} else {
			nodes = filterImpactNodes(nodes, query.realm, query.problemsOnly)
			totalNodes = len(nodes)
			if len(nodes) > query.maxNodes {
				truncated = true
				nodes = truncateUnrootedImpactGraph(query.maxNodes, nodes)
			}
		}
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

func (s *Server) currentConfigHash() string {
	s.configSnapMu.RLock()
	snap := s.configSnap
	s.configSnapMu.RUnlock()
	if snap == nil {
		return ""
	}
	return snap.hash
}

func (s *Server) handleImpactGraph(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	query, errMsg := parseImpactGraphParams(r)
	if errMsg != "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", errMsg)
		return
	}

	scope := scopeOf(r)
	sfKey := strings.Join([]string{
		s.currentConfigHash(),
		impactGraphRoleBucket(currentRole(r)), strconv.FormatBool(scope.Unrestricted()), scope.Contact(),
		query.root, strconv.Itoa(query.radius), strconv.Itoa(query.maxNodes),
		strings.ToLower(query.realm), strconv.FormatBool(query.problemsOnly),
	}, "\x00")
	reqID := RequestIDFromContext(r.Context())
	payload, err := doSingleflight(r.Context(), &s.impactGraphSF, sfKey, func(sfCtx context.Context) (impactGraphPayload, error) {
		return s.computeImpactGraphQuery(sfCtx, reqID, query, scope)
	})
	if err != nil {
		s.writeInternalError(w, r, "impact graph query failed", err)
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
	missingHostNames, missingSvcKeys := planImpactGraphExpansion(rootParam, radius, maxNodes, adj, haveHost, haveSvc)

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

// configSnapshot caches a compiled Arbiter config snapshot keyed by config hash, as JSON. The
// redacted body is computed lazily. Raw $USERn$ resource macros are extracted into an internal
// field and stripped from adminBody so GET /api/v1/config never exposes them for any role.
type configSnapshot struct {
	hash       string
	catalog    *catalog.Catalog
	userMacros map[string]string

	adminBody []byte

	redactedOnce sync.Once
	redactedBody []byte
	redactedErr  error

	contactsBody     []byte
	filterValuesBody []byte

	settingsOnce sync.Once
	settings     nagfmt.Settings
	settingsErr  error

	objectsOnce sync.Once
	objects     *parsedConfigObjects
	objectsErr  error
}

// objectSettings returns the settings of hosts and services that the state does not repeat.
func (c *configSnapshot) objectSettings() (nagfmt.Settings, error) {
	c.settingsOnce.Do(func() {
		objects, err := catalog.ParseObjects(c.adminBody)
		if err != nil {
			c.settingsErr = err
			return
		}
		c.settings = nagfmt.SettingsOf(objects)
	})
	return c.settings, c.settingsErr
}

// stripConfigUserMacros extracts top-level "user_macros" into an internal map
// and removes the key from the JSON payload without decoding large host/service
// arrays, ensuring GET /api/v1/config never leaks raw $USERn$ credentials.
func stripConfigUserMacros(body []byte) (sanitized []byte, userMacros map[string]string, err error) {
	if !bytes.Contains(body, []byte(`"user_macros"`)) {
		return body, nil, nil
	}
	trimmedBody := bytes.TrimSpace(body)
	if len(trimmedBody) == 0 || trimmedBody[0] != '{' {
		return body, nil, nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(trimmedBody, &top); err != nil {
		return nil, nil, fmt.Errorf("decode config snapshot: %w", err)
	}
	rawUM, ok := top["user_macros"]
	if !ok {
		return body, nil, nil
	}
	trimmed := bytes.TrimSpace(rawUM)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		var parsed map[string]string
		if umErr := json.Unmarshal(trimmed, &parsed); umErr == nil && len(parsed) > 0 {
			userMacros = parsed
		}
	}
	delete(top, "user_macros")
	sanitized, err = json.Marshal(top)
	if err != nil {
		return nil, nil, fmt.Errorf("strip user_macros from config snapshot: %w", err)
	}
	return sanitized, userMacros, nil
}

func newConfigSnapshot(hash string, body []byte) (*configSnapshot, error) {
	sanitized, userMacros, err := stripConfigUserMacros(body)
	if err != nil {
		return nil, err
	}
	snap := &configSnapshot{
		hash:       hash,
		userMacros: userMacros,
		adminBody:  sanitized,
	}
	if snap.catalog, err = catalog.Parse(sanitized); err != nil {
		return nil, err
	}
	if snap.contactsBody, err = json.Marshal(contactNames(snap.catalog)); err != nil {
		return nil, fmt.Errorf("encode contact names: %w", err)
	}
	if snap.filterValuesBody, err = json.Marshal(snap.catalog.FilterValues(catalog.Everything())); err != nil {
		return nil, fmt.Errorf("encode filter values: %w", err)
	}
	return snap, nil
}

// visibleTo returns the configuration as a caller may read it: only administrators see secrets,
// and contacts only see what concerns them.
func (c *configSnapshot) visibleTo(role string, scope *catalog.Scope) ([]byte, error) {
	switch {
	case isAdminRole(role):
		return c.adminBody, nil
	case scope.Unrestricted():
		return c.marshalRedacted()
	default:
		return scopedConfig(c, scope)
	}
}

func (c *configSnapshot) marshalRedacted() ([]byte, error) {
	c.redactedOnce.Do(func() {
		var parsed any
		if err := json.Unmarshal(c.adminBody, &parsed); err != nil {
			c.redactedErr = err
			return
		}
		c.redactedBody, c.redactedErr = json.Marshal(redactConfigValueInPlace("", parsed))
	})
	return c.redactedBody, c.redactedErr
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

	return doSingleflight(ctx, &s.configSF, "config:"+configHash, func(sfCtx context.Context) (*configSnapshot, error) {
		if configHash != "" {
			s.configSnapMu.RLock()
			snap := s.configSnap
			s.configSnapMu.RUnlock()
			if snap != nil && snap.hash == configHash {
				return snap, nil
			}
		}

		body, err := s.config.ConfigObjectsJSON(sfCtx)
		if err != nil {
			return nil, err
		}
		snap, err := newConfigSnapshot(configHash, body)
		if err != nil {
			return nil, err
		}
		if configHash != "" {
			s.configSnapMu.Lock()
			s.configSnap = snap
			s.configSnapMu.Unlock()
		}
		return snap, nil
	})
}

func (s *Server) handleListConfigContacts(w http.ResponseWriter, r *http.Request) {
	if s.config == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "broker is not configured")
		return
	}
	if scope := scopeOf(r); !scope.Unrestricted() {
		writeJSON(w, http.StatusOK, []string{scope.Contact()})
		return
	}
	snap, err := s.getConfigSnapshot(r.Context())
	if err != nil {
		s.writeBadGatewayError(w, r, "get config contacts failed", err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(snap.contactsBody) //nolint:errcheck // best-effort HTTP JSON response write after status sent
}

// handleConfigFilterValues returns the names of the realms and groups the caller can filter by.
func (s *Server) handleConfigFilterValues(w http.ResponseWriter, r *http.Request) {
	if s.config == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "broker is not configured")
		return
	}
	snap, err := s.getConfigSnapshot(r.Context())
	if err != nil {
		s.writeBadGatewayError(w, r, "get config filter values failed", err)
		return
	}
	scope := scopeOf(r)
	if scope.Unrestricted() {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(snap.filterValuesBody) //nolint:errcheck // best-effort HTTP JSON response write after status sent
		return
	}
	writeJSON(w, http.StatusOK, snap.catalog.FilterValues(scope))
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
	body, err := snap.visibleTo(currentRole(r), scopeOf(r))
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
		Overlay  bool   `json:"overlay"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	if req.Filename == "" {
		req.Filename = "sandbox.cfg"
	}
	var res config.ValidationResult
	if req.Overlay {
		delegated := delegatedContact(r)
		if !isAdminRole(currentRole(r)) && delegated == "" {
			writeProblemReq(w, r, http.StatusForbidden, "forbidden", "config editing permission required for live overlay validation")
			return
		}
		cf := s.configFileClient()
		if cf == nil {
			writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "config file broker is not configured")
			return
		}
		baseFiles, _, err := s.loadAllConfigFileContents(r.Context(), cf, false)
		if err != nil {
			s.writeBadGatewayError(w, r, "load live config files for validation failed", err)
			return
		}
		var canRead func(path, content string) bool
		if delegated != "" {
			scope := scopeOf(r)
			canRead = func(path, content string) bool {
				return canDelegatedReadFile(path, content, scope)
			}
		}
		res, _ = config.ValidateDraftOverlay(baseFiles, []config.DraftFileChange{
			{Path: req.Filename, Action: "upsert", Content: req.Content},
		}, delegated, canRead)
	} else {
		res = config.ValidateText(req.Filename, req.Content)
	}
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
