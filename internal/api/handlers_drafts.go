// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"uuid"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
)

func (s *Server) configDraftStore() store.ConfigDraftStore {
	if ds, ok := any(s.store).(store.ConfigDraftStore); ok {
		return ds
	}
	return nil
}

func (s *Server) loadAllConfigFileContents(ctx context.Context, cf ConfigFileBroker) (map[string]string, map[string]string, error) {
	entries, err := cf.ListConfigFiles(ctx)
	if err != nil {
		return nil, nil, err
	}
	contents := make(map[string]string, len(entries))
	shas := make(map[string]string, len(entries))
	for _, f := range entries {
		entry, getErr := cf.GetConfigFile(ctx, f.Path)
		if getErr != nil || entry == nil {
			continue
		}
		contents[f.Path] = entry.Content
		shas[f.Path] = entry.SHA256
	}
	return contents, shas, nil
}

type formFieldSchema struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Kind        string   `json:"kind"` // text | number | select | csv | template
	Required    bool     `json:"required,omitempty"`
	Placeholder string   `json:"placeholder,omitempty"`
	Help        string   `json:"help,omitempty"`
	Options     []string `json:"options,omitempty"`
}

func (s *Server) handleConfigObjectSchema(w http.ResponseWriter, r *http.Request) {
	cf := s.configFileClient()
	scope := scopeOf(r)
	delegated := delegatedContact(r)
	var hostTemplates, svcTemplates, contactTemplates, timePeriods, contacts, contactGroups, realms []string

	if cf != nil {
		if files, _, err := s.loadAllConfigFileContents(r.Context(), cf); err == nil {
			if raw, pErr := config.ParseFiles(files); pErr == nil {
				if delegated == "" {
					hostTemplates = config.ListTemplates(raw, "host")
					svcTemplates = config.ListTemplates(raw, "service")
					contactTemplates = config.ListTemplates(raw, "contact")
				} else {
					hostTemplates = scopedTemplatesForDelegated(raw, files, "host", scope)
					svcTemplates = scopedTemplatesForDelegated(raw, files, "service", scope)
				}
			}
		}
	}
	if snap, err := s.getConfigSnapshot(r.Context()); err == nil && snap != nil && snap.catalog != nil {
		for _, tp := range snap.catalog.TimePeriods() {
			timePeriods = append(timePeriods, tp.Name)
		}
		for _, c := range snap.catalog.Contacts() {
			if delegated != "" && !isSelf(scope, c.Name) {
				continue
			}
			contacts = append(contacts, c.Name)
		}
		for _, cg := range snap.catalog.ContactGroups() {
			if delegated != "" && !snap.catalog.InGroup(scope.Contact(), cg.Name) {
				continue
			}
			contactGroups = append(contactGroups, cg.Name)
		}
	}

	schemas := map[string][]formFieldSchema{
		"host": {
			{Key: "host_name", Label: "Host Name", Kind: "text", Required: true, Placeholder: "web-03"},
			{Key: "alias", Label: "Alias", Kind: "text", Placeholder: "Web Frontend 03"},
			{Key: "address", Label: "Address / FQDN", Kind: "text", Required: true, Placeholder: "10.0.1.20"},
			{Key: "use", Label: "Templates (use)", Kind: "template", Placeholder: "linux-base"},
			{Key: "hostgroups", Label: "Host Groups", Kind: "csv", Placeholder: "web-servers,prod"},
			{Key: "realm", Label: "Realm / Site", Kind: "text", Placeholder: "eu-west"},
			{Key: "contacts", Label: "Contacts", Kind: "csv", Placeholder: "web-lead"},
			{Key: "contact_groups", Label: "Contact Groups", Kind: "csv", Placeholder: "team-web"},
			{Key: "check_command", Label: "Check Command", Kind: "text", Placeholder: "check_icmp"},
			{Key: "check_interval", Label: "Check Interval", Kind: "text", Placeholder: "60s"},
			{Key: "business_impact", Label: "Business Impact (0-5)", Kind: "number", Placeholder: "3"},
			{Key: "fushinban_sla_target", Label: "SLA Target (%)", Kind: "number", Placeholder: "99.9"},
			{Key: "fushinban_sla_window", Label: "SLA Window", Kind: "select", Options: []string{"", "24h", "7d", "30d", "month", "quarter", "year"}},
			{Key: "fushinban_sla_period", Label: "SLA Business Period", Kind: "text", Placeholder: "workhours"},
			{Key: "labels", Label: "Labels / Tags", Kind: "csv", Placeholder: "prod,payments"},
		},
		"service": {
			{Key: "host_name", Label: "Host Name", Kind: "text", Required: true, Placeholder: "web-03"},
			{Key: "service_description", Label: "Service Description", Kind: "text", Required: true, Placeholder: "HTTPS"},
			{Key: "use", Label: "Templates (use)", Kind: "template", Placeholder: "generic-service"},
			{Key: "check_command", Label: "Check Command", Kind: "text", Placeholder: "check_http!-S, or bp_rule!web-01,HTTP | web-02,HTTP"},
			{Key: "servicegroups", Label: "Service Groups", Kind: "csv", Placeholder: "frontend"},
			{Key: "contacts", Label: "Contacts", Kind: "csv", Placeholder: "web-lead"},
			{Key: "contact_groups", Label: "Contact Groups", Kind: "csv", Placeholder: "team-web"},
			{Key: "check_interval", Label: "Check Interval", Kind: "text", Placeholder: "60s"},
			{Key: "business_impact", Label: "Business Impact (0-5)", Kind: "number", Placeholder: "4"},
			{Key: "fushinban_sla_target", Label: "SLA Target (%)", Kind: "number", Placeholder: "99.95"},
			{Key: "fushinban_sla_window", Label: "SLA Window", Kind: "select", Options: []string{"", "24h", "7d", "30d", "month", "quarter", "year"}},
			{Key: "fushinban_sla_period", Label: "SLA Business Period", Kind: "text", Placeholder: "workhours"},
		},
		"template": {
			{Key: "name", Label: "Template Name", Kind: "text", Required: true, Placeholder: "linux-prod"},
			{Key: "register", Label: "Register (0 for template)", Kind: "text", Required: true, Placeholder: "0"},
			{Key: "use", Label: "Parent Templates", Kind: "template", Placeholder: "generic-host"},
			{Key: "check_command", Label: "Check Command", Kind: "text", Placeholder: "check_icmp"},
			{Key: "check_interval", Label: "Check Interval", Kind: "text", Placeholder: "60s"},
			{Key: "retry_interval", Label: "Retry Interval", Kind: "text", Placeholder: "15s"},
			{Key: "max_check_attempts", Label: "Max Attempts", Kind: "number", Placeholder: "3"},
			{Key: "contacts", Label: "Contacts", Kind: "csv"},
			{Key: "contact_groups", Label: "Contact Groups", Kind: "csv"},
		},
		"hostgroup": {
			{Key: "hostgroup_name", Label: "Host Group Name", Kind: "text", Required: true, Placeholder: "web-servers"},
			{Key: "alias", Label: "Alias", Kind: "text", Placeholder: "Production Web Tier"},
			{Key: "members", Label: "Members", Kind: "csv", Placeholder: "web-01,web-02"},
			{Key: "realm", Label: "Realm", Kind: "text"},
			{Key: "contact_groups", Label: "Contact Groups", Kind: "csv"},
		},
		"contact": {
			{Key: "contact_name", Label: "Contact Name", Kind: "text", Required: true, Placeholder: "oncall-web"},
			{Key: "alias", Label: "Alias", Kind: "text", Placeholder: "Web On-Call"},
			{Key: "email", Label: "Email", Kind: "text", Placeholder: "oncall@example.com"},
			{Key: "use", Label: "Templates", Kind: "template"},
			{Key: "contactgroups", Label: "Contact Groups", Kind: "csv", Placeholder: "team-web"},
			{Key: "host_notification_period", Label: "Host Notification Period", Kind: "text", Placeholder: "24x7"},
			{Key: "service_notification_period", Label: "Service Notification Period", Kind: "text", Placeholder: "24x7"},
		},
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"schemas": schemas,
		"templates": map[string][]string{
			"host":    nonNilSlice(hostTemplates),
			"service": nonNilSlice(svcTemplates),
			"contact": nonNilSlice(contactTemplates),
		},
		"time_periods":   nonNilSlice(timePeriods),
		"contacts":       nonNilSlice(contacts),
		"contact_groups": nonNilSlice(contactGroups),
		"realms":         nonNilSlice(realms),
	})
}

