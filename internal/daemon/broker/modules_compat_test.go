// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func mustBrok(t *testing.T, seq uint64, typ domain.BrokType, ts time.Time, payload any) domain.Brok {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal brok %s: %v", typ, err)
	}
	return domain.Brok{
		Seq:       seq,
		Type:      typ,
		Timestamp: ts,
		Source:    "scheduler-1",
		Payload:   raw,
	}
}

func TestStatusDatModule_FormatAndLifecycle(t *testing.T) {
	dir := t.TempDir()
	outPath := filepath.Join(dir, "status.dat")
	fixedNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	lastCheck := fixedNow.Add(-30 * time.Second)
	dtStart := fixedNow.Add(-10 * time.Minute)
	dtEnd := fixedNow.Add(50 * time.Minute)

	mod := &statusDatModule{nowFn: func() time.Time { return fixedNow }}
	if err := mod.Init(context.Background(), map[string]any{
		"path":     outPath,
		"interval": "10s",
		"version":  "shinken-go-test",
	}); err != nil {
		t.Fatalf("init status-dat: %v", err)
	}

	initPayload := domain.InitialSyncPayload{
		SchedulerName: "scheduler-1",
		Hosts: []domain.HostStatus{{
			Name:                 "web-1",
			State:                domain.HostUp,
			StateType:            domain.StateHard,
			Attempt:              1,
			MaxAttempts:          3,
			LastCheck:            &lastCheck,
			ActiveChecksEnabled:  true,
			PassiveChecksEnabled: true,
			NotificationsEnabled: true,
			Output:               "PING OK\nignored newline",
			LongOutput:           "line1\nline2",
			PerfdataRaw:          "rta=1.2ms;100;500;0;",
		}},
		Services: []domain.ServiceStatus{{
			HostName:            "web-1",
			Description:         "HTTP",
			DisplayName:         "HTTP Check",
			State:               domain.ServiceWarning,
			StateType:           domain.StateSoft,
			Attempt:             1,
			MaxAttempts:         3,
			LastCheck:           &lastCheck,
			ActiveChecksEnabled: true,
			Output:              "HTTP WARNING",
			PerfdataRaw:         "time=0.45s;0.3;1.0;0;",
		}},
		Downtimes: []domain.Downtime{{
			ID:         "dt-1",
			ObjectType: domain.ObjectHost,
			HostName:   "web-1",
			Author:     "alice",
			Comment:    "patch window",
			StartTime:  dtStart,
			EndTime:    dtEnd,
			Active:     true,
			CreatedAt:  fixedNow,
		}},
		Comments: []domain.Comment{{
			ID:          "cmt-1",
			ObjectType:  domain.ObjectService,
			HostName:    "web-1",
			ServiceDesc: "HTTP",
			Author:      "bob",
			Content:     "investigating",
			Persistent:  true,
			CreatedAt:   fixedNow,
		}},
	}
	if err := mod.HandleBroks(context.Background(), []domain.Brok{
		mustBrok(t, 1, domain.BrokInitialSync, fixedNow, initPayload),
	}); err != nil {
		t.Fatalf("HandleBroks initial sync: %v", err)
	}

	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read status.dat: %v", err)
	}
	content := string(raw)
	for _, want := range []string{
		"info {",
		"version=shinken-go-test",
		"programstatus {",
		"hoststatus {",
		"host_name=web-1",
		"plugin_output=PING OK ignored newline",
		"long_plugin_output=line1\\nline2",
		"servicestatus {",
		"service_description=HTTP",
		"display_name=HTTP Check",
		"hostdowntime {",
		"comment=patch window",
		"servicecomment {",
		"comment_data=investigating",
		"persistent=1",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("status.dat missing %q\ncontent:\n%s", want, content)
		}
	}

	// Update within throttle interval -> flushed on Close().
	fixedNow = fixedNow.Add(2 * time.Second)
	if err := mod.HandleBroks(context.Background(), []domain.Brok{
		mustBrok(t, 2, domain.BrokCommentDelete, fixedNow, map[string]string{"id": "cmt-1"}),
		mustBrok(t, 3, domain.BrokDowntime, fixedNow, domain.Downtime{ID: "dt-1", Active: false, Cancelled: true}),
	}); err != nil {
		t.Fatalf("HandleBroks updates: %v", err)
	}
	if err := mod.Close(); err != nil {
		t.Fatalf("Close status-dat: %v", err)
	}
	raw2, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read status.dat after close: %v", err)
	}
	if strings.Contains(string(raw2), "servicecomment {") || strings.Contains(string(raw2), "hostdowntime {") {
		t.Fatalf("expected deleted comment and cancelled downtime to be removed on Close flush:\n%s", string(raw2))
	}
}

