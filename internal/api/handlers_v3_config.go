// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/migration"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
)

// verifyConfigPrecondition enforces optimistic concurrency checks via expected_sha256 / If-Match
// against an already-fetched config file entry.
// Returns (currentEntry, found, ok); when ok is false the HTTP response has already been written.
func (s *Server) verifyConfigPrecondition(w http.ResponseWriter, r *http.Request, relPath, expectedSHA string, fromHeader, strictRPCError bool, actionVerb string, current *domain.ConfigFileEntry, getErr error) (*domain.ConfigFileEntry, bool, bool) {
	if getErr == nil && current != nil {
		if expectedSHA != "" && expectedSHA != "*" && !strings.EqualFold(strings.TrimSpace(current.SHA256), expectedSHA) {
			status := http.StatusConflict
			code := "sha256_mismatch"
			if fromHeader {
				status = http.StatusPreconditionFailed
				code = "precondition_failed"
			}
			writeProblemReq(w, r, status, code, fmt.Sprintf("config file has been modified concurrently; reload latest version before %s", actionVerb))
			return nil, false, false
		}
		return current, true, true
	}
	if expectedSHA != "" && expectedSHA != "*" {
		if getErr != nil && !isNotFoundErr(getErr) {
			if strictRPCError {
				s.writeConfigRPCError(w, r, relPath, getErr, "", fromHeader)
			} else {
				s.writeBadGatewayError(w, r, "optimistic concurrency check failed", getErr)
			}
			return nil, false, false
		}
		status := http.StatusConflict
		code := "sha256_mismatch"
		if fromHeader {
			status = http.StatusPreconditionFailed
			code = "precondition_failed"
		}
		writeProblemReq(w, r, status, code, "expected config file does not exist")
		return nil, false, false
	}
	return nil, false, true
}

// checkConfigPrecondition fetches relPath and enforces optimistic concurrency checks via expected_sha256 / If-Match.
// Returns (currentEntry, found, ok); when ok is false the HTTP response has already been written.
func (s *Server) checkConfigPrecondition(w http.ResponseWriter, r *http.Request, cf ConfigFileBroker, relPath, expectedSHA string, fromHeader, strictRPCError bool, actionVerb string) (*domain.ConfigFileEntry, bool, bool) {
	current, getErr := cf.GetConfigFile(r.Context(), relPath)
	return s.verifyConfigPrecondition(w, r, relPath, expectedSHA, fromHeader, strictRPCError, actionVerb, current, getErr)
}

func (s *Server) handleListConfigFiles(w http.ResponseWriter, r *http.Request) {
	cf := s.configFileClient()
	if cf == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "config file editor is not supported by broker")
		return
	}
	if contact := delegatedContact(r); contact != "" {
		entries, err := s.loadConfigFileEntries(r.Context(), cf, false)
		if err != nil {
			s.writeBadGatewayError(w, r, "list config files failed", err)
			return
		}
		scope := scopeOf(r)
		filtered := make([]domain.ConfigFileEntry, 0, len(entries))
		for _, f := range entries {
			if canDelegatedReadFile(f.Path, f.Content, scope) {
				f.Content = ""
				filtered = append(filtered, f)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"files": nonNilSlice(filtered),
		})
		return
	}
	files, err := cf.ListConfigFiles(r.Context())
	if err != nil {
		s.writeBadGatewayError(w, r, "list config files failed", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"files": nonNilSlice(files),
	})
}

func (s *Server) handleGetConfigFile(w http.ResponseWriter, r *http.Request) {
	cf := s.configFileClient()
	if cf == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "config file editor is not supported by broker")
		return
	}
	relPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if relPath == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "path query parameter is required")
		return
	}
	entry, err := cf.GetConfigFile(r.Context(), relPath)
	if err != nil {
		if isNotFoundErr(err) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "config file not found")
			return
		}
		if rpc.IsHTTPStatus(err, http.StatusBadRequest) {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_path", extractErrorDetail(err, "invalid config path"))
			return
		}
		s.writeBadGatewayError(w, r, "get config file failed", err)
		return
	}
	if entry == nil {
		writeProblemReq(w, r, http.StatusNotFound, "not_found", "config file not found")
		return
	}
	if delegatedContact(r) != "" && !canDelegatedReadFile(relPath, entry.Content, scopeOf(r)) {
		writeProblemReq(w, r, http.StatusForbidden, "delegation_forbidden_file", "delegated users can only read configuration files whose objects are all within their contact scope")
		return
	}
	if entry.SHA256 != "" {
		w.Header().Set("ETag", `"`+entry.SHA256+`"`)
	}
	writeJSON(w, http.StatusOK, entry)
}

