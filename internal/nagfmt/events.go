// SPDX-License-Identifier: AGPL-3.0-or-later

package nagfmt

import (
	"fmt"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// line joins the fields of an event the way Nagios logs them: only the last may hold a ";".
func line(objType domain.ObjectType, desc, what string, fields ...string) string {
	prefix := "HOST "
	if isService(objType, desc) {
		prefix = "SERVICE "
	}
	last := len(fields) - 1
	for i, f := range fields {
		if i < last {
			fields[i] = field(f)
		} else {
			fields[i] = oneLine(f)
		}
	}
	return prefix + what + ": " + strings.Join(fields, ";")
}

// about names a host, or a service, at the head of the fields of an event.
func about(host, desc string, fields ...string) []string {
	if desc == "" {
		return append([]string{host}, fields...)
	}
	return append([]string{host, desc}, fields...)
}

// StateAlert describes a change of state.
func StateAlert(e *domain.StateHistoryEntry) string {
	return line(e.ObjectType, e.ServiceDesc, "ALERT", about(e.HostName, e.ServiceDesc,
		strings.ToUpper(e.State), e.StateType.String(), fmt.Sprint(e.Attempt), e.Output)...)
}

// Notification describes a notification sent to a contact.
func Notification(n *domain.NotificationLogEntry) string {
	state := strings.ToUpper(n.State)
	switch n.NotificationType {
	case domain.NotificationProblem, domain.NotificationRecovery, "":
	default:
		state = strings.ReplaceAll(strings.ToUpper(n.NotificationType), "_", "") + " (" + state + ")"
	}
	fields := append([]string{n.ContactName}, about(n.HostName, n.ServiceDesc, state, n.CommandName, n.Output)...)
	return line(n.ObjectType, n.ServiceDesc, "NOTIFICATION", fields...)
}

// EventHandler describes the run of an event handler, on a host or service that is in a given
// state type and attempt.
func EventHandler(n *domain.NotificationLogEntry, stateType domain.StateType, attempt int) string {
	return line(n.ObjectType, n.ServiceDesc, "EVENT HANDLER", about(n.HostName, n.ServiceDesc,
		strings.ToUpper(n.State), stateType.String(), fmt.Sprint(max(attempt, 1)), n.CommandName)...)
}

// DowntimeAlert describes the last thing that happened to a downtime, and tells when it did if
// that is known. It returns "" for a downtime that has not started, or never did.
func DowntimeAlert(d *domain.Downtime) (text string, at time.Time) {
	kind := "host"
	if isService(d.ObjectType, d.ServiceDesc) {
		kind = "service"
	}
	var what string
	switch {
	case d.Active:
		what = "STARTED; " + strings.ToUpper(kind[:1]) + kind[1:] + " has entered a period of scheduled downtime"
		at = d.StartTime
		if d.StartedAt != nil {
			at = *d.StartedAt
		}
	case d.StartedAt == nil:
		return "", time.Time{}
	case d.Cancelled:
		what = "CANCELLED; Scheduled downtime for " + kind + " has been cancelled."
	default:
		what = "STOPPED; " + strings.ToUpper(kind[:1]) + kind[1:] + " has exited from a period of scheduled downtime"
		at = d.ExpiresAt()
	}
	return line(d.ObjectType, d.ServiceDesc, "DOWNTIME ALERT", about(d.HostName, d.ServiceDesc, what)...), at
}

// HostState and ServiceState describe a current state; when is "INITIAL" or "CURRENT".
func HostState(when string, h *domain.HostStatus) string {
	return when + " " + line(domain.ObjectHost, "", "STATE",
		h.Name, h.State.String(), h.StateType.String(), fmt.Sprint(h.Attempt), h.Output)
}

// ServiceState is HostState for a service.
func ServiceState(when string, s *domain.ServiceStatus) string {
	return when + " " + line(domain.ObjectService, s.Description, "STATE",
		s.HostName, s.Description, s.State.String(), s.StateType.String(), fmt.Sprint(s.Attempt), s.Output)
}
