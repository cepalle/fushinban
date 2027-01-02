// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/redact"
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
	place := objectFilterOf(r.URL.Query())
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
	if rawTo := strings.TrimSpace(r.URL.Query().Get("to")); rawTo != "" {
		t, pErr := parseFlexibleTime(rawTo, now)
		if pErr != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", pErr.Error())
			return
		}
		toPtr = &t
	}
	if rawFrom := strings.TrimSpace(r.URL.Query().Get("from")); rawFrom != "" {
		ref := now
		if toPtr != nil {
			ref = *toPtr
		}
		t, pErr := parseFlexibleTime(rawFrom, ref)
		if pErr != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", pErr.Error())
			return
		}
		fromPtr = &t
	}
	if fromPtr != nil && toPtr != nil && toPtr.Before(*fromPtr) {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", "'to' must not be before 'from'")
		return
	}

	filter := EventConsoleFilter{
		Query:         q,
		State:         stateFilter,
		Kind:          kindFilter,
		UnhandledOnly: unhandledOnly,
		Limit:         limit,
	}

	hosts, services := scope.Hosts(), scope.Services()
	var view *stateView
	if place != (objectFilter{}) {
		// Histories only know names: the live state tells which ones belong to the place.
		var ok bool
		if view, _, ok = s.liveView(w, r); !ok {
			return
		}
		hosts, services = view.reach(&place)
	}

	nextCur := eventConsoleCursor{Page: cur.Page + 1}
	histFilter := store.HistoryFilter{
		AllowedHosts:    hosts,
		AllowedServices: services,
		State:           stateFilter,
		From:            fromPtr,
		To:              toPtr,
		Query:           q,
		Limit:           limit,
	}

	keysetStore := s.historyKeysetStore
	hasKeyset := keysetStore != nil

	var (
		openProblems []ConsoleEvent
		openTotal    int // those left out of the page included
		hist         []domain.StateHistoryEntry
		histNext     string
		notifs       []store.NotificationLogEntry
		notifNext    string
	)
	g, gCtx := errgroup.WithContext(r.Context())

	if cur.Page == 0 && (kindFilter == "" || kindFilter == "problem") {
		g.Go(func() error {
			if view != nil {
				openProblems, openTotal = problemsOfPlace(view, place, filter, role, now)
				return nil
			}
			f := store.ProblemFilter{
				Query:           filter.Query,
				State:           filter.State,
				UnhandledOnly:   filter.UnhandledOnly,
				AllowedHosts:    scope.Hosts(),
				AllowedServices: scope.Services(),
			}
			if isViewerRole(role) {
				f.Redact = redact.SecretOutputString
			}
			problems, total, pErr := s.stateStore.ListRootProblemsPage(gCtx, f)
			if pErr != nil {
				return pErr
			}
			openTotal = total
			openProblems = problemConsoleEvents(redactProblemsForRole(problems, role), now)
			return nil
		})
	}

	if !unhandledOnly && (kindFilter == "" || kindFilter == "state_change") {
		if cur.Page == 0 || cur.HistCursor != "" {
			f := histFilter
			f.Cursor = cur.HistCursor
			g.Go(func() error {
				var hErr error
				if hasKeyset {
					hist, histNext, hErr = keysetStore.ListStateHistoryKeyset(gCtx, f)
				} else {
					hist, hErr = s.historyStore.ListStateHistory(gCtx, f)
				}
				return hErr
			})
		}
	}

	if !unhandledOnly && (kindFilter == "" || kindFilter == "notification") {
		if cur.Page == 0 || cur.NotifCursor != "" {
			f := histFilter
			f.Cursor = cur.NotifCursor
			g.Go(func() error {
				var nErr error
				if hasKeyset {
					notifs, notifNext, nErr = keysetStore.ListNotificationsKeyset(gCtx, f)
				} else {
					notifs, nErr = s.historyStore.ListNotifications(gCtx, f)
				}
				return nErr
			})
		}
	}

	if err := g.Wait(); err != nil {
		s.writeInternalError(w, r, "event console query failed", err)
		return
	}
	nextCur.HistCursor = histNext
	nextCur.NotifCursor = notifNext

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
		"open_problems_count": openTotal,
		"next_cursor":         encodedNext,
		"events":              events,
	})
}
