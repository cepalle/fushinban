// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

// ConsoleEvent represents a unified entry in the Event Console (bac à événements).
type ConsoleEvent struct {
	ID            string            `json:"id"`
	Kind          string            `json:"kind"` // "problem" | "state_change" | "notification"
	ObjectType    domain.ObjectType `json:"object_type"`
	HostName      string            `json:"host_name"`
	ServiceDesc   string            `json:"service_desc,omitempty"`
	State         string            `json:"state"`
	StateType     string            `json:"state_type,omitempty"`
	Realm         string            `json:"realm,omitempty"`
	Message       string            `json:"message"`
	IsRootProblem bool              `json:"is_root_problem,omitempty"`
	Acknowledged  bool              `json:"acknowledged,omitempty"`
	InDowntime    bool              `json:"in_downtime,omitempty"`
	Impact        int               `json:"business_impact,omitempty"`
	OccurredAt    time.Time         `json:"occurred_at"`
}

// EventConsoleFilter holds normalized filter and pagination parameters for the Event Console.
type EventConsoleFilter struct {
	Query         string
	State         string
	Kind          string
	Realm         string
	UnhandledOnly bool
	Limit         int
}

type eventConsoleCursor struct {
	HistCursor  string `json:"h,omitempty"`
	NotifCursor string `json:"n,omitempty"`
	Page        int    `json:"p,omitempty"`
}

// consoleHistoryEvent is an event with its position in the history it comes from.
type consoleHistoryEvent struct {
	ConsoleEvent
	pos store.HistoryCursor
}

