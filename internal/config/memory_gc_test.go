// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"unsafe"

	"github.com/cepalle/fushinban/internal/domain"
)

func stringPinsBuffer(s, buf string) bool {
	if len(s) == 0 || len(buf) == 0 {
		return false
	}
	sp := uintptr(unsafe.Pointer(unsafe.StringData(s)))
	bp := uintptr(unsafe.Pointer(unsafe.StringData(buf)))
	return sp >= bp && sp < bp+uintptr(len(buf))
}

func TestParse_DetachesStringsFromRawBuffer(t *testing.T) {
	longVal := strings.Repeat("v", maxInternLen+80)
	var sb strings.Builder
	sb.WriteString("# " + strings.Repeat("padding-", 8192) + "\n")
	sb.WriteString("interval_length=60\n")
	sb.WriteString("log_file=/var/log/fushinban/shinken.log\n")
	sb.WriteString("$USER1$=/usr/lib/nagios/plugins\n")
	sb.WriteString(`
define timeperiod {
	timeperiod_name 24x7
	alias Always Open
	monday 00:00-24:00
	january 1 00:00-24:00
}
define host
{
	name linux-tpl
	register 0
	check_period 24x7
	_SHORT prod
	_LONG ` + longVal + `
}
`)
	for i := range 20 {
		fmt.Fprintf(&sb, "define host {\n\tuse linux-tpl\n\thost_name host-%02d\n\taddress 10.0.0.%d\n\t_SHORT prod\n}\n", i, i+1)
	}
	rawBuf := sb.String()

	raw, err := ParseText("detach.cfg", rawBuf)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}

	assertDetached := func(label, s string) {
		t.Helper()
		if stringPinsBuffer(s, rawBuf) {
			t.Errorf("%s (%q) still points into raw .cfg buffer", label, s)
		}
	}
	for k, v := range raw.UserMacros {
		assertDetached("UserMacros key", k)
		assertDetached("UserMacros val", v)
	}
	for k, v := range raw.GlobalSettings {
		assertDetached("GlobalSettings key", k)
		assertDetached("GlobalSettings val", v)
	}
	for i, blk := range raw.Blocks {
		assertDetached(fmt.Sprintf("block[%d].Type", i), blk.Type)
		for k, d := range blk.Directives {
			assertDetached(fmt.Sprintf("block[%d].Directives key", i), k)
			assertDetached(fmt.Sprintf("block[%d].Directives[%s].Key", i, k), d.Key)
			assertDetached(fmt.Sprintf("block[%d].Directives[%s].Value", i, k), d.Value)
		}
		for j, d := range blk.Ordered {
			assertDetached(fmt.Sprintf("block[%d].Ordered[%d].Key", i, j), d.Key)
			assertDetached(fmt.Sprintf("block[%d].Ordered[%d].Value", i, j), d.Value)
		}
	}

	// Verify short repeated tokens are interned within a file (shared backing data).
	var firstHostNameKey, secondHostNameKey string
	for _, blk := range raw.Blocks {
		if d, ok := blk.Directives["host_name"]; ok {
			if firstHostNameKey == "" {
				firstHostNameKey = d.Key
			} else {
				secondHostNameKey = d.Key
				break
			}
		}
	}
	if firstHostNameKey == "" || secondHostNameKey == "" {
		t.Fatal("expected at least two host_name directives")
	}
	if unsafe.StringData(firstHostNameKey) != unsafe.StringData(secondHostNameKey) {
		t.Fatalf("expected repeated short key %q to share interned storage", firstHostNameKey)
	}

	// Verify long values (> maxInternLen) were cloned intact and detached.
	if got := raw.Blocks[1].Directives["_LONG"].Value; got != longVal {
		t.Fatalf("long directive value mismatch: len=%d want=%d", len(got), len(longVal))
	}

	runtime.KeepAlive(rawBuf)

	// Verify parallel LoadRawDirectory (>= 4 files) works deterministically and race-free.
	dir := t.TempDir()
	for i := range 6 {
		content := fmt.Sprintf("define host {\n\thost_name par-%02d\n\taddress 10.1.0.%d\n\tnotes %s\n}\n", i, i+1, longVal)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-%02d.cfg", i)), []byte(content), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	parRaw, err := LoadRawDirectory(dir)
	if err != nil {
		t.Fatalf("LoadRawDirectory: %v", err)
	}
	if len(parRaw.Blocks) != 6 {
		t.Fatalf("expected 6 blocks from parallel load, got %d", len(parRaw.Blocks))
	}
	for i, blk := range parRaw.Blocks {
		wantName := fmt.Sprintf("par-%02d", i)
		if got := blk.Directives["host_name"].Value; got != wantName {
			t.Fatalf("parallel block[%d] host_name = %q, want %q", i, got, wantName)
		}
	}
}

