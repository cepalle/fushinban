// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/nagjson"
)

// cgiOption describes an option of the JSON CGIs, for those who call them and for query=help.
type cgiOption struct {
	label, kind, about string

	dependsOn string     // the option that it goes with
	byDefault bool       // what a boolean is unless told otherwise
	values    []cgiValue // the only ones that lists and enumerations take
}

type cgiValue struct {
	name  string
	code  int
	about string
}

// The kinds of options. Those that name an object give the query that lists them.
const (
	cgiList    = "list"        // of values, separated by spaces
	cgiEnum    = "enumeration" // one value
	cgiInteger = "integer"
	cgiBoolean = "boolean"
	cgiString  = "string"

	cgiOneHost          = "nagios:objectjson/hostlist"
	cgiOneHostGroup     = "nagios:objectjson/hostgrouplist"
	cgiOneService       = "nagios:objectjson/servicelist"
	cgiOneServiceGroup  = "nagios:objectjson/servicegrouplist"
	cgiOneContact       = "nagios:objectjson/contactlist"
	cgiOneContactGroup  = "nagios:objectjson/contactgrouplist"
	cgiOneTimePeriod    = "nagios:objectjson/timeperiodlist"
	cgiOneCommand       = "nagios:objectjson/commandlist"
	cgiOneCommentNumber = "nagios:statusjson/commentlist"
	cgiOneDowntime      = "nagios:statusjson/downtimelist"
)

const cgiNone = "none"

func cgiNoneOf(about string) []cgiValue { return []cgiValue{{name: cgiNone, about: about}} }

func cgiYesNo(yes, no string) []cgiValue { return []cgiValue{{"yes", 1, yes}, {"no", 2, no}} }

// The numbers that Nagios gives to what the options choose, where the answers do not show them.
const (
	cgiYes = 1 << iota
	cgiNo
)

const (
	cgiAboutHost = 1 << iota
	cgiAboutService
	cgiAboutHostGroup
	cgiAboutServiceGroup
)

const (
	cgiHardState = 1 << iota
	cgiSoftState
)

// The times that hosts, services, comments and downtimes can be chosen on.
const (
	cgiLastUpdate = iota + 1
	cgiLastCheck
	cgiNextCheck
	cgiLastStateChange
	cgiLastHardStateChange
	cgiLastTimeUp
	cgiLastTimeDown
	cgiLastTimeUnreachable
	cgiLastTimeOK
	cgiLastTimeWarning
	cgiLastTimeCritical
	cgiLastTimeUnknown
	cgiLastNotification
	cgiNextNotification
	cgiEntryTime
	cgiExpireTime
	cgiStartTime
	cgiFlexStart
	cgiEndTime
)

// cgiAssumeCurrent is among the states of the archives the one that an object is in now.
const cgiAssumeCurrent = 2048

func cgiTimeFields(own ...cgiValue) []cgiValue {
	return slices.Concat([]cgiValue{
		{"lastupdate", cgiLastUpdate, "When the state was last refreshed"},
		{"lastcheck", cgiLastCheck, "When the last check ran"},
		{"nextcheck", cgiNextCheck, "When the next check is due"},
		{"laststatechange", cgiLastStateChange, "When the state last changed"},
		{"lasthardstatechange", cgiLastHardStateChange, "When the hard state last changed"},
	}, own, []cgiValue{
		{"lastnotification", cgiLastNotification, "When contacts were last told"},
		{"nextnotification", cgiNextNotification, "When contacts are to be told again"},
	})
}

var (
	cgiHostStatuses = []cgiValue{
		{"up", 2, "Up"}, {"down", 4, "Down"}, {"unreachable", 8, "Behind a host that is down"}, {"pending", 1, "Not checked yet"},
	}
	cgiServiceStatuses = []cgiValue{
		{"ok", 2, "OK"}, {"warning", 4, "Warning"}, {"critical", 16, "Critical"}, {"unknown", 8, "Unknown"}, {"pending", 1, "Not checked yet"},
	}
	cgiArchivedHostStates = []cgiValue{
		{"up", 1, "Up"}, {"down", 2, "Down"}, {"unreachable", 4, "Behind a host that is down"},
	}
	cgiArchivedServiceStates = []cgiValue{
		{"ok", 8, "OK"}, {"warning", 16, "Warning"}, {"critical", 32, "Critical"}, {"unknown", 64, "Unknown"},
	}
	cgiCurrentState = cgiValue{"current", cgiAssumeCurrent, "The state it is in now"}
)

