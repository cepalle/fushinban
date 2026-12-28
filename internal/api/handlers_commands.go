// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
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

func (s *Server) handleForceCheck(w http.ResponseWriter, r *http.Request) {
	var req targetRequest
	if err := decodeJSON(r, &req); err != nil || req.HostName == "" {
		writeProblem(w, http.StatusBadRequest, "host_name is required")
		return
	}
	obj := normalizeObjectType(req)
	actor := currentClaims(r).Username
	cmd := domain.ExternalCommand{
		Kind: domain.CmdForceCheck, ObjectType: obj,
		HostName: req.HostName, ServiceDesc: req.ServiceDesc,
		Author: actor, Timestamp: time.Now().UTC(),
	}
	if err := s.broker.SendCommand(r.Context(), cmd); err != nil {
		writeProblem(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = s.store.AppendAudit(r.Context(), actor, string(cmd.Kind), targetLabel(obj, req.HostName, req.ServiceDesc), mustJSON(req))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAcknowledge(w http.ResponseWriter, r *http.Request) {
	var req struct {
		targetRequest
		Comment    string `json:"comment"`
		Sticky     bool   `json:"sticky"`
		Persistent bool   `json:"persistent"`
		Notify     bool   `json:"notify"`
	}
	if err := decodeJSON(r, &req); err != nil || req.HostName == "" {
		writeProblem(w, http.StatusBadRequest, "host_name is required")
		return
	}
	obj := normalizeObjectType(req.targetRequest)
	actor := currentClaims(r).Username
	cmd := domain.ExternalCommand{
		Kind: domain.CmdAcknowledge, ObjectType: obj,
		HostName: req.HostName, ServiceDesc: req.ServiceDesc,
		Author: actor, Comment: req.Comment,
		Sticky: req.Sticky, Persistent: req.Persistent, Notify: req.Notify,
		Timestamp: time.Now().UTC(),
	}
	if err := s.broker.SendCommand(r.Context(), cmd); err != nil {
		writeProblem(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = s.store.AppendAudit(r.Context(), actor, string(cmd.Kind), targetLabel(obj, req.HostName, req.ServiceDesc), mustJSON(req))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRemoveAck(w http.ResponseWriter, r *http.Request) {
	var req targetRequest
	if err := decodeJSON(r, &req); err != nil || req.HostName == "" {
		writeProblem(w, http.StatusBadRequest, "host_name is required")
		return
	}
	obj := normalizeObjectType(req)
	actor := currentClaims(r).Username
	cmd := domain.ExternalCommand{
		Kind: domain.CmdRemoveAck, ObjectType: obj,
		HostName: req.HostName, ServiceDesc: req.ServiceDesc,
		Author: actor, Timestamp: time.Now().UTC(),
	}
	if err := s.broker.SendCommand(r.Context(), cmd); err != nil {
		writeProblem(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = s.store.AppendAudit(r.Context(), actor, string(cmd.Kind), targetLabel(obj, req.HostName, req.ServiceDesc), mustJSON(req))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleScheduleDowntime(w http.ResponseWriter, r *http.Request) {
	var req struct {
		targetRequest
		Comment   string     `json:"comment"`
		StartTime *time.Time `json:"start_time"`
		EndTime   *time.Time `json:"end_time"`
	}
	if err := decodeJSON(r, &req); err != nil || req.HostName == "" {
		writeProblem(w, http.StatusBadRequest, "host_name is required")
		return
	}
	obj := normalizeObjectType(req.targetRequest)
	actor := currentClaims(r).Username
	now := time.Now().UTC()
	start := now
	if req.StartTime != nil {
		start = req.StartTime.UTC()
	}
	end := start.Add(2 * time.Hour)
	if req.EndTime != nil {
		end = req.EndTime.UTC()
	}
	cmd := domain.ExternalCommand{
		Kind: domain.CmdScheduleDowntime, ObjectType: obj,
		HostName: req.HostName, ServiceDesc: req.ServiceDesc,
		Author: actor, Comment: req.Comment,
		StartTime: &start, EndTime: &end, Timestamp: now,
	}
	if err := s.broker.SendCommand(r.Context(), cmd); err != nil {
		writeProblem(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = s.store.AppendAudit(r.Context(), actor, string(cmd.Kind), targetLabel(obj, req.HostName, req.ServiceDesc), mustJSON(req))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleCancelDowntime(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	host := r.URL.Query().Get("host")
	actor := currentClaims(r).Username
	cmd := domain.ExternalCommand{
		Kind: domain.CmdCancelDowntime, HostName: host, TargetID: id,
		Author: actor, Timestamp: time.Now().UTC(),
	}
	if err := s.broker.SendCommand(r.Context(), cmd); err != nil {
		writeProblem(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = s.store.AppendAudit(r.Context(), actor, string(cmd.Kind), id, nil)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAddComment(w http.ResponseWriter, r *http.Request) {
	var req struct {
		targetRequest
		Content    string `json:"content"`
		Persistent bool   `json:"persistent"`
	}
	if err := decodeJSON(r, &req); err != nil || req.HostName == "" || strings.TrimSpace(req.Content) == "" {
		writeProblem(w, http.StatusBadRequest, "host_name and content are required")
		return
	}
	obj := normalizeObjectType(req.targetRequest)
	actor := currentClaims(r).Username
	cmd := domain.ExternalCommand{
		Kind: domain.CmdAddComment, ObjectType: obj,
		HostName: req.HostName, ServiceDesc: req.ServiceDesc,
		Author: actor, Comment: req.Content, Persistent: req.Persistent,
		Timestamp: time.Now().UTC(),
	}
	if err := s.broker.SendCommand(r.Context(), cmd); err != nil {
		writeProblem(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = s.store.AppendAudit(r.Context(), actor, string(cmd.Kind), targetLabel(obj, req.HostName, req.ServiceDesc), mustJSON(req))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteComment(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	host := r.URL.Query().Get("host")
	actor := currentClaims(r).Username
	cmd := domain.ExternalCommand{
		Kind: domain.CmdDeleteComment, HostName: host, TargetID: id,
		Author: actor, Timestamp: time.Now().UTC(),
	}
	if err := s.broker.SendCommand(r.Context(), cmd); err != nil {
		writeProblem(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = s.store.AppendAudit(r.Context(), actor, string(cmd.Kind), id, nil)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleToggle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		targetRequest
		Feature string `json:"feature"` // "checks" | "notifications"
		Enabled bool   `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil || req.HostName == "" {
		writeProblem(w, http.StatusBadRequest, "host_name and feature are required")
		return
	}
	obj := normalizeObjectType(req.targetRequest)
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
	default:
		writeProblem(w, http.StatusBadRequest, "feature must be 'checks' or 'notifications'")
		return
	}
	actor := currentClaims(r).Username
	cmd := domain.ExternalCommand{
		Kind: kind, ObjectType: obj, HostName: req.HostName, ServiceDesc: req.ServiceDesc,
		Author: actor, Timestamp: time.Now().UTC(),
	}
	if err := s.broker.SendCommand(r.Context(), cmd); err != nil {
		writeProblem(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = s.store.AppendAudit(r.Context(), actor, string(kind), targetLabel(obj, req.HostName, req.ServiceDesc), mustJSON(req))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePassive(w http.ResponseWriter, r *http.Request) {
	var req rpc.PassiveCheckRequest
	if err := decodeJSON(r, &req); err != nil || req.HostName == "" {
		writeProblem(w, http.StatusBadRequest, "host_name is required")
		return
	}
	actor := currentClaims(r).Username
	req.Author = actor
	if err := s.broker.SubmitPassive(r.Context(), req); err != nil {
		writeProblem(w, http.StatusBadGateway, err.Error())
		return
	}
	target := req.HostName
	if req.ServiceDesc != "" {
		target += "/" + req.ServiceDesc
	}
	_ = s.store.AppendAudit(r.Context(), actor, "PASSIVE_CHECK_RESULT", target, mustJSON(req))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
