// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

const (
	// maxFilterRegexLen bounds user-supplied regex patterns to prevent CPU/memory abuse.
	maxFilterRegexLen = 512
	// maxQueryFilters caps total filter/stats clauses in a single query.
	maxQueryFilters = 128
	// maxScanRows caps total rows scanned per query to bound memory/CPU use.
	maxScanRows = 100_000
)

// ExecuteOptions configures per-caller execution policies (such as role-based redaction).
type ExecuteOptions struct {
	Role string
}

// QueryStore defines the narrow store sub-interfaces required by Livestatus.
// store.Store satisfies QueryStore automatically.
type QueryStore interface {
	store.StateStore
	store.OperationStore
	store.DaemonStore
}

var _ QueryStore = (store.Store)(nil)

// validTableColumns enumerates the exact schema of every supported Livestatus table.
var validTableColumns = map[string]map[string]bool{
	"hosts": {
		"name": true, "host_name": true, "alias": true, "display_name": true,
		"address": true, "realm": true, "groups": true, "host_groups": true,
		"parents": true, "state": true, "state_name": true, "state_type": true,
		"attempt": true, "current_attempt": true, "max_attempts": true, "max_check_attempts": true,
		"output": true, "plugin_output": true, "long_plugin_output": true, "perf_data": true,
		"latency": true, "execution_time": true, "last_check": true, "next_check": true,
		"last_state_change": true, "last_hard_state_change": true, "last_hard_state": true,
		"acknowledged": true, "in_downtime": true, "scheduled_downtime_depth": true,
		"flapping": true, "is_flapping": true, "active_checks_enabled": true,
		"passive_checks_enabled": true, "notifications_enabled": true, "check_command": true,
		"event_handler": true, "event_handler_enabled": true, "active_modulations": true,
		"business_impact": true, "effective_business_impact": true, "is_problem": true,
		"is_impact": true, "source_problems": true, "impacts": true, "scheduler_name": true,
	},
	"services": {
		"host_name": true, "description": true, "service_description": true, "display_name": true,
		"realm": true, "groups": true, "service_groups": true, "state": true, "state_name": true,
		"state_type": true, "attempt": true, "current_attempt": true, "max_attempts": true,
		"max_check_attempts": true, "output": true, "plugin_output": true, "long_plugin_output": true,
		"perf_data": true, "latency": true, "execution_time": true, "last_check": true,
		"next_check": true, "last_state_change": true, "last_hard_state_change": true,
		"last_hard_state": true, "acknowledged": true, "in_downtime": true,
		"scheduled_downtime_depth": true, "flapping": true, "is_flapping": true,
		"active_checks_enabled": true, "passive_checks_enabled": true, "notifications_enabled": true,
		"bp_rule": true, "bp_explanation": true, "check_command": true, "event_handler": true,
		"event_handler_enabled": true, "active_modulations": true, "business_impact": true,
		"effective_business_impact": true, "is_problem": true, "is_impact": true,
		"source_problems": true, "impacts": true, "scheduler_name": true,
	},
	"hostgroups": {
		"name": true, "alias": true, "members": true, "num_hosts": true,
		"num_hosts_up": true, "num_hosts_down": true, "num_hosts_unreach": true,
		"num_hosts_pending": true, "worst_host_state": true, "num_services": true,
		"num_services_ok": true, "num_services_warn": true, "num_services_crit": true,
		"num_services_unknown": true, "num_services_pending": true,
	},
	"servicegroups": {
		"name": true, "alias": true, "members": true, "num_services": true,
		"num_services_ok": true, "num_services_warn": true, "num_services_crit": true,
		"num_services_unknown": true, "num_services_pending": true, "worst_service_state": true,
	},
	"downtimes": {
		"id": true, "object_type": true, "is_service": true, "host_name": true,
		"service_desc": true, "service_description": true, "author": true, "comment": true,
		"active": true, "cancelled": true, "start_time": true, "end_time": true,
		"entry_time": true, "created_at": true,
	},
	"comments": {
		"id": true, "object_type": true, "is_service": true, "host_name": true,
		"service_desc": true, "service_description": true, "author": true, "content": true,
		"comment": true, "persistent": true, "entry_time": true, "created_at": true,
	},
	"status": {
		"total_hosts": true, "num_hosts": true, "total_services": true, "num_services": true,
		"root_problems": true, "impacted_nodes": true, "unhandled_problems": true,
		"bp_rule_services": true, "daemons_healthy": true, "daemons_total": true,
		"livestatus_version": true, "program_version": true,
	},
	"daemons": {
		"name": true, "role": true, "realm": true, "address": true, "port": true,
		"spare": true, "active": true, "healthy": true, "config_hash": true,
		"version": true, "last_heartbeat": true, "started_at": true, "checks_scheduled": true,
		"checks_executed": true, "checks_in_flight": true, "host_count": true,
		"service_count": true, "errors": true,
	},
}

// QueryError marks a client-side Livestatus query error (typically HTTP/LQL 400).
type QueryError struct {
	Code    int
	Message string
}

func (e *QueryError) Error() string {
	return e.Message
}

// StatusCode returns the MK-Livestatus numeric status code for err.
func StatusCode(err error) int {
	if err == nil {
		return http.StatusOK
	}
	var qe *QueryError
	if errors.As(err, &qe) && qe.Code > 0 {
		return qe.Code
	}
	return http.StatusInternalServerError
}

func badQuery(format string, args ...any) error {
	return &QueryError{Code: http.StatusBadRequest, Message: fmt.Sprintf(format, args...)}
}

