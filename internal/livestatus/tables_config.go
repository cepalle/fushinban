// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"sort"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/redact"
)

// CatalogProvider is implemented by stores that know the compiled configuration. It feeds the
// `contacts`, `contactgroups`, `commands` and `timeperiods` tables, the contacts of hosts and
// services, the settings in `status`, and tells what an AuthUser may see. Without it those
// tables are empty and an AuthUser sees nothing.
type CatalogProvider interface {
	Catalog(ctx context.Context) (*catalog.Catalog, error)
}

func queryContactsTable(col *recordCollector) ([]string, error) {
	defaultCols := []string{"name", "alias", "email", "pager", "host_notifications_enabled", "service_notifications_enabled"}
	cat, err := col.catalog()
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(cat.Contacts()))
	for _, c := range cat.Contacts() {
		if !col.scope.Unrestricted() && c.Name != col.scope.Contact() {
			continue
		}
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
			"can_submit_commands":           boolInt(c.CanSubmitCommands == nil || *c.CanSubmitCommands),
		})
	}
	return defaultCols, col.collectAll(records, false)
}

func queryContactGroupsTable(col *recordCollector) ([]string, error) {
	defaultCols := []string{"name", "alias", "members"}
	cat, err := col.catalog()
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(cat.ContactGroups()))
	for _, g := range cat.ContactGroups() {
		if !col.scope.Unrestricted() && !cat.InGroup(col.scope.Contact(), g.Name) {
			continue
		}
		records = append(records, map[string]any{
			"name":    g.Name,
			"alias":   g.Alias,
			"members": cat.Members(g.Name),
		})
	}
	return defaultCols, col.collectAll(records, false)
}

func queryCommandsTable(role string, col *recordCollector) ([]string, error) {
	defaultCols := []string{"name", "line"}
	cat, err := col.catalog()
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(cat.Commands()))
	for _, c := range cat.Commands() {
		line := c.CommandLine
		switch {
		case role == "admin" || line == "":
		case role == "operator":
			line = redact.SecretString(line)
		default:
			line = "[REDACTED]"
		}
		records = append(records, map[string]any{
			"name": c.Name,
			"line": line,
		})
	}
	return defaultCols, col.collectAll(records, false)
}

func queryTimePeriodsTable(col *recordCollector) ([]string, error) {
	defaultCols := []string{"name", "alias", "in"}
	cat, err := col.catalog()
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(cat.TimePeriods()))
	for _, p := range cat.TimePeriods() {
		records = append(records, map[string]any{
			"name":    p.Name,
			"alias":   p.Alias,
			"in":      1,
			"exclude": p.Exclude,
		})
	}
	return defaultCols, col.collectAll(records, false)
}

func queryColumnsTable(col *recordCollector) ([]string, error) {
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
