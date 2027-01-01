// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"errors"
	"testing"
)

func compileBaseForDelegation(t *testing.T, extra map[string]string) *CompiledConfig {
	t.Helper()
	files := map[string]string{
		"shinken.cfg": "cfg_file=base.cfg\ncfg_file=team-web.cfg\ncfg_file=team-db.cfg\n",
		"base.cfg": `
define timeperiod {
    timeperiod_name 24x7
    monday 00:00-24:00
}
define command {
    command_name check_ping
    command_line builtin://check_dummy 0 OK
}
define command {
    command_name restart_all
    command_line /bin/rm -rf /
}
define contact {
    contact_name web-lead
    host_notification_period 24x7
    service_notification_period 24x7
    host_notification_commands check_ping
    service_notification_commands check_ping
}
define contact {
    contact_name db-lead
    host_notification_period 24x7
    service_notification_period 24x7
    host_notification_commands check_ping
    service_notification_commands check_ping
}
define host {
    name generic-host
    check_command check_ping
    check_period 24x7
    notification_period 24x7
    max_check_attempts 3
    register 0
}
`,
		"team-web.cfg": `
define host {
    use generic-host
    host_name web-01
    address 10.0.1.1
    contacts web-lead
}
`,
		"team-db.cfg": `
define host {
    use generic-host
    host_name db-01
    address 10.0.2.1
    contacts db-lead
}
`,
	}
	for k, v := range extra {
		files[k] = v
	}
	raw, err := ParseFiles(files)
	if err != nil {
		t.Fatalf("ParseFiles failed: %v", err)
	}
	compiled, val, err := Compile(raw)
	if err != nil || !val.Valid {
		t.Fatalf("Compile failed: err=%v issues=%+v", err, val.Errors)
	}
	return compiled
}

func TestLot1d_DefectsD2_D3_SemanticDelegation(t *testing.T) {
	before := compileBaseForDelegation(t, nil)

	// 1. D2 bypass: hijack db-01 by adding contacts=web-lead -> MUST BE REJECTED!
	hijack := `
define host {
    use generic-host
    host_name db-01
    address 6.6.6.6
    contacts db-lead,web-lead
}
`
	afterHijack := compileBaseForDelegation(t, map[string]string{"team-db.cfg": hijack})
	if err := CheckDelegatedChange(before, afterHijack, hijack, "", "web-lead"); !errors.Is(err, ErrDelegationViolation) {
		t.Fatalf("D2 hijack db-01 must fail, got %v", err)
	}

	// 2. D2 bypass: override shared template -> MUST BE REJECTED!
	tplOverride := `
define host {
    name generic-host
    register 0
    contacts web-lead
    check_command check_ping
}
`
	if err := CheckDelegatedRawContent(tplOverride, "", "web-lead", nil); !errors.Is(err, ErrDelegationViolation) {
		t.Fatalf("D2 template override must fail, got %v", err)
	}

	// 3. D2 bypass: set event_handler -> MUST BE REJECTED!
	withEH := `
define host {
    use generic-host
    host_name web-01
    address 10.0.1.1
    contacts web-lead
    event_handler restart_all
}
`
	afterEH := compileBaseForDelegation(t, map[string]string{"team-web.cfg": withEH})
	if err := CheckDelegatedChange(before, afterEH, withEH, "", "web-lead"); !errors.Is(err, ErrDelegationViolation) {
		t.Fatalf("D2 event_handler must fail, got %v", err)
	}

	// 4. D2 bypass: wipe another team's file -> MUST BE REJECTED!
	afterWipe := compileBaseForDelegation(t, map[string]string{"team-db.cfg": "# wiped\n"})
	if err := CheckDelegatedChange(before, afterWipe, "# wiped\n", "", "web-lead"); !errors.Is(err, ErrDelegationViolation) {
		t.Fatalf("D2 wiping team-db.cfg must fail, got %v", err)
	}

	// 5. D2 bypass: remove own contact from web-01 -> MUST BE REJECTED!
	dropSelf := `
define host {
    use generic-host
    host_name web-01
    address 10.0.1.1
    contacts db-lead
}
`
	afterDrop := compileBaseForDelegation(t, map[string]string{"team-web.cfg": dropSelf})
	if err := CheckDelegatedChange(before, afterDrop, dropSelf, "", "web-lead"); !errors.Is(err, ErrDelegationViolation) {
		t.Fatalf("D2 dropping own contact must fail, got %v", err)
	}

	// 6. Valid delegated edit: add web-02 owned by web-lead -> ALLOWED!
	validEdit := `
define host {
    use generic-host
    host_name web-01
    address 10.0.1.1
    contacts web-lead
}
define host {
    use generic-host
    host_name web-02
    address 10.0.1.2
    contacts web-lead
}
`
	afterValid := compileBaseForDelegation(t, map[string]string{"team-web.cfg": validEdit})
	if err := CheckDelegatedChange(before, afterValid, validEdit, "", "web-lead"); err != nil {
		t.Fatalf("valid delegated edit should succeed, got %v", err)
	}

	// 7. D3 bypass: CanDelegatedReadFile rejects passwords.cfg, team-db.cfg, templates, commands!
	allowsHost := func(h string) bool { return h == "web-01" }
	allowsSvc := func(h, _ string) bool { return h == "web-01" }
	for name, tc := range map[string]struct {
		path    string
		content string
		want    bool
	}{
		"passwords macro file":  {"objects/passwords.cfg", "$USER9$=hunter2\n", false},
		"passwords comments":    {"objects/passwords.cfg", "# db_pass=hunter2\n", false},
		"other team file":       {"team-db.cfg", "define host {\n host_name db-01\n contacts db-lead\n}\n", false},
		"shared templates":      {"templates.cfg", "define host {\n name generic-host\n register 0\n}\n", false},
		"commands file":         {"commands/all.cfg", "define command {\n command_name x\n command_line /bin/sh\n}\n", false},
		"own team file":         {"team-web.cfg", "define host {\n host_name web-01\n contacts web-lead\n}\n", true},
		"own empty new subpath": {"delegated/web-lead/new.cfg", "# new hosts\n", true},
	} {
		if got := CanDelegatedReadFile(tc.path, tc.content, "web-lead", allowsHost, allowsSvc, nil); got != tc.want {
			t.Errorf("D3 CanDelegatedReadFile(%s): got %v, want %v", name, got, tc.want)
		}
	}
}

