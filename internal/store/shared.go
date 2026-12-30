// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"encoding/json"
	"fmt"
	"math"
	"time"
	"unicode/utf8"
)

const (
	// MinOutputDictDays is the minimum allowed retention window for unreferenced output dictionaries.
	MinOutputDictDays = 7
	// DefaultOutputDictDays is the default retention window for unreferenced output dictionaries.
	DefaultOutputDictDays = 30
	// DefaultMaxOperationalListRows caps unbounded operational list queries (downtimes, acks, comments).
	DefaultMaxOperationalListRows = 5000
)

var (
	// MinValidPerfdataTime is the earliest timestamp accepted for perfdata_points partitions.
	MinValidPerfdataTime = time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	// MaxValidPerfdataTime is the exclusive upper timestamp bound accepted for perfdata_points partitions.
	MaxValidPerfdataTime = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
)

// ValidatePerfdataTimestamp ensures a perfdata point timestamp is non-zero and within
// the valid partitionable UTC window [1970-01-01, 2100-01-01).
func ValidatePerfdataTimestamp(ts time.Time) error {
	if ts.IsZero() {
		return fmt.Errorf("%w: perfdata timestamp must not be zero", ErrValidation)
	}
	u := ts.UTC()
	if u.Before(MinValidPerfdataTime) || !u.Before(MaxValidPerfdataTime) {
		return fmt.Errorf("%w: perfdata timestamp %s out of valid range [1970-01-01, 2100-01-01)", ErrValidation, u.Format(time.RFC3339))
	}
	return nil
}

// ValidateUserRole reports whether role is one of the allowed RBAC roles.
func ValidateUserRole(role string) bool {
	return role == "admin" || role == "operator" || role == "viewer"
}

// NormalizeRetentionPolicy fills defaults for unset retention fields from DefaultRetentionPolicy
// and enforces safe bounds (including MinOutputDictDays for OutputDictDays) consistently across
// PostgreSQL and memory stores.
func NormalizeRetentionPolicy(p RetentionPolicy) RetentionPolicy {
	def := DefaultRetentionPolicy()
	if p.PerfdataDays <= 0 {
		p.PerfdataDays = def.PerfdataDays
	}
	if p.HourlyRollupDays <= 0 {
		p.HourlyRollupDays = def.HourlyRollupDays
	}
	if p.HistoryDays <= 0 {
		p.HistoryDays = def.HistoryDays
	}
	if p.NotificationDays <= 0 {
		p.NotificationDays = def.NotificationDays
	}
	if p.AuditDays <= 0 {
		p.AuditDays = def.AuditDays
	}
	if p.CommentsDays <= 0 {
		p.CommentsDays = def.CommentsDays
	}
	if p.OutputDictDays < MinOutputDictDays {
		p.OutputDictDays = def.OutputDictDays
	}
	return p
}

// ValidateFiniteFloatPtr rejects NaN or Inf values in optional perfdata floats.
func ValidateFiniteFloatPtr(v *float64, field string) error {
	if v == nil {
		return nil
	}
	if math.IsNaN(*v) || math.IsInf(*v, 0) {
		return fmt.Errorf("%w: non-finite perfdata %s", ErrValidation, field)
	}
	return nil
}

// SanitizeTruncateUTF8Runes replaces invalid UTF-8 bytes with U+FFFD and truncates s to at most maxRunes runes.
func SanitizeTruncateUTF8Runes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if !utf8.ValidString(s) {
		var out []rune
		for i := 0; i < len(s) && len(out) < maxRunes; {
			r, size := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && size == 1 {
				out = append(out, '\uFFFD')
			} else {
				out = append(out, r)
			}
			i += size
		}
		return string(out)
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

// CompactOversizedEnvelope builds a Broker-compatible resync_object batch envelope preserving
// "origin" when a notification payload exceeds PostgreSQL's NOTIFY size limit.
func CompactOversizedEnvelope(payload []byte) []byte {
	var meta struct {
		Origin string `json:"origin"`
		Type   string `json:"type"`
		Source string `json:"source"`
		Event  *struct {
			Type   string `json:"type"`
			Source string `json:"source"`
		} `json:"event,omitempty"`
		Events []struct {
			Type   string `json:"type"`
			Source string `json:"source"`
		} `json:"events,omitempty"`
	}
	if err := json.Unmarshal(payload, &meta); err != nil {
		meta.Origin = ""
		meta.Type = ""
		meta.Source = ""
	}
	origType := meta.Type
	source := meta.Source
	if meta.Event != nil {
		if origType == "" {
			origType = meta.Event.Type
		}
		if source == "" {
			source = meta.Event.Source
		}
	}
	if len(meta.Events) > 0 {
		if origType == "" {
			origType = meta.Events[0].Type
		}
		if source == "" {
			source = meta.Events[0].Source
		}
	}
	origin := SanitizeTruncateUTF8Runes(meta.Origin, 128)
	if origin == "" {
		origin = "unknown"
	}
	source = SanitizeTruncateUTF8Runes(source, 128)
	origType = SanitizeTruncateUTF8Runes(origType, 64)
	type resyncData struct {
		OriginalType string `json:"original_type,omitempty"`
		Truncated    bool   `json:"truncated"`
	}
	type resyncEvent struct {
		Type      string     `json:"type"`
		Source    string     `json:"source"`
		Timestamp time.Time  `json:"timestamp"`
		Data      resyncData `json:"data"`
	}
	env := struct {
		Origin string        `json:"origin"`
		Events []resyncEvent `json:"events"`
	}{
		Origin: origin,
		Events: []resyncEvent{{
			Type:      "resync_object",
			Source:    source,
			Timestamp: time.Now().UTC(),
			Data: resyncData{
				OriginalType: origType,
				Truncated:    true,
			},
		}},
	}
	b, err := json.Marshal(env)
	if err != nil {
		return []byte(`{"origin":"unknown","events":[{"type":"resync_object","data":{"truncated":true}}]}`)
	}
	return b
}

// SyntheticResyncEnvelope constructs a resync_object notification envelope for reconnect/overflow recovery.
func SyntheticResyncEnvelope(origin, reason string) []byte {
	type resyncData struct {
		Reason    string `json:"reason"`
		Truncated bool   `json:"truncated"`
	}
	type resyncEvent struct {
		Type      string     `json:"type"`
		Source    string     `json:"source"`
		Timestamp time.Time  `json:"timestamp"`
		Data      resyncData `json:"data"`
	}
	b, err := json.Marshal(struct {
		Origin string        `json:"origin"`
		Events []resyncEvent `json:"events"`
	}{
		Origin: origin,
		Events: []resyncEvent{{
			Type:      "resync_object",
			Source:    origin,
			Timestamp: time.Now().UTC(),
			Data: resyncData{
				Reason:    reason,
				Truncated: true,
			},
		}},
	})
	if err != nil {
		return []byte(`{"origin":"local_reconnect","events":[{"type":"resync_object","data":{"truncated":true}}]}`)
	}
	return b
}
