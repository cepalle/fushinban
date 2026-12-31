// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"cmp"
	"fmt"
	"html/template"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// The bits of hoststatustypes and servicestatustypes.
const (
	bitPending = 1 << iota
	bitUpOrOK
	bitDownOrWarning
	bitUnreachableOrUnknown
	bitCritical

	allHostTypes    = bitPending | bitUpOrOK | bitDownOrWarning | bitUnreachableOrUnknown
	allServiceTypes = allHostTypes | bitCritical
	hostProblems    = bitDownOrWarning | bitUnreachableOrUnknown
	serviceProblems = hostProblems | bitCritical
)

// The bits of hostprops and serviceprops.
const (
	propInDowntime = 1 << iota
	propNoDowntime
	propAcknowledged
	propUnacknowledged
	propChecksDisabled
	propChecksEnabled
	propHandlerDisabled
	propHandlerEnabled
	propFlapDetectionLow  // disabled for hosts, enabled for services
	propFlapDetectionHigh // the opposite
	propFlapping
	propNotFlapping
	propNotificationsDisabled
	propNotificationsEnabled
	propPassiveDisabled
	propPassiveEnabled
	propPassiveCheck
	propActiveCheck
	propHard
	propSoft

	// unhandled is what the pages look for to tell the problems nobody takes care of.
	unhandled = propNoDowntime | propUnacknowledged | propChecksEnabled
)

func hostBit(h *domain.HostStatus) int {
	switch h.State {
	case domain.HostUp:
		return bitUpOrOK
	case domain.HostDown:
		return bitDownOrWarning
	case domain.HostUnreachable:
		return bitUnreachableOrUnknown
	default:
		return bitPending
	}
}

func serviceBit(svc *domain.ServiceStatus) int {
	switch svc.State {
	case domain.ServiceOK:
		return bitUpOrOK
	case domain.ServiceWarning:
		return bitDownOrWarning
	case domain.ServiceCritical:
		return bitCritical
	case domain.ServiceUnknown:
		return bitUnreachableOrUnknown
	default:
		return bitPending
	}
}

// has reports whether an object has all the properties asked for.
func (s *Site) has(wanted int, st *domain.ServiceStatus, isHost bool) bool {
	if wanted == 0 {
		return true
	}
	either := func(is bool, yes, no int) int {
		if is {
			return yes
		}
		return no
	}
	held := either(st.DowntimeDepth > 0, propInDowntime, propNoDowntime) |
		either(st.Acknowledged, propAcknowledged, propUnacknowledged) |
		either(st.ActiveChecksEnabled, propChecksEnabled, propChecksDisabled) |
		either(st.EventHandlerEnabled, propHandlerEnabled, propHandlerDisabled) |
		either(st.Flapping, propFlapping, propNotFlapping) |
		either(st.NotificationsEnabled, propNotificationsEnabled, propNotificationsDisabled) |
		either(st.PassiveChecksEnabled, propPassiveEnabled, propPassiveDisabled) |
		either(st.CheckType == 1, propPassiveCheck, propActiveCheck) |
		either(st.StateType == domain.StateHard, propHard, propSoft)
	if wanted&(propFlapDetectionLow|propFlapDetectionHigh) != 0 {
		held |= either(s.details(st.HostName, st.Description).FlapDetection == isHost, propFlapDetectionHigh, propFlapDetectionLow)
	}
	return wanted&^held == 0
}

// statusQuery is what the options of status.cgi ask for.
type statusQuery struct {
	o                       Options
	host, hostGroup, svcGrp string // "all" for each of them
	style                   string
	hostTypes, svcTypes     int
	hostProps, svcProps     int
	serviceFilter           *regexp.Regexp
	pattern                 *regexp.Regexp // of host names, when a search found several
	descriptions            map[string]bool
	found                   map[string]bool
}

