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

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/livestatus"
	"github.com/cepalle/fushinban/internal/store"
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
		probs, rootProblems, err := s.stateStore.ListRootProblemsPage(r.Context(), store.ProblemFilter{
			AllowedHosts:    scope.Hosts(),
			AllowedServices: scope.Services(),
			Limit:           store.MaxTopImpacts,
		})
		if err != nil {
			s.writeInternalError(w, r, "overview problems query failed", err)
			return
		}
		ov := store.OverviewStats{
			HostsByState:    map[string]int{},
			ServicesByState: map[string]int{},
			TotalHosts:      len(hosts),
			TotalServices:   len(svcs),
			RootProblems:    rootProblems,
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

// servePagedList handles shared keyset-vs-offset pagination, invalid-cursor
// mapping, role-based redaction, and JSON response formatting for host and
// service collection endpoints.
func servePagedList[T any](
	s *Server,
	w http.ResponseWriter,
	r *http.Request,
	errLabel string,
	keysetFn func(ctx context.Context, limit int, cursor string, skipCount bool) ([]T, string, int, error),
	pageFn func(ctx context.Context, limit, offset int) ([]T, int, error),
	redactFn func([]T, string) []T,
) {
	q := r.URL.Query()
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
		items, nextCursor, total, err := keysetFn(r.Context(), limit, rawCursor, rawCursor != "")
		if err != nil {
			if isInvalidCursorErr(err) {
				writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", "invalid cursor parameter")
				return
			}
			s.writeInternalError(w, r, errLabel, err)
			return
		}
		items = redactFn(items, role)
		writeKeysetJSON(w, r, items, nextCursor, total, true, limit)
		return
	}

	limit, offset, err := parsePaginationParams(r, defaultPageLimit)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	items, total, err := pageFn(r.Context(), limit, offset)
	if err != nil {
		s.writeInternalError(w, r, errLabel, err)
		return
	}
	items = redactFn(items, role)
	// Do not emit an incompatible o:<offset> cursor on keyset-capable stores.
	writePrePaginatedJSONOpt(w, r, items, total, limit, offset, false)
}

type objectDetailBundle struct {
	services    []domain.ServiceStatus
	downtimes   []domain.Downtime
	acks        []domain.Acknowledgement
	comments    []domain.Comment
	history     []domain.StateHistoryEntry
	hostHistory []domain.StateHistoryEntry
	metrics     []string
}

