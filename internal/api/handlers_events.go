// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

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
	q := strings.TrimSpace(r.URL.Query().Get("q"))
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

	filter := EventConsoleFilter{
		Query:         q,
		State:         stateFilter,
		Kind:          kindFilter,
		Realm:         realmFilter,
		UnhandledOnly: unhandledOnly,
		Limit:         limit,
	}

	var openProblems []ConsoleEvent
	if cur.Page == 0 && (kindFilter == "" || kindFilter == "problem") {
		problems, pErr := s.stateStore.ListRootProblems(r.Context())
		if pErr != nil {
			s.writeInternalError(w, r, "list root problems for event console failed", pErr)
			return
		}
		openProblems = buildProblemConsoleEvents(problemsInScope(scope, problems), filter, role, now)
	}

	nextCur := eventConsoleCursor{Page: cur.Page + 1}
	histFilter := store.HistoryFilter{
		AllowedHosts:    scope.Hosts(),
		AllowedServices: scope.Services(),
		State:           stateFilter,
		From:            fromPtr,
		To:              toPtr,
		Query:           q,
		Limit:           limit,
	}

	keysetStore := s.historyKeysetStore
	hasKeyset := keysetStore != nil

	var (
		hist   []domain.StateHistoryEntry
		notifs []store.NotificationLogEntry
	)
	if !unhandledOnly && (kindFilter == "" || kindFilter == "state_change") {
		if cur.Page == 0 || cur.HistCursor != "" {
			f := histFilter
			f.Cursor = cur.HistCursor
			var (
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
		}
	}

	if !unhandledOnly && (kindFilter == "" || kindFilter == "notification") {
		if cur.Page == 0 || cur.NotifCursor != "" {
			f := histFilter
			f.Cursor = cur.NotifCursor
			var (
				next string
				nErr error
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
		}
	}

	historyEvents, nextCur := mergeConsoleHistoryPage(hist, notifs, nextCur, hasKeyset, role, filter)

	// Open root problems are ALWAYS preserved at the top of page 0 and never displaced by history.
	events := make([]ConsoleEvent, 0, len(openProblems)+len(historyEvents))
	events = append(events, openProblems...)
	events = append(events, historyEvents...)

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
