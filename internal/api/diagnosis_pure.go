// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/perfdata"
	"github.com/cepalle/fushinban/internal/store"
)

// How far around the start of a problem its diagnosis looks.
const (
	beforeOnset       = 30 * time.Minute
	afterOnset        = 10 * time.Minute
	sameTimeWindow    = 5 * time.Minute
	configChangeReach = 2 * time.Hour
	recurrenceWindow  = 7 * 24 * time.Hour
)

const (
	maxCauseDepth      = 8
	maxDiagnosisItems  = 8
	maxDiagnosisEvents = 20
	minSharedSymptom   = 3
	minSameTime        = 3
	minRecurrences     = 2
)

// What a finding is worth: a cause explains the problem, a clue tells where to look, a fact
// describes it.
const (
	findingCause = "cause"
	findingClue  = "clue"
	findingFact  = "fact"
)

// The findings. The console words them: nothing here is a sentence.
const (
	findCausedBy       = "caused_by"        // another object is the cause
	findCausedByHidden = "caused_by_hidden" // the cause is out of the caller's reach
	findHostDown       = "host_down"
	findParentDown     = "parent_down"
	findBusinessRule   = "business_rule"
	findSharedSymptom  = "shared_symptom" // others say the same thing
	findSameHost       = "same_host"      // other checks of the host failed at the same time
	findSameTime       = "same_time"      // other problems of the realm began at the same time
	findConfigChanged  = "config_changed"
	findDowntimeEnded  = "downtime_ended" // a maintenance window recently ended or was cancelled around onset
	findCheckFailed    = "check_failed"   // the check could not do its work
	findThreshold      = "threshold"
	findRecurrent      = "recurrent"
	findFlapping       = "flapping"
	findNotConfirmed   = "not_confirmed"
	findChecksOff      = "checks_off"
)

// Diagnosis gathers what helps to repair a host or a service: why it is in trouble, what happened
// at that time, who has the same problem, and what suffers from it.
type Diagnosis struct {
	Target DiagnosisTarget `json:"target"`
	// Healthy is true when there is nothing to repair.
	Healthy  bool               `json:"healthy"`
	Since    *time.Time         `json:"since,omitempty"`
	Findings []DiagnosisFinding `json:"findings"`
	// Chain goes from the cause to the target, which is the last one. It is empty when the target
	// is its own cause.
	Chain    []ExploreObject    `json:"chain"`
	Measures []DiagnosisMeasure `json:"measures"`
	Impacts  DiagnosisObjects   `json:"impacts"`
	Similar  DiagnosisSimilar   `json:"similar"`
	// SameTime lists the other root problems of the realm that began with this one.
	SameTime DiagnosisObjects `json:"same_time"`
	Events   []DiagnosisEvent `json:"events"`
}

// DiagnosisTarget is the object in question, and what is written about it.
type DiagnosisTarget struct {
	ExploreObject
	Attempt        int      `json:"attempt"`
	MaxAttempts    int      `json:"max_attempts"`
	BusinessImpact int      `json:"effective_business_impact"`
	HostGroups     []string `json:"host_groups"`
	ServiceGroups  []string `json:"service_groups"`
	CheckCommand   string   `json:"check_command,omitempty"`
	BPRule         string   `json:"bp_rule,omitempty"`
	Notes          string   `json:"notes,omitempty"`
	NotesURL       string   `json:"notes_url,omitempty"`
	ActionURL      string   `json:"action_url,omitempty"`
}

// DiagnosisFinding is one thing found out. Code tells which of the other fields are meaningful.
type DiagnosisFinding struct {
	Code   string          `json:"code"`
	Level  string          `json:"level"`
	Object *ExploreAddress `json:"object,omitempty"`
	State  string          `json:"state,omitempty"`
	Name   string          `json:"name,omitempty"`
	Count  int             `json:"count,omitempty"`
	Value  *float64        `json:"value,omitempty"`
	Limit  *float64        `json:"limit,omitempty"`
	Unit   string          `json:"unit,omitempty"`
	At     *time.Time      `json:"at,omitempty"`
}

