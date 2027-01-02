// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
)

func TestPlanBulkCommands_Validation(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	endBefore := now.Add(-time.Minute)

	overLimit := make([]BulkCommandTarget, maxBulkCommandTargets+1)
	for i := range overLimit {
		overLimit[i] = BulkCommandTarget{HostName: fmt.Sprintf("h-%d", i)}
	}

	cases := []struct {
		name     string
		req      BulkCommandRequest
		wantCode string
	}{
		{
			name:     "invalid_action",
			req:      BulkCommandRequest{Action: "reboot", Targets: []BulkCommandTarget{{HostName: "h1"}}},
			wantCode: "invalid_input",
		},
		{
			name:     "empty_targets",
			req:      BulkCommandRequest{Action: "force_check", Targets: nil},
			wantCode: "invalid_input",
		},
		{
			name:     "over_500_targets",
			req:      BulkCommandRequest{Action: "force_check", Targets: overLimit},
			wantCode: "invalid_input",
		},
		{
			name:     "blank_host_name",
			req:      BulkCommandRequest{Action: "force_check", Targets: []BulkCommandTarget{{HostName: "   "}}},
			wantCode: "invalid_input",
		},
		{
			name:     "negative_duration",
			req:      BulkCommandRequest{Action: "downtime", Targets: []BulkCommandTarget{{HostName: "h1"}}, Duration: -5},
			wantCode: "invalid_input",
		},
		{
			name: "negative_duration_sec",
			req: func() BulkCommandRequest {
				neg := int64(-10)
				return BulkCommandRequest{Action: "downtime", Targets: []BulkCommandTarget{{HostName: "h1"}}, DurationSec: &neg}
			}(),
			wantCode: "invalid_input",
		},
		{
			name:     "downtime_end_before_start",
			req:      BulkCommandRequest{Action: "downtime", Targets: []BulkCommandTarget{{HostName: "h1"}}, StartTime: &now, EndTime: &endBefore},
			wantCode: "invalid_time_range",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, prob := planBulkCommands(tc.req, catalog.Everything(), now)
			if prob == nil || prob.Status != 400 || prob.Code != tc.wantCode {
				t.Fatalf("got problem %+v, want 400/%s", prob, tc.wantCode)
			}
		})
	}
}

func TestPlanBulkCommands_AllActionsPayloadsAndDedup(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	exp := now.Add(3 * time.Hour)
	fixedFalse := false

	actionMap := map[string]domain.ExternalCommandKind{
		"acknowledge":           domain.CmdAcknowledge,
		"downtime":              domain.CmdScheduleDowntime,
		"force_check":           domain.CmdForceCheck,
		"enable_notifications":  domain.CmdEnableNotifications,
		"disable_notifications": domain.CmdDisableNotifications,
		"enable_checks":         domain.CmdEnableChecks,
		"disable_checks":        domain.CmdDisableChecks,
	}

	for action, wantKind := range actionMap {
		t.Run(action, func(t *testing.T) {
			plan, prob := planBulkCommands(BulkCommandRequest{
				Action:     "  " + action + " ",
				Targets:    []BulkCommandTarget{{HostName: "web-01"}, {HostName: "web-01", ServiceDesc: "HTTP"}, {HostName: "web-01"}, {HostName: " web-01 ", ServiceDesc: " HTTP "}},
				Comment:    "maintenance",
				Sticky:     true,
				Notify:     true,
				Persistent: true,
				ExpireTime: &exp,
				Duration:   900,
				Fixed:      &fixedFalse,
			}, catalog.Everything(), now)
			if prob != nil {
				t.Fatalf("unexpected problem: %+v", prob)
			}
			if plan.Action != action || len(plan.Entries) != 2 || plan.AllowedCount != 2 || plan.DeniedCount != 0 {
				t.Fatalf("unexpected plan counts: %+v", plan)
			}
			hCmd := plan.Entries[0].Command
			sCmd := plan.Entries[1].Command
			if hCmd.Kind != wantKind || hCmd.ObjectType != domain.ObjectHost || hCmd.HostName != "web-01" || hCmd.ServiceDesc != "" {
				t.Fatalf("unexpected host command: %+v", hCmd)
			}
			if sCmd.Kind != wantKind || sCmd.ObjectType != domain.ObjectService || sCmd.HostName != "web-01" || sCmd.ServiceDesc != "HTTP" {
				t.Fatalf("unexpected service command: %+v", sCmd)
			}
			if action == "acknowledge" {
				if hCmd.Comment != "maintenance" || !hCmd.Sticky || !hCmd.Notify || !hCmd.Persistent || hCmd.ExpiresAt == nil || !hCmd.ExpiresAt.Equal(exp) {
					t.Fatalf("ack payload mismatch: %+v", hCmd)
				}
			}
			if action == "downtime" {
				if hCmd.Comment != "maintenance" || hCmd.StartTime == nil || !hCmd.StartTime.Equal(now) ||
					hCmd.EndTime == nil || !hCmd.EndTime.Equal(now.Add(2*time.Hour)) ||
					hCmd.Duration != 15*time.Minute || hCmd.Fixed == nil || *hCmd.Fixed {
					t.Fatalf("downtime payload mismatch: %+v", hCmd)
				}
			}
		})
	}
}

