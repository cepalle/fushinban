// SPDX-License-Identifier: AGPL-3.0-or-later

package nagjson

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
)

const defaultIntervalLength = 60 // seconds, as in Nagios

// optionTypes names the bits of the options. As in Nagios, some mean one thing for hosts and
// another for services.
var optionTypes = names{
	{"up", 1 << 0},
	{"down", 1 << 1},
	{"unreachable", 1 << 2},
	{"ok", 1 << 0},
	{"unknown", 1 << 3},
	{"warning", 1 << 1},
	{"critical", 1 << 2},
	{"recovery", 1 << 0},
	{"pending", 1 << 10},
	{"flapping", 1 << 11},
	{"downtime", 1 << 12},
}

var (
	hostOptions    = map[string]string{"o": "up", "d": "down", "u": "unreachable", "r": "recovery", "p": "pending", "f": "flapping", "s": "downtime"}
	serviceOptions = map[string]string{"o": "ok", "w": "warning", "u": "unknown", "c": "critical", "r": "recovery", "p": "pending", "f": "flapping", "s": "downtime"}
)

// options returns the option letters of a directive as a mask.
func (f Format) options(letters []string, meaning map[string]string) any {
	bits := 0
	for _, letter := range letters {
		letter = strings.ToLower(strings.TrimSpace(letter))
		if letter == "a" || letter == "all" {
			for _, name := range meaning {
				bit, _ := optionTypes.value(name)
				bits |= bit
			}
			continue
		}
		bit, _ := optionTypes.value(meaning[letter]) // "n", for none, has no bit
		bits |= bit
	}
	return f.mask(bits, optionTypes)
}

// chosenOptions is options for a directive that means all of them unless it is given.
func (f Format) chosenOptions(letters []string, meaning map[string]string) any {
	const all = -1
	if len(letters) == 0 {
		return f.mask(all, optionTypes)
	}
	return f.options(letters, meaning)
}

// Config answers the queries about the configuration.
type Config struct {
	format  Format
	objects *catalog.Objects
	unit    time.Duration // the length of a time unit of the configuration
}

// NewConfig returns the queries about a configuration, or about the part of it one may see.
func NewConfig(f Format, o *catalog.Objects) *Config {
	return &Config{
		format: f, objects: o,
		unit: time.Duration(cmp.Or(max(o.IntervalLength, 0), defaultIntervalLength)) * time.Second,
	}
}

// Hosts returns the hosts and their details, by name.
func (c *Config) Hosts(match func(*domain.Host) bool) *Table {
	children := make(map[string][]string)
	for i := range c.objects.Hosts {
		h := &c.objects.Hosts[i]
		for _, parent := range h.Parents {
			children[parent] = append(children[parent], h.Name)
		}
	}
	services := make(map[string][]string)
	for i := range c.objects.Services {
		s := &c.objects.Services[i]
		services[s.HostName] = append(services[s.HostName], s.Description)
	}
	t := &Table{}
	for i := range c.objects.Hosts {
		h := &c.objects.Hosts[i]
		if !match(h) {
			continue
		}
		t.add(h.Name, func() Object {
			o := c.monitored(&domain.Service{
				DisplayName: h.DisplayName, CheckCommand: h.CheckCommand, CheckPeriod: h.CheckPeriod,
				CheckInterval: h.CheckInterval, RetryInterval: h.RetryInterval, MaxCheckAttempts: h.MaxCheckAttempts,
				CheckFreshness: h.CheckFreshness, FreshnessThreshold: h.FreshnessThreshold,
				ActiveChecksEnabled: h.ActiveChecksEnabled, PassiveChecksEnabled: h.PassiveChecksEnabled,
				NotificationInterval: h.NotificationInterval, NotificationPeriod: h.NotificationPeriod,
				NotificationOptions: h.NotificationOptions, FirstNotifDelay: h.FirstNotifDelay,
				Contacts: h.Contacts, ContactGroups: h.ContactGroups,
				FlapDetectionEnabled: h.FlapDetectionEnabled, FlapDetectionOptions: h.FlapDetectionOptions,
				LowFlapThreshold: h.LowFlapThreshold, HighFlapThreshold: h.HighFlapThreshold,
				StalkingOptions: h.StalkingOptions, Importance: h.Importance, InitialState: h.InitialState,
				EventHandler: h.EventHandler, EventHandlerEnabled: h.EventHandlerEnabled,
				ObsessOver: h.ObsessOver, ProcessPerformanceData: h.ProcessPerformanceData,
				Notes: h.Notes, NotesURL: h.NotesURL, ActionURL: h.ActionURL,
				IconImage: h.IconImage, IconImageAlt: h.IconImageAlt, CustomVars: h.CustomVars,
				RetainStatusInformation: h.RetainStatusInformation, RetainNonStatusInformation: h.RetainNonStatusInformation,
			}, hostStates, hostOptions)
			o["name"] = h.Name
			o["display_name"] = cmp.Or(h.DisplayName, h.Name)
			o["alias"] = h.Alias
			o["address"] = h.Address
			o["parent_hosts"] = list(h.Parents)
			o["child_hosts"] = list(children[h.Name])
			o["services"] = list(services[h.Name])
			o["statusmap_image"] = h.StatusMapImage
			x, y, known := coordinates(h.Coords2D)
			o["have_2d_coords"] = known
			o["x_2d"], o["y_2d"] = x, y
			o["vrml_image"] = h.VRMLImage
			space, placed := domain.Coordinates(h.Coords3D)
			o["have_3d_coords"] = placed
			o["x_3d"], o["y_3d"], o["z_3d"] = space[0], space[1], space[2]
			o["should_be_drawn"] = true
			return o
		})
	}
	return t
}

