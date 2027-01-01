// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/catalog"
)

func buildTestDelegationScope(t *testing.T) *catalog.Scope {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"contacts": []map[string]any{
			{"name": "web-lead"},
			{"name": "db-team"},
		},
		"hosts": []map[string]any{
			{"name": "web-01", "contacts": []string{"web-lead"}},
			{"name": "db-01", "contacts": []string{"db-team"}},
		},
		"services": []map[string]any{
			{"host_name": "web-01", "description": "HTTP", "contacts": []string{"web-lead"}},
			{"host_name": "db-01", "description": "PG", "contacts": []string{"db-team"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return cat.ScopeFor("web-lead")
}

func TestValidateDelegatedWrite(t *testing.T) {
	scope := buildTestDelegationScope(t)
	outsideHosts := map[string]bool{"db-01": true, "secret-01": true}
	existsOutside := func(h string) bool { return outsideHosts[h] }

	ownExisting := "define host {\n host_name web-01\n contacts web-lead\n}\n"
	foreignExisting := "define host {\n host_name db-01\n contacts db-team\n}\n"

	tests := []struct {
		name       string
		relPath    string
		existing   string
		next       string
		contact    string
		wantStatus int
		wantCode   string
		wantDetail string
	}{
		{
			name:       "empty contact (admin) bypasses delegation check",
			relPath:    "shinken.cfg",
			existing:   foreignExisting,
			next:       "$USER9$=secret\n",
			contact:    "",
			wantStatus: 0,
		},
		{
			name:       "cannot overwrite file containing out-of-scope host",
			relPath:    "shared.cfg",
			existing:   foreignExisting,
			next:       "define host {\n host_name web-02\n contacts web-lead\n}\n",
			contact:    "web-lead",
			wantStatus: statusForbidden, wantCode: "delegation_scope_violation",
		},
		{
			name:       "template override rejected by raw content check",
			relPath:    "team-web.cfg",
			existing:   ownExisting,
			next:       "define host {\n name generic-host\n register 0\n contacts web-lead\n}\n",
			contact:    "web-lead",
			wantStatus: statusForbidden, wantCode: "delegation_scope_violation",
		},
		{
			name:       "event_handler rejected by raw content check",
			relPath:    "team-web.cfg",
			existing:   ownExisting,
			next:       "define host {\n host_name web-02\n contacts web-lead\n event_handler restart_app\n}\n",
			contact:    "web-lead",
			wantStatus: statusForbidden, wantCode: "delegation_scope_violation",
		},
		{
			name:       "host missing host_name rejected",
			relPath:    "team-web.cfg",
			existing:   ownExisting,
			next:       "define host {\n address 10.0.0.2\n contacts web-lead\n}\n",
			contact:    "web-lead",
			wantStatus: statusForbidden, wantCode: "delegation_scope_violation",
			wantDetail: "host_name",
		},
		{
			name:       "host without self contact and outside scope rejected",
			relPath:    "team-web.cfg",
			existing:   ownExisting,
			next:       "define host {\n host_name rogue-01\n contacts other-team\n}\n",
			contact:    "web-lead",
			wantStatus: statusForbidden, wantCode: "delegation_scope_violation",
		},
		{
			name:       "hijacking existing out-of-scope host blocked via hostExistsOutsideScope",
			relPath:    "team-web.cfg",
			existing:   ownExisting,
			next:       "define host {\n host_name db-01\n contacts web-lead\n}\n",
			contact:    "web-lead",
			wantStatus: statusForbidden, wantCode: "delegation_scope_violation",
			wantDetail: "cannot redefine a host outside your contact scope",
		},
		{
			name:       "adding service onto existing out-of-scope host blocked",
			relPath:    "team-web.cfg",
			existing:   ownExisting,
			next:       "define service {\n host_name db-01\n service_description Evil\n contacts web-lead\n}\n",
			contact:    "web-lead",
			wantStatus: statusForbidden, wantCode: "delegation_scope_violation",
			wantDetail: "cannot add or edit a service on a host outside your contact scope",
		},
		{
			name:       "service outside scope without self contact blocked",
			relPath:    "team-web.cfg",
			existing:   ownExisting,
			next:       "define service {\n host_name brand-new-01\n service_description HTTP\n contacts other-team\n}\n",
			contact:    "web-lead",
			wantStatus: statusForbidden, wantCode: "delegation_scope_violation",
		},
		{
			name:       "valid new host and service in scope allowed",
			relPath:    "team-web.cfg",
			existing:   ownExisting,
			next:       ownExisting + "define host {\n host_name web-02\n contacts web-lead\n}\ndefine service {\n host_name web-01\n service_description HTTPS\n contacts web-lead\n}\n",
			contact:    "web-lead",
			wantStatus: 0,
		},
		{
			name:       "valid edit of existing in-scope host allowed",
			relPath:    "team-web.cfg",
			existing:   ownExisting,
			next:       "define host {\n host_name web-01\n alias Updated Web\n contacts web-lead\n}\n",
			contact:    "web-lead",
			wantStatus: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status, code, detail := validateDelegatedWrite(tc.relPath, tc.existing, tc.next, tc.contact, scope, existsOutside)
			if status != tc.wantStatus || code != tc.wantCode {
				t.Fatalf("got (%d, %q, %q), want (%d, %q)", status, code, detail, tc.wantStatus, tc.wantCode)
			}
			if tc.wantDetail != "" && !strings.Contains(detail, tc.wantDetail) {
				t.Fatalf("detail %q does not contain %q", detail, tc.wantDetail)
			}
		})
	}
}

func TestContainsCSVToken(t *testing.T) {
	tests := []struct {
		raw, want string
		expect    bool
	}{
		{"web-lead, ops", "web-lead", true},
		{"ops, WEB-LEAD", "web-lead", true},
		{"ops, db-lead", "web-lead", false},
		{"", "web-lead", false},
	}
	for _, tc := range tests {
		if got := containsCSVToken(tc.raw, tc.want); got != tc.expect {
			t.Errorf("containsCSVToken(%q, %q) = %v, want %v", tc.raw, tc.want, got, tc.expect)
		}
	}
}
