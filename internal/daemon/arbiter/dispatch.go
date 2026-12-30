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
	cfg          *config.CompiledConfig
	schedulers   []string // name and realm
	owners       map[string]string
	hostedRealms map[string][]string // scheduler name -> sorted, deduped realms of its assigned hosts
}

// hostOwnersLocked returns the owner of each host, computed again only when the configuration or
// the active Schedulers change. The caller must not modify it.
func (d *Daemon) hostOwnersLocked(active []domain.SatelliteConfig) map[string]string {
	owners, _ := d.hostPlacementLocked(active)
	return owners
}

// hostPlacementLocked returns both the host-to-scheduler ownership map and the sorted,
// deduplicated hosted realms per scheduler, computed again only when the configuration
// or the active Schedulers change. The caller must not modify the returned maps or slices.
func (d *Daemon) hostPlacementLocked(active []domain.SatelliteConfig) (owners map[string]string, hostedRealms map[string][]string) {
	schedulers := make([]string, 0, len(active))
	for _, s := range active {
		schedulers = append(schedulers, s.Name+"\x00"+s.Realm)
	}
	slices.Sort(schedulers)
	if p := d.placement; p.owners != nil && p.cfg == d.cfg && slices.Equal(p.schedulers, schedulers) {
		return p.owners, p.hostedRealms
	}
	owners = d.cfg.HostOwners(active)
	hostedRealms = computeHostedRealms(d.cfg, owners)
	d.placement = hostPlacement{
		cfg:          d.cfg,
		schedulers:   schedulers,
		owners:       owners,
		hostedRealms: hostedRealms,
	}
	warnings := d.cfg.DispatchWarnings(active)
	for i, w := range warnings {
		if i == maxLoggedDispatchWarnings {
			d.logger.Warn("more hosts cannot be shared well between schedulers; validate the configuration to see them all", "count", len(warnings)-i)
			break
		}
		d.logger.Warn("hosts cannot be shared well between schedulers", "object", w.Object, "problem", w.Message)
	}
	return owners, hostedRealms
}

func computeHostedRealms(cfg *config.CompiledConfig, owners map[string]string) map[string][]string {
	if cfg == nil || len(owners) == 0 {
		return nil
	}
	defaultRealm := cfg.DefaultRealm
	if defaultRealm == "" {
		defaultRealm = "All"
	}
	sets := make(map[string]map[string]struct{})
	for hostName, schedName := range owners {
		if schedName == "" {
			continue
		}
		h, ok := cfg.Hosts[hostName]
		if !ok {
			continue
		}
		realm := h.Realm
		if realm == "" {
			realm = defaultRealm
		}
		s := sets[schedName]
		if s == nil {
			s = make(map[string]struct{})
			sets[schedName] = s
		}
		s[realm] = struct{}{}
	}
	if len(sets) == 0 {
		return nil
	}
	out := make(map[string][]string, len(sets))
	for schedName, realms := range sets {
		list := make([]string, 0, len(realms))
		for r := range realms {
			list = append(list, r)
		}
		slices.Sort(list)
		out[schedName] = list
	}
	return out
}
