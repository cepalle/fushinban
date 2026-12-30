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
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

const (
	// maxFilterRegexLen bounds user-supplied regex patterns to prevent CPU/memory abuse.
	maxFilterRegexLen = 512
	// maxQueryFilters caps cumulative Filter + Stats clauses in a single query.
	maxQueryFilters = 128
	// maxQueryColumns caps the number of columns requested in a single query.
	maxQueryColumns = 64
	// maxQuerySize caps raw query size across both HTTP and TCP execution paths.
	maxQuerySize = 64 * 1024
	// maxScanRows caps total rows scanned per query to bound memory/CPU use.
	maxScanRows = 100_000
	// maxLogFetchRows is the default max rows returned by the `log` table.
	maxLogFetchRows = 5000
	// maxResponseBytes caps serialized Livestatus responses (32 MiB); overflow returns 413.
	maxResponseBytes = 32 << 20
)

var errResponseTooLarge = errors.New("livestatus response exceeds maximum allowed size")

var programStartUnix = time.Now().Unix()

// ExecuteOptions configures per-caller execution policies (such as role-based redaction,
// AuthUser contact visibility, optional COMMAND execution, and log row limit).
type ExecuteOptions struct {
	Role            string
	AuthUser        string
	MaxLogRows      int
	CommandExecutor CommandExecutor
}

// QueryStore defines the narrow store sub-interfaces required by Livestatus.
// store.Store satisfies QueryStore automatically.
type QueryStore interface {
	store.StateStore
	store.OperationStore
	store.DaemonStore
}

var _ QueryStore = (store.Store)(nil)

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
	HasSeparators  bool     `json:"-"`
	Separators     [4]byte  `json:"-"`
}

// Execute evaluates a MK-Livestatus query against st and returns a structured Result.
func Execute(ctx context.Context, st QueryStore, raw string) (Result, error) {
	return ExecuteWithOptions(ctx, st, raw, ExecuteOptions{})
}

type recordCollector struct {
	ctx             context.Context
	rootFilter      compoundFilter
	earlyLimit      int
	scanned         int
	filtered        []map[string]any
	statsSpecs      []statsAggSpec
	statsGroupBy    []string
	statsGroups     map[string]*statsGroupAcc
	statsGroupKeys  map[string][]any
	statsGroupOrder []string
	statsDefault    *statsGroupAcc
	authRestricted  bool
	visibleHosts    map[string]bool
	visibleServices map[domain.ServiceKey]bool
	maxLogRows      int
}

func (c *recordCollector) isHostVisible(hostName string) bool {
	if !c.authRestricted {
		return true
	}
	return c.visibleHosts[hostName]
}

func (c *recordCollector) isServiceVisible(hostName, desc string) bool {
	if !c.authRestricted {
		return true
	}
	if c.visibleHosts[hostName] {
		return true
	}
	return c.visibleServices[domain.ServiceKey{HostName: hostName, Description: desc}]
}

func (c *recordCollector) append(rec map[string]any) (stop bool, err error) {
	if err := c.ctx.Err(); err != nil {
		return false, err
	}
	c.scanned++
	if c.scanned > maxScanRows {
		return false, &QueryError{Code: http.StatusRequestEntityTooLarge, Message: fmt.Sprintf("livestatus query exceeded max scan limit of %d rows", maxScanRows)}
	}
	if !c.rootFilter.match(rec) {
		return false, nil
	}
	if len(c.statsSpecs) > 0 {
		if len(c.statsGroupBy) == 0 {
			if c.statsDefault == nil {
				c.statsDefault = newStatsGroupAcc(len(c.statsSpecs))
			}
			c.statsDefault.observe(c.statsSpecs, rec)
		} else {
			vals := make([]any, len(c.statsGroupBy))
			keyParts := make([]string, len(c.statsGroupBy))
			for i, colName := range c.statsGroupBy {
				v := rec[colName]
				vals[i] = v
				keyParts[i] = toStringFast(v)
			}
			gk := strings.Join(keyParts, "\x00")
			acc, ok := c.statsGroups[gk]
			if !ok {
				acc = newStatsGroupAcc(len(c.statsSpecs))
				c.statsGroups[gk] = acc
				c.statsGroupKeys[gk] = vals
				c.statsGroupOrder = append(c.statsGroupOrder, gk)
			}
			acc.observe(c.statsSpecs, rec)
		}
		return false, nil
	}
	c.filtered = append(c.filtered, rec)
	return c.earlyLimit > 0 && len(c.filtered) >= c.earlyLimit, nil
}