// DiagnosisMeasure is a measure of the last check and how it compares with its thresholds.
type DiagnosisMeasure struct {
	Label string   `json:"label"`
	Value float64  `json:"value"`
	Unit  string   `json:"unit,omitempty"`
	Warn  *float64 `json:"warn,omitempty"`
	Crit  *float64 `json:"crit,omitempty"`
	Min   *float64 `json:"min,omitempty"`
	Max   *float64 `json:"max,omitempty"`
	// Level is "critical" or "warning" beyond a threshold, "ok" otherwise.
	Level string `json:"level"`
}

// DiagnosisObjects counts objects, and describes the first ones.
type DiagnosisObjects struct {
	Total int             `json:"total"`
	Items []ExploreObject `json:"items"`
}

// DiagnosisSimilar describes the problems with the same symptom, the target left out.
type DiagnosisSimilar struct {
	DiagnosisObjects
	Symptom string        `json:"symptom,omitempty"`
	Common  ProblemCommon `json:"common"`
}

// DiagnosisEvent is a change of state, or of the configuration, around the start of the problem.
type DiagnosisEvent struct {
	At     time.Time       `json:"at"`
	Kind   string          `json:"kind"` // state | config
	Object *ExploreAddress `json:"object,omitempty"`
	State  string          `json:"state,omitempty"`
	Hard   bool            `json:"hard"`
	Text   string          `json:"text,omitempty"`
	Author string          `json:"author,omitempty"`
	// Target tells the events of the object in question from those around it.
	Target bool `json:"target"`
}

// diagnosisInput is what a diagnosis is worked out from.
type diagnosisInput struct {
	now     time.Time
	host    *domain.HostStatus    // the host in question, or that of the service
	service *domain.ServiceStatus // nil for a host
	view    *stateView
	// nearby holds the changes of state of the host and its services around the onset, and past
	// those of the target over recurrenceWindow.
	nearby    []domain.StateHistoryEntry
	past      []domain.StateHistoryEntry
	revisions []domain.ConfigRevision
	downtimes []domain.Downtime
	redact    func(string) string
}

// onsetOf returns when the trouble of an object began, or nil when it is well.
func onsetOf(h *domain.HostStatus, s *domain.ServiceStatus) *time.Time {
	first := func(times ...*time.Time) *time.Time {
		for _, t := range times {
			if t != nil {
				return t
			}
		}
		return nil
	}
	if s != nil {
		if !s.State.IsProblem() {
			return nil
		}
		return first(s.ProblemStartedAt, s.LastHardStateChange, s.LastStateChange)
	}
	if h == nil || !h.State.IsProblem() {
		return nil
	}
	return first(h.ProblemStartedAt, h.LastHardStateChange, h.LastStateChange)
}

// Diagnose works out a diagnosis. The findings come in the order they are worth reading: causes,
// then clues, then facts.
func Diagnose(in diagnosisInput) Diagnosis {
	d := Diagnosis{
		Target: diagnosisTarget(&in), Since: onsetOf(in.host, in.service),
		Findings: []DiagnosisFinding{}, Chain: []ExploreObject{}, Measures: []DiagnosisMeasure{},
		Impacts: DiagnosisObjects{Items: []ExploreObject{}}, SameTime: DiagnosisObjects{Items: []ExploreObject{}},
		Similar: DiagnosisSimilar{
			DiagnosisObjects: DiagnosisObjects{Items: []ExploreObject{}},
			Common:           ProblemCommon{Realms: []string{}, HostGroups: []string{}, ServiceGroups: []string{}},
		},
		Events: []DiagnosisEvent{},
	}
	d.Measures = measuresOf(in.perfdata())
	d.Healthy = !in.inTrouble()
	if d.Healthy {
		return d
	}
	d.findCauses(&in)
	d.findSimilar(&in)
	d.findSameTime(&in)
	d.findConfigChanges(&in)
	d.findRecentDowntimes(&in)
	d.findFacts(&in)
	d.Impacts = impactsOf(&in)
	d.Events = eventsAround(&in, d.Since)
	slices.SortStableFunc(d.Findings, func(a, b DiagnosisFinding) int {
		return cmp.Compare(findingRank(a.Level), findingRank(b.Level))
	})
	d.hide(in.redact)
	return d
}

