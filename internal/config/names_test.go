// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// realDirectives reads the directives that Nagios and Shinken define, by type of object.
func realDirectives(t *testing.T) map[string]map[string]bool {
	t.Helper()
	text, err := os.ReadFile("testdata/real/directives.txt")
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]map[string]bool)
	for line := range strings.Lines(string(text)) {
		if objType, names, ok := strings.Cut(line, ": "); ok && !strings.HasPrefix(line, "#") {
			out[objType] = words(names)
		}
	}
	return out
}

// A directive is one of Nagios or Shinken, or its name says that it is ours.
func TestDirectives_AreRealOrOurs(t *testing.T) {
	realOnes := realDirectives(t)
	for objType, known := range knownDirectives {
		if strings.HasPrefix(objType, OwnPrefix) {
			continue
		}
		for _, key := range slices.Sorted(maps.Keys(known)) {
			if !realOnes[objType][key] && !words(everyObject)[key] && !strings.HasPrefix(key, OwnPrefix) {
				t.Errorf("%s: %s is no directive of Nagios or Shinken: call it %s%s", objType, key, OwnPrefix, key)
			}
		}
		for former, name := range formerDirectives[objType] {
			if realOnes[objType][former] {
				t.Errorf("%s: %s is refused, but Nagios or Shinken has it", objType, former)
			}
			if !known[name] && !strings.HasPrefix(objType, "scheduler") && !strings.HasSuffix(name, "_tags") {
				t.Errorf("%s: %s is said to be called %s, which is not read", objType, former, name)
			}
		}
	}
	for _, spec := range AllObjectSpecs() {
		if _, found := realOnes[spec.Type]; !found && !strings.HasPrefix(spec.Type, OwnPrefix) && spec.Type != "discoveryrun" {
			t.Errorf("define %s is no object of Nagios or Shinken", spec.Type)
		}
	}
	// Settings of Icinga 1, which reads the files of Nagios.
	icinga := words("keep_unknown_macros log_long_plugin_output")
	for _, settings := range []map[string]bool{usedGlobals, quietGlobals} {
		for _, key := range slices.Sorted(maps.Keys(settings)) {
			if !realOnes["main file"][key] && !icinga[key] && !strings.HasPrefix(key, OwnPrefix) {
				t.Errorf("main file: %s is no setting of Nagios or Shinken", key)
			}
		}
	}
}

func TestFormerNames_AreReported(t *testing.T) {
	compile := func(text string) ValidationResult {
		t.Helper()
		raw, err := ParseText("test.cfg", text)
		if err != nil {
			t.Fatal(err)
		}
		_, res, _ := Compile(raw) //nolint:errcheck // the result tells what is wrong
		return res
	}
	has := func(issues []ValidationIssue, want string) bool {
		return slices.ContainsFunc(issues, func(i ValidationIssue) bool { return strings.Contains(i.Message, want) })
	}
	const host = "define host {\n host_name h\n address 10.0.0.1\n %s\n}\n"
	for _, tc := range []struct {
		name, text, want string
		refused          bool
	}{
		{"own directive", strings.Replace(host, "%s", "sla_target 99", 1), "sla_target is called fushinban_sla_target", true},
		{"own directive, added to", strings.Replace(host, "%s", "+triggers x", 1), "triggers is called fushinban_triggers", true},
		{"variant", strings.Replace(host, "%s", "contactgroups x", 1), "contactgroups is ignored: the directive of Nagios and Shinken is contact_groups", false},
		{"discovery rule", "define discoveryrule {\n discoveryrule_name r\n matches_ports 80\n}\n", "matches_ports is called fushinban_matches_ports", true},
		{"own object", "define snmptrap {\n snmptrap_name x\n}\n", "define snmptrap is called define fushinban_snmptrap", true},
		{"own trigger", "define trigger {\n trigger_name x\n condition a > 1\n}\n", "define trigger is called define fushinban_trigger", true},
		{"trigger of Shinken", "define trigger {\n trigger_name x\n code_src pass\n}\n", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := compile(tc.text)
			if has(res.Errors, tc.want) != tc.refused || !tc.refused && !has(res.Warnings, tc.want) {
				t.Errorf("errors %+v, warnings %+v: want %q, refused %v", res.Errors, res.Warnings, tc.want, tc.refused)
			}
		})
	}
}
