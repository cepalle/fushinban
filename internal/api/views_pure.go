// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/cepalle/fushinban/internal/store"
)

const (
	statusBadRequest          = 400
	statusForbidden           = 403
	statusConflict            = 409
	statusUnprocessableEntity = 422
)

// viewPrincipal captures the authenticated caller's identity and resolved contact-group
// memberships once per HTTP request so saved-view RBAC decisions stay pure and O(1).
type viewPrincipal struct {
	Authenticated bool
	Username      string
	Role          string
	Contact       string
	Groups        map[string]bool
}

func (p viewPrincipal) inContactGroup(group string) bool {
	if p.Contact == "" {
		return false
	}
	group = strings.TrimSpace(group)
	if group == "" {
		return false
	}
	return p.Groups[group] || strings.EqualFold(p.Contact, group)
}

func (p viewPrincipal) inAnyContactGroup(groups []string) bool {
	if !p.Authenticated || p.Contact == "" || len(groups) == 0 {
		return false
	}
	for _, g := range groups {
		if p.inContactGroup(g) {
			return true
		}
	}
	return false
}

func (p viewPrincipal) inAllContactGroups(groups []string) bool {
	if !p.Authenticated || p.Contact == "" || len(groups) == 0 {
		return false
	}
	nonEmpty := 0
	for _, g := range groups {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		nonEmpty++
		if !p.inContactGroup(g) {
			return false
		}
	}
	return nonEmpty > 0
}

// canViewSavedView reports whether principal p may view v, checking ownership, admin role,
// share_scope ("private" | "groups" | "all"), and resolved contact-group memberships.
func canViewSavedView(p viewPrincipal, v store.SavedView) bool {
	if !p.Authenticated {
		return false
	}
	if isAdminRole(p.Role) || v.Owner == p.Username {
		return true
	}
	scope := normalizeShareScope(v.ShareScope, v.Shared)
	switch scope {
	case "all":
		return true
	case "groups":
		return p.inAnyContactGroup(v.ShareGroups)
	default:
		return false
	}
}

// canEditSavedView reports whether principal p may modify v's content/layout.
// Owners and admins may always edit; shared users may edit only when share_access == "edit".
func canEditSavedView(p viewPrincipal, v store.SavedView) bool {
	if !p.Authenticated {
		return false
	}
	if isAdminRole(p.Role) || v.Owner == p.Username {
		return true
	}
	if !canViewSavedView(p, v) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(v.ShareAccess), "edit")
}

// authorizeSavedViewSharing enforces sharing & team-default RBAC rules for principal p.
func authorizeSavedViewSharing(p viewPrincipal, shareScope string, shareGroups []string, defaultForTeam bool) (code, detail string) {
	if !p.Authenticated {
		return "forbidden", "authentication required"
	}
	if isAdminRole(p.Role) {
		return "", ""
	}
	if shareScope == "all" {
		return "forbidden", "admin role is required to share a view with all users"
	}
	if shareScope == "groups" && !p.inAllContactGroups(shareGroups) {
		return "forbidden", "you must belong to every target contact group to share a view with those groups"
	}
	if defaultForTeam && isViewerRole(p.Role) {
		return "forbidden", "operator or admin role is required to set default_for_team"
	}
	return "", ""
}

// filterSavedViews keeps views visible to p and matching optional kind/team filters.
func filterSavedViews(p viewPrincipal, views []store.SavedView, kind, team string) []store.SavedView {
	kind = strings.TrimSpace(kind)
	team = strings.TrimSpace(team)
	visible := make([]store.SavedView, 0, len(views))
	for _, v := range views {
		if !canViewSavedView(p, v) {
			continue
		}
		if kind != "" && v.Kind != kind {
			continue
		}
		if team != "" && !strings.EqualFold(v.Team, team) {
			continue
		}
		visible = append(visible, v)
	}
	return visible
}

// selectDefaultSavedView resolves the highest-priority default portal for principal p:
// group-specific team home (3) > personal owned default (2) > global default (1).
func selectDefaultSavedView(p viewPrincipal, views []store.SavedView) *store.SavedView {
	var best *store.SavedView
	bestScore := -1
	for i := range views {
		v := views[i]
		if !v.DefaultForTeam || !canViewSavedView(p, v) {
			continue
		}
		score := 1
		if v.ShareScope == "groups" && p.inAnyContactGroup(v.ShareGroups) {
			score = 3 // group-specific team home wins over generic global default
		} else if v.Owner == p.Username {
			score = 2
		}
		if score > bestScore {
			bestScore = score
			cp := v
			best = &cp
		}
	}
	return best
}

