// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/livestatus"
	"github.com/cepalle/shinken-go/internal/store"
)

func currentRole(r *http.Request) string {
	if claims := currentClaims(r); claims != nil && claims.Role != "" {
		return claims.Role
	}
	return "viewer"
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	if s.stateStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	scope := scopeOf(r)
	if !scope.Unrestricted() {
		hosts, err := s.stateStore.ListHosts(r.Context(), store.HostFilter{
			AllowedHosts:   scope.Hosts(),
			OmitLongOutput: true,
		})
		if err != nil {
			s.writeInternalError(w, r, "overview hosts query failed", err)
			return
		}
		svcs, err := s.stateStore.ListServices(r.Context(), store.ServiceFilter{
			AllowedHosts:    scope.Hosts(),
			AllowedServices: scope.Services(),
			OmitLongOutput:  true,
		})
		if err != nil {
			s.writeInternalError(w, r, "overview services query failed", err)
			return
		}
		probs, err := s.stateStore.ListRootProblems(r.Context())
		if err != nil {
			s.writeInternalError(w, r, "overview problems query failed", err)
			return
		}
		probs = problemsInScope(scope, probs)
		ov := store.OverviewStats{
			HostsByState:    map[string]int{},
			ServicesByState: map[string]int{},
			TotalHosts:      len(hosts),
			TotalServices:   len(svcs),
			RootProblems:    len(probs),
		}
		for _, h := range hosts {
			ov.HostsByState[h.State.String()]++
			if h.IsImpact {
				ov.ImpactedNodes++
			}
			if h.IsProblem && !h.Acknowledged && !h.InDowntime {
				ov.UnhandledProblems++
			}
		}
		for _, svc := range svcs {
			ov.ServicesByState[svc.State.String()]++
			if svc.BPRule != "" {
				ov.BPRuleServices++
			}
			if svc.IsImpact {
				ov.ImpactedNodes++
			}
			if svc.IsProblem && !svc.Acknowledged && !svc.InDowntime {
				ov.UnhandledProblems++
			}
		}
		if baseOv, bErr := s.getOverviewSingleflight(r.Context()); bErr == nil {
			ov.DaemonsTotal = baseOv.DaemonsTotal
			ov.DaemonsHealthy = baseOv.DaemonsHealthy
			ov.StorageBackend = baseOv.StorageBackend
		}
		if len(probs) > 10 {
			probs = probs[:10]
		}
		ov.TopImpacts = nonNilSlice(redactProblemsForRole(probs, currentRole(r)))
		writeJSON(w, http.StatusOK, ov)
		return
	}
	ov, err := s.getOverviewSingleflight(r.Context())
	if err != nil {
		s.writeInternalError(w, r, "overview query failed", err)
		return
	}
	if ov.HostsByState == nil {
		ov.HostsByState = map[string]int{}
	}
	if ov.ServicesByState == nil {
		ov.ServicesByState = map[string]int{}
	}
	ov.TopImpacts = redactProblemsForRole(ov.TopImpacts, currentRole(r))
	ov.TopImpacts = nonNilSlice(ov.TopImpacts)
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleListHosts(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	scope := scopeOf(r)
	q := r.URL.Query()
	includeLong := q.Get("include_long_output") == "true" || q.Get("include_long_output") == "1"
	filter := store.HostFilter{
		State:          q.Get("state"),
		Realm:          q.Get("realm"),
		HostGroup:      q.Get("hostgroup"),
		Problem:        q.Get("problem") == "true" || q.Get("problem") == "1",
		Unhandled:      q.Get("unhandled") == "true" || q.Get("unhandled") == "1",
		Query:          q.Get("q"),
		Sort:           q.Get("sort"),
		AllowedHosts:   scope.Hosts(),
		OmitLongOutput: !includeLong,
	}
	role := currentRole(r)
	rawCursor := strings.TrimSpace(q.Get("cursor"))
	rawOffset := strings.TrimSpace(q.Get("offset"))

	isOffsetCursor := parseLegacyOffsetCursor(rawCursor)
	useKeyset := !isOffsetCursor && (rawCursor != "" || rawOffset == "")

	if useKeyset {
		limit, err := parseLimitParam(r, defaultPageLimit)
		if err != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", err.Error())
			return
		}
		filter.Limit = limit
		filter.Cursor = rawCursor
		filter.SkipCount = rawCursor != ""
		items, nextCursor, total, err := s.store.ListHostsKeyset(r.Context(), filter)
		if err != nil {
			if isInvalidCursorErr(err) {
				writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", "invalid cursor parameter")
				return
			}
			s.writeInternalError(w, r, "list hosts failed", err)
			return
		}
		items = redactHostsForRole(items, role)
		writeKeysetJSON(w, r, items, nextCursor, total, true, limit)
		return
	}

	limit, offset, err := parsePaginationParams(r, defaultPageLimit)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	filter.Limit = limit
	filter.Offset = offset
	items, total, err := s.store.ListHostsPage(r.Context(), filter)
	if err != nil {
		s.writeInternalError(w, r, "list hosts failed", err)
		return
	}
	items = redactHostsForRole(items, role)
	// Do not emit an incompatible o:<offset> cursor on keyset-capable stores.
	writePrePaginatedJSONOpt(w, r, items, total, limit, offset, false)
}

