// SPDX-License-Identifier: AGPL-3.0-or-later

package graph

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/bprule"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

func TestAnalyze_RootCauseAndBusinessImpactPropagation(t *testing.T) {
	hostsCfg := []domain.Host{
		{Name: "router-1", BusinessImpact: domain.ImpactMedium},
		{Name: "payment-gw", Parents: []string{"router-1"}, BusinessImpact: domain.ImpactHigh},
		{Name: "checkout-worker", Parents: []string{"payment-gw"}, BusinessImpact: domain.ImpactCritical},
		{Name: "web-01", Parents: []string{"router-1"}, BusinessImpact: domain.ImpactMedium},
	}
	servicesCfg := []domain.Service{
		{HostName: "payment-gw", Description: "Gateway Link", BusinessImpact: domain.ImpactHigh},
		{HostName: "biz", Description: "Checkout Flow", BPRule: "payment-gw,Gateway Link", BusinessImpact: domain.ImpactCritical},
	}
	bpDeps := map[domain.ServiceKey][]bprule.NodeID{
		{HostName: "biz", Description: "Checkout Flow"}: {{HostName: "payment-gw", ServiceDesc: "Gateway Link"}},
	}

	g := New(hostsCfg, servicesCfg, nil, nil, bpDeps)

	hosts := map[string]*domain.HostStatus{
		"router-1":        {Name: "router-1", State: domain.HostUp, BusinessImpact: domain.ImpactMedium},
		"payment-gw":      {Name: "payment-gw", State: domain.HostDown, BusinessImpact: domain.ImpactHigh},
		"checkout-worker": {Name: "checkout-worker", State: domain.HostDown, BusinessImpact: domain.ImpactCritical},
		"web-01":          {Name: "web-01", State: domain.HostUp, BusinessImpact: domain.ImpactMedium},
	}
	services := map[domain.ServiceKey]*domain.ServiceStatus{
		{HostName: "payment-gw", Description: "Gateway Link"}: {HostName: "payment-gw", Description: "Gateway Link", State: domain.ServiceCritical, BusinessImpact: domain.ImpactHigh},
		{HostName: "biz", Description: "Checkout Flow"}:       {HostName: "biz", Description: "Checkout Flow", State: domain.ServiceCritical, BusinessImpact: domain.ImpactCritical},
	}

	Analyze(g, hosts, services)

	gw := hosts["payment-gw"]
	if !gw.IsProblem || gw.IsImpact {
		t.Fatalf("expected payment-gw to be root problem, got problem=%v impact=%v", gw.IsProblem, gw.IsImpact)
	}
	if gw.EffectiveBusinessImpact != domain.ImpactCritical {
		t.Fatalf("expected payment-gw effective BI=5 (escalated from checkout-worker & Checkout Flow), got %d", gw.EffectiveBusinessImpact)
	}
	if len(gw.Impacts) != 3 {
		t.Fatalf("expected 3 impacted items under payment-gw, got %v", gw.Impacts)
	}

	cw := hosts["checkout-worker"]
	if cw.State != domain.HostUnreachable {
		t.Fatalf("expected checkout-worker UNREACHABLE, got %s", cw.State)
	}
	if !cw.IsImpact || cw.IsProblem || len(cw.SourceProblems) != 1 || cw.SourceProblems[0] != "payment-gw" {
		t.Fatalf("unexpected checkout-worker impact state: %+v", cw)
	}

	biz := services[domain.ServiceKey{HostName: "biz", Description: "Checkout Flow"}]
	if !biz.IsImpact || biz.IsProblem || len(biz.SourceProblems) != 1 || biz.SourceProblems[0] != "payment-gw" {
		t.Fatalf("unexpected biz service impact state: %+v", biz)
	}
}

func TestAnalyze_CycleSafety(t *testing.T) {
	hostsCfg := []domain.Host{
		{Name: "a", Parents: []string{"b"}},
		{Name: "b", Parents: []string{"a"}},
	}
	g := New(hostsCfg, nil, nil, nil, nil)
	hosts := map[string]*domain.HostStatus{
		"a": {Name: "a", State: domain.HostDown, BusinessImpact: domain.ImpactMedium},
		"b": {Name: "b", State: domain.HostDown, BusinessImpact: domain.ImpactMedium},
	}
	Analyze(g, hosts, nil)
	// Tarjan SCC condensation elects the deterministic lexicographically smallest root ("a").
	if !hosts["a"].IsProblem || hosts["a"].IsImpact || len(hosts["a"].SourceProblems) != 0 {
		t.Fatalf("expected 'a' as sole deterministic root problem, got %+v", hosts["a"])
	}
	if hosts["b"].IsProblem || !hosts["b"].IsImpact || len(hosts["b"].SourceProblems) != 1 || hosts["b"].SourceProblems[0] != "a" {
		t.Fatalf("expected 'b' as impact of 'a', got %+v", hosts["b"])
	}
}

func TestAnalyze_MultiSCCInvariants(t *testing.T) {
	// Two source SCCs {a,b} and {c,d} both feeding shared downstream node z.
	hostsCfg := []domain.Host{
		{Name: "b", Parents: []string{"a"}},
		{Name: "a", Parents: []string{"b"}},
		{Name: "d", Parents: []string{"c"}},
		{Name: "c", Parents: []string{"d"}},
		{Name: "z", Parents: []string{"b", "d"}},
	}
	g := New(hostsCfg, nil, nil, nil, nil)
	hosts := map[string]*domain.HostStatus{
		"a": {Name: "a", State: domain.HostDown},
		"b": {Name: "b", State: domain.HostDown},
		"c": {Name: "c", State: domain.HostDown},
		"d": {Name: "d", State: domain.HostDown},
		"z": {Name: "z", State: domain.HostDown},
	}
	Analyze(g, hosts, nil)
	for name, h := range hosts {
		if h.IsProblem && h.IsImpact {
			t.Fatalf("node %s violates !(IsProblem && IsImpact): %+v", name, h)
		}
		if h.IsProblem && len(h.SourceProblems) != 0 {
			t.Fatalf("node %s violates IsProblem => len(SourceProblems)==0: %+v", name, h)
		}
	}
	if !hosts["a"].IsProblem || !hosts["c"].IsProblem {
		t.Fatalf("expected a and c elected roots: a=%+v c=%+v", hosts["a"], hosts["c"])
	}
	if !hosts["z"].IsImpact || len(hosts["z"].SourceProblems) != 2 || hosts["z"].SourceProblems[0] != "a" || hosts["z"].SourceProblems[1] != "c" {
		t.Fatalf("expected z impacted by [a c], got %+v", hosts["z"])
	}
}

