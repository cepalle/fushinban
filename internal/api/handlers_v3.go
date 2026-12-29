// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/extcmd"
	"github.com/cepalle/shinken-go/internal/migration"
	"github.com/cepalle/shinken-go/internal/packs"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

func (s *Server) configFileClient() ConfigFileBroker {
	return s.configFiles
}

func (s *Server) sendGlobalCommand(ctx context.Context, cmd domain.ExternalCommand) error {
	if s.globalCmds != nil {
		return s.globalCmds.SendGlobalCommand(ctx, cmd)
	}
	if s.commands == nil {
		return errors.New("broker is not configured")
	}
	return s.commands.SendCommand(ctx, cmd)
}

func currentActor(r *http.Request) string {
	if claims := currentClaims(r); claims != nil {
		return claims.Username
	}
	return ""
}

func isNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return true
	}
	if code := rpc.HTTPStatusCode(err); code != 0 {
		return code == http.StatusNotFound
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") ||
		strings.Contains(msg, "no such file")
}

func extractErrorDetail(err error, fallback string) string {
	if strings.TrimSpace(fallback) != "" {
		return strings.TrimSpace(fallback)
	}
	if err == nil {
		return "configuration rejected"
	}
	var httpErr *rpc.HTTPError
	if errors.As(err, &httpErr) && strings.TrimSpace(httpErr.Body) != "" {
		if _, detail, _ := decodeValidationErrorJSON(httpErr.Body); detail != "" {
			return detail
		}
	}
	return err.Error()
}

func extractExpectedSHA256(r *http.Request, bodySHA string) (expectedSHA string, fromHeader bool) {
	expectedSHA = strings.TrimSpace(bodySHA)
	ifMatch := normalizeETag(r.Header.Get("If-Match"))
	if expectedSHA == "" && ifMatch != "" && ifMatch != "*" {
		return ifMatch, true
	}
	return expectedSHA, false
}

func (s *Server) saveConfigRevisionBestEffort(r *http.Request, rev domain.ConfigRevision, label string) {
	if s.configRevStore == nil {
		return
	}
	if rev.CreatedAt.IsZero() {
		rev.CreatedAt = time.Now().UTC()
	}
	if _, revErr := s.configRevStore.SaveConfigRevision(r.Context(), rev); revErr != nil {
		s.logger.Warn("save "+label+" revision failed", "request_id", RequestIDFromContext(r.Context()), "path", rev.Path, "err", revErr)
	}
}

func normalizeETag(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "W/")
	s = strings.Trim(s, `"`)
	return strings.TrimSpace(s)
}

func isTransportError(err error) bool {
	if err == nil {
		return false
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"connection refused", "connection reset", "no such host", "i/o timeout",
		"arbiter url not configured", "bad gateway", "service unavailable",
		"dial tcp", "eof", "transport", "broken pipe",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func decodeValidationErrorJSON(raw string) (code, detail string, issues []config.ValidationIssue) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return "", trimmed, nil
	}
	var body struct {
		Error   string                   `json:"error"`
		Message string                   `json:"message"`
		Detail  string                   `json:"detail"`
		Code    string                   `json:"code"`
		Issues  []config.ValidationIssue `json:"issues"`
		Errors  []config.ValidationIssue `json:"errors"`
	}
	if err := json.Unmarshal([]byte(trimmed), &body); err != nil {
		return "", trimmed, nil
	}
	switch {
	case strings.TrimSpace(body.Error) != "":
		detail = strings.TrimSpace(body.Error)
	case strings.TrimSpace(body.Message) != "":
		detail = strings.TrimSpace(body.Message)
	case strings.TrimSpace(body.Detail) != "":
		detail = strings.TrimSpace(body.Detail)
	}
	code = strings.TrimSpace(body.Code)
	if len(body.Issues) > 0 {
		issues = body.Issues
	} else if len(body.Errors) > 0 {
		issues = body.Errors
	}
	return code, detail, issues
}

