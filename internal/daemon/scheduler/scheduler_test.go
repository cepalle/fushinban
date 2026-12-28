// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestScheduler_LeaseFSMBPRuleAndCommands(t *testing.T) {
	base := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	s := New(Options{Name: "sched-1", Realm: "All", Clock: clk, SuppressImpactAlerts: true})

	s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h1",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Hosts: []domain.Host{
				{Name: "gw-1", Alias: "gw-1", Address: "10.0.0.1", CheckCommand: "chk_ok", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, BusinessImpact: domain.ImpactHigh, Realm: "All"},
				{Name: "worker-1", Alias: "worker-1", Address: "10.0.0.2", Parents: []string{"gw-1"}, CheckCommand: "chk_ok", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, BusinessImpact: domain.ImpactCritical, Realm: "All"},
			},
			Services: []domain.Service{
				{HostName: "gw-1", Description: "Link", CheckCommand: "chk_ok", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, BusinessImpact: domain.ImpactHigh, Realm: "All"},
				{HostName: "gw-1", Description: "Checkout BP", BPRule: "gw-1,Link", MaxCheckAttempts: 1, NotificationsEnabled: true, BusinessImpact: domain.ImpactCritical, Realm: "All"},
			},
			Commands: []domain.Command{
				{Name: "chk_ok", CommandLine: "builtin://check_dummy 0 OK"},
			},
			Contacts: []domain.Contact{
				{Name: "oncall", HostNotificationsEnabled: true, ServiceNotificationsEnabled: true, HostNotificationCommands: []string{"notify"}, ServiceNotificationCommands: []string{"notify"}},
			},
		},
	})

	// Advance past startup spread so all checks are due.
	clk.Advance(5 * time.Second)
	checks := s.LeaseChecks("poller-1", 10)
	if len(checks) != 3 {
		t.Fatalf("expected 3 leased checks (2 hosts + 1 non-BP service), got %d", len(checks))
	}

	// Simulate gw-1 down, worker-1 down (becomes UNREACHABLE impact), Link critical (becomes impact), BP critical.
	var results []domain.CheckResult
	for _, c := range checks {
		results = append(results, domain.CheckResult{
			RequestID: c.ID, ObjectType: c.ObjectType, HostName: c.HostName, ServiceDesc: c.ServiceDesc,
			ExitCode: 2, Output: "CRITICAL", CheckTime: clk.Now(),
		})
	}
	s.SubmitResults(results)

	batch := s.FetchBroks(0, 100)
	if len(batch.Broks) == 0 {
		t.Fatal("expected emitted broks")
	}

	// Check ack command
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectHost, HostName: "gw-1",
		Author: "alice", Comment: "investigating", Notify: true,
	}); err != nil {
		t.Fatalf("ack command failed: %v", err)
	}
	// Check downtime command
	start := clk.Now()
	end := start.Add(time.Hour)
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdScheduleDowntime, ObjectType: domain.ObjectHost, HostName: "gw-1",
		Author: "alice", Comment: "maintenance", StartTime: &start, EndTime: &end,
	}); err != nil {
		t.Fatalf("downtime command failed: %v", err)
	}

	// Inspect internal statuses
	gw := s.hosts["gw-1"]
	if !gw.IsProblem || !gw.Acknowledged || !gw.InDowntime || gw.EffectiveBusinessImpact != domain.ImpactCritical {
		t.Fatalf("unexpected gw-1 status: %+v", gw)
	}
	w1 := s.hosts["worker-1"]
	if w1.State != domain.HostUnreachable || !w1.IsImpact {
		t.Fatalf("unexpected worker-1 status: %+v", w1)
	}
	bp := s.svcs[domain.ServiceKey{HostName: "gw-1", Description: "Checkout BP"}]
	if bp.State != domain.ServiceCritical || !bp.IsImpact {
		t.Fatalf("unexpected bp service status: %+v", bp)
	}
}

