// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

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

func stateHistNumericState(objType domain.ObjectType, st string) int {
	switch strings.ToUpper(strings.TrimSpace(st)) {
	case "UP", "OK":
		return 0
	case "DOWN", "WARNING":
		return 1
	case "UNREACHABLE", "CRITICAL":
		return 2
	case "UNKNOWN":
		return 3
	default:
		if objType == domain.ObjectHost {
			return int(domain.HostPending)
		}
		return int(domain.ServicePending)
	}
}

func extractStateHistBounds(filters []filterNode) (from, until *time.Time, hostName, svcDesc string) {
	var check func(n filterNode)
	check = func(n filterNode) {
		switch v := n.(type) {
		case leafFilter:
			switch v.field {
			case "host_name":
				if (v.op == "=" || v.op == "==") && hostName == "" {
					hostName = v.value
				}
			case "service_description":
				if (v.op == "=" || v.op == "==") && svcDesc == "" {
					svcDesc = v.value
				}
			case "time", "from":
				if ts, err := strconv.ParseInt(v.value, 10, 64); err == nil && ts >= 0 {
					t := time.Unix(ts, 0).UTC()
					switch v.op {
					case ">=", ">":
						if from == nil || t.After(*from) {
							from = &t
						}
					case "<=", "<":
						if until == nil || t.Before(*until) {
							until = &t
						}
					}
				}
			case "until":
				if ts, err := strconv.ParseInt(v.value, 10, 64); err == nil && ts >= 0 {
					t := time.Unix(ts, 0).UTC()
					if v.op == "<=" || v.op == "<" {
						if until == nil || t.Before(*until) {
							until = &t
						}
					}
				}
			}
		case compoundFilter:
			if v.op == "and" {
				for _, child := range v.nodes {
					check(child)
				}
			}
		}
	}
	for _, f := range filters {
		check(f)
	}
	return from, until, hostName, svcDesc
}

func queryStateHistTable(ctx context.Context, st QueryStore, q parsedQuery, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{"host_name", "service_description", "time", "state", "state_type", "duration", "duration_part", "log_output", "from", "until"}
	hs, ok := st.(store.HistoryStore)
	if !ok {
		return defaultCols, nil
	}
	winFrom, winUntil, hostName, svcDesc := extractStateHistBounds(q.filters)
	entries, err := hs.ListStateHistory(ctx, store.HistoryFilter{
		HostName:    hostName,
		ServiceDesc: svcDesc,
		From:        winFrom,
		To:          winUntil,
		Limit:       col.maxLogRows,
	})
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return defaultCols, nil
	}

	type objKey struct {
		host string
		svc  string
	}
	grouped := make(map[objKey][]domain.StateHistoryEntry)
	var keys []objKey
	var minT, maxT time.Time
	for _, e := range entries {
		if e.ObjectType == domain.ObjectService {
			if !col.isServiceVisible(e.HostName, e.ServiceDesc) {
				continue
			}
		} else if !col.isHostVisible(e.HostName) {
			continue
		}
		k := objKey{host: e.HostName, svc: e.ServiceDesc}
		if _, exists := grouped[k]; !exists {
			keys = append(keys, k)
		}
		grouped[k] = append(grouped[k], e)
		if minT.IsZero() || e.OccurredAt.Before(minT) {
			minT = e.OccurredAt
		}
		if maxT.IsZero() || e.OccurredAt.After(maxT) {
			maxT = e.OccurredAt
		}
	}
	if len(keys) == 0 {
		return defaultCols, nil
	}

	startBound := minT
	if winFrom != nil && !winFrom.IsZero() {
		startBound = *winFrom
	}
	endBound := maxT
	if winUntil != nil && !winUntil.IsZero() {
		endBound = *winUntil
	} else if now := time.Now().UTC(); now.After(endBound) {
		endBound = now
	}
	totalWindow := endBound.Sub(startBound).Seconds()
	if totalWindow < 0 {
		totalWindow = 0
	}

	sort.Slice(keys, func(i, j int) bool {
		if keys[i].host != keys[j].host {
			return keys[i].host < keys[j].host
		}
		return keys[i].svc < keys[j].svc
	})

	var records []map[string]any
	for _, k := range keys {
		list := grouped[k]
		sort.Slice(list, func(i, j int) bool {
			if list[i].OccurredAt.Equal(list[j].OccurredAt) {
				return list[i].ID < list[j].ID
			}
			return list[i].OccurredAt.Before(list[j].OccurredAt)
		})
		for i, e := range list {
			segFrom := e.OccurredAt
			if segFrom.Before(startBound) {
				segFrom = startBound
			}
			segUntil := endBound
			if i+1 < len(list) {
				segUntil = list[i+1].OccurredAt
			}
			if segUntil.After(endBound) {
				segUntil = endBound
			}
			dur := segUntil.Sub(segFrom).Seconds()
			if dur < 0 {
				dur = 0
			}
			part := 0.0
			if totalWindow > 0 {
				part = dur / totalWindow
			}
			out := e.Output
			if redactViewer && out != "" {
				out = "[REDACTED]"
			}
			stType := 1
			if e.StateType == domain.StateSoft {
				stType = 0
			}
			records = append(records, map[string]any{
				"host_name":           e.HostName,
				"service_description": e.ServiceDesc,
				"time":                e.OccurredAt.Unix(),
				"state":               stateHistNumericState(e.ObjectType, e.State),
				"state_type":          stType,
				"duration":            int64(dur),
				"duration_part":       part,
				"log_output":          out,
				"from":                segFrom.Unix(),
				"until":               segUntil.Unix(),
			})
		}
	}
	return defaultCols, col.collectAll(records, false)
}

