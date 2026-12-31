// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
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