type configWriteInput struct {
	Path               string
	Content            string
	Author             string
	Message            string
	BodyExpectedSHA256 string
	ActionVerb         string
	RevisionLabel      string
	SkipPrecondition   bool
	ExplicitSHA256     string
	FromHeader         bool
}

// commitConfigFileWrite enforces optimistic concurrency (expected_sha256 / If-Match),
// saves the config file through the Arbiter, records a config revision, and sets ETag.
func (s *Server) commitConfigFileWrite(w http.ResponseWriter, r *http.Request, cf ConfigFileBroker, in configWriteInput) (rpc.SaveConfigFileResponse, string, bool) {
	expectedSHA := in.ExplicitSHA256
	fromHeader := in.FromHeader
	if !in.SkipPrecondition {
		expectedSHA, fromHeader = extractExpectedSHA256(r, in.BodyExpectedSHA256)
		if expectedSHA != "" && expectedSHA != "*" {
			if _, _, ok := s.checkConfigPrecondition(w, r, cf, in.Path, expectedSHA, fromHeader, false, in.ActionVerb); !ok {
				return rpc.SaveConfigFileResponse{}, "", false
			}
		}
	}

	resp, err := cf.SaveConfigFile(r.Context(), rpc.SaveConfigFileRequest{
		Path:             in.Path,
		Content:          in.Content,
		Author:           in.Author,
		Message:          in.Message,
		ExpectedSHA256:   expectedSHA,
		DelegatedContact: delegatedContact(r),
	})
	if err != nil || !resp.OK {
		s.writeConfigRPCError(w, r, in.Path, err, resp.Message, fromHeader)
		return rpc.SaveConfigFileResponse{}, "", false
	}

	savedPath := resp.Path
	if savedPath == "" {
		savedPath = in.Path
	}
	s.saveConfigRevisionBestEffort(r, domain.ConfigRevision{
		Path:            savedPath,
		Content:         in.Content,
		PreviousContent: resp.PreviousContent,
		Author:          in.Author,
		Message:         in.Message,
		SHA256:          resp.SHA256,
	}, in.RevisionLabel)
	if resp.SHA256 != "" {
		w.Header().Set("ETag", `"`+resp.SHA256+`"`)
	}
	return resp, savedPath, true
}

