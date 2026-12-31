// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"context"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/sla"
)

// segment is a time that an object spent in the same state, "" when none is known.
type segment struct {
	From, To time.Time
	State    string
	Soft     bool
	Output   string
}

// timeline returns the states that an object went through, one after the other from the start of a
// period to its end. assumed is the state until the first one known.
func (s *Site) timeline(ctx context.Context, target Target, p sla.Period, includeSoft bool, assumed string) ([]segment, error) {
	objType := domain.ObjectHost
	target.HardOnly = !includeSoft
	var current *domain.ServiceStatus
	if target.Service != "" {
		objType = domain.ObjectService
		current = s.service(target.Host, target.Service)
	} else if h := s.hosts[target.Host]; h != nil {
		current = h.AsService()
	}
	concerns := func(e *domain.StateHistoryEntry) bool {
		return e.ObjectType == objType && e.HostName == target.Host && e.ServiceDesc == target.Service &&
			(includeSoft || e.StateType == domain.StateHard)
	}
	now := segment{}
	if current != nil && current.LastStateChange != nil && current.State != domain.ServicePending {
		now = segment{State: stateName(s, current, target), Output: current.Output, Soft: current.StateType != domain.StateHard, From: *current.LastStateChange}
	}
	if assumed == sla.AssumeCurrent {
		assumed = now.State
	}
	open := segment{From: p.From, State: assumed}
	before, err := s.History.LastStateChanges(ctx, target, p.From)
	if err != nil {
		return nil, err
	}
	seen := false
	take := func(e *domain.StateHistoryEntry) {
		seen = true
		open.State, open.Soft, open.Output = strings.ToUpper(e.State), e.StateType != domain.StateHard, e.Output
	}
	for i := range before {
		if concerns(&before[i]) {
			take(&before[i])
		}
	}
	var out []segment
	end := func(at time.Time) {
		if at.After(open.From) {
			open.To = at
			out = append(out, open)
			open.From = at
		}
	}
	if err := s.History.EachStateChange(ctx, target, p, func(e *domain.StateHistoryEntry) error {
		if !concerns(e) {
			return nil
		}
		const most = 100_000
		if len(out) == most {
			return errTooMuch
		}
		end(e.OccurredAt)
		take(e)
		return nil
	}); err != nil {
		return nil, err
	}
	if !seen && now.State != "" && now.From.Before(p.To) { // nothing but what it reports now
		end(now.From)
		open.State, open.Soft, open.Output = now.State, now.Soft, now.Output
	}
	end(p.To)
	return out, nil
}

func stateName(s *Site, st *domain.ServiceStatus, target Target) string {
	if target.Service == "" {
		return s.hosts[target.Host].State.String()
	}
	return st.State.String()
}
