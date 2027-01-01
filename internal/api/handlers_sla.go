// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/sla"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

func (s *Server) handleReportSLACompliance(w http.ResponseWriter, r *http.Request) {
	if s.historyStore == nil || s.stateStore == nil || s.opStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	now := s.nowTime().UTC()
	explicitRange := strings.TrimSpace(r.URL.Query().Get("from")) != "" || strings.TrimSpace(r.URL.Query().Get("to")) != ""
	var (
		period sla.Period
		err    error
	)
	if windowParam := strings.TrimSpace(r.URL.Query().Get("window")); windowParam != "" && !explicitRange {
		period, err = sla.ResolveWindow(windowParam, now)
		if err != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", err.Error())
			return
		}
		explicitRange = true
	} else {
		period, err = parseReportRange(r)
		if err != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", err.Error())
			return
		}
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

	// Only judge objects with an explicit fushinban_sla_target unless the caller explicitly
	// asks for a what-if simulation via target_pct (D12).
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

	targets, tpEval := s.loadConfiguredSLATargets(r.Context(), scope)

	// When no simulation target_pct is requested, evaluate ONLY explicitly
	// configured SLA targets (D12), honoring each object's fushinban_sla_window (unless an
	// explicit range/window override was requested) and fushinban_sla_period (business hours)
	// with persisted daily rollups merged into the live trailing day (D11).
	if defaultTarget == 0 {
		parts := make([]sla.ComplianceResult, 0, len(targets))
		for _, ct := range targets {
			if target.host != "" && ct.HostName != target.host {
				continue
			}
			if target.service != "" && ct.ServiceDesc != target.service {
				continue
			}
			obj := ct.Object()
			win := period
			if !explicitRange {
				if resolved, wErr := sla.ResolveWindow(ct.Window, now); wErr == nil {
					win = resolved
				}
			}
			avail, aErr := s.measureWithRollupsAndPeriod(r.Context(), scope, obj, win, ct.Period, tpEval, includeSoft, now)
			if aErr != nil {
				s.writeInternalError(w, r, "sla compliance availability query failed", aErr)
				return
			}
			if avail == nil {
				continue
			}
			eval := sla.EvaluateCompliance(win, []sla.Availability{*avail}, map[sla.Object]sla.Target{obj: ct.Target()}, 0, warningMargin)
			parts = append(parts, eval)
		}
		writeJSON(w, http.StatusOK, sla.MergeComplianceResults(period.From, period.To, parts))
		return
	}

	measured, err := s.measureAvailability(r.Context(), scope, target, period, measuring{includeSoft: includeSoft})
	if err != nil {
		s.writeInternalError(w, r, "sla compliance availability query failed", err)
		return
	}
	result := sla.EvaluateCompliance(period, measured, sla.TargetMap(targets), defaultTarget, warningMargin)
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) measureWithRollupsAndPeriod(
	ctx context.Context,
	scope *catalog.Scope,
	obj sla.Object,
	win sla.Period,
	tpName string,
	tpEval *timeperiod.Evaluator,
	includeSoft bool,
	now time.Time,
) (*sla.Availability, error) {
	var stored []sla.DailyRollup
	if queryFrom, queryTo, ok := sla.RollupQueryRange(win, now, false); ok && s.slaRollupStore != nil {
		rollups, err := s.slaRollupStore.ListSLADailyRollups(ctx, obj.HostName, obj.ServiceDesc, queryFrom, queryTo)
		if err != nil {
			s.logger.Warn("sla daily rollups lookup failed; falling back to live calculation",
				"request_id", RequestIDFromContext(ctx), "host", obj.HostName, "service", obj.ServiceDesc, "err", err)
		} else {
			stored = make([]sla.DailyRollup, len(rollups))
			for i, r := range rollups {
				stored[i] = sla.DailyRollup(r)
			}
		}
	}

	plan := sla.PlanWindowRollups(win, now, stored, obj, tpName, false)

	measureSeg := func(seg sla.Period) (*sla.Availability, error) {
		how := measuring{includeSoft: includeSoft}
		if tpName != "" && tpEval != nil {
			how.prepare = func(m *sla.Meter) {
				m.Within(sla.Parts(tpEval, tpName, seg))
			}
		}
		list, err := s.measureAvailability(ctx, scope, reportTarget{host: obj.HostName, service: obj.ServiceDesc}, seg, how)
		if err != nil {
			return nil, err
		}
		for i := range list {
			if list[i].ObjectType == obj.Type && list[i].HostName == obj.HostName && list[i].ServiceDesc == obj.ServiceDesc {
				cp := list[i]
				return &cp, nil
			}
		}
		return nil, nil
	}

	if len(plan.CoveredRollups) == 0 {
		if plan.LiveSegment == nil {
			return nil, nil
		}
		return measureSeg(*plan.LiveSegment)
	}

	rollups := make([]sla.DailyRollup, 0, len(plan.CoveredRollups)+len(plan.GapSegments)+1)
	if plan.LeadSegment != nil {
		lead, err := measureSeg(*plan.LeadSegment)
		if err != nil {
			return nil, err
		}
		if lead != nil {
			rollups = append(rollups, sla.RollupFromAvailability(plan.LeadSegment.From, tpName, *lead))
		}
	}
	rollups = append(rollups, plan.CoveredRollups...)
	for _, gap := range plan.GapSegments {
		g, err := measureSeg(gap)
		if err != nil {
			return nil, err
		}
		if g != nil {
			rollups = append(rollups, sla.RollupFromAvailability(gap.From, tpName, *g))
		}
	}
	var liveAvail *sla.Availability
	if plan.LiveSegment != nil {
		var err error
		liveAvail, err = measureSeg(*plan.LiveSegment)
		if err != nil {
			return nil, err
		}
	}
	merged := sla.MergeRollupsAndLive(obj, rollups, liveAvail)
	return &merged, nil
}

