// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/redact"
	"github.com/cepalle/fushinban/internal/rpc"
)

type targetRequest struct {
	ObjectType  domain.ObjectType `json:"object_type"`
	HostName    string            `json:"host_name"`
	ServiceDesc string            `json:"service_desc,omitempty"`
}

func normalizeObjectType(t targetRequest) domain.ObjectType {
	if t.ObjectType == domain.ObjectService || t.ServiceDesc != "" {
		return domain.ObjectService
	}
	return domain.ObjectHost
}

func targetLabel(obj domain.ObjectType, host, svc string) string {
	if obj == domain.ObjectService {
		return host + "/" + svc
	}
	return host
}

func (s *Server) ensureCommandsReady(w http.ResponseWriter, r *http.Request) bool {
	if s.commands == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "broker is not configured")
		return false
	}
	return true
}

func (s *Server) decodeTargetCommand(w http.ResponseWriter, r *http.Request, dst any, target *targetRequest) bool {
	if !s.ensureCommandsReady(w, r) {
		return false
	}
	if err := decodeJSONWithWriter(w, r, dst); err != nil {
		writeDecodeErrorWithCode(w, r, err, "invalid_input", "invalid JSON body")
		return false
	}
	if strings.TrimSpace(target.HostName) == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "host_name is required")
		return false
	}
	return true
}