func coordinates(raw string) (x, y int, known bool) {
	first, second, _ := strings.Cut(raw, ",")
	x, errX := strconv.Atoi(strings.TrimSpace(first))
	y, errY := strconv.Atoi(strings.TrimSpace(second))
	if errX != nil || errY != nil {
		return -1, -1, false
	}
	return x, y, true
}

// Services returns the services and their details, by host and description.
func (c *Config) Services(match func(*domain.Service) bool) *Table {
	children := make(map[domain.ServiceKey][]domain.ServiceKey)
	for i := range c.objects.Services {
		s := &c.objects.Services[i]
		for _, parent := range s.Parents {
			children[parent] = append(children[parent], domain.ServiceKey{HostName: s.HostName, Description: s.Description})
		}
	}
	t := &Table{nested: true}
	for i := range c.objects.Services {
		s := &c.objects.Services[i]
		if !match(s) {
			continue
		}
		t.addOn(s.HostName, s.Description, func() Object {
			o := c.monitored(s, serviceStates, serviceOptions)
			o["host_name"] = s.HostName
			o["description"] = s.Description
			o["display_name"] = cmp.Or(s.DisplayName, s.Description)
			o["parallelize"] = true
			o["is_volatile"] = s.IsVolatile
			o["notifications_enabled"] = s.NotificationsEnabled
			o["parents"] = serviceRefs(s.Parents)
			o["children"] = serviceRefs(children[domain.ServiceKey{HostName: s.HostName, Description: s.Description}])
			return o
		})
	}
	return t
}

func serviceRefs(keys []domain.ServiceKey) []Object {
	out := make([]Object, len(keys))
	for i, k := range keys {
		out[i] = Object{"host_name": k.HostName, "service_description": k.Description}
	}
	return out
}