// Result holds the structured result of a Livestatus query along with parsed wire options.
type Result struct {
	Columns        []string `json:"columns"`
	Rows           [][]any  `json:"rows"`
	Count          int      `json:"count"`
	DurationMs     float64  `json:"duration_ms"`
	StatusCode     int      `json:"-"`
	OutputFormat   string   `json:"-"`
	ResponseHeader string   `json:"-"`
	Fixed16        bool     `json:"-"`
	KeepAlive      bool     `json:"-"`
	ColumnHeaders  bool     `json:"-"`
}

type filterNode interface {
	match(rec map[string]any) bool
	label() string
}

type leafFilter struct {
	field string
	op    string
	value string
	re    *regexp.Regexp
}

func (f leafFilter) match(rec map[string]any) bool {
	return matchValue(rec[f.field], f.op, f.value, f.re)
}

func (f leafFilter) label() string {
	return fmt.Sprintf("%s %s %s", f.field, f.op, f.value)
}

type compoundFilter struct {
	op    string // "and" | "or"
	nodes []filterNode
}

func (c compoundFilter) match(rec map[string]any) bool {
	if len(c.nodes) == 0 {
		return true
	}
	if c.op == "or" {
		for _, n := range c.nodes {
			if n.match(rec) {
				return true
			}
		}
		return false
	}
	for _, n := range c.nodes {
		if !n.match(rec) {
			return false
		}
	}
	return true
}

func (c compoundFilter) label() string {
	parts := make([]string, len(c.nodes))
	for i, n := range c.nodes {
		parts[i] = n.label()
	}
	return "(" + strings.Join(parts, " "+strings.ToUpper(c.op)+" ") + ")"
}

type parsedQuery struct {
	table          string
	columns        []string
	filters        []filterNode
	stats          []filterNode
	limit          int
	outputFormat   string
	responseHeader string
	fixed16        bool
	keepAlive      bool
	columnHeaders  bool
}

func parseQuery(raw string) (parsedQuery, error) {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	q := parsedQuery{
		outputFormat:   "json",
		responseHeader: "off",
	}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if q.table == "" {
			if len(line) < 4 || !strings.EqualFold(line[:4], "GET ") {
				return q, badQuery("expected GET <table>, got %q", line)
			}
			tbl := strings.ToLower(strings.TrimSpace(line[4:]))
			if tbl == "" || strings.ContainsAny(tbl, " \t") {
				return q, badQuery("invalid GET table %q", line)
			}
			q.table = tbl
			continue
		}
		sep := strings.IndexByte(line, ':')
		if sep < 0 {
			return q, badQuery("invalid livestatus header %q", line)
		}
		key := strings.ToLower(strings.TrimSpace(line[:sep]))
		val := strings.TrimSpace(line[sep+1:])

		switch key {
		case "columns":
			cols := strings.Fields(val)
			if len(cols) == 0 {
				return q, badQuery("empty Columns header")
			}
			q.columns = cols

		case "filter":
			if len(q.filters) >= maxQueryFilters {
				return q, badQuery("too many Filter clauses (max %d)", maxQueryFilters)
			}
			node, err := parseLeafFilter(val)
			if err != nil {
				return q, err
			}
			q.filters = append(q.filters, node)

		case "and", "or":
			var err error
			q.filters, err = combineFilterStack(q.filters, key, val)
			if err != nil {
				return q, err
			}

		case "stats":
			if len(q.stats) >= maxQueryFilters {
				return q, badQuery("too many Stats clauses (max %d)", maxQueryFilters)
			}
			node, err := parseLeafFilter(val)
			if err != nil {
				return q, err
			}
			q.stats = append(q.stats, node)

		case "statsand":
			var err error
			q.stats, err = combineFilterStack(q.stats, "and", val)
			if err != nil {
				return q, err
			}

		case "statsor":
			var err error
			q.stats, err = combineFilterStack(q.stats, "or", val)
			if err != nil {
				return q, err
			}

		case "limit":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return q, badQuery("invalid limit %q", val)
			}
			q.limit = n

		case "outputformat":
			fmtVal := strings.ToLower(val)
			switch fmtVal {
			case "json", "csv":
				q.outputFormat = fmtVal
			default:
				return q, badQuery("unsupported OutputFormat %q (supported: json, csv)", val)
			}

		case "responseheader":
			hdrVal := strings.ToLower(val)
			switch hdrVal {
			case "fixed16":
				q.responseHeader = "fixed16"
				q.fixed16 = true
			case "off":
				q.responseHeader = "off"
				q.fixed16 = false
			default:
				return q, badQuery("unsupported ResponseHeader %q (supported: fixed16, off)", val)
			}

		case "keepalive":
			kaVal := strings.ToLower(val)
			switch kaVal {
			case "on":
				q.keepAlive = true
			case "off":
				q.keepAlive = false
			default:
				return q, badQuery("unsupported KeepAlive %q (supported: on, off)", val)
			}

		case "columnheaders":
			chVal := strings.ToLower(val)
			switch chVal {
			case "on":
				q.columnHeaders = true
			case "off":
				q.columnHeaders = false
			default:
				return q, badQuery("unsupported ColumnHeaders %q (supported: on, off)", val)
			}

		default:
			return q, badQuery("unsupported livestatus header %q", key)
		}
	}
	if q.table == "" {
		return q, badQuery("empty livestatus query")
	}
	return q, nil
}

