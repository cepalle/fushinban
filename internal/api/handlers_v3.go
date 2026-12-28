// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/packs"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

type configFileBroker interface {
	ListConfigFiles(ctx context.Context) ([]domain.ConfigFileEntry, error)
	GetConfigFile(ctx context.Context, relPath string) (*domain.ConfigFileEntry, error)
	SaveConfigFile(ctx context.Context, req rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error)
	DeleteConfigFile(ctx context.Context, relPath string) error
}

type globalCommandBroker interface {
	SendGlobalCommand(ctx context.Context, cmd domain.ExternalCommand) error
}

func (s *Server) configFileClient() configFileBroker {
	if s.configFiles != nil {
		return s.configFiles
	}
	if s.broker == nil {
		return nil
	}
	var b any = s.broker
	cf, ok := b.(configFileBroker)
	if !ok {
		return nil
	}
	return cf
}

func (s *Server) sendGlobalCommand(ctx context.Context, cmd domain.ExternalCommand) error {
	if s.globalCmds != nil {
		return s.globalCmds.SendGlobalCommand(ctx, cmd)
	}
	if s.broker == nil {
		return errors.New("broker is not configured")
	}
	var b any = s.broker
	if gb, ok := b.(globalCommandBroker); ok {
		return gb.SendGlobalCommand(ctx, cmd)
	}
	return s.broker.SendCommand(ctx, cmd)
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
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "http 404") ||
		strings.Contains(msg, "not found") ||
		strings.Contains(msg, "no such file")
}

func extractErrorDetail(err error, fallback string) string {
	if strings.TrimSpace(fallback) != "" {
		return strings.TrimSpace(fallback)
	}
	if err == nil {
		return "configuration rejected"
	}
	raw := err.Error()
	if idx := strings.Index(raw, ": {"); idx >= 0 {
		var body struct {
			Message string `json:"message"`
			Error   string `json:"error"`
			Detail  string `json:"detail"`
		}
		if json.Unmarshal([]byte(raw[idx+2:]), &body) == nil {
			switch {
			case strings.TrimSpace(body.Message) != "":
				return strings.TrimSpace(body.Message)
			case strings.TrimSpace(body.Error) != "":
				return strings.TrimSpace(body.Error)
			case strings.TrimSpace(body.Detail) != "":
				return strings.TrimSpace(body.Detail)
			}
		}
	}
	return raw
}

// --- Contact Downtimes ---

