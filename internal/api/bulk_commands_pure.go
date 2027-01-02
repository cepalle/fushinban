// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/redact"
)

const (
	maxBulkCommandTargets = 500
	bulkCommandWorkers    = 8

	bulkActionAcknowledge          = "acknowledge"
	bulkActionDowntime             = "downtime"
	bulkActionForceCheck           = "force_check"
	bulkActionEnableNotifications  = "enable_notifications"
	bulkActionDisableNotifications = "disable_notifications"
	bulkActionEnableChecks         = "enable_checks"
	bulkActionDisableChecks        = "disable_checks"

	bulkResultStatusOK     = "ok"
	bulkResultStatusFailed = "failed"
	bulkResultStatusDenied = "denied"
)

// BulkCommandTarget identifies a host (when ServiceDesc is empty) or service target in a bulk batch.
type BulkCommandTarget struct {
	HostName    string `json:"host_name"`
	ServiceDesc string `json:"service_desc,omitempty"`
}

// BulkCommandRequest applies one operator command across 1..500 targets in a single HTTP request.
type BulkCommandRequest struct {
	Action      string              `json:"action"`
	Targets     []BulkCommandTarget `json:"targets"`
	Comment     string              `json:"comment,omitempty"`
	Sticky      bool                `json:"sticky,omitempty"`
	Notify      bool                `json:"notify,omitempty"`
	Persistent  bool                `json:"persistent,omitempty"`
	ExpireTime  *time.Time          `json:"expire_time,omitempty"`
	StartTime   *time.Time          `json:"start_time,omitempty"`
	EndTime     *time.Time          `json:"end_time,omitempty"`
	DurationSec *int64              `json:"duration_sec,omitempty"`
	Duration    int64               `json:"duration,omitempty"`
	Fixed       *bool               `json:"fixed,omitempty"`
}

// BulkCommandResult reports the per-target execution result within a bulk command batch.
type BulkCommandResult struct {
	HostName    string `json:"host_name"`
	ServiceDesc string `json:"service_desc,omitempty"`
	Status      string `json:"status"` // "ok" | "failed" | "denied"
	Error       string `json:"error,omitempty"`
}

// BulkCommandResponse summarizes the outcome of POST /api/v1/commands/bulk.
type BulkCommandResponse struct {
	Action    string              `json:"action"`
	Requested int                 `json:"requested"`
	Succeeded int                 `json:"succeeded"`
	Failed    int                 `json:"failed"`
	Denied    int                 `json:"denied"`
	Results   []BulkCommandResult `json:"results"`
}

type bulkCommandPlanEntry struct {
	Index   int
	Target  BulkCommandTarget
	Command domain.ExternalCommand
	Allowed bool
}

type bulkCommandPlan struct {
	Action       string
	Entries      []bulkCommandPlanEntry
	AllowedCount int
	DeniedCount  int
}

type bulkCommandProblem struct {
	Status int
	Code   string
	Detail string
}

func parseBulkCommandAction(raw string) (string, domain.ExternalCommandKind, bool) {
	action := strings.ToLower(strings.TrimSpace(raw))
	switch action {
	case bulkActionAcknowledge:
		return action, domain.CmdAcknowledge, true
	case bulkActionDowntime:
		return action, domain.CmdScheduleDowntime, true
	case bulkActionForceCheck:
		return action, domain.CmdForceCheck, true
	case bulkActionEnableNotifications:
		return action, domain.CmdEnableNotifications, true
	case bulkActionDisableNotifications:
		return action, domain.CmdDisableNotifications, true
	case bulkActionEnableChecks:
		return action, domain.CmdEnableChecks, true
	case bulkActionDisableChecks:
		return action, domain.CmdDisableChecks, true
	default:
		return "", "", false
	}
}

