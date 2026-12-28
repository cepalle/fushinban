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
	s, err := New(Options{Name: "sched-1", Realm: "All", Clock: clk, SuppressImpactAlerts: true})
	if err != nil {
		t.Fatalf("New scheduler: %v", err)
	}

	if err := s.ApplyConfig(rpc.PushConfigRequest{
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
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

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

	brk, err := broker.New(broker.Options{
		Name:   "broker-1",
		Token:  tok,
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	clk := clock.NewFake(now)
	sched, err := New(Options{
		Name:   "sched-spare",
		Realm:  "All",
		Token:  tok,
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}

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

	if err := sched.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h-hydrate",
		Active:     true,
		Slice:      slice,
		Peers:      rpc.PeerDirectory{BrokerURL: brkSrv.URL},
	}); err != nil {
		t.Fatalf("ApplyConfig hydrate: %v", err)
	}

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

	// Unavailable Broker must FAIL CLOSED (return ErrHydrationFailed / HTTP 503) rather than
	// wiping PostgreSQL state to PENDING.
	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer deadSrv.Close()

	freshSched, err := New(Options{Name: "sched-fresh", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New freshSched: %v", err)
	}
	if err := freshSched.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h-fresh",
		Active:     true,
		Slice:      slice,
		Peers:      rpc.PeerDirectory{BrokerURL: deadSrv.URL},
	}); err == nil {
		t.Fatal("expected ApplyConfig to fail closed when all configured brokers fail retention hydration")
	}
	if len(freshSched.hosts) != 0 {
		t.Fatalf("expected failed hydration not to populate PENDING hosts, got %d", len(freshSched.hosts))
	}
}

func TestScheduler_AllFourModulationsLive(t *testing.T) {
	// 2026-07-01 is Wednesday; 2026-07-05 is Sunday.
	wedWork := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	wedNight := time.Date(2026, 7, 1, 22, 0, 0, 0, time.UTC)
	sunMaint := time.Date(2026, 7, 5, 3, 0, 0, 0, time.UTC)

	clk := clock.NewFake(wedWork)
	s, err := New(Options{Name: "sched-mod", Realm: "All", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New sched-mod: %v", err)
	}

	if err := s.ApplyConfig(rpc.PushConfigRequest{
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
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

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
	s, err := New(Options{Name: "sched-eh", Realm: "All", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New sched-eh: %v", err)
	}

	if err := s.ApplyConfig(rpc.PushConfigRequest{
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
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	svcKey := domain.ServiceKey{HostName: "web-01", Description: "HTTP"}
	if !s.svcs[svcKey].EventHandlerEnabled || s.svcs[svcKey].EventHandler == "" {
		t.Fatalf("expected EventHandler fields populated on ServiceStatus: %+v", s.svcs[svcKey])
	}

	submit := func(code int, out string) {
		t.Helper()
		clk.Advance(time.Minute)
		if err := s.ExecuteCommand(domain.ExternalCommand{
			Kind: domain.CmdForceCheck, ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP",
		}); err != nil {
			t.Fatalf("force check: %v", err)
		}
		var reqID string
		for _, c := range s.LeaseChecks("poller-1", 10) {
			if c.ObjectType == domain.ObjectService && c.HostName == "web-01" && c.ServiceDesc == "HTTP" {
				reqID = c.ID
				break
			}
		}
		if reqID == "" {
			t.Fatal("failed to lease web-01/HTTP check")
		}
		s.SubmitResults([]domain.CheckResult{{
			RequestID: reqID, ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP",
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
	cursor := s.FetchBroks(0, 10).LastSeq
	s.SubmitActionResults([]domain.NotificationResult{{
		RequestID: acts[0].ID, Kind: "event_handler", ObjectType: domain.ObjectService,
		HostName: "web-01", ServiceDesc: "HTTP", NotificationType: "EVENT_HANDLER",
		State: "OK", CommandName: "remediate_svc", Output: "remediated web-01/HTTP (OK)", Success: true, SentAt: clk.Now(),
	}})
	broks := s.FetchBroks(cursor, 500)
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
	fresh, err := New(Options{Name: "sched-fresh", Clock: clock.NewFake(now), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New fresh: %v", err)
	}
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
	brk, err := broker.New(broker.Options{Name: "broker-1", Token: tok, Store: st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	sched, err := New(Options{Name: "sched-spare", Token: tok, Clock: clock.NewFake(now), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New sched-spare: %v", err)
	}
	slice := &domain.RealmConfigSlice{
		Realm:    "All",
		Hosts:    []domain.Host{{Name: "web-01", Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, Realm: "All"}},
		Commands: []domain.Command{{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"}},
	}
	if err := sched.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h1", Active: true, Slice: slice, Peers: rpc.PeerDirectory{BrokerURL: brkSrv.URL},
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	aheadReset := sched.FetchBroks(500, 100)
	if !aheadReset.Reset || len(aheadReset.Broks) != 1 || aheadReset.Broks[0].Type != domain.BrokInitialSync || aheadReset.LastSeq != aheadReset.Broks[0].Seq {
		t.Fatalf("expected Reset=true with fresh initial_sync when after > brokSeq, got %+v", aheadReset)
	}
	if sched.hosts["web-01"].Acknowledged {
		t.Fatalf("expected web-01 initially unacknowledged")
	}

	// 3. Demote spare to standby (Active=false), update DB while primary owns it, then re-promote spare (Active=true).
	if err := sched.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "h1", Active: false}); err != nil {
		t.Fatalf("ApplyConfig demote: %v", err)
	}
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-01", State: domain.HostDown, StateType: domain.StateHard,
		Output: "DOWN-2", Acknowledged: true, ActiveChecksEnabled: true, NotificationsEnabled: true, UpdatedAt: now.Add(time.Minute),
	})
	_ = st.UpsertAcknowledgement(ctx, domain.Acknowledgement{
		ID: "ack-repro-1", ObjectType: domain.ObjectHost, HostName: "web-01",
		Author: "admin", Comment: "repromoted-ack", Sticky: true, Persistent: true, Active: true, CreatedAt: now.Add(time.Minute),
	})

	if err := sched.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h1", Active: true, Slice: slice, Peers: rpc.PeerDirectory{BrokerURL: brkSrv.URL},
	}); err != nil {
		t.Fatalf("ApplyConfig repromote: %v", err)
	}
	if !sched.hosts["web-01"].Acknowledged || sched.hosts["web-01"].Output != "DOWN-2" {
		t.Fatalf("expected standby->active re-promotion to re-hydrate updated retention, got %+v", sched.hosts["web-01"])
	}
	if _, ok := sched.acks["ack-repro-1"]; !ok {
		t.Fatalf("expected ack-repro-1 hydrated on re-promotion")
	}
}

func TestScheduler_TriggersAndExtInfo(t *testing.T) {
	base := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	s, err := New(Options{Name: "sched-trig", Realm: "All", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New sched-trig: %v", err)
	}

	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h-trig",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Commands: []domain.Command{
				{Name: "chk_ok", CommandLine: "builtin://check_dummy 0 OK"},
			},
			Triggers: []domain.Trigger{
				{Name: "elevate-warn", Condition: `state == OK && metric("http_ms") > 150`, Action: "set_exit_code", Value: "1", Enabled: true},
				{Name: "annotate-out", Condition: `exit_code >= 1 && metric("http_ms") > 150`, Action: "set_output", Value: "$OUTPUT$ [high-latency]", Enabled: true},
				{Name: "tag-metric", Condition: `metric("http_ms") > 150`, Action: "add_metric", Target: "latency_alert", Value: "1", Enabled: true},
				{Name: "raise-bi", Condition: `metric("http_ms") > 150`, Action: "set_business_impact", Value: "5", Enabled: true},
				{Name: "host-annotate", Condition: `exit_code == 2`, Action: "set_output", Value: "$OUTPUT$ [host-trigger]", Enabled: true},
			},
			Hosts: []domain.Host{
				{
					Name: "web-01", Address: "10.0.0.1", CheckCommand: "chk_ok",
					CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true,
					BusinessImpact: domain.ImpactMedium, Realm: "All",
					Triggers:     []string{"host-annotate"},
					Notes:        "Frontend web node",
					NotesURL:     "https://docs.local/web-01",
					ActionURL:    "https://metrics.local/web-01",
					IconImage:    "server.svg",
					IconImageAlt: "Web Server",
					Coords2D:     "100,200",
				},
			},
			Services: []domain.Service{
				{
					HostName: "web-01", Description: "HTTP Latency", CheckCommand: "chk_ok",
					CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true,
					BusinessImpact: domain.ImpactLow, Realm: "All",
					Triggers:     []string{"elevate-warn", "annotate-out", "tag-metric", "raise-bi"},
					Notes:        "HTTP latency probe",
					NotesURL:     "https://docs.local/http",
					ActionURL:    "https://metrics.local/http",
					IconImage:    "http.svg",
					IconImageAlt: "HTTP",
					Coords2D:     "120,240",
				},
			},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	// Verify ExtInfo fields copied onto HostStatus and ServiceStatus.
	hSt := s.hosts["web-01"]
	if hSt.Notes != "Frontend web node" || hSt.NotesURL != "https://docs.local/web-01" ||
		hSt.ActionURL != "https://metrics.local/web-01" || hSt.IconImage != "server.svg" ||
		hSt.IconImageAlt != "Web Server" || hSt.Coords2D != "100,200" {
		t.Fatalf("host ExtInfo fields not populated: %+v", hSt)
	}
	svcKey := domain.ServiceKey{HostName: "web-01", Description: "HTTP Latency"}
	sSt := s.svcs[svcKey]
	if sSt.Notes != "HTTP latency probe" || sSt.NotesURL != "https://docs.local/http" ||
		sSt.ActionURL != "https://metrics.local/http" || sSt.IconImage != "http.svg" ||
		sSt.IconImageAlt != "HTTP" || sSt.Coords2D != "120,240" {
		t.Fatalf("service ExtInfo fields not populated: %+v", sSt)
	}

	// Submit service check with ExitCode=0 and http_ms=220 -> triggers must elevate to WARNING,
	// annotate output, append latency_alert=1 metric, and raise BusinessImpact to 5.
	clk.Advance(5 * time.Second)
	leased := s.LeaseChecks("poller-1", 10)
	var svcReqID, hostReqID string
	for _, c := range leased {
		if c.ObjectType == domain.ObjectService && c.ServiceDesc == "HTTP Latency" {
			svcReqID = c.ID
		} else if c.ObjectType == domain.ObjectHost && c.HostName == "web-01" {
			hostReqID = c.ID
		}
	}
	if svcReqID == "" || hostReqID == "" {
		t.Fatalf("expected leased host & service checks, got %+v", leased)
	}
	s.SubmitResults([]domain.CheckResult{
		{
			RequestID:   svcReqID,
			ObjectType:  domain.ObjectService,
			HostName:    "web-01",
			ServiceDesc: "HTTP Latency",
			ExitCode:    0,
			Output:      "OK - 220ms",
			Perfdata:    []domain.PerfMetric{{Label: "http_ms", Value: 220, UOM: "ms"}},
			CheckTime:   clk.Now(),
		},
		{
			RequestID:  hostReqID,
			ObjectType: domain.ObjectHost,
			HostName:   "web-01",
			ExitCode:   2,
			Output:     "CRITICAL - ping failed",
			CheckTime:  clk.Now(),
		},
	})

	sSt = s.svcs[svcKey]
	if sSt.State != domain.ServiceWarning {
		t.Fatalf("expected trigger to elevate service to WARNING, got %s", sSt.State)
	}
	if sSt.Output != "OK - 220ms [high-latency]" {
		t.Fatalf("expected annotated output, got %q", sSt.Output)
	}
	if sSt.BusinessImpact != domain.ImpactCritical {
		t.Fatalf("expected trigger to raise BusinessImpact to 5, got %d", sSt.BusinessImpact)
	}
	var foundAdded bool
	for _, m := range sSt.Perfdata {
		if m.Label == "latency_alert" && m.Value == 1 {
			foundAdded = true
		}
	}
	if !foundAdded {
		t.Fatalf("expected added perfdata metric latency_alert=1, got %+v", sSt.Perfdata)
	}

	if s.hosts["web-01"].Output != "CRITICAL - ping failed [host-trigger]" {
		t.Fatalf("expected host trigger annotated output, got %q", s.hosts["web-01"].Output)
	}
}

func TestScheduler_NotificationWaysRouting(t *testing.T) {
	// 2026-07-01 is Wednesday.
	wedWork := time.Date(2026, 7, 1, 11, 0, 0, 0, time.UTC)
	wedNight := time.Date(2026, 7, 1, 22, 0, 0, 0, time.UTC)

	clk := clock.NewFake(wedWork)
	s, err := New(Options{Name: "sched-nw", Realm: "All", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New sched-nw: %v", err)
	}

	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h-nw",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			TimePeriods: []domain.TimePeriod{
				{
					Name: "24x7",
					Weekdays: map[time.Weekday][]domain.TimeRange{
						time.Wednesday: {{StartMin: 0, EndMin: 1440}},
					},
				},
				{
					Name: "workhours",
					Weekdays: map[time.Weekday][]domain.TimeRange{
						time.Wednesday: {{StartMin: 9 * 60, EndMin: 18 * 60}},
					},
				},
			},
			Commands: []domain.Command{
				{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"},
				{Name: "notify-email", CommandLine: "builtin://notify_log email $CONTACTNAME$"},
				{Name: "notify-pager", CommandLine: "builtin://notify_log pager $CONTACTNAME$"},
				{Name: "notify-direct", CommandLine: "builtin://notify_log direct $CONTACTNAME$"},
			},
			NotificationWays: []domain.NotificationWay{
				{
					Name:                        "email-workhours",
					HostNotificationPeriod:      "workhours",
					ServiceNotificationPeriod:   "workhours",
					HostNotificationOptions:     []string{"d", "u", "r"},
					ServiceNotificationOptions:  []string{"w", "c", "u", "r"},
					HostNotificationCommands:    []string{"notify-email"},
					ServiceNotificationCommands: []string{"notify-email"},
					MinBusinessImpact:           domain.ImpactLow,
				},
				{
					Name:                        "pager-critical-24x7",
					HostNotificationPeriod:      "24x7",
					ServiceNotificationPeriod:   "24x7",
					HostNotificationOptions:     []string{"d", "r"},
					ServiceNotificationOptions:  []string{"c", "r"},
					HostNotificationCommands:    []string{"notify-pager"},
					ServiceNotificationCommands: []string{"notify-pager"},
					MinBusinessImpact:           domain.ImpactHigh,
				},
			},
			Contacts: []domain.Contact{
				{
					Name:                        "oncall-sre",
					Email:                       "sre@local",
					HostNotificationsEnabled:    true,
					ServiceNotificationsEnabled: true,
					NotificationWays:            []string{"email-workhours", "pager-critical-24x7"},
				},
				{
					Name:                        "fallback-ops",
					Email:                       "ops@local",
					HostNotificationsEnabled:    true,
					ServiceNotificationsEnabled: true,
					HostNotificationCommands:    []string{"notify-direct"},
					ServiceNotificationCommands: []string{"notify-direct"},
				},
			},
			Hosts: []domain.Host{
				{
					Name: "web-01", Address: "10.0.0.1", CheckCommand: "chk",
					CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true,
					NotificationsEnabled: true, NotificationPeriod: "24x7", NotificationOptions: []string{"d", "u", "r"},
					Contacts: []string{"oncall-sre"}, BusinessImpact: domain.ImpactCritical, Realm: "All",
				},
			},
			Services: []domain.Service{
				{
					HostName: "web-01", Description: "LowBI", CheckCommand: "chk",
					CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true,
					NotificationsEnabled: true, NotificationPeriod: "24x7", NotificationOptions: []string{"w", "c", "u", "r"},
					Contacts: []string{"oncall-sre", "fallback-ops"}, BusinessImpact: domain.ImpactMedium, Realm: "All",
				},
				{
					HostName: "web-01", Description: "HighBI", CheckCommand: "chk",
					CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true,
					NotificationsEnabled: true, NotificationPeriod: "24x7", NotificationOptions: []string{"w", "c", "u", "r"},
					Contacts: []string{"oncall-sre"}, BusinessImpact: domain.ImpactHigh, Realm: "All",
				},
			},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	// 1. Workhours, LowBI WARNING (BI=2): oncall-sre matches email-workhours ONLY; fallback-ops uses direct command.
	s.SubmitResults([]domain.CheckResult{{
		ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "LowBI",
		ExitCode: 1, Output: "WARN", CheckTime: clk.Now(), Passive: true,
	}})
	acts := s.LeaseActions("react-1", 10)
	if len(acts) != 2 {
		t.Fatalf("expected 2 notifications (email-workhours + fallback-direct), got %+v", acts)
	}
	gotByContact := map[string][]string{}
	for _, a := range acts {
		gotByContact[a.ContactName] = append(gotByContact[a.ContactName], a.CommandName)
	}
	if strings.Join(gotByContact["oncall-sre"], ",") != "notify-email" ||
		strings.Join(gotByContact["fallback-ops"], ",") != "notify-direct" {
		t.Fatalf("unexpected workhours notification commands: %+v", gotByContact)
	}

	// 2. Non-workhours, HighBI WARNING (BI=4): pager-critical-24x7 only allows c,r (not w) -> NO notification!
	clk.Set(wedNight)
	s.SubmitResults([]domain.CheckResult{{
		ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HighBI",
		ExitCode: 1, Output: "WARN at night", CheckTime: clk.Now(), Passive: true,
	}})
	if acts := s.LeaseActions("react-1", 10); len(acts) != 0 {
		t.Fatalf("expected 0 notifications for WARNING at night, got %+v", acts)
	}

	// 3. Non-workhours, HighBI CRITICAL (BI=4): pager-critical-24x7 matches -> notify-pager!
	clk.Advance(time.Minute)
	s.SubmitResults([]domain.CheckResult{{
		ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HighBI",
		ExitCode: 2, Output: "CRIT at night", CheckTime: clk.Now(), Passive: true,
	}})
	acts = s.LeaseActions("react-1", 10)
	if len(acts) != 1 || acts[0].ContactName != "oncall-sre" || acts[0].CommandName != "notify-pager" {
		t.Fatalf("expected notify-pager for CRITICAL HighBI at night, got %+v", acts)
	}
}

func TestScheduler_ContactDowntimeSuppressionAndHydration(t *testing.T) {
	ctx := context.Background()
	const tok = "cdt-secret"
	now := time.Now().UTC().Truncate(time.Second)
	clk := clock.NewFake(now)
	s, err := New(Options{Name: "sched-cdt", Realm: "All", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New sched-cdt: %v", err)
	}

	slice := &domain.RealmConfigSlice{
		Realm: "All",
		Commands: []domain.Command{
			{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"},
			{Name: "notify", CommandLine: "builtin://notify_log $CONTACTNAME$"},
		},
		Contacts: []domain.Contact{
			{Name: "alice", HostNotificationsEnabled: true, ServiceNotificationsEnabled: true, HostNotificationCommands: []string{"notify"}, ServiceNotificationCommands: []string{"notify"}},
			{Name: "bob", HostNotificationsEnabled: true, ServiceNotificationsEnabled: true, HostNotificationCommands: []string{"notify"}, ServiceNotificationCommands: []string{"notify"}},
		},
		Hosts: []domain.Host{
			{Name: "app-01", Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"alice", "bob"}, Realm: "All"},
		},
		Services: []domain.Service{
			{HostName: "app-01", Description: "API", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"alice", "bob"}, Realm: "All"},
			{HostName: "app-01", Description: "DB", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"alice", "bob"}, Realm: "All"},
		},
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "h-cdt", Active: true, Slice: slice}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
	cursor := s.FetchBroks(0, 10).LastSeq

	// Schedule active contact downtime for alice.
	dtStart := now.Add(-time.Minute)
	dtEnd := now.Add(time.Hour)
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdScheduleContactDowntime, ContactName: "alice",
		Author: "admin", Comment: "vacation", TargetID: "cdt-1",
		StartTime: &dtStart, EndTime: &dtEnd,
	}); err != nil {
		t.Fatalf("schedule contact downtime: %v", err)
	}

	// Trigger API CRITICAL -> alice suppressed, bob notified!
	s.SubmitResults([]domain.CheckResult{{
		ObjectType: domain.ObjectService, HostName: "app-01", ServiceDesc: "API",
		ExitCode: 2, Output: "CRIT", CheckTime: clk.Now(), Passive: true,
	}})
	acts := s.LeaseActions("react-1", 10)
	if len(acts) != 1 || acts[0].ContactName != "bob" {
		t.Fatalf("expected only bob notified while alice in contact downtime, got %+v", acts)
	}

	// Verify BrokContactDowntime was emitted incrementally after cursor.
	batch := s.FetchBroks(cursor, 100)
	var sawCDTBrok bool
	for _, b := range batch.Broks {
		if b.Type == domain.BrokContactDowntime && strings.Contains(string(b.Payload), `"id":"cdt-1"`) {
			sawCDTBrok = true
		}
	}
	if !sawCDTBrok {
		t.Fatal("expected BrokContactDowntime to be emitted")
	}

	// Cancel alice's contact downtime -> DB CRITICAL notifies BOTH alice and bob.
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdCancelContactDowntime, TargetID: "cdt-1",
	}); err != nil {
		t.Fatalf("cancel contact downtime: %v", err)
	}
	s.SubmitResults([]domain.CheckResult{{
		ObjectType: domain.ObjectService, HostName: "app-01", ServiceDesc: "DB",
		ExitCode: 2, Output: "CRIT", CheckTime: clk.Now(), Passive: true,
	}})
	acts = s.LeaseActions("react-1", 10)
	if len(acts) != 2 {
		t.Fatalf("expected both alice and bob notified after contact downtime cancelled, got %+v", acts)
	}

	// Test future contact downtime window activation & expiration in tick().
	futStart := clk.Now().Add(10 * time.Minute)
	futEnd := clk.Now().Add(20 * time.Minute)
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdScheduleContactDowntime, ContactName: "bob",
		Author: "admin", Comment: "planned off-shift", TargetID: "cdt-future",
		StartTime: &futStart, EndTime: &futEnd,
	}); err != nil {
		t.Fatalf("schedule future contact downtime: %v", err)
	}
	if s.contactDowntimes["cdt-future"].Active {
		t.Fatal("expected future contact downtime initially inactive")
	}
	clk.Set(futStart.Add(time.Minute))
	s.tick()
	if !s.contactDowntimes["cdt-future"].Active {
		t.Fatal("expected future contact downtime active after tick inside window")
	}
	clk.Set(futEnd.Add(time.Minute))
	s.tick()
	if s.contactDowntimes["cdt-future"].Active {
		t.Fatal("expected future contact downtime inactive after tick past end")
	}

	// Test retention hydration of ContactDowntimes via Broker.
	st := memory.New()
	_ = st.UpsertContactDowntime(ctx, domain.ContactDowntime{
		ID: "cdt-hyd-1", ContactName: "alice", Author: "ops", Comment: "hydrated vacation",
		StartTime: now.Add(-5 * time.Minute), EndTime: now.Add(2 * time.Hour), Active: true, CreatedAt: now.Add(-5 * time.Minute),
	})
	brk, err := broker.New(broker.Options{Name: "broker-cdt", Token: tok, Store: st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	hydSched, err := New(Options{Name: "sched-cdt-hyd", Token: tok, Clock: clock.NewFake(now), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New sched-cdt-hyd: %v", err)
	}
	if err := hydSched.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h-cdt-hyd",
		Active:     true,
		Slice:      slice,
		Peers:      rpc.PeerDirectory{BrokerURL: brkSrv.URL},
	}); err != nil {
		t.Fatalf("ApplyConfig hydSched: %v", err)
	}
	if _, ok := hydSched.contactDowntimes["cdt-hyd-1"]; !ok {
		t.Fatalf("expected cdt-hyd-1 hydrated from broker retention")
	}
	hydBatch := hydSched.FetchBroks(0, 10)
	var initSync domain.InitialSyncPayload
	if len(hydBatch.Broks) == 0 || json.Unmarshal(hydBatch.Broks[0].Payload, &initSync) != nil {
		t.Fatalf("failed to decode initial_sync brok: %+v", hydBatch.Broks)
	}
	if len(initSync.ContactDowntimes) != 1 || initSync.ContactDowntimes[0].ID != "cdt-hyd-1" {
		t.Fatalf("expected InitialSyncPayload.ContactDowntimes to include cdt-hyd-1, got %+v", initSync.ContactDowntimes)
	}
	// Verify hydrated contact downtime immediately suppresses notifications to alice.
	hydSched.SubmitResults([]domain.CheckResult{{
		ObjectType: domain.ObjectHost, HostName: "app-01",
		ExitCode: 2, Output: "DOWN", CheckTime: now, Passive: true,
	}})
	acts = hydSched.LeaseActions("react-1", 10)
	if len(acts) != 1 || acts[0].ContactName != "bob" {
		t.Fatalf("expected hydrated contact downtime to suppress alice, got %+v", acts)
	}
}
