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
	_, res, err := Compile(raw)
	if err != nil && len(res.Errors) == 0 {
		res.Valid = false
		res.Errors = append(res.Errors, ValidationIssue{Severity: "error", Object: "compiler", File: filename, Message: err.Error()})
	}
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

	hash, hashErr := computeConfigHash(cfg)
	if hashErr != nil {
		errs = append(errs, ValidationIssue{
			Severity: "error",
			Object:   "compiler",
			Message:  fmt.Sprintf("failed to compute config hash: %v", hashErr),
		})
	}
	cfg.Hash = hash

	sortValidationIssues(errs)
	sortValidationIssues(warns)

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

func sortValidationIssues(issues []ValidationIssue) {
	if len(issues) < 2 {
		return
	}
	slices.SortFunc(issues, func(a, b ValidationIssue) int {
		if c := cmp.Compare(a.File, b.File); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Line, b.Line); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Object, b.Object); c != 0 {
			return c
		}
		return cmp.Compare(a.Message, b.Message)
	})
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

	// Prepare canonical shared metadata template once; clone deeply per scheduler
	// so no two schedulers (or CompiledConfig) share mutable backing slices or maps.
	baseMeta := domain.RealmConfigSlice{
		ConfigHash:        c.Hash,
		Commands:          sortedMapValues(c.Commands),
		Contacts:          sortedMapValues(c.Contacts),
		ContactGroups:     sortedMapValues(c.ContactGrp),
		HostGroups:        sortedMapValues(c.HostGrp),
		ServiceGroups:     sortedMapValues(c.ServiceGrp),
		TimePeriods:       sortedMapValues(c.TimePeriod),
		CheckModulations:  sortedMapValues(c.CheckMods),
		ResultModulations: sortedMapValues(c.ResultMods),
		BIModulations:     sortedMapValues(c.BIMods),
		MacroModulations:  sortedMapValues(c.MacroMods),
		NotificationWays:  sortedMapValues(c.NotificationWays),
		Triggers:          sortedMapValues(c.Triggers),
		DiscoveryRules:    c.DiscoveryRules,
		UserMacros:        c.UserMacros,
	}

	planPtrs := make(map[string]*domain.RealmConfigSlice, len(allSchedulers))
	estHostsPerSched := (len(c.Hosts) / len(allSchedulers)) + 1
	estSvcsPerSched := (len(c.Services) / len(allSchedulers)) + 1
	for _, s := range allSchedulers {
		sl := baseMeta.Clone()
		sl.Realm = s.Realm
		sl.SchedulerName = s.Name
		sl.Hosts = make([]domain.Host, 0, estHostsPerSched)
		sl.Services = make([]domain.Service, 0, estSvcsPerSched)
		planPtrs[s.Name] = &sl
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
		sl.Hosts = append(sl.Hosts, h.Clone())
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
		sl.Services = append(sl.Services, svc.Clone())
	}

	// Route dependencies and escalations in a single O(D + E) pass using hostOwner,
	// cloning each record so schedulers never share mutable criteria/contact slices.
	for _, hd := range c.HostDeps {
		o1 := hostOwner[hd.HostName]
		o2 := hostOwner[hd.DependentHostName]
		if o1 != "" {
			planPtrs[o1].HostDependencies = append(planPtrs[o1].HostDependencies, hd.Clone())
		}
		if o2 != "" && o2 != o1 {
			planPtrs[o2].HostDependencies = append(planPtrs[o2].HostDependencies, hd.Clone())
		}
	}
	for _, sd := range c.ServiceDeps {
		o1 := hostOwner[sd.HostName]
		o2 := hostOwner[sd.DependentHostName]
		if o1 != "" {
			planPtrs[o1].ServiceDependencies = append(planPtrs[o1].ServiceDependencies, sd.Clone())
		}
		if o2 != "" && o2 != o1 {
			planPtrs[o2].ServiceDependencies = append(planPtrs[o2].ServiceDependencies, sd.Clone())
		}
	}
	for _, he := range c.HostEscs {
		if o := hostOwner[he.HostName]; o != "" {
			planPtrs[o].HostEscalations = append(planPtrs[o].HostEscalations, he.Clone())
		}
	}
	for _, se := range c.ServiceEscs {
		if o := hostOwner[se.HostName]; o != "" {
			planPtrs[o].ServiceEscalations = append(planPtrs[o].ServiceEscalations, se.Clone())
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

// computeConfigHash streams ALL canonical config collections directly into SHA-256
// using a fixed 32 KiB buffer (O(1) memory) and propagates any encoding/flush error.
func computeConfigHash(c *CompiledConfig) (string, error) {
	h := sha256.New()
	bw := bufio.NewWriterSize(h, 32*1024)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)

	writeTag := func(tag string) error {
		_, err := bw.WriteString(tag)
		return err
	}
	encodeVal := func(v any) error {
		return enc.Encode(v)
	}

	if err := writeTag("D\n"); err != nil {
		return "", err
	}
	if err := encodeVal(c.DefaultRealm); err != nil {
		return "", err
	}

	hNames := make([]string, 0, len(c.Hosts))
	for k := range c.Hosts {
		hNames = append(hNames, k)
	}
	sort.Strings(hNames)
	if err := writeTag("H\n"); err != nil {
		return "", err
	}
	for _, k := range hNames {
		if err := encodeVal(c.Hosts[k]); err != nil {
			return "", err
		}
	}

	sKeys := make([]domain.ServiceKey, 0, len(c.Services))
	for k := range c.Services {
		sKeys = append(sKeys, k)
	}
	slices.SortFunc(sKeys, compareServiceKeys)
	if err := writeTag("S\n"); err != nil {
		return "", err
	}
	for _, k := range sKeys {
		if err := encodeVal(c.Services[k]); err != nil {
			return "", err
		}
	}

	if err := writeTag("R\n"); err != nil {
		return "", err
	}
	if err := encodeVal(sortedMapValues(c.Realms)); err != nil {
		return "", err
	}

	hostDeps := append([]domain.HostDependency(nil), c.HostDeps...)
	slices.SortFunc(hostDeps, func(a, b domain.HostDependency) int {
		if x := cmp.Compare(a.HostName, b.HostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.DependentHostName, b.DependentHostName); x != 0 {
			return x
		}
		return cmp.Compare(a.DependencyPeriod, b.DependencyPeriod)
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
		return cmp.Compare(a.DependencyPeriod, b.DependencyPeriod)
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
		return cmp.Compare(a.EscalationPeriod, b.EscalationPeriod)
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
		return cmp.Compare(a.EscalationPeriod, b.EscalationPeriod)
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
		return cmp.Compare(a.Port, b.Port)
	})

	discRules := append([]domain.DiscoveryRule(nil), c.DiscoveryRules...)
	slices.SortFunc(discRules, func(a, b domain.DiscoveryRule) int {
		return cmp.Compare(a.Name, b.Name)
	})

	if err := writeTag("M\n"); err != nil {
		return "", err
	}
	sections := []any{
		sortedMapValues(c.Commands),
		sortedMapValues(c.Contacts),
		sortedMapValues(c.NotificationWays),
		sortedMapValues(c.ContactGrp),
		sortedMapValues(c.HostGrp),
		sortedMapValues(c.ServiceGrp),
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
	}
	for _, sec := range sections {
		if err := encodeVal(sec); err != nil {
			return "", err
		}
	}

	if err := bw.Flush(); err != nil {
		return "", err
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum)[:16], nil
}

func sortedMapValues[T any](m map[string]T) []T {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]T, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}
