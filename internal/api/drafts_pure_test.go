// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/store"
)

func TestApplyDraftTransition(t *testing.T) {
	now := time.Date(2027, 4, 10, 15, 30, 0, 0, time.UTC)
	owner := draftActor{Username: "weblead", Role: "operator", Actor: "weblead"}
	other := draftActor{Username: "dblead", Role: "operator", Actor: "dblead"}
	admin := draftActor{Username: "admin", Role: "admin", Actor: "admin"}

	oneChange := []store.ConfigDraftChange{
		{Path: "team-web.cfg", Action: "upsert", Content: "define host { host_name web-02 }"},
	}
	strPtr := func(s string) *string { return &s }
	chPtr := func(c []store.ConfigDraftChange) *[]store.ConfigDraftChange { return &c }

	tests := []struct {
		name       string
		existing   store.ConfigDraft
		op         draftOp
		actor      draftActor
		wantStatus int
		wantCode   string
		check      func(t *testing.T, next store.ConfigDraft)
	}{
		{
			name:     "owner updates draft title and changes",
			existing: store.ConfigDraft{ID: "d1", Author: "weblead", Status: "draft", Title: "Old"},
			op:       draftOp{Kind: draftOpUpdate, Title: strPtr("  New Title "), Changes: chPtr(oneChange)},
			actor:    owner,
			check: func(t *testing.T, next store.ConfigDraft) {
				if next.Title != "New Title" || next.Status != "draft" || len(next.Changes) != 1 {
					t.Errorf("unexpected updated draft: %+v", next)
				}
			},
		},
		{
			name:     "changing content on pending_review resets status to draft",
			existing: store.ConfigDraft{ID: "d1", Author: "weblead", Status: "pending_review", Changes: oneChange},
			op:       draftOp{Kind: draftOpUpdate, Changes: chPtr([]store.ConfigDraftChange{{Path: "team-web.cfg", Action: "DELETE"}})},
			actor:    owner,
			check: func(t *testing.T, next store.ConfigDraft) {
				if next.Status != "draft" || len(next.Changes) != 1 || next.Changes[0].Action != "delete" {
					t.Errorf("expected reset to draft with normalized delete action, got %+v", next)
				}
			},
		},
		{
			name:     "owner discards draft via update",
			existing: store.ConfigDraft{ID: "d1", Author: "weblead", Status: "draft"},
			op:       draftOp{Kind: draftOpUpdate, Status: strPtr("DISCARDED")},
			actor:    owner,
			check: func(t *testing.T, next store.ConfigDraft) {
				if next.Status != "discarded" {
					t.Errorf("expected discarded, got %q", next.Status)
				}
			},
		},
		{
			name:       "update rejects direct transition to applied or pending_review",
			existing:   store.ConfigDraft{ID: "d1", Author: "weblead", Status: "draft"},
			op:         draftOp{Kind: draftOpUpdate, Status: strPtr("pending_review")},
			actor:      owner,
			wantStatus: statusBadRequest, wantCode: "invalid_input",
		},
		{
			name:       "applied draft is locked from edits",
			existing:   store.ConfigDraft{ID: "d1", Author: "weblead", Status: "applied"},
			op:         draftOp{Kind: draftOpUpdate, Title: strPtr("Edit")},
			actor:      admin,
			wantStatus: statusConflict, wantCode: "draft_locked",
		},
		{
			name:       "non-owner operator cannot edit another user's draft",
			existing:   store.ConfigDraft{ID: "d1", Author: "weblead", Status: "draft"},
			op:         draftOp{Kind: draftOpUpdate, Title: strPtr("Hijack")},
			actor:      other,
			wantStatus: statusForbidden, wantCode: "forbidden",
		},
		{
			name:     "owner submits draft for review",
			existing: store.ConfigDraft{ID: "d1", Author: "weblead", Status: "draft", Changes: oneChange},
			op:       draftOp{Kind: draftOpSubmit},
			actor:    owner,
			check: func(t *testing.T, next store.ConfigDraft) {
				if next.Status != "pending_review" {
					t.Errorf("expected pending_review, got %q", next.Status)
				}
			},
		},
		{
			name:       "cannot submit empty draft",
			existing:   store.ConfigDraft{ID: "d1", Author: "weblead", Status: "draft", Changes: []store.ConfigDraftChange{{Path: "   "}}},
			op:         draftOp{Kind: draftOpSubmit},
			actor:      owner,
			wantStatus: statusBadRequest, wantCode: "empty_draft",
		},
		{
			name:       "cannot submit already pending_review draft",
			existing:   store.ConfigDraft{ID: "d1", Author: "weblead", Status: "pending_review"},
			op:         draftOp{Kind: draftOpSubmit},
			actor:      owner,
			wantStatus: statusConflict, wantCode: "invalid_state",
		},
		{
			name:       "cannot submit discarded draft",
			existing:   store.ConfigDraft{ID: "d1", Author: "weblead", Status: "discarded"},
			op:         draftOp{Kind: draftOpSubmit},
			actor:      owner,
			wantStatus: statusConflict, wantCode: "invalid_state",
		},
		{
			name:       "non-owner cannot submit another user's draft",
			existing:   store.ConfigDraft{ID: "d1", Author: "weblead", Status: "draft"},
			op:         draftOp{Kind: draftOpSubmit},
			actor:      other,
			wantStatus: statusForbidden, wantCode: "forbidden",
		},
		{
			name:       "delegated self-approval blocked on pending_review",
			existing:   store.ConfigDraft{ID: "d1", Author: "weblead", Status: "pending_review", Changes: oneChange},
			op:         draftOp{Kind: draftOpApply},
			actor:      owner,
			wantStatus: statusForbidden, wantCode: "forbidden",
		},
		{
			name:     "admin approves and applies pending_review draft",
			existing: store.ConfigDraft{ID: "d1", Author: "weblead", Status: "pending_review", Changes: oneChange},
			op:       draftOp{Kind: draftOpApply, ReviewNote: strPtr("  LGTM  ")},
			actor:    admin,
			check: func(t *testing.T, next store.ConfigDraft) {
				if next.Status != "applied" || next.Reviewer != "admin" || next.ReviewNote != "LGTM" || next.AppliedAt == nil || !next.AppliedAt.Equal(now) {
					t.Errorf("unexpected applied draft: %+v", next)
				}
			},
		},
		{
			name:     "owner applies own unsubmitted draft directly",
			existing: store.ConfigDraft{ID: "d1", Author: "weblead", Status: "draft", Changes: oneChange, ReviewNote: "pre-note"},
			op:       draftOp{Kind: draftOpApply},
			actor:    owner,
			check: func(t *testing.T, next store.ConfigDraft) {
				if next.Status != "applied" || next.Reviewer != "weblead" || next.ReviewNote != "pre-note" {
					t.Errorf("unexpected applied draft: %+v", next)
				}
			},
		},
		{
			name:       "cannot apply already applied draft",
			existing:   store.ConfigDraft{ID: "d1", Author: "weblead", Status: "applied", Changes: oneChange},
			op:         draftOp{Kind: draftOpApply},
			actor:      admin,
			wantStatus: statusConflict, wantCode: "invalid_state",
		},
		{
			name:       "cannot apply discarded draft",
			existing:   store.ConfigDraft{ID: "d1", Author: "weblead", Status: "discarded", Changes: oneChange},
			op:         draftOp{Kind: draftOpApply},
			actor:      admin,
			wantStatus: statusConflict, wantCode: "invalid_state",
		},
		{
			name:       "cannot apply empty draft",
			existing:   store.ConfigDraft{ID: "d1", Author: "weblead", Status: "draft", Changes: []store.ConfigDraftChange{{Path: "   "}}},
			op:         draftOp{Kind: draftOpApply},
			actor:      owner,
			wantStatus: statusBadRequest, wantCode: "empty_draft",
		},
		{
			name:       "non-owner cannot apply another user's draft",
			existing:   store.ConfigDraft{ID: "d1", Author: "weblead", Status: "draft", Changes: oneChange},
			op:         draftOp{Kind: draftOpApply},
			actor:      other,
			wantStatus: statusForbidden, wantCode: "forbidden",
		},
		{
			name:       "unsupported op kind rejected",
			existing:   store.ConfigDraft{ID: "d1", Author: "weblead", Status: "draft"},
			op:         draftOp{Kind: "bogus"},
			actor:      admin,
			wantStatus: statusBadRequest, wantCode: "invalid_input",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			next, status, code, _ := applyDraftTransition(tc.existing, tc.op, tc.actor, now)
			if status != tc.wantStatus || code != tc.wantCode {
				t.Fatalf("got status=%d code=%q, want status=%d code=%q", status, code, tc.wantStatus, tc.wantCode)
			}
			if status == 0 && tc.check != nil {
				tc.check(t, next)
			}
		})
	}
}

