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

	"github.com/cepalle/fushinban/internal/domain"
)

type sourceLoc struct {
	File string
	Line int
}

// CompiledConfig is the immutable, validated object graph produced by the compiler.
type CompiledConfig struct {
	Source                 string
	Hash                   string
	DefaultRealm           string
	IntervalLength         int
	GlobalSettings         domain.GlobalSettings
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
	SNMPTraps              map[string]domain.SNMPTrapRule
	DiscoveryRules         []domain.DiscoveryRule
	CollectorSources       []domain.CollectorSource
	HostTemplates          map[string]bool
	HostInheritedTemplates map[string]map[string]bool
	businessRules          map[domain.ServiceKey]BusinessRule // see BusinessRules
	locations              map[string]sourceLoc               // object label -> File:Line provenance for semantic validation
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
		"snmp_traps":                  len(c.SNMPTraps),
		"discovery_rules":             len(c.DiscoveryRules),
		"collector_sources":           len(c.CollectorSources),
	}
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
	_, res, err := compileRaw(raw, true)
	if err != nil && len(res.Errors) == 0 {
		res.Valid = false
		res.Errors = append(res.Errors, ValidationIssue{Severity: "error", Object: "compiler", File: filename, Message: err.Error()})
	}
	return res
}

// Compile compiles a RawConfig into an immutable CompiledConfig and ValidationResult.
func Compile(raw *RawConfig) (*CompiledConfig, ValidationResult, error) {
	return compileRaw(raw, false)
}

func compileRaw(raw *RawConfig, releaseRaw bool) (*CompiledConfig, ValidationResult, error) {
	var (
		cfg       *CompiledConfig
		inhIssues []ValidationIssue
		objIssues []ValidationIssue
		objWarns  []ValidationIssue
	)
	{
		hostTemplates := extractHostTemplates(raw.Blocks)
		resolvedBlocks, issues := ResolveInheritance(raw.Blocks)
		inhIssues = append(issues, checkDirectives(raw.Blocks)...)
		if releaseRaw {
			raw.Blocks = nil
		}
		cfg, objIssues, objWarns = buildObjectsWithTemplates(raw, resolvedBlocks, hostTemplates)
	}
	valErrs, valWarns := Validate(cfg)
	if releaseRaw {
		cfg.locations = nil
	}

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
		return cmp.Or(
			cmp.Compare(a.File, b.File),
			cmp.Compare(a.Line, b.Line),
			cmp.Compare(a.Object, b.Object),
			cmp.Compare(a.Message, b.Message),
		)
	})
}

func compareServiceKeys(a, b domain.ServiceKey) int {
	return cmp.Or(cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.Description, b.Description))
}

// trimTrailingNewlineWriter forwards bytes to bw while discarding the single
// trailing '\n' appended by json.Encoder.Encode with zero extra buffer allocation.
type trimTrailingNewlineWriter struct {
	bw        *bufio.Writer
	pendingNL bool
}

func (t *trimTrailingNewlineWriter) Write(p []byte) (int, error) {
	n := len(p)
	if n == 0 {
		return 0, nil
	}
	if t.pendingNL {
		if err := t.bw.WriteByte('\n'); err != nil {
			return 0, err
		}
		t.pendingNL = false
	}
	if p[n-1] == '\n' {
		t.pendingNL = true
		if n > 1 {
			if _, err := t.bw.Write(p[:n-1]); err != nil {
				return 0, err
			}
		}
		return n, nil
	}
	if _, err := t.bw.Write(p); err != nil {
		return 0, err
	}
	return n, nil
}

// encodeJSONElement writes a single JSON-encoded element directly into bw
// (without json.Encoder's trailing newline) using O(1) extra memory.
func encodeJSONElement(tw *trimTrailingNewlineWriter, elemEnc *json.Encoder, v any) error {
	tw.pendingNL = false
	return elemEnc.Encode(v)
}