func parseLeafFilter(raw string) (leafFilter, error) {
	parts := strings.SplitN(strings.TrimSpace(raw), " ", 3)
	if len(parts) < 2 {
		return leafFilter{}, badQuery("invalid filter %q: expected <field> <op> <value>", raw)
	}
	field := strings.ToLower(strings.TrimSpace(parts[0]))
	op := strings.TrimSpace(parts[1])
	val := ""
	if len(parts) == 3 {
		val = strings.TrimSpace(parts[2])
	}
	switch op {
	case "=", "==", "!=", "<", "<=", ">", ">=":
		return leafFilter{field: field, op: op, value: val}, nil
	case "~", "!~":
		if len(val) > maxFilterRegexLen {
			return leafFilter{}, badQuery("filter regex exceeds maximum length of %d characters", maxFilterRegexLen)
		}
		re, err := regexp.Compile("(?i)" + val)
		if err != nil {
			return leafFilter{}, badQuery("invalid filter regex %q: %v", val, err)
		}
		return leafFilter{field: field, op: op, value: val, re: re}, nil
	default:
		return leafFilter{}, badQuery("unsupported filter operator %q", op)
	}
}

func combineFilterStack(stack []filterNode, op, rawCount string) ([]filterNode, error) {
	if len(stack) == 0 {
		if rawCount == "" {
			return stack, nil
		}
		return nil, badQuery("%s: %s exceeds available filters (0)", strings.ToUpper(op), rawCount)
	}
	n := len(stack)
	if rawCount != "" {
		parsed, err := strconv.Atoi(rawCount)
		if err != nil || parsed <= 0 {
			return nil, badQuery("invalid %s count %q", strings.ToUpper(op), rawCount)
		}
		if parsed > len(stack) {
			return nil, badQuery("%s: %d exceeds available filters (%d)", strings.ToUpper(op), parsed, len(stack))
		}
		n = parsed
	}
	split := len(stack) - n
	group := make([]filterNode, n)
	copy(group, stack[split:])
	return append(stack[:split], compoundFilter{op: op, nodes: group}), nil
}

// Execute evaluates a MK-Livestatus query against st and returns a structured Result.
func Execute(ctx context.Context, st QueryStore, raw string) (Result, error) {
	return ExecuteWithOptions(ctx, st, raw, ExecuteOptions{})
}

