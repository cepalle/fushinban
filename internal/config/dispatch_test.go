// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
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

func TestDispatch_DisjointSiblingRealmFailsClosedAndAncestorFallbackWorks(t *testing.T) {
	// 1. Disjoint sibling realm failover: Paris scheduler alive, Lyon scheduler dead, NO All scheduler.
	// Lyon hosts & services MUST fail closed (remain unassigned) instead of being stranded on Paris scheduler.
	c := dispatchConfig(
		domain.Host{Name: "web-paris", Realm: "Paris"},
		domain.Host{Name: "db-lyon", Realm: "Lyon"},
	)
	c.addServices("web-paris", 2, "")
	c.addServices("db-lyon", 3, "")

	parisOnly := []domain.SatelliteConfig{
		{Name: "s-paris", Role: domain.RoleScheduler, Realm: "Paris"},
	}

	owners := c.HostOwners(parisOnly)
	if owners["web-paris"] != "s-paris" {
		t.Fatalf("expected web-paris owned by s-paris, got %q", owners["web-paris"])
	}
	if owner, assigned := owners["db-lyon"]; assigned || owner != "" {
		t.Fatalf("expected disjoint Lyon host db-lyon to remain unassigned when only Paris scheduler is active, got %q", owner)
	}

	plan := c.BuildDispatchPlan(parisOnly)
	sl := plan["s-paris"]
	if len(sl.Hosts) != 1 || sl.Hosts[0].Name != "web-paris" {
		t.Fatalf("expected s-paris slice to contain only Paris hosts, got %+v", sl.Hosts)
	}
	if len(sl.Services) != 2 {
		t.Fatalf("expected s-paris slice to contain only Paris services (2), got %d (%+v)", len(sl.Services), sl.Services)
	}
	for _, svc := range sl.Services {
		if svc.HostName == "db-lyon" {
			t.Fatalf("unassigned Lyon service leaked onto Paris scheduler: %+v", svc)
		}
	}

	warns := c.DispatchWarnings(parisOnly)
	foundLyonWarn := false
	for _, w := range warns {
		if w.Object == "realm:Lyon" && strings.Contains(w.Message, "no active scheduler") {
			foundLyonWarn = true
		}
	}
	if !foundLyonWarn {
		t.Fatalf("expected DispatchWarnings to report unassigned realm:Lyon, got %+v", warns)
	}

	// 2. Ancestor fallback: child -> parent -> All still works cleanly.
	hier := &CompiledConfig{
		DefaultRealm:   "All",
		IntervalLength: 60,
		Realms: map[string]domain.Realm{
			"All": {Name: "All", Default: true, RealmMembers: []string{"EU", "US"}},
			"EU":  {Name: "EU", RealmMembers: []string{"FR"}},
			"FR":  {Name: "FR"},
			"US":  {Name: "US"},
		},
		Hosts: map[string]domain.Host{
			"fr-1": {Name: "fr-1", Realm: "FR"},
			"us-1": {Name: "us-1", Realm: "US"},
		},
		Services: make(map[domain.ServiceKey]domain.Service),
	}
	// With EU + All active: FR falls back to EU; US falls back to All.
	schedsEUAll := []domain.SatelliteConfig{
		{Name: "s-eu", Role: domain.RoleScheduler, Realm: "EU"},
		{Name: "s-all", Role: domain.RoleScheduler, Realm: "All"},
	}
	ownersHier := hier.HostOwners(schedsEUAll)
	if ownersHier["fr-1"] != "s-eu" || ownersHier["us-1"] != "s-all" {
		t.Fatalf("ancestor fallback mismatch: %v", ownersHier)
	}
	// With only All active: FR walks FR -> EU -> All.
	ownersAll := hier.HostOwners([]domain.SatelliteConfig{{Name: "s-all", Role: domain.RoleScheduler, Realm: "All"}})
	if ownersAll["fr-1"] != "s-all" || ownersAll["us-1"] != "s-all" {
		t.Fatalf("2-hop All ancestor fallback mismatch: %v", ownersAll)
	}
	// IntervalLength propagates onto RealmConfigSlice.
	hierPlan := hier.BuildDispatchPlan(schedsEUAll)
	if hierPlan["s-eu"].IntervalLength != 60 || hierPlan["s-all"].IntervalLength != 60 {
		t.Fatalf("expected IntervalLength=60 on dispatched slices, got eu=%d all=%d", hierPlan["s-eu"].IntervalLength, hierPlan["s-all"].IntervalLength)
	}

	// 3. Non-"All" custom DefaultRealm only catches descendants via realm_members, NOT disjoint realms.
	custom := &CompiledConfig{
		DefaultRealm: "Global",
		Realms: map[string]domain.Realm{
			"Global": {Name: "Global", Default: true, RealmMembers: []string{"SubA"}},
			"SubA":   {Name: "SubA"},
			"DMZ":    {Name: "DMZ"},
		},
		Hosts: map[string]domain.Host{
			"a-1":   {Name: "a-1", Realm: "SubA"},
			"dmz-1": {Name: "dmz-1", Realm: "DMZ"},
		},
		Services: make(map[domain.ServiceKey]domain.Service),
	}
	globalSched := []domain.SatelliteConfig{{Name: "s-global", Role: domain.RoleScheduler, Realm: "Global"}}
	customOwners := custom.HostOwners(globalSched)
	if customOwners["a-1"] != "s-global" {
		t.Fatalf("expected descendant SubA host to fall back to ancestor Global, got %v", customOwners)
	}
	if owner, ok := customOwners["dmz-1"]; ok || owner != "" {
		t.Fatalf("expected disjoint DMZ host not to fall back to non-ancestor custom DefaultRealm Global, got %q", owner)
	}
}

func TestLoadRawDirectory_SkipsDotShinkenMetadataDir(t *testing.T) {
	dir := t.TempDir()
	validCfg := `
define command {
	command_name chk_ok
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name web-01
	address 10.0.0.1
	check_command chk_ok
}
`
	if err := os.WriteFile(filepath.Join(dir, "hosts.cfg"), []byte(validCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	fushinbanMeta := filepath.Join(dir, ".fushinban", "backup")
	if err := os.MkdirAll(fushinbanMeta, 0o750); err != nil {
		t.Fatal(err)
	}
	// Put an intentionally broken .cfg inside .fushinban; parser must skip .fushinban completely.
	if err := os.WriteFile(filepath.Join(fushinbanMeta, "stale.cfg"), []byte("define host { unclosed garbage"), 0o600); err != nil {
		t.Fatal(err)
	}

	compiled, res, err := LoadDirectory(dir)
	if err != nil || !res.Valid {
		t.Fatalf("LoadDirectory must ignore .fushinban dir, got err=%v errors=%+v", err, res.Errors)
	}
	if compiled.IntervalLength != 1 {
		t.Fatalf("expected default IntervalLength=1, got %d", compiled.IntervalLength)
	}
	if _, ok := compiled.Hosts["web-01"]; !ok {
		t.Fatalf("expected web-01 loaded, got hosts=%v", compiled.Hosts)
	}
}