func findingRank(level string) int {
	switch level {
	case findingCause:
		return 0
	case findingClue:
		return 1
	default:
		return 2
	}
}

// hide masks the secrets of the outputs for those who must not see them.
func (d *Diagnosis) hide(redact func(string) string) {
	if redact == nil {
		return
	}
	for _, list := range [][]ExploreObject{d.Chain, d.Impacts.Items, d.Similar.Items, d.SameTime.Items} {
		for i := range list {
			list[i].Output = redact(list[i].Output)
		}
	}
	for i := range d.Events {
		d.Events[i].Text = redact(d.Events[i].Text)
	}
	for i := range d.Findings {
		if d.Findings[i].Code == findDowntimeEnded && d.Findings[i].Name != "" {
			d.Findings[i].Name = redact(d.Findings[i].Name)
		}
	}
}

func (in *diagnosisInput) inTrouble() bool {
	if in.service != nil {
		return in.service.State.IsProblem()
	}
	return in.host != nil && in.host.State.IsProblem()
}

func (in *diagnosisInput) address() ExploreAddress {
	if in.service != nil {
		return ExploreAddress{HostName: in.service.HostName, ServiceDesc: in.service.Description}
	}
	return ExploreAddress{HostName: in.host.Name}
}

func (in *diagnosisInput) perfdata() []domain.PerfMetric {
	if in.service != nil {
		return in.service.Perfdata
	}
	return in.host.Perfdata
}

func (in *diagnosisInput) sources() []string {
	if in.service != nil {
		return in.service.SourceProblems
	}
	return in.host.SourceProblems
}

func (in *diagnosisInput) realm() string {
	if in.service != nil {
		return in.service.Realm
	}
	return in.host.Realm
}

func (in *diagnosisInput) problem() store.ProblemSummary {
	if in.service != nil {
		return store.ServiceProblem(in.service)
	}
	return store.HostProblem(in.host)
}

func diagnosisTarget(in *diagnosisInput) DiagnosisTarget {
	t := DiagnosisTarget{HostGroups: []string{}, ServiceGroups: []string{}}
	if in.host != nil && in.host.HostGroups != nil {
		t.HostGroups = in.host.HostGroups
	}
	if s := in.service; s != nil {
		t.ExploreObject = *serviceObject(s)
		t.Attempt, t.MaxAttempts, t.BusinessImpact = s.Attempt, s.MaxAttempts, int(s.EffectiveBusinessImpact)
		t.CheckCommand, t.BPRule = s.CheckCommand, s.BPRule
		t.Notes, t.NotesURL, t.ActionURL = s.Notes, s.NotesURL, s.ActionURL
		if s.ServiceGroups != nil {
			t.ServiceGroups = s.ServiceGroups
		}
		return t
	}
	h := in.host
	t.ExploreObject = *hostObject(h)
	t.Attempt, t.MaxAttempts, t.BusinessImpact = h.Attempt, h.MaxAttempts, int(h.EffectiveBusinessImpact)
	t.CheckCommand = h.CheckCommand
	t.Notes, t.NotesURL, t.ActionURL = h.Notes, h.NotesURL, h.ActionURL
	return t
}

func (d *Diagnosis) add(f DiagnosisFinding) { d.Findings = append(d.Findings, f) }

