// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestImportLegacyData_ZeroLossRetentionLogsAndPerfdata(t *testing.T) {
	dir := t.TempDir()
	// Fixed future timestamp prevents memory.Store's real-clock LoadRetention and
	// RunRetentionMaintenance cutoffs from expiring synthetic fixture records.
	now := time.Date(2099, 1, 1, 12, 0, 0, 0, time.UTC)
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
	dryRep, err := ImportLegacyDataWithTime(ctx, st, LegacyDataImportOptions{
		RetentionFile: retPath,
		LogFiles:      []string{logPath},
		PerfdataFiles: []string{perfPath},
		DryRun:        true,
	}, now)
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
	rep, err := ImportLegacyDataWithTime(ctx, st, LegacyDataImportOptions{
		RetentionFile: retPath,
		LogFiles:      []string{logPath},
		PerfdataFiles: []string{perfPath},
		RunRollups:    true,
	}, now)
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
	if h.State != domain.HostDown || !h.IsProblem || !h.Acknowledged || !h.InDowntime || h.NotificationsEnabled {
		t.Fatalf("host state/flags not preserved accurately: %+v", h)
	}
	svc, err := st.GetService(ctx, "legacy-app-01", "HTTP")
	if err != nil {
		t.Fatalf("GetService failed: %v", err)
	}
	if !svc.IsProblem || len(svc.Perfdata) != 1 || svc.Perfdata[0].Label != "time" || svc.Perfdata[0].Value != 842 {
		t.Fatalf("expected service IsProblem=true and parsed perfdata, got %+v", svc)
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

	// Re-importing the exact same logs & perfdata must produce ZERO duplicate history/notifications/perfdata in the store.
	if _, err := ImportLegacyDataWithTime(ctx, st, LegacyDataImportOptions{
		RetentionFile: retPath,
		LogFiles:      []string{logPath},
		PerfdataFiles: []string{perfPath},
	}, now); err != nil {
		t.Fatalf("re-import failed: %v", err)
	}
	hist2, _ := st.ListStateHistory(ctx, store.HistoryFilter{HostName: "legacy-app-01", Limit: 10})
	if len(hist2) != 2 {
		t.Fatalf("expected 2 deduplicated state history entries after re-import, got %d", len(hist2))
	}
	notifs2, _ := st.ListNotifications(ctx, store.HistoryFilter{HostName: "legacy-app-01", Limit: 10})
	if len(notifs2) != 2 {
		t.Fatalf("expected 2 deduplicated notifications after re-import, got %d", len(notifs2))
	}
	pts2, _ := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "legacy-app-01", ServiceDesc: "HTTP", Metric: "time",
		From: now.Add(-1 * time.Hour), To: now.Add(1 * time.Hour),
	})
	if len(pts2) != 1 {
		t.Fatalf("expected 1 deduplicated perfdata point after re-import, got %d", len(pts2))
	}
}

func TestImportLegacyData_StableContentIDsOver500RowsAndUTF16Surrogates(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	start := now.Add(-10 * time.Minute).Unix()
	end := now.Add(time.Hour).Unix()

	// Unnamed downtime & comment in two different orders must produce identical content-based IDs.
	retA := fmt.Sprintf(`
hostdowntime {
	host_name=h1
	author=alice
	comment=maint-a
	start_time=%d
	end_time=%d
	entry_time=%d
}
hostcomment {
	host_name=h1
	author=alice
	comment_data=note-a
	entry_time=%d
}
`, start, end, start, start)
	retB := fmt.Sprintf(`
hostcomment {
	host_name=h1
	author=alice
	comment_data=note-b
	entry_time=%d
}
hostcomment {
	host_name=h1
	author=alice
	comment_data=note-a
	entry_time=%d
}
hostdowntime {
	host_name=h1
	author=alice
	comment=maint-a
	start_time=%d
	end_time=%d
	entry_time=%d
}
`, start, start, start, end, start)
	pA := filepath.Join(dir, "a.dat")
	pB := filepath.Join(dir, "b.dat")
	if err := os.WriteFile(pA, []byte(retA), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pB, []byte(retB), 0o600); err != nil {
		t.Fatal(err)
	}

	// Build a 600-line nagios.log (>500 old clamp) and re-import twice.
	var logBuf strings.Builder
	for i := range 600 {
		fmt.Fprintf(&logBuf, "[%d] HOST ALERT: bulk-h;DOWN;HARD;1;alert-%d\n", start-int64(600-i), i)
	}
	logPath := filepath.Join(dir, "bulk.log")
	if err := os.WriteFile(logPath, []byte(logBuf.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	st := memory.New()
	if _, err := ImportLegacyDataWithTime(ctx, st, LegacyDataImportOptions{RetentionFile: pA, LogFiles: []string{logPath}}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportLegacyDataWithTime(ctx, st, LegacyDataImportOptions{RetentionFile: pB, LogFiles: []string{logPath}}, now); err != nil {
		t.Fatal(err)
	}
	dts, _ := st.ListDowntimes(ctx, "h1", "", false)
	if len(dts) != 1 {
		t.Fatalf("expected unnamed downtime ID stable across reorder (1 row), got %d", len(dts))
	}
	cmts, _ := st.ListComments(ctx, "h1", "")
	if len(cmts) != 2 {
		t.Fatalf("expected unnamed comment ID stable across reorder (2 rows), got %d", len(cmts))
	}
	stats, _ := st.GetRetentionStats(ctx)
	if stats.HistoryRows != 600 {
		t.Fatalf("expected exactly 600 deduplicated history rows across re-import, got %d", stats.HistoryRows)
	}

	// Test utf16StreamReader handles valid surrogate pair AND consecutive high surrogates properly.
	units := []uint16{0xD83D, 0xDE00, 0xD83D, 0xD83D, 'A'} // 😀 + lone high + lone high + 'A'
	var raw bytes.Buffer
	for _, u := range units {
		_ = binary.Write(&raw, binary.LittleEndian, u)
	}
	rdr := &utf16StreamReader{br: bufio.NewReader(&raw), order: binary.LittleEndian}
	decoded, err := io.ReadAll(rdr)
	if err != nil {
		t.Fatalf("utf16StreamReader ReadAll: %v", err)
	}
	if string(decoded) != "😀\uFFFD\uFFFDA" {
		t.Fatalf("unexpected UTF-16 surrogate decode: %q", string(decoded))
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
