// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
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
	_ = st.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-hyd-2", ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP",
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
				FlapDetectionEnabled: true,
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
	if len(syncPayload.Hosts) != 1 || syncPayload.Hosts[0].State != domain.HostDown || len(syncPayload.Downtimes) != 2 || len(syncPayload.Acknowledgements) != 1 || len(syncPayload.Comments) != 1 {
		t.Fatalf("unexpected initial_sync payload after hydration: %+v", syncPayload)
	}

	// Unavailable Broker activates in degraded check-only / alerts-held mode (H5) so active checks
	// keep running, alerts stay safely held, and BrokInitialSync is withheld until Broker recovers
	// (preventing PostgreSQL state from being wiped to PENDING).
	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer deadSrv.Close()

	freshSched, err := New(Options{Name: "sched-fresh", Token: tok, Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New freshSched: %v", err)
	}
	if err := freshSched.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h-fresh",
		Active:     true,
		Slice:      slice,
		Peers:      rpc.PeerDirectory{BrokerURL: deadSrv.URL},
	}); err != nil {
		t.Fatalf("expected degraded check-only activation when broker is unreachable, got err: %v", err)
	}
	if !freshSched.Active() || !freshSched.Degraded() || !freshSched.needsConfig.Load() {
		t.Fatalf("expected active degraded scheduler awaiting hydration, got active=%v degraded=%v needsConfig=%v",
			freshSched.Active(), freshSched.Degraded(), freshSched.needsConfig.Load())
	}
	// Active checks keep running in degraded mode.
	if chks := freshSched.LeaseChecks("poller-1", 10); len(chks) == 0 {
		t.Fatal("expected active checks to keep running during degraded check-only activation")
	}
	// Destructive BrokInitialSync must be withheld while needsHydration is true.
	if degBatch := freshSched.FetchBroks(0, 10); len(degBatch.Broks) != 0 {
		t.Fatalf("expected no BrokInitialSync while degraded/unhydrated, got %d broks", len(degBatch.Broks))
	}
	// Once a healthy Broker returns and Arbiter re-pushes, hydration succeeds and clears degraded mode.
	if err := freshSched.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h-fresh",
		Active:     true,
		Slice:      slice,
		Peers:      rpc.PeerDirectory{BrokerURL: brkSrv.URL},
	}); err != nil {
		t.Fatalf("ApplyConfig recovery after broker return: %v", err)
	}
	if freshSched.Degraded() || freshSched.needsConfig.Load() {
		t.Fatalf("expected degraded flag cleared after recovery, got degraded=%v needsConfig=%v",
			freshSched.Degraded(), freshSched.needsConfig.Load())
	}
	if freshSched.hosts["web-01"].State != domain.HostDown || !freshSched.hosts["web-01"].InDowntime || !freshSched.hosts["web-01"].Acknowledged {
		t.Fatalf("expected hydrated state restored after recovery, got %+v", freshSched.hosts["web-01"])
	}
	if recBatch := freshSched.FetchBroks(0, 10); len(recBatch.Broks) != 1 || recBatch.Broks[0].Type != domain.BrokInitialSync {
		t.Fatalf("expected clean BrokInitialSync once hydrated, got %+v", recBatch)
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

	// 1. Fresh scheduler before ApplyConfig: nothing to read, nothing to forget.
	fresh, err := New(Options{Name: "sched-fresh", Clock: clock.NewFake(now), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New fresh: %v", err)
	}
	if empty := fresh.FetchBroks(500, 100); empty.Reset || len(empty.Broks) != 0 {
		t.Fatalf("expected an empty batch before config, got %+v", empty)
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
					CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true,
					NotificationsEnabled: true, NotificationPeriod: "24x7", NotificationOptions: []string{"d", "u", "r"},
					Contacts: []string{"oncall-sre"}, BusinessImpact: domain.ImpactCritical, Realm: "All",
				},
			},
			Services: []domain.Service{
				{
					HostName: "web-01", Description: "LowBI", CheckCommand: "chk",
					CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true,
					NotificationsEnabled: true, NotificationPeriod: "24x7", NotificationOptions: []string{"w", "c", "u", "r"},
					Contacts: []string{"oncall-sre", "fallback-ops"}, BusinessImpact: domain.ImpactMedium, Realm: "All",
				},
				{
					HostName: "web-01", Description: "HighBI", CheckCommand: "chk",
					CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true,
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
			{Name: "app-01", Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"alice", "bob"}, Realm: "All"},
		},
		Services: []domain.Service{
			{HostName: "app-01", Description: "API", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"alice", "bob"}, Realm: "All"},
			{HostName: "app-01", Description: "DB", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true, Contacts: []string{"alice", "bob"}, Realm: "All"},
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

func TestScheduler_CheckFreshness(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	s, err := New(Options{Name: "sched-fresh", Realm: "All", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	slice := &domain.RealmConfigSlice{
		Realm: "All",
		Commands: []domain.Command{
			{Name: "chk_stale", CommandLine: "builtin://check_dummy 2 STALE"},
			{Name: "chk_active", CommandLine: "builtin://check_dummy 0 OK"},
		},
		Hosts: []domain.Host{
			{
				Name: "passive-host", Address: "10.0.0.1", CheckCommand: "chk_stale",
				CheckInterval: 5 * time.Minute, CheckTimeout: 90 * time.Second, MaxCheckAttempts: 1,
				ActiveChecksEnabled: false, PassiveChecksEnabled: true,
				CheckFreshness: true, FreshnessThreshold: 60 * time.Second, Realm: "All",
			},
			{
				Name: "active-host", Address: "10.0.0.2", CheckCommand: "chk_active",
				CheckInterval: 5 * time.Minute, MaxCheckAttempts: 1,
				ActiveChecksEnabled: true, CheckFreshness: true, FreshnessThreshold: 60 * time.Second, Realm: "All",
			},
		},
		Services: []domain.Service{
			{
				HostName: "passive-host", Description: "Backup", CheckCommand: "chk_stale",
				CheckInterval: 5 * time.Minute, CheckTimeout: 90 * time.Second, MaxCheckAttempts: 1,
				ActiveChecksEnabled: false, PassiveChecksEnabled: true,
				CheckFreshness: true, FreshnessThreshold: 60 * time.Second, Realm: "All",
			},
		},
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "h-fresh", Active: true, Slice: slice}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	// Lease and complete the initial active-host check so it is rescheduled 5m out.
	clk.Advance(2 * time.Second)
	initChecks := s.LeaseChecks("poller-1", 10)
	if len(initChecks) != 1 || initChecks[0].HostName != "active-host" {
		t.Fatalf("expected only active-host initial check, got %+v", initChecks)
	}
	s.SubmitResults([]domain.CheckResult{{
		RequestID: initChecks[0].ID, ObjectType: domain.ObjectHost, HostName: "active-host",
		ExitCode: 0, Output: "OK", CheckTime: clk.Now(),
	}})

	// At +50s (within 60s threshold), tick() must not trigger freshness checks.
	clk.Set(now.Add(50 * time.Second))
	s.tick()
	if got := s.LeaseChecks("poller-1", 10); len(got) != 0 {
		t.Fatalf("expected no freshness checks before threshold, got %+v", got)
	}

	// At +61s, passive-host and passive-host/Backup exceed threshold from activation.
	// active-host has LastCheck at +2s so elapsed is 59s <= 60s (not yet stale).
	clk.Set(now.Add(61 * time.Second))
	cursor := s.FetchBroks(0, 10).LastSeq
	s.tick()

	// Calling tick() again 1s later must be throttled (no duplicate status broks).
	clk.Advance(time.Second)
	s.tick()
	if b := s.FetchBroks(cursor, 50); len(b.Broks) != 2 {
		t.Fatalf("expected exactly 2 freshness status broks (throttled), got %d", len(b.Broks))
	}

	due := s.LeaseChecks("poller-1", 10)
	if len(due) != 2 {
		t.Fatalf("expected 2 freshness checks leased (passive-host + Backup), got %+v", due)
	}

	// While those 2 checks are in-flight, advancing past another threshold must not re-queue them.
	clk.Advance(65 * time.Second)
	s.tick()
	due2 := s.LeaseChecks("poller-1", 10)
	// Only active-host is now stale (LastCheck was +2s, now is +127s) and not in-flight.
	if len(due2) != 1 || due2[0].HostName != "active-host" {
		t.Fatalf("expected only active-host stale while passive checks are in-flight, got %+v", due2)
	}

	// Finish passive checks and active check; a fresh check resets LastCheck so +30s doesn't re-trigger,
	// while +61s after LastCheck DOES re-trigger.
	for _, c := range append(due, due2...) {
		s.SubmitResults([]domain.CheckResult{{
			RequestID: c.ID, ObjectType: c.ObjectType, HostName: c.HostName, ServiceDesc: c.ServiceDesc,
			ExitCode: 0, Output: "FRESH", CheckTime: clk.Now(),
		}})
	}
	clk.Advance(30 * time.Second)
	s.tick()
	if got := s.LeaseChecks("poller-1", 10); len(got) != 0 {
		t.Fatalf("expected no re-trigger within threshold after fresh result, got %+v", got)
	}
	clk.Advance(31 * time.Second)
	s.tick()
	if got := s.LeaseChecks("poller-1", 10); len(got) != 3 {
		t.Fatalf("expected 3 freshness checks after exceeding threshold from LastCheck (active-host, passive-host, Backup), got %+v", got)
	}
}

func TestScheduler_MacroOnDemandLookup(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	s, err := New(Options{Name: "sched-od", Realm: "All", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	slice := &domain.RealmConfigSlice{
		Realm: "All",
		Commands: []domain.Command{
			{Name: "chk_web", CommandLine: "builtin://check_dummy 0 $HOSTSTATE:db-01$|$SERVICESTATE:db-01:PG$|$_HOSTENV:db-01$"},
			{Name: "notify_od", CommandLine: "builtin://notify_log $HOSTSTATE:db-01$|$SERVICESTATE:db-01:PG$|$_HOSTENV:db-01$"},
			{Name: "eh_od", CommandLine: "builtin://event_handler $HOSTSTATE:db-01$|$SERVICESTATE:db-01:PG$|$_HOSTENV:db-01$"},
		},
		Contacts: []domain.Contact{
			{
				Name: "ops", HostNotificationsEnabled: true, ServiceNotificationsEnabled: true,
				HostNotificationCommands: []string{"notify_od"}, ServiceNotificationCommands: []string{"notify_od"},
			},
		},
		Hosts: []domain.Host{
			{
				Name: "db-01", Address: "10.0.0.10", CheckCommand: "chk_web",
				CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true,
				CustomVars: map[string]string{"_ENV": "prod"}, Realm: "All",
			},
			{
				Name: "web-01", Address: "10.0.0.20", CheckCommand: "chk_web",
				CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true,
				NotificationsEnabled: true, Contacts: []string{"ops"},
				EventHandler: "eh_od", EventHandlerEnabled: true, Realm: "All",
			},
		},
		Services: []domain.Service{
			{
				HostName: "db-01", Description: "PG", CheckCommand: "chk_web",
				CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, Realm: "All",
			},
		},
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "h-od", Active: true, Slice: slice}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	// Set db-01 UP and db-01/PG CRITICAL.
	s.SubmitResults([]domain.CheckResult{
		{ObjectType: domain.ObjectHost, HostName: "db-01", ExitCode: 0, Output: "UP", CheckTime: now, Passive: true},
		{ObjectType: domain.ObjectService, HostName: "db-01", ServiceDesc: "PG", ExitCode: 2, Output: "CRIT", CheckTime: now, Passive: true},
	})

	// Force check on web-01 and verify check CommandLine resolves live on-demand macros.
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdForceCheck, ObjectType: domain.ObjectHost, HostName: "web-01",
	}); err != nil {
		t.Fatalf("CmdForceCheck: %v", err)
	}
	checks := s.LeaseChecks("poller-1", 10)
	var webChk *domain.CheckRequest
	for i := range checks {
		if checks[i].HostName == "web-01" {
			webChk = &checks[i]
			break
		}
	}
	if webChk == nil {
		t.Fatalf("expected web-01 check leased, got %+v", checks)
	}
	want := "UP|CRITICAL|prod"
	if !strings.Contains(webChk.CommandLine, want) {
		t.Fatalf("expected check CommandLine to contain %q, got %q", want, webChk.CommandLine)
	}

	// Fail web-01 -> verify BOTH notification and event handler resolve on-demand macros.
	s.SubmitResults([]domain.CheckResult{{
		RequestID: webChk.ID, ObjectType: domain.ObjectHost, HostName: "web-01",
		ExitCode: 2, Output: "DOWN", CheckTime: now,
	}})
	acts := s.LeaseActions("react-1", 10)
	if len(acts) != 2 {
		t.Fatalf("expected notification + event handler actions, got %+v", acts)
	}
	for _, a := range acts {
		if !strings.Contains(a.CommandLine, want) {
			t.Fatalf("expected %s CommandLine to contain %q, got %q", a.Kind, want, a.CommandLine)
		}
	}
}

func TestScheduler_InitialStateAndHydrationOverride(t *testing.T) {
	ctx := context.Background()
	const tok = "init-state-tok"
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)

	slice := &domain.RealmConfigSlice{
		Realm: "All",
		Commands: []domain.Command{
			{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"},
		},
		Hosts: []domain.Host{
			{Name: "h-init", Address: "10.0.0.1", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 3, ActiveChecksEnabled: true, InitialState: "d", Realm: "All"},
		},
		Services: []domain.Service{
			{HostName: "h-init", Description: "Svc", CheckCommand: "chk", CheckInterval: time.Minute, MaxCheckAttempts: 3, ActiveChecksEnabled: true, InitialState: "w", Realm: "All"},
		},
	}

	s, err := New(Options{Name: "sched-init", Realm: "All", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "h-init-1", Active: true, Slice: slice}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
	if h := s.hosts["h-init"]; h.State != domain.HostDown || h.StateType != domain.StateHard || h.LastHardState != domain.HostDown {
		t.Fatalf("expected InitialState=d applied to host, got state=%s type=%s hard=%s", h.State, h.StateType, h.LastHardState)
	}
	svcKey := domain.ServiceKey{HostName: "h-init", Description: "Svc"}
	if svc := s.svcs[svcKey]; svc.State != domain.ServiceWarning || svc.StateType != domain.StateHard || svc.LastHardState != domain.ServiceWarning {
		t.Fatalf("expected InitialState=w applied to service, got state=%s type=%s hard=%s", svc.State, svc.StateType, svc.LastHardState)
	}

	// Hydration must override InitialState when retained state exists in Broker store.
	st := memory.New()
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "h-init", State: domain.HostUp, StateType: domain.StateHard, LastHardState: domain.HostUp,
		ActiveChecksEnabled: true, NotificationsEnabled: true, UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "h-init", Description: "Svc", State: domain.ServiceOK, StateType: domain.StateHard, LastHardState: domain.ServiceOK,
		ActiveChecksEnabled: true, NotificationsEnabled: true, UpdatedAt: now,
	})
	brk, err := broker.New(broker.Options{Name: "brk-init", Token: tok, Store: st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()

	s2, err := New(Options{Name: "sched-init-2", Token: tok, Realm: "All", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New s2: %v", err)
	}
	if err := s2.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "h-init-2", Active: true, Slice: slice,
		Peers: rpc.PeerDirectory{BrokerURL: brkSrv.URL},
	}); err != nil {
		t.Fatalf("ApplyConfig s2: %v", err)
	}
	if s2.hosts["h-init"].State != domain.HostUp || s2.svcs[svcKey].State != domain.ServiceOK {
		t.Fatalf("expected hydration to override InitialState, got host=%s svc=%s",
			s2.hosts["h-init"].State, s2.svcs[svcKey].State)
	}
}

func TestScheduler_NewNagiosExternalCommands(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	s, err := New(Options{Name: "sched-nag", Realm: "All", Clock: clk, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	slice := &domain.RealmConfigSlice{
		Realm: "All",
		Commands: []domain.Command{
			{Name: "chk", CommandLine: "builtin://check_dummy 0 OK"},
			{Name: "notify", CommandLine: "builtin://notify_log $NOTIFICATIONTYPE$|$NOTIFICATIONAUTHOR$|$NOTIFICATIONCOMMENT$"},
			{Name: "eh", CommandLine: "builtin://event_handler $HOSTSTATE$"},
		},
		Contacts: []domain.Contact{
			{
				Name: "alice", HostNotificationsEnabled: true, ServiceNotificationsEnabled: true,
				HostNotificationCommands: []string{"notify"}, ServiceNotificationCommands: []string{"notify"},
			},
			{
				Name: "esc-bob", HostNotificationsEnabled: true, ServiceNotificationsEnabled: true,
				HostNotificationCommands: []string{"notify"}, ServiceNotificationCommands: []string{"notify"},
			},
		},
		Hosts: []domain.Host{
			{
				Name: "web-01", Address: "10.0.0.1", HostGroups: []string{"web"}, CheckCommand: "chk",
				CheckInterval: 5 * time.Minute, MaxCheckAttempts: 1,
				ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true,
				FlapDetectionEnabled: true, EventHandler: "eh", EventHandlerEnabled: true,
				Contacts: []string{"alice"}, Realm: "All",
			},
			{
				Name: "db-01", Address: "10.0.0.2", HostGroups: []string{"db"}, CheckCommand: "chk",
				CheckInterval: 5 * time.Minute, MaxCheckAttempts: 1,
				ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true,
				Contacts: []string{"alice"}, Realm: "All",
			},
		},
		Services: []domain.Service{
			{
				HostName: "web-01", Description: "HTTP", CheckCommand: "chk",
				CheckInterval: 5 * time.Minute, MaxCheckAttempts: 1,
				ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true,
				FlapDetectionEnabled: true, EventHandler: "eh", EventHandlerEnabled: true,
				Contacts: []string{"alice"}, Realm: "All",
			},
			{
				HostName: "web-01", Description: "TLS", CheckCommand: "chk",
				CheckInterval: 5 * time.Minute, MaxCheckAttempts: 1,
				ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true,
				Contacts: []string{"alice"}, Realm: "All",
			},
		},
		HostEscalations: []domain.HostEscalation{
			{HostName: "web-01", FirstNotification: 1, LastNotification: 0, Contacts: []string{"esc-bob"}},
		},
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{ConfigHash: "h-nag", Active: true, Slice: slice}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
	httpKey := domain.ServiceKey{HostName: "web-01", Description: "HTTP"}
	tlsKey := domain.ServiceKey{HostName: "web-01", Description: "TLS"}

	// 1. CmdScheduleCheck honors StartTime and Forced.
	fut := now.Add(30 * time.Second)
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdScheduleCheck, ObjectType: domain.ObjectHost, HostName: "web-01",
		StartTime: &fut, Forced: true,
	}); err != nil {
		t.Fatalf("CmdScheduleCheck: %v", err)
	}
	if got := s.hosts["web-01"].NextCheck; got == nil || !got.Equal(fut) {
		t.Fatalf("expected web-01 NextCheck=%v, got %v", fut, got)
	}

	// 2. CmdScheduleHostSvcChecks schedules all services on web-01.
	svcFut := now.Add(45 * time.Second)
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdScheduleHostSvcChecks, ObjectType: domain.ObjectHost, HostName: "web-01",
		StartTime: &svcFut, Forced: true,
	}); err != nil {
		t.Fatalf("CmdScheduleHostSvcChecks: %v", err)
	}
	if !s.svcs[httpKey].NextCheck.Equal(svcFut) || !s.svcs[tlsKey].NextCheck.Equal(svcFut) {
		t.Fatalf("expected both services rescheduled to %v, got HTTP=%v TLS=%v",
			svcFut, s.svcs[httpKey].NextCheck, s.svcs[tlsKey].NextCheck)
	}

	// 3. CmdEnable/DisablePassiveChecks.
	if err := s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdDisablePassiveChecks, ObjectType: domain.ObjectHost, HostName: "web-01"}); err != nil {
		t.Fatal(err)
	}
	if s.hosts["web-01"].PassiveChecksEnabled {
		t.Fatal("expected web-01 PassiveChecksEnabled=false")
	}
	if err := s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdEnablePassiveChecks, ObjectType: domain.ObjectHost, HostName: "web-01"}); err != nil {
		t.Fatal(err)
	}
	if !s.hosts["web-01"].PassiveChecksEnabled {
		t.Fatal("expected web-01 PassiveChecksEnabled=true")
	}
	if err := s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdDisablePassiveChecks, ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP"}); err != nil {
		t.Fatal(err)
	}
	if s.svcs[httpKey].PassiveChecksEnabled {
		t.Fatal("expected HTTP PassiveChecksEnabled=false")
	}

	// 4. CmdEnable/DisableEventHandler persists across check results.
	if err := s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdDisableEventHandler, ObjectType: domain.ObjectHost, HostName: "web-01"}); err != nil {
		t.Fatal(err)
	}
	if s.hosts["web-01"].EventHandlerEnabled {
		t.Fatal("expected web-01 EventHandlerEnabled=false")
	}
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdPassiveCheckResult, ObjectType: domain.ObjectHost, HostName: "web-01",
		ExitCode: 2, Output: "DOWN", LongOutput: "line1\nline2",
	}); err != nil {
		t.Fatal(err)
	}
	if s.hosts["web-01"].EventHandlerEnabled {
		t.Fatal("expected check evaluation NOT to overwrite disabled EventHandlerEnabled")
	}
	if s.hosts["web-01"].LongOutput != "line1\nline2" {
		t.Fatalf("expected LongOutput preserved on passive check, got %q", s.hosts["web-01"].LongOutput)
	}
	acts := s.LeaseActions("react-1", 10)
	if len(acts) != 1 || acts[0].Kind != domain.NotificationKindNotification {
		t.Fatalf("expected only notification (no event handler), got %+v", acts)
	}
	s.SubmitActionResults([]domain.NotificationResult{{
		RequestID: acts[0].ID, Kind: acts[0].Kind, ObjectType: acts[0].ObjectType,
		HostName: acts[0].HostName, NotificationType: acts[0].NotificationType,
		State: acts[0].State, ContactName: acts[0].ContactName, CommandName: acts[0].CommandName,
		Success: true, SentAt: clk.Now(),
	}})
	if err := s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdEnableEventHandler, ObjectType: domain.ObjectHost, HostName: "web-01"}); err != nil {
		t.Fatal(err)
	}
	if !s.hosts["web-01"].EventHandlerEnabled {
		t.Fatal("expected web-01 EventHandlerEnabled=true")
	}

	// 5. CmdDisable/EnableFlapDetection clears Flapping and PercentStateChange.
	s.hosts["web-01"].Flapping = true
	s.hosts["web-01"].PercentStateChange = 42.5
	if err := s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdDisableFlapDetection, ObjectType: domain.ObjectHost, HostName: "web-01"}); err != nil {
		t.Fatal(err)
	}
	if s.hostCfg["web-01"].FlapDetectionEnabled || s.hosts["web-01"].Flapping || s.hosts["web-01"].PercentStateChange != 0 {
		t.Fatalf("expected flap detection disabled & cleared, cfg=%v status=%+v", s.hostCfg["web-01"].FlapDetectionEnabled, s.hosts["web-01"])
	}
	// Nagios 4 parity: disabling flap detection on a flapping host emits FLAPPING_DISABLED.
	if flapActs := s.LeaseActions("react-1", 10); len(flapActs) != 1 || flapActs[0].NotificationType != domain.NotificationFlappingDisabled {
		t.Fatalf("expected FLAPPING_DISABLED notification after disabling flap detection, got %+v", flapActs)
	} else {
		s.SubmitActionResults([]domain.NotificationResult{{
			RequestID: flapActs[0].ID, Attempt: flapActs[0].Attempt, HostName: flapActs[0].HostName, Success: true, SentAt: clk.Now(),
		}})
	}
	if err := s.ExecuteCommand(domain.ExternalCommand{Kind: domain.CmdEnableFlapDetection, ObjectType: domain.ObjectHost, HostName: "web-01"}); err != nil {
		t.Fatal(err)
	}
	if !s.hostCfg["web-01"].FlapDetectionEnabled {
		t.Fatal("expected flap detection re-enabled")
	}

	// 6. CmdChangeCheckInterval updates cfg and reschedules both shorter & longer intervals.
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdChangeCheckInterval, ObjectType: domain.ObjectHost, HostName: "web-01", IntervalSec: 0,
	}); err == nil {
		t.Fatal("expected error for zero interval_sec")
	}
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdChangeCheckInterval, ObjectType: domain.ObjectHost, HostName: "web-01", IntervalSec: 120,
	}); err != nil {
		t.Fatal(err)
	}
	if s.hostCfg["web-01"].CheckInterval != 120*time.Second || !s.hosts["web-01"].NextCheck.Equal(now.Add(120*time.Second)) {
		t.Fatalf("expected interval=120s and NextCheck=%v, got %v / %v",
			now.Add(120*time.Second), s.hostCfg["web-01"].CheckInterval, s.hosts["web-01"].NextCheck)
	}

	// 7. CmdAcknowledge honors ExpiresAt and expires on tick().
	ackExp := now.Add(10 * time.Minute)
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdAcknowledge, ObjectType: domain.ObjectHost, HostName: "web-01",
		Author: "ops", Comment: "investigating", ExpiresAt: &ackExp,
	}); err != nil {
		t.Fatal(err)
	}
	var ackFound bool
	for _, a := range s.acks {
		if a.HostName == "web-01" && a.ExpiresAt != nil && a.ExpiresAt.Equal(ackExp) {
			ackFound = true
		}
	}
	if !ackFound || !s.hosts["web-01"].Acknowledged {
		t.Fatalf("expected ack with ExpiresAt=%v stored and host acknowledged, got %+v", ackExp, s.acks)
	}
	clk.Set(ackExp.Add(time.Second))
	s.tick()
	if s.hosts["web-01"].Acknowledged || len(s.acks) != 0 {
		t.Fatalf("expected ack expired after tick, acked=%v acks=%+v", s.hosts["web-01"].Acknowledged, s.acks)
	}

	// 8. CmdScheduleHostSvcDowntime & CmdScheduleHostgroupDowntime.
	dtStart := clk.Now().Add(-time.Minute)
	dtEnd := clk.Now().Add(time.Hour)
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdScheduleHostSvcDowntime, ObjectType: domain.ObjectHost, HostName: "web-01",
		Author: "ops", Comment: "patch", StartTime: &dtStart, EndTime: &dtEnd, TargetID: "hsdt-1",
	}); err != nil {
		t.Fatal(err)
	}
	if !s.hosts["web-01"].InDowntime || !s.svcs[httpKey].InDowntime || !s.svcs[tlsKey].InDowntime {
		t.Fatal("expected web-01 and all services in downtime after CmdScheduleHostSvcDowntime")
	}

	// A hostgroup without any host here: the caller asks the other Schedulers.
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdScheduleHostgroupDowntime, HostGroup: "nonexistent",
		StartTime: &dtStart, EndTime: &dtEnd, TargetID: "hg-none",
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unowned/empty hostgroup, got %v", err)
	}

	// Hostgroup "web" with Host+Services creates deterministic IDs on web-01 only (not db-01).
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdScheduleHostgroupDowntime, ObjectType: domain.ObjectHost, HostGroup: "web",
		IncludeServices: true, Author: "ops", Comment: "hg maint",
		StartTime: &dtStart, EndTime: &dtEnd, TargetID: "hg-1",
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.downtimes["hg-1:host:web-01"]; !ok {
		t.Fatalf("expected deterministic host downtime hg-1:host:web-01, got %+v", s.downtimes)
	}
	if _, ok := s.downtimes["hg-1:svc:web-01:HTTP"]; !ok {
		t.Fatalf("expected deterministic svc downtime hg-1:svc:web-01:HTTP, got %+v", s.downtimes)
	}
	if s.hosts["db-01"].InDowntime {
		t.Fatal("expected db-01 NOT affected by hostgroup web downtime")
	}

	// Contacts are told that each downtime starts.
	for _, a := range s.LeaseActions("react-1", 10) {
		if a.NotificationType != domain.NotificationDowntimeStart {
			t.Fatalf("expected only DOWNTIME_START notifications, got %+v", a)
		}
		s.SubmitActionResults([]domain.NotificationResult{{RequestID: a.ID, Attempt: a.Attempt, Success: true}})
	}

	// 9. CmdSendCustomNotification: non-forced suppressed in downtime; forced+broadcast sends to alice + esc-bob.
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdSendCustomNotification, ObjectType: domain.ObjectHost, HostName: "web-01",
		Author: "ops", Comment: "quiet check", Forced: false, Broadcast: false,
	}); err != nil {
		t.Fatal(err)
	}
	if acts := s.LeaseActions("react-1", 10); len(acts) != 0 {
		t.Fatalf("expected non-forced custom notification suppressed during downtime, got %+v", acts)
	}
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdSendCustomNotification, ObjectType: domain.ObjectHost, HostName: "web-01",
		Author: "ops", Comment: "urgent", Forced: true, Broadcast: true,
	}); err != nil {
		t.Fatal(err)
	}
	acts = s.LeaseActions("react-1", 10)
	if len(acts) != 2 {
		t.Fatalf("expected forced+broadcast custom notification to alice and esc-bob, got %+v", acts)
	}
	for _, a := range acts {
		if a.NotificationType != "CUSTOM" || a.Author != "ops" || a.Comment != "urgent" || !strings.Contains(a.CommandLine, "CUSTOM|ops|urgent") {
			t.Fatalf("unexpected custom notification payload: %+v", a)
		}
	}

	// 10. CmdDeleteAllComments removes only targeted host/service comments and emits BrokCommentDelete.
	for _, c := range []domain.ExternalCommand{
		{Kind: domain.CmdAddComment, ObjectType: domain.ObjectHost, HostName: "web-01", Author: "a", Comment: "c1"},
		{Kind: domain.CmdAddComment, ObjectType: domain.ObjectHost, HostName: "web-01", Author: "a", Comment: "c2"},
		{Kind: domain.CmdAddComment, ObjectType: domain.ObjectService, HostName: "web-01", ServiceDesc: "HTTP", Author: "a", Comment: "c3"},
		{Kind: domain.CmdAddComment, ObjectType: domain.ObjectHost, HostName: "db-01", Author: "a", Comment: "c4"},
	} {
		if err := s.ExecuteCommand(c); err != nil {
			t.Fatal(err)
		}
	}
	cursor := s.FetchBroks(0, 10).LastSeq
	if err := s.ExecuteCommand(domain.ExternalCommand{
		Kind: domain.CmdDeleteAllComments, ObjectType: domain.ObjectHost, HostName: "web-01",
	}); err != nil {
		t.Fatal(err)
	}
	if len(s.comments) != 2 {
		t.Fatalf("expected 2 remaining comments (HTTP + db-01), got %+v", s.comments)
	}
	delCount := 0
	for _, b := range s.FetchBroks(cursor, 50).Broks {
		if b.Type == domain.BrokCommentDelete {
			delCount++
		}
	}
	if delCount != 2 {
		t.Fatalf("expected 2 BrokCommentDelete broks emitted, got %d", delCount)
	}
}