// encodeSliceStream streams items as a JSON array "[e0,e1,...]\n" (or "null\n" if nil),
// matching json.Encoder.Encode(items) byte-for-byte without buffering the entire slice.
func encodeSliceStream[T any](bw *bufio.Writer, tw *trimTrailingNewlineWriter, elemEnc *json.Encoder, items []T) error {
	if items == nil {
		_, err := bw.WriteString("null\n")
		return err
	}
	if len(items) == 0 {
		_, err := bw.WriteString("[]\n")
		return err
	}
	if err := bw.WriteByte('['); err != nil {
		return err
	}
	for i := range items {
		if i > 0 {
			if err := bw.WriteByte(','); err != nil {
				return err
			}
		}
		if err := encodeJSONElement(tw, elemEnc, items[i]); err != nil {
			return err
		}
	}
	_, err := bw.WriteString("]\n")
	return err
}

// encodeSortedMapStream streams map values sorted by key as a JSON array
// (or "null\n" when empty), matching json.Encoder.Encode(sortedMapValues(m))
// byte-for-byte without materializing a []T copy of the map values.
func encodeSortedMapStream[T any](bw *bufio.Writer, tw *trimTrailingNewlineWriter, elemEnc *json.Encoder, m map[string]T, transform func(T) T) error {
	if len(m) == 0 {
		_, err := bw.WriteString("null\n")
		return err
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if err := bw.WriteByte('['); err != nil {
		return err
	}
	for i, k := range keys {
		if i > 0 {
			if err := bw.WriteByte(','); err != nil {
				return err
			}
		}
		v := m[k]
		if transform != nil {
			v = transform(v)
		}
		if err := encodeJSONElement(tw, elemEnc, v); err != nil {
			return err
		}
	}
	_, err := bw.WriteString("]\n")
	return err
}

func encodeSortedSliceCopy[T any](bw *bufio.Writer, tw *trimTrailingNewlineWriter, elemEnc *json.Encoder, src []T, cmpFn func(a, b T) int) error {
	if len(src) == 0 {
		_, err := bw.WriteString("null\n")
		return err
	}
	cp := append([]T(nil), src...)
	slices.SortFunc(cp, cmpFn)
	return encodeSliceStream(bw, tw, elemEnc, cp)
}

// computeConfigHash streams ALL canonical config collections directly into SHA-256
// one section and one element at a time using a fixed 32 KiB write buffer, avoiding
// simultaneous sorted copies and multi-megabyte JSON buffers.
func computeConfigHash(c *CompiledConfig) (string, error) {
	h := sha256.New()
	bw := bufio.NewWriterSize(h, 32*1024)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)

	tw := &trimTrailingNewlineWriter{bw: bw}
	elemEnc := json.NewEncoder(tw)
	elemEnc.SetEscapeHTML(false)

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
	if c.GlobalSettings != (domain.GlobalSettings{}) {
		if err := writeTag("GS\n"); err != nil {
			return "", err
		}
		if err := encodeVal(c.GlobalSettings); err != nil {
			return "", err
		}
	}

	{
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
	}

	{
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
	}

	if err := writeTag("R\n"); err != nil {
		return "", err
	}
	if err := encodeSortedMapStream(bw, tw, elemEnc, c.Realms, nil); err != nil {
		return "", err
	}

	if err := writeTag("M\n"); err != nil {
		return "", err
	}
	if err := encodeSortedMapStream(bw, tw, elemEnc, c.Commands, nil); err != nil {
		return "", err
	}
	if err := encodeSortedMapStream(bw, tw, elemEnc, c.Contacts, nil); err != nil {
		return "", err
	}
	if err := encodeSortedMapStream(bw, tw, elemEnc, c.NotificationWays, nil); err != nil {
		return "", err
	}
	if err := encodeSortedMapStream(bw, tw, elemEnc, c.ContactGrp, func(g domain.ContactGroup) domain.ContactGroup {
		g.Members = sortedStringsCopy(g.Members)
		g.ContactGroupMembers = sortedStringsCopy(g.ContactGroupMembers)
		return g
	}); err != nil {
		return "", err
	}
	if err := encodeSortedMapStream(bw, tw, elemEnc, c.HostGrp, func(g domain.HostGroup) domain.HostGroup {
		g.Members = sortedStringsCopy(g.Members)
		g.HostGroupMembers = sortedStringsCopy(g.HostGroupMembers)
		return g
	}); err != nil {
		return "", err
	}
	if err := encodeSortedMapStream(bw, tw, elemEnc, c.ServiceGrp, func(g domain.ServiceGroup) domain.ServiceGroup {
		if len(g.Members) > 1 {
			members := append([]domain.ServiceKey(nil), g.Members...)
			slices.SortFunc(members, compareServiceKeys)
			g.Members = members
		}
		g.ServiceGroupMembers = sortedStringsCopy(g.ServiceGroupMembers)
		return g
	}); err != nil {
		return "", err
	}
	if err := encodeSortedMapStream(bw, tw, elemEnc, c.TimePeriod, nil); err != nil {
		return "", err
	}
	if err := encodeSortedSliceCopy(bw, tw, elemEnc, c.HostDeps, compareHostDep); err != nil {
		return "", err
	}
	if err := encodeSortedSliceCopy(bw, tw, elemEnc, c.ServiceDeps, compareServiceDep); err != nil {
		return "", err
	}
	if err := encodeSortedSliceCopy(bw, tw, elemEnc, c.HostEscs, compareHostEsc); err != nil {
		return "", err
	}
	if err := encodeSortedSliceCopy(bw, tw, elemEnc, c.ServiceEscs, compareServiceEsc); err != nil {
		return "", err
	}
	if err := encodeSortedSliceCopy(bw, tw, elemEnc, c.Satellites, compareSatellite); err != nil {
		return "", err
	}
	if err := encodeSortedMapStream(bw, tw, elemEnc, c.CheckMods, nil); err != nil {
		return "", err
	}
	if err := encodeSortedMapStream(bw, tw, elemEnc, c.ResultMods, nil); err != nil {
		return "", err
	}
	if err := encodeSortedMapStream(bw, tw, elemEnc, c.BIMods, nil); err != nil {
		return "", err
	}
	if err := encodeSortedMapStream(bw, tw, elemEnc, c.MacroMods, nil); err != nil {
		return "", err
	}
	if err := encodeSortedMapStream(bw, tw, elemEnc, c.Triggers, nil); err != nil {
		return "", err
	}
	if len(c.SNMPTraps) > 0 {
		if err := encodeSortedMapStream(bw, tw, elemEnc, c.SNMPTraps, nil); err != nil {
			return "", err
		}
	}
	if err := encodeSortedSliceCopy(bw, tw, elemEnc, c.DiscoveryRules, compareDiscoveryRule); err != nil {
		return "", err
	}
	if len(c.CollectorSources) > 0 {
		if err := encodeSortedSliceCopy(bw, tw, elemEnc, c.CollectorSources, compareCollectorSource); err != nil {
			return "", err
		}
	}
	if err := encodeVal(c.UserMacros); err != nil {
		return "", err
	}

	if err := bw.Flush(); err != nil {
		return "", err
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum), nil
}

