// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/store"
)

func TestSavedViewPermissions(t *testing.T) {
	unauth := viewPrincipal{}
	admin := viewPrincipal{Authenticated: true, Username: "admin", Role: "admin"}
	alice := viewPrincipal{
		Authenticated: true, Username: "alice", Role: "operator",
		Contact: "alice-c", Groups: map[string]bool{"team-web": true, "sre": true},
	}
	bob := viewPrincipal{
		Authenticated: true, Username: "bob", Role: "operator",
		Contact: "bob-c", Groups: map[string]bool{"team-web": true},
	}
	charlie := viewPrincipal{
		Authenticated: true, Username: "charlie", Role: "viewer",
		Contact: "charlie-c", Groups: map[string]bool{"team-db": true},
	}

	privateView := store.SavedView{ID: "v-priv", Owner: "alice", ShareScope: "private", ShareAccess: "view"}
	groupViewRO := store.SavedView{ID: "v-grp-ro", Owner: "alice", ShareScope: "groups", ShareGroups: []string{"team-web"}, ShareAccess: "view"}
	groupViewRW := store.SavedView{ID: "v-grp-rw", Owner: "alice", ShareScope: "groups", ShareGroups: []string{"team-web"}, ShareAccess: "edit"}
	directContactView := store.SavedView{ID: "v-contact", Owner: "alice", ShareScope: "groups", ShareGroups: []string{"CHARLIE-C"}, ShareAccess: "view"}
	allViewRO := store.SavedView{ID: "v-all-ro", Owner: "admin", ShareScope: "all", ShareAccess: "view"}
	legacyShared := store.SavedView{ID: "v-legacy", Owner: "admin", Shared: true, ShareAccess: "edit"}

	tests := []struct {
		name     string
		p        viewPrincipal
		v        store.SavedView
		wantView bool
		wantEdit bool
	}{
		{"unauth cannot view or edit all view", unauth, allViewRO, false, false},
		{"admin sees and edits private view", admin, privateView, true, true},
		{"owner sees and edits private view", alice, privateView, true, true},
		{"non-owner blocked from private view", bob, privateView, false, false},
		{"group member sees RO group view but cannot edit", bob, groupViewRO, true, false},
		{"group member sees and edits RW group view", bob, groupViewRW, true, true},
		{"non-member blocked from RW group view", charlie, groupViewRW, false, false},
		{"direct contact match case-insensitive", charlie, directContactView, true, false},
		{"everyone sees global view", charlie, allViewRO, true, false},
		{"legacy shared=true grants all scope", bob, legacyShared, true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := canViewSavedView(tc.p, tc.v); got != tc.wantView {
				t.Errorf("canViewSavedView = %v, want %v", got, tc.wantView)
			}
			if got := canEditSavedView(tc.p, tc.v); got != tc.wantEdit {
				t.Errorf("canEditSavedView = %v, want %v", got, tc.wantEdit)
			}
		})
	}
}

func TestAuthorizeSavedViewSharing(t *testing.T) {
	unauth := viewPrincipal{}
	admin := viewPrincipal{Authenticated: true, Username: "admin", Role: "admin"}
	op := viewPrincipal{
		Authenticated: true, Username: "alice", Role: "operator",
		Contact: "alice-c", Groups: map[string]bool{"team-web": true, "sre": true},
	}
	viewer := viewPrincipal{
		Authenticated: true, Username: "view", Role: "viewer",
		Contact: "view-c", Groups: map[string]bool{"team-web": true},
	}

	tests := []struct {
		name     string
		p        viewPrincipal
		scope    string
		groups   []string
		defTeam  bool
		wantCode string
	}{
		{"unauthenticated", unauth, "private", nil, false, "forbidden"},
		{"admin can share all + default", admin, "all", nil, true, ""},
		{"admin can share any groups", admin, "groups", []string{"team-db"}, true, ""},
		{"operator cannot share all", op, "all", nil, false, "forbidden"},
		{"operator can share subset of own groups + default", op, "groups", []string{"team-web", "sre"}, true, ""},
		{"operator blocked if missing any target group", op, "groups", []string{"team-web", "team-db"}, false, "forbidden"},
		{"viewer can share own group without default", viewer, "groups", []string{"team-web"}, false, ""},
		{"viewer blocked from default_for_team", viewer, "groups", []string{"team-web"}, true, "forbidden"},
		{"operator private default allowed", op, "private", nil, true, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, _ := authorizeSavedViewSharing(tc.p, tc.scope, tc.groups, tc.defTeam)
			if code != tc.wantCode {
				t.Errorf("authorizeSavedViewSharing = %q, want %q", code, tc.wantCode)
			}
		})
	}
}

