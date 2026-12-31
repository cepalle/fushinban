// SPDX-License-Identifier: AGPL-3.0-or-later

package nagjson

import (
	"cmp"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/sla"
)

// The codes of archivejson.cgi, which are not those of statusjson.cgi.
var (
	archivedObjectTypes = names{{"none", 0}, {"host", 1}, {"service", 2}}
	archivedStateTypes  = names{{"hard", 1}, {"soft", 2}, {"nodata", 4}}
	archivedStates      = names{
		{"nodata", 0},
		{"up", 1}, {"down", 2}, {"unreachable", 4},
		{"ok", 8}, {"warning", 16}, {"critical", 32}, {"unknown", 64},
	}
	archivedNotifications = names{
		{"nodata", 0},
		{"down", 1}, {"unreachable", 2}, {"recovery", 4}, {"hostcustom", 8}, {"hostack", 16},
		{"hostflapstart", 32}, {"hostflapstop", 64},
		{"critical", 128}, {"warning", 256}, {"recovery", 512}, {"custom", 1024}, {"serviceack", 2048},
		{"serviceflapstart", 4096}, {"serviceflapstop", 8192}, {"unknown", 16384},
	}
)

// StateCode returns the number of the state of a host or of a service in the archives: 0 for one
// that tells nothing, such as pending.
func StateCode(state string) int {
	code, _ := archivedStates.value(strings.ToLower(state))
	return code
}

// StateName returns the state that has a number, or "".
func StateName(code int) string {
	for _, state := range archivedStates {
		if code != 0 && state.value == code {
			return strings.ToUpper(state.name)
		}
	}
	return ""
}

// Alert returns a state change.
func (f Format) Alert(e *domain.StateHistoryEntry) Object {
	stateType := 2
	if e.StateType == domain.StateHard {
		stateType = 1
	}
	o := f.about(e.ObjectType, e.HostName, e.ServiceDesc)
	o["timestamp"] = Time(&e.OccurredAt)
	o["state_type"] = f.enum(stateType, archivedStateTypes)
	o["state"] = f.enum(StateCode(e.State), archivedStates)
	o["plugin_output"] = e.Output
	return o
}

// StateChanges returns the state changes of an object, between those that tell the state it was
// in when the period starts and ends. initial is "" when that is not known.
func (f Format) StateChanges(o sla.Object, p sla.Period, initial string, changes []domain.StateHistoryEntry) []Object {
	kind := "Service"
	if o.Type == domain.ObjectHost {
		kind = "Host"
	}
	pseudo := func(at time.Time, state, which string) Object {
		return f.Alert(&domain.StateHistoryEntry{
			ObjectType: o.Type, HostName: o.HostName, ServiceDesc: o.ServiceDesc, State: state,
			StateType: domain.StateHard, OccurredAt: at, Output: which + " " + kind + " Pseudo-State",
		})
	}
	out := make([]Object, 0, len(changes)+2)
	out = append(out, pseudo(p.From, initial, "Initial"))
	final := initial
	for i := range changes {
		out = append(out, f.Alert(&changes[i]))
		final = changes[i].State
	}
	return append(out, pseudo(p.To, final, "Final"))
}

// Notification returns a notification.
func (f Format) Notification(n *domain.NotificationLogEntry) Object {
	o := f.about(n.ObjectType, n.HostName, n.ServiceDesc)
	o["timestamp"] = Time(&n.OccurredAt)
	o["contact"] = n.ContactName
	o["notification_type"] = f.enum(NotificationCode(n), archivedNotifications)
	o["method"] = n.CommandName
	o["message"] = cmp.Or(n.PluginOutput, n.Output) // the oldest rows only have the second
	return o
}

// NotificationCode returns the number of the type of a notification: 0 for those that Nagios does
// not count, such as downtimes.
func NotificationCode(n *domain.NotificationLogEntry) int {
	host := !isService(n.ObjectType, n.ServiceDesc)
	pick := func(forHost, forService int) int {
		if host {
			return forHost
		}
		return forService
	}
	switch n.NotificationType {
	case domain.NotificationRecovery:
		return pick(4, 512)
	case domain.NotificationAcknowledgement:
		return pick(16, 2048)
	case domain.NotificationFlappingStart:
		return pick(32, 4096)
	case domain.NotificationFlappingStop:
		return pick(64, 8192)
	case domain.NotificationCustom:
		return pick(8, 1024)
	case domain.NotificationProblem:
		code, _ := archivedNotifications.value(strings.ToLower(n.State))
		return code
	}
	return 0
}

func (f Format) about(objType domain.ObjectType, host, description string) Object {
	if isService(objType, description) {
		return Object{"object_type": f.enum(2, archivedObjectTypes), "host_name": host, "description": description}
	}
	return Object{"object_type": f.enum(1, archivedObjectTypes), "name": host}
}

// Availability returns the time an object spent in each state.
func (f Format) Availability(a *sla.Availability) Object {
	o := Object{
		"time_indeterminate_nodata":     f.duration(a.IndeterminateSecs),
		"time_indeterminate_notrunning": f.duration(0), // not told apart from the time without data
	}
	if a.ObjectType == domain.ObjectHost {
		o["name"] = a.HostName
	} else {
		o["host_name"], o["description"] = a.HostName, a.ServiceDesc
	}
	for state, seconds := range a.StateSeconds {
		o["time_"+strings.ToLower(state)] = f.duration(seconds)
	}
	for state, seconds := range a.PlannedSeconds {
		o["scheduled_time_"+strings.ToLower(state)] = f.duration(seconds)
	}
	return o
}