func addressOf(o *ExploreObject) *ExploreAddress {
	return &ExploreAddress{HostName: o.HostName, ServiceDesc: o.ServiceDesc}
}

// objectOf describes what object found, or returns nil.
func objectOf(h *domain.HostStatus, s *domain.ServiceStatus) *ExploreObject {
	switch {
	case h != nil:
		return hostObject(h)
	case s != nil:
		return serviceObject(s)
	default:
		return nil
	}
}

// findCauses follows the dependencies from the target up to what started it all.
func (d *Diagnosis) findCauses(in *diagnosisInput) {
	named := map[ExploreAddress]bool{in.address(): true}
	hidden := false
	for _, name := range in.sources() {
		source := objectOf(in.view.object(name))
		if source == nil {
			hidden = true
			continue
		}
		at := *addressOf(source)
		if named[at] || len(named) > maxDiagnosisItems {
			continue
		}
		named[at] = true
		d.add(DiagnosisFinding{Code: findCausedBy, Level: findingCause, Object: &at, State: source.State, At: source.Since})
		if len(d.Chain) == 0 {
			d.Chain = append(chainTo(in.view, source, named), d.Target.ExploreObject)
		}
	}
	if hidden {
		d.add(DiagnosisFinding{Code: findCausedByHidden, Level: findingCause})
	}
	d.findBusinessRule(in)
	if len(in.sources()) > 0 {
		return // the state of the host and of its parents comes from the same cause
	}
	if in.service != nil && in.host != nil && in.host.State.IsProblem() {
		d.add(DiagnosisFinding{
			Code: findHostDown, Level: findingCause, Object: &ExploreAddress{HostName: in.host.Name},
			State: in.host.State.String(), At: in.host.LastStateChange,
		})
	}
	if in.service == nil {
		for _, name := range in.host.Parents {
			p := in.view.host(name)
			if p == nil || !p.State.IsProblem() {
				continue
			}
			d.add(DiagnosisFinding{
				Code: findParentDown, Level: findingCause, Object: &ExploreAddress{HostName: name},
				State: p.State.String(), At: p.LastStateChange,
			})
		}
	}
}

// findBusinessRule tells which components make a business indicator fail.
func (d *Diagnosis) findBusinessRule(in *diagnosisInput) {
	if s := in.service; s != nil && s.BPRule != "" && s.BPExplanation != "" {
		d.add(DiagnosisFinding{Code: findBusinessRule, Level: findingCause, Name: s.BPExplanation})
	}
}

// chainTo returns the causes of an object, the first one first, the object itself last.
func chainTo(v *stateView, o *ExploreObject, seen map[ExploreAddress]bool) []ExploreObject {
	chain := []ExploreObject{*o}
	for range maxCauseDepth {
		var sources []string
		if first := &chain[0]; first.ServiceDesc != "" {
			if s := v.service(first.HostName, first.ServiceDesc); s != nil {
				sources = s.SourceProblems
			}
		} else if h := v.host(first.HostName); h != nil {
			sources = h.SourceProblems
		}
		var next *ExploreObject
		for _, name := range sources {
			if found := objectOf(v.object(name)); found != nil && !seen[*addressOf(found)] {
				next = found
				break
			}
		}
		if next == nil {
			break
		}
		seen[*addressOf(next)] = true
		chain = append([]ExploreObject{*next}, chain...)
	}
	return chain
}

