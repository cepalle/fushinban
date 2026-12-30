// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// IsExecutionSuppressed reports whether active check execution for the target host
// or service should be suppressed because a master dependency matches
// ExecutionFailureCriteria during its DependencyPeriod (including InheritsParent).
func (ctx EvalContext) IsExecutionSuppressed(objType domain.ObjectType, hostName, serviceDesc string, now time.Time) bool {
	if now.IsZero() {
		now = ctx.Now
	}
	var visitedHosts map[string]struct{}
	var visitedSvcs map[domain.ServiceKey]struct{}
	return ctx.isDependencySuppressed(objType, hostName, serviceDesc, now, false, &visitedHosts, &visitedSvcs)
}

// IsNotificationSuppressed reports whether notifications for the target host
// or service should be suppressed because a master dependency matches
// NotificationFailureCriteria during its DependencyPeriod (including InheritsParent).
func (ctx EvalContext) IsNotificationSuppressed(objType domain.ObjectType, hostName, serviceDesc string, now time.Time) bool {
	if now.IsZero() {
		now = ctx.Now
	}
	var visitedHosts map[string]struct{}
	var visitedSvcs map[domain.ServiceKey]struct{}
	return ctx.isDependencySuppressed(objType, hostName, serviceDesc, now, true, &visitedHosts, &visitedSvcs)
}

func (ctx EvalContext) isDependencySuppressed(
	objType domain.ObjectType,
	hostName, serviceDesc string,
	now time.Time,
	forNotif bool,
	visitedHosts *map[string]struct{},
	visitedSvcs *map[domain.ServiceKey]struct{},
) bool {
	if objType == domain.ObjectHost {
		if len(ctx.HostStates) == 0 {
			return false
		}
		deps := ctx.HostDependencies
		indexed := ctx.HostDepsByDependent != nil
		if indexed {
			deps = ctx.HostDepsByDependent[hostName]
		}
		if len(deps) == 0 {
			return false
		}
		if *visitedHosts != nil {
			if _, seen := (*visitedHosts)[hostName]; seen {
				return false
			}
			(*visitedHosts)[hostName] = struct{}{}
		}
		for i := range deps {
			dep := &deps[i]
			if !indexed && dep.DependentHostName != hostName {
				continue
			}
			if dep.DependencyPeriod != "" && ctx.Periods != nil && !ctx.Periods.IsActive(dep.DependencyPeriod, now) {
				continue
			}
			criteria := dep.ExecutionFailureCriteria
			if forNotif {
				criteria = dep.NotificationFailureCriteria
			}
			if len(criteria) == 0 {
				continue
			}
			if master := ctx.HostStates[dep.HostName]; master != nil {
				if OptionAllowed(criteria, hostStateCriteriaCode(master.State)) {
					return true
				}
			}
			if dep.InheritsParent {
				if *visitedHosts == nil {
					*visitedHosts = map[string]struct{}{hostName: {}}
				}
				if ctx.isDependencySuppressed(domain.ObjectHost, dep.HostName, "", now, forNotif, visitedHosts, visitedSvcs) {
					return true
				}
			}
		}
		return false
	}

	if len(ctx.ServiceStates) == 0 {
		return false
	}
	svcKey := domain.ServiceKey{HostName: hostName, Description: serviceDesc}
	deps := ctx.ServiceDependencies
	indexed := ctx.SvcDepsByDependent != nil
	if indexed {
		deps = ctx.SvcDepsByDependent[svcKey]
	}
	if len(deps) == 0 {
		return false
	}
	if *visitedSvcs != nil {
		if _, seen := (*visitedSvcs)[svcKey]; seen {
			return false
		}
		(*visitedSvcs)[svcKey] = struct{}{}
	}
	for i := range deps {
		dep := &deps[i]
		if !indexed && (dep.DependentHostName != hostName || dep.DependentServiceDescription != serviceDesc) {
			continue
		}
		if dep.DependencyPeriod != "" && ctx.Periods != nil && !ctx.Periods.IsActive(dep.DependencyPeriod, now) {
			continue
		}
		criteria := dep.ExecutionFailureCriteria
		if forNotif {
			criteria = dep.NotificationFailureCriteria
		}
		if len(criteria) == 0 {
			continue
		}
		if master := ctx.ServiceStates[domain.ServiceKey{HostName: dep.HostName, Description: dep.ServiceDescription}]; master != nil {
			if OptionAllowed(criteria, serviceStateCriteriaCode(master.State)) {
				return true
			}
		}
		if dep.InheritsParent {
			if *visitedSvcs == nil {
				*visitedSvcs = map[domain.ServiceKey]struct{}{svcKey: {}}
			}
			if ctx.isDependencySuppressed(domain.ObjectService, dep.HostName, dep.ServiceDescription, now, forNotif, visitedHosts, visitedSvcs) {
				return true
			}
		}
	}
	return false
}

func hostStateCriteriaCode(s domain.HostState) string {
	switch s {
	case domain.HostUp:
		return "o"
	case domain.HostDown:
		return "d"
	case domain.HostUnreachable:
		return "u"
	default:
		return "p"
	}
}

func serviceStateCriteriaCode(s domain.ServiceState) string {
	switch s {
	case domain.ServiceOK:
		return "o"
	case domain.ServiceWarning:
		return "w"
	case domain.ServiceCritical:
		return "c"
	case domain.ServiceUnknown:
		return "u"
	default:
		return "p"
	}
}
