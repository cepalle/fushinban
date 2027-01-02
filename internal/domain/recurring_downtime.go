// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import "time"

// Target types supported by recurring maintenance schedules.
const (
	RecurringTargetHost         = "host"
	RecurringTargetService      = "service"
	RecurringTargetHostgroup    = "hostgroup"
	RecurringTargetServicegroup = "servicegroup"
	RecurringTargetRealm        = "realm"
)

// Recurrence patterns supported by recurring maintenance schedules.
const (
	ScheduleKindDaily   = "daily"
	ScheduleKindWeekly  = "weekly"
	ScheduleKindMonthly = "monthly"
)

// RecurringDowntime models a first-class recurring maintenance schedule that is
// periodically materialized into concrete Downtime windows by the Broker.
type RecurringDowntime struct {
	ID              string      `json:"id"`
	Name            string      `json:"name"`
	TargetType      string      `json:"target_type"`
	HostName        string      `json:"host_name,omitempty"`
	ServiceDesc     string      `json:"service_desc,omitempty"`
	TargetName      string      `json:"target_name,omitempty"`
	IncludeServices bool        `json:"include_services,omitempty"`
	ScheduleKind    string      `json:"schedule_kind"`
	Weekdays        []int       `json:"weekdays,omitempty"`
	DayOfMonth      int         `json:"day_of_month,omitempty"`
	StartHour       int         `json:"start_hour"`
	StartMinute     int         `json:"start_minute"`
	DurationMinutes int         `json:"duration_minutes"`
	Timezone        string      `json:"timezone"`
	Fixed           bool        `json:"fixed"`
	Comment         string      `json:"comment"`
	Author          string      `json:"author"`
	Enabled         bool        `json:"enabled"`
	NextOccurrences []time.Time `json:"next_occurrences,omitempty"`
	CreatedAt       time.Time   `json:"created_at"`
	UpdatedAt       time.Time   `json:"updated_at"`
}

// Clone returns a deep copy of RecurringDowntime.
func (r RecurringDowntime) Clone() RecurringDowntime {
	cp := r
	cp.Weekdays = CloneInts(r.Weekdays)
	cp.NextOccurrences = cloneSlice(r.NextOccurrences)
	return cp
}
