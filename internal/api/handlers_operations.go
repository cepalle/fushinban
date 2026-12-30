// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"strings"
)

func (s *Server) handleListDowntimes(w http.ResponseWriter, r *http.Request) {
	if s.opStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	q := r.URL.Query()
	host := strings.TrimSpace(q.Get("host"))
	svc := strings.TrimSpace(q.Get("service"))
	activeOnly := q.Get("active") == "true" || q.Get("active") == "1"

	items, err := s.opStore.ListDowntimes(r.Context(), host, svc, activeOnly)
	if err != nil {
		s.writeInternalError(w, r, "list downtimes failed", err)
		return
	}
	items = downtimesInScope(scopeOf(r), items)
	items = redactDowntimesForRole(items, currentRole(r))
	writeJSON(w, http.StatusOK, nonNilSlice(items))
}

func (s *Server) handleListComments(w http.ResponseWriter, r *http.Request) {
	if s.opStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	q := r.URL.Query()
	host := strings.TrimSpace(q.Get("host"))
	svc := strings.TrimSpace(q.Get("service"))

	items, err := s.opStore.ListComments(r.Context(), host, svc)
	if err != nil {
		s.writeInternalError(w, r, "list comments failed", err)
		return
	}
	items = commentsInScope(scopeOf(r), items)
	items = redactCommentsForRole(items, currentRole(r))
	writeJSON(w, http.StatusOK, nonNilSlice(items))
}

func (s *Server) handleListAcknowledgements(w http.ResponseWriter, r *http.Request) {
	if s.opStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	q := r.URL.Query()
	host := strings.TrimSpace(q.Get("host"))
	svc := strings.TrimSpace(q.Get("service"))
	activeOnly := true
	if raw := strings.ToLower(strings.TrimSpace(q.Get("active"))); raw == "false" || raw == "0" {
		activeOnly = false
	}

	items, err := s.opStore.ListAcknowledgements(r.Context(), host, svc, activeOnly)
	if err != nil {
		s.writeInternalError(w, r, "list acknowledgements failed", err)
		return
	}
	items = acknowledgementsInScope(scopeOf(r), items)
	items = redactAcknowledgementsForRole(items, currentRole(r))
	writeJSON(w, http.StatusOK, nonNilSlice(items))
}
