// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/cepalle/shinken-go/internal/domain"
)

// CompiledConfig is the immutable, validated object graph produced by the compiler.
type CompiledConfig struct {
	Source                 string
	Hash                   string
	DefaultRealm           string
	UserMacros             map[string]string
	Hosts                  map[string]domain.Host
	Services               map[domain.ServiceKey]domain.Service
	Commands               map[string]domain.Command
	Contacts               map[string]domain.Contact
	NotificationWays       map[string]domain.NotificationWay
	ContactGrp             map[string]domain.ContactGroup
	HostGrp                map[string]domain.HostGroup
	ServiceGrp             map[string]domain.ServiceGroup
	TimePeriod             map[string]domain.TimePeriod
	Realms                 map[string]domain.Realm
	HostDeps               []domain.HostDependency
	ServiceDeps            []domain.ServiceDependency
	HostEscs               []domain.HostEscalation
	ServiceEscs            []domain.ServiceEscalation
	Satellites             []domain.SatelliteConfig
	CheckMods              map[string]domain.CheckModulation
	ResultMods             map[string]domain.ResultModulation
	BIMods                 map[string]domain.BusinessImpactModulation
	MacroMods              map[string]domain.MacroModulation
	Triggers               map[string]domain.Trigger
	DiscoveryRules         []domain.DiscoveryRule
	HostTemplates          map[string]bool
	HostInheritedTemplates map[string]map[string]bool
}

// Counts returns object counts for UI/CLI summaries.
func (c *CompiledConfig) Counts() map[string]int {
	return map[string]int{
		"hosts":                       len(c.Hosts),
		"services":                    len(c.Services),
		"commands":                    len(c.Commands),
		"contacts":                    len(c.Contacts),
		"contact_groups":              len(c.ContactGrp),
		"host_groups":                 len(c.HostGrp),
		"service_groups":              len(c.ServiceGrp),
		"time_periods":                len(c.TimePeriod),
		"realms":                      len(c.Realms),
		"host_dependencies":           len(c.HostDeps),
		"service_deps":                len(c.ServiceDeps),
		"host_escalations":            len(c.HostEscs),
		"service_escs":                len(c.ServiceEscs),
		"satellites":                  len(c.Satellites),
		"check_modulations":           len(c.CheckMods),
		"result_modulations":          len(c.ResultMods),
		"business_impact_modulations": len(c.BIMods),
		"macro_modulations":           len(c.MacroMods),
		"notification_ways":           len(c.NotificationWays),
		"triggers":                    len(c.Triggers),
		"discovery_rules":             len(c.DiscoveryRules),
	}
}

// LoadDirectory loads, inherits, expands, validates, and hashes a config directory.
func LoadDirectory(dir string) (*CompiledConfig, ValidationResult, error) {
	raw, err := LoadRawDirectory(dir)
	if err != nil {
		return nil, ValidationResult{Valid: false, Errors: []ValidationIssue{{Severity: "error", Object: "config", Message: err.Error()}}}, err
	}
	return Compile(raw)
}

// ValidateText parses and validates inline .cfg text (used by the API validator sandbox).
func ValidateText(filename, content string) ValidationResult {
	raw, err := ParseText(filename, content)
	if err != nil {
		return ValidationResult{
			Valid:  false,
			Errors: []ValidationIssue{{Severity: "error", Object: "parser", File: filename, Message: err.Error()}},
		}
	}
	_, res, _ := Compile(raw)
	return res
}

// Compile compiles a RawConfig into an immutable CompiledConfig and ValidationResult.
func Compile(raw *RawConfig) (*CompiledConfig, ValidationResult, error) {
	resolvedBlocks, inhIssues := ResolveInheritance(raw.Blocks)
	cfg, objIssues, objWarns := buildObjects(raw, resolvedBlocks)
	valErrs, valWarns := Validate(cfg)

	errs := make([]ValidationIssue, 0, len(inhIssues)+len(objIssues)+len(valErrs))
	errs = append(errs, inhIssues...)
	errs = append(errs, objIssues...)
	errs = append(errs, valErrs...)

	warns := make([]ValidationIssue, 0, len(objWarns)+len(valWarns))
	warns = append(warns, objWarns...)
	warns = append(warns, valWarns...)

	hash := computeConfigHash(cfg)
	cfg.Hash = hash

	res := ValidationResult{
		Valid:    len(errs) == 0,
		Errors:   errs,
		Warnings: warns,
		Counts:   cfg.Counts(),
		Hash:     hash,
	}
	if !res.Valid {
		return cfg, res, fmt.Errorf("configuration validation failed with %d error(s): %s", len(errs), errs[0].Message)
	}
	return cfg, res, nil
}

