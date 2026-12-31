// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"cmp"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/nagfmt"
)

// Site is what the pages tell about: the part of the installation that a user may see, at one
// moment.
type Site struct {
	Config *Config
	// Now is in the time zone in which the pages give times.
	Now        time.Time
	DateFormat string // as in the main configuration file
	// LogRotation is log_rotation_method, which tells how much of the past a page shows.
	LogRotation string
	User        string
	Rights      Rights
	Version     string
	// PID is 0 when several daemons share the work.
	PID     int
	Started time.Time
	Program domain.ProgramSettings
	Scope   *catalog.Scope
	History History // nil without a database
	// State has the hosts, services, comments and downtimes within reach.
	State *nagfmt.State

	hosts    map[string]*domain.HostStatus
	services map[string][]*domain.ServiceStatus
	comments map[domain.ServiceKey][]nagfmt.Comment
	settings domain.GlobalSettings
}

// Page is what a CGI answers.
type Page struct {
	ContentType string
	FileName    string // when the page is to be saved
	Refresh     time.Duration
	Body        []byte
}

// Options are the parameters of a page.
type Options url.Values

// Get returns a parameter without surrounding spaces, "" when it is missing.
func (o Options) Get(name string) string { return strings.TrimSpace(url.Values(o).Get(name)) }

// Has reports whether the parameter is there, even without a value.
func (o Options) Has(name string) bool { return url.Values(o).Has(name) }

// Int returns a number, or byDefault when there is none.
func (o Options) Int(name string, byDefault int) int {
	if n, err := strconv.Atoi(o.Get(name)); err == nil {
		return n
	}
	return byDefault
}

// Yes reads a parameter whose values are "yes" and "no".
func (o Options) Yes(name string, byDefault bool) bool {
	switch strings.ToLower(o.Get(name)) {
	case "yes", "1", "on", "true":
		return true
	case "no", "0", "off", "false":
		return false
	default:
		return byDefault
	}
}

// Sort puts hosts and services in the order of the pages. What is already sorted is only read.
func Sort(state *domain.RetentionSnapshot) {
	byName := func(a, b domain.HostStatus) int { return cmp.Compare(a.Name, b.Name) }
	byHost := func(a, b domain.ServiceStatus) int {
		return cmp.Or(cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.Description, b.Description))
	}
	if !slices.IsSortedFunc(state.Hosts, byName) {
		slices.SortFunc(state.Hosts, byName)
	}
	if !slices.IsSortedFunc(state.Services, byHost) {
		slices.SortFunc(state.Services, byHost)
	}
}

// changed returns the options with other values, given as name, value, and so on.
func (o Options) changed(pairs ...string) Options {
	out := Options(maps.Clone(url.Values(o)))
	for i := 0; i+1 < len(pairs); i += 2 {
		out[pairs[i]] = []string{pairs[i+1]}
	}
	return out
}

// without returns the options but some.
func (o Options) without(names ...string) Options {
	out := Options(maps.Clone(url.Values(o)))
	for _, name := range names {
		delete(out, name)
	}
	return out
}

// Prepare sorts what the state holds and indexes it. It comes before any page.
func (s *Site) Prepare() {
	Sort(&s.State.RetentionSnapshot)
	s.settings = s.State.Catalog.Settings()
	s.hosts = make(map[string]*domain.HostStatus, len(s.State.Hosts))
	for i := range s.State.Hosts {
		s.hosts[s.State.Hosts[i].Name] = &s.State.Hosts[i]
	}
	s.services = make(map[string][]*domain.ServiceStatus, len(s.State.Hosts))
	for i := range s.State.Services {
		svc := &s.State.Services[i]
		s.services[svc.HostName] = append(s.services[svc.HostName], svc)
	}
	s.comments = make(map[domain.ServiceKey][]nagfmt.Comment)
	for _, c := range nagfmt.CommentsOf(&s.State.RetentionSnapshot) {
		key := domain.ServiceKey{HostName: c.HostName, Description: c.ServiceDesc}
		s.comments[key] = append(s.comments[key], c)
	}
}

