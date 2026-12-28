// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

func buildLargeRawConfig(numHosts, svcsPerHost int) *RawConfig {
	var sb strings.Builder
	sb.Grow(numHosts * 256)
	sb.WriteString(`
define timeperiod {
    timeperiod_name 24x7
    monday 00:00-24:00
    tuesday 00:00-24:00
    wednesday 00:00-24:00
    thursday 00:00-24:00
    friday 00:00-24:00
    saturday 00:00-24:00
    sunday 00:00-24:00
}
define command {
    command_name check_dummy
    command_line builtin://check_dummy $ARG1$ $ARG2$
}
define contact {
    contact_name oncall
    email oncall@example.local
    host_notification_commands check_dummy
    service_notification_commands check_dummy
}
define realm {
    realm_name All
    default 1
}
define host {
    name base-host
    register 0
    check_command check_dummy!0!UP
    check_period 24x7
    contacts oncall
    max_check_attempts 3
}
define host {
    name linux-host
    use base-host
    register 0
    hostgroups +linux-servers
    _ENV prod
}
define service {
    name base-svc
    register 0
    check_period 24x7
    contacts oncall
    max_check_attempts 3
}
`)
	for i := range numHosts {
		parent := ""
		if i > 0 {
			parent = fmt.Sprintf("    parents host-%05d\n", (i-1)/4)
		}
		fmt.Fprintf(&sb, "define host {\n    use linux-host\n    host_name host-%05d\n    address 10.%d.%d.%d\n%s    hostgroups +all-hosts\n}\n",
			i, (i>>16)&0xff, (i>>8)&0xff, i&0xff, parent)
	}
	for s := range svcsPerHost {
		fmt.Fprintf(&sb, "define service {\n    use base-svc\n    host_name linux-host\n    service_description svc-%02d\n    servicegroups all-svcs\n    check_command check_dummy!0!OK\n}\n", s)
	}
	sb.WriteString(`
define serviceextinfo {
    host_name *
    service_description *
    notes Managed at scale
}
`)
	raw, err := ParseText("scale.cfg", sb.String())
	if err != nil {
		panic(err)
	}
	return raw
}

func BenchmarkCompile_2kHosts10kServices(b *testing.B) {
	raw := buildLargeRawConfig(2000, 5)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		cfg, res, err := Compile(raw)
		if err != nil || !res.Valid || len(cfg.Services) != 10000 {
			b.Fatalf("Compile failed: err=%v valid=%v svcs=%d", err, res.Valid, len(cfg.Services))
		}
	}
}

func BenchmarkBuildDispatchPlan_10kServices8Schedulers(b *testing.B) {
	raw := buildLargeRawConfig(2000, 5)
	cfg, _, err := Compile(raw)
	if err != nil {
		b.Fatal(err)
	}
	scheds := make([]domain.SatelliteConfig, 8)
	for i := range scheds {
		scheds[i] = domain.SatelliteConfig{
			Name:    fmt.Sprintf("sched-%d", i+1),
			Role:    domain.RoleScheduler,
			Realm:   "All",
			Address: "127.0.0.1",
			Port:    7768 + i,
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		plan := cfg.BuildDispatchPlan(scheds)
		if len(plan) != 8 {
			b.Fatalf("expected 8 slices, got %d", len(plan))
		}
	}
}