// planBulkCommands validates a BulkCommandRequest, deduplicates targets while preserving
// first-seen order, strictly enforces the caller's catalog.Scope, and constructs exact
// domain.ExternalCommand payloads for allowed targets.
func planBulkCommands(req BulkCommandRequest, scope *catalog.Scope, now time.Time) (bulkCommandPlan, *bulkCommandProblem) {
	action, kind, ok := parseBulkCommandAction(req.Action)
	if !ok {
		return bulkCommandPlan{}, &bulkCommandProblem{
			Status: 400,
			Code:   "invalid_input",
			Detail: "action must be one of acknowledge, downtime, force_check, enable_notifications, disable_notifications, enable_checks, or disable_checks",
		}
	}
	if len(req.Targets) == 0 {
		return bulkCommandPlan{}, &bulkCommandProblem{
			Status: 400,
			Code:   "invalid_input",
			Detail: "targets must contain between 1 and 500 items",
		}
	}
	if len(req.Targets) > maxBulkCommandTargets {
		return bulkCommandPlan{}, &bulkCommandProblem{
			Status: 400,
			Code:   "invalid_input",
			Detail: fmt.Sprintf("targets must contain at most %d items", maxBulkCommandTargets),
		}
	}
	if req.DurationSec != nil && *req.DurationSec < 0 {
		return bulkCommandPlan{}, &bulkCommandProblem{
			Status: 400,
			Code:   "invalid_input",
			Detail: "duration_sec must be non-negative",
		}
	}
	if req.Duration < 0 {
		return bulkCommandPlan{}, &bulkCommandProblem{
			Status: 400,
			Code:   "invalid_input",
			Detail: "duration must be non-negative",
		}
	}
	effectiveDurationSec := req.Duration
	if req.DurationSec != nil {
		effectiveDurationSec = *req.DurationSec
	}

	nowUTC := now.UTC()
	var dtStart, dtEnd time.Time
	if action == bulkActionDowntime {
		dtStart = nowUTC
		if req.StartTime != nil {
			dtStart = req.StartTime.UTC()
		}
		dtEnd = dtStart.Add(defaultDowntimeMinutes * time.Minute)
		if req.EndTime != nil {
			dtEnd = req.EndTime.UTC()
		}
		if !dtEnd.After(dtStart) {
			return bulkCommandPlan{}, &bulkCommandProblem{
				Status: 400,
				Code:   "invalid_time_range",
				Detail: "end_time must be after start_time",
			}
		}
	}

	plan := bulkCommandPlan{
		Action:  action,
		Entries: make([]bulkCommandPlanEntry, 0, len(req.Targets)),
	}
	seen := make(map[BulkCommandTarget]struct{}, len(req.Targets))

	for i, raw := range req.Targets {
		host := strings.TrimSpace(raw.HostName)
		if host == "" {
			return bulkCommandPlan{}, &bulkCommandProblem{
				Status: 400,
				Code:   "invalid_input",
				Detail: fmt.Sprintf("targets[%d].host_name is required", i),
			}
		}
		target := BulkCommandTarget{
			HostName:    host,
			ServiceDesc: strings.TrimSpace(raw.ServiceDesc),
		}
		if _, dup := seen[target]; dup {
			continue
		}
		seen[target] = struct{}{}

		objType := domain.ObjectHost
		if target.ServiceDesc != "" {
			objType = domain.ObjectService
		}
		cmd := domain.ExternalCommand{
			Kind:        kind,
			ObjectType:  objType,
			HostName:    target.HostName,
			ServiceDesc: target.ServiceDesc,
			Timestamp:   nowUTC,
		}
		switch action {
		case bulkActionAcknowledge:
			cmd.Comment = req.Comment
			cmd.Sticky = req.Sticky
			cmd.Notify = req.Notify
			cmd.Persistent = req.Persistent
			if req.ExpireTime != nil && !req.ExpireTime.IsZero() {
				exp := req.ExpireTime.UTC()
				cmd.ExpiresAt = &exp
			}
		case bulkActionDowntime:
			startCopy := dtStart
			endCopy := dtEnd
			cmd.Comment = req.Comment
			cmd.StartTime = &startCopy
			cmd.EndTime = &endCopy
			if req.Fixed != nil {
				fixedCopy := *req.Fixed
				cmd.Fixed = &fixedCopy
			}
			if effectiveDurationSec > 0 {
				cmd.Duration = time.Duration(effectiveDurationSec) * time.Second
			}
		default:
		}

		allowed := scope != nil && scope.AllowsCommand(cmd)
		if allowed {
			plan.AllowedCount++
		} else {
			plan.DeniedCount++
		}
		plan.Entries = append(plan.Entries, bulkCommandPlanEntry{
			Index:   len(plan.Entries),
			Target:  target,
			Command: cmd,
			Allowed: allowed,
		})
	}
	return plan, nil
}

// buildBulkCommandAuditDetails constructs a secret-hygienic audit payload capturing the
// deduplicated target list, redacted comment, and downtime/ack expiry timestamps.
func buildBulkCommandAuditDetails(
	plan bulkCommandPlan,
	req BulkCommandRequest,
	actor string,
	res BulkCommandResponse,
) map[string]any {
	targets := make([]string, len(plan.Entries))
	for i, entry := range plan.Entries {
		targets[i] = targetLabel(entry.Command.ObjectType, entry.Target.HostName, entry.Target.ServiceDesc)
	}
	details := map[string]any{
		"action":    plan.Action,
		"actor":     actor,
		"requested": res.Requested,
		"succeeded": res.Succeeded,
		"failed":    res.Failed,
		"denied":    res.Denied,
		"targets":   targets,
	}
	if req.Comment != "" {
		details["comment"] = redact.SecretOutputString(req.Comment)
	}
	if plan.Action == bulkActionDowntime && len(plan.Entries) > 0 {
		if st := plan.Entries[0].Command.StartTime; st != nil {
			details["start_time"] = st.UTC().Format(time.RFC3339)
		}
		if et := plan.Entries[0].Command.EndTime; et != nil {
			details["end_time"] = et.UTC().Format(time.RFC3339)
		}
	} else {
		if req.StartTime != nil && !req.StartTime.IsZero() {
			details["start_time"] = req.StartTime.UTC().Format(time.RFC3339)
		}
		if req.EndTime != nil && !req.EndTime.IsZero() {
			details["end_time"] = req.EndTime.UTC().Format(time.RFC3339)
		}
	}
	if req.ExpireTime != nil && !req.ExpireTime.IsZero() {
		details["expire_time"] = req.ExpireTime.UTC().Format(time.RFC3339)
	}
	return details
}