func sortedStringsCopy(in []string) []string {
	if len(in) <= 1 {
		return in
	}
	cp := append([]string(nil), in...)
	sort.Strings(cp)
	return cp
}

func compareHostDep(a, b domain.HostDependency) int {
	return cmp.Or(
		cmp.Compare(a.HostName, b.HostName),
		cmp.Compare(a.DependentHostName, b.DependentHostName),
		cmp.Compare(a.DependencyPeriod, b.DependencyPeriod),
		compareBools(a.InheritsParent, b.InheritsParent),
		slices.Compare(a.ExecutionFailureCriteria, b.ExecutionFailureCriteria),
		slices.Compare(a.NotificationFailureCriteria, b.NotificationFailureCriteria),
	)
}

func compareServiceDep(a, b domain.ServiceDependency) int {
	return cmp.Or(
		cmp.Compare(a.HostName, b.HostName),
		cmp.Compare(a.ServiceDescription, b.ServiceDescription),
		cmp.Compare(a.DependentHostName, b.DependentHostName),
		cmp.Compare(a.DependentServiceDescription, b.DependentServiceDescription),
		cmp.Compare(a.DependencyPeriod, b.DependencyPeriod),
		compareBools(a.InheritsParent, b.InheritsParent),
		slices.Compare(a.ExecutionFailureCriteria, b.ExecutionFailureCriteria),
		slices.Compare(a.NotificationFailureCriteria, b.NotificationFailureCriteria),
	)
}