// findSimilar looks for the same symptom elsewhere. An object that only suffers from another one
// is not a problem of its own: it has no symptom to compare.
func (d *Diagnosis) findSimilar(in *diagnosisInput) {
	p := in.problem()
	if len(in.sources()) > 0 {
		return
	}
	d.Similar.Symptom = symptomKey(&p)
	filter := objectFilter{}
	if in.service != nil {
		filter.Check = in.service.Description
	}
	same := selectProblems(in.view, problemQuery{objectFilter: filter, Symptom: d.Similar.Symptom})
	groups := GroupProblems(same, bySymptom, 1, 0)
	if len(groups.Items) == 1 {
		d.Similar.Common = groups.Items[0].Common
	}
	target := in.address()
	for i := range same {
		if same[i].HostName == target.HostName && same[i].ServiceDesc == target.ServiceDesc {
			continue
		}
		d.Similar.Total++
		if len(d.Similar.Items) < maxDiagnosisItems {
			d.Similar.Items = append(d.Similar.Items, problemObject(&same[i].ProblemSummary))
		}
	}
	// Full disks here and there have nothing to do with one another. The same symptom all over one
	// group, or one realm among several, points at what its members share.
	name := ""
	if common := d.Similar.Common; len(common.HostGroups) > 0 {
		name = common.HostGroups[0]
	} else if len(common.Realms) > 0 && in.view.hasSeveralRealms() {
		name = common.Realms[0]
	}
	if d.Similar.Total >= minSharedSymptom && name != "" {
		d.add(DiagnosisFinding{Code: findSharedSymptom, Level: findingClue, Count: d.Similar.Total, Name: name})
	}
}

func problemObject(p *store.ProblemSummary) ExploreObject {
	return ExploreObject{
		HostName: p.HostName, ServiceDesc: p.ServiceDesc, Realm: p.Realm, State: p.State, StateType: p.StateType,
		Output: p.Output, Since: p.ProblemStartedAt, LastCheck: p.LastCheck,
		Acknowledged: p.Acknowledged, InDowntime: p.InDowntime, Flapping: p.Flapping, IsProblem: true,
	}
}

// findSameTime looks for what broke along with the target, on its host and in its realm.
func (d *Diagnosis) findSameTime(in *diagnosisInput) {
	if d.Since == nil {
		return
	}
	target := in.address()
	onHost := 0
	var first *ExploreAddress
	for _, p := range selectProblems(in.view, problemQuery{objectFilter: objectFilter{Realm: realmKey(in.realm())}}) {
		if p.HostName == target.HostName && p.ServiceDesc == target.ServiceDesc {
			continue
		}
		if p.ProblemStartedAt == nil || p.ProblemStartedAt.Sub(*d.Since).Abs() > sameTimeWindow {
			continue
		}
		if p.HostName == target.HostName {
			if onHost++; first == nil {
				first = &ExploreAddress{HostName: p.HostName, ServiceDesc: p.ServiceDesc}
			}
		}
		d.SameTime.Total++
		if len(d.SameTime.Items) < maxDiagnosisItems {
			d.SameTime.Items = append(d.SameTime.Items, problemObject(&p.ProblemSummary))
		}
	}
	if onHost > 0 {
		d.add(DiagnosisFinding{Code: findSameHost, Level: findingClue, Count: onHost, Object: first})
	}
	if d.SameTime.Total-onHost >= minSameTime {
		d.add(DiagnosisFinding{Code: findSameTime, Level: findingClue, Count: d.SameTime.Total - onHost, Name: realmKey(in.realm())})
	}
}

// findConfigChanges looks for a change of the configuration shortly before the problem.
func (d *Diagnosis) findConfigChanges(in *diagnosisInput) {
	if rev := lastRevisionBefore(in.revisions, d.Since); rev != nil {
		at := rev.CreatedAt
		d.add(DiagnosisFinding{Code: findConfigChanged, Level: findingClue, Name: rev.Path, At: &at})
	}
}

func lastRevisionBefore(revisions []domain.ConfigRevision, onset *time.Time) *domain.ConfigRevision {
	if onset == nil {
		return nil
	}
	var last *domain.ConfigRevision
	for i := range revisions {
		r := &revisions[i]
		if r.CreatedAt.After(*onset) || onset.Sub(r.CreatedAt) > configChangeReach {
			continue
		}
		if last == nil || r.CreatedAt.After(last.CreatedAt) {
			last = r
		}
	}
	return last
}

