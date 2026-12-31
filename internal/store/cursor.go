// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// HostCursor is the position of a host in a sorted list.
type HostCursor struct {
	Sort   string `json:"s"`
	Impact int    `json:"i"`
	State  int    `json:"t"`
	Name   string `json:"n"`
}

// ServiceCursor is the position of a service in a sorted list.
type ServiceCursor struct {
	Sort        string `json:"s"`
	Impact      int    `json:"i"`
	State       int    `json:"t"`
	HostName    string `json:"h"`
	Description string `json:"d"`
}

// HistoryCursor is the position of an entry in a history, which is read from the latest entry.
type HistoryCursor struct {
	OccurredAt time.Time `json:"t"`
	ID         int64     `json:"i"`
}

// OlderThan tells whether the entry at c is read after the one at other.
func (c HistoryCursor) OlderThan(other HistoryCursor) bool {
	if c.OccurredAt.Equal(other.OccurredAt) {
		return c.ID < other.ID
	}
	return c.OccurredAt.Before(other.OccurredAt)
}

// StateChangePosition returns the position of a state change in the history.
func StateChangePosition(e *domain.StateHistoryEntry) HistoryCursor {
	return HistoryCursor{e.OccurredAt, e.ID}
}

// NotificationPosition returns the position of a notification in the log.
func NotificationPosition(e *NotificationLogEntry) HistoryCursor {
	return HistoryCursor{e.OccurredAt, e.ID}
}

// AuditPosition returns the position of an entry in the audit log.
func AuditPosition(e *domain.AuditEntry) HistoryCursor {
	return HistoryCursor{e.OccurredAt, e.ID}
}

// NormalizeSort returns the order of a list of hosts or services: impact, state or, by default,
// name.
func NormalizeSort(sortBy string) string {
	switch sortBy {
	case "impact", "state":
		return sortBy
	default:
		return "name"
	}
}

// EncodeHostCursor returns the cursor of the page that follows h.
func EncodeHostCursor(sortBy string, h *domain.HostStatus) string {
	return encodeCursor(HostCursor{
		Sort:   NormalizeSort(sortBy),
		Impact: int(h.EffectiveBusinessImpact),
		State:  int(h.State),
		Name:   h.Name,
	})
}

// DecodeHostCursor reads a cursor of a list in the same order. Any other is ErrValidation.
func DecodeHostCursor(raw, sortBy string) (HostCursor, error) {
	c, err := decodeCursor[HostCursor](raw)
	if err != nil || NormalizeSort(c.Sort) != NormalizeSort(sortBy) {
		return HostCursor{}, ErrValidation
	}
	return c, nil
}

// EncodeServiceCursor returns the cursor of the page that follows svc.
func EncodeServiceCursor(sortBy string, svc *domain.ServiceStatus) string {
	return encodeCursor(ServiceCursor{
		Sort:        NormalizeSort(sortBy),
		Impact:      int(svc.EffectiveBusinessImpact),
		State:       int(svc.State),
		HostName:    svc.HostName,
		Description: svc.Description,
	})
}

// DecodeServiceCursor reads a cursor of a list in the same order. Any other is ErrValidation.
func DecodeServiceCursor(raw, sortBy string) (ServiceCursor, error) {
	c, err := decodeCursor[ServiceCursor](raw)
	if err != nil || NormalizeSort(c.Sort) != NormalizeSort(sortBy) {
		return ServiceCursor{}, ErrValidation
	}
	return c, nil
}

// EncodeHistoryCursor returns the cursor of the page that follows the entry at c.
func EncodeHistoryCursor(c HistoryCursor) string {
	c.OccurredAt = c.OccurredAt.UTC()
	return encodeCursor(c)
}

// DecodeHistoryCursor reads a cursor of a history. Anything else is ErrValidation.
func DecodeHistoryCursor(raw string) (HistoryCursor, error) {
	c, err := decodeCursor[HistoryCursor](raw)
	if err != nil || c.OccurredAt.IsZero() {
		return HistoryCursor{}, ErrValidation
	}
	return c, nil
}

// CutPage cuts items to limit, if there is one. When it leaves some out, next is the cursor that
// follows the last item kept.
func CutPage[T any](items []T, limit int, cursor func(*T) string) (page []T, next string) {
	if limit <= 0 || len(items) <= limit {
		return items, ""
	}
	return items[:limit], cursor(&items[limit-1])
}

// encodeCursor makes a cursor that clients send back as it is.
func encodeCursor(position any) string {
	b, err := json.Marshal(position)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor[C any](raw string) (c C, err error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	return c, err
}