func TestCompile_FreesHostInheritedTemplatesAndStreamingHashParity(t *testing.T) {
	cfgText := `
$USER1$=/usr/lib/plugins
interval_length=60
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
define realm {
	realm_name All
	default 1
}
define command {
	command_name check_dummy
	command_line builtin://check_dummy 0 "OK <tag> & ok"
}
define contact {
	contact_name ops
	email ops@example.local
	host_notification_commands check_dummy
	service_notification_commands check_dummy
}
define contactgroup {
	contactgroup_name cg-1
	members ops
}
define notificationway {
	notificationway_name nw-1
	host_notification_period 24x7
	host_notification_commands check_dummy
}
define hostgroup {
	hostgroup_name hg-1
	members h2,h1
}
define servicegroup {
	servicegroup_name sg-1
	members h2,HTTP,h1,HTTP
}
define host {
	name linux-tpl
	register 0
	check_command check_dummy
	check_period 24x7
	contacts ops
}
define host {
	use linux-tpl
	host_name h1
	address 10.0.0.1
	notes a < b & c > d
}
define host {
	use linux-tpl
	host_name h2
	address 10.0.0.2
}
define service {
	host_name linux-tpl
	service_description HTTP
	check_command check_dummy
	check_period 24x7
	contacts ops
}
define hostdependency {
	host_name h1
	dependent_host_name h2
	notification_failure_criteria d
}
define servicedependency {
	host_name h1
	service_description HTTP
	dependent_host_name h2
	dependent_service_description HTTP
	notification_failure_criteria c
}
define hostescalation {
	host_name h1
	first_notification 1
	last_notification 2
	escalation_period 24x7
	contacts ops
}
define serviceescalation {
	host_name h1
	service_description HTTP
	first_notification 1
	last_notification 2
	escalation_period 24x7
	contacts ops
}
define scheduler {
	scheduler_name sched-1
	port 7768
}
define checkmodulation {
	checkmodulation_name cm-1
	check_command check_dummy
	check_period 24x7
}
define resultmodulation {
	resultmodulation_name rm-1
	exit_codes_match 2
	exit_code_modulation 1
	modulation_period 24x7
}
define businessimpactmodulation {
	business_impact_modulation_name bi-1
	business_impact 5
	modulation_period 24x7
}
define macromodulation {
	macromodulation_name mm-1
	modulation_period 24x7
	_FOO bar
}
define fushinban_trigger {
	trigger_name tr-1
	condition state == CRITICAL
	action set_exit_code
	value 1
}
define discoveryrule {
	discoveryrule_name       dr-1
	fushinban_matches_ports  80,443
	fushinban_host_template  linux-tpl
}
`
	raw, err := ParseText("parity.cfg", cfgText)
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	origBlockCount := len(raw.Blocks)

	cfg, res, err := Compile(raw)
	if err != nil || !res.Valid {
		t.Fatalf("Compile failed: err=%v errors=%+v", err, res.Errors)
	}
	// Host template targeting must have expanded HTTP onto both h1 and h2,
	// while HostInheritedTemplates is released to nil after buildObjects.
	if len(cfg.Services) != 2 {
		t.Fatalf("expected 2 expanded services via host template, got %d", len(cfg.Services))
	}
	if cfg.HostInheritedTemplates != nil {
		t.Fatalf("expected HostInheritedTemplates to be freed (nil) after Compile, got len=%d", len(cfg.HostInheritedTemplates))
	}
	// Public Compile(raw) must not mutate caller's raw.Blocks so repeated Compile(raw) calls stay valid.
	if len(raw.Blocks) != origBlockCount {
		t.Fatalf("Compile mutated raw.Blocks: got %d, want %d", len(raw.Blocks), origBlockCount)
	}
	cfgAgain, resAgain, err := Compile(raw)
	if err != nil || !resAgain.Valid || cfgAgain.Hash != cfg.Hash {
		t.Fatalf("second Compile(raw) mismatch: err=%v hash1=%q hash2=%q", err, cfg.Hash, cfgAgain.Hash)
	}

	// Verify streaming computeConfigHash matches reference non-streaming section encoding byte-for-byte.
	wantHash := referenceConfigHash(t, cfg)
	if cfg.Hash != wantHash {
		t.Fatalf("streaming computeConfigHash drifted from reference:\n got:  %s\n want: %s", cfg.Hash, wantHash)
	}

	// Also verify empty collections produce identical "null\n" hashes.
	emptyCfg := &CompiledConfig{DefaultRealm: "All", IntervalLength: 1}
	gotEmpty, err := computeConfigHash(emptyCfg)
	if err != nil {
		t.Fatalf("computeConfigHash(empty): %v", err)
	}
	wantEmpty := referenceConfigHash(t, emptyCfg)
	if gotEmpty != wantEmpty {
		t.Fatalf("empty config hash mismatch: got=%s want=%s", gotEmpty, wantEmpty)
	}
}