func (s *Site) statusQuery(o Options) *statusQuery {
	q := &statusQuery{
		o: o, host: o.Get("host"), hostGroup: o.Get("hostgroup"), svcGrp: o.Get("servicegroup"),
		style: o.Get("style"), hostTypes: o.Int("hoststatustypes", allHostTypes), svcTypes: o.Int("servicestatustypes", allServiceTypes),
		hostProps: o.Int("hostprops", 0), svcProps: o.Int("serviceprops", 0),
	}
	if raw := o.Get("servicefilter"); raw != "" {
		if re, err := regexp.Compile(raw); err == nil {
			q.serviceFilter = re
		}
	}
	if o.Has("navbarsearch") && q.host != "" && q.host != "all" {
		s.search(q)
	}
	if q.hostGroup == "" && q.svcGrp == "" && q.host == "" {
		q.host = "all"
	}
	if q.style == "" {
		q.style = "overview"
		if q.host != "" {
			q.style = "detail"
		}
	}
	if q.host != "" && q.style != "hostdetail" {
		q.style = "detail"
	}
	return q
}

// search looks for what the search box of the pages was given: a host by its name, its address or
// its alias, else a group, else a service. "*" stands for anything.
func (s *Site) search(q *statusQuery) {
	text := q.host
	if s.hosts[text] != nil {
		return
	}
	expr := "(?i)" + strings.ReplaceAll(regexp.QuoteMeta(text), `\*`, ".*")
	if strings.Contains(text, "*") {
		expr = "(?i)^" + strings.TrimPrefix(expr, "(?i)") + "$"
	}
	pattern := regexp.MustCompile(expr) // quoted
	q.found = make(map[string]bool)
	for i := range s.State.Hosts {
		h := &s.State.Hosts[i]
		if pattern.MatchString(h.Name) || pattern.MatchString(h.DisplayName) ||
			s.Config.SearchAddresses && pattern.MatchString(h.Address) ||
			s.Config.SearchAliases && pattern.MatchString(h.Alias) {
			q.found[h.Name] = true
		}
	}
	if len(q.found) > 0 {
		return
	}
	for _, g := range s.hostGroups() {
		if strings.EqualFold(g.Name, text) || strings.EqualFold(g.Alias, text) {
			q.host, q.hostGroup, q.found = "", g.Name, nil
			return
		}
	}
	for _, g := range s.serviceGroups() {
		if strings.EqualFold(g.Name, text) || strings.EqualFold(g.Alias, text) {
			q.host, q.svcGrp, q.found = "", g.Name, nil
			return
		}
	}
	q.found, q.descriptions = nil, make(map[string]bool)
	for i := range s.State.Services {
		svc := &s.State.Services[i]
		if pattern.MatchString(svc.Description) || pattern.MatchString(svc.DisplayName) {
			q.descriptions[svc.Description] = true
		}
	}
}

// chosenHosts returns the hosts that the page is about, whatever their state.
func (s *Site) chosenHosts(q *statusQuery) []*domain.HostStatus {
	if q.svcGrp != "" {
		return s.hostsOf(s.chosenServices(q))
	}
	if q.hostGroup != "" && q.hostGroup != "all" {
		for _, g := range s.hostGroups() {
			if g.Name == q.hostGroup {
				return s.members(&g)
			}
		}
		return nil
	}
	var out []*domain.HostStatus
	for i := range s.State.Hosts {
		h := &s.State.Hosts[i]
		switch {
		case q.hostGroup != "", q.host == "all":
		case q.found != nil:
			if !q.found[h.Name] {
				continue
			}
		case q.descriptions != nil:
			if !slices.ContainsFunc(s.services[h.Name], func(svc *domain.ServiceStatus) bool { return q.descriptions[svc.Description] }) {
				continue
			}
		case h.Name != q.host:
			continue
		}
		out = append(out, h)
	}
	return out
}

// hostsOf returns the hosts of services, once each and in the same order.
func (s *Site) hostsOf(services []*domain.ServiceStatus) []*domain.HostStatus {
	var out []*domain.HostStatus
	seen := make(map[string]bool)
	for _, svc := range services {
		if h := s.hosts[svc.HostName]; h != nil && !seen[h.Name] {
			seen[h.Name] = true
			out = append(out, h)
		}
	}
	return out
}

