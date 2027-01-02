// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

// computeScopedOverview calculates contact-scoped OverviewStats purely from a cached stateView,
// avoiding uncached per-request ListHosts/ListServices/ListRootProblemsPage DB queries.
func computeScopedOverview(v *stateView, role string) store.OverviewStats {
	ov := store.OverviewStats{
		HostsByState:    map[string]int{},
		ServicesByState: map[string]int{},
	}
	top := store.NewTopProblems(store.MaxTopImpacts)
	v.eachHost(&objectFilter{}, func(h *domain.HostStatus) {
		ov.TotalHosts++
		ov.HostsByState[h.State.String()]++
		if h.IsImpact {
			ov.ImpactedNodes++
		}
		if h.IsProblem && !h.Acknowledged && !h.InDowntime {
			ov.UnhandledProblems++
		}
		if h.IsProblem && h.State.IsProblem() {
			ov.RootProblems++
			top.Add(store.HostProblem(h))
		}
	})
	v.eachService(&objectFilter{}, func(_ int, svc *domain.ServiceStatus) {
		ov.TotalServices++
		ov.ServicesByState[svc.State.String()]++
		if svc.BPRule != "" {
			ov.BPRuleServices++
		}
		if svc.IsImpact {
			ov.ImpactedNodes++
		}
		if svc.IsProblem && !svc.Acknowledged && !svc.InDowntime {
			ov.UnhandledProblems++
		}
		if svc.IsProblem && svc.State.IsProblem() {
			ov.RootProblems++
			top.Add(store.ServiceProblem(svc))
		}
	})
	ov.TopImpacts = nonNilSlice(redactProblemsForRole(top.Sorted(), role))
	return ov
}