// downtimeMatchesTarget reports whether dt covers the diagnosed object (or its host) and stays in scope.
func downtimeMatchesTarget(dt *domain.Downtime, in *diagnosisInput) bool {
	if !in.view.scope.Allows(dt.ObjectType, dt.HostName, dt.ServiceDesc) {
		return false
	}
	target := in.address()
	if dt.HostName != target.HostName {
		return false
	}
	if in.service == nil {
		return dt.ObjectType == domain.ObjectHost && dt.ServiceDesc == ""
	}
	return dt.ObjectType == domain.ObjectHost || (dt.ObjectType == domain.ObjectService && dt.ServiceDesc == target.ServiceDesc)
}

// downtimeEndedAt returns when a completed downtime ended around onset, or ok=false if it is
// cancelled (no cancellation timestamp is stored), still active, never triggered, or outside the
// diagnosis correlation window.
func downtimeEndedAt(dt *domain.Downtime, onset, now time.Time) (at time.Time, ok bool) {
	if dt.Cancelled {
		return time.Time{}, false
	}
	from, to := onset.Add(-beforeOnset), onset.Add(afterOnset)
	exp := dt.ExpiresAt()
	if dt.Flexible() && dt.StartedAt == nil {
		return time.Time{}, false
	}
	if exp.After(now) {
		return time.Time{}, false
	}
	if exp.Before(from) || exp.After(to) {
		return time.Time{}, false
	}
	return exp, true
}

// findRecentDowntimes correlates maintenance windows that recently ended around onset,
// which frequently precede sudden alert storms.
func (d *Diagnosis) findRecentDowntimes(in *diagnosisInput) {
	if d.Since == nil {
		return
	}
	var (
		best     *domain.Downtime
		bestAt   time.Time
		bestDist time.Duration
	)
	for i := range in.downtimes {
		dt := &in.downtimes[i]
		if !downtimeMatchesTarget(dt, in) {
			continue
		}
		at, ok := downtimeEndedAt(dt, *d.Since, in.now)
		if !ok {
			continue
		}
		dist := at.Sub(*d.Since).Abs()
		if best == nil || dist < bestDist || (dist == bestDist && (at.After(bestAt) || (at.Equal(bestAt) && dt.ID < best.ID))) {
			best = dt
			bestAt = at
			bestDist = dist
		}
	}
	if best == nil {
		return
	}
	name := strings.TrimSpace(best.Comment)
	if name == "" {
		name = strings.TrimSpace(best.Author)
	}
	atCopy := bestAt
	d.add(DiagnosisFinding{
		Code:   findDowntimeEnded,
		Level:  findingClue,
		Object: &ExploreAddress{HostName: best.HostName, ServiceDesc: best.ServiceDesc},
		State:  "DOWNTIME_ENDED",
		Name:   name,
		At:     &atCopy,
	})
}

// findFacts describes the problem itself.
func (d *Diagnosis) findFacts(in *diagnosisInput) {
	if why := checkFailure(d.Target.State, d.Target.Output); why != "" {
		d.add(DiagnosisFinding{Code: findCheckFailed, Level: findingClue, Name: why})
	}
	for i := range d.Measures {
		m := &d.Measures[i]
		limit := m.Crit
		switch m.Level {
		case "ok":
			continue
		case "warning":
			limit = m.Warn
		}
		value := m.Value
		d.add(DiagnosisFinding{
			Code: findThreshold, Level: findingFact, Name: m.Label, State: strings.ToUpper(m.Level),
			Value: &value, Limit: limit, Unit: m.Unit,
		})
	}
	if count, last := recurrences(in.past, d.Since); count >= minRecurrences {
		d.add(DiagnosisFinding{Code: findRecurrent, Level: findingFact, Count: count, At: last})
	}
	if d.Target.Flapping {
		d.add(DiagnosisFinding{Code: findFlapping, Level: findingFact})
	}
	if d.Target.StateType == domain.StateSoft {
		d.add(DiagnosisFinding{Code: findNotConfirmed, Level: findingFact})
	}
	active := in.host != nil && in.host.ActiveChecksEnabled
	if in.service != nil {
		active = in.service.ActiveChecksEnabled
	}
	if !active && d.Target.BPRule == "" {
		d.add(DiagnosisFinding{Code: findChecksOff, Level: findingFact, At: d.Target.LastCheck})
	}
}