// chosenServices returns the services that the page is about, whatever their state.
func (s *Site) chosenServices(q *statusQuery) []*domain.ServiceStatus {
	var out []*domain.ServiceStatus
	switch {
	case q.svcGrp == "all":
		seen := make(map[domain.ServiceKey]bool)
		for _, g := range s.serviceGroups() {
			for _, svc := range s.serviceMembers(&g) {
				if !seen[svc.Key()] {
					seen[svc.Key()] = true
					out = append(out, svc)
				}
			}
		}
	case q.svcGrp != "":
		for _, g := range s.serviceGroups() {
			if g.Name == q.svcGrp {
				out = s.serviceMembers(&g)
			}
		}
	case q.host == "all", q.hostGroup == "all": // even the services whose host is out of reach
		for i := range s.State.Services {
			out = append(out, &s.State.Services[i])
		}
	default:
		for _, h := range s.chosenHosts(q) {
			out = append(out, s.services[h.Name]...)
		}
		if len(out) == 0 && s.hosts[q.host] == nil {
			out = append(out, s.services[q.host]...)
		}
	}
	return slices.DeleteFunc(out, func(svc *domain.ServiceStatus) bool {
		return q.serviceFilter != nil && !q.serviceFilter.MatchString(svc.Description) ||
			q.descriptions != nil && !q.descriptions[svc.Description]
	})
}

func (s *Site) keepsHost(q *statusQuery, h *domain.HostStatus) bool {
	return q.hostTypes&hostBit(h) != 0 && s.has(q.hostProps, h.AsService(), true)
}

func (s *Site) keepsService(q *statusQuery, svc *domain.ServiceStatus) bool {
	if q.svcTypes&serviceBit(svc) == 0 || !s.has(q.svcProps, svc, false) {
		return false
	}
	if q.hostTypes == allHostTypes && q.hostProps == 0 {
		return true
	}
	h := s.hosts[svc.HostName]
	return h == nil || s.keepsHost(q, h)
}

// total is a number of objects in a state, and the page that lists them.
type total struct {
	Name, Class, URL string
	Count            int
}

type statusTotals struct {
	Hosts, Services               []total
	HostProblems, AllHosts        total
	ServiceProblems, AllServices  total
	ShownHostTypes, ShownSvcTypes int
}

var (
	hostTypeNames = []struct {
		bit  int
		name string
	}{{bitUpOrOK, "UP"}, {bitDownOrWarning, "DOWN"}, {bitUnreachableOrUnknown, "UNREACHABLE"}, {bitPending, "PENDING"}}
	serviceTypeNames = []struct {
		bit  int
		name string
	}{{bitUpOrOK, "OK"}, {bitDownOrWarning, "WARNING"}, {bitUnreachableOrUnknown, "UNKNOWN"}, {bitCritical, "CRITICAL"}, {bitPending, "PENDING"}}
)

func (s *Site) totals(q *statusQuery) statusTotals {
	var hosts, services [bitCritical + 1]int
	for _, h := range s.chosenHosts(q) {
		hosts[hostBit(h)]++
	}
	for _, svc := range s.chosenServices(q) {
		services[serviceBit(svc)]++
	}
	target := url.Values{}
	for name, value := range map[string]string{"host": q.host, "hostgroup": q.hostGroup, "servicegroup": q.svcGrp} {
		if value != "" {
			target.Set(name, value)
		}
	}
	if q.hostGroup != "" || q.svcGrp != "" {
		target.Set("style", q.style)
	}
	to := func(pairs ...any) string {
		v := url.Values{}
		for name, values := range target {
			v[name] = values
		}
		for i := 0; i+1 < len(pairs); i += 2 {
			v.Set(fmt.Sprint(pairs[i]), fmt.Sprint(pairs[i+1]))
		}
		return "status.cgi?" + v.Encode()
	}
	class := func(prefix, name string, count int) string {
		if count == 0 {
			return prefix
		}
		return prefix + name
	}
	t := statusTotals{}
	problems, all := 0, 0
	for _, kind := range hostTypeNames {
		n := hosts[kind.bit]
		all += n
		if kind.bit&hostProblems != 0 {
			problems += n
		}
		t.Hosts = append(t.Hosts, total{kind.name, class("hostTotals", kind.name, n), to("hoststatustypes", kind.bit), n})
	}
	t.HostProblems = total{"", class("hostTotals", "PROBLEMS", problems), to("hoststatustypes", hostProblems), problems}
	t.AllHosts = total{"", "hostTotals", to(), all}
	problems, all = 0, 0
	if q.style == "hostdetail" {
		target.Del("style")
	}
	for _, kind := range serviceTypeNames {
		n := services[kind.bit]
		all += n
		if kind.bit&serviceProblems != 0 {
			problems += n
		}
		t.Services = append(t.Services, total{
			kind.name, class("serviceTotals", kind.name, n), to("servicestatustypes", kind.bit, "hoststatustypes", q.hostTypes), n,
		})
	}
	t.ServiceProblems = total{"", class("serviceTotals", "PROBLEMS", problems), to("servicestatustypes", serviceProblems, "hoststatustypes", q.hostTypes), problems}
	t.AllServices = total{"", "serviceTotals", to("hoststatustypes", q.hostTypes), all}
	return t
}

