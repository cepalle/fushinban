// SPDX-License-Identifier: AGPL-3.0-or-later

package fsm

import (
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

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

	if len(allowedResultMods) > 0 && len(ctx.ResultModulations) > 0 {
		for _, name := range allowedResultMods {
			for i := range ctx.ResultModulations {
				m := &ctx.ResultModulations[i]
				if m.Name == name {
					if !ctx.Periods.IsActive(m.ModulationPeriod, now) {
						break
					}
					if len(m.ExitCodesTranslate) > 0 {
						if mapped, ok := m.ExitCodesTranslate[exitCode]; ok {
							exitCode = mapped
							if m.Name != "" {
								activeMods = appendUniqueString(activeMods, m.Name)
							}
							goto doneResultMods
						}
					}
					if m.CriticalIsWarning && exitCode == int(domain.ServiceCritical) {
						exitCode = int(domain.ServiceWarning)
						if m.Name != "" {
							activeMods = appendUniqueString(activeMods, m.Name)
						}
						goto doneResultMods
					}
					if intInSlice(exitCode, m.ExitCodesMatch) {
						exitCode = m.ExitCodeModulation
						if m.Name != "" {
							activeMods = appendUniqueString(activeMods, m.Name)
						}
						goto doneResultMods
					}
					break
				}
			}
		}
	}
doneResultMods:

	bi := baseBI
	if len(allowedBIMods) > 0 && len(ctx.BIModulations) > 0 {
		for _, name := range allowedBIMods {
			for i := range ctx.BIModulations {
				m := &ctx.BIModulations[i]
				if m.Name == name {
					if ctx.Periods.IsActive(m.ModulationPeriod, now) {
						bi = m.BusinessImpact.Clamp()
						if m.Name != "" {
							activeMods = appendUniqueString(activeMods, m.Name)
						}
						goto doneBIMods
					}
					break
				}
			}
		}
	}
doneBIMods:

	return exitCode, bi, activeMods
}

func intInSlice(v int, list []int) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

func appendUniqueString(list []string, s string) []string {
	for _, item := range list {
		if item == s {
			return list
		}
	}
	return append(list, s)
}
