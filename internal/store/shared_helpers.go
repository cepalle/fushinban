// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/downtime"
)

// MaxConfigDraftListRows is the uniform upper bound returned by ListConfigDrafts across all stores.
const MaxConfigDraftListRows = 200

// ValidatePerfdataPoint checks timestamp bounds and rejects NaN/Inf floats on a perfdata point.
func ValidatePerfdataPoint(p domain.PerfdataPoint) error {
	if err := ValidatePerfdataTimestamp(p.Time); err != nil {
		return err
	}
	if math.IsNaN(p.Value) || math.IsInf(p.Value, 0) {
		return fmt.Errorf("%w: perfdata value must be finite (got %v)", ErrValidation, p.Value)
	}
	if err := ValidateFiniteFloatPtr(p.Warn, "warn"); err != nil {
		return err
	}
	if err := ValidateFiniteFloatPtr(p.Crit, "crit"); err != nil {
		return err
	}
	if err := ValidateFiniteFloatPtr(p.Min, "min"); err != nil {
		return err
	}
	if err := ValidateFiniteFloatPtr(p.Max, "max"); err != nil {
		return err
	}
	return nil
}

// ValidatePerfdataPoints validates every point in points.
func ValidatePerfdataPoints(points []domain.PerfdataPoint) error {
	for _, p := range points {
		if err := ValidatePerfdataPoint(p); err != nil {
			return err
		}
	}
	return nil
}

// ParseSubgraphRef parses a host/service subgraph root or impact reference
// ("host:<name>", "service:<host>/<desc>", "<host>/<desc>", or "<host>").
func ParseSubgraphRef(ref string) (hostName, svcDesc string, isSvc bool) {
	trimmed := strings.TrimSpace(ref)
	if after, ok := strings.CutPrefix(trimmed, "host:"); ok {
		return after, "", false
	}
	if after, ok := strings.CutPrefix(trimmed, "service:"); ok {
		trimmed = after
		if slash := strings.IndexByte(trimmed, '/'); slash >= 0 {
			return trimmed[:slash], trimmed[slash+1:], true
		}
		return trimmed, "", false
	}
	if slash := strings.IndexByte(trimmed, '/'); slash >= 0 {
		return trimmed[:slash], trimmed[slash+1:], true
	}
	return trimmed, "", false
}

// NormalizeConfigDraft trims and validates a ConfigDraft before storage persistence.
func NormalizeConfigDraft(d ConfigDraft) (ConfigDraft, error) {
	d.ID = strings.TrimSpace(d.ID)
	d.Title = strings.TrimSpace(d.Title)
	d.Author = strings.TrimSpace(d.Author)
	if d.Status == "" {
		d.Status = "draft"
	}
	if d.ID == "" || d.Title == "" || d.Author == "" || !ValidateDraftStatus(d.Status) {
		return ConfigDraft{}, fmt.Errorf("%w: draft requires id, title, author, and valid status", ErrValidation)
	}
	return d, nil
}

// ValidateSavedView trims and validates required identity/kind fields on a SavedView
// before storage persistence.
func ValidateSavedView(v SavedView) (SavedView, error) {
	v.ID = strings.TrimSpace(v.ID)
	v.Name = strings.TrimSpace(v.Name)
	v.Kind = strings.TrimSpace(v.Kind)
	v.Owner = strings.TrimSpace(v.Owner)
	if v.ID == "" || v.Name == "" || v.Owner == "" || !ValidateSavedViewKind(v.Kind) {
		return SavedView{}, fmt.Errorf("%w: saved view requires id, name, owner, and valid kind", ErrValidation)
	}
	return v, nil
}

// PrepareCanonicalConfigBatch validates paths, computes missing SHA-256 digests, and
// fills unset timestamps with now for ApplyCanonicalConfigBatchFenced across all stores.
func PrepareCanonicalConfigBatch(puts []domain.ConfigFileEntry, deletes []string, now time.Time) ([]CanonicalConfigFile, []string, error) {
	cleanPuts := make([]CanonicalConfigFile, len(puts))
	for i, p := range puts {
		path := strings.TrimSpace(p.Path)
		if path == "" {
			return nil, nil, ErrValidation
		}
		sum := p.SHA256
		if sum == "" {
			h := sha256.Sum256([]byte(p.Content))
			sum = hex.EncodeToString(h[:])
		}
		ts := p.UpdatedAt
		if ts.IsZero() {
			ts = now
		}
		cleanPuts[i] = CanonicalConfigFile{
			Path:      path,
			Content:   p.Content,
			SHA256:    sum,
			UpdatedAt: ts,
		}
	}
	cleanDeletes := make([]string, len(deletes))
	for i, d := range deletes {
		path := strings.TrimSpace(d)
		if path == "" {
			return nil, nil, ErrValidation
		}
		cleanDeletes[i] = path
	}
	return cleanPuts, cleanDeletes, nil
}

// AlertOwnerCanTakeOver enforces strict epoch monotonicity across distinct owners while
// allowing idempotent re-takeover by the same owner_id at equal epochs.
func AlertOwnerCanTakeOver(next, cur domain.AlertOwner) bool {
	if next.LeaderEpoch != cur.LeaderEpoch {
		return next.LeaderEpoch > cur.LeaderEpoch
	}
	if next.SchedulerEpoch != cur.SchedulerEpoch {
		return next.SchedulerEpoch > cur.SchedulerEpoch
	}
	return next.ID == cur.ID
}

// HostSet builds a membership set from a slice of host names.
func HostSet(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// PrepareRecurringDowntime trims, validates, and sets default timestamps on a
// RecurringDowntime before persistence across all storage backends.
func PrepareRecurringDowntime(r domain.RecurringDowntime, now time.Time) (domain.RecurringDowntime, error) {
	norm, err := downtime.NormalizeRecurringDowntime(r)
	if err != nil {
		return domain.RecurringDowntime{}, err
	}
	if norm.ID == "" {
		return domain.RecurringDowntime{}, fmt.Errorf("%w: recurring downtime id is required", ErrValidation)
	}
	if norm.CreatedAt.IsZero() {
		norm.CreatedAt = now
	}
	norm.UpdatedAt = now
	norm.NextOccurrences = nil
	return norm, nil
}
