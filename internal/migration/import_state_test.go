// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestImportLegacyData_ZeroLossRetentionLogsAndPerfdata(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	startSec := now.Add(-10 * time.Minute).Unix()
	endSec := now.Add(2 * time.Hour).Unix()

	retDat := fmt.Sprintf(`# Legacy Nagios/Shinken retention.dat
host {
	host_name=legacy-app-01
	current_state=1
	state_type=1
	current_attempt=3
	max_attempts=3
	plugin_output=CRITICAL - Host unreachable
	problem_has_been_acknowledged=1
	acknowledgement_type=2
	acknowledgement_author=alice
	acknowledgement_comment=Investigating fiber cut
	scheduled_downtime_depth=1
	active_checks_enabled=1
	notifications_enabled=0
	last_check=%d
	last_state_change=%d
	business_impact=5
}

service {
	host_name=legacy-app-01
	service_description=HTTP
	current_state=2
	state_type=1
	current_attempt=3
	max_attempts=3
	plugin_output=HTTP CRITICAL - 503 Service Unavailable
	performance_data=time=842ms;200;500;0
	problem_has_been_acknowledged=1
	acknowledgement_author=bob
	acknowledgement_comment=Upstream deploy in progress
	last_check=%d
}

hostdowntime {
	downtime_id=101
	host_name=legacy-app-01
	author=alice
	comment=Planned switch maintenance
	start_time=%d
	end_time=%d
	entry_time=%d
}

contactdowntime {
	downtime_id=202
	contact_name=oncall-sre
	author=alice
	comment=PTO handoff
	start_time=%d
	end_time=%d
	entry_time=%d
}

hostcomment {
	comment_id=303
	host_name=legacy-app-01
	author=alice
	comment_data=Ticket INC-4242 tracking root cause
	persistent=1
	entry_time=%d
}
`, startSec, startSec, startSec, startSec, endSec, startSec, startSec, endSec, startSec, startSec)

	nagiosLog := fmt.Sprintf(`[%d] HOST ALERT: legacy-app-01;DOWN;HARD;3;CRITICAL - Host unreachable
[%d] SERVICE ALERT: legacy-app-01;HTTP;CRITICAL;HARD;3;HTTP CRITICAL - 503 Service Unavailable
[%d] HOST NOTIFICATION: alice;legacy-app-01;DOWN;notify-email;CRITICAL - Host unreachable
[%d] SERVICE NOTIFICATION: bob;legacy-app-01;HTTP;OK;notify-email;HTTP OK - 200
`, startSec-60, startSec-30, startSec-20, startSec-10)

	perfLog := fmt.Sprintf(
		"DATATYPE::SERVICEPERFDATA\tTIMET::%d\tHOSTNAME::legacy-app-01\tSERVICEDESC::HTTP\tSERVICEPERFDATA::time=124.5ms;200;500;0 size=4096B;;;\n"+
			"DATATYPE::HOSTPERFDATA\tTIMET::%d\tHOSTNAME::legacy-app-01\tHOSTPERFDATA::rta=12.4ms;200;500;0 pl=0%%;20;60;0;100\n",
		startSec, startSec,
	)

	retPath := filepath.Join(dir, "retention.dat")
	logPath := filepath.Join(dir, "nagios.log")
	perfPath := filepath.Join(dir, "perfdata.log")
	// Prefix with UTF-8 BOM to ensure Windows-exported files never lose line 1.
	if err := os.WriteFile(retPath, []byte("\uFEFF"+retDat), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("\uFEFF"+nagiosLog), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(perfPath, []byte("\uFEFF"+perfLog), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	st := memory.New()

	// Dry-run first must count everything without writing to store.
	dryRep, err := ImportLegacyData(ctx, st, LegacyDataImportOptions{
		RetentionFile: retPath,
		LogFiles:      []string{logPath},
		PerfdataFiles: []string{perfPath},
		DryRun:        true,
	})
	if err != nil {
		t.Fatalf("dry-run import failed: %v", err)
	}
	if dryRep.HostsImported != 1 || dryRep.ServicesImported != 1 || dryRep.Acknowledgements != 2 ||
		dryRep.Downtimes != 1 || dryRep.ContactDowntimes != 1 || dryRep.Comments != 1 ||
		dryRep.StateHistory != 2 || dryRep.Notifications != 2 || dryRep.PerfdataPoints != 4 {
		t.Fatalf("unexpected dry-run report: %+v", dryRep)
	}
	if hosts, _ := st.ListHosts(ctx, store.HostFilter{}); len(hosts) != 0 {
		t.Fatalf("dry-run must not mutate store, found %d hosts", len(hosts))
	}

	// Real import writes every record into store cleanly.
	rep, err := ImportLegacyData(ctx, st, LegacyDataImportOptions{
		RetentionFile: retPath,
		LogFiles:      []string{logPath},
		PerfdataFiles: []string{perfPath},
		RunRollups:    true,
	})
	if err != nil {
		t.Fatalf("real import failed: %v", err)
	}
	if rep.HostsImported != 1 || rep.ServicesImported != 1 || rep.PerfdataPoints != 4 {
		t.Fatalf("unexpected real import report: %+v", rep)
	}

	h, err := st.GetHost(ctx, "legacy-app-01")
	if err != nil {
		t.Fatalf("GetHost failed: %v", err)
	}
	if h.State != domain.HostDown || !h.Acknowledged || !h.InDowntime || h.NotificationsEnabled {
		t.Fatalf("host state/flags not preserved accurately: %+v", h)
	}

	// Verify Scheduler retention hydration sees ALL imported state, acks, downtimes, contact downtimes & comments!
	snap, err := st.LoadRetention(ctx, []string{"legacy-app-01"})
	if err != nil {
		t.Fatalf("LoadRetention failed: %v", err)
	}
	if len(snap.Hosts) != 1 || len(snap.Services) != 1 || len(snap.Acknowledgements) != 2 ||
		len(snap.Downtimes) != 1 || len(snap.ContactDowntimes) != 1 || len(snap.Comments) != 1 {
		t.Fatalf("LoadRetention missing migrated runtime records: %+v", snap)
	}

	hist, _ := st.ListStateHistory(ctx, store.HistoryFilter{HostName: "legacy-app-01", Limit: 10})
	if len(hist) != 2 {
		t.Fatalf("expected 2 imported state history entries, got %d", len(hist))
	}
	notifs, _ := st.ListNotifications(ctx, store.HistoryFilter{HostName: "legacy-app-01", Limit: 10})
	if len(notifs) != 2 {
		t.Fatalf("expected 2 imported notifications, got %d", len(notifs))
	}
	pts, _ := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName:    "legacy-app-01",
		ServiceDesc: "HTTP",
		Metric:      "time",
		From:        now.Add(-1 * time.Hour),
		To:          now.Add(1 * time.Hour),
	})
	if len(pts) != 1 || pts[0].Value != 124.5 {
		t.Fatalf("expected imported perfdata point 124.5ms, got %+v", pts)
	}

	// Verify Min & Max are preserved on imported perfdata (pl=0%;20;60;0;100 -> Min=0, Max=100).
	plPts, _ := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "legacy-app-01",
		Metric:   "pl",
		From:     now.Add(-1 * time.Hour),
		To:       now.Add(1 * time.Hour),
	})
	if len(plPts) != 1 || plPts[0].Min == nil || *plPts[0].Min != 0 || plPts[0].Max == nil || *plPts[0].Max != 100 {
		t.Fatalf("expected pl perfdata Min=0 Max=100 preserved, got %+v", plPts)
	}

	// Re-importing the exact same logs & perfdata must be idempotent (zero duplicate history/notifications).
	reRep, err := ImportLegacyDataWithTime(ctx, st, LegacyDataImportOptions{
		RetentionFile: retPath,
		LogFiles:      []string{logPath},
		PerfdataFiles: []string{perfPath},
	}, now)
	if err != nil {
		t.Fatalf("re-import failed: %v", err)
	}
	if reRep.StateHistory != 0 || reRep.Notifications != 0 {
		t.Fatalf("expected 0 duplicate history/notifications on re-import, got hist=%d notifs=%d", reRep.StateHistory, reRep.Notifications)
	}
	hist2, _ := st.ListStateHistory(ctx, store.HistoryFilter{HostName: "legacy-app-01", Limit: 10})
	if len(hist2) != 2 {
		t.Fatalf("expected 2 deduplicated state history entries after re-import, got %d", len(hist2))
	}
	notifs2, _ := st.ListNotifications(ctx, store.HistoryFilter{HostName: "legacy-app-01", Limit: 10})
	if len(notifs2) != 2 {
		t.Fatalf("expected 2 deduplicated notifications after re-import, got %d", len(notifs2))
	}
}