func TestAnalyze_CrossSchedulerRedundantParents(t *testing.T) {
	hostsCfg := []domain.Host{
		{Name: "p-local"},
		{Name: "p-remote"},
		{Name: "child", Parents: []string{"p-local", "p-remote"}},
	}
	g := New(hostsCfg, nil, nil, nil, nil)

	// p-remote is absent (owned by another scheduler): child must NOT be marked UNREACHABLE.
	hosts := map[string]*domain.HostStatus{
		"p-local": {Name: "p-local", State: domain.HostDown},
		"child":   {Name: "child", State: domain.HostDown},
	}
	Analyze(g, hosts, nil)
	if hosts["child"].State != domain.HostDown {
		t.Fatalf("expected child to stay DOWN when redundant parent p-remote is absent, got %s", hosts["child"].State)
	}

	// Once both parents are present and DOWN, child becomes UNREACHABLE.
	hosts["p-remote"] = &domain.HostStatus{Name: "p-remote", State: domain.HostDown}
	Analyze(g, hosts, nil)
	if hosts["child"].State != domain.HostUnreachable {
		t.Fatalf("expected child UNREACHABLE when all parents present and DOWN, got %s", hosts["child"].State)
	}
}

func TestAnalyzeAt_HonorsPeriodAndCriteria(t *testing.T) {
	periods := timeperiod.NewEvaluator([]domain.TimePeriod{
		{
			Name: "workhours",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Wednesday: {{StartMin: 9 * 60, EndMin: 17 * 60}},
			},
		},
	})
	workTime := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)  // Wednesday 11:00
	nightTime := time.Date(2026, 7, 1, 22, 0, 0, 0, time.UTC) // Wednesday 22:00

	hostsCfg := []domain.Host{{Name: "master"}, {Name: "dep-period"}, {Name: "dep-crit"}}
	hostDeps := []domain.HostDependency{
		{HostName: "master", DependentHostName: "dep-period", DependencyPeriod: "workhours", NotificationFailureCriteria: []string{"d"}},
		{HostName: "master", DependentHostName: "dep-crit", NotificationFailureCriteria: []string{"u"}}, // does NOT match DOWN ("d")
	}
	g := New(hostsCfg, nil, hostDeps, nil, nil)
	hosts := map[string]*domain.HostStatus{
		"master":     {Name: "master", State: domain.HostDown},
		"dep-period": {Name: "dep-period", State: domain.HostDown},
		"dep-crit":   {Name: "dep-crit", State: domain.HostDown},
	}

	// During workhours: dep-period IS impacted; dep-crit is NOT impacted (criteria="u", master="d").
	AnalyzeAt(g, hosts, nil, periods, workTime)
	if !hosts["dep-period"].IsImpact || hosts["dep-period"].IsProblem {
		t.Fatalf("expected dep-period impacted during workhours, got %+v", hosts["dep-period"])
	}
	if !hosts["dep-crit"].IsProblem || hosts["dep-crit"].IsImpact {
		t.Fatalf("expected dep-crit NOT impacted when failure criteria mismatches, got %+v", hosts["dep-crit"])
	}

	// Outside workhours: dep-period is NO longer impacted!
	AnalyzeAt(g, hosts, nil, periods, nightTime)
	if !hosts["dep-period"].IsProblem || hosts["dep-period"].IsImpact {
		t.Fatalf("expected dep-period to become root problem outside workhours, got %+v", hosts["dep-period"])
	}

	// Recovery cleanup works cleanly.
	hosts["master"].State = domain.HostUp
	hosts["dep-period"].State = domain.HostUp
	hosts["dep-crit"].State = domain.HostUp
	res := AnalyzeAt(g, hosts, nil, periods, nightTime)
	if len(res.ChangedHosts) != 3 {
		t.Fatalf("expected 3 hosts changed on recovery, got %v", res.ChangedHosts)
	}

	// Concurrent Analyze calls must be race-free.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			hCopy := map[string]*domain.HostStatus{
				"master":     {Name: "master", State: domain.HostDown},
				"dep-period": {Name: "dep-period", State: domain.HostDown},
				"dep-crit":   {Name: "dep-crit", State: domain.HostUp},
			}
			AnalyzeAt(g, hCopy, nil, periods, workTime)
		})
	}
	wg.Wait()
}

func TestParentsOf_DefensiveCopy(t *testing.T) {
	hostsCfg := []domain.Host{
		{Name: "router-1"},
		{Name: "web-01", Parents: []string{"router-1"}},
	}
	g := New(hostsCfg, nil, nil, nil, nil)
	p1 := g.ParentsOf("web-01")
	if len(p1) != 1 || p1[0] != "router-1" {
		t.Fatalf("unexpected parents: %v", p1)
	}
	p1[0] = "MUTATED"
	p2 := g.ParentsOf("web-01")
	if len(p2) != 1 || p2[0] != "router-1" {
		t.Fatalf("ParentsOf leaked internal slice: got %v, want [router-1]", p2)
	}
	if got := g.ParentsOf("router-1"); got != nil {
		t.Fatalf("expected nil parents for root host, got %v", got)
	}
}

func TestAnalyze_ChangedServicesSortedDeterministically(t *testing.T) {
	hostsCfg := []domain.Host{{Name: "a"}, {Name: "b"}}
	servicesCfg := []domain.Service{
		{HostName: "b", Description: "Z"},
		{HostName: "a", Description: "B"},
		{HostName: "a", Description: "A"},
	}
	g := New(hostsCfg, servicesCfg, nil, nil, nil)
	hosts := map[string]*domain.HostStatus{
		"a": {Name: "a", State: domain.HostUp},
		"b": {Name: "b", State: domain.HostUp},
	}
	services := map[domain.ServiceKey]*domain.ServiceStatus{
		{HostName: "b", Description: "Z"}: {HostName: "b", Description: "Z", State: domain.ServiceCritical},
		{HostName: "a", Description: "B"}: {HostName: "a", Description: "B", State: domain.ServiceCritical},
		{HostName: "a", Description: "A"}: {HostName: "a", Description: "A", State: domain.ServiceCritical},
	}
	res := Analyze(g, hosts, services)
	want := []domain.ServiceKey{
		{HostName: "a", Description: "A"},
		{HostName: "a", Description: "B"},
		{HostName: "b", Description: "Z"},
	}
	if len(res.ChangedServices) != len(want) {
		t.Fatalf("expected %d changed services, got %v", len(want), res.ChangedServices)
	}
	for i := range want {
		if res.ChangedServices[i] != want[i] {
			t.Fatalf("ChangedServices[%d] = %+v, want %+v (full=%+v)", i, res.ChangedServices[i], want[i], res.ChangedServices)
		}
	}
}

