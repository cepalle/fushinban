// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/sla"
)

const trendsTitle = "Trends"

// graphStates are the lines of the graph, from the worst to the best.
var (
	graphHostStates    = []string{"UP", "DOWN", "UNREACHABLE", ""}
	graphServiceStates = []string{"OK", "WARNING", "UNKNOWN", "CRITICAL", ""}
)

// area is a part of an image that leads somewhere.
type area struct {
	X0, Y0, X1, Y1 int
	URL, Title     string
}

type graphPage struct {
	Subject string
	Range   rangeText
	Image   string
	Areas   []area
	CGI     string
	Hidden  []hidden
	Lists   []input
}

// The geometry of the graph of trends.
const (
	trendsWidth, trendsLeft, trendsRight = 900, 110, 700
	trendsTop, trendsRow, trendsBottom   = 60, 25, 90
	stripWidth, stripHeight              = 500, 20
)

// Trends renders trends.cgi, or its image when the option createimage is there.
func (s *Site) Trends(ctx context.Context, o Options) (*Page, error) {
	const class = "trends"
	target, hidden := s.target(o)
	if target.Host == "" || o.Get("input") != "" && !o.Has("t1") && !o.Has("timeperiod") {
		return s.graphForm(o, "trends.cgi", trendsTitle, []input{
			yesNo("Assume Initial States:", "assumeinitialstates", true), yesNo("Assume State Retention:", "assumestateretention", true),
			yesNo("Assume States During Program Downtime:", "assumestatesduringnotrunning", true), yesNo("Include Soft States:", "includesoftstates", false),
		}, true)
	}
	if hidden {
		return s.Refused(o, class, trendsTitle, "trends for the object you requested")
	}
	if s.History == nil {
		return nil, ErrNoHistory
	}
	p, err := s.trendsPeriod(ctx, o, target)
	if err != nil {
		return s.message(o, class, trendsTitle, err.Error(), "")
	}
	assume := assumptions(o)
	states, option, assumed := graphHostStates, "initialassumedhoststate", assume.host
	if target.Service != "" {
		states, option, assumed = graphServiceStates, "initialassumedservicestate", assume.service
	}
	segments, err := s.timeline(ctx, target, p, o.Yes("includesoftstates", false), assumed)
	if err != nil {
		return nil, err
	}
	if o.Has("createimage") {
		if o.Has("smallimage") {
			return trendsStrip(p, segments).page()
		}
		return s.trendsGraph(target, p, states, segments).page()
	}
	shown := o.without("timeperiod").changed("t1", unixText(p.From), "t2", unixText(p.To))
	d := graphPage{
		Subject: target.name(""), Range: s.rangeText(p), Image: with(shown, "trends.cgi", "createimage", ""), CGI: "trends.cgi",
		Hidden: remember(shown, "initialassumedhoststate", "initialassumedservicestate", "timeperiod", "zoom", "assumeinitialstates", "includesoftstates"),
	}
	if !o.Has("nomap") {
		d.Areas = s.trendsAreas(shown, p, states, segments, !o.Has("nopopups"), max(o.Int("zoom", 4), 1))
	}
	next := "Next Host Problem"
	if target.Service != "" {
		next = "Next Service Problem"
	}
	periods := append([]choice{{Text: "[ Current time range ]"}}, standardPeriods...)
	d.Lists = []input{
		{Label: "First assumed " + strings.ToLower(target.kind()) + "state:", Name: option, Choices: assumedChoices(o, target.Service == "")},
		{Label: "Report period:", Name: "timeperiod", Choices: append(periods, choice{Value: "nextproblem", Text: next})},
		{Label: "Zoom factor:", Name: "zoom", Choices: zooms(o)},
		yesNo("Assume initial states:", "assumeinitialstates", o.Yes("assumeinitialstates", true)),
		yesNo("Include soft states:", "includesoftstates", o.Yes("includesoftstates", false)),
	}
	return s.page("graph", o, frame{Class: class, Title: target.kind() + "State " + trendsTitle, Links: s.reportLinks("trends.cgi", target, p), Data: d})
}

