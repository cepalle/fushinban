// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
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
		var items []sla.Compliance
		var alerts []sla.ComplianceAlert
		var summary sla.ComplianceSummary
		for obj, tgt := range targets {
			if target.host != "" && obj.HostName != target.host {
				continue
			}
			if target.service != "" && obj.ServiceDesc != target.service {
				continue
			}
			win := period
			if !explicitRange {
				if resolved, wErr := sla.ResolveWindow(tgt.Window, now); wErr == nil {
					win = resolved
				}
			}
			avail, aErr := s.measureWithRollupsAndPeriod(r.Context(), scope, obj, win, tgt.Period, tpEval, includeSoft)
			if aErr != nil {
				s.writeInternalError(w, r, "sla compliance availability query failed", aErr)
				return
			}
			if avail == nil {
				continue
			}
			eval := sla.EvaluateCompliance(win, []sla.Availability{*avail}, map[sla.Object]sla.Target{obj: tgt}, 0, warningMargin)
			items = append(items, eval.Items...)
			alerts = append(alerts, eval.Alerts...)
			summary.Total += eval.Summary.Total
			summary.Met += eval.Summary.Met
			summary.Warning += eval.Summary.Warning
			summary.Breached += eval.Summary.Breached
		}
		if items == nil {
			items = []sla.Compliance{}
		}
		if alerts == nil {
			alerts = []sla.ComplianceAlert{}
		}
		writeJSON(w, http.StatusOK, sla.ComplianceResult{
			From:    period.From,
			To:      period.To,
			Summary: summary,
			Items:   items,
			Alerts:  alerts,
		})
		return
	}

	measured, err := s.measureAvailability(r.Context(), scope, target, period, measuring{includeSoft: includeSoft})
	if err != nil {
		s.writeInternalError(w, r, "sla compliance availability query failed", err)
		return
	}
	result := sla.EvaluateCompliance(period, measured, targets, defaultTarget, warningMargin)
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
) (*sla.Availability, error) {
	todayStart := win.To.UTC().Truncate(24 * time.Hour)
	firstFullDay := win.From.UTC().Truncate(24 * time.Hour)
	if firstFullDay.Before(win.From.UTC()) {
		firstFullDay = firstFullDay.Add(24 * time.Hour)
	}
	var matched []sla.DailyRollup
	var lastRolled time.Time
	if s.store != nil && firstFullDay.Before(todayStart) {
		rollups, err := s.store.ListSLADailyRollups(ctx, obj.HostName, obj.ServiceDesc, firstFullDay, todayStart.Add(-24*time.Hour))
		if err != nil {
			s.logger.Warn("sla daily rollups lookup failed; falling back to live calculation",
				"request_id", RequestIDFromContext(ctx), "host", obj.HostName, "service", obj.ServiceDesc, "err", err)
		} else {
			for _, r := range rollups {
				if r.ObjectType != obj.Type || r.TimePeriod != tpName {
					continue
				}
				if r.Day.Before(firstFullDay) || !r.Day.Before(todayStart) {
					continue
				}
				matched = append(matched, sla.DailyRollup{
					Day: r.Day, ObjectType: r.ObjectType, HostName: r.HostName,
					ServiceDesc: r.ServiceDesc, TimePeriod: r.TimePeriod,
					TotalSeconds: r.TotalSeconds, AvailableSeconds: r.AvailableSeconds,
					UnplannedDowntimeSeconds: r.UnplannedDowntimeSeconds,
					ScheduledDowntimeSeconds: r.ScheduledDowntimeSeconds,
					IndeterminateSeconds:     r.IndeterminateSeconds, Transitions: r.Transitions,
				})
				if r.Day.After(lastRolled) {
					lastRolled = r.Day
				}
			}
		}
	}

	how := measuring{includeSoft: includeSoft}
	if tpName != "" && tpEval != nil {
		how.prepare = func(m *sla.Meter) {
			m.Within(sla.Parts(tpEval, tpName, win))
		}
	}

	if len(matched) > 0 {
		// Measure any partial leading segment before the first rolled-up day.
		if matched[0].Day.After(win.From) {
			leadPeriod := sla.Period{From: win.From, To: matched[0].Day}
			leadHow := measuring{includeSoft: includeSoft}
			if tpName != "" && tpEval != nil {
				leadHow.prepare = func(m *sla.Meter) { m.Within(sla.Parts(tpEval, tpName, leadPeriod)) }
			}
			list, err := s.measureAvailability(ctx, scope, reportTarget{host: obj.HostName, service: obj.ServiceDesc}, leadPeriod, leadHow)
			if err != nil {
				return nil, err
			}
			for i := range list {
				if list[i].ObjectType == obj.Type && list[i].HostName == obj.HostName && list[i].ServiceDesc == obj.ServiceDesc {
					matched = append([]sla.DailyRollup{sla.RollupFromAvailability(win.From.Truncate(24*time.Hour), tpName, list[i])}, matched...)
					break
				}
			}
		}
		liveFrom := lastRolled.Add(24 * time.Hour)
		if liveFrom.Before(win.From) {
			liveFrom = win.From
		}
		var liveAvail *sla.Availability
		if win.To.After(liveFrom) {
			livePeriod := sla.Period{From: liveFrom, To: win.To}
			if tpName != "" && tpEval != nil {
				how.prepare = func(m *sla.Meter) { m.Within(sla.Parts(tpEval, tpName, livePeriod)) }
			}
			list, err := s.measureAvailability(ctx, scope, reportTarget{host: obj.HostName, service: obj.ServiceDesc}, livePeriod, how)
			if err != nil {
				return nil, err
			}
			for i := range list {
				if list[i].ObjectType == obj.Type && list[i].HostName == obj.HostName && list[i].ServiceDesc == obj.ServiceDesc {
					cp := list[i]
					liveAvail = &cp
					break
				}
			}
		}
		merged := sla.MergeRollupsAndLive(obj, matched, liveAvail)
		return &merged, nil
	}

	list, err := s.measureAvailability(ctx, scope, reportTarget{host: obj.HostName, service: obj.ServiceDesc}, win, how)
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

// handleReportSLATrend returns daily SLA rollups and error budget burn-down points.
func (s *Server) handleReportSLATrend(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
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

	rollups, err := s.store.ListSLADailyRollups(r.Context(), host, service, p.From, p.To)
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

func (s *Server) loadConfiguredSLATargets(ctx context.Context, scope *catalog.Scope) (map[sla.Object]sla.Target, *timeperiod.Evaluator) {
	out := make(map[sla.Object]sla.Target)
	if s.config == nil {
		return out, nil
	}
	snap, err := s.getConfigSnapshot(ctx)
	if err != nil || snap == nil {
		return out, nil
	}
	var raw struct {
		Hosts []struct {
			Name             string  `json:"name"`
			SLATarget        float64 `json:"sla_target"`
			SLAWarningMargin float64 `json:"sla_warning_margin"`
			SLAWindow        string  `json:"sla_window"`
			SLAPeriod        string  `json:"sla_period"`
		} `json:"hosts"`
		Services []struct {
			HostName         string  `json:"host_name"`
			Description      string  `json:"description"`
			SLATarget        float64 `json:"sla_target"`
			SLAWarningMargin float64 `json:"sla_warning_margin"`
			SLAWindow        string  `json:"sla_window"`
			SLAPeriod        string  `json:"sla_period"`
		} `json:"services"`
		TimePeriods []domain.TimePeriod `json:"time_periods"`
	}
	if err := json.Unmarshal(snap.adminBody, &raw); err != nil {
		return out, nil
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
			Period:        h.SLAPeriod,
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
			Period:        svc.SLAPeriod,
		}
	}
	return out, timeperiod.NewEvaluator(raw.TimePeriods)
}
