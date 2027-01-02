// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/redact"
	"github.com/cepalle/fushinban/internal/store"
)

// bySymptom groups the problems that say the same thing: the same check, in the same state, with
// the same message once the numbers and the name of the host are taken out. Three hundred servers
// that lost their time source make one line.
const bySymptom = "symptom"

const (
	maxSymptomLength  = 160
	maxGroupSamples   = 5
	maxCommonPerGroup = 6
	commonShareNum    = 9 // what nine members out of ten share is common to the group
	commonShareDen    = 10
	hostCheckSymptom  = "host check"
	symptomNumber     = '#'
	symptomHost       = "<host>"
	minHostNameLength = 3
)

// problemQuery chooses root problems.
type problemQuery struct {
	objectFilter
	Symptom   string // key of a group of the same symptom
	State     string
	Unhandled bool
	Search    string
	Redact    func(string) string
}

// beyondStore reports whether the query asks for more than the store knows how to look for.
func (q *problemQuery) beyondStore() bool {
	return q.HostGroup != "" || q.ServiceGroup != "" || q.Host != "" || q.Check != "" || q.Impact != "" || q.Symptom != ""
}

// foundProblem is a root problem with the groups it belongs to.
type foundProblem struct {
	store.ProblemSummary
	hostGroups    []string
	serviceGroups []string
}

// selectProblems returns the root problems that match, in the order of store.CompareProblems.
func selectProblems(v *stateView, q problemQuery) []foundProblem {
	q.Search, q.State = strings.ToLower(strings.TrimSpace(q.Search)), strings.TrimSpace(q.State)
	text := store.ProblemFilter{Redact: q.Redact}
	out := []foundProblem{}
	add := func(p foundProblem, handled bool) {
		if (q.Unhandled && handled) || (q.State != "" && !strings.EqualFold(p.State, q.State)) ||
			!text.MatchesText(q.Search, p.HostName, p.ServiceDesc, p.State, p.Realm, p.Output) ||
			(q.Symptom != "" && symptomKey(&p.ProblemSummary) != q.Symptom) {
			return
		}
		out = append(out, p)
	}
	v.eachHost(&q.objectFilter, func(h *domain.HostStatus) {
		if h.IsProblem && h.State.IsProblem() {
			add(foundProblem{ProblemSummary: store.HostProblem(h), hostGroups: h.HostGroups}, h.Acknowledged || h.InDowntime)
		}
	})
	v.eachService(&q.objectFilter, func(i int, s *domain.ServiceStatus) {
		if s.IsProblem && s.State.IsProblem() {
			add(foundProblem{
				ProblemSummary: store.ServiceProblem(s), hostGroups: v.hostGroupsOf(i), serviceGroups: s.ServiceGroups,
			}, s.Acknowledged || s.InDowntime)
		}
	})
	slices.SortFunc(out, func(a, b foundProblem) int { return store.CompareProblems(&a.ProblemSummary, &b.ProblemSummary) })
	return out
}

