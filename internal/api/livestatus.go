// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/store"
)

type lsFilter struct {
	field string
	op    string
	value string
}

type lsQuery struct {
	table   string
	columns []string
	filters []lsFilter
	stats   []lsFilter
	limit   int
	combine string // "and" | "or"
}

type lsResult struct {
	Columns    []string `json:"columns"`
	Rows       [][]any  `json:"rows"`
	Count      int      `json:"count"`
	DurationMs float64  `json:"duration_ms"`
}

func parseLivestatusQuery(raw string) (lsQuery, error) {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var q lsQuery
	q.combine = "and"
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if q.table == "" {
			if !strings.HasPrefix(strings.ToUpper(line), "GET ") {
				return q, fmt.Errorf("expected GET <table>, got %q", line)
			}
			q.table = strings.ToLower(strings.TrimSpace(line[4:]))
			continue
		}
		sep := strings.IndexByte(line, ':')
		if sep < 0 {
			return q, fmt.Errorf("invalid livestatus header %q", line)
		}
		key := strings.ToLower(strings.TrimSpace(line[:sep]))
		val := strings.TrimSpace(line[sep+1:])
		switch key {
		case "columns":
			q.columns = strings.Fields(val)
		case "filter":
			f, err := parseLSFilter(val)
			if err != nil {
				return q, err
			}
			q.filters = append(q.filters, f)
		case "stats":
			f, err := parseLSFilter(val)
			if err != nil {
				return q, err
			}
			q.stats = append(q.stats, f)
		case "limit":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return q, fmt.Errorf("invalid limit %q", val)
			}
			q.limit = n
		case "or":
			q.combine = "or"
		case "and":
			q.combine = "and"
		case "outputformat":
			// JSON is always returned.
		default:
			return q, fmt.Errorf("unsupported livestatus header %q", key)
		}
	}
	if q.table == "" {
		return q, fmt.Errorf("empty livestatus query")
	}
	return q, nil
}

func parseLSFilter(raw string) (lsFilter, error) {
	parts := strings.SplitN(strings.TrimSpace(raw), " ", 3)
	if len(parts) < 2 {
		return lsFilter{}, fmt.Errorf("invalid filter %q: expected <field> <op> <value>", raw)
	}
	val := ""
	if len(parts) == 3 {
		val = parts[2]
	}
	return lsFilter{field: strings.ToLower(parts[0]), op: parts[1], value: val}, nil
}