func TestScheduler_ColdStartRetentionHydration(t *testing.T) {
	ctx := context.Background()
	const tok = "ret-secret"
	now := time.Now().UTC().Truncate(time.Second)
	lastCheck := now.Add(-20 * time.Second)
	lastChange := now.Add(-5 * time.Minute)
	lastNotif := now.Add(-4 * time.Minute)

	st := memory.New()
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name:                 "web-01",
		State:                domain.HostDown,
		StateType:            domain.StateHard,
		Attempt:              3,
		LastCheck:            &lastCheck,
		LastStateChange:      &lastChange,
		LastHardState:        domain.HostDown,
		LastHardStateChange:  &lastChange,
		LastNotification:     &lastNotif,
		NotificationNumber:   2,
		ProblemStartedAt:     &lastChange,
		Flapping:             true,
		PercentStateChange:   32.5,
		StateHistory:         []int{0, 1, 0, 1, 1},
		Acknowledged:         true,
		InDowntime:           true,
		DowntimeDepth:        1,
		ActiveChecksEnabled:  true,
		NotificationsEnabled: false,
		Output:               "CRITICAL - host down persisted",
		LongOutput:           "packet loss 100%",
		Perfdata:             []domain.PerfMetric{{Label: "rta", Value: 0, UOM: "ms"}},
		PerfdataRaw:          "rta=0ms",
		UpdatedAt:            now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName:             "web-01",
		Description:          "HTTP",
		State:                domain.ServiceCritical,
		StateType:            domain.StateHard,
		Attempt:              2,
		LastCheck:            &lastCheck,
		LastStateChange:      &lastChange,
		LastHardState:        domain.ServiceCritical,
		LastHardStateChange:  &lastChange,
		NotificationNumber:   1,
		ProblemStartedAt:     &lastChange,
		Acknowledged:         true,
		InDowntime:           true,
		DowntimeDepth:        1,
		ActiveChecksEnabled:  true,
		NotificationsEnabled: true,
		Output:               "CRITICAL - HTTP 503 persisted",
		LongOutput:           "upstream refused",
		PerfdataRaw:          "time=3.1s",
		UpdatedAt:            now,
	})
	_ = st.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-hyd-1", ObjectType: domain.ObjectHost, HostName: "web-01",
		Author: "alice", Comment: "maintenance window",
		StartTime: now.Add(-10 * time.Minute), EndTime: now.Add(time.Hour),
		Active: true, CreatedAt: now.Add(-15 * time.Minute),
	})
	_ = st.UpsertAcknowledgement(ctx, domain.Acknowledgement{
		ID: "ack-hyd-1", ObjectType: domain.ObjectHost, HostName: "web-01",
		Author: "alice", Comment: "tracking incident",
		Sticky: true, Persistent: true, Active: true, CreatedAt: now.Add(-3 * time.Minute),
	})
	_ = st.UpsertComment(ctx, domain.Comment{
		ID: "cmt-hyd-1", ObjectType: domain.ObjectHost, HostName: "web-01",
		Author: "bob", Content: "replacing NIC", Persistent: true, CreatedAt: now.Add(-2 * time.Minute),
	})

	brk := broker.New(broker.Options{
		Name:   "broker-1",
		Token:  tok,
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	clk := clock.NewFake(now)
	sched := New(Options{
		Name:   "sched-spare",
		Realm:  "All",
		Token:  tok,
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	slice := &domain.RealmConfigSlice{
		Realm: "All",
		Hosts: []domain.Host{
			{
				Name: "web-01", Alias: "Web 01", Address: "10.0.0.1", CheckCommand: "chk",
				CheckInterval: time.Minute, MaxCheckAttempts: 3, ActiveChecksEnabled: true,
				NotificationsEnabled: true, BusinessImpact: domain.ImpactHigh, Realm: "All",
			},
		},
		Services: []domain.Service{
			{
				HostName: "web-01", Description: "HTTP", CheckCommand: "chk",
				CheckInterval: time.Minute, MaxCheckAttempts: 2, ActiveChecksEnabled: true,
				NotificationsEnabled: true, BusinessImpact: domain.ImpactCritical, Realm: "All",
			},
		},
		Commands: []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}},
	}

	sched.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h-hydrate",
		Active:     true,
		Slice:      slice,
		Peers:      rpc.PeerDirectory{BrokerURL: brkSrv.URL},
	})

	h := sched.hosts["web-01"]
	if h == nil {
		t.Fatal("expected hydrated web-01 host")
	}
	if h.State != domain.HostDown || h.StateType != domain.StateHard || h.Attempt != 3 ||
		h.LastHardState != domain.HostDown || h.NotificationNumber != 2 ||
		!h.Flapping || h.PercentStateChange != 32.5 || len(h.StateHistory) != 5 ||
		!h.Acknowledged || !h.InDowntime || h.DowntimeDepth != 1 ||
		!h.ActiveChecksEnabled || h.NotificationsEnabled ||
		h.Output != "CRITICAL - host down persisted" || h.LongOutput != "packet loss 100%" ||
		h.PerfdataRaw != "rta=0ms" || len(h.Perfdata) != 1 ||
		h.LastCheck == nil || h.LastStateChange == nil || h.LastHardStateChange == nil ||
		h.LastNotification == nil || h.ProblemStartedAt == nil {
		t.Fatalf("host retention fields not fully restored: %+v", h)
	}
	if !h.IsProblem || h.EffectiveBusinessImpact != domain.ImpactCritical {
		t.Fatalf("expected impact graph analyzed after hydration, got isProblem=%v effBI=%d", h.IsProblem, h.EffectiveBusinessImpact)
	}

	svc := sched.svcs[domain.ServiceKey{HostName: "web-01", Description: "HTTP"}]
	if svc == nil || svc.State != domain.ServiceCritical || svc.StateType != domain.StateHard ||
		svc.Attempt != 2 || !svc.Acknowledged || !svc.InDowntime || svc.DowntimeDepth != 1 ||
		svc.Output != "CRITICAL - HTTP 503 persisted" || svc.LongOutput != "upstream refused" || svc.PerfdataRaw != "time=3.1s" {
		t.Fatalf("service retention fields not restored: %+v", svc)
	}

	if _, ok := sched.downtimes["dt-hyd-1"]; !ok {
		t.Fatal("expected downtime dt-hyd-1 hydrated")
	}
	if _, ok := sched.acks["ack-hyd-1"]; !ok {
		t.Fatal("expected acknowledgement ack-hyd-1 hydrated")
	}
	if _, ok := sched.comments["cmt-hyd-1"]; !ok {
		t.Fatal("expected comment cmt-hyd-1 hydrated")
	}

	// Verify initial sync brok carries hydrated state.
	batch := sched.FetchBroks(0, 10)
	if len(batch.Broks) == 0 || batch.Broks[0].Type != domain.BrokInitialSync {
		t.Fatalf("expected initial_sync brok, got %+v", batch.Broks)
	}
	var syncPayload domain.InitialSyncPayload
	if err := json.Unmarshal(batch.Broks[0].Payload, &syncPayload); err != nil {
		t.Fatalf("unmarshal initial_sync: %v", err)
	}
	if len(syncPayload.Hosts) != 1 || syncPayload.Hosts[0].State != domain.HostDown || len(syncPayload.Downtimes) != 1 || len(syncPayload.Acknowledgements) != 1 || len(syncPayload.Comments) != 1 {
		t.Fatalf("unexpected initial_sync payload after hydration: %+v", syncPayload)
	}

	// Unavailable Broker must degrade gracefully and start fresh.
	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer deadSrv.Close()

	freshSched := New(Options{Name: "sched-fresh", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	freshSched.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h-fresh",
		Active:     true,
		Slice:      slice,
		Peers:      rpc.PeerDirectory{BrokerURL: deadSrv.URL},
	})
	if freshSched.hosts["web-01"].State != domain.HostPending {
		t.Fatalf("expected fresh PENDING host when broker fails, got %s", freshSched.hosts["web-01"].State)
	}
}

