// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// loadShinkenCase compiles a file of testdata/shinken.
func loadShinkenCase(t *testing.T, name string) (*CompiledConfig, ValidationResult, string) {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("testdata", "shinken", name))
	if err != nil {
		t.Fatal(err)
	}
	cc, res := compileText(t, string(text))
	return cc, res, string(text)
}

// TestShinkenConfigurations reads configurations that Shinken accepts, or refuses. The lines
// "#: services = host/description; ...", "#: error = text" and "#: warning = text" say what is
// expected of each one. Any error or lost service that is not expected fails.
func TestShinkenConfigurations(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "shinken", "*.cfg"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no configuration: %v", err)
	}
	for _, file := range files {
		t.Run(strings.TrimSuffix(filepath.Base(file), ".cfg"), func(t *testing.T) {
			cc, res, text := loadShinkenCase(t, filepath.Base(file))
			var services []string
			wanted := map[string][]string{}
			for line := range strings.Lines(text) {
				if rest, ok := strings.CutPrefix(line, "#: "); ok {
					what, value, _ := strings.Cut(rest, " = ")
					if value = strings.TrimSpace(value); what == "services" {
						services = strings.Split(value, "; ")
					} else {
						wanted[what] = append(wanted[what], value)
					}
				}
			}
			check := func(kind string, issues []ValidationIssue, onlyExpected bool) {
				for _, text := range wanted[kind] {
					if !slices.ContainsFunc(issues, func(i ValidationIssue) bool { return strings.Contains(i.Message, text) }) {
						t.Errorf("no %s with %q in %+v", kind, text, issues)
					}
				}
				for _, i := range issues {
					if onlyExpected && !slices.ContainsFunc(wanted[kind], func(text string) bool { return strings.Contains(i.Message, text) }) {
						t.Errorf("unexpected %s: %+v", kind, i)
					}
				}
			}
			check("error", res.Errors, true)
			check("warning", res.Warnings, false)
			if len(wanted["error"]) > 0 {
				return
			}
			var got []string
			for key := range cc.Services {
				got = append(got, key.HostName+"/"+key.Description)
			}
			slices.Sort(got)
			slices.Sort(services)
			if !slices.Equal(got, services) {
				t.Errorf("services:\n got %q\nwant %q", got, services)
			}
		})
	}
}

func TestShinkenServiceExceptions(t *testing.T) {
	cc, _, _ := loadShinkenCase(t, "service_exceptions.cfg")
	attempts := func(host string) int {
		return cc.Services[domain.ServiceKey{HostName: host, Description: "CPU"}].MaxCheckAttempts
	}
	if attempts("a") != 3 || attempts("b") != 7 {
		t.Errorf("attempts: a %d, b %d", attempts("a"), attempts("b"))
	}
	if vars := cc.Services[domain.ServiceKey{HostName: "b", Description: "Disk D"}].CustomVars; !slices.Contains(slices.Collect(maps.Values(vars)), "42") {
		t.Errorf("custom variables: %v", vars)
	}
}

func TestShinkenGeneratedServices(t *testing.T) {
	cc, _, _ := loadShinkenCase(t, "generated_services.cfg")
	for desc, want := range map[string]string{"Volume C": "check!80%!90%", "Volume D": "check!70%!75%", "Load": "check!early"} {
		if got := cc.Services[domain.ServiceKey{HostName: "srv", Description: desc}].CheckCommand; got != want {
			t.Errorf("%s: %q, want %q", desc, got, want)
		}
	}
}

func TestShinkenEscalations(t *testing.T) {
	cc, _, _ := loadShinkenCase(t, "escalations.cfg")
	if len(cc.HostEscs) != 1 || len(cc.ServiceEscs) != 1 {
		t.Fatalf("got %+v and %+v", cc.HostEscs, cc.ServiceEscs)
	}
	h, s := cc.HostEscs[0], cc.ServiceEscs[0]
	if !h.TimeBased() || h.FirstNotificationTime != time.Hour || h.LastNotificationTime != 4*time.Hour || !h.KeepsInterval {
		t.Errorf("host: %+v", h)
	}
	if !slices.Equal(h.EscalationOptions, []string{"d"}) || !slices.Equal(s.EscalationOptions, []string{"c"}) {
		t.Errorf("options: %v and %v", h.EscalationOptions, s.EscalationOptions)
	}
}