// monitored returns the directives that hosts and services share.
func (c *Config) monitored(s *domain.Service, states names, options map[string]string) Object {
	f := c.format
	return Object{
		"check_command":                s.CheckCommand,
		"initial_state":                f.enum(initialState(s.InitialState, states), states),
		"check_interval":               c.units(s.CheckInterval),
		"retry_interval":               c.units(s.RetryInterval),
		"max_attempts":                 s.MaxCheckAttempts,
		"event_handler":                s.EventHandler,
		"contact_groups":               list(s.ContactGroups),
		"contacts":                     list(s.Contacts),
		"notification_interval":        c.units(s.NotificationInterval),
		"first_notification_delay":     c.units(s.FirstNotifDelay),
		"notifications_options":        f.options(s.NotificationOptions, options),
		"notification_period":          s.NotificationPeriod,
		"check_period":                 s.CheckPeriod,
		"flap_detection_enabled":       s.FlapDetectionEnabled,
		"low_flap_threshold":           s.LowFlapThreshold,
		"high_flap_threshold":          s.HighFlapThreshold,
		"flap_detection_options":       f.chosenOptions(s.FlapDetectionOptions, options),
		"stalking_options":             f.options(s.StalkingOptions, options),
		"check_freshness":              s.CheckFreshness,
		"freshness_threshold":          int64(s.FreshnessThreshold / time.Second),
		"process_performance_data":     orTrue(s.ProcessPerformanceData),
		"checks_enabled":               s.ActiveChecksEnabled,
		"accept_passive_checks":        s.PassiveChecksEnabled,
		"event_handler_enabled":        s.EventHandlerEnabled,
		"retain_status_information":    orTrue(s.RetainStatusInformation),
		"retain_nonstatus_information": orTrue(s.RetainNonStatusInformation),
		"obsess":                       s.ObsessOver,
		"hourly_value":                 s.Importance,
		"notes":                        s.Notes,
		"notes_url":                    s.NotesURL,
		"action_url":                   s.ActionURL,
		"icon_image":                   s.IconImage,
		"icon_image_alt":               s.IconImageAlt,
		"custom_variables":             customVariables(s.CustomVars),
	}
}

func initialState(raw string, states names) int {
	if raw == "" {
		return 0
	}
	for _, state := range states {
		if strings.HasPrefix(state.name, strings.ToLower(raw)) {
			return state.value
		}
	}
	return 0 // "o" of a host, which is up
}

func (c *Config) units(d time.Duration) float64 { return float64(d) / float64(c.unit) }

func orTrue(v *bool) bool { return v == nil || *v }

func customVariables(vars map[string]string) map[string]string {
	out := make(map[string]string, len(vars))
	for name, value := range vars {
		out[strings.TrimPrefix(name, "_")] = value
	}
	return out
}

// HostGroups returns the host groups and their details, by name.
func (c *Config) HostGroups(match func(*domain.HostGroup) bool) *Table {
	t := &Table{}
	for i := range c.objects.HostGroups {
		g := &c.objects.HostGroups[i]
		if !match(g) {
			continue
		}
		t.add(g.Name, func() Object {
			return Object{
				"group_name": g.Name, "alias": g.Alias, "members": list(g.Members),
				"contacts": list(g.Contacts), "contact_groups": list(g.ContactGroups),
				"notes": g.Notes, "notes_url": g.NotesURL, "action_url": g.ActionURL,
			}
		})
	}
	return t
}

// ServiceGroups returns the service groups and their details, by name.
func (c *Config) ServiceGroups(match func(*domain.ServiceGroup) bool) *Table {
	t := &Table{}
	for i := range c.objects.ServiceGroups {
		g := &c.objects.ServiceGroups[i]
		if !match(g) {
			continue
		}
		t.add(g.Name, func() Object {
			return Object{
				"group_name": g.Name, "alias": g.Alias, "members": serviceRefs(g.Members),
				"contacts": list(g.Contacts), "contact_groups": list(g.ContactGroups),
				"notes": g.Notes, "notes_url": g.NotesURL, "action_url": g.ActionURL,
			}
		})
	}
	return t
}

// ContactGroups returns the contact groups and their details, by name.
func (c *Config) ContactGroups(match func(*domain.ContactGroup) bool) *Table {
	t := &Table{}
	for i := range c.objects.ContactGroups {
		g := &c.objects.ContactGroups[i]
		if !match(g) {
			continue
		}
		t.add(g.Name, func() Object {
			return Object{"group_name": g.Name, "alias": g.Alias, "members": list(g.Members)}
		})
	}
	return t
}