func TestAnalyzeAt_PeriodsWithZeroNow(t *testing.T) {
	periods := timeperiod.NewEvaluator([]domain.TimePeriod{
		{Name: "never"},
	})
	g := New(
		[]domain.Host{{Name: "master"}, {Name: "dep"}},
		nil,
		[]domain.HostDependency{{HostName: "master", DependentHostName: "dep", DependencyPeriod: "never", NotificationFailureCriteria: []string{"d"}}},
		nil,
		nil,
	)
	hosts := map[string]*domain.HostStatus{
		"master": {Name: "master", State: domain.HostDown},
		"dep":    {Name: "dep", State: domain.HostDown},
	}
	AnalyzeAt(g, hosts, nil, periods, time.Time{})
	if !hosts["dep"].IsProblem || hosts["dep"].IsImpact {
		t.Fatalf("expected inactive period to be honored when periods!=nil && now.IsZero(), got %+v", hosts["dep"])
	}
}

func TestCompareNodeID_SlashHostVsServiceNoCollision(t *testing.T) {
	h := HostNode("a/b")
	s := ServiceNode("a", "b")
	if h.String() != s.String() {
		t.Fatalf("precondition failed: expected identical String() %q vs %q", h.String(), s.String())
	}
	if compareNodeID(h, s) == 0 {
		t.Fatalf("compareNodeID must distinguish host %+v from service %+v", h, s)
	}
	if compareNodeID(h, s) != -compareNodeID(s, h) {
		t.Fatalf("compareNodeID must be antisymmetric")
	}

	// Verify reachability BFS propagates DOWN -> UNREACHABLE through multi-level chain.
	g := New(
		[]domain.Host{
			{Name: "gw"},
			{Name: "sw", Parents: []string{"gw"}},
			{Name: "srv", Parents: []string{"sw"}},
		},
		nil, nil, nil, nil,
	)
	hosts := map[string]*domain.HostStatus{
		"gw":  {Name: "gw", State: domain.HostDown},
		"sw":  {Name: "sw", State: domain.HostDown},
		"srv": {Name: "srv", State: domain.HostDown},
	}
	AnalyzeAt(g, hosts, nil, nil, time.Now())
	if hosts["gw"].State != domain.HostDown || hosts["sw"].State != domain.HostUnreachable || hosts["srv"].State != domain.HostUnreachable {
		t.Fatalf("unexpected reachability states: gw=%v sw=%v srv=%v", hosts["gw"].State, hosts["sw"].State, hosts["srv"].State)
	}
}

func TestAnalyzeAt_ExecutionOnlyDependencyDoesNotMarkImpact(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	hostsCfg := []domain.Host{
		{Name: "master"},
		{Name: "exec-only-host"},
		{Name: "notif-host"},
		{Name: "mixed-host"},
	}
	servicesCfg := []domain.Service{
		{HostName: "master", Description: "DB"},
		{HostName: "exec-only-host", Description: "API"},
		{HostName: "notif-host", Description: "WEB"},
	}
	hostDeps := []domain.HostDependency{
		// Execution-only dependency: empty NotificationFailureCriteria must NEVER suppress alerts / mark IsImpact.
		{HostName: "master", DependentHostName: "exec-only-host", ExecutionFailureCriteria: []string{"d", "u"}},
		// Notification dependency: matches DOWN ("d").
		{HostName: "master", DependentHostName: "notif-host", NotificationFailureCriteria: []string{"d"}},
		// Two dependencies on the same (master -> mixed-host) edge: one execution-only, one notification.
		{HostName: "master", DependentHostName: "mixed-host", ExecutionFailureCriteria: []string{"d"}},
		{HostName: "master", DependentHostName: "mixed-host", NotificationFailureCriteria: []string{"d"}},
	}
	svcDeps := []domain.ServiceDependency{
		// Execution-only service dependency: empty NotificationFailureCriteria must NOT mark IsImpact.
		{
			HostName:                    "master",
			ServiceDescription:          "DB",
			DependentHostName:           "exec-only-host",
			DependentServiceDescription: "API",
			ExecutionFailureCriteria:    []string{"c", "u"},
		},
		// Notification service dependency: matches CRITICAL ("c").
		{
			HostName:                    "master",
			ServiceDescription:          "DB",
			DependentHostName:           "notif-host",
			DependentServiceDescription: "WEB",
			NotificationFailureCriteria: []string{"c"},
		},
	}

	g := New(hostsCfg, servicesCfg, hostDeps, svcDeps, nil)
	hosts := map[string]*domain.HostStatus{
		"master":         {Name: "master", State: domain.HostDown, StateType: domain.StateHard, LastHardState: domain.HostDown},
		"exec-only-host": {Name: "exec-only-host", State: domain.HostDown, StateType: domain.StateHard, LastHardState: domain.HostDown},
		"notif-host":     {Name: "notif-host", State: domain.HostDown, StateType: domain.StateHard, LastHardState: domain.HostDown},
		"mixed-host":     {Name: "mixed-host", State: domain.HostDown, StateType: domain.StateHard, LastHardState: domain.HostDown},
	}
	services := map[domain.ServiceKey]*domain.ServiceStatus{
		{HostName: "master", Description: "DB"}:          {HostName: "master", Description: "DB", State: domain.ServiceCritical},
		{HostName: "exec-only-host", Description: "API"}: {HostName: "exec-only-host", Description: "API", State: domain.ServiceCritical},
		{HostName: "notif-host", Description: "WEB"}:     {HostName: "notif-host", Description: "WEB", State: domain.ServiceCritical},
	}

	AnalyzeAt(g, hosts, services, nil, now)

	if hosts["exec-only-host"].IsImpact || !hosts["exec-only-host"].IsProblem {
		t.Fatalf("execution-only host dependency must not mark dependent as IsImpact: %+v", hosts["exec-only-host"])
	}
	if !hosts["notif-host"].IsImpact || hosts["notif-host"].IsProblem {
		t.Fatalf("notification host dependency should mark dependent as IsImpact: %+v", hosts["notif-host"])
	}
	if !hosts["mixed-host"].IsImpact || hosts["mixed-host"].IsProblem {
		t.Fatalf("mixed host dependency with matching notification criteria should mark IsImpact: %+v", hosts["mixed-host"])
	}

	// Keep hosts UP so only service dependencies drive service impact.
	hosts["master"].State = domain.HostUp
	hosts["exec-only-host"].State = domain.HostUp
	hosts["notif-host"].State = domain.HostUp
	hosts["mixed-host"].State = domain.HostUp
	AnalyzeAt(g, hosts, services, nil, now)

	execSvc := services[domain.ServiceKey{HostName: "exec-only-host", Description: "API"}]
	if execSvc.IsImpact || !execSvc.IsProblem {
		t.Fatalf("execution-only service dependency must not mark dependent as IsImpact: %+v", execSvc)
	}
	notifSvc := services[domain.ServiceKey{HostName: "notif-host", Description: "WEB"}]
	if !notifSvc.IsImpact || notifSvc.IsProblem {
		t.Fatalf("notification service dependency should mark dependent as IsImpact: %+v", notifSvc)
	}
}