func TestShinkenBusinessRules(t *testing.T) {
	cc, _, _ := loadShinkenCase(t, "business_rules.cfg")
	rules := cc.BusinessRules()
	for key, want := range map[domain.ServiceKey][]string{
		{HostName: "shop"}:                        {"web1", "web2"},
		{HostName: "shop", Description: "front"}:  {"web1,HTTP", "web2,HTTP"},
		{HostName: "shop", Description: "labels"}: {"shop,front", "web1", "web2,HTTP"},
	} {
		if rules[key].Rule == nil {
			t.Errorf("%v: %v", key, rules[key].Err)
			continue
		}
		var got []string
		for _, id := range rules[key].Rule.Dependencies {
			if id.HostName != "web9" {
				got = append(got, id.String())
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%v: about %q, want %q", key, got, want)
		}
	}
	options := cc.Services[domain.ServiceKey{HostName: "shop", Description: "front"}].BusinessRuleOptions
	if options == nil || !options.SmartNotifications || !options.DowntimeAsAck || options.OutputTemplate == "" {
		t.Errorf("options: %+v", options)
	}
}

func TestShinkenServiceDependencies(t *testing.T) {
	cc, _, _ := loadShinkenCase(t, "service_dependencies.cfg")
	if len(cc.ServiceDeps) != 1 || cc.ServiceDeps[0].ServiceDescription != "db" || cc.ServiceDeps[0].DependentServiceDescription != "app" {
		t.Errorf("got %+v", cc.ServiceDeps)
	}
	for desc, want := range map[string]bool{"db": false, "alone": true} {
		if got := cc.Services[domain.ServiceKey{HostName: "h", Description: desc}].IgnoresHost; got != want {
			t.Errorf("%s ignores its host: %v", desc, got)
		}
	}
}

func TestShinkenOptionsOfObjects(t *testing.T) {
	cc, _, _ := loadShinkenCase(t, "maintenance_and_snapshots.cfg")
	h, s := cc.Hosts["h"], cc.Services[domain.ServiceKey{HostName: "h", Description: "s"}]
	if h.MaintenancePeriod != "night" || s.MaintenancePeriod != "night" {
		t.Errorf("maintenance: %q and %q", h.MaintenancePeriod, s.MaintenancePeriod)
	}
	if s.Snapshot == nil || s.Snapshot.Interval != 10*time.Minute || !slices.Equal(s.Snapshot.Criteria, []string{"c"}) {
		t.Errorf("snapshot: %+v", s.Snapshot)
	}
	if want := (domain.MaintenanceCheck{Command: "check!release", Period: "night", Interval: 2 * time.Minute}); s.MaintenanceCheck == nil || *s.MaintenanceCheck != want {
		t.Errorf("maintenance check: %+v", s.MaintenanceCheck)
	}
	for _, name := range []string{"_internal_host_up", "_echo"} {
		if cc.Commands[name].CommandLine == "" {
			t.Errorf("the command %s is missing", name)
		}
	}
}

func TestSNMPTrapObjects(t *testing.T) {
	cc, _, _ := loadShinkenCase(t, "snmp_traps.cfg")
	got := cc.SNMPTrapConfig()
	want := &domain.SNMPTrapConfig{
		Senders: map[string][]string{"192.0.2.10": {"sw"}},
		Rules: []domain.SNMPTrapRule{
			{Name: "chassis", OID: "1.3.6.1.4.1.9.*", Variable: "1", Matches: "^3$", HostName: "sw", ServiceDesc: "Network", ExitCode: 1},
			{Name: "link-down", OID: "1.3.6.1.6.3.1.1.5.3", ServiceDesc: "Network", ExitCode: 2, Output: "Port $1 is down"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