func (c *recordCollector) collectAll(records []map[string]any, redact bool) error {
	if len(c.statsSpecs) == 0 {
		c.filtered = make([]map[string]any, 0, len(records))
	}
	for _, rec := range records {
		if redact {
			redactRecordSecrets(rec)
		}
		stop, err := c.append(rec)
		if err != nil {
			return err
		}
		if stop {
			break
		}
	}
	return nil
}

func validateLivestatusQuery(q parsedQuery) error {
	schema, ok := validTableColumns[q.table]
	if !ok {
		return badQuery("unsupported livestatus table %q (supported: hosts, services, hostgroups, servicegroups, downtimes, comments, status, daemons, log, contacts, contactgroups, commands, timeperiods, hostsbygroup, servicesbygroup, servicesbyhostgroup, statehist, columns)", q.table)
	}
	for _, col := range q.columns {
		if !schema[strings.ToLower(col)] {
			return badQuery("unknown column %q for table %q", col, q.table)
		}
	}
	for _, sp := range q.sorts {
		if !schema[sp.column] {
			return badQuery("unknown sort column %q for table %q", sp.column, q.table)
		}
	}
	for _, gcol := range q.statsGroupBy {
		if !schema[gcol] {
			return badQuery("unknown StatsGroupBy column %q for table %q", gcol, q.table)
		}
	}
	for _, agg := range q.statsSpecs {
		if agg.fn != "" && !schema[agg.column] {
			return badQuery("unknown Stats aggregation column %q for table %q", agg.column, q.table)
		}
	}
	if err := validateFilterFields(q.table, schema, q.filters); err != nil {
		return err
	}
	return validateFilterFields(q.table, schema, q.stats)
}

func queryHostsTable(ctx context.Context, st QueryStore, q parsedQuery, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{
		"name", "state", "state_type", "alias", "address", "output",
		"acknowledged", "in_downtime", "business_impact", "effective_business_impact",
		"is_problem", "is_impact", "realm",
	}
	hf, exactPushdown := pushdownHostFilter(q.filters)
	hf.OmitLongOutput = !queryNeedsLongOutput(q)
	if col.earlyLimit > 0 && exactPushdown {
		hf.Limit = col.earlyLimit
	} else if hf.Limit == 0 {
		hf.Limit = maxScanRows + 1
	}
	hosts, err := st.ListHosts(ctx, hf)
	if err != nil {
		return nil, err
	}
	includeCustomVars := queryNeedsCustomVars(q)
	if len(col.statsSpecs) == 0 {
		capHint := len(hosts)
		if col.earlyLimit > 0 && col.earlyLimit < capHint {
			capHint = col.earlyLimit
		}
		col.filtered = make([]map[string]any, 0, capHint)
	}
	ocp, hasOCP := st.(ObjectContactsProvider)
	for _, h := range hosts {
		if !col.isHostVisible(h.Name) {
			continue
		}
		rec := hostRecord(h, includeCustomVars)
		if hasOCP {
			c, cg := ocp.HostContacts(ctx, h.Name)
			rec["contacts"] = c
			rec["contact_groups"] = cg
		}
		if redactViewer {
			redactRecordSecrets(rec)
		}
		stop, scanErr := col.append(rec)
		if scanErr != nil {
			return nil, scanErr
		}
		if stop {
			break
		}
	}
	return defaultCols, nil
}