// checkFailure tells why a check could not do its work, when that is what its output says: the
// plugin or the way to the host is to be repaired, and the state of the service is not known.
func checkFailure(state, output string) string {
	out := strings.ToLower(output)
	contains := func(any ...string) bool {
		return slices.ContainsFunc(any, func(s string) bool { return strings.Contains(out, s) })
	}
	switch {
	case contains("command not found", "no such file or directory", "out of bounds", "not executable"):
		return "missing"
	case contains("permission denied", "operation not permitted", "authentication fail", "access denied"):
		return "permission"
	case contains("timed out", "timeout"):
		return "timeout"
	case state == domain.ServiceUnknown.String():
		return "unknown"
	default:
		return ""
	}
}

// recurrences counts the problems of the last days before the present one, and returns when the
// last of them began.
func recurrences(past []domain.StateHistoryEntry, onset *time.Time) (int, *time.Time) {
	entries := slices.Clone(past)
	slices.SortFunc(entries, func(a, b domain.StateHistoryEntry) int { return a.OccurredAt.Compare(b.OccurredAt) })
	count := 0
	var last *time.Time
	well := true
	for i := range entries {
		e := &entries[i]
		if onset != nil && !e.OccurredAt.Before(*onset) {
			break
		}
		if e.StateType != domain.StateHard {
			continue
		}
		inTrouble := store.ProblemSeverity(e.State) > 0
		if inTrouble && well {
			count++
			last = &e.OccurredAt
		}
		well = !inTrouble
	}
	return count, last
}

// measuresOf compares measures with their thresholds, those beyond one first.
func measuresOf(metrics []domain.PerfMetric) []DiagnosisMeasure {
	out := make([]DiagnosisMeasure, 0, len(metrics))
	for _, m := range metrics {
		if math.IsNaN(m.Value) || math.IsInf(m.Value, 0) {
			continue
		}
		level := "ok"
		switch {
		case beyond(m.Value, m.Crit, m.CritRaw):
			level = "critical"
		case beyond(m.Value, m.Warn, m.WarnRaw):
			level = "warning"
		}
		out = append(out, DiagnosisMeasure{
			Label: m.Label, Value: m.Value, Unit: m.UOM, Warn: m.Warn, Crit: m.Crit, Min: m.Min, Max: m.Max, Level: level,
		})
	}
	rank := map[string]int{"critical": 0, "warning": 1, "ok": 2}
	slices.SortStableFunc(out, func(a, b DiagnosisMeasure) int { return cmp.Compare(rank[a.Level], rank[b.Level]) })
	return out
}

// beyond reports whether value violates a Nagios threshold range (raw, parsed via
// perfdata.ParseRange) or, when raw is empty, a plain scalar upper bound limit (0:limit).
func beyond(value float64, limit *float64, raw string) bool {
	if raw = strings.TrimSpace(raw); raw != "" {
		r, err := perfdata.ParseRange(raw)
		if err != nil {
			return false
		}
		return r.Alerts(value)
	}
	if limit == nil {
		return false
	}
	return value > *limit || value < 0
}

