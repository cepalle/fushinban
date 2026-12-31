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
)

var (
	cgiAlertOptions = []string{
		"starttime", "endtime", "hostname", "servicedescription", "objecttypes", "statetypes", "hoststates", "servicestates",
	}
	cgiNotificationOptions = []string{
		"starttime", "endtime", "hostname", "servicedescription", "objecttypes", "contactname", "notificationmethod",
	}
)

// archiveJSON is archivejson.cgi: the history.
var archiveJSON = &nagiosCGI{name: "archivejson.cgi", queries: map[string]cgiQuery{
	"alertcount":        {cgiAlertOptions, (*Server).cgiAlertCount},
	"alertlist":         {cgiAlertOptions, (*Server).cgiAlertList},
	"notificationcount": {cgiNotificationOptions, (*Server).cgiNotificationCount},
	"notificationlist":  {cgiNotificationOptions, (*Server).cgiNotificationList},
	"statechangelist": {
		[]string{"starttime", "endtime", "objecttype", "hostname", "servicedescription", "statetypes"},
		(*Server).cgiStateChanges,
	},
	"availability": {
		[]string{"starttime", "endtime", "availabilityobjecttype", "hostname", "servicedescription", "statetypes"},
		(*Server).cgiAvailability,
	},
}}

// cgiMaxRows bounds what a query about the history reads into memory.
const cgiMaxRows = 10_000

var errCGITooMany = &cgiError{
	http.StatusBadRequest, cgiValueInvalid,
	fmt.Sprintf("more than %d entries match: shorten the period or give a count", cgiMaxRows),
}

// period reads starttime and endtime: seconds since the epoch, or relative to now with a sign.
func (r *cgiRequest) period() (sla.Period, error) {
	at := func(option string, byDefault time.Time) (time.Time, error) {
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
	to, err := at("endtime", r.at)
	if err != nil {
		return sla.Period{}, err
	}
	from, err := at("starttime", to.Add(-defaultReportWindow))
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

// objectTypes reads an option that tells hosts from services: nil means both.
func (r *cgiRequest) objectTypes(option string) ([]domain.ObjectType, error) {
	return cgiChoices(r, option, map[string]domain.ObjectType{
		"host": domain.ObjectHost, "service": domain.ObjectService,
		"hosts": domain.ObjectHost, "services": domain.ObjectService,
	})
}

// stateType reads statetypes as store filters take it: "" for both types.
func (r *cgiRequest) stateType() (string, error) {
	types, err := cgiChoices(r, "statetypes", map[string]string{"hard": "hard", "soft": "soft"})
	if err != nil || len(types) != 1 {
		return "", err // both are the same as none
	}
	return types[0], nil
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
	types, err := r.objectTypes("objecttypes")
	if err != nil {
		return err
	}
	hostStates, err := cgiChoices(r, "hoststates", map[string]string{"up": "UP", "down": "DOWN", "unreachable": "UNREACHABLE"})
	if err != nil {
		return err
	}
	serviceStates, err := cgiChoices(r, "servicestates", map[string]string{
		"ok": "OK", "warning": "WARNING", "critical": "CRITICAL", "unknown": "UNKNOWN",
	})
	if err != nil {
		return err
	}
	return s.historyStore.EachStateChange(r.Context(), filter, func(e *domain.StateHistoryEntry) error {
		states := serviceStates
		if e.ObjectType == domain.ObjectHost {
			states = hostStates
		}
		if types != nil && !slices.Contains(types, e.ObjectType) || states != nil && !slices.Contains(states, strings.ToUpper(e.State)) {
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
	types, err := r.objectTypes("objecttypes")
	if err != nil {
		return nil, err
	}
	all, more, err := store.Latest(r.Context(), r.target().history(r.scope, period), cgiMaxRows, s.store.ListNotificationsKeyset)
	switch {
	case err != nil:
		return nil, err
	case more:
		return nil, errCGITooMany
	}
	contact, method := r.get("contactname"), r.get("notificationmethod")
	all = slices.DeleteFunc(all, func(n domain.NotificationLogEntry) bool {
		return types != nil && !slices.Contains(types, n.ObjectType) ||
			contact != "" && n.ContactName != contact || method != "" && n.CommandName != method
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
	host, err := r.need("hostname")
	if err != nil {
		return nil, err
	}
	types, err := r.objectTypes("objecttype")
	if err != nil {
		return nil, err
	}
	object := sla.Object{Type: domain.ObjectHost, HostName: host}
	if r.get("servicedescription") != "" || slices.Contains(types, domain.ObjectService) {
		description, err := r.need("servicedescription")
		if err != nil {
			return nil, err
		}
		object = sla.Object{Type: domain.ObjectService, HostName: host, ServiceDesc: description}
	}
	if len(types) > 0 && !slices.Contains(types, object.Type) {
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
	types, err := r.objectTypes("availabilityobjecttype")
	if err != nil {
		return nil, err
	}
	kind := domain.ObjectHost
	if target.service != "" || slices.Contains(types, domain.ObjectService) {
		kind = domain.ObjectService
	}
	single := target.host != "" && (kind == domain.ObjectHost || target.service != "")
	if single && !r.scope.Allows(kind, target.host, target.service) {
		return nil, errCGIScope
	}
	stateType, err := r.stateType()
	if err != nil {
		return nil, err
	}
	all, err := s.measureAvailability(r.Context(), r.scope, target, period, measuring{includeSoft: stateType != "hard"})
	if err != nil {
		return nil, err
	}
	list := []nagjson.Object{}
	for i := range all {
		if all[i].ObjectType == kind {
			list = append(list, r.format.Availability(&all[i]))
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
