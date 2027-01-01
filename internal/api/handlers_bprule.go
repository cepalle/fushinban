// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/fushinban/internal/bprule"
	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
)

func (s *Server) handleBPRulePreview(w http.ResponseWriter, r *http.Request) {
	if s.stateStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	var req struct {
		HostName           string `json:"host_name"`
		ServiceDescription string `json:"service_description"`
		Expression         string `json:"expression"`
		BusinessImpact     int    `json:"business_impact"`
		CheckInterval      int    `json:"check_interval"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	expr := strings.TrimSpace(req.Expression)
	node, err := bprule.Parse(expr)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_bp_rule", err.Error())
		return
	}

	scope := scopeOf(r)
	hostName := strings.TrimSpace(req.HostName)
	if hostName == "" {
		hostName = "business-services"
	}

	lookup, compiled, err := s.buildBPRulePreviewLookup(r.Context(), scope, hostName, node)
	if err != nil {
		s.writeInternalError(w, r, "load state for bp_rule preview failed", err)
		return
	}
	eval := compiled.Evaluate(lookup)

	cfg := bprule.RenderServiceConfig(hostName, req.ServiceDescription, expr, req.BusinessImpact, req.CheckInterval)

	deps := make([]map[string]any, 0, len(eval.Dependencies))
	for _, d := range eval.Dependencies {
		state := "UNKNOWN"
		if d.IsService() {
			if st, ok := lookup.ServiceState(d.HostName, d.ServiceDesc); ok {
				state = st.String()
			}
		} else if st, ok := lookup.HostState(d.HostName); ok {
			state = st.String()
		}
		deps = append(deps, map[string]any{
			"host_name":    d.HostName,
			"service_desc": d.ServiceDesc,
			"state":        state,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"normalized":    node.String(),
		"state":         eval.State.String(),
		"explanation":   eval.Explanation,
		"dependencies":  deps,
		"generated_cfg": cfg,
	})
}

// buildBPRulePreviewLookup compiles the rule against the exact bprule.Topology
// semantics and resolves live states using bprule.HardStateLookup (identical to
// the Scheduler's HARD-state rule). Direct concrete references avoid scanning all
// services; wildcards/groups/templates/labels reuse the shared 5s state snapshot.
func (s *Server) buildBPRulePreviewLookup(ctx context.Context, scope *catalog.Scope, ownerHost string, node bprule.Node) (bprule.HardStateLookup, *bprule.CompiledRule, error) {
	hostsMap := make(map[string]*domain.HostStatus)
	svcsMap := make(map[domain.ServiceKey]*domain.ServiceStatus)

	topo := s.buildScopedBPTopology(ctx, scope)
	if topo != nil {
		compiled := bprule.CompileFor(ownerHost, node, topo)
		// Only fetch the exact dependencies resolved by the rule in at most 2 batched DB calls.
		if len(compiled.Dependencies) > 0 && len(compiled.Dependencies) <= 64 {
			var hostNames []string
			var svcKeys []domain.ServiceKey
			for _, dep := range compiled.Dependencies {
				if dep.IsService() {
					if scope.AllowsService(dep.HostName, dep.ServiceDesc) {
						svcKeys = append(svcKeys, domain.ServiceKey{HostName: dep.HostName, Description: dep.ServiceDesc})
					}
				} else if scope.AllowsHost(dep.HostName) {
					hostNames = append(hostNames, dep.HostName)
				}
			}
			if s.store != nil {
				var (
					fetchedHosts []domain.HostStatus
					fetchedSvcs  []domain.ServiceStatus
				)
				g, gCtx := errgroup.WithContext(ctx)
				if len(hostNames) > 0 {
					g.Go(func() (err error) {
						fetchedHosts, err = s.store.GetHostsByNames(gCtx, hostNames, true)
						return err
					})
				}
				if len(svcKeys) > 0 {
					g.Go(func() (err error) {
						fetchedSvcs, err = s.store.GetServicesByKeys(gCtx, svcKeys, true)
						return err
					})
				}
				if err := g.Wait(); err != nil {
					return bprule.HardStateLookup{}, nil, err
				}
				for i := range fetchedHosts {
					h := fetchedHosts[i]
					hostsMap[h.Name] = &h
				}
				for i := range fetchedSvcs {
					svc := fetchedSvcs[i]
					svcsMap[domain.ServiceKey{HostName: svc.HostName, Description: svc.Description}] = &svc
				}
			} else {
				for _, name := range hostNames {
					if h, err := s.stateStore.GetHost(ctx, name); err == nil && h != nil {
						hostsMap[h.Name] = h
					}
				}
				for _, key := range svcKeys {
					if svc, err := s.stateStore.GetService(ctx, key.HostName, key.Description); err == nil && svc != nil {
						svcsMap[domain.ServiceKey{HostName: svc.HostName, Description: svc.Description}] = svc
					}
				}
			}
			return bprule.HardStateLookup{Topology: topo, HostsMap: hostsMap, ServicesMap: svcsMap}, compiled, nil
		}
	}

	snap, err := s.stateCache.load(ctx, s.stateStore, s.nowTime().UTC())
	if err != nil {
		return bprule.HardStateLookup{}, nil, err
	}
	hosts := hostsInScope(scope, snap.hosts)
	svcs := servicesInScope(scope, snap.services)
	for i := range hosts {
		h := hosts[i]
		hostsMap[h.Name] = &h
	}
	for i := range svcs {
		svc := svcs[i]
		svcsMap[domain.ServiceKey{HostName: svc.HostName, Description: svc.Description}] = &svc
	}
	if topo == nil {
		topo = bprule.BuildTopologyFromStatuses(hosts, svcs)
	}
	compiled := bprule.CompileFor(ownerHost, node, topo)
	return bprule.HardStateLookup{Topology: topo, HostsMap: hostsMap, ServicesMap: svcsMap}, compiled, nil
}

func (s *Server) buildScopedBPTopology(ctx context.Context, scope *catalog.Scope) *bprule.Topology {
	if s.config == nil {
		return nil
	}
	snap, err := s.getConfigSnapshot(ctx)
	if err != nil || snap == nil {
		return nil
	}
	objs, err := snap.parsedObjects()
	if err != nil || objs == nil {
		return nil
	}
	return bprule.BuildScopedTopology(
		objs.Hosts, objs.Services, objs.HostGroups, objs.ServiceGroups,
		scope.AllowsHost, scope.AllowsService,
	)
}
