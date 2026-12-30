// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	defaultWaitTimeout = 30 * time.Second
	maxWaitTimeout     = 30 * time.Second
)

type sortSpec struct {
	column string
	desc   bool
}

type parsedQuery struct {
	table          string
	commandLine    string
	columns        []string
	filters        []filterNode
	stats          []filterNode
	statsSpecs     []statsAggSpec
	statsGroupBy   []string
	sorts          []sortSpec
	limit          int
	offset         int
	outputFormat   string
	responseHeader string
	fixed16        bool
	keepAlive      bool
	columnHeaders  bool
	hasSeparators  bool
	separators     [4]byte
	authUser       string
	localTime      int64
	hasLocalTime   bool
	waitObject     string
	waitTrigger    string
	waitConditions []filterNode
	waitTimeout    time.Duration
	hasWaitTimeout bool
	hasWait        bool
}

func parseQuery(raw string) (parsedQuery, error) {
	if len(raw) > maxQuerySize {
		return parsedQuery{}, badQuery("livestatus query exceeds maximum allowed size of %d bytes", maxQuerySize)
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	q := parsedQuery{
		outputFormat:   "json",
		responseHeader: "off",
	}
	filterClauses := 0
	statsClauses := 0
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if q.table == "" && q.commandLine == "" {
			if len(line) >= 8 && strings.EqualFold(line[:8], "COMMAND ") {
				cmdLine := strings.TrimSpace(line[8:])
				if cmdLine == "" {
					return q, badQuery("empty COMMAND line")
				}
				q.commandLine = cmdLine
				continue
			}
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
			if len(cols) > maxQueryColumns {
				return q, badQuery("too many Columns (max %d)", maxQueryColumns)
			}
			seen := make(map[string]bool, len(cols))
			deduped := make([]string, 0, len(cols))
			for _, col := range cols {
				lc := strings.ToLower(col)
				if seen[lc] {
					continue
				}
				seen[lc] = true
				deduped = append(deduped, col)
			}
			q.columns = deduped

		case "filter":
			if filterClauses+statsClauses >= maxQueryFilters {
				return q, badQuery("too many Filter/Stats clauses (max %d)", maxQueryFilters)
			}
			node, err := parseLeafFilter(val)
			if err != nil {
				return q, err
			}
			filterClauses++
			q.filters = append(q.filters, node)

		case "and", "or":
			var err error
			q.filters, err = combineFilterStack(q.filters, key, val)
			if err != nil {
				return q, err
			}

		case "stats":
			if filterClauses+statsClauses >= maxQueryFilters {
				return q, badQuery("too many Filter/Stats clauses (max %d)", maxQueryFilters)
			}
			sp, err := parseStatsSpec(val)
			if err != nil {
				return q, err
			}
			statsClauses++
			q.statsSpecs = append(q.statsSpecs, sp)
			if sp.fn == "" {
				q.stats = append(q.stats, sp.filter)
			}

		case "statsand":
			var err error
			q.stats, err = combineFilterStack(q.stats, "and", val)
			if err != nil {
				return q, err
			}
			q.statsSpecs = syncStatsStackOp(q.statsSpecs, q.stats)

		case "statsor":
			var err error
			q.stats, err = combineFilterStack(q.stats, "or", val)
			if err != nil {
				return q, err
			}
			q.statsSpecs = syncStatsStackOp(q.statsSpecs, q.stats)

		case "statsnegate":
			if val != "" {
				return q, badQuery("StatsNegate header takes no argument, got %q", val)
			}
			var err error
			q.stats, err = negateFilterStack(q.stats, "StatsNegate")
			if err != nil {
				return q, err
			}
			q.statsSpecs = syncStatsStackOp(q.statsSpecs, q.stats)

		case "statsgroupby":
			cols := strings.Fields(val)
			if len(cols) == 0 {
				return q, badQuery("empty StatsGroupBy header")
			}
			if len(cols) > maxQueryColumns {
				return q, badQuery("too many StatsGroupBy columns (max %d)", maxQueryColumns)
			}
			q.statsGroupBy = nil
			for _, c := range cols {
				q.statsGroupBy = append(q.statsGroupBy, strings.ToLower(c))
			}

		case "authuser":
			q.authUser = strings.TrimSpace(val)

		case "localtime":
			ts, err := strconv.ParseInt(val, 10, 64)
			if err != nil || ts < 0 {
				return q, badQuery("invalid Localtime %q", val)
			}
			q.localTime = ts
			q.hasLocalTime = true

		case "waitobject":
			if val == "" {
				return q, badQuery("empty WaitObject header")
			}
			q.waitObject = val
			q.hasWait = true

		case "waittrigger":
			tr := strings.ToLower(val)
			switch tr {
			case "all", "check", "state", "downtime", "comment", "command", "program", "eventhandler", "notification", "flapping":
				q.waitTrigger = tr
				q.hasWait = true
			default:
				return q, badQuery("unsupported WaitTrigger %q", val)
			}

		case "waitcondition":
			if len(q.waitConditions) >= maxQueryFilters {
				return q, badQuery("too many WaitCondition clauses (max %d)", maxQueryFilters)
			}
			node, err := parseLeafFilter(val)
			if err != nil {
				return q, err
			}
			q.waitConditions = append(q.waitConditions, node)
			q.hasWait = true

		case "waitconditionand", "waitconditionor":
			op := "and"
			if key == "waitconditionor" {
				op = "or"
			}
			var err error
			q.waitConditions, err = combineFilterStack(q.waitConditions, op, val)
			if err != nil {
				return q, err
			}

		case "waitconditionnegate":
			if val != "" {
				return q, badQuery("WaitConditionNegate header takes no argument, got %q", val)
			}
			var err error
			q.waitConditions, err = negateFilterStack(q.waitConditions, "WaitConditionNegate")
			if err != nil {
				return q, err
			}

		case "waittimeout":
			ms, err := strconv.ParseInt(val, 10, 64)
			if err != nil || ms < 0 {
				return q, badQuery("invalid WaitTimeout %q (expected non-negative milliseconds)", val)
			}
			d := time.Duration(ms) * time.Millisecond
			if d > maxWaitTimeout {
				d = maxWaitTimeout
			}
			q.waitTimeout = d
			q.hasWaitTimeout = true
			q.hasWait = true

		case "sort":
			if len(q.sorts) >= maxQueryColumns {
				return q, badQuery("too many Sort headers (max %d)", maxQueryColumns)
			}
			sp, err := parseSortHeader(val)
			if err != nil {
				return q, err
			}
			q.sorts = append(q.sorts, sp)

		case "limit":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return q, badQuery("invalid limit %q", val)
			}
			q.limit = n

		case "offset":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return q, badQuery("invalid offset %q", val)
			}
			q.offset = n

		case "separators":
			seps, err := parseSeparatorsHeader(val)
			if err != nil {
				return q, err
			}
			q.hasSeparators = true
			q.separators = seps

		case "outputformat":
			fmtVal := strings.ToLower(val)
			switch fmtVal {
			case "json", "csv", "wrapped_json", "python3":
				q.outputFormat = fmtVal
			default:
				return q, badQuery("unsupported OutputFormat %q (supported: json, csv, wrapped_json, python3)", val)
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

		case "negate":
			if val != "" {
				return q, badQuery("Negate header takes no argument, got %q", val)
			}
			var err error
			q.filters, err = negateFilterStack(q.filters, "Negate")
			if err != nil {
				return q, err
			}

		default:
			return q, badQuery("unsupported livestatus header %q", key)
		}
	}
	if q.table == "" && q.commandLine == "" {
		return q, badQuery("empty livestatus query")
	}
	return q, nil
}