func TestNagiosLogModule_FormatsAndRotation(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "nagios.log")
	ts := time.Unix(1700000000, 0).UTC()

	mod := &nagiosLogModule{name: "simple-log"}
	if err := mod.Init(context.Background(), map[string]any{"path": logPath}); err != nil {
		t.Fatalf("init nagios-log: %v", err)
	}
	defer func() { _ = mod.Close() }()

	broks := []domain.Brok{
		mustBrok(t, 1, domain.BrokStateHistory, ts, domain.StateHistoryEntry{
			ObjectType: domain.ObjectHost,
			HostName:   "db-1",
			State:      "DOWN",
			StateType:  domain.StateHard,
			Attempt:    3,
			Output:     "timeout\nline2",
			OccurredAt: ts,
		}),
		mustBrok(t, 2, domain.BrokStateHistory, ts, domain.StateHistoryEntry{
			ObjectType:  domain.ObjectService,
			HostName:    "db-1",
			ServiceDesc: "PG;Main",
			State:       "CRITICAL",
			StateType:   domain.StateSoft,
			Attempt:     1,
			Output:      "conn refused",
			OccurredAt:  ts,
		}),
		mustBrok(t, 3, domain.BrokNotification, ts, domain.NotificationLogEntry{
			ObjectType:       domain.ObjectHost,
			HostName:         "db-1",
			NotificationType: domain.NotificationProblem,
			State:            "DOWN",
			ContactName:      "alice",
			CommandName:      "notify-host-by-email",
			Output:           "host down",
			OccurredAt:       ts,
		}),
		mustBrok(t, 4, domain.BrokNotification, ts, domain.NotificationLogEntry{
			ObjectType:       domain.ObjectService,
			HostName:         "db-1",
			ServiceDesc:      "PG",
			NotificationType: domain.NotificationRecovery,
			State:            "OK",
			ContactName:      "bob",
			CommandName:      "notify-service-by-email",
			Output:           "recovered",
			OccurredAt:       ts,
		}),
		mustBrok(t, 5, domain.BrokDowntime, ts, domain.Downtime{
			ID:          "dt-1",
			ObjectType:  domain.ObjectService,
			HostName:    "db-1",
			ServiceDesc: "PG",
			Comment:     "upgrade",
			Active:      true,
		}),
		mustBrok(t, 6, domain.BrokAcknowledgement, ts, domain.Acknowledgement{
			ID:         "ack-1",
			ObjectType: domain.ObjectHost,
			HostName:   "db-1",
			Author:     "ops",
			Comment:    "on it",
			Sticky:     true,
			Persistent: true,
			Notify:     true,
			Active:     true,
			CreatedAt:  ts,
		}),
	}
	if err := mod.HandleBroks(context.Background(), broks); err != nil {
		t.Fatalf("HandleBroks nagios-log: %v", err)
	}
	if err := mod.Close(); err != nil {
		t.Fatalf("Close nagios-log: %v", err)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read nagios.log: %v", err)
	}
	got := string(raw)
	for _, want := range []string{
		"[1700000000] HOST ALERT: db-1;DOWN;HARD;3;timeout line2",
		"[1700000000] SERVICE ALERT: db-1;PG:Main;CRITICAL;SOFT;1;conn refused",
		"[1700000000] HOST NOTIFICATION: alice;db-1;DOWN;notify-host-by-email;host down",
		"[1700000000] SERVICE NOTIFICATION: bob;db-1;PG;RECOVERY (OK);notify-service-by-email;recovered",
		"[1700000000] SERVICE DOWNTIME ALERT: db-1;PG;STARTED;upgrade",
		"[1700000000] EXTERNAL COMMAND: ACKNOWLEDGE_HOST_PROBLEM;db-1;2;1;1;ops;on it",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("nagios.log missing %q\ngot:\n%s", want, got)
		}
	}

	// Verify bounded rotation.
	rotMod := &nagiosLogModule{name: "nagios-log"}
	rotPath := filepath.Join(dir, "rot.log")
	if err := rotMod.Init(context.Background(), map[string]any{"path": rotPath, "max_bytes": 120}); err != nil {
		t.Fatalf("init rotating nagios-log: %v", err)
	}
	for i := range 5 {
		if err := rotMod.HandleBroks(context.Background(), []domain.Brok{
			mustBrok(t, uint64(i+1), domain.BrokStateHistory, ts, domain.StateHistoryEntry{
				ObjectType: domain.ObjectHost,
				HostName:   "host-rotation-test",
				State:      "DOWN",
				StateType:  domain.StateHard,
				Attempt:    i + 1,
				Output:     "sample alert output payload to trigger rotation",
				OccurredAt: ts,
			}),
		}); err != nil {
			t.Fatalf("rotate HandleBroks: %v", err)
		}
	}
	_ = rotMod.Close()
	if _, err := os.Stat(rotPath + ".1"); err != nil {
		t.Fatalf("expected rotated backup file %s.1: %v", rotPath, err)
	}
}