// ExecuteWithOptions evaluates a MK-Livestatus query with optional caller-role redaction.
func ExecuteWithOptions(ctx context.Context, st QueryStore, raw string, opts ExecuteOptions) (Result, error) {
	start := time.Now()
	q, err := parseQuery(raw)
	if err != nil {
		return Result{}, err
	}
	if st == nil {
		return Result{}, errors.New("livestatus store is nil")
	}

	schema, ok := validTableColumns[q.table]
	if !ok {
		return Result{}, badQuery("unsupported livestatus table %q (supported: hosts, services, hostgroups, servicegroups, downtimes, comments, status, daemons)", q.table)
	}
	for _, col := range q.columns {
		if !schema[strings.ToLower(col)] {
			return Result{}, badQuery("unknown column %q for table %q", col, q.table)
		}
	}

	redactViewer := strings.EqualFold(strings.TrimSpace(opts.Role), "viewer")
	rootFilter := compoundFilter{op: "and", nodes: q.filters}
	earlyLimit := 0
	if len(q.stats) == 0 && q.limit > 0 {
		earlyLimit = q.limit
	}

	var defaultCols []string
	var filtered []map[string]any

	scanned := 0
	appendMatched := func(rec map[string]any) (stop bool, scanErr error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		scanned++
		if scanned > maxScanRows {
			return false, &QueryError{Code: http.StatusRequestEntityTooLarge, Message: fmt.Sprintf("livestatus query exceeded max scan limit of %d rows", maxScanRows)}
		}
		if !rootFilter.match(rec) {
			return false, nil
		}
		filtered = append(filtered, rec)
		return earlyLimit > 0 && len(filtered) >= earlyLimit, nil
	}

	switch q.table {
	case "hosts":
		defaultCols = []string{
			"name", "state", "state_type", "alias", "address", "output",
			"acknowledged", "in_downtime", "business_impact", "effective_business_impact",
			"is_problem", "is_impact", "realm",
		}
		hf, exactPushdown := pushdownHostFilter(q.filters)
		if earlyLimit > 0 && exactPushdown {
			hf.Limit = earlyLimit
		}
		hosts, err := st.ListHosts(ctx, hf)
		if err != nil {
			return Result{}, err
		}
		capHint := len(hosts)
		if earlyLimit > 0 && earlyLimit < capHint {
			capHint = earlyLimit
		}
		filtered = make([]map[string]any, 0, capHint)
		for _, h := range hosts {
			rec := hostRecord(h)
			if redactViewer {
				redactRecordSecrets(rec)
			}
			stop, scanErr := appendMatched(rec)
			if scanErr != nil {
				return Result{}, scanErr
			}
			if stop {
				break
			}
		}

	case "services":
		defaultCols = []string{
			"host_name", "description", "state", "state_type", "output",
			"acknowledged", "in_downtime", "bp_rule", "business_impact",
			"effective_business_impact", "is_problem", "is_impact", "realm",
		}
		sf, exactPushdown := pushdownServiceFilter(q.filters)
		if earlyLimit > 0 && exactPushdown {
			sf.Limit = earlyLimit
		}
		svcs, err := st.ListServices(ctx, sf)
		if err != nil {
			return Result{}, err
		}
		capHint := len(svcs)
		if earlyLimit > 0 && earlyLimit < capHint {
			capHint = earlyLimit
		}
		filtered = make([]map[string]any, 0, capHint)
		for _, svc := range svcs {
			rec := serviceRecord(svc)
			if redactViewer {
				redactRecordSecrets(rec)
			}
			stop, scanErr := appendMatched(rec)
			if scanErr != nil {
				return Result{}, scanErr
			}
			if stop {
				break
			}
		}

	case "hostgroups":
		defaultCols = []string{
			"name", "alias", "members", "num_hosts",
			"num_hosts_up", "num_hosts_down", "num_hosts_unreach", "num_hosts_pending",
			"worst_host_state",
		}
		hosts, err := st.ListHosts(ctx, store.HostFilter{})
		if err != nil {
			return Result{}, err
		}
		var svcs []domain.ServiceStatus
		if hostgroupNeedsServices(q) {
			svcs, err = st.ListServices(ctx, store.ServiceFilter{})
			if err != nil {
				return Result{}, err
			}
		}
		all := buildHostGroupRecords(hosts, svcs)
		filtered = make([]map[string]any, 0, len(all))
		for _, rec := range all {
			stop, scanErr := appendMatched(rec)
			if scanErr != nil {
				return Result{}, scanErr
			}
			if stop {
				break
			}
		}

	case "servicegroups":
		defaultCols = []string{
			"name", "alias", "members", "num_services",
			"num_services_ok", "num_services_warn", "num_services_crit",
			"num_services_unknown", "num_services_pending", "worst_service_state",
		}
		svcs, err := st.ListServices(ctx, store.ServiceFilter{})
		if err != nil {
			return Result{}, err
		}
		all := buildServiceGroupRecords(svcs)
		filtered = make([]map[string]any, 0, len(all))
		for _, rec := range all {
			stop, scanErr := appendMatched(rec)
			if scanErr != nil {
				return Result{}, scanErr
			}
			if stop {
				break
			}
		}

	case "downtimes":
		defaultCols = []string{
			"id", "host_name", "service_desc", "author", "comment",
			"active", "cancelled", "start_time", "end_time",
		}
		dts, err := st.ListDowntimes(ctx, "", "", false)
		if err != nil {
			return Result{}, err
		}
		filtered = make([]map[string]any, 0, len(dts))
		for _, d := range dts {
			rec := map[string]any{
				"id":                  d.ID,
				"object_type":         string(d.ObjectType),
				"is_service":          boolInt(d.ObjectType == domain.ObjectService),
				"host_name":           d.HostName,
				"service_desc":        d.ServiceDesc,
				"service_description": d.ServiceDesc,
				"author":              d.Author,
				"comment":             d.Comment,
				"active":              boolInt(d.Active),
				"cancelled":           boolInt(d.Cancelled),
				"start_time":          d.StartTime,
				"end_time":            d.EndTime,
				"entry_time":          d.CreatedAt,
				"created_at":          d.CreatedAt,
			}
			stop, scanErr := appendMatched(rec)
			if scanErr != nil {
				return Result{}, scanErr
			}
			if stop {
				break
			}
		}

	case "comments":
		defaultCols = []string{"id", "host_name", "service_desc", "author", "content", "persistent", "created_at"}
		cs, err := st.ListComments(ctx, "", "")
		if err != nil {
			return Result{}, err
		}
		filtered = make([]map[string]any, 0, len(cs))
		for _, c := range cs {
			rec := map[string]any{
				"id":                  c.ID,
				"object_type":         string(c.ObjectType),
				"is_service":          boolInt(c.ObjectType == domain.ObjectService),
				"host_name":           c.HostName,
				"service_desc":        c.ServiceDesc,
				"service_description": c.ServiceDesc,
				"author":              c.Author,
				"content":             c.Content,
				"comment":             c.Content,
				"persistent":          boolInt(c.Persistent),
				"entry_time":          c.CreatedAt,
				"created_at":          c.CreatedAt,
			}
			stop, scanErr := appendMatched(rec)
			if scanErr != nil {
				return Result{}, scanErr
			}
			if stop {
				break
			}
		}

	case "status":
		defaultCols = []string{
			"total_hosts", "total_services", "root_problems", "impacted_nodes",
			"unhandled_problems", "bp_rule_services", "daemons_healthy", "daemons_total",
		}
		ov, err := st.GetOverview(ctx)
		if err != nil {
			return Result{}, err
		}
		rec := map[string]any{
			"total_hosts":        ov.TotalHosts,
			"num_hosts":          ov.TotalHosts,
			"total_services":     ov.TotalServices,
			"num_services":       ov.TotalServices,
			"root_problems":      ov.RootProblems,
			"impacted_nodes":     ov.ImpactedNodes,
			"unhandled_problems": ov.UnhandledProblems,
			"bp_rule_services":   ov.BPRuleServices,
			"daemons_healthy":    ov.DaemonsHealthy,
			"daemons_total":      ov.DaemonsTotal,
			"livestatus_version": "shinken-go-2.0",
			"program_version":    "shinken-go-2.0",
		}
		if _, scanErr := appendMatched(rec); scanErr != nil {
			return Result{}, scanErr
		}

	case "daemons":
		defaultCols = []string{
			"name", "role", "realm", "address", "port", "spare", "active", "healthy",
			"config_hash", "version", "last_heartbeat", "started_at",
		}
		daemons, err := st.ListDaemons(ctx)
		if err != nil {
			return Result{}, err
		}
		filtered = make([]map[string]any, 0, len(daemons))
		for _, d := range daemons {
			rec := map[string]any{
				"name":             d.Name,
				"role":             string(d.Role),
				"realm":            d.Realm,
				"address":          d.Address,
				"port":             d.Port,
				"spare":            boolInt(d.Spare),
				"active":           boolInt(d.Active),
				"healthy":          boolInt(d.Healthy),
				"config_hash":      d.ConfigHash,
				"version":          d.Version,
				"last_heartbeat":   d.LastHeartbeat,
				"started_at":       d.StartedAt,
				"checks_scheduled": d.Stats.ChecksScheduled,
				"checks_executed":  d.Stats.ChecksExecuted,
				"checks_in_flight": d.Stats.ChecksInFlight,
				"host_count":       d.Stats.HostCount,
				"service_count":    d.Stats.ServiceCount,
				"errors":           d.Stats.Errors,
			}
			stop, scanErr := appendMatched(rec)
			if scanErr != nil {
				return Result{}, scanErr
			}
			if stop {
				break
			}
		}
	}

	baseRes := Result{
		StatusCode:     http.StatusOK,
		OutputFormat:   q.outputFormat,
		ResponseHeader: q.responseHeader,
		Fixed16:        q.fixed16,
		KeepAlive:      q.keepAlive,
		ColumnHeaders:  q.columnHeaders,
	}

	// Single-pass Stats aggregation mode (better cache locality over large filtered sets).
	if len(q.stats) > 0 {
		cols := make([]string, len(q.stats))
		counts := make([]int, len(q.stats))
		for i, sf := range q.stats {
			cols[i] = fmt.Sprintf("stats(%s)", sf.label())
		}
		for _, rec := range filtered {
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
			for i, sf := range q.stats {
				if sf.match(rec) {
					counts[i]++
				}
			}
		}
		row := make([]any, len(q.stats))
		for i, c := range counts {
			row[i] = c
		}
		baseRes.Columns = cols
		baseRes.Rows = [][]any{row}
		baseRes.Count = 1
		baseRes.DurationMs = float64(time.Since(start).Microseconds()) / 1000.0
		return baseRes, nil
	}

	cols := q.columns
	if len(cols) == 0 {
		cols = defaultCols
	}
	// Pre-lowercase requested columns once outside the row projection loop (O(K) vs O(N*K)).
	lowerCols := make([]string, len(cols))
	for i, c := range cols {
		lowerCols[i] = strings.ToLower(c)
	}
	rows := make([][]any, 0, len(filtered))
	for _, rec := range filtered {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		row := make([]any, len(lowerCols))
		for i, lc := range lowerCols {
			row[i] = rec[lc]
		}
		rows = append(rows, row)
	}

	baseRes.Columns = cols
	baseRes.Rows = rows
	baseRes.Count = len(rows)
	baseRes.DurationMs = float64(time.Since(start).Microseconds()) / 1000.0
	return baseRes, nil
}

