// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// The console offers what the command form of Nagios does.
func TestCommandOptions(t *testing.T) {
	srv, _, br, tokens := setupContactScopeTestServer(t)
	expires := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	for _, c := range []struct {
		path  string
		body  map[string]any
		check func(domain.ExternalCommand) bool
	}{
		{
			"acknowledge", map[string]any{"comment": "looking", "expire_time": expires.Format(time.RFC3339)},
			func(cmd domain.ExternalCommand) bool { return cmd.ExpiresAt != nil && cmd.ExpiresAt.Equal(expires) },
		},
		{
			"downtime", map[string]any{"comment": "flex", "fixed": false, "duration_sec": 600, "trigger_id": "42", "host_and_services": true},
			func(cmd domain.ExternalCommand) bool {
				return cmd.Kind == domain.CmdScheduleHostSvcDowntime && cmd.Duration == 10*time.Minute &&
					cmd.TriggerID == "42" && cmd.Fixed != nil && !*cmd.Fixed
			},
		},
		{
			"toggle", map[string]any{"feature": "passive_checks", "enabled": false},
			func(cmd domain.ExternalCommand) bool { return cmd.Kind == domain.CmdDisablePassiveChecks },
		},
		{
			"toggle", map[string]any{"feature": "event_handler", "enabled": false},
			func(cmd domain.ExternalCommand) bool { return cmd.Kind == domain.CmdDisableEventHandler },
		},
		{
			"toggle", map[string]any{"feature": "flap_detection", "enabled": true},
			func(cmd domain.ExternalCommand) bool { return cmd.Kind == domain.CmdEnableFlapDetection },
		},
	} {
		br.cmds = nil
		c.body["host_name"] = "host-a"
		rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/"+c.path, tokens["alice_op"], c.body)
		if rec.Code != http.StatusOK || len(br.cmds) != 1 || br.cmds[0].HostName != "host-a" || !c.check(br.cmds[0]) {
			t.Errorf("%s %v: %d %s, sent %+v", c.path, c.body, rec.Code, rec.Body, br.cmds)
		}
	}
}