func queryServicesTable(ctx context.Context, st QueryStore, q parsedQuery, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{
		"host_name", "description", "state", "state_type", "output",
		"acknowledged", "in_downtime", "bp_rule", "business_impact",
		"effective_business_impact", "is_problem", "is_impact", "realm",
	}
	sf, exactPushdown := pushdownServiceFilter(q.filters)
	sf.OmitLongOutput = !queryNeedsLongOutput(q)
	if col.earlyLimit > 0 && exactPushdown {
		sf.Limit = col.earlyLimit
	} else if sf.Limit == 0 {
		sf.Limit = maxScanRows + 1
	}
	svcs, err := st.ListServices(ctx, sf)
	if err != nil {
		return nil, err
	}
	includeCustomVars := queryNeedsCustomVars(q)
	if len(col.statsSpecs) == 0 {
		capHint := len(svcs)
		if col.earlyLimit > 0 && col.earlyLimit < capHint {
			capHint = col.earlyLimit
		}
		col.filtered = make([]map[string]any, 0, capHint)
	}
	ocp, hasOCP := st.(ObjectContactsProvider)
	for _, svc := range svcs {
		if !col.isServiceVisible(svc.HostName, svc.Description) {
			continue
		}
		rec := serviceRecord(svc, includeCustomVars)
		if hasOCP {
			c, cg := ocp.ServiceContacts(ctx, svc.HostName, svc.Description)
			rec["contacts"] = c
			rec["contact_groups"] = cg
		}
		if redactViewer {
			redactRecordSecrets(rec)
		}
		stop, scanErr := col.append(rec)
		if scanErr != nil {
			return nil, scanErr
		}
		if stop {
			break
		}
	}
	return defaultCols, nil
}

