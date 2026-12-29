// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"slices"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
)

// maxLoggedDispatchWarnings limits what one configuration writes in the logs. The validation
// report has them all.
const maxLoggedDispatchWarnings = 10

// hostPlacement remembers which Scheduler monitors each host, for one configuration and one set
// of active Schedulers.
type hostPlacement struct {
	cfg        *config.CompiledConfig
	schedulers []string // name and realm
	owners     map[string]string
}

// hostOwnersLocked returns the owner of each host, computed again only when the configuration or
// the active Schedulers change. The caller must not modify it.
func (d *Daemon) hostOwnersLocked(active []domain.SatelliteConfig) map[string]string {
	schedulers := make([]string, 0, len(active))
	for _, s := range active {
		schedulers = append(schedulers, s.Name+"\x00"+s.Realm)
	}
	slices.Sort(schedulers)
	if p := d.placement; p.owners != nil && p.cfg == d.cfg && slices.Equal(p.schedulers, schedulers) {
		return p.owners
	}
	d.placement = hostPlacement{cfg: d.cfg, schedulers: schedulers, owners: d.cfg.HostOwners(active)}
	warnings := d.cfg.DispatchWarnings(active)
	for i, w := range warnings {
		if i == maxLoggedDispatchWarnings {
			d.logger.Warn("more hosts cannot be shared well between schedulers; validate the configuration to see them all", "count", len(warnings)-i)
			break
		}
		d.logger.Warn("hosts cannot be shared well between schedulers", "object", w.Object, "problem", w.Message)
	}
	return d.placement.owners
}
