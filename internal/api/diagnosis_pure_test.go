// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
)

func codesOf(d *Diagnosis) []string {
	codes := make([]string, len(d.Findings))
	for i := range d.Findings {
		codes[i] = d.Findings[i].Code
	}
	return codes
}

func (d *Diagnosis) finding(code string) *DiagnosisFinding {
	for i := range d.Findings {
		if d.Findings[i].Code == code {
			return &d.Findings[i]
		}
	}
	return nil
}

func number(v float64) *float64 { return &v }

func TestDiagnose_FollowsTheCause(t *testing.T) {
	hosts := []domain.HostStatus{
		{Name: "core", Realm: "Lyon", State: domain.HostDown, StateType: domain.StateHard, IsProblem: true, ProblemStartedAt: minute(0), LastStateChange: minute(0), Impacts: []string{"sw"}},
		{Name: "sw", Realm: "Lyon", State: domain.HostUnreachable, IsImpact: true, SourceProblems: []string{"core"}, LastStateChange: minute(1)},
		{Name: "web", Realm: "Lyon", Parents: []string{"sw"}, State: domain.HostUnreachable, StateType: domain.StateHard, IsImpact: true, SourceProblems: []string{"sw"}, LastStateChange: minute(2), ActiveChecksEnabled: true},
	}
	services := []domain.ServiceStatus{
		{HostName: "web", Description: "HTTP", Realm: "Lyon", State: domain.ServiceCritical, StateType: domain.StateHard, IsImpact: true, SourceProblems: []string{"web"}, LastStateChange: minute(3), ActiveChecksEnabled: true},
	}
	v := newStateView(hosts, services, catalog.Everything())

	d := Diagnose(diagnosisInput{now: *minute(20), view: v, host: &hosts[2], service: &services[0]})
	if d.Healthy || !d.Since.Equal(*minute(3)) {
		t.Fatalf("healthy %v since %v", d.Healthy, d.Since)
	}
	names := make([]string, len(d.Chain))
	for i := range d.Chain {
		names[i] = d.Chain[i].HostName + "/" + d.Chain[i].ServiceDesc
	}
	if want := []string{"core/", "sw/", "web/", "web/HTTP"}; !slices.Equal(names, want) {
		t.Errorf("chain %v, want %v", names, want)
	}
	if got := codesOf(&d); !slices.Equal(got, []string{findCausedBy}) {
		t.Errorf("one cause, not repeated as the host that is down: %v", got)
	}

	// Two objects that blame each other do not make it run forever.
	hosts[0].SourceProblems = []string{"web"}
	if d := Diagnose(diagnosisInput{now: *minute(20), view: v, host: &hosts[2], service: &services[0]}); len(d.Chain) != 4 {
		t.Errorf("a loop: %d links", len(d.Chain))
	}
	hosts[0].SourceProblems = nil

	down := Diagnose(diagnosisInput{now: *minute(20), view: v, host: &hosts[0]})
	if down.Impacts.Total != 1 || down.Impacts.Items[0].HostName != "sw" || len(down.Chain) != 0 {
		t.Errorf("the cause itself: %+v", down)
	}
}

func TestDiagnose_LooksAboveWithoutKnownCause(t *testing.T) {
	hosts := []domain.HostStatus{
		{Name: "gw", State: domain.HostDown, IsProblem: true},
		{Name: "web", Parents: []string{"gw", "gone"}, State: domain.HostDown, StateType: domain.StateHard, IsProblem: true, ActiveChecksEnabled: true},
	}
	services := []domain.ServiceStatus{{HostName: "web", Description: "Shop", State: domain.ServiceCritical, StateType: domain.StateHard, IsProblem: true, BPRule: "db & web", BPExplanation: "db is DOWN"}}
	v := newStateView(hosts, services, catalog.Everything())
	host := Diagnose(diagnosisInput{view: v, host: &hosts[1]})
	if f := host.finding(findParentDown); f == nil || f.Object.HostName != "gw" || len(host.Findings) != 1 {
		t.Errorf("host: %v", codesOf(&host))
	}
	service := Diagnose(diagnosisInput{view: v, host: &hosts[1], service: &services[0]})
	if got := codesOf(&service); !slices.Equal(got, []string{findBusinessRule, findHostDown}) || service.Findings[0].Name != "db is DOWN" {
		t.Errorf("service: %v", got)
	}
}