func queryHostGroupsTable(ctx context.Context, st QueryStore, q parsedQuery, col *recordCollector) ([]string, error) {
	defaultCols := []string{
		"name", "alias", "members", "num_hosts",
		"num_hosts_up", "num_hosts_down", "num_hosts_unreach", "num_hosts_pending",
		"worst_host_state",
	}
	hosts, err := st.ListHosts(ctx, store.HostFilter{Limit: maxScanRows + 1, OmitLongOutput: true})
	if err != nil {
		return nil, err
	}
	if len(hosts) > maxScanRows {
		return nil, &QueryError{Code: http.StatusRequestEntityTooLarge, Message: fmt.Sprintf("livestatus query exceeded max scan limit of %d rows", maxScanRows)}
	}
	var svcs []domain.ServiceStatus
	if hostgroupNeedsServices(q) {
		svcs, err = st.ListServices(ctx, store.ServiceFilter{Limit: maxScanRows + 1, OmitLongOutput: true})
		if err != nil {
			return nil, err
		}
		if len(svcs) > maxScanRows {
			return nil, &QueryError{Code: http.StatusRequestEntityTooLarge, Message: fmt.Sprintf("livestatus query exceeded max scan limit of %d rows", maxScanRows)}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return defaultCols, col.collectAll(buildHostGroupRecords(hosts, svcs), false)
}

func queryServiceGroupsTable(ctx context.Context, st QueryStore, col *recordCollector) ([]string, error) {
	defaultCols := []string{
		"name", "alias", "members", "num_services",
		"num_services_ok", "num_services_warn", "num_services_crit",
		"num_services_unknown", "num_services_pending", "worst_service_state",
	}
	svcs, err := st.ListServices(ctx, store.ServiceFilter{Limit: maxScanRows + 1, OmitLongOutput: true})
	if err != nil {
		return nil, err
	}
	if len(svcs) > maxScanRows {
		return nil, &QueryError{Code: http.StatusRequestEntityTooLarge, Message: fmt.Sprintf("livestatus query exceeded max scan limit of %d rows", maxScanRows)}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return defaultCols, col.collectAll(buildServiceGroupRecords(svcs), false)
}

func queryDowntimesTable(ctx context.Context, st QueryStore, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{
		"id", "host_name", "service_desc", "author", "comment",
		"active", "cancelled", "start_time", "end_time",
	}
	dts, err := st.ListDowntimes(ctx, "", "", false)
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(dts))
	for _, d := range dts {
		if d.ObjectType == domain.ObjectHost && !col.isHostVisible(d.HostName) {
			continue
		}
		if d.ObjectType == domain.ObjectService && !col.isServiceVisible(d.HostName, d.ServiceDesc) {
			continue
		}
		records = append(records, map[string]any{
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
		})
	}
	return defaultCols, col.collectAll(records, redactViewer)
}

func queryCommentsTable(ctx context.Context, st QueryStore, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{"id", "host_name", "service_desc", "author", "content", "persistent", "created_at"}
	cs, err := st.ListComments(ctx, "", "")
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(cs))
	for _, c := range cs {
		if c.ObjectType == domain.ObjectHost && !col.isHostVisible(c.HostName) {
			continue
		}
		if c.ObjectType == domain.ObjectService && !col.isServiceVisible(c.HostName, c.ServiceDesc) {
			continue
		}
		records = append(records, map[string]any{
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
		})
	}
	return defaultCols, col.collectAll(records, redactViewer)
}

func queryStatusTable(ctx context.Context, st QueryStore, col *recordCollector) ([]string, error) {
	defaultCols := []string{
		"total_hosts", "total_services", "root_problems", "impacted_nodes",
		"unhandled_problems", "bp_rule_services", "daemons_healthy", "daemons_total",
	}
	ov, err := st.GetOverview(ctx)
	if err != nil {
		return nil, err
	}
	progStart := programStartUnix
	if daemons, dErr := st.ListDaemons(ctx); dErr == nil {
		var earliest int64
		for _, d := range daemons {
			if !d.StartedAt.IsZero() {
				ts := d.StartedAt.Unix()
				if earliest == 0 || ts < earliest {
					earliest = ts
				}
			}
		}
		if earliest > 0 {
			progStart = earliest
		}
	}
	rec := map[string]any{
		"program_start":                 progStart,
		"total_hosts":                   ov.TotalHosts,
		"num_hosts":                     ov.TotalHosts,
		"total_services":                ov.TotalServices,
		"num_services":                  ov.TotalServices,
		"root_problems":                 ov.RootProblems,
		"impacted_nodes":                ov.ImpactedNodes,
		"unhandled_problems":            ov.UnhandledProblems,
		"bp_rule_services":              ov.BPRuleServices,
		"daemons_healthy":               ov.DaemonsHealthy,
		"daemons_total":                 ov.DaemonsTotal,
		"enable_notifications":          1,
		"accept_passive_host_checks":    1,
		"accept_passive_service_checks": 1,
		"execute_host_checks":           1,
		"execute_service_checks":        1,
		"enable_event_handlers":         1,
		"enable_flap_detection":         1,
		"interval_length":               60,
		"storage_backend":               ov.StorageBackend,
		"livestatus_version":            "shinken-go-2.0",
		"program_version":               "shinken-go-2.0",
	}
	if sp, ok := st.(StatusProvider); ok {
		if dyn, dynErr := sp.ProgramStatus(ctx); dynErr == nil {
			for k, v := range dyn {
				rec[k] = v
			}
		}
	}
	_, err = col.append(rec)
	return defaultCols, err
}

func queryLogTable(ctx context.Context, st QueryStore, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{
		"time", "type", "host_name", "service_description", "state", "state_type", "attempt", "plugin_output",
	}
	hs, ok := st.(store.HistoryStore)
	if !ok {
		return defaultCols, nil
	}
	histLimit := col.maxLogRows
	if histLimit <= 0 {
		histLimit = maxLogFetchRows
	}
	if col.earlyLimit > 0 && col.earlyLimit < histLimit {
		histLimit = col.earlyLimit
	}
	entries, err := hs.ListStateHistory(ctx, store.HistoryFilter{Limit: histLimit})
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		if e.ObjectType == domain.ObjectHost && !col.isHostVisible(e.HostName) {
			continue
		}
		if e.ObjectType == domain.ObjectService && !col.isServiceVisible(e.HostName, e.ServiceDesc) {
			continue
		}
		logType := "HOST ALERT"
		if e.ObjectType == domain.ObjectService {
			logType = "SERVICE ALERT"
		}
		ts := int64(0)
		if !e.OccurredAt.IsZero() {
			ts = e.OccurredAt.Unix()
		}
		records = append(records, map[string]any{
			"id":                  e.ID,
			"time":                ts,
			"occurred_at":         e.OccurredAt,
			"object_type":         string(e.ObjectType),
			"type":                logType,
			"host_name":           e.HostName,
			"service_desc":        e.ServiceDesc,
			"service_description": e.ServiceDesc,
			"state":               e.State,
			"state_type":          e.StateType.String(),
			"attempt":             e.Attempt,
			"output":              e.Output,
			"plugin_output":       e.Output,
			"message":             e.Output,
		})
	}
	if lp, hasLP := st.(LogProvider); hasLP {
		if extra, exErr := lp.ListExtraLogs(ctx, histLimit); exErr == nil {
			for _, rec := range extra {
				hn, _ := rec["host_name"].(string)
				sd, _ := rec["service_desc"].(string)
				if sd == "" {
					sd, _ = rec["service_description"].(string)
				}
				if hn != "" {
					if sd != "" && !col.isServiceVisible(hn, sd) {
						continue
					}
					if sd == "" && !col.isHostVisible(hn) {
						continue
					}
				}
				records = append(records, rec)
			}
		}
	}
	return defaultCols, col.collectAll(records, redactViewer)
}

