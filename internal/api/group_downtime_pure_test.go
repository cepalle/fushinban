// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
)

func buildTestCatalogForGroupDT(t *testing.T) *catalog.Catalog {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"contacts": []domain.Contact{
			{Name: "alice", ContactGroups: []string{"team-a"}},
			{Name: "bob", ContactGroups: []string{"team-b"}},
			{Name: "readonly", CanSubmitCommands: new(false)},
		},
		"contact_groups": []domain.ContactGroup{
			{Name: "team-a", Members: []string{"alice"}},
			{Name: "team-b", Members: []string{"bob"}},
		},
		"hosts": []domain.Host{
			{Name: "gw-1", Realm: "eu-west", Contacts: []string{"alice", "readonly"}},
			{Name: "web-1", Realm: "eu-west", Contacts: []string{"alice"}},
			{Name: "leaf-1", Realm: "eu-west", Contacts: []string{"alice"}},
			{Name: "db-1", Realm: "eu-west", Contacts: []string{"bob"}},
			{Name: "behind-db", Realm: "eu-west", Contacts: []string{"alice"}},
		},
		"services": []domain.Service{
			{HostName: "gw-1", Description: "PING", Contacts: []string{"alice"}},
			{HostName: "web-1", Description: "HTTP", Contacts: []string{"alice"}},
			{HostName: "db-1", Description: "PG", Contacts: []string{"bob"}},
			{HostName: "db-1", Description: "SHARED", Contacts: []string{"alice", "bob"}},
		},
		"host_groups": []domain.HostGroup{
			{Name: "core", Members: []string{"gw-1"}},
			{Name: "mixed", Members: []string{"web-1", "db-1"}},
			{Name: "bob-only", Members: []string{"db-1"}},
		},
		"service_groups": []domain.ServiceGroup{
			{Name: "all-svcs", Members: []domain.ServiceKey{
				{HostName: "web-1", Description: "HTTP"},
				{HostName: "db-1", Description: "PG"},
			}},
		},
	})
	if err != nil {
		t.Fatalf("marshal test catalog: %v", err)
	}
	cat, err := catalog.Parse(raw)
	if err != nil {
		t.Fatalf("catalog.Parse: %v", err)
	}
	return cat
}