func TestDiagnose_KeepsToTheScope(t *testing.T) {
	hosts := []domain.HostStatus{
		{Name: "secret-sw", State: domain.HostDown, IsProblem: true, Impacts: []string{"web"}},
		{Name: "web", State: domain.HostUnreachable, StateType: domain.StateHard, IsImpact: true, SourceProblems: []string{"secret-sw"}, ActiveChecksEnabled: true, LastStateChange: minute(1)},
	}
	scope := scopeOfContact(t, "alice", catalog.Objects{
		Contacts: []domain.Contact{{Name: "alice"}},
		Hosts:    []domain.Host{{Name: "web", Contacts: []string{"alice"}}, {Name: "secret-sw"}},
	})
	d := Diagnose(diagnosisInput{
		now: *minute(5), view: newStateView(hosts, nil, scope), host: &hosts[1],
		nearby: []domain.StateHistoryEntry{{ObjectType: domain.ObjectHost, HostName: "secret-sw", State: "DOWN", OccurredAt: *minute(1)}},
	})
	if got := codesOf(&d); !slices.Equal(got, []string{findCausedByHidden}) {
		t.Errorf("findings: %v", got)
	}
	if text := fmt.Sprintf("%+v %+v %+v", d.Findings, d.Chain, d.Events); strings.Contains(text, "secret-sw") {
		t.Errorf("names what is out of reach: %s", text)
	}
}

func TestDiagnose_SharedSymptomAndSameTime(t *testing.T) {
	var hosts []domain.HostStatus
	var services []domain.ServiceStatus
	for i := range 6 {
		name := fmt.Sprintf("fra-%d", i)
		hosts = append(hosts, domain.HostStatus{Name: name, Realm: "Frankfurt", HostGroups: []string{"search"}})
		services = append(services, domain.ServiceStatus{
			HostName: name, Description: "NTP", Realm: "Frankfurt", State: domain.ServiceWarning, IsProblem: true,
			Output: fmt.Sprintf("offset %d ms password=hunter2", i), ProblemStartedAt: minute(i), ActiveChecksEnabled: true,
		})
	}
	services = append(services,
		domain.ServiceStatus{HostName: "fra-0", Description: "Load", Realm: "Frankfurt", State: domain.ServiceCritical, IsProblem: true, ProblemStartedAt: minute(2)},
		domain.ServiceStatus{HostName: "fra-0", Description: "Old", Realm: "Frankfurt", State: domain.ServiceCritical, IsProblem: true, ProblemStartedAt: minute(-600)})
	v := newStateView(hosts, services, catalog.Everything())
	hide := func(s string) string { return strings.ReplaceAll(s, "hunter2", "***") }
	d := Diagnose(diagnosisInput{now: *minute(20), view: v, host: &hosts[0], service: &services[0], redact: hide})

	if f := d.finding(findSharedSymptom); f == nil || f.Count != 5 || f.Name != "search" {
		t.Errorf("shared symptom: %+v", f)
	}
	if f := d.finding(findSameHost); f == nil || f.Count != 1 || f.Object.ServiceDesc != "Load" {
		t.Errorf("same host, what broke ten hours before left out: %+v", f)
	}
	if f := d.finding(findSameTime); f == nil || f.Count != 5 || f.Name != "Frankfurt" {
		t.Errorf("same time: %+v", f)
	}
	if d.Similar.Total != 5 || d.Similar.Symptom == "" || !strings.Contains(d.Similar.Items[0].Output, "***") {
		t.Errorf("similar: %+v", d.Similar)
	}

	// One realm for the whole installation, and no common group: nothing to point at.
	for i := range hosts {
		hosts[i].HostGroups = []string{fmt.Sprintf("g%d", i)}
	}
	alone := Diagnose(diagnosisInput{now: *minute(20), view: newStateView(hosts, services, catalog.Everything()), host: &hosts[0], service: &services[0]})
	if alone.finding(findSharedSymptom) != nil || alone.Similar.Total != 5 {
		t.Errorf("findings: %v", codesOf(&alone))
	}
}

