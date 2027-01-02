// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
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

func TestHandlePassive_ServiceScopeAndCGIStateInvalidation(t *testing.T) {
	srv, _, br, tokens := setupContactScopeTestServer(t)

	// Pre-populate cgiState and stateCache so we can verify SubmitPassive invalidates both.
	srv.cgiState.mu.Lock()
	srv.cgiState.state = &domain.RetentionSnapshot{}
	srv.cgiState.mu.Unlock()
	srv.stateCache.mu.Lock()
	srv.stateCache.cur = &liveStateSnapshot{}
	beforeGen := srv.stateCache.gen
	srv.stateCache.mu.Unlock()

	// Alice is NOT a contact on host-b, but IS a contact on host-b/SHARED.
	// Submitting a passive service check to host-b/SHARED must be allowed (ObjectService),
	// whereas host-b/DB must be rejected (403).
	recOK := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/passive", tokens["alice_op"], map[string]any{
		"host_name":    "host-b",
		"service_desc": "SHARED",
		"exit_code":    0,
		"output":       "OK - shared check",
	})
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for scoped service passive check, got %d: %s", recOK.Code, recOK.Body.String())
	}
	if len(br.passive) != 1 || br.passive[0].HostName != "host-b" || br.passive[0].ServiceDesc != "SHARED" {
		t.Fatalf("unexpected passive submission: %+v", br.passive)
	}
	srv.cgiState.mu.Lock()
	cachedAfter := srv.cgiState.state
	srv.cgiState.mu.Unlock()
	if cachedAfter != nil {
		t.Fatal("expected handlePassive to invalidate cgiState cache")
	}
	// Passive check traffic is continuous at 250k scale and must not drop the fleet-wide stateCache.
	srv.stateCache.mu.RLock()
	stateCur := srv.stateCache.cur
	afterGen := srv.stateCache.gen
	srv.stateCache.mu.RUnlock()
	if stateCur == nil || afterGen != beforeGen {
		t.Fatalf("expected handlePassive to keep fleet stateCache warm (cur=%v, gen=%d->%d)", stateCur, beforeGen, afterGen)
	}

	recDenied := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/passive", tokens["alice_op"], map[string]any{
		"host_name":    "host-b",
		"service_desc": "DB",
		"exit_code":    2,
		"output":       "CRIT - unauthorized",
	})
	if recDenied.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for out-of-scope service passive check, got %d: %s", recDenied.Code, recDenied.Body.String())
	}
}