func TestPlanBulkCommands_ScopeFiltering(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	cat, err := catalog.Parse([]byte(`{
		"contacts": [{"name":"alice"}, {"name":"bob"}],
		"hosts": [
			{"name":"host-a", "contacts":["alice"]},
			{"name":"host-b", "contacts":["bob"]}
		],
		"services": [
			{"host_name":"host-a", "description":"HTTP"},
			{"host_name":"host-b", "description":"SHARED", "contacts":["alice"]},
			{"host_name":"host-b", "description":"DB", "contacts":["bob"]}
		]
	}`))
	if err != nil {
		t.Fatalf("catalog.Parse: %v", err)
	}
	aliceScope := cat.ScopeFor("alice")

	plan, prob := planBulkCommands(BulkCommandRequest{
		Action: "force_check",
		Targets: []BulkCommandTarget{
			{HostName: "host-a"},
			{HostName: "host-b"},
			{HostName: "host-b", ServiceDesc: "SHARED"},
			{HostName: "host-b", ServiceDesc: "DB"},
		},
	}, aliceScope, now)
	if prob != nil {
		t.Fatalf("unexpected problem: %+v", prob)
	}
	if plan.AllowedCount != 2 || plan.DeniedCount != 2 {
		t.Fatalf("expected 2 allowed + 2 denied, got allowed=%d denied=%d", plan.AllowedCount, plan.DeniedCount)
	}
	if !plan.Entries[0].Allowed || plan.Entries[1].Allowed || !plan.Entries[2].Allowed || plan.Entries[3].Allowed {
		t.Fatalf("unexpected per-target allow flags: %+v", plan.Entries)
	}

	// Nil scope denies everything (fail-closed).
	nilPlan, prob := planBulkCommands(BulkCommandRequest{
		Action:  "force_check",
		Targets: []BulkCommandTarget{{HostName: "host-a"}},
	}, nil, now)
	if prob != nil || nilPlan.AllowedCount != 0 || nilPlan.DeniedCount != 1 {
		t.Fatalf("nil scope must deny all targets: plan=%+v prob=%+v", nilPlan, prob)
	}
}

func TestPlanBulkCommands_DurationSecAliasAndAuditDetails(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	sec1800 := int64(1800)
	secZero := int64(0)

	// duration_sec alone sets Duration.
	p1, prob := planBulkCommands(BulkCommandRequest{
		Action:      "downtime",
		Targets:     []BulkCommandTarget{{HostName: "h1"}},
		DurationSec: &sec1800,
	}, catalog.Everything(), now)
	if prob != nil || p1.Entries[0].Command.Duration != 30*time.Minute {
		t.Fatalf("duration_sec alone mismatch: plan=%+v prob=%+v", p1, prob)
	}

	// duration_sec takes precedence over legacy duration when both are provided.
	p2, prob := planBulkCommands(BulkCommandRequest{
		Action:      "downtime",
		Targets:     []BulkCommandTarget{{HostName: "h1"}},
		DurationSec: &sec1800,
		Duration:    600,
	}, catalog.Everything(), now)
	if prob != nil || p2.Entries[0].Command.Duration != 30*time.Minute {
		t.Fatalf("duration_sec precedence mismatch: plan=%+v prob=%+v", p2, prob)
	}

	// Explicit duration_sec=0 takes precedence over legacy duration.
	p3, prob := planBulkCommands(BulkCommandRequest{
		Action:      "downtime",
		Targets:     []BulkCommandTarget{{HostName: "h1"}},
		DurationSec: &secZero,
		Duration:    600,
	}, catalog.Everything(), now)
	if prob != nil || p3.Entries[0].Command.Duration != 0 {
		t.Fatalf("explicit duration_sec=0 precedence mismatch: plan=%+v prob=%+v", p3, prob)
	}

	// Audit details capture targets, redacted comment, start_time, end_time, and expire_time.
	exp := now.Add(4 * time.Hour)
	req := BulkCommandRequest{
		Action:     "downtime",
		Targets:    []BulkCommandTarget{{HostName: "h1"}, {HostName: "h2", ServiceDesc: "HTTP"}},
		Comment:    "deploying password=supersecretval token=ghp_1234567890abcdef",
		ExpireTime: &exp,
	}
	plan, prob := planBulkCommands(req, catalog.Everything(), now)
	if prob != nil {
		t.Fatalf("planBulkCommands: %+v", prob)
	}
	details := buildBulkCommandAuditDetails(plan, req, "ops", BulkCommandResponse{
		Action: "downtime", Requested: 2, Succeeded: 2,
	})
	targets, ok := details["targets"].([]string)
	if !ok || len(targets) != 2 || targets[0] != "h1" || targets[1] != "h2/HTTP" {
		t.Fatalf("unexpected audit targets: %#v", details["targets"])
	}
	comment, _ := details["comment"].(string)
	if comment == "" || comment == req.Comment {
		t.Fatalf("expected redacted comment in audit details, got %q", comment)
	}
	if details["start_time"] != now.Format(time.RFC3339) || details["end_time"] != now.Add(2*time.Hour).Format(time.RFC3339) {
		t.Fatalf("missing start_time/end_time in downtime audit details: %#v", details)
	}
	if details["expire_time"] != exp.Format(time.RFC3339) {
		t.Fatalf("missing expire_time in audit details: %#v", details)
	}
}
