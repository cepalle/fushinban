// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

// The levels an installation is looked at, from afar to close.
const (
	levelRealm        = "realm"
	levelHostGroup    = "hostgroup"
	levelServiceGroup = "servicegroup"
	levelImpact       = "business_impact"
	levelCheck        = "check"
	levelHost         = "host"
	levelService      = "service"
)

// What to keep of a level.
const (
	showAll       = "all"
	showProblems  = "problems"  // what has at least one object in trouble
	showUnhandled = "unhandled" // what has at least one root problem nobody handles
)

// ExploreQuery asks for what an installation is made of, at one level, within a selection.
type ExploreQuery struct {
	objectFilter
	GroupBy     string
	State       string // keeps what has at least one object in this state
	Show        string
	Search      string // found in the name; also in the output at the level of services
	Sort        string // severity (default) | problems | size | name
	SummaryOnly bool   // skips group map allocation and sorting, computing only Summary
	Limit       int
	Offset      int
	// Redact, when set, is what the caller does to an output before showing it: Search then only
	// finds what is left.
	Redact func(string) string
}

// ExploreNode is one element of a level: a group and the count of what it holds or, at the lowest
// levels, a host or a service.
type ExploreNode struct {
	WeatherTile
	HostsUnreachable int `json:"hosts_unreachable"`
	// Unhandled counts the root problems neither acknowledged nor in downtime, and Impacts the
	// objects in trouble only because of another one.
	Unhandled int `json:"unhandled"`
	Impacts   int `json:"impacts"`
	// ProblemSince is when the oldest of the unhandled root problems began, LatestProblemAt when
	// the last one did.
	ProblemSince    *time.Time     `json:"problem_since,omitempty"`
	LatestProblemAt *time.Time     `json:"latest_problem_at,omitempty"`
	Object          *ExploreObject `json:"object,omitempty"`
}

// ExploreObject is the host or the service a node stands for.
type ExploreObject struct {
	HostName     string           `json:"host_name"`
	ServiceDesc  string           `json:"service_desc,omitempty"`
	DisplayName  string           `json:"display_name,omitempty"`
	Realm        string           `json:"realm"`
	State        string           `json:"state"`
	StateType    domain.StateType `json:"state_type"`
	Output       string           `json:"output"`
	Since        *time.Time       `json:"since,omitempty"`
	LastCheck    *time.Time       `json:"last_check,omitempty"`
	Acknowledged bool             `json:"acknowledged"`
	InDowntime   bool             `json:"in_downtime"`
	Flapping     bool             `json:"flapping"`
	IsProblem    bool             `json:"is_problem"`
	IsImpact     bool             `json:"is_impact"`
}

// ExploreResult is one page of a level.
type ExploreResult struct {
	GroupBy string        `json:"group_by"`
	Total   int           `json:"total"`
	Summary ExploreNode   `json:"summary"`
	Items   []ExploreNode `json:"items"`
}

func normalizeExploreLevel(raw string) (string, bool) {
	switch level := strings.ToLower(strings.TrimSpace(raw)); level {
	case "":
		return levelRealm, true
	case levelRealm, levelHostGroup, levelServiceGroup, levelImpact, levelCheck, levelHost, levelService:
		return level, true
	default:
		return "", false
	}
}

func (n *ExploreNode) addHost(h *domain.HostStatus) {
	n.WeatherTile.addHost(h)
	if h.State == domain.HostUnreachable {
		n.HostsUnreachable++
	}
	if h.State.IsProblem() {
		n.addProblem(h.IsProblem, h.IsImpact, h.Acknowledged || h.InDowntime, h.ProblemStartedAt)
	}
}

func (n *ExploreNode) addService(s *domain.ServiceStatus) {
	n.WeatherTile.addService(s)
	if s.State.IsProblem() {
		n.addProblem(s.IsProblem, s.IsImpact, s.Acknowledged || s.InDowntime, s.ProblemStartedAt)
	}
}