func (s *Server) handleConfigProvenance(w http.ResponseWriter, r *http.Request) {
	cf := s.configFileClient()
	if cf == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "config file editor is not supported by broker")
		return
	}
	objType := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("type")))
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	hostName := strings.TrimSpace(r.URL.Query().Get("host"))
	svcDesc := strings.TrimSpace(r.URL.Query().Get("service"))
	if objType == "" || (name == "" && (hostName == "" || svcDesc == "")) {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "type and name (or host+service) query parameters are required")
		return
	}
	scope := scopeOf(r)
	delegated := delegatedContact(r) != ""
	if delegated && objType != "host" && (objType != "service" || hostName == "" || svcDesc == "") {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "delegated users may only look at their own hosts and services")
		return
	}
	if objType == "host" && !scope.AllowsHost(name) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", errOutOfScope.Error())
		return
	}
	if objType == "service" && hostName != "" && !scope.AllowsService(hostName, svcDesc) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", errOutOfScope.Error())
		return
	}

	files, _, err := s.loadAllConfigFileContents(r.Context(), cf)
	if err != nil {
		s.writeBadGatewayError(w, r, "load config files failed", err)
		return
	}
	raw, err := config.ParseFiles(files)
	if err != nil {
		writeProblemReq(w, r, http.StatusUnprocessableEntity, "parse_failed", err.Error())
		return
	}
	prov, err := config.ComputeProvenance(raw, config.BlockKey{
		Type: objType, Name: name, HostName: hostName, ServiceDesc: svcDesc,
	})
	if err != nil {
		writeProblemReq(w, r, http.StatusNotFound, "not_found", err.Error())
		return
	}
	if delegated {
		redactProvenance(prov, canDelegatedReadFile(prov.File, files[prov.File], scope))
	}
	writeJSON(w, http.StatusOK, prov)
}