func TestUpdateHostReachability_SoftVsHardInvariants(t *testing.T) {
	t0 := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	t2 := t0.Add(2 * time.Minute)

	g := New(
		[]domain.Host{
			{Name: "gw"},
			{Name: "child-hard", Parents: []string{"gw"}},
			{Name: "child-soft", Parents: []string{"gw"}},
		},
		nil, nil, nil, nil,
	)

	origHardChange := t0
	hosts := map[string]*domain.HostStatus{
		"gw": {
			Name: "gw", State: domain.HostDown, StateType: domain.StateHard,
			LastHardState: domain.HostDown, LastStateChange: &origHardChange, LastHardStateChange: &origHardChange,
		},
		"child-hard": {
			Name: "child-hard", State: domain.HostDown, StateType: domain.StateHard,
			LastHardState: domain.HostDown, LastStateChange: &origHardChange, LastHardStateChange: &origHardChange,
		},
		"child-soft": {
			Name: "child-soft", State: domain.HostDown, StateType: domain.StateSoft, Attempt: 1, MaxAttempts: 3,
			LastHardState: domain.HostUp, LastStateChange: &origHardChange, LastHardStateChange: &origHardChange,
		},
	}

	// Step 1: Parent is DOWN at t1.
	res1 := AnalyzeAt(g, hosts, nil, nil, t1)
	if len(res1.ChangedHosts) == 0 {
		t.Fatal("expected changed hosts on reachability update")
	}

	// HARD host transitions DOWN -> UNREACHABLE with LastHardState, LastState, StateTimes,
	// and LastStateChange aligned, while preserving LastHardStateChange=t0 so
	// first_notification_delay and time-based escalations are never reset by flapping parents.
	chHard := hosts["child-hard"]
	if chHard.State != domain.HostUnreachable || chHard.StateType != domain.StateHard || chHard.LastHardState != domain.HostUnreachable {
		t.Fatalf("HARD child invariants broken: state=%s type=%s lastHard=%s", chHard.State, chHard.StateType, chHard.LastHardState)
	}
	if chHard.LastState != domain.HostDown {
		t.Fatalf("HARD child LastState = %s, want DOWN", chHard.LastState)
	}
	if chHard.StateTimes[domain.HostUnreachable] != t1.Unix() {
		t.Fatalf("HARD child StateTimes[UNREACHABLE] = %d, want %d", chHard.StateTimes[domain.HostUnreachable], t1.Unix())
	}
	if chHard.LastStateChange == nil || !chHard.LastStateChange.Equal(t1) {
		t.Fatalf("HARD child LastStateChange = %v, want %v", chHard.LastStateChange, t1)
	}
	if chHard.LastHardStateChange == nil || !chHard.LastHardStateChange.Equal(t0) {
		t.Fatalf("HARD child LastHardStateChange must remain %v on DOWN->UNREACHABLE, got %v", t0, chHard.LastHardStateChange)
	}

	// SOFT host transitions SOFT DOWN -> SOFT UNREACHABLE while preserving StateSoft, LastHardState=HostUp, and LastHardStateChange=t0.
	chSoft := hosts["child-soft"]
	if chSoft.State != domain.HostUnreachable || chSoft.StateType != domain.StateSoft || chSoft.LastHardState != domain.HostUp {
		t.Fatalf("SOFT child invariants broken: state=%s type=%s lastHard=%s", chSoft.State, chSoft.StateType, chSoft.LastHardState)
	}
	if chSoft.LastState != domain.HostDown {
		t.Fatalf("SOFT child LastState = %s, want DOWN", chSoft.LastState)
	}
	if chSoft.LastStateChange == nil || !chSoft.LastStateChange.Equal(t1) {
		t.Fatalf("SOFT child LastStateChange = %v, want %v", chSoft.LastStateChange, t1)
	}
	if chSoft.LastHardStateChange == nil || !chSoft.LastHardStateChange.Equal(t0) {
		t.Fatalf("SOFT child LastHardStateChange must remain %v, got %v", t0, chSoft.LastHardStateChange)
	}

	// Step 2: Parent recovers at t2 -> HARD child flips back UNREACHABLE -> DOWN and promotes to root problem,
	// still preserving original LastHardStateChange=t0.
	hosts["gw"].State = domain.HostUp
	hosts["gw"].LastHardState = domain.HostUp
	res2 := AnalyzeAt(g, hosts, nil, nil, t2)
	if chHard.State != domain.HostDown || chHard.LastHardState != domain.HostDown || !chHard.IsProblem || chHard.IsImpact {
		t.Fatalf("HARD child failed to promote back to DOWN root problem: %+v", chHard)
	}
	if chHard.LastState != domain.HostUnreachable || chHard.StateTimes[domain.HostDown] != t2.Unix() {
		t.Fatalf("HARD child LastState/StateTimes on UNREACHABLE->DOWN: last=%s times=%v", chHard.LastState, chHard.StateTimes)
	}
	if chHard.LastStateChange == nil || !chHard.LastStateChange.Equal(t2) {
		t.Fatalf("HARD child LastStateChange = %v, want %v", chHard.LastStateChange, t2)
	}
	if chHard.LastHardStateChange == nil || !chHard.LastHardStateChange.Equal(t0) {
		t.Fatalf("HARD child LastHardStateChange must remain %v on UNREACHABLE->DOWN, got %v", t0, chHard.LastHardStateChange)
	}
	if chSoft.State != domain.HostDown || chSoft.StateType != domain.StateSoft || chSoft.LastHardState != domain.HostUp {
		t.Fatalf("SOFT child invariants broken after parent recovery: state=%s type=%s lastHard=%s", chSoft.State, chSoft.StateType, chSoft.LastHardState)
	}
	if chSoft.LastHardStateChange == nil || !chSoft.LastHardStateChange.Equal(t0) {
		t.Fatalf("SOFT child LastHardStateChange corrupted on parent recovery: %v", chSoft.LastHardStateChange)
	}
	foundHard := false
	for _, h := range res2.ChangedHosts {
		if h == "child-hard" {
			foundHard = true
		}
	}
	if !foundHard {
		t.Fatalf("expected child-hard in ChangedHosts after parent recovery, got %v", res2.ChangedHosts)
	}
}

