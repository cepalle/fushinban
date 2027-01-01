// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"strings"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/config"
)

// canDelegatedReadFile verifies by parsing the file contents (not by filename
// blocklist) that every object in the file belongs to the delegated user's scope
// and that the file contains no templates, macros, global settings, or secrets.
func canDelegatedReadFile(relPath, content string, scope *catalog.Scope) bool {
	if scope.Unrestricted() {
		return true
	}
	return config.CanDelegatedReadFile(relPath, content, scope.Contact(), scope.AllowsHost, scope.AllowsService, nil)
}

// validateDelegatedWrite checks whether a delegated contact editor is permitted to
// overwrite existingContent with newContent at relPath. hostExistsOutsideScope reports
// whether a host name already exists in live state outside scope (to block hijacking).
func validateDelegatedWrite(
	relPath, existingContent, newContent, contact string,
	scope *catalog.Scope,
	hostExistsOutsideScope func(string) bool,
) (status int, code, detail string) {
	if contact == "" {
		return 0, "", ""
	}
	// Existing file being overwritten must already be readable/owned by this contact!
	if existingContent != "" && !canDelegatedReadFile(relPath, existingContent, scope) {
		return statusForbidden, "delegation_scope_violation", "cannot overwrite a file containing objects outside your contact scope"
	}
	if err := config.CheckDelegatedRawContent(newContent, existingContent, contact, nil); err != nil {
		return statusForbidden, "delegation_scope_violation", err.Error()
	}
	// Also verify in-scope contact ownership on every declared block before sending to Arbiter.
	rc, err := config.ParseText(relPath, newContent)
	if err != nil {
		return statusUnprocessableEntity, "invalid_config", err.Error()
	}
	if rc != nil {
		for _, blk := range rc.Blocks {
			objType := strings.ToLower(strings.TrimSpace(blk.Type))
			hName := strings.TrimSpace(blk.Directives["host_name"].Value)
			hasSelf := containsCSVToken(blk.Directives["contacts"].Value, contact)
			switch objType {
			case "host":
				if hName == "" {
					return statusForbidden, "delegation_scope_violation", "delegated host must specify host_name"
				}
				if !hasSelf && !scope.AllowsHost(hName) {
					return statusForbidden, "delegation_scope_violation", "host is outside your contact scope"
				}
				// Prevent hijacking an existing host that belongs to another team.
				if hostExistsOutsideScope != nil && hostExistsOutsideScope(hName) {
					return statusForbidden, "delegation_scope_violation", "cannot redefine a host outside your contact scope"
				}
			case "service":
				if !scope.AllowsHost(hName) && hostExistsOutsideScope != nil && hostExistsOutsideScope(hName) {
					return statusForbidden, "delegation_scope_violation", "cannot add or edit a service on a host outside your contact scope"
				}
				if !hasSelf && !scope.AllowsHost(hName) {
					return statusForbidden, "delegation_scope_violation", "service is outside your contact scope"
				}
			}
		}
	}
	return 0, "", ""
}

func containsCSVToken(raw, want string) bool {
	for tok := range strings.SplitSeq(raw, ",") {
		if strings.EqualFold(strings.TrimSpace(tok), want) {
			return true
		}
	}
	return false
}
