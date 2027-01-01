// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestIntervalsWithoutAUnitWhenIntervalLengthIsNotSet(t *testing.T) {
	const command = "define command {\n command_name ping\n command_line /usr/lib/nagios/plugins/check_ping\n}\n"
	const builtin = "define command {\n command_name ping\n command_line builtin://ping\n}\n"
	host := func(directives string) string {
		return "define host {\n host_name web\n address 192.0.2.1\n check_command ping\n" + directives + "\n}\n"
	}
	for name, tc := range map[string]struct {
		main, settings, objects string
		want                    time.Duration
		warned                  string
	}{
		"Nagios":                    {"nagios.cfg", "", command + host("check_interval 5"), 5 * time.Minute, "taken as minutes"},
		"Nagios with a pack":        {"nagios.cfg", "", command + builtin + host("check_interval 5"), 5 * time.Minute, "taken as minutes"},
		"Nagios, set to seconds":    {"nagios.cfg", "interval_length=1\n", command + host("check_interval 5"), 5 * time.Second, ""},
		"Nagios with units":         {"nagios.cfg", "", command + host("check_interval 30s"), 30 * time.Second, ""},
		"Shinken main file":         {"shinken.cfg", "modules_dir=/var/lib/fushinban/modules\n", command + host("check_interval 5"), 5 * time.Minute, "taken as minutes"},
		"Shinken module":            {"shinken.cfg", "", "define module {\n module_name x\n module_type x\n}\n" + command + host("check_interval 5"), 5 * time.Minute, "taken as minutes"},
		"old directive":             {"shinken.cfg", "", command + host("normal_check_interval 5"), 5 * time.Minute, "taken as minutes"},
		"old directive, Fushinban":  {"shinken.cfg", "", builtin + host("normal_check_interval 5"), 5 * time.Second, ""},
		"Fushinban":                 {"shinken.cfg", "", builtin + host("check_interval 5"), 5 * time.Second, ""},
		"nothing tells":             {"shinken.cfg", "", command + host("check_interval 5"), 5 * time.Second, "taken as seconds"},
		"nothing tells, with units": {"shinken.cfg", "", command + host("check_interval 5m"), 5 * time.Minute, ""},
	} {
		t.Run(name, func(t *testing.T) {
			// A command defined twice is an error, and one of these has both kinds.
			objects := tc.objects
			if strings.Count(objects, "command_name ping") == 2 {
				objects = strings.Replace(objects, "command_name ping", "command_name other", 1)
			}
			dir := t.TempDir()
			write := func(file, content string) {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write(tc.main, tc.settings+"cfg_file=objects.cfg\n")
			write("objects.cfg", objects)
			cfg, res, err := LoadDirectory(dir)
			if err != nil {
				t.Fatal(err, res.Errors)
			}
			if got := cfg.Hosts["web"].CheckInterval; got != tc.want {
				t.Errorf("check interval: got %s, want %s", got, tc.want)
			}
			warned := ""
			for _, w := range res.Warnings {
				if strings.Contains(w.Message, "interval_length") {
					warned = w.Message
				}
			}
			if tc.warned == "" && warned != "" || !strings.Contains(warned, tc.warned) {
				t.Errorf("warning: got %q, want %q", warned, tc.warned)
			}
		})
	}
}

func TestDuplicateForeachFormsOfShinken(t *testing.T) {
	for raw, want := range map[string][]duplicateEntry{
		"/$(80)$$(90)$, /var$(85)$$(95)$": {{"/", "80", []string{"80", "90"}}, {"/var", "85", []string{"85", "95"}}},
		"C $(80%!90%)$,D":                 {{"C", "80%!90%", []string{"80%!90%"}}, {Key: "D"}},
		"C$(a,b (c))$":                    {{"C", "a,b (c)", []string{"a,b (c)"}}},
		"/ (80,90)":                       {{"/", "80,90", []string{"80", "90"}}},
		"port [1-3]$(1000)$":              {{"port 1", "1000", []string{"1000"}}, {"port 2", "1000", []string{"1000"}}, {"port 3", "1000", []string{"1000"}}},
		"[1-5/2]":                         {{Key: "1"}, {Key: "3"}, {Key: "5"}},
		"[1-2]/[8-9]":                     {{Key: "1/8"}, {Key: "1/9"}, {Key: "2/8"}, {Key: "2/9"}},
		"[3-1]":                           {{Key: "[3-1]"}},
		"[1-5/0]":                         {{Key: "[1-5/0]"}},
		"[1-999999999]":                   {{Key: "[1-999999999]"}},
	} {
		if got := parseDuplicateForeach(raw, ""); !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", raw, got, want)
		}
	}
}

func TestDuplicateForeachWrittenForShinkenCreatesTheServices(t *testing.T) {
	raw, err := ParseText("a.cfg", `
define command {
  command_name check_disk
  command_line builtin://disk $ARG1$ $ARG2$ $ARG3$
}
define host {
  host_name web
  address   192.0.2.1
  _disks    /$(80%)$$(90%)$, /var$(85%)$$(95%)$
}
define service {
  host_name           web
  service_description Disk $KEY$
  check_command       check_disk!$KEY$!$VALUE1$!$VALUE2$
  duplicate_foreach   _disks
}`)
	if err != nil {
		t.Fatal(err)
	}
	cfg, res, err := Compile(raw)
	if err != nil {
		t.Fatal(err, res.Errors)
	}
	if got := cfg.Services[domain.ServiceKey{HostName: "web", Description: "Disk /var"}].CheckCommand; got != "check_disk!/var!85%!95%" {
		t.Fatalf("got %q", got)
	}
}
