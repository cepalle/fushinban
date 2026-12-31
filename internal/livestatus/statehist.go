// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/redact"
	"github.com/cepalle/shinken-go/internal/store"
)

// historyWindow is what the filters of a query on the past tell the store: the period, in whole
// seconds, and the host. It may select more than the filters do.
type historyWindow struct {
	from, until *time.Time // both included
	host        string
}

func historyWindowOf(filters []filterNode) historyWindow {
	var w historyWindow
	for _, n := range filters {
		w.narrow(n)
	}
	return w
}

func (w *historyWindow) narrow(n filterNode) {
	switch n := n.(type) {
	case leafFilter:
		equal := n.op == "=" || n.op == "=="
		if n.field == "host_name" {
			if equal && w.host == "" {
				w.host = n.value
			}
			return
		}
		seconds, err := strconv.ParseInt(n.value, 10, 64)
		if err != nil {
			return
		}
		at := time.Unix(seconds, 0).UTC()
		if n.op == ">" {
			at = at.Add(time.Second)
		}
		switch {
		case (n.op == ">=" || n.op == ">") && (n.field == "time" || n.field == "from"):
			if w.from == nil || at.After(*w.from) {
				w.from = &at
			}
		case (n.op == "<=" || n.op == "<") && (n.field == "time" || n.field == "until"):
			if w.until == nil || at.Before(*w.until) {
				w.until = &at
			}
		}
	case compoundFilter:
		if n.op == "and" {
			for _, child := range n.nodes {
				w.narrow(child)
			}
		}
	}
}

// filter returns the filter that selects the window. The names of the stores are case-sensitive
// and those of a query are not, hence the search in place of a comparison.
func (w historyWindow) filter(col *recordCollector) store.HistoryFilter {
	return store.HistoryFilter{
		Query: w.host, From: w.from, To: w.until,
		AllowedHosts: col.scope.Hosts(), AllowedServices: col.scope.Services(),
	}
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

// queryStateHistTable tells how long hosts and services remained in each state. With a lower
// bound on the time, it starts with the state they were in then.
func queryStateHistTable(ctx context.Context, st QueryStore, q parsedQuery, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{"host_name", "service_description", "time", "state", "state_type", "duration", "duration_part", "log_output", "from", "until"}
	objects := make(map[domain.ServiceKey][]domain.StateHistoryEntry)
	count := 0
	add := func(e *domain.StateHistoryEntry) error {
		if count++; count > col.maxRows {
			return errTooManyRows(col.maxRows)
		}
		key := domain.ServiceKey{HostName: e.HostName, Description: e.ServiceDesc}
		objects[key] = append(objects[key], *e)
		return nil
	}
	w := historyWindowOf(q.filters)
	filter := w.filter(col)
	if w.from != nil {
		filter.From = nil
		initial, err := st.LastStateChanges(ctx, filter, *w.from)
		if err != nil {
			return nil, err
		}
		for i := range initial {
			initial[i].OccurredAt = *w.from
			if err := add(&initial[i]); err != nil {
				return nil, err
			}
		}
		filter.From = w.from
	}
	if err := st.EachStateChange(ctx, filter, add); err != nil {
		return nil, err
	}

	end := time.Now().UTC()
	if w.until != nil && w.until.Before(end) {
		end = *w.until
	}
	start := end
	keys := make([]domain.ServiceKey, 0, len(objects))
	for key, changes := range objects {
		keys = append(keys, key)
		if first := changes[0].OccurredAt; first.Before(start) {
			start = first
		}
	}
	if w.from != nil {
		start = *w.from
	}
	slices.SortFunc(keys, func(a, b domain.ServiceKey) int {
		return cmp.Or(cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.Description, b.Description))
	})

	records := make([]map[string]any, 0, count)
	for _, key := range keys {
		changes := objects[key]
		for i := range changes {
			e, until := &changes[i], end
			if i+1 < len(changes) {
				until = changes[i+1].OccurredAt
			}
			records = append(records, stateHistRecord(e, until, end.Sub(start), redactViewer))
		}
	}
	return defaultCols, col.collectAll(records, false)
}

// stateHistRecord returns the row of a state that lasted until a given time, in a query about a
// period of the given length.
func stateHistRecord(e *domain.StateHistoryEntry, until time.Time, period time.Duration, redactViewer bool) map[string]any {
	lasted := max(until.Sub(e.OccurredAt), 0)
	part := 0.0
	if period > 0 {
		part = lasted.Seconds() / period.Seconds()
	}
	out := e.Output
	if redactViewer {
		out = redact.SecretOutputString(out)
	}
	return map[string]any{
		"host_name":           e.HostName,
		"service_description": e.ServiceDesc,
		"time":                e.OccurredAt.Unix(),
		"state":               stateHistNumericState(e.ObjectType, e.State),
		"state_type":          boolInt(e.StateType == domain.StateHard),
		"duration":            int64(lasted.Seconds()),
		"duration_part":       part,
		"log_output":          out,
		"from":                e.OccurredAt.Unix(),
		"until":               e.OccurredAt.Add(lasted).Unix(),
	}
}
