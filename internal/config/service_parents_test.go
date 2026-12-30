// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"slices"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestParseServiceParents(t *testing.T) {
	known := []domain.ServiceKey{
		{HostName: "app", Description: "DB"},
		{HostName: "app", Description: "Disk /var"},
		{HostName: "gw", Description: "Link"},
		{HostName: "gw", Description: "Disk /srv/data"},
	}
	exists := func(k domain.ServiceKey) bool { return slices.Contains(known, k) }
	for _, tc := range []struct {
		name string
		raw  []string
		want []domain.ServiceKey
	}{
		{"same host", []string{"DB"}, known[0:1]},
		{"slash in the description", []string{"Disk /var"}, known[1:2]},
		{"nagios pair", []string{"gw", "Link"}, known[2:3]},
		{"path to another host", []string{"gw/Link"}, known[2:3]},
		{"path with slashes in the description", []string{"gw/Disk /srv/data"}, known[3:4]},
		{"several forms", []string{"DB", "gw", "Link", "Disk /var"}, []domain.ServiceKey{known[0], known[2], known[1]}},
		{"twice the same", []string{"DB", "app/DB"}, known[0:1]},
		{"unknown", []string{"nope"}, []domain.ServiceKey{{HostName: "app", Description: "nope"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseServiceParents("app", tc.raw, exists); !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestServiceParentsKeepHostsTogether(t *testing.T) {
	raw, err := ParseText("t.cfg", `
define command {
  command_name chk
  command_line true
}
define realm {
  realm_name All
  default 1
}
define host {
  host_name app
  check_command chk
}
define host {
  host_name gw
  check_command chk
}
define service {
  host_name gw
  service_description Link
  check_command chk
}
define service {
  host_name app
  service_description Disk /var
  check_command chk
}
define service {
  host_name app
  service_description API
  parents gw,Link,Disk /var
  check_command chk
}
`)
	if err != nil {
		t.Fatal(err)
	}
	cfg, val, err := Compile(raw)
	if err != nil || !val.Valid {
		t.Fatalf("compile: %v %+v", err, val.Errors)
	}
	api := cfg.Services[domain.ServiceKey{HostName: "app", Description: "API"}]
	want := []domain.ServiceKey{{HostName: "gw", Description: "Link"}, {HostName: "app", Description: "Disk /var"}}
	if !slices.Equal(api.Parents, want) {
		t.Errorf("parents = %v, want %v", api.Parents, want)
	}
	for range 8 {
		_, owner := planLoads(cfg.BuildDispatchPlan(dispatchPool(3)))
		if owner["app"] != owner["gw"] {
			t.Fatalf("a service and its parent are on different schedulers: %v", owner)
		}
	}
}
