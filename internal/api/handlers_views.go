// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"uuid"

	"github.com/cepalle/shinken-go/internal/store"
)

func (s *Server) savedViewStore() store.SavedViewStore {
	if sv, ok := any(s.store).(store.SavedViewStore); ok {
		return sv
	}
	return nil
}

func (s *Server) handleListSavedViews(w http.ResponseWriter, r *http.Request) {
	sv := s.savedViewStore()
	if sv == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "saved views store is not available")
		return
	}
	claims := currentClaims(r)
	ownerFilter := claims.Username
	if isAdminRole(claims.Role) && queryFlag(r, "all") {
		ownerFilter = ""
	}
	views, err := sv.ListSavedViews(r.Context(), ownerFilter, true)
	if err != nil {
		s.writeInternalError(w, r, "list saved views failed", err)
		return
	}
	if kind := strings.TrimSpace(r.URL.Query().Get("kind")); kind != "" {
		views = slices.DeleteFunc(views, func(v store.SavedView) bool { return v.Kind != kind })
	}
	if team := strings.TrimSpace(r.URL.Query().Get("team")); team != "" {
		views = slices.DeleteFunc(views, func(v store.SavedView) bool { return !strings.EqualFold(v.Team, team) })
	}
	writeJSON(w, http.StatusOK, nonNilSlice(views))
}

func (s *Server) handleGetSavedView(w http.ResponseWriter, r *http.Request) {
	sv := s.savedViewStore()
	if sv == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "saved views store is not available")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	v, err := sv.GetSavedView(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "saved view not found")
			return
		}
		s.writeInternalError(w, r, "get saved view failed", err)
		return
	}
	claims := currentClaims(r)
	if !v.Shared && v.Owner != claims.Username && !isAdminRole(claims.Role) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "you do not have access to this view")
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleCreateSavedView(w http.ResponseWriter, r *http.Request) {
	sv := s.savedViewStore()
	if sv == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "saved views store is not available")
		return
	}
	var req struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Kind        string          `json:"kind"`
		Team        string          `json:"team"`
		Shared      bool            `json:"shared"`
		Filters     json.RawMessage `json:"filters"`
		Layout      json.RawMessage `json:"layout"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Kind = strings.ToLower(strings.TrimSpace(req.Kind))
	if req.Kind == "" {
		req.Kind = "portal"
	}
	if req.Name == "" || len(req.Name) > 120 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "name is required (1..120 chars)")
		return
	}
	if !store.ValidateSavedViewKind(req.Kind) {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "kind must be portal, list, events, or weather")
		return
	}
	claims := currentClaims(r)
	saved, err := sv.SaveSavedView(r.Context(), store.SavedView{
		ID:          "view-" + uuid.New().String(),
		Name:        req.Name,
		Description: strings.TrimSpace(req.Description),
		Kind:        req.Kind,
		Owner:       claims.Username,
		Team:        strings.TrimSpace(req.Team),
		Shared:      req.Shared,
		Filters:     normalizeJSONObject(req.Filters),
		Layout:      normalizeJSONObject(req.Layout),
	})
	if err != nil {
		s.writeInternalError(w, r, "create saved view failed", err)
		return
	}
	s.audit(r.Context(), claims.Username, "CREATE_SAVED_VIEW", saved.ID, mustJSON(map[string]any{
		"name": saved.Name, "kind": saved.Kind, "shared": saved.Shared, "team": saved.Team,
	}))
	writeJSON(w, http.StatusCreated, saved)
}

func (s *Server) handleUpdateSavedView(w http.ResponseWriter, r *http.Request) {
	sv := s.savedViewStore()
	if sv == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "saved views store is not available")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	existing, err := sv.GetSavedView(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "saved view not found")
			return
		}
		s.writeInternalError(w, r, "get saved view failed", err)
		return
	}
	claims := currentClaims(r)
	if existing.Owner != claims.Username && !isAdminRole(claims.Role) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "only the view owner or an admin may edit this view")
		return
	}
	var req struct {
		Name        *string          `json:"name"`
		Description *string          `json:"description"`
		Kind        *string          `json:"kind"`
		Team        *string          `json:"team"`
		Shared      *bool            `json:"shared"`
		Filters     *json.RawMessage `json:"filters"`
		Layout      *json.RawMessage `json:"layout"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	next := *existing
	if req.Name != nil {
		next.Name = strings.TrimSpace(*req.Name)
	}
	if req.Description != nil {
		next.Description = strings.TrimSpace(*req.Description)
	}
	if req.Kind != nil {
		next.Kind = strings.ToLower(strings.TrimSpace(*req.Kind))
	}
	if req.Team != nil {
		next.Team = strings.TrimSpace(*req.Team)
	}
	if req.Shared != nil {
		next.Shared = *req.Shared
	}
	if req.Filters != nil {
		next.Filters = normalizeJSONObject(*req.Filters)
	}
	if req.Layout != nil {
		next.Layout = normalizeJSONObject(*req.Layout)
	}
	if next.Name == "" || !store.ValidateSavedViewKind(next.Kind) {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "invalid name or kind")
		return
	}
	saved, err := sv.SaveSavedView(r.Context(), next)
	if err != nil {
		s.writeInternalError(w, r, "update saved view failed", err)
		return
	}
	s.audit(r.Context(), claims.Username, "UPDATE_SAVED_VIEW", saved.ID, mustJSON(map[string]any{
		"name": saved.Name, "kind": saved.Kind, "shared": saved.Shared,
	}))
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleDeleteSavedView(w http.ResponseWriter, r *http.Request) {
	sv := s.savedViewStore()
	if sv == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "saved views store is not available")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	existing, err := sv.GetSavedView(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "saved view not found")
			return
		}
		s.writeInternalError(w, r, "get saved view failed", err)
		return
	}
	claims := currentClaims(r)
	if existing.Owner != claims.Username && !isAdminRole(claims.Role) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "only the view owner or an admin may delete this view")
		return
	}
	if err := sv.DeleteSavedView(r.Context(), id); err != nil {
		s.writeInternalError(w, r, "delete saved view failed", err)
		return
	}
	s.audit(r.Context(), claims.Username, "DELETE_SAVED_VIEW", id, mustJSON(map[string]any{"name": existing.Name}))
	w.WriteHeader(http.StatusNoContent)
}

func normalizeJSONObject(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return json.RawMessage(`{}`)
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return b
}