func TestSelectDefaultSavedView(t *testing.T) {
	bob := viewPrincipal{
		Authenticated: true, Username: "bob", Role: "operator",
		Contact: "bob-c", Groups: map[string]bool{"team-web": true},
	}

	globalDefault := store.SavedView{ID: "global", Owner: "admin", ShareScope: "all", Shared: true, DefaultForTeam: true}
	personalDefault := store.SavedView{ID: "personal", Owner: "bob", ShareScope: "private", DefaultForTeam: true}
	teamDefault := store.SavedView{ID: "team", Owner: "alice", ShareScope: "groups", ShareGroups: []string{"team-web"}, DefaultForTeam: true}
	otherTeamDefault := store.SavedView{ID: "other-team", Owner: "charlie", ShareScope: "groups", ShareGroups: []string{"team-db"}, DefaultForTeam: true}
	nonDefault := store.SavedView{ID: "not-default", Owner: "alice", ShareScope: "groups", ShareGroups: []string{"team-web"}, DefaultForTeam: false}

	tests := []struct {
		name   string
		views  []store.SavedView
		wantID string
	}{
		{"none eligible", []store.SavedView{nonDefault, otherTeamDefault}, ""},
		{"global only", []store.SavedView{globalDefault, otherTeamDefault}, "global"},
		{"personal beats global", []store.SavedView{globalDefault, personalDefault}, "personal"},
		{"group team home beats personal and global", []store.SavedView{globalDefault, personalDefault, teamDefault}, "team"},
		{"order independent scoring", []store.SavedView{teamDefault, globalDefault, personalDefault}, "team"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := selectDefaultSavedView(bob, tc.views)
			if tc.wantID == "" {
				if got != nil {
					t.Fatalf("expected nil, got %+v", got)
				}
				return
			}
			if got == nil || got.ID != tc.wantID {
				t.Fatalf("selectDefaultSavedView = %+v, want ID %q", got, tc.wantID)
			}
		})
	}
}