// Contacts returns the contacts and their details, by name.
func (c *Config) Contacts(match func(*domain.Contact) bool) *Table {
	t := &Table{}
	for i := range c.objects.Contacts {
		ct := &c.objects.Contacts[i]
		if !match(ct) {
			continue
		}
		t.add(ct.Name, func() Object {
			return Object{
				"name":                          ct.Name,
				"alias":                         ct.Alias,
				"email":                         ct.Email,
				"pager":                         ct.Pager,
				"addresses":                     list(ct.Addresses),
				"host_notification_commands":    list(ct.HostNotificationCommands),
				"service_notification_commands": list(ct.ServiceNotificationCommands),
				"service_notification_options":  c.format.options(ct.ServiceNotificationOptions, serviceOptions),
				"host_notification_options":     c.format.options(ct.HostNotificationOptions, hostOptions),
				"host_notification_period":      ct.HostNotificationPeriod,
				"service_notification_period":   ct.ServiceNotificationPeriod,
				"host_notifications_enabled":    ct.HostNotificationsEnabled,
				"service_notifications_enabled": ct.ServiceNotificationsEnabled,
				"can_submit_commands":           orTrue(ct.CanSubmitCommands),
				"retain_status_information":     orTrue(ct.RetainStatusInformation),
				"retain_nonstatus_information":  orTrue(ct.RetainNonStatusInformation),
				"minimum_value":                 ct.MinimumImportance,
				"custom_variables":              customVariables(ct.CustomVars),
			}
		})
	}
	return t
}

// Commands returns the commands and their details, by name.
func (c *Config) Commands() *Table {
	t := &Table{}
	for i := range c.objects.Commands {
		cmd := &c.objects.Commands[i]
		t.add(cmd.Name, func() Object {
			return Object{"name": cmd.Name, "command_line": cmd.CommandLine}
		})
	}
	return t
}

// TimePeriods returns the time periods and their details, by name.
func (c *Config) TimePeriods() *Table {
	t := &Table{}
	for i := range c.objects.TimePeriods {
		p := &c.objects.TimePeriods[i]
		t.add(p.Name, func() Object {
			days := make(Object, len(p.Weekdays))
			for day, ranges := range p.Weekdays {
				days[day.String()] = timeRanges(ranges)
			}
			exceptions := make([]Object, len(p.Exceptions))
			for i := range p.Exceptions {
				exceptions[i] = dateRange(&p.Exceptions[i])
			}
			return Object{
				"name": p.Name, "alias": p.Alias, "days": days,
				"exceptions": exceptions, "exclusions": list(p.Exclude),
			}
		})
	}
	return t
}

func timeRanges(ranges []domain.TimeRange) []Object {
	out := make([]Object, len(ranges))
	for i, r := range ranges {
		out[i] = Object{"range_start": clock(r.StartMin), "range_end": clock(r.EndMin)}
	}
	return out
}

func clock(minutes int) string { return fmt.Sprintf("%02d:%02d:00", minutes/60, minutes%60) }

func dateRange(e *domain.DateException) Object {
	o := Object{"times": timeRanges(e.Ranges)}
	if e.SkipInterval > 0 {
		o["skip_interval"] = e.SkipInterval
	}
	date := func(year int, month time.Month, day int) string {
		return fmt.Sprintf("%4d-%02d-%02d", year, int(month), day)
	}
	switch e.Kind {
	case domain.DateExceptionExactDate:
		o["type"] = "DATERANGE_CALENDAR_DATE"
		o["date"] = date(e.Year, e.Month, e.Day)
	case domain.DateExceptionDateRange:
		o["type"] = "DATERANGE_CALENDAR_DATE"
		o["startdate"] = date(e.Year, e.Month, e.Day)
		o["enddate"] = date(e.EndYear, e.EndMonth, e.EndDay)
	case domain.DateExceptionMonthDay:
		o["type"] = "DATERANGE_MONTH_DATE"
		o["month"], o["day"] = e.Month.String(), e.Day
	case domain.DateExceptionMonthDayRange:
		o["type"] = "DATERANGE_MONTH_DATE"
		o["startmonth"], o["startday"] = e.Month.String(), e.Day
		o["endmonth"], o["endday"] = e.EndMonth.String(), e.EndDay
	case domain.DateExceptionDayOfMonth:
		o["type"] = "DATERANGE_MONTH_DAY"
		o["day"] = e.Day
	case domain.DateExceptionDayRange:
		o["type"] = "DATERANGE_MONTH_DAY"
		o["startday"], o["endday"] = e.Day, e.EndDay
	case domain.DateExceptionNthWeekday:
		o["type"] = "DATERANGE_MONTH_WEEK_DAY"
		o["month"], o["weekday"], o["weekdayoffset"] = e.Month.String(), e.Weekday.String(), e.Nth
	case domain.DateExceptionNthWeekdayRange:
		o["type"] = "DATERANGE_MONTH_WEEK_DAY"
		o["startmonth"], o["startweekday"], o["startweekdayoffset"] = e.Month.String(), e.Weekday.String(), e.Nth
		o["endmonth"], o["endweekday"], o["endweekdayoffset"] = e.EndMonth.String(), e.EndWeekday.String(), e.EndNth
	case domain.DateExceptionNthWeekdayRangeAnyMonth:
		o["type"] = "DATERANGE_WEEK_DAY"
		o["startweekday"], o["startweekdayoffset"] = e.Weekday.String(), e.Nth
		o["endweekday"], o["endweekdayoffset"] = e.EndWeekday.String(), e.EndNth
	case domain.DateExceptionNthWeekdayAnyMonth:
		o["type"] = "DATERANGE_WEEK_DAY"
		o["weekday"], o["weekdayoffset"] = e.Weekday.String(), e.Nth
	}
	return o
}

