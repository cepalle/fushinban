// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
)

// buildConsistentDispatchPlan delegates to the canonical consistent-hash
// dispatcher in internal/config so Arbiter and config tests share a single implementation.
func buildConsistentDispatchPlan(c *config.CompiledConfig, activeSchedulers []domain.SatelliteConfig) map[string]domain.RealmConfigSlice {
	if c == nil {
		return make(map[string]domain.RealmConfigSlice)
	}
	return c.BuildDispatchPlan(activeSchedulers)
}
