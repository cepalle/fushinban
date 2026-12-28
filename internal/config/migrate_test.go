// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestLegacyShinken_DirectDropInLoadWorksNatively(t *testing.T) {
	legacyDir := filepath.Join("testdata", "legacy-shinken")
	cfg, res, err := LoadDirectory(legacyDir)
	if err != nil || !res.Valid {
		t.Fatalf("expected legacy Shinken 2.x config to load natively, err=%v errors=%+v", err, res.Errors)
	}

	// Verify interval_length=60 scaling (normal_check_interval 5 -> 5m, retry_check_interval 1 -> 1m).
	app01, ok := cfg.Hosts["app-01"]
	if !ok {
		t.Fatal("missing host app-01 (brace-on-next-line define block)")
	}
	if app01.CheckInterval != 5*time.Minute {
		t.Fatalf("expected app-01 CheckInterval=5m (5 * interval_length=60), got %s", app01.CheckInterval)
	}
	if app01.RetryInterval != 1*time.Minute {
		t.Fatalf("expected app-01 RetryInterval=1m, got %s", app01.RetryInterval)
	}
	if app01.BusinessImpact != domain.ImpactCritical {
		t.Fatalf("expected criticity 5 -> BusinessImpact 5, got %d", app01.BusinessImpact)
	}
	if app01.Notes != "Legacy storefront node migrated from Shinken 2.4" || app01.Coords2D != "100,200" {
		t.Fatalf("expected hostextinfo merged onto app-01, got notes=%q coords=%q", app01.Notes, app01.Coords2D)
	}

	// Verify Nagios holiday timeperiod multi-word date exceptions parsed cleanly!
	holidays, ok := cfg.TimePeriod["fr-holidays"]
	if !ok || len(holidays.Exceptions) != 3 {
		t.Fatalf("expected 3 parsed date exceptions in fr-holidays, got %+v", holidays.Exceptions)
	}

	// Verify transitive host-template service attachment (web-linux -> linux-server -> HTTP on app-01 & app-02).
	for _, host := range []string{"app-01", "app-02"} {
		if _, ok := cfg.Services[domain.ServiceKey{HostName: host, Description: "HTTP"}]; !ok {
			t.Fatalf("expected service HTTP expanded via host template linux-server onto %s", host)
		}
	}

	// Verify Shinken 2.x duplicate_foreach expansion!
	diskRoot, ok := cfg.Services[domain.ServiceKey{HostName: "app-01", Description: "Disk /"}]
	if !ok {
		t.Fatal("expected duplicate_foreach service 'Disk /' on app-01")
	}
	if diskRoot.CheckCommand != "check_nrpe_cmd!check_disk!/ 80 90" {
		t.Fatalf("unexpected duplicate_foreach CheckCommand: %q", diskRoot.CheckCommand)
	}
	if _, ok := cfg.Services[domain.ServiceKey{HostName: "app-01", Description: "Disk /var"}]; !ok {
		t.Fatal("expected duplicate_foreach service 'Disk /var' on app-01")
	}
	if _, ok := cfg.Services[domain.ServiceKey{HostName: "app-02", Description: "Disk /var"}]; ok {
		t.Fatal("app-02 did not declare /var in _DISKS and must not receive Disk /var")
	}

	// Verify classic Shinken 2.x "check_command bp_rule!..." extracted into Service.BPRule!
	sla, ok := cfg.Services[domain.ServiceKey{HostName: "app-01", Description: "App Cluster SLA"}]
	if !ok {
		t.Fatal("missing App Cluster SLA service")
	}
	if sla.CheckCommand != "" {
		t.Fatalf("expected bp_rule service CheckCommand cleared, got %q", sla.CheckCommand)
	}
	if sla.BPRule != "(app-01,HTTP | app-02,HTTP) & core-sw-01,SNMP Uptime" {
		t.Fatalf("unexpected extracted BPRule: %q", sla.BPRule)
	}
}