// handleReportSLATrend returns daily SLA rollups and error budget burn-down points.
func (s *Server) handleReportSLATrend(w http.ResponseWriter, r *http.Request) {
	if s.slaRollupStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	now := s.nowTime().UTC()
	window := strings.TrimSpace(r.URL.Query().Get("window"))
	if window == "" {
		window = "30d"
	}
	p, err := sla.ResolveWindow(window, now)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", err.Error())
		return
	}
	host := strings.TrimSpace(r.URL.Query().Get("host"))
	service := strings.TrimSpace(r.URL.Query().Get("service"))
	scope := scopeOf(r)
	if host != "" && service != "" && !scope.AllowsService(host, service) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", errOutOfScope.Error())
		return
	}
	if host != "" && service == "" && !scope.AllowsHost(host) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", errOutOfScope.Error())
		return
	}

	rollups, err := s.slaRollupStore.ListSLADailyRollups(r.Context(), host, service, p.From, p.To)
	if err != nil {
		s.writeInternalError(w, r, "list sla daily rollups failed", err)
		return
	}
	filtered := make([]store.SLADailyRollup, 0, len(rollups))
	for _, r := range rollups {
		if r.ObjectType == domain.ObjectHost && !scope.AllowsHost(r.HostName) {
			continue
		}
		if r.ObjectType == domain.ObjectService && !scope.AllowsService(r.HostName, r.ServiceDesc) {
			continue
		}
		filtered = append(filtered, r)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"from":   p.From,
		"to":     p.To,
		"window": window,
		"points": filtered,
	})
}

func (s *Server) loadConfiguredSLATargets(ctx context.Context, scope *catalog.Scope) ([]sla.ConfiguredTarget, *timeperiod.Evaluator) {
	if s.config == nil {
		return nil, nil
	}
	snap, err := s.getConfigSnapshot(ctx)
	if err != nil || snap == nil {
		return nil, nil
	}
	objs, err := snap.parsedObjects()
	if err != nil || objs == nil {
		return nil, nil
	}
	extracted := sla.ExtractConfiguredTargets(objs.Hosts, objs.Services, "", "", "", "", config.VarSLAManaged)
	out := make([]sla.ConfiguredTarget, 0, len(extracted))
	for _, t := range extracted {
		switch t.ObjectType {
		case domain.ObjectHost:
			if !scope.AllowsHost(t.HostName) {
				continue
			}
		case domain.ObjectService:
			if !scope.AllowsService(t.HostName, t.ServiceDesc) {
				continue
			}
		}
		out = append(out, t)
	}
	return out, objs.tpEval
}