func ExecuteLivestatus(ctx context.Context, st store.Store, raw string) (lsResult, error) {
	start := time.Now()
	q, err := parseLivestatusQuery(raw)
	if err != nil {
		return lsResult{}, err
	}

	var defaultCols []string
	var records []map[string]any

	switch q.table {
	case "hosts":
		defaultCols = []string{"name", "state", "state_type", "alias", "address", "output", "acknowledged", "in_downtime", "business_impact", "effective_business_impact", "is_problem", "is_impact", "realm"}
		hosts, err := st.ListHosts(ctx, store.HostFilter{})
		if err != nil {
			return lsResult{}, err
		}
		for _, h := range hosts {
			records = append(records, map[string]any{
				"name":                      h.Name,
				"alias":                     h.Alias,
				"address":                   h.Address,
				"realm":                     h.Realm,
				"state":                     int(h.State),
				"state_name":                h.State.String(),
				"state_type":                int(h.StateType),
				"attempt":                   h.Attempt,
				"max_attempts":              h.MaxAttempts,
				"output":                    h.Output,
				"plugin_output":             h.Output,
				"acknowledged":              boolInt(h.Acknowledged),
				"in_downtime":               boolInt(h.InDowntime),
				"flapping":                  boolInt(h.Flapping),
				"business_impact":           int(h.BusinessImpact),
				"effective_business_impact": int(h.EffectiveBusinessImpact),
				"is_problem":                boolInt(h.IsProblem),
				"is_impact":                 boolInt(h.IsImpact),
			})
		}

	case "services":
		defaultCols = []string{"host_name", "description", "state", "state_type", "output", "acknowledged", "in_downtime", "bp_rule", "business_impact", "effective_business_impact", "is_problem", "is_impact", "realm"}
		svcs, err := st.ListServices(ctx, store.ServiceFilter{})
		if err != nil {
			return lsResult{}, err
		}
		for _, s := range svcs {
			records = append(records, map[string]any{
				"host_name":                 s.HostName,
				"description":               s.Description,
				"display_name":              s.DisplayName,
				"realm":                     s.Realm,
				"state":                     int(s.State),
				"state_name":                s.State.String(),
				"state_type":                int(s.StateType),
				"attempt":                   s.Attempt,
				"max_attempts":              s.MaxAttempts,
				"output":                    s.Output,
				"plugin_output":             s.Output,
				"acknowledged":              boolInt(s.Acknowledged),
				"in_downtime":               boolInt(s.InDowntime),
				"flapping":                  boolInt(s.Flapping),
				"bp_rule":                   s.BPRule,
				"business_impact":           int(s.BusinessImpact),
				"effective_business_impact": int(s.EffectiveBusinessImpact),
				"is_problem":                boolInt(s.IsProblem),
				"is_impact":                 boolInt(s.IsImpact),
			})
		}

	case "downtimes":
		defaultCols = []string{"id", "host_name", "service_desc", "author", "comment", "active", "start_time", "end_time"}
		dts, err := st.ListDowntimes(ctx, "", "", false)
		if err != nil {
			return lsResult{}, err
		}
		for _, d := range dts {
			records = append(records, map[string]any{
				"id": d.ID, "host_name": d.HostName, "service_desc": d.ServiceDesc,
				"author": d.Author, "comment": d.Comment, "active": boolInt(d.Active),
				"start_time": d.StartTime, "end_time": d.EndTime,
			})
		}

	case "comments":
		defaultCols = []string{"id", "host_name", "service_desc", "author", "content", "created_at"}
		cs, err := st.ListComments(ctx, "", "")
		if err != nil {
			return lsResult{}, err
		}
		for _, c := range cs {
			records = append(records, map[string]any{
				"id": c.ID, "host_name": c.HostName, "service_desc": c.ServiceDesc,
				"author": c.Author, "content": c.Content, "created_at": c.CreatedAt,
			})
		}

	case "status":
		defaultCols = []string{"total_hosts", "total_services", "root_problems", "impacted_nodes", "daemons_healthy", "daemons_total"}
		ov, err := st.GetOverview(ctx)
		if err != nil {
			return lsResult{}, err
		}
		records = append(records, map[string]any{
			"total_hosts":     ov.TotalHosts,
			"total_services":  ov.TotalServices,
			"root_problems":   ov.RootProblems,
			"impacted_nodes":  ov.ImpactedNodes,
			"daemons_healthy": ov.DaemonsHealthy,
			"daemons_total":   ov.DaemonsTotal,
		})

	default:
		return lsResult{}, fmt.Errorf("unsupported livestatus table %q (supported: hosts, services, downtimes, comments, status)", q.table)
	}

	// Apply filters.
	filtered := make([]map[string]any, 0, len(records))
	for _, rec := range records {
		if matchesAllFilters(rec, q.filters, q.combine) {
			filtered = append(filtered, rec)
		}
	}

	// Stats aggregation mode.
	if len(q.stats) > 0 {
		cols := make([]string, len(q.stats))
		row := make([]any, len(q.stats))
		for i, sf := range q.stats {
			cols[i] = fmt.Sprintf("stats(%s %s %s)", sf.field, sf.op, sf.value)
			cnt := 0
			for _, rec := range filtered {
				if matchLSFilter(rec[sf.field], sf.op, sf.value) {
					cnt++
				}
			}
			row[i] = cnt
		}
		return lsResult{
			Columns:    cols,
			Rows:       [][]any{row},
			Count:      1,
			DurationMs: float64(time.Since(start).Microseconds()) / 1000.0,
		}, nil
	}

	if q.limit > 0 && len(filtered) > q.limit {
		filtered = filtered[:q.limit]
	}

	cols := q.columns
	if len(cols) == 0 {
		cols = defaultCols
	}
	rows := make([][]any, 0, len(filtered))
	for _, rec := range filtered {
		row := make([]any, len(cols))
		for i, c := range cols {
			row[i] = rec[strings.ToLower(c)]
		}
		rows = append(rows, row)
	}

	return lsResult{
		Columns:    cols,
		Rows:       rows,
		Count:      len(rows),
		DurationMs: float64(time.Since(start).Microseconds()) / 1000.0,
	}, nil
}

func matchesAllFilters(rec map[string]any, filters []lsFilter, combine string) bool {
	if len(filters) == 0 {
		return true
	}
	if combine == "or" {
		for _, f := range filters {
			if matchLSFilter(rec[f.field], f.op, f.value) {
				return true
			}
		}
		return false
	}
	for _, f := range filters {
		if !matchLSFilter(rec[f.field], f.op, f.value) {
			return false
		}
	}
	return true
}

func matchLSFilter(actual any, op, want string) bool {
	actStr := fmt.Sprintf("%v", actual)
	if actual == nil {
		actStr = ""
	}
	switch op {
	case "=", "==":
		return strings.EqualFold(actStr, want)
	case "!=":
		return !strings.EqualFold(actStr, want)
	case "~":
		re, err := regexp.Compile("(?i)" + want)
		return err == nil && re.MatchString(actStr)
	case "!~":
		re, err := regexp.Compile("(?i)" + want)
		return err == nil && !re.MatchString(actStr)
	case "<", "<=", ">", ">=":
		af, errA := strconv.ParseFloat(actStr, 64)
		wf, errW := strconv.ParseFloat(want, 64)
		if errA != nil || errW != nil {
			return false
		}
		switch op {
		case "<":
			return af < wf
		case "<=":
			return af <= wf
		case ">":
			return af > wf
		case ">=":
			return af >= wf
		}
	}
	return false
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