// statusIcon is a sign next to the name of a host or of a service.
type statusIcon struct {
	Image, Meaning string
	URL            template.URL
	Target         string
}

// icons returns the signs next to a host, or to a service.
func (s *Site) icons(st *domain.ServiceStatus, isHost bool) []statusIcon {
	kind, address := "service", to("extinfo.cgi", "type", "2", "host", st.HostName, "service", st.Description)
	if isHost {
		kind, address = "host", to("extinfo.cgi", "type", "1", "host", st.HostName)
	}
	about := template.URL(address) // #nosec G203 -- made here, with its values escaped
	var out []statusIcon
	add := func(shown bool, image, meaning string, where template.URL) {
		if shown {
			out = append(out, statusIcon{Image: image, Meaning: meaning, URL: about + where})
		}
	}
	comments := len(s.comments[domain.ServiceKey{HostName: st.HostName, Description: st.Description}])
	plural := "s"
	if comments == 1 {
		plural = ""
	}
	add(comments > 0, "comment.gif", fmt.Sprintf("This %s has %d comment%s associated with it", kind, comments, plural), "#comments")
	add(st.Acknowledged, "ack.gif", "This "+kind+" problem has been acknowledged", "#comments")
	if !st.ActiveChecksEnabled {
		if st.PassiveChecksEnabled {
			add(true, "passiveonly.gif", "Active checks of the "+kind+" have been disabled - only passive checks are being accepted", "")
		} else {
			add(true, "disabled.gif", "Active and passive checks have been disabled for this "+kind, "")
		}
	}
	add(!st.NotificationsEnabled, "ndisabled.gif", "Notifications for this "+kind+" have been disabled", "")
	add(st.Flapping, "flapping.gif", "This "+kind+" is flapping between states", "")
	add(st.DowntimeDepth > 0, "downtime.gif", "This "+kind+" is currently in a period of scheduled downtime", "")
	name := strings.ToUpper(kind[:1]) + kind[1:]
	if st.NotesURL != "" {
		out = append(out, statusIcon{"notes.gif", "View Extra " + name + " Notes", s.expand(st.NotesURL, st), s.Config.NotesURLTarget})
	}
	if st.ActionURL != "" {
		out = append(out, statusIcon{"action.gif", "Perform Extra " + name + " Actions", s.expand(st.ActionURL, st), s.Config.ActionURLTarget})
	}
	if st.IconImage != "" {
		out = append(out, statusIcon{"logos/" + st.IconImage, st.IconImageAlt, about, ""})
	}
	return out
}

// expand replaces the macros that the addresses of notes and actions hold.
func (s *Site) expand(address string, st *domain.ServiceStatus) template.URL {
	if !strings.Contains(address, "$") {
		return External(address)
	}
	alias, ip := st.HostName, ""
	if h := s.hosts[st.HostName]; h != nil {
		alias, ip = cmp.Or(h.Alias, h.Name), h.Address
	}
	return External(strings.NewReplacer(
		"$HOSTNAME$", url.QueryEscape(st.HostName), "$HOSTALIAS$", url.QueryEscape(alias), "$HOSTADDRESS$", url.QueryEscape(ip),
		"$SERVICEDESC$", url.QueryEscape(st.Description), "$HOSTDISPLAYNAME$", url.QueryEscape(st.DisplayName),
	).Replace(address))
}