func TestImportLegacyDataWithTime_StateBoundsAndExplicitTimestamp(t *testing.T) {
	dir := t.TempDir()
	fixed := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)

	retDat := `host {
	host_name=bad-state-host
	current_state=99
}
service {
	host_name=bad-state-host
	service_description=BadSvc
	current_state=-7
}
`
	retPath := filepath.Join(dir, "retention.dat")
	if err := os.WriteFile(retPath, []byte(retDat), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	st := memory.New()
	rep, err := ImportLegacyDataWithTime(ctx, st, LegacyDataImportOptions{
		RetentionFile: retPath,
	}, fixed)
	if err != nil {
		t.Fatalf("ImportLegacyDataWithTime: %v", err)
	}
	if len(rep.Warnings) < 2 {
		t.Fatalf("expected out-of-range state warnings, got %+v", rep.Warnings)
	}

	h, err := st.GetHost(ctx, "bad-state-host")
	if err != nil {
		t.Fatal(err)
	}
	if h.State != domain.HostPending || !h.UpdatedAt.Equal(fixed) {
		t.Fatalf("expected HostPending with fixed UpdatedAt, got state=%s updated=%v", h.State, h.UpdatedAt)
	}
	s, err := st.GetService(ctx, "bad-state-host", "BadSvc")
	if err != nil {
		t.Fatal(err)
	}
	if s.State != domain.ServicePending || !s.UpdatedAt.Equal(fixed) {
		t.Fatalf("expected ServicePending with fixed UpdatedAt, got state=%s updated=%v", s.State, s.UpdatedAt)
	}
}
