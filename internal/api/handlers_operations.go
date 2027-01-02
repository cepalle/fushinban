// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"strings"

	"github.com/cepalle/fushinban/internal/store"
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
	scope := scopeOf(r)

	items, err := s.opStore.ListDowntimesFiltered(r.Context(), store.DowntimeFilter{
		HostName:        host,
		ServiceDesc:     svc,
		ActiveOnly:      activeOnly,
		AllowedHosts:    scope.Hosts(),
		AllowedServices: scope.Services(),
	})
	if err != nil {
		s.writeInternalError(w, r, "list downtimes failed", err)
		return
	}
	items = downtimesInScope(scope, items)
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
	scope := scopeOf(r)

	items, err := s.opStore.ListCommentsFiltered(r.Context(), store.CommentFilter{
		HostName:        host,
		ServiceDesc:     svc,
		AllowedHosts:    scope.Hosts(),
		AllowedServices: scope.Services(),
	})
	if err != nil {
		s.writeInternalError(w, r, "list comments failed", err)
		return
	}
	items = commentsInScope(scope, items)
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
	scope := scopeOf(r)

	items, err := s.opStore.ListAcknowledgementsFiltered(r.Context(), store.AckFilter{
		HostName:        host,
		ServiceDesc:     svc,
		ActiveOnly:      activeOnly,
		AllowedHosts:    scope.Hosts(),
		AllowedServices: scope.Services(),
	})
	if err != nil {
		s.writeInternalError(w, r, "list acknowledgements failed", err)
		return
	}
	items = acknowledgementsInScope(scope, items)
	items = redactAcknowledgementsForRole(items, currentRole(r))
	writeJSON(w, http.StatusOK, nonNilSlice(items))
}