// cgiOptions are the options of the three JSON CGIs.
var cgiOptions = map[string]cgiOption{
	"query": {label: "Query", kind: cgiEnum, about: "What to answer."},
	"formatoptions": {label: "Format Options", kind: cgiList, about: "How to write the answer.", values: []cgiValue{
		{"whitespace", 1, "Indent the answer"},
		{"enumerate", 2, "Name states and types instead of giving their numbers"},
		{"bitmask", 4, "List the names of options instead of adding their numbers up"},
		{"duration", 8, "Write durations as 0d 0h 0m 0s instead of seconds"},
	}},
	"start":      {label: "Start", kind: cgiInteger, about: "The number of entries to skip."},
	"count":      {label: "Count", kind: cgiInteger, about: "The most entries to return."},
	"details":    {label: "Show Details", kind: cgiBoolean, about: "Return everything known of each entry rather than its name."},
	"dateformat": {label: "Date Format", kind: cgiString, about: "Accepted, and without effect: times are always in milliseconds."},

	"hostname":                      {label: "Host Name", kind: cgiOneHost, about: "Keep what is about this host."},
	"servicedescription":            {label: "Service Description", kind: cgiOneService, dependsOn: "hostname", about: "Keep what is about the services with this description."},
	"hostgroup":                     {label: "Host Group", kind: cgiOneHostGroup, about: "Keep what is about the hosts of this group."},
	"servicegroup":                  {label: "Service Group", kind: cgiOneServiceGroup, about: "Keep what is about the services of this group."},
	"parenthost":                    {label: "Parent Host", kind: cgiOneHost, about: "Keep what is about the hosts right behind this one.", values: cgiNoneOf("Hosts without parent")},
	"childhost":                     {label: "Child Host", kind: cgiOneHost, about: "Keep what is about the parents of this host.", values: cgiNoneOf("Hosts that are the parent of none")},
	"parentservice":                 {label: "Parent Service", kind: cgiOneService, about: "Keep the services that have a parent with this description.", values: cgiNoneOf("Services without parent")},
	"childservice":                  {label: "Child Service", kind: cgiOneService, about: "Keep the parents of the services with this description.", values: cgiNoneOf("Services that are the parent of none")},
	"contactname":                   {label: "Contact Name", kind: cgiOneContact, about: "Keep what this contact looks after, or was told."},
	"contactgroup":                  {label: "Contact Group", kind: cgiOneContactGroup, about: "Keep what this contact group looks after."},
	"checktimeperiod":               {label: "Check Timeperiod Name", kind: cgiOneTimePeriod, about: "Keep what is checked during this time period."},
	"hostnotificationtimeperiod":    {label: "Host Notification Timeperiod Name", kind: cgiOneTimePeriod, about: "Keep the hosts whose contacts are told, or the contacts told of hosts, during this time period."},
	"servicenotificationtimeperiod": {label: "Service Notification Timeperiod Name", kind: cgiOneTimePeriod, about: "Keep the services whose contacts are told, or the contacts told of services, during this time period."},
	"checkcommand":                  {label: "Check Command Name", kind: cgiOneCommand, about: "Keep what this command checks."},
	"eventhandler":                  {label: "Event Handler Name", kind: cgiOneCommand, about: "Keep what this command handles the events of."},
	"starttime":                     {label: "Start Time", kind: cgiInteger, about: "Keep what comes after: seconds since 1970, or from now with a sign."},
	"endtime":                       {label: "End Time", kind: cgiInteger, about: "Keep what comes before: seconds since 1970, or from now with a sign."},

	"hoststatus":    {label: "Host Status", kind: cgiList, about: "Keep the hosts, or the services of hosts, in one of these states.", values: cgiHostStatuses},
	"servicestatus": {label: "Service Status", kind: cgiList, about: "Keep the services in one of these states.", values: cgiServiceStatuses},
	"hosttimefield": {
		label: "Host Time Field", kind: cgiEnum, about: "The time that starttime and endtime are about.",
		values: cgiTimeFields(
			cgiValue{"lasttimeup", cgiLastTimeUp, "When it was last seen up"},
			cgiValue{"lasttimedown", cgiLastTimeDown, "When it was last seen down"},
			cgiValue{"lasttimeunreachable", cgiLastTimeUnreachable, "When it was last seen unreachable"},
		),
	},
	"servicetimefield": {
		label: "Service Time Field", kind: cgiEnum, about: "The time that starttime and endtime are about.",
		values: cgiTimeFields(
			cgiValue{"lasttimeok", cgiLastTimeOK, "When it was last seen OK"},
			cgiValue{"lasttimewarning", cgiLastTimeWarning, "When it was last seen in warning"},
			cgiValue{"lasttimecritical", cgiLastTimeCritical, "When it was last seen critical"},
			cgiValue{"lasttimeunknown", cgiLastTimeUnknown, "When it was last seen unknown"},
		),
	},
	"commentid":    {label: "Comment ID", kind: cgiOneCommentNumber, about: "The number of the comment to return."},
	"commenttypes": {label: "Comment Type", kind: cgiList, about: "Keep the comments about these.", values: []cgiValue{{"host", cgiAboutHost, "Hosts"}, {"service", cgiAboutService, "Services"}}},
	"entrytypes": {label: "Entry Type", kind: cgiList, about: "Keep the comments that come from these.", values: []cgiValue{
		{"user", 1, "Users"}, {"downtime", 2, "Downtimes"}, {"flapping", 4, "Flapping"}, {"acknowledgement", 8, "Acknowledgements"},
	}},
	"persistence": {label: "Comment Persistence", kind: cgiList, about: "Keep the comments that outlive a restart, or not.", values: cgiYesNo("Persistent", "Not persistent")},
	"expiring":    {label: "Comment Expiration", kind: cgiList, about: "Keep the comments that expire, or not.", values: cgiYesNo("With an end", "Without end")},
	"commenttimefield": {
		label: "Comment Time Field", kind: cgiEnum, about: "The time that starttime and endtime are about.",
		values: []cgiValue{{"entrytime", cgiEntryTime, "When it was written"}, {"expiretime", cgiExpireTime, "When it expires"}},
	},
	"downtimeid":          {label: "Downtime ID", kind: cgiOneDowntime, about: "The number of the downtime to return."},
	"downtimeobjecttypes": {label: "Downtime Object Type", kind: cgiList, about: "Keep the downtimes of these.", values: []cgiValue{{"host", cgiAboutHost, "Hosts"}, {"service", cgiAboutService, "Services"}}},
	"downtimetypes": {label: "Downtime Type", kind: cgiList, about: "Keep the downtimes of these types.", values: []cgiValue{
		{"fixed", cgiYes, "From their start to their end"}, {"flexible", cgiNo, "From the first problem, for their duration"},
	}},
	"triggered":   {label: "Downtime Triggered", kind: cgiList, about: "Keep the downtimes that another one starts, or not.", values: cgiYesNo("Started by another", "On their own")},
	"triggeredby": {label: "Triggered By", kind: cgiOneDowntime, about: "Keep the downtimes that the one with this number starts."},
	"ineffect":    {label: "Downtime In Effect", kind: cgiList, about: "Keep the downtimes in force, or those to come.", values: cgiYesNo("In force", "To come")},
	"downtimetimefield": {label: "Downtime Time Field", kind: cgiEnum, about: "The time that starttime and endtime are about.", values: []cgiValue{
		{"entrytime", cgiEntryTime, "When it was scheduled"}, {"starttime", cgiStartTime, "When it is to start"},
		{"flexdowntimestart", cgiFlexStart, "When a flexible one started"}, {"endtime", cgiEndTime, "When it is to end"},
	}},

	"hostgroupmember":             {label: "Host Group Member", kind: cgiOneHost, about: "Keep the groups of this host."},
	"servicegroupmemberhost":      {label: "Service Group Member Host", kind: cgiOneHost, about: "Keep the groups with a service of this host."},
	"servicegroupmemberservice":   {label: "Service Group Member Service", kind: cgiOneService, dependsOn: "servicegroupmemberhost", about: "Keep the groups with a service of this description."},
	"contactgroupmember":          {label: "Contact Group Member", kind: cgiOneContact, about: "Keep the groups of this contact."},
	"timeperiod":                  {label: "Timeperiod Name", kind: cgiOneTimePeriod, about: "The time period to return, or the only one to count."},
	"command":                     {label: "Command Name", kind: cgiOneCommand, about: "The command to return."},
	"masterhostname":              {label: "Master Host Name", kind: cgiOneHost, about: "Keep what depends on this host, or on its services."},
	"masterhostgroupname":         {label: "Master Hostgroup Name", kind: cgiOneHostGroup, about: "Keep what depends on the hosts of this group, or on their services."},
	"masterservicedescription":    {label: "Master Service Description", kind: cgiOneService, dependsOn: "masterhostname", about: "Keep what depends on the services with this description."},
	"masterservicegroupname":      {label: "Master Servicegroup Name", kind: cgiOneServiceGroup, about: "Keep what depends on the services of this group."},
	"dependenthostname":           {label: "Dependent Host Name", kind: cgiOneHost, about: "Keep what this host, or its services, depend on."},
	"dependenthostgroupname":      {label: "Dependent Hostgroup Name", kind: cgiOneHostGroup, about: "Keep what the hosts of this group, or their services, depend on."},
	"dependentservicedescription": {label: "Dependent Service Description", kind: cgiOneService, dependsOn: "dependenthostname", about: "Keep what the services with this description depend on."},
	"dependentservicegroupname":   {label: "Dependent Servicegroup Name", kind: cgiOneServiceGroup, about: "Keep what the services of this group depend on."},

	"objecttypes": {label: "Object Types", kind: cgiList, about: "Keep what is about these.", values: []cgiValue{{"host", cgiAboutHost, "Hosts"}, {"service", cgiAboutService, "Services"}}},
	"objecttype":  {label: "Object Type", kind: cgiEnum, about: "What the state changes are about; a service when servicedescription is given.", values: []cgiValue{{"host", cgiAboutHost, "A host"}, {"service", cgiAboutService, "A service"}}},
	"availabilityobjecttype": {label: "Availability Object Type", kind: cgiEnum, about: "What to compute the availability of; hosts by default.", values: []cgiValue{
		{"hosts", cgiAboutHost, "Hosts"}, {"hostgroups", cgiAboutHostGroup, "The hosts of each host group"},
		{"services", cgiAboutService, "Services"}, {"servicegroups", cgiAboutServiceGroup, "The services of each service group"},
	}},
	"statetypes":    {label: "State Types", kind: cgiList, about: "Keep these types of states.", values: []cgiValue{{"hard", cgiHardState, "Confirmed"}, {"soft", cgiSoftState, "Still being checked again"}}},
	"hoststates":    {label: "Host States", kind: cgiList, about: "Keep the alerts of hosts for these states.", values: cgiArchivedHostStates},
	"servicestates": {label: "Service States", kind: cgiList, about: "Keep the alerts of services for these states.", values: cgiArchivedServiceStates},
	"hostnotificationtypes": {label: "Host Notification Types", kind: cgiList, about: "Keep these notifications of hosts.", values: []cgiValue{
		{"nodata", 0, "Other notifications"}, {"down", 1, "Down"}, {"unreachable", 2, "Unreachable"}, {"recovery", 4, "Up again"},
		{"hostcustom", 8, "Sent by a user"}, {"hostack", 16, "Problem acknowledged"},
		{"hostflapstart", 32, "Flapping"}, {"hostflapstop", 64, "No longer flapping"},
	}},
	"servicenotificationtypes": {label: "Service Notification Types", kind: cgiList, about: "Keep these notifications of services.", values: []cgiValue{
		{"nodata", 0, "Other notifications"}, {"critical", 128, "Critical"}, {"warning", 256, "Warning"}, {"recovery", 512, "OK again"},
		{"custom", 1024, "Sent by a user"}, {"serviceack", 2048, "Problem acknowledged"},
		{"serviceflapstart", 4096, "Flapping"}, {"serviceflapstop", 8192, "No longer flapping"}, {"unknown", 16384, "Unknown"},
	}},
	"notificationmethod": {label: "Notification Method", kind: cgiOneCommand, about: "Keep the notifications that this command sent."},

	"assumeinitialstate":               {label: "Assume Initial State", kind: cgiBoolean, byDefault: true, about: "Count the time before the first state known in the states that follow; true by default."},
	"assumedinitialhoststate":          {label: "Assumed Initial Host State", kind: cgiEnum, about: "The state of hosts before the first one known.", values: append(slices.Clone(cgiArchivedHostStates), cgiCurrentState)},
	"assumedinitialservicestate":       {label: "Assumed Initial Service State", kind: cgiEnum, about: "The state of services before the first one known.", values: append(slices.Clone(cgiArchivedServiceStates), cgiCurrentState)},
	"assumestateretention":             {label: "Assume State Retention", kind: cgiBoolean, byDefault: true, about: "Accepted, and without effect: states always outlive a restart."},
	"assumestatesduringnagiosdowntime": {label: "Assume States During Nagios Downtime", kind: cgiBoolean, byDefault: true, about: "Accepted, and without effect: an object keeps its last state while the program is stopped."},
	"backtrackedarchives":              {label: "Backtracked Archives", kind: cgiInteger, about: "Accepted, and without effect: the state before the period is always looked up."},
}

