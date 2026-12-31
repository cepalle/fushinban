// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/sla"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

// Target limits what is read of the history to a host, or to a service.
type Target struct {
	Host, Service string
	HardOnly      bool // leaves out the soft states
}

// History is what the database keeps of what happened to what the user may see.
type History interface {
	// EachStateChange calls fn for the state changes of a period, oldest first.
	EachStateChange(ctx context.Context, target Target, p sla.Period, fn func(*domain.StateHistoryEntry) error) error
	// LastStateChanges returns the last state change of each object before a time.
	LastStateChanges(ctx context.Context, target Target, before time.Time) ([]domain.StateHistoryEntry, error)
	// LatestStateChanges, Notifications and Commands return the last ones of a period, latest
	// first. more tells that there are others.
	LatestStateChanges(ctx context.Context, target Target, p sla.Period, limit int) (rows []domain.StateHistoryEntry, more bool, err error)
	Notifications(ctx context.Context, target Target, p sla.Period, limit int) (rows []domain.NotificationLogEntry, more bool, err error)
	Commands(ctx context.Context, p sla.Period, limit int) (rows []domain.ExternalCommandLog, more bool, err error)
	// Downtimes returns the downtimes, those that are over included.
	Downtimes(ctx context.Context, target Target) ([]domain.Downtime, error)
	// Availability measures objects with a meter that prepare sets up.
	Availability(ctx context.Context, target Target, p sla.Period, includeSoft bool, prepare func(*sla.Meter)) ([]sla.Availability, error)
}

var (
	errPeriod  = errors.New("the period must end after it starts")
	errTooLong = errors.New("the period must not be longer than a year")
	errTooMuch = errors.New("too much happened during this period: choose a shorter one")
	// ErrNoHistory is for a page about the past when there is no database to read it from.
	ErrNoHistory = errors.New("there is no database to read the history from")
)

// standardPeriods are the values of timeperiod, with their names.
var standardPeriods = []choice{
	{Value: "today", Text: "Today"}, {Value: "last24hours", Text: "Last 24 Hours"}, {Value: "yesterday", Text: "Yesterday"},
	{Value: "thisweek", Text: "This Week"}, {Value: "last7days", Text: "Last 7 Days"}, {Value: "lastweek", Text: "Last Week"},
	{Value: "thismonth", Text: "This Month"}, {Value: "last31days", Text: "Last 31 Days"}, {Value: "lastmonth", Text: "Last Month"},
	{Value: "thisquarter", Text: "This Quarter"}, {Value: "lastquarter", Text: "Last Quarter"},
	{Value: "thisyear", Text: "This Year"}, {Value: "lastyear", Text: "Last Year"},
}

func (s *Site) standardPeriod(name string) (p sla.Period, known bool) {
	const day, week = 24 * time.Hour, 7
	now := s.Now
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	sunday := midnight.AddDate(0, 0, -int(now.Weekday()))
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	quarter := month.AddDate(0, -int(now.Month()-1)%3, 0)
	year := time.Date(now.Year(), time.January, 1, 0, 0, 0, 0, now.Location())
	p = sla.Period{To: now}
	switch name {
	case "today":
		p.From = midnight
	case "last24hours":
		p.From = now.Add(-day)
	case "yesterday":
		p = sla.Period{From: midnight.AddDate(0, 0, -1), To: midnight}
	case "thisweek":
		p.From = sunday
	case "last7days":
		p.From = now.Add(-week * day)
	case "lastweek":
		p = sla.Period{From: sunday.AddDate(0, 0, -week), To: sunday}
	case "thismonth":
		p.From = month
	case "last31days":
		p.From = now.Add(-31 * day)
	case "lastmonth":
		p = sla.Period{From: month.AddDate(0, -1, 0), To: month}
	case "thisquarter":
		p.From = quarter
	case "lastquarter":
		p = sla.Period{From: quarter.AddDate(0, -3, 0), To: quarter}
	case "thisyear":
		p.From = year
	case "lastyear":
		p = sla.Period{From: year.AddDate(-1, 0, 0), To: year}
	default:
		return p, false
	}
	return p, true
}

// period reads what time a report covers, the last day unless told otherwise.
func (s *Site) period(o Options) (sla.Period, error) {
	const day = 24 * time.Hour
	p, known := s.standardPeriod(o.Get("timeperiod"))
	if !known {
		p = sla.Period{From: s.Now.Add(-day), To: s.Now}
		switch {
		case o.Has("t1") || o.Has("t2"):
			if t1 := o.Int("t1", 0); t1 > 0 {
				p.From = time.Unix(int64(t1), 0).In(s.Now.Location())
			}
			if t2 := o.Int("t2", 0); t2 > 0 {
				p.To = time.Unix(int64(t2), 0).In(s.Now.Location())
			}
			if p.To.Before(p.From) {
				p.From, p.To = p.To, p.From
			}
		case o.Has("smon"):
			p.From, p.To = s.date(o, "s"), s.date(o, "e")
		}
	}
	if p.To.After(s.Now) {
		p.To = s.Now
	}
	const longest = 366 * day
	switch {
	case !p.To.After(p.From):
		return p, errPeriod
	case p.To.Sub(p.From) > longest:
		return p, errTooLong
	}
	return p, nil
}

