// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func TestCommandNeedsAnOperator(t *testing.T) {
	st := newConfiguredStore(t)
	const line = "COMMAND [1700000000] ENABLE_NOTIFICATIONS\n"
	for role, allowed := range map[string]bool{"": false, "viewer": false, "operator": true, "admin": true} {
		var got string
		_, err := ExecuteWithOptions(t.Context(), st, line, ExecuteOptions{Role: role, CommandExecutor: func(_ context.Context, line, _ string) error {
			got = line
			return nil
		}})
		if allowed && (err != nil || got != "[1700000000] ENABLE_NOTIFICATIONS") {
			t.Errorf("%q: executed %q, %v", role, got, err)
		}
		if !allowed && (StatusCode(err) != 403 || got != "") {
			t.Errorf("%q: executed %q, %v; want a refusal", role, got, err)
		}
	}
}

func TestCommandEnforcesAuthUserScopeAndAdminForChangeAttr(t *testing.T) {
	no := false
	raw, err := json.Marshal(map[string]any{
		"contacts": []domain.Contact{
			{Name: "alice"},
			{Name: "ro_alice", CanSubmitCommands: &no},
			{Name: "bob"},
		},
		"hosts": []domain.Host{
			{Name: "web-01", Contacts: []string{"alice", "ro_alice"}},
			{Name: "web-02", Contacts: []string{"bob"}},
		},
		"services": []domain.Service{
			{HostName: "web-01", Description: "HTTP", Contacts: []string{"alice", "ro_alice", "bob"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	st := configuredStore{Store: memory.New(), catalog: cat}

	executed := 0
	exec := func(_ context.Context, _ string, _ string) error {
		executed++
		return nil
	}

	// 1. Scoped operator cannot command out-of-scope host or spoof AuthUser.
	for name, tc := range map[string]struct {
		query string
		opts  ExecuteOptions
	}{
		"out of scope host": {
			query: "COMMAND [1700000000] SCHEDULE_FORCED_HOST_CHECK;web-02;1700000000\n",
			opts:  ExecuteOptions{Role: "operator", AuthUser: "alice", CommandExecutor: exec},
		},
		"spoofed AuthUser": {
			query: "COMMAND [1700000000] SCHEDULE_FORCED_HOST_CHECK;web-02;1700000000\nAuthUser: bob\n",
			opts:  ExecuteOptions{Role: "operator", AuthUser: "alice", CommandExecutor: exec},
		},
		"can_submit_commands 0": {
			query: "COMMAND [1700000000] SCHEDULE_FORCED_HOST_CHECK;web-01;1700000000\n",
			opts:  ExecuteOptions{Role: "operator", AuthUser: "ro_alice", CommandExecutor: exec},
		},
		"unscoped operator CHANGE_HOST_CHECK_COMMAND": {
			query: "COMMAND [1700000000] CHANGE_HOST_CHECK_COMMAND;web-01;evil\n",
			opts:  ExecuteOptions{Role: "operator", CommandExecutor: exec},
		},
		"scoped operator CHANGE_SVC_CHECK_COMMAND": {
			query: "COMMAND [1700000000] CHANGE_SVC_CHECK_COMMAND;web-01;HTTP;evil\n",
			opts:  ExecuteOptions{Role: "operator", AuthUser: "alice", CommandExecutor: exec},
		},
		"unscoped operator CHANGE_GLOBAL_HOST_EVENT_HANDLER": {
			query: "COMMAND [1700000000] CHANGE_GLOBAL_HOST_EVENT_HANDLER;evil\n",
			opts:  ExecuteOptions{Role: "operator", CommandExecutor: exec},
		},
	} {
		if _, err := ExecuteWithOptions(t.Context(), st, tc.query, tc.opts); StatusCode(err) != 403 {
			t.Errorf("%s: got status %d (%v), want 403", name, StatusCode(err), err)
		}
	}
	if executed != 0 {
		t.Fatalf("expected 0 commands executed for forbidden requests, got %d", executed)
	}

	// 2. Scoped operator CAN command own host, and admin CAN send CHANGE_HOST_CHECK_COMMAND.
	if _, err := ExecuteWithOptions(t.Context(), st, "COMMAND [1700000000] SCHEDULE_FORCED_HOST_CHECK;web-01;1700000000\n",
		ExecuteOptions{Role: "operator", AuthUser: "alice", CommandExecutor: exec}); err != nil {
		t.Fatalf("in-scope operator command failed: %v", err)
	}
	if _, err := ExecuteWithOptions(t.Context(), st, "COMMAND [1700000000] CHANGE_HOST_CHECK_COMMAND;web-01;check_icmp\n",
		ExecuteOptions{Role: "admin", CommandExecutor: exec}); err != nil {
		t.Fatalf("admin CHANGE_HOST_CHECK_COMMAND failed: %v", err)
	}
	if executed != 2 {
		t.Fatalf("expected 2 allowed commands executed, got %d", executed)
	}
}

func TestScopedStatusAndServicesByHostGroup(t *testing.T) {
	st := newConfiguredStore(t)

	// 1. GET status respects AuthUser scope (alice sees only web-01 and its 1 service, not web-02 or db-01).
	adminStatus := queryAs(t, st, ExecuteOptions{Role: "admin"}, "GET status\nColumns: total_hosts total_services\n")
	if len(adminStatus) != 1 || adminStatus[0][0] != 3 || adminStatus[0][1] != 1 {
		t.Fatalf("unexpected admin status counts: %v", adminStatus)
	}
	aliceStatus := queryAs(t, st, ExecuteOptions{Role: "viewer", AuthUser: "alice"}, "GET status\nColumns: total_hosts total_services\n")
	if len(aliceStatus) != 1 || aliceStatus[0][0] != 1 || aliceStatus[0][1] != 1 {
		t.Fatalf("expected scoped alice status [1, 1], got %v", aliceStatus)
	}

	// 2. GET servicesbyhostgroup does NOT leak out-of-scope hostgroups:
	// bob has access to service web-01/HTTP, but NOT host web-01 (whose hostgroup is "web").
	bobRows := queryAs(t, st, ExecuteOptions{Role: "viewer", AuthUser: "bob"}, "GET servicesbyhostgroup\nColumns: host_name description hostgroup_name\n")
	if len(bobRows) != 0 {
		t.Fatalf("expected 0 servicesbyhostgroup rows for bob (web-01 host is out of bob's scope), got %v", bobRows)
	}
	// alice DOES own host web-01, so alice sees web-01/HTTP in hostgroup "web".
	aliceRows := queryAs(t, st, ExecuteOptions{Role: "viewer", AuthUser: "alice"}, "GET servicesbyhostgroup\nColumns: host_name description hostgroup_name\n")
	if len(aliceRows) != 1 || aliceRows[0][2] != "web" {
		t.Fatalf("expected alice to see web-01/HTTP in hostgroup web, got %v", aliceRows)
	}
}