// FormatResponse serializes a Result as JSON or CSV, optionally prepending the
// exact 16-byte Nagios/MK-Livestatus fixed16 header: fmt.Sprintf("%3d %11d\n", statusCode, len(body)).
func FormatResponse(res Result, format string, fixed16 bool) []byte {
	statusCode := res.StatusCode
	if statusCode == 0 {
		statusCode = http.StatusOK
	}
	fmtName := strings.ToLower(strings.TrimSpace(format))
	if fmtName == "" {
		fmtName = strings.ToLower(strings.TrimSpace(res.OutputFormat))
	}
	if fmtName == "" {
		fmtName = "json"
	}

	var body []byte
	switch fmtName {
	case "csv":
		var buf bytes.Buffer
		w := csv.NewWriter(&buf)
		if res.ColumnHeaders && len(res.Columns) > 0 {
			if err := w.Write(res.Columns); err != nil {
				return FormatError(http.StatusInternalServerError, err.Error(), fixed16)
			}
		}
		for _, row := range res.Rows {
			rec := make([]string, len(row))
			for i, cell := range row {
				rec[i] = formatCSVCell(cell)
			}
			if err := w.Write(rec); err != nil {
				return FormatError(http.StatusInternalServerError, err.Error(), fixed16)
			}
		}
		w.Flush()
		if err := w.Error(); err != nil {
			return FormatError(http.StatusInternalServerError, err.Error(), fixed16)
		}
		body = buf.Bytes()

	default:
		var payload [][]any
		if res.ColumnHeaders && len(res.Columns) > 0 {
			headerRow := make([]any, len(res.Columns))
			for i, col := range res.Columns {
				headerRow[i] = col
			}
			payload = make([][]any, 0, len(res.Rows)+1)
			payload = append(payload, headerRow)
			payload = append(payload, res.Rows...)
		} else if res.Rows == nil {
			payload = [][]any{}
		} else {
			payload = res.Rows
		}
		b, err := json.Marshal(payload)
		if err != nil {
			return FormatError(http.StatusInternalServerError, err.Error(), fixed16)
		}
		body = append(b, '\n')
	}

	return wrapFixed16(statusCode, body, fixed16)
}

// FormatError formats an error message with an optional 16-byte fixed16 status header.
func FormatError(statusCode int, msg string, fixed16 bool) []byte {
	if statusCode == 0 {
		statusCode = http.StatusInternalServerError
	}
	body := []byte(strings.TrimRight(msg, "\r\n") + "\n")
	return wrapFixed16(statusCode, body, fixed16)
}