func impactsOf(in *diagnosisInput) DiagnosisObjects {
	names := in.host.Impacts
	if in.service != nil {
		names = in.service.Impacts
	}
	out := DiagnosisObjects{Items: []ExploreObject{}}
	var found []ExploreObject
	for _, name := range names {
		if o := objectOf(in.view.object(name)); o != nil {
			out.Total++
			found = append(found, *o)
		}
	}
	slices.SortFunc(found, func(a, b ExploreObject) int {
		return cmp.Or(
			cmp.Compare(store.ProblemSeverity(b.State), store.ProblemSeverity(a.State)),
			cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.ServiceDesc, b.ServiceDesc))
	})
	if len(found) > 0 {
		out.Items = pageOf(found, maxDiagnosisItems, 0)
	}
	return out
}

// eventsAround tells what happened around the onset, in order.
func eventsAround(in *diagnosisInput, onset *time.Time) []DiagnosisEvent {
	out := []DiagnosisEvent{}
	if onset == nil {
		return out
	}
	from, to := onset.Add(-beforeOnset), onset.Add(afterOnset)
	target := in.address()
	// When each object around was first seen in trouble: it being well before that tells nothing.
	troubled := map[ExploreAddress]time.Time{}
	for i := range in.nearby {
		e := &in.nearby[i]
		at := ExploreAddress{HostName: e.HostName, ServiceDesc: e.ServiceDesc}
		if first, seen := troubled[at]; store.ProblemSeverity(e.State) > 0 && (!seen || e.OccurredAt.Before(first)) {
			troubled[at] = e.OccurredAt
		}
	}
	for i := range in.nearby {
		e := &in.nearby[i]
		at := ExploreAddress{HostName: e.HostName, ServiceDesc: e.ServiceDesc}
		if e.OccurredAt.Before(from) || e.OccurredAt.After(to) ||
			!in.view.scope.Allows(e.ObjectType, e.HostName, e.ServiceDesc) {
			continue
		}
		if first, seen := troubled[at]; store.ProblemSeverity(e.State) == 0 && (!seen || e.OccurredAt.Before(first)) {
			continue
		}
		out = append(out, DiagnosisEvent{
			At: e.OccurredAt, Kind: "state", Object: &at, State: e.State, Hard: e.StateType == domain.StateHard,
			Text: e.Output, Target: at == target,
		})
	}
	for _, name := range in.sources() {
		o := objectOf(in.view.object(name))
		if o == nil || o.Since == nil || o.Since.Before(from) || o.Since.After(to) || o.HostName == target.HostName {
			continue
		}
		out = append(out, DiagnosisEvent{
			At: *o.Since, Kind: "state", Object: addressOf(o), State: o.State, Hard: o.StateType == domain.StateHard, Text: o.Output,
		})
	}
	for i := range in.revisions {
		r := &in.revisions[i]
		if r.CreatedAt.Before(onset.Add(-configChangeReach)) || r.CreatedAt.After(to) {
			continue
		}
		out = append(out, DiagnosisEvent{At: r.CreatedAt, Kind: "config", Text: r.Path, Author: r.Author})
	}
	for i := range in.downtimes {
		dt := &in.downtimes[i]
		if !downtimeMatchesTarget(dt, in) {
			continue
		}
		at, ok := downtimeEndedAt(dt, *onset, in.now)
		if !ok {
			continue
		}
		addr := ExploreAddress{HostName: dt.HostName, ServiceDesc: dt.ServiceDesc}
		out = append(out, DiagnosisEvent{
			At:     at,
			Kind:   "state",
			Object: &addr,
			State:  "DOWNTIME_ENDED",
			Hard:   false,
			Text:   dt.Comment,
			Author: dt.Author,
			Target: addr == target,
		})
	}
	// The closest to the onset are kept, then told in order.
	slices.SortStableFunc(out, func(a, b DiagnosisEvent) int {
		return cmp.Compare(a.At.Sub(*onset).Abs(), b.At.Sub(*onset).Abs())
	})
	out = pageOf(out, maxDiagnosisEvents, 0)
	slices.SortStableFunc(out, func(a, b DiagnosisEvent) int { return a.At.Compare(b.At) })
	return out
}