func makeRepeatingLongOutput(host string, seq int) string {
	var b strings.Builder
	for i := range 120 {
		fmt.Fprintf(&b, "[2026-12-29 14:%02d:%02d] host=%s component=worker-%02d metric_bytes=123456789 status=HEALTHY steady_state_diagnostic_message_repeat\n",
			seq%60, i%60, host, i%12)
	}
	return b.String()
}

func TestScheduler_OutputMutualizationAndMacros(t *testing.T) {
	base := time.Date(2026, 12, 29, 14, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	codec, err := outputcodec.NewCodec(outputcodec.CodecOptions{})
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	defer codec.Close()

	s, err := New(Options{
		Name:        "sched-mut",
		Realm:       "All",
		Clock:       clk,
		OutputCodec: codec,
	})
	if err != nil {
		t.Fatalf("New scheduler: %v", err)
	}

	const hostCount = 32
	hosts := make([]domain.Host, 0, hostCount)
	svcs := make([]domain.Service, 0, hostCount)
	for i := range hostCount {
		name := fmt.Sprintf("web-%02d", i)
		hosts = append(hosts, domain.Host{
			Name: name, Alias: name, Address: fmt.Sprintf("10.0.0.%d", i+1),
			CheckCommand: "chk_app", CheckInterval: time.Minute, MaxCheckAttempts: 1,
			ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true,
			NotificationOptions: []string{"d", "u", "r"},
			Contacts:            []string{"ops"},
			Realm:               "All",
		})
		svcs = append(svcs, domain.Service{
			HostName: name, Description: "APP",
			CheckCommand: "chk_app", CheckInterval: time.Minute, MaxCheckAttempts: 1,
			ActiveChecksEnabled: true, PassiveChecksEnabled: true, NotificationsEnabled: true,
			NotificationOptions: []string{"w", "c", "u", "r"},
			Contacts:            []string{"ops"},
			Realm:               "All",
		})
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "mut-1",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Hosts: hosts, Services: svcs,
			Commands: []domain.Command{
				{Name: "chk_app", CommandLine: "builtin://check_dummy 0 OK"},
				{Name: "notify_host", CommandLine: "builtin://notify_log $HOSTOUTPUT$|$LONGHOSTOUTPUT$"},
				{Name: "notify_svc", CommandLine: "builtin://notify_log $SERVICEOUTPUT$|$LONGSERVICEOUTPUT$"},
			},
			Contacts: []domain.Contact{{
				Name: "ops", HostNotificationsEnabled: true, ServiceNotificationsEnabled: true,
				HostNotificationCommands:    []string{"notify_host"},
				ServiceNotificationCommands: []string{"notify_svc"},
			}},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	// 1. CompactText RAM sharing across 32 hosts + 32 services.
	rawTotal := 0
	var results []domain.CheckResult
	hostLong0 := ""
	svcLong0 := ""
	shortOut := strings.Repeat("SHORT_OUT_REPEAT host=common status=CRITICAL detail=threshold_exceeded; ", 20)
	for i := range hostCount {
		name := fmt.Sprintf("web-%02d", i)
		hl := makeRepeatingLongOutput(name, 1)
		sl := makeRepeatingLongOutput(name, 2)
		if i == 0 {
			hostLong0 = hl
			svcLong0 = sl
		}
		rawTotal += len(shortOut) + len(hl) + len(shortOut) + len(sl)
		results = append(results,
			domain.CheckResult{
				ObjectType: domain.ObjectHost, HostName: name, ExitCode: 1,
				Output: shortOut, LongOutput: hl, Passive: true, CheckTime: clk.Now(),
			},
			domain.CheckResult{
				ObjectType: domain.ObjectService, HostName: name, ServiceDesc: "APP", ExitCode: 2,
				Output: shortOut, LongOutput: sl, Passive: true, CheckTime: clk.Now(),
			},
		)
	}
	cursor := s.FetchBroks(0, 1).LastSeq
	s.SubmitResults(results)

	privateBytes := s.CompactedOutputPrivateBytes()
	if privateBytes*2 >= rawTotal {
		t.Fatalf("expected CompactText private bytes (%d) to be <50%% of raw total (%d)", privateBytes, rawTotal)
	}

	// First check emits BrokLongOutputZstd with empty Payload LongOutput.
	batch1 := s.FetchBroks(cursor, 500)
	cursor = batch1.LastSeq
	var sawHostZstd, sawSvcZstd bool
	for _, b := range batch1.Broks {
		switch b.Type {
		case domain.BrokHostStatus:
			var hs domain.HostStatus
			if err := json.Unmarshal(b.Payload, &hs); err != nil {
				t.Fatal(err)
			}
			if hs.Name == "web-00" {
				if b.LongOutputMode != domain.BrokLongOutputZstd || len(b.LongOutputBlob) == 0 || hs.LongOutput != "" {
					t.Fatalf("expected host web-00 zstd sidecar, got mode=%q blob=%d inline=%d", b.LongOutputMode, len(b.LongOutputBlob), len(hs.LongOutput))
				}
				decoded, err := codec.Decode(context.Background(), b.LongOutputDictID, b.LongOutputBlob)
				if err != nil || decoded != hostLong0 {
					t.Fatalf("host zstd decode mismatch: err=%v len=%d want=%d", err, len(decoded), len(hostLong0))
				}
				sawHostZstd = true
			}
		case domain.BrokServiceStatus:
			var ss domain.ServiceStatus
			if err := json.Unmarshal(b.Payload, &ss); err != nil {
				t.Fatal(err)
			}
			if ss.HostName == "web-00" && ss.Description == "APP" {
				if b.LongOutputMode != domain.BrokLongOutputZstd || len(b.LongOutputBlob) == 0 || ss.LongOutput != "" {
					t.Fatalf("expected svc web-00/APP zstd sidecar, got mode=%q blob=%d inline=%d", b.LongOutputMode, len(b.LongOutputBlob), len(ss.LongOutput))
				}
				decoded, err := codec.Decode(context.Background(), b.LongOutputDictID, b.LongOutputBlob)
				if err != nil || decoded != svcLong0 {
					t.Fatalf("svc zstd decode mismatch: err=%v len=%d want=%d", err, len(decoded), len(svcLong0))
				}
				sawSvcZstd = true
			}
		}
	}
	if !sawHostZstd || !sawSvcZstd {
		t.Fatalf("missing initial zstd broks: host=%v svc=%v", sawHostZstd, sawSvcZstd)
	}

	// 2. Macro resolution returns exact materialized Output and LongOutput.
	s.mu.Lock()
	hLine, _, hFound := s.resolveCommandLocked("notify_host", ptrHost(s.hostCfg["web-00"]), s.hosts["web-00"], nil, nil, "ops", "PROBLEM", "", "", clk.Now())
	sLine, _, sFound := s.resolveCommandLocked("notify_svc", ptrHost(s.hostCfg["web-00"]), s.hosts["web-00"], ptrSvc(s.svcCfg[domain.ServiceKey{HostName: "web-00", Description: "APP"}]), s.svcs[domain.ServiceKey{HostName: "web-00", Description: "APP"}], "ops", "PROBLEM", "", "", clk.Now())
	s.mu.Unlock()
	if !hFound || hLine != "builtin://notify_log "+shortOut+"|"+hostLong0 {
		t.Fatalf("host macro mismatch: found=%v gotLen=%d wantLen=%d", hFound, len(hLine), len("builtin://notify_log "+shortOut+"|"+hostLong0))
	}
	if !sFound || sLine != "builtin://notify_log "+shortOut+"|"+svcLong0 {
		t.Fatalf("svc macro mismatch: found=%v gotLen=%d wantLen=%d", sFound, len(sLine), len("builtin://notify_log "+shortOut+"|"+svcLong0))
	}

	// 3. BrokInitialSync carries compact sidecars with exact Output and decodable LongOutput.
	initBatch := s.FetchBroks(0, 10)
	if len(initBatch.Broks) != 1 || initBatch.Broks[0].Type != domain.BrokInitialSync {
		t.Fatalf("expected single BrokInitialSync, got %d", len(initBatch.Broks))
	}
	var initPayload domain.InitialSyncPayload
	if err := json.Unmarshal(initBatch.Broks[0].Payload, &initPayload); err != nil {
		t.Fatal(err)
	}
	if len(initPayload.HostLongSidecars) != len(initPayload.Hosts) {
		t.Fatalf("expected HostLongSidecars len=%d, got %d", len(initPayload.Hosts), len(initPayload.HostLongSidecars))
	}
	if len(initPayload.ServiceLongSidecars) != len(initPayload.Services) {
		t.Fatalf("expected ServiceLongSidecars len=%d, got %d", len(initPayload.Services), len(initPayload.ServiceLongSidecars))
	}
	var foundInitHost, foundInitSvc bool
	for i, h := range initPayload.Hosts {
		if h.Name == "web-00" {
			foundInitHost = true
			sc := initPayload.HostLongSidecars[i]
			if h.Output != shortOut || h.LongOutput != "" || sc.Mode != domain.BrokLongOutputZstd || len(sc.Blob) == 0 {
				t.Fatalf("InitialSync host web-00 sidecar mismatch: out=%d inlineLong=%d mode=%q blob=%d", len(h.Output), len(h.LongOutput), sc.Mode, len(sc.Blob))
			}
			decoded, err := codec.Decode(context.Background(), sc.DictID, sc.Blob)
			if err != nil || decoded != hostLong0 {
				t.Fatalf("InitialSync host web-00 decode mismatch: err=%v len=%d want=%d", err, len(decoded), len(hostLong0))
			}
		}
	}
	for i, sv := range initPayload.Services {
		if sv.HostName == "web-00" && sv.Description == "APP" {
			foundInitSvc = true
			sc := initPayload.ServiceLongSidecars[i]
			if sv.Output != shortOut || sv.LongOutput != "" || sc.Mode != domain.BrokLongOutputZstd || len(sc.Blob) == 0 {
				t.Fatalf("InitialSync svc web-00/APP sidecar mismatch: out=%d inlineLong=%d mode=%q blob=%d", len(sv.Output), len(sv.LongOutput), sc.Mode, len(sc.Blob))
			}
			decoded, err := codec.Decode(context.Background(), sc.DictID, sc.Blob)
			if err != nil || decoded != svcLong0 {
				t.Fatalf("InitialSync svc web-00/APP decode mismatch: err=%v len=%d want=%d", err, len(decoded), len(svcLong0))
			}
		}
	}
	if !foundInitHost || !foundInitSvc {
		t.Fatalf("missing web-00 in InitialSync: host=%v svc=%v", foundInitHost, foundInitSvc)
	}

	// 4. Identical second check emits BrokLongOutputUnchanged.
	s.SubmitResults([]domain.CheckResult{
		{ObjectType: domain.ObjectHost, HostName: "web-00", ExitCode: 1, Output: shortOut, LongOutput: hostLong0, Passive: true, CheckTime: clk.Now().Add(time.Second)},
		{ObjectType: domain.ObjectService, HostName: "web-00", ServiceDesc: "APP", ExitCode: 2, Output: shortOut, LongOutput: svcLong0, Passive: true, CheckTime: clk.Now().Add(time.Second)},
	})
	batch2 := s.FetchBroks(cursor, 50)
	cursor = batch2.LastSeq
	var sawHostUnchanged, sawSvcUnchanged bool
	for _, b := range batch2.Broks {
		if b.Type == domain.BrokHostStatus && b.LongOutputMode == domain.BrokLongOutputUnchanged && b.LongOutputSHA256 == outputcodec.SHA256Hex(hostLong0) && len(b.LongOutputBlob) == 0 {
			sawHostUnchanged = true
		}
		if b.Type == domain.BrokServiceStatus && b.LongOutputMode == domain.BrokLongOutputUnchanged && b.LongOutputSHA256 == outputcodec.SHA256Hex(svcLong0) && len(b.LongOutputBlob) == 0 {
			sawSvcUnchanged = true
		}
	}
	if !sawHostUnchanged || !sawSvcUnchanged {
		t.Fatalf("expected unchanged broks on identical repeat: host=%v svc=%v", sawHostUnchanged, sawSvcUnchanged)
	}

	// 5. Changed check emits BrokLongOutputZstd again.
	hostLongChanged := makeRepeatingLongOutput("web-00", 9)
	s.SubmitResults([]domain.CheckResult{
		{ObjectType: domain.ObjectHost, HostName: "web-00", ExitCode: 1, Output: shortOut, LongOutput: hostLongChanged, Passive: true, CheckTime: clk.Now().Add(2 * time.Second)},
	})
	batch3 := s.FetchBroks(cursor, 50)
	cursor = batch3.LastSeq
	var sawChangedZstd bool
	for _, b := range batch3.Broks {
		if b.Type == domain.BrokHostStatus && b.LongOutputMode == domain.BrokLongOutputZstd && b.LongOutputSHA256 == outputcodec.SHA256Hex(hostLongChanged) {
			sawChangedZstd = true
		}
	}
	if !sawChangedZstd {
		t.Fatal("expected zstd brok after LongOutput changed")
	}

	// 6. Incompressible random LongOutput falls back inline with empty LongOutputMode.
	var randBuf [2048]byte
	if _, err := rand.Read(randBuf[:]); err != nil {
		t.Fatal(err)
	}
	randText := base64.RawStdEncoding.EncodeToString(randBuf[:])
	// RawStdEncoding is slightly compressible (6-bit alphabet); use raw high-entropy bytes
	// with valid UTF-8 check replaced or test raw bytes? JSON encodes invalid UTF-8 as U+FFFD!
	// Wait: use base64? No, base64 has 64 symbols (~75% size with zstd!). Use direct ASCII
	// bytes in [0x20,0x7e]? That's ~6.5 bits/byte (~81%). Instead use a short dict-free check:
	// Wait: zstd skips when len(out) >= len(src); let's check if base64 of random is incompressible or use 2048 bytes of UTF-8?
	// Let's try randBuf encoded via raw UTF-8 safe runes or check actual Encode result first.
	if _, _, ok := codec.Encode("cmd:chk_app", randText); ok {
		// Find a truly incompressible UTF-8 string using 2-byte/3-byte random codepoints if needed.
		var ub strings.Builder
		var r2 [4096]byte
		_, _ = rand.Read(r2[:])
		for i := 0; i+1 < len(r2); i += 2 {
			r := rune(0x0080 + (int(r2[i])<<8|int(r2[i+1]))%0x0700)
			ub.WriteRune(r)
		}
		randText = ub.String()
	}
	s.SubmitResults([]domain.CheckResult{
		{ObjectType: domain.ObjectHost, HostName: "web-00", ExitCode: 1, Output: shortOut, LongOutput: randText, Passive: true, CheckTime: clk.Now().Add(3 * time.Second)},
	})
	batch4 := s.FetchBroks(cursor, 50)
	var sawInlineFallback bool
	for _, b := range batch4.Broks {
		if b.Type == domain.BrokHostStatus {
			var hs domain.HostStatus
			if err := json.Unmarshal(b.Payload, &hs); err != nil {
				t.Fatal(err)
			}
			if hs.Name == "web-00" && b.LongOutputMode == "" && len(b.LongOutputBlob) == 0 && hs.LongOutput == randText {
				sawInlineFallback = true
			}
		}
	}
	if !sawInlineFallback {
		t.Fatal("expected incompressible LongOutput to fall back inline with empty LongOutputMode")
	}

	// 7. syncOutputDictionaries loads shared dicts from Broker RPC.
	dictSample := []byte(makeRepeatingLongOutput("web-00", 3))
	dictSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rpc/output-dicts" {
			http.NotFound(w, r)
			return
		}
		rpc.WriteJSON(w, http.StatusOK, rpc.OutputDictionariesResponse{
			Dictionaries: []outputcodec.Dictionary{{
				ID:            55555,
				FamilyKey:     outputcodec.FamilyKey("host", "chk_app", ""),
				Kind:          outputcodec.DictKindRaw,
				ContentSHA256: outputcodec.SHA256Hex(string(dictSample)),
				Bytes:         dictSample,
				SampleCount:   20,
				CreatedAt:     base,
				LastUsedAt:    base,
			}},
		})
	}))
	defer dictSrv.Close()

	s.mu.Lock()
	s.brokerURLs = []string{dictSrv.URL}
	s.mu.Unlock()
	s.syncOutputDictionaries(context.Background())
	if got := codec.ActiveDictID(outputcodec.FamilyKey("host", "chk_app", "")); got != 55555 {
		t.Fatalf("expected synced active dict ID 55555, got %d", got)
	}
}

