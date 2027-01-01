// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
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

type eventConsoleCursor struct {
	HistCursor  string `json:"h,omitempty"`
	NotifCursor string `json:"n,omitempty"`
	Page        int    `json:"p,omitempty"`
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

// handleEventConsole returns open root problems FIRST (never truncated by recent
// history/notifications), followed by database-filtered, cursor-paginated state
// changes and notifications. Store errors are always surfaced as 500/503.
func (s *Server) handleEventConsole(w http.ResponseWriter, r *http.Request) {
	if s.stateStore == nil || s.historyStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	scope := scopeOf(r)
	role := currentRole(r)
	viewerRole := isViewerRole(role)
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	qLower := strings.ToLower(q)
	stateFilter := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("state")))
	kindFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("kind")))
	realmFilter := strings.TrimSpace(r.URL.Query().Get("realm"))
	unhandledOnly := queryFlag(r, "unhandled")

	switch kindFilter {
	case "", "problem", "state_change", "notification":
	default:
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "kind must be problem, state_change, or notification")
		return
	}

	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 500 {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "limit must be between 1 and 500")
			return
		}
		limit = parsed
	}

	cur, err := decodeEventCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_cursor", err.Error())
		return
	}

	var fromPtr, toPtr *time.Time
	now := s.nowTime().UTC()
	if rawFrom := strings.TrimSpace(r.URL.Query().Get("from")); rawFrom != "" {
		t, pErr := parseFlexibleTime(rawFrom, now)
		if pErr != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", pErr.Error())
			return
		}
		fromPtr = &t
	}
	if rawTo := strings.TrimSpace(r.URL.Query().Get("to")); rawTo != "" {
		t, pErr := parseFlexibleTime(rawTo, now)
		if pErr != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", pErr.Error())
			return
		}
		toPtr = &t
	}

	var openProblems []ConsoleEvent
	if cur.Page == 0 && (kindFilter == "" || kindFilter == "problem") {
		problems, pErr := s.stateStore.ListRootProblems(r.Context())
		if pErr != nil {
			s.writeInternalError(w, r, "list root problems for event console failed", pErr)
			return
		}
		for _, p := range redactProblemsForRole(problemsInScope(scope, problems), role) {
			if unhandledOnly && (p.Acknowledged || p.InDowntime) {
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
		// Order active root problems by severity/impact first, then oldest/newest occurrence.
		slices.SortFunc(openProblems, func(a, b ConsoleEvent) int {
			return cmp.Or(
				cmp.Compare(b.Impact, a.Impact),
				b.OccurredAt.Compare(a.OccurredAt),
				cmp.Compare(a.ID, b.ID),
			)
		})
	}

	var historyEvents []consoleHistoryEvent
	var nextCur eventConsoleCursor
	nextCur.Page = cur.Page + 1

	histFilter := store.HistoryFilter{
		AllowedHosts:    scope.Hosts(),
		AllowedServices: scope.Services(),
		State:           stateFilter,
		From:            fromPtr,
		To:              toPtr,
		Query:           q,
		Limit:           limit,
	}

	keysetStore, hasKeyset := any(s.historyStore).(store.HistoryKeysetStore)

	if !unhandledOnly && (kindFilter == "" || kindFilter == "state_change") {
		if cur.Page == 0 || cur.HistCursor != "" {
			f := histFilter
			f.Cursor = cur.HistCursor
			var (
				hist []domain.StateHistoryEntry
				next string
				hErr error
			)
			if hasKeyset {
				hist, next, hErr = keysetStore.ListStateHistoryKeyset(r.Context(), f)
			} else {
				hist, hErr = s.historyStore.ListStateHistory(r.Context(), f)
			}
			if hErr != nil {
				s.writeInternalError(w, r, "list state history for event console failed", hErr)
				return
			}
			nextCur.HistCursor = next
			hist = redactStateHistoryForRole(hist, role)
			for _, h := range hist {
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
		}
	}

	if !unhandledOnly && (kindFilter == "" || kindFilter == "notification") {
		if cur.Page == 0 || cur.NotifCursor != "" {
			f := histFilter
			f.Cursor = cur.NotifCursor
			var (
				notifs []store.NotificationLogEntry
				next   string
				nErr   error
			)
			if hasKeyset {
				notifs, next, nErr = keysetStore.ListNotificationsKeyset(r.Context(), f)
			} else {
				notifs, nErr = s.historyStore.ListNotifications(r.Context(), f)
			}
			if nErr != nil {
				s.writeInternalError(w, r, "list notifications for event console failed", nErr)
				return
			}
			nextCur.NotifCursor = next
			notifs = redactNotificationsForRole(notifs, role)
			for _, n := range notifs {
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
		}
	}

	// Stable: two events of one kind at the same time stay in the order of their cursor.
	slices.SortStableFunc(historyEvents, func(a, b consoleHistoryEvent) int {
		return b.OccurredAt.Compare(a.OccurredAt)
	})
	if len(historyEvents) > limit {
		if hasKeyset {
			// The next page of each kind starts with its first event left out of this one.
			cutCursor(historyEvents[limit:], "state_change", &nextCur.HistCursor)
			cutCursor(historyEvents[limit:], "notification", &nextCur.NotifCursor)
		}
		historyEvents = historyEvents[:limit]
	}

	// Open root problems are ALWAYS preserved at the top of page 0 and never displaced by history.
	events := make([]ConsoleEvent, 0, len(openProblems)+len(historyEvents))
	events = append(events, openProblems...)
	for _, ev := range historyEvents {
		events = append(events, ev.ConsoleEvent)
	}

	encodedNext := encodeEventCursor(nextCur)
	if encodedNext != "" {
		w.Header().Set("X-Next-Cursor", encodedNext)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total":               len(events),
		"open_problems_count": len(openProblems),
		"next_cursor":         encodedNext,
		"events":              events,
	})
}

// consoleHistoryEvent is an event with its position in the history it comes from.
type consoleHistoryEvent struct {
	ConsoleEvent
	pos store.HistoryCursor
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