// code returns the number of one of the values.
func (o *cgiOption) code(name string) (code int, known bool) {
	for i := range o.values {
		if o.values[i].name == name {
			return o.values[i].code, true
		}
	}
	return 0, false
}

// cgiMask is what an option that lists values selects.
type cgiMask struct {
	bits  int
	given bool
	other bool // selects what has no number
}

// has tells whether something with this number is selected.
func (m cgiMask) has(code int) bool {
	return !m.given || m.bits&code != 0 || m.other && code == 0
}

func (m cgiMask) yes(v bool) bool {
	if v {
		return m.has(cgiYes)
	}
	return m.has(cgiNo)
}

// mask reads an option that lists values.
func (r *cgiRequest) mask(option string) (cgiMask, error) {
	about := cgiOptions[option]
	m := cgiMask{}
	for name := range strings.FieldsSeq(r.get(option)) {
		code, known := about.code(name)
		if !known {
			return cgiMask{}, cgiInvalidValue(option, name)
		}
		m.given = true
		m.bits |= code
		m.other = m.other || code == 0
	}
	return m, nil
}

// masks reads several of them.
func (r *cgiRequest) masks(into map[string]*cgiMask) error {
	for _, option := range slices.Sorted(maps.Keys(into)) {
		m, err := r.mask(option)
		if err != nil {
			return err
		}
		*into[option] = m
	}
	return nil
}