func (s *Server) writeConfigRPCError(w http.ResponseWriter, r *http.Request, object string, err error, fallbackMsg string, fromIfMatch bool) {
	if object == "" {
		object = "config"
	}
	// 1. Optional typed StructuredConfigError interface implemented by daemon clients.
	var sce StructuredConfigError
	if errors.As(err, &sce) {
		status := sce.HTTPStatusCode()
		if status < 400 || status >= 600 {
			status = http.StatusUnprocessableEntity
		}
		code := sce.ErrorCode()
		if code == "" {
			code = defaultProblemCode(status)
		}
		detail := extractErrorDetail(err, fallbackMsg)
		issues := sce.ValidationIssues()
		if status == http.StatusUnprocessableEntity && len(issues) == 0 {
			issues = []config.ValidationIssue{{Severity: "error", Object: object, Message: detail}}
		}
		writeProblemWithErrors(w, r, status, code, detail, issues)
		return
	}
	// 2. Domain / store sentinel errors.
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		writeProblemReq(w, r, http.StatusNotFound, "not_found", extractErrorDetail(err, fallbackMsg))
		return
	}
	if errors.Is(err, store.ErrConflict) {
		status := http.StatusConflict
		code := "conflict"
		if fromIfMatch {
			status = http.StatusPreconditionFailed
			code = "precondition_failed"
		}
		writeProblemReq(w, r, status, code, extractErrorDetail(err, fallbackMsg))
		return
	}
	// 3. Structured *rpc.HTTPError returned by internal/rpc.Client.
	if err != nil {
		var httpErr *rpc.HTTPError
		if errors.As(err, &httpErr) && httpErr != nil {
			status := httpErr.StatusCode
			code, detail, issues := decodeValidationErrorJSON(httpErr.Body)
			if detail == "" {
				detail = extractErrorDetail(err, fallbackMsg)
			}
			if status == http.StatusConflict && fromIfMatch {
				status = http.StatusPreconditionFailed
				code = "precondition_failed"
			}
			switch status {
			case http.StatusForbidden:
				if code == "" {
					code = "read_only_config"
				}
				writeProblemReq(w, r, http.StatusForbidden, code, detail)
				return
			case http.StatusNotFound:
				writeProblemReq(w, r, http.StatusNotFound, "not_found", detail)
				return
			case http.StatusBadRequest:
				if code == "" {
					code = "invalid_input"
				}
				writeProblemReq(w, r, http.StatusBadRequest, code, detail)
				return
			case http.StatusConflict:
				if code == "" {
					code = "conflict"
				}
				writeProblemReq(w, r, http.StatusConflict, code, detail)
				return
			case http.StatusPreconditionFailed:
				if code == "" {
					code = "precondition_failed"
				}
				writeProblemReq(w, r, http.StatusPreconditionFailed, code, detail)
				return
			case http.StatusUnprocessableEntity:
				if code == "" {
					code = "validation_failed"
				}
				if len(issues) == 0 {
					issues = []config.ValidationIssue{{Severity: "error", Object: object, Message: detail}}
				}
				writeProblemWithErrors(w, r, http.StatusUnprocessableEntity, code, detail, issues)
				return
			default:
				if status >= 500 {
					s.writeBadGatewayError(w, r, "arbiter config operation failed", err)
					return
				}
			}
		}
		if isNotFoundErr(err) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", extractErrorDetail(err, fallbackMsg))
			return
		}
		if isTransportError(err) {
			s.writeBadGatewayError(w, r, "arbiter config transport failed", err)
			return
		}
	}
	// 4. Explicit Arbiter rejection without HTTP status code -> 422 with structured issue.
	detail := extractErrorDetail(err, fallbackMsg)
	writeValidationProblem(w, r, detail, []config.ValidationIssue{{
		Severity: "error",
		Object:   object,
		Message:  detail,
	}})
}

// --- Contact Downtimes ---

func (s *Server) handleListContactDowntimes(w http.ResponseWriter, r *http.Request) {
	if s.contactDTStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	q := r.URL.Query()
	contact := strings.TrimSpace(q.Get("contact"))
	activeParam := strings.ToLower(strings.TrimSpace(q.Get("active")))
	activeOnly := activeParam == "true" || activeParam == "1"

	items, err := s.contactDTStore.ListContactDowntimes(r.Context(), contact, activeOnly)
	if err != nil {
		s.writeInternalError(w, r, "list contact downtimes failed", err)
		return
	}
	writeJSON(w, http.StatusOK, nonNilSlice(items))
}

