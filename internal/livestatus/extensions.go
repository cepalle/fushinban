// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"math"
	"sort"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

// Optional provider interfaces that QueryStore implementations may satisfy to
// expose configuration tables, dynamic program status, extra logs, and AuthUser
// contact-scoped visibility without breaking existing QueryStore callers.

// ContactsProvider supplies the `contacts` table.
type ContactsProvider interface {
	ListContacts(ctx context.Context) ([]domain.Contact, error)
}

// ContactGroupsProvider supplies the `contactgroups` table.
type ContactGroupsProvider interface {
	ListContactGroups(ctx context.Context) ([]domain.ContactGroup, error)
}

// CommandsProvider supplies the `commands` table.
type CommandsProvider interface {
	ListCommands(ctx context.Context) ([]domain.Command, error)
}

// TimePeriodsProvider supplies the `timeperiods` table.
type TimePeriodsProvider interface {
	ListTimePeriods(ctx context.Context) ([]domain.TimePeriod, error)
}

// StatusProvider overrides runtime toggle flags reported by the `status` table.
type StatusProvider interface {
	ProgramStatus(ctx context.Context) (map[string]any, error)
}

// ContactFilter scopes `hosts`/`services`/`hostgroups`/`servicegroups`/`downtimes`/`comments`/`log`
// to objects visible to an AuthUser contact. Return ok=false when the contact has unrestricted access.
type ContactFilter interface {
	VisibleObjectsForContact(ctx context.Context, contact string) (hosts map[string]bool, services map[domain.ServiceKey]bool, restricted bool, err error)
}

// ObjectContactsProvider supplies per-host/service contacts & contact_groups columns
// when runtime status rows don't embed them.
type ObjectContactsProvider interface {
	HostContacts(ctx context.Context, hostName string) (contacts, contactGroups []string)
	ServiceContacts(ctx context.Context, hostName, desc string) (contacts, contactGroups []string)
}

// LogProvider supplies extra log entries (notifications, downtimes, comments, external commands)
// merged into the `log` table alongside state history.
type LogProvider interface {
	ListExtraLogs(ctx context.Context, limit int) ([]map[string]any, error)
}

// CommandExecutor handles MK-Livestatus `COMMAND [<ts>] <NAME>;<args>` lines.
type CommandExecutor func(ctx context.Context, rawCommandLine string, role string) error

type statsAggSpec struct {
	fn     string // "" (count filter), "sum", "min", "max", "avg"
	column string
	filter filterNode
}

type statsGroupAcc struct {
	counts []int
	sums   []float64
	mins   []float64
	maxs   []float64
	nvals  []int
}

func newStatsGroupAcc(n int) *statsGroupAcc {
	mins := make([]float64, n)
	maxs := make([]float64, n)
	for i := range n {
		mins[i] = math.Inf(1)
		maxs[i] = math.Inf(-1)
	}
	return &statsGroupAcc{
		counts: make([]int, n),
		sums:   make([]float64, n),
		mins:   mins,
		maxs:   maxs,
		nvals:  make([]int, n),
	}
}

func (a *statsGroupAcc) observe(specs []statsAggSpec, rec map[string]any) {
	for i, sp := range specs {
		if sp.fn == "" {
			if sp.filter != nil && sp.filter.match(rec) {
				a.counts[i]++
			}
			continue
		}
		v, ok := numericValue(rec[sp.column])
		if !ok {
			continue
		}
		a.nvals[i]++
		a.sums[i] += v
		if v < a.mins[i] {
			a.mins[i] = v
		}
		if v > a.maxs[i] {
			a.maxs[i] = v
		}
	}
}

func (a *statsGroupAcc) rowValues(specs []statsAggSpec) []any {
	out := make([]any, len(specs))
	for i, sp := range specs {
		switch sp.fn {
		case "":
			out[i] = a.counts[i]
		case "sum":
			out[i] = a.sums[i]
		case "min":
			if a.nvals[i] == 0 {
				out[i] = 0.0
			} else {
				out[i] = a.mins[i]
			}
		case "max":
			if a.nvals[i] == 0 {
				out[i] = 0.0
			} else {
				out[i] = a.maxs[i]
			}
		case "avg":
			if a.nvals[i] == 0 {
				out[i] = 0.0
			} else {
				out[i] = a.sums[i] / float64(a.nvals[i])
			}
		}
	}
	return out
}