func waitForLivestatusCondition(ctx context.Context, st QueryStore, q parsedQuery, col *recordCollector, redactViewer bool) error {
	if !q.hasWait || len(q.waitConditions) == 0 {
		return nil
	}
	cond := compoundFilter{op: "and", nodes: q.waitConditions}
	hostName, svcDesc, hasSvc := strings.Cut(q.waitObject, ";")
	hostName = strings.TrimSpace(hostName)
	svcDesc = strings.TrimSpace(svcDesc)
	if hostName == "" {
		return nil
	}
	check := func() (bool, error) {
		if hasSvc && svcDesc != "" {
			if !col.isServiceVisible(hostName, svcDesc) {
				return true, nil // do not leak existence/timing of hidden objects
			}
			s, err := st.GetService(ctx, hostName, svcDesc)
			if err != nil {
				return false, err
			}
			if s == nil {
				return false, nil
			}
			rec := serviceRecord(*s, false)
			if redactViewer {
				redactRecordSecrets(rec)
			}
			return cond.match(rec), nil
		}
		if !col.isHostVisible(hostName) {
			return true, nil
		}
		h, err := st.GetHost(ctx, hostName)
		if err != nil {
			return false, err
		}
		if h == nil {
			return false, nil
		}
		rec := hostRecord(*h, false)
		if redactViewer {
			redactRecordSecrets(rec)
		}
		return cond.match(rec), nil
	}

	if matched, err := check(); err != nil || matched {
		return err
	}
	timeout := defaultWaitTimeout
	if q.hasWaitTimeout {
		timeout = q.waitTimeout
	}
	if timeout <= 0 {
		return nil
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		case <-ticker.C:
			if matched, err := check(); err != nil || matched {
				return err
			}
		}
	}
}

func writePythonLiteral(lb *limitedBuffer, v any) error {
	switch x := v.(type) {
	case nil:
		_, err := lb.WriteString("None")
		return err
	case bool:
		if x {
			_, err := lb.WriteString("True")
			return err
		}
		_, err := lb.WriteString("False")
		return err
	case int:
		_, err := lb.WriteString(strconv.Itoa(x))
		return err
	case int64:
		_, err := lb.WriteString(strconv.FormatInt(x, 10))
		return err
	case uint64:
		_, err := lb.WriteString(strconv.FormatUint(x, 10))
		return err
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			_, err := lb.WriteString("None")
			return err
		}
		_, err := lb.WriteString(strconv.FormatFloat(x, 'g', -1, 64))
		return err
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			_, err := lb.WriteString("None")
			return err
		}
		_, err := lb.WriteString(strconv.FormatFloat(f, 'g', -1, 32))
		return err
	case string:
		return writePythonString(lb, x)
	case []string:
		if err := lb.WriteByte('['); err != nil {
			return err
		}
		for i, item := range x {
			if i > 0 {
				if _, err := lb.WriteString(", "); err != nil {
					return err
				}
			}
			if err := writePythonString(lb, item); err != nil {
				return err
			}
		}
		return lb.WriteByte(']')
	case []int:
		if err := lb.WriteByte('['); err != nil {
			return err
		}
		for i, item := range x {
			if i > 0 {
				if _, err := lb.WriteString(", "); err != nil {
					return err
				}
			}
			if _, err := lb.WriteString(strconv.Itoa(item)); err != nil {
				return err
			}
		}
		return lb.WriteByte(']')
	case []any:
		if err := lb.WriteByte('['); err != nil {
			return err
		}
		for i, item := range x {
			if i > 0 {
				if _, err := lb.WriteString(", "); err != nil {
					return err
				}
			}
			if err := writePythonLiteral(lb, item); err != nil {
				return err
			}
		}
		return lb.WriteByte(']')
	case map[string]string:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if err := lb.WriteByte('{'); err != nil {
			return err
		}
		for i, k := range keys {
			if i > 0 {
				if _, err := lb.WriteString(", "); err != nil {
					return err
				}
			}
			if err := writePythonString(lb, k); err != nil {
				return err
			}
			if _, err := lb.WriteString(": "); err != nil {
				return err
			}
			if err := writePythonString(lb, x[k]); err != nil {
				return err
			}
		}
		return lb.WriteByte('}')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if err := lb.WriteByte('{'); err != nil {
			return err
		}
		for i, k := range keys {
			if i > 0 {
				if _, err := lb.WriteString(", "); err != nil {
					return err
				}
			}
			if err := writePythonString(lb, k); err != nil {
				return err
			}
			if _, err := lb.WriteString(": "); err != nil {
				return err
			}
			if err := writePythonLiteral(lb, x[k]); err != nil {
				return err
			}
		}
		return lb.WriteByte('}')
	default:
		return writePythonString(lb, fmt.Sprint(v))
	}
}

func writePythonString(lb *limitedBuffer, s string) error {
	if err := lb.WriteByte('\''); err != nil {
		return err
	}
	for _, r := range s {
		var err error
		switch r {
		case '\\':
			_, err = lb.WriteString(`\\`)
		case '\'':
			_, err = lb.WriteString(`\'`)
		case '\n':
			_, err = lb.WriteString(`\n`)
		case '\r':
			_, err = lb.WriteString(`\r`)
		case '\t':
			_, err = lb.WriteString(`\t`)
		default:
			if r >= 0 && r < 0x20 {
				_, err = lb.WriteString(fmt.Sprintf(`\x%02x`, r))
			} else {
				_, err = lb.WriteString(string(r))
			}
		}
		if err != nil {
			return err
		}
	}
	return lb.WriteByte('\'')
}
