// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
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

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	ov, err := s.getOverviewSingleflight(r.Context())
	if err != nil {
		s.writeInternalError(w, r, "overview query failed", err)
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleListHosts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := store.HostFilter{
		State:     q.Get("state"),
		Realm:     q.Get("realm"),
		HostGroup: q.Get("hostgroup"),
		Problem:   q.Get("problem") == "true" || q.Get("problem") == "1",
		Unhandled: q.Get("unhandled") == "true" || q.Get("unhandled") == "1",
		Query:     q.Get("q"),
		Sort:      q.Get("sort"),
	}
	if ps, ok := s.stateStore.(store.PaginatedStateStore); ok {
		limit, offset, err := parsePaginationParams(r, defaultPageLimit)
		if err != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", err.Error())
			return
		}
		filter.Limit = limit
		filter.Offset = offset
		items, total, err := ps.ListHostsPage(r.Context(), filter)
		if err != nil {
			s.writeInternalError(w, r, "list hosts failed", err)
			return
		}
		writePrePaginatedJSON(w, r, items, total, limit, offset)
		return
	}
	hosts, err := s.stateStore.ListHosts(r.Context(), filter)
	if err != nil {
		s.writeInternalError(w, r, "list hosts failed", err)
		return
	}
	writePaginatedJSON(w, r, hosts, defaultPageLimit)
}

func (s *Server) handleGetHost(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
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
	g, gCtx := errgroup.WithContext(r.Context())
	g.Go(func() error {
		var qErr error
		services, qErr = s.stateStore.ListServices(gCtx, store.ServiceFilter{HostName: name})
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

	writeJSON(w, http.StatusOK, map[string]any{
		"host":             host,
		"services":         nonNilSlice(services),
		"downtimes":        nonNilSlice(downtimes),
		"acknowledgements": nonNilSlice(acks),
		"comments":         nonNilSlice(comments),
		"history":          nonNilSlice(history),
		"metrics":          nonNilSlice(metrics),
	})
}

func (s *Server) handleListServices(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := store.ServiceFilter{
		State:        q.Get("state"),
		HostName:     q.Get("host"),
		Realm:        q.Get("realm"),
		ServiceGroup: q.Get("servicegroup"),
		BPOnly:       q.Get("bp_only") == "true" || q.Get("bp_only") == "1",
		Problem:      q.Get("problem") == "true" || q.Get("problem") == "1",
		Unhandled:    q.Get("unhandled") == "true" || q.Get("unhandled") == "1",
		Query:        q.Get("q"),
		Sort:         q.Get("sort"),
	}
	if ps, ok := s.stateStore.(store.PaginatedStateStore); ok {
		limit, offset, err := parsePaginationParams(r, defaultPageLimit)
		if err != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", err.Error())
			return
		}
		filter.Limit = limit
		filter.Offset = offset
		items, total, err := ps.ListServicesPage(r.Context(), filter)
		if err != nil {
			s.writeInternalError(w, r, "list services failed", err)
			return
		}
		writePrePaginatedJSON(w, r, items, total, limit, offset)
		return
	}
	svcs, err := s.stateStore.ListServices(r.Context(), filter)
	if err != nil {
		s.writeInternalError(w, r, "list services failed", err)
		return
	}
	writePaginatedJSON(w, r, svcs, defaultPageLimit)
}

func (s *Server) handleGetService(w http.ResponseWriter, r *http.Request) {
	hostName := r.PathValue("host")
	desc := r.PathValue("service")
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

	writeJSON(w, http.StatusOK, map[string]any{
		"service":          svc,
		"downtimes":        nonNilSlice(downtimes),
		"acknowledgements": nonNilSlice(acks),
		"comments":         nonNilSlice(comments),
		"history":          nonNilSlice(history),
		"metrics":          nonNilSlice(metrics),
	})
}

func (s *Server) handleProblems(w http.ResponseWriter, r *http.Request) {
	probs, err := s.stateStore.ListRootProblems(r.Context())
	if err != nil {
		s.writeInternalError(w, r, "list root problems failed", err)
		return
	}
	writePaginatedJSON(w, r, probs, defaultPageLimit)
}

func (s *Server) handlePerfdata(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	host := q.Get("host")
	svc := q.Get("service")
	metric := q.Get("metric")
	if host == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "host parameter required")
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
	if v := q.Get("to"); v != "" {
		if parsed, err := time.Parse(time.RFC3339, v); err == nil {
			to = parsed.UTC()
		}
	}
	if v := q.Get("from"); v != "" {
		if parsed, err := time.Parse(time.RFC3339, v); err == nil {
			from = parsed.UTC()
		} else if d, errD := parseRelativeDuration(v); errD == nil {
			from = to.Add(-d)
		}
	}
	maxPts := parseOptionalIntQuery(q.Get("points"))
	pts, err := s.perfdataStore.QueryPerfdata(r.Context(), store.PerfdataQuery{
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
	if !haveMetrics {
		var mErr error
		metrics, mErr = s.perfdataStore.ListPerfdataMetrics(r.Context(), host, svc)
		if mErr != nil {
			s.writeInternalError(w, r, "list perfdata metrics failed", mErr)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"metric":  metric,
		"metrics": nonNilSlice(metrics),
		"points":  nonNilSlice(pts),
	})
}

func parseOptionalIntQuery(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0
	}
	return n
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := parseOptionalIntQuery(q.Get("limit"))
	offset := parseOptionalIntQuery(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	filter := store.HistoryFilter{
		HostName:    q.Get("host"),
		ServiceDesc: q.Get("service"),
		Query:       q.Get("q"),
		Limit:       limit,
		Offset:      offset,
	}
	switch strings.ToLower(q.Get("type")) {
	case "notification", "notifications":
		items, err := s.historyStore.ListNotifications(r.Context(), filter)
		if err != nil {
			s.writeInternalError(w, r, "list notifications failed", err)
			return
		}
		writeJSON(w, http.StatusOK, nonNilSlice(items))
	case "audit":
		items, err := s.historyStore.ListAudit(r.Context(), filter)
		if err != nil {
			s.writeInternalError(w, r, "list audit log failed", err)
			return
		}
		writeJSON(w, http.StatusOK, nonNilSlice(items))
	default:
		items, err := s.historyStore.ListStateHistory(r.Context(), filter)
		if err != nil {
			s.writeInternalError(w, r, "list state history failed", err)
			return
		}
		writeJSON(w, http.StatusOK, nonNilSlice(items))
	}
}

func (s *Server) handleLivestatus(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query string `json:"query"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	res, err := ExecuteLivestatus(r.Context(), s.store, req.Query)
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