func numericValue(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func statsLabel(sp statsAggSpec) string {
	if sp.fn == "" {
		return "stats(" + sp.filter.label() + ")"
	}
	return sp.fn + "(" + sp.column + ")"
}

func parseStatsSpec(raw string) (statsAggSpec, error) {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 2 {
		fn := strings.ToLower(fields[0])
		switch fn {
		case "sum", "min", "max", "avg":
			return statsAggSpec{fn: fn, column: strings.ToLower(fields[1])}, nil
		}
	}
	node, err := parseLeafFilter(raw)
	if err != nil {
		return statsAggSpec{}, err
	}
	return statsAggSpec{filter: node}, nil
}

func queryContactsTable(ctx context.Context, st QueryStore, col *recordCollector) ([]string, error) {
	defaultCols := []string{"name", "alias", "email", "pager", "host_notifications_enabled", "service_notifications_enabled"}
	cp, ok := st.(ContactsProvider)
	if !ok {
		return defaultCols, nil
	}
	contacts, err := cp.ListContacts(ctx)
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(contacts))
	for _, c := range contacts {
		records = append(records, map[string]any{
			"name":                          c.Name,
			"alias":                         c.Alias,
			"email":                         c.Email,
			"pager":                         c.Pager,
			"host_notifications_enabled":    boolInt(c.HostNotificationsEnabled),
			"service_notifications_enabled": boolInt(c.ServiceNotificationsEnabled),
			"host_notification_period":      c.HostNotificationPeriod,
			"service_notification_period":   c.ServiceNotificationPeriod,
			"host_notification_options":     c.HostNotificationOptions,
			"service_notification_options":  c.ServiceNotificationOptions,
			"can_submit_commands":           1,
		})
	}
	return defaultCols, col.collectAll(records, false)
}

func queryContactGroupsTable(ctx context.Context, st QueryStore, col *recordCollector) ([]string, error) {
	defaultCols := []string{"name", "alias", "members"}
	cgp, ok := st.(ContactGroupsProvider)
	if !ok {
		return defaultCols, nil
	}
	groups, err := cgp.ListContactGroups(ctx)
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		records = append(records, map[string]any{
			"name":    g.Name,
			"alias":   g.Alias,
			"members": g.Members,
		})
	}
	return defaultCols, col.collectAll(records, false)
}

func queryCommandsTable(ctx context.Context, st QueryStore, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{"name", "line"}
	cp, ok := st.(CommandsProvider)
	if !ok {
		return defaultCols, nil
	}
	cmds, err := cp.ListCommands(ctx)
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(cmds))
	for _, c := range cmds {
		line := c.CommandLine
		if redactViewer && line != "" {
			line = "[REDACTED]"
		}
		records = append(records, map[string]any{
			"name": c.Name,
			"line": line,
		})
	}
	return defaultCols, col.collectAll(records, false)
}

func queryTimePeriodsTable(ctx context.Context, st QueryStore, col *recordCollector) ([]string, error) {
	defaultCols := []string{"name", "alias", "in"}
	tp, ok := st.(TimePeriodsProvider)
	if !ok {
		return defaultCols, nil
	}
	tps, err := tp.ListTimePeriods(ctx)
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(tps))
	for _, p := range tps {
		records = append(records, map[string]any{
			"name":    p.Name,
			"alias":   p.Alias,
			"in":      1,
			"exclude": p.Exclude,
		})
	}
	return defaultCols, col.collectAll(records, false)
}

