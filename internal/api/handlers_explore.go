// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/redact"
	"github.com/cepalle/fushinban/internal/store"
)

const (
	maxNearbyChanges = 200
	maxPastChanges   = 500
	maxRevisionsRead = 20
)

// PageInfo tells which page an answer is, and how old the state it was computed from.
type PageInfo struct {
	Limit       int       `json:"limit"`
	Offset      int       `json:"offset"`
	GeneratedAt time.Time `json:"generated_at"`
}

// ExploreResponse is the answer of GET /api/v1/explore.
type ExploreResponse struct {
	ExploreResult
	PageInfo
}

// ProblemGroupsResponse is the answer of GET /api/v1/problems/groups.
type ProblemGroupsResponse struct {
	ProblemGroups
	PageInfo
}

// outputRedaction returns what a role must not read in outputs, or nil.
func outputRedaction(role string) func(string) string {
	if isViewerRole(role) {
		return redact.SecretOutputString
	}
	return nil
}

// isTrue reads a flag of a query string.
func isTrue(raw string) bool { return raw == "true" || raw == "1" }

func objectFilterOf(q url.Values) objectFilter {
	get := func(name string) string { return strings.TrimSpace(q.Get(name)) }
	return objectFilter{
		Realm: get("realm"), HostGroup: get("hostgroup"), ServiceGroup: get("servicegroup"),
		Host: get("host"), Check: get("check"), Impact: get("business_impact"),
	}
}

// liveView returns the state of the installation as the caller may see it. It writes the answer
// itself when there is none.
func (s *Server) liveView(w http.ResponseWriter, r *http.Request) (*stateView, *liveStateSnapshot, bool) {
	if s.stateStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return nil, nil, false
	}
	snap, err := s.stateCache.load(r.Context(), s.stateStore, s.nowTime().UTC())
	if err != nil {
		s.writeInternalError(w, r, "load the live state failed", err)
		return nil, nil, false
	}
	return snap.view(scopeOf(r)), snap, true
}

// resultKey names a result for resultMemo: who asked, with what right to read outputs, and what.
func resultKey(r *http.Request, kind, role string) memoKey {
	visible := "full"
	if isViewerRole(role) {
		visible = "redacted"
	}
	return memoKey{scope: scopeOf(r), query: kind + "|" + visible + "|" + r.URL.Query().Encode()}
}

func (s *Server) handleExplore(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	level, ok := normalizeExploreLevel(q.Get("group_by"))
	if !ok {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input",
			"group_by must be realm, hostgroup, servicegroup, business_impact, check, host, or service")
		return
	}
	limit, offset, err := parsePaginationParams(r, defaultPageLimit)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	view, snap, ok := s.liveView(w, r)
	if !ok {
		return
	}
	role := currentRole(r)
	hide := outputRedaction(role)
	result := memoized(&snap.results, resultKey(r, "explore", role), func() ExploreResult {
		res := Explore(view, ExploreQuery{
			objectFilter: objectFilterOf(q), GroupBy: level,
			State: q.Get("state"), Show: q.Get("show"), Search: q.Get("q"), Sort: q.Get("sort"),
			Limit: limit, Offset: offset, Redact: hide,
		})
		if hide != nil {
			for i := range res.Items {
				if o := res.Items[i].Object; o != nil {
					o.Output = hide(o.Output)
				}
			}
		}
		return res
	})
	writeJSON(w, http.StatusOK, ExploreResponse{result, PageInfo{limit, offset, snap.fetchedAt}})
}

func problemQueryOf(q url.Values, hide func(string) string) problemQuery {
	return problemQuery{
		objectFilter: objectFilterOf(q), Symptom: strings.TrimSpace(q.Get("symptom")), State: q.Get("state"),
		Unhandled: isTrue(q.Get("unhandled")), Search: q.Get("q"), Redact: hide,
	}
}