// choice reads an option that takes one value, and returns its number, or 0 when it is not given.
func (r *cgiRequest) choice(option string) (int, error) {
	name := r.get(option)
	if name == "" {
		return 0, nil
	}
	about := cgiOptions[option]
	code, known := about.code(name)
	if !known {
		return 0, cgiInvalidValue(option, name)
	}
	return code, nil
}

func (r *cgiRequest) boolean(option string) (bool, error) {
	switch raw := r.get(option); raw {
	case "":
		return cgiOptions[option].byDefault, nil
	case "true", "1":
		return true, nil
	case "false", "0":
		return false, nil
	default:
		return false, cgiInvalidValue(option, raw)
	}
}

// cgiWindow keeps what one of the times of an object falls in.
type cgiWindow struct {
	field    int // 0 for no limit
	from, to time.Time
}

// window reads starttime and endtime, and the option that names the time that they are about.
func (r *cgiRequest) window(option string) (w cgiWindow, err error) {
	if w.field, err = r.choice(option); err != nil {
		return w, err
	}
	if w.from, err = r.time("starttime", time.Time{}); err != nil {
		return w, err
	}
	if w.to, err = r.time("endtime", time.Time{}); err != nil {
		return w, err
	}
	switch {
	case w.from.IsZero() && w.to.IsZero():
		w.field = 0
	case w.field == 0:
		return w, &cgiError{http.StatusBadRequest, cgiOptionMissing, "starttime and endtime need " + option}
	}
	return w, nil
}

