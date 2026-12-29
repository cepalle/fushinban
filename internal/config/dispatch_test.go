// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

func dispatchConfig(hosts ...domain.Host) *CompiledConfig {
	c := &CompiledConfig{
		DefaultRealm: "All",
		Hosts:        make(map[string]domain.Host),
		Services:     make(map[domain.ServiceKey]domain.Service),
		Realms:       map[string]domain.Realm{"All": {Name: "All", RealmMembers: []string{"Lyon", "Paris"}}, "Lyon": {Name: "Lyon"}, "Paris": {Name: "Paris"}},
	}
	for _, h := range hosts {
		if h.Realm == "" {
			h.Realm = "All"
		}
		c.Hosts[h.Name] = h
	}
	return c
}

func (c *CompiledConfig) addServices(host string, n int, rule string) {
	for i := range n {
		s := domain.Service{HostName: host, Description: fmt.Sprintf("s%d", i), BPRule: rule}
		c.Services[s.Key()] = s
	}
}

func dispatchPool(n int) []domain.SatelliteConfig {
	var out []domain.SatelliteConfig
	for i := range n {
		out = append(out, domain.SatelliteConfig{Name: fmt.Sprintf("sched-%d", i+1), Role: domain.RoleScheduler, Realm: "All"})
	}
	return out
}

func planLoads(plan map[string]domain.RealmConfigSlice) (loads map[string]int, owner map[string]string) {
	loads, owner = make(map[string]int), make(map[string]string)
	for name, sl := range plan {
		loads[name] = len(sl.Hosts) + len(sl.Services)
		for _, h := range sl.Hosts {
			owner[h.Name] = name
		}
	}
	return loads, owner
}

func TestDispatch_LoadIsSharedAndFewHostsMove(t *testing.T) {
	c := dispatchConfig()
	const sites = 60
	total := 0
	for site := range sites {
		router := fmt.Sprintf("router-%d", site)
		c.Hosts[router] = domain.Host{Name: router, Realm: "All"}
		total++
		for i := range 5 + site%20 { // sites of very different sizes
			name := fmt.Sprintf("pc-%d-%d", site, i)
			c.Hosts[name] = domain.Host{Name: name, Realm: "All", Parents: []string{router}}
			c.addServices(name, 3, "")
			total += 4
		}
	}
	loads, before := planLoads(c.BuildDispatchPlan(dispatchPool(4)))
	for name, load := range loads {
		if load*100 > total/4*(maxLoadPercent+1) {
			t.Errorf("%s has %d of %d checks", name, load, total)
		}
	}
	for name, h := range c.Hosts {
		for _, p := range h.Parents {
			if before[name] != before[p] {
				t.Fatalf("%s and its parent %s are on different schedulers", name, p)
			}
		}
	}
	_, after := planLoads(c.BuildDispatchPlan(dispatchPool(5)))
	needless := 0
	for name := range c.Hosts {
		if after[name] != before[name] && after[name] != "sched-5" {
			needless++
		}
	}
	if needless*100 > len(c.Hosts)*15 {
		t.Errorf("%d of %d hosts moved between schedulers that were already there", needless, len(c.Hosts))
	}
}

func TestDispatch_WarnsAboutWhatCannotBeShared(t *testing.T) {
	c := dispatchConfig(domain.Host{Name: "core"}, domain.Host{Name: "alone"})
	for i := range 200 {
		name := fmt.Sprintf("leaf-%d", i)
		c.Hosts[name] = domain.Host{Name: name, Realm: "All", Parents: []string{"core"}}
	}
	if got := c.DispatchWarnings(dispatchPool(1)); len(got) != 0 {
		t.Fatalf("one scheduler has nothing to share, got %+v", got)
	}
	got := c.DispatchWarnings(dispatchPool(3))
	if len(got) != 1 || got[0].Object != "host:core" || !strings.Contains(got[0].Message, "201 hosts are linked") || !strings.Contains(got[0].Message, "99%") {
		t.Fatalf("expected one warning about core, got %+v", got)
	}
	if loads, _ := planLoads(c.BuildDispatchPlan(dispatchPool(3))); loads["sched-1"]+loads["sched-2"]+loads["sched-3"] != 202 {
		t.Fatalf("loads = %v", loads)
	}
}

func TestDispatch_WarnsAboutLinksBetweenRealms(t *testing.T) {
	c := dispatchConfig(domain.Host{Name: "web", Realm: "Paris"}, domain.Host{Name: "db", Realm: "Lyon"}, domain.Host{Name: "app", Realm: "Paris", Parents: []string{"web"}})
	c.addServices("web", 1, "db & app")
	c.HostDeps = []domain.HostDependency{{HostName: "db", DependentHostName: "app"}}
	pool := dispatchPool(2)
	if got := c.DispatchWarnings(pool); len(got) != 0 {
		t.Fatalf("both realms are served by the same schedulers, got %+v", got)
	}
	pool[0].Realm, pool[1].Realm = "Paris", "Lyon"
	got := c.DispatchWarnings(pool)
	if len(got) != 2 || got[0].Object != "hostdependency:db->app" || got[1].Object != "service:web/s0" ||
		!strings.Contains(got[1].Message, `host "db", whose realm "Lyon"`) {
		t.Fatalf("expected warnings about the dependency and the rule, got %+v", got)
	}
}

func TestDispatch_ValidationReportsLinksBetweenRealms(t *testing.T) {
	const cfg = `
define realm {
 realm_name All
 realm_members Lyon,Paris
 default 1
}
define realm {
 realm_name Lyon
}
define realm {
 realm_name Paris
}
define scheduler {
 scheduler_name s-lyon
 address 127.0.0.1
 port 7768
 realm Lyon
}
define scheduler {
 scheduler_name s-paris
 address 127.0.0.1
 port 7769
 realm Paris
}
define command {
 command_name ok
 command_line /bin/true
}
define host {
 host_name gw
 address 127.0.0.1
 check_command ok
 realm Lyon
}
define host {
 host_name web
 address 127.0.0.1
 check_command ok
 realm Paris
 parents gw
}
`
	res := ValidateText("realms.cfg", cfg)
	if !res.Valid {
		t.Fatalf("the configuration must stay valid: %+v", res.Errors)
	}
	for _, w := range res.Warnings {
		if w.Object == "host:web" && strings.Contains(w.Message, `depends on host "gw"`) {
			return
		}
	}
	t.Fatalf("no warning about the parent in another realm: %+v", res.Warnings)
}