func extractRPCCommandErrorDetail(httpErr *rpc.HTTPError, fallback string) string {
	if httpErr != nil {
		if body := strings.TrimSpace(httpErr.Body); body != "" {
			var payload struct {
				Error  string `json:"error"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal([]byte(body), &payload); err == nil {
				if d := strings.TrimSpace(payload.Detail); d != "" {
					return d
				}
				if e := strings.TrimSpace(payload.Error); e != "" {
					return e
				}
			}
		}
		if errMsg := strings.TrimSpace(httpErr.Error()); errMsg != "" {
			return errMsg
		}
	}
	return fallback
}

func collectCommandErrorLeaves(err error, out *[]error) {
	if err == nil {
		return
	}
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		for _, sub := range multi.Unwrap() {
			collectCommandErrorLeaves(sub, out)
		}
		return
	}
	*out = append(*out, err)
}

// classifyCommandError maps command execution errors into an HTTP status, problem code, and
// human-readable detail. Returns handled=false for upstream/transport errors that should be
// reported as 502 Bad Gateway.
func classifyCommandError(err error, fallback string) (status int, code, detail string, handled bool) {
	switch {
	case errors.Is(err, errOutOfScope), errors.Is(err, errAdminCommand):
		return http.StatusForbidden, "forbidden", err.Error(), true
	case errors.Is(err, errBrokerNotConfigured):
		return http.StatusServiceUnavailable, "broker_unavailable", err.Error(), true
	case errors.Is(err, errInvalidCommand), errors.Is(err, domain.ErrProcessFileSource), errors.Is(err, domain.ErrValidation):
		return http.StatusBadRequest, "invalid_command", err.Error(), true
	case errors.Is(err, domain.ErrNotFound):
		return http.StatusNotFound, "not_found", err.Error(), true
	case errors.Is(err, domain.ErrConflict):
		return http.StatusConflict, "conflict", err.Error(), true
	}
	var leaves []error
	collectCommandErrorLeaves(err, &leaves)
	if len(leaves) > 0 {
		var (
			selected *rpc.HTTPError
			all4xx   = true
		)
		for _, leaf := range leaves {
			var httpErr *rpc.HTTPError
			if !errors.As(leaf, &httpErr) || httpErr == nil {
				all4xx = false
				break
			}
			switch httpErr.StatusCode {
			case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity:
				if selected == nil || (selected.StatusCode == http.StatusNotFound && httpErr.StatusCode != http.StatusNotFound) {
					selected = httpErr
				}
			default:
				all4xx = false
			}
			if !all4xx {
				break
			}
		}
		if all4xx && selected != nil {
			errCode := "invalid_input"
			switch selected.StatusCode {
			case http.StatusNotFound:
				errCode = "not_found"
			case http.StatusConflict:
				errCode = "conflict"
			}
			return selected.StatusCode, errCode, extractRPCCommandErrorDetail(selected, fallback), true
		}
	}
	return http.StatusBadGateway, "bad_gateway", fallback, false
}

func (s *Server) writeCommandError(w http.ResponseWriter, r *http.Request, msg string, err error) {
	if status, code, detail, handled := classifyCommandError(err, msg); handled {
		writeProblemReq(w, r, status, code, detail)
		return
	}
	s.writeBadGatewayError(w, r, msg, err)
}

func (s *Server) executeCommand(w http.ResponseWriter, r *http.Request, cmd domain.ExternalCommand, auditTarget string, auditPayload any, errMsg string) {
	actor := currentActor(r)
	if err := s.sendCommand(r.Context(), scopeOf(r), actor, cmd); err != nil {
		s.writeCommandError(w, r, errMsg, err)
		return
	}
	s.audit(r.Context(), actor, string(cmd.Kind), auditTarget, mustJSON(auditPayload))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleForceCheck(w http.ResponseWriter, r *http.Request) {
	var req targetRequest
	if !s.decodeTargetCommand(w, r, &req, &req) {
		return
	}
	obj := normalizeObjectType(req)
	cmd := domain.ExternalCommand{
		Kind: domain.CmdForceCheck, ObjectType: obj,
		HostName: req.HostName, ServiceDesc: req.ServiceDesc,
	}
	s.executeCommand(w, r, cmd, targetLabel(obj, req.HostName, req.ServiceDesc), req, "force check command failed")
}

func (s *Server) handleAcknowledge(w http.ResponseWriter, r *http.Request) {
	var req struct {
		targetRequest
		Comment    string     `json:"comment"`
		Sticky     bool       `json:"sticky"`
		Persistent bool       `json:"persistent"`
		Notify     bool       `json:"notify"`
		ExpireTime *time.Time `json:"expire_time"`
	}
	if !s.decodeTargetCommand(w, r, &req, &req.targetRequest) {
		return
	}
	var expiresAt *time.Time
	if req.ExpireTime != nil {
		t := req.ExpireTime.UTC()
		expiresAt = &t
	}
	obj := normalizeObjectType(req.targetRequest)
	cmd := domain.ExternalCommand{
		Kind: domain.CmdAcknowledge, ObjectType: obj,
		HostName: req.HostName, ServiceDesc: req.ServiceDesc,
		Comment: req.Comment, Sticky: req.Sticky,
		Persistent: req.Persistent, Notify: req.Notify,
		ExpiresAt: expiresAt,
	}
	s.executeCommand(w, r, cmd, targetLabel(obj, req.HostName, req.ServiceDesc), req, "acknowledge command failed")
}

func (s *Server) handleRemoveAck(w http.ResponseWriter, r *http.Request) {
	var req targetRequest
	if !s.decodeTargetCommand(w, r, &req, &req) {
		return
	}
	obj := normalizeObjectType(req)
	cmd := domain.ExternalCommand{
		Kind: domain.CmdRemoveAck, ObjectType: obj,
		HostName: req.HostName, ServiceDesc: req.ServiceDesc,
	}
	s.executeCommand(w, r, cmd, targetLabel(obj, req.HostName, req.ServiceDesc), req, "remove ack command failed")
}

func (s *Server) handleScheduleDowntime(w http.ResponseWriter, r *http.Request) {
	var req struct {
		targetRequest
		Comment         string     `json:"comment"`
		StartTime       *time.Time `json:"start_time"`
		EndTime         *time.Time `json:"end_time"`
		Fixed           *bool      `json:"fixed"`
		DurationSec     int64      `json:"duration_sec"`
		TriggerID       string     `json:"trigger_id"`
		HostAndServices bool       `json:"host_and_services"`
	}
	if !s.decodeTargetCommand(w, r, &req, &req.targetRequest) {
		return
	}
	now := s.nowTime().UTC()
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
	if req.DurationSec < 0 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "duration_sec must be non-negative")
		return
	}
	obj := normalizeObjectType(req.targetRequest)
	kind := domain.CmdScheduleDowntime
	if obj == domain.ObjectHost && req.HostAndServices {
		kind = domain.CmdScheduleHostSvcDowntime
	}
	cmd := domain.ExternalCommand{
		Kind: kind, ObjectType: obj,
		HostName: req.HostName, ServiceDesc: req.ServiceDesc,
		Comment: req.Comment, StartTime: &start, EndTime: &end, Timestamp: now,
		Fixed: req.Fixed, TriggerID: strings.TrimSpace(req.TriggerID),
	}
	if req.DurationSec > 0 {
		cmd.Duration = time.Duration(req.DurationSec) * time.Second
	}
	s.executeCommand(w, r, cmd, targetLabel(obj, req.HostName, req.ServiceDesc), req, "schedule downtime command failed")
}

func (s *Server) handleCancelDowntime(w http.ResponseWriter, r *http.Request) {
	if !s.ensureCommandsReady(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "downtime id is required")
		return
	}
	host := strings.TrimSpace(r.URL.Query().Get("host"))
	cmd := domain.ExternalCommand{
		Kind: domain.CmdCancelDowntime, HostName: host, TargetID: id,
	}
	s.executeCommand(w, r, cmd, id, nil, "cancel downtime command failed")
}

func (s *Server) handleAddComment(w http.ResponseWriter, r *http.Request) {
	var req struct {
		targetRequest
		Content    string `json:"content"`
		Persistent bool   `json:"persistent"`
	}
	if !s.decodeTargetCommand(w, r, &req, &req.targetRequest) {
		return
	}
	if strings.TrimSpace(req.Content) == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "content is required")
		return
	}
	obj := normalizeObjectType(req.targetRequest)
	cmd := domain.ExternalCommand{
		Kind: domain.CmdAddComment, ObjectType: obj,
		HostName: req.HostName, ServiceDesc: req.ServiceDesc,
		Comment: req.Content, Persistent: req.Persistent,
	}
	s.executeCommand(w, r, cmd, targetLabel(obj, req.HostName, req.ServiceDesc), req, "add comment command failed")
}

func (s *Server) handleDeleteComment(w http.ResponseWriter, r *http.Request) {
	if !s.ensureCommandsReady(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "comment id is required")
		return
	}
	host := strings.TrimSpace(r.URL.Query().Get("host"))
	cmd := domain.ExternalCommand{
		Kind: domain.CmdDeleteComment, HostName: host, TargetID: id,
	}
	s.executeCommand(w, r, cmd, id, nil, "delete comment command failed")
}

func (s *Server) handleToggle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		targetRequest
		Feature string `json:"feature"` // "checks" | "notifications" | "passive_checks" | "event_handler" | "flap_detection"
		Enabled bool   `json:"enabled"`
	}
	if !s.decodeTargetCommand(w, r, &req, &req.targetRequest) {
		return
	}
	var kind domain.ExternalCommandKind
	switch strings.ToLower(req.Feature) {
	case "checks":
		if req.Enabled {
			kind = domain.CmdEnableChecks
		} else {
			kind = domain.CmdDisableChecks
		}
	case "notifications":
		if req.Enabled {
			kind = domain.CmdEnableNotifications
		} else {
			kind = domain.CmdDisableNotifications
		}
	case "passive_checks":
		if req.Enabled {
			kind = domain.CmdEnablePassiveChecks
		} else {
			kind = domain.CmdDisablePassiveChecks
		}
	case "event_handler":
		if req.Enabled {
			kind = domain.CmdEnableEventHandler
		} else {
			kind = domain.CmdDisableEventHandler
		}
	case "flap_detection":
		if req.Enabled {
			kind = domain.CmdEnableFlapDetection
		} else {
			kind = domain.CmdDisableFlapDetection
		}
	default:
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "feature must be 'checks', 'notifications', 'passive_checks', 'event_handler', or 'flap_detection'")
		return
	}
	obj := normalizeObjectType(req.targetRequest)
	cmd := domain.ExternalCommand{
		Kind: kind, ObjectType: obj, HostName: req.HostName, ServiceDesc: req.ServiceDesc,
	}
	s.executeCommand(w, r, cmd, targetLabel(obj, req.HostName, req.ServiceDesc), req, "toggle feature command failed")
}

func (s *Server) handlePassive(w http.ResponseWriter, r *http.Request) {
	if !s.ensureCommandsReady(w, r) {
		return
	}
	var req rpc.PassiveCheckRequest
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeErrorWithCode(w, r, err, "invalid_input", "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.HostName) == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "host_name is required")
		return
	}
	if req.ExitCode < 0 || req.ExitCode > 3 {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "exit_code must be between 0 and 3")
		return
	}
	if strings.TrimSpace(req.Output) == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "output is required")
		return
	}
	objType := domain.ObjectHost
	if req.ServiceDesc != "" {
		objType = domain.ObjectService
	}
	passiveCmd := domain.ExternalCommand{
		Kind:        domain.CmdPassiveCheckResult,
		ObjectType:  objType,
		HostName:    req.HostName,
		ServiceDesc: req.ServiceDesc,
	}
	if !scopeOf(r).AllowsCommand(passiveCmd) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "target is outside your contact scope")
		return
	}
	actor := currentActor(r)
	req.Author = actor
	if err := s.commands.SubmitPassive(r.Context(), req); err != nil {
		s.writeCommandError(w, r, "passive check submission failed", err)
		return
	}
	s.cgiState.forget()
	target := req.HostName
	if req.ServiceDesc != "" {
		target += "/" + req.ServiceDesc
	}
	s.audit(r.Context(), actor, "PASSIVE_CHECK_RESULT", target, mustJSON(map[string]any{
		"host_name":    req.HostName,
		"service_desc": req.ServiceDesc,
		"exit_code":    req.ExitCode,
		"output":       redact.SecretOutputString(req.Output),
		"long_output":  redact.SecretOutputString(req.LongOutput),
		"perfdata_raw": redact.SecretOutputString(req.PerfdataRaw),
		"author":       actor,
	}))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
