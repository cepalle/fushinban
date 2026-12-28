// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestCompile_InheritanceExpansionAndValidation(t *testing.T) {
	cfgText := `
define timeperiod {
	timeperiod_name 24x7
	alias           Always
	sunday          00:00-24:00
	monday          00:00-24:00
}

define command {
	command_name check_dummy
	command_line builtin://check_dummy $ARG1$ $ARG2$
}

define hostgroup {
	hostgroup_name web
	alias          Web Servers
}

define host {
	name                   generic-host
	register               0
	check_command          check_dummy!0!OK
	check_period           24x7
	notification_period    24x7
	hostgroups             base
	_TIER                  infra
}

define host {
	name                   linux-host
	use                    generic-host
	register               0
	hostgroups             +linux
	business_impact        4
}

define host {
	use                    linux-host
	host_name              web-01
	address                10.0.0.1
	hostgroups             +web
	_TIER                  edge
}

define host {
	use                    linux-host
	host_name              web-02
	address                10.0.0.2
	hostgroups             +web
	parents                web-01
}

define service {
	hostgroup_name         web
	host_name              !web-02
	service_description    HTTP
	check_command          check_dummy!0!HTTP OK
	check_period           24x7
	notification_period    24x7
}

define service {
	host_name              web-01
	service_description    Storefront BP
	bp_rule                (web-01,HTTP | web-02)
	check_period           24x7
	notification_period    24x7
}
`
	raw, err := ParseText("test.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	cfg, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errors=%+v", err, res.Errors)
	}
	w1 := cfg.Hosts["web-01"]
	if w1.BusinessImpact != domain.ImpactTop {
		t.Fatalf("expected inherited BI=4, got %d", w1.BusinessImpact)
	}
	if w1.CustomVars["_TIER"] != "edge" {
		t.Fatalf("expected overridden _TIER=edge, got %q", w1.CustomVars["_TIER"])
	}
	if len(w1.HostGroups) != 3 {
		t.Fatalf("expected 3 additive hostgroups (base,linux,web), got %v", w1.HostGroups)
	}
	if _, ok := cfg.Services[domain.ServiceKey{HostName: "web-01", Description: "HTTP"}]; !ok {
		t.Fatal("expected HTTP service on web-01")
	}
	if _, ok := cfg.Services[domain.ServiceKey{HostName: "web-02", Description: "HTTP"}]; ok {
		t.Fatal("expected !web-02 exclusion to prevent HTTP service on web-02")
	}
	bp := cfg.Services[domain.ServiceKey{HostName: "web-01", Description: "Storefront BP"}]
	if bp.BPRule != "(web-01,HTTP | web-02)" {
		t.Fatalf("unexpected bp_rule: %q", bp.BPRule)
	}
	if len(cfg.Hash) != 16 {
		t.Fatalf("expected 16-char hash, got %q", cfg.Hash)
	}
}

func TestValidate_DetectsErrors(t *testing.T) {
	bad := `
define host {
	name     a
	use      b
	register 0
}
define host {
	name     b
	use      a
	register 0
}
define host {
	host_name bad
	use       a
}
`
	res := ValidateText("bad.cfg", bad)
	if res.Valid || len(res.Errors) == 0 {
		t.Fatalf("expected cycle error, got %+v", res)
	}
	if !strings.Contains(res.Errors[0].Message, "circular") {
		t.Fatalf("expected circular inheritance message, got %q", res.Errors[0].Message)
	}

	badBP := `
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
define command {
	command_name ok
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name h1
	check_command ok
	check_period 24x7
	notification_period 24x7
	parents h2
}
define host {
	host_name h2
	check_command ok
	check_period 24x7
	notification_period 24x7
	parents h1
}
define service {
	host_name h1
	service_description badbp
	bp_rule (h1 &
	check_period 24x7
	notification_period 24x7
}
`
	res2 := ValidateText("badbp.cfg", badBP)
	if res2.Valid || len(res2.Errors) < 2 {
		t.Fatalf("expected parent cycle and bp_rule errors, got %+v", res2.Errors)
	}
}