func queryDaemonsTable(ctx context.Context, st QueryStore, col *recordCollector) ([]string, error) {
	defaultCols := []string{
		"name", "role", "realm", "address", "port", "spare", "active", "healthy",
		"config_hash", "version", "last_heartbeat", "started_at",
	}
	daemons, err := st.ListDaemons(ctx)
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(daemons))
	for _, d := range daemons {
		records = append(records, map[string]any{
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
		})
	}
	return defaultCols, col.collectAll(records, false)
}

func buildStatsResult(baseRes Result, col *recordCollector, start time.Time) Result {
	cols := make([]string, 0, len(col.statsGroupBy)+len(col.statsSpecs))
	cols = append(cols, col.statsGroupBy...)
	for _, sp := range col.statsSpecs {
		cols = append(cols, statsLabel(sp))
	}
	var rows [][]any
	if len(col.statsGroupBy) == 0 {
		acc := col.statsDefault
		if acc == nil {
			acc = newStatsGroupAcc(len(col.statsSpecs))
		}
		rows = [][]any{acc.rowValues(col.statsSpecs)}
	} else {
		rows = make([][]any, 0, len(col.statsGroupOrder))
		for _, gk := range col.statsGroupOrder {
			row := make([]any, 0, len(col.statsGroupBy)+len(col.statsSpecs))
			row = append(row, col.statsGroupKeys[gk]...)
			row = append(row, col.statsGroups[gk].rowValues(col.statsSpecs)...)
			rows = append(rows, row)
		}
	}
	baseRes.Columns = cols
	baseRes.Rows = rows
	baseRes.Count = len(rows)
	baseRes.DurationMs = float64(time.Since(start).Microseconds()) / 1000.0
	return baseRes
}

