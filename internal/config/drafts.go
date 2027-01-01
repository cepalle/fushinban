// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

// ErrDelegatedFileScope explains why a delegated user may not read or replace a file.
const ErrDelegatedFileScope = "delegated users can only use configuration files whose objects are all within their contact scope"

// DraftFileChange describes a single file upsert or delete staged inside a config draft.
type DraftFileChange struct {
	Path            string `json:"path"`
	Action          string `json:"action"` // "upsert" | "delete"
	Content         string `json:"content,omitempty"`
	PreviousContent string `json:"previous_content,omitempty"`
	ExpectedSHA256  string `json:"expected_sha256,omitempty"`
	Summary         string `json:"summary,omitempty"`
}

// FileDiff holds the unified diff preview for one staged draft file change.
type FileDiff struct {
	Path   string `json:"path"`
	Action string `json:"action"` // "upsert" | "delete"
	Diff   string `json:"diff"`
}

// FormFieldSchema describes one editable form field exposed by the config editor UI.
type FormFieldSchema struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Kind        string   `json:"kind"` // text | number | select | csv | template
	Required    bool     `json:"required,omitempty"`
	Placeholder string   `json:"placeholder,omitempty"`
	Help        string   `json:"help,omitempty"`
	Options     []string `json:"options,omitempty"`
}

// NormalizeDraftChanges trims paths, drops empty-path entries, and canonicalizes
// every change action to either "delete" or "upsert".
func NormalizeDraftChanges(in []DraftFileChange) []DraftFileChange {
	out := make([]DraftFileChange, 0, len(in))
	for _, ch := range in {
		ch.Path = strings.TrimSpace(ch.Path)
		if ch.Path == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(ch.Action), "delete") {
			ch.Action = "delete"
		} else {
			ch.Action = "upsert"
		}
		out = append(out, ch)
	}
	return out
}

// ValidateDraftOverlay applies changes virtually on top of baseFiles without mutating
// baseFiles, computes per-file unified diffs, parses and compiles the resulting
// bundle, and enforces semantic delegation rules when delegatedContact is non-empty.
//
// When delegatedContact is non-empty and canRead is provided, any modified or deleted
// existing file for which canRead(path, content) returns false immediately fails
// validation with a delegation error.
func ValidateDraftOverlay(
	baseFiles map[string]string,
	changes []DraftFileChange,
	delegatedContact string,
	canRead func(path, content string) bool,
) (ValidationResult, []FileDiff) {
	delegatedContact = strings.TrimSpace(delegatedContact)

	nextFiles := make(map[string]string, len(baseFiles)+len(changes))
	for k, v := range baseFiles {
		nextFiles[k] = v
	}

	diffs := make([]FileDiff, 0, len(changes))
	for _, ch := range changes {
		p := strings.TrimSpace(ch.Path)
		if p == "" {
			continue
		}
		prev := baseFiles[p]
		if delegatedContact != "" && prev != "" && canRead != nil && !canRead(p, prev) {
			return delegationValidationIssue(p + ": " + ErrDelegatedFileScope), []FileDiff{}
		}
		if strings.EqualFold(strings.TrimSpace(ch.Action), "delete") {
			delete(nextFiles, p)
			diffs = append(diffs, FileDiff{
				Path:   p,
				Action: "delete",
				Diff:   UnifiedDiff(p, prev, ""),
			})
		} else {
			nextFiles[p] = ch.Content
			diffs = append(diffs, FileDiff{
				Path:   p,
				Action: "upsert",
				Diff:   UnifiedDiff(p, prev, ch.Content),
			})
		}
	}

	var (
		afterCfg *CompiledConfig
		val      ValidationResult
	)
	rawAfter, parseErr := ParseFiles(nextFiles)
	if parseErr != nil {
		val.Valid = false
		val.Errors = []ValidationIssue{{Severity: "error", Message: parseErr.Error()}}
	} else {
		var compErr error
		afterCfg, val, compErr = Compile(rawAfter)
		if compErr != nil {
			val.Valid = false
			val.Errors = append(val.Errors, ValidationIssue{Severity: "error", Message: compErr.Error()})
		}
	}

	if val.Valid && delegatedContact != "" {
		if dErr := checkDelegatedOverlay(baseFiles, afterCfg, changes, delegatedContact); dErr != nil {
			val.Valid = false
			val.Errors = append(val.Errors, delegationValidationIssue(dErr.Error()).Errors...)
		}
	}

	if val.Errors == nil {
		val.Errors = []ValidationIssue{}
	}
	if val.Warnings == nil {
		val.Warnings = []ValidationIssue{}
	}
	if val.Counts == nil {
		val.Counts = map[string]int{}
	}
	return val, diffs
}