func parseLegacyOffsetCursor(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	_, err := decodeCursor(raw)
	return err == nil
}

func (s *Server) handleGetHost(w http.ResponseWriter, r *http.Request) {
	if s.stateStore == nil || s.opStore == nil || s.historyStore == nil || s.perfdataStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	name := r.PathValue("name")
	scope := scopeOf(r)
	if !scope.AllowsHost(name) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "host is outside your contact scope")
		return
	}
	host, err := s.stateStore.GetHost(r.Context(), name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "host not found")
			return
		}
		s.writeInternalError(w, r, "get host failed", err)
		return
	}
	// Fan out the 6 independent detail sub-queries concurrently and fail closed on any DB error.
	var (
		services  []domain.ServiceStatus
		downtimes []domain.Downtime
		acks      []domain.Acknowledgement
		comments  []domain.Comment
		history   []domain.StateHistoryEntry
		metrics   []string
	)
	q := r.URL.Query()
	includeLong := q.Get("include_long_output") == "true" || q.Get("include_long_output") == "1"
	g, gCtx := errgroup.WithContext(r.Context())
	g.Go(func() error {
		var qErr error
		services, qErr = s.stateStore.ListServices(gCtx, store.ServiceFilter{HostName: name, OmitLongOutput: !includeLong})
		return qErr
	})
	g.Go(func() error {
		var qErr error
		downtimes, qErr = s.opStore.ListDowntimes(gCtx, name, "", false)
		return qErr
	})
	g.Go(func() error {
		var qErr error
		acks, qErr = s.opStore.ListAcknowledgements(gCtx, name, "", true)
		return qErr
	})
	g.Go(func() error {
		var qErr error
		comments, qErr = s.opStore.ListComments(gCtx, name, "")
		return qErr
	})
	g.Go(func() error {
		var qErr error
		history, qErr = s.historyStore.ListStateHistory(gCtx, store.HistoryFilter{HostName: name, Limit: 30})
		return qErr
	})
	g.Go(func() error {
		var qErr error
		metrics, qErr = s.perfdataStore.ListPerfdataMetrics(gCtx, name, "")
		return qErr
	})
	if err := g.Wait(); err != nil {
		s.writeInternalError(w, r, "host detail sub-query failed", err)
		return
	}

	role := currentRole(r)
	hostCopy := redactHostForRole(*host, role)
	services = redactServicesForRole(services, role)
	downtimes = redactDowntimesForRole(downtimes, role)
	acks = redactAcknowledgementsForRole(acks, role)
	comments = redactCommentsForRole(comments, role)
	history = redactStateHistoryForRole(history, role)

	writeJSON(w, http.StatusOK, map[string]any{
		"host":             &hostCopy,
		"services":         nonNilSlice(services),
		"downtimes":        nonNilSlice(downtimes),
		"acknowledgements": nonNilSlice(acks),
		"comments":         nonNilSlice(comments),
		"history":          nonNilSlice(history),
		"metrics":          nonNilSlice(metrics),
	})
}