// Each of these contents once let a delegated user reach past their own hosts.
func TestDelegatedContentLimits(t *testing.T) {
	before := compileBaseForDelegation(t, nil)
	host := func(extra string) string {
		return "define host {\n use generic-host\n host_name web-01\n address 10.0.1.1\n contacts web-lead\n" + extra + "}\n"
	}
	for name, tc := range map[string]struct {
		extra, previous string
		ok              bool
	}{
		"check in use":                 {" check_command check_ping!1\n", "", true},
		"command that checks nothing":  {" check_command restart_all\n", "", false},
		"password macro in argument":   {" check_command check_ping!$USER5$\n", "", false},
		"password macro in variable":   {" _NOTE $user5$\n", "", false},
		"variable of another host":     {" check_command check_ping!$_HOSTPASSWORD:db-01$\n", "", false},
		"macro of the host itself":     {" check_command check_ping!$HOSTADDRESS$\n", "", true},
		"template under a host":        {" name generic-host\n", "", false},
		"command in service_overrides": {" service_overrides HTTP, event_handler, restart_all\n", "", false},
		"snapshot command":             {" snapshot_command restart_all\n", "", false},
		"maintenance command":          {" maintenance_check_command restart_all\n", "", false},
		"poller tag":                   {" poller_tag dmz\n", "", false},
		"tag set by an administrator":  {" poller_tag dmz\n", " poller_tag dmz\n", true},
		"tag changed":                  {" poller_tag lan\n", " poller_tag dmz\n", false},
		"tag removed":                  {"", " poller_tag dmz\n", false},
	} {
		err := CheckDelegatedRawContent(host(tc.extra), host(tc.previous), "web-lead", delegatedCommands(before))
		if (err == nil) != tc.ok || (err != nil && !errors.Is(err, ErrDelegationViolation)) {
			t.Errorf("%s: got %v, want allowed=%v", name, err, tc.ok)
		}
	}
}

func TestDelegatedChangeKeepsRelationsOfOthers(t *testing.T) {
	const both = `
define hostdependency {
    host_name db-01
    dependent_host_name web-01
    notification_failure_criteria d
}
define hostescalation {
    host_name db-01
    first_notification 2
    last_notification 0
    notification_interval 10
    contacts db-lead
}
`
	webHost := "define host {\n use generic-host\n host_name web-01\n address 10.0.1.1\n contacts web-lead\n}\n"
	with := compileBaseForDelegation(t, map[string]string{"team-web.cfg": webHost + both})
	without := compileBaseForDelegation(t, nil)
	if err := CheckDelegatedChange(with, without, "", "", "web-lead"); !errors.Is(err, ErrDelegationViolation) {
		t.Fatalf("removing the escalation of another team must fail, got %v", err)
	}
	own := webHost + "define hostescalation {\n host_name web-01\n first_notification 2\n last_notification 0\n notification_interval 10\n contacts web-lead\n}\n"
	if err := CheckDelegatedChange(compileBaseForDelegation(t, map[string]string{"team-web.cfg": own}), without, "", "", "web-lead"); err != nil {
		t.Fatalf("relations of one's own hosts may change with them, got %v", err)
	}
}