func (s *Server) handleListContactDowntimes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	contact := strings.TrimSpace(q.Get("contact"))
	activeParam := strings.ToLower(strings.TrimSpace(q.Get("active")))
	activeOnly := activeParam == "true" || activeParam == "1"

	items, err := s.store.ListContactDowntimes(r.Context(), contact, activeOnly)
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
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
	if err := decodeJSON(r, &req); err != nil {
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	}
	req.ContactName = strings.TrimSpace(req.ContactName)
	if req.ContactName == "" {
		writeProblem(w, http.StatusBadRequest, "contact_name is required")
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
		writeProblem(w, http.StatusBadRequest, "end_time must be after start_time")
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
		writeProblem(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = s.store.AppendAudit(r.Context(), actor, string(domain.CmdScheduleContactDowntime), req.ContactName, mustJSON(req))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleCancelContactDowntime(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeProblem(w, http.StatusBadRequest, "downtime id is required")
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
		writeProblem(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = s.store.AppendAudit(r.Context(), actor, string(domain.CmdCancelContactDowntime), id, nil)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Classic Nagios/Shinken Raw External Command ---

func (s *Server) handleRawExternalCommand(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Command string `json:"command"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	}
	actor := currentActor(r)
	cmd, err := config.ParseExternalCommand(req.Command, actor)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	}

	switch {
	case cmd.Kind == domain.CmdPassiveCheckResult:
		if s.broker == nil {
			writeProblem(w, http.StatusServiceUnavailable, "broker is not configured")
			return
		}
		if err := s.broker.SubmitPassive(r.Context(), rpc.PassiveCheckRequest{
			HostName:    cmd.HostName,
			ServiceDesc: cmd.ServiceDesc,
			ExitCode:    cmd.ExitCode,
			Output:      cmd.Output,
			PerfdataRaw: cmd.PerfdataRaw,
			Author:      cmd.Author,
		}); err != nil {
			writeProblem(w, http.StatusBadGateway, err.Error())
			return
		}
	case cmd.Kind == domain.CmdScheduleContactDowntime || cmd.Kind == domain.CmdCancelContactDowntime || cmd.HostName == "":
		if err := s.sendGlobalCommand(r.Context(), cmd); err != nil {
			writeProblem(w, http.StatusBadGateway, err.Error())
			return
		}
	default:
		if s.broker == nil {
			writeProblem(w, http.StatusServiceUnavailable, "broker is not configured")
			return
		}
		if err := s.broker.SendCommand(r.Context(), cmd); err != nil {
			writeProblem(w, http.StatusBadGateway, err.Error())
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

	_ = s.store.AppendAudit(r.Context(), actor, "RAW_EXTERNAL_COMMAND", target, mustJSON(map[string]any{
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
		writeProblem(w, http.StatusServiceUnavailable, "config file editor is not supported by broker")
		return
	}
	files, err := cf.ListConfigFiles(r.Context())
	if err != nil {
		writeProblem(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"files": nonNilSlice(files),
	})
}

func (s *Server) handleGetConfigFile(w http.ResponseWriter, r *http.Request) {
	cf := s.configFileClient()
	if cf == nil {
		writeProblem(w, http.StatusServiceUnavailable, "config file editor is not supported by broker")
		return
	}
	relPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if relPath == "" {
		writeProblem(w, http.StatusBadRequest, "path query parameter is required")
		return
	}
	entry, err := cf.GetConfigFile(r.Context(), relPath)
	if err != nil {
		if isNotFoundErr(err) {
			writeProblem(w, http.StatusNotFound, extractErrorDetail(err, ""))
			return
		}
		if strings.Contains(strings.ToLower(err.Error()), "http 400") {
			writeProblem(w, http.StatusBadRequest, extractErrorDetail(err, ""))
			return
		}
		writeProblem(w, http.StatusBadGateway, err.Error())
		return
	}
	if entry == nil {
		writeProblem(w, http.StatusNotFound, "config file not found")
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (s *Server) handleSaveConfigFile(w http.ResponseWriter, r *http.Request) {
	cf := s.configFileClient()
	if cf == nil {
		writeProblem(w, http.StatusServiceUnavailable, "config file editor is not supported by broker")
		return
	}
	var req struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Message string `json:"message"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Path = strings.TrimSpace(req.Path)
	if req.Path == "" {
		writeProblem(w, http.StatusBadRequest, "path is required")
		return
	}
	actor := currentActor(r)
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		msg = "Update " + req.Path
	}

	resp, err := cf.SaveConfigFile(r.Context(), rpc.SaveConfigFileRequest{
		Path:    req.Path,
		Content: req.Content,
		Author:  actor,
		Message: msg,
	})
	if err != nil || !resp.OK {
		writeProblem(w, http.StatusUnprocessableEntity, extractErrorDetail(err, resp.Message))
		return
	}

	savedPath := resp.Path
	if savedPath == "" {
		savedPath = req.Path
	}
	now := time.Now().UTC()
	_, _ = s.store.SaveConfigRevision(r.Context(), domain.ConfigRevision{
		Path:            savedPath,
		Content:         req.Content,
		PreviousContent: resp.PreviousContent,
		Author:          actor,
		Message:         msg,
		SHA256:          resp.SHA256,
		CreatedAt:       now,
	})
	_ = s.store.AppendAudit(r.Context(), actor, "SAVE_CONFIG_FILE", savedPath, mustJSON(map[string]any{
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
		writeProblem(w, http.StatusServiceUnavailable, "config file editor is not supported by broker")
		return
	}
	relPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if relPath == "" {
		writeProblem(w, http.StatusBadRequest, "path query parameter is required")
		return
	}

	var prevContent string
	if existing, err := cf.GetConfigFile(r.Context(), relPath); err == nil && existing != nil {
		prevContent = existing.Content
	}

	if err := cf.DeleteConfigFile(r.Context(), relPath); err != nil {
		if isNotFoundErr(err) {
			writeProblem(w, http.StatusNotFound, extractErrorDetail(err, ""))
			return
		}
		writeProblem(w, http.StatusUnprocessableEntity, extractErrorDetail(err, ""))
		return
	}

	actor := currentActor(r)
	if prevContent != "" {
		_, _ = s.store.SaveConfigRevision(r.Context(), domain.ConfigRevision{
			Path:            relPath,
			Content:         "",
			PreviousContent: prevContent,
			Author:          actor,
			Message:         "Delete " + relPath,
			CreatedAt:       time.Now().UTC(),
		})
	}
	_ = s.store.AppendAudit(r.Context(), actor, "DELETE_CONFIG_FILE", relPath, nil)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleListConfigRevisions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	relPath := strings.TrimSpace(q.Get("path"))
	limit := 50
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		if parsed, err := strconv.Atoi(rawLimit); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	revs, err := s.store.ListConfigRevisions(r.Context(), relPath, limit)
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, nonNilSlice(revs))
}

func (s *Server) handleRollbackConfigRevision(w http.ResponseWriter, r *http.Request) {
	cf := s.configFileClient()
	if cf == nil {
		writeProblem(w, http.StatusServiceUnavailable, "config file editor is not supported by broker")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeProblem(w, http.StatusBadRequest, "invalid revision id")
		return
	}
	rev, err := s.store.GetConfigRevision(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, http.StatusNotFound, "config revision not found")
			return
		}
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}

	targetContent := rev.Content
	current, getErr := cf.GetConfigFile(r.Context(), rev.Path)
	if getErr == nil && current != nil {
		if current.Content == rev.Content && rev.PreviousContent != "" {
			targetContent = rev.PreviousContent
		}
	} else if rev.Content == "" && rev.PreviousContent != "" {
		targetContent = rev.PreviousContent
	}

	actor := currentActor(r)
	rollbackMsg := fmt.Sprintf("Rollback revision #%d", rev.ID)
	resp, err := cf.SaveConfigFile(r.Context(), rpc.SaveConfigFileRequest{
		Path:    rev.Path,
		Content: targetContent,
		Author:  actor,
		Message: rollbackMsg,
	})
	if err != nil || !resp.OK {
		writeProblem(w, http.StatusUnprocessableEntity, extractErrorDetail(err, resp.Message))
		return
	}

	savedPath := resp.Path
	if savedPath == "" {
		savedPath = rev.Path
	}
	_, _ = s.store.SaveConfigRevision(r.Context(), domain.ConfigRevision{
		Path:            savedPath,
		Content:         targetContent,
		PreviousContent: resp.PreviousContent,
		Author:          actor,
		Message:         rollbackMsg,
		SHA256:          resp.SHA256,
		CreatedAt:       time.Now().UTC(),
	})
	_ = s.store.AppendAudit(r.Context(), actor, "ROLLBACK_CONFIG_FILE", savedPath, mustJSON(map[string]any{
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
	if err := decodeJSON(r, &req); err != nil {
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	}

	if req.Apply {
		claims := currentClaims(r)
		if claims == nil || claims.Role != "admin" {
			writeProblem(w, http.StatusForbidden, "admin role required to import migrated configuration into live Arbiter")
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
	opts := config.MigrateOptions{
		ConvertPlugins:    convertPlugins,
		IncludeSatellites: targetMode == "cluster",
		TargetMode:        targetMode,
	}

	var (
		report *config.MigrationReport
		err    error
	)
	if len(req.Files) > 0 {
		report, err = config.MigrateLegacyFiles(req.Files, opts)
	} else {
		if strings.TrimSpace(req.Content) == "" {
			writeProblem(w, http.StatusBadRequest, "either content or files map is required")
			return
		}
		fname := strings.TrimSpace(req.Filename)
		if fname == "" {
			fname = "legacy.cfg"
		}
		report, err = config.MigrateLegacyText(fname, req.Content, opts)
	}
	if err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, err.Error())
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
		writeProblem(w, http.StatusServiceUnavailable, "config file editor is not supported by broker")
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
		writeProblem(w, http.StatusUnprocessableEntity, extractErrorDetail(saveErr, resp.Message))
		return
	}

	savedPath := resp.Path
	if savedPath == "" {
		savedPath = targetPath
	}
	_, _ = s.store.SaveConfigRevision(r.Context(), domain.ConfigRevision{
		Path:            savedPath,
		Content:         report.CombinedCfg,
		PreviousContent: resp.PreviousContent,
		Author:          actor,
		Message:         msg,
		SHA256:          resp.SHA256,
		CreatedAt:       time.Now().UTC(),
	})
	_ = s.store.AppendAudit(r.Context(), actor, "MIGRATE_LEGACY_CONFIG", savedPath, mustJSON(map[string]any{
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
	list := packs.List()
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
		writeProblem(w, http.StatusServiceUnavailable, "config file editor is not supported by broker")
		return
	}
	name := strings.ToLower(strings.TrimSpace(r.PathValue("name")))
	filename, content, ok := packs.RenderPackFile(name)
	if !ok {
		writeProblem(w, http.StatusNotFound, fmt.Sprintf("monitoring pack %q not found", name))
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
		writeProblem(w, http.StatusUnprocessableEntity, extractErrorDetail(err, resp.Message))
		return
	}

	savedPath := resp.Path
	if savedPath == "" {
		savedPath = relPath
	}
	_, _ = s.store.SaveConfigRevision(r.Context(), domain.ConfigRevision{
		Path:            savedPath,
		Content:         content,
		PreviousContent: resp.PreviousContent,
		Author:          actor,
		Message:         msg,
		SHA256:          resp.SHA256,
		CreatedAt:       time.Now().UTC(),
	})
	_ = s.store.AppendAudit(r.Context(), actor, "INSTALL_PACK", name, mustJSON(map[string]any{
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
	stats, err := s.store.GetRetentionStats(r.Context())
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleMaintenancePrune(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PerfdataDays     int `json:"perfdata_days"`
		HourlyRollupDays int `json:"hourly_rollup_days"`
		HistoryDays      int `json:"history_days"`
		NotificationDays int `json:"notification_days"`
		AuditDays        int `json:"audit_days"`
	}
	if r.Body != nil {
		if err := decodeJSON(r, &req); err != nil && !errors.Is(err, io.EOF) {
			writeProblem(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	policy := store.DefaultRetentionPolicy()
	if req.PerfdataDays > 0 {
		policy.PerfdataDays = req.PerfdataDays
	}
	if req.HourlyRollupDays > 0 {
		policy.HourlyRollupDays = req.HourlyRollupDays
	}
	if req.HistoryDays > 0 {
		policy.HistoryDays = req.HistoryDays
	}
	if req.NotificationDays > 0 {
		policy.NotificationDays = req.NotificationDays
	}
	if req.AuditDays > 0 {
		policy.AuditDays = req.AuditDays
	}

	stats, err := s.store.RunRetentionMaintenance(r.Context(), policy)
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.store.AppendAudit(r.Context(), currentActor(r), "RUN_RETENTION_MAINTENANCE", "store", mustJSON(map[string]any{
		"policy":             policy,
		"pruned_last_run":    stats.PrunedLastRun,
		"rolled_up_last_run": stats.RolledUpLastRun,
	}))
	writeJSON(w, http.StatusOK, stats)
}
