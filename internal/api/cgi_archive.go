// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/nagjson"
	"github.com/cepalle/shinken-go/internal/sla"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

var (
	cgiArchiveOptions = slices.Concat(cgiPeriodOptions, cgiOnHost,
		[]string{"objecttypes", "hostname", "servicedescription", "servicegroup", "contactname", "contactgroup", "backtrackedarchives"})
	cgiAlertOptions        = slices.Concat(cgiArchiveOptions, []string{"statetypes", "hoststates", "servicestates"})
	cgiNotificationOptions = slices.Concat(cgiArchiveOptions, []string{"hostnotificationtypes", "servicenotificationtypes", "notificationmethod"})
	cgiChangeOptions       = slices.Concat(cgiPeriodOptions, []string{"objecttype", "servicedescription", "statetypes", "backtrackedarchives"})
	cgiAvailabilityOptions = slices.Concat(cgiPeriodOptions, []string{
		"availabilityobjecttype", "hostname", "servicedescription", "hostgroup", "servicegroup", "timeperiod", "statetypes",
		"assumeinitialstate", "assumedinitialhoststate", "assumedinitialservicestate",
		"assumestateretention", "assumestatesduringnagiosdowntime", "backtrackedarchives",
	})
)

// archiveJSON is archivejson.cgi: the history.
var archiveJSON = &nagiosCGI{name: "archivejson.cgi", queries: map[string]cgiQuery{
	"alertcount":        {"The number of alerts", nil, cgiAlertOptions, (*Server).cgiAlertCount},
	"alertlist":         {"The alerts, oldest first", nil, cgiAlertOptions, (*Server).cgiAlertList},
	"notificationcount": {"The number of notifications", nil, cgiNotificationOptions, (*Server).cgiNotificationCount},
	"notificationlist":  {"The notifications, oldest first", nil, cgiNotificationOptions, (*Server).cgiNotificationList},
	"statechangelist":   {"The states of a host or of a service, one after the other", []string{"hostname"}, cgiChangeOptions, (*Server).cgiStateChanges},
	"availability":      {"The time spent in each state", nil, cgiAvailabilityOptions, (*Server).cgiAvailability},
}}

// cgiMaxRows bounds what a query about the history reads into memory.
const cgiMaxRows = 10_000

var errCGITooMany = &cgiError{
	http.StatusBadRequest, cgiValueInvalid,
	fmt.Sprintf("more than %d entries match: shorten the period or give a count", cgiMaxRows),
}

// time reads a time: seconds since the epoch, or relative to now with a sign.
func (r *cgiRequest) time(option string, byDefault time.Time) (time.Time, error) {
	raw := r.get(option)
	if raw == "" {
		return byDefault, nil
	}
	seconds, err := strconv.ParseInt(raw, 10, 64)
	switch {
	case err != nil:
		return time.Time{}, cgiInvalidValue(option, raw)
	case strings.HasPrefix(raw, "+"), strings.HasPrefix(raw, "-"):
		return r.at.Add(time.Duration(seconds) * time.Second), nil
	default:
		return time.Unix(seconds, 0).UTC(), nil
	}
}

// period reads starttime and endtime.
func (r *cgiRequest) period() (sla.Period, error) {
	to, err := r.time("endtime", r.at)
	if err != nil {
		return sla.Period{}, err
	}
	from, err := r.time("starttime", to.Add(-defaultReportWindow))
	if err != nil {
		return sla.Period{}, err
	}
	period, err := reportPeriod(from, to, r.at)
	if err != nil {
		return sla.Period{}, &cgiError{http.StatusBadRequest, cgiValueInvalid, err.Error()}
	}
	return period, nil
}

// target returns the host and the service the options name.
func (r *cgiRequest) target() reportTarget {
	return reportTarget{host: r.get("hostname"), service: r.get("servicedescription")}
}

// stateType reads statetypes as store filters take it: "" for both types.
func (r *cgiRequest) stateType() (string, error) {
	types, err := r.mask("statetypes")
	switch {
	case err != nil:
		return "", err
	case types.bits == cgiHardState:
		return "hard", nil
	case types.bits == cgiSoftState:
		return "soft", nil
	default: // both are the same as none
		return "", nil
	}
}