// to returns the address of a page.
func to(cgi string, pairs ...string) string {
	var b strings.Builder
	b.WriteString(cgi)
	for i := 0; i+1 < len(pairs); i += 2 {
		if i == 0 {
			b.WriteByte('?')
		} else {
			b.WriteByte('&')
		}
		b.WriteString(url.QueryEscape(pairs[i]))
		if pairs[i+1] != "" {
			b.WriteByte('=')
			b.WriteString(url.QueryEscape(pairs[i+1]))
		}
	}
	return b.String()
}

// statusRow is a host or a service in a list.
type statusRow struct {
	HostName, HostTitle, HostURL, HostClass string
	HostIcons                               []statusIcon
	ShowHost                                bool // once for services of the same host

	Description, ServiceURL, ServiceClass string
	Icons                                 []statusIcon

	Status, Class, Background string
	LastCheck, Duration       string
	Attempt                   string
	Output                    any
}

// handledSuffix completes the class of a problem that somebody takes care of.
func handledSuffix(st *domain.ServiceStatus) string {
	switch {
	case st.Acknowledged:
		return "ACK"
	case st.DowntimeDepth > 0:
		return "SCHED"
	default:
		return ""
	}
}

func (s *Site) saying(st *domain.ServiceStatus) any {
	if st.LastCheck != nil && !st.LastCheck.IsZero() || st.Output != "" {
		return s.output(st.Output)
	}
	if st.NextCheck != nil && st.ActiveChecksEnabled {
		return "Check scheduled for " + s.stamp(*st.NextCheck)
	}
	return "Not scheduled to be checked..."
}

func (s *Site) hostRow(h *domain.HostStatus, i int) statusRow {
	st := h.AsService()
	r := statusRow{
		HostName: h.Name, HostTitle: h.Address, HostURL: to("extinfo.cgi", "type", "1", "host", h.Name),
		HostIcons: s.icons(st, true), ShowHost: true, Status: h.State.String(),
		LastCheck: s.time(h.LastCheck), Duration: s.lasting(st), Output: s.saying(st),
		Class: "statusHOST" + h.State.String(), Background: rowClass("status", i),
	}
	if h.State.IsProblem() {
		suffix := handledSuffix(st)
		r.Class += suffix
		r.Background = "statusBG" + h.State.String() + suffix
	}
	r.HostClass = r.Class
	return r
}

func (s *Site) serviceRow(svc *domain.ServiceStatus, i int) statusRow {
	r := statusRow{
		HostName: svc.HostName, HostURL: to("extinfo.cgi", "type", "1", "host", svc.HostName),
		Description: cmp.Or(svc.DisplayName, svc.Description),
		ServiceURL:  to("extinfo.cgi", "type", "2", "host", svc.HostName, "service", svc.Description),
		Icons:       s.icons(svc, false), Status: svc.State.String(), Class: "status" + svc.State.String(),
		LastCheck: s.time(svc.LastCheck), Duration: s.lasting(svc), Output: s.saying(svc),
		Attempt: strconv.Itoa(max(svc.Attempt, 1)) + "/" + strconv.Itoa(max(svc.MaxAttempts, 1)),
	}
	r.Background = rowClass("status", i)
	r.HostClass = r.Background
	if svc.State.IsProblem() {
		r.Background = "statusBG" + svc.State.String() + handledSuffix(svc)
	}
	r.ServiceClass = r.Background
	if h := s.hosts[svc.HostName]; h != nil {
		r.HostTitle = h.Address
		r.HostIcons = s.icons(h.AsService(), true)
		if h.State.IsProblem() {
			r.HostClass = "statusHOST" + h.State.String() + handledSuffix(h.AsService())
		}
	}
	return r
}

