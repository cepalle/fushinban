// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

// StateSummary returns only what tells the state of the host: where it belongs, how it is, since
// when, and who causes what. Measures, timings, notes, commands and variables are left out, which
// is most of what a status weighs when hundreds of thousands of them are held at once.
func (h *HostStatus) StateSummary() HostStatus {
	return HostStatus{
		Name: h.Name, DisplayName: h.DisplayName, Alias: h.Alias, Address: h.Address, Realm: h.Realm,
		HostGroups: CloneStrings(h.HostGroups), Parents: CloneStrings(h.Parents),
		State: h.State, StateType: h.StateType, LastHardState: h.LastHardState, Output: h.Output,
		LastCheck: CloneTimePtr(h.LastCheck), LastStateChange: CloneTimePtr(h.LastStateChange),
		LastHardStateChange: CloneTimePtr(h.LastHardStateChange),
		ProblemStartedAt:    CloneTimePtr(h.ProblemStartedAt),
		Flapping:            h.Flapping, Acknowledged: h.Acknowledged, InDowntime: h.InDowntime,
		BusinessImpact: h.BusinessImpact, EffectiveBusinessImpact: h.EffectiveBusinessImpact,
		IsProblem: h.IsProblem, IsImpact: h.IsImpact,
		SourceProblems: CloneStrings(h.SourceProblems), Impacts: CloneStrings(h.Impacts),
	}
}

// StateSummary returns only what tells the state of the service, as HostStatus.StateSummary does.
func (s *ServiceStatus) StateSummary() ServiceStatus {
	return ServiceStatus{
		HostName: s.HostName, Description: s.Description, DisplayName: s.DisplayName, Realm: s.Realm,
		ServiceGroups: CloneStrings(s.ServiceGroups),
		State:         s.State, StateType: s.StateType, LastHardState: s.LastHardState, Output: s.Output,
		LastCheck: CloneTimePtr(s.LastCheck), LastStateChange: CloneTimePtr(s.LastStateChange),
		LastHardStateChange: CloneTimePtr(s.LastHardStateChange),
		ProblemStartedAt:    CloneTimePtr(s.ProblemStartedAt),
		Flapping:            s.Flapping, Acknowledged: s.Acknowledged, InDowntime: s.InDowntime,
		BusinessImpact: s.BusinessImpact, EffectiveBusinessImpact: s.EffectiveBusinessImpact,
		IsProblem: s.IsProblem, IsImpact: s.IsImpact,
		SourceProblems: CloneStrings(s.SourceProblems), Impacts: CloneStrings(s.Impacts),
		BPRule: s.BPRule,
	}
}
