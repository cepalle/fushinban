// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"uuid"

	"github.com/cepalle/fushinban/internal/store"
)

// resolveViewPrincipal resolves the caller's contact identity and contact-group
// memberships once per HTTP request to avoid N+1 store/snapshot lookups when
// authorizing lists of saved views.
func (s *Server) resolveViewPrincipal(ctx context.Context, claims *Claims) viewPrincipal {
	if claims == nil {
		return viewPrincipal{}
	}
	p := viewPrincipal{
		Authenticated: true,
		Username:      claims.Username,
		Role:          claims.Role,
	}
	if s.config == nil {
		return p
	}
	contact, err := s.contactOf(ctx, claims)
	if err != nil || contact == "" {
		return p
	}
	snap, err := s.getConfigSnapshot(ctx)
	if err != nil || snap == nil || snap.catalog == nil {
		return p
	}
	p.Contact = contact
	groups := make(map[string]bool)
	if ct, ok := snap.catalog.Contact(contact); ok && ct.Name == contact {
		for _, g := range ct.ContactGroups {
			if g != "" {
				groups[g] = true
			}
		}
	}
	for _, cg := range snap.catalog.ContactGroups() {
		if snap.catalog.InGroup(contact, cg.Name) {
			groups[cg.Name] = true
		}
	}
	if len(groups) > 0 {
		p.Groups = groups
	}
	return p
}

func (s *Server) handleListSavedViews(w http.ResponseWriter, r *http.Request) {
	sv := s.savedViewStore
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
	principal := s.resolveViewPrincipal(r.Context(), claims)
	visible := filterSavedViews(principal, views, r.URL.Query().Get("kind"), r.URL.Query().Get("team"))
	writeJSON(w, http.StatusOK, nonNilSlice(visible))
}

// handleDefaultSavedView resolves the preferred default team/user portal for the logged-in user.
func (s *Server) handleDefaultSavedView(w http.ResponseWriter, r *http.Request) {
	sv := s.savedViewStore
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
	principal := s.resolveViewPrincipal(r.Context(), claims)
	best := selectDefaultSavedView(principal, views)
	writeJSON(w, http.StatusOK, map[string]any{"view": best})
}

func (s *Server) handleGetSavedView(w http.ResponseWriter, r *http.Request) {
	sv := s.savedViewStore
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
	principal := s.resolveViewPrincipal(r.Context(), currentClaims(r))
	if !canViewSavedView(principal, *v) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "you do not have access to this view")
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleCreateSavedView(w http.ResponseWriter, r *http.Request) {
	sv := s.savedViewStore
	if sv == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "saved views store is not available")
		return
	}
	var req savedViewCreateInput
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	claims := currentClaims(r)
	principal := s.resolveViewPrincipal(r.Context(), claims)
	view, status, code, detail := normalizeSavedViewCreate(req, principal, "view-"+uuid.New().String())
	if status != 0 {
		writeProblemReq(w, r, status, code, detail)
		return
	}
	saved, err := sv.SaveSavedView(r.Context(), view)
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
	sv := s.savedViewStore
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
	principal := s.resolveViewPrincipal(r.Context(), claims)
	if !canEditSavedView(principal, *existing) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "you do not have edit access to this view")
		return
	}
	var req savedViewUpdateInput
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	next, status, code, detail := applySavedViewUpdate(*existing, req, principal)
	if status != 0 {
		writeProblemReq(w, r, status, code, detail)
		return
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
	sv := s.savedViewStore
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
