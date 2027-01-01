// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/nagcgi"
	"github.com/cepalle/fushinban/internal/redact"
	"github.com/cepalle/fushinban/internal/sla"
	"github.com/cepalle/fushinban/internal/store"
)

// cgiHistory reads for the pages of Nagios what a user may see of the past.
type cgiHistory struct {
	server *Server
	scope  *catalog.Scope
	role   string
}

var _ nagcgi.History = cgiHistory{}

func (h cgiHistory) filter(t nagcgi.Target, p sla.Period) store.HistoryFilter {
	f := reportTarget{host: t.Host, service: t.Service}.history(h.scope, p)
	if t.HardOnly {
		f.StateType = "hard"
	}
	return f
}

func (h cgiHistory) EachStateChange(ctx context.Context, t nagcgi.Target, p sla.Period, fn func(*domain.StateHistoryEntry) error) error {
	return h.server.historyStore.EachStateChange(ctx, h.filter(t, p), func(e *domain.StateHistoryEntry) error {
		if isViewerRole(h.role) {
			shown := *e
			shown.Output = redact.SecretOutputString(e.Output)
			e = &shown
		}
		return fn(e)
	})
}

func (h cgiHistory) LastStateChanges(ctx context.Context, t nagcgi.Target, before time.Time) ([]domain.StateHistoryEntry, error) {
	f := h.filter(t, sla.Period{})
	f.From, f.To = nil, nil
	rows, err := h.server.historyStore.LastStateChanges(ctx, f, before)
	return redactStateHistoryForRole(rows, h.role), err
}

func (h cgiHistory) LatestStateChanges(ctx context.Context, t nagcgi.Target, p sla.Period, limit int) ([]domain.StateHistoryEntry, bool, error) {
	rows, more, err := store.Latest(ctx, h.filter(t, p), limit, h.server.store.ListStateHistoryKeyset)
	return redactStateHistoryForRole(rows, h.role), more, err
}

func (h cgiHistory) Notifications(ctx context.Context, t nagcgi.Target, p sla.Period, limit int) ([]domain.NotificationLogEntry, bool, error) {
	rows, more, err := store.Latest(ctx, h.filter(t, p), limit, h.server.store.ListNotificationsKeyset)
	return redactNotificationsForRole(rows, h.role), more, err
}

// Commands finds the commands in the audit log, where the interface writes those it takes.
// Audit log entries are restricted to admin users, matching GET /api/v1/history?type=audit.
func (h cgiHistory) Commands(ctx context.Context, p sla.Period, limit int) ([]domain.ExternalCommandLog, bool, error) {
	if !isAdminRole(h.role) {
		return nil, false, nil
	}
	filter := store.HistoryFilter{From: &p.From, To: &p.To}
	rows, more, err := store.Latest(ctx, filter, limit, h.server.store.ListAuditKeyset)
	if err != nil {
		return nil, false, err
	}
	var out []domain.ExternalCommandLog
	for i := range rows {
		var details struct {
			Command string `json:"command"`
		}
		if rows[i].Action != rawCommandAction || json.Unmarshal(rows[i].Details, &details) != nil {
			continue
		}
		out = append(out, domain.ExternalCommandLog{Line: details.Command, OccurredAt: rows[i].OccurredAt})
	}
	return out, more, nil
}

func (h cgiHistory) Downtimes(ctx context.Context, t nagcgi.Target) ([]domain.Downtime, error) {
	rows, err := h.server.opStore.ListDowntimes(ctx, t.Host, t.Service, false)
	if err != nil {
		return nil, err
	}
	rows = slices.DeleteFunc(rows, func(d domain.Downtime) bool { return !h.scope.Allows(d.ObjectType, d.HostName, d.ServiceDesc) })
	return redactDowntimesForRole(rows, h.role), nil
}

func (h cgiHistory) Availability(ctx context.Context, t nagcgi.Target, p sla.Period, includeSoft bool, prepare func(*sla.Meter)) ([]sla.Availability, error) {
	return h.server.measureAvailability(ctx, h.scope, reportTarget{host: t.Host, service: t.Service}, p,
		measuring{includeSoft: includeSoft, ofHosts: true, prepare: prepare})
}