// eachAlert calls fn for the state changes the options select, oldest first.
func (s *Server) eachAlert(r *cgiRequest, fn func(*domain.StateHistoryEntry) error) error {
	if s.historyStore == nil {
		return errCGINoStore
	}
	period, err := r.period()
	if err != nil {
		return err
	}
	filter := r.target().history(r.scope, period)
	if filter.StateType, err = r.stateType(); err != nil {
		return err
	}
	var types, hostStates, serviceStates cgiMask
	if err := r.masks(map[string]*cgiMask{"objecttypes": &types, "hoststates": &hostStates, "servicestates": &serviceStates}); err != nil {
		return err
	}
	chosen, err := s.cgiObjects(r)
	if err != nil {
		return err
	}
	return s.historyStore.EachStateChange(r.Context(), filter, func(e *domain.StateHistoryEntry) error {
		about, states := cgiObjectCode(e.ObjectType, e.ServiceDesc), &serviceStates
		if about == cgiAboutHost {
			states = &hostStates
		}
		if !types.has(about) || !states.has(nagjson.StateCode(e.State)) || !chosen.has(e.ObjectType, e.HostName, e.ServiceDesc) {
			return nil
		}
		return fn(e)
	})
}

func (s *Server) cgiAlertCount(r *cgiRequest) (nagjson.Object, error) {
	count := 0
	if err := s.eachAlert(r, func(*domain.StateHistoryEntry) error {
		count++
		return nil
	}); err != nil {
		return nil, err
	}
	return nagjson.Object{"count": count}, nil
}

// errEnough stops reading the history once a page is full.
var errEnough = errors.New("enough entries")

func (s *Server) cgiAlertList(r *cgiRequest) (nagjson.Object, error) {
	var alerts []domain.StateHistoryEntry
	seen := 0
	err := s.eachAlert(r, func(e *domain.StateHistoryEntry) error {
		seen++
		switch {
		case seen <= r.page.Start:
			return nil
		case len(alerts) == cgiMaxRows:
			return errCGITooMany
		}
		alerts = append(alerts, *e)
		if len(alerts) == r.page.Count {
			return errEnough
		}
		return nil
	})
	if err != nil && !errors.Is(err, errEnough) {
		return nil, err
	}
	list := make([]nagjson.Object, 0, len(alerts))
	for _, e := range redactStateHistoryForRole(alerts, r.role) {
		list = append(list, r.format.Alert(&e))
	}
	return nagjson.Object{"alertlist": list}, nil
}

// cgiNotifications returns the notifications the options select, oldest first.
func (s *Server) cgiNotifications(r *cgiRequest) ([]domain.NotificationLogEntry, error) {
	if s.store == nil {
		return nil, errCGINoStore
	}
	period, err := r.period()
	if err != nil {
		return nil, err
	}
	var types, onHosts, onServices cgiMask
	if err := r.masks(map[string]*cgiMask{
		"objecttypes": &types, "hostnotificationtypes": &onHosts, "servicenotificationtypes": &onServices,
	}); err != nil {
		return nil, err
	}
	chosen, err := s.cgiObjects(r)
	if err != nil {
		return nil, err
	}
	contact, method := chosen.contact, r.get("notificationmethod")
	chosen.contact = "" // here it is the one who was told
	all, more, err := store.Latest(r.Context(), r.target().history(r.scope, period), cgiMaxRows, s.store.ListNotificationsKeyset)
	switch {
	case err != nil:
		return nil, err
	case more:
		return nil, errCGITooMany
	}
	all = slices.DeleteFunc(all, func(n domain.NotificationLogEntry) bool {
		about, which := cgiObjectCode(n.ObjectType, n.ServiceDesc), &onServices
		if about == cgiAboutHost {
			which = &onHosts
		}
		return n.NotificationType == domain.NotificationEventHandler || // nobody was told
			!types.has(about) || !which.has(nagjson.NotificationCode(&n)) ||
			contact != "" && n.ContactName != contact || method != "" && n.CommandName != method ||
			!chosen.has(n.ObjectType, n.HostName, n.ServiceDesc)
	})
	slices.Reverse(all)
	return redactNotificationsForRole(all, r.role), nil
}

