// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"cmp"
	"slices"
	"strings"

	"github.com/cepalle/fushinban/internal/domain"
)

// MaxProblemPage bounds the root problems returned at once.
const MaxProblemPage = 1000

// MaxTopImpacts is the number of root problems an overview shows.
const MaxTopImpacts = 10

// ProblemFilter selects root problems. The whole state is searched: the total that comes with a
// page counts every problem that matches.
type ProblemFilter struct {
	Realm string // letter case ignored
	Query string // found in the host, service, state, realm, or output, letter case ignored
	State string // name of the state, letter case ignored
	// UnhandledOnly leaves out the problems acknowledged or in downtime.
	UnhandledOnly bool
	// AllowedHosts and AllowedServices restrict the problems as they do in ServiceFilter.
	AllowedHosts    []string
	AllowedServices []domain.ServiceKey
	// Redact, when set, is what the caller does to an output before showing it. Query then only
	// finds what is left: nobody finds by its text what they are not shown.
	Redact func(string) string
	Limit  int // 0 or more than MaxProblemPage: MaxProblemPage
	Offset int
}

// Normalized returns the filter with its texts trimmed and its page within bounds.
func (f ProblemFilter) Normalized() ProblemFilter {
	f.Realm, f.Query, f.State = strings.TrimSpace(f.Realm), strings.TrimSpace(f.Query), strings.TrimSpace(f.State)
	if f.Limit <= 0 || f.Limit > MaxProblemPage {
		f.Limit = MaxProblemPage
	}
	f.Offset = max(f.Offset, 0)
	return f
}

// MatchesText reports whether Query, in lower case, is found in a problem as the caller sees it.
func (f ProblemFilter) MatchesText(query, host, service, state, realm, output string) bool {
	if query == "" ||
		strings.Contains(strings.ToLower(host), query) ||
		strings.Contains(strings.ToLower(service), query) ||
		strings.Contains(strings.ToLower(state), query) ||
		strings.Contains(strings.ToLower(realm), query) {
		return true
	}
	if f.Redact != nil {
		output = f.Redact(output)
	}
	return strings.Contains(strings.ToLower(output), query)
}

// HostProblem describes the problem a host has. The list of impacts is shared with the status.
func HostProblem(h *domain.HostStatus) ProblemSummary {
	return ProblemSummary{
		ObjectType: domain.ObjectHost, HostName: h.Name, State: h.State.String(),
		StateType: h.StateType, Output: h.Output, BusinessImpact: h.BusinessImpact,
		EffectiveBusinessImpact: h.EffectiveBusinessImpact, Acknowledged: h.Acknowledged,
		InDowntime: h.InDowntime, Flapping: h.Flapping, Impacts: h.Impacts,
		ProblemStartedAt: h.ProblemStartedAt, LastCheck: h.LastCheck, Realm: h.Realm,
	}
}

// ServiceProblem describes the problem a service has, as HostProblem does.
func ServiceProblem(svc *domain.ServiceStatus) ProblemSummary {
	return ProblemSummary{
		ObjectType: domain.ObjectService, HostName: svc.HostName, ServiceDesc: svc.Description,
		State: svc.State.String(), StateType: svc.StateType, Output: svc.Output,
		BusinessImpact: svc.BusinessImpact, EffectiveBusinessImpact: svc.EffectiveBusinessImpact,
		Acknowledged: svc.Acknowledged, InDowntime: svc.InDowntime, Flapping: svc.Flapping,
		Impacts: svc.Impacts, ProblemStartedAt: svc.ProblemStartedAt, LastCheck: svc.LastCheck, Realm: svc.Realm,
	}
}

// ProblemSeverity ranks the states of problems: the higher, the worse.
func ProblemSeverity(state string) int {
	switch state {
	case domain.HostDown.String():
		return 5
	case domain.ServiceCritical.String():
		return 4
	case domain.HostUnreachable.String():
		return 3
	case domain.ServiceUnknown.String():
		return 2
	case domain.ServiceWarning.String():
		return 1
	default:
		return 0
	}
}

// CompareProblems orders the highest impact first and, at equal impact, the worst state first.
func CompareProblems(a, b *ProblemSummary) int {
	return cmp.Or(
		cmp.Compare(b.EffectiveBusinessImpact, a.EffectiveBusinessImpact),
		cmp.Compare(ProblemSeverity(b.State), ProblemSeverity(a.State)),
		cmp.Compare(a.HostName, b.HostName),
		cmp.Compare(a.ServiceDesc, b.ServiceDesc),
	)
}

// TopProblems keeps only the K highest-priority root problems (according to CompareProblems) in a
// single pass using a bounded max-heap of size K, avoiding O(N) allocations and O(N log N) sorts
// when only a small prefix (such as Overview's top 10 or the first pages) is needed.
type TopProblems struct {
	limit int
	heap  []ProblemSummary // max-heap: heap[0] is the lowest-priority kept item
}

// NewTopProblems returns a bounded collector keeping at most limit problems.
func NewTopProblems(limit int) TopProblems {
	if limit <= 0 {
		return TopProblems{}
	}
	return TopProblems{limit: limit, heap: make([]ProblemSummary, 0, min(limit, 64))}
}

// Add considers p for inclusion in the top K in O(log K) time.
func (tp *TopProblems) Add(p ProblemSummary) {
	if tp.limit <= 0 {
		return
	}
	if len(tp.heap) < tp.limit {
		tp.heap = append(tp.heap, p)
		tp.siftUp(len(tp.heap) - 1)
		return
	}
	if CompareProblems(&p, &tp.heap[0]) < 0 {
		tp.heap[0] = p
		tp.siftDown(0)
	}
}

// Sorted returns the kept problems ordered by CompareProblems.
func (tp *TopProblems) Sorted() []ProblemSummary {
	if len(tp.heap) == 0 {
		return []ProblemSummary{}
	}
	slices.SortFunc(tp.heap, func(a, b ProblemSummary) int { return CompareProblems(&a, &b) })
	return tp.heap
}

func (tp *TopProblems) siftUp(i int) {
	for i > 0 {
		parent := (i - 1) / 2
		if CompareProblems(&tp.heap[i], &tp.heap[parent]) <= 0 {
			break
		}
		tp.heap[i], tp.heap[parent] = tp.heap[parent], tp.heap[i]
		i = parent
	}
}

func (tp *TopProblems) siftDown(i int) {
	n := len(tp.heap)
	for {
		left := 2*i + 1
		if left >= n {
			break
		}
		worst := left
		if right := left + 1; right < n && CompareProblems(&tp.heap[right], &tp.heap[left]) > 0 {
			worst = right
		}
		if CompareProblems(&tp.heap[worst], &tp.heap[i]) <= 0 {
			break
		}
		tp.heap[i], tp.heap[worst] = tp.heap[worst], tp.heap[i]
		i = worst
	}
}
