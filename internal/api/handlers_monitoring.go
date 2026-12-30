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
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	if scope != nil {
		hosts, err := s.stateStore.ListHosts(r.Context(), store.HostFilter{
			AllowedHosts:   scope.AllowedHosts,
			OmitLongOutput: true,
		})
		if err != nil {
			s.writeInternalError(w, r, "overview hosts query failed", err)
			return
		}
		svcs, err := s.stateStore.ListServices(r.Context(), store.ServiceFilter{
			AllowedHosts:    []string{},
			AllowedServices: scope.AllowedServices,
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
		probs = filterProblemsByScope(probs, scope)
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
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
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
		OmitLongOutput: !includeLong,
	}
	if scope != nil {
		filter.AllowedHosts = scope.AllowedHosts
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
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	if scope != nil && !scope.allowsHost(name) {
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
		sf := store.ServiceFilter{HostName: name, OmitLongOutput: !includeLong}
		if scope != nil {
			sf.AllowedHosts = []string{}
			sf.AllowedServices = scope.AllowedServices
		}
		services, qErr = s.stateStore.ListServices(gCtx, sf)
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
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	includeLong := q.Get("include_long_output") == "true" || q.Get("include_long_output") == "1"
	filter := store.ServiceFilter{
		State:          q.Get("state"),
		HostName:       q.Get("host"),
		Realm:          q.Get("realm"),
		ServiceGroup:   q.Get("servicegroup"),
		BPOnly:         q.Get("bp_only") == "true" || q.Get("bp_only") == "1",
		Problem:        q.Get("problem") == "true" || q.Get("problem") == "1",
		Unhandled:      q.Get("unhandled") == "true" || q.Get("unhandled") == "1",
		Query:          q.Get("q"),
		Sort:           q.Get("sort"),
		OmitLongOutput: !includeLong,
	}
	if scope != nil {
		filter.AllowedHosts = []string{}
		filter.AllowedServices = scope.AllowedServices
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
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	if scope != nil && !scope.allowsService(hostName, desc) {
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
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	probs, err := s.stateStore.ListRootProblems(r.Context())
	if err != nil {
		s.writeInternalError(w, r, "list root problems failed", err)
		return
	}
	probs = filterProblemsByScope(probs, scope)
	total := len(probs)
	var page []store.ProblemSummary
	if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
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
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	if scope != nil && !scope.allowsTarget(domain.ObjectHost, host, svc) {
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

	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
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

	filterStateHistory := func(items []domain.StateHistoryEntry) []domain.StateHistoryEntry {
		if scope == nil || len(items) == 0 {
			return items
		}
		out := make([]domain.StateHistoryEntry, 0, len(items))
		for _, item := range items {
			if scope.allowsTarget(item.ObjectType, item.HostName, item.ServiceDesc) {
				out = append(out, item)
			}
		}
		return out
	}
	filterNotifs := func(items []store.NotificationLogEntry) []store.NotificationLogEntry {
		if scope == nil || len(items) == 0 {
			return items
		}
		out := make([]store.NotificationLogEntry, 0, len(items))
		for _, item := range items {
			if scope.allowsTarget(item.ObjectType, item.HostName, item.ServiceDesc) {
				out = append(out, item)
			}
		}
		return out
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
			items = redactNotificationsForRole(filterNotifs(items), role)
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
			items = redactStateHistoryForRole(filterStateHistory(items), role)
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
		items = redactNotificationsForRole(filterNotifs(items), role)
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
		items = redactStateHistoryForRole(filterStateHistory(items), role)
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
	claims := currentClaims(r)
	normRole := strings.ToLower(strings.TrimSpace(currentRole(r)))
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	if scope != nil && hasDifferentAuthUserHeader(req.Query, scope.ContactName) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "AuthUser header cannot override your contact scope")
		return
	}
	var scopeIdx *contactScopeIndex
	if s.config != nil {
		if snap, sErr := s.getConfigSnapshot(r.Context()); sErr == nil && snap != nil {
			scopeIdx = snap.scopeIndex
		}
	}
	opts := livestatus.ExecuteOptions{
		Role: normRole,
	}
	if scope != nil {
		opts.AuthUser = scope.ContactName
	}
	if isAdminRole(normRole) || isOperatorRole(normRole) {
		actor := ""
		if claims != nil {
			actor = claims.Username
		}
		opts.CommandExecutor = func(ctx context.Context, rawLine string, _ string) error {
			return s.executeLivestatusCommand(ctx, actor, scope, rawLine)
		}
	}
	queryStore := wrapAPILivestatusStore(s.store, normRole, scope, scopeIdx)
	res, err := livestatus.ExecuteWithOptions(r.Context(), queryStore, req.Query, opts)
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
