// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

// SLADailyRollup aliases domain.SLADailyRollup so store, sla, broker, and API layers
// share a single canonical struct without conversion boilerplate.
type SLADailyRollup = domain.SLADailyRollup

// SLARollupStore persists daily SLA rollups across all supported databases.
type SLARollupStore interface {
	UpsertSLADailyRollups(ctx context.Context, rollups []SLADailyRollup) error
	ListSLADailyRollups(ctx context.Context, hostName, serviceDesc string, from, to time.Time) ([]SLADailyRollup, error)
}

// ConfigDraftChange aliases domain.ConfigDraftChange for storage and API parity.
type ConfigDraftChange = domain.ConfigDraftChange

// ConfigDraft holds a multi-file configuration change batch staged by forms,
// delegated users, business indicator builder, or scheduled discovery collectors.
type ConfigDraft struct {
	ID               string              `json:"id"`
	Title            string              `json:"title"`
	Description      string              `json:"description,omitempty"`
	Author           string              `json:"author"`
	DelegatedContact string              `json:"delegated_contact,omitempty"`
	Status           string              `json:"status"` // "draft" | "pending_review" | "applied" | "discarded"
	Changes          []ConfigDraftChange `json:"changes"`
	Reviewer         string              `json:"reviewer,omitempty"`
	ReviewNote       string              `json:"review_note,omitempty"`
	CreatedAt        time.Time           `json:"created_at"`
	UpdatedAt        time.Time           `json:"updated_at"`
	AppliedAt        *time.Time          `json:"applied_at,omitempty"`
}

// ValidateDraftStatus reports whether status is a valid ConfigDraft lifecycle state.
func ValidateDraftStatus(status string) bool {
	switch status {
	case "draft", "pending_review", "applied", "discarded":
		return true
	default:
		return false
	}
}

// ConfigDraftStore persists staged configuration drafts across all databases.
type ConfigDraftStore interface {
	ListConfigDrafts(ctx context.Context, author string, status string) ([]ConfigDraft, error)
	GetConfigDraft(ctx context.Context, id string) (*ConfigDraft, error)
	SaveConfigDraft(ctx context.Context, d ConfigDraft) (*ConfigDraft, error)
	DeleteConfigDraft(ctx context.Context, id string) error
}

// CollectorRun records one execution of a scheduled discovery source (`define fushinban_source`).
type CollectorRun struct {
	ID           string          `json:"id"`
	SourceName   string          `json:"source_name"`
	SourceType   string          `json:"source_type"`
	Status       string          `json:"status"` // "ok" | "error"
	AssetsSeen   int             `json:"assets_seen"`
	AddedCount   int             `json:"added_count"`
	ChangedCount int             `json:"changed_count"`
	MissingCount int             `json:"missing_count"`
	DraftID      string          `json:"draft_id,omitempty"`
	ErrorMessage string          `json:"error_message,omitempty"`
	Details      json.RawMessage `json:"details,omitempty"`
	StartedAt    time.Time       `json:"started_at"`
	CompletedAt  time.Time       `json:"completed_at"`
}

// CollectorRunStore persists collector run histories across all databases.
type CollectorRunStore interface {
	SaveCollectorRun(ctx context.Context, run CollectorRun) error
	ListCollectorRuns(ctx context.Context, sourceName string, limit int) ([]CollectorRun, error)
}

// RecurringDowntimeStore persists first-class recurring maintenance schedules across all databases.
type RecurringDowntimeStore interface {
	UpsertRecurringDowntime(ctx context.Context, r domain.RecurringDowntime) error
	GetRecurringDowntime(ctx context.Context, id string) (*domain.RecurringDowntime, error)
	ListRecurringDowntimes(ctx context.Context) ([]domain.RecurringDowntime, error)
	DeleteRecurringDowntime(ctx context.Context, id string) error
}

// Reencrypter is implemented by database stores that support in-place key rotation
// / initial encryption of stored secret columns (`fushinban db-encrypt`).
type Reencrypter interface {
	ReencryptAll(ctx context.Context) (int64, error)
}