func TestDependencyGraph_HostServiceDepsEdgesAndHostIndexing(t *testing.T) {
	periods := timeperiod.NewEvaluator([]domain.TimePeriod{
		{
			Name: "workhours",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Wednesday: {{StartMin: 9 * 60, EndMin: 17 * 60}},
			},
		},
	})
	workTime := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	nightTime := time.Date(2026, 7, 1, 22, 0, 0, 0, time.UTC)

	hostsCfg := []domain.Host{
		{Name: "gw"},
		{Name: "web-1", Parents: []string{"gw"}},
		{Name: "web-2", Parents: []string{"gw"}},
		{Name: "db-master"},
	}
	servicesCfg := []domain.Service{
		{HostName: "web-1", Description: "HTTP"},
		{HostName: "web-2", Description: "HTTP"},
		// Host "orphan-host" is not in hostsCfg; must still be indexed in [0..numHosts).
		{HostName: "orphan-host", Description: "Disk"},
		// Same-host BP service referencing its own host via BPRule (not HostService).
		{HostName: "web-1", Description: "SelfBP", BPRule: "web-1"},
		{HostName: "biz", Description: "Flow", BPRule: "web-1,HTTP & bp-only-host"},
	}
	hostDeps := []domain.HostDependency{
		// Overlaps unconditional EdgeKindParent (gw -> web-1) with execution-only criteria.
		{HostName: "gw", DependentHostName: "web-1", ExecutionFailureCriteria: []string{"d"}},
		// Pure host dependency to a host not listed in hostsCfg ("db-replica"), with two OR conditions.
		{HostName: "db-master", DependentHostName: "db-replica", DependencyPeriod: "workhours", NotificationFailureCriteria: []string{"u"}},
		{HostName: "db-master", DependentHostName: "db-replica", DependencyPeriod: "workhours", NotificationFailureCriteria: []string{"d"}},
	}
	svcDeps := []domain.ServiceDependency{
		// Pure service dependency with period + criteria.
		{
			HostName:                    "web-1",
			ServiceDescription:          "HTTP",
			DependentHostName:           "web-2",
			DependentServiceDescription: "HTTP",
			DependencyPeriod:            "workhours",
			NotificationFailureCriteria: []string{"c"},
		},
		// Overlaps unconditional EdgeKindBPRule (web-1/HTTP -> biz/Flow) with execution-only criteria.
		{
			HostName:                    "web-1",
			ServiceDescription:          "HTTP",
			DependentHostName:           "biz",
			DependentServiceDescription: "Flow",
			ExecutionFailureCriteria:    []string{"c"},
		},
	}
	bpDeps := map[domain.ServiceKey][]bprule.NodeID{
		{HostName: "web-1", Description: "SelfBP"}: {{HostName: "web-1"}},
		{HostName: "biz", Description: "Flow"}: {
			{HostName: "web-1", ServiceDesc: "HTTP"},
			{HostName: "bp-only-host"},
		},
	}

	g := New(hostsCfg, servicesCfg, hostDeps, svcDeps, bpDeps)

	// 1. Verify contiguous host indexing [0..numHosts) and compact host-only tables.
	if g.numHosts != 7 {
		t.Fatalf("numHosts = %d, want 7 (gw, web-1, web-2, db-master, orphan-host, db-replica, bp-only-host)", g.numHosts)
	}
	if len(g.parentsIdx) != g.numHosts || len(g.childrenIdx) != g.numHosts || len(g.hostReachGen) != g.numHosts {
		t.Fatalf("host-only tables not sized to numHosts=%d: parentsIdx=%d childrenIdx=%d hostReachGen=%d",
			g.numHosts, len(g.parentsIdx), len(g.childrenIdx), len(g.hostReachGen))
	}
	for i, id := range g.nodeIDs {
		if i < g.numHosts && id.ObjectType != domain.ObjectHost {
			t.Fatalf("nodeIDs[%d] = %+v expected ObjectHost before numHosts=%d", i, id, g.numHosts)
		}
		if i >= g.numHosts && id.ObjectType != domain.ObjectService {
			t.Fatalf("nodeIDs[%d] = %+v expected ObjectService at/after numHosts=%d", i, id, g.numHosts)
		}
	}

	// 2. Verify reconstructed Edges() matches exact expected edge set (all 5 kinds + overlaps).
	wantEdges := map[Edge]bool{
		{From: HostNode("gw"), To: HostNode("web-1"), Kind: domain.EdgeKindParent}:                                     true,
		{From: HostNode("gw"), To: HostNode("web-2"), Kind: domain.EdgeKindParent}:                                     true,
		{From: HostNode("gw"), To: HostNode("web-1"), Kind: domain.EdgeKindHostDependency}:                             true,
		{From: HostNode("db-master"), To: HostNode("db-replica"), Kind: domain.EdgeKindHostDependency}:                 true,
		{From: HostNode("web-1"), To: ServiceNode("web-1", "HTTP"), Kind: domain.EdgeKindHostService}:                  true,
		{From: HostNode("web-2"), To: ServiceNode("web-2", "HTTP"), Kind: domain.EdgeKindHostService}:                  true,
		{From: HostNode("orphan-host"), To: ServiceNode("orphan-host", "Disk"), Kind: domain.EdgeKindHostService}:      true,
		{From: HostNode("web-1"), To: ServiceNode("web-1", "SelfBP"), Kind: domain.EdgeKindBPRule}:                     true,
		{From: HostNode("bp-only-host"), To: ServiceNode("biz", "Flow"), Kind: domain.EdgeKindBPRule}:                  true,
		{From: ServiceNode("web-1", "HTTP"), To: ServiceNode("web-2", "HTTP"), Kind: domain.EdgeKindServiceDependency}: true,
		{From: ServiceNode("web-1", "HTTP"), To: ServiceNode("biz", "Flow"), Kind: domain.EdgeKindServiceDependency}:   true,
		{From: ServiceNode("web-1", "HTTP"), To: ServiceNode("biz", "Flow"), Kind: domain.EdgeKindBPRule}:              true,
	}
	gotEdges := g.Edges()
	if len(gotEdges) != len(wantEdges) {
		t.Fatalf("Edges() returned %d edges, want %d:\n got: %+v", len(gotEdges), len(wantEdges), gotEdges)
	}
	seenEdges := make(map[Edge]bool, len(gotEdges))
	for _, e := range gotEdges {
		if seenEdges[e] {
			t.Fatalf("duplicate edge in Edges(): %+v", e)
		}
		seenEdges[e] = true
		if !wantEdges[e] {
			t.Fatalf("unexpected edge in Edges(): %+v", e)
		}
	}

	// 3. Verify unconditional edges dominate overlapping inactive dependency edges,
	//    while pure conditional host/service deps respect period + criteria.
	hosts := map[string]*domain.HostStatus{
		"gw":           {Name: "gw", State: domain.HostDown},
		"web-1":        {Name: "web-1", State: domain.HostDown},
		"web-2":        {Name: "web-2", State: domain.HostUp},
		"db-master":    {Name: "db-master", State: domain.HostDown},
		"db-replica":   {Name: "db-replica", State: domain.HostDown},
		"orphan-host":  {Name: "orphan-host", State: domain.HostUp},
		"bp-only-host": {Name: "bp-only-host", State: domain.HostUp},
	}
	svcs := map[domain.ServiceKey]*domain.ServiceStatus{
		{HostName: "web-1", Description: "HTTP"}:   {HostName: "web-1", Description: "HTTP", State: domain.ServiceCritical},
		{HostName: "web-2", Description: "HTTP"}:   {HostName: "web-2", Description: "HTTP", State: domain.ServiceCritical},
		{HostName: "web-1", Description: "SelfBP"}: {HostName: "web-1", Description: "SelfBP", State: domain.ServiceCritical},
		{HostName: "biz", Description: "Flow"}:     {HostName: "biz", Description: "Flow", State: domain.ServiceCritical},
	}

	AnalyzeAt(g, hosts, svcs, periods, workTime)
	// gw -> web-1 has Parent + exec-only HostDep: web-1 must be UNREACHABLE + IsImpact of gw!
	if hosts["web-1"].State != domain.HostUnreachable || !hosts["web-1"].IsImpact || hosts["web-1"].IsProblem {
		t.Fatalf("parent edge overridden by exec-only hostdep: web-1=%+v", hosts["web-1"])
	}
	// db-master -> db-replica active during workhours via 2nd OR condition ("d").
	if !hosts["db-replica"].IsImpact || hosts["db-replica"].IsProblem {
		t.Fatalf("expected db-replica impacted during workhours, got %+v", hosts["db-replica"])
	}
	// web-1/HTTP -> web-2/HTTP active during workhours; web-1/HTTP -> biz/Flow active via BPRule despite exec-only SvcDep.
	if !svcs[domain.ServiceKey{HostName: "web-2", Description: "HTTP"}].IsImpact {
		t.Fatalf("expected web-2/HTTP impacted during workhours")
	}
	if !svcs[domain.ServiceKey{HostName: "biz", Description: "Flow"}].IsImpact {
		t.Fatalf("BPRule edge overridden by exec-only servicedep: biz/Flow=%+v", svcs[domain.ServiceKey{HostName: "biz", Description: "Flow"}])
	}

	// Outside workhours: pure conditional deps deactivate, while Parent + BPRule remain active.
	AnalyzeAt(g, hosts, svcs, periods, nightTime)
	if !hosts["db-replica"].IsProblem || hosts["db-replica"].IsImpact {
		t.Fatalf("expected db-replica independent root outside workhours, got %+v", hosts["db-replica"])
	}
	if !svcs[domain.ServiceKey{HostName: "web-2", Description: "HTTP"}].IsProblem || svcs[domain.ServiceKey{HostName: "web-2", Description: "HTTP"}].IsImpact {
		t.Fatalf("expected web-2/HTTP independent root outside workhours")
	}
	if !hosts["web-1"].IsImpact || !svcs[domain.ServiceKey{HostName: "biz", Description: "Flow"}].IsImpact {
		t.Fatalf("expected unconditional Parent and BPRule impacts to remain active outside workhours")
	}
}