func TestScheduler_AllFourModulationsLive(t *testing.T) {
	// 2026-07-01 is Wednesday; 2026-07-05 is Sunday.
	wedWork := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	wedNight := time.Date(2026, 7, 1, 22, 0, 0, 0, time.UTC)
	sunMaint := time.Date(2026, 7, 5, 3, 0, 0, 0, time.UTC)

	clk := clock.NewFake(wedWork)
	s := New(Options{Name: "sched-mod", Realm: "All", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h-mod",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			TimePeriods: []domain.TimePeriod{
				{
					Name: "24x7",
					Weekdays: map[time.Weekday][]domain.TimeRange{
						time.Sunday:    {{StartMin: 0, EndMin: 1440}},
						time.Monday:    {{StartMin: 0, EndMin: 1440}},
						time.Tuesday:   {{StartMin: 0, EndMin: 1440}},
						time.Wednesday: {{StartMin: 0, EndMin: 1440}},
						time.Thursday:  {{StartMin: 0, EndMin: 1440}},
						time.Friday:    {{StartMin: 0, EndMin: 1440}},
						time.Saturday:  {{StartMin: 0, EndMin: 1440}},
					},
				},
				{
					Name: "workhours",
					Weekdays: map[time.Weekday][]domain.TimeRange{
						time.Wednesday: {{StartMin: 9 * 60, EndMin: 17 * 60}},
					},
				},
				{
					Name: "nonworkhours",
					Weekdays: map[time.Weekday][]domain.TimeRange{
						time.Wednesday: {{StartMin: 0, EndMin: 9 * 60}, {StartMin: 17 * 60, EndMin: 24 * 60}},
					},
				},
				{
					Name: "sunday-maint",
					Weekdays: map[time.Weekday][]domain.TimeRange{
						time.Sunday: {{StartMin: 2 * 60, EndMin: 4 * 60}},
					},
				},
			},
			Commands: []domain.Command{
				{Name: "chk_ok", CommandLine: "builtin://check_dummy 0 OK"},
				{Name: "chk_latency", CommandLine: "builtin://check_dummy 0 warn=$_SERVICEWARN_MS$ crit=$_SERVICECRIT_MS$"},
				{Name: "chk_light", CommandLine: "builtin://check_dummy 0 SUNDAY_LIGHT"},
			},
			CheckModulations: []domain.CheckModulation{
				{Name: "sunday-light-check", CheckCommand: "chk_light", CheckPeriod: "sunday-maint"},
			},
			ResultModulations: []domain.ResultModulation{
				{Name: "night-downgrade", ExitCodesMatch: []int{2}, ExitCodeModulation: 1, ModulationPeriod: "nonworkhours"},
			},
			BIModulations: []domain.BusinessImpactModulation{
				{Name: "peak-hours-critical", BusinessImpact: domain.ImpactCritical, ModulationPeriod: "workhours"},
			},
			MacroModulations: []domain.MacroModulation{
				{Name: "peak-thresholds", ModulationPeriod: "workhours", Macros: map[string]string{"_WARN_MS": "100", "_CRIT_MS": "250"}},
			},
			Hosts: []domain.Host{
				{Name: "web-01", Address: "10.0.0.1", CheckCommand: "chk_ok", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, BusinessImpact: domain.ImpactMedium, Realm: "All"},
				{Name: "payment-gw-01", Address: "10.0.0.2", CheckCommand: "chk_ok", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, BusinessImpact: domain.ImpactHigh, Realm: "All"},
			},
			Services: []domain.Service{
				{
					HostName: "web-01", Description: "HTTP Latency", CheckCommand: "chk_latency",
					CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true,
					BusinessImpact:    domain.ImpactMedium,
					CheckModulations:  []string{"sunday-light-check"},
					ResultModulations: []string{"night-downgrade"},
					BIModulations:     []string{"peak-hours-critical"},
					MacroModulations:  []string{"peak-thresholds"},
					CustomVars:        map[string]string{"_WARN_MS": "200", "_CRIT_MS": "500"},
					Realm:             "All",
				},
				{
					HostName: "payment-gw-01", Description: "Gateway Link", CheckCommand: "chk_ok",
					CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true,
					BusinessImpact: domain.ImpactHigh,
					Realm:          "All",
				},
			},
		},
	})

	forceAndLease := func(host, svc string) domain.CheckRequest {
		t.Helper()
		if err := s.ExecuteCommand(domain.ExternalCommand{
			Kind: domain.CmdForceCheck, ObjectType: domain.ObjectService, HostName: host, ServiceDesc: svc,
		}); err != nil {
			t.Fatalf("force check %s/%s: %v", host, svc, err)
		}
		leased := s.LeaseChecks("poller-1", 10)
		for _, c := range leased {
			if c.ObjectType == domain.ObjectService && c.HostName == host && c.ServiceDesc == svc {
				return c
			}
		}
		t.Fatalf("expected leased check for %s/%s", host, svc)
		return domain.CheckRequest{}
	}

	// 1. Workhours (Wed 11:00): MacroModulation overrides _WARN_MS/_CRIT_MS; BIModulation raises BI to 5.
	clk.Advance(5 * time.Second)
	req := forceAndLease("web-01", "HTTP Latency")
	if req.CommandLine != "builtin://check_dummy 0 warn=100 crit=250" {
		t.Fatalf("expected macro-modulated command during workhours, got %q", req.CommandLine)
	}
	// Base config CustomVars must remain untouched.
	svcKey := domain.ServiceKey{HostName: "web-01", Description: "HTTP Latency"}
	if s.svcCfg[svcKey].CustomVars["_WARN_MS"] != "200" {
		t.Fatalf("macro modulation mutated base svcCfg CustomVars: %+v", s.svcCfg[svcKey].CustomVars)
	}
	s.SubmitResults([]domain.CheckResult{{
		RequestID: req.ID, ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP Latency",
		ExitCode: 2, Output: "CRITICAL", CheckTime: clk.Now(),
	}})
	st := s.svcs[svcKey]
	if st.State != domain.ServiceCritical || st.BusinessImpact != domain.ImpactCritical {
		t.Fatalf("expected CRITICAL with BI=5 during workhours, got state=%s bi=%d", st.State, st.BusinessImpact)
	}
	mods := strings.Join(st.ActiveModulations, ",")
	if !strings.Contains(mods, "peak-thresholds") || !strings.Contains(mods, "peak-hours-critical") {
		t.Fatalf("expected merged ActiveModulations containing peak-thresholds and peak-hours-critical, got %v", st.ActiveModulations)
	}

	// 2. Non-workhours (Wed 22:00): MacroModulation & BIModulation inactive; ResultModulation downgrades CRIT->WARN.
	clk.Set(wedNight)
	reqNight := forceAndLease("web-01", "HTTP Latency")
	if reqNight.CommandLine != "builtin://check_dummy 0 warn=200 crit=500" {
		t.Fatalf("expected unmodulated macros during nonworkhours, got %q", reqNight.CommandLine)
	}
	s.SubmitResults([]domain.CheckResult{{
		RequestID: reqNight.ID, ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP Latency",
		ExitCode: 2, Output: "CRITICAL", CheckTime: clk.Now(),
	}})
	st = s.svcs[svcKey]
	if st.State != domain.ServiceWarning || st.BusinessImpact != domain.ImpactMedium {
		t.Fatalf("expected downgraded WARNING & BI=Medium during nonworkhours, got state=%s bi=%d", st.State, st.BusinessImpact)
	}
	if len(st.ActiveModulations) != 1 || st.ActiveModulations[0] != "night-downgrade" {
		t.Fatalf("expected ActiveModulations=[night-downgrade], got %v", st.ActiveModulations)
	}

	// Verify unmodulated service payment-gw-01/Gateway Link is NOT downgraded at night!
	reqPay := forceAndLease("payment-gw-01", "Gateway Link")
	s.SubmitResults([]domain.CheckResult{{
		RequestID: reqPay.ID, ObjectType: domain.ObjectService, HostName: "payment-gw-01", ServiceDesc: "Gateway Link",
		ExitCode: 2, Output: "CRITICAL - link down", CheckTime: clk.Now(),
	}})
	paySt := s.svcs[domain.ServiceKey{HostName: "payment-gw-01", Description: "Gateway Link"}]
	if paySt.State != domain.ServiceCritical || len(paySt.ActiveModulations) != 0 {
		t.Fatalf("expected unmodulated payment-gw-01/Gateway Link to remain CRITICAL with no active mods, got state=%s mods=%v", paySt.State, paySt.ActiveModulations)
	}

	// 3. Sunday maintenance (Sun 03:00): CheckModulation overrides check command to chk_light.
	clk.Set(sunMaint)
	reqSun := forceAndLease("web-01", "HTTP Latency")
	if reqSun.CommandLine != "builtin://check_dummy 0 SUNDAY_LIGHT" {
		t.Fatalf("expected check-modulated command during sunday-maint, got %q", reqSun.CommandLine)
	}
	s.SubmitResults([]domain.CheckResult{{
		RequestID: reqSun.ID, ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP Latency",
		ExitCode: 0, Output: "SUNDAY_LIGHT", CheckTime: clk.Now(),
	}})
	st = s.svcs[svcKey]
	if st.State != domain.ServiceOK || len(st.ActiveModulations) != 1 || st.ActiveModulations[0] != "sunday-light-check" {
		t.Fatalf("expected OK with ActiveModulations=[sunday-light-check], got state=%s mods=%v", st.State, st.ActiveModulations)
	}
}