// The columns that rows can be sorted by, by sortoption.
const (
	sortHost = iota + 1
	sortService
	sortStatus
	sortLastCheck
	sortAttempt
	sortDuration
	sortNextCheck
	sortHostStatus
	sortHostUrgency
)

// severity orders states from the best to the worst.
func severity(bit int) int { return bit }

func timeOf(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// compareBy orders objects by a column.
func (s *Site) compareBy(option int) func(a, b *domain.ServiceStatus) int {
	hostRank := func(name string) int {
		if h := s.hosts[name]; h != nil {
			return severity(hostBit(h))
		}
		return 0
	}
	return func(a, b *domain.ServiceStatus) int {
		switch option {
		case sortService:
			return cmp.Compare(strings.ToLower(a.Description), strings.ToLower(b.Description))
		case sortStatus:
			return cmp.Compare(severity(serviceBit(a)), severity(serviceBit(b)))
		case sortHostStatus, sortHostUrgency:
			return cmp.Compare(hostRank(a.HostName), hostRank(b.HostName))
		case sortLastCheck:
			return timeOf(a.LastCheck).Compare(timeOf(b.LastCheck))
		case sortNextCheck:
			return timeOf(a.NextCheck).Compare(timeOf(b.NextCheck))
		case sortAttempt:
			return cmp.Compare(a.Attempt, b.Attempt)
		case sortDuration: // the shortest first
			return timeOf(b.LastStateChange).Compare(timeOf(a.LastStateChange))
		default:
			return cmp.Compare(strings.ToLower(a.HostName), strings.ToLower(b.HostName))
		}
	}
}

func (s *Site) sort(o Options, items []*domain.ServiceStatus) {
	order := o.Int("sorttype", 0)
	option := o.Int("sortoption", 0)
	if order == 0 && option == 0 {
		return
	}
	compare := s.compareBy(option)
	slices.SortStableFunc(items, func(a, b *domain.ServiceStatus) int {
		if order == 2 {
			return compare(b, a)
		}
		return compare(a, b)
	})
}

// column is the title of a column, with the addresses that sort by it.
type column struct{ Title, Ascending, Descending string }

// columns returns the titles of a table that this page sorts.
func columns(o Options, cgi string, titles ...any) []column {
	out := make([]column, 0, len(titles)/2)
	for i := 0; i+1 < len(titles); i += 2 {
		c := column{Title: fmt.Sprint(titles[i])}
		if option, ok := titles[i+1].(int); ok && option > 0 {
			c.Ascending = with(o, cgi, "sorttype", "1", "sortoption", strconv.Itoa(option))
			c.Descending = with(o, cgi, "sorttype", "2", "sortoption", strconv.Itoa(option))
		}
		out = append(out, c)
	}
	return out
}

// with returns the address of this same page with other options.
func with(o Options, cgi string, pairs ...string) string {
	v := url.Values{}
	for name, values := range o {
		v[name] = values
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		v.Set(pairs[i], pairs[i+1])
	}
	return cgi + "?" + v.Encode()
}

// choice is an entry of a list in a form.
type choice struct {
	Value, Text string
	Selected    bool
}

// pages tells which part of a list a page shows, and how to reach the others.
type pages struct {
	Limits       []choice
	Hidden       []hidden
	First, Last  int
	Total        int
	Previous, On string
}

type hidden struct{ Name, Value string }

// remember returns the options of this page for a form to send back, except some.
func remember(o Options, except ...string) []hidden {
	var out []hidden
	for name, values := range o {
		if slices.Contains(except, name) {
			continue
		}
		for _, value := range values {
			out = append(out, hidden{name, value})
		}
	}
	slices.SortFunc(out, func(a, b hidden) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Value, b.Value)) })
	return out
}

