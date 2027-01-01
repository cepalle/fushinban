// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestViewersDoNotSeeTheArgumentsOfNotificationCommands(t *testing.T) {
	entry := domain.NotificationLogEntry{CommandName: "notify", AlertDetails: domain.AlertDetails{Command: "notify!s3cret", PluginOutput: "down", Comment: "token=abcdef"}}
	for role, sees := range map[string]bool{"viewer": false, "admin": true} {
		raw, err := json.Marshal(redactNotificationsForRole([]domain.NotificationLogEntry{entry}, role))
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"s3cret", "abcdef"} {
			if got := strings.Contains(string(raw), secret); got != sees {
				t.Errorf("%s sees %q: %v", role, secret, got)
			}
		}
		if !strings.Contains(string(raw), "down") {
			t.Errorf("%s does not see what the check said: %s", role, raw)
		}
	}
	if got := redactStreamValue("command", "notify!s3cret"); got != "[REDACTED]" {
		t.Errorf("stream: %v", got)
	}
}

func TestRedactTreeConsistentAcrossStreamAndConfig(t *testing.T) {
	sample := func() map[string]any {
		return map[string]any{
			"user_macros": map[string]any{"$USER1$": "super-secret-macro"},
			"args":        []any{"--password", "s3cret-flag-val", "--host", "db01"},
			"custom_vars": map[string]any{"_TOKEN": "tok-123", "_ENV": "prod"},
		}
	}
	for name, fn := range map[string]func(string, any) any{
		"stream_viewer":   redactStreamValue,
		"stream_operator": redactStreamValueForOperator,
		"config_clone":    redactConfigValue,
		"config_inplace":  redactConfigValueInPlace,
	} {
		out := fn("", sample())
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatalf("%s: marshal: %v", name, err)
		}
		text := string(raw)
		for _, secret := range []string{"super-secret-macro", "s3cret-flag-val", "tok-123"} {
			if strings.Contains(text, secret) {
				t.Errorf("%s leaked %q in %s", name, secret, text)
			}
		}
		if !strings.Contains(text, "db01") || !strings.Contains(text, "prod") {
			t.Errorf("%s over-redacted non-secret values: %s", name, text)
		}
	}
}