func syncStatsStackOp(specs []statsAggSpec, filterStack []filterNode) []statsAggSpec {
	out := make([]statsAggSpec, 0, len(specs)+len(filterStack))
	for _, sp := range specs {
		if sp.fn != "" {
			out = append(out, sp)
		}
	}
	for _, f := range filterStack {
		out = append(out, statsAggSpec{filter: f})
	}
	return out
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
	case "=", "==", "!=", "=~", "!=~", "<", "<=", ">", ">=":
		lf := leafFilter{field: field, op: op, value: val}
		if wf, errW := strconv.ParseFloat(val, 64); errW == nil {
			lf.wantFloat = wf
			lf.hasFloat = true
		}
		if wi, errI := strconv.ParseInt(val, 10, 64); errI == nil && strconv.FormatInt(wi, 10) == val {
			lf.wantInt = wi
			lf.hasCanonicalInt = true
		}
		return lf, nil
	case "~", "!~", "~~", "!~~":
		if len(val) > maxFilterRegexLen {
			return leafFilter{}, badQuery("filter regex exceeds maximum length of %d characters", maxFilterRegexLen)
		}
		pattern := val
		if op == "~~" || op == "!~~" {
			pattern = "(?i)" + val
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return leafFilter{}, badQuery("invalid filter regex %q: %v", val, err)
		}
		return leafFilter{field: field, op: op, value: val, re: re}, nil
	default:
		return leafFilter{}, badQuery("unsupported filter operator %q", op)
	}
}

func negateFilterStack(stack []filterNode, header string) ([]filterNode, error) {
	if len(stack) == 0 {
		return nil, badQuery("%s: no filter to negate", header)
	}
	last := len(stack) - 1
	if nf, ok := stack[last].(notFilter); ok {
		stack[last] = nf.node
		return stack, nil
	}
	stack[last] = notFilter{node: stack[last]}
	return stack, nil
}

func parseSortHeader(raw string) (sortSpec, error) {
	fields := strings.Fields(raw)
	if len(fields) == 0 || len(fields) > 2 {
		return sortSpec{}, badQuery("invalid Sort header %q: expected <column> [asc|desc]", raw)
	}
	sp := sortSpec{column: strings.ToLower(fields[0])}
	if len(fields) == 2 {
		switch strings.ToLower(fields[1]) {
		case "asc":
			sp.desc = false
		case "desc":
			sp.desc = true
		default:
			return sortSpec{}, badQuery("invalid Sort direction %q (expected asc or desc)", fields[1])
		}
	}
	return sp, nil
}

func parseSeparatorsHeader(raw string) ([4]byte, error) {
	var seps [4]byte
	fields := strings.Fields(raw)
	if len(fields) != 4 {
		return seps, badQuery("invalid Separators header %q: expected 4 ASCII codes (<dataset> <field> <list> <hostsvc>)", raw)
	}
	for i, f := range fields {
		n, err := strconv.Atoi(f)
		if err != nil || n < 0 || n > 127 {
			return seps, badQuery("invalid Separators ASCII code %q (expected 0..127)", f)
		}
		seps[i] = byte(n)
	}
	return seps, nil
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