// referenceConfigHash mirrors the original materialized-sections implementation
// to prove streaming computeConfigHash emits identical JSON bytes.
func referenceConfigHash(t *testing.T, c *CompiledConfig) string {
	t.Helper()
	h := sha256.New()
	bw := bufio.NewWriterSize(h, 32*1024)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)

	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("referenceConfigHash: %v", err)
		}
	}

	_, err := bw.WriteString("D\n")
	must(err)
	must(enc.Encode(c.DefaultRealm))
	if c.IntervalLength > 1 {
		_, err = bw.WriteString("IL\n")
		must(err)
		must(enc.Encode(c.IntervalLength))
	}
	hNames := make([]string, 0, len(c.Hosts))
	for k := range c.Hosts {
		hNames = append(hNames, k)
	}
	sort.Strings(hNames)
	_, err = bw.WriteString("H\n")
	must(err)
	for _, k := range hNames {
		must(enc.Encode(c.Hosts[k]))
	}
	sKeys := make([]domain.ServiceKey, 0, len(c.Services))
	for k := range c.Services {
		sKeys = append(sKeys, k)
	}
	slices.SortFunc(sKeys, compareServiceKeys)
	_, err = bw.WriteString("S\n")
	must(err)
	for _, k := range sKeys {
		must(enc.Encode(c.Services[k]))
	}
	_, err = bw.WriteString("R\n")
	must(err)
	must(enc.Encode(sortedMapValues(c.Realms)))

	hostDeps := append([]domain.HostDependency(nil), c.HostDeps...)
	slices.SortFunc(hostDeps, func(a, b domain.HostDependency) int {
		if x := cmp.Compare(a.HostName, b.HostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.DependentHostName, b.DependentHostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.DependencyPeriod, b.DependencyPeriod); x != 0 {
			return x
		}
		if x := compareBools(a.InheritsParent, b.InheritsParent); x != 0 {
			return x
		}
		if x := slices.Compare(a.ExecutionFailureCriteria, b.ExecutionFailureCriteria); x != 0 {
			return x
		}
		return slices.Compare(a.NotificationFailureCriteria, b.NotificationFailureCriteria)
	})
	svcDeps := append([]domain.ServiceDependency(nil), c.ServiceDeps...)
	slices.SortFunc(svcDeps, func(a, b domain.ServiceDependency) int {
		if x := cmp.Compare(a.HostName, b.HostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.ServiceDescription, b.ServiceDescription); x != 0 {
			return x
		}
		if x := cmp.Compare(a.DependentHostName, b.DependentHostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.DependentServiceDescription, b.DependentServiceDescription); x != 0 {
			return x
		}
		if x := cmp.Compare(a.DependencyPeriod, b.DependencyPeriod); x != 0 {
			return x
		}
		if x := compareBools(a.InheritsParent, b.InheritsParent); x != 0 {
			return x
		}
		if x := slices.Compare(a.ExecutionFailureCriteria, b.ExecutionFailureCriteria); x != 0 {
			return x
		}
		return slices.Compare(a.NotificationFailureCriteria, b.NotificationFailureCriteria)
	})
	hostEscs := append([]domain.HostEscalation(nil), c.HostEscs...)
	slices.SortFunc(hostEscs, func(a, b domain.HostEscalation) int {
		if x := cmp.Compare(a.HostName, b.HostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.FirstNotification, b.FirstNotification); x != 0 {
			return x
		}
		if x := cmp.Compare(a.LastNotification, b.LastNotification); x != 0 {
			return x
		}
		if x := cmp.Compare(a.NotificationInterval, b.NotificationInterval); x != 0 {
			return x
		}
		if x := cmp.Compare(a.EscalationPeriod, b.EscalationPeriod); x != 0 {
			return x
		}
		if x := slices.Compare(a.EscalationOptions, b.EscalationOptions); x != 0 {
			return x
		}
		if x := slices.Compare(a.Contacts, b.Contacts); x != 0 {
			return x
		}
		return slices.Compare(a.ContactGroups, b.ContactGroups)
	})
	svcEscs := append([]domain.ServiceEscalation(nil), c.ServiceEscs...)
	slices.SortFunc(svcEscs, func(a, b domain.ServiceEscalation) int {
		if x := cmp.Compare(a.HostName, b.HostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.ServiceDescription, b.ServiceDescription); x != 0 {
			return x
		}
		if x := cmp.Compare(a.FirstNotification, b.FirstNotification); x != 0 {
			return x
		}
		if x := cmp.Compare(a.LastNotification, b.LastNotification); x != 0 {
			return x
		}
		if x := cmp.Compare(a.NotificationInterval, b.NotificationInterval); x != 0 {
			return x
		}
		if x := cmp.Compare(a.EscalationPeriod, b.EscalationPeriod); x != 0 {
			return x
		}
		if x := slices.Compare(a.EscalationOptions, b.EscalationOptions); x != 0 {
			return x
		}
		if x := slices.Compare(a.Contacts, b.Contacts); x != 0 {
			return x
		}
		return slices.Compare(a.ContactGroups, b.ContactGroups)
	})
	satellites := append([]domain.SatelliteConfig(nil), c.Satellites...)
	slices.SortFunc(satellites, func(a, b domain.SatelliteConfig) int {
		if x := cmp.Compare(string(a.Role), string(b.Role)); x != 0 {
			return x
		}
		if x := cmp.Compare(a.Name, b.Name); x != 0 {
			return x
		}
		if x := cmp.Compare(a.Realm, b.Realm); x != 0 {
			return x
		}
		if x := cmp.Compare(a.Address, b.Address); x != 0 {
			return x
		}
		if x := cmp.Compare(a.Port, b.Port); x != 0 {
			return x
		}
		if x := compareBools(a.Spare, b.Spare); x != 0 {
			return x
		}
		return slices.Compare(a.Modules, b.Modules)
	})
	discRules := append([]domain.DiscoveryRule(nil), c.DiscoveryRules...)
	slices.SortFunc(discRules, func(a, b domain.DiscoveryRule) int {
		if x := cmp.Compare(a.Name, b.Name); x != 0 {
			return x
		}
		if x := slices.Compare(a.MatchesPorts, b.MatchesPorts); x != 0 {
			return x
		}
		if x := cmp.Compare(a.MatchesBanner, b.MatchesBanner); x != 0 {
			return x
		}
		if x := cmp.Compare(a.HostTemplate, b.HostTemplate); x != 0 {
			return x
		}
		if x := cmp.Compare(a.Realm, b.Realm); x != 0 {
			return x
		}
		if x := slices.Compare(a.AddHostGroups, b.AddHostGroups); x != 0 {
			return x
		}
		return slices.Compare(a.AddServices, b.AddServices)
	})
	hostGroups := sortedMapValues(c.HostGrp)
	for i := range hostGroups {
		if len(hostGroups[i].Members) > 1 {
			m := append([]string(nil), hostGroups[i].Members...)
			sort.Strings(m)
			hostGroups[i].Members = m
		}
		if len(hostGroups[i].HostGroupMembers) > 1 {
			m := append([]string(nil), hostGroups[i].HostGroupMembers...)
			sort.Strings(m)
			hostGroups[i].HostGroupMembers = m
		}
	}
	svcGroups := sortedMapValues(c.ServiceGrp)
	for i := range svcGroups {
		if len(svcGroups[i].Members) > 1 {
			m := append([]domain.ServiceKey(nil), svcGroups[i].Members...)
			slices.SortFunc(m, compareServiceKeys)
			svcGroups[i].Members = m
		}
		if len(svcGroups[i].ServiceGroupMembers) > 1 {
			m := append([]string(nil), svcGroups[i].ServiceGroupMembers...)
			sort.Strings(m)
			svcGroups[i].ServiceGroupMembers = m
		}
	}
	contactGroups := sortedMapValues(c.ContactGrp)
	for i := range contactGroups {
		if len(contactGroups[i].Members) > 1 {
			m := append([]string(nil), contactGroups[i].Members...)
			sort.Strings(m)
			contactGroups[i].Members = m
		}
		if len(contactGroups[i].ContactGroupMembers) > 1 {
			m := append([]string(nil), contactGroups[i].ContactGroupMembers...)
			sort.Strings(m)
			contactGroups[i].ContactGroupMembers = m
		}
	}

	_, err = bw.WriteString("M\n")
	must(err)
	for _, sec := range []any{
		sortedMapValues(c.Commands),
		sortedMapValues(c.Contacts),
		sortedMapValues(c.NotificationWays),
		contactGroups,
		hostGroups,
		svcGroups,
		sortedMapValues(c.TimePeriod),
		hostDeps,
		svcDeps,
		hostEscs,
		svcEscs,
		satellites,
		sortedMapValues(c.CheckMods),
		sortedMapValues(c.ResultMods),
		sortedMapValues(c.BIMods),
		sortedMapValues(c.MacroMods),
		sortedMapValues(c.Triggers),
		discRules,
		c.UserMacros,
	} {
		must(enc.Encode(sec))
	}
	must(bw.Flush())
	return hex.EncodeToString(h.Sum(nil))
}