func (s *Server) handleScheduleContactDowntime(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ContactName string     `json:"contact_name"`
		Comment     string     `json:"comment"`
		StartTime   *time.Time `json:"start_time"`
		EndTime     *time.Time `json:"end_time"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	req.ContactName = strings.TrimSpace(req.ContactName)
	if req.ContactName == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "contact_name is required")
		return
	}

	now := time.Now().UTC()
	start := now
	if req.StartTime != nil {
		start = req.StartTime.UTC()
	}
	end := start.Add(2 * time.Hour)
	if req.EndTime != nil {
		end = req.EndTime.UTC()
	}
	if !end.After(start) {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", "end_time must be after start_time")
		return
	}

	actor := currentActor(r)
	cmd := domain.ExternalCommand{
		Kind:        domain.CmdScheduleContactDowntime,
		ContactName: req.ContactName,
		Author:      actor,
		Comment:     req.Comment,
		StartTime:   &start,
		EndTime:     &end,
		Timestamp:   now,
	}
	if err := s.sendGlobalCommand(r.Context(), cmd); err != nil {
		s.writeBadGatewayError(w, r, "schedule contact downtime failed", err)
		return
	}
	s.audit(r.Context(), actor, string(domain.CmdScheduleContactDowntime), req.ContactName, mustJSON(req))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleCancelContactDowntime(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "downtime id is required")
		return
	}
	actor := currentActor(r)
	cmd := domain.ExternalCommand{
		Kind:      domain.CmdCancelContactDowntime,
		TargetID:  id,
		Author:    actor,
		Timestamp: time.Now().UTC(),
	}
	if err := s.sendGlobalCommand(r.Context(), cmd); err != nil {
		s.writeBadGatewayError(w, r, "cancel contact downtime failed", err)
		return
	}
	s.audit(r.Context(), actor, string(domain.CmdCancelContactDowntime), id, nil)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Classic Nagios/Shinken Raw External Command ---

func (s *Server) handleRawExternalCommand(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Command string `json:"command"`
	}
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	actor := currentActor(r)
	cmd, err := extcmd.ParseExternalCommand(req.Command, actor)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_command", err.Error())
		return
	}
	// Always bind Author unconditionally to the authenticated actor to prevent author spoofing.
	cmd.Author = actor

	switch {
	case cmd.Kind == domain.CmdPassiveCheckResult:
		if s.commands == nil {
			writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "broker is not configured")
			return
		}
		if err := s.commands.SubmitPassive(r.Context(), rpc.PassiveCheckRequest{
			HostName:    cmd.HostName,
			ServiceDesc: cmd.ServiceDesc,
			ExitCode:    cmd.ExitCode,
			Output:      cmd.Output,
			PerfdataRaw: cmd.PerfdataRaw,
			Author:      actor,
		}); err != nil {
			s.writeBadGatewayError(w, r, "raw passive check submission failed", err)
			return
		}
	case cmd.Kind == domain.CmdScheduleContactDowntime || cmd.Kind == domain.CmdCancelContactDowntime || cmd.HostName == "":
		if err := s.sendGlobalCommand(r.Context(), cmd); err != nil {
			s.writeBadGatewayError(w, r, "raw global command failed", err)
			return
		}
	default:
		if s.commands == nil {
			writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "broker is not configured")
			return
		}
		if err := s.commands.SendCommand(r.Context(), cmd); err != nil {
			s.writeBadGatewayError(w, r, "raw command dispatch failed", err)
			return
		}
	}

	target := string(cmd.Kind)
	switch {
	case cmd.HostName != "":
		target = targetLabel(cmd.ObjectType, cmd.HostName, cmd.ServiceDesc)
	case cmd.ContactName != "":
		target = cmd.ContactName
	case cmd.TargetID != "":
		target = cmd.TargetID
	}

	s.audit(r.Context(), actor, "RAW_EXTERNAL_COMMAND", target, mustJSON(map[string]any{
		"parsed_kind": string(cmd.Kind),
		"command":     strings.TrimSpace(req.Command),
	}))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"parsed_kind": string(cmd.Kind),
	})
}

// --- Config File Editor & Revision Rollback ---

func (s *Server) handleListConfigFiles(w http.ResponseWriter, r *http.Request) {
	cf := s.configFileClient()
	if cf == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "config file editor is not supported by broker")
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
	if entry.SHA256 != "" {
		w.Header().Set("ETag", `"`+entry.SHA256+`"`)
	}
	writeJSON(w, http.StatusOK, entry)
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

	// Optimistic concurrency check via If-Match header or expected_sha256 body field.
	expectedSHA, fromHeader := extractExpectedSHA256(r, req.ExpectedSHA256)
	if expectedSHA != "" && expectedSHA != "*" {
		current, getErr := cf.GetConfigFile(r.Context(), req.Path)
		if getErr == nil && current != nil {
			if !strings.EqualFold(strings.TrimSpace(current.SHA256), expectedSHA) {
				status := http.StatusConflict
				code := "sha256_mismatch"
				if fromHeader {
					status = http.StatusPreconditionFailed
					code = "precondition_failed"
				}
				writeProblemReq(w, r, status, code, "config file has been modified concurrently; reload latest version before saving")
				return
			}
		} else if !isNotFoundErr(getErr) && getErr != nil {
			s.writeBadGatewayError(w, r, "optimistic concurrency check failed", getErr)
			return
		} else {
			status := http.StatusConflict
			code := "sha256_mismatch"
			if fromHeader {
				status = http.StatusPreconditionFailed
				code = "precondition_failed"
			}
			writeProblemReq(w, r, status, code, "expected config file does not exist")
			return
		}
	}

	actor := currentActor(r)
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		msg = "Update " + req.Path
	}

	resp, err := cf.SaveConfigFile(r.Context(), rpc.SaveConfigFileRequest{
		Path:           req.Path,
		Content:        req.Content,
		Author:         actor,
		Message:        msg,
		ExpectedSHA256: expectedSHA,
	})
	if err != nil || !resp.OK {
		s.writeConfigRPCError(w, r, req.Path, err, resp.Message, fromHeader)
		return
	}

	savedPath := resp.Path
	if savedPath == "" {
		savedPath = req.Path
	}
	s.saveConfigRevisionBestEffort(r, domain.ConfigRevision{
		Path:            savedPath,
		Content:         req.Content,
		PreviousContent: resp.PreviousContent,
		Author:          actor,
		Message:         msg,
		SHA256:          resp.SHA256,
	}, "config")
	s.audit(r.Context(), actor, "SAVE_CONFIG_FILE", savedPath, mustJSON(map[string]any{
		"sha256":      resp.SHA256,
		"config_hash": resp.ConfigHash,
		"message":     msg,
	}))
	if resp.SHA256 != "" {
		w.Header().Set("ETag", `"`+resp.SHA256+`"`)
	}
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

	var (
		prevContent   string
		foundExisting bool
	)
	existing, getErr := cf.GetConfigFile(r.Context(), relPath)
	if getErr == nil && existing != nil {
		foundExisting = true
		prevContent = existing.Content
		if expectedSHA != "" && expectedSHA != "*" && !strings.EqualFold(strings.TrimSpace(existing.SHA256), expectedSHA) {
			status := http.StatusConflict
			code := "sha256_mismatch"
			if fromHeader {
				status = http.StatusPreconditionFailed
				code = "precondition_failed"
			}
			writeProblemReq(w, r, status, code, "config file has been modified concurrently; reload latest version before deleting")
			return
		}
	} else if expectedSHA != "" && expectedSHA != "*" {
		if getErr != nil && !isNotFoundErr(getErr) {
			s.writeConfigRPCError(w, r, relPath, getErr, "", fromHeader)
			return
		}
		status := http.StatusConflict
		code := "sha256_mismatch"
		if fromHeader {
			status = http.StatusPreconditionFailed
			code = "precondition_failed"
		}
		writeProblemReq(w, r, status, code, "expected config file does not exist")
		return
	}

	actor := currentActor(r)
	var delErr error
	switch ext := cf.(type) {
	case DeleteConfigFileRequestBroker:
		delErr = ext.DeleteConfigFileWithRequest(r.Context(), rpc.DeleteConfigFileRequest{
			Path:           relPath,
			Author:         actor,
			ExpectedSHA256: expectedSHA,
		})
	case SHAProtectedConfigFileBroker:
		delErr = ext.DeleteConfigFileExpected(r.Context(), relPath, actor, expectedSHA)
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

	rev, err := s.configRevStore.GetConfigRevision(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "config revision not found")
			return
		}
		s.writeInternalError(w, r, "get config revision failed", err)
		return
	}

	targetContent := rev.Content
	current, getErr := cf.GetConfigFile(r.Context(), rev.Path)
	if getErr == nil && current != nil {
		if expectedSHA != "" && expectedSHA != "*" && !strings.EqualFold(strings.TrimSpace(current.SHA256), expectedSHA) {
			status := http.StatusConflict
			code := "sha256_mismatch"
			if fromHeader {
				status = http.StatusPreconditionFailed
				code = "precondition_failed"
			}
			writeProblemReq(w, r, status, code, "config file has been modified concurrently; reload latest version before rollback")
			return
		}
		if expectedSHA == "" {
			expectedSHA = strings.TrimSpace(current.SHA256)
		}
		if current.Content == rev.Content && rev.PreviousContent != "" {
			targetContent = rev.PreviousContent
		}
	} else {
		if expectedSHA != "" && expectedSHA != "*" {
			if getErr != nil && !isNotFoundErr(getErr) {
				s.writeConfigRPCError(w, r, rev.Path, getErr, "", fromHeader)
				return
			}
			status := http.StatusConflict
			code := "sha256_mismatch"
			if fromHeader {
				status = http.StatusPreconditionFailed
				code = "precondition_failed"
			}
			writeProblemReq(w, r, status, code, "expected config file does not exist")
			return
		}
		if rev.Content == "" && rev.PreviousContent != "" {
			targetContent = rev.PreviousContent
		}
	}

	actor := currentActor(r)
	rollbackMsg := fmt.Sprintf("Rollback revision #%d", rev.ID)
	resp, err := cf.SaveConfigFile(r.Context(), rpc.SaveConfigFileRequest{
		Path:           rev.Path,
		Content:        targetContent,
		Author:         actor,
		Message:        rollbackMsg,
		ExpectedSHA256: expectedSHA,
	})
	if err != nil || !resp.OK {
		s.writeConfigRPCError(w, r, rev.Path, err, resp.Message, fromHeader)
		return
	}

	savedPath := resp.Path
	if savedPath == "" {
		savedPath = rev.Path
	}
	s.saveConfigRevisionBestEffort(r, domain.ConfigRevision{
		Path:            savedPath,
		Content:         targetContent,
		PreviousContent: resp.PreviousContent,
		Author:          actor,
		Message:         rollbackMsg,
		SHA256:          resp.SHA256,
	}, "rollback")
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

	resp, saveErr := cf.SaveConfigFile(r.Context(), rpc.SaveConfigFileRequest{
		Path:    targetPath,
		Content: report.CombinedCfg,
		Author:  actor,
		Message: msg,
	})
	if saveErr != nil || !resp.OK {
		s.writeConfigRPCError(w, r, targetPath, saveErr, resp.Message, false)
		return
	}

	savedPath := resp.Path
	if savedPath == "" {
		savedPath = targetPath
	}
	s.saveConfigRevisionBestEffort(r, domain.ConfigRevision{
		Path:            savedPath,
		Content:         report.CombinedCfg,
		PreviousContent: resp.PreviousContent,
		Author:          actor,
		Message:         msg,
		SHA256:          resp.SHA256,
	}, "migration")
	s.audit(r.Context(), actor, "MIGRATE_LEGACY_CONFIG", savedPath, mustJSON(map[string]any{
		"source_format": report.SourceFormat,
		"conversions":   len(report.Conversions),
		"warnings":      len(report.Warnings),
		"config_hash":   resp.ConfigHash,
	}))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"applied":     true,
		"path":        savedPath,
		"config_hash": resp.ConfigHash,
		"message":     resp.Message,
		"report":      report,
	})
}

// --- Monitoring Packs ---

func (s *Server) handleListPacks(w http.ResponseWriter, r *http.Request) {
	var list []domain.PackManifest
	if s.packs != nil {
		list = s.packs.List()
	} else {
		list = packs.List()
	}
	if cf := s.configFileClient(); cf != nil {
		if files, err := cf.ListConfigFiles(r.Context()); err == nil {
			for i := range list {
				suffix := "pack-" + list[i].Name + ".cfg"
				exact := "packs/" + suffix
				for _, f := range files {
					normalized := strings.ReplaceAll(strings.TrimSpace(f.Path), "\\", "/")
					if normalized == exact || normalized == suffix || strings.HasSuffix(normalized, "/"+suffix) {
						list[i].Installed = true
						break
					}
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, nonNilSlice(list))
}

func (s *Server) handleInstallPack(w http.ResponseWriter, r *http.Request) {
	cf := s.configFileClient()
	if cf == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "config file editor is not supported by broker")
		return
	}
	name := strings.ToLower(strings.TrimSpace(r.PathValue("name")))
	var (
		filename string
		content  string
		ok       bool
	)
	if s.packs != nil {
		filename, content, ok = s.packs.RenderPackFile(name)
	} else {
		filename, content, ok = packs.RenderPackFile(name)
	}
	if !ok {
		writeProblemReq(w, r, http.StatusNotFound, "not_found", fmt.Sprintf("monitoring pack %q not found", name))
		return
	}

	relPath := "packs/" + filename
	actor := currentActor(r)
	msg := "Install monitoring pack " + name
	resp, err := cf.SaveConfigFile(r.Context(), rpc.SaveConfigFileRequest{
		Path:    relPath,
		Content: content,
		Author:  actor,
		Message: msg,
	})
	if err != nil || !resp.OK {
		s.writeConfigRPCError(w, r, relPath, err, resp.Message, false)
		return
	}

	savedPath := resp.Path
	if savedPath == "" {
		savedPath = relPath
	}
	s.saveConfigRevisionBestEffort(r, domain.ConfigRevision{
		Path:            savedPath,
		Content:         content,
		PreviousContent: resp.PreviousContent,
		Author:          actor,
		Message:         msg,
		SHA256:          resp.SHA256,
	}, "pack install")
	s.audit(r.Context(), actor, "INSTALL_PACK", name, mustJSON(map[string]any{
		"pack":        name,
		"path":        savedPath,
		"config_hash": resp.ConfigHash,
	}))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"pack":        name,
		"path":        savedPath,
		"config_hash": resp.ConfigHash,
		"message":     resp.Message,
	})
}

// --- Storage Retention & Maintenance ---

func (s *Server) handleMaintenanceStats(w http.ResponseWriter, r *http.Request) {
	if s.maintStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	stats, err := s.maintStore.GetRetentionStats(r.Context())
	if err != nil {
		s.writeInternalError(w, r, "get retention stats failed", err)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleMaintenancePrune(w http.ResponseWriter, r *http.Request) {
	if s.maintStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	var req struct {
		PerfdataDays     int `json:"perfdata_days"`
		HourlyRollupDays int `json:"hourly_rollup_days"`
		HistoryDays      int `json:"history_days"`
		NotificationDays int `json:"notification_days"`
		AuditDays        int `json:"audit_days"`
	}
	if r.Body != nil {
		if err := decodeJSONWithWriter(w, r, &req); err != nil && !errors.Is(err, io.EOF) {
			writeDecodeError(w, r, err)
			return
		}
	}

	policy := store.DefaultRetentionPolicy()
	overrides := []struct {
		name string
		val  int
		dst  *int
	}{
		{"perfdata_days", req.PerfdataDays, &policy.PerfdataDays},
		{"hourly_rollup_days", req.HourlyRollupDays, &policy.HourlyRollupDays},
		{"history_days", req.HistoryDays, &policy.HistoryDays},
		{"notification_days", req.NotificationDays, &policy.NotificationDays},
		{"audit_days", req.AuditDays, &policy.AuditDays},
	}
	for _, ov := range overrides {
		if ov.val < 0 {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", fmt.Sprintf("%s must be >= 0", ov.name))
			return
		}
		if ov.val > 0 {
			*ov.dst = ov.val
		}
	}

	stats, err := s.maintStore.RunRetentionMaintenance(r.Context(), policy)
	if err != nil {
		s.writeInternalError(w, r, "run retention maintenance failed", err)
		return
	}
	s.audit(r.Context(), currentActor(r), "RUN_RETENTION_MAINTENANCE", "store", mustJSON(map[string]any{
		"policy":             policy,
		"pruned_last_run":    stats.PrunedLastRun,
		"rolled_up_last_run": stats.RolledUpLastRun,
	}))
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleDeleteOutputDictionary(w http.ResponseWriter, r *http.Request) {
	if s.dictStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "output dictionary store is not initialized")
		return
	}
	rawID := strings.TrimSpace(r.PathValue("id"))
	parsed, err := strconv.ParseInt(rawID, 10, 32)
	if err != nil || parsed <= 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "dictionary id must be a positive 32-bit integer")
		return
	}
	dictID := int32(parsed)
	if err := s.dictStore.DeleteOutputDictionary(r.Context(), dictID); err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "output dictionary not found")
		case errors.Is(err, store.ErrConflict):
			writeProblemReq(w, r, http.StatusConflict, "conflict", err.Error())
		case errors.Is(err, store.ErrValidation):
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", err.Error())
		default:
			s.writeInternalError(w, r, "delete output dictionary failed", err)
		}
		return
	}
	s.audit(r.Context(), currentActor(r), "DELETE_OUTPUT_DICTIONARY", fmt.Sprintf("output_dictionary:%d", dictID), nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dict_id": dictID})
}
