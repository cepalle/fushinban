// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

const histogramTitle = "Alert Histogram"

// histogramLine is a state on the graph, with its bit in the option graphevents.
type histogramLine struct {
	Bit         int
	State, Name string
	Ink         uint8
	Counts      []int
}

func histogramLines(service bool) []histogramLine {
	if service {
		return []histogramLine{
			{8, "OK", "Recovery (Ok)", green, nil}, {16, "WARNING", "Warning", yellow, nil},
			{32, "UNKNOWN", "Unknown", orange, nil}, {64, "CRITICAL", "Critical", red, nil},
		}
	}
	return []histogramLine{{1, "UP", "Recovery (Up)", green, nil}, {2, "DOWN", "Down", red, nil}, {4, "UNREACHABLE", "Unreachable", darkRed, nil}}
}

// breakdown sorts times into the columns of a histogram.
type breakdown struct {
	Name, Title string
	Columns     int
	// Every is how many columns there are between two labels.
	Every int
	Of    func(time.Time) int
	Label func(int) string
}

const quarters = 4 // columns an hour

var breakdowns = []breakdown{
	{"monthly", "Month", 12, 1, func(t time.Time) int { return int(t.Month()) - 1 }, func(i int) string { return time.Month(i + 1).String()[:3] }},
	{"dayofmonth", "Day of the Month", 31, 1, func(t time.Time) int { return t.Day() - 1 }, func(i int) string { return strconv.Itoa(i + 1) }},
	{"dayofweek", "Day of the Week", 7, 1, func(t time.Time) int { return int(t.Weekday()) }, func(i int) string { return time.Weekday(i).String()[:3] }},
	{
		"hourly", "Hour of the Day", 24 * quarters, 2 * quarters,
		func(t time.Time) int { return t.Hour()*quarters + t.Minute()*quarters/60 }, func(i int) string { return pad(i/quarters) + ":00" },
	},
}

func breakdownOf(o Options) *breakdown {
	for i := range breakdowns {
		if breakdowns[i].Name == o.Get("breakdown") {
			return &breakdowns[i]
		}
	}
	return &breakdowns[len(breakdowns)-1]
}

var graphedEvents = map[bool][]choice{
	false: {
		{"7", "All host events", false}, {"6", "Host problem events", false}, {"1", "Host up events", false},
		{"2", "Host down events", false}, {"4", "Host unreachable events", false},
	},
	true: {
		{"120", "All service events", false}, {"112", "Service problem events", false}, {"8", "Service ok events", false},
		{"16", "Service warning events", false}, {"32", "Service unknown events", false}, {"64", "Service critical events", false},
	},
}

func (o Options) selected(name, byDefault string, choices []choice) []choice {
	out := make([]choice, len(choices))
	copy(out, choices)
	value := o.Get(name)
	if value == "" {
		value = byDefault
	}
	for i := range out {
		out[i].Selected = out[i].Value == value
	}
	return out
}

// histogramInputs are the options of the graph.
func histogramInputs(o Options, service bool) []input {
	var kinds []choice
	for _, b := range breakdowns {
		kinds = append(kinds, choice{Value: b.Name, Text: b.Title})
	}
	everything := graphedEvents[service][0].Value
	return []input{
		{Label: "Breakdown type:", Name: "breakdown", Choices: o.selected("breakdown", "hourly", kinds)},
		{Label: "Events to graph:", Name: "graphevents", Choices: o.selected("graphevents", everything, graphedEvents[service])},
		{Label: "State types to graph:", Name: "graphstatetypes", Choices: o.selected("graphstatetypes", "2", []choice{
			{"2", "Hard states", false}, {"1", "Soft states", false}, {"3", "Hard and soft states", false},
		})},
		yesNo("Ignore repeated states:", "newstatesonly", o.Yes("newstatesonly", false)),
	}
}

