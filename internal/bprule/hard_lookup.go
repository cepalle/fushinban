// SPDX-License-Identifier: AGPL-3.0-or-later

package bprule

import "github.com/cepalle/shinken-go/internal/domain"

// EffectiveHostState returns the state of a host as business rules see it:
// a SOFT problem keeps the last HARD state until max_check_attempts makes it certain.
func EffectiveHostState(h *domain.HostStatus) (domain.HostState, bool) {
	switch {
	case h == nil:
		return domain.HostPending, false
	case h.StateType == domain.StateSoft:
		return h.LastHardState, true
	default:
		return h.State, true
	}
}

// EffectiveServiceState returns the state of a service as business rules see it:
// a SOFT problem keeps the last HARD state until max_check_attempts makes it certain.
func EffectiveServiceState(s *domain.ServiceStatus) (domain.ServiceState, bool) {
	switch {
	case s == nil:
		return domain.ServicePending, false
	case s.StateType == domain.StateSoft:
		return s.LastHardState, true
	default:
		return s.State, true
	}
}

// HardStateLookup resolves live object states for business rules using the exact
// HARD-state semantics enforced by the Scheduler.
type HardStateLookup struct {
	*Topology
	HostsMap    map[string]*domain.HostStatus
	ServicesMap map[domain.ServiceKey]*domain.ServiceStatus
}

func (l HardStateLookup) HostState(name string) (domain.HostState, bool) {
	return EffectiveHostState(l.HostsMap[name])
}

func (l HardStateLookup) ServiceState(host, desc string) (domain.ServiceState, bool) {
	return EffectiveServiceState(l.ServicesMap[domain.ServiceKey{HostName: host, Description: desc}])
}