// BuildDispatchPlan partitions hosts and services across active schedulers per realm
// using balanced deterministic round-robin assignment.
func (c *CompiledConfig) BuildDispatchPlan(activeSchedulers []domain.SatelliteConfig) map[string]domain.RealmConfigSlice {
	plan := make(map[string]domain.RealmConfigSlice)
	if len(activeSchedulers) == 0 {
		return plan
	}

	byRealm := make(map[string][]domain.SatelliteConfig)
	var allSchedulers []domain.SatelliteConfig
	for _, s := range activeSchedulers {
		r := s.Realm
		if r == "" {
			r = c.DefaultRealm
		}
		byRealm[r] = append(byRealm[r], s)
		allSchedulers = append(allSchedulers, s)
	}
	for r := range byRealm {
		sort.Slice(byRealm[r], func(i, j int) bool { return byRealm[r][i].Name < byRealm[r][j].Name })
	}
	sort.Slice(allSchedulers, func(i, j int) bool { return allSchedulers[i].Name < allSchedulers[j].Name })

	// Initialize shared metadata slices once.
	commands := sortedCommands(c.Commands)
	contacts := sortedContacts(c.Contacts)
	cgroups := sortedContactGroups(c.ContactGrp)
	hgroups := sortedHostGroups(c.HostGrp)
	sgroups := sortedServiceGroups(c.ServiceGrp)
	tperiods := sortedTimePeriods(c.TimePeriod)
	checkMods := sortedCheckMods(c.CheckMods)
	resultMods := sortedResultMods(c.ResultMods)
	biMods := sortedBIMods(c.BIMods)
	macroMods := sortedMacroMods(c.MacroMods)
	notifWays := sortedNotificationWays(c.NotificationWays)
	triggers := sortedTriggers(c.Triggers)
	discRules := append([]domain.DiscoveryRule(nil), c.DiscoveryRules...)

	for _, s := range allSchedulers {
		plan[s.Name] = domain.RealmConfigSlice{
			Realm:             s.Realm,
			SchedulerName:     s.Name,
			ConfigHash:        c.Hash,
			Commands:          commands,
			Contacts:          contacts,
			ContactGroups:     cgroups,
			HostGroups:        hgroups,
			ServiceGroups:     sgroups,
			TimePeriods:       tperiods,
			CheckModulations:  checkMods,
			ResultModulations: resultMods,
			BIModulations:     biMods,
			MacroModulations:  macroMods,
			NotificationWays:  notifWays,
			Triggers:          triggers,
			DiscoveryRules:    discRules,
			UserMacros:        copyMap(c.UserMacros),
		}
	}

	hostOwner := make(map[string]string, len(c.Hosts))
	hostNames := make([]string, 0, len(c.Hosts))
	for name := range c.Hosts {
		hostNames = append(hostNames, name)
	}
	sort.Strings(hostNames)

	counters := make(map[string]int)
	for _, name := range hostNames {
		h := c.Hosts[name]
		pool := selectSchedulersForRealm(h.Realm, byRealm, c.Realms, c.DefaultRealm, allSchedulers)
		idx := counters[h.Realm] % len(pool)
		counters[h.Realm]++
		owner := pool[idx].Name
		hostOwner[name] = owner
		slice := plan[owner]
		slice.Hosts = append(slice.Hosts, h)
		plan[owner] = slice
	}

	svcKeys := make([]domain.ServiceKey, 0, len(c.Services))
	for k := range c.Services {
		svcKeys = append(svcKeys, k)
	}
	sort.Slice(svcKeys, func(i, j int) bool { return svcKeys[i].Key() < svcKeys[j].Key() })

	for _, k := range svcKeys {
		svc := c.Services[k]
		owner := hostOwner[svc.HostName]
		if owner == "" {
			owner = allSchedulers[0].Name
		}
		slice := plan[owner]
		slice.Services = append(slice.Services, svc)
		plan[owner] = slice
	}

	// Copy dependencies and escalations relevant to each scheduler slice.
	for owner, slice := range plan {
		localHosts := make(map[string]bool, len(slice.Hosts))
		for _, h := range slice.Hosts {
			localHosts[h.Name] = true
		}
		for _, hd := range c.HostDeps {
			if localHosts[hd.HostName] || localHosts[hd.DependentHostName] {
				slice.HostDependencies = append(slice.HostDependencies, hd)
			}
		}
		for _, sd := range c.ServiceDeps {
			if localHosts[sd.HostName] || localHosts[sd.DependentHostName] {
				slice.ServiceDependencies = append(slice.ServiceDependencies, sd)
			}
		}
		for _, he := range c.HostEscs {
			if localHosts[he.HostName] {
				slice.HostEscalations = append(slice.HostEscalations, he)
			}
		}
		for _, se := range c.ServiceEscs {
			if localHosts[se.HostName] {
				slice.ServiceEscalations = append(slice.ServiceEscalations, se)
			}
		}
		plan[owner] = slice
	}

	return plan
}

