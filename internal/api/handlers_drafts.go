// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"uuid"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
)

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
					canRead := func(path, content string) bool {
						return canDelegatedReadFile(path, content, scope)
					}
					hostTemplates = config.ScopedTemplates(raw, files, "host", canRead, scope.AllowsHost, scope.AllowsService)
					svcTemplates = config.ScopedTemplates(raw, files, "service", canRead, scope.AllowsHost, scope.AllowsService)
				}
			}
		}
	}
	if s.config != nil {
		if snap, err := s.getConfigSnapshot(r.Context()); err == nil && snap != nil {
			if snap.catalog != nil {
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
			if objs, pErr := snap.parsedObjects(); pErr == nil && objs != nil {
				for _, rm := range objs.Realms {
					if name := strings.TrimSpace(rm.Name); name != "" {
						realms = append(realms, name)
					}
				}
				slices.Sort(realms)
				realms = slices.Compact(realms)
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"schemas": config.ObjectFormSchemas(),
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
			writeProblemReq(w, r, http.StatusForbidden, "delegation_forbidden_file", config.ErrDelegatedFileScope)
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
	ds := s.configDraftStore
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
	ds := s.configDraftStore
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
	ds := s.configDraftStore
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
	ds := s.configDraftStore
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
	actor := draftActor{Username: claims.Username, Role: claims.Role, Actor: currentActor(r)}
	if _, status, code, detail := applyDraftTransition(*existing, draftOp{Kind: draftOpUpdate}, actor, s.nowTime().UTC()); status != 0 {
		writeProblemReq(w, r, status, code, detail)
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
	next, status, code, detail := applyDraftTransition(*existing, draftOp{
		Kind:        draftOpUpdate,
		Title:       req.Title,
		Description: req.Description,
		Status:      req.Status,
		Changes:     req.Changes,
		ReviewNote:  req.ReviewNote,
	}, actor, s.nowTime().UTC())
	if status != 0 {
		writeProblemReq(w, r, status, code, detail)
		return
	}
	saved, err := ds.SaveConfigDraft(r.Context(), next)
	if err != nil {
		s.writeInternalError(w, r, "update config draft failed", err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleDeleteConfigDraft(w http.ResponseWriter, r *http.Request) {
	ds := s.configDraftStore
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

func toConfigDraftChanges(in []store.ConfigDraftChange) []config.DraftFileChange {
	out := make([]config.DraftFileChange, len(in))
	for i, ch := range in {
		out[i] = config.DraftFileChange(ch)
	}
	return out
}

func fromConfigDraftChanges(in []config.DraftFileChange) []store.ConfigDraftChange {
	out := make([]store.ConfigDraftChange, len(in))
	for i, ch := range in {
		out[i] = store.ConfigDraftChange(ch)
	}
	return out
}

func (s *Server) validateDraftBundle(ctx context.Context, cf ConfigFileBroker, d *store.ConfigDraft, delegated string, scope *catalog.Scope) (config.ValidationResult, []config.FileDiff, error) {
	baseFiles, _, err := s.loadAllConfigFileContents(ctx, cf)
	if err != nil {
		return config.ValidationResult{}, nil, err
	}
	var canRead func(path, content string) bool
	if delegated != "" {
		canRead = func(path, content string) bool {
			return canDelegatedReadFile(path, content, scope)
		}
	}
	val, diffs := config.ValidateDraftOverlay(baseFiles, toConfigDraftChanges(d.Changes), delegated, canRead)
	return val, diffs, nil
}

func (s *Server) handleValidateConfigDraft(w http.ResponseWriter, r *http.Request) {
	ds := s.configDraftStore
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
	ds := s.configDraftStore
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
	next, status, code, detail := applyDraftTransition(*d, draftOp{Kind: draftOpSubmit}, draftActor{
		Username: claims.Username,
		Role:     claims.Role,
		Actor:    currentActor(r),
	}, s.nowTime().UTC())
	if status != 0 {
		writeProblemReq(w, r, status, code, detail)
		return
	}
	saved, err := ds.SaveConfigDraft(r.Context(), next)
	if err != nil {
		s.writeInternalError(w, r, "submit config draft failed", err)
		return
	}
	s.audit(r.Context(), claims.Username, "SUBMIT_CONFIG_DRAFT", saved.ID, mustJSON(map[string]any{"title": saved.Title}))
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleApplyConfigDraft(w http.ResponseWriter, r *http.Request) {
	ds := s.configDraftStore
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
	actorName := currentActor(r)
	actor := draftActor{Username: claims.Username, Role: claims.Role, Actor: actorName}
	if _, status, code, detail := applyDraftTransition(*d, draftOp{Kind: draftOpApply}, actor, s.nowTime().UTC()); status != 0 {
		writeProblemReq(w, r, status, code, detail)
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

	req := rpc.SaveConfigFilesRequest{Author: actorName, DelegatedContact: delegated}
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
			Author:          actorName,
			Message:         msg,
			SHA256:          f.SHA256,
		}, "draft")
	}

	var reviewNote *string
	if optBody.ReviewNote != "" {
		reviewNote = &optBody.ReviewNote
	}
	next, status, code, detail := applyDraftTransition(*d, draftOp{
		Kind:       draftOpApply,
		ReviewNote: reviewNote,
	}, actor, s.nowTime().UTC())
	if status != 0 {
		writeProblemReq(w, r, status, code, detail)
		return
	}
	saved, err := ds.SaveConfigDraft(r.Context(), next)
	if err != nil {
		s.writeInternalError(w, r, "mark draft applied failed", err)
		return
	}
	s.audit(r.Context(), actorName, "APPLY_CONFIG_DRAFT", saved.ID, mustJSON(map[string]any{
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
	ds := s.configDraftStore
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

	var canRead func(path, content string) bool
	if delegatedContact(r) != "" {
		scope := scopeOf(r)
		canRead = func(path, content string) bool {
			return canDelegatedReadFile(path, content, scope)
		}
	}
	draftChanges, touched, forbidden, editErr := config.BuildBulkBlockEdits(
		files, shas, raw, req.ObjectType, req.Targets, req.SetDirectives, req.RemoveKeys, req.FallbackPath, canRead,
	)
	if forbidden {
		writeProblemReq(w, r, http.StatusForbidden, "delegation_forbidden_file", config.ErrDelegatedFileScope)
		return
	}
	if editErr != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_block", editErr.Error())
		return
	}
	if touched == 0 {
		writeProblemReq(w, r, http.StatusNotFound, "not_found", "no matching configuration blocks found for targets")
		return
	}

	changes := fromConfigDraftChanges(draftChanges)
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