// symptomText is the message of a problem without what changes from one host, or one check, to
// the next. Secrets are taken out for everybody, so that the same problem has the same key
// whoever looks at it.
func symptomText(host, output string) string {
	line, _, _ := strings.Cut(redact.SecretOutputString(output), "\n")
	line = strings.ToLower(line)
	if len(host) >= minHostNameLength {
		line = strings.ReplaceAll(line, strings.ToLower(host), symptomHost)
	}
	var b strings.Builder
	inNumber := false
	for _, r := range line {
		digit := r >= '0' && r <= '9'
		switch {
		case digit && !inNumber:
			b.WriteRune(symptomNumber)
			inNumber = true
		case digit, inNumber && (r == '.' || r == ',' || r == ':'):
		default:
			b.WriteRune(r)
			inNumber = false
		}
		if b.Len() >= maxSymptomLength {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func symptomKey(p *store.ProblemSummary) string {
	check := p.ServiceDesc
	if p.ObjectType == domain.ObjectHost {
		check = hostCheckSymptom
	}
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s", p.ObjectType, check, p.State, symptomText(p.HostName, p.Output))
	return fmt.Sprintf("%016x", h.Sum64())
}

// ProblemGroup is a set of root problems with something in common.
type ProblemGroup struct {
	Key     string `json:"key"`
	GroupBy string `json:"group_by"`
	// ServiceDesc is the check all the problems come from, when it is the same one.
	ServiceDesc string `json:"service_desc,omitempty"`
	// State is the worst state of the group, Output what its most important problem says.
	State        string `json:"state"`
	Output       string `json:"output"`
	Total        int    `json:"total"`
	Unhandled    int    `json:"unhandled"`
	Acknowledged int    `json:"acknowledged"`
	InDowntime   int    `json:"in_downtime"`
	Hosts        int    `json:"hosts"`
	// Impacts counts the objects in trouble because of these problems.
	Impacts        int        `json:"impacts"`
	MaxImpact      int        `json:"max_business_impact"`
	FirstStartedAt *time.Time `json:"first_started_at,omitempty"`
	LastStartedAt  *time.Time `json:"last_started_at,omitempty"`
	// Common is what nine problems out of ten share: where to look for the cause.
	Common  ProblemCommon    `json:"common"`
	Samples []ExploreAddress `json:"samples"`
}

// ProblemCommon is what the problems of a group share.
type ProblemCommon struct {
	Realms        []string `json:"realms"`
	HostGroups    []string `json:"host_groups"`
	ServiceGroups []string `json:"service_groups"`
}

// ExploreAddress names a host, or one of its services.
type ExploreAddress struct {
	HostName    string `json:"host_name"`
	ServiceDesc string `json:"service_desc,omitempty"`
}

// ProblemGroups is a page of groups of root problems.
type ProblemGroups struct {
	GroupBy string `json:"group_by"`
	// Total counts the groups, Problems and Unhandled the root problems in them.
	Total     int            `json:"total"`
	Problems  int            `json:"problems"`
	Unhandled int            `json:"unhandled"`
	States    map[string]int `json:"states"`
	Items     []ProblemGroup `json:"items"`
}

func normalizeProblemGroupBy(raw string) (string, bool) {
	switch by := strings.ToLower(strings.TrimSpace(raw)); by {
	case "":
		return bySymptom, true
	case bySymptom, levelRealm, levelHostGroup, levelServiceGroup, levelCheck, levelHost:
		return by, true
	default:
		return "", false
	}
}

type problemGroupCount struct {
	group  *ProblemGroup
	hosts  map[string]struct{}
	check  string
	same   bool // every problem comes from the same check
	realms map[string]int
	hgs    map[string]int
	sgs    map[string]int
}

func (c *problemGroupCount) add(p *foundProblem) {
	g := c.group
	g.Total++
	switch {
	case p.Acknowledged:
		g.Acknowledged++
	case p.InDowntime:
		g.InDowntime++
	default:
		g.Unhandled++
	}
	if store.ProblemSeverity(p.State) > store.ProblemSeverity(g.State) {
		g.State = p.State
	}
	g.Impacts += len(p.Impacts)
	g.MaxImpact = max(g.MaxImpact, int(p.EffectiveBusinessImpact))
	g.FirstStartedAt = earliest(g.FirstStartedAt, p.ProblemStartedAt)
	g.LastStartedAt = latest(g.LastStartedAt, p.ProblemStartedAt)
	if len(g.Samples) < maxGroupSamples {
		g.Samples = append(g.Samples, ExploreAddress{HostName: p.HostName, ServiceDesc: p.ServiceDesc})
	}
	c.hosts[p.HostName] = struct{}{}
	c.same = c.same && p.ServiceDesc == c.check
	c.realms[realmKey(p.Realm)]++
	for _, name := range p.hostGroups {
		c.hgs[name]++
	}
	for _, name := range p.serviceGroups {
		c.sgs[name]++
	}
}

// commonNames returns the names found in nine members out of ten, the most frequent first.
func commonNames(counts map[string]int, total int) []string {
	names := []string{}
	if total < 2 {
		return names // one problem has nothing in common with anything
	}
	for name, n := range counts {
		if n*commonShareDen >= total*commonShareNum {
			names = append(names, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Or(cmp.Compare(counts[b], counts[a]), cmp.Compare(a, b)) })
	return pageOf(names, maxCommonPerGroup, 0)
}

// GroupProblems groups root problems, and returns a page of the groups: those with something
// unhandled first, then the highest impact, the worst state, and the largest.
func GroupProblems(problems []foundProblem, groupBy string, limit, offset int) ProblemGroups {
	out := ProblemGroups{GroupBy: groupBy, Problems: len(problems), States: map[string]int{}}
	counts := make(map[string]*problemGroupCount)
	var order []*problemGroupCount
	add := func(key string, p *foundProblem) {
		c := counts[key]
		if c == nil {
			c = &problemGroupCount{
				group: &ProblemGroup{Key: key, GroupBy: groupBy, State: p.State, Output: p.Output},
				hosts: map[string]struct{}{}, check: p.ServiceDesc, same: true,
				realms: map[string]int{}, hgs: map[string]int{}, sgs: map[string]int{},
			}
			counts[key] = c
			order = append(order, c)
		}
		c.add(p)
	}
	addAll := func(keys []string, p *foundProblem) {
		if len(keys) == 0 {
			add(ungrouped, p)
		}
		for _, key := range keys {
			add(key, p)
		}
	}
	for i := range problems {
		p := &problems[i]
		out.States[p.State]++
		if !p.Acknowledged && !p.InDowntime {
			out.Unhandled++
		}
		switch groupBy {
		case levelRealm:
			add(realmKey(p.Realm), p)
		case levelHostGroup:
			addAll(p.hostGroups, p)
		case levelServiceGroup:
			addAll(p.serviceGroups, p)
		case levelCheck:
			add(p.ServiceDesc, p) // "": the problems of hosts themselves
		case levelHost:
			add(p.HostName, p)
		default:
			add(symptomKey(&p.ProblemSummary), p)
		}
	}
	groups := make([]ProblemGroup, len(order))
	for i, c := range order {
		g := c.group
		g.Hosts = len(c.hosts)
		if c.same {
			g.ServiceDesc = c.check
		}
		g.Common = ProblemCommon{
			Realms:        commonNames(c.realms, g.Total),
			HostGroups:    commonNames(c.hgs, g.Total),
			ServiceGroups: commonNames(c.sgs, g.Total),
		}
		groups[i] = *g
	}
	slices.SortFunc(groups, func(a, b ProblemGroup) int {
		return cmp.Or(
			cmp.Compare(btoi(b.Unhandled > 0), btoi(a.Unhandled > 0)),
			cmp.Compare(b.MaxImpact, a.MaxImpact),
			cmp.Compare(b.Impacts, a.Impacts),
			cmp.Compare(store.ProblemSeverity(b.State), store.ProblemSeverity(a.State)),
			cmp.Compare(b.Total, a.Total),
			cmp.Compare(a.Key, b.Key),
		)
	})
	out.Total = len(groups)
	out.Items = pageOf(groups, limit, offset)
	return out
}