func (n *ExploreNode) addProblem(root, impact, handled bool, since *time.Time) {
	if !root {
		if impact {
			n.Impacts++
		}
		return
	}
	if handled {
		return
	}
	n.Unhandled++
	n.ProblemSince = earliest(n.ProblemSince, since)
	n.LatestProblemAt = latest(n.LatestProblemAt, since)
}

func earliest(a, b *time.Time) *time.Time {
	if a == nil || (b != nil && b.Before(*a)) {
		return b
	}
	return a
}

func latest(a, b *time.Time) *time.Time {
	if a == nil || (b != nil && b.After(*a)) {
		return b
	}
	return a
}

// inTrouble counts the objects of the node that are not well.
func (n *ExploreNode) inTrouble() int {
	return n.HostsDown + n.ServicesWarn + n.ServicesCrit + n.ServicesUnk
}

func (n *ExploreNode) shown(show string) bool {
	switch show {
	case showProblems:
		return n.inTrouble() > 0
	case showUnhandled:
		return n.Unhandled > 0
	default:
		return true
	}
}

func (n *ExploreNode) has(state string) bool {
	switch state {
	case "":
		return true
	case domain.HostUp.String():
		return n.HostsUp > 0
	case domain.HostDown.String():
		return n.HostsDown > n.HostsUnreachable
	case domain.HostUnreachable.String():
		return n.HostsUnreachable > 0
	case domain.ServiceOK.String():
		return n.ServicesOK > 0
	case domain.ServiceWarning.String():
		return n.ServicesWarn > 0
	case domain.ServiceCritical.String():
		return n.ServicesCrit > 0
	case domain.ServiceUnknown.String():
		return n.ServicesUnk > 0
	case domain.HostPending.String():
		return n.HostsPending+n.ServicesPending > 0
	default:
		return false
	}
}

// Explore returns one page of a level of the installation, the worst first, and the count of
// everything the selection holds. Groups keep their whole count whatever Show, State and Search
// leave out: those choose the groups, not what is counted in them.
func Explore(v *stateView, q ExploreQuery) ExploreResult {
	q.State = strings.ToUpper(strings.TrimSpace(q.State))
	q.Search = strings.ToLower(strings.TrimSpace(q.Search))
	out := ExploreResult{GroupBy: q.GroupBy, Items: []ExploreNode{}}
	out.Summary.Key, out.Summary.GroupBy = showAll, showAll
	switch {
	case q.SummaryOnly:
		v.eachHost(&q.objectFilter, out.Summary.addHost)
		v.eachService(&q.objectFilter, func(_ int, s *domain.ServiceStatus) { out.Summary.addService(s) })
	case q.GroupBy == levelService:
		out.Items, out.Total = exploreServices(v, &q, &out.Summary)
	default:
		out.Items, out.Total = exploreGroups(v, &q, &out.Summary)
	}
	out.Summary.conclude()
	return out
}

