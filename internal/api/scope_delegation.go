// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/store"
)

var errDelegationForbidden = errors.New("delegated config editing is not enabled for this user")

func (s *Server) userCanManageConfig(ctx context.Context, claims *Claims) bool {
	if claims == nil {
		return false
	}
	if isAdminRole(claims.Role) {
		return true
	}
	if s.authStore == nil || claims.Sub <= 0 {
		return claims.CanManageConfig && strings.TrimSpace(claims.ContactName) != ""
	}
	u, err := s.authStore.GetUserByID(ctx, claims.Sub)
	if err != nil || u == nil {
		return false
	}
	return u.CanManageConfig && strings.TrimSpace(u.ContactName) != ""
}

// delegatedContact returns the non-empty contact name when the caller is a
// non-admin delegated editor, or "" for administrators.
func delegatedContact(r *http.Request) string {
	claims := currentClaims(r)
	if claims == nil || isAdminRole(claims.Role) {
		return ""
	}
	return strings.TrimSpace(scopeOf(r).Contact())
}

// canDelegatedReadFile verifies by parsing the file contents (not by filename
// blocklist) that every object in the file belongs to the delegated user's scope
// and that the file contains no templates, macros, global settings, or secrets.
func canDelegatedReadFile(relPath, content string, scope *catalog.Scope) bool {
	if scope.Unrestricted() {
		return true
	}
	return config.CanDelegatedReadFile(relPath, content, scope.Contact(), scope.AllowsHost, scope.AllowsService, nil)
}

// requireConfigEditor allows admins unconditionally, and allows users with
// can_manage_config=true and a linked contact_name to manage config files
// strictly within their contact scope.
func (s *Server) requireConfigEditor(next http.HandlerFunc) http.HandlerFunc {
	return s.scoped(func(w http.ResponseWriter, r *http.Request) {
		claims := currentClaims(r)
		if !s.userCanManageConfig(r.Context(), claims) {
			writeProblemReq(w, r, http.StatusForbidden, "forbidden", errDelegationForbidden.Error())
			return
		}
		next(w, r)
	})
}

// checkDelegatedWrite performs immediate API-layer validation before forwarding
// DelegatedContact to the Arbiter (which also enforces the full compiled
// before/after semantic diff in config.CheckDelegatedChange).
func (s *Server) checkDelegatedWrite(w http.ResponseWriter, r *http.Request, relPath, existingContent, newContent string) bool {
	contact := delegatedContact(r)
	if contact == "" {
		return true
	}
	scope := scopeOf(r)
	// Existing file being overwritten must already be readable/owned by this contact!
	if existingContent != "" && !canDelegatedReadFile(relPath, existingContent, scope) {
		writeProblemReq(w, r, http.StatusForbidden, "delegation_scope_violation", "cannot overwrite a file containing objects outside your contact scope")
		return false
	}
	if err := config.CheckDelegatedRawContent(newContent, existingContent, contact, nil); err != nil {
		writeProblemReq(w, r, http.StatusForbidden, "delegation_scope_violation", err.Error())
		return false
	}
	// Also verify in-scope contact ownership on every declared block before sending to Arbiter.
	rc, err := config.ParseText(relPath, newContent)
	if err != nil {
		writeProblemReq(w, r, http.StatusUnprocessableEntity, "invalid_config", err.Error())
		return false
	}
	if rc != nil {
		for _, blk := range rc.Blocks {
			objType := strings.ToLower(strings.TrimSpace(blk.Type))
			hName := strings.TrimSpace(blk.Directives["host_name"].Value)
			hasSelf := containsCSVToken(blk.Directives["contacts"].Value, contact)
			switch objType {
			case "host":
				if hName == "" {
					writeProblemReq(w, r, http.StatusForbidden, "delegation_scope_violation", "delegated host must specify host_name")
					return false
				}
				if !hasSelf && !scope.AllowsHost(hName) {
					writeProblemReq(w, r, http.StatusForbidden, "delegation_scope_violation", "host is outside your contact scope")
					return false
				}
				// Prevent hijacking an existing host that belongs to another team.
				if s.hostExistsOutsideScope(r.Context(), hName, scope) {
					writeProblemReq(w, r, http.StatusForbidden, "delegation_scope_violation", "cannot redefine a host outside your contact scope")
					return false
				}
			case "service":
				if !scope.AllowsHost(hName) && s.hostExistsOutsideScope(r.Context(), hName, scope) {
					writeProblemReq(w, r, http.StatusForbidden, "delegation_scope_violation", "cannot add or edit a service on a host outside your contact scope")
					return false
				}
				if !hasSelf && !scope.AllowsHost(hName) {
					writeProblemReq(w, r, http.StatusForbidden, "delegation_scope_violation", "service is outside your contact scope")
					return false
				}
			}
		}
	}
	return true
}

func (s *Server) hostExistsOutsideScope(ctx context.Context, hostName string, scope *catalog.Scope) bool {
	if scope.AllowsHost(hostName) {
		return false
	}
	if s.stateStore != nil {
		if h, err := s.stateStore.GetHost(ctx, hostName); err == nil && h != nil {
			return true
		}
	}
	return false
}

func containsCSVToken(raw, want string) bool {
	for tok := range strings.SplitSeq(raw, ",") {
		if strings.EqualFold(strings.TrimSpace(tok), want) {
			return true
		}
	}
	return false
}

func (s *Server) setUserDelegation(ctx context.Context, id int64, allowed bool) (*store.User, error) {
	ds, ok := s.authStore.(store.UserDelegationStore)
	if !ok {
		return nil, errors.New("user delegation is not supported by auth store")
	}
	return ds.SetUserCanManageConfig(ctx, id, allowed)
}
