// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

type failingCommandBroker struct {
	*contactScopeBroker
	failHost string
	failErr  error
}

func (b *failingCommandBroker) SendCommand(ctx context.Context, cmd domain.ExternalCommand) error {
	if cmd.HostName == b.failHost {
		return b.failErr
	}
	return b.contactScopeBroker.SendCommand(ctx, cmd)
}

func TestBulkCommands_RBACScopeValidationAndAudit(t *testing.T) {
	srv, st, br, tokens := setupContactScopeTestServer(t)
	ctx := context.Background()

	// 1. Viewer is strictly rejected with 403.
	recViewer := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/bulk", tokens["alice_viewer"], map[string]any{
		"action":  "force_check",
		"targets": []map[string]any{{"host_name": "host-a"}},
	})
	if recViewer.Code != http.StatusForbidden {
		t.Fatalf("viewer expected 403, got %d: %s", recViewer.Code, recViewer.Body.String())
	}

	// 2. Empty targets and >500 targets rejected with 400 Problem Details.
	recEmpty := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/bulk", tokens["op_global"], map[string]any{
		"action":  "force_check",
		"targets": []map[string]any{},
	})
	if recEmpty.Code != http.StatusBadRequest {
		t.Fatalf("empty targets expected 400, got %d: %s", recEmpty.Code, recEmpty.Body.String())
	}

	tooMany := make([]map[string]any, 501)
	for i := range tooMany {
		tooMany[i] = map[string]any{"host_name": fmt.Sprintf("h-%03d", i)}
	}
	recTooMany := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/bulk", tokens["op_global"], map[string]any{
		"action":  "force_check",
		"targets": tooMany,
	})
	if recTooMany.Code != http.StatusBadRequest {
		t.Fatalf("501 targets expected 400, got %d: %s", recTooMany.Code, recTooMany.Body.String())
	}

	// 3. Scoped operator requesting ONLY out-of-scope targets -> 403 Forbidden and ZERO broker calls.
	br.cmds = nil
	recAllDenied := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/bulk", tokens["alice_op"], map[string]any{
		"action": "acknowledge",
		"targets": []map[string]any{
			{"host_name": "host-b"},
			{"host_name": "host-b", "service_desc": "DB"},
		},
		"comment": "unauthorized attempt",
	})
	if recAllDenied.Code != http.StatusForbidden {
		t.Fatalf("all out-of-scope expected 403, got %d: %s", recAllDenied.Code, recAllDenied.Body.String())
	}
	if len(br.cmds) != 0 {
		t.Fatalf("expected 0 broker commands for all-denied batch, got %d", len(br.cmds))
	}

	// 4. Scoped operator with mixed in-scope and out-of-scope targets + duplicates -> 200 with
	// ONLY in-scope commands dispatched, out-of-scope recorded as denied, and 1 concise BULK_COMMAND audit row.
	br.cmds = nil
	exp := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	recMixed := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/bulk", tokens["alice_op"], map[string]any{
		"action": "acknowledge",
		"targets": []map[string]any{
			{"host_name": "host-a"},
			{"host_name": "host-b"},
			{"host_name": "host-b", "service_desc": "SHARED"},
			{"host_name": "host-b", "service_desc": "DB"},
			{"host_name": "host-a"}, // duplicate
		},
		"comment":     "triaging password=mysecretpw",
		"sticky":      true,
		"notify":      true,
		"persistent":  true,
		"expire_time": exp.Format(time.RFC3339),
	})
	if recMixed.Code != http.StatusOK {
		t.Fatalf("mixed scoped batch expected 200, got %d: %s", recMixed.Code, recMixed.Body.String())
	}
	var resp BulkCommandResponse
	if err := json.Unmarshal(recMixed.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.Action != "acknowledge" || resp.Requested != 4 || resp.Succeeded != 2 || resp.Failed != 0 || resp.Denied != 2 || len(resp.Results) != 4 {
		t.Fatalf("unexpected mixed response: %+v", resp)
	}
	if resp.Results[0].Status != "ok" || resp.Results[1].Status != "denied" || resp.Results[2].Status != "ok" || resp.Results[3].Status != "denied" {
		t.Fatalf("unexpected ordered results: %+v", resp.Results)
	}
	if len(br.cmds) != 2 {
		t.Fatalf("expected exactly 2 dispatched commands, got %d: %+v", len(br.cmds), br.cmds)
	}
	for _, cmd := range br.cmds {
		if cmd.HostName == "host-b" && cmd.ServiceDesc != "SHARED" {
			t.Fatalf("out-of-scope target leaked to broker: %+v", cmd)
		}
		if cmd.Author != "alice_op" || cmd.Kind != domain.CmdAcknowledge || !cmd.Sticky || !cmd.Notify || !cmd.Persistent || cmd.ExpiresAt == nil || !cmd.ExpiresAt.Equal(exp) {
			t.Fatalf("dispatched ack command mismatch: %+v", cmd)
		}
	}

	audits, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(audits) != 1 || audits[0].Action != "BULK_COMMAND" || audits[0].Actor != "alice_op" {
		t.Fatalf("expected 1 concise BULK_COMMAND audit entry, got %+v", audits)
	}
	var auditDetails map[string]any
	if err := json.Unmarshal(audits[0].Details, &auditDetails); err != nil {
		t.Fatalf("unmarshal audit details: %v", err)
	}
	if auditDetails["action"] != "acknowledge" || auditDetails["actor"] != "alice_op" || auditDetails["succeeded"] != float64(2) || auditDetails["denied"] != float64(2) {
		t.Fatalf("unexpected audit details: %+v", auditDetails)
	}
	rawTargets, ok := auditDetails["targets"].([]any)
	if !ok || len(rawTargets) != 4 || rawTargets[0] != "host-a" || rawTargets[1] != "host-b" || rawTargets[2] != "host-b/SHARED" || rawTargets[3] != "host-b/DB" {
		t.Fatalf("audit details missing deduplicated targets list: %#v", auditDetails["targets"])
	}
	auditComment, _ := auditDetails["comment"].(string)
	if !strings.Contains(auditComment, "triaging") || strings.Contains(auditComment, "mysecretpw") {
		t.Fatalf("audit comment must be present and secret-redacted, got %q", auditComment)
	}
	if auditDetails["expire_time"] != exp.Format(time.RFC3339) {
		t.Fatalf("audit details missing expire_time: %#v", auditDetails["expire_time"])
	}
}