func TestPerfdataFileModule_Modes(t *testing.T) {
	dir := t.TempDir()
	ts := time.Unix(1700000123, 0).UTC()
	warn := 80.0
	crit := 95.0
	minV := 0.0
	maxV := 100.0
	brok := mustBrok(t, 1, domain.BrokPerfdata, ts, domain.PerfdataBatchPayload{
		Points: []domain.PerfdataPoint{
			{Time: ts, HostName: "web-1", ServiceDesc: "CPU", Metric: "user", Value: 42.5, UOM: "%", Warn: &warn, Crit: &crit, Min: &minV, Max: &maxV},
			{Time: ts, HostName: "web-1", ServiceDesc: "CPU", Metric: "sys", Value: 3.2, UOM: "%"},
			{Time: ts, HostName: "web-1", Metric: "rta\tbad", Value: 1.5, UOM: "ms"},
		},
	})

	svcPath := filepath.Join(dir, "service-perfdata")
	svcMod := &perfdataFileModule{name: "service-perfdata", mode: "service"}
	if err := svcMod.Init(context.Background(), map[string]any{"path": svcPath}); err != nil {
		t.Fatalf("init service-perfdata: %v", err)
	}
	if err := svcMod.HandleBroks(context.Background(), []domain.Brok{brok}); err != nil {
		t.Fatalf("handle service-perfdata: %v", err)
	}
	_ = svcMod.Close()
	svcRaw, err := os.ReadFile(svcPath)
	if err != nil {
		t.Fatalf("read service-perfdata: %v", err)
	}
	wantSvc := "DATATYPE::SERVICEPERFDATA\tTIMET::1700000123\tHOSTNAME::web-1\tSERVICEDESC::CPU\tSERVICEPERFDATA::'user'=42.5%;80;95;0;100 'sys'=3.2%;;;;"
	if !strings.Contains(string(svcRaw), wantSvc) {
		t.Errorf("service-perfdata mismatch:\ngot:  %q\nwant: %q", string(svcRaw), wantSvc)
	}
	if strings.Contains(string(svcRaw), "HOSTPERFDATA") {
		t.Errorf("service-perfdata should not contain host perfdata: %q", string(svcRaw))
	}

	hostPath := filepath.Join(dir, "host-perfdata")
	hostMod := &perfdataFileModule{name: "host-perfdata", mode: "host"}
	if err := hostMod.Init(context.Background(), map[string]any{"path": hostPath}); err != nil {
		t.Fatalf("init host-perfdata: %v", err)
	}
	if err := hostMod.HandleBroks(context.Background(), []domain.Brok{brok}); err != nil {
		t.Fatalf("handle host-perfdata: %v", err)
	}
	_ = hostMod.Close()
	hostRaw, err := os.ReadFile(hostPath)
	if err != nil {
		t.Fatalf("read host-perfdata: %v", err)
	}
	wantHost := "DATATYPE::HOSTPERFDATA\tTIMET::1700000123\tHOSTNAME::web-1\tHOSTPERFDATA::'rta bad'=1.5ms;;;;"
	if !strings.Contains(string(hostRaw), wantHost) {
		t.Errorf("host-perfdata mismatch:\ngot:  %q\nwant: %q", string(hostRaw), wantHost)
	}
	if strings.Contains(string(hostRaw), "SERVICEPERFDATA") {
		t.Errorf("host-perfdata should not contain service perfdata: %q", string(hostRaw))
	}
}

