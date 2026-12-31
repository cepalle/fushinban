// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"cmp"
	"slices"
	"strconv"

	"github.com/cepalle/shinken-go/internal/domain"
)

// tacState counts the objects in a state for tac.cgi.
type tacState struct {
	Class, Text, URL string
	Lines            []groupTotal
}

// feature is something that can be switched off, for everything or for some objects.
type feature struct {
	Name, Class string
	On          bool
	URL         string
	Lines       []groupTotal
}

type tacPage struct {
	SystemInformation         bool
	Figures                   []variable
	Outages                   int
	HostHealth, ServiceHealth health
	Hosts, Services           []tacState
	Features                  []feature
	Sound                     string
}

// health is a share of what goes well.
type health struct {
	Percent int
	Level   string // "ok", "warn" or "crit"
}

func healthOf(good, all int) health {
	const whole, fine, poor = 100, 90, 75
	h := health{Percent: whole, Level: "ok"}
	if all > 0 {
		h.Percent = good * whole / all
	}
	switch {
	case h.Percent < poor:
		h.Level = "crit"
	case h.Percent < fine:
		h.Level = "warn"
	}
	return h
}

// Tac renders tac.cgi, the overview of the monitoring.
func (s *Site) Tac(o Options) (*Page, error) {
	d := tacPage{SystemInformation: s.Rights.SystemInformation, Sound: s.sound()}
	outages := s.outages(serviceDivisor)
	d.Outages = len(outages)
	var hosts, services []*domain.ServiceStatus
	hostStates, serviceStates := make(map[int][]*domain.ServiceStatus), make(map[int][]*domain.ServiceStatus)
	counts := func(st *domain.ServiceStatus, bit int) int {
		if s.Config.TacHardOnly && st.StateType != domain.StateHard && bit != bitPending {
			return bitUpOrOK
		}
		return bit
	}
	goodHosts, allHosts, goodServices, allServices := 0, 0, 0, 0
	for i := range s.State.Hosts {
		st := s.State.Hosts[i].AsService()
		bit := counts(st, hostBit(&s.State.Hosts[i]))
		hosts = append(hosts, st)
		hostStates[bit] = append(hostStates[bit], st)
		if bit != bitPending {
			allHosts++
		}
		if bit == bitUpOrOK {
			goodHosts++
		}
	}
	for i := range s.State.Services {
		st := &s.State.Services[i]
		bit := counts(st, serviceBit(st))
		services = append(services, st)
		serviceStates[bit] = append(serviceStates[bit], st)
		if bit != bitPending {
			allServices += 2
		}
		switch bit {
		case bitUpOrOK:
			goodServices += 2
		case bitDownOrWarning, bitUnreachableOrUnknown: // half as good
			goodServices++
		}
	}
	d.HostHealth, d.ServiceHealth = healthOf(goodHosts, allHosts), healthOf(goodServices, allServices)
	for _, kind := range []struct {
		bit  int
		name string
	}{{bitDownOrWarning, "Down"}, {bitUnreachableOrUnknown, "Unreachable"}, {bitUpOrOK, "Up"}, {bitPending, "Pending"}} {
		link := func(c care) string {
			pairs := []string{"hostgroup", "all", "style", "hostdetail", "hoststatustypes", strconv.Itoa(kind.bit)}
			if c.props > 0 {
				pairs = append(pairs, "hostprops", strconv.Itoa(c.props))
			}
			return to("status.cgi", pairs...)
		}
		d.Hosts = append(d.Hosts, s.tacState("host", kind.name, kind.bit&hostProblems != 0, hostStates[kind.bit], link))
	}
	for _, kind := range []struct {
		bit  int
		name string
	}{{bitCritical, "Critical"}, {bitDownOrWarning, "Warning"}, {bitUnreachableOrUnknown, "Unknown"}, {bitUpOrOK, "Ok"}, {bitPending, "Pending"}} {
		link := func(c care) string {
			pairs := []string{"host", "all", "style", "detail", "servicestatustypes", strconv.Itoa(kind.bit)}
			if c.hosts > 0 {
				pairs = append(pairs, "hoststatustypes", strconv.Itoa(c.hosts))
			}
			if c.props > 0 {
				pairs = append(pairs, "serviceprops", strconv.Itoa(c.props))
			}
			return to("status.cgi", pairs...)
		}
		d.Services = append(d.Services, s.tacState("service", kind.name, kind.bit&serviceProblems != 0, serviceStates[kind.bit], link))
	}
	d.Features = s.features(hosts, services)
	d.Figures = s.tacFigures()
	return s.page("tac", o, frame{Class: "tac", Title: "Tactical Status Overview", Refresh: true, Data: d})
}

