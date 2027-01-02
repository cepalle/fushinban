// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/cepalle/fushinban/internal/domain"
)

// WeatherTile summarizes monitoring health for one realm, hostgroup, servicegroup,
// or business impact tier.
type WeatherTile struct {
	Key               string  `json:"key"`
	GroupBy           string  `json:"group_by"`
	Weather           string  `json:"weather"` // "sun" | "partly_cloudy" | "cloudy" | "storm" | "pending"
	WorstState        string  `json:"worst_state"`
	HealthPct         float64 `json:"health_pct"`
	HostsTotal        int     `json:"hosts_total"`
	HostsUp           int     `json:"hosts_up"`
	HostsDown         int     `json:"hosts_down"`
	HostsPending      int     `json:"hosts_pending"`
	ServicesTotal     int     `json:"services_total"`
	ServicesOK        int     `json:"services_ok"`
	ServicesWarn      int     `json:"services_warning"`
	ServicesCrit      int     `json:"services_critical"`
	ServicesUnk       int     `json:"services_unknown"`
	ServicesPending   int     `json:"services_pending"`
	RootProblems      int     `json:"root_problems"`
	UnhandledCritical int     `json:"unhandled_critical"`
	UnhandledWarning  int     `json:"unhandled_warning"`
	HandledProblems   int     `json:"handled_problems"`
	Acknowledged      int     `json:"acknowledged"`
	InDowntime        int     `json:"in_downtime"`
	MaxImpact         int     `json:"max_business_impact"`
}

// WeatherOptions configures grouping and filtering for ComputeWeatherTiles.
type WeatherOptions struct {
	GroupBy     string // "realm" (default) | "hostgroup" | "servicegroup" | "business_impact"
	FilterRealm string
	FilterQuery string
}

func normalizeWeatherGroupBy(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "realm":
		return "realm", true
	case "hostgroup", "servicegroup", "business_impact":
		return strings.ToLower(strings.TrimSpace(raw)), true
	default:
		return "", false
	}
}

func weatherRank(weather string) int {
	switch weather {
	case "storm":
		return 0
	case "cloudy":
		return 1
	case "partly_cloudy":
		return 2
	case "pending":
		return 3
	default:
		return 4
	}
}

// addHost counts a host in the tile.
func (t *WeatherTile) addHost(h *domain.HostStatus) {
	t.HostsTotal++
	handled := h.Acknowledged || h.InDowntime
	switch h.State {
	case domain.HostUp:
		t.HostsUp++
	case domain.HostPending:
		t.HostsPending++
	default:
		t.HostsDown++
		if h.IsProblem {
			t.RootProblems++
		}
		if handled {
			t.HandledProblems++
		} else {
			t.UnhandledCritical++
		}
	}
	t.addFlags(h.Acknowledged, h.InDowntime, h.EffectiveBusinessImpact)
}

// addService counts a service in the tile.
func (t *WeatherTile) addService(svc *domain.ServiceStatus) {
	t.ServicesTotal++
	handled := svc.Acknowledged || svc.InDowntime
	switch svc.State {
	case domain.ServiceOK:
		t.ServicesOK++
	case domain.ServicePending:
		t.ServicesPending++
	case domain.ServiceWarning:
		t.ServicesWarn++
		if svc.IsProblem {
			t.RootProblems++
		}
		if handled {
			t.HandledProblems++
		} else {
			t.UnhandledWarning++
		}
	case domain.ServiceCritical:
		t.ServicesCrit++
		if svc.IsProblem {
			t.RootProblems++
		}
		if handled {
			t.HandledProblems++
		} else {
			t.UnhandledCritical++
		}
	default:
		t.ServicesUnk++
		if handled {
			t.HandledProblems++
		}
	}
	t.addFlags(svc.Acknowledged, svc.InDowntime, svc.EffectiveBusinessImpact)
}

func (t *WeatherTile) addFlags(acknowledged, inDowntime bool, impact domain.BusinessImpact) {
	if acknowledged {
		t.Acknowledged++
	}
	if inDowntime {
		t.InDowntime++
	}
	t.MaxImpact = max(t.MaxImpact, int(impact))
}