func TestDependencyGraph_ScratchBuffersShrinkAfterPeak(t *testing.T) {
	// 5000 hosts in a chain + a 2-node cycle to exercise both worklists and Tarjan SCC slices.
	const nChain = 5000
	hostsCfg := make([]domain.Host, 0, nChain+2)
	hostsSt := make(map[string]*domain.HostStatus, nChain+2)
	for i := range nChain {
		name := fmt.Sprintf("h-%05d", i)
		var parents []string
		if i > 0 {
			parents = []string{fmt.Sprintf("h-%05d", i-1)}
		}
		hostsCfg = append(hostsCfg, domain.Host{Name: name, Parents: parents})
		hostsSt[name] = &domain.HostStatus{Name: name, State: domain.HostDown}
	}
	hostsCfg = append(hostsCfg,
		domain.Host{Name: "cyc-a", Parents: []string{"cyc-b"}},
		domain.Host{Name: "cyc-b", Parents: []string{"cyc-a"}},
	)
	hostsSt["cyc-a"] = &domain.HostStatus{Name: "cyc-a", State: domain.HostDown}
	hostsSt["cyc-b"] = &domain.HostStatus{Name: "cyc-b", State: domain.HostDown}

	g := New(hostsCfg, nil, nil, nil, nil)
	Analyze(g, hostsSt, nil)

	if cap(g.unhealthy) <= scratchShrinkThreshold {
		t.Fatalf("expected peak unhealthy cap > %d, got %d", scratchShrinkThreshold, cap(g.unhealthy))
	}
	if cap(g.inCycleCand) <= scratchShrinkThreshold {
		t.Fatalf("expected Tarjan inCycleCand cap > %d during cycle, got %d", scratchShrinkThreshold, cap(g.inCycleCand))
	}

	// Recover everything: all oversized scratch buffers & Tarjan arrays must shrink.
	for _, h := range hostsSt {
		h.State = domain.HostUp
	}
	Analyze(g, hostsSt, nil)

	if cap(g.unhealthy) > scratchShrinkThreshold || cap(g.queue) > scratchShrinkThreshold ||
		cap(g.impactedBuf) > scratchShrinkThreshold || cap(g.hostReachQueue) > scratchShrinkThreshold {
		t.Fatalf("scratch buffers did not shrink after recovery: unhealthy=%d queue=%d impacted=%d hostReach=%d",
			cap(g.unhealthy), cap(g.queue), cap(g.impactedBuf), cap(g.hostReachQueue))
	}
	if g.inCycleCand != nil || g.sccIndex != nil || g.sccLow != nil || g.sccOnStack != nil || g.sccID != nil {
		t.Fatalf("expected lazy Tarjan per-node slices to be released when no cycles remain")
	}

	// Subsequent small outage still computes accurately.
	hostsSt["h-00000"].State = domain.HostDown
	hostsSt["h-00001"].State = domain.HostDown
	Analyze(g, hostsSt, nil)
	if !hostsSt["h-00000"].IsProblem || !hostsSt["h-00001"].IsImpact || hostsSt["h-00001"].State != domain.HostUnreachable {
		t.Fatalf("post-shrink analysis incorrect: h0=%+v h1=%+v", hostsSt["h-00000"], hostsSt["h-00001"])
	}
}

