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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/extcmd"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/store"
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
)

// These limits follow the memory of the Broker. The figures are for 1 GiB.

// maxScanRows caps total rows scanned per query to bound memory/CPU use.
func maxScanRows() int { return memlimit.Scale(100_000) }

// maxLogFetchRows is how many events, the latest, the `log` table goes through by default.
func maxLogFetchRows() int { return memlimit.Scale(5000) }

// maxResponseBytes caps serialized Livestatus responses; overflow returns 413.
func maxResponseBytes() int { return memlimit.Scale(32 << 20) }

var (
	errResponseTooLarge = errors.New("livestatus response exceeds maximum allowed size")
)

func errTooManyRows(limit int) error {
	return &QueryError{
		Code: http.StatusRequestEntityTooLarge, Message: fmt.Sprintf("livestatus query exceeded max scan limit of %d rows", limit),
	}
}

var loadedAt = time.Now()

// CommandExecutor handles MK-Livestatus `COMMAND [<ts>] <NAME>;<args>` lines.
type CommandExecutor func(ctx context.Context, rawCommandLine string, role string) error

// StateSnapshotReader optionally supplies read-only cached StateSummary slices
// (e.g. from the API server's stateSnapshotCache) so summary-only Livestatus
// queries avoid redundant full-table DB reads. Callers must never mutate the
// returned slices or elements.
type StateSnapshotReader interface {
	StateSnapshot(ctx context.Context) (hosts []domain.HostStatus, services []domain.ServiceStatus, err error)
}

// ExecuteOptions configures per-caller execution policies (such as role-based redaction,
// AuthUser contact visibility, optional COMMAND execution, log row limit, and optional
// summary snapshot caching).
type ExecuteOptions struct {
	Role string
	// AuthUser limits the caller to what this contact may see. A query cannot name another one.
	AuthUser        string
	MaxLogRows      int
	CommandExecutor CommandExecutor
	SnapshotReader  StateSnapshotReader
}

// QueryStore defines the narrow store sub-interfaces required by Livestatus.
// store.Store satisfies QueryStore automatically.
type QueryStore interface {
	store.StateStore
	store.OperationStore
	store.DaemonStore
	store.HistoryStore
	store.HistoryKeysetStore
	store.RuntimeOverrideStore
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
	scope           *catalog.Scope
	catalog         func() (*catalog.Catalog, error)
	hasSnapshot     bool
	snapshot        func() ([]domain.HostStatus, []domain.ServiceStatus, error)
	maxLogRows      int
	maxRows         int
}

// contactColumns fills the contacts and contact_groups columns, when a query uses them.
type contactColumns struct {
	catalog *catalog.Catalog
	wanted  bool
}

func (c *recordCollector) contactColumns(q parsedQuery) (contactColumns, error) {
	if !queryNeedsContacts(q) {
		return contactColumns{}, nil
	}
	cat, err := c.catalog()
	return contactColumns{catalog: cat, wanted: true}, err
}

func (c contactColumns) addHost(rec map[string]any, host string) {
	if c.wanted {
		a := c.catalog.HostAudience(host)
		rec["contacts"], rec["contact_groups"] = c.catalog.People(a), a.ContactGroups
	}
}

func (c contactColumns) addService(rec map[string]any, host, desc string) {
	if c.wanted {
		a := c.catalog.ServiceAudience(host, desc)
		rec["contacts"], rec["contact_groups"] = c.catalog.People(a), a.ContactGroups
	}
}

