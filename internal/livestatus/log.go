// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/nagfmt"
	"github.com/cepalle/fushinban/internal/redact"
	"github.com/cepalle/fushinban/internal/store"
)

// Classes of the `log` table, as MK Livestatus numbers them.
const (
	logClassAlert        = 1
	logClassNotification = 3
)

// queryLogTable merges state changes, notifications and downtimes, latest first.
func queryLogTable(ctx context.Context, st QueryStore, q parsedQuery, role string, redactViewer bool, col *recordCollector) ([]string, error) {
	defaultCols := []string{
		"time", "type", "host_name", "service_description", "state", "state_type", "attempt", "plugin_output",
	}
	limit := col.maxLogRows
	if len(q.filters) == 0 && col.earlyLimit > 0 {
		limit = min(limit, col.earlyLimit)
	}
	w := historyWindowOf(q.filters)
	filter := w.filter(col)
	if w.until != nil {
		wholeSecond := w.until.Add(time.Second)
		filter.To = &wholeSecond
	}
	states, moreStates, err := store.Latest(ctx, filter, limit, st.ListStateHistoryKeyset)
	if err != nil {
		return nil, err
	}
	notifications, moreNotifications, err := store.Latest(ctx, filter, limit, st.ListNotificationsKeyset)
	if err != nil {
		return nil, err
	}
	downtimes, err := st.ListDowntimes(ctx, "", "", false)
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(states)+len(notifications)+len(downtimes))
	for i := range states {
		records = append(records, stateLogRecord(&states[i]))
	}
	for i := range notifications {
		if redactViewer {
			notifications[i].Command = "" // its arguments may hold passwords
			notifications[i].CommandName = redact.SecretString(notifications[i].CommandName)
		} else if role != "admin" {
			// Redact secret !args and credential flags in event-handler commands for non-admin operators.
			notifications[i].Command = redact.SecretString(notifications[i].Command)
			notifications[i].CommandName = redact.SecretString(notifications[i].CommandName)
		}
		records = append(records, notificationLogRecord(&notifications[i]))
	}
	for i := range downtimes {
		if d := &downtimes[i]; col.scope.Allows(d.ObjectType, d.HostName, d.ServiceDesc) {
			if rec := downtimeLogRecord(d); rec != nil {
				records = append(records, rec)
			}
		}
	}
	slices.SortStableFunc(records, func(a, b map[string]any) int {
		return cmp.Compare(b["time"].(int64), a["time"].(int64)) //nolint:errcheck // always set by newLogRecord
	})
	if moreStates || moreNotifications || len(records) > limit {
		if len(q.statsSpecs) > 0 {
			return nil, &QueryError{
				Code:    http.StatusRequestEntityTooLarge,
				Message: fmt.Sprintf("more than %d log entries to count: filter on a shorter time, or on a host", limit),
			}
		}
		records = records[:min(limit, len(records))]
	}
	return defaultCols, col.collectAll(records, redactViewer)
}

// newLogRecord returns a row of the `log` table with every column set. message is the line of
// nagios.log for the event, without its time.
func newLogRecord(id int64, at time.Time, class int, kind string, objType domain.ObjectType, host, desc, output, message string) map[string]any {
	prefix := "HOST "
	if objType == domain.ObjectService || desc != "" {
		objType, prefix = domain.ObjectService, "SERVICE "
	}
	ts := int64(0)
	if !at.IsZero() {
		ts = at.Unix()
	}
	return map[string]any{
		"id":                  id,
		"time":                ts,
		"occurred_at":         at,
		"class":               class,
		"object_type":         string(objType),
		"type":                prefix + kind,
		"host_name":           host,
		"service_desc":        desc,
		"service_description": desc,
		"state":               "",
		"state_type":          "",
		"attempt":             0,
		"contact_name":        "",
		"command_name":        "",
		"output":              output,
		"plugin_output":       output,
		"message":             nagfmt.Stamped(at, message),
	}
}

func stateLogRecord(e *domain.StateHistoryEntry) map[string]any {
	rec := newLogRecord(e.ID, e.OccurredAt, logClassAlert, "ALERT",
		e.ObjectType, e.HostName, e.ServiceDesc, e.Output, nagfmt.StateAlert(e))
	rec["state"], rec["state_type"], rec["attempt"] = e.State, e.StateType.String(), e.Attempt
	return rec
}

// notificationLogRecord describes a notification, or an event handler: the store keeps both
// together.
func notificationLogRecord(n *domain.NotificationLogEntry) map[string]any {
	class, kind, message := logClassNotification, "NOTIFICATION", ""
	if n.NotificationType == domain.NotificationEventHandler {
		class, kind, message = logClassAlert, "EVENT HANDLER", nagfmt.EventHandler(n)
	} else {
		message = nagfmt.Notification(n)
	}
	rec := newLogRecord(n.ID, n.OccurredAt, class, kind, n.ObjectType, n.HostName, n.ServiceDesc, cmp.Or(n.PluginOutput, n.Output), message)
	stateType, attempt := nagfmt.AlertState(n)
	rec["state"], rec["state_type"], rec["attempt"] = n.State, stateType.String(), attempt
	rec["contact_name"], rec["command_name"] = n.ContactName, n.CommandName
	return rec
}

// downtimeLogRecord tells the last thing that happened to a downtime, or returns nil when it
// never started or when it was cancelled is not known.
func downtimeLogRecord(d *domain.Downtime) map[string]any {
	text, at := nagfmt.DowntimeAlert(d)
	if text == "" || at.IsZero() {
		return nil
	}
	return newLogRecord(0, at, logClassAlert, "DOWNTIME ALERT", d.ObjectType, d.HostName, d.ServiceDesc, d.Comment, text)
}