// redactProvenance hides the secrets that come from files that a delegated user cannot read: those of
// templates, and that of the object itself unless ownFile.
func redactProvenance(prov *config.ObjectProvenance, ownFile bool) {
	for i := range prov.Fields {
		f := &prov.Fields[i]
		switch {
		case ownFile && f.SourceType == "local":
		case strings.HasPrefix(f.Key, "_") && isSecretKey(f.Key):
			f.Value = "[REDACTED]"
		default:
			f.Value = redactSecretString(f.Value)
		}
	}
}

func (s *Server) handleRenderConfigBlock(w http.ResponseWriter, r *http.Request) {
	cf := s.configFileClient()
	if cf == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "config file editor is not supported by broker")
		return
	}
	var req struct {
		Path        string            `json:"path"`
		Action      string            `json:"action"` // "upsert" | "delete"
		ObjectType  string            `json:"object_type"`
		Name        string            `json:"name"`
		HostName    string            `json:"host_name"`
		ServiceDesc string            `json:"service_description"`
		Directives  map[string]string `json:"directives"`
		RemoveKeys  []string          `json:"remove_keys"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	req.Path = strings.TrimSpace(req.Path)
	req.ObjectType = strings.ToLower(strings.TrimSpace(req.ObjectType))
	if req.Path == "" || req.ObjectType == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "path and object_type are required")
		return
	}
	var prevContent, sha string
	if entry, err := cf.GetConfigFile(r.Context(), req.Path); err == nil && entry != nil {
		if delegatedContact(r) != "" && !canDelegatedReadFile(req.Path, entry.Content, scopeOf(r)) {
			writeProblemReq(w, r, http.StatusForbidden, "delegation_forbidden_file", errDelegatedFile)
			return
		}
		prevContent = entry.Content
		sha = entry.SHA256
	}
	key := config.BlockKey{
		Type:        req.ObjectType,
		Name:        strings.TrimSpace(req.Name),
		HostName:    strings.TrimSpace(req.HostName),
		ServiceDesc: strings.TrimSpace(req.ServiceDesc),
	}
	if key.Name == "" && key.Type == "host" {
		key.Name = strings.TrimSpace(req.Directives["host_name"])
		if key.Name == "" {
			key.Name = strings.TrimSpace(req.Directives["name"])
		}
	}
	if key.HostName == "" && key.Type == "service" {
		key.HostName = strings.TrimSpace(req.Directives["host_name"])
		key.ServiceDesc = strings.TrimSpace(req.Directives["service_description"])
	}

	var (
		nextContent string
		matched     bool
		editErr     error
	)
	if strings.EqualFold(strings.TrimSpace(req.Action), "delete") {
		nextContent, matched, editErr = config.DeleteBlock(prevContent, key)
	} else {
		nextContent, matched, editErr = config.UpsertBlock(prevContent, key, req.Directives, req.RemoveKeys)
	}
	if editErr != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_block", editErr.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"path":             req.Path,
		"matched":          matched,
		"previous_content": prevContent,
		"content":          nextContent,
		"expected_sha256":  sha,
		"diff":             config.UnifiedDiff(req.Path, prevContent, nextContent),
	})
}

func (s *Server) handleListConfigDrafts(w http.ResponseWriter, r *http.Request) {
	ds := s.configDraftStore()
	if ds == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "draft store is not available")
		return
	}
	claims := currentClaims(r)
	authorFilter := ""
	if !isAdminRole(claims.Role) {
		authorFilter = claims.Username
	}
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	drafts, err := ds.ListConfigDrafts(r.Context(), authorFilter, statusFilter)
	if err != nil {
		s.writeInternalError(w, r, "list config drafts failed", err)
		return
	}
	writeJSON(w, http.StatusOK, nonNilSlice(drafts))
}

func (s *Server) handleGetConfigDraft(w http.ResponseWriter, r *http.Request) {
	ds := s.configDraftStore()
	if ds == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "draft store is not available")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	d, err := ds.GetConfigDraft(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "config draft not found")
			return
		}
		s.writeInternalError(w, r, "get config draft failed", err)
		return
	}
	claims := currentClaims(r)
	if !isAdminRole(claims.Role) && d.Author != claims.Username {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "you may only access your own drafts")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) handleCreateConfigDraft(w http.ResponseWriter, r *http.Request) {
	ds := s.configDraftStore()
	if ds == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "draft store is not available")
		return
	}
	var req struct {
		Title       string                    `json:"title"`
		Description string                    `json:"description"`
		Changes     []store.ConfigDraftChange `json:"changes"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || len(req.Title) > 160 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "title is required (1..160 chars)")
		return
	}
	claims := currentClaims(r)
	saved, err := ds.SaveConfigDraft(r.Context(), store.ConfigDraft{
		ID:               "draft-" + uuid.New().String(),
		Title:            req.Title,
		Description:      strings.TrimSpace(req.Description),
		Author:           claims.Username,
		DelegatedContact: delegatedContact(r),
		Status:           "draft",
		Changes:          normalizeDraftChanges(req.Changes),
	})
	if err != nil {
		s.writeInternalError(w, r, "create config draft failed", err)
		return
	}
	s.audit(r.Context(), claims.Username, "CREATE_CONFIG_DRAFT", saved.ID, mustJSON(map[string]any{
		"title": saved.Title, "changes": len(saved.Changes),
	}))
	writeJSON(w, http.StatusCreated, saved)
}