func (s *Site) tacState(kind, name string, isProblem bool, items []*domain.ServiceStatus, link func(care) string) tacState {
	t := tacState{Class: kind + "Header", Text: strconv.Itoa(len(items)) + " " + name, URL: link(care{})}
	if isProblem {
		t.Lines = s.handling(items, kind == "host", link)
		for i := range t.Lines {
			if i == 0 && t.Lines[i].Class == kind+"ImportantProblem" {
				t.Lines[i].Text += " Problems"
			}
		}
		return t
	}
	disabled := 0
	for _, st := range items {
		if !st.ActiveChecksEnabled {
			disabled++
		}
	}
	if disabled > 0 {
		t.Lines = []groupTotal{{Text: strconv.Itoa(disabled) + " Disabled", Class: kind + "UnimportantProblem", URL: link(care{props: propChecksDisabled})}}
	}
	return t
}

func (s *Site) tacFigures() []variable {
	figures := s.performance()
	three := func(metrics [][4]string, i int) string {
		m := metrics[i]
		return trimUnit(m[1]) + " / " + trimUnit(m[2]) + " / " + m[3]
	}
	var active, passive [2]int
	for i := range s.State.Hosts {
		if s.State.Hosts[i].CheckType == 1 {
			passive[0]++
		} else {
			active[0]++
		}
	}
	for i := range s.State.Services {
		if s.State.Services[i].CheckType == 1 {
			passive[1]++
		} else {
			active[1]++
		}
	}
	checks := func(counts [2]int, props int) []link {
		return []link{{propsURL("Host", props), strconv.Itoa(counts[0])}, {propsURL("Service", props), strconv.Itoa(counts[1])}}
	}
	const services, hosts = 0, 2
	return []variable{
		{Name: "Service Check Execution Time:", Value: three(figures[services].Metrics, 0)},
		{Name: "Service Check Latency:", Value: three(figures[services].Metrics, 1)},
		{Name: "Host Check Execution Time:", Value: three(figures[hosts].Metrics, 0)},
		{Name: "Host Check Latency:", Value: three(figures[hosts].Metrics, 1)},
		{Name: "# Active Host / Service Checks:", Links: checks(active, propActiveCheck)},
		{Name: "# Passive Host / Service Checks:", Links: checks(passive, propPassiveCheck)},
	}
}

func trimUnit(figure string) string {
	const unit = len(" sec")
	return figure[:len(figure)-unit]
}