func wrapFixed16(statusCode int, body []byte, fixed16 bool) []byte {
	if !fixed16 {
		return body
	}
	header := fmt.Sprintf("%3d %11d\n", statusCode, len(body))
	out := make([]byte, 0, len(header)+len(body))
	out = append(out, header...)
	out = append(out, body...)
	return out
}

func hostRecord(h domain.HostStatus) map[string]any {
	return map[string]any{
		"name":                      h.Name,
		"host_name":                 h.Name,
		"alias":                     h.Alias,
		"display_name":              h.Alias,
		"address":                   h.Address,
		"realm":                     h.Realm,
		"groups":                    h.HostGroups,
		"host_groups":               h.HostGroups,
		"parents":                   h.Parents,
		"state":                     int(h.State),
		"state_name":                h.State.String(),
		"state_type":                int(h.StateType),
		"attempt":                   h.Attempt,
		"current_attempt":           h.Attempt,
		"max_attempts":              h.MaxAttempts,
		"max_check_attempts":        h.MaxAttempts,
		"output":                    h.Output,
		"plugin_output":             h.Output,
		"long_plugin_output":        h.LongOutput,
		"perf_data":                 h.PerfdataRaw,
		"latency":                   h.LatencyMs,
		"execution_time":            h.ExecutionTimeMs,
		"last_check":                timeUnix(h.LastCheck),
		"next_check":                timeUnix(h.NextCheck),
		"last_state_change":         timeUnix(h.LastStateChange),
		"last_hard_state_change":    timeUnix(h.LastHardStateChange),
		"last_hard_state":           int(h.LastHardState),
		"acknowledged":              boolInt(h.Acknowledged),
		"in_downtime":               boolInt(h.InDowntime),
		"scheduled_downtime_depth":  h.DowntimeDepth,
		"flapping":                  boolInt(h.Flapping),
		"is_flapping":               boolInt(h.Flapping),
		"active_checks_enabled":     boolInt(h.ActiveChecksEnabled),
		"passive_checks_enabled":    boolInt(h.PassiveChecksEnabled),
		"notifications_enabled":     boolInt(h.NotificationsEnabled),
		"check_command":             h.CheckCommand,
		"event_handler":             h.EventHandler,
		"event_handler_enabled":     boolInt(h.EventHandlerEnabled),
		"active_modulations":        h.ActiveModulations,
		"business_impact":           int(h.BusinessImpact),
		"effective_business_impact": int(h.EffectiveBusinessImpact),
		"is_problem":                boolInt(h.IsProblem),
		"is_impact":                 boolInt(h.IsImpact),
		"source_problems":           h.SourceProblems,
		"impacts":                   h.Impacts,
		"scheduler_name":            h.SchedulerName,
	}
}

func serviceRecord(s domain.ServiceStatus) map[string]any {
	return map[string]any{
		"host_name":                 s.HostName,
		"description":               s.Description,
		"service_description":       s.Description,
		"display_name":              s.DisplayName,
		"realm":                     s.Realm,
		"groups":                    s.ServiceGroups,
		"service_groups":            s.ServiceGroups,
		"state":                     int(s.State),
		"state_name":                s.State.String(),
		"state_type":                int(s.StateType),
		"attempt":                   s.Attempt,
		"current_attempt":           s.Attempt,
		"max_attempts":              s.MaxAttempts,
		"max_check_attempts":        s.MaxAttempts,
		"output":                    s.Output,
		"plugin_output":             s.Output,
		"long_plugin_output":        s.LongOutput,
		"perf_data":                 s.PerfdataRaw,
		"latency":                   s.LatencyMs,
		"execution_time":            s.ExecutionTimeMs,
		"last_check":                timeUnix(s.LastCheck),
		"next_check":                timeUnix(s.NextCheck),
		"last_state_change":         timeUnix(s.LastStateChange),
		"last_hard_state_change":    timeUnix(s.LastHardStateChange),
		"last_hard_state":           int(s.LastHardState),
		"acknowledged":              boolInt(s.Acknowledged),
		"in_downtime":               boolInt(s.InDowntime),
		"scheduled_downtime_depth":  s.DowntimeDepth,
		"flapping":                  boolInt(s.Flapping),
		"is_flapping":               boolInt(s.Flapping),
		"active_checks_enabled":     boolInt(s.ActiveChecksEnabled),
		"passive_checks_enabled":    boolInt(s.PassiveChecksEnabled),
		"notifications_enabled":     boolInt(s.NotificationsEnabled),
		"bp_rule":                   s.BPRule,
		"bp_explanation":            s.BPExplanation,
		"check_command":             s.CheckCommand,
		"event_handler":             s.EventHandler,
		"event_handler_enabled":     boolInt(s.EventHandlerEnabled),
		"active_modulations":        s.ActiveModulations,
		"business_impact":           int(s.BusinessImpact),
		"effective_business_impact": int(s.EffectiveBusinessImpact),
		"is_problem":                boolInt(s.IsProblem),
		"is_impact":                 boolInt(s.IsImpact),
		"source_problems":           s.SourceProblems,
		"impacts":                   s.Impacts,
		"scheduler_name":            s.SchedulerName,
	}
}