func (s *Server) handleUpdateConfigDraft(w http.ResponseWriter, r *http.Request) {
	ds := s.configDraftStore()
	if ds == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "draft store is not available")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	existing, err := ds.GetConfigDraft(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "config draft not found")
			return
		}
		s.writeInternalError(w, r, "get config draft failed", err)
		return
	}
	claims := currentClaims(r)
	if !isAdminRole(claims.Role) && existing.Author != claims.Username {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "you may only edit your own drafts")
		return
	}
	if existing.Status == "applied" {
		writeProblemReq(w, r, http.StatusConflict, "draft_locked", "applied drafts cannot be edited")
		return
	}
	var req struct {
		Title       *string                    `json:"title"`
		Description *string                    `json:"description"`
		Status      *string                    `json:"status"`
		Changes     *[]store.ConfigDraftChange `json:"changes"`
		ReviewNote  *string                    `json:"review_note"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	next := *existing
	if req.Title != nil {
		next.Title = strings.TrimSpace(*req.Title)
	}
	if req.Description != nil {
		next.Description = strings.TrimSpace(*req.Description)
	}
	if req.Changes != nil {
		next.Changes = normalizeDraftChanges(*req.Changes)
		if next.Status == "pending_review" {
			next.Status = "draft" // what was submitted is no longer what would be applied
		}
	}
	if req.ReviewNote != nil {
		next.ReviewNote = strings.TrimSpace(*req.ReviewNote)
	}
	if req.Status != nil {
		st := strings.ToLower(strings.TrimSpace(*req.Status))
		if st != "draft" && st != "discarded" {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "use /submit or /apply for workflow transitions; only draft or discarded allowed here")
			return
		}
		next.Status = st
	}
	saved, err := ds.SaveConfigDraft(r.Context(), next)
	if err != nil {
		s.writeInternalError(w, r, "update config draft failed", err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleDeleteConfigDraft(w http.ResponseWriter, r *http.Request) {
	ds := s.configDraftStore()
	if ds == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "draft store is not available")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	existing, err := ds.GetConfigDraft(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "config draft not found")
			return
		}
		s.writeInternalError(w, r, "get config draft failed", err)
		return
	}
	claims := currentClaims(r)
	if !isAdminRole(claims.Role) && existing.Author != claims.Username {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "you may only delete your own drafts")
		return
	}
	if err := ds.DeleteConfigDraft(r.Context(), id); err != nil {
		s.writeInternalError(w, r, "delete config draft failed", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) validateDraftBundle(ctx context.Context, cf ConfigFileBroker, d *store.ConfigDraft, delegated string, scope *catalog.Scope) (config.ValidationResult, []map[string]string, error) {
	baseFiles, _, err := s.loadAllConfigFileContents(ctx, cf)
	if err != nil {
		return config.ValidationResult{}, nil, err
	}
	nextFiles := make(map[string]string, len(baseFiles)+len(d.Changes))
	for k, v := range baseFiles {
		nextFiles[k] = v
	}

	diffs := make([]map[string]string, 0, len(d.Changes))
	for _, ch := range d.Changes {
		p := strings.TrimSpace(ch.Path)
		if p == "" {
			continue
		}
		prev := baseFiles[p]
		if delegated != "" && prev != "" && !canDelegatedReadFile(p, prev, scope) {
			return delegationIssue(p + ": " + errDelegatedFile), []map[string]string{}, nil
		}
		if ch.Action == "delete" {
			delete(nextFiles, p)
			diffs = append(diffs, map[string]string{
				"path": p, "action": "delete", "diff": config.UnifiedDiff(p, prev, ""),
			})
		} else {
			nextFiles[p] = ch.Content
			diffs = append(diffs, map[string]string{
				"path": p, "action": "upsert", "diff": config.UnifiedDiff(p, prev, ch.Content),
			})
		}
	}

	// Parse & compile the full virtual config bundle.
	var (
		afterCfg *config.CompiledConfig
		val      config.ValidationResult
	)
	rawAfter, parseErr := config.ParseFiles(nextFiles)
	if parseErr != nil {
		val.Valid = false
		val.Errors = []domain.ValidationIssue{{Severity: "error", Message: parseErr.Error()}}
	} else {
		var compErr error
		afterCfg, val, compErr = config.Compile(rawAfter)
		if compErr != nil {
			val.Valid = false
			val.Errors = append(val.Errors, domain.ValidationIssue{Severity: "error", Message: compErr.Error()})
		}
	}

	// Enforce semantic delegation across the full before/after compiled configs if delegated.
	if val.Valid && delegated != "" {
		if dErr := checkDelegatedDraft(baseFiles, afterCfg, d.Changes, delegated); dErr != nil {
			val.Valid = false
			val.Errors = append(val.Errors, delegationIssue(dErr.Error()).Errors...)
		}
	}

	val.Errors = nonNilSlice(val.Errors)
	val.Warnings = nonNilSlice(val.Warnings)
	if val.Counts == nil {
		val.Counts = map[string]int{}
	}
	return val, diffs, nil
}

// errDelegatedFile tells why a delegated user may not see or replace a file.
const errDelegatedFile = "delegated users can only use configuration files whose objects are all within their contact scope"

func delegationIssue(message string) config.ValidationResult {
	return config.ValidationResult{
		Errors:   []domain.ValidationIssue{{Severity: "error", Object: "delegation", Message: message}},
		Warnings: []domain.ValidationIssue{},
		Counts:   map[string]int{},
	}
}

// checkDelegatedDraft applies the rules of delegation to all the changes of a draft at once.
func checkDelegatedDraft(baseFiles map[string]string, after *config.CompiledConfig, changes []store.ConfigDraftChange, contact string) error {
	rawBefore, err := config.ParseFiles(baseFiles)
	if err != nil {
		return fmt.Errorf("the configuration in place cannot be read: %w", err)
	}
	before, _, err := config.Compile(rawBefore)
	if err != nil {
		return fmt.Errorf("the configuration in place cannot be read: %w", err)
	}
	if err := config.CheckDelegatedChange(before, after, "", "", contact); err != nil {
		return err
	}
	for _, ch := range changes {
		p := strings.TrimSpace(ch.Path)
		if p == "" || ch.Action == "delete" {
			continue
		}
		if err := config.CheckDelegatedChange(before, after, ch.Content, baseFiles[p], contact); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	return nil
}

func (s *Server) handleValidateConfigDraft(w http.ResponseWriter, r *http.Request) {
	ds := s.configDraftStore()
	cf := s.configFileClient()
	if ds == nil || cf == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "draft store or config broker unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	d, err := ds.GetConfigDraft(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "config draft not found")
			return
		}
		s.writeInternalError(w, r, "get config draft failed", err)
		return
	}
	claims := currentClaims(r)
	if !isAdminRole(claims.Role) && d.Author != claims.Username {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "you may only validate your own drafts")
		return
	}
	delegated := delegatedContact(r)
	val, diffs, err := s.validateDraftBundle(r.Context(), cf, d, delegated, scopeOf(r))
	if err != nil {
		s.writeBadGatewayError(w, r, "validate draft failed", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"draft_id": d.ID,
		"valid":    val.Valid,
		"errors":   val.Errors,
		"warnings": val.Warnings,
		"counts":   val.Counts,
		"diffs":    diffs,
	})
}

func (s *Server) handleSubmitConfigDraft(w http.ResponseWriter, r *http.Request) {
	ds := s.configDraftStore()
	if ds == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "draft store is not available")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	d, err := ds.GetConfigDraft(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "config draft not found")
			return
		}
		s.writeInternalError(w, r, "get config draft failed", err)
		return
	}
	claims := currentClaims(r)
	if !isAdminRole(claims.Role) && d.Author != claims.Username {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "you may only submit your own drafts")
		return
	}
	if d.Status != "draft" {
		writeProblemReq(w, r, http.StatusConflict, "invalid_state", "only drafts in 'draft' state can be submitted for approval")
		return
	}
	d.Status = "pending_review"
	saved, err := ds.SaveConfigDraft(r.Context(), *d)
	if err != nil {
		s.writeInternalError(w, r, "submit config draft failed", err)
		return
	}
	s.audit(r.Context(), claims.Username, "SUBMIT_CONFIG_DRAFT", saved.ID, mustJSON(map[string]any{"title": saved.Title}))
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleApplyConfigDraft(w http.ResponseWriter, r *http.Request) {
	ds := s.configDraftStore()
	cf := s.configFileClient()
	if ds == nil || cf == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "draft store or config broker unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	d, err := ds.GetConfigDraft(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "config draft not found")
			return
		}
		s.writeInternalError(w, r, "get config draft failed", err)
		return
	}
	claims := currentClaims(r)
	if !isAdminRole(claims.Role) && d.Author != claims.Username {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "you may only apply your own drafts")
		return
	}
	if d.Status == "pending_review" && !isAdminRole(claims.Role) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "admin role is required to approve and apply a draft pending review")
		return
	}
	if d.Status == "applied" || d.Status == "discarded" {
		writeProblemReq(w, r, http.StatusConflict, "invalid_state", fmt.Sprintf("draft is already %s", d.Status))
		return
	}
	if len(d.Changes) == 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "empty_draft", "draft has no staged changes")
		return
	}

	var optBody struct {
		ReviewNote string `json:"review_note"`
	}
	if r.Body != nil {
		if decErr := decodeJSONWithWriter(w, r, &optBody); decErr != nil && !errors.Is(decErr, io.EOF) {
			writeDecodeError(w, r, decErr)
			return
		}
	}

	delegated := delegatedContact(r)
	val, _, vErr := s.validateDraftBundle(r.Context(), cf, d, delegated, scopeOf(r))
	if vErr != nil {
		s.writeBadGatewayError(w, r, "draft pre-apply validation failed", vErr)
		return
	}
	if !val.Valid {
		writeProblemWithErrors(w, r, http.StatusUnprocessableEntity, "draft_validation_failed", "draft validation failed", val.Errors)
		return
	}

	actor := currentActor(r)
	req := rpc.SaveConfigFilesRequest{Author: actor, DelegatedContact: delegated}
	changeByPath := make(map[string]rpc.ConfigFileChange, len(d.Changes))
	msgByPath := make(map[string]string, len(d.Changes))
	for _, ch := range d.Changes {
		p := strings.TrimSpace(ch.Path)
		if p == "" {
			continue
		}
		isDelete := ch.Action == "delete"
		if delegated != "" && !isDelete {
			var existingContent string
			if cur, getErr := cf.GetConfigFile(r.Context(), p); getErr == nil && cur != nil {
				existingContent = cur.Content
			}
			if !s.checkDelegatedWrite(w, r, p, existingContent, ch.Content) {
				return
			}
		}
		change := rpc.ConfigFileChange{Path: p, Delete: isDelete, ExpectedSHA256: ch.ExpectedSHA256}
		if !isDelete {
			change.Content = ch.Content
		}
		req.Changes = append(req.Changes, change)
		changeByPath[p] = change
		msgByPath[p] = cmp.Or(strings.TrimSpace(ch.Summary), fmt.Sprintf("Draft %s: %s", d.ID, d.Title))
	}
	if len(req.Changes) == 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "empty_draft", "draft has no staged changes")
		return
	}
	// All the files at once: one of them may need another one to be valid.
	resp, err := cf.SaveConfigFiles(r.Context(), req)
	if err != nil {
		s.writeConfigRPCError(w, r, "draft", err, "", false)
		return
	}
	appliedPaths := make([]string, 0, len(resp.Files))
	defaultMsg := fmt.Sprintf("Draft %s: %s", d.ID, d.Title)
	for _, f := range resp.Files {
		appliedPaths = append(appliedPaths, f.Path)
		content := ""
		if ch, ok := changeByPath[f.Path]; ok {
			content = ch.Content
		}
		msg := msgByPath[f.Path]
		if msg == "" {
			msg = defaultMsg
		}
		s.saveConfigRevisionBestEffort(r, domain.ConfigRevision{
			Path:            f.Path,
			Content:         content,
			PreviousContent: f.PreviousContent,
			Author:          actor,
			Message:         msg,
			SHA256:          f.SHA256,
		}, "draft")
	}

	now := s.nowTime().UTC()
	d.Status = "applied"
	d.AppliedAt = &now
	d.Reviewer = actor
	if optBody.ReviewNote != "" {
		d.ReviewNote = strings.TrimSpace(optBody.ReviewNote)
	}
	saved, err := ds.SaveConfigDraft(r.Context(), *d)
	if err != nil {
		s.writeInternalError(w, r, "mark draft applied failed", err)
		return
	}
	s.audit(r.Context(), actor, "APPLY_CONFIG_DRAFT", saved.ID, mustJSON(map[string]any{
		"title": saved.Title, "paths": appliedPaths,
	}))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"draft":         saved,
		"applied_paths": appliedPaths,
	})
}

// handleBulkConfigDraft stages a bulk attribute edit across many hosts or services
// into a single ConfigDraft without touching disk until validated and applied.
func (s *Server) handleBulkConfigDraft(w http.ResponseWriter, r *http.Request) {
	ds := s.configDraftStore()
	cf := s.configFileClient()
	if ds == nil || cf == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "draft store or config broker unavailable")
		return
	}
	var req struct {
		Title         string            `json:"title"`
		ObjectType    string            `json:"object_type"`
		Targets       []config.BlockKey `json:"targets"`
		SetDirectives map[string]string `json:"set_directives"`
		RemoveKeys    []string          `json:"remove_keys"`
		FallbackPath  string            `json:"fallback_path"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	req.ObjectType = strings.ToLower(strings.TrimSpace(req.ObjectType))
	if req.ObjectType == "" || len(req.Targets) == 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "object_type and non-empty targets are required")
		return
	}
	if len(req.SetDirectives) == 0 && len(req.RemoveKeys) == 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "set_directives or remove_keys must be non-empty")
		return
	}

	files, shas, err := s.loadAllConfigFileContents(r.Context(), cf)
	if err != nil {
		s.writeBadGatewayError(w, r, "load config files failed", err)
		return
	}
	raw, err := config.ParseFiles(files)
	if err != nil {
		writeProblemReq(w, r, http.StatusUnprocessableEntity, "parse_failed", err.Error())
		return
	}

	modified := make(map[string]string)
	touched := 0
	for _, tgt := range req.Targets {
		key := tgt
		if key.Type == "" {
			key.Type = req.ObjectType
		}
		path, found := config.FindBlockFile(raw, key)
		if !found {
			if strings.TrimSpace(req.FallbackPath) == "" {
				continue
			}
			path = strings.TrimSpace(req.FallbackPath)
		}
		cur, ok := modified[path]
		if !ok {
			cur = files[path]
			if delegatedContact(r) != "" && cur != "" && !canDelegatedReadFile(path, cur, scopeOf(r)) {
				writeProblemReq(w, r, http.StatusForbidden, "delegation_forbidden_file", errDelegatedFile)
				return
			}
		}
		next, _, upErr := config.UpsertBlock(cur, key, req.SetDirectives, req.RemoveKeys)
		if upErr != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_block", upErr.Error())
			return
		}
		modified[path] = next
		touched++
	}
	if touched == 0 {
		writeProblemReq(w, r, http.StatusNotFound, "not_found", "no matching configuration blocks found for targets")
		return
	}

	changes := make([]store.ConfigDraftChange, 0, len(modified))
	for p, content := range modified {
		changes = append(changes, store.ConfigDraftChange{
			Path:            p,
			Action:          "upsert",
			Content:         content,
			PreviousContent: files[p],
			ExpectedSHA256:  shas[p],
			Summary:         fmt.Sprintf("Bulk edit (%d objects)", touched),
		})
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = fmt.Sprintf("Bulk update %d %s(s)", touched, req.ObjectType)
	}
	claims := currentClaims(r)
	saved, err := ds.SaveConfigDraft(r.Context(), store.ConfigDraft{
		ID:               "draft-" + uuid.New().String(),
		Title:            title,
		Author:           claims.Username,
		DelegatedContact: delegatedContact(r),
		Status:           "draft",
		Changes:          changes,
	})
	if err != nil {
		s.writeInternalError(w, r, "save bulk draft failed", err)
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

func normalizeDraftChanges(in []store.ConfigDraftChange) []store.ConfigDraftChange {
	out := make([]store.ConfigDraftChange, 0, len(in))
	for _, ch := range in {
		ch.Path = strings.TrimSpace(ch.Path)
		if ch.Path == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(ch.Action), "delete") {
			ch.Action = "delete"
		} else {
			ch.Action = "upsert"
		}
		out = append(out, ch)
	}
	return out
}

