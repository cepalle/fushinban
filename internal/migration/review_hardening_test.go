// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestPluginRewrite_UnknownFlagPreservesOriginalCommand(t *testing.T) {
	legacy := `
define command {
    command_name check_http_auth
    command_line /usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -a user:pass -u /admin
}
define command {
    command_name check_snmp_v3
    command_line /usr/lib/nagios/plugins/check_snmp -H $HOSTADDRESS$ -U readonly -o 1.3.6.1.2.1.1.3.0
}
define host {
    host_name h1
    address 10.0.0.1
    check_command check_http_auth
}
`
	rep, err := MigrateLegacyText("auth.cfg", legacy, DefaultMigrateOptions())
	if err != nil {
		t.Fatalf("MigrateLegacyText: %v", err)
	}
	if !strings.Contains(rep.CombinedCfg, "/usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -a user:pass -u /admin") {
		t.Fatalf("expected check_http -a preserved unchanged, got:\n%s", rep.CombinedCfg)
	}
	if !strings.Contains(rep.CombinedCfg, "/usr/lib/nagios/plugins/check_snmp -H $HOSTADDRESS$ -U readonly -o 1.3.6.1.2.1.1.3.0") {
		t.Fatalf("expected check_snmp -U preserved unchanged, got:\n%s", rep.CombinedCfg)
	}
	var warnHTTP, warnSNMP bool
	for _, w := range rep.Warnings {
		if strings.Contains(w.Message, `"-a"`) && strings.Contains(w.Object, "check_http_auth") {
			warnHTTP = true
		}
		if strings.Contains(w.Message, `"-U"`) && strings.Contains(w.Object, "check_snmp_v3") {
			warnSNMP = true
		}
	}
	if !warnHTTP || !warnSNMP {
		t.Fatalf("expected unsupported-flag warnings for -a and -U, got warnings=%+v", rep.Warnings)
	}
}

func TestPluginRewrite_CheckHTTPHeaderFlagNotRewrittenToInsecureTLS(t *testing.T) {
	legacy := `
define command {
    command_name check_http_hdr_short
    command_line /usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -S -k "X-Custom: 1" -u /health
}
define command {
    command_name check_http_hdr_attached
    command_line /usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -S -kX-Custom:1 -u /health
}
define command {
    command_name check_http_hdr_long
    command_line /usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -S --header="X-Custom: 1" -u /health
}
define host {
    host_name h1
    address 10.0.0.1
    check_command check_http_hdr_short
}
`
	rep, err := MigrateLegacyText("http_hdr.cfg", legacy, DefaultMigrateOptions())
	if err != nil {
		t.Fatalf("MigrateLegacyText: %v", err)
	}
	if strings.Contains(rep.CombinedCfg, "builtin://check_http") {
		t.Fatalf("expected check_http with -k/--header NOT rewritten to builtin://check_http, got:\n%s", rep.CombinedCfg)
	}
	for _, want := range []string{
		`/usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -S -k "X-Custom: 1" -u /health`,
		`/usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -S -kX-Custom:1 -u /health`,
		`/usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -S --header="X-Custom: 1" -u /health`,
	} {
		if !strings.Contains(rep.CombinedCfg, want) {
			t.Fatalf("expected command preserved unchanged (%s), got:\n%s", want, rep.CombinedCfg)
		}
	}
	warned := make(map[string]bool)
	for _, w := range rep.Warnings {
		if strings.Contains(w.Message, "-k/--header") && strings.Contains(w.Message, "header") {
			warned[w.Object] = true
		}
	}
	for _, name := range []string{"check_http_hdr_short", "check_http_hdr_attached", "check_http_hdr_long"} {
		found := false
		for obj := range warned {
			if strings.Contains(obj, name) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected explicit -k/--header warning for %s, got warnings=%+v", name, rep.Warnings)
		}
	}
}