func TestBulkCommands_RateLimitedOncePerBatchOver120Targets(t *testing.T) {
	srv, _, br, tokens := setupContactScopeTestServer(t)

	// 200 targets exceeds the 120/min commandLimiter if counted per item,
	// so succeeding in a single HTTP request proves batch-level rate limiting.
	targets := make([]map[string]any, 200)
	for i := range targets {
		targets[i] = map[string]any{
			"host_name":    fmt.Sprintf("scale-host-%03d", i),
			"service_desc": "HTTP",
		}
	}
	fixedFalse := false
	startTime := time.Now().UTC().Truncate(time.Second)
	endTime := startTime.Add(2 * time.Hour)
	rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/bulk", tokens["op_global"], map[string]any{
		"action":       "downtime",
		"targets":      targets,
		"comment":      "rolling upgrade",
		"start_time":   startTime.Format(time.RFC3339),
		"end_time":     endTime.Format(time.RFC3339),
		"duration_sec": 1800,
		"duration":     600,
		"fixed":        fixedFalse,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("200-target bulk batch expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp BulkCommandResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.Requested != 200 || resp.Succeeded != 200 || resp.Failed != 0 || resp.Denied != 0 || len(resp.Results) != 200 {
		t.Fatalf("unexpected 200-target response: %+v", resp)
	}
	if len(br.cmds) != 200 {
		t.Fatalf("expected 200 broker commands dispatched, got %d", len(br.cmds))
	}
	if br.cmds[0].Kind != domain.CmdScheduleDowntime || br.cmds[0].Duration != 30*time.Minute || br.cmds[0].Fixed == nil || *br.cmds[0].Fixed {
		t.Fatalf("downtime command payload mismatch: %+v", br.cmds[0])
	}
}

