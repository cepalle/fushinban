// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"fmt"
	"strings"

	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/textenc"
)

func buildDowntimesQuery(f store.DowntimeFilter) (string, []any, bool) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	pg := textenc.SanitizeUTF8
	if f.HostName != "" {
		conds = append(conds, "host_name = "+arg(pg(f.HostName)))
	}
	if f.ServiceDesc != "" {
		conds = append(conds, "service_desc = "+arg(pg(f.ServiceDesc)))
	}
	if f.ActiveOnly {
		conds = append(conds, downtimePendingSQL)
	}
	if cond := visibilityCondition("host_name", "service_desc", f.AllowedHosts, f.AllowedServices, arg); cond != "" {
		if cond == "FALSE" {
			return "", nil, true
		}
		conds = append(conds, cond)
	}
	sql := downtimeSelectSQL
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	if f.ActiveOnly {
		sql += " ORDER BY start_time ASC, id ASC LIMIT " + arg(store.ClampOperationalListLimit(f.Limit))
	} else {
		sql += " ORDER BY CASE WHEN " + downtimePendingSQL + " THEN 0 ELSE 1 END ASC, " +
			"CASE WHEN " + downtimePendingSQL + " THEN start_time END ASC, " +
			"start_time DESC, id ASC LIMIT " + arg(store.ClampOperationalListLimit(f.Limit))
	}
	return sql, args, false
}

func buildAcknowledgementsQuery(f store.AckFilter) (string, []any, bool) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	pg := textenc.SanitizeUTF8
	if f.HostName != "" {
		conds = append(conds, "host_name = "+arg(pg(f.HostName)))
	}
	if f.ServiceDesc != "" {
		conds = append(conds, "service_desc = "+arg(pg(f.ServiceDesc)))
	}
	if f.ActiveOnly {
		conds = append(conds, "active = TRUE AND (expires_at IS NULL OR expires_at > NOW())")
	}
	if cond := visibilityCondition("host_name", "service_desc", f.AllowedHosts, f.AllowedServices, arg); cond != "" {
		if cond == "FALSE" {
			return "", nil, true
		}
		conds = append(conds, cond)
	}
	sql := "SELECT id, object_type, host_name, service_desc, author, comment, sticky, persistent, notify, active, created_at, expires_at FROM acknowledgements"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += " ORDER BY created_at DESC, id ASC LIMIT " + arg(store.ClampOperationalListLimit(f.Limit))
	return sql, args, false
}

func buildCommentsQuery(f store.CommentFilter) (string, []any, bool) {
	var conds []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	pg := textenc.SanitizeUTF8
	if f.HostName != "" {
		conds = append(conds, "host_name = "+arg(pg(f.HostName)))
	}
	if f.ServiceDesc != "" {
		conds = append(conds, "service_desc = "+arg(pg(f.ServiceDesc)))
	}
	if cond := visibilityCondition("host_name", "service_desc", f.AllowedHosts, f.AllowedServices, arg); cond != "" {
		if cond == "FALSE" {
			return "", nil, true
		}
		conds = append(conds, cond)
	}
	sql := "SELECT id, object_type, host_name, service_desc, author, content, persistent, created_at FROM comments"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += " ORDER BY created_at DESC, id ASC LIMIT " + arg(store.ClampOperationalListLimit(f.Limit))
	return sql, args, false
}