func queryHostsByGroupTable(ctx context.Context, st QueryStore, q parsedQuery, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{"name", "state", "output", "hostgroup_name", "hostgroup_alias"}
	hosts, err := st.ListHosts(ctx, store.HostFilter{Limit: maxScanRows + 1, OmitLongOutput: !queryNeedsLongOutput(q)})
	if err != nil {
		return nil, err
	}
	includeCustomVars := queryNeedsCustomVars(q)
	for _, h := range hosts {
		if !col.isHostVisible(h.Name) {
			continue
		}
		for _, g := range h.HostGroups {
			rec := hostRecord(h, includeCustomVars)
			rec["hostgroup_name"] = g
			rec["hostgroup_alias"] = g
			if ocp, ok := st.(ObjectContactsProvider); ok {
				c, cg := ocp.HostContacts(ctx, h.Name)
				rec["contacts"] = c
				rec["contact_groups"] = cg
			}
			if redactViewer {
				redactRecordSecrets(rec)
			}
			stop, sErr := col.append(rec)
			if sErr != nil {
				return nil, sErr
			}
			if stop {
				return defaultCols, nil
			}
		}
	}
	return defaultCols, nil
}

func queryServicesByGroupTable(ctx context.Context, st QueryStore, q parsedQuery, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{"host_name", "description", "state", "output", "servicegroup_name", "servicegroup_alias"}
	svcs, err := st.ListServices(ctx, store.ServiceFilter{Limit: maxScanRows + 1, OmitLongOutput: !queryNeedsLongOutput(q)})
	if err != nil {
		return nil, err
	}
	includeCustomVars := queryNeedsCustomVars(q)
	for _, s := range svcs {
		if !col.isServiceVisible(s.HostName, s.Description) {
			continue
		}
		for _, g := range s.ServiceGroups {
			rec := serviceRecord(s, includeCustomVars)
			rec["servicegroup_name"] = g
			rec["servicegroup_alias"] = g
			if ocp, ok := st.(ObjectContactsProvider); ok {
				c, cg := ocp.ServiceContacts(ctx, s.HostName, s.Description)
				rec["contacts"] = c
				rec["contact_groups"] = cg
			}
			if redactViewer {
				redactRecordSecrets(rec)
			}
			stop, sErr := col.append(rec)
			if sErr != nil {
				return nil, sErr
			}
			if stop {
				return defaultCols, nil
			}
		}
	}
	return defaultCols, nil
}

func queryServicesByHostGroupTable(ctx context.Context, st QueryStore, q parsedQuery, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{"host_name", "description", "state", "output", "hostgroup_name", "hostgroup_alias"}
	hosts, err := st.ListHosts(ctx, store.HostFilter{Limit: maxScanRows + 1, OmitLongOutput: true})
	if err != nil {
		return nil, err
	}
	groupsByHost := make(map[string][]string, len(hosts))
	for _, h := range hosts {
		groupsByHost[h.Name] = h.HostGroups
	}
	svcs, err := st.ListServices(ctx, store.ServiceFilter{Limit: maxScanRows + 1, OmitLongOutput: !queryNeedsLongOutput(q)})
	if err != nil {
		return nil, err
	}
	includeCustomVars := queryNeedsCustomVars(q)
	for _, s := range svcs {
		if !col.isServiceVisible(s.HostName, s.Description) {
			continue
		}
		for _, g := range groupsByHost[s.HostName] {
			rec := serviceRecord(s, includeCustomVars)
			rec["hostgroup_name"] = g
			rec["hostgroup_alias"] = g
			if ocp, ok := st.(ObjectContactsProvider); ok {
				c, cg := ocp.ServiceContacts(ctx, s.HostName, s.Description)
				rec["contacts"] = c
				rec["contact_groups"] = cg
			}
			if redactViewer {
				redactRecordSecrets(rec)
			}
			stop, sErr := col.append(rec)
			if sErr != nil {
				return nil, sErr
			}
			if stop {
				return defaultCols, nil
			}
		}
	}
	return defaultCols, nil
}

func queryColumnsTable(_ context.Context, col *recordCollector) ([]string, error) {
	defaultCols := []string{"table", "name", "description", "type"}
	tables := make([]string, 0, len(validTableColumns))
	for t := range validTableColumns {
		tables = append(tables, t)
	}
	sort.Strings(tables)
	var records []map[string]any
	for _, tbl := range tables {
		schema := validTableColumns[tbl]
		names := make([]string, 0, len(schema))
		for c := range schema {
			names = append(names, c)
		}
		sort.Strings(names)
		for _, c := range names {
			records = append(records, map[string]any{
				"table":       tbl,
				"name":        c,
				"description": tbl + "." + c,
				"type":        "string",
			})
		}
	}
	return defaultCols, col.collectAll(records, false)
}