func (s *Server) handleListServices(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	scope := scopeOf(r)
	q := r.URL.Query()
	includeLong := q.Get("include_long_output") == "true" || q.Get("include_long_output") == "1"
	filter := store.ServiceFilter{
		State:           q.Get("state"),
		HostName:        q.Get("host"),
		Realm:           q.Get("realm"),
		ServiceGroup:    q.Get("servicegroup"),
		BPOnly:          q.Get("bp_only") == "true" || q.Get("bp_only") == "1",
		Problem:         q.Get("problem") == "true" || q.Get("problem") == "1",
		Unhandled:       q.Get("unhandled") == "true" || q.Get("unhandled") == "1",
		Query:           q.Get("q"),
		Sort:            q.Get("sort"),
		AllowedHosts:    scope.Hosts(),
		AllowedServices: scope.Services(),
		OmitLongOutput:  !includeLong,
	}
	role := currentRole(r)
	rawCursor := strings.TrimSpace(q.Get("cursor"))
	rawOffset := strings.TrimSpace(q.Get("offset"))

	isOffsetCursor := parseLegacyOffsetCursor(rawCursor)
	useKeyset := !isOffsetCursor && (rawCursor != "" || rawOffset == "")

	if useKeyset {
		limit, err := parseLimitParam(r, defaultPageLimit)
		if err != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", err.Error())
			return
		}
		filter.Limit = limit
		filter.Cursor = rawCursor
		filter.SkipCount = rawCursor != ""
		items, nextCursor, total, err := s.store.ListServicesKeyset(r.Context(), filter)
		if err != nil {
			if isInvalidCursorErr(err) {
				writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", "invalid cursor parameter")
				return
			}
			s.writeInternalError(w, r, "list services failed", err)
			return
		}
		items = redactServicesForRole(items, role)
		writeKeysetJSON(w, r, items, nextCursor, total, true, limit)
		return
	}

	limit, offset, err := parsePaginationParams(r, defaultPageLimit)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	filter.Limit = limit
	filter.Offset = offset
	items, total, err := s.store.ListServicesPage(r.Context(), filter)
	if err != nil {
		s.writeInternalError(w, r, "list services failed", err)
		return
	}
	items = redactServicesForRole(items, role)
	writePrePaginatedJSONOpt(w, r, items, total, limit, offset, false)
}