func zooms(o Options) []choice {
	var out []choice
	for _, factor := range []int{4, 2, 3, -2, -3, -4} {
		text := strconv.Itoa(factor)
		if factor > 0 {
			text = "+" + text
		}
		out = append(out, choice{strconv.Itoa(factor), text, factor == o.Int("zoom", 4)})
	}
	return out
}

// trendsPeriod is period, with what only the trends offer: the next problem, that starts at the
// first one after the current range.
func (s *Site) trendsPeriod(ctx context.Context, o Options, target Target) (sla.Period, error) {
	p, err := s.period(o)
	if err != nil {
		return p, err
	}
	const day = 24 * time.Hour
	if zoom := o.Int("zoom", 0); zoom < 0 { // away from the middle
		half := p.To.Sub(p.From) / 2 * time.Duration(-zoom)
		middle := p.From.Add(p.To.Sub(p.From) / 2)
		p.From, p.To = middle.Add(-min(half, 183*day)), middle.Add(min(half, 183*day))
		if p.To.After(s.Now) {
			p.To = s.Now
		}
	}
	if o.Get("timeperiod") != "nextproblem" {
		return p, nil
	}
	later := sla.Period{From: p.To, To: s.Now}
	if !later.To.After(later.From) {
		return p, nil
	}
	segments, err := s.timeline(ctx, target, later, o.Yes("includesoftstates", false), "")
	if err != nil {
		return p, err
	}
	i := slices.IndexFunc(segments, func(g segment) bool { return g.State != "" && g.State != "UP" && g.State != "OK" })
	if i < 0 {
		return p, nil
	}
	length := p.To.Sub(p.From)
	p.From = segments[i].From.Add(-length / 10)
	p.To = p.From.Add(length)
	if p.To.After(s.Now) {
		p.To = s.Now
	}
	return p, nil
}

func position(p sla.Period, at time.Time, from, width int) int {
	return from + int(float64(width)*at.Sub(p.From).Seconds()/p.To.Sub(p.From).Seconds())
}

func trendsStrip(p sla.Period, segments []segment) canvas {
	c := newCanvas(stripWidth, stripHeight)
	c.fill(0, 0, stripWidth, stripHeight, lightGrey)
	for i := range segments {
		if g := &segments[i]; g.State != "" {
			c.fill(position(p, g.From, 0, stripWidth), 0, max(position(p, g.To, 0, stripWidth), position(p, g.From, 0, stripWidth)+1), stripHeight, stateInks[g.State])
		}
	}
	c.box(0, 0, stripWidth, stripHeight, black)
	return c
}

func (s *Site) trendsGraph(target Target, p sla.Period, states []string, segments []segment) canvas {
	height := trendsTop + trendsRow*len(states) + trendsBottom
	bottom := trendsTop + trendsRow*len(states)
	c := newCanvas(trendsWidth, height)
	const center = (trendsLeft + trendsRight) / 2
	c.centered(center, 8, "State History For "+target.name(""), black)
	c.centered(center, 26, s.stamp(p.From)+" to "+s.stamp(p.To), grey)
	spent := make(map[string]time.Duration)
	for i, state := range states {
		y := trendsTop + trendsRow*i
		name := stateLabel(state)
		c.right(trendsLeft-8, y+(trendsRow-13)/2, name, black)
		c.line(trendsLeft, y, trendsRight, y, lightGrey)
	}
	for i := range segments {
		g := &segments[i]
		spent[g.State] += g.To.Sub(g.From)
		row := slices.Index(states, g.State)
		x0, x1 := position(p, g.From, trendsLeft, trendsRight-trendsLeft), position(p, g.To, trendsLeft, trendsRight-trendsLeft)
		if row < 0 {
			continue
		}
		ink := uint8(lightGrey)
		if g.State != "" {
			ink = stateInks[g.State]
		}
		c.fill(x0, trendsTop+trendsRow*row+1, max(x1, x0+1), bottom, ink)
	}
	c.box(trendsLeft, trendsTop, trendsRight+1, bottom+1, black)
	const ticks = 6
	for i := 0; i <= ticks; i++ {
		at := p.From.Add(p.To.Sub(p.From) / ticks * time.Duration(i))
		x := position(p, at, trendsLeft, trendsRight-trendsLeft)
		c.line(x, bottom, x, bottom+5, black)
		c.centered(x, bottom+8, at.In(s.Now.Location()).Format("Jan 2"), black)
		c.centered(x, bottom+22, at.In(s.Now.Location()).Format("15:04:05"), black)
	}
	const breakdown = trendsRight + 20
	c.text(breakdown, 26, "State Breakdowns:", black)
	for i, state := range states {
		name := stateLabel(state)
		y := trendsTop + trendsRow*i + (trendsRow-13)/2
		percent := 100 * spent[state].Seconds() / p.To.Sub(p.From).Seconds()
		c.text(breakdown, y, fmt.Sprintf("%-13s%6.2f%%", name, percent), black)
	}
	return c
}