func TestDiagnose_Facts(t *testing.T) {
	host := domain.HostStatus{Name: "db"}
	service := domain.ServiceStatus{
		HostName: "db", Description: "Disk", State: domain.ServiceCritical, StateType: domain.StateSoft, IsProblem: true,
		ProblemStartedAt: minute(0), Flapping: true, Output: "check timed out",
		Perfdata: []domain.PerfMetric{
			{Label: "inodes", Value: 10, Warn: number(80), Crit: number(90)},
			{Label: "used", Value: 97, UOM: "%", Warn: number(80), Crit: number(95)},
		},
	}
	hard := func(minutes int, state string) domain.StateHistoryEntry {
		return domain.StateHistoryEntry{ObjectType: domain.ObjectService, HostName: "db", ServiceDesc: "Disk", State: state, StateType: domain.StateHard, OccurredAt: *minute(minutes)}
	}
	d := Diagnose(diagnosisInput{
		now: *minute(10), view: newStateView([]domain.HostStatus{host}, []domain.ServiceStatus{service}, catalog.Everything()),
		host: &host, service: &service,
		past: []domain.StateHistoryEntry{hard(0, "CRITICAL"), hard(-60, "OK"), hard(-90, "CRITICAL"), hard(-100, "WARNING"), hard(-500, "OK"), hard(-600, "UNKNOWN")},
		nearby: []domain.StateHistoryEntry{
			hard(0, "CRITICAL"), hard(-45, "OK"),
			{ObjectType: domain.ObjectHost, HostName: "db", State: "DOWN", OccurredAt: *minute(-7)},
			{ObjectType: domain.ObjectHost, HostName: "db", State: "UP", OccurredAt: *minute(-6)},
			{ObjectType: domain.ObjectService, HostName: "db", ServiceDesc: "CPU", State: "OK", OccurredAt: *minute(-1)},
			{ObjectType: domain.ObjectService, HostName: "db", ServiceDesc: "Load", State: "WARNING", OccurredAt: *minute(-5), Output: "load 12"},
		},
		revisions: []domain.ConfigRevision{
			{Path: "old.cfg", CreatedAt: minute(-600).UTC()}, {Path: "hosts.cfg", Author: "bob", CreatedAt: minute(-20).UTC()}, {Path: "after.cfg", CreatedAt: minute(30).UTC()},
		},
	})
	want := []string{findConfigChanged, findCheckFailed, findThreshold, findRecurrent, findFlapping, findNotConfirmed, findChecksOff}
	if got := codesOf(&d); !slices.Equal(got, want) {
		t.Fatalf("findings %v, want %v", got, want)
	}
	if f := d.finding(findConfigChanged); f.Name != "hosts.cfg" || !f.At.Equal(*minute(-20)) {
		t.Errorf("config: %+v", f)
	}
	if f := d.finding(findCheckFailed); f.Name != "timeout" {
		t.Errorf("check: %+v", f)
	}
	if f := d.finding(findThreshold); f.Name != "used" || *f.Value != 97 || *f.Limit != 95 || f.State != "CRITICAL" {
		t.Errorf("threshold: %+v", f)
	}
	if f := d.finding(findRecurrent); f.Count != 2 || !f.At.Equal(*minute(-100)) {
		t.Errorf("two problems before this one, the last one a warning that got worse: %+v", f)
	}
	if d.Measures[0].Label != "used" || d.Measures[0].Level != "critical" || d.Measures[1].Level != "ok" {
		t.Errorf("measures: %+v", d.Measures)
	}
	var events []string
	for _, e := range d.Events {
		events = append(events, e.Kind+" "+e.State+e.Text)
	}
	if got, want := fmt.Sprint(events), "[config hosts.cfg state DOWN state UP state WARNINGload 12 state CRITICAL]"; got != want {
		t.Errorf("events %s, want %s", got, want)
	}
	if d.Events[3].Target || !d.Events[4].Target {
		t.Errorf("the target is not told from the rest: %+v", d.Events)
	}
}

func TestDiagnose_NothingWrong(t *testing.T) {
	host := domain.HostStatus{Name: "db", State: domain.HostUp, Perfdata: []domain.PerfMetric{{Label: "rtt", Value: 1}}}
	d := Diagnose(diagnosisInput{now: *minute(0), view: newStateView([]domain.HostStatus{host}, nil, catalog.Everything()), host: &host})
	if !d.Healthy || len(d.Findings) != 0 || d.Since != nil || len(d.Measures) != 1 || d.Chain == nil || d.Events == nil {
		t.Errorf("%+v", d)
	}
}

func TestBeyond(t *testing.T) {
	for _, tc := range []struct {
		value float64
		limit *float64
		raw   string
		want  bool
	}{
		{10, nil, "", false}, {10, number(5), "5", true}, {5, number(5), "5", false}, {-1, number(5), "5", true},
		{3, number(5), "5:", true}, {6, number(5), "5:", false}, {6, number(5), "@5:10", false}, {6, number(5), "1:5", false},
	} {
		if got := beyond(tc.value, tc.limit, tc.raw); got != tc.want {
			t.Errorf("beyond(%v, %q) = %v", tc.value, tc.raw, got)
		}
	}
}

func TestSnapshotTTL(t *testing.T) {
	for _, tc := range []struct{ base, took, want time.Duration }{
		{0, 100 * time.Millisecond, 5 * time.Second},
		{0, 3 * time.Second, 12 * time.Second},
		{0, time.Hour, time.Minute},
		{2 * time.Minute, time.Hour, 2 * time.Minute},
	} {
		if got := snapshotTTL(tc.base, tc.took); got != tc.want {
			t.Errorf("snapshotTTL(%v, %v) = %v, want %v", tc.base, tc.took, got, tc.want)
		}
	}
}