// has tells whether a time falls in the window. One that never comes does not.
func (w cgiWindow) has(at *time.Time) bool {
	switch {
	case w.field == 0:
		return true
	case at == nil || at.IsZero():
		return false
	default:
		return !at.Before(w.from) && (w.to.IsZero() || !at.After(w.to))
	}
}

// selectors repeats what the answer is limited to.
func (r *cgiRequest) selectors(options []string) nagjson.Object {
	out := nagjson.Object{}
	if r.page.Start > 0 {
		out["start"] = r.page.Start
	}
	if r.page.Count > 0 {
		out["count"] = r.page.Count
	}
	for _, option := range options {
		if v := r.selector(option); v != nil {
			out[cgiSelectorNames(option)] = v
		}
	}
	return out
}

// cgiSelectorNames returns the name that Nagios gives an option among the selectors.
func cgiSelectorNames(option string) string {
	switch option {
	case "contactname":
		return "contact"
	case "servicestatus":
		return "service_status"
	case "assumestatesduringnagiosdowntime":
		return "assumestateduringnagiosdowntime"
	default:
		return option
	}
}

// selector returns the value of an option, in the type that Nagios gives it: nil when it does not
// limit anything.
func (r *cgiRequest) selector(option string) any {
	raw, about := r.get(option), cgiOptions[option]
	switch {
	case about.byDefault && raw == "":
		return true
	case raw == "":
		return nil
	case option == "starttime" || option == "endtime":
		at, err := r.time(option, time.Time{})
		if err != nil {
			return nil
		}
		return nagjson.Time(&at)
	case about.kind == cgiBoolean:
		v, err := r.boolean(option)
		if err != nil {
			return nil
		}
		return v
	case about.kind == cgiEnum && r.format.Enumerate:
		return raw
	case about.kind == cgiEnum:
		code, _ := about.code(raw)
		return code
	case about.kind == cgiList:
		return about.selected(strings.Fields(raw), r.format.Bitmask)
	default:
		return raw
	}
}

