// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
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

	planPtrs := make(map[string]*domain.RealmConfigSlice, len(allSchedulers))
	estHostsPerSched := (len(c.Hosts) / len(allSchedulers)) + 1
	estSvcsPerSched := (len(c.Services) / len(allSchedulers)) + 1
	for _, s := range allSchedulers {
		planPtrs[s.Name] = &domain.RealmConfigSlice{
			Realm:             s.Realm,
			SchedulerName:     s.Name,
			ConfigHash:        c.Hash,
			Hosts:             make([]domain.Host, 0, estHostsPerSched),
			Services:          make([]domain.Service, 0, estSvcsPerSched),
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

	// Precompute realm -> scheduler pool in O(R * M) with deterministic parent realm order.
	realmPool := make(map[string][]domain.SatelliteConfig, len(c.Realms)+2)
	realmNames := make([]string, 0, len(c.Realms))
	for rn := range c.Realms {
		realmNames = append(realmNames, rn)
	}
	sort.Strings(realmNames)
	resolvePool := func(realm string) []domain.SatelliteConfig {
		if p, ok := realmPool[realm]; ok {
			return p
		}
		var p []domain.SatelliteConfig
		if direct := byRealm[realm]; len(direct) > 0 {
			p = direct
		} else {
			for _, parentName := range realmNames {
				r := c.Realms[parentName]
				for _, m := range r.RealmMembers {
					if m == realm {
						if parentPool := byRealm[parentName]; len(parentPool) > 0 {
							p = parentPool
							break
						}
					}
				}
				if len(p) > 0 {
					break
				}
			}
		}
		if len(p) == 0 {
			if defPool := byRealm[c.DefaultRealm]; len(defPool) > 0 {
				p = defPool
			} else {
				p = allSchedulers
			}
		}
		realmPool[realm] = p
		return p
	}

	hostOwner := make(map[string]string, len(c.Hosts))
	hostNames := make([]string, 0, len(c.Hosts))
	for name := range c.Hosts {
		hostNames = append(hostNames, name)
	}
	sort.Strings(hostNames)

	counters := make(map[string]int, len(c.Realms)+1)
	for _, name := range hostNames {
		h := c.Hosts[name]
		pool := resolvePool(h.Realm)
		idx := counters[h.Realm] % len(pool)
		counters[h.Realm]++
		owner := pool[idx].Name
		hostOwner[name] = owner
		sl := planPtrs[owner]
		sl.Hosts = append(sl.Hosts, h)
	}

	svcKeys := make([]domain.ServiceKey, 0, len(c.Services))
	for k := range c.Services {
		svcKeys = append(svcKeys, k)
	}
	slices.SortFunc(svcKeys, compareServiceKeys)

	fallbackOwner := allSchedulers[0].Name
	for _, k := range svcKeys {
		svc := c.Services[k]
		owner := hostOwner[svc.HostName]
		if owner == "" {
			owner = fallbackOwner
		}
		sl := planPtrs[owner]
		sl.Services = append(sl.Services, svc)
	}

	// Route dependencies and escalations in a single O(D + E) pass using hostOwner.
	for _, hd := range c.HostDeps {
		o1 := hostOwner[hd.HostName]
		o2 := hostOwner[hd.DependentHostName]
		if o1 != "" {
			planPtrs[o1].HostDependencies = append(planPtrs[o1].HostDependencies, hd)
		}
		if o2 != "" && o2 != o1 {
			planPtrs[o2].HostDependencies = append(planPtrs[o2].HostDependencies, hd)
		}
	}
	for _, sd := range c.ServiceDeps {
		o1 := hostOwner[sd.HostName]
		o2 := hostOwner[sd.DependentHostName]
		if o1 != "" {
			planPtrs[o1].ServiceDependencies = append(planPtrs[o1].ServiceDependencies, sd)
		}
		if o2 != "" && o2 != o1 {
			planPtrs[o2].ServiceDependencies = append(planPtrs[o2].ServiceDependencies, sd)
		}
	}
	for _, he := range c.HostEscs {
		if o := hostOwner[he.HostName]; o != "" {
			planPtrs[o].HostEscalations = append(planPtrs[o].HostEscalations, he)
		}
	}
	for _, se := range c.ServiceEscs {
		if o := hostOwner[se.HostName]; o != "" {
			planPtrs[o].ServiceEscalations = append(planPtrs[o].ServiceEscalations, se)
		}
	}

	for owner, sl := range planPtrs {
		plan[owner] = *sl
	}

	return plan
}

func compareServiceKeys(a, b domain.ServiceKey) int {
	if c := cmp.Compare(a.HostName, b.HostName); c != 0 {
		return c
	}
	return cmp.Compare(a.Description, b.Description)
}

// computeConfigHash streams canonical config objects directly into SHA-256
// using a fixed 32 KiB buffer (O(1) memory instead of a ~500 MB json.Marshal blob).
func computeConfigHash(c *CompiledConfig) string {
	h := sha256.New()
	bw := bufio.NewWriterSize(h, 32*1024)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)

	hNames := make([]string, 0, len(c.Hosts))
	for k := range c.Hosts {
		hNames = append(hNames, k)
	}
	sort.Strings(hNames)
	_, _ = bw.WriteString("H\n")
	for _, k := range hNames {
		_ = enc.Encode(c.Hosts[k])
	}

	sKeys := make([]domain.ServiceKey, 0, len(c.Services))
	for k := range c.Services {
		sKeys = append(sKeys, k)
	}
	slices.SortFunc(sKeys, compareServiceKeys)
	_, _ = bw.WriteString("S\n")
	for _, k := range sKeys {
		_ = enc.Encode(c.Services[k])
	}

	rNames := make([]string, 0, len(c.Realms))
	for k := range c.Realms {
		rNames = append(rNames, k)
	}
	sort.Strings(rNames)
	_, _ = bw.WriteString("R\n")
	for _, k := range rNames {
		_ = enc.Encode(c.Realms[k])
	}

	_, _ = bw.WriteString("M\n")
	_ = enc.Encode(sortedCommands(c.Commands))
	_ = enc.Encode(sortedContacts(c.Contacts))
	_ = enc.Encode(sortedNotificationWays(c.NotificationWays))
	_ = enc.Encode(sortedTimePeriods(c.TimePeriod))
	_ = enc.Encode(sortedCheckMods(c.CheckMods))
	_ = enc.Encode(sortedResultMods(c.ResultMods))
	_ = enc.Encode(sortedBIMods(c.BIMods))
	_ = enc.Encode(sortedMacroMods(c.MacroMods))
	_ = enc.Encode(sortedTriggers(c.Triggers))
	_ = enc.Encode(c.DiscoveryRules)
	_ = enc.Encode(c.UserMacros)

	_ = bw.Flush()
	sum := h.Sum(nil)
	return hex.EncodeToString(sum)[:16]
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
