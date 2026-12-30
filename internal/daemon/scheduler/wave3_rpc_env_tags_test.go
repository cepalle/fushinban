// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestWave3_RPCTagsEnvMacrosAndCheckModMaxAttempts(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	fc := clock.NewFake(now)
	d, err := New(Options{
		Name:   "sched-w3",
		Realm:  "All",
		Token:  "tok-w3",
		Clock:  fc,
		Logger: nil,
	})
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}
	t.Cleanup(d.Close)

	slice := &domain.RealmConfigSlice{
		Realm: "All",
		GlobalSettings: domain.GlobalSettings{
			EnableEnvironmentMacros: boolPtr(true),
		},
		TimePeriods: []domain.TimePeriod{{
			Name: "always",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Monday: {{StartMin: 0, EndMin: 1440}},
			},
		}},
		CheckModulations: []domain.CheckModulation{{
			Name:             "cm_attempts",
			CheckPeriod:      "always",
			CheckInterval:    2 * time.Minute,
			RetryInterval:    20 * time.Second,
			MaxCheckAttempts: 4,
		}},
		Hosts: []domain.Host{
			{
				Name:                 "tagged-h",
				Address:              "10.0.0.1",
				PollerTag:            "dmz",
				ReactionnerTag:       "sms",
				CheckCommand:         "check_ping",
				CheckInterval:        time.Minute,
				MaxCheckAttempts:     1,
				ActiveChecksEnabled:  true,
				PassiveChecksEnabled: true,
				NotificationsEnabled: true,
				CheckModulations:     []string{"cm_attempts"},
				Contacts:             []string{"alice"},
				CustomVars: map[string]string{
					"_ENV":    "prod",
					"_SECRET": "should-never-leak",
				},
			},
			{
				Name:                 "plain-h",
				Address:              "10.0.0.2",
				CheckCommand:         "check_ping",
				CheckInterval:        time.Minute,
				MaxCheckAttempts:     1,
				ActiveChecksEnabled:  true,
				PassiveChecksEnabled: true,
				NotificationsEnabled: true,
				Contacts:             []string{"alice"},
			},
		},
		Commands: []domain.Command{
			{Name: "check_ping", CommandLine: "builtin://dummy 0 ok"},
			{Name: "notify-log", CommandLine: "builtin://notify_log"},
		},
		Contacts: []domain.Contact{{
			Name:                     "alice",
			HostNotificationsEnabled: true,
			HostNotificationCommands: []string{"notify-log"},
		}},
	}
	if err := d.ApplyConfig(rpc.PushConfigRequest{
		Active: true, ConfigHash: "w3", LeaderEpoch: 1, SchedulerEpoch: 1, Slice: slice,
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
	_ = d.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdForceCheck, ObjectType: domain.ObjectHost, HostName: "tagged-h"})
	_ = d.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdForceCheck, ObjectType: domain.ObjectHost, HostName: "plain-h"})

	// Lease checks via HTTP RPC with Tags=["dmz"].
	srv := httptest.NewServer(d.Handler())
	defer srv.Close()

	body, _ := json.Marshal(rpc.LeaseChecksRequest{
		PollerName: "p-dmz", Realm: "All", Tags: []string{"dmz"}, Max: 10, LeaderEpoch: 1, SchedulerEpoch: 1,
	})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/rpc/checks/lease", bytes.NewReader(body))
	req.Header.Set(rpc.TokenHeader, "tok-w3")
	req.Header.Set(rpc.RoleHeader, string(domain.RolePoller))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("HTTP lease checks: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP lease checks status=%d", resp.StatusCode)
	}
	var chkResp rpc.LeaseChecksResponse
	if err := json.NewDecoder(resp.Body).Decode(&chkResp); err != nil {
		t.Fatalf("decode LeaseChecksResponse: %v", err)
	}
	if len(chkResp.Checks) != 1 || chkResp.Checks[0].HostName != "tagged-h" {
		t.Fatalf("expected only dmz tagged-h check, got %+v", chkResp.Checks)
	}
	env := chkResp.Checks[0].Env
	if env["NAGIOS_HOSTNAME"] != "tagged-h" {
		t.Fatalf("expected NAGIOS_HOSTNAME=tagged-h in Env, got %+v", env)
	}
	if _, leaked := env["NAGIOS__HOSTSECRET"]; leaked {
		t.Fatalf("secret env macro leaked over RPC: %+v", env)
	}

	// checkmodulation.MaxCheckAttempts=4 keeps first failure in SOFT state.
	d.SubmitResults([]domain.CheckResult{{
		RequestID: chkResp.Checks[0].ID, ObjectType: domain.ObjectHost, HostName: "tagged-h", ExitCode: 1, Output: "DOWN", CheckTime: now,
	}})
	if st := d.hosts["tagged-h"]; st.StateType != domain.StateSoft || st.Attempt != 1 {
		t.Fatalf("expected SOFT attempt 1 from CheckModulation.MaxCheckAttempts=4, got %s attempt %d", st.StateType, st.Attempt)
	}

	// Trigger HARD problem notification via passive check on tagged-h (and check Tags=["sms"] over HTTP).
	_ = d.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "tagged-h", ExitCode: 1, Output: "HARD DOWN"})
	_ = d.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "plain-h", ExitCode: 1, Output: "HARD DOWN"})

	actBody, _ := json.Marshal(rpc.LeaseActionsRequest{
		ReactionnerName: "rx-sms", Realm: "All", Tags: []string{"sms"}, Max: 10, LeaderEpoch: 1, SchedulerEpoch: 1,
	})
	actReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/rpc/actions/lease", bytes.NewReader(actBody))
	actReq.Header.Set(rpc.TokenHeader, "tok-w3")
	actReq.Header.Set(rpc.RoleHeader, string(domain.RoleReactionner))
	actResp, err := http.DefaultClient.Do(actReq)
	if err != nil {
		t.Fatalf("HTTP lease actions: %v", err)
	}
	defer actResp.Body.Close()
	if actResp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP lease actions status=%d", actResp.StatusCode)
	}
	var laResp rpc.LeaseActionsResponse
	if err := json.NewDecoder(actResp.Body).Decode(&laResp); err != nil {
		t.Fatalf("decode LeaseActionsResponse: %v", err)
	}
	if len(laResp.Actions) != 1 || laResp.Actions[0].HostName != "tagged-h" {
		t.Fatalf("expected only sms tagged-h action, got %+v", laResp.Actions)
	}
	if laResp.Actions[0].Env["NAGIOS_HOSTNAME"] != "tagged-h" {
		t.Fatalf("expected NAGIOS_HOSTNAME=tagged-h in notification Env, got %+v", laResp.Actions[0].Env)
	}
	if _, leaked := laResp.Actions[0].Env["NAGIOS__HOSTSECRET"]; leaked {
		t.Fatalf("secret env macro leaked in notification Env: %+v", laResp.Actions[0].Env)
	}
}
