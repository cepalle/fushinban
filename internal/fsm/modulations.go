// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"slices"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

// IndexResultModulations builds a name-indexed map (preserving first-definition precedence)
// for O(1) lookup via EvalContext.ResultModulationsByName.
func IndexResultModulations(mods []domain.ResultModulation) map[string]domain.ResultModulation {
	if len(mods) == 0 {
		return nil
	}
	idx := make(map[string]domain.ResultModulation, len(mods))
	for _, m := range mods {
		if _, exists := idx[m.Name]; !exists {
			idx[m.Name] = m
		}
	}
	return idx
}

// IndexBIModulations builds a name-indexed map (preserving first-definition precedence)
// for O(1) lookup via EvalContext.BIModulationsByName.
func IndexBIModulations(mods []domain.BusinessImpactModulation) map[string]domain.BusinessImpactModulation {
	if len(mods) == 0 {
		return nil
	}
	idx := make(map[string]domain.BusinessImpactModulation, len(mods))
	for _, m := range mods {
		if _, exists := idx[m.Name]; !exists {
			idx[m.Name] = m
		}
	}
	return idx
}

func applyModulations(
	exitCode int,
	baseBI domain.BusinessImpact,
	allowedResultMods []string,
	allowedBIMods []string,
	ctx EvalContext,
	now time.Time,
) (int, domain.BusinessImpact, []string) {
	if len(allowedResultMods) == 0 && len(allowedBIMods) == 0 {
		return exitCode, baseBI, nil
	}

	var activeMods []string

	if len(allowedResultMods) > 0 && (len(ctx.ResultModulationsByName) > 0 || len(ctx.ResultModulations) > 0) {
		rmByName := ctx.ResultModulationsByName
		if rmByName == nil && len(allowedResultMods) > 1 && len(ctx.ResultModulations) > 8 {
			rmByName = IndexResultModulations(ctx.ResultModulations)
		}
		lookupRM := func(name string) (domain.ResultModulation, bool) {
			if rmByName != nil {
				m, ok := rmByName[name]
				return m, ok
			}
			for i := range ctx.ResultModulations {
				if ctx.ResultModulations[i].Name == name {
					return ctx.ResultModulations[i], true
				}
			}
			return domain.ResultModulation{}, false
		}
		for _, name := range allowedResultMods {
			m, ok := lookupRM(name)
			if !ok {
				continue
			}
			if !ctx.Periods.IsActive(m.ModulationPeriod, now) {
				continue
			}
			if len(m.ExitCodesTranslate) > 0 {
				if mapped, ok := m.ExitCodesTranslate[exitCode]; ok {
					exitCode = mapped
					if m.Name != "" {
						activeMods = appendUniqueString(activeMods, m.Name)
					}
					break
				}
			}
			if m.CriticalIsWarning && exitCode == int(domain.ServiceCritical) {
				exitCode = int(domain.ServiceWarning)
				if m.Name != "" {
					activeMods = appendUniqueString(activeMods, m.Name)
				}
				break
			}
			if slices.Contains(m.ExitCodesMatch, exitCode) {
				exitCode = m.ExitCodeModulation
				if m.Name != "" {
					activeMods = appendUniqueString(activeMods, m.Name)
				}
				break
			}
		}
	}

	bi := baseBI
	if len(allowedBIMods) > 0 && (len(ctx.BIModulationsByName) > 0 || len(ctx.BIModulations) > 0) {
		bmByName := ctx.BIModulationsByName
		if bmByName == nil && len(allowedBIMods) > 1 && len(ctx.BIModulations) > 8 {
			bmByName = IndexBIModulations(ctx.BIModulations)
		}
		lookupBM := func(name string) (domain.BusinessImpactModulation, bool) {
			if bmByName != nil {
				m, ok := bmByName[name]
				return m, ok
			}
			for i := range ctx.BIModulations {
				if ctx.BIModulations[i].Name == name {
					return ctx.BIModulations[i], true
				}
			}
			return domain.BusinessImpactModulation{}, false
		}
		for _, name := range allowedBIMods {
			m, ok := lookupBM(name)
			if !ok {
				continue
			}
			if ctx.Periods.IsActive(m.ModulationPeriod, now) {
				bi = m.BusinessImpact.Clamp()
				if m.Name != "" {
					activeMods = appendUniqueString(activeMods, m.Name)
				}
				break
			}
		}
	}

	return exitCode, bi, activeMods
}

func appendUniqueString(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}