// scopedTemplatesForDelegated returns sorted template names of objType that are either
// defined inside files readable by scope or transitively referenced via `use` by in-scope objects.
func scopedTemplatesForDelegated(raw *config.RawConfig, files map[string]string, objType string, scope *catalog.Scope) []string {
	if raw == nil {
		return nil
	}
	objType = strings.ToLower(strings.TrimSpace(objType))
	// Index template blocks of objType by name -> parent `use` templates.
	tplParents := make(map[string][]string)
	readableFile := make(map[string]bool)
	allowed := make(map[string]bool)
	var queue []string

	splitCSV := func(v string) []string {
		var out []string
		for tok := range strings.SplitSeq(v, ",") {
			if t := strings.TrimSpace(tok); t != "" {
				out = append(out, t)
			}
		}
		return out
	}

	for _, b := range raw.Blocks {
		if !strings.EqualFold(b.Type, objType) {
			continue
		}
		if tname := strings.TrimSpace(b.Directives["name"].Value); tname != "" {
			tplParents[tname] = append(tplParents[tname], splitCSV(b.Directives["use"].Value)...)
			ok, checked := readableFile[b.File]
			if !checked {
				ok = canDelegatedReadFile(b.File, files[b.File], scope)
				readableFile[b.File] = ok
			}
			if ok && !allowed[tname] {
				allowed[tname] = true
				queue = append(queue, tname)
			}
		}
		inScope := false
		switch objType {
		case "host":
			if hn := strings.TrimSpace(b.Directives["host_name"].Value); hn != "" {
				inScope = scope.AllowsHost(hn)
			}
		case "service":
			hn := strings.TrimSpace(b.Directives["host_name"].Value)
			sd := strings.TrimSpace(b.Directives["service_description"].Value)
			if hn != "" && sd != "" {
				inScope = scope.AllowsService(hn, sd)
			}
		}
		if inScope {
			for _, u := range splitCSV(b.Directives["use"].Value) {
				if !allowed[u] {
					allowed[u] = true
					queue = append(queue, u)
				}
			}
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, parent := range tplParents[cur] {
			if !allowed[parent] {
				allowed[parent] = true
				queue = append(queue, parent)
			}
		}
	}
	out := make([]string, 0, len(allowed))
	for name := range allowed {
		if _, exists := tplParents[name]; exists {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}
