// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/livestatus"
	"github.com/cepalle/shinken-go/internal/store"
)

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	ov, err := s.store.GetOverview(r.Context())
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleListHosts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	hosts, err := s.store.ListHosts(r.Context(), store.HostFilter{
		State:     q.Get("state"),
		Realm:     q.Get("realm"),
		HostGroup: q.Get("hostgroup"),
		Problem:   q.Get("problem") == "true" || q.Get("problem") == "1",
		Unhandled: q.Get("unhandled") == "true" || q.Get("unhandled") == "1",
		Query:     q.Get("q"),
		Sort:      q.Get("sort"),
	})
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	if hosts == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, hosts)
}

func (s *Server) handleGetHost(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	host, err := s.store.GetHost(r.Context(), name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, http.StatusNotFound, "host not found")
			return
		}
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	services, _ := s.store.ListServices(r.Context(), store.ServiceFilter{HostName: name})
	downtimes, _ := s.store.ListDowntimes(r.Context(), name, "", false)
	acks, _ := s.store.ListAcknowledgements(r.Context(), name, "", true)
	comments, _ := s.store.ListComments(r.Context(), name, "")
	history, _ := s.store.ListStateHistory(r.Context(), store.HistoryFilter{HostName: name, Limit: 30})
	metrics, _ := s.store.ListPerfdataMetrics(r.Context(), name, "")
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
	svcs, err := s.store.ListServices(r.Context(), store.ServiceFilter{
		State:        q.Get("state"),
		HostName:     q.Get("host"),
		Realm:        q.Get("realm"),
		ServiceGroup: q.Get("servicegroup"),
		BPOnly:       q.Get("bp_only") == "true" || q.Get("bp_only") == "1",
		Problem:      q.Get("problem") == "true" || q.Get("problem") == "1",
		Unhandled:    q.Get("unhandled") == "true" || q.Get("unhandled") == "1",
		Query:        q.Get("q"),
		Sort:         q.Get("sort"),
	})
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	if svcs == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, svcs)
}

func (s *Server) handleGetService(w http.ResponseWriter, r *http.Request) {
	hostName := r.PathValue("host")
	desc := r.PathValue("service")
	svc, err := s.store.GetService(r.Context(), hostName, desc)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, http.StatusNotFound, "service not found")
			return
		}
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	downtimes, _ := s.store.ListDowntimes(r.Context(), hostName, desc, false)
	acks, _ := s.store.ListAcknowledgements(r.Context(), hostName, desc, true)
	comments, _ := s.store.ListComments(r.Context(), hostName, desc)
	history, _ := s.store.ListStateHistory(r.Context(), store.HistoryFilter{HostName: hostName, ServiceDesc: desc, Limit: 30})
	metrics, _ := s.store.ListPerfdataMetrics(r.Context(), hostName, desc)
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
	probs, err := s.store.ListRootProblems(r.Context())
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, nonNilSlice(probs))
}

func (s *Server) handlePerfdata(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	host := q.Get("host")
	svc := q.Get("service")
	metric := q.Get("metric")
	if host == "" {
		writeProblem(w, http.StatusBadRequest, "host parameter required")
		return
	}
	if metric == "" {
		metrics, err := s.store.ListPerfdataMetrics(r.Context(), host, svc)
		if err != nil {
			writeProblem(w, http.StatusInternalServerError, err.Error())
			return
		}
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
		} else if d, errD := time.ParseDuration(v); errD == nil {
			from = to.Add(-d)
		}
	}
	maxPts, _ := strconv.Atoi(q.Get("points"))
	pts, err := s.store.QueryPerfdata(r.Context(), store.PerfdataQuery{
		HostName:    host,
		ServiceDesc: svc,
		Metric:      metric,
		From:        from,
		To:          to,
		MaxPoints:   maxPts,
	})
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	metrics, _ := s.store.ListPerfdataMetrics(r.Context(), host, svc)
	writeJSON(w, http.StatusOK, map[string]any{
		"metric":  metric,
		"metrics": nonNilSlice(metrics),
		"points":  nonNilSlice(pts),
	})
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	filter := store.HistoryFilter{
		HostName:    q.Get("host"),
		ServiceDesc: q.Get("service"),
		Query:       q.Get("q"),
		Limit:       limit,
		Offset:      offset,
	}
	switch strings.ToLower(q.Get("type")) {
	case "notification", "notifications":
		items, err := s.store.ListNotifications(r.Context(), filter)
		if err != nil {
			writeProblem(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, nonNilSlice(items))
	case "audit":
		items, err := s.store.ListAudit(r.Context(), filter)
		if err != nil {
			writeProblem(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, nonNilSlice(items))
	default:
		items, err := s.store.ListStateHistory(r.Context(), filter)
		if err != nil {
			writeProblem(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, nonNilSlice(items))
	}
}

func (s *Server) handleLivestatus(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query string `json:"query"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := ExecuteLivestatus(r.Context(), s.store, req.Query)
	if err != nil {
		status := livestatus.StatusCode(err)
		if status < 400 || status >= 600 {
			status = http.StatusBadRequest
		}
		writeProblem(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
