// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cepalle/fushinban/internal/domain"
)

// The columns of StateSummary. Reading them instead of whole rows divides by eight the time it
// takes to load the state of an installation: the rest is mostly JSON to decode.
const (
	hostSummaryCols = `
	hs.name, COALESCE(hm.display_name, ''), COALESCE(hm.alias, ''), COALESCE(hm.address, ''), hs.realm,
	COALESCE(hm.host_groups, '[]'::jsonb), COALESCE(hm.parents, '[]'::jsonb),
	hs.state, hs.state_type, hs.last_hard_state, hs.output,
	hs.last_check, hs.last_state_change, hs.last_hard_state_change, hs.problem_started_at,
	hs.flapping, hs.acknowledged, hs.in_downtime,
	hs.business_impact, hs.effective_business_impact,
	hs.is_problem, hs.is_impact, hs.source_problems, hs.impacts
`
	serviceSummaryCols = `
	ss.host_name, ss.description, COALESCE(sm.display_name, ''), ss.realm,
	COALESCE(sm.service_groups, '[]'::jsonb),
	ss.state, ss.state_type, ss.last_hard_state, ss.output,
	ss.last_check, ss.last_state_change, ss.last_hard_state_change, ss.problem_started_at,
	ss.flapping, ss.acknowledged, ss.in_downtime,
	ss.business_impact, ss.effective_business_impact,
	ss.is_problem, ss.is_impact, ss.source_problems, ss.impacts,
	COALESCE(sm.bp_rule, '')
`
	// hostCompactExportCols projects strictly the 21 columns emitted by host CSV export,
	// skipping unused JSONB columns (parents, perfdata, state_history, source_problems,
	// impacts, active_modulations, custom_vars), long_output blobs, and ack_comment decryption.
	hostCompactExportCols = `
	hs.name, COALESCE(hm.alias, ''), COALESCE(hm.address, ''), hs.realm,
	COALESCE(hm.host_groups, '[]'::jsonb),
	hs.state, hs.state_type, hs.attempt, hs.max_attempts,
	hs.business_impact, hs.effective_business_impact,
	hs.acknowledged, hs.in_downtime, hs.flapping,
	hs.active_checks_enabled, hs.notifications_enabled,
	hs.is_problem, hs.is_impact,
	hs.last_check, hs.last_state_change,
	hs.output
`
	// serviceCompactExportCols projects strictly the 22 columns emitted by service CSV export,
	// skipping unused JSONB columns (perfdata, state_history, source_problems, impacts,
	// active_modulations, custom_vars), long_output blobs, and ack_comment decryption.
	serviceCompactExportCols = `
	ss.host_name, ss.description, COALESCE(sm.display_name, ''), ss.realm,
	COALESCE(sm.service_groups, '[]'::jsonb),
	ss.state, ss.state_type, ss.attempt, ss.max_attempts,
	ss.business_impact, ss.effective_business_impact,
	ss.acknowledged, ss.in_downtime, ss.flapping,
	ss.active_checks_enabled, ss.notifications_enabled,
	ss.is_problem, ss.is_impact,
	COALESCE(sm.bp_rule, ''),
	ss.last_check, ss.last_state_change,
	ss.output
`
)

// maxSharedLists bounds how many different lists one read remembers.
const maxSharedLists = 1 << 14

// sharedValues lets the rows of one read share the values they have in common. An installation has
// a few hundred realms, group memberships and check names, repeated on every row: each is decoded
// and kept in memory once. The lists must not be modified by who reads the rows.
type sharedValues struct {
	lists map[string][]string
	texts map[string]string
}

func newSharedValues() *sharedValues {
	return &sharedValues{lists: make(map[string][]string), texts: make(map[string]string)}
}

func (v *sharedValues) list(raw []byte) ([]string, error) {
	if len(raw) == 0 || string(raw) == "[]" || string(raw) == "null" {
		return nil, nil
	}
	if l, ok := v.lists[string(raw)]; ok {
		return l, nil
	}
	var l []string
	if err := unmarshalJSONB(raw, &l); err != nil {
		return nil, err
	}
	if len(v.lists) < maxSharedLists {
		v.lists[string(raw)] = l
	}
	return l, nil
}

func (v *sharedValues) text(s string) string {
	if kept, ok := v.texts[s]; ok {
		return kept
	}
	if len(v.texts) < maxSharedLists {
		v.texts[s] = s
	}
	return s
}

func scanHostSummary() func(pgx.Row) (domain.HostStatus, error) {
	shared := newSharedValues()
	return func(row pgx.Row) (domain.HostStatus, error) {
		var h domain.HostStatus
		var groups, parents, sources, impacts pgtype.DriverBytes
		var state, stateType, lastHard, bi, effBI int
		err := row.Scan(
			&h.Name, &h.DisplayName, &h.Alias, &h.Address, &h.Realm, &groups, &parents,
			&state, &stateType, &lastHard, &h.Output,
			&h.LastCheck, &h.LastStateChange, &h.LastHardStateChange, &h.ProblemStartedAt,
			&h.Flapping, &h.Acknowledged, &h.InDowntime, &bi, &effBI,
			&h.IsProblem, &h.IsImpact, &sources, &impacts,
		)
		if err != nil {
			return h, err
		}
		h.Realm = shared.text(h.Realm)
		h.State, h.StateType, h.LastHardState = domain.HostState(state), domain.StateType(stateType), domain.HostState(lastHard)
		h.BusinessImpact, h.EffectiveBusinessImpact = domain.BusinessImpact(bi), domain.BusinessImpact(effBI)
		for _, l := range []struct {
			raw []byte
			dst *[]string
		}{{groups, &h.HostGroups}, {parents, &h.Parents}, {sources, &h.SourceProblems}, {impacts, &h.Impacts}} {
			if *l.dst, err = shared.list(l.raw); err != nil {
				return h, fmt.Errorf("decode host %s: %w", h.Name, err)
			}
		}
		return h, nil
	}
}