func paginate[T any](s *Site, o Options, cgi string, items []T) ([]T, pages) {
	limit := max(o.Int("limit", s.Config.ResultLimit), 0)
	start := min(max(o.Int("start", 0), 0), len(items))
	end := len(items)
	if limit > 0 {
		end = min(start+limit, len(items))
	}
	p := pages{Hidden: remember(o, "limit", "start"), Total: len(items), Last: end}
	if end > start {
		p.First = start + 1
	}
	standard := []int{50, 100, 250, 1000, 0}
	if !slices.Contains(standard, limit) {
		standard = append([]int{limit}, standard...)
	}
	for _, n := range standard {
		text := strconv.Itoa(n)
		if n == 0 {
			text = "All"
		}
		p.Limits = append(p.Limits, choice{strconv.Itoa(n), text, n == limit})
	}
	if start > 0 {
		p.Previous = with(o, cgi, "start", strconv.Itoa(max(start-limit, 0)))
	}
	if end < len(items) {
		p.On = with(o, cgi, "start", strconv.Itoa(end))
	}
	return items[start:end], p
}

type statusPage struct {
	Heading string
	Totals  statusTotals
	Filters [][2]string
	Pages   pages
	Columns []column
	Rows    []statusRow
	Hosts   bool // the rows are hosts
	Groups  []statusGroup
	OfHosts bool // the groups are host groups
	Sound   string
	Splunk  bool
	PerLine int
}

// Status renders status.cgi.
func (s *Site) Status(o Options) (*Page, error) {
	q := s.statusQuery(o)
	d := statusPage{Totals: s.totals(q), Filters: q.filters(), Sound: s.sound(), PerLine: max(o.Int("columns", 3), 1)}
	name := "status"
	what := map[string]string{
		"overview": "Service Overview", "summary": "Status Summary", "grid": "Status Grid",
		"hostdetail": "Host Status Details", "detail": "Service Status Details",
	}[q.style]
	if what == "" {
		q.style, what = "detail", "Service Status Details"
	}
	d.Heading = what + " For " + q.subject()
	switch q.style {
	case "detail":
		services := slices.DeleteFunc(s.chosenServices(q), func(svc *domain.ServiceStatus) bool { return !s.keepsService(q, svc) })
		s.sort(o, services)
		services, d.Pages = paginate(s, o, "status.cgi", services)
		d.Columns = columns(o, "status.cgi", "Host", sortHost, "Service", sortService, "Status", sortStatus,
			"Last Check", sortLastCheck, "Duration", sortDuration, "Attempt", sortAttempt, "Status Information", nil)
		for i, svc := range services {
			r := s.serviceRow(svc, i)
			r.ShowHost = i == 0 || services[i-1].HostName != svc.HostName
			d.Rows = append(d.Rows, r)
		}
	case "hostdetail":
		d.Hosts = true
		var states []*domain.ServiceStatus
		for _, h := range s.chosenHosts(q) {
			if s.keepsHost(q, h) {
				states = append(states, h.AsService())
			}
		}
		s.sort(o, states)
		states, d.Pages = paginate(s, o, "status.cgi", states)
		d.Columns = columns(o, "status.cgi", "Host", sortHost, "Status", sortHostStatus,
			"Last Check", sortLastCheck, "Duration", sortDuration, "Status Information", nil)
		for i, st := range states {
			d.Rows = append(d.Rows, s.hostRow(s.hosts[st.HostName], i))
		}
	default:
		name = "status" + q.style
		d.Groups, d.OfHosts = s.statusGroups(q), q.hostGroup != ""
	}
	return s.page(name, o, frame{
		Class: "status", Title: "Current Network Status", Refresh: true, Links: q.links(), Data: d,
	})
}

func (q *statusQuery) subject() string {
	name := func(value, all, one string) string {
		if value == "all" {
			return all
		}
		return one + " '" + value + "'"
	}
	switch {
	case q.host != "":
		return name(q.host, "All Hosts", "Host")
	case q.svcGrp != "":
		return name(q.svcGrp, "All Service Groups", "Service Group")
	default:
		return name(q.hostGroup, "All Host Groups", "Host Group")
	}
}

