// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"slices"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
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
	hostHashes   map[string]string   // scheduler name -> SHA-256 digest of its sorted assigned hosts
	hostedRealms map[string][]string // scheduler name -> sorted, deduped realms of its assigned hosts
}

// hostOwnersLocked returns the owner of each host, computed again only when the configuration or
// the active Schedulers change. The caller must not modify it.
func (d *Daemon) hostOwnersLocked(active []domain.SatelliteConfig) map[string]string {
	owners, _ := d.hostPlacementLocked(active)
	return owners
}

// computeHostPlacement computes (or reuses) the host-to-scheduler placement for (cfg, active).
// It is pure and side-effect-free; callers log any returned warnings outside locks.
func computeHostPlacement(cfg *config.CompiledConfig, prev hostPlacement, active []domain.SatelliteConfig) (placement hostPlacement, warnings []config.ValidationIssue, hit bool) {
	schedulers := make([]string, 0, len(active))
	for _, s := range active {
		schedulers = append(schedulers, s.Name+"\x00"+s.Realm)
	}
	slices.Sort(schedulers)
	if prev.owners != nil && prev.cfg == cfg && slices.Equal(prev.schedulers, schedulers) {
		return prev, nil, true
	}
	owners := cfg.HostOwners(active)
	hostedRealms := computeHostedRealms(cfg, owners)
	return hostPlacement{
		cfg:          cfg,
		schedulers:   schedulers,
		owners:       owners,
		hostHashes:   computeSchedulerHostHashes(owners),
		hostedRealms: hostedRealms,
	}, cfg.DispatchWarnings(active), false
}

func (d *Daemon) logDispatchWarnings(warnings []config.ValidationIssue) {
	for i, w := range warnings {
		if i == maxLoggedDispatchWarnings {
			d.logger.Warn("more hosts cannot be shared well between schedulers; validate the configuration to see them all", "count", len(warnings)-i)
			break
		}
		d.logger.Warn("hosts cannot be shared well between schedulers", "object", w.Object, "problem", w.Message)
	}
}

// hostPlacementLocked returns both the host-to-scheduler ownership map and the sorted,
// deduplicated hosted realms per scheduler, computed again only when the configuration
// or the active Schedulers change. The caller must not modify the returned maps or slices.
func (d *Daemon) hostPlacementLocked(active []domain.SatelliteConfig) (owners map[string]string, hostedRealms map[string][]string) {
	placement, warnings, hit := computeHostPlacement(d.cfg, d.placement, active)
	if !hit {
		d.placement = placement
		d.logDispatchWarnings(warnings)
	}
	return placement.owners, placement.hostedRealms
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