type savedViewCreateInput struct {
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

// normalizeSavedViewCreate validates, authorizes, and constructs a new SavedView.
func normalizeSavedViewCreate(req savedViewCreateInput, p viewPrincipal, id string) (store.SavedView, int, string, string) {
	name := strings.TrimSpace(req.Name)
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = "portal"
	}
	if name == "" || len(name) > 120 {
		return store.SavedView{}, statusBadRequest, "invalid_input", "name is required (1..120 chars)"
	}
	if !store.ValidateSavedViewKind(kind) {
		return store.SavedView{}, statusBadRequest, "invalid_input", "kind must be portal, list, events, or weather"
	}
	rawScope := strings.ToLower(strings.TrimSpace(req.ShareScope))
	if rawScope != "" && !store.ValidateShareScope(rawScope) {
		return store.SavedView{}, statusBadRequest, "invalid_input", "share_scope must be private, groups, or all"
	}
	shareScope := normalizeShareScope(rawScope, req.Shared)
	shareGroups := cleanStringList(req.ShareGroups)
	if shareScope == "groups" && len(shareGroups) == 0 {
		return store.SavedView{}, statusBadRequest, "invalid_input", "share_groups must contain at least one contact group when share_scope is groups"
	}
	if shareScope != "groups" {
		shareGroups = nil
	}
	rawAccess := strings.ToLower(strings.TrimSpace(req.ShareAccess))
	if rawAccess != "" && !store.ValidateShareAccess(rawAccess) {
		return store.SavedView{}, statusBadRequest, "invalid_input", "share_access must be view or edit"
	}
	shareAccess := normalizeShareAccess(rawAccess)

	if code, detail := authorizeSavedViewSharing(p, shareScope, shareGroups, req.DefaultForTeam); code != "" {
		return store.SavedView{}, statusForbidden, code, detail
	}
	return store.SavedView{
		ID:             id,
		Name:           name,
		Description:    strings.TrimSpace(req.Description),
		Kind:           kind,
		Owner:          p.Username,
		Team:           strings.TrimSpace(req.Team),
		Shared:         shareScope != "private",
		ShareScope:     shareScope,
		ShareGroups:    shareGroups,
		ShareAccess:    shareAccess,
		DefaultForTeam: req.DefaultForTeam,
		Filters:        normalizeJSONObject(req.Filters),
		Layout:         normalizeJSONObject(req.Layout),
	}, 0, "", ""
}

type savedViewUpdateInput struct {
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

// applySavedViewUpdate enforces edit/sharing RBAC and validates patch updates on existing.
func applySavedViewUpdate(existing store.SavedView, req savedViewUpdateInput, p viewPrincipal) (store.SavedView, int, string, string) {
	if !canEditSavedView(p, existing) {
		return store.SavedView{}, statusForbidden, "forbidden", "you do not have edit access to this view"
	}
	isOwnerOrAdmin := existing.Owner == p.Username || isAdminRole(p.Role)
	if !isOwnerOrAdmin && (req.Shared != nil || req.ShareScope != nil || req.ShareGroups != nil || req.ShareAccess != nil || req.DefaultForTeam != nil) {
		return store.SavedView{}, statusForbidden, "forbidden", "only the view owner or an admin may change sharing settings"
	}

	next := existing
	next.ShareGroups = slices.Clone(existing.ShareGroups)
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
			return store.SavedView{}, statusBadRequest, "invalid_input", "share_scope must be private, groups, or all"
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
		return store.SavedView{}, statusBadRequest, "invalid_input", "share_groups must contain at least one contact group when share_scope is groups"
	}
	if next.ShareScope != "groups" {
		next.ShareGroups = nil
	}
	if req.ShareAccess != nil {
		ac := strings.ToLower(strings.TrimSpace(*req.ShareAccess))
		if !store.ValidateShareAccess(ac) {
			return store.SavedView{}, statusBadRequest, "invalid_input", "share_access must be view or edit"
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
		return store.SavedView{}, statusBadRequest, "invalid_input", "invalid name or kind"
	}
	if req.Shared != nil || req.ShareScope != nil || req.ShareGroups != nil || req.DefaultForTeam != nil {
		if code, detail := authorizeSavedViewSharing(p, next.ShareScope, next.ShareGroups, next.DefaultForTeam); code != "" {
			return store.SavedView{}, statusForbidden, code, detail
		}
	}
	return next, 0, "", ""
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
