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
	IntervalLength         int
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
	warns := make([]ValidationIssue, 0, len(objWarns)+len(valWarns))
	for _, issue := range inhIssues {
		if issue.Severity == "warning" {
			warns = append(warns, issue)
		} else {
			errs = append(errs, issue)
		}
	}
	errs = append(errs, objIssues...)
	errs = append(errs, valErrs...)
	warns = append(warns, objWarns...)
	warns = append(warns, valWarns...)
	warns = append(warns, cfg.DispatchWarnings(cfg.primarySchedulers())...)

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
	if c.IntervalLength > 1 {
		if err := writeTag("IL\n"); err != nil {
			return "", err
		}
		if err := encodeVal(c.IntervalLength); err != nil {
			return "", err
		}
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
			members := append([]string(nil), hostGroups[i].Members...)
			sort.Strings(members)
			hostGroups[i].Members = members
		}
		if len(hostGroups[i].HostGroupMembers) > 1 {
			sub := append([]string(nil), hostGroups[i].HostGroupMembers...)
			sort.Strings(sub)
			hostGroups[i].HostGroupMembers = sub
		}
	}
	svcGroups := sortedMapValues(c.ServiceGrp)
	for i := range svcGroups {
		if len(svcGroups[i].Members) > 1 {
			members := append([]domain.ServiceKey(nil), svcGroups[i].Members...)
			slices.SortFunc(members, compareServiceKeys)
			svcGroups[i].Members = members
		}
		if len(svcGroups[i].ServiceGroupMembers) > 1 {
			sub := append([]string(nil), svcGroups[i].ServiceGroupMembers...)
			sort.Strings(sub)
			svcGroups[i].ServiceGroupMembers = sub
		}
	}
	contactGroups := sortedMapValues(c.ContactGrp)
	for i := range contactGroups {
		if len(contactGroups[i].Members) > 1 {
			members := append([]string(nil), contactGroups[i].Members...)
			sort.Strings(members)
			contactGroups[i].Members = members
		}
		if len(contactGroups[i].ContactGroupMembers) > 1 {
			sub := append([]string(nil), contactGroups[i].ContactGroupMembers...)
			sort.Strings(sub)
			contactGroups[i].ContactGroupMembers = sub
		}
	}

	if err := writeTag("M\n"); err != nil {
		return "", err
	}
	sections := []any{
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
	return hex.EncodeToString(sum), nil
}

func compareBools(a, b bool) int {
	switch {
	case a == b:
		return 0
	case !a:
		return -1
	default:
		return 1
	}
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