func delegationValidationIssue(message string) ValidationResult {
	return ValidationResult{
		Errors:   []ValidationIssue{{Severity: "error", Object: "delegation", Message: message}},
		Warnings: []ValidationIssue{},
		Counts:   map[string]int{},
	}
}

func checkDelegatedOverlay(baseFiles map[string]string, after *CompiledConfig, changes []DraftFileChange, contact string) error {
	rawBefore, err := ParseFiles(baseFiles)
	if err != nil {
		return fmt.Errorf("the configuration in place cannot be read: %w", err)
	}
	before, _, err := Compile(rawBefore)
	if err != nil {
		return fmt.Errorf("the configuration in place cannot be read: %w", err)
	}
	if err := CheckDelegatedChange(before, after, "", "", contact); err != nil {
		return err
	}
	for _, ch := range changes {
		p := strings.TrimSpace(ch.Path)
		if p == "" || strings.EqualFold(strings.TrimSpace(ch.Action), "delete") {
			continue
		}
		if err := CheckDelegatedChange(before, after, ch.Content, baseFiles[p], contact); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	return nil
}

// BuildBulkBlockEdits surgically patches setDirs/removeKeys across every target block,
// locating each block in raw (or falling back to fallbackPath when absent) without
// mutating files or shas.
//
// If canRead is non-nil and any existing target file fails canRead(path, content),
// BuildBulkBlockEdits aborts immediately with forbidden=true. Returned changes are
// sorted deterministically by path.
func BuildBulkBlockEdits(
	files, shas map[string]string,
	raw *RawConfig,
	objType string,
	targets []BlockKey,
	setDirs map[string]string,
	removeKeys []string,
	fallbackPath string,
	canRead func(path, content string) bool,
) (changes []DraftFileChange, touched int, forbidden bool, err error) {
	objType = strings.ToLower(strings.TrimSpace(objType))
	fallbackPath = strings.TrimSpace(fallbackPath)

	modified := make(map[string]string)
	for _, tgt := range targets {
		key := tgt
		if strings.TrimSpace(key.Type) == "" {
			key.Type = objType
		}
		path, found := FindBlockFile(raw, key)
		if !found {
			if fallbackPath == "" {
				continue
			}
			path = fallbackPath
		}
		cur, ok := modified[path]
		if !ok {
			cur = files[path]
			if canRead != nil && cur != "" && !canRead(path, cur) {
				return nil, 0, true, nil
			}
		}
		next, _, upErr := UpsertBlock(cur, key, setDirs, removeKeys)
		if upErr != nil {
			return nil, 0, false, upErr
		}
		modified[path] = next
		touched++
	}
	if touched == 0 {
		return nil, 0, false, nil
	}

	changes = make([]DraftFileChange, 0, len(modified))
	for _, p := range slices.Sorted(maps.Keys(modified)) {
		changes = append(changes, DraftFileChange{
			Path:            p,
			Action:          "upsert",
			Content:         modified[p],
			PreviousContent: files[p],
			ExpectedSHA256:  shas[p],
			Summary:         fmt.Sprintf("Bulk edit (%d objects)", touched),
		})
	}
	return changes, touched, false, nil
}

// ScopedTemplates returns sorted template names of objType that are either defined
// inside files readable via canRead or transitively referenced via `use` by hosts
// or services accepted by allowsHost / allowsService.
func ScopedTemplates(
	raw *RawConfig,
	files map[string]string,
	objType string,
	canRead func(path, content string) bool,
	allowsHost func(string) bool,
	allowsService func(string, string) bool,
) []string {
	if raw == nil {
		return nil
	}
	objType = strings.ToLower(strings.TrimSpace(objType))

	tplParents := make(map[string][]string)
	readableFile := make(map[string]bool)
	allowed := make(map[string]bool)
	var queue []string

	splitCSV := func(v string) []string {
		var out []string
		for tok := range strings.SplitSeq(v, ",") {
			if t := strings.TrimSpace(tok); t != "" {
				out = append(out, t)
			}
		}
		return out
	}

	for _, b := range raw.Blocks {
		if !strings.EqualFold(b.Type, objType) {
			continue
		}
		if tname := strings.TrimSpace(b.Directives["name"].Value); tname != "" {
			tplParents[tname] = append(tplParents[tname], splitCSV(b.Directives["use"].Value)...)
			ok, checked := readableFile[b.File]
			if !checked {
				ok = canRead == nil || canRead(b.File, files[b.File])
				readableFile[b.File] = ok
			}
			if ok && !allowed[tname] {
				allowed[tname] = true
				queue = append(queue, tname)
			}
		}
		inScope := false
		switch objType {
		case "host":
			if allowsHost != nil {
				if hn := strings.TrimSpace(b.Directives["host_name"].Value); hn != "" {
					inScope = allowsHost(hn)
				}
			}
		case "service":
			if allowsService != nil {
				hn := strings.TrimSpace(b.Directives["host_name"].Value)
				sd := strings.TrimSpace(b.Directives["service_description"].Value)
				if hn != "" && sd != "" {
					inScope = allowsService(hn, sd)
				}
			}
		}
		if inScope {
			for _, u := range splitCSV(b.Directives["use"].Value) {
				if !allowed[u] {
					allowed[u] = true
					queue = append(queue, u)
				}
			}
		}
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, parent := range tplParents[cur] {
			if !allowed[parent] {
				allowed[parent] = true
				queue = append(queue, parent)
			}
		}
	}

	out := make([]string, 0, len(allowed))
	for name := range allowed {
		if _, exists := tplParents[name]; exists {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// ObjectFormSchemas returns the canonical form field definitions for each object
// type supported by the structured configuration editor. A fresh map is returned
// on every call so callers cannot mutate package state.
func ObjectFormSchemas() map[string][]FormFieldSchema {
	return map[string][]FormFieldSchema{
		"host": {
			{Key: "host_name", Label: "Host Name", Kind: "text", Required: true, Placeholder: "web-03"},
			{Key: "alias", Label: "Alias", Kind: "text", Placeholder: "Web Frontend 03"},
			{Key: "address", Label: "Address / FQDN", Kind: "text", Required: true, Placeholder: "10.0.1.20"},
			{Key: "use", Label: "Templates (use)", Kind: "template", Placeholder: "linux-base"},
			{Key: "hostgroups", Label: "Host Groups", Kind: "csv", Placeholder: "web-servers,prod"},
			{Key: "realm", Label: "Realm / Site", Kind: "text", Placeholder: "eu-west"},
			{Key: "contacts", Label: "Contacts", Kind: "csv", Placeholder: "web-lead"},
			{Key: "contact_groups", Label: "Contact Groups", Kind: "csv", Placeholder: "team-web"},
			{Key: "check_command", Label: "Check Command", Kind: "text", Placeholder: "check_icmp"},
			{Key: "check_interval", Label: "Check Interval", Kind: "text", Placeholder: "60s"},
			{Key: "business_impact", Label: "Business Impact (0-5)", Kind: "number", Placeholder: "3"},
			{Key: "fushinban_sla_target", Label: "SLA Target (%)", Kind: "number", Placeholder: "99.9"},
			{Key: "fushinban_sla_window", Label: "SLA Window", Kind: "select", Options: []string{"", "24h", "7d", "30d", "month", "quarter", "year"}},
			{Key: "fushinban_sla_period", Label: "SLA Business Period", Kind: "text", Placeholder: "workhours"},
			{Key: "labels", Label: "Labels / Tags", Kind: "csv", Placeholder: "prod,payments"},
		},
		"service": {
			{Key: "host_name", Label: "Host Name", Kind: "text", Required: true, Placeholder: "web-03"},
			{Key: "service_description", Label: "Service Description", Kind: "text", Required: true, Placeholder: "HTTPS"},
			{Key: "use", Label: "Templates (use)", Kind: "template", Placeholder: "generic-service"},
			{Key: "check_command", Label: "Check Command", Kind: "text", Placeholder: "check_http!-S, or bp_rule!web-01,HTTP | web-02,HTTP"},
			{Key: "servicegroups", Label: "Service Groups", Kind: "csv", Placeholder: "frontend"},
			{Key: "contacts", Label: "Contacts", Kind: "csv", Placeholder: "web-lead"},
			{Key: "contact_groups", Label: "Contact Groups", Kind: "csv", Placeholder: "team-web"},
			{Key: "check_interval", Label: "Check Interval", Kind: "text", Placeholder: "60s"},
			{Key: "business_impact", Label: "Business Impact (0-5)", Kind: "number", Placeholder: "4"},
			{Key: "fushinban_sla_target", Label: "SLA Target (%)", Kind: "number", Placeholder: "99.95"},
			{Key: "fushinban_sla_window", Label: "SLA Window", Kind: "select", Options: []string{"", "24h", "7d", "30d", "month", "quarter", "year"}},
			{Key: "fushinban_sla_period", Label: "SLA Business Period", Kind: "text", Placeholder: "workhours"},
		},
		"template": {
			{Key: "name", Label: "Template Name", Kind: "text", Required: true, Placeholder: "linux-prod"},
			{Key: "register", Label: "Register (0 for template)", Kind: "text", Required: true, Placeholder: "0"},
			{Key: "use", Label: "Parent Templates", Kind: "template", Placeholder: "generic-host"},
			{Key: "check_command", Label: "Check Command", Kind: "text", Placeholder: "check_icmp"},
			{Key: "check_interval", Label: "Check Interval", Kind: "text", Placeholder: "60s"},
			{Key: "retry_interval", Label: "Retry Interval", Kind: "text", Placeholder: "15s"},
			{Key: "max_check_attempts", Label: "Max Attempts", Kind: "number", Placeholder: "3"},
			{Key: "contacts", Label: "Contacts", Kind: "csv"},
			{Key: "contact_groups", Label: "Contact Groups", Kind: "csv"},
		},
		"hostgroup": {
			{Key: "hostgroup_name", Label: "Host Group Name", Kind: "text", Required: true, Placeholder: "web-servers"},
			{Key: "alias", Label: "Alias", Kind: "text", Placeholder: "Production Web Tier"},
			{Key: "members", Label: "Members", Kind: "csv", Placeholder: "web-01,web-02"},
			{Key: "realm", Label: "Realm", Kind: "text"},
			{Key: "contact_groups", Label: "Contact Groups", Kind: "csv"},
		},
		"contact": {
			{Key: "contact_name", Label: "Contact Name", Kind: "text", Required: true, Placeholder: "oncall-web"},
			{Key: "alias", Label: "Alias", Kind: "text", Placeholder: "Web On-Call"},
			{Key: "email", Label: "Email", Kind: "text", Placeholder: "oncall@example.com"},
			{Key: "use", Label: "Templates", Kind: "template"},
			{Key: "contactgroups", Label: "Contact Groups", Kind: "csv", Placeholder: "team-web"},
			{Key: "host_notification_period", Label: "Host Notification Period", Kind: "text", Placeholder: "24x7"},
			{Key: "service_notification_period", Label: "Service Notification Period", Kind: "text", Placeholder: "24x7"},
		},
	}
}