func buildHostGroupRecords(hosts []domain.HostStatus, svcs []domain.ServiceStatus) []map[string]any {
	type hgAgg struct {
		members       map[string]bool
		up            int
		down          int
		unreach       int
		pending       int
		svcTotal      int
		svcOK         int
		svcWarn       int
		svcCrit       int
		svcUnknown    int
		svcPending    int
		worstHostRank int
		worstHost     domain.HostState
	}
	hostRank := func(st domain.HostState) int {
		switch st {
		case domain.HostDown:
			return 3
		case domain.HostUnreachable:
			return 2
		case domain.HostPending:
			return 1
		default:
			return 0
		}
	}

	byHost := make(map[string][]string, len(hosts))
	groups := make(map[string]*hgAgg)
	for _, h := range hosts {
		for _, g := range h.HostGroups {
			if g == "" {
				continue
			}
			agg, ok := groups[g]
			if !ok {
				agg = &hgAgg{members: make(map[string]bool), worstHost: domain.HostUp}
				groups[g] = agg
			}
			if agg.members[h.Name] {
				continue
			}
			agg.members[h.Name] = true
			byHost[h.Name] = append(byHost[h.Name], g)
			switch h.State {
			case domain.HostUp:
				agg.up++
			case domain.HostDown:
				agg.down++
			case domain.HostUnreachable:
				agg.unreach++
			default:
				agg.pending++
			}
			if r := hostRank(h.State); r > agg.worstHostRank {
				agg.worstHostRank = r
				agg.worstHost = h.State
			}
		}
	}
	for _, s := range svcs {
		for _, g := range byHost[s.HostName] {
			agg := groups[g]
			agg.svcTotal++
			switch s.State {
			case domain.ServiceOK:
				agg.svcOK++
			case domain.ServiceWarning:
				agg.svcWarn++
			case domain.ServiceCritical:
				agg.svcCrit++
			case domain.ServiceUnknown:
				agg.svcUnknown++
			default:
				agg.svcPending++
			}
		}
	}

	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)

	records := make([]map[string]any, 0, len(names))
	for _, name := range names {
		agg := groups[name]
		members := make([]string, 0, len(agg.members))
		for m := range agg.members {
			members = append(members, m)
		}
		sort.Strings(members)
		records = append(records, map[string]any{
			"name":                 name,
			"alias":                name,
			"members":              members,
			"num_hosts":            len(members),
			"num_hosts_up":         agg.up,
			"num_hosts_down":       agg.down,
			"num_hosts_unreach":    agg.unreach,
			"num_hosts_pending":    agg.pending,
			"worst_host_state":     int(agg.worstHost),
			"num_services":         agg.svcTotal,
			"num_services_ok":      agg.svcOK,
			"num_services_warn":    agg.svcWarn,
			"num_services_crit":    agg.svcCrit,
			"num_services_unknown": agg.svcUnknown,
			"num_services_pending": agg.svcPending,
		})
	}
	return records
}

func buildServiceGroupRecords(svcs []domain.ServiceStatus) []map[string]any {
	type sgAgg struct {
		members       map[string]bool
		ok            int
		warn          int
		crit          int
		unknown       int
		pending       int
		worstSeverity int
		worstState    domain.ServiceState
	}
	groups := make(map[string]*sgAgg)
	for _, s := range svcs {
		memberKey := s.HostName + "/" + s.Description
		for _, g := range s.ServiceGroups {
			if g == "" {
				continue
			}
			agg, ok := groups[g]
			if !ok {
				agg = &sgAgg{members: make(map[string]bool), worstState: domain.ServiceOK}
				groups[g] = agg
			}
			if agg.members[memberKey] {
				continue
			}
			agg.members[memberKey] = true
			switch s.State {
			case domain.ServiceOK:
				agg.ok++
			case domain.ServiceWarning:
				agg.warn++
			case domain.ServiceCritical:
				agg.crit++
			case domain.ServiceUnknown:
				agg.unknown++
			default:
				agg.pending++
			}
			if sev := s.State.Severity(); sev > agg.worstSeverity {
				agg.worstSeverity = sev
				agg.worstState = s.State
			}
		}
	}

	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)

	records := make([]map[string]any, 0, len(names))
	for _, name := range names {
		agg := groups[name]
		members := make([]string, 0, len(agg.members))
		for m := range agg.members {
			members = append(members, m)
		}
		sort.Strings(members)
		records = append(records, map[string]any{
			"name":                 name,
			"alias":                name,
			"members":              members,
			"num_services":         len(members),
			"num_services_ok":      agg.ok,
			"num_services_warn":    agg.warn,
			"num_services_crit":    agg.crit,
			"num_services_unknown": agg.unknown,
			"num_services_pending": agg.pending,
			"worst_service_state":  int(agg.worstState),
		})
	}
	return records
}

func redactRecordSecrets(rec map[string]any) {
	if s, ok := rec["check_command"].(string); ok && s != "" {
		rec["check_command"] = "[REDACTED]"
	}
	if s, ok := rec["event_handler"].(string); ok && s != "" {
		rec["event_handler"] = "[REDACTED]"
	}
}

// pushdownHostFilter extracts exact enum state filters and safe case-insensitive
// superset Query hints (for name/host_name). Store HostFilter.Realm is case-sensitive,
// so realm stays in LQL's EqualFold filter tree to preserve case-insensitive matching.
// exact is true only when every filter in filters was pushed exactly (no post-filter needed),
// allowing safe Limit pushdown into the store.
func pushdownHostFilter(filters []filterNode) (f store.HostFilter, exact bool) {
	exact = true
	for _, node := range filters {
		lf, ok := node.(leafFilter)
		if !ok {
			exact = false
			continue
		}
		if lf.op != "=" && lf.op != "==" {
			exact = false
			continue
		}
		switch lf.field {
		case "state":
			if f.State != "" {
				exact = false
				continue
			}
			switch strings.ToUpper(lf.value) {
			case "0", "UP":
				f.State = "UP"
			case "1", "DOWN":
				f.State = "DOWN"
			case "2", "UNREACHABLE":
				f.State = "UNREACHABLE"
			case "3", "PENDING":
				f.State = "PENDING"
			default:
				exact = false
			}
		case "name", "host_name":
			if f.Query == "" && lf.value != "" {
				f.Query = lf.value
			}
			// Query is a substring superset, not an exact match, so keep Limit post-filter.
			exact = false
		default:
			exact = false
		}
	}
	return f, exact
}