func TestValidateGroupDowntimeRequest(t *testing.T) {
	now := time.Date(2027, 8, 1, 10, 0, 0, 0, time.UTC)
	start := now.Add(time.Hour)
	end := now.Add(3 * time.Hour)
	past := now.Add(-time.Hour)
	fixedFalse := false

	cases := []struct {
		name     string
		req      GroupDowntimeRequest
		wantErr  bool
		wantCode string
	}{
		{
			name: "valid defaults",
			req:  GroupDowntimeRequest{TargetType: "hostgroup", TargetName: "core", Comment: "  patch  "},
		},
		{
			name: "valid flexible with duration",
			req: GroupDowntimeRequest{
				TargetType: "realm", TargetName: "eu-west", IncludeServices: true, Propagate: true,
				StartTime: &start, EndTime: &end, Fixed: &fixedFalse, Duration: 900, Comment: "upgrade",
			},
		},
		{
			name:     "invalid target_type",
			req:      GroupDowntimeRequest{TargetType: "host", TargetName: "web-1", Comment: "x"},
			wantErr:  true,
			wantCode: "invalid_input",
		},
		{
			name:     "empty target_name",
			req:      GroupDowntimeRequest{TargetType: "hostgroup", TargetName: "  ", Comment: "x"},
			wantErr:  true,
			wantCode: "invalid_input",
		},
		{
			name:     "empty comment",
			req:      GroupDowntimeRequest{TargetType: "hostgroup", TargetName: "core", Comment: "   "},
			wantErr:  true,
			wantCode: "invalid_input",
		},
		{
			name:     "negative duration",
			req:      GroupDowntimeRequest{TargetType: "hostgroup", TargetName: "core", Comment: "x", Duration: -10},
			wantErr:  true,
			wantCode: "invalid_input",
		},
		{
			name:     "end before start",
			req:      GroupDowntimeRequest{TargetType: "hostgroup", TargetName: "core", Comment: "x", StartTime: &start, EndTime: &past},
			wantErr:  true,
			wantCode: "invalid_time_range",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			norm, code, err := validateGroupDowntimeRequest(tc.req, now)
			if tc.wantErr {
				if err == nil || code != tc.wantCode {
					t.Fatalf("got err=%v code=%q, want err with code %q", err, code, tc.wantCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if norm.Comment == "" {
				t.Fatalf("expected trimmed non-empty comment")
			}
		})
	}
}

func TestResolveGroupDowntimePlan_ScopePropagationAndCycles(t *testing.T) {
	cat := buildTestCatalogForGroupDT(t)
	now := time.Date(2027, 8, 1, 10, 0, 0, 0, time.UTC)

	hosts := []domain.HostStatus{
		{Name: "gw-1", Realm: "eu-west", HostGroups: []string{"core"}, Parents: []string{"leaf-1"}}, // intentional cycle gw-1 -> web-1 -> leaf-1 -> gw-1
		{Name: "web-1", Realm: "eu-west", HostGroups: []string{"mixed"}, Parents: []string{"gw-1"}},
		{Name: "leaf-1", Realm: "eu-west", HostGroups: []string{"edge"}, Parents: []string{"web-1"}},
		{Name: "db-1", Realm: "eu-west", HostGroups: []string{"mixed", "bob-only"}, Parents: []string{"gw-1"}},
		{Name: "behind-db", Realm: "eu-west", HostGroups: []string{"edge"}, Parents: []string{"db-1"}},
	}
	services := []domain.ServiceStatus{
		{HostName: "gw-1", Description: "PING", Realm: "eu-west"},
		{HostName: "web-1", Description: "HTTP", Realm: "eu-west", ServiceGroups: []string{"all-svcs"}},
		{HostName: "db-1", Description: "PG", Realm: "eu-west", ServiceGroups: []string{"all-svcs"}},
		{HostName: "db-1", Description: "SHARED", Realm: "eu-west"},
	}

	aliceScope := cat.ScopeFor("alice")
	roScope := cat.ScopeFor("readonly")

	t.Run("hostgroup propagation is cycle-safe and never traverses or counts hidden out-of-scope tenants", func(t *testing.T) {
		norm, _, err := validateGroupDowntimeRequest(GroupDowntimeRequest{
			TargetType: "hostgroup", TargetName: "core", IncludeServices: true, Propagate: true, Comment: "core upgrade",
		}, now)
		if err != nil {
			t.Fatal(err)
		}
		plan := resolveGroupDowntimePlan(norm, hosts, services, cat, aliceScope, now)
		// Direct: gw-1 (visible & commandable)
		// Propagated children of gw-1: web-1 (visible) -> leaf-1 (visible, cycle to gw-1 ignored),
		// db-1 (NOT visible to alice -> skipped completely, NOT counted in Denied, does NOT traverse to behind-db or db-1's services!).
		// Services on visible matched hosts: gw-1/PING, web-1/HTTP.
		gotTargets := make(map[string]bool)
		for _, c := range plan.Commands {
			gotTargets[targetLabel(c.ObjectType, c.HostName, c.ServiceDesc)] = true
		}
		for _, want := range []string{"gw-1", "web-1", "leaf-1", "gw-1/PING", "web-1/HTTP"} {
			if !gotTargets[want] {
				t.Errorf("missing expected target %q in %v", want, gotTargets)
			}
		}
		for _, forbidden := range []string{"db-1", "db-1/PG", "db-1/SHARED", "behind-db"} {
			if gotTargets[forbidden] {
				t.Errorf("out-of-scope or leaked target %q must NOT be in commands", forbidden)
			}
		}
		if plan.Denied != 0 {
			t.Fatalf("expected Denied=0 (hidden out-of-scope members must never leak into Denied), got %d", plan.Denied)
		}
	})

	t.Run("0 visible objects in existing out-of-scope group yields 0 commands and 0 denied (no leak)", func(t *testing.T) {
		norm, _, _ := validateGroupDowntimeRequest(GroupDowntimeRequest{
			TargetType: "hostgroup", TargetName: "bob-only", Comment: "attempt",
		}, now)
		plan := resolveGroupDowntimePlan(norm, hosts, services, cat, aliceScope, now)
		if plan.TotalMatched != 0 || len(plan.Commands) != 0 || plan.Denied != 0 {
			t.Fatalf("expected zero visible matches and zero denied (TotalMatched=0, Commands=0, Denied=0), got %+v", plan)
		}
	})

	t.Run("read-only contact sees visible object as denied with 0 commands (403)", func(t *testing.T) {
		norm, _, _ := validateGroupDowntimeRequest(GroupDowntimeRequest{
			TargetType: "hostgroup", TargetName: "core", Comment: "ro attempt",
		}, now)
		plan := resolveGroupDowntimePlan(norm, hosts, services, cat, roScope, now)
		if plan.TotalMatched != 1 || len(plan.Commands) != 0 || plan.Denied != 1 {
			t.Fatalf("expected read-only contact to see 1 visible denied target and 0 commands, got %+v", plan)
		}
	})

	t.Run("missing hostgroup yields TotalMatched=0 (404 for unrestricted)", func(t *testing.T) {
		norm, _, _ := validateGroupDowntimeRequest(GroupDowntimeRequest{
			TargetType: "hostgroup", TargetName: "does-not-exist", Comment: "x",
		}, now)
		plan := resolveGroupDowntimePlan(norm, hosts, services, cat, catalog.Everything(), now)
		if plan.TotalMatched != 0 || len(plan.Commands) != 0 {
			t.Fatalf("expected 404 shape (TotalMatched=0), got %+v", plan)
		}
	})

	t.Run("servicegroup filters strictly to visible scope without counting hidden members in Denied", func(t *testing.T) {
		norm, _, _ := validateGroupDowntimeRequest(GroupDowntimeRequest{
			TargetType: "servicegroup", TargetName: "all-svcs", Comment: "svc maint",
		}, now)
		plan := resolveGroupDowntimePlan(norm, hosts, services, cat, aliceScope, now)
		if len(plan.Commands) != 1 || plan.Commands[0].HostName != "web-1" || plan.Commands[0].ServiceDesc != "HTTP" || plan.Denied != 0 {
			t.Fatalf("unexpected servicegroup plan: %+v", plan)
		}
	})

	t.Run("realm target matches hosts and services", func(t *testing.T) {
		norm, _, _ := validateGroupDowntimeRequest(GroupDowntimeRequest{
			TargetType: "realm", TargetName: "EU-WEST", IncludeServices: true, Comment: "realm maint",
		}, now)
		plan := resolveGroupDowntimePlan(norm, hosts, services, cat, catalog.Everything(), now)
		if len(plan.Commands) != len(hosts)+len(services) || plan.Denied != 0 {
			t.Fatalf("expected %d realm targets, got %d (denied=%d)", len(hosts)+len(services), len(plan.Commands), plan.Denied)
		}
	})
}

func TestRecurringScopeHelpers(t *testing.T) {
	cat := buildTestCatalogForGroupDT(t)
	hosts := []domain.HostStatus{
		{Name: "gw-1", Realm: "eu-west", HostGroups: []string{"core"}},
		{Name: "web-1", Realm: "eu-west", HostGroups: []string{"mixed"}},
		{Name: "db-1", Realm: "eu-west", HostGroups: []string{"mixed", "bob-only"}},
	}
	services := []domain.ServiceStatus{
		{HostName: "web-1", Description: "HTTP", ServiceGroups: []string{"all-svcs"}},
		{HostName: "db-1", Description: "PG", ServiceGroups: []string{"all-svcs"}},
	}

	alice := cat.ScopeFor("alice")
	ro := cat.ScopeFor("readonly")

	mixedSched := domain.RecurringDowntime{TargetType: domain.RecurringTargetHostgroup, TargetName: "mixed"}
	coreSched := domain.RecurringDowntime{TargetType: domain.RecurringTargetHostgroup, TargetName: "core"}
	bobSched := domain.RecurringDowntime{TargetType: domain.RecurringTargetHostgroup, TargetName: "bob-only"}

	// Alice can VIEW mixed (owns web-1), cannot VIEW bob-only.
	if !canViewRecurringDowntime(mixedSched, hosts, services, cat, alice) {
		t.Fatal("alice should view mixed hostgroup schedule")
	}
	if canViewRecurringDowntime(bobSched, hosts, services, cat, alice) {
		t.Fatal("alice must NOT view bob-only hostgroup schedule")
	}

	// Alice can MANAGE core (100% of members in scope), MUST NOT manage mixed (contains Bob's db-1)!
	if !canManageRecurringDowntime(coreSched, hosts, services, cat, alice) {
		t.Fatal("alice should manage core hostgroup schedule")
	}
	if canManageRecurringDowntime(mixedSched, hosts, services, cat, alice) {
		t.Fatal("alice MUST NOT manage mixed hostgroup containing out-of-scope db-1")
	}
	if canManageRecurringDowntime(coreSched, hosts, services, cat, ro) {
		t.Fatal("read-only contact MUST NOT manage recurring downtime")
	}
}