func compareHostEsc(a, b domain.HostEscalation) int {
	return cmp.Or(
		cmp.Compare(a.HostName, b.HostName),
		cmp.Compare(a.FirstNotification, b.FirstNotification),
		cmp.Compare(a.LastNotification, b.LastNotification),
		cmp.Compare(a.NotificationInterval, b.NotificationInterval),
		cmp.Compare(a.EscalationPeriod, b.EscalationPeriod),
		slices.Compare(a.EscalationOptions, b.EscalationOptions),
		slices.Compare(a.Contacts, b.Contacts),
		slices.Compare(a.ContactGroups, b.ContactGroups),
		compareEscalationTimes(&a.EscalationTime, &b.EscalationTime),
	)
}

func compareServiceEsc(a, b domain.ServiceEscalation) int {
	return cmp.Or(
		cmp.Compare(a.HostName, b.HostName),
		cmp.Compare(a.ServiceDescription, b.ServiceDescription),
		cmp.Compare(a.FirstNotification, b.FirstNotification),
		cmp.Compare(a.LastNotification, b.LastNotification),
		cmp.Compare(a.NotificationInterval, b.NotificationInterval),
		cmp.Compare(a.EscalationPeriod, b.EscalationPeriod),
		slices.Compare(a.EscalationOptions, b.EscalationOptions),
		slices.Compare(a.Contacts, b.Contacts),
		slices.Compare(a.ContactGroups, b.ContactGroups),
		compareEscalationTimes(&a.EscalationTime, &b.EscalationTime),
	)
}

func compareSatellite(a, b domain.SatelliteConfig) int {
	return cmp.Or(
		cmp.Compare(string(a.Role), string(b.Role)),
		cmp.Compare(a.Name, b.Name),
		cmp.Compare(a.Realm, b.Realm),
		cmp.Compare(a.Address, b.Address),
		cmp.Compare(a.Port, b.Port),
		compareBools(a.Spare, b.Spare),
		slices.Compare(a.Modules, b.Modules),
	)
}

func compareDiscoveryRule(a, b domain.DiscoveryRule) int {
	return cmp.Or(
		cmp.Compare(a.Name, b.Name),
		slices.Compare(a.MatchesPorts, b.MatchesPorts),
		cmp.Compare(a.PortsPattern, b.PortsPattern),
		cmp.Compare(a.NotOS, b.NotOS),
		cmp.Compare(a.MatchesBanner, b.MatchesBanner),
		cmp.Compare(a.HostTemplate, b.HostTemplate),
		cmp.Compare(a.Realm, b.Realm),
		slices.Compare(a.AddHostGroups, b.AddHostGroups),
		slices.Compare(a.AddServices, b.AddServices),
	)
}

func compareCollectorSource(a, b domain.CollectorSource) int {
	return cmp.Or(
		cmp.Compare(a.Name, b.Name),
		cmp.Compare(a.SourceType, b.SourceType),
		cmp.Compare(a.Address, b.Address),
	)
}

func compareEscalationTimes(a, b *domain.EscalationTime) int {
	return cmp.Or(
		cmp.Compare(a.Name, b.Name),
		cmp.Compare(a.FirstNotificationTime, b.FirstNotificationTime),
		cmp.Compare(a.LastNotificationTime, b.LastNotificationTime),
		compareBools(a.KeepsInterval, b.KeepsInterval),
	)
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