func TestLegacyNagios_NagiosCfgEntrypoint(t *testing.T) {
	dir := t.TempDir()
	nagiosCfg := `
interval_length=60
cfg_file=objects.cfg
`
	objectsCfg := `
define command {
    command_name check_tcp_custom
    command_line /usr/lib/nagios/plugins/check_tcp -H $HOSTADDRESS$ -p $ARG1$
}
define host {
    host_name             db-legacy
    address               10.1.2.3
    check_command         check_tcp_custom!5432
    normal_check_interval 2
    retry_check_interval  1
    max_check_attempts    3
}
`
	if err := os.WriteFile(filepath.Join(dir, "nagios.cfg"), []byte(nagiosCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "objects.cfg"), []byte(objectsCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	// Direct load works even without a 24x7 timeperiod defined!
	cfg, res, err := LoadDirectory(dir)
	if err != nil || !res.Valid {
		t.Fatalf("expected nagios.cfg directory to compile cleanly, err=%v errors=%+v", err, res.Errors)
	}
	if cfg.Hosts["db-legacy"].CheckInterval != 2*time.Minute {
		t.Fatalf("expected 2m check interval, got %s", cfg.Hosts["db-legacy"].CheckInterval)
	}

	// Auto-migrate detects format=nagios and converts plugin to builtin://check_tcp.
	rep, err := MigrateLegacyDirectory(dir, DefaultMigrateOptions())
	if err != nil {
		t.Fatalf("MigrateLegacyDirectory failed: %v", err)
	}
	if rep.SourceFormat != "nagios" {
		t.Fatalf("expected SourceFormat=nagios, got %q", rep.SourceFormat)
	}
	if !rep.Validation.Valid {
		t.Fatalf("expected migrated Nagios config valid, errors=%+v", rep.Validation.Errors)
	}
	if !strings.Contains(rep.CombinedCfg, "builtin://check_tcp -H $HOSTADDRESS$ -p $ARG1$") {
		t.Fatalf("expected check_tcp rewritten to builtin://check_tcp, got:\n%s", rep.CombinedCfg)
	}
}

func TestMigrateLegacyDirectory_FullShinken2ConversionAndWrite(t *testing.T) {
	legacyDir := filepath.Join("testdata", "legacy-shinken")
	rep, err := MigrateLegacyDirectory(legacyDir, DefaultMigrateOptions())
	if err != nil {
		t.Fatalf("MigrateLegacyDirectory failed: %v", err)
	}
	if rep.SourceFormat != "shinken-2.x" {
		t.Fatalf("expected SourceFormat=shinken-2.x, got %q", rep.SourceFormat)
	}
	if !rep.Validation.Valid {
		t.Fatalf("expected migrated config valid, errors=%+v", rep.Validation.Errors)
	}

	// Verify built-in plugin conversions.
	for _, want := range []string{
		"builtin://check_icmp -H $HOSTADDRESS$ -w 3000.0,80% -c 5000.0,100% -n 3",
		"builtin://check_http -H $HOSTADDRESS$ -u $ARG1$ -S",
		"builtin://check_tls -H $HOSTADDRESS$ -p 443 -w 30 -c 7",
		"builtin://check_tcp -H $HOSTADDRESS$ -p $ARG1$",
		"builtin://check_snmp -H $HOSTADDRESS$ -C $USER2$ -o 1.3.6.1.2.1.1.3.0 -l uptime",
		"builtin://check_nrpe -H $HOSTADDRESS$ -c $ARG1$ -a $ARG2$",
		"builtin://notify_smtp",
		"bp_rule             (app-01,HTTP | app-02,HTTP) & core-sw-01,SNMP Uptime",
		"check_interval",
		"5m",
		"business_impact",
	} {
		if !strings.Contains(rep.CombinedCfg, want) {
			t.Errorf("expected migrated CombinedCfg to contain %q\n---\n%s", want, rep.CombinedCfg)
		}
	}

	// Verify custom external plugin was preserved & warned about.
	if !strings.Contains(rep.CombinedCfg, "/opt/company/plugins/check_custom_oracle.sh") {
		t.Fatal("custom external plugin should be preserved unchanged")
	}
	foundCustomWarn := false
	foundPollerTagWarn := false
	for _, w := range rep.Warnings {
		if strings.Contains(w.Message, "check_custom_oracle.sh") {
			foundCustomWarn = true
		}
		if strings.Contains(w.Message, "poller_tag") {
			foundPollerTagWarn = true
		}
	}
	if !foundCustomWarn {
		t.Fatalf("expected warning for custom external plugin, got warnings=%+v", rep.Warnings)
	}
	if !foundPollerTagWarn {
		t.Fatalf("expected warning for legacy poller_tag, got warnings=%+v", rep.Warnings)
	}

	// Verify legacy modules were mapped in report (livestatus, webui2, pickle-retention-file, nsca).
	mappedModules := 0
	for _, c := range rep.Conversions {
		if c.Category == "module" && c.Severity == "mapped" {
			mappedModules++
		}
	}
	if mappedModules < 4 {
		t.Fatalf("expected at least 4 mapped legacy modules, got %d", mappedModules)
	}

	// Write migrated directory to disk and verify LoadDirectory compiles cleanly with exact intervals!
	outDir := t.TempDir()
	val, err := WriteMigratedDirectory(outDir, rep)
	if err != nil || !val.Valid {
		t.Fatalf("WriteMigratedDirectory validation failed: err=%v errors=%+v", err, val.Errors)
	}
	reloaded, _, err := LoadDirectory(outDir)
	if err != nil {
		t.Fatalf("reload migrated directory failed: %v", err)
	}
	if reloaded.Hosts["app-01"].CheckInterval != 5*time.Minute {
		t.Fatalf("expected reloaded migrated CheckInterval=5m, got %s", reloaded.Hosts["app-01"].CheckInterval)
	}
	if reloaded.Services[domain.ServiceKey{HostName: "app-01", Description: "App Cluster SLA"}].BPRule == "" {
		t.Fatal("expected migrated bp_rule preserved after disk round-trip")
	}
}

func TestLoadDirectory_NonUTF8Windows1252AndUTF16LEConfigs(t *testing.T) {
	dir := t.TempDir()

	// Write hosts.cfg in Windows-1252 (é=0xE9, è=0xE8) with CRLF.
	win1252Cfg := append(
		[]byte("define command {\r\n    command_name check_dummy\r\n    command_line builtin://check_dummy $ARG1$ $ARG2$\r\n}\r\n"+
			"define host {\r\n    host_name srv-fr-01\r\n    alias Serveur R"),
		[]byte{0xE9, 's', 'e', 'a', 'u', ' ', '-', ' ', 'S', 'y', 's', 't', 0xE8, 'm', 'e', '\r', '\n'}...,
	)
	win1252Cfg = append(win1252Cfg, []byte("    address 10.1.1.1\r\n    check_command check_dummy!0!OK\r\n}\r\n")...)
	if err := os.WriteFile(filepath.Join(dir, "hosts.cfg"), win1252Cfg, 0o600); err != nil {
		t.Fatal(err)
	}

	// Write services.cfg in UTF-16LE with BOM + CRLF (e.g. Windows PowerShell Out-File).
	u16Runes := utf16.Encode([]rune("define service {\r\n    host_name srv-fr-01\r\n    service_description Mémoire Système\r\n    check_command check_dummy!0!OK\r\n}\r\n"))
	utf16Cfg := []byte{0xFF, 0xFE}
	for _, r := range u16Runes {
		var b [2]byte
		binary.LittleEndian.PutUint16(b[:], r)
		utf16Cfg = append(utf16Cfg, b[:]...)
	}
	if err := os.WriteFile(filepath.Join(dir, "services.cfg"), utf16Cfg, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, res, err := LoadDirectory(dir)
	if err != nil || !res.Valid {
		t.Fatalf("expected Windows-1252 & UTF-16LE .cfg to load cleanly, err=%v errors=%+v", err, res.Errors)
	}
	if cfg.Hosts["srv-fr-01"].Alias != "Serveur Réseau - Système" {
		t.Fatalf("expected clean UTF-8 alias from Windows-1252 .cfg, got %q", cfg.Hosts["srv-fr-01"].Alias)
	}
	if _, ok := cfg.Services[domain.ServiceKey{HostName: "srv-fr-01", Description: "Mémoire Système"}]; !ok {
		t.Fatalf("expected UTF-16LE service 'Mémoire Système' to load, got keys=%v", cfg.Services)
	}
}