func TestScheduler_EventHandlerQueueing(t *testing.T) {
	base := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	s := New(Options{Name: "sched-eh", Realm: "All", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h-eh",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Commands: []domain.Command{
				{Name: "chk_ok", CommandLine: "builtin://check_dummy 0 OK"},
				{Name: "remediate_svc", CommandLine: "builtin://remediate_log $HOSTNAME$ $SERVICEDESC$ $ARG1$ $ARG2$"},
			},
			Hosts: []domain.Host{
				{Name: "web-01", Address: "10.0.0.1", CheckCommand: "chk_ok", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, Realm: "All"},
			},
			Services: []domain.Service{
				{
					HostName: "web-01", Description: "HTTP", CheckCommand: "chk_ok",
					CheckInterval: time.Minute, MaxCheckAttempts: 2, ActiveChecksEnabled: true,
					EventHandler: "remediate_svc!$SERVICESTATE$!$SERVICESTATETYPE$", EventHandlerEnabled: true,
					Realm: "All",
				},
			},
		},
	})

	svcKey := domain.ServiceKey{HostName: "web-01", Description: "HTTP"}
	if !s.svcs[svcKey].EventHandlerEnabled || s.svcs[svcKey].EventHandler == "" {
		t.Fatalf("expected EventHandler fields populated on ServiceStatus: %+v", s.svcs[svcKey])
	}

	submit := func(code int, out string) {
		clk.Advance(time.Minute)
		s.SubmitResults([]domain.CheckResult{{
			ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP",
			ExitCode: code, Output: out, CheckTime: clk.Now(),
		}})
	}

	// PENDING -> OK: no event handler.
	submit(0, "OK")
	if acts := s.LeaseActions("react-1", 10); len(acts) != 0 {
		t.Fatalf("expected no actions on PENDING->OK, got %+v", acts)
	}

	// OK -> CRITICAL SOFT 1/2: queues event handler.
	submit(2, "502 Bad Gateway")
	acts := s.LeaseActions("react-1", 10)
	if len(acts) != 1 || acts[0].Kind != "event_handler" || acts[0].NotificationType != "EVENT_HANDLER" ||
		acts[0].CommandName != "remediate_svc" || acts[0].CommandLine != "builtin://remediate_log web-01 HTTP CRITICAL SOFT" {
		t.Fatalf("unexpected SOFT event handler action: %+v", acts)
	}

	// SOFT 1/2 -> HARD 2/2: queues event handler.
	submit(2, "502 Bad Gateway")
	acts = s.LeaseActions("react-1", 10)
	if len(acts) != 1 || acts[0].Kind != "event_handler" || acts[0].CommandLine != "builtin://remediate_log web-01 HTTP CRITICAL HARD" {
		t.Fatalf("unexpected HARD event handler action: %+v", acts)
	}

	// Steady HARD CRITICAL -> HARD CRITICAL: no duplicate event handler.
	submit(2, "502 Bad Gateway")
	if acts := s.LeaseActions("react-1", 10); len(acts) != 0 {
		t.Fatalf("expected no event handler on steady HARD CRITICAL, got %+v", acts)
	}

	// HARD CRITICAL -> HARD OK recovery: queues recovery event handler.
	submit(0, "200 OK")
	acts = s.LeaseActions("react-1", 10)
	if len(acts) != 1 || acts[0].Kind != "event_handler" || acts[0].CommandLine != "builtin://remediate_log web-01 HTTP OK HARD" {
		t.Fatalf("unexpected HARD recovery event handler action: %+v", acts)
	}

	// SubmitActionResults emits BrokNotification for the event handler.
	s.SubmitActionResults([]domain.NotificationResult{{
		RequestID: acts[0].ID, Kind: "event_handler", ObjectType: domain.ObjectService,
		HostName: "web-01", ServiceDesc: "HTTP", NotificationType: "EVENT_HANDLER",
		State: "OK", CommandName: "remediate_svc", Output: "remediated web-01/HTTP (OK)", Success: true, SentAt: clk.Now(),
	}})
	broks := s.FetchBroks(0, 500)
	var sawEHBrok bool
	for _, b := range broks.Broks {
		if b.Type == domain.BrokNotification && strings.Contains(string(b.Payload), "EVENT_HANDLER") {
			sawEHBrok = true
		}
	}
	if !sawEHBrok {
		t.Fatal("expected BrokNotification for EVENT_HANDLER action result")
	}
}