func projectTableResult(ctx context.Context, baseRes Result, q parsedQuery, defaultCols []string, filtered []map[string]any, start time.Time) (Result, error) {
	if len(q.sorts) > 0 {
		sortRecords(filtered, q.sorts)
	}
	if q.offset > 0 {
		if q.offset >= len(filtered) {
			filtered = nil
		} else {
			filtered = filtered[q.offset:]
		}
	}
	if q.limit > 0 && len(filtered) > q.limit {
		filtered = filtered[:q.limit]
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

// ExecuteWithOptions evaluates a MK-Livestatus query or COMMAND with optional caller-role redaction.
func ExecuteWithOptions(ctx context.Context, st QueryStore, raw string, opts ExecuteOptions) (Result, error) {
	start := time.Now()
	q, err := parseQuery(raw)
	if err != nil {
		return Result{}, err
	}
	role := strings.ToLower(strings.TrimSpace(opts.Role))
	if q.commandLine != "" {
		if role != "admin" && role != "operator" {
			return Result{}, &QueryError{Code: http.StatusForbidden, Message: "COMMAND requires admin or operator role"}
		}
		if opts.CommandExecutor == nil {
			return Result{}, &QueryError{Code: http.StatusNotImplemented, Message: "COMMAND execution is not configured"}
		}
		if err := opts.CommandExecutor(ctx, q.commandLine, role); err != nil {
			return Result{}, badQuery("COMMAND failed: %v", err)
		}
		return Result{
			StatusCode:     http.StatusOK,
			OutputFormat:   q.outputFormat,
			ResponseHeader: q.responseHeader,
			Fixed16:        q.fixed16,
			KeepAlive:      q.keepAlive,
			DurationMs:     float64(time.Since(start).Microseconds()) / 1000.0,
		}, nil
	}
	if st == nil {
		return Result{}, errors.New("livestatus store is nil")
	}
	if err := validateLivestatusQuery(q); err != nil {
		return Result{}, err
	}

	// Align with REST API (isViewerRole): fail closed on empty/unknown roles, while allowing
	// explicit admin and operator roles to view unredacted operational fields.
	redactViewer := role != "admin" && role != "operator"

	earlyLimit := 0
	if len(q.statsSpecs) == 0 && len(q.sorts) == 0 && q.offset == 0 && q.limit > 0 {
		earlyLimit = q.limit
	}
	maxLogs := opts.MaxLogRows
	if maxLogs <= 0 {
		maxLogs = maxLogFetchRows
	}
	col := &recordCollector{
		ctx:            ctx,
		rootFilter:     compoundFilter{op: "and", nodes: q.filters},
		earlyLimit:     earlyLimit,
		statsSpecs:     q.statsSpecs,
		statsGroupBy:   q.statsGroupBy,
		statsGroups:    make(map[string]*statsGroupAcc),
		statsGroupKeys: make(map[string][]any),
		maxLogRows:     maxLogs,
	}

	authUser := strings.TrimSpace(q.authUser)
	if authUser == "" {
		authUser = strings.TrimSpace(opts.AuthUser)
	}
	if authUser != "" {
		if cf, ok := st.(ContactFilter); ok {
			vh, vs, restricted, fErr := cf.VisibleObjectsForContact(ctx, authUser)
			if fErr != nil {
				return Result{}, fErr
			}
			col.authRestricted = restricted
			col.visibleHosts = vh
			col.visibleServices = vs
		}
	}

	if q.hasWait {
		if err := waitForLivestatusCondition(ctx, st, q, col, redactViewer); err != nil {
			return Result{}, err
		}
	}

	var defaultCols []string
	switch q.table {
	case "hosts":
		defaultCols, err = queryHostsTable(ctx, st, q, redactViewer, col)
	case "services":
		defaultCols, err = queryServicesTable(ctx, st, q, redactViewer, col)
	case "hostgroups":
		defaultCols, err = queryHostGroupsTable(ctx, st, q, col)
	case "servicegroups":
		defaultCols, err = queryServiceGroupsTable(ctx, st, col)
	case "downtimes":
		defaultCols, err = queryDowntimesTable(ctx, st, redactViewer, col)
	case "comments":
		defaultCols, err = queryCommentsTable(ctx, st, redactViewer, col)
	case "status":
		defaultCols, err = queryStatusTable(ctx, st, col)
	case "log":
		defaultCols, err = queryLogTable(ctx, st, redactViewer, col)
	case "daemons":
		defaultCols, err = queryDaemonsTable(ctx, st, col)
	case "contacts":
		defaultCols, err = queryContactsTable(ctx, st, col)
	case "contactgroups":
		defaultCols, err = queryContactGroupsTable(ctx, st, col)
	case "commands":
		defaultCols, err = queryCommandsTable(ctx, st, redactViewer, col)
	case "timeperiods":
		defaultCols, err = queryTimePeriodsTable(ctx, st, col)
	case "hostsbygroup":
		defaultCols, err = queryHostsByGroupTable(ctx, st, q, redactViewer, col)
	case "servicesbygroup":
		defaultCols, err = queryServicesByGroupTable(ctx, st, q, redactViewer, col)
	case "servicesbyhostgroup":
		defaultCols, err = queryServicesByHostGroupTable(ctx, st, q, redactViewer, col)
	case "statehist":
		defaultCols, err = queryStateHistTable(ctx, st, q, redactViewer, col)
	case "columns":
		defaultCols, err = queryColumnsTable(ctx, col)
	}
	if err != nil {
		return Result{}, err
	}

	baseRes := Result{
		StatusCode:     http.StatusOK,
		OutputFormat:   q.outputFormat,
		ResponseHeader: q.responseHeader,
		Fixed16:        q.fixed16,
		KeepAlive:      q.keepAlive,
		ColumnHeaders:  q.columnHeaders,
		HasSeparators:  q.hasSeparators,
		Separators:     q.separators,
	}
	if len(q.statsSpecs) > 0 {
		return buildStatsResult(baseRes, col, start), nil
	}
	return projectTableResult(ctx, baseRes, q, defaultCols, col.filtered, start)
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (lb *limitedBuffer) Write(p []byte) (int, error) {
	if lb.buf.Len()+len(p) > lb.limit {
		return 0, errResponseTooLarge
	}
	return lb.buf.Write(p)
}

func (lb *limitedBuffer) WriteByte(c byte) error {
	if lb.buf.Len()+1 > lb.limit {
		return errResponseTooLarge
	}
	return lb.buf.WriteByte(c)
}

func (lb *limitedBuffer) WriteString(s string) (int, error) {
	if lb.buf.Len()+len(s) > lb.limit {
		return 0, errResponseTooLarge
	}
	return lb.buf.WriteString(s)
}

func formatResponseParts(res Result, format string) (int, []byte) {
	return formatResponsePartsWithLimit(res, format, maxResponseBytes)
}

func formatResponsePartsWithLimit(res Result, format string, limit int) (int, []byte) {
	if limit <= 0 {
		limit = maxResponseBytes
	}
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

	tooLarge := func() (int, []byte) {
		return formatErrorParts(http.StatusRequestEntityTooLarge, fmt.Sprintf("livestatus response exceeds maximum allowed size of %d bytes", limit))
	}

	lb := limitedBuffer{limit: limit}
	switch fmtName {
	case "csv":
		if res.HasSeparators {
			datasetSep := res.Separators[0]
			fieldSep := res.Separators[1]
			listSep := res.Separators[2]
			writeRow := func(cells []string) error {
				for i, cell := range cells {
					if i > 0 {
						if err := lb.WriteByte(fieldSep); err != nil {
							return err
						}
					}
					if _, err := lb.WriteString(cell); err != nil {
						return err
					}
				}
				return lb.WriteByte(datasetSep)
			}
			if res.ColumnHeaders && len(res.Columns) > 0 {
				hdr := make([]string, len(res.Columns))
				for i, col := range res.Columns {
					hdr[i] = sanitizeSepText(col, datasetSep, fieldSep)
				}
				if err := writeRow(hdr); err != nil {
					return tooLarge()
				}
			}
			var rec []string
			for _, row := range res.Rows {
				if cap(rec) < len(row) {
					rec = make([]string, len(row))
				} else {
					rec = rec[:len(row)]
				}
				for i, cell := range row {
					rec[i] = formatCSVCellWithCustomSeps(cell, datasetSep, fieldSep, listSep)
				}
				if err := writeRow(rec); err != nil {
					return tooLarge()
				}
			}
			return statusCode, lb.buf.Bytes()
		}
		w := csv.NewWriter(&lb)
		if res.ColumnHeaders && len(res.Columns) > 0 {
			if err := w.Write(res.Columns); err != nil {
				if errors.Is(err, errResponseTooLarge) {
					return tooLarge()
				}
				return formatErrorParts(http.StatusInternalServerError, err.Error())
			}
		}
		var rec []string
		for _, row := range res.Rows {
			if cap(rec) < len(row) {
				rec = make([]string, len(row))
			} else {
				rec = rec[:len(row)]
			}
			for i, cell := range row {
				rec[i] = formatCSVCell(cell)
			}
			if err := w.Write(rec); err != nil {
				if errors.Is(err, errResponseTooLarge) {
					return tooLarge()
				}
				return formatErrorParts(http.StatusInternalServerError, err.Error())
			}
		}
		w.Flush()
		if err := w.Error(); err != nil {
			if errors.Is(err, errResponseTooLarge) {
				return tooLarge()
			}
			return formatErrorParts(http.StatusInternalServerError, err.Error())
		}
		return statusCode, lb.buf.Bytes()

	case "python3":
		if err := lb.WriteByte('['); err != nil {
			return tooLarge()
		}
		first := true
		writePyRow := func(row []any) error {
			if !first {
				if _, err := lb.WriteString(", "); err != nil {
					return err
				}
			}
			first = false
			return writePythonLiteral(&lb, row)
		}
		if res.ColumnHeaders && len(res.Columns) > 0 {
			hdr := make([]any, len(res.Columns))
			for i, col := range res.Columns {
				hdr[i] = col
			}
			if err := writePyRow(hdr); err != nil {
				if errors.Is(err, errResponseTooLarge) {
					return tooLarge()
				}
				return formatErrorParts(http.StatusInternalServerError, err.Error())
			}
		}
		for _, row := range res.Rows {
			if err := writePyRow(row); err != nil {
				if errors.Is(err, errResponseTooLarge) {
					return tooLarge()
				}
				return formatErrorParts(http.StatusInternalServerError, err.Error())
			}
		}
		if _, err := lb.WriteString("]\n"); err != nil {
			return tooLarge()
		}
		return statusCode, lb.buf.Bytes()

	case "wrapped_json":
		wrapper := struct {
			Columns    []string `json:"columns"`
			Data       [][]any  `json:"data"`
			TotalCount int      `json:"total_count"`
		}{
			Columns:    res.Columns,
			Data:       res.Rows,
			TotalCount: res.Count,
		}
		if wrapper.Columns == nil {
			wrapper.Columns = []string{}
		}
		if wrapper.Data == nil {
			wrapper.Data = [][]any{}
		}
		b, err := json.Marshal(wrapper)
		if err != nil {
			return formatErrorParts(http.StatusInternalServerError, err.Error())
		}
		if _, err := lb.Write(b); err != nil {
			return tooLarge()
		}
		if err := lb.WriteByte('\n'); err != nil {
			return tooLarge()
		}
		return statusCode, lb.buf.Bytes()

	default:
		if err := lb.WriteByte('['); err != nil {
			return tooLarge()
		}
		first := true
		writeJSONRow := func(row []any) error {
			if !first {
				if err := lb.WriteByte(','); err != nil {
					return err
				}
			}
			first = false
			rb, err := json.Marshal(row)
			if err != nil {
				return err
			}
			_, err = lb.Write(rb)
			return err
		}
		if res.ColumnHeaders && len(res.Columns) > 0 {
			headerRow := make([]any, len(res.Columns))
			for i, col := range res.Columns {
				headerRow[i] = col
			}
			if err := writeJSONRow(headerRow); err != nil {
				if errors.Is(err, errResponseTooLarge) {
					return tooLarge()
				}
				return formatErrorParts(http.StatusInternalServerError, err.Error())
			}
		}
		for _, row := range res.Rows {
			if err := writeJSONRow(row); err != nil {
				if errors.Is(err, errResponseTooLarge) {
					return tooLarge()
				}
				return formatErrorParts(http.StatusInternalServerError, err.Error())
			}
		}
		if _, err := lb.WriteString("]\n"); err != nil {
			return tooLarge()
		}
		return statusCode, lb.buf.Bytes()
	}
}

// FormatResponse serializes a Result as JSON or CSV, optionally prepending the
// exact 16-byte Nagios/MK-Livestatus fixed16 header: fmt.Sprintf("%3d %11d\n", statusCode, len(body)).
// Responses exceeding maxResponseBytes (32 MiB) return Livestatus status 413.
func FormatResponse(res Result, format string, fixed16 bool) []byte {
	statusCode, body := formatResponseParts(res, format)
	return wrapFixed16(statusCode, body, fixed16)
}

func formatErrorParts(statusCode int, msg string) (int, []byte) {
	if statusCode == 0 {
		statusCode = http.StatusInternalServerError
	}
	return statusCode, []byte(strings.TrimRight(msg, "\r\n") + "\n")
}

// FormatError formats an error message with an optional 16-byte fixed16 status header.
func FormatError(statusCode int, msg string, fixed16 bool) []byte {
	code, body := formatErrorParts(statusCode, msg)
	return wrapFixed16(code, body, fixed16)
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
