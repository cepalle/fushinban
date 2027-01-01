// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"cmp"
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
	Query string // found in the host, the service or the output, letter case ignored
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
func (f ProblemFilter) MatchesText(query, host, service, output string) bool {
	if query == "" || strings.Contains(strings.ToLower(host), query) || strings.Contains(strings.ToLower(service), query) {
		return true
	}
	if f.Redact != nil {
		output = f.Redact(output)
	}
	return strings.Contains(strings.ToLower(output), query)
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
