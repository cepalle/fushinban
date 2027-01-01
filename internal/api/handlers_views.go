// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"uuid"

	"github.com/cepalle/fushinban/internal/store"
)

func (s *Server) savedViewStore() store.SavedViewStore {
	if sv, ok := any(s.store).(store.SavedViewStore); ok {
		return sv
	}
	return nil
}

// canViewSavedView reports whether the authenticated caller may view v,
// checking ownership, admin role, share_scope ("private" | "groups" | "all"),
// and contact-group membership via the compiled config catalog.
func (s *Server) canViewSavedView(ctx context.Context, claims *Claims, v store.SavedView) bool {
	if claims == nil {
		return false
	}
	if isAdminRole(claims.Role) || v.Owner == claims.Username {
		return true
	}
	scope := normalizeShareScope(v.ShareScope, v.Shared)
	switch scope {
	case "all":
		return true
	case "groups":
		return s.userInAnyContactGroup(ctx, claims, v.ShareGroups)
	default:
		return false
	}
}

// canEditSavedView reports whether the caller may modify v's content/layout.
// Owners and admins may always edit; shared users may edit only when share_access == "edit".
func (s *Server) canEditSavedView(ctx context.Context, claims *Claims, v store.SavedView) bool {
	if claims == nil {
		return false
	}
	if isAdminRole(claims.Role) || v.Owner == claims.Username {
		return true
	}
	if !s.canViewSavedView(ctx, claims, v) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(v.ShareAccess), "edit")
}

func (s *Server) userInAnyContactGroup(ctx context.Context, claims *Claims, groups []string) bool {
	if claims == nil || len(groups) == 0 {
		return false
	}
	contact, err := s.contactOf(ctx, claims)
	if err != nil || contact == "" {
		return false
	}
	snap, err := s.getConfigSnapshot(ctx)
	if err != nil || snap == nil || snap.catalog == nil {
		return false
	}
	for _, g := range groups {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		if snap.catalog.InGroup(contact, g) || strings.EqualFold(contact, g) {
			return true
		}
	}
	return false
}

func (s *Server) userInAllContactGroups(ctx context.Context, claims *Claims, groups []string) bool {
	if claims == nil || len(groups) == 0 {
		return false
	}
	contact, err := s.contactOf(ctx, claims)
	if err != nil || contact == "" {
		return false
	}
	snap, err := s.getConfigSnapshot(ctx)
	if err != nil || snap == nil || snap.catalog == nil {
		return false
	}
	for _, g := range groups {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		if !snap.catalog.InGroup(contact, g) && !strings.EqualFold(contact, g) {
			return false
		}
	}
	return true
}

func (s *Server) authorizeSavedViewSharing(ctx context.Context, claims *Claims, shareScope string, shareGroups []string, defaultForTeam bool) (code, detail string) {
	if claims == nil {
		return "forbidden", "authentication required"
	}
	if isAdminRole(claims.Role) {
		return "", ""
	}
	if shareScope == "all" {
		return "forbidden", "admin role is required to share a view with all users"
	}
	if shareScope == "groups" && !s.userInAllContactGroups(ctx, claims, shareGroups) {
		return "forbidden", "you must belong to every target contact group to share a view with those groups"
	}
	if defaultForTeam && isViewerRole(claims.Role) {
		return "forbidden", "operator or admin role is required to set default_for_team"
	}
	return "", ""
}

func normalizeShareScope(scope string, shared bool) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "private", "groups", "all":
		return strings.ToLower(strings.TrimSpace(scope))
	default:
		if shared {
			return "all"
		}
		return "private"
	}
}

func normalizeShareAccess(access string) string {
	if strings.EqualFold(strings.TrimSpace(access), "edit") {
		return "edit"
	}
	return "view"
}