func exploreGroups(v *stateView, q *ExploreQuery, summary *ExploreNode) ([]ExploreNode, int) {
	nodes := make(map[string]*ExploreNode)
	node := func(key string) *ExploreNode {
		n := nodes[key]
		if n == nil {
			n = &ExploreNode{WeatherTile: WeatherTile{Key: key, GroupBy: q.GroupBy}}
			nodes[key] = n
		}
		return n
	}
	each := func(groups []string, fn func(*ExploreNode)) {
		if len(groups) == 0 {
			fn(node(ungrouped))
			return
		}
		for _, g := range groups {
			fn(node(g))
		}
	}
	v.eachHost(&q.objectFilter, func(h *domain.HostStatus) {
		summary.addHost(h)
		add := func(n *ExploreNode) { n.addHost(h) }
		switch q.GroupBy {
		case levelRealm:
			add(node(realmKey(h.Realm)))
		case levelImpact:
			add(node(strconv.Itoa(int(h.EffectiveBusinessImpact))))
		case levelHostGroup:
			each(h.HostGroups, add)
		case levelHost:
			add(node(h.Name))
		}
	})
	v.eachService(&q.objectFilter, func(i int, s *domain.ServiceStatus) {
		summary.addService(s)
		add := func(n *ExploreNode) { n.addService(s) }
		switch q.GroupBy {
		case levelRealm:
			add(node(realmKey(s.Realm)))
		case levelImpact:
			add(node(strconv.Itoa(int(s.EffectiveBusinessImpact))))
		case levelHostGroup:
			each(v.hostGroupsOf(i), add)
		case levelServiceGroup:
			each(s.ServiceGroups, add)
		case levelCheck:
			add(node(s.Description))
		case levelHost:
			add(node(s.HostName))
		}
	})

	kept := make([]*ExploreNode, 0, len(nodes))
	for _, n := range nodes {
		if !n.shown(q.Show) || !n.has(q.State) || !v.nodeMatches(n, q.Search) {
			continue
		}
		n.conclude()
		kept = append(kept, n)
	}
	slices.SortFunc(kept, compareNodes(q.Sort, q.GroupBy == levelHost))
	page := pageOf(kept, q.Limit, q.Offset)
	items := make([]ExploreNode, len(page))
	for i, n := range page {
		items[i] = *n
		if q.GroupBy == levelHost {
			if h := v.host(n.Key); h != nil {
				items[i].Object = hostObject(h)
			}
		}
	}
	return items, len(kept)
}

// nodeMatches reports whether the name of a node, or what else a host is known by, contains search.
func (v *stateView) nodeMatches(n *ExploreNode, search string) bool {
	if search == "" || strings.Contains(strings.ToLower(n.Key), search) {
		return true
	}
	if n.GroupBy != levelHost {
		return false
	}
	h := v.host(n.Key)
	return h != nil && (strings.Contains(strings.ToLower(h.Alias), search) ||
		strings.Contains(strings.ToLower(h.DisplayName), search) || strings.Contains(h.Address, search))
}