func (q *statusQuery) links() []link {
	switch {
	case q.host != "":
		who := "For This Host"
		if q.host == "all" {
			who = "For All Hosts"
		}
		return []link{
			{to("history.cgi", "host", q.host), "View History " + who},
			{to("notifications.cgi", "host", q.host), "View Notifications " + who},
			{to("status.cgi", "hostgroup", "all", "style", "hostdetail"), "View Host Status Detail For All Hosts"},
		}
	default:
		kind, name, what := "hostgroup", q.hostGroup, "Host Group"
		if q.svcGrp != "" {
			kind, name, what = "servicegroup", q.svcGrp, "Service Group"
		}
		who := "This " + what
		if name == "all" {
			who = "All " + what + "s"
		}
		out := make([]link, 0, 6)
		for _, style := range [][2]string{
			{"detail", "Service Status Detail"}, {"hostdetail", "Host Status Detail"}, {"overview", "Status Overview"},
			{"summary", "Status Summary"}, {"grid", "Status Grid"},
		} {
			if style[0] != q.style {
				out = append(out, link{to("status.cgi", kind, name, "style", style[0]), "View " + style[1] + " For " + who})
			}
		}
		return out
	}
}

var propNames = []string{
	"In Scheduled Downtime", "Not In Scheduled Downtime", "Has Been Acknowledged", "Has Not Been Acknowledged",
	"Checks Disabled", "Checks Enabled", "Event Handler Disabled", "Event Handler Enabled",
	"Flap Detection Disabled", "Flap Detection Enabled", "Is Flapping", "Is Not Flapping",
	"Notifications Disabled", "Notifications Enabled", "Passive Checks Disabled", "Passive Checks Enabled",
	"Passive Checks", "Active Checks", "In Hard State", "In Soft State",
}

// filters describes what the list leaves out, nothing when it does not.
func (q *statusQuery) filters() [][2]string {
	if q.hostTypes == allHostTypes && q.svcTypes == allServiceTypes && q.hostProps == 0 && q.svcProps == 0 && q.serviceFilter == nil {
		return nil
	}
	types := func(value, all int, names []struct {
		bit  int
		name string
	}) string {
		if value&all == all {
			return "All"
		}
		var out []string
		for _, kind := range names {
			if value&kind.bit != 0 {
				out = append(out, kind.name)
			}
		}
		return strings.Join(out, ", ")
	}
	props := func(value int, isHost bool) string {
		if value == 0 {
			return "Any"
		}
		var out []string
		for i, name := range propNames {
			if value&(1<<i) == 0 {
				continue
			}
			if !isHost && 1<<i == propFlapDetectionLow {
				name = "Flap Detection Enabled"
			} else if !isHost && 1<<i == propFlapDetectionHigh {
				name = "Flap Detection Disabled"
			}
			out = append(out, name)
		}
		return strings.Join(out, " & ")
	}
	out := [][2]string{
		{"Host Status Types:", types(q.hostTypes, allHostTypes, hostTypeNames)},
		{"Host Properties:", props(q.hostProps, true)},
		{"Service Status Types:", types(q.svcTypes, allServiceTypes, serviceTypeNames)},
		{"Service Properties:", props(q.svcProps, false)},
	}
	if q.serviceFilter != nil {
		out = append(out, [2]string{"Service Filter:", q.serviceFilter.String()})
	}
	return out
}

// sound returns the file to play for the worst problem that nobody takes care of.
func (s *Site) sound() string {
	if len(s.Config.Sounds) == 0 {
		return ""
	}
	worst := map[string]bool{}
	for i := range s.State.Hosts {
		if h := &s.State.Hosts[i]; h.State.IsProblem() && s.has(unhandled, h.AsService(), true) {
			worst["host_"+strings.ToLower(h.State.String())] = true
		}
	}
	for i := range s.State.Services {
		if svc := &s.State.Services[i]; svc.State.IsProblem() && s.has(unhandled, svc, false) {
			worst["service_"+strings.ToLower(svc.State.String())] = true
		}
	}
	for _, kind := range []string{"host_unreachable", "host_down", "service_critical", "service_warning", "service_unknown"} {
		if worst[kind] && s.Config.Sounds[kind] != "" {
			return "/nagios/media/" + s.Config.Sounds[kind]
		}
	}
	if len(worst) == 0 && s.Config.Sounds["normal"] != "" {
		return "/nagios/media/" + s.Config.Sounds["normal"]
	}
	return ""
}