func TestSyslogModule_UDPAndTCP(t *testing.T) {
	ts := time.Unix(1700000200, 0).UTC()
	brok := mustBrok(t, 1, domain.BrokStateHistory, ts, domain.StateHistoryEntry{
		ObjectType:  domain.ObjectService,
		HostName:    "api-1",
		ServiceDesc: "HTTP",
		State:       "CRITICAL",
		StateType:   domain.StateHard,
		Attempt:     3,
		Output:      "502 bad gateway",
		OccurredAt:  ts,
	})

	// UDP RFC 5424
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	defer func() { _ = pc.Close() }()

	udpMod := &syslogModule{}
	if err := udpMod.Init(context.Background(), map[string]any{
		"network":  "udp",
		"addr":     pc.LocalAddr().String(),
		"format":   "rfc5424",
		"facility": 16,
		"app_name": "shinken-test",
		"hostname": "broker-1",
	}); err != nil {
		t.Fatalf("init syslog udp: %v", err)
	}
	defer func() { _ = udpMod.Close() }()

	if err := udpMod.HandleBroks(context.Background(), []domain.Brok{brok}); err != nil {
		t.Fatalf("send syslog udp: %v", err)
	}
	_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 2048)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("read udp syslog: %v", err)
	}
	gotUDP := string(buf[:n])
	// facility 16 (local0) * 8 + severity 3 (err) = 131
	if !strings.HasPrefix(gotUDP, "<131>1 ") || !strings.Contains(gotUDP, "broker-1 shinken-test") || !strings.Contains(gotUDP, "SERVICE ALERT: api-1;HTTP;CRITICAL;HARD;3;502 bad gateway") {
		t.Fatalf("unexpected RFC5424 UDP message: %q", gotUDP)
	}

	// TCP RFC 3164
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	defer func() { _ = ln.Close() }()

	gotTCPCh := make(chan string, 1)
	go func() {
		conn, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		line, _ := bufio.NewReader(conn).ReadString('\n')
		gotTCPCh <- line
	}()

	tcpMod := &syslogModule{}
	if err := tcpMod.Init(context.Background(), map[string]any{
		"network":  "tcp",
		"addr":     ln.Addr().String(),
		"format":   "rfc3164",
		"facility": 16,
		"app_name": "shinken-tcp",
		"hostname": "broker-2",
	}); err != nil {
		t.Fatalf("init syslog tcp: %v", err)
	}
	defer func() { _ = tcpMod.Close() }()

	if err := tcpMod.HandleBroks(context.Background(), []domain.Brok{brok}); err != nil {
		t.Fatalf("send syslog tcp: %v", err)
	}
	select {
	case gotTCP := <-gotTCPCh:
		if !strings.HasPrefix(gotTCP, "<131>") || !strings.Contains(gotTCP, "broker-2 shinken-tcp[") || !strings.Contains(gotTCP, "502 bad gateway") {
			t.Fatalf("unexpected RFC3164 TCP message: %q", gotTCP)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for TCP syslog message")
	}
}

func TestCompatModulesRegisteredAndEnabledViaBroker(t *testing.T) {
	dir := t.TempDir()
	d, err := New(Options{
		Name:    "broker-compat-test",
		Realm:   "All",
		Address: "127.0.0.1",
		Port:    7772,
		EnabledModules: []string{
			"status-dat",
			"nagios-log",
			"simple-log",
			"perfdata-file",
			"service-perfdata",
			"host-perfdata",
			"syslog",
		},
		ModuleConfigs: map[string]map[string]any{
			"status-dat":       {"path": filepath.Join(dir, "status.dat")},
			"nagios-log":       {"path": filepath.Join(dir, "nagios.log")},
			"simple-log":       {"path": filepath.Join(dir, "simple.log")},
			"perfdata-file":    {"path": filepath.Join(dir, "perf.log")},
			"service-perfdata": {"path": filepath.Join(dir, "svc-perf.log")},
			"host-perfdata":    {"path": filepath.Join(dir, "host-perf.log")},
			"syslog":           {"network": "udp", "addr": "127.0.0.1:1514"},
		},
	})
	if err != nil {
		t.Fatalf("New broker: %v", err)
	}
	defer d.CloseModules()

	got := d.Modules()
	for _, want := range []string{"host-perfdata", "nagios-log", "perfdata-file", "service-perfdata", "simple-log", "status-dat", "syslog"} {
		found := false
		for _, m := range got {
			if m == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected module %q to be enabled, got %v", want, got)
		}
	}
}
