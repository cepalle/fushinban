// SPDX-License-Identifier: AGPL-3.0-or-later

package nagfmt

import (
	"cmp"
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
	output := []string{cmp.Or(n.PluginOutput, n.Output)}
	switch n.NotificationType {
	case domain.NotificationProblem, domain.NotificationRecovery, "":
	case domain.NotificationAcknowledgement, domain.NotificationCustom:
		output = append(output, n.Author, n.Comment)
		fallthrough
	default:
		state = strings.ReplaceAll(strings.ToUpper(n.NotificationType), "_", "") + " (" + state + ")"
	}
	fields := append([]string{n.ContactName}, about(n.HostName, n.ServiceDesc, append([]string{state, n.CommandName}, output...)...)...)
	return line(n.ObjectType, n.ServiceDesc, "NOTIFICATION", fields...)
}

// EventHandler describes the run of an event handler.
func EventHandler(n *domain.NotificationLogEntry) string {
	stateType, attempt := AlertState(n)
	text := line(n.ObjectType, n.ServiceDesc, "EVENT HANDLER", about(n.HostName, n.ServiceDesc,
		strings.ToUpper(n.State), stateType.String(), fmt.Sprint(attempt), cmp.Or(n.Command, n.CommandName))...)
	if n.Global {
		return "GLOBAL " + text
	}
	return text
}

// AlertState returns the state type and the attempt an alert was about. Those recorded before
// they were kept count as the usual case.
func AlertState(n *domain.NotificationLogEntry) (domain.StateType, int) {
	if n.Attempt == 0 {
		return domain.StateHard, 1
	}
	return n.StateType, n.Attempt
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
// Nagios takes an object never checked for a healthy one that says nothing.
func HostState(when string, h *domain.HostStatus) string {
	if h.State == domain.HostPending {
		return when + " " + line(domain.ObjectHost, "", "STATE", h.Name, domain.HostUp.String(), "HARD", "1", "")
	}
	output := h.Output
	if h.LastCheck == nil {
		output = "" // the state is the initial_state
	}
	return when + " " + line(domain.ObjectHost, "", "STATE",
		h.Name, h.State.String(), h.StateType.String(), fmt.Sprint(h.Attempt), output)
}

// ServiceState is HostState for a service.
func ServiceState(when string, s *domain.ServiceStatus) string {
	if s.State == domain.ServicePending {
		return when + " " + line(domain.ObjectService, s.Description, "STATE",
			s.HostName, s.Description, domain.ServiceOK.String(), "HARD", "1", "")
	}
	output := s.Output
	if s.LastCheck == nil {
		output = ""
	}
	return when + " " + line(domain.ObjectService, s.Description, "STATE",
		s.HostName, s.Description, s.State.String(), s.StateType.String(), fmt.Sprint(s.Attempt), output)
}