func TestRedactProvenance(t *testing.T) {
	// Nil-safe.
	redactProvenance(nil, false)

	makeProv := func() *config.ObjectProvenance {
		return &config.ObjectProvenance{
			Fields: []config.FieldProvenance{
				{Key: "_PASSWORD", Value: "local-secret", SourceType: "local"},
				{Key: "_API_KEY", Value: "tpl-secret", SourceType: "template", SourceName: "base"},
				{Key: "check_command", Value: "check_pg!user!bangsecret", SourceType: "template", SourceName: "base"},
				{Key: "alias", Value: "Web 01", SourceType: "template", SourceName: "base"},
			},
		}
	}

	// ownFile=true keeps local secret, redacts template secrets.
	own := makeProv()
	redactProvenance(own, true)
	if own.Fields[0].Value != "local-secret" {
		t.Errorf("ownFile=true should keep local field, got %q", own.Fields[0].Value)
	}
	if own.Fields[1].Value != "[REDACTED]" {
		t.Errorf("template _API_KEY should be [REDACTED], got %q", own.Fields[1].Value)
	}
	if own.Fields[2].Value != "check_pg![REDACTED]![REDACTED]" {
		t.Errorf("template check_command should redact bang args, got %q", own.Fields[2].Value)
	}
	if own.Fields[3].Value != "Web 01" {
		t.Errorf("benign template alias altered: %q", own.Fields[3].Value)
	}

	// ownFile=false redacts local secrets too.
	foreign := makeProv()
	redactProvenance(foreign, false)
	if foreign.Fields[0].Value != "[REDACTED]" {
		t.Errorf("ownFile=false should redact local _PASSWORD, got %q", foreign.Fields[0].Value)
	}
}