func (s *Server) cgiNotificationCount(r *cgiRequest) (nagjson.Object, error) {
	notifications, err := s.cgiNotifications(r)
	if err != nil {
		return nil, err
	}
	return nagjson.Object{"count": len(notifications)}, nil
}

func (s *Server) cgiNotificationList(r *cgiRequest) (nagjson.Object, error) {
	notifications, err := s.cgiNotifications(r)
	if err != nil {
		return nil, err
	}
	list := []nagjson.Object{}
	for _, n := range nagjson.Paged(r.page, notifications) {
		list = append(list, r.format.Notification(&n))
	}
	return nagjson.Object{"notificationlist": list}, nil
}

// cgiStateChanges returns the state changes of a host or of a service.
func (s *Server) cgiStateChanges(r *cgiRequest) (nagjson.Object, error) {
	if s.historyStore == nil {
		return nil, errCGINoStore
	}
	host := r.get("hostname")
	about, err := r.choice("objecttype")
	if err != nil {
		return nil, err
	}
	object := sla.Object{Type: domain.ObjectHost, HostName: host}
	if r.get("servicedescription") != "" || about == cgiAboutService {
		description, err := r.need("servicedescription")
		if err != nil {
			return nil, err
		}
		object = sla.Object{Type: domain.ObjectService, HostName: host, ServiceDesc: description}
	}
	if about == cgiAboutHost && object.Type != domain.ObjectHost {
		return nil, &cgiError{http.StatusBadRequest, cgiOptionInvalid, "servicedescription does not go with a host"}
	}
	if !r.scope.Allows(object.Type, object.HostName, object.ServiceDesc) {
		return nil, errCGIScope
	}
	period, err := r.period()
	if err != nil {
		return nil, err
	}
	filter := r.target().history(r.scope, period)
	if filter.StateType, err = r.stateType(); err != nil {
		return nil, err
	}
	isObject := func(e *domain.StateHistoryEntry) bool {
		return e.ObjectType == object.Type && e.HostName == object.HostName && e.ServiceDesc == object.ServiceDesc
	}
	earlier := filter
	earlier.From, earlier.To = nil, nil
	before, err := s.historyStore.LastStateChanges(r.Context(), earlier, period.From)
	if err != nil {
		return nil, err
	}
	initial := ""
	for i := range before {
		if isObject(&before[i]) {
			initial = before[i].State
		}
	}
	var changes []domain.StateHistoryEntry
	if err := s.historyStore.EachStateChange(r.Context(), filter, func(e *domain.StateHistoryEntry) error {
		switch {
		case !isObject(e):
			return nil
		case len(changes) == cgiMaxRows:
			return errCGITooMany
		}
		changes = append(changes, *e)
		return nil
	}); err != nil {
		return nil, err
	}
	changes = redactStateHistoryForRole(changes, r.role)
	list := r.format.StateChanges(object, period, initial, changes)
	return nagjson.Object{"statechangelist": nagjson.Paged(r.page, list)}, nil
}

func (s *Server) cgiAvailability(r *cgiRequest) (nagjson.Object, error) {
	if s.historyStore == nil || s.stateStore == nil || s.opStore == nil {
		return nil, errCGINoStore
	}
	period, err := r.period()
	if err != nil {
		return nil, err
	}
	target := r.target()
	about, err := r.choice("availabilityobjecttype")
	if err != nil {
		return nil, err
	}
	if about == 0 {
		about = cgiObjectCode("", target.service)
	}
	kind := domain.ObjectHost
	if about == cgiAboutService || about == cgiAboutServiceGroup {
		kind = domain.ObjectService
	} else {
		target.service = ""
	}
	single := target.host != "" && (about == cgiAboutHost || about == cgiAboutService && target.service != "")
	if single && !r.scope.Allows(kind, target.host, target.service) {
		return nil, errCGIScope
	}
	stateType, err := r.stateType()
	if err != nil {
		return nil, err
	}
	how := measuring{includeSoft: stateType != "hard"}
	if how.prepare, err = s.cgiMeter(r, period); err != nil {
		return nil, err
	}
	all, err := s.measureAvailability(r.Context(), r.scope, target, period, how)
	if err != nil {
		return nil, err
	}
	if about == cgiAboutHostGroup || about == cgiAboutServiceGroup {
		return s.cgiGroupAvailability(r, kind, all)
	}
	chosen, err := s.cgiObjects(r)
	if err != nil {
		return nil, err
	}
	list := []nagjson.Object{}
	for i := range all {
		if a := &all[i]; a.ObjectType == kind && chosen.has(a.ObjectType, a.HostName, a.ServiceDesc) {
			list = append(list, r.format.Availability(a))
		}
	}
	switch {
	case single && len(list) == 0:
		return nil, errCGINotFound
	case single:
		return nagjson.Object{string(kind): list[0]}, nil
	default:
		return nagjson.Object{string(kind) + "s": nagjson.Paged(r.page, list)}, nil
	}
}

