// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func compiled(t *testing.T, text string) (*CompiledConfig, ValidationResult) {
	t.Helper()
	raw, err := ParseText("nagios.cfg", text)
	if err != nil {
		t.Fatal(err)
	}
	cfg, res, err := Compile(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Valid {
		t.Fatalf("invalid: %+v", res.Errors)
	}
	return cfg, res
}

const nagiosPeople = `
define command {
    command_name c
    command_line builtin://dummy 0 ok
}
define contact {
    contact_name alice
}
define contact {
    contact_name bob
}
define contact {
    contact_name carol
}
define contactgroup {
    contactgroup_name admins
    members           carol
}
`

func wantNames(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if got = slices.Sorted(slices.Values(got)); !slices.Equal(got, want) {
		t.Errorf("%s: got %q, want %q", what, got, want)
	}
}

// Contacts of groups are new in Nagios 4.6.
func TestContactsOfGroupsHearOfTheirMembers(t *testing.T) {
	cfg, _ := compiled(t, nagiosPeople+`
define hostgroup {
    hostgroup_name web
    contacts       bob
    contact_groups admins
}
define servicegroup {
    servicegroup_name sites
    contacts          carol
}
define host {
    host_name     h
    hostgroups    web
    check_command c
    contacts      alice
}
define host {
    host_name     other
    check_command c
    contacts      alice
}
define service {
    host_name           h
    service_description own
    check_command       c
    contacts            alice
    servicegroups       sites
}
define service {
    host_name           h
    service_description inherits
    check_command       c
}
`)
	wantNames(t, "host in the group", cfg.Hosts["h"].Contacts, "alice", "bob")
	wantNames(t, "groups of the host", cfg.Hosts["h"].ContactGroups, "admins")
	wantNames(t, "host out of the group", cfg.Hosts["other"].Contacts, "alice")
	wantNames(t, "service with its own contacts", cfg.Services[domain.ServiceKey{HostName: "h", Description: "own"}].Contacts, "alice", "carol")
	wantNames(t, "service with those of its host", cfg.Services[domain.ServiceKey{HostName: "h", Description: "inherits"}].Contacts, "alice", "bob")
}

func TestEscalationWithoutContactsTellsThoseOfTheObject(t *testing.T) {
	cfg, _ := compiled(t, nagiosPeople+`
define host {
    host_name     h
    check_command c
    contacts      alice
}
define hostescalation {
    host_name             h
    first_notification    2
    last_notification     3
    notification_interval 5
}
define hostescalation {
    host_name             h
    first_notification    4
    last_notification     0
    notification_interval 5
    contacts              +bob
}
define hostescalation {
    host_name             h
    first_notification    9
    last_notification     0
    notification_interval 5
    contacts              carol
}
`)
	want := map[int][]string{2: {"alice"}, 4: {"alice", "bob"}, 9: {"carol"}}
	if len(cfg.HostEscs) != len(want) {
		t.Fatalf("got %d escalations: %+v", len(cfg.HostEscs), cfg.HostEscs)
	}
	for _, e := range cfg.HostEscs {
		wantNames(t, "escalation", e.Contacts, want[e.FirstNotification]...)
	}
}

func TestOtherNamesOfDirectives(t *testing.T) {
	cfg, res := compiled(t, nagiosPeople+`
define hostgroup {
    hostgroup_name web
}
define host {
    host_name            h
    host_groups          web
    checks_enabled       0
    obsess               0
    event_handler        c
    event_handler_period nights
    check_command        c
}
define timeperiod {
    timeperiod_name nights
    monday          00:00-06:00
}
define service {
    hostgroup            web
    description          s
    check_command        c
    event_handler_period nights
}
`)
	h, s := cfg.Hosts["h"], cfg.Services[domain.ServiceKey{HostName: "h", Description: "s"}]
	if h.ActiveChecksEnabled || h.ObsessOver || h.EventHandlerPeriod != "nights" || !slices.Contains(h.HostGroups, "web") {
		t.Errorf("host: %+v", h)
	}
	if s.EventHandlerPeriod != "nights" || !s.ObsessOver {
		t.Errorf("service: %+v", s)
	}
	for _, w := range res.Warnings {
		if strings.Contains(w.Message, "unknown") || strings.Contains(w.Message, "no effect") {
			t.Errorf("unexpected warning: %+v", w)
		}
	}
}

func TestMainFileNamesFilesAndPerfdata(t *testing.T) {
	cfg, res := compiled(t, `
status_file=/var/status.dat
object_cache_file=/var/objects.cache
command_file=/var/rw/nagios.cmd
log_archive_path=/var/archives
query_socket=/var/rw/nagios.qh
website_url=https://nagios.example
use_large_installation_tweaks=1
ocsp_timeout=7
ochp_timeout=8
perfdata_timeout=9
freshness_check_interval=45
retention_scheduling_horizon=600
time_change_threshold=900
log_current_states=0
host_perfdata_command=c
host_perfdata_process_empty_results=0
service_perfdata_file=/var/perf.dat
service_perfdata_file_mode=w
service_perfdata_file_template=$HOSTNAME$\t$SERVICEPERFDATA$
service_perfdata_file_processing_command=c
service_perfdata_file_processing_interval=30
`+nagiosPeople)
	gs := cfg.GlobalSettings
	if f := gs.Files; f.Status != "/var/status.dat" || f.ObjectCache != "/var/objects.cache" || f.Command != "/var/rw/nagios.cmd" ||
		f.LogArchiveDir != "/var/archives" || f.QuerySocket != "/var/rw/nagios.qh" || f.InUse {
		t.Errorf("files: %+v", f)
	}
	if gs.OCSPTimeout != 7*time.Second || gs.OCHPTimeout != 8*time.Second || gs.PerfdataTimeout != 9*time.Second ||
		gs.ServiceFreshnessCheckInterval != 45*time.Second || gs.RetentionSchedulingHorizon != 10*time.Minute ||
		gs.TimeChangeThreshold != 15*time.Minute || gs.LogCurrentStates == nil || *gs.LogCurrentStates ||
		gs.UseLargeInstallationTweaks == nil || !*gs.UseLargeInstallationTweaks || gs.WebsiteURL != "https://nagios.example" {
		t.Errorf("settings: %+v", gs)
	}
	if want := (domain.PerfdataExport{Command: "c", SkipEmpty: true}); gs.HostPerfdata != want {
		t.Errorf("host perfdata: %+v", gs.HostPerfdata)
	}
	want := domain.PerfdataExport{
		File: "/var/perf.dat", Mode: "w", Template: "$HOSTNAME$\t$SERVICEPERFDATA$",
		ProcessingCommand: "c", ProcessingInterval: 30 * time.Second,
	}
	if gs.ServicePerfdata != want {
		t.Errorf("service perfdata: %+v", gs.ServicePerfdata)
	}
	if len(res.Warnings) != 1 { // there is no host
		t.Errorf("warnings: %+v", res.Warnings)
	}
}

func TestUnknownCommandsOfTheMainFile(t *testing.T) {
	_, res := compiled(t, "ocsp_command=nope\nhost_perfdata_command=c\nservice_perfdata_file=/x\nservice_perfdata_file_processing_command=gone!x\n"+nagiosPeople)
	var got []string
	for _, w := range res.Warnings {
		if w.Object == "global" {
			got = append(got, w.Message)
		}
	}
	want := []string{`ocsp_command names an unknown command: "nope"`, `service_perfdata_file_processing_command names an unknown command: "gone"`}
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}