// HostDependencies returns a row for the notifications and another for the checks that each
// dependency holds back.
func (c *Config) HostDependencies(match func(master, dependent domain.ServiceKey) bool) *Table {
	t := &Table{}
	for i := range c.objects.HostDependencies {
		d := &c.objects.HostDependencies[i]
		if !match(domain.ServiceKey{HostName: d.HostName}, domain.ServiceKey{HostName: d.DependentHostName}) {
			continue
		}
		c.dependency(t, d.NotificationFailureCriteria, d.ExecutionFailureCriteria, hostOptions, func() Object {
			return Object{
				"dependent_host_name": d.DependentHostName, "host_name": d.HostName,
				"dependency_period": d.DependencyPeriod, "inherits_parent": d.InheritsParent,
			}
		})
	}
	return t
}

// ServiceDependencies is HostDependencies for services.
func (c *Config) ServiceDependencies(match func(master, dependent domain.ServiceKey) bool) *Table {
	t := &Table{}
	for i := range c.objects.ServiceDependencies {
		d := &c.objects.ServiceDependencies[i]
		if !match(
			domain.ServiceKey{HostName: d.HostName, Description: d.ServiceDescription},
			domain.ServiceKey{HostName: d.DependentHostName, Description: d.DependentServiceDescription},
		) {
			continue
		}
		c.dependency(t, d.NotificationFailureCriteria, d.ExecutionFailureCriteria, serviceOptions, func() Object {
			return Object{
				"dependent_host_name":           d.DependentHostName,
				"dependent_service_description": d.DependentServiceDescription,
				"host_name":                     d.HostName,
				"service_description":           d.ServiceDescription,
				"dependency_period":             d.DependencyPeriod,
				"inherits_parent":               d.InheritsParent,
			}
		})
	}
	return t
}

func (c *Config) dependency(t *Table, onNotification, onExecution []string, options map[string]string, base func() Object) {
	const notification, execution = 1, 2
	for _, failure := range []struct {
		kind     int
		criteria []string
	}{{notification, onNotification}, {execution, onExecution}} {
		if len(failure.criteria) == 0 || slices.Contains(failure.criteria, "n") { // never holds back
			continue
		}
		t.add("", func() Object {
			o := base()
			o["dependency_type"] = failure.kind
			o["failure_options"] = c.format.options(failure.criteria, options)
			return o
		})
	}
}

// HostEscalations returns the host escalations.
func (c *Config) HostEscalations(match func(*domain.HostEscalation) bool) *Table {
	t := &Table{}
	periods := make(map[string]string)
	for i := range c.objects.Hosts {
		periods[c.objects.Hosts[i].Name] = c.objects.Hosts[i].NotificationPeriod
	}
	for i := range c.objects.HostEscalations {
		e := &c.objects.HostEscalations[i]
		if match(e) {
			t.add("", func() Object { return c.escalation(e, periods[e.HostName], hostOptions) })
		}
	}
	return t
}