// cgiMeter reads the options that tell how the time counts, and returns what sets a meter up for
// them.
func (s *Server) cgiMeter(r *cgiRequest, period sla.Period) (func(*sla.Meter), error) {
	for _, option := range []string{"assumestateretention", "assumestatesduringnagiosdowntime"} {
		if _, err := r.boolean(option); err != nil {
			return nil, err
		}
	}
	assume, err := r.boolean("assumeinitialstate")
	if err != nil {
		return nil, err
	}
	assumed := make(map[domain.ObjectType]string)
	for option, objType := range map[string]domain.ObjectType{
		"assumedinitialhoststate": domain.ObjectHost, "assumedinitialservicestate": domain.ObjectService,
	} {
		code, err := r.choice(option)
		if err != nil {
			return nil, err
		}
		switch {
		case code == 0 || !assume:
		case code == cgiAssumeCurrent:
			assumed[objType] = sla.AssumeCurrent
		default:
			assumed[objType] = nagjson.StateName(code)
		}
	}
	var parts []sla.Period
	name := r.get("timeperiod")
	if name != "" {
		snap, err := s.cgiConfiguration(r)
		if err != nil {
			return nil, err
		}
		zone, err := time.LoadLocation(snap.catalog.Settings().UseTimezone)
		if err != nil || snap.catalog.Settings().UseTimezone == "" {
			zone = time.Local
		}
		parts = sla.Parts(timeperiod.NewEvaluatorIn(snap.catalog.TimePeriods(), zone), name, period)
	}
	return func(m *sla.Meter) {
		for objType, state := range assumed {
			m.Assume(objType, state)
		}
		if name != "" {
			m.Within(parts)
		}
	}, nil
}

// cgiGroupAvailability returns the availability of the members of a group, or of every group.
func (s *Server) cgiGroupAvailability(r *cgiRequest, kind domain.ObjectType, all []sla.Availability) (nagjson.Object, error) {
	snap, err := s.cgiConfiguration(r)
	if err != nil {
		return nil, err
	}
	measured := make(map[domain.ServiceKey]*sla.Availability, len(all))
	for i := range all {
		if all[i].ObjectType == kind {
			measured[domain.ServiceKey{HostName: all[i].HostName, Description: all[i].ServiceDesc}] = &all[i]
		}
	}
	option := string(kind) + "group"
	asked := r.get(option)
	groups := []nagjson.Object{}
	add := func(name string, members []domain.ServiceKey) {
		if asked != "" && asked != name {
			return
		}
		list := []nagjson.Object{}
		for _, member := range members {
			if a := measured[member]; a != nil {
				list = append(list, r.format.Availability(a))
			}
		}
		if len(list) == 0 && !r.scope.Unrestricted() {
			return // not theirs to see
		}
		field := "hosts" // of services too, as Nagios does for all the groups
		if asked != "" {
			field = string(kind) + "s"
		}
		groups = append(groups, nagjson.Object{"name": name, field: list})
	}
	if kind == domain.ObjectHost {
		for _, g := range snap.catalog.HostGroups() {
			members := make([]domain.ServiceKey, len(g.Members))
			for i, name := range g.Members {
				members[i].HostName = name
			}
			add(g.Name, members)
		}
	} else {
		for _, g := range snap.catalog.ServiceGroups() {
			add(g.Name, g.Members)
		}
	}
	switch {
	case asked != "" && len(groups) == 0:
		return nil, errCGINotFound
	case asked != "":
		return nagjson.Object{option: groups[0]}, nil
	default:
		return nagjson.Object{option + "s": nagjson.Paged(r.page, groups)}, nil
	}
}