// features tells what is switched off.
func (s *Site) features(hosts, services []*domain.ServiceStatus) []feature {
	p := &s.Program
	flapDetection := func(isHost bool) func(*domain.ServiceStatus) bool {
		return func(st *domain.ServiceStatus) bool {
			if isHost {
				return s.details(st.HostName, "").FlapDetection
			}
			return s.details(st.HostName, st.Description).FlapDetection
		}
	}
	all := func(on func(*domain.ServiceStatus) bool) [2]func(*domain.ServiceStatus) bool {
		return [2]func(*domain.ServiceStatus) bool{on, on}
	}
	command := func(on bool, enable, disable string) string {
		if on {
			enable = disable
		}
		return to("cmd.cgi", "cmd_typ", strconv.Itoa(commandNumbers[enable]))
	}
	const process = "extinfo.cgi?type=0"
	list := []struct {
		feature
		short   string // in the names of classes
		enabled [2]func(*domain.ServiceStatus) bool
		props   [2]int // of services and hosts, for those disabled
	}{
		{
			feature{Name: "Flap Detection", Class: "FlapDetection", On: p.FlapDetection, URL: command(p.FlapDetection, "ENABLE_FLAP_DETECTION", "DISABLE_FLAP_DETECTION")},
			"FlapDetection", [2]func(*domain.ServiceStatus) bool{flapDetection(false), flapDetection(true)}, [2]int{propFlapDetectionHigh, propFlapDetectionLow},
		},
		{
			feature{Name: "Notifications", Class: "Notifications", On: p.Notifications, URL: command(p.Notifications, "ENABLE_NOTIFICATIONS", "DISABLE_NOTIFICATIONS")},
			"Notifications", all(func(st *domain.ServiceStatus) bool { return st.NotificationsEnabled }), [2]int{propNotificationsDisabled, propNotificationsDisabled},
		},
		{
			feature{Name: "Event Handlers", Class: "Handlers", On: p.EventHandlers, URL: command(p.EventHandlers, "ENABLE_EVENT_HANDLERS", "DISABLE_EVENT_HANDLERS")},
			"Handlers", all(func(st *domain.ServiceStatus) bool { return st.EventHandlerEnabled }), [2]int{propHandlerDisabled, propHandlerDisabled},
		},
		{
			feature{Name: "Active Checks", Class: "ActiveChecks", On: p.ExecuteHostChecks && p.ExecuteServiceChecks, URL: process},
			"Checks", all(func(st *domain.ServiceStatus) bool { return st.ActiveChecksEnabled }), [2]int{propChecksDisabled, propChecksDisabled},
		},
		{
			feature{Name: "Passive Checks", Class: "PassiveChecks", On: p.AcceptPassiveHostChecks && p.AcceptPassiveServiceChecks, URL: process},
			"Checks", all(func(st *domain.ServiceStatus) bool { return st.PassiveChecksEnabled }), [2]int{propPassiveDisabled, propPassiveDisabled},
		},
	}
	out := make([]feature, 0, len(list))
	for _, f := range list {
		prefix := ""
		if f.short == "Checks" {
			prefix = f.Name[:len(f.Name)-len(" Checks")] // "Active" or "Passive"
		}
		for i, objects := range [][]*domain.ServiceStatus{services, hosts} {
			kind := []string{"Service", "Host"}[i]
			line := groupTotal{Text: "All " + kind + "s Enabled", Class: "featureItemEnabled" + prefix + kind + f.short}
			n, flapping := 0, 0
			for _, st := range objects {
				if !f.enabled[i](st) {
					n++
				}
				if st.Flapping {
					flapping++
				}
			}
			if n > 0 {
				line = groupTotal{Text: plural(n, kind) + " Disabled", Class: "featureItemDisabled" + prefix + kind + f.short, URL: propsURL(kind, f.props[i])}
			}
			f.Lines = append(f.Lines, line)
			if f.Class != "FlapDetection" {
				continue
			}
			line = groupTotal{Text: "No " + kind + "s Flapping", Class: "featureItem" + kind + "sNotFlapping"}
			if flapping > 0 {
				line = groupTotal{Text: plural(flapping, kind) + " Flapping", Class: "featureItem" + kind + "sFlapping", URL: propsURL(kind, propFlapping)}
			}
			f.Lines = append(f.Lines, line)
		}
		out = append(out, f.feature)
	}
	return out
}

func plural(n int, name string) string {
	if n == 1 {
		return "1 " + name
	}
	return strconv.Itoa(n) + " " + name + "s"
}

func propsURL(kind string, props int) string {
	if kind == "Host" {
		return to("status.cgi", "hostgroup", "all", "style", "hostdetail", "hostprops", strconv.Itoa(props))
	}
	return to("status.cgi", "host", "all", "style", "detail", "serviceprops", strconv.Itoa(props))
}

// outage is a host in trouble that keeps others out of reach.
type outage struct {
	Host            string
	State, Duration string
	Comments        int
	Hosts, Services int
	Severity        int
}

// outages returns the hosts that are down although their parents are up, and that others depend
// on, the most severe first. It takes divisor services to matter as much as one host.
func (s *Site) outages(divisor int) []outage {
	children := make(map[string][]string)
	for i := range s.State.Hosts {
		h := &s.State.Hosts[i]
		for _, parent := range h.Parents {
			children[parent] = append(children[parent], h.Name)
		}
	}
	var out []outage
	for i := range s.State.Hosts {
		h := &s.State.Hosts[i]
		if h.State != domain.HostDown || len(children[h.Name]) == 0 {
			continue
		}
		reached := map[string]bool{h.Name: true}
		for todo := []string{h.Name}; len(todo) > 0; todo = todo[1:] {
			for _, child := range children[todo[0]] {
				if !reached[child] {
					reached[child] = true
					todo = append(todo, child)
				}
			}
		}
		found := outage{Host: h.Name, State: h.State.String(), Duration: s.lasting(h.AsService()), Comments: len(s.comments[domain.ServiceKey{HostName: h.Name}])}
		for name := range reached {
			found.Hosts++
			found.Services += len(s.services[name])
		}
		found.Severity = found.Hosts + found.Services/max(divisor, 1)
		out = append(out, found)
	}
	slices.SortFunc(out, func(a, b outage) int { return cmp.Or(cmp.Compare(b.Severity, a.Severity), cmp.Compare(a.Host, b.Host)) })
	return out
}

const serviceDivisor = 4

// Outages renders outages.cgi.
func (s *Site) Outages(o Options) (*Page, error) {
	return s.page("outages", o, frame{Class: "outages", Title: "Network Outages", Refresh: true, Data: s.outages(o.Int("service_divisor", serviceDivisor))})
}