func compareNodes(sort string, hosts bool) func(a, b *ExploreNode) int {
	return func(a, b *ExploreNode) int {
		byKey := cmp.Compare(a.Key, b.Key)
		switch sort {
		case "name":
			return byKey
		case "size":
			return cmp.Or(cmp.Compare(b.HostsTotal+b.ServicesTotal, a.HostsTotal+a.ServicesTotal), byKey)
		case "problems":
			return cmp.Or(cmp.Compare(b.Unhandled, a.Unhandled), cmp.Compare(b.inTrouble(), a.inTrouble()), byKey)
		}
		byWeather := cmp.Compare(weatherRank(a.Weather), weatherRank(b.Weather))
		if hosts {
			// A host in trouble because of another one comes after those to repair.
			return cmp.Or(
				cmp.Compare(btoi(b.Unhandled > 0), btoi(a.Unhandled > 0)), byWeather,
				cmp.Compare(b.MaxImpact, a.MaxImpact), cmp.Compare(b.Unhandled, a.Unhandled), byKey)
		}
		return cmp.Or(byWeather, cmp.Compare(a.HealthPct, b.HealthPct), cmp.Compare(b.Unhandled, a.Unhandled), byKey)
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// exploreServices is the lowest level. Only the services of the page are turned into nodes: there
// may be hundreds of thousands of them.
func exploreServices(v *stateView, q *ExploreQuery, summary *ExploreNode) ([]ExploreNode, int) {
	var kept []*domain.ServiceStatus
	v.eachHost(&q.objectFilter, summary.addHost)
	v.eachService(&q.objectFilter, func(_ int, s *domain.ServiceStatus) {
		summary.addService(s)
		switch q.Show {
		case showProblems:
			if !s.State.IsProblem() {
				return
			}
		case showUnhandled:
			if !s.State.IsProblem() || !s.IsProblem || s.Acknowledged || s.InDowntime {
				return
			}
		}
		if (q.State != "" && s.State.String() != q.State) || !serviceMatches(s, q.Search, q.Redact) {
			return
		}
		kept = append(kept, s)
	})
	if q.Sort != "name" {
		kept = byPriority(kept)
	}
	page := pageOf(kept, q.Limit, q.Offset)
	items := make([]ExploreNode, len(page))
	for i, s := range page {
		n := &items[i]
		n.Key, n.GroupBy = s.HostName+"/"+s.Description, levelService
		n.addService(s)
		n.conclude()
		n.Object = serviceObject(s)
	}
	return items, len(kept)
}

func serviceMatches(s *domain.ServiceStatus, search string, hide func(string) string) bool {
	if search == "" || strings.Contains(strings.ToLower(s.HostName+"/"+s.Description), search) ||
		strings.Contains(strings.ToLower(s.DisplayName), search) {
		return true
	}
	output := s.Output
	if hide != nil {
		output = hide(output)
	}
	return strings.Contains(strings.ToLower(output), search)
}

// serviceOrders is how many different priorities priorityOf gives: rank, impact, severity.
const serviceOrders = 5 * 6 * 6

// priorityOf tells where a service comes in a list, 0 first.
func priorityOf(s *domain.ServiceStatus) int {
	impact := min(max(int(s.EffectiveBusinessImpact), 0), 5)
	return (serviceRank(s)*6+5-impact)*6 + 5 - store.ProblemSeverity(s.State.String())
}

// byPriority orders services without comparing them two by two, which takes its time with
// hundreds of thousands. Those of the same priority stay in the order of the state, by name.
func byPriority(services []*domain.ServiceStatus) []*domain.ServiceStatus {
	var starts [serviceOrders + 1]int
	for _, s := range services {
		starts[priorityOf(s)+1]++
	}
	for i := range serviceOrders {
		starts[i+1] += starts[i]
	}
	out := make([]*domain.ServiceStatus, len(services))
	for _, s := range services {
		p := priorityOf(s)
		out[starts[p]] = s
		starts[p]++
	}
	return out
}

// serviceRank puts what is to be repaired first, then what suffers from it, then what someone
// already looks after.
func serviceRank(s *domain.ServiceStatus) int {
	switch {
	case s.State == domain.ServiceOK:
		return 4
	case s.State == domain.ServicePending:
		return 3
	case s.Acknowledged || s.InDowntime:
		return 2
	case !s.IsProblem:
		return 1
	default:
		return 0
	}
}

func hostObject(h *domain.HostStatus) *ExploreObject {
	return &ExploreObject{
		HostName: h.Name, DisplayName: h.DisplayName, Realm: h.Realm,
		State: h.State.String(), StateType: h.StateType, Output: h.Output,
		Since: h.LastStateChange, LastCheck: h.LastCheck,
		Acknowledged: h.Acknowledged, InDowntime: h.InDowntime, Flapping: h.Flapping,
		IsProblem: h.IsProblem, IsImpact: h.IsImpact,
	}
}

func serviceObject(s *domain.ServiceStatus) *ExploreObject {
	return &ExploreObject{
		HostName: s.HostName, ServiceDesc: s.Description, DisplayName: s.DisplayName, Realm: s.Realm,
		State: s.State.String(), StateType: s.StateType, Output: s.Output,
		Since: s.LastStateChange, LastCheck: s.LastCheck,
		Acknowledged: s.Acknowledged, InDowntime: s.InDowntime, Flapping: s.Flapping,
		IsProblem: s.IsProblem, IsImpact: s.IsImpact,
	}
}

// pageOf returns the items from offset on, at most limit of them (0: all).
func pageOf[T any](items []T, limit, offset int) []T {
	offset = min(max(offset, 0), len(items))
	items = items[offset:]
	if limit > 0 && limit < len(items) {
		items = items[:limit]
	}
	return items
}
