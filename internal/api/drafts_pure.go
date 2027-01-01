// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/store"
)

type draftOpKind string

const (
	draftOpUpdate draftOpKind = "update"
	draftOpSubmit draftOpKind = "submit"
	draftOpApply  draftOpKind = "apply"
)

// draftOp describes a requested state or content transition on a ConfigDraft.
type draftOp struct {
	Kind        draftOpKind
	Title       *string
	Description *string
	Status      *string
	Changes     *[]store.ConfigDraftChange
	ReviewNote  *string
}

// draftActor identifies the user performing a ConfigDraft transition.
type draftActor struct {
	Username string
	Role     string
	Actor    string // display/audit actor name (defaults to Username when empty)
}

// applyDraftTransition validates permissions and FSM transition rules for a ConfigDraft
// operation and returns the next ConfigDraft state or an HTTP error tuple.
func applyDraftTransition(existing store.ConfigDraft, op draftOp, actor draftActor, now time.Time) (next store.ConfigDraft, status int, code, detail string) {
	isAdmin := isAdminRole(actor.Role)
	isOwner := existing.Author == actor.Username && actor.Username != ""

	next = existing
	next.Changes = slices.Clone(existing.Changes)
	if existing.AppliedAt != nil {
		cp := *existing.AppliedAt
		next.AppliedAt = &cp
	}

	switch op.Kind {
	case draftOpUpdate:
		if !isAdmin && !isOwner {
			return store.ConfigDraft{}, statusForbidden, "forbidden", "you may only edit your own drafts"
		}
		if existing.Status == "applied" {
			return store.ConfigDraft{}, statusConflict, "draft_locked", "applied drafts cannot be edited"
		}
		if op.Title != nil {
			next.Title = strings.TrimSpace(*op.Title)
		}
		if op.Description != nil {
			next.Description = strings.TrimSpace(*op.Description)
		}
		if op.Changes != nil {
			next.Changes = normalizeDraftChanges(*op.Changes)
			if next.Status == "pending_review" {
				next.Status = "draft" // what was submitted is no longer what would be applied
			}
		}
		if op.ReviewNote != nil {
			next.ReviewNote = strings.TrimSpace(*op.ReviewNote)
		}
		if op.Status != nil {
			st := strings.ToLower(strings.TrimSpace(*op.Status))
			if st != "draft" && st != "discarded" {
				return store.ConfigDraft{}, statusBadRequest, "invalid_input", "use /submit or /apply for workflow transitions; only draft or discarded allowed here"
			}
			next.Status = st
		}
		return next, 0, "", ""

	case draftOpSubmit:
		if !isAdmin && !isOwner {
			return store.ConfigDraft{}, statusForbidden, "forbidden", "you may only submit your own drafts"
		}
		if existing.Status != "draft" {
			return store.ConfigDraft{}, statusConflict, "invalid_state", "only drafts in 'draft' state can be submitted for approval"
		}
		if len(normalizeDraftChanges(existing.Changes)) == 0 {
			return store.ConfigDraft{}, statusBadRequest, "empty_draft", "draft has no staged changes"
		}
		next.Status = "pending_review"
		return next, 0, "", ""

	case draftOpApply:
		if !isAdmin && !isOwner {
			return store.ConfigDraft{}, statusForbidden, "forbidden", "you may only apply your own drafts"
		}
		if existing.Status == "pending_review" && !isAdmin {
			return store.ConfigDraft{}, statusForbidden, "forbidden", "admin role is required to approve and apply a draft pending review"
		}
		if existing.Status == "applied" || existing.Status == "discarded" {
			return store.ConfigDraft{}, statusConflict, "invalid_state", fmt.Sprintf("draft is already %s", existing.Status)
		}
		if len(normalizeDraftChanges(existing.Changes)) == 0 {
			return store.ConfigDraft{}, statusBadRequest, "empty_draft", "draft has no staged changes"
		}
		appliedAt := now.UTC()
		next.Status = "applied"
		next.AppliedAt = &appliedAt
		next.Reviewer = cmp.Or(strings.TrimSpace(actor.Actor), actor.Username)
		if op.ReviewNote != nil && strings.TrimSpace(*op.ReviewNote) != "" {
			next.ReviewNote = strings.TrimSpace(*op.ReviewNote)
		}
		return next, 0, "", ""

	default:
		return store.ConfigDraft{}, statusBadRequest, "invalid_input", "unsupported draft operation"
	}
}

func normalizeDraftChanges(in []store.ConfigDraftChange) []store.ConfigDraftChange {
	out := make([]store.ConfigDraftChange, 0, len(in))
	for _, ch := range in {
		ch.Path = strings.TrimSpace(ch.Path)
		if ch.Path == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(ch.Action), "delete") {
			ch.Action = "delete"
		} else {
			ch.Action = "upsert"
		}
		out = append(out, ch)
	}
	return out
}

// redactProvenance hides the secrets that come from files that a delegated user cannot read: those of
// templates, and that of the object itself unless ownFile.
func redactProvenance(prov *config.ObjectProvenance, ownFile bool) {
	if prov == nil {
		return
	}
	for i := range prov.Fields {
		f := &prov.Fields[i]
		switch {
		case ownFile && f.SourceType == "local":
		case strings.HasPrefix(f.Key, "_") && isSecretKey(f.Key):
			f.Value = "[REDACTED]"
		default:
			f.Value = redactSecretString(f.Value)
		}
	}
}