// date reads a date given in parts, which start with "s" or "e".
func (s *Site) date(o Options, prefix string) time.Time {
	return time.Date(o.Int(prefix+"year", s.Now.Year()), time.Month(o.Int(prefix+"mon", int(s.Now.Month()))), o.Int(prefix+"day", s.Now.Day()),
		o.Int(prefix+"hour", 0), o.Int(prefix+"min", 0), o.Int(prefix+"sec", 0), 0, s.Now.Location())
}

// periodForm asks for the time that a report covers.
type periodForm struct {
	Periods []choice
	Dates   [2]dateForm
}

type dateForm struct {
	Label, Prefix                   string
	Months                          []choice
	Day, Year, Hour, Minute, Second int
}

func (s *Site) periodForm(byDefault string) periodForm {
	f := periodForm{Periods: append(slices.Clone(standardPeriods), choice{Value: "custom", Text: "* CUSTOM REPORT PERIOD *"})}
	for i := range f.Periods {
		f.Periods[i].Selected = f.Periods[i].Value == byDefault
	}
	const lastHour, lastMinute = 24, 0
	f.Dates[0] = dateForm{Label: "Start Date (Inclusive):", Prefix: "s", Day: 1, Year: s.Now.Year()}
	f.Dates[1] = dateForm{Label: "End Date (Inclusive):", Prefix: "e", Day: s.Now.Day(), Year: s.Now.Year(), Hour: lastHour, Minute: lastMinute}
	for i := range f.Dates {
		for month := time.January; month <= time.December; month++ {
			f.Dates[i].Months = append(f.Dates[i].Months, choice{strconv.Itoa(int(month)), month.String(), month == s.Now.Month()})
		}
	}
	return f
}

// parts returns the times that a time period covers within a period.
func (s *Site) parts(timePeriod string, p sla.Period) []sla.Period {
	e := timeperiod.NewEvaluatorIn(s.State.Catalog.TimePeriods(), s.Now.Location())
	if !e.Has(timePeriod) {
		return []sla.Period{p}
	}
	var out []sla.Period
	for at := p.From; at.Before(p.To); {
		if !e.IsActive(timePeriod, at) {
			next, found := e.NextValidTime(timePeriod, at)
			if !found || !next.After(at) {
				break
			}
			at = next
			continue
		}
		end := e.ActiveUntil(timePeriod, at, p.To.Sub(at))
		if !end.After(at) {
			break
		}
		out = append(out, sla.Period{From: at, To: end})
		at = end
	}
	return out
}

// assumedStates are the values of initialassumedhoststate and initialassumedservicestate.
var assumedStates = map[int]string{
	-1: sla.AssumeCurrent, 3: "UP", 4: "DOWN", 5: "UNREACHABLE", 6: "OK", 7: "UNKNOWN", 8: "WARNING", 9: "CRITICAL",
}

type assumption struct{ host, service string }

func assumptions(o Options) assumption {
	if !o.Yes("assumeinitialstates", true) {
		return assumption{}
	}
	return assumption{assumedStates[o.Int("initialassumedhoststate", 0)], assumedStates[o.Int("initialassumedservicestate", 0)]}
}

func assumedChoices(o Options, host bool) []choice {
	name, list := "initialassumedservicestate", []choice{
		{Value: "0", Text: "Unspecified"}, {Value: "-1", Text: "Current State"}, {Value: "6", Text: "Service Ok"},
		{Value: "8", Text: "Service Warning"}, {Value: "7", Text: "Service Unknown"}, {Value: "9", Text: "Service Critical"},
	}
	if host {
		name, list = "initialassumedhoststate", []choice{
			{Value: "0", Text: "Unspecified"}, {Value: "-1", Text: "Current State"}, {Value: "3", Text: "Host Up"},
			{Value: "4", Text: "Host Down"}, {Value: "5", Text: "Host Unreachable"},
		}
	}
	for i := range list {
		list[i].Selected = list[i].Value == strconv.Itoa(o.Int(name, 0))
	}
	return list
}

// rangeText describes a period at the top of a report.
type rangeText struct{ From, To, Duration string }

func (s *Site) rangeText(p sla.Period) rangeText {
	return rangeText{s.stamp(p.From), s.stamp(p.To), shortSpan(p.To.Sub(p.From))}
}
