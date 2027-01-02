// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"fmt"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/textenc"
)

// buildLastStateChangesQuery constructs the lateral index-lookup SQL for
// LastStateChanges, pushing object identity (HostName, ServiceDesc, HostsOnly)
// and contact-scope visibility predicates into BOTH arms (host_states and
// service_states) BEFORE CROSS JOIN LATERAL so targeted queries never scan
// 250k fleet rows. When empty is true, no row can match and callers skip SQL.
func buildLastStateChangesQuery(f store.HistoryFilter, before time.Time) (sql string, args []any, empty bool) {
	beforeUTC := before.UTC()
	if f.From != nil && !f.From.IsZero() && !f.From.UTC().Before(beforeUTC) {
		return "", nil, true
	}

	var wantStateType domain.StateType
	hasStateType := false
	if stRaw := strings.TrimSpace(f.StateType); stRaw != "" {
		want, ok := store.ParseStateTypeFilter(stRaw)
		if !ok {
			return "", nil, true
		}
		wantStateType = want
		hasStateType = true
	}

	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	pg := textenc.SanitizeUTF8
	restricted := f.AllowedHosts != nil || f.AllowedServices != nil

	var arms []string

	// Host arm: skip when filtering for a non-empty ServiceDesc (hosts have service='').
	if f.ServiceDesc == "" {
		includeHosts := true
		var hostConds []string
		if f.HostName != "" {
			hostConds = append(hostConds, "name = "+arg(pg(f.HostName)))
		}
		if restricted {
			allowedHosts := collectAllowedHostNames(f.AllowedHosts, f.AllowedServices)
			if len(allowedHosts) == 0 {
				includeHosts = false
			} else {
				hostConds = append(hostConds, "name = ANY("+arg(allowedHosts)+"::text[])")
			}
		}
		if includeHosts {
			arm := "SELECT name AS host, '' AS service FROM host_states"
			if len(hostConds) > 0 {
				arm += " WHERE " + strings.Join(hostConds, " AND ")
			}
			arms = append(arms, arm)
		}
	}

	// Service arm: skip when HostsOnly is requested.
	if !f.HostsOnly {
		includeServices := true
		var svcConds []string
		if f.HostName != "" {
			svcConds = append(svcConds, "host_name = "+arg(pg(f.HostName)))
		}
		if f.ServiceDesc != "" {
			svcConds = append(svcConds, "description = "+arg(pg(f.ServiceDesc)))
		}
		if restricted {
			svcKeys := filterNonEmptyServiceKeys(f.AllowedServices)
			if len(f.AllowedHosts) == 0 && len(svcKeys) == 0 {
				includeServices = false
			} else if cond := visibilityCondition("host_name", "description", f.AllowedHosts, svcKeys, arg); cond != "" {
				svcConds = append(svcConds, cond)
			}
		}
		if includeServices {
			arm := "SELECT host_name AS host, description AS service FROM service_states"
			if len(svcConds) > 0 {
				arm += " WHERE " + strings.Join(svcConds, " AND ")
			}
			arms = append(arms, arm)
		}
	}

	if len(arms) == 0 {
		return "", nil, true
	}

	latConds := []string{
		"host_name = o.host",
		"service_desc = o.service",
		"occurred_at < " + arg(beforeUTC),
	}
	if st := strings.TrimSpace(f.State); st != "" {
		latConds = append(latConds, "LOWER(state) = LOWER("+arg(pg(st))+")")
	}
	if hasStateType {
		latConds = append(latConds, "state_type = "+arg(int(wantStateType)))
	}
	if f.From != nil && !f.From.IsZero() {
		latConds = append(latConds, "occurred_at >= "+arg(f.From.UTC()))
	}
	if f.To != nil && !f.To.IsZero() {
		latConds = append(latConds, "occurred_at <= "+arg(f.To.UTC()))
	}
	if f.Query != "" {
		p := arg(escapeLikePattern(pg(f.Query)))
		latConds = append(latConds, fmt.Sprintf(`(host_name ILIKE %s ESCAPE '\' OR service_desc ILIKE %s ESCAPE '\' OR output ILIKE %s ESCAPE '\')`, p, p, p))
	}

	query := `
		SELECT ` + stateHistoryColumns + `
		FROM (
			` + strings.Join(arms, "\n\t\t\tUNION ALL\n\t\t\t") + `
		) o CROSS JOIN LATERAL (
			SELECT ` + stateHistoryColumns + ` FROM state_history
			WHERE ` + strings.Join(latConds, " AND ") + `
			ORDER BY occurred_at DESC, id DESC LIMIT 1
		) last
		ORDER BY host_name, service_desc`
	return query, args, false
}

func collectAllowedHostNames(hosts []string, services []domain.ServiceKey) []string {
	if len(hosts) == 0 && len(services) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(hosts))
	out := make([]string, 0, len(hosts))
	add := func(raw string) {
		clean := textenc.SanitizeUTF8(raw)
		if _, dup := seen[clean]; dup {
			return
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	for _, h := range hosts {
		add(h)
	}
	for _, k := range services {
		if k.Description == "" {
			add(k.HostName)
		}
	}
	return out
}

func filterNonEmptyServiceKeys(services []domain.ServiceKey) []domain.ServiceKey {
	if len(services) == 0 {
		return nil
	}
	out := make([]domain.ServiceKey, 0, len(services))
	for _, k := range services {
		if k.Description != "" {
			out = append(out, k)
		}
	}
	return out
}