func (s *Server) handleSaveConfigFile(w http.ResponseWriter, r *http.Request) {
	cf := s.configFileClient()
	if cf == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "config file editor is not supported by broker")
		return
	}
	var req struct {
		Path           string `json:"path"`
		Content        string `json:"content"`
		Message        string `json:"message"`
		ExpectedSHA256 string `json:"expected_sha256"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	req.Path = strings.TrimSpace(req.Path)
	if req.Path == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "path is required")
		return
	}
	expectedSHA, fromHeader := extractExpectedSHA256(r, req.ExpectedSHA256)
	skipPrecondition := false
	if delegatedContact(r) != "" {
		cur, getErr := cf.GetConfigFile(r.Context(), req.Path)
		var existingContent string
		if getErr == nil && cur != nil {
			existingContent = cur.Content
		}
		if !s.checkDelegatedWrite(w, r, req.Path, existingContent, req.Content) {
			return
		}
		if expectedSHA != "" && expectedSHA != "*" {
			if _, _, ok := s.verifyConfigPrecondition(w, r, req.Path, expectedSHA, fromHeader, false, "saving", cur, getErr); !ok {
				return
			}
		}
		skipPrecondition = true
	}

	actor := currentActor(r)
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		msg = "Update " + req.Path
	}

	resp, savedPath, ok := s.commitConfigFileWrite(w, r, cf, configWriteInput{
		Path:               req.Path,
		Content:            req.Content,
		Author:             actor,
		Message:            msg,
		BodyExpectedSHA256: req.ExpectedSHA256,
		ActionVerb:         "saving",
		RevisionLabel:      "config",
		SkipPrecondition:   skipPrecondition,
		ExplicitSHA256:     expectedSHA,
		FromHeader:         fromHeader,
	})
	if !ok {
		return
	}
	s.audit(r.Context(), actor, "SAVE_CONFIG_FILE", savedPath, mustJSON(map[string]any{
		"sha256":      resp.SHA256,
		"config_hash": resp.ConfigHash,
		"message":     msg,
	}))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"path":        savedPath,
		"sha256":      resp.SHA256,
		"config_hash": resp.ConfigHash,
		"message":     resp.Message,
	})
}

func (s *Server) handleDeleteConfigFile(w http.ResponseWriter, r *http.Request) {
	cf := s.configFileClient()
	if cf == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "config file editor is not supported by broker")
		return
	}
	relPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if relPath == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "path query parameter is required")
		return
	}

	expectedSHA, fromHeader := extractExpectedSHA256(r, r.URL.Query().Get("expected_sha256"))
	existing, foundExisting, ok := s.checkConfigPrecondition(w, r, cf, relPath, expectedSHA, fromHeader, true, "deleting")
	if !ok {
		return
	}
	var prevContent string
	if foundExisting {
		prevContent = existing.Content
	}
	if delegatedContact(r) != "" {
		if !foundExisting || !canDelegatedReadFile(relPath, prevContent, scopeOf(r)) {
			writeProblemReq(w, r, http.StatusForbidden, "delegation_forbidden_file", "delegated users can only delete configuration files wholly within their contact scope")
			return
		}
	}

	actor := currentActor(r)
	var delErr error
	switch {
	case s.deleteConfigFileReq != nil && cf == s.configFiles:
		delErr = s.deleteConfigFileReq.DeleteConfigFileWithRequest(r.Context(), rpc.DeleteConfigFileRequest{
			Path:             relPath,
			Author:           actor,
			ExpectedSHA256:   expectedSHA,
			DelegatedContact: delegatedContact(r),
		})
	case s.shaConfigFiles != nil && cf == s.configFiles:
		delErr = s.shaConfigFiles.DeleteConfigFileExpected(r.Context(), relPath, actor, expectedSHA)
	default:
		delErr = cf.DeleteConfigFile(r.Context(), relPath)
	}
	if delErr != nil {
		s.writeConfigRPCError(w, r, relPath, delErr, "", fromHeader)
		return
	}

	if foundExisting {
		s.saveConfigRevisionBestEffort(r, domain.ConfigRevision{
			Path:            relPath,
			Content:         "",
			PreviousContent: prevContent,
			Author:          actor,
			Message:         "Delete " + relPath,
		}, "config delete")
	}
	s.audit(r.Context(), actor, "DELETE_CONFIG_FILE", relPath, nil)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleListConfigRevisions(w http.ResponseWriter, r *http.Request) {
	if s.configRevStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	q := r.URL.Query()
	relPath := strings.TrimSpace(q.Get("path"))
	limit, err := parseLimitParamMax(r, 50, maxRevisionsLim)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	revs, err := s.configRevStore.ListConfigRevisions(r.Context(), relPath, limit)
	if err != nil {
		s.writeInternalError(w, r, "list config revisions failed", err)
		return
	}
	writeJSON(w, http.StatusOK, nonNilSlice(revs))
}

func (s *Server) handleRollbackConfigRevision(w http.ResponseWriter, r *http.Request) {
	if s.configRevStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	cf := s.configFileClient()
	if cf == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "config file editor is not supported by broker")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "invalid revision id")
		return
	}
	var optBody struct {
		ExpectedSHA256 string `json:"expected_sha256"`
	}
	if r.Body != nil {
		if decErr := decodeJSONWithWriter(w, r, &optBody); decErr != nil && !errors.Is(decErr, io.EOF) {
			writeDecodeError(w, r, decErr)
			return
		}
	}
	expectedSHA, fromHeader := extractExpectedSHA256(r, optBody.ExpectedSHA256)
	delegated := delegatedContact(r)

	rev, err := s.configRevStore.GetConfigRevision(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			if delegated != "" {
				// Return the exact same uniform 403 as an out-of-scope revision so delegated
				// users cannot enumerate revision IDs via a 404 vs 403/409 oracle.
				writeProblemReq(w, r, http.StatusForbidden, "forbidden", "config revision is not accessible")
				return
			}
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "config revision not found")
			return
		}
		s.writeInternalError(w, r, "get config revision failed", err)
		return
	}

	cur, getErr := cf.GetConfigFile(r.Context(), rev.Path)
	curFound := getErr == nil && cur != nil
	curContent := ""
	if curFound {
		curContent = cur.Content
	}
	targetContent := rev.Content
	if curFound {
		if cur.Content == rev.Content && rev.PreviousContent != "" {
			targetContent = rev.PreviousContent
		}
	} else if rev.Content == "" && rev.PreviousContent != "" {
		// The revision deleted the file: bring it back.
		targetContent = rev.PreviousContent
	}

	if delegated != "" {
		// Authorize revision file/content scope BEFORE checking preconditions so ETag/SHA
		// mismatches cannot leak existence or hashes of out-of-scope configuration files.
		if status, _, _ := s.validateDelegatedWrite(r.Context(), rev.Path, curContent, targetContent, delegated, scopeOf(r)); status != 0 {
			writeProblemReq(w, r, http.StatusForbidden, "forbidden", "config revision is not accessible")
			return
		}
	}

	current, foundCurrent, ok := s.verifyConfigPrecondition(w, r, rev.Path, expectedSHA, fromHeader, true, "rollback", cur, getErr)
	if !ok {
		return
	}
	if foundCurrent && expectedSHA == "" {
		expectedSHA = strings.TrimSpace(current.SHA256)
	}

	actor := currentActor(r)
	rollbackMsg := fmt.Sprintf("Rollback revision #%d", rev.ID)
	resp, savedPath, ok := s.commitConfigFileWrite(w, r, cf, configWriteInput{
		Path:             rev.Path,
		Content:          targetContent,
		Author:           actor,
		Message:          rollbackMsg,
		RevisionLabel:    "rollback",
		SkipPrecondition: true,
		ExplicitSHA256:   expectedSHA,
		FromHeader:       fromHeader,
	})
	if !ok {
		return
	}
	s.audit(r.Context(), actor, "ROLLBACK_CONFIG_FILE", savedPath, mustJSON(map[string]any{
		"revision_id": rev.ID,
		"sha256":      resp.SHA256,
		"config_hash": resp.ConfigHash,
	}))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"path":        savedPath,
		"config_hash": resp.ConfigHash,
		"message":     resp.Message,
	})
}

// --- Legacy Shinken 2.x / Nagios 3/4 Auto-Migration ---

func (s *Server) handleMigrateConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Filename       string            `json:"filename"`
		Content        string            `json:"content"`
		Files          map[string]string `json:"files"`
		ConvertPlugins *bool             `json:"convert_plugins"`
		TargetMode     string            `json:"target_mode"`
		Apply          bool              `json:"apply"`
		TargetPath     string            `json:"target_path"`
		Message        string            `json:"message"`
		ExpectedSHA256 string            `json:"expected_sha256"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}

	if req.Apply {
		claims := currentClaims(r)
		if claims == nil || claims.Role != "admin" {
			writeProblemReq(w, r, http.StatusForbidden, "forbidden", "admin role required to import migrated configuration into live Arbiter")
			return
		}
	}

	convertPlugins := true
	if req.ConvertPlugins != nil {
		convertPlugins = *req.ConvertPlugins
	}
	targetMode := strings.TrimSpace(req.TargetMode)
	if targetMode == "" {
		targetMode = "all-in-one"
	}
	opts := migration.MigrateOptions{
		ConvertPlugins:        convertPlugins,
		IncludeSatellites:     targetMode == "cluster",
		SkipDefaultTimePeriod: req.Apply,
		TargetMode:            targetMode,
	}

	var (
		report *migration.MigrationReport
		err    error
	)
	if len(req.Files) > 0 {
		report, err = migration.MigrateLegacyFiles(req.Files, opts)
	} else {
		if strings.TrimSpace(req.Content) == "" {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "either content or files map is required")
			return
		}
		fname := strings.TrimSpace(req.Filename)
		if fname == "" {
			fname = "legacy.cfg"
		}
		report, err = migration.MigrateLegacyText(fname, req.Content, opts)
	}
	if err != nil {
		writeValidationProblem(w, r, err.Error(), []config.ValidationIssue{{
			Severity: "error",
			Object:   "migration",
			Message:  err.Error(),
		}})
		return
	}

	if !req.Apply {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"applied": false,
			"report":  report,
		})
		return
	}

	cf := s.configFileClient()
	if cf == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "config file editor is not supported by broker")
		return
	}

	targetPath := strings.TrimSpace(req.TargetPath)
	if targetPath == "" {
		targetPath = "packs/imported-legacy.cfg"
	}
	actor := currentActor(r)
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		msg = fmt.Sprintf("Import migrated %s configuration", report.SourceFormat)
	}

	resp, savedPath, ok := s.commitConfigFileWrite(w, r, cf, configWriteInput{
		Path:               targetPath,
		Content:            report.CombinedCfg,
		Author:             actor,
		Message:            msg,
		BodyExpectedSHA256: req.ExpectedSHA256,
		ActionVerb:         "applying migrated config",
		RevisionLabel:      "migration",
	})
	if !ok {
		return
	}
	s.audit(r.Context(), actor, "MIGRATE_LEGACY_CONFIG", savedPath, mustJSON(map[string]any{
		"source_format": report.SourceFormat,
		"conversions":   len(report.Conversions),
		"warnings":      len(report.Warnings),
		"sha256":        resp.SHA256,
		"config_hash":   resp.ConfigHash,
	}))
	out := map[string]any{
		"ok":          true,
		"applied":     true,
		"path":        savedPath,
		"config_hash": resp.ConfigHash,
		"message":     resp.Message,
		"report":      report,
	}
	if resp.SHA256 != "" {
		out["sha256"] = resp.SHA256
	}
	writeJSON(w, http.StatusOK, out)
}