func TestUpdateHostReachability_RespectsSoftStateDeps(t *testing.T) {
	t0 := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	g := New(
		[]domain.Host{
			{Name: "gw"},
			{Name: "child", Parents: []string{"gw"}},
		},
		nil, nil, nil, nil,
	)
	softFalse := false
	g.SetSoftStateDependencies(&softFalse)

	hosts := map[string]*domain.HostStatus{
		"gw":    {Name: "gw", State: domain.HostDown, StateType: domain.StateSoft, LastHardState: domain.HostUp},
		"child": {Name: "child", State: domain.HostDown, StateType: domain.StateHard, LastHardState: domain.HostDown},
	}

	// gw is only SOFT DOWN while softStateDeps=false: child MUST stay DOWN (not UNREACHABLE).
	AnalyzeAt(g, hosts, nil, nil, t0)
	if hosts["child"].State != domain.HostDown {
		t.Fatalf("expected child to stay DOWN when parent is SOFT DOWN and softStateDeps=false, got %s", hosts["child"].State)
	}

	// Once gw reaches HARD DOWN, child transitions to UNREACHABLE.
	hosts["gw"].StateType = domain.StateHard
	hosts["gw"].LastHardState = domain.HostDown
	AnalyzeAt(g, hosts, nil, nil, t0.Add(time.Minute))
	if hosts["child"].State != domain.HostUnreachable {
		t.Fatalf("expected child UNREACHABLE once parent reaches HARD DOWN, got %s", hosts["child"].State)
	}
}

func TestAnalyze_CapsImpactsAndPreservesExactBI(t *testing.T) {
	// 1 core router + 1200 child hosts; the highest-named leaf carries ImpactCritical.
	const numChildren = 1200
	hostsCfg := make([]domain.Host, 0, numChildren+1)
	hostsSt := make(map[string]*domain.HostStatus, numChildren+1)
	hostsCfg = append(hostsCfg, domain.Host{Name: "core-router", BusinessImpact: domain.ImpactLow})
	hostsSt["core-router"] = &domain.HostStatus{Name: "core-router", State: domain.HostDown, BusinessImpact: domain.ImpactLow}
	for i := range numChildren {
		name := fmt.Sprintf("leaf-%04d", i)
		bi := domain.ImpactMedium
		if i == numChildren-1 {
			bi = domain.ImpactCritical // lexicographically last, NOT in the top-512 smallest names!
		}
		hostsCfg = append(hostsCfg, domain.Host{Name: name, Parents: []string{"core-router"}, BusinessImpact: bi})
		hostsSt[name] = &domain.HostStatus{Name: name, State: domain.HostDown, BusinessImpact: bi}
	}

	g := New(hostsCfg, nil, nil, nil, nil)
	Analyze(g, hostsSt, nil)

	core := hostsSt["core-router"]
	if !core.IsProblem || core.IsImpact {
		t.Fatalf("expected core-router IsProblem=true, got %+v", core)
	}
	if len(core.Impacts) != MaxStoredImpacts {
		t.Fatalf("len(core.Impacts) = %d, want capped at %d", len(core.Impacts), MaxStoredImpacts)
	}
	if core.Impacts[0] != "leaf-0000" || core.Impacts[MaxStoredImpacts-1] != fmt.Sprintf("leaf-%04d", MaxStoredImpacts-1) {
		t.Fatalf("expected deterministic lexicographically smallest %d impacts, got [%s .. %s]",
			MaxStoredImpacts, core.Impacts[0], core.Impacts[MaxStoredImpacts-1])
	}
	if core.EffectiveBusinessImpact != domain.ImpactCritical {
		t.Fatalf("expected exact EffectiveBusinessImpact=Critical even from leaf beyond cap, got %d", core.EffectiveBusinessImpact)
	}
	// Every single child (even beyond the cap) must have IsImpact=true and State=UNREACHABLE.
	for i := range numChildren {
		c := hostsSt[fmt.Sprintf("leaf-%04d", i)]
		if !c.IsImpact || c.IsProblem || c.State != domain.HostUnreachable {
			t.Fatalf("child leaf-%04d impact/reachability wrong: %+v", i, c)
		}
	}
}