func (s *Server) handleGetService(w http.ResponseWriter, r *http.Request) {
	if s.stateStore == nil || s.opStore == nil || s.historyStore == nil || s.perfdataStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	hostName := r.PathValue("host")
	desc := r.PathValue("service")
	scope := scopeOf(r)
	if !scope.AllowsService(hostName, desc) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "service is outside your contact scope")
		return
	}
	svc, err := s.stateStore.GetService(r.Context(), hostName, desc)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "service not found")
			return
		}
		s.writeInternalError(w, r, "get service failed", err)
		return
	}
	// Fan out the 5 independent service detail sub-queries concurrently and fail closed on any DB error.
	var (
		downtimes []domain.Downtime
		acks      []domain.Acknowledgement
		comments  []domain.Comment
		history   []domain.StateHistoryEntry
		metrics   []string
	)
	g, gCtx := errgroup.WithContext(r.Context())
	g.Go(func() error {
		var qErr error
		downtimes, qErr = s.opStore.ListDowntimes(gCtx, hostName, desc, false)
		return qErr
	})
	g.Go(func() error {
		var qErr error
		acks, qErr = s.opStore.ListAcknowledgements(gCtx, hostName, desc, true)
		return qErr
	})
	g.Go(func() error {
		var qErr error
		comments, qErr = s.opStore.ListComments(gCtx, hostName, desc)
		return qErr
	})
	g.Go(func() error {
		var qErr error
		history, qErr = s.historyStore.ListStateHistory(gCtx, store.HistoryFilter{HostName: hostName, ServiceDesc: desc, Limit: 30})
		return qErr
	})
	g.Go(func() error {
		var qErr error
		metrics, qErr = s.perfdataStore.ListPerfdataMetrics(gCtx, hostName, desc)
		return qErr
	})
	if err := g.Wait(); err != nil {
		s.writeInternalError(w, r, "service detail sub-query failed", err)
		return
	}

	role := currentRole(r)
	svcCopy := redactServiceForRole(*svc, role)
	downtimes = redactDowntimesForRole(downtimes, role)
	acks = redactAcknowledgementsForRole(acks, role)
	comments = redactCommentsForRole(comments, role)
	history = redactStateHistoryForRole(history, role)
	writeJSON(w, http.StatusOK, map[string]any{
		"service":          &svcCopy,
		"downtimes":        nonNilSlice(downtimes),
		"acknowledgements": nonNilSlice(acks),
		"comments":         nonNilSlice(comments),
		"history":          nonNilSlice(history),
		"metrics":          nonNilSlice(metrics),
	})
}

func (s *Server) handleProblems(w http.ResponseWriter, r *http.Request) {
	if s.stateStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	limit, offset, err := parsePaginationParams(r, defaultPageLimit)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	scope := scopeOf(r)
	probs, err := s.stateStore.ListRootProblems(r.Context())
	if err != nil {
		s.writeInternalError(w, r, "list root problems failed", err)
		return
	}
	probs = problemsInScope(scope, probs)
	total := len(probs)
	var page []store.ProblemSummary
	if offset < total {
		end := min(offset+limit, total)
		page = redactProblemsForRole(probs[offset:end], currentRole(r))
	}
	writePrePaginatedJSON(w, r, page, total, limit, offset)
}

func (s *Server) handlePerfdata(w http.ResponseWriter, r *http.Request) {
	if s.perfdataStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	q := r.URL.Query()
	host := q.Get("host")
	svc := q.Get("service")
	metric := q.Get("metric")
	if host == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "host parameter required")
		return
	}
	scope := scopeOf(r)
	if !scope.Allows(domain.ObjectHost, host, svc) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "target is outside your contact scope")
		return
	}
	var (
		metrics     []string
		haveMetrics bool
	)
	if metric == "" {
		var err error
		metrics, err = s.perfdataStore.ListPerfdataMetrics(r.Context(), host, svc)
		if err != nil {
			s.writeInternalError(w, r, "list perfdata metrics failed", err)
			return
		}
		haveMetrics = true
		if len(metrics) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{"metrics": []string{}, "points": []any{}})
			return
		}
		metric = metrics[0]
	}

	to := time.Now().UTC()
	from := to.Add(-1 * time.Hour)
	if v := strings.TrimSpace(q.Get("to")); v != "" {
		parsed, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "invalid 'to' timestamp; expected RFC3339 format")
			return
		}
		to = parsed.UTC()
	}
	if v := strings.TrimSpace(q.Get("from")); v != "" {
		if parsed, err := time.Parse(time.RFC3339, v); err == nil {
			from = parsed.UTC()
		} else if d, errD := parseRelativeDuration(v); errD == nil {
			from = to.Add(-d)
		} else {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "invalid 'from' timestamp; expected RFC3339 format or relative duration (e.g. 1h, 7d)")
			return
		}
	}
	if to.Before(from) {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", "'to' must not be before 'from'")
		return
	}
	maxPts := 0
	if rawPts := strings.TrimSpace(q.Get("points")); rawPts != "" {
		parsed, pErr := strconv.Atoi(rawPts)
		if pErr != nil || parsed < 1 || parsed > 1000 {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "points must be an integer between 1 and 1000")
			return
		}
		maxPts = parsed
	}
	var pts []domain.PerfdataPoint
	if haveMetrics {
		var err error
		pts, err = s.perfdataStore.QueryPerfdata(r.Context(), store.PerfdataQuery{
			HostName:    host,
			ServiceDesc: svc,
			Metric:      metric,
			From:        from,
			To:          to,
			MaxPoints:   maxPts,
		})
		if err != nil {
			s.writeInternalError(w, r, "query perfdata failed", err)
			return
		}
	} else {
		g, gCtx := errgroup.WithContext(r.Context())
		g.Go(func() error {
			var qErr error
			pts, qErr = s.perfdataStore.QueryPerfdata(gCtx, store.PerfdataQuery{
				HostName:    host,
				ServiceDesc: svc,
				Metric:      metric,
				From:        from,
				To:          to,
				MaxPoints:   maxPts,
			})
			return qErr
		})
		g.Go(func() error {
			var mErr error
			metrics, mErr = s.perfdataStore.ListPerfdataMetrics(gCtx, host, svc)
			return mErr
		})
		if err := g.Wait(); err != nil {
			s.writeInternalError(w, r, "query perfdata failed", err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"metric":  metric,
		"metrics": nonNilSlice(metrics),
		"points":  nonNilSlice(pts),
	})
}

