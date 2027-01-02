// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
)

func int64Ptr(v int64) *int64 { return &v }

func TestValidateNotificationSimulateRequest(t *testing.T) {
	tests := []struct {
		name    string
		req     NotificationSimulateRequest
		wantErr bool
	}{
		{name: "missing host", req: NotificationSimulateRequest{}, wantErr: true},
		{name: "valid host DOWN", req: NotificationSimulateRequest{HostName: "web-01", State: "DOWN", NotificationType: "PROBLEM", NotificationNumber: 2}},
		{name: "valid service CRITICAL", req: NotificationSimulateRequest{HostName: "web-01", ServiceDesc: "HTTP", State: "CRITICAL"}},
		{name: "valid zero problem duration", req: NotificationSimulateRequest{HostName: "web-01", ProblemDurationSec: int64Ptr(0)}},
		{name: "valid 30-day max problem duration", req: NotificationSimulateRequest{HostName: "web-01", ProblemDurationSec: int64Ptr(maxSimProblemDurationSec)}},
		{name: "invalid host state", req: NotificationSimulateRequest{HostName: "web-01", State: "CRITICAL"}, wantErr: true},
		{name: "invalid service state", req: NotificationSimulateRequest{HostName: "web-01", ServiceDesc: "HTTP", State: "UNREACHABLE"}, wantErr: true},
		{name: "invalid notification type", req: NotificationSimulateRequest{HostName: "web-01", NotificationType: "NOPE"}, wantErr: true},
		{name: "negative notification number", req: NotificationSimulateRequest{HostName: "web-01", NotificationNumber: -1}, wantErr: true},
		{name: "negative problem duration", req: NotificationSimulateRequest{HostName: "web-01", ProblemDurationSec: int64Ptr(-5)}, wantErr: true},
		{name: "problem duration exceeding 30 days", req: NotificationSimulateRequest{HostName: "web-01", ProblemDurationSec: int64Ptr(maxSimProblemDurationSec + 1)}, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, _, errMsg := validateNotificationSimulateRequest(tc.req)
			if (errMsg != "") != tc.wantErr {
				t.Fatalf("errMsg=%q, wantErr=%v", errMsg, tc.wantErr)
			}
		})
	}
}

func TestSelectTestNotificationCommand(t *testing.T) {
	cmds := map[string]domain.Command{
		"notify-log":        {Name: "notify-log", CommandLine: "builtin://notify_log"},
		"notify-webhook":    {Name: "notify-webhook", CommandLine: "builtin://notify_webhook https://hooks.example.test/alert"},
		"notify-smtp":       {Name: "notify-smtp", CommandLine: "builtin://notify_smtp -H mail.example.test -t $CONTACTEMAIL$"},
		"remediate-log":     {Name: "remediate-log", CommandLine: "builtin://remediate_log"},
		"remediate-webhook": {Name: "remediate-webhook", CommandLine: "builtin://remediate_webhook https://ops.example.test/restart"},
		"notify-shell":      {Name: "notify-shell", CommandLine: "/usr/bin/sendmail -t"},
	}
	ways := map[string]domain.NotificationWay{
		"pager": {Name: "pager", ServiceNotificationCommands: []string{"notify-webhook"}},
	}
	contact := domain.Contact{
		Name:                        "sre",
		HostNotificationCommands:    []string{"notify-smtp"},
		ServiceNotificationCommands: []string{"notify-shell"},
		NotificationWays:            []string{"pager"},
	}

	tests := []struct {
		name        string
		cmd         string
		channel     string
		serviceDesc string
		wantStatus  int
		wantCmd     string
		wantChannel string
	}{
		{
			name:        "auto skips external command and selects builtin from way",
			serviceDesc: "HTTP",
			wantCmd:     "notify-webhook",
			wantChannel: "notify_webhook",
		},
		{
			name:        "channel smtp selects host smtp command",
			channel:     "smtp",
			wantCmd:     "notify-smtp",
			wantChannel: "notify_smtp",
		},
		{
			name:        "explicit log channel falls back safely to builtin notify_log",
			channel:     "log",
			wantCmd:     "notify-log",
			wantChannel: "notify_log",
		},
		{
			name:       "explicit external command rejected with 400",
			cmd:        "notify-shell",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "injected bang args rejected with 400",
			cmd:        "notify-log!badarg",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "unknown command returns 404",
			cmd:        "does-not-exist",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "unsupported channel rejected with 400",
			channel:    "exec",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "remediate_log channel rejected with 400",
			channel:    "remediate_log",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "remediate_webhook channel rejected with 400",
			channel:    "remediate_webhook",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "remediate_log command rejected with 400",
			cmd:        "remediate-log",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "remediate_webhook command rejected with 400",
			cmd:        "remediate-webhook",
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sel, status, detail := selectTestNotificationCommand(contact, tc.cmd, tc.channel, tc.serviceDesc, cmds, ways)
			if status != tc.wantStatus {
				t.Fatalf("status=%d detail=%q, wantStatus=%d", status, detail, tc.wantStatus)
			}
			if tc.wantStatus == 0 {
				if sel.name != tc.wantCmd || sel.channel != tc.wantChannel {
					t.Fatalf("got (%q, %q), want (%q, %q)", sel.name, sel.channel, tc.wantCmd, tc.wantChannel)
				}
			}
		})
	}
}

func TestSanitizeTestNotificationDiagnostic(t *testing.T) {
	raw := `Post "https://bot:topsecretpw@alert-gw.corp.example:8443/ingest/tok_abc987?api_key=k123&sig=xyz999": dial tcp: refused; fallback webhook://ops.internal/hook/priv42?auth=1`
	got := sanitizeTestNotificationDiagnostic(raw)

	for _, secret := range []string{"topsecretpw", "tok_abc987", "k123", "xyz999", "priv42", "auth=1"} {
		if strings.Contains(got, secret) {
			t.Fatalf("sanitized diagnostic leaked %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, "https://alert-gw.corp.example:8443/[REDACTED]") {
		t.Fatalf("expected host preserved with redacted path/query, got: %s", got)
	}
	if strings.Contains(got, "]]") {
		t.Fatalf("expected clean redaction marker without double bracket, got: %s", got)
	}
}