// pushdownServiceFilter extracts exact enum state filters and safe case-insensitive
// superset Query hints (for host_name/description). Store ServiceFilter.HostName and
// Realm are case-sensitive, so exact LQL EqualFold filtering still runs over results.
// exact is true only when every filter in filters was pushed exactly (safe for Limit pushdown).
func pushdownServiceFilter(filters []filterNode) (f store.ServiceFilter, exact bool) {
	exact = true
	for _, node := range filters {
		lf, ok := node.(leafFilter)
		if !ok {
			exact = false
			continue
		}
		if lf.op != "=" && lf.op != "==" {
			exact = false
			continue
		}
		switch lf.field {
		case "state":
			if f.State != "" {
				exact = false
				continue
			}
			switch strings.ToUpper(lf.value) {
			case "0", "OK":
				f.State = "OK"
			case "1", "WARNING":
				f.State = "WARNING"
			case "2", "CRITICAL":
				f.State = "CRITICAL"
			case "3", "UNKNOWN":
				f.State = "UNKNOWN"
			case "4", "PENDING":
				f.State = "PENDING"
			default:
				exact = false
			}
		case "host_name", "description", "service_description":
			if f.Query == "" && lf.value != "" {
				f.Query = lf.value
			}
			// Query is a substring superset, not an exact match, so keep Limit post-filter.
			exact = false
		default:
			exact = false
		}
	}
	return f, exact
}

func hostgroupNeedsServices(q parsedQuery) bool {
	if len(q.columns) == 0 && len(q.filters) == 0 && len(q.stats) == 0 {
		// Default hostgroup columns don't include service counts!
		return false
	}
	for _, c := range q.columns {
		if strings.Contains(strings.ToLower(c), "service") {
			return true
		}
	}
	var checkNode func(n filterNode) bool
	checkNode = func(n filterNode) bool {
		switch v := n.(type) {
		case leafFilter:
			return strings.Contains(v.field, "service")
		case compoundFilter:
			for _, child := range v.nodes {
				if checkNode(child) {
					return true
				}
			}
		}
		return false
	}
	for _, f := range q.filters {
		if checkNode(f) {
			return true
		}
	}
	for _, s := range q.stats {
		if checkNode(s) {
			return true
		}
	}
	return false
}

func matchValue(actual any, op, want string, re *regexp.Regexp) bool {
	if list, ok := actual.([]string); ok {
		return matchStringSlice(list, op, want, re)
	}
	// Fast typed numeric path avoids fmt.Sprintf("%v") reflection on 500k+ records.
	if op == "<" || op == "<=" || op == ">" || op == ">=" {
		wf, errW := strconv.ParseFloat(want, 64)
		if errW != nil {
			return false
		}
		af, ok := toFloat64Fast(actual)
		if !ok {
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

	actStr := toStringFast(actual)
	switch op {
	case "=", "==":
		return strings.EqualFold(actStr, want)
	case "!=":
		return !strings.EqualFold(actStr, want)
	case "~":
		return re != nil && re.MatchString(actStr)
	case "!~":
		return re != nil && !re.MatchString(actStr)
	}
	return false
}

func toFloat64Fast(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float64:
		return x, true
	case time.Time:
		if x.IsZero() {
			return 0, false
		}
		return float64(x.Unix()), true
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func toStringFast(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case time.Time:
		if x.IsZero() {
			return ""
		}
		return strconv.FormatInt(x.Unix(), 10)
	default:
		return fmt.Sprintf("%v", v)
	}
}

func matchStringSlice(list []string, op, want string, re *regexp.Regexp) bool {
	containsFold := func() bool {
		if want == "" {
			return len(list) == 0
		}
		for _, item := range list {
			if strings.EqualFold(item, want) {
				return true
			}
		}
		return false
	}
	switch op {
	case "=", "==", ">=":
		return containsFold()
	case "!=":
		return !containsFold()
	case "~":
		if re == nil {
			return false
		}
		for _, item := range list {
			if re.MatchString(item) {
				return true
			}
		}
		return re.MatchString(strings.Join(list, ","))
	case "!~":
		if re == nil {
			return false
		}
		for _, item := range list {
			if re.MatchString(item) {
				return false
			}
		}
		return !re.MatchString(strings.Join(list, ","))
	default:
		return false
	}
}

func formatCSVCell(v any) string {
	if v == nil {
		return ""
	}
	switch val := v.(type) {
	case string:
		return val
	case []string:
		return strings.Join(val, ";")
	case time.Time:
		if val.IsZero() {
			return ""
		}
		return val.UTC().Format(time.RFC3339)
	case *time.Time:
		if val == nil || val.IsZero() {
			return ""
		}
		return val.UTC().Format(time.RFC3339)
	default:
		return fmt.Sprintf("%v", val)
	}
}

func timeUnix(t *time.Time) int64 {
	if t == nil || t.IsZero() {
		return 0
	}
	return t.Unix()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