func (c *recordCollector) append(rec map[string]any) (stop bool, err error) {
	if err := c.ctx.Err(); err != nil {
		return false, err
	}
	c.scanned++
	if c.scanned > c.maxRows {
		return false, errTooManyRows(c.maxRows)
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

// observeStatsReader evaluates Stats: / StatsGroupBy: aggregations directly against
// a typed fieldReader without allocating a 50-key map[string]any per row. When
// allowLargeScan is true (summary-column Stats: queries), scanning >maxRows input
// objects is permitted while unique StatsGroupBy groups remain capped at maxRows.
func (c *recordCollector) observeStatsReader(r fieldReader, allowLargeScan bool) error {
	c.scanned++
	if !allowLargeScan || c.scanned&1023 == 1 {
		if err := c.ctx.Err(); err != nil {
			return err
		}
	}
	if !allowLargeScan && c.scanned > c.maxRows {
		return errTooManyRows(c.maxRows)
	}
	if !c.rootFilter.matchReader(r) {
		return nil
	}
	if len(c.statsGroupBy) == 0 {
		if c.statsDefault == nil {
			c.statsDefault = newStatsGroupAcc(len(c.statsSpecs))
		}
		c.statsDefault.observeReader(c.statsSpecs, r)
		return nil
	}
	vals := make([]any, len(c.statsGroupBy))
	keyParts := make([]string, len(c.statsGroupBy))
	for i, colName := range c.statsGroupBy {
		v := r.field(colName)
		vals[i] = v
		keyParts[i] = toStringFast(v)
	}
	gk := strings.Join(keyParts, "\x00")
	acc, ok := c.statsGroups[gk]
	if !ok {
		if len(c.statsGroups) >= c.maxRows {
			return errTooManyRows(c.maxRows)
		}
		acc = newStatsGroupAcc(len(c.statsSpecs))
		c.statsGroups[gk] = acc
		c.statsGroupKeys[gk] = vals
		c.statsGroupOrder = append(c.statsGroupOrder, gk)
	}
	acc.observeReader(c.statsSpecs, r)
	return nil
}

func (c *recordCollector) checkScanBudget() error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	c.scanned++
	if c.scanned > c.maxRows {
		return errTooManyRows(c.maxRows)
	}
	return nil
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
	if err := validateFilterFields(q.table, schema, q.stats); err != nil {
		return err
	}
	if len(q.waitConditions) > 0 {
		waitTable := q.table
		if q.waitObject != "" {
			_, svcDesc, hasSvc := strings.Cut(q.waitObject, ";")
			if hasSvc && strings.TrimSpace(svcDesc) != "" {
				waitTable = "services"
			} else {
				waitTable = "hosts"
			}
		}
		waitSchema := validTableColumns[waitTable]
		if waitSchema == nil {
			waitSchema = schema
		}
		if err := validateFilterFields(waitTable, waitSchema, q.waitConditions); err != nil {
			return err
		}
	}
	return nil
}

func queryHostsTable(ctx context.Context, st QueryStore, q parsedQuery, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{
		"name", "state", "state_type", "alias", "address", "output",
		"acknowledged", "in_downtime", "business_impact", "effective_business_impact",
		"is_problem", "is_impact", "realm",
	}
	needsFull := queryNeedsFullRow(q)
	isStats := len(col.statsSpecs) > 0
	var (
		hosts        []domain.HostStatus
		fromSnapshot bool
		err          error
	)
	if !needsFull && col.hasSnapshot {
		hosts, _, err = col.snapshot()
		fromSnapshot = true
	} else {
		hf, exactPushdown := pushdownHostFilter(q.filters)
		hf.OmitLongOutput = !queryNeedsLongOutput(q)
		hf.StatesOnly = !needsFull
		switch {
		case isStats && !needsFull:
			hf.Limit = 0
		case col.earlyLimit > 0 && exactPushdown:
			hf.Limit = col.earlyLimit
		case hf.Limit == 0:
			hf.Limit = col.maxRows + 1
		}
		hf.AllowedHosts = col.scope.Hosts()
		hosts, err = st.ListHosts(ctx, hf)
	}
	if err != nil {
		return nil, err
	}
	contacts, err := col.contactColumns(q)
	if err != nil {
		return nil, err
	}
	includeCustomVars := queryNeedsCustomVars(q)
	unrestricted := col.scope.Unrestricted()
	view := hostRowView{
		includeCustomVars: includeCustomVars,
		redactViewer:      redactViewer,
		contacts:          contacts,
	}
	if isStats {
		for i := range hosts {
			if fromSnapshot && !unrestricted && !col.scope.AllowsHost(hosts[i].Name) {
				continue
			}
			view.reset(&hosts[i])
			if scanErr := col.observeStatsReader(&view, !needsFull); scanErr != nil {
				return nil, scanErr
			}
		}
		return defaultCols, nil
	}

	capHint := len(hosts)
	if col.earlyLimit > 0 && col.earlyLimit < capHint {
		capHint = col.earlyLimit
	}
	if len(col.rootFilter.nodes) > 0 && capHint > 1024 {
		capHint = 1024
	}
	col.filtered = make([]map[string]any, 0, capHint)
	for i := range hosts {
		if fromSnapshot {
			if i&1023 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			if !unrestricted && !col.scope.AllowsHost(hosts[i].Name) {
				continue
			}
			view.reset(&hosts[i])
			if !col.rootFilter.matchReader(&view) {
				continue
			}
			if scanErr := col.checkScanBudget(); scanErr != nil {
				return nil, scanErr
			}
		} else {
			if scanErr := col.checkScanBudget(); scanErr != nil {
				return nil, scanErr
			}
			view.reset(&hosts[i])
			if !col.rootFilter.matchReader(&view) {
				continue
			}
		}
		rec := hostRecord(hosts[i], includeCustomVars)
		contacts.addHost(rec, hosts[i].Name)
		if redactViewer {
			redactRecordSecrets(rec)
		}
		col.filtered = append(col.filtered, rec)
		if col.earlyLimit > 0 && len(col.filtered) >= col.earlyLimit {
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
	needsFull := queryNeedsFullRow(q)
	isStats := len(col.statsSpecs) > 0
	var (
		svcs         []domain.ServiceStatus
		fromSnapshot bool
		err          error
	)
	if !needsFull && col.hasSnapshot {
		_, svcs, err = col.snapshot()
		fromSnapshot = true
	} else {
		sf, exactPushdown := pushdownServiceFilter(q.filters)
		sf.OmitLongOutput = !queryNeedsLongOutput(q)
		sf.StatesOnly = !needsFull
		switch {
		case isStats && !needsFull:
			sf.Limit = 0
		case col.earlyLimit > 0 && exactPushdown:
			sf.Limit = col.earlyLimit
		case sf.Limit == 0:
			sf.Limit = col.maxRows + 1
		}
		sf.AllowedHosts, sf.AllowedServices = col.scope.Hosts(), col.scope.Services()
		svcs, err = st.ListServices(ctx, sf)
	}
	if err != nil {
		return nil, err
	}
	contacts, err := col.contactColumns(q)
	if err != nil {
		return nil, err
	}
	includeCustomVars := queryNeedsCustomVars(q)
	unrestricted := col.scope.Unrestricted()
	view := serviceRowView{
		includeCustomVars: includeCustomVars,
		redactViewer:      redactViewer,
		contacts:          contacts,
	}
	if isStats {
		for i := range svcs {
			if fromSnapshot && !unrestricted && !col.scope.AllowsService(svcs[i].HostName, svcs[i].Description) {
				continue
			}
			view.reset(&svcs[i])
			if scanErr := col.observeStatsReader(&view, !needsFull); scanErr != nil {
				return nil, scanErr
			}
		}
		return defaultCols, nil
	}

	capHint := len(svcs)
	if col.earlyLimit > 0 && col.earlyLimit < capHint {
		capHint = col.earlyLimit
	}
	if len(col.rootFilter.nodes) > 0 && capHint > 1024 {
		capHint = 1024
	}
	col.filtered = make([]map[string]any, 0, capHint)
	for i := range svcs {
		if fromSnapshot {
			if i&1023 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			if !unrestricted && !col.scope.AllowsService(svcs[i].HostName, svcs[i].Description) {
				continue
			}
			view.reset(&svcs[i])
			if !col.rootFilter.matchReader(&view) {
				continue
			}
			if scanErr := col.checkScanBudget(); scanErr != nil {
				return nil, scanErr
			}
		} else {
			if scanErr := col.checkScanBudget(); scanErr != nil {
				return nil, scanErr
			}
			view.reset(&svcs[i])
			if !col.rootFilter.matchReader(&view) {
				continue
			}
		}
		rec := serviceRecord(svcs[i], includeCustomVars)
		contacts.addService(rec, svcs[i].HostName, svcs[i].Description)
		if redactViewer {
			redactRecordSecrets(rec)
		}
		col.filtered = append(col.filtered, rec)
		if col.earlyLimit > 0 && len(col.filtered) >= col.earlyLimit {
			break
		}
	}
	return defaultCols, nil
}

func filterScopedHosts(hosts []domain.HostStatus, scope *catalog.Scope) []domain.HostStatus {
	if scope.Unrestricted() {
		return hosts
	}
	out := make([]domain.HostStatus, 0, len(hosts))
	for i := range hosts {
		if scope.AllowsHost(hosts[i].Name) {
			out = append(out, hosts[i])
		}
	}
	return out
}

func filterScopedServices(svcs []domain.ServiceStatus, scope *catalog.Scope) []domain.ServiceStatus {
	if scope.Unrestricted() {
		return svcs
	}
	out := make([]domain.ServiceStatus, 0, len(svcs))
	for i := range svcs {
		if scope.AllowsService(svcs[i].HostName, svcs[i].Description) {
			out = append(out, svcs[i])
		}
	}
	return out
}

func queryHostGroupsTable(ctx context.Context, st QueryStore, q parsedQuery, col *recordCollector) ([]string, error) {
	defaultCols := []string{
		"name", "alias", "members", "num_hosts",
		"num_hosts_up", "num_hosts_down", "num_hosts_unreach", "num_hosts_pending",
		"worst_host_state",
	}
	var (
		hosts []domain.HostStatus
		svcs  []domain.ServiceStatus
		err   error
	)
	if col.hasSnapshot {
		snapHosts, snapSvcs, snapErr := col.snapshot()
		if snapErr != nil {
			return nil, snapErr
		}
		hosts = filterScopedHosts(snapHosts, col.scope)
		if hostgroupNeedsServices(q) {
			svcs = filterScopedServices(snapSvcs, col.scope)
		}
	} else {
		hosts, err = st.ListHosts(ctx, store.HostFilter{
			AllowedHosts:   col.scope.Hosts(),
			Limit:          col.maxRows + 1,
			OmitLongOutput: true,
			StatesOnly:     true,
		})
		if err != nil {
			return nil, err
		}
		if len(hosts) > col.maxRows {
			return nil, errTooManyRows(col.maxRows)
		}
		if hostgroupNeedsServices(q) {
			svcs, err = st.ListServices(ctx, store.ServiceFilter{
				AllowedHosts:    col.scope.Hosts(),
				AllowedServices: col.scope.Services(),
				Limit:           col.maxRows + 1,
				OmitLongOutput:  true,
				StatesOnly:      true,
			})
			if err != nil {
				return nil, err
			}
			if len(svcs) > col.maxRows {
				return nil, errTooManyRows(col.maxRows)
			}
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
	var (
		svcs []domain.ServiceStatus
		err  error
	)
	if col.hasSnapshot {
		_, snapSvcs, snapErr := col.snapshot()
		if snapErr != nil {
			return nil, snapErr
		}
		svcs = filterScopedServices(snapSvcs, col.scope)
	} else {
		svcs, err = st.ListServices(ctx, store.ServiceFilter{
			AllowedHosts:    col.scope.Hosts(),
			AllowedServices: col.scope.Services(),
			Limit:           col.maxRows + 1,
			OmitLongOutput:  true,
			StatesOnly:      true,
		})
		if err != nil {
			return nil, err
		}
		if len(svcs) > col.maxRows {
			return nil, errTooManyRows(col.maxRows)
		}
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
	dts, err := st.ListDowntimesFiltered(ctx, store.DowntimeFilter{
		AllowedHosts:    col.scope.Hosts(),
		AllowedServices: col.scope.Services(),
	})
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(dts))
	for _, d := range dts {
		if !col.scope.Allows(d.ObjectType, d.HostName, d.ServiceDesc) {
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
	cs, err := st.ListCommentsFiltered(ctx, store.CommentFilter{
		AllowedHosts:    col.scope.Hosts(),
		AllowedServices: col.scope.Services(),
	})
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(cs))
	for _, c := range cs {
		if !col.scope.Allows(c.ObjectType, c.HostName, c.ServiceDesc) {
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
	if !col.scope.Unrestricted() {
		var (
			hosts        []domain.HostStatus
			svcs         []domain.ServiceStatus
			fromSnapshot bool
		)
		if col.hasSnapshot {
			snapHosts, snapSvcs, snapErr := col.snapshot()
			if snapErr != nil {
				return nil, snapErr
			}
			hosts, svcs, fromSnapshot = snapHosts, snapSvcs, true
		} else {
			var hErr, sErr error
			hosts, hErr = st.ListHosts(ctx, store.HostFilter{
				AllowedHosts:   col.scope.Hosts(),
				Limit:          col.maxRows + 1,
				OmitLongOutput: true,
				StatesOnly:     true,
			})
			if hErr != nil {
				return nil, hErr
			}
			if len(hosts) > col.maxRows {
				return nil, errTooManyRows(col.maxRows)
			}
			svcs, sErr = st.ListServices(ctx, store.ServiceFilter{
				AllowedHosts:    col.scope.Hosts(),
				AllowedServices: col.scope.Services(),
				Limit:           col.maxRows + 1,
				OmitLongOutput:  true,
				StatesOnly:      true,
			})
			if sErr != nil {
				return nil, sErr
			}
			if len(svcs) > col.maxRows {
				return nil, errTooManyRows(col.maxRows)
			}
		}
		ov.TotalHosts = 0
		ov.TotalServices = 0
		ov.RootProblems = 0
		ov.ImpactedNodes = 0
		ov.UnhandledProblems = 0
		ov.BPRuleServices = 0
		for i := range hosts {
			h := &hosts[i]
			if fromSnapshot && !col.scope.AllowsHost(h.Name) {
				continue
			}
			ov.TotalHosts++
			if h.IsProblem {
				ov.RootProblems++
				if !h.Acknowledged && !h.InDowntime {
					ov.UnhandledProblems++
				}
			}
			if h.IsImpact {
				ov.ImpactedNodes++
			}
		}
		for i := range svcs {
			svc := &svcs[i]
			if fromSnapshot && !col.scope.AllowsService(svc.HostName, svc.Description) {
				continue
			}
			ov.TotalServices++
			if svc.BPRule != "" {
				ov.BPRuleServices++
			}
			if svc.IsProblem {
				ov.RootProblems++
				if !svc.Acknowledged && !svc.InDowntime {
					ov.UnhandledProblems++
				}
			}
			if svc.IsImpact {
				ov.ImpactedNodes++
			}
		}
	}
	daemons, err := st.ListDaemons(ctx)
	if err != nil {
		return nil, err
	}
	cat, err := col.catalog()
	if err != nil {
		return nil, err
	}
	overrides, err := st.ListProgramOverrides(ctx)
	if err != nil {
		return nil, err
	}
	settings := cat.ProgramSettings(overrides)
	started, version := domain.ProgramIdentity(daemons)
	if started.IsZero() {
		started = loadedAt
	}
	_, err = col.append(map[string]any{
		"program_start":                 started.Unix(),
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
		"enable_notifications":          boolInt(settings.Notifications),
		"accept_passive_host_checks":    boolInt(settings.AcceptPassiveHostChecks),
		"accept_passive_service_checks": boolInt(settings.AcceptPassiveServiceChecks),
		"execute_host_checks":           boolInt(settings.ExecuteHostChecks),
		"execute_service_checks":        boolInt(settings.ExecuteServiceChecks),
		"enable_event_handlers":         boolInt(settings.EventHandlers),
		"enable_flap_detection":         boolInt(settings.FlapDetection),
		"process_performance_data":      boolInt(settings.PerformanceData),
		"check_host_freshness":          boolInt(settings.CheckHostFreshness),
		"check_service_freshness":       boolInt(settings.CheckServiceFreshness),
		"obsess_over_hosts":             boolInt(settings.ObsessOverHosts),
		"obsess_over_services":          boolInt(settings.ObsessOverServices),
		"interval_length":               cat.IntervalLength(),
		"storage_backend":               ov.StorageBackend,
		"livestatus_version":            version,
		"program_version":               version,
	})
	return defaultCols, err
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

// authorizeLivestatusCommand verifies that a contact-scoped Livestatus caller is allowed
// to submit cmd, resolving target hosts/services for reference-only comment/downtime commands.
func authorizeLivestatusCommand(ctx context.Context, st QueryStore, scope *catalog.Scope, cmd *domain.ExternalCommand) error {
	if scope.Unrestricted() {
		return nil
	}
	if st != nil {
		switch cmd.Kind {
		case domain.CmdDeleteComment:
			comments, err := st.ListCommentsFiltered(ctx, store.CommentFilter{
				HostName:        cmd.HostName,
				ServiceDesc:     cmd.ServiceDesc,
				AllowedHosts:    scope.Hosts(),
				AllowedServices: scope.Services(),
			})
			if err != nil {
				return err
			}
			i := slices.IndexFunc(comments, func(c domain.Comment) bool {
				return domain.Designates(cmd.TargetID, c.ID, c.Number())
			})
			if i < 0 {
				return &QueryError{Code: http.StatusForbidden, Message: "target is outside your contact scope"}
			}
			cmd.ObjectType, cmd.HostName, cmd.ServiceDesc = comments[i].ObjectType, comments[i].HostName, comments[i].ServiceDesc
		case domain.CmdCancelDowntime:
			downtimes, err := st.ListDowntimesFiltered(ctx, store.DowntimeFilter{
				HostName:        cmd.HostName,
				ServiceDesc:     cmd.ServiceDesc,
				ActiveOnly:      false,
				AllowedHosts:    scope.Hosts(),
				AllowedServices: scope.Services(),
			})
			if err != nil {
				return err
			}
			i := slices.IndexFunc(downtimes, func(d domain.Downtime) bool {
				return domain.Designates(cmd.TargetID, d.ID, d.Number())
			})
			if i < 0 {
				return &QueryError{Code: http.StatusForbidden, Message: "target is outside your contact scope"}
			}
			cmd.ObjectType, cmd.HostName, cmd.ServiceDesc = downtimes[i].ObjectType, downtimes[i].HostName, downtimes[i].ServiceDesc
		case domain.CmdCancelContactDowntime:
			cdtSt, ok := any(st).(store.ContactDowntimeStore)
			if !ok || scope.Contact() == "" {
				return &QueryError{Code: http.StatusForbidden, Message: "target is outside your contact scope"}
			}
			own, err := cdtSt.ListContactDowntimes(ctx, scope.Contact(), false)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(own, func(d domain.ContactDowntime) bool {
				return domain.Designates(cmd.TargetID, d.ID, d.Number())
			}) {
				return &QueryError{Code: http.StatusForbidden, Message: "target is outside your contact scope"}
			}
			return nil
		default:
		}
	}
	if !scope.AllowsCommand(*cmd) {
		return &QueryError{Code: http.StatusForbidden, Message: "target is outside your contact scope"}
	}
	return nil
}

// ExecuteWithOptions evaluates a MK-Livestatus query or COMMAND with optional caller-role redaction.
func ExecuteWithOptions(ctx context.Context, st QueryStore, raw string, opts ExecuteOptions) (Result, error) {
	start := time.Now()
	q, err := parseQuery(raw)
	if err != nil {
		return Result{}, err
	}
	role := strings.ToLower(strings.TrimSpace(opts.Role))

	loadCatalog := sync.OnceValues(func() (*catalog.Catalog, error) {
		if cp, ok := st.(CatalogProvider); ok {
			return cp.Catalog(ctx)
		}
		return nil, nil
	})

	// Resolve AuthUser and contact scope BEFORE executing COMMAND lines so TCP/Unix/HTTP
	// Livestatus callers cannot bypass contact scoping or spoof AuthUser on COMMANDs.
	if pinned := strings.TrimSpace(opts.AuthUser); pinned != "" {
		if q.authUser != "" && !strings.EqualFold(q.authUser, pinned) {
			return Result{}, &QueryError{Code: http.StatusForbidden, Message: "AuthUser cannot name another contact than yours"}
		}
		q.authUser = pinned
	}
	scope := catalog.Everything()
	if q.authUser != "" {
		cat, catErr := loadCatalog()
		if catErr != nil {
			return Result{}, catErr
		}
		scope = cat.ScopeFor(q.authUser)
	}

	if q.commandLine != "" {
		if role != "admin" && role != "operator" {
			return Result{}, &QueryError{Code: http.StatusForbidden, Message: "COMMAND requires admin or operator role"}
		}
		if opts.CommandExecutor == nil {
			return Result{}, &QueryError{Code: http.StatusNotImplemented, Message: "COMMAND execution is not configured"}
		}
		parsedCmd, parseErr := extcmd.ParseExternalCommand(q.commandLine, "")
		if parseErr != nil {
			return Result{}, badQuery("COMMAND failed: %v", parseErr)
		}
		norm := parsedCmd.Normalize()
		if (norm.Kind == domain.CmdChangeAttribute || norm.Kind == domain.CmdChangeModifiedAttributes || norm.ForArbiter()) && role != "admin" {
			return Result{}, &QueryError{Code: http.StatusForbidden, Message: "this command requires the admin role"}
		}
		if err := authorizeLivestatusCommand(ctx, st, scope, &norm); err != nil {
			return Result{}, err
		}
		if err := opts.CommandExecutor(ctx, q.commandLine, role); err != nil {
			if refused, ok := errors.AsType[*QueryError](err); ok {
				return Result{}, refused
			}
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
		maxLogs = maxLogFetchRows()
	}
	type snapshotPair struct {
		hosts    []domain.HostStatus
		services []domain.ServiceStatus
	}
	// WaitCondition queries must always return fresh post-wait state, never a cached snapshot.
	useSnapshot := opts.SnapshotReader != nil && !q.hasWait
	var loadSnap func() ([]domain.HostStatus, []domain.ServiceStatus, error)
	if useSnapshot {
		onceSnap := sync.OnceValues(func() (snapshotPair, error) {
			h, s, sErr := opts.SnapshotReader.StateSnapshot(ctx)
			return snapshotPair{hosts: h, services: s}, sErr
		})
		loadSnap = func() ([]domain.HostStatus, []domain.ServiceStatus, error) {
			p, sErr := onceSnap()
			return p.hosts, p.services, sErr
		}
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
		maxRows:        maxScanRows(),
		scope:          scope,
		catalog:        loadCatalog,
		hasSnapshot:    useSnapshot,
		snapshot:       loadSnap,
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
		defaultCols, err = queryLogTable(ctx, st, q, role, redactViewer, col)
	case "daemons":
		defaultCols, err = queryDaemonsTable(ctx, st, col)
	case "contacts":
		defaultCols, err = queryContactsTable(col)
	case "contactgroups":
		defaultCols, err = queryContactGroupsTable(col)
	case "commands":
		defaultCols, err = queryCommandsTable(role, col)
	case "timeperiods":
		defaultCols, err = queryTimePeriodsTable(col)
	case "hostsbygroup":
		defaultCols, err = queryHostsByGroupTable(ctx, st, q, redactViewer, col)
	case "servicesbygroup":
		defaultCols, err = queryServicesByGroupTable(ctx, st, q, redactViewer, col)
	case "servicesbyhostgroup":
		defaultCols, err = queryServicesByHostGroupTable(ctx, st, q, redactViewer, col)
	case "statehist":
		defaultCols, err = queryStateHistTable(ctx, st, q, redactViewer, col)
	case "columns":
		defaultCols, err = queryColumnsTable(col)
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
	return formatResponsePartsWithLimit(res, format, maxResponseBytes())
}

func formatResponsePartsWithLimit(res Result, format string, limit int) (int, []byte) {
	if limit <= 0 {
		limit = maxResponseBytes()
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
// Responses exceeding maxResponseBytes return Livestatus status 413.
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