func (s *Site) service(host, description string) *domain.ServiceStatus {
	for _, svc := range s.services[host] {
		if svc.Description == description {
			return svc
		}
	}
	return nil
}

// details returns the settings of a host, or of a service when description is not empty.
func (s *Site) details(host, description string) nagfmt.Details {
	d, _ := s.State.Of(domain.ServiceKey{HostName: host, Description: description})
	return d
}

func (s *Site) hostGroups() []domain.HostGroup {
	groups := slices.Clone(s.State.Catalog.HostGroups())
	slices.SortFunc(groups, func(a, b domain.HostGroup) int { return cmp.Compare(a.Name, b.Name) })
	return groups
}

func (s *Site) serviceGroups() []domain.ServiceGroup {
	groups := slices.Clone(s.State.Catalog.ServiceGroups())
	slices.SortFunc(groups, func(a, b domain.ServiceGroup) int { return cmp.Compare(a.Name, b.Name) })
	return groups
}

// members returns the hosts of a group within reach, by name.
func (s *Site) members(g *domain.HostGroup) []*domain.HostStatus {
	var out []*domain.HostStatus
	for _, name := range slices.Sorted(slices.Values(g.Members)) {
		if h := s.hosts[name]; h != nil {
			out = append(out, h)
		}
	}
	return out
}

// serviceMembers returns the services of a group within reach, by host and description.
func (s *Site) serviceMembers(g *domain.ServiceGroup) []*domain.ServiceStatus {
	var out []*domain.ServiceStatus
	for _, key := range g.Members {
		if svc := s.service(key.HostName, key.Description); svc != nil {
			out = append(out, svc)
		}
	}
	slices.SortFunc(out, func(a, b *domain.ServiceStatus) int {
		return cmp.Or(cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.Description, b.Description))
	})
	return out
}

// time writes a time the way date_format asks, "N/A" when there is none.
func (s *Site) time(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "N/A"
	}
	return s.stamp(*t)
}

func (s *Site) stamp(t time.Time) string { return t.In(s.Now.Location()).Format(s.layout()) }

// layout returns the format of the times that forms hold and that they are read with.
func (s *Site) layout() string {
	switch s.DateFormat {
	case "euro":
		return "02-01-2006 15:04:05"
	case "iso8601":
		return "2006-01-02 15:04:05"
	case "strict-iso8601":
		return "2006-01-02T15:04:05"
	default:
		return "01-02-2006 15:04:05"
	}
}

// ParseTime reads a time that a form sends back.
func (s *Site) ParseTime(raw string) (time.Time, error) {
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return time.Unix(seconds, 0), nil
	}
	return time.ParseInLocation(s.layout(), raw, s.Now.Location())
}

// span writes a duration as the status pages do.
func span(d time.Duration) string {
	days, hours, minutes, seconds := split(d)
	return pad(days) + "d " + pad(hours) + "h " + pad(minutes) + "m " + pad(seconds) + "s"
}

// shortSpan writes a duration as the reports do.
func shortSpan(d time.Duration) string {
	days, hours, minutes, seconds := split(d)
	return strconv.Itoa(days) + "d " + strconv.Itoa(hours) + "h " + strconv.Itoa(minutes) + "m " + strconv.Itoa(seconds) + "s"
}

func split(d time.Duration) (days, hours, minutes, seconds int) {
	total := int(max(d, 0) / time.Second)
	const minute, hour, day = 60, 3600, 86400
	return total / day, total % day / hour, total % hour / minute, total % minute
}

func pad(n int) string {
	if n < 10 {
		return " " + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

// lasting returns for how long an object has been in its state. As in Nagios, one that never
// changed has been since the program started, at least: "+" tells it.
func (s *Site) lasting(st *domain.ServiceStatus) string {
	if st.LastStateChange == nil || st.LastStateChange.IsZero() {
		if s.Started.IsZero() {
			return "N/A"
		}
		return span(s.Now.Sub(s.Started)) + "+"
	}
	return span(s.Now.Sub(*st.LastStateChange))
}