// selected returns the values that a list names, or their numbers added up: nil for all of them.
func (o *cgiOption) selected(names []string, byName bool) any {
	bits, all := 0, 0
	for i := range o.values {
		all |= o.values[i].code
		if slices.Contains(names, o.values[i].name) {
			bits |= o.values[i].code
		}
	}
	switch {
	case bits == all:
		return nil
	case byName:
		return names
	default:
		return bits
	}
}

// help describes the options of the CGI, and the queries that take them.
func (c *nagiosCGI) help() nagjson.Object {
	queries := slices.Sorted(maps.Keys(c.queries))
	out := make(nagjson.Object)
	describe := func(name string, required, optional []string) {
		about := cgiOptions[name]
		o := nagjson.Object{
			"label": about.label, "type": about.kind, "description": about.about, "depends_on": about.dependsOn,
			"required": append([]string{}, required...), "optional": append([]string{}, optional...),
		}
		values := make(nagjson.Object)
		for _, v := range about.values {
			values[v.name] = nagjson.Object{"description": v.about}
		}
		if name == "query" {
			for _, query := range queries {
				values[query] = nagjson.Object{"description": c.queries[query].about}
			}
			values["help"] = nagjson.Object{"description": "This list"}
		}
		if len(values) > 0 {
			o["valid_values"] = values
		}
		out[name] = o
	}
	needed, taken := make(map[string][]string), make(map[string][]string)
	for _, query := range queries {
		for _, option := range c.queries[query].needs {
			needed[option] = append(needed[option], query)
		}
		for _, option := range c.queries[query].takes {
			taken[option] = append(taken[option], query)
		}
		if strings.HasSuffix(query, "list") {
			for _, option := range []string{"start", "count", "details"} {
				taken[option] = append(taken[option], query)
			}
		}
	}
	all := []string{"all"}
	describe("query", all, nil)
	describe("formatoptions", nil, all)
	describe("dateformat", nil, all)
	for option := range cgiOptions {
		if needed[option] != nil || taken[option] != nil {
			describe(option, needed[option], taken[option])
		}
	}
	return nagjson.Object{"options": out}
}

func cgiNoSuch(what, name string) error {
	return &cgiError{http.StatusNotFound, cgiValueInvalid, fmt.Sprintf("the %s '%s' could not be found", what, name)}
}
