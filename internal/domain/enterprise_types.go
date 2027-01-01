// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"strings"
	"time"
)

// NoFileSHA256 is the expected SHA-256 sentinel for a configuration file that must not exist yet.
const NoFileSHA256 = "none"

// SLADailyRollup stores per-day aggregated SLA availability counters for one UTC calendar day
// and one object (optionally restricted to a timeperiod). Persisting daily rollups keeps
// annual (365-day) SLAs accurate even after raw state_history pruning.
type SLADailyRollup struct {
	Day                      time.Time  `json:"day"` // UTC 00:00:00
	ObjectType               ObjectType `json:"object_type"`
	HostName                 string     `json:"host_name"`
	ServiceDesc              string     `json:"service_desc,omitempty"`
	TimePeriod               string     `json:"time_period,omitempty"`
	TotalSeconds             float64    `json:"total_seconds"`
	AvailableSeconds         float64    `json:"available_seconds"`
	UnplannedDowntimeSeconds float64    `json:"unplanned_downtime_seconds"`
	ScheduledDowntimeSeconds float64    `json:"scheduled_downtime_seconds"`
	IndeterminateSeconds     float64    `json:"indeterminate_seconds"`
	Transitions              int        `json:"transitions"`
}

// ConfigDraftChange represents a single file upsert or delete staged inside a configuration draft.
type ConfigDraftChange struct {
	Path            string `json:"path"`
	Action          string `json:"action"` // "upsert" | "delete"
	Content         string `json:"content,omitempty"`
	PreviousContent string `json:"previous_content,omitempty"`
	ExpectedSHA256  string `json:"expected_sha256,omitempty"`
	Summary         string `json:"summary,omitempty"`
}

// NormalizeDraftChanges trims paths, drops empty-path entries, and canonicalizes
// every change action to either "delete" or "upsert".
func NormalizeDraftChanges(in []ConfigDraftChange) []ConfigDraftChange {
	out := make([]ConfigDraftChange, 0, len(in))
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