// ServiceEscalations returns the service escalations.
func (c *Config) ServiceEscalations(match func(*domain.ServiceEscalation) bool) *Table {
	t := &Table{}
	periods := make(map[domain.ServiceKey]string)
	for i := range c.objects.Services {
		periods[c.objects.Services[i].Key()] = c.objects.Services[i].NotificationPeriod
	}
	for i := range c.objects.ServiceEscalations {
		e := &c.objects.ServiceEscalations[i]
		if !match(e) {
			continue
		}
		t.add("", func() Object {
			o := c.escalation(&domain.HostEscalation{
				HostName: e.HostName, FirstNotification: e.FirstNotification, LastNotification: e.LastNotification,
				NotificationInterval: e.NotificationInterval, EscalationPeriod: e.EscalationPeriod,
				EscalationOptions: e.EscalationOptions, Contacts: e.Contacts, ContactGroups: e.ContactGroups,
			}, periods[domain.ServiceKey{HostName: e.HostName, Description: e.ServiceDescription}], serviceOptions)
			o["description"] = e.ServiceDescription
			return o
		})
	}
	return t
}

// escalation returns the details of an escalation. period is the one that it has unless it tells
// another.
func (c *Config) escalation(e *domain.HostEscalation, period string, options map[string]string) Object {
	return Object{
		"host_name":             e.HostName,
		"first_notification":    e.FirstNotification,
		"last_notification":     e.LastNotification,
		"notification_interval": c.units(e.NotificationInterval),
		"escalation_period":     cmp.Or(e.EscalationPeriod, period),
		"escalation_options":    c.format.chosenOptions(e.EscalationOptions, options),
		"contact_groups":        list(e.ContactGroups),
		"contacts":              list(e.Contacts),
	}
}

// Table holds the answers to the count, list and single queries about a kind of object.
type Table struct {
	nested bool // by host, then by name
	rows   []row
}

type row struct {
	host, name string
	details    func() Object
}

func (t *Table) add(name string, details func() Object) { t.addOn("", name, details) }

func (t *Table) addOn(host, name string, details func() Object) {
	t.rows = append(t.rows, row{host, name, details})
}

// Count returns the number of objects.
func (t *Table) Count() int { return len(t.rows) }

// Find returns the details of an object. host is only given for services.
func (t *Table) Find(host, name string) (Object, bool) {
	i := slices.IndexFunc(t.rows, func(r row) bool { return r.host == host && r.name == name })
	if i < 0 {
		return nil, false
	}
	return t.rows[i].details(), true
}

// List returns the objects a page keeps: their names, or their details by name. Dependencies and
// escalations have no name: they are always listed with their details.
func (t *Table) List(p Page, details bool) any {
	rows := Paged(p, t.rows)
	switch {
	case len(t.rows) > 0 && t.rows[0].name == "":
		out := make([]Object, len(rows))
		for i, r := range rows {
			out[i] = r.details()
		}
		return out
	case details && t.nested:
		hosts := make(Object)
		for _, r := range rows {
			on, ok := hosts[r.host].(Object)
			if !ok {
				on = make(Object)
				hosts[r.host] = on
			}
			on[r.name] = r.details()
		}
		return hosts
	case details:
		out := make(Object, len(rows))
		for _, r := range rows {
			out[r.name] = r.details()
		}
		return out
	case t.nested:
		hosts := make(map[string][]string)
		for _, r := range rows {
			hosts[r.host] = append(hosts[r.host], r.name)
		}
		return hosts
	default:
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.name
		}
		return out
	}
}

// Page is the part of a list to return.
type Page struct {
	Start, Count int // Count is 0 for everything from Start on
}

// Paged returns the part of a list that a page keeps.
func Paged[T any](p Page, items []T) []T {
	items = items[min(max(p.Start, 0), len(items)):]
	if p.Count > 0 {
		items = items[:min(p.Count, len(items))]
	}
	return items
}