func TestAnalyzeAffected_EquivalentToFullAnalyzeAndLeafFastPath(t *testing.T) {
	// Rooted tree + cross-branch host/service deps + period-gated dep + cycle.
	periods := timeperiod.NewEvaluator([]domain.TimePeriod{
		{
			Name: "day",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Wednesday: {{StartMin: 9 * 60, EndMin: 17 * 60}},
			},
		},
	})
	workTime := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	nightTime := time.Date(2026, 7, 1, 22, 0, 0, 0, time.UTC)

	hostsCfg := []domain.Host{
		{Name: "core", BusinessImpact: domain.ImpactLow},
		{Name: "sw-a", Parents: []string{"core"}, BusinessImpact: domain.ImpactMedium},
		{Name: "sw-b", Parents: []string{"core"}, BusinessImpact: domain.ImpactMedium},
		{Name: "web-1", Parents: []string{"sw-a"}, BusinessImpact: domain.ImpactHigh},
		{Name: "web-2", Parents: []string{"sw-a", "sw-b"}, BusinessImpact: domain.ImpactCritical},
		{Name: "db-1", Parents: []string{"sw-b"}, BusinessImpact: domain.ImpactHigh},
	}
	svcsCfg := []domain.Service{
		{HostName: "web-1", Description: "HTTP", BusinessImpact: domain.ImpactHigh},
		{HostName: "web-1", Description: "SSH", BusinessImpact: domain.ImpactLow},
		{HostName: "web-2", Description: "HTTP", BusinessImpact: domain.ImpactCritical},
		{HostName: "db-1", Description: "PG", BusinessImpact: domain.ImpactCritical},
	}
	svcDeps := []domain.ServiceDependency{
		{
			HostName:                    "db-1",
			ServiceDescription:          "PG",
			DependentHostName:           "web-1",
			DependentServiceDescription: "HTTP",
			DependencyPeriod:            "day",
			NotificationFailureCriteria: []string{"c"},
		},
	}

	gInc := New(hostsCfg, svcsCfg, nil, svcDeps, nil)
	gFull := New(hostsCfg, svcsCfg, nil, svcDeps, nil)

	makeStates := func() (map[string]*domain.HostStatus, map[domain.ServiceKey]*domain.ServiceStatus) {
		hs := make(map[string]*domain.HostStatus, len(hostsCfg))
		for _, h := range hostsCfg {
			hs[h.Name] = &domain.HostStatus{
				Name: h.Name, State: domain.HostUp, StateType: domain.StateHard,
				LastHardState: domain.HostUp, BusinessImpact: h.BusinessImpact, EffectiveBusinessImpact: h.BusinessImpact,
			}
		}
		ss := make(map[domain.ServiceKey]*domain.ServiceStatus, len(svcsCfg))
		for _, s := range svcsCfg {
			k := s.Key()
			ss[k] = &domain.ServiceStatus{
				HostName: s.HostName, Description: s.Description, State: domain.ServiceOK, StateType: domain.StateHard,
				LastHardState: domain.ServiceOK, BusinessImpact: s.BusinessImpact, EffectiveBusinessImpact: s.BusinessImpact,
			}
		}
		return hs, ss
	}

	hInc, sInc := makeStates()
	hFull, sFull := makeStates()
	dirtyH := make(map[string]struct{})
	dirtyS := make(map[domain.ServiceKey]struct{})

	syncDirty := func() {
		clear(dirtyH)
		clear(dirtyS)
		for name, h := range hInc {
			if h.State.IsProblem() || h.IsProblem || h.IsImpact || len(h.SourceProblems) > 0 || len(h.Impacts) > 0 || h.EffectiveBusinessImpact != h.BusinessImpact {
				dirtyH[name] = struct{}{}
			}
		}
		for k, s := range sInc {
			if s.State.IsProblem() || s.IsProblem || s.IsImpact || len(s.SourceProblems) > 0 || len(s.Impacts) > 0 || s.EffectiveBusinessImpact != s.BusinessImpact {
				dirtyS[k] = struct{}{}
			}
		}
	}

	step := func(label string, now time.Time, chH []string, chS []domain.ServiceKey, mutate func(map[string]*domain.HostStatus, map[domain.ServiceKey]*domain.ServiceStatus)) {
		t.Helper()
		mutate(hInc, sInc)
		mutate(hFull, sFull)
		syncDirty()
		resInc := AnalyzeAffected(gInc, hInc, sInc, periods, now, chH, chS, dirtyH, dirtyS)
		resFull := AnalyzeAt(gFull, hFull, sFull, periods, now)
		syncDirty()
		if fmt.Sprint(resInc) != fmt.Sprint(resFull) {
			t.Fatalf("%s: AnalysisResult mismatch:\n inc:  %+v\n full: %+v", label, resInc, resFull)
		}
		for name, hi := range hInc {
			hf := hFull[name]
			if hi.State != hf.State || hi.LastHardState != hf.LastHardState || hi.IsProblem != hf.IsProblem ||
				hi.IsImpact != hf.IsImpact || hi.EffectiveBusinessImpact != hf.EffectiveBusinessImpact ||
				fmt.Sprint(hi.SourceProblems) != fmt.Sprint(hf.SourceProblems) || fmt.Sprint(hi.Impacts) != fmt.Sprint(hf.Impacts) {
				t.Fatalf("%s: host %s drift:\n inc:  %+v\n full: %+v", label, name, hi, hf)
			}
		}
		for k, si := range sInc {
			sf := sFull[k]
			if si.IsProblem != sf.IsProblem || si.IsImpact != sf.IsImpact ||
				si.EffectiveBusinessImpact != sf.EffectiveBusinessImpact ||
				fmt.Sprint(si.SourceProblems) != fmt.Sprint(sf.SourceProblems) || fmt.Sprint(si.Impacts) != fmt.Sprint(sf.Impacts) {
				t.Fatalf("%s: svc %s drift:\n inc:  %+v\n full: %+v", label, k, si, sf)
			}
		}
	}

	// Sequence of transitions covering leaf services, cascades, redundant parents, period boundary flips, and recoveries.
	step("leaf ssh critical", workTime, nil, []domain.ServiceKey{{HostName: "web-1", Description: "SSH"}}, func(_ map[string]*domain.HostStatus, ss map[domain.ServiceKey]*domain.ServiceStatus) {
		ss[domain.ServiceKey{HostName: "web-1", Description: "SSH"}].State = domain.ServiceCritical
	})
	step("db PG + web-1 HTTP critical during day", workTime, nil, []domain.ServiceKey{{HostName: "db-1", Description: "PG"}, {HostName: "web-1", Description: "HTTP"}}, func(_ map[string]*domain.HostStatus, ss map[domain.ServiceKey]*domain.ServiceStatus) {
		ss[domain.ServiceKey{HostName: "db-1", Description: "PG"}].State = domain.ServiceCritical
		ss[domain.ServiceKey{HostName: "web-1", Description: "HTTP"}].State = domain.ServiceCritical
	})
	step("minute flip to night deactivates PG->HTTP dep", nightTime, nil, nil, func(_ map[string]*domain.HostStatus, _ map[domain.ServiceKey]*domain.ServiceStatus) {})
	step("sw-a down + web-1/web-2 down", nightTime, []string{"sw-a", "web-1", "web-2"}, nil, func(hs map[string]*domain.HostStatus, _ map[domain.ServiceKey]*domain.ServiceStatus) {
		hs["sw-a"].State, hs["sw-a"].LastHardState = domain.HostDown, domain.HostDown
		hs["web-1"].State, hs["web-1"].LastHardState = domain.HostDown, domain.HostDown
		hs["web-2"].State, hs["web-2"].LastHardState = domain.HostDown, domain.HostDown
	})
	step("sw-b down makes web-2 UNREACHABLE", nightTime, []string{"sw-b"}, nil, func(hs map[string]*domain.HostStatus, _ map[domain.ServiceKey]*domain.ServiceStatus) {
		hs["sw-b"].State, hs["sw-b"].LastHardState = domain.HostDown, domain.HostDown
	})
	step("core down subsumes whole tree", nightTime, []string{"core"}, nil, func(hs map[string]*domain.HostStatus, _ map[domain.ServiceKey]*domain.ServiceStatus) {
		hs["core"].State, hs["core"].LastHardState = domain.HostDown, domain.HostDown
	})
	step("core recovers -> sw-a and sw-b promote", nightTime, []string{"core"}, nil, func(hs map[string]*domain.HostStatus, _ map[domain.ServiceKey]*domain.ServiceStatus) {
		hs["core"].State, hs["core"].LastHardState = domain.HostUp, domain.HostUp
	})
	step("sw-a recovers -> web-1 promotes and web-2 flips UNREACHABLE->DOWN", nightTime, []string{"sw-a"}, nil, func(hs map[string]*domain.HostStatus, _ map[domain.ServiceKey]*domain.ServiceStatus) {
		hs["sw-a"].State, hs["sw-a"].LastHardState = domain.HostUp, domain.HostUp
	})
	step("full recovery", nightTime, []string{"sw-b", "web-1", "web-2"}, []domain.ServiceKey{{HostName: "web-1", Description: "SSH"}, {HostName: "web-1", Description: "HTTP"}, {HostName: "db-1", Description: "PG"}}, func(hs map[string]*domain.HostStatus, ss map[domain.ServiceKey]*domain.ServiceStatus) {
		for _, h := range hs {
			h.State, h.LastHardState = domain.HostUp, domain.HostUp
		}
		for _, s := range ss {
			s.State, s.LastHardState = domain.ServiceOK, domain.ServiceOK
		}
	})
}