func TestRenderer_ModulesPreservedDefaultIntervalMergeGroupsAndSubSecond(t *testing.T) {
	legacy := `
define command {
    command_name ok
    command_line /usr/lib/nagios/plugins/check_dummy 0 OK
}
define scheduler {
    scheduler_name sched-1
    modules        livestatus,retention
}
define host {
    host_name      h1
    address        10.0.0.1
    check_command  ok
    check_interval 5
    retry_interval 0.005
    hostgroups     grp-a
    hostgroup_name grp-b
    contactgroups  cg-a
    contact_groups cg-b
}
`
	opts := DefaultMigrateOptions()
	opts.IncludeSatellites = true
	rep, err := MigrateLegacyText("nagios.cfg", legacy, opts)
	if err != nil {
		t.Fatalf("MigrateLegacyText: %v", err)
	}
	if rep.SourceFormat != "shinken-2.x" || rep.IntervalLength != 60 {
		t.Fatalf("expected legacy default interval_length=60 (format=shinken-2.x due to scheduler block), got format=%q il=%d", rep.SourceFormat, rep.IntervalLength)
	}
	for _, want := range []string{
		"modules",
		"livestatus,retention",
		"check_interval",
		"5m",
		"300ms",
		"grp-a,grp-b",
		"cg-a,cg-b",
	} {
		if !strings.Contains(rep.CombinedCfg, want) {
			t.Errorf("expected migrated config to contain %q\n%s", want, rep.CombinedCfg)
		}
	}
	if got := scaleIntervalValue("0.5", 1); got != "0.5" {
		t.Fatalf("unexpected scaleIntervalValue(0.5, 1)=%q", got)
	}
	if got := scaleIntervalValue("0.005", 60); got != "300ms" {
		t.Fatalf("unexpected scaleIntervalValue(0.005, 60)=%q", got)
	}
	if got := scaleIntervalValue("0.00001", 10); got != "100µs" {
		t.Fatalf("unexpected scaleIntervalValue(0.00001, 10)=%q", got)
	}
}

func TestWriteMigratedDirectory_RejectsSymlinkTarget(t *testing.T) {
	outDir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "victim.cfg")
	if err := os.WriteFile(outside, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(outDir, "shinken.cfg")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	rep := &MigrationReport{Files: []MigratedFile{{Path: "shinken.cfg", Content: "overwritten"}}}
	if _, err := WriteMigratedDirectory(outDir, rep); err == nil {
		t.Fatal("expected WriteMigratedDirectory to reject symlink target")
	}
	got, _ := os.ReadFile(outside)
	if string(got) != "original" {
		t.Fatalf("symlink victim was modified: %q", string(got))
	}
}

