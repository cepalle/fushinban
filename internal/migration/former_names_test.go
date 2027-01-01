// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"strings"
	"testing"
)

// A configuration written for an earlier version of this project is converted to the present names.
func TestMigrate_FormerNames(t *testing.T) {
	rep, err := MigrateLegacyText("old.cfg", `
define command {
    command_name chk
    command_line builtin://check_dummy 0
}
define contact {
    contact_name ops
}
define contactgroup {
    contactgroup_name team
    members           ops
}
define trigger {
    trigger_name slow
    condition    exit_code == 2
    action       set_output
    value        slow
}
define snmptrap {
    snmptrap_name link
    trap_oid      1.3.6.1
    host_name     h
    state         down
}
define host {
    host_name     h
    address       10.0.0.1
    check_command chk
    contactgroups team
    sla_target    99.5
    +triggers     slow
}
define service {
    host_name           h
    service_description shop
    bp_rule             h
    check_command       chk
}
define checkmodulation {
    checkmodulation_name night
    check_command        chk
    check_interval       5
}
`, DefaultMigrateOptions())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Validation.Valid {
		t.Fatalf("errors: %+v\n%s", rep.Validation.Errors, rep.CombinedCfg)
	}
	out := strings.Join(strings.Fields(rep.CombinedCfg), " ")
	for _, want := range []string{
		"define fushinban_trigger {", "define fushinban_snmptrap {", "contact_groups team", "fushinban_sla_target 99.5",
		"fushinban_triggers slow", "check_command bp_rule!h", "fushinban_check_interval 5",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, rep.CombinedCfg)
		}
	}
	for _, w := range rep.Validation.Warnings {
		if strings.Contains(w.Message, "is called") || strings.Contains(w.Message, "ignored") {
			t.Errorf("a former name is left: %+v", w)
		}
	}
}
