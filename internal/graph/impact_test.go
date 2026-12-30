// SPDX-License-Identifier: AGPL-3.0-or-later

package graph

import (
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/timeperiod"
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
		wg.Add(1)
		go func() {
			defer wg.Done()
			hCopy := map[string]*domain.HostStatus{
				"master":     {Name: "master", State: domain.HostDown},
				"dep-period": {Name: "dep-period", State: domain.HostDown},
				"dep-crit":   {Name: "dep-crit", State: domain.HostUp},
			}
			AnalyzeAt(g, hCopy, nil, periods, workTime)
		}()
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

	// HARD host transitions DOWN -> UNREACHABLE with LastHardState and timestamps aligned.
	chHard := hosts["child-hard"]
	if chHard.State != domain.HostUnreachable || chHard.StateType != domain.StateHard || chHard.LastHardState != domain.HostUnreachable {
		t.Fatalf("HARD child invariants broken: state=%s type=%s lastHard=%s", chHard.State, chHard.StateType, chHard.LastHardState)
	}
	if chHard.LastStateChange == nil || !chHard.LastStateChange.Equal(t1) || chHard.LastHardStateChange == nil || !chHard.LastHardStateChange.Equal(t1) {
		t.Fatalf("HARD child timestamps not updated: lastChange=%v lastHardChange=%v", chHard.LastStateChange, chHard.LastHardStateChange)
	}

	// SOFT host transitions SOFT DOWN -> SOFT UNREACHABLE while preserving StateSoft, LastHardState=HostUp, and LastHardStateChange=t0.
	chSoft := hosts["child-soft"]
	if chSoft.State != domain.HostUnreachable || chSoft.StateType != domain.StateSoft || chSoft.LastHardState != domain.HostUp {
		t.Fatalf("SOFT child invariants broken: state=%s type=%s lastHard=%s", chSoft.State, chSoft.StateType, chSoft.LastHardState)
	}
	if chSoft.LastStateChange == nil || !chSoft.LastStateChange.Equal(t1) {
		t.Fatalf("SOFT child LastStateChange = %v, want %v", chSoft.LastStateChange, t1)
	}
	if chSoft.LastHardStateChange == nil || !chSoft.LastHardStateChange.Equal(t0) {
		t.Fatalf("SOFT child LastHardStateChange must remain %v, got %v", t0, chSoft.LastHardStateChange)
	}

	// Step 2: Parent recovers at t2 -> HARD child flips back UNREACHABLE -> DOWN and promotes to root problem.
	hosts["gw"].State = domain.HostUp
	hosts["gw"].LastHardState = domain.HostUp
	res2 := AnalyzeAt(g, hosts, nil, nil, t2)
	if chHard.State != domain.HostDown || chHard.LastHardState != domain.HostDown || !chHard.IsProblem || chHard.IsImpact {
		t.Fatalf("HARD child failed to promote back to DOWN root problem: %+v", chHard)
	}
	if chHard.LastHardStateChange == nil || !chHard.LastHardStateChange.Equal(t2) {
		t.Fatalf("HARD child LastHardStateChange = %v, want %v", chHard.LastHardStateChange, t2)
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