func (s *Server) handleProblemGroups(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	groupBy, ok := normalizeProblemGroupBy(q.Get("group_by"))
	if !ok {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input",
			"group_by must be symptom, check, host, hostgroup, servicegroup, or realm")
		return
	}
	limit, offset, err := parsePaginationParams(r, defaultPageLimit)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	view, snap, ok := s.liveView(w, r)
	if !ok {
		return
	}
	role := currentRole(r)
	hide := outputRedaction(role)
	result := memoized(&snap.results, resultKey(r, "problem-groups", role), func() ProblemGroups {
		res := GroupProblems(selectProblems(view, problemQueryOf(q, hide)), groupBy, limit, offset)
		if hide != nil {
			for i := range res.Items {
				res.Items[i].Output = hide(res.Items[i].Output)
			}
		}
		return res
	})
	writeJSON(w, http.StatusOK, ProblemGroupsResponse{result, PageInfo{limit, offset, snap.fetchedAt}})
}

// searchProblems answers a search of root problems the store does not know how to make, such as
// by host group or by symptom, from the live state.
func (s *Server) searchProblems(w http.ResponseWriter, r *http.Request, query problemQuery, limit, offset int) {
	view, _, ok := s.liveView(w, r)
	if !ok {
		return
	}
	found := selectProblems(view, query)
	page := make([]store.ProblemSummary, 0, limit)
	for _, p := range pageOf(found, limit, offset) {
		page = append(page, p.ProblemSummary)
	}
	writePrePaginatedJSON(w, r, redactProblemsForRole(page, currentRole(r)), len(found), limit, offset)
}

func (s *Server) handleDiagnosis(w http.ResponseWriter, r *http.Request) {
	if s.stateStore == nil || s.historyStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	host, desc := r.URL.Query().Get("host"), r.URL.Query().Get("service")
	if host == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "host parameter required")
		return
	}
	if !scopeOf(r).Allows(domain.ObjectHost, host, desc) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "target is outside your contact scope")
		return
	}
	view, _, ok := s.liveView(w, r)
	if !ok {
		return
	}
	role := currentRole(r)
	in := diagnosisInput{now: s.nowTime().UTC(), view: view, redact: outputRedaction(role)}
	if err := s.readDiagnosisTarget(r.Context(), &in, host, desc, role); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "host or service not found")
			return
		}
		s.writeInternalError(w, r, "diagnosis target query failed", err)
		return
	}
	if err := s.readDiagnosisPast(r, &in); err != nil {
		s.writeInternalError(w, r, "diagnosis history query failed", err)
		return
	}
	writeJSON(w, http.StatusOK, Diagnose(in))
}

// readDiagnosisTarget reads the object in question as it is now: the live state may be some
// seconds old.
func (s *Server) readDiagnosisTarget(ctx context.Context, in *diagnosisInput, host, desc, role string) error {
	h, err := s.stateStore.GetHost(ctx, host)
	switch {
	case err == nil:
		redacted := redactHostForRole(*h, role)
		in.host = &redacted
	case desc == "" || !errors.Is(err, store.ErrNotFound):
		return err
	}
	if desc == "" {
		return nil
	}
	svc, err := s.stateStore.GetService(ctx, host, desc)
	if err != nil {
		return err
	}
	redacted := redactServiceForRole(*svc, role)
	in.service = &redacted
	return nil
}

func (s *Server) readDiagnosisPast(r *http.Request, in *diagnosisInput) error {
	onset := onsetOf(in.host, in.service)
	if onset == nil {
		return nil
	}
	target := in.address()
	g, ctx := errgroup.WithContext(r.Context())
	g.Go(func() (err error) {
		from, to := onset.Add(-beforeOnset), onset.Add(afterOnset)
		in.nearby, err = s.historyStore.ListStateHistory(ctx, store.HistoryFilter{
			HostName: target.HostName, From: &from, To: &to, Limit: maxNearbyChanges,
		})
		return err
	})
	g.Go(func() (err error) {
		from := in.now.Add(-recurrenceWindow)
		in.past, err = s.historyStore.ListStateHistory(ctx, store.HistoryFilter{
			HostName: target.HostName, ServiceDesc: target.ServiceDesc, HostsOnly: target.ServiceDesc == "",
			From: &from, StateType: "hard", Limit: maxPastChanges,
		})
		return err
	})
	if s.configRevStore != nil && isAdminRole(currentRole(r)) {
		g.Go(func() (err error) {
			in.revisions, err = s.configRevStore.ListConfigRevisions(ctx, "", maxRevisionsRead)
			return err
		})
	}
	return g.Wait()
}