// stateLabel names a state in a graph.
func stateLabel(state string) string {
	switch state {
	case "":
		return "Indeterminate"
	case "OK":
		return "Ok"
	default:
		return state[:1] + strings.ToLower(state[1:])
	}
}

// trendsAreas makes the graph lead to what happened around each state.
func (s *Site) trendsAreas(o Options, p sla.Period, states []string, segments []segment, popups bool, zoom int) []area {
	const most = 1000
	var out []area
	window := p.To.Sub(p.From) / time.Duration(zoom)
	for i := range segments {
		g := &segments[i]
		row := slices.Index(states, g.State)
		if g.State == "" || row < 0 || len(out) == most {
			continue
		}
		middle := g.From.Add(g.To.Sub(g.From) / 2)
		x0, x1 := position(p, g.From, trendsLeft, trendsRight-trendsLeft), position(p, g.To, trendsLeft, trendsRight-trendsLeft)
		a := area{
			X0: x0, X1: max(x1, x0+1), Y0: trendsTop + trendsRow*row, Y1: trendsTop + trendsRow*len(states),
			URL: with(o, "trends.cgi", "t1", unixText(middle.Add(-window/2)), "t2", unixText(middle.Add(window/2))),
		}
		if popups {
			a.Title = g.State + ": " + s.stamp(g.From) + " to " + s.stamp(g.To) + " (" + shortSpan(g.To.Sub(g.From)) + ") " + g.Output
		}
		out = append(out, a)
	}
	return out
}

// graphForm asks which object a graph is about.
func (s *Site) graphForm(o Options, cgi, title string, options []input, assumed bool) (*Page, error) {
	f := reportForm{CGI: cgi, Step: "Step 1: Select Report Type"}
	kind := o.Get("input")
	if kind == "" {
		f.Types = []choice{{Value: "gethost", Text: "Host"}, {Value: "getservice", Text: "Service"}}
		return s.page("reportform", o, frame{Class: "trends", Title: title, Data: f})
	}
	f.Step, f.Options, f.Period = "Step 2: Select "+capitalized(kind[len("get"):])+" and Report Options", options, s.periodForm("last24hours")
	if kind == "getservice" && s.hosts[o.Get("host")] != nil {
		s.chooseObject(&f, o, "services")
		f.Kind = "services"
	} else {
		s.chooseObject(&f, o, "hosts")
		f.Objects, f.Kind = f.Objects[1:], "hosts"
		if kind == "getservice" { // the host first, then its services
			f.Hidden = append(f.Hidden, hidden{"input", kind})
			f.Next = true
		}
	}
	if assumed {
		f.Hosts = assumedChoices(o, true)
		if kind == "getservice" {
			f.Hosts, f.Services = nil, assumedChoices(o, false)
		}
	}
	return s.page("reportform", o, frame{Class: "trends", Title: title, Data: f})
}