func TestBulkCommands_InvalidatesCachesOncePerBatch(t *testing.T) {
	srv, st, baseBr, tokens := setupContactScopeTestServer(t)
	ctx := context.Background()

	// 1. 50-target batch succeeding -> stateCache.gen and cgiState.gen each increment ONCE (not 50x).
	targets := make([]map[string]any, 50)
	for i := range targets {
		targets[i] = map[string]any{"host_name": fmt.Sprintf("cache-host-%02d", i)}
	}
	srv.stateCache.mu.RLock()
	stateGenBefore := srv.stateCache.gen
	srv.stateCache.mu.RUnlock()
	srv.cgiState.mu.Lock()
	cgiGenBefore := srv.cgiState.gen
	srv.cgiState.mu.Unlock()

	start := time.Now().UTC().Truncate(time.Second)
	end := start.Add(90 * time.Minute)
	rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/bulk", tokens["op_global"], map[string]any{
		"action":     "downtime",
		"targets":    targets,
		"comment":    "batch maintenance",
		"start_time": start.Format(time.RFC3339),
		"end_time":   end.Format(time.RFC3339),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("50-target bulk batch failed: %d %s", rec.Code, rec.Body.String())
	}

	srv.stateCache.mu.RLock()
	stateGenAfter := srv.stateCache.gen
	srv.stateCache.mu.RUnlock()
	srv.cgiState.mu.Lock()
	cgiGenAfter := srv.cgiState.gen
	srv.cgiState.mu.Unlock()

	if delta := stateGenAfter - stateGenBefore; delta != 1 {
		t.Fatalf("stateCache.forget called %d times for 50-target batch, want 1", delta)
	}
	if delta := cgiGenAfter - cgiGenBefore; delta != 1 {
		t.Fatalf("cgiState.forget called %d times for 50-target batch, want 1", delta)
	}

	// Verify downtime audit entry recorded start_time, end_time, targets, and comment.
	audits, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 10})
	if err != nil || len(audits) == 0 {
		t.Fatalf("ListAudit failed: audits=%+v err=%v", audits, err)
	}
	var details map[string]any
	if err := json.Unmarshal(audits[0].Details, &details); err != nil {
		t.Fatal(err)
	}
	if details["start_time"] != start.Format(time.RFC3339) || details["end_time"] != end.Format(time.RFC3339) {
		t.Fatalf("downtime audit missing start_time/end_time: %#v", details)
	}
	if details["comment"] != "batch maintenance" {
		t.Fatalf("downtime audit missing comment: %#v", details["comment"])
	}

	// 2. Batch where all targets fail -> 0 cache invalidations.
	srv.commands = &failingCommandBroker{
		contactScopeBroker: baseBr,
		failHost:           "always-fail",
		failErr:            errors.New("scheduler offline"),
	}
	recFail := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/bulk", tokens["op_global"], map[string]any{
		"action":  "force_check",
		"targets": []map[string]any{{"host_name": "always-fail"}},
	})
	if recFail.Code != http.StatusOK {
		t.Fatalf("all-failed bulk batch expected 200 with failed count, got %d: %s", recFail.Code, recFail.Body.String())
	}
	srv.stateCache.mu.RLock()
	stateGenFail := srv.stateCache.gen
	srv.stateCache.mu.RUnlock()
	srv.cgiState.mu.Lock()
	cgiGenFail := srv.cgiState.gen
	srv.cgiState.mu.Unlock()
	if stateGenFail != stateGenAfter || cgiGenFail != cgiGenAfter {
		t.Fatalf("expected 0 cache invalidations when succeeded==0, got stateDelta=%d cgiDelta=%d",
			stateGenFail-stateGenAfter, cgiGenFail-cgiGenAfter)
	}
}

func TestBulkCommands_AllToggleActionsAndPartialFailureSanitization(t *testing.T) {
	srv, _, baseBr, tokens := setupContactScopeTestServer(t)
	failBr := &failingCommandBroker{
		contactScopeBroker: baseBr,
		failHost:           "host-b",
		failErr:            errors.New("dial tcp 10.99.0.5:7768: connection refused"),
	}
	srv.commands = failBr

	for _, tc := range []struct {
		action string
		kind   domain.ExternalCommandKind
	}{
		{"enable_notifications", domain.CmdEnableNotifications},
		{"disable_notifications", domain.CmdDisableNotifications},
		{"enable_checks", domain.CmdEnableChecks},
		{"disable_checks", domain.CmdDisableChecks},
	} {
		t.Run(tc.action, func(t *testing.T) {
			baseBr.cmds = nil
			rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/bulk", tokens["op_global"], map[string]any{
				"action": tc.action,
				"targets": []map[string]any{
					{"host_name": "host-a"},
					{"host_name": "host-b"},
				},
			})
			if rec.Code != http.StatusOK {
				t.Fatalf("action %s expected 200, got %d: %s", tc.action, rec.Code, rec.Body.String())
			}
			var resp BulkCommandResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if resp.Requested != 2 || resp.Succeeded != 1 || resp.Failed != 1 || resp.Denied != 0 {
				t.Fatalf("unexpected partial failure summary: %+v", resp)
			}
			if resp.Results[0].Status != "ok" || resp.Results[1].Status != "failed" {
				t.Fatalf("unexpected results: %+v", resp.Results)
			}
			if resp.Results[1].Error != "upstream cluster daemon unavailable" {
				t.Fatalf("internal transport error leaked in bulk result: %q", resp.Results[1].Error)
			}
			if len(baseBr.cmds) != 1 || baseBr.cmds[0].Kind != tc.kind {
				t.Fatalf("expected 1 %s command, got %+v", tc.kind, baseBr.cmds)
			}
		})
	}
}