func ptrHost(h domain.Host) *domain.Host       { return &h }
func ptrSvc(sv domain.Service) *domain.Service { return &sv }

func TestScheduler20PollerFullTiltConcurrency(t *testing.T) {
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	s, err := New(Options{Name: "sched-20p", Realm: "All", Clock: clk, Token: "tok-20p", SuppressImpactAlerts: true})
	if err != nil {
		t.Fatalf("New scheduler: %v", err)
	}
	defer func() {
		if s.ownsCodec && s.outputCodec != nil {
			s.outputCodec.Close()
		}
	}()

	const hostCount = 40
	hosts := make([]domain.Host, hostCount)
	svcs := make([]domain.Service, hostCount)
	for i := range hostCount {
		hName := fmt.Sprintf("p20-h-%02d", i)
		hosts[i] = domain.Host{
			Name: hName, Alias: hName, Address: fmt.Sprintf("10.50.0.%d", i+1),
			CheckCommand: "chk_p20", CheckInterval: 10 * time.Second, MaxCheckAttempts: 1,
			ActiveChecksEnabled: true, Realm: "All",
		}
		svcs[i] = domain.Service{
			HostName: hName, Description: "DIAG", CheckCommand: "chk_p20",
			CheckInterval: 10 * time.Second, MaxCheckAttempts: 1, ActiveChecksEnabled: true, Realm: "All",
		}
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "p20-v1",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm:    "All",
			Hosts:    hosts,
			Services: svcs,
			Commands: []domain.Command{{Name: "chk_p20", CommandLine: "builtin://dummy"}},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var errCount atomic.Int64

	// 20 concurrent poller goroutines submitting results & leasing checks.
	for p := range 20 {
		wg.Add(1)
		go func(pollerID int) {
			defer wg.Done()
			cli, cerr := rpc.NewClientWithOptions(rpc.ClientOptions{
				Token: "tok-20p", Timeout: 5 * time.Second, Role: string(domain.RolePoller),
			})
			if cerr != nil {
				errCount.Add(1)
				return
			}
			for round := range 5 {
				_, _ = cli.LeaseChecks(ctx, srv.URL, rpc.LeaseChecksRequest{
					PollerName: fmt.Sprintf("poller-%02d", pollerID), Realm: "All", Max: 4,
				})
				hIdx := (pollerID*2 + round) % hostCount
				hName := fmt.Sprintf("p20-h-%02d", hIdx)
				longOut := makeRepeatingLongOutput(hName, round)
				if err := cli.SubmitResults(ctx, srv.URL, rpc.SubmitResultsRequest{
					PollerName: fmt.Sprintf("poller-%02d", pollerID),
					Results: []domain.CheckResult{
						{ObjectType: domain.ObjectHost, HostName: hName, ExitCode: 0, Output: "OK - steady", LongOutput: longOut, Passive: true, CheckTime: clk.Now().Add(time.Duration(round) * time.Second)},
						{ObjectType: domain.ObjectService, HostName: hName, ServiceDesc: "DIAG", ExitCode: 0, Output: "OK - steady", LongOutput: longOut, Passive: true, CheckTime: clk.Now().Add(time.Duration(round) * time.Second)},
					},
				}); err != nil {
					t.Errorf("poller-%02d submit failed: %v", pollerID, err)
					errCount.Add(1)
				}
			}
		}(p)
	}

	// Broker poller reading /rpc/broks (both sidecar-capable and legacy) + Info() concurrently.
	brokerDone := make(chan struct{})
	go func() {
		defer close(brokerDone)
		cliSidecar, _ := rpc.NewClientWithOptions(rpc.ClientOptions{
			Token: "tok-20p", Timeout: 5 * time.Second, Role: string(domain.RoleBroker),
		})
		cliLegacy, _ := rpc.NewClientWithOptions(rpc.ClientOptions{
			Token: "tok-20p", Timeout: 5 * time.Second, Role: string(domain.RoleBroker), DisableOutputSidecar: true,
		})
		var seq uint64
		for {
			select {
			case <-ctx.Done():
				return
			default:
				_ = s.Info()
				if resp, err := cliSidecar.FetchBroks(ctx, srv.URL, seq, 100); err == nil && resp.LastSeq > seq {
					seq = resp.LastSeq
				}
				_, _ = cliLegacy.FetchBroks(ctx, srv.URL, 0, 10)
			}
		}
	}()

	wg.Wait()
	cancel()
	<-brokerDone

	if errCount.Load() != 0 {
		t.Fatalf("expected 0 errors across 20 concurrent pollers, got %d", errCount.Load())
	}
	info := s.Info()
	if info.Stats.OutputBytesInTotal <= 0 || info.Stats.OutputBytesOutTotal <= 0 {
		t.Fatalf("expected positive output mutualization counters in Info(), got %+v", info.Stats)
	}
}

func TestLegacyBrokerRollingUpgradeMaterialization(t *testing.T) {
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	s, err := New(Options{Name: "sched-leg", Realm: "All", Clock: clk, Token: "tok-leg", SuppressImpactAlerts: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s.ownsCodec && s.outputCodec != nil {
			s.outputCodec.Close()
		}
	}()

	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "leg-v1",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Hosts: []domain.Host{{
				Name: "leg-h1", Alias: "leg-h1", Address: "10.60.0.1",
				CheckCommand: "chk_leg", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, Realm: "All",
			}},
			Services: []domain.Service{{
				HostName: "leg-h1", Description: "APP", CheckCommand: "chk_leg",
				CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, Realm: "All",
			}},
			Commands: []domain.Command{{Name: "chk_leg", CommandLine: "builtin://dummy"}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	cursor := s.FetchBroks(0, 1).LastSeq
	hostLong := makeRepeatingLongOutput("leg-h1", 1)
	svcLong := makeRepeatingLongOutput("leg-h1/APP", 2)
	s.SubmitResults([]domain.CheckResult{
		{ObjectType: domain.ObjectHost, HostName: "leg-h1", ExitCode: 0, Output: "UP", LongOutput: hostLong, Passive: true, CheckTime: base},
		{ObjectType: domain.ObjectService, HostName: "leg-h1", ServiceDesc: "APP", ExitCode: 0, Output: "OK", LongOutput: svcLong, Passive: true, CheckTime: base},
	})
	// Repeat identical check so Scheduler emits BrokLongOutputUnchanged.
	s.SubmitResults([]domain.CheckResult{
		{ObjectType: domain.ObjectHost, HostName: "leg-h1", ExitCode: 0, Output: "UP-2", LongOutput: hostLong, Passive: true, CheckTime: base.Add(time.Second)},
		{ObjectType: domain.ObjectService, HostName: "leg-h1", ServiceDesc: "APP", ExitCode: 0, Output: "OK-2", LongOutput: svcLong, Passive: true, CheckTime: base.Add(time.Second)},
	})

	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	// Legacy Broker client omits X-Shinken-Capabilities header.
	legacyCli, err := rpc.NewClientWithOptions(rpc.ClientOptions{
		Token: "tok-leg", Timeout: 5 * time.Second, Role: string(domain.RoleBroker), DisableOutputSidecar: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	initBatch, err := legacyCli.FetchBroks(context.Background(), srv.URL, 0, 50)
	if err != nil {
		t.Fatalf("legacy FetchBroks(0) failed: %v", err)
	}
	deltaBatch, err := legacyCli.FetchBroks(context.Background(), srv.URL, cursor, 50)
	if err != nil {
		t.Fatalf("legacy FetchBroks(cursor) failed: %v", err)
	}
	allBroks := append(append([]domain.Brok(nil), initBatch.Broks...), deltaBatch.Broks...)
	var sawInitHost, sawInitSvc, sawHostZstdOrUnch, sawSvcZstdOrUnch int
	for _, b := range allBroks {
		if b.LongOutputMode != "" || len(b.LongOutputBlob) > 0 {
			t.Fatalf("legacy response must strip sidecar metadata, got seq=%d mode=%q blob=%d", b.Seq, b.LongOutputMode, len(b.LongOutputBlob))
		}
		switch b.Type {
		case domain.BrokInitialSync:
			var p domain.InitialSyncPayload
			if err := json.Unmarshal(b.Payload, &p); err != nil {
				t.Fatal(err)
			}
			if len(p.HostLongSidecars) != 0 || len(p.ServiceLongSidecars) != 0 {
				t.Fatal("legacy InitialSync must strip sidecars")
			}
			for _, h := range p.Hosts {
				if h.Name == "leg-h1" && h.LongOutput == hostLong {
					sawInitHost++
				}
			}
			for _, sv := range p.Services {
				if sv.HostName == "leg-h1" && sv.Description == "APP" && sv.LongOutput == svcLong {
					sawInitSvc++
				}
			}
		case domain.BrokHostStatus:
			var h domain.HostStatus
			if err := json.Unmarshal(b.Payload, &h); err != nil {
				t.Fatal(err)
			}
			if h.Name == "leg-h1" && h.LongOutput == hostLong {
				sawHostZstdOrUnch++
			}
		case domain.BrokServiceStatus:
			var sv domain.ServiceStatus
			if err := json.Unmarshal(b.Payload, &sv); err != nil {
				t.Fatal(err)
			}
			if sv.HostName == "leg-h1" && sv.Description == "APP" && sv.LongOutput == svcLong {
				sawSvcZstdOrUnch++
			}
		}
	}
	if sawInitHost != 1 || sawInitSvc != 1 || sawHostZstdOrUnch < 2 || sawSvcZstdOrUnch < 2 {
		t.Fatalf("legacy materialization counts unexpected: initH=%d initS=%d host=%d svc=%d",
			sawInitHost, sawInitSvc, sawHostZstdOrUnch, sawSvcZstdOrUnch)
	}
}

func TestScheduler_DisableOutputMutualizationSubmitResults(t *testing.T) {
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(base)
	s, err := New(Options{
		Name:                       "sched-nomut",
		Realm:                      "All",
		Clock:                      clk,
		SuppressImpactAlerts:       true,
		DisableOutputMutualization: true,
	})
	if err != nil {
		t.Fatalf("New scheduler: %v", err)
	}

	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash: "nomut-v1",
		Active:     true,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Hosts: []domain.Host{{
				Name: "nomut-h1", Alias: "nomut-h1", Address: "10.70.0.1",
				CheckCommand: "chk_nomut", CheckInterval: time.Minute, MaxCheckAttempts: 1, ActiveChecksEnabled: true, PassiveChecksEnabled: true, Realm: "All",
			}},
			Commands: []domain.Command{{Name: "chk_nomut", CommandLine: "builtin://dummy"}},
		},
	}); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}

	cursor := s.FetchBroks(0, 1).LastSeq
	wantLong := makeRepeatingLongOutput("nomut-h1", 7)
	// Must not panic when precomputeCheckResults returns nil.
	s.SubmitResults([]domain.CheckResult{{
		ObjectType: domain.ObjectHost,
		HostName:   "nomut-h1",
		ExitCode:   0,
		Output:     "OK - inline",
		LongOutput: wantLong,
		Passive:    true,
		CheckTime:  base,
	}})

	batch := s.FetchBroks(cursor, 20)
	var sawInline bool
	for _, b := range batch.Broks {
		if b.Type != domain.BrokHostStatus {
			continue
		}
		if b.LongOutputMode != "" || len(b.LongOutputBlob) != 0 {
			t.Fatalf("expected plain inline brok when mutualization is disabled, got mode=%q blob=%d", b.LongOutputMode, len(b.LongOutputBlob))
		}
		var hs domain.HostStatus
		if err := json.Unmarshal(b.Payload, &hs); err != nil {
			t.Fatal(err)
		}
		if hs.Name == "nomut-h1" && hs.LongOutput == wantLong {
			sawInline = true
		}
	}
	if !sawInline {
		t.Fatalf("expected inline host LongOutput in brok stream (got %d broks)", len(batch.Broks))
	}
}

func TestScheduler_CommandUnknownDowntimeReturns404(t *testing.T) {
	s, err := New(Options{
		Name:   "sched-404",
		Token:  "tok-404",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyConfig(rpc.PushConfigRequest{
		ConfigHash:     "cfg-404",
		Active:         true,
		LeaderEpoch:    1,
		SchedulerEpoch: 1,
		Slice: &domain.RealmConfigSlice{
			Realm: "All",
			Hosts: []domain.Host{{Name: "h1", Address: "10.0.0.1", MaxCheckAttempts: 1, ActiveChecksEnabled: true, Realm: "All"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	body, err := json.Marshal(rpc.CommandRequest{
		ExternalCommand: domain.ExternalCommand{Kind: domain.CmdCancelDowntime, TargetID: "missing-dt"},
		LeaderEpoch:     1,
		SchedulerEpoch:  1,
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/rpc/command", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Shinken-Token", "tok-404")
	req.Header.Set("X-Shinken-Role", string(domain.RoleBroker))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 404 for unknown downtime, got %d: %s", resp.StatusCode, string(raw))
	}
}
