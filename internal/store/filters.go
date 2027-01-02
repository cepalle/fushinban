// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

// Visibility is the set of objects a filter lets through: the allowed hosts with their services,
// and the allowed services.
type Visibility struct {
	restricted bool
	hosts      map[string]struct{}
	services   map[domain.ServiceKey]struct{}
}

// VisibilityOf reads the AllowedHosts and AllowedServices of a filter. Nothing is hidden when
// both are nil.
func VisibilityOf(hosts []string, services []domain.ServiceKey) Visibility {
	v := Visibility{restricted: hosts != nil || services != nil}
	if len(hosts) > 0 {
		v.hosts = make(map[string]struct{}, len(hosts))
		for _, h := range hosts {
			v.hosts[h] = struct{}{}
		}
	}
	if len(services) > 0 {
		v.services = make(map[domain.ServiceKey]struct{}, len(services))
		for _, k := range services {
			v.services[k] = struct{}{}
		}
	}
	return v
}

// Allows reports whether a host, or one of its services when desc is set, gets through.
func (v Visibility) Allows(host, desc string) bool {
	if !v.restricted {
		return true
	}
	if _, ok := v.hosts[host]; ok {
		return true
	}
	_, ok := v.services[domain.ServiceKey{HostName: host, Description: desc}]
	return ok
}

// Concerns reports whether f asks for the history of a host, or of one of its services when desc is
// set. What the user may see is another matter.
func (f *HistoryFilter) Concerns(host, desc string) bool {
	return (f.HostName == "" || host == f.HostName) &&
		(f.ServiceDesc == "" || desc == f.ServiceDesc) &&
		(!f.HostsOnly || desc == "")
}

// historyMatch holds what the filters of the three histories have in common, ready to compare.
type historyMatch struct {
	f       HistoryFilter
	query   string
	state   string
	visible Visibility
}

func newHistoryMatch(f HistoryFilter) historyMatch {
	return historyMatch{
		f:       f,
		query:   strings.ToLower(f.Query),
		state:   strings.TrimSpace(f.State),
		visible: VisibilityOf(f.AllowedHosts, f.AllowedServices),
	}
}

func (m *historyMatch) at(when time.Time) bool {
	return (m.f.From == nil || m.f.From.IsZero() || !when.Before(*m.f.From)) &&
		(m.f.To == nil || m.f.To.IsZero() || !when.After(*m.f.To))
}

func (m *historyMatch) object(host, desc string) bool {
	return m.f.Concerns(host, desc) && m.visible.Allows(host, desc)
}

func (m *historyMatch) text(fields ...string) bool {
	if m.query == "" {
		return true
	}
	for _, field := range fields {
		if strings.Contains(strings.ToLower(field), m.query) {
			return true
		}
	}
	return false
}

// MatchStateChange returns the test that f stands for on the state changes, or nil when nothing
// can match.
func MatchStateChange(f HistoryFilter) func(*domain.StateHistoryEntry) bool {
	m := newHistoryMatch(f)
	raw := strings.TrimSpace(f.StateType)
	want, known := ParseStateTypeFilter(raw)
	if raw != "" && !known {
		return nil
	}
	return func(e *domain.StateHistoryEntry) bool {
		return m.at(e.OccurredAt) && m.object(e.HostName, e.ServiceDesc) &&
			(m.state == "" || strings.EqualFold(e.State, m.state)) &&
			(raw == "" || e.StateType == want) &&
			m.text(e.HostName, e.ServiceDesc, e.Output)
	}
}

// MatchNotification returns the test that f stands for on the notifications.
func MatchNotification(f HistoryFilter) func(*NotificationLogEntry) bool {
	m := newHistoryMatch(f)
	return func(e *NotificationLogEntry) bool {
		return m.at(e.OccurredAt) && m.object(e.HostName, e.ServiceDesc) &&
			(m.state == "" || strings.EqualFold(e.State, m.state)) &&
			m.text(e.HostName, e.ContactName, e.Output)
	}
}

// MatchAudit returns the test that f stands for on the audit log.
func MatchAudit(f HistoryFilter) func(*domain.AuditEntry) bool {
	m := newHistoryMatch(f)
	return func(e *domain.AuditEntry) bool {
		return m.at(e.OccurredAt) && m.text(e.Actor, e.Action, e.Target)
	}
}

// ClampHistoryLimit returns the number of entries a page of history holds.
func ClampHistoryLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	return min(limit, 500)
}

// ClampOperationalListLimit bounds operational list queries (downtimes, comments,
// acknowledgements) to DefaultMaxOperationalListRows.
func ClampOperationalListLimit(limit int) int {
	if limit <= 0 {
		return DefaultMaxOperationalListRows
	}
	return min(limit, DefaultMaxOperationalListRows)
}