func TestNormalizeSavedViewCreateAndApplyUpdate(t *testing.T) {
	alice := viewPrincipal{
		Authenticated: true, Username: "alice", Role: "operator",
		Contact: "alice-c", Groups: map[string]bool{"team-web": true},
	}
	bob := viewPrincipal{
		Authenticated: true, Username: "bob", Role: "operator",
		Contact: "bob-c", Groups: map[string]bool{"team-web": true},
	}
	admin := viewPrincipal{Authenticated: true, Username: "admin", Role: "admin"}

	createTests := []struct {
		name       string
		p          viewPrincipal
		in         savedViewCreateInput
		wantStatus int
		wantCode   string
	}{
		{
			name:       "valid group portal defaults kind and cleans groups",
			p:          alice,
			in:         savedViewCreateInput{Name: "  Web Ops ", ShareScope: "GROUPS", ShareGroups: []string{" team-web ", "team-web", ""}, ShareAccess: "EDIT", DefaultForTeam: true, Filters: json.RawMessage(`not-json`)},
			wantStatus: 0,
		},
		{
			name:       "empty name rejected",
			p:          alice,
			in:         savedViewCreateInput{Name: "   "},
			wantStatus: statusBadRequest, wantCode: "invalid_input",
		},
		{
			name:       "too long name rejected",
			p:          alice,
			in:         savedViewCreateInput{Name: strings.Repeat("a", 121)},
			wantStatus: statusBadRequest, wantCode: "invalid_input",
		},
		{
			name:       "invalid kind rejected",
			p:          alice,
			in:         savedViewCreateInput{Name: "v", Kind: "bogus"},
			wantStatus: statusBadRequest, wantCode: "invalid_input",
		},
		{
			name:       "invalid share_scope rejected",
			p:          alice,
			in:         savedViewCreateInput{Name: "v", ShareScope: "org"},
			wantStatus: statusBadRequest, wantCode: "invalid_input",
		},
		{
			name:       "groups scope with empty share_groups rejected",
			p:          alice,
			in:         savedViewCreateInput{Name: "v", ShareScope: "groups", ShareGroups: []string{"  "}},
			wantStatus: statusBadRequest, wantCode: "invalid_input",
		},
		{
			name:       "invalid share_access rejected",
			p:          alice,
			in:         savedViewCreateInput{Name: "v", ShareAccess: "admin"},
			wantStatus: statusBadRequest, wantCode: "invalid_input",
		},
		{
			name:       "operator sharing all forbidden",
			p:          alice,
			in:         savedViewCreateInput{Name: "v", ShareScope: "all"},
			wantStatus: statusForbidden, wantCode: "forbidden",
		},
	}

	var created store.SavedView
	for _, tc := range createTests {
		t.Run("create/"+tc.name, func(t *testing.T) {
			v, status, code, _ := normalizeSavedViewCreate(tc.in, tc.p, "view-1")
			if status != tc.wantStatus || code != tc.wantCode {
				t.Fatalf("got status=%d code=%q, want status=%d code=%q", status, code, tc.wantStatus, tc.wantCode)
			}
			if status == 0 {
				created = v
				if v.Kind != "portal" || v.Name != "Web Ops" || len(v.ShareGroups) != 1 || v.ShareGroups[0] != "team-web" || v.ShareAccess != "edit" || string(v.Filters) != `{}` {
					t.Fatalf("unexpected normalized view: %+v", v)
				}
			}
		})
	}

	strPtr := func(s string) *string { return &s }
	boolPtr := func(b bool) *bool { return &b }
	rawPtr := func(s string) *json.RawMessage { r := json.RawMessage(s); return &r }

	updateTests := []struct {
		name       string
		p          viewPrincipal
		in         savedViewUpdateInput
		wantStatus int
		check      func(t *testing.T, v store.SavedView)
	}{
		{
			name:       "shared editor can update layout",
			p:          bob,
			in:         savedViewUpdateInput{Layout: rawPtr(`{"widgets":["w1"]}`)},
			wantStatus: 0,
			check: func(t *testing.T, v store.SavedView) {
				if string(v.Layout) != `{"widgets":["w1"]}` {
					t.Errorf("unexpected layout: %s", string(v.Layout))
				}
			},
		},
		{
			name:       "shared editor cannot alter sharing settings",
			p:          bob,
			in:         savedViewUpdateInput{ShareScope: strPtr("all")},
			wantStatus: statusForbidden,
		},
		{
			name:       "owner switches to private clears share_groups",
			p:          alice,
			in:         savedViewUpdateInput{ShareScope: strPtr("private")},
			wantStatus: 0,
			check: func(t *testing.T, v store.SavedView) {
				if v.Shared || v.ShareScope != "private" || len(v.ShareGroups) != 0 {
					t.Errorf("expected private without groups, got %+v", v)
				}
			},
		},
		{
			name:       "owner cannot escalate to all via shared=true",
			p:          alice,
			in:         savedViewUpdateInput{Shared: boolPtr(true)},
			wantStatus: statusForbidden,
		},
		{
			name:       "admin can escalate to all",
			p:          admin,
			in:         savedViewUpdateInput{ShareScope: strPtr("all")},
			wantStatus: 0,
			check: func(t *testing.T, v store.SavedView) {
				if !v.Shared || v.ShareScope != "all" || v.ShareGroups != nil {
					t.Errorf("expected all scope, got %+v", v)
				}
			},
		},
		{
			name:       "empty name update rejected",
			p:          alice,
			in:         savedViewUpdateInput{Name: strPtr("   ")},
			wantStatus: statusBadRequest,
		},
	}

	for _, tc := range updateTests {
		t.Run("update/"+tc.name, func(t *testing.T) {
			next, status, _, _ := applySavedViewUpdate(created, tc.in, tc.p)
			if status != tc.wantStatus {
				t.Fatalf("got status=%d, want %d", status, tc.wantStatus)
			}
			if status == 0 && tc.check != nil {
				tc.check(t, next)
			}
		})
	}
}