func cleanStringList(in []string) []string {
	var out []string
	seen := make(map[string]struct{}, len(in))
	for _, item := range in {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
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
	visible := make([]store.SavedView, 0, len(views))
	for _, v := range views {
		if !s.canViewSavedView(r.Context(), claims, v) {
			continue
		}
		visible = append(visible, v)
	}
	if kind := strings.TrimSpace(r.URL.Query().Get("kind")); kind != "" {
		visible = slices.DeleteFunc(visible, func(v store.SavedView) bool { return v.Kind != kind })
	}
	if team := strings.TrimSpace(r.URL.Query().Get("team")); team != "" {
		visible = slices.DeleteFunc(visible, func(v store.SavedView) bool { return !strings.EqualFold(v.Team, team) })
	}
	writeJSON(w, http.StatusOK, nonNilSlice(visible))
}

// handleDefaultSavedView resolves the preferred default team/user portal for the logged-in user.
func (s *Server) handleDefaultSavedView(w http.ResponseWriter, r *http.Request) {
	sv := s.savedViewStore()
	if sv == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "saved views store is not available")
		return
	}
	claims := currentClaims(r)
	views, err := sv.ListSavedViews(r.Context(), claims.Username, true)
	if err != nil {
		s.writeInternalError(w, r, "list saved views failed", err)
		return
	}
	var best *store.SavedView
	bestScore := -1
	for i := range views {
		v := views[i]
		if !v.DefaultForTeam || !s.canViewSavedView(r.Context(), claims, v) {
			continue
		}
		score := 1
		if v.ShareScope == "groups" && s.userInAnyContactGroup(r.Context(), claims, v.ShareGroups) {
			score = 3 // group-specific team home wins over generic global default
		} else if v.Owner == claims.Username {
			score = 2
		}
		if score > bestScore {
			bestScore = score
			cp := v
			best = &cp
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"view": best})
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
	if !s.canViewSavedView(r.Context(), claims, *v) {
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
		Name           string          `json:"name"`
		Description    string          `json:"description"`
		Kind           string          `json:"kind"`
		Team           string          `json:"team"`
		Shared         bool            `json:"shared"`
		ShareScope     string          `json:"share_scope"`
		ShareGroups    []string        `json:"share_groups"`
		ShareAccess    string          `json:"share_access"`
		DefaultForTeam bool            `json:"default_for_team"`
		Filters        json.RawMessage `json:"filters"`
		Layout         json.RawMessage `json:"layout"`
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
	rawScope := strings.ToLower(strings.TrimSpace(req.ShareScope))
	if rawScope != "" && !store.ValidateShareScope(rawScope) {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "share_scope must be private, groups, or all")
		return
	}
	shareScope := normalizeShareScope(rawScope, req.Shared)
	shareGroups := cleanStringList(req.ShareGroups)
	if shareScope == "groups" && len(shareGroups) == 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "share_groups must contain at least one contact group when share_scope is groups")
		return
	}
	if shareScope != "groups" {
		shareGroups = nil
	}
	rawAccess := strings.ToLower(strings.TrimSpace(req.ShareAccess))
	if rawAccess != "" && !store.ValidateShareAccess(rawAccess) {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "share_access must be view or edit")
		return
	}
	shareAccess := normalizeShareAccess(rawAccess)

	claims := currentClaims(r)
	if code, detail := s.authorizeSavedViewSharing(r.Context(), claims, shareScope, shareGroups, req.DefaultForTeam); code != "" {
		writeProblemReq(w, r, http.StatusForbidden, code, detail)
		return
	}
	saved, err := sv.SaveSavedView(r.Context(), store.SavedView{
		ID:             "view-" + uuid.New().String(),
		Name:           req.Name,
		Description:    strings.TrimSpace(req.Description),
		Kind:           req.Kind,
		Owner:          claims.Username,
		Team:           strings.TrimSpace(req.Team),
		Shared:         shareScope != "private",
		ShareScope:     shareScope,
		ShareGroups:    shareGroups,
		ShareAccess:    shareAccess,
		DefaultForTeam: req.DefaultForTeam,
		Filters:        normalizeJSONObject(req.Filters),
		Layout:         normalizeJSONObject(req.Layout),
	})
	if err != nil {
		s.writeInternalError(w, r, "create saved view failed", err)
		return
	}
	s.audit(r.Context(), claims.Username, "CREATE_SAVED_VIEW", saved.ID, mustJSON(map[string]any{
		"name": saved.Name, "kind": saved.Kind, "share_scope": saved.ShareScope, "share_access": saved.ShareAccess, "team": saved.Team,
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
	if !s.canEditSavedView(r.Context(), claims, *existing) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "you do not have edit access to this view")
		return
	}
	isOwnerOrAdmin := existing.Owner == claims.Username || isAdminRole(claims.Role)

	var req struct {
		Name           *string          `json:"name"`
		Description    *string          `json:"description"`
		Kind           *string          `json:"kind"`
		Team           *string          `json:"team"`
		Shared         *bool            `json:"shared"`
		ShareScope     *string          `json:"share_scope"`
		ShareGroups    *[]string        `json:"share_groups"`
		ShareAccess    *string          `json:"share_access"`
		DefaultForTeam *bool            `json:"default_for_team"`
		Filters        *json.RawMessage `json:"filters"`
		Layout         *json.RawMessage `json:"layout"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	if !isOwnerOrAdmin && (req.Shared != nil || req.ShareScope != nil || req.ShareGroups != nil || req.ShareAccess != nil || req.DefaultForTeam != nil) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "only the view owner or an admin may change sharing settings")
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
	if req.ShareScope != nil {
		sc := strings.ToLower(strings.TrimSpace(*req.ShareScope))
		if !store.ValidateShareScope(sc) {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "share_scope must be private, groups, or all")
			return
		}
		next.ShareScope = sc
		next.Shared = sc != "private"
	} else if req.Shared != nil {
		next.Shared = *req.Shared
		next.ShareScope = normalizeShareScope("", *req.Shared)
	}
	if req.ShareGroups != nil {
		next.ShareGroups = cleanStringList(*req.ShareGroups)
	}
	if next.ShareScope == "groups" && len(next.ShareGroups) == 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "share_groups must contain at least one contact group when share_scope is groups")
		return
	}
	if next.ShareScope != "groups" {
		next.ShareGroups = nil
	}
	if req.ShareAccess != nil {
		ac := strings.ToLower(strings.TrimSpace(*req.ShareAccess))
		if !store.ValidateShareAccess(ac) {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "share_access must be view or edit")
			return
		}
		next.ShareAccess = ac
	}
	if req.DefaultForTeam != nil {
		next.DefaultForTeam = *req.DefaultForTeam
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
	if req.Shared != nil || req.ShareScope != nil || req.ShareGroups != nil || req.DefaultForTeam != nil {
		if code, detail := s.authorizeSavedViewSharing(r.Context(), claims, next.ShareScope, next.ShareGroups, next.DefaultForTeam); code != "" {
			writeProblemReq(w, r, http.StatusForbidden, code, detail)
			return
		}
	}
	saved, err := sv.SaveSavedView(r.Context(), next)
	if err != nil {
		s.writeInternalError(w, r, "update saved view failed", err)
		return
	}
	s.audit(r.Context(), claims.Username, "UPDATE_SAVED_VIEW", saved.ID, mustJSON(map[string]any{
		"name": saved.Name, "kind": saved.Kind, "share_scope": saved.ShareScope, "share_access": saved.ShareAccess,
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
