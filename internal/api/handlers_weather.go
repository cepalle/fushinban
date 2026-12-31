// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
)

// WeatherTile summarizes monitoring health for one realm, hostgroup, servicegroup,
// or business impact tier.
type WeatherTile struct {
	Key                  string  `json:"key"`
	GroupBy              string  `json:"group_by"`
	Weather              string  `json:"weather"` // "sun" | "partly_cloudy" | "cloudy" | "storm" | "pending"
	WorstState           string  `json:"worst_state"`
	HealthPct            float64 `json:"health_pct"`
	HostsTotal           int     `json:"hosts_total"`
	HostsUp              int     `json:"hosts_up"`
	HostsDown            int     `json:"hosts_down"`
	HostsPending         int     `json:"hosts_pending"`
	ServicesTotal        int     `json:"services_total"`
	ServicesOK           int     `json:"services_ok"`
	ServicesWarn         int     `json:"services_warning"`
	ServicesCrit         int     `json:"services_critical"`
	ServicesUnk          int     `json:"services_unknown"`
	ServicesPending      int     `json:"services_pending"`
	RootProblems         int     `json:"root_problems"`
	UnhandledCritical    int     `json:"unhandled_critical"`
	UnhandledWarning     int     `json:"unhandled_warning"`
	HandledProblems      int     `json:"handled_problems"`
	Acknowledged         int     `json:"acknowledged"`
	InDowntime           int     `json:"in_downtime"`
	MaxImpact            int     `json:"max_business_impact"`
}

func (s *Server) handleWeather(w http.ResponseWriter, r *http.Request) {
	if s.stateStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	groupBy := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("group_by")))
	switch groupBy {
	case "", "realm":
		groupBy = "realm"
	case "hostgroup", "servicegroup", "business_impact":
	default:
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "group_by must be realm, hostgroup, servicegroup, or business_impact")
		return
	}
	filterRealm := strings.TrimSpace(r.URL.Query().Get("realm"))
	filterQuery := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))

	snap, err := s.stateCache.load(r.Context(), s.stateStore, s.nowTime().UTC())
	if err != nil {
		s.writeInternalError(w, r, "load state snapshot for weather failed", err)
		return
	}
	scope := scopeOf(r)
	hosts := hostsInScope(scope, snap.hosts)
	svcs := servicesInScope(scope, snap.services)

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
	addHost := func(key string, h *domain.HostStatus) {
		t := tileFor(key)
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
		if h.Acknowledged {
			t.Acknowledged++
		}
		if h.InDowntime {
			t.InDowntime++
		}
		if int(h.EffectiveBusinessImpact) > t.MaxImpact {
			t.MaxImpact = int(h.EffectiveBusinessImpact)
		}
	}
	addService := func(key string, svc *domain.ServiceStatus) {
		t := tileFor(key)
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
		if svc.Acknowledged {
			t.Acknowledged++
		}
		if svc.InDowntime {
			t.InDowntime++
		}
		if int(svc.EffectiveBusinessImpact) > t.MaxImpact {
			t.MaxImpact = int(svc.EffectiveBusinessImpact)
		}
	}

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
	for i := range svcs {
		svc := &svcs[i]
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
		checked := (t.HostsTotal - t.HostsPending) + (t.ServicesTotal - t.ServicesPending)
		healthy := t.HostsUp + t.ServicesOK
		if checked > 0 {
			t.HealthPct = float64(int(float64(healthy)/float64(checked)*10000+0.5)) / 100
		} else {
			t.HealthPct = 100
		}
		// Only UNHANDLED critical/down problems trigger storm; acknowledged or in-downtime
		// problems downgrade to partly_cloudy so operators see maintenance without false storms.
		switch {
		case checked == 0:
			t.Weather = "pending"
			t.WorstState = "PENDING"
		case t.UnhandledCritical > 0:
			t.Weather = "storm"
			if t.HostsDown > 0 {
				t.WorstState = "DOWN"
			} else {
				t.WorstState = "CRITICAL"
			}
		case t.ServicesUnk > 0:
			t.Weather = "cloudy"
			t.WorstState = "UNKNOWN"
		case t.UnhandledWarning > 0 || t.HandledProblems > 0:
			t.Weather = "partly_cloudy"
			if t.UnhandledWarning > 0 {
				t.WorstState = "WARNING"
			} else if t.HostsDown > 0 {
				t.WorstState = "DOWN (HANDLED)"
			} else if t.ServicesCrit > 0 {
				t.WorstState = "CRITICAL (HANDLED)"
			} else {
				t.WorstState = "WARNING (HANDLED)"
			}
		default:
			t.Weather = "sun"
			t.WorstState = "OK"
		}
		out = append(out, *t)
	}
	weatherRank := func(w string) int {
		switch w {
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
	slices.SortFunc(out, func(a, b WeatherTile) int {
		return cmp.Or(
			cmp.Compare(weatherRank(a.Weather), weatherRank(b.Weather)),
			cmp.Compare(a.HealthPct, b.HealthPct),
			cmp.Compare(a.Key, b.Key),
		)
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"group_by":     groupBy,
		"generated_at": snap.fetchedAt,
		"tiles":        out,
	})
}
