// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
)

func (s *Server) handleWeather(w http.ResponseWriter, r *http.Request) {
	if s.stateStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	groupBy, ok := normalizeWeatherGroupBy(r.URL.Query().Get("group_by"))
	if !ok {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "group_by must be realm, hostgroup, servicegroup, or business_impact")
		return
	}
	snap, err := s.stateCache.load(r.Context(), s.stateStore, s.nowTime().UTC())
	if err != nil {
		s.writeInternalError(w, r, "load state snapshot for weather failed", err)
		return
	}
	scope := scopeOf(r)
	out := memoized(&snap.results, resultKey(r, "weather", currentRole(r)), func() []WeatherTile {
		return ComputeWeatherTiles(hostsInScope(scope, snap.hosts), servicesInScope(scope, snap.services), WeatherOptions{
			GroupBy:     groupBy,
			FilterRealm: r.URL.Query().Get("realm"),
			FilterQuery: r.URL.Query().Get("q"),
		})
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"group_by":     groupBy,
		"generated_at": snap.fetchedAt,
		"tiles":        out,
	})
}