// conclude works out the health and the weather of the tile from its counts. Only UNHANDLED
// critical or down problems make a storm: those acknowledged or in downtime count as partly
// cloudy, so that operators see maintenance without false storms.
func (t *WeatherTile) conclude() {
	checked := (t.HostsTotal - t.HostsPending) + (t.ServicesTotal - t.ServicesPending)
	t.HealthPct = 100
	if checked > 0 {
		healthy := t.HostsUp + t.ServicesOK
		t.HealthPct = float64(int(float64(healthy)/float64(checked)*10000+0.5)) / 100
	}
	switch {
	case checked == 0:
		t.Weather, t.WorstState = "pending", "PENDING"
	case t.UnhandledCritical > 0 && t.HostsDown > 0:
		t.Weather, t.WorstState = "storm", "DOWN"
	case t.UnhandledCritical > 0:
		t.Weather, t.WorstState = "storm", "CRITICAL"
	case t.ServicesUnk > 0:
		t.Weather, t.WorstState = "cloudy", "UNKNOWN"
	case t.UnhandledWarning > 0:
		t.Weather, t.WorstState = "partly_cloudy", "WARNING"
	case t.HandledProblems > 0 && t.HostsDown > 0:
		t.Weather, t.WorstState = "partly_cloudy", "DOWN (HANDLED)"
	case t.HandledProblems > 0 && t.ServicesCrit > 0:
		t.Weather, t.WorstState = "partly_cloudy", "CRITICAL (HANDLED)"
	case t.HandledProblems > 0:
		t.Weather, t.WorstState = "partly_cloudy", "WARNING (HANDLED)"
	default:
		t.Weather, t.WorstState = "sun", "OK"
	}
}

// ComputeWeatherTiles aggregates scoped host and service statuses into sorted weather tiles.
func ComputeWeatherTiles(hosts []domain.HostStatus, services []domain.ServiceStatus, opts WeatherOptions) []WeatherTile {
	groupBy, ok := normalizeWeatherGroupBy(opts.GroupBy)
	if !ok {
		groupBy = "realm"
	}
	filterRealm := strings.TrimSpace(opts.FilterRealm)
	filterQuery := strings.ToLower(strings.TrimSpace(opts.FilterQuery))

	tiles := make(map[string]*WeatherTile)
	tileFor := func(key string) *WeatherTile {
		if strings.TrimSpace(key) == "" {
			key = "default"
		}
		t := tiles[key]
		if t == nil {
			t = &WeatherTile{Key: key, GroupBy: groupBy, Weather: "sun", WorstState: "OK"}
			tiles[key] = t
		}
		return t
	}
	addHost := func(key string, h *domain.HostStatus) { tileFor(key).addHost(h) }
	addService := func(key string, svc *domain.ServiceStatus) { tileFor(key).addService(svc) }

	hostGroupsByHost := make(map[string][]string, len(hosts))
	for i := range hosts {
		h := &hosts[i]
		hostGroupsByHost[h.Name] = h.HostGroups
		if filterRealm != "" && !strings.EqualFold(h.Realm, filterRealm) {
			continue
		}
		switch groupBy {
		case "realm":
			addHost(h.Realm, h)
		case "business_impact":
			addHost(fmt.Sprintf("Impact %d", h.EffectiveBusinessImpact), h)
		case "hostgroup":
			if len(h.HostGroups) == 0 {
				addHost("ungrouped", h)
			} else {
				for _, g := range h.HostGroups {
					addHost(g, h)
				}
			}
		}
	}
	for i := range services {
		svc := &services[i]
		if filterRealm != "" && !strings.EqualFold(svc.Realm, filterRealm) {
			continue
		}
		switch groupBy {
		case "realm":
			addService(svc.Realm, svc)
		case "business_impact":
			addService(fmt.Sprintf("Impact %d", svc.EffectiveBusinessImpact), svc)
		case "hostgroup":
			groups := hostGroupsByHost[svc.HostName]
			if len(groups) == 0 {
				addService("ungrouped", svc)
			} else {
				for _, g := range groups {
					addService(g, svc)
				}
			}
		case "servicegroup":
			if len(svc.ServiceGroups) == 0 {
				addService("ungrouped", svc)
			} else {
				for _, g := range svc.ServiceGroups {
					addService(g, svc)
				}
			}
		}
	}

	out := make([]WeatherTile, 0, len(tiles))
	for _, t := range tiles {
		if filterQuery != "" && !strings.Contains(strings.ToLower(t.Key), filterQuery) {
			continue
		}
		t.conclude()
		out = append(out, *t)
	}
	slices.SortFunc(out, func(a, b WeatherTile) int {
		return cmp.Or(
			cmp.Compare(weatherRank(a.Weather), weatherRank(b.Weather)),
			cmp.Compare(a.HealthPct, b.HealthPct),
			cmp.Compare(a.Key, b.Key),
		)
	})
	return out
}
