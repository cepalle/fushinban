// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/sla"
)

func (s *Server) handleReportSLACompliance(w http.ResponseWriter, r *http.Request) {
	if s.historyStore == nil || s.stateStore == nil || s.opStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	period, err := parseReportRange(r)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", err.Error())
		return
	}
	scope := scopeOf(r)
	target := reportTarget{
		host:    strings.TrimSpace(r.URL.Query().Get("host")),
		service: strings.TrimSpace(r.URL.Query().Get("service")),
	}
	if target.host != "" && target.service != "" && !scope.AllowsService(target.host, target.service) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", errOutOfScope.Error())
		return
	}

	// Only judge objects with an explicit sla_target unless the caller explicitly
	// asks for a what-if simulation via target_pct.
	defaultTarget := 0.0
	if raw := strings.TrimSpace(r.URL.Query().Get("target_pct")); raw != "" {
		v, pErr := strconv.ParseFloat(raw, 64)
		if pErr != nil || v <= 0 || v > 100 {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "target_pct must be between 0 and 100")
			return
		}
		defaultTarget = v
	}
	warningMargin := sla.DefaultWarningMarginPct
	if raw := strings.TrimSpace(r.URL.Query().Get("warning_margin_pct")); raw != "" {
		v, pErr := strconv.ParseFloat(raw, 64)
		if pErr != nil || v < 0 || v > 100 {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "warning_margin_pct must be between 0 and 100")
			return
		}
		warningMargin = v
	}
	includeSoft := queryFlag(r, "include_soft")

	measured, err := s.measureAvailability(r.Context(), scope, target, period, measuring{includeSoft: includeSoft})
	if err != nil {
		s.writeInternalError(w, r, "sla compliance availability query failed", err)
		return
	}
	targets := s.loadConfiguredSLATargets(r.Context(), scope)
	result := sla.EvaluateCompliance(period, measured, targets, defaultTarget, warningMargin)
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) loadConfiguredSLATargets(ctx context.Context, scope *catalog.Scope) map[sla.Object]sla.Target {
	out := make(map[sla.Object]sla.Target)
	if s.config == nil {
		return out
	}
	snap, err := s.getConfigSnapshot(ctx)
	if err != nil || snap == nil {
		return out
	}
	var raw struct {
		Hosts []struct {
			Name             string  `json:"name"`
			SLATarget        float64 `json:"sla_target"`
			SLAWarningMargin float64 `json:"sla_warning_margin"`
			SLAWindow        string  `json:"sla_window"`
		} `json:"hosts"`
		Services []struct {
			HostName         string  `json:"host_name"`
			Description      string  `json:"description"`
			SLATarget        float64 `json:"sla_target"`
			SLAWarningMargin float64 `json:"sla_warning_margin"`
			SLAWindow        string  `json:"sla_window"`
		} `json:"services"`
	}
	if err := json.Unmarshal(snap.adminBody, &raw); err != nil {
		return out
	}
	for _, h := range raw.Hosts {
		if h.SLATarget <= 0 || !scope.AllowsHost(h.Name) {
			continue
		}
		o := sla.Object{Type: domain.ObjectHost, HostName: h.Name}
		out[o] = sla.Target{
			ObjectType:    domain.ObjectHost,
			HostName:      h.Name,
			TargetPct:     h.SLATarget,
			WarningMargin: h.SLAWarningMargin,
			Window:        h.SLAWindow,
		}
	}
	for _, svc := range raw.Services {
		if svc.SLATarget <= 0 || !scope.AllowsService(svc.HostName, svc.Description) {
			continue
		}
		o := sla.Object{Type: domain.ObjectService, HostName: svc.HostName, ServiceDesc: svc.Description}
		out[o] = sla.Target{
			ObjectType:    domain.ObjectService,
			HostName:      svc.HostName,
			ServiceDesc:   svc.Description,
			TargetPct:     svc.SLATarget,
			WarningMargin: svc.SLAWarningMargin,
			Window:        svc.SLAWindow,
		}
	}
	return out
}
