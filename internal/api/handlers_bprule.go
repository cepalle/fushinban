// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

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

	svcDesc := strings.TrimSpace(req.ServiceDescription)
	if svcDesc == "" {
		svcDesc = "Business-Indicator"
	}
	bi := req.BusinessImpact
	if bi < 0 || bi > 5 {
		bi = 5
	}
	interval := req.CheckInterval
	if interval <= 0 {
		interval = 60
	}
	cfg := fmt.Sprintf(`define service {
    use                     generic-service
    host_name               %s
    service_description     %s
    check_command           bp_rule!%s
    business_impact         %d
    check_interval          %d
}
`, hostName, svcDesc, expr, bi, interval)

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
		// Only fetch the exact dependencies resolved by the rule!
		if len(compiled.Dependencies) > 0 && len(compiled.Dependencies) <= 64 {
			for _, dep := range compiled.Dependencies {
				if dep.IsService() {
					if !scope.AllowsService(dep.HostName, dep.ServiceDesc) {
						continue
					}
					if svc, err := s.stateStore.GetService(ctx, dep.HostName, dep.ServiceDesc); err == nil && svc != nil {
						svcsMap[domain.ServiceKey{HostName: svc.HostName, Description: svc.Description}] = svc
					}
				} else {
					if !scope.AllowsHost(dep.HostName) {
						continue
					}
					if h, err := s.stateStore.GetHost(ctx, dep.HostName); err == nil && h != nil {
						hostsMap[h.Name] = h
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
		cfgHosts := make([]domain.Host, 0, len(hosts))
		cfgSvcs := make([]domain.Service, 0, len(svcs))
		hGroups := make(map[string]domain.HostGroup)
		sGroups := make(map[string]domain.ServiceGroup)
		for i := range hosts {
			h := &hosts[i]
			cfgHosts = append(cfgHosts, domain.Host{Name: h.Name, HostGroups: h.HostGroups})
			for _, g := range h.HostGroups {
				hg := hGroups[g]
				hg.Name = g
				hg.Members = append(hg.Members, h.Name)
				hGroups[g] = hg
			}
		}
		for i := range svcs {
			svc := &svcs[i]
			cfgSvcs = append(cfgSvcs, domain.Service{HostName: svc.HostName, Description: svc.Description, ServiceGroups: svc.ServiceGroups})
			for _, g := range svc.ServiceGroups {
				sg := sGroups[g]
				sg.Name = g
				sg.Members = append(sg.Members, domain.ServiceKey{HostName: svc.HostName, Description: svc.Description})
				sGroups[g] = sg
			}
		}
		topo = bprule.NewTopology(slices.Values(cfgHosts), slices.Values(cfgSvcs), hGroups, sGroups)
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
	var raw struct {
		Hosts         []domain.Host         `json:"hosts"`
		Services      []domain.Service      `json:"services"`
		HostGroups    []domain.HostGroup    `json:"host_groups"`
		ServiceGroups []domain.ServiceGroup `json:"service_groups"`
	}
	if err := json.Unmarshal(snap.adminBody, &raw); err != nil {
		return nil
	}
	hosts := make([]domain.Host, 0, len(raw.Hosts))
	for _, h := range raw.Hosts {
		if scope.AllowsHost(h.Name) {
			hosts = append(hosts, h)
		}
	}
	svcs := make([]domain.Service, 0, len(raw.Services))
	for _, svc := range raw.Services {
		if scope.AllowsService(svc.HostName, svc.Description) {
			svcs = append(svcs, svc)
		}
	}
	hGroups := make(map[string]domain.HostGroup, len(raw.HostGroups))
	for _, hg := range raw.HostGroups {
		var members []string
		for _, m := range hg.Members {
			if scope.AllowsHost(m) {
				members = append(members, m)
			}
		}
		if len(members) > 0 {
			hg.Members = members
			hGroups[hg.Name] = hg
		}
	}
	sGroups := make(map[string]domain.ServiceGroup, len(raw.ServiceGroups))
	for _, sg := range raw.ServiceGroups {
		var members []domain.ServiceKey
		for _, m := range sg.Members {
			if scope.AllowsService(m.HostName, m.Description) {
				members = append(members, m)
			}
		}
		if len(members) > 0 {
			sg.Members = members
			sGroups[sg.Name] = sg
		}
	}
	return bprule.NewTopology(slices.Values(hosts), slices.Values(svcs), hGroups, sGroups)
}
