// SPDX-License-Identifier: AGPL-3.0-or-later

package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/cepalle/shinken-go/internal/store"
)

func testSavedViewsAndDelegation(t *testing.T, st FullStore) {
	ctx := context.Background()

	// 1. User delegation flag roundtrip & persistence.
	u, err := st.CreateUser(ctx, store.User{
		Username:        "delegated-lead",
		PasswordHash:    "$2a$04$dummyhashdummyhashdummyhashdummyhashdummyhashdummyha",
		Role:            "operator",
		DisplayName:     "Delegated Lead",
		ContactName:     "team-web",
		CanManageConfig: true,
	})
	if err != nil {
		t.Fatalf("CreateUser delegated: %v", err)
	}
	if !u.CanManageConfig {
		t.Fatal("expected CanManageConfig=true on created user")
	}
	updated, err := st.SetUserCanManageConfig(ctx, u.ID, false)
	if err != nil || updated.CanManageConfig {
		t.Fatalf("SetUserCanManageConfig(false): user=%+v err=%v", updated, err)
	}
	updated, err = st.SetUserCanManageConfig(ctx, u.ID, true)
	if err != nil || !updated.CanManageConfig {
		t.Fatalf("SetUserCanManageConfig(true): user=%+v err=%v", updated, err)
	}
	fetched, err := st.GetUserByID(ctx, u.ID)
	if err != nil || !fetched.CanManageConfig {
		t.Fatalf("GetUserByID delegation mismatch: user=%+v err=%v", fetched, err)
	}

	// 2. SavedViews CRUD, sharing scopes, and validation.
	if _, err := st.SaveSavedView(ctx, store.SavedView{ID: "bad", Name: "Bad", Kind: "invalid", Owner: "alice"}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid kind, got %v", err)
	}
	v1, err := st.SaveSavedView(ctx, store.SavedView{
		ID:             "view-priv",
		Name:           "Alice Private",
		Kind:           "portal",
		Owner:          "alice",
		ShareScope:     "private",
		Filters:        json.RawMessage(`{"realm":"eu-west"}`),
		Layout:         json.RawMessage(`{"widgets":[{"type":"weather"}]}`),
		DefaultForTeam: false,
	})
	if err != nil {
		t.Fatalf("SaveSavedView private: %v", err)
	}
	v2, err := st.SaveSavedView(ctx, store.SavedView{
		ID:             "view-team",
		Name:           "Team Portal",
		Kind:           "portal",
		Owner:          "alice",
		Team:           "web",
		ShareScope:     "groups",
		ShareGroups:    []string{"team-web", "sre"},
		ShareAccess:    "edit",
		DefaultForTeam: true,
	})
	if err != nil {
		t.Fatalf("SaveSavedView team: %v", err)
	}
	if v2.ShareScope != "groups" || len(v2.ShareGroups) != 2 || v2.ShareAccess != "edit" || !v2.DefaultForTeam {
		t.Fatalf("unexpected saved view fields: %+v", v2)
	}

	got, err := st.GetSavedView(ctx, v1.ID)
	if err != nil || got.Name != "Alice Private" {
		t.Fatalf("GetSavedView: got=%+v err=%v", got, err)
	}

	// Bob sees shared/group views, not Alice's private view.
	bobViews, err := st.ListSavedViews(ctx, "bob", true)
	if err != nil {
		t.Fatalf("ListSavedViews(bob): %v", err)
	}
	if len(bobViews) != 1 || bobViews[0].ID != v2.ID {
		t.Fatalf("expected bob to see only shared view %q, got %+v", v2.ID, bobViews)
	}

	// Owner list with includeShared=false sees both of Alice's own views.
	aliceOwn, err := st.ListSavedViews(ctx, "alice", false)
	if err != nil || len(aliceOwn) != 2 {
		t.Fatalf("ListSavedViews(alice, false): len=%d err=%v", len(aliceOwn), err)
	}

	// Update preserves original owner and created_at.
	v1.Name = "Alice Updated"
	v1.Owner = "mallory"
	v1Upd, err := st.SaveSavedView(ctx, *v1)
	if err != nil || v1Upd.Name != "Alice Updated" || v1Upd.Owner != "alice" {
		t.Fatalf("SaveSavedView update: got=%+v err=%v", v1Upd, err)
	}

	if err := st.DeleteSavedView(ctx, v1.ID); err != nil {
		t.Fatalf("DeleteSavedView: %v", err)
	}
	if _, err := st.GetSavedView(ctx, v1.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	if err := st.DeleteSavedView(ctx, "nonexistent"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound deleting missing view, got %v", err)
	}
}