func scanServiceSummary() func(pgx.Row) (domain.ServiceStatus, error) {
	shared := newSharedValues()
	return func(row pgx.Row) (domain.ServiceStatus, error) {
		var s domain.ServiceStatus
		var groups, sources, impacts pgtype.DriverBytes
		var state, stateType, lastHard, bi, effBI int
		err := row.Scan(
			&s.HostName, &s.Description, &s.DisplayName, &s.Realm, &groups,
			&state, &stateType, &lastHard, &s.Output,
			&s.LastCheck, &s.LastStateChange, &s.LastHardStateChange, &s.ProblemStartedAt,
			&s.Flapping, &s.Acknowledged, &s.InDowntime, &bi, &effBI,
			&s.IsProblem, &s.IsImpact, &sources, &impacts, &s.BPRule,
		)
		if err != nil {
			return s, err
		}
		s.HostName, s.Description, s.Realm = shared.text(s.HostName), shared.text(s.Description), shared.text(s.Realm)
		s.State, s.StateType, s.LastHardState = domain.ServiceState(state), domain.StateType(stateType), domain.ServiceState(lastHard)
		s.BusinessImpact, s.EffectiveBusinessImpact = domain.BusinessImpact(bi), domain.BusinessImpact(effBI)
		for _, l := range []struct {
			raw []byte
			dst *[]string
		}{{groups, &s.ServiceGroups}, {sources, &s.SourceProblems}, {impacts, &s.Impacts}} {
			if *l.dst, err = shared.list(l.raw); err != nil {
				return s, fmt.Errorf("decode service %s/%s: %w", s.HostName, s.Description, err)
			}
		}
		return s, nil
	}
}

func scanHostCompactExport() func(pgx.Row) (domain.HostStatus, error) {
	shared := newSharedValues()
	return func(row pgx.Row) (domain.HostStatus, error) {
		var h domain.HostStatus
		var groups pgtype.DriverBytes
		var state, stateType, bi, effBI int
		err := row.Scan(
			&h.Name, &h.Alias, &h.Address, &h.Realm,
			&groups,
			&state, &stateType, &h.Attempt, &h.MaxAttempts,
			&bi, &effBI,
			&h.Acknowledged, &h.InDowntime, &h.Flapping,
			&h.ActiveChecksEnabled, &h.NotificationsEnabled,
			&h.IsProblem, &h.IsImpact,
			&h.LastCheck, &h.LastStateChange,
			&h.Output,
		)
		if err != nil {
			return h, err
		}
		h.Realm = shared.text(h.Realm)
		h.State = domain.HostState(state)
		h.StateType = domain.StateType(stateType)
		h.BusinessImpact = domain.BusinessImpact(bi)
		h.EffectiveBusinessImpact = domain.BusinessImpact(effBI)
		if h.HostGroups, err = shared.list(groups); err != nil {
			return h, fmt.Errorf("decode host %s host_groups: %w", h.Name, err)
		}
		return h, nil
	}
}

func scanServiceCompactExport() func(pgx.Row) (domain.ServiceStatus, error) {
	shared := newSharedValues()
	return func(row pgx.Row) (domain.ServiceStatus, error) {
		var s domain.ServiceStatus
		var groups pgtype.DriverBytes
		var state, stateType, bi, effBI int
		err := row.Scan(
			&s.HostName, &s.Description, &s.DisplayName, &s.Realm,
			&groups,
			&state, &stateType, &s.Attempt, &s.MaxAttempts,
			&bi, &effBI,
			&s.Acknowledged, &s.InDowntime, &s.Flapping,
			&s.ActiveChecksEnabled, &s.NotificationsEnabled,
			&s.IsProblem, &s.IsImpact,
			&s.BPRule,
			&s.LastCheck, &s.LastStateChange,
			&s.Output,
		)
		if err != nil {
			return s, err
		}
		s.HostName, s.Description, s.Realm = shared.text(s.HostName), shared.text(s.Description), shared.text(s.Realm)
		s.State = domain.ServiceState(state)
		s.StateType = domain.StateType(stateType)
		s.BusinessImpact = domain.BusinessImpact(bi)
		s.EffectiveBusinessImpact = domain.BusinessImpact(effBI)
		if s.ServiceGroups, err = shared.list(groups); err != nil {
			return s, fmt.Errorf("decode service %s/%s service_groups: %w", s.HostName, s.Description, err)
		}
		return s, nil
	}
}
