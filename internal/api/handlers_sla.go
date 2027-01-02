// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/sla"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

const (
	maxConcurrentSLASegments  = 4
	maxConcurrentSLAPreloads  = 8
	slaComplianceTimeout      = 60 * time.Second
	slaPerTargetRollupLimit   = 16
	slaPerTargetDowntimeLimit = 8
	downtimeFleetCapHint      = 5000
)

func (s *Server) handleReportSLACompliance(w http.ResponseWriter, r *http.Request) {
	if s.historyStore == nil || s.stateStore == nil || s.opStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	now := s.nowTime().UTC().Truncate(time.Second)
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
	} else if !explicitRange {
		period = sla.Period{From: now.Add(-defaultReportWindow), To: now}
	} else {
		period, err = s.parseReportRange(r)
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

	targets, tpEval, cfgHash := s.loadConfiguredSLATargets(r.Context(), scope)

	// When no simulation target_pct is requested, evaluate ONLY explicitly
	// configured SLA targets (D12), batched by (resolvedWindow, timePeriod) with
	// persisted daily rollups merged into the live trailing day (D11).
	if defaultTarget == 0 {
		selected := make([]sla.ConfiguredTarget, 0, len(targets))
		for _, ct := range targets {
			if target.host != "" && ct.HostName != target.host {
				continue
			}
			if target.service != "" && ct.ServiceDesc != target.service {
				continue
			}
			selected = append(selected, ct)
		}
		if len(selected) == 0 {
			writeJSON(w, http.StatusOK, sla.MergeComplianceResults(period.From, period.To, nil))
			return
		}
		sfKey := strings.Join([]string{
			cfgHash,
			strconv.FormatBool(scope.Unrestricted()),
			scope.Contact(),
			target.host,
			target.service,
			strconv.FormatInt(period.From.Unix(), 10),
			strconv.FormatInt(period.To.Unix(), 10),
			strconv.FormatBool(explicitRange),
			strconv.FormatBool(includeSoft),
			strconv.FormatFloat(warningMargin, 'g', -1, 64),
			strconv.FormatInt(now.Unix(), 10),
		}, "\x00")
		reqID := RequestIDFromContext(r.Context())
		res, evalErr := doSingleflightWithTimeout(r.Context(), &s.slaComplianceSF, sfKey, slaComplianceTimeout, func(sfCtx context.Context) (sla.ComplianceResult, error) {
			return s.evaluateConfiguredSLABatches(sfCtx, reqID, scope, target, selected, period, explicitRange, tpEval, includeSoft, warningMargin, now)
		})
		if evalErr != nil {
			s.writeInternalError(w, r, "sla compliance availability query failed", evalErr)
			return
		}
		writeJSON(w, http.StatusOK, res)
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

type slaPreloadedState struct {
	rollups        []sla.DailyRollup
	hostsByName    map[string]domain.HostStatus
	servicesByKey  map[domain.ServiceKey]domain.ServiceStatus
	downtimesByObj map[sla.Object][]domain.Downtime
}

func (s *Server) evaluateConfiguredSLABatches(
	ctx context.Context,
	reqID string,
	scope *catalog.Scope,
	target reportTarget,
	selected []sla.ConfiguredTarget,
	defaultPeriod sla.Period,
	explicitRange bool,
	tpEval *timeperiod.Evaluator,
	includeSoft bool,
	warningMargin float64,
	now time.Time,
) (sla.ComplianceResult, error) {
	batchPlan := sla.PlanComplianceBatches(selected, defaultPeriod, explicitRange, now)
	if len(batchPlan.Batches) == 0 {
		return sla.MergeComplianceResults(defaultPeriod.From, defaultPeriod.To, nil), nil
	}

	pre, err := s.preloadSLABatchState(ctx, reqID, scope, target, selected, batchPlan)
	if err != nil {
		return sla.ComplianceResult{}, err
	}

	type segmentWork struct {
		batchIdx int
		task     sla.SegmentTask
	}
	execPlans := make([]sla.BatchExecutionPlan, len(batchPlan.Batches))
	var works []segmentWork
	for i, batch := range batchPlan.Batches {
		exec := sla.PlanBatchSegments(batch, now, pre.rollups)
		execPlans[i] = exec
		for _, task := range exec.Tasks {
			works = append(works, segmentWork{batchIdx: i, task: task})
		}
	}

	workResults := make([]map[sla.Object]sla.Availability, len(works))
	if len(works) > 0 {
		g, gCtx := errgroup.WithContext(ctx)
		g.SetLimit(maxConcurrentSLASegments)
		for i, w := range works {
			idx := i
			work := w
			tpName := batchPlan.Batches[work.batchIdx].TimePeriod
			g.Go(func() error {
				measured, mErr := s.measureSLASegmentTask(gCtx, scope, work.task, tpName, tpEval, includeSoft, &pre)
				if mErr != nil {
					return mErr
				}
				workResults[idx] = measured
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			return sla.ComplianceResult{}, err
		}
	}

	measuredByBatch := make([]map[sla.Period]map[sla.Object]sla.Availability, len(batchPlan.Batches))
	for i, w := range works {
		if workResults[i] == nil {
			continue
		}
		if measuredByBatch[w.batchIdx] == nil {
			measuredByBatch[w.batchIdx] = make(map[sla.Period]map[sla.Object]sla.Availability)
		}
		measuredByBatch[w.batchIdx][w.task.Segment] = workResults[i]
	}

	parts := make([]sla.ComplianceResult, len(batchPlan.Batches))
	for i, batch := range batchPlan.Batches {
		parts[i] = sla.AssembleBatchCompliance(batch, execPlans[i], measuredByBatch[i], warningMargin)
	}
	return sla.MergeComplianceResults(defaultPeriod.From, defaultPeriod.To, parts), nil
}

func (s *Server) preloadSLABatchState(
	ctx context.Context,
	reqID string,
	scope *catalog.Scope,
	target reportTarget,
	selected []sla.ConfiguredTarget,
	plan sla.ComplianceBatchPlan,
) (slaPreloadedState, error) {
	var (
		rollups   []sla.DailyRollup
		hosts     []domain.HostStatus
		services  []domain.ServiceStatus
		downtimes []domain.Downtime
	)
	queryHost, querySvc := target.host, target.service
	if len(selected) == 1 {
		queryHost, querySvc = selected[0].HostName, selected[0].ServiceDesc
	}

	g, gCtx := errgroup.WithContext(ctx)
	if plan.HasRollupQuery && s.slaRollupStore != nil {
		g.Go(func() error {
			if queryHost == "" && !scope.Unrestricted() && len(selected) <= slaPerTargetRollupLimit {
				loaded, err := s.loadRollupsForTargets(gCtx, selected, plan.RollupFrom, plan.RollupTo)
				if err != nil {
					s.logger.Warn("sla daily rollups lookup failed; falling back to live calculation",
						"request_id", reqID, "err", err)
					return nil
				}
				rollups = loaded
				return nil
			}
			stored, err := s.slaRollupStore.ListSLADailyRollups(gCtx, queryHost, querySvc, plan.RollupFrom, plan.RollupTo)
			if err != nil {
				s.logger.Warn("sla daily rollups lookup failed; falling back to live calculation",
					"request_id", reqID, "host", queryHost, "service", querySvc, "err", err)
				return nil
			}
			rollups = stored
			return nil
		})
	}
	if len(plan.HostNames) > 0 {
		g.Go(func() (err error) {
			hosts, err = s.stateStore.ListHosts(gCtx, store.HostFilter{
				AllowedHosts:   plan.HostNames,
				OmitLongOutput: true,
			})
			return err
		})
	}
	if len(plan.ServiceKeys) > 0 {
		g.Go(func() (err error) {
			services, err = s.stateStore.ListServices(gCtx, store.ServiceFilter{
				HostName:        target.host,
				AllowedHosts:    []string{},
				AllowedServices: plan.ServiceKeys,
				OmitLongOutput:  true,
			})
			return err
		})
	}
	g.Go(func() (err error) {
		if queryHost == "" && !scope.Unrestricted() && len(selected) <= slaPerTargetDowntimeLimit {
			downtimes, err = s.loadDowntimesForTargets(gCtx, selected)
			return err
		}
		downtimes, err = s.opStore.ListDowntimes(gCtx, queryHost, querySvc, false)
		if err != nil {
			return err
		}
		// Fleet-wide ListDowntimes may be capped at 5,000 rows in SQL backends: fall back to
		// per-target queries so older maintenance windows are never counted as unplanned outage.
		if queryHost == "" && len(downtimes) >= downtimeFleetCapHint {
			downtimes, err = s.loadDowntimesForTargets(gCtx, selected)
		}
		return err
	})
	if err := g.Wait(); err != nil {
		return slaPreloadedState{}, err
	}

	hostsByName := make(map[string]domain.HostStatus, len(hosts))
	for i := range hosts {
		hostsByName[hosts[i].Name] = hosts[i]
	}
	servicesByKey := make(map[domain.ServiceKey]domain.ServiceStatus, len(services))
	for i := range services {
		servicesByKey[services[i].Key()] = services[i]
	}
	downtimesByObj := make(map[sla.Object][]domain.Downtime)
	for i := range downtimes {
		d := downtimes[i]
		o := sla.Object{Type: d.ObjectType, HostName: d.HostName, ServiceDesc: d.ServiceDesc}
		downtimesByObj[o] = append(downtimesByObj[o], d)
	}
	return slaPreloadedState{
		rollups:        rollups,
		hostsByName:    hostsByName,
		servicesByKey:  servicesByKey,
		downtimesByObj: downtimesByObj,
	}, nil
}

func (s *Server) measureSLASegmentTask(
	ctx context.Context,
	scope *catalog.Scope,
	task sla.SegmentTask,
	tpName string,
	tpEval *timeperiod.Evaluator,
	includeSoft bool,
	pre *slaPreloadedState,
) (map[sla.Object]sla.Availability, error) {
	meter := sla.NewMeter(task.Segment, includeSoft)
	if tpName != "" && tpEval != nil {
		meter.Within(sla.Parts(tpEval, tpName, task.Segment))
	}

	tracked := make([]sla.Object, 0, len(task.Objects))
	for _, obj := range task.Objects {
		switch obj.Type {
		case domain.ObjectHost:
			h, ok := pre.hostsByName[obj.HostName]
			if !ok {
				continue
			}
			tracked = append(tracked, obj)
			if includeSoft {
				meter.Track(obj, h.State.String(), h.LastStateChange, pre.downtimesByObj[obj])
			} else {
				meter.Track(obj, h.LastHardState.String(), h.LastHardStateChange, pre.downtimesByObj[obj])
			}
		case domain.ObjectService:
			svc, ok := pre.servicesByKey[domain.ServiceKey{HostName: obj.HostName, Description: obj.ServiceDesc}]
			if !ok {
				continue
			}
			tracked = append(tracked, obj)
			if includeSoft {
				meter.Track(obj, svc.State.String(), svc.LastStateChange, pre.downtimesByObj[obj])
			} else {
				meter.Track(obj, svc.LastHardState.String(), svc.LastHardStateChange, pre.downtimesByObj[obj])
			}
		default:
		}
	}
	filterObjs := tracked
	if len(filterObjs) == 0 {
		filterObjs = task.Objects
	}
	filter := buildSLASegmentHistoryFilter(scope, filterObjs, task.Segment, includeSoft)
	earlier := filter
	earlier.From, earlier.To = nil, nil

	initial, err := s.historyStore.LastStateChanges(ctx, earlier, task.Segment.From)
	if err != nil {
		return nil, err
	}
	for i := range initial {
		meter.Observe(&initial[i])
	}
	if err := s.historyStore.EachStateChange(ctx, filter, func(e *domain.StateHistoryEntry) error {
		meter.Observe(e)
		return nil
	}); err != nil {
		return nil, err
	}
	if len(tracked) == 0 {
		return nil, nil
	}

	report := meter.Report()
	out := make(map[sla.Object]sla.Availability, len(report))
	for i := range report {
		a := report[i]
		out[sla.Object{Type: a.ObjectType, HostName: a.HostName, ServiceDesc: a.ServiceDesc}] = a
	}
	return out, nil
}

func buildSLASegmentHistoryFilter(
	scope *catalog.Scope,
	tracked []sla.Object,
	seg sla.Period,
	includeSoft bool,
) store.HistoryFilter {
	filter := store.HistoryFilter{
		From: &seg.From,
		To:   &seg.To,
	}
	if !includeSoft {
		filter.StateType = "hard"
	}
	if len(tracked) == 1 {
		obj := tracked[0]
		filter.HostName = obj.HostName
		if obj.Type == domain.ObjectService {
			filter.ServiceDesc = obj.ServiceDesc
		} else {
			filter.HostsOnly = true
		}
		filter.AllowedHosts = scope.Hosts()
		filter.AllowedServices = scope.Services()
		return filter
	}

	allowedHosts := make([]string, 0)
	allowedServices := make([]domain.ServiceKey, 0)
	for _, obj := range tracked {
		switch obj.Type {
		case domain.ObjectHost:
			allowedHosts = append(allowedHosts, obj.HostName)
		case domain.ObjectService:
			allowedServices = append(allowedServices, domain.ServiceKey{HostName: obj.HostName, Description: obj.ServiceDesc})
		default:
		}
	}
	filter.AllowedHosts = allowedHosts
	filter.AllowedServices = allowedServices
	filter.HostsOnly = len(allowedHosts) > 0 && len(allowedServices) == 0
	return filter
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

func (s *Server) loadRollupsForTargets(ctx context.Context, targets []sla.ConfiguredTarget, from, to time.Time) ([]sla.DailyRollup, error) {
	var (
		mu  sync.Mutex
		out []sla.DailyRollup
	)
	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(maxConcurrentSLAPreloads)
	for _, ct := range targets {
		ct := ct
		g.Go(func() error {
			rows, err := s.slaRollupStore.ListSLADailyRollups(gCtx, ct.HostName, ct.ServiceDesc, from, to)
			if err != nil {
				return err
			}
			mu.Lock()
			out = append(out, rows...)
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Server) loadDowntimesForTargets(ctx context.Context, targets []sla.ConfiguredTarget) ([]domain.Downtime, error) {
	var (
		mu  sync.Mutex
		out []domain.Downtime
	)
	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(maxConcurrentSLAPreloads)
	for _, ct := range targets {
		ct := ct
		g.Go(func() error {
			rows, err := s.opStore.ListDowntimes(gCtx, ct.HostName, ct.ServiceDesc, false)
			if err != nil {
				return err
			}
			mu.Lock()
			out = append(out, rows...)
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Server) loadConfiguredSLATargets(ctx context.Context, scope *catalog.Scope) ([]sla.ConfiguredTarget, *timeperiod.Evaluator, string) {
	if s.config == nil {
		return nil, nil, ""
	}
	snap, err := s.getConfigSnapshot(ctx)
	if err != nil || snap == nil {
		return nil, nil, ""
	}
	objs, err := snap.parsedObjects()
	if err != nil || objs == nil {
		return nil, nil, snap.hash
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
	return out, objs.tpEval, snap.hash
}