func selectSchedulersForRealm(
	realm string,
	byRealm map[string][]domain.SatelliteConfig,
	realms map[string]domain.Realm,
	defaultRealm string,
	fallback []domain.SatelliteConfig,
) []domain.SatelliteConfig {
	if pool := byRealm[realm]; len(pool) > 0 {
		return pool
	}
	// Check parent realm containing this realm as a member.
	for parentName, r := range realms {
		for _, m := range r.RealmMembers {
			if m == realm {
				if pool := byRealm[parentName]; len(pool) > 0 {
					return pool
				}
			}
		}
	}
	if pool := byRealm[defaultRealm]; len(pool) > 0 {
		return pool
	}
	return fallback
}

func computeConfigHash(c *CompiledConfig) string {
	type canonical struct {
		Hosts            []domain.Host
		Services         []domain.Service
		Commands         []domain.Command
		Contacts         []domain.Contact
		NotificationWays []domain.NotificationWay
		TimePeriods      []domain.TimePeriod
		Realms           []domain.Realm
		CheckMods        []domain.CheckModulation
		ResultMods       []domain.ResultModulation
		BIMods           []domain.BusinessImpactModulation
		MacroMods        []domain.MacroModulation
		Triggers         []domain.Trigger
		DiscoveryRules   []domain.DiscoveryRule
		UserMacros       map[string]string
	}
	hNames := make([]string, 0, len(c.Hosts))
	for k := range c.Hosts {
		hNames = append(hNames, k)
	}
	sort.Strings(hNames)
	hosts := make([]domain.Host, len(hNames))
	for i, k := range hNames {
		hosts[i] = c.Hosts[k]
	}

	sKeys := make([]domain.ServiceKey, 0, len(c.Services))
	for k := range c.Services {
		sKeys = append(sKeys, k)
	}
	sort.Slice(sKeys, func(i, j int) bool { return sKeys[i].Key() < sKeys[j].Key() })
	svcs := make([]domain.Service, len(sKeys))
	for i, k := range sKeys {
		svcs[i] = c.Services[k]
	}

	rNames := make([]string, 0, len(c.Realms))
	for k := range c.Realms {
		rNames = append(rNames, k)
	}
	sort.Strings(rNames)
	realms := make([]domain.Realm, len(rNames))
	for i, k := range rNames {
		realms[i] = c.Realms[k]
	}

	payload, _ := json.Marshal(canonical{
		Hosts:            hosts,
		Services:         svcs,
		Commands:         sortedCommands(c.Commands),
		Contacts:         sortedContacts(c.Contacts),
		NotificationWays: sortedNotificationWays(c.NotificationWays),
		TimePeriods:      sortedTimePeriods(c.TimePeriod),
		Realms:           realms,
		CheckMods:        sortedCheckMods(c.CheckMods),
		ResultMods:       sortedResultMods(c.ResultMods),
		BIMods:           sortedBIMods(c.BIMods),
		MacroMods:        sortedMacroMods(c.MacroMods),
		Triggers:         sortedTriggers(c.Triggers),
		DiscoveryRules:   c.DiscoveryRules,
		UserMacros:       c.UserMacros,
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])[:16]
}

func sortedCommands(m map[string]domain.Command) []domain.Command {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]domain.Command, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}

func sortedContacts(m map[string]domain.Contact) []domain.Contact {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]domain.Contact, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}

func sortedContactGroups(m map[string]domain.ContactGroup) []domain.ContactGroup {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]domain.ContactGroup, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}

func sortedHostGroups(m map[string]domain.HostGroup) []domain.HostGroup {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]domain.HostGroup, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}

func sortedServiceGroups(m map[string]domain.ServiceGroup) []domain.ServiceGroup {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]domain.ServiceGroup, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}

func sortedTimePeriods(m map[string]domain.TimePeriod) []domain.TimePeriod {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]domain.TimePeriod, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}

func sortedCheckMods(m map[string]domain.CheckModulation) []domain.CheckModulation {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]domain.CheckModulation, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}

func sortedResultMods(m map[string]domain.ResultModulation) []domain.ResultModulation {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]domain.ResultModulation, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}

func sortedBIMods(m map[string]domain.BusinessImpactModulation) []domain.BusinessImpactModulation {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]domain.BusinessImpactModulation, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}

func sortedMacroMods(m map[string]domain.MacroModulation) []domain.MacroModulation {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]domain.MacroModulation, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}

func sortedNotificationWays(m map[string]domain.NotificationWay) []domain.NotificationWay {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]domain.NotificationWay, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}

func sortedTriggers(m map[string]domain.Trigger) []domain.Trigger {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]domain.Trigger, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}