func encodeEventCursor(c eventConsoleCursor) string {
	if c.HistCursor == "" && c.NotifCursor == "" {
		return ""
	}
	b, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeEventCursor(raw string) (eventConsoleCursor, error) {
	if strings.TrimSpace(raw) == "" {
		return eventConsoleCursor{}, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil {
		return eventConsoleCursor{}, fmt.Errorf("invalid cursor")
	}
	var c eventConsoleCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return eventConsoleCursor{}, fmt.Errorf("invalid cursor")
	}
	return c, nil
}

// buildProblemConsoleEvents converts scoped root problems into role-redacted, filtered,
// severity/recency-ordered ConsoleEvents.
func buildProblemConsoleEvents(problems []store.ProblemSummary, filter EventConsoleFilter, role string, now time.Time) []ConsoleEvent {
	qLower := strings.ToLower(strings.TrimSpace(filter.Query))
	stateFilter := strings.ToUpper(strings.TrimSpace(filter.State))
	realmFilter := strings.TrimSpace(filter.Realm)

	var openProblems []ConsoleEvent
	for _, p := range redactProblemsForRole(problems, role) {
		if filter.UnhandledOnly && (p.Acknowledged || p.InDowntime) {
			continue
		}
		if realmFilter != "" && !strings.EqualFold(p.Realm, realmFilter) {
			continue
		}
		var occurredAt time.Time
		switch {
		case p.ProblemStartedAt != nil && !p.ProblemStartedAt.IsZero():
			occurredAt = *p.ProblemStartedAt
		case p.LastCheck != nil && !p.LastCheck.IsZero():
			occurredAt = *p.LastCheck
		default:
			occurredAt = now
		}
		ev := ConsoleEvent{
			ID:            fmt.Sprintf("prob:%s:%s:%s", p.ObjectType, p.HostName, p.ServiceDesc),
			Kind:          "problem",
			ObjectType:    p.ObjectType,
			HostName:      p.HostName,
			ServiceDesc:   p.ServiceDesc,
			State:         strings.ToUpper(p.State),
			StateType:     p.StateType.String(),
			Realm:         p.Realm,
			Message:       p.Output,
			IsRootProblem: true,
			Acknowledged:  p.Acknowledged,
			InDowntime:    p.InDowntime,
			Impact:        int(p.EffectiveBusinessImpact),
			OccurredAt:    occurredAt,
		}
		if eventMatchesFilter(ev, stateFilter, qLower) {
			openProblems = append(openProblems, ev)
		}
	}
	// Order active root problems by severity/impact first, then newest occurrence.
	slices.SortFunc(openProblems, func(a, b ConsoleEvent) int {
		return cmp.Or(
			cmp.Compare(b.Impact, a.Impact),
			b.OccurredAt.Compare(a.OccurredAt),
			cmp.Compare(a.ID, b.ID),
		)
	})
	return openProblems
}

// mergeConsoleHistoryPage redacts, viewer-filters, merges, truncates to filter.Limit, and
// adjusts keyset cursors for the state-change and notification streams of one Event Console page.
func mergeConsoleHistoryPage(
	hist []domain.StateHistoryEntry,
	notifs []store.NotificationLogEntry,
	nextCur eventConsoleCursor,
	hasKeyset bool,
	role string,
	filter EventConsoleFilter,
) ([]ConsoleEvent, eventConsoleCursor) {
	viewerRole := isViewerRole(role)
	qLower := strings.ToLower(strings.TrimSpace(filter.Query))

	historyEvents := make([]consoleHistoryEvent, 0, len(hist)+len(notifs))

	for _, h := range redactStateHistoryForRole(hist, role) {
		ev := ConsoleEvent{
			ID:          fmt.Sprintf("hist:%d", h.ID),
			Kind:        "state_change",
			ObjectType:  h.ObjectType,
			HostName:    h.HostName,
			ServiceDesc: h.ServiceDesc,
			State:       strings.ToUpper(h.State),
			StateType:   h.StateType.String(),
			Message:     h.Output,
			OccurredAt:  h.OccurredAt,
		}
		if viewerRole && qLower != "" && !eventMatchesFilter(ev, "", qLower) {
			continue
		}
		historyEvents = append(historyEvents, consoleHistoryEvent{ev, store.StateChangePosition(&h)})
	}

	for _, n := range redactNotificationsForRole(notifs, role) {
		ev := ConsoleEvent{
			ID:          fmt.Sprintf("notif:%d", n.ID),
			Kind:        "notification",
			ObjectType:  n.ObjectType,
			HostName:    n.HostName,
			ServiceDesc: n.ServiceDesc,
			State:       strings.ToUpper(n.State),
			Message:     fmt.Sprintf("[%s -> %s] %s", n.NotificationType, n.ContactName, n.Output),
			OccurredAt:  n.OccurredAt,
		}
		if viewerRole && qLower != "" && !eventMatchesFilter(ev, "", qLower) {
			continue
		}
		historyEvents = append(historyEvents, consoleHistoryEvent{ev, store.NotificationPosition(&n)})
	}

	// Stable: two events of one kind at the same time stay in the order of their cursor.
	slices.SortStableFunc(historyEvents, func(a, b consoleHistoryEvent) int {
		return b.OccurredAt.Compare(a.OccurredAt)
	})
	if filter.Limit > 0 && len(historyEvents) > filter.Limit {
		if hasKeyset {
			// The next page of each kind starts with its first event left out of this one.
			cutCursor(historyEvents[filter.Limit:], "state_change", &nextCur.HistCursor)
			cutCursor(historyEvents[filter.Limit:], "notification", &nextCur.NotifCursor)
		}
		historyEvents = historyEvents[:filter.Limit]
	}

	out := make([]ConsoleEvent, len(historyEvents))
	for i, ev := range historyEvents {
		out[i] = ev.ConsoleEvent
	}
	return out, nextCur
}

// cutCursor moves a cursor back to the first event of a kind that the page leaves out, if there is one.
func cutCursor(left []consoleHistoryEvent, kind string, cursor *string) {
	for _, ev := range left {
		if ev.Kind == kind {
			pos := ev.pos
			pos.ID++ // a cursor is exclusive
			*cursor = store.EncodeHistoryCursor(pos)
			return
		}
	}
}

func eventMatchesFilter(ev ConsoleEvent, stateFilter, q string) bool {
	if stateFilter != "" && !strings.EqualFold(ev.State, stateFilter) {
		return false
	}
	if q == "" {
		return true
	}
	return strings.Contains(strings.ToLower(ev.HostName), q) ||
		strings.Contains(strings.ToLower(ev.ServiceDesc), q) ||
		strings.Contains(strings.ToLower(ev.Message), q) ||
		strings.Contains(strings.ToLower(ev.State), q) ||
		strings.Contains(strings.ToLower(ev.Realm), q)
}