func TestScheduler_FetchBroksResetAfterRestartAndStandbyRepromotion(t *testing.T) {
	ctx := context.Background()
	const tok = "repro-secret"
	now := time.Now().UTC().Truncate(time.Second)

	// 1. Fresh scheduler before ApplyConfig: cursor ahead of brokSeq=0 returns Reset=true, LastSeq=0.
	fresh := New(Options{Name: "sched-fresh", Clock: clock.NewFake(now), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	emptyReset := fresh.FetchBroks(500, 100)
	if !emptyReset.Reset || emptyReset.LastSeq != 0 || len(emptyReset.Broks) != 0 {
		t.Fatalf("expected empty Reset=true LastSeq=0 before config, got %+v", emptyReset)
	}

	// 2. After ApplyConfig (brokSeq=1), stale broker cursor after=500 triggers Reset=true + fresh initial_sync.
	st := memory.New()
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-01", State: domain.HostDown, StateType: domain.StateHard,
		Output: "DOWN-1", Acknowledged: false, ActiveChecksEnabled: true, NotificationsEnabled: true, UpdatedAt: now,
	})
	brk := broker.New(broker.Options{Name: "broker-1", Token: tok, Store: st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	sched := New(Options{Name: "sched-spare", Token: tok, Clock: clock.NewFake(now), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	slice := &domain.RealmConfigSlice{
		Realm:    "All",
		Hosts:    []domain.Host{{Name: "web-01", Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, Realm: "All"}},
		Commands: []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}},
	}
	sched.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h1", Active: true, Slice: slice, Peers: rpc.PeerDirectory{BrokerURL: brkSrv.URL},
	})

	aheadReset := sched.FetchBroks(500, 100)
	if !aheadReset.Reset || len(aheadReset.Broks) != 1 || aheadReset.Broks[0].Type != domain.BrokInitialSync || aheadReset.LastSeq != aheadReset.Broks[0].Seq {
		t.Fatalf("expected Reset=true with fresh initial_sync when after > brokSeq, got %+v", aheadReset)
	}
	if sched.hosts["web-01"].Acknowledged {
		t.Fatalf("expected web-01 initially unacknowledged")
	}

	// 3. Demote spare to standby (Active=false), update DB while primary owns it, then re-promote spare (Active=true).
	sched.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "h1", Active: false})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-01", State: domain.HostDown, StateType: domain.StateHard,
		Output: "DOWN-2", Acknowledged: true, ActiveChecksEnabled: true, NotificationsEnabled: true, UpdatedAt: now.Add(time.Minute),
	})
	_ = st.UpsertAcknowledgement(ctx, domain.Acknowledgement{
		ID: "ack-repro-1", ObjectType: domain.ObjectHost, HostName: "web-01",
		Author: "admin", Comment: "repromoted-ack", Sticky: true, Persistent: true, Active: true, CreatedAt: now.Add(time.Minute),
	})

	sched.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h1", Active: true, Slice: slice, Peers: rpc.PeerDirectory{BrokerURL: brkSrv.URL},
	})
	if !sched.hosts["web-01"].Acknowledged || sched.hosts["web-01"].Output != "DOWN-2" {
		t.Fatalf("expected standby->active re-promotion to re-hydrate updated retention, got %+v", sched.hosts["web-01"])
	}
	if _, ok := sched.acks["ack-repro-1"]; !ok {
		t.Fatalf("expected ack-repro-1 hydrated on re-promotion")
	}
}