// Histogram renders histogram.cgi, or its image when the option createimage is there.
func (s *Site) Histogram(ctx context.Context, o Options) (*Page, error) {
	const class = "histogram"
	target, hiddenObject := s.target(o)
	if target.Host == "" || o.Get("input") != "" && !o.Has("t1") && !o.Has("timeperiod") {
		return s.graphForm(o, "histogram.cgi", histogramTitle, histogramInputs(o, o.Get("input") == "getservice"), false)
	}
	if hiddenObject {
		return s.Refused(o, class, histogramTitle, "the histogram of the object you requested")
	}
	if s.History == nil {
		return nil, ErrNoHistory
	}
	p, err := s.period(o)
	if err != nil {
		return s.message(o, class, histogramTitle, err.Error(), "")
	}
	if !o.Has("createimage") {
		shown := o.without("timeperiod").changed("t1", unixText(p.From), "t2", unixText(p.To))
		d := graphPage{
			Subject: target.name(""), Range: s.rangeText(p), Image: with(shown, "histogram.cgi", "createimage", ""), CGI: "histogram.cgi",
			Hidden: remember(shown, "timeperiod", "breakdown", "graphevents", "graphstatetypes", "newstatesonly"),
		}
		d.Lists = append([]input{{Label: "Report period:", Name: "timeperiod", Choices: append([]choice{{Text: "[ Current time range ]"}}, standardPeriods...)}},
			histogramInputs(o, target.Service != "")...)
		return s.page("graph", o, frame{Class: class, Title: target.kind() + histogramTitle, Links: s.reportLinks("histogram.cgi", target, p), Data: d})
	}

	by := breakdownOf(o)
	lines := histogramLines(target.Service != "")
	kept := lines[:0]
	for _, l := range lines {
		if o.Int("graphevents", 255)&l.Bit != 0 {
			l.Counts = make([]int, by.Columns)
			kept = append(kept, l)
		}
	}
	types, last := o.Int("graphstatetypes", summaryHard), ""
	target.HardOnly = types == summaryHard
	err = s.History.EachStateChange(ctx, target, p, func(e *domain.StateHistoryEntry) error {
		isHard, state := e.StateType == domain.StateHard, strings.ToUpper(e.State)
		if e.First || (e.ObjectType == domain.ObjectService) != (target.Service != "") ||
			isHard && types&summaryHard == 0 || !isHard && types&summarySoft == 0 {
			return nil
		}
		repeated := state == last
		last = state
		if repeated && o.Yes("newstatesonly", false) {
			return nil
		}
		for i := range kept {
			if kept[i].State == state {
				kept[i].Counts[by.Of(e.OccurredAt.In(s.Now.Location()))]++
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return histogramGraph("Alert Histogram For "+target.name(""), s.stamp(p.From)+" to "+s.stamp(p.To), by, kept).page()
}

func histogramGraph(title, dates string, by *breakdown, lines []histogramLine) canvas {
	const (
		width, height = 900, 320
		left, right   = 60, 580
		top, bottom   = 55, 245
		center        = (left + right) / 2
	)
	c := newCanvas(width, height)
	c.centered(center, 8, title, black)
	c.centered(center, 26, dates, grey)
	most := 1
	for _, l := range lines {
		for _, n := range l.Counts {
			most = max(most, n)
		}
	}
	const rows = 5
	step := (most + rows - 1) / rows
	scale := step * rows
	for i := 0; i <= rows; i++ {
		y := bottom - (bottom-top)*i/rows
		c.line(left, y, right, y, lightGrey)
		c.right(left-6, y-6, strconv.Itoa(step*i), black)
	}
	x := func(column int) int { return left + (right-left)*column/by.Columns }
	for i := 0; i <= by.Columns; i += by.Every {
		c.line(x(i), bottom, x(i), bottom+5, black)
		c.centered(x(i), bottom+8, by.Label(i%by.Columns), black)
	}
	c.box(left, top, right+1, bottom+1, black)
	c.centered(center, bottom+30, by.Title, black)
	c.text(4, top-16, "Number of Events", black)
	for _, l := range lines {
		for i := range l.Counts { // the last column leads back to the first
			y := func(n int) int { return bottom - (bottom-top)*n/scale }
			from, to := y(l.Counts[i]), y(l.Counts[(i+1)%by.Columns])
			c.line(x(i), from, x(i+1), to, l.Ink)
			c.line(x(i), from+1, x(i+1), to+1, l.Ink)
		}
	}
	const table, rowHeight = right + 20, 18
	c.text(table, top, "EVENT TYPE       MIN  MAX   SUM    AVG", black)
	c.line(table, top+15, width-10, top+15, black)
	for i, l := range lines {
		least, greatest, sum := l.Counts[0], 0, 0
		for _, n := range l.Counts {
			least, greatest, sum = min(least, n), max(greatest, n), sum+n
		}
		y := top + rowHeight*(i+1)
		c.fill(table, y+2, table+9, y+11, l.Ink)
		c.text(table+14, y, fmt.Sprintf("%-14s%4d %4d %5d %6.2f", l.Name, least, greatest, sum, float64(sum)/float64(by.Columns)), black)
	}
	return c
}