func TestImportLogs_RetentionUnclosedAndStableMissingTimestamps(t *testing.T) {
	dir := t.TempDir()
	t1 := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(3 * time.Hour)
	ts := t1.Unix()

	logContent := "" +
		"[" + strconv.FormatInt(ts, 10) + "] HOST NOTIFICATION: alice;h1;FLAPPINGSTART (DOWN);notify;msg\n" +
		"[" + strconv.FormatInt(ts+1, 10) + "] HOST NOTIFICATION: alice;h1;FLAPPINGSTOP (UP);notify;msg\n" +
		"[" + strconv.FormatInt(ts+2, 10) + "] SERVICE NOTIFICATION: bob;h1;HTTP;DOWNTIMESTART (OK);notify;msg\n" +
		"[" + strconv.FormatInt(ts+3, 10) + "] SERVICE NOTIFICATION: bob;h1;HTTP;ACKNOWLEDGEMENT (OK);notify;msg\n" +
		"[" + strconv.FormatInt(ts+4, 10) + "] SERVICE NOTIFICATION: bob;h1;HTTP;RECOVERY (OK);notify;msg\n" +
		"[" + strconv.FormatInt(ts+5, 10) + "] HOST NOTIFICATION: alice;h1;BACKUP;notify;msg\n"

	// Unclosed final host block + downtime missing start_time.
	retContent := `hostdowntime {
	host_name=h1
	author=alice
	comment=no-start-time
}
host {
	host_name=unclosed-host
	current_state=0
`
	perfContent := "DATATYPE::SERVICEPERFDATA\tHOSTNAME::h1\tSERVICEDESC::HTTP\tSERVICEPERFDATA::time=12ms\n"

	logPath := filepath.Join(dir, "nagios.log")
	retPath := filepath.Join(dir, "retention.dat")
	perfPath := filepath.Join(dir, "perfdata.log")
	if err := os.WriteFile(logPath, []byte(logContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(retPath, []byte(retContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(perfPath, []byte(perfContent), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	st := memory.New()
	rep1, err := ImportLegacyDataWithTime(ctx, st, LegacyDataImportOptions{
		RetentionFile: retPath,
		LogFiles:      []string{logPath},
		PerfdataFiles: []string{perfPath},
	}, t1)
	if err != nil {
		t.Fatalf("import 1 failed: %v", err)
	}
	if rep1.HostsImported != 1 {
		t.Fatalf("expected unclosed final host block flushed at EOF, got %+v", rep1)
	}
	if _, err := ImportLegacyDataWithTime(ctx, st, LegacyDataImportOptions{
		RetentionFile: retPath,
		PerfdataFiles: []string{perfPath},
	}, t2); err != nil {
		t.Fatalf("import 2 failed: %v", err)
	}

	// Downtime missing start_time must deduplicate across runs with different `now`.
	dts, _ := st.ListDowntimes(ctx, "h1", "", false)
	if len(dts) != 1 {
		t.Fatalf("expected stable downtime ID when start_time missing (1 row), got %d: %+v", len(dts), dts)
	}
	// Perfdata missing TIMET must deduplicate across runs with different `now`.
	stats, _ := st.GetRetentionStats(ctx)
	if stats.PerfdataRows != 1 {
		t.Fatalf("expected 1 deduplicated perfdata row across runs without TIMET, got %d", stats.PerfdataRows)
	}

	notifs, _ := st.ListNotifications(ctx, store.HistoryFilter{HostName: "h1", Limit: 20})
	byState := make(map[string]domain.NotificationType, len(notifs))
	for _, n := range notifs {
		byState[n.State] = n.NotificationType
	}
	wantTypes := map[string]domain.NotificationType{
		"FLAPPINGSTART (DOWN)": domain.NotificationFlappingStart,
		"FLAPPINGSTOP (UP)":    domain.NotificationFlappingStop,
		"DOWNTIMESTART (OK)":   domain.NotificationDowntimeStart,
		"ACKNOWLEDGEMENT (OK)": domain.NotificationAcknowledgement,
		"RECOVERY (OK)":        domain.NotificationRecovery,
		"BACKUP":               domain.NotificationProblem,
	}
	for state, want := range wantTypes {
		if got := byState[state]; got != want {
			t.Errorf("notification state %q classified as %q, want %q", state, got, want)
		}
	}
}

func TestPluginRewrite_FixPass2EdgeCases(t *testing.T) {
	// 1. check_snmp -v must NOT swallow -H.
	after, conv, warn := convertLegacyCommandLine("command:snmp_v", `/usr/lib/nagios/plugins/check_snmp -v -H 10.0.0.1 -C public -o 1.3.6.1.2.1.1.3.0`)
	if conv == nil || warn != nil || !strings.Contains(after, "-H 10.0.0.1") {
		t.Fatalf("expected check_snmp -v to preserve -H 10.0.0.1: after=%q conv=%+v warn=%+v", after, conv, warn)
	}

	// 2. check_snmp -P 3 / --protocol=3 preserved unchanged with explicit warning.
	for _, cmd := range []string{
		`/usr/lib/nagios/plugins/check_snmp -H 10.0.0.1 -P 3 -o 1.3.6.1.2.1.1.3.0`,
		`/usr/lib/nagios/plugins/check_snmp -H 10.0.0.1 --protocol=3 -o 1.3.6.1.2.1.1.3.0`,
	} {
		after, conv, warn := convertLegacyCommandLine("command:snmp_v3", cmd)
		if conv != nil || warn == nil || after != cmd || !strings.Contains(warn.Message, "SNMPv3") {
			t.Fatalf("expected SNMPv3 preserved+warned for %q: after=%q conv=%+v warn=%+v", cmd, after, conv, warn)
		}
	}

	// 3. check_dns -s and check_nrpe -3 emit explicit warnings.
	afterDNS, convDNS, warnDNS := convertLegacyCommandLine("command:dns", `/usr/lib/nagios/plugins/check_dns -H example.com -s 8.8.8.8`)
	if convDNS == nil || warnDNS == nil || !strings.Contains(warnDNS.Message, "-s/--server") || !strings.HasPrefix(afterDNS, "builtin://check_dns") {
		t.Fatalf("expected check_dns -s warning: after=%q conv=%+v warn=%+v", afterDNS, convDNS, warnDNS)
	}
	afterNRPE, convNRPE, warnNRPE := convertLegacyCommandLine("command:nrpe3", `/usr/lib/nagios/plugins/check_nrpe -H 10.0.0.1 -3 -c check_load`)
	if convNRPE == nil || warnNRPE == nil || !strings.Contains(warnNRPE.Message, "-3") || !strings.HasPrefix(afterNRPE, "builtin://check_nrpe") {
		t.Fatalf("expected check_nrpe -3 warning: after=%q conv=%+v warn=%+v", afterNRPE, convNRPE, warnNRPE)
	}

	// 4. Mail-pipe heuristic must NOT rewrite log-file or check_mailq pipelines.
	for _, cmd := range []string{
		`/usr/bin/grep err /var/log/mail.log | wc -l`,
		`/usr/lib/nagios/plugins/check_mailq -w 10 | grep mail`,
	} {
		after, conv, _ := convertLegacyCommandLine("command:not_mail", cmd)
		if after == "builtin://notify_smtp" || conv != nil {
			t.Fatalf("false positive mail rewrite for %q -> %q", cmd, after)
		}
	}
	for _, cmd := range []string{
		`/usr/bin/printf "%b" "Host" | /usr/bin/mail -s "Alert" ops@example.com`,
		`echo hi | mailx -s "Alert" ops@example.com`,
		`echo hi | /usr/sbin/sendmail -t`,
	} {
		after, conv, _ := convertLegacyCommandLine("command:mail", cmd)
		if after != "builtin://notify_smtp" || conv == nil {
			t.Fatalf("expected mail pipeline rewrite for %q, got %q", cmd, after)
		}
	}

	// 5. Inline value on boolean flag (--ssl=1.2) and dangling takeArg flag (-H) preserved with warning.
	for _, cmd := range []string{
		`/usr/lib/nagios/plugins/check_http -H 10.0.0.1 --ssl=1.2 -u /health`,
		`/usr/lib/nagios/plugins/check_http -u /health -H`,
	} {
		after, conv, warn := convertLegacyCommandLine("command:badflag", cmd)
		if conv != nil || warn == nil || after != cmd {
			t.Fatalf("expected %q preserved+warned, got after=%q conv=%+v warn=%+v", cmd, after, conv, warn)
		}
	}

	// 6. formatCommandArgs escapes backslash before quote so SplitCommandLine round-trips trailing \ and \".
	orig := []string{`foo bar\`, `say "hi"`, `both "\`}
	formatted := formatCommandArgs(orig)
	got, err := macro.SplitCommandLine(formatted)
	if err != nil {
		t.Fatalf("SplitCommandLine(%q) failed: %v", formatted, err)
	}
	if len(got) != len(orig) {
		t.Fatalf("round-trip len mismatch: formatted=%q got=%#v want=%#v", formatted, got, orig)
	}
	for i := range orig {
		if got[i] != orig[i] {
			t.Fatalf("round-trip[%d] mismatch: formatted=%q got=%#v want=%#v", i, formatted, got, orig)
		}
	}
}
