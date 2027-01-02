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
			SummaryOnly: isTrue(q.Get("summary_only")),
			Limit:       limit, Offset: offset, Redact: hide,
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
		Unhandled: isTrue(q.Get("unhandled")), Handled: isTrue(q.Get("handled")), Search: q.Get("q"), Redact: hide,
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

type problemSearchPage struct {
	items []store.ProblemSummary
	total int
}

// searchProblems answers a search of root problems the store does not know how to make, such as
// by host group or by symptom, from the live state.
func (s *Server) searchProblems(w http.ResponseWriter, r *http.Request, query problemQuery, limit, offset int) {
	view, snap, ok := s.liveView(w, r)
	if !ok {
		return
	}
	role := currentRole(r)
	res := memoized(&snap.results, resultKey(r, "problems", role), func() problemSearchPage {
		found := selectProblems(view, query)
		page := make([]store.ProblemSummary, 0, min(limit, len(found)))
		for _, p := range pageOf(found, limit, offset) {
			page = append(page, p.ProblemSummary)
		}
		return problemSearchPage{
			items: redactProblemsForRole(page, role),
			total: len(found),
		}
	})
	writePrePaginatedJSON(w, r, res.items, res.total, limit, offset)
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
// seconds old. For service targets, GetHost and GetService execute concurrently.
func (s *Server) readDiagnosisTarget(ctx context.Context, in *diagnosisInput, host, desc, role string) error {
	if desc == "" {
		h, err := s.stateStore.GetHost(ctx, host)
		if err != nil {
			return err
		}
		redacted := redactHostForRole(*h, role)
		in.host = &redacted
		return nil
	}
	var (
		hostRes *domain.HostStatus
		svcRes  *domain.ServiceStatus
	)
	g, gCtx := errgroup.WithContext(ctx)
	g.Go(func() error {
		h, err := s.stateStore.GetHost(gCtx, host)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
		hostRes = h
		return nil
	})
	g.Go(func() (err error) {
		svcRes, err = s.stateStore.GetService(gCtx, host, desc)
		return err
	})
	if err := g.Wait(); err != nil {
		return err
	}
	if hostRes != nil {
		redacted := redactHostForRole(*hostRes, role)
		in.host = &redacted
	}
	redactedSvc := redactServiceForRole(*svcRes, role)
	in.service = &redactedSvc
	return nil
}

// redactConfigRevisionsForOperator strips every field except path and created_at
// so operators get config-change correlation clues with zero file content or author details.
func redactConfigRevisionsForOperator(revs []domain.ConfigRevision) []domain.ConfigRevision {
	out := make([]domain.ConfigRevision, len(revs))
	for i := range revs {
		out[i] = domain.ConfigRevision{
			Path:      revs[i].Path,
			CreatedAt: revs[i].CreatedAt,
		}
	}
	return out
}

func (s *Server) readDiagnosisPast(r *http.Request, in *diagnosisInput) error {
	onset := onsetOf(in.host, in.service)
	if onset == nil {
		return nil
	}
	target := in.address()
	role := currentRole(r)
	scope := scopeOf(r)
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
	if s.opStore != nil {
		g.Go(func() error {
			dts, err := s.opStore.ListDowntimes(ctx, target.HostName, "", false)
			if err != nil {
				return err
			}
			in.downtimes = redactDowntimesForRole(dts, role)
			return nil
		})
	}
	if s.configRevStore != nil && (isAdminRole(role) || (isOperatorRole(role) && scope.Unrestricted())) {
		g.Go(func() error {
			revs, err := s.configRevStore.ListConfigRevisions(ctx, "", maxRevisionsRead)
			if err != nil {
				return err
			}
			if !isAdminRole(role) {
				revs = redactConfigRevisionsForOperator(revs)
			}
			in.revisions = revs
			return nil
		})
	}
	return g.Wait()
}