// loadObjectDetailBundle fans out the independent detail sub-queries for a host
// (including its services) or service concurrently, failing closed on any error.
func (s *Server) loadObjectDetailBundle(ctx context.Context, hostName, serviceDesc string, includeServices, includeLong bool, role string) (objectDetailBundle, error) {
	var b objectDetailBundle
	g, gCtx := errgroup.WithContext(ctx)
	if includeServices {
		g.Go(func() (err error) {
			b.services, err = s.stateStore.ListServices(gCtx, store.ServiceFilter{HostName: hostName, OmitLongOutput: !includeLong})
			return err
		})
	}
	g.Go(func() (err error) {
		b.downtimes, err = s.opStore.ListDowntimes(gCtx, hostName, serviceDesc, false)
		return err
	})
	g.Go(func() (err error) {
		b.acks, err = s.opStore.ListAcknowledgements(gCtx, hostName, serviceDesc, true)
		return err
	})
	g.Go(func() (err error) {
		b.comments, err = s.opStore.ListComments(gCtx, hostName, serviceDesc)
		return err
	})
	g.Go(func() (err error) {
		b.history, err = s.historyStore.ListStateHistory(gCtx, store.HistoryFilter{HostName: hostName, ServiceDesc: serviceDesc, Limit: 30})
		return err
	})
	if serviceDesc == "" {
		// Apart from the changes of the services, which may fill the whole page above.
		g.Go(func() (err error) {
			b.hostHistory, err = s.historyStore.ListStateHistory(gCtx, store.HistoryFilter{HostName: hostName, HostsOnly: true, Limit: 30})
			return err
		})
	}
	g.Go(func() (err error) {
		b.metrics, err = s.perfdataStore.ListPerfdataMetrics(gCtx, hostName, serviceDesc)
		return err
	})
	if err := g.Wait(); err != nil {
		return objectDetailBundle{}, err
	}
	if includeServices {
		b.services = redactServicesForRole(b.services, role)
	}
	b.downtimes = redactDowntimesForRole(b.downtimes, role)
	b.acks = redactAcknowledgementsForRole(b.acks, role)
	b.comments = redactCommentsForRole(b.comments, role)
	b.history = redactStateHistoryForRole(b.history, role)
	b.hostHistory = redactStateHistoryForRole(b.hostHistory, role)
	return b, nil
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
	servePagedList(s, w, r, "list hosts failed",
		func(ctx context.Context, limit int, cursor string, skipCount bool) ([]domain.HostStatus, string, int, error) {
			f := filter
			f.Limit, f.Cursor, f.SkipCount = limit, cursor, skipCount
			return s.store.ListHostsKeyset(ctx, f)
		},
		func(ctx context.Context, limit, offset int) ([]domain.HostStatus, int, error) {
			f := filter
			f.Limit, f.Offset = limit, offset
			return s.store.ListHostsPage(ctx, f)
		},
		redactHostsForRole,
	)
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
	q := r.URL.Query()
	includeLong := q.Get("include_long_output") == "true" || q.Get("include_long_output") == "1"
	role := currentRole(r)
	bundle, err := s.loadObjectDetailBundle(r.Context(), name, "", true, includeLong, role)
	if err != nil {
		s.writeInternalError(w, r, "host detail sub-query failed", err)
		return
	}

	hostCopy := redactHostForRole(*host, role)
	writeJSON(w, http.StatusOK, map[string]any{
		"host":             &hostCopy,
		"services":         nonNilSlice(bundle.services),
		"downtimes":        nonNilSlice(bundle.downtimes),
		"acknowledgements": nonNilSlice(bundle.acks),
		"comments":         nonNilSlice(bundle.comments),
		"history":          nonNilSlice(bundle.history),
		"host_history":     nonNilSlice(bundle.hostHistory),
		"metrics":          nonNilSlice(bundle.metrics),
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
	servePagedList(s, w, r, "list services failed",
		func(ctx context.Context, limit int, cursor string, skipCount bool) ([]domain.ServiceStatus, string, int, error) {
			f := filter
			f.Limit, f.Cursor, f.SkipCount = limit, cursor, skipCount
			return s.store.ListServicesKeyset(ctx, f)
		},
		func(ctx context.Context, limit, offset int) ([]domain.ServiceStatus, int, error) {
			f := filter
			f.Limit, f.Offset = limit, offset
			return s.store.ListServicesPage(ctx, f)
		},
		redactServicesForRole,
	)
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
	role := currentRole(r)
	bundle, err := s.loadObjectDetailBundle(r.Context(), hostName, desc, false, false, role)
	if err != nil {
		s.writeInternalError(w, r, "service detail sub-query failed", err)
		return
	}

	svcCopy := redactServiceForRole(*svc, role)
	writeJSON(w, http.StatusOK, map[string]any{
		"service":          &svcCopy,
		"downtimes":        nonNilSlice(bundle.downtimes),
		"acknowledgements": nonNilSlice(bundle.acks),
		"comments":         nonNilSlice(bundle.comments),
		"history":          nonNilSlice(bundle.history),
		"metrics":          nonNilSlice(bundle.metrics),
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
	scope, role, q := scopeOf(r), currentRole(r), r.URL.Query()
	hide := outputRedaction(role)
	if query := problemQueryOf(q, hide); query.beyondStore() {
		s.searchProblems(w, r, query, limit, offset)
		return
	}
	filter := store.ProblemFilter{
		Realm:           q.Get("realm"),
		Query:           q.Get("q"),
		State:           q.Get("state"),
		UnhandledOnly:   isTrue(q.Get("unhandled")),
		AllowedHosts:    scope.Hosts(),
		AllowedServices: scope.Services(),
		Redact:          hide,
		Limit:           limit,
		Offset:          offset,
	}
	page, total, err := s.stateStore.ListRootProblemsPage(r.Context(), filter)
	if err != nil {
		s.writeInternalError(w, r, "list root problems failed", err)
		return
	}
	page = redactProblemsForRole(page, role)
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

	to := s.nowTime().UTC()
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

// handlePerfdataBatch queries time-series performance data across multiple
// hosts/services/metrics in a single scoped request for multi-object portal charts.
func (s *Server) handlePerfdataBatch(w http.ResponseWriter, r *http.Request) {
	if s.perfdataStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	var req perfdataBatchRequest
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	prep, status, code, detail := preparePerfdataBatch(req, scopeOf(r), s.nowTime().UTC())
	if status != 0 {
		writeProblemReq(w, r, status, code, detail)
		return
	}

	series := make([]perfdataBatchSeries, len(prep.Targets))
	g, gCtx := errgroup.WithContext(r.Context())
	g.SetLimit(4)
	for i, tgt := range prep.Targets {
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
					From:        prep.From,
					To:          prep.To,
					MaxPoints:   prep.MaxPoints,
				})
				if err != nil {
					return err
				}
			}
			series[idx] = perfdataBatchSeries{
				Host:    t.Host,
				Service: t.Service,
				Metric:  metric,
				Label:   formatPerfdataSeriesLabel(t, metric),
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
		"from":   prep.From,
		"to":     prep.To,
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
	now := s.nowTime().UTC()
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