const maxPerfdataBatchTargets = 16

type perfdataBatchTarget struct {
	Host    string `json:"host"`
	Service string `json:"service,omitempty"`
	Metric  string `json:"metric,omitempty"`
	Label   string `json:"label,omitempty"`
}

type perfdataBatchSeries struct {
	Host    string                 `json:"host"`
	Service string                 `json:"service,omitempty"`
	Metric  string                 `json:"metric"`
	Label   string                 `json:"label"`
	Points  []domain.PerfdataPoint `json:"points"`
}

// handlePerfdataBatch queries time-series performance data across multiple
// hosts/services/metrics in a single scoped request for multi-object portal charts.
func (s *Server) handlePerfdataBatch(w http.ResponseWriter, r *http.Request) {
	if s.perfdataStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	var req struct {
		From    string                `json:"from"`
		To      string                `json:"to"`
		Points  int                   `json:"points"`
		Targets []perfdataBatchTarget `json:"targets"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	if len(req.Targets) == 0 || len(req.Targets) > maxPerfdataBatchTargets {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "targets must contain between 1 and 16 entries")
		return
	}
	to := s.nowTime().UTC()
	from := to.Add(-1 * time.Hour)
	if v := strings.TrimSpace(req.To); v != "" {
		parsed, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "invalid 'to' timestamp; expected RFC3339 format")
			return
		}
		to = parsed.UTC()
	}
	if v := strings.TrimSpace(req.From); v != "" {
		if parsed, err := time.Parse(time.RFC3339, v); err == nil {
			from = parsed.UTC()
		} else if d, errD := parseRelativeDuration(v); errD == nil {
			from = to.Add(-d)
		} else {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "invalid 'from' timestamp; expected RFC3339 or relative duration")
			return
		}
	}
	if to.Before(from) {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", "'to' must not be before 'from'")
		return
	}
	maxPts := req.Points
	if maxPts < 0 || maxPts > 1000 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "points must be between 0 and 1000")
		return
	}
	if maxPts == 0 {
		maxPts = 200
	}

	scope := scopeOf(r)
	for i := range req.Targets {
		req.Targets[i].Host = strings.TrimSpace(req.Targets[i].Host)
		req.Targets[i].Service = strings.TrimSpace(req.Targets[i].Service)
		req.Targets[i].Metric = strings.TrimSpace(req.Targets[i].Metric)
		req.Targets[i].Label = strings.TrimSpace(req.Targets[i].Label)
		if req.Targets[i].Host == "" {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "each target must specify host")
			return
		}
		if !scope.Allows(domain.ObjectHost, req.Targets[i].Host, req.Targets[i].Service) {
			writeProblemReq(w, r, http.StatusForbidden, "forbidden", "target is outside your contact scope")
			return
		}
	}

	series := make([]perfdataBatchSeries, len(req.Targets))
	g, gCtx := errgroup.WithContext(r.Context())
	g.SetLimit(4)
	for i, tgt := range req.Targets {
		idx := i
		t := tgt
		g.Go(func() error {
			metric := t.Metric
			if metric == "" {
				metrics, err := s.perfdataStore.ListPerfdataMetrics(gCtx, t.Host, t.Service)
				if err != nil {
					return err
				}
				if len(metrics) > 0 {
					metric = metrics[0]
				}
			}
			var pts []domain.PerfdataPoint
			if metric != "" {
				var err error
				pts, err = s.perfdataStore.QueryPerfdata(gCtx, store.PerfdataQuery{
					HostName:    t.Host,
					ServiceDesc: t.Service,
					Metric:      metric,
					From:        from,
					To:          to,
					MaxPoints:   maxPts,
				})
				if err != nil {
					return err
				}
			}
			label := t.Label
			if label == "" {
				if t.Service != "" {
					label = t.Host + " / " + t.Service
				} else {
					label = t.Host
				}
				if metric != "" {
					label += " (" + metric + ")"
				}
			}
			series[idx] = perfdataBatchSeries{
				Host:    t.Host,
				Service: t.Service,
				Metric:  metric,
				Label:   label,
				Points:  nonNilSlice(pts),
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		s.writeInternalError(w, r, "batch perfdata query failed", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"from":   from,
		"to":     to,
		"series": series,
	})
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	q := r.URL.Query()
	histType := strings.ToLower(strings.TrimSpace(q.Get("type")))
	switch histType {
	case "", "state", "state_history", "notification", "notifications", "audit":
	default:
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "invalid history type; must be state, notification, or audit")
		return
	}
	if histType == "audit" {
		if claims := currentClaims(r); claims == nil || claims.Role != "admin" {
			writeProblemReq(w, r, http.StatusForbidden, "forbidden", "admin role required to view audit log")
			return
		}
	}

	scope := scopeOf(r)
	role := currentRole(r)
	rawCursor := strings.TrimSpace(q.Get("cursor"))
	rawOffset := strings.TrimSpace(q.Get("offset"))
	limit, err := parseLimitParamMax(r, 200, maxHistoryLimit)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	offset := 0
	if rawCursor == "" && rawOffset != "" {
		parsed, oErr := strconv.Atoi(rawOffset)
		if oErr != nil || parsed < 0 {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", "offset must be a non-negative integer")
			return
		}
		offset = parsed
	}
	filter := store.HistoryFilter{
		HostName:    q.Get("host"),
		ServiceDesc: q.Get("service"),
		State:       strings.TrimSpace(q.Get("state")),
		StateType:   strings.TrimSpace(q.Get("state_type")),
		Query:       q.Get("q"),
		Cursor:      rawCursor,
		Limit:       limit,
		Offset:      offset,
	}
	if histType != "audit" { // for administrators only, and not about objects
		filter.AllowedHosts, filter.AllowedServices = scope.Hosts(), scope.Services()
	}
	now := time.Now().UTC()
	if rawTo := strings.TrimSpace(q.Get("to")); rawTo != "" {
		parsed, pErr := parseFlexibleTime(rawTo, now)
		if pErr != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "invalid 'to' timestamp")
			return
		}
		filter.To = &parsed
	}
	if rawFrom := strings.TrimSpace(q.Get("from")); rawFrom != "" {
		ref := now
		if filter.To != nil {
			ref = *filter.To
		}
		parsed, pErr := parseFlexibleTime(rawFrom, ref)
		if pErr != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "invalid 'from' timestamp")
			return
		}
		filter.From = &parsed
	}
	if filter.From != nil && filter.To != nil && filter.To.Before(*filter.From) {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", "'to' must not be before 'from'")
		return
	}

	if rawCursor != "" || rawOffset == "" {
		switch histType {
		case "notification", "notifications":
			items, nextCursor, qErr := s.store.ListNotificationsKeyset(r.Context(), filter)
			if qErr != nil {
				if isInvalidCursorErr(qErr) {
					writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", "invalid cursor parameter")
					return
				}
				s.writeInternalError(w, r, "list notifications failed", qErr)
				return
			}
			items = redactNotificationsForRole(items, role)
			writeKeysetJSON(w, r, items, nextCursor, 0, false, limit)
		case "audit":
			items, nextCursor, qErr := s.store.ListAuditKeyset(r.Context(), filter)
			if qErr != nil {
				if isInvalidCursorErr(qErr) {
					writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", "invalid cursor parameter")
					return
				}
				s.writeInternalError(w, r, "list audit log failed", qErr)
				return
			}
			writeKeysetJSON(w, r, items, nextCursor, 0, false, limit)
		default:
			items, nextCursor, qErr := s.store.ListStateHistoryKeyset(r.Context(), filter)
			if qErr != nil {
				if isInvalidCursorErr(qErr) {
					writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", "invalid cursor parameter")
					return
				}
				s.writeInternalError(w, r, "list state history failed", qErr)
				return
			}
			items = redactStateHistoryForRole(items, role)
			writeKeysetJSON(w, r, items, nextCursor, 0, false, limit)
		}
		return
	}

	switch histType {
	case "notification", "notifications":
		items, qErr := s.historyStore.ListNotifications(r.Context(), filter)
		if qErr != nil {
			s.writeInternalError(w, r, "list notifications failed", qErr)
			return
		}
		items = redactNotificationsForRole(items, role)
		writeKeysetJSON(w, r, items, "", 0, false, limit)
	case "audit":
		items, qErr := s.historyStore.ListAudit(r.Context(), filter)
		if qErr != nil {
			s.writeInternalError(w, r, "list audit log failed", qErr)
			return
		}
		writeKeysetJSON(w, r, items, "", 0, false, limit)
	default:
		items, qErr := s.historyStore.ListStateHistory(r.Context(), filter)
		if qErr != nil {
			s.writeInternalError(w, r, "list state history failed", qErr)
			return
		}
		items = redactStateHistoryForRole(items, role)
		writeKeysetJSON(w, r, items, "", 0, false, limit)
	}
}

func (s *Server) handleLivestatus(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	var req struct {
		Query string `json:"query"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	scope := scopeOf(r)
	role := strings.ToLower(strings.TrimSpace(currentRole(r)))
	opts := livestatus.ExecuteOptions{Role: role}
	if !scope.Unrestricted() {
		if scope.Contact() == "" {
			writeProblemReq(w, r, http.StatusForbidden, "forbidden", "you have access to nothing")
			return
		}
		opts.AuthUser = scope.Contact()
	}
	if isAdminRole(role) || isOperatorRole(role) {
		opts.CommandExecutor = func(ctx context.Context, line string, _ string) error {
			_, err := s.runRawCommand(ctx, scope, currentActor(r), line)
			return livestatusCommandError(err)
		}
	}
	res, err := livestatus.ExecuteWithOptions(r.Context(), s.livestatusStore(role), req.Query, opts)
	if err != nil {
		status := livestatus.StatusCode(err)
		if status >= 500 {
			s.writeInternalError(w, r, "livestatus execution failed", err)
			return
		}
		if status < 400 || status >= 600 {
			status = http.StatusBadRequest
		}
		writeProblemReq(w, r, status, "invalid_query", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
