// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// FieldProvenance explains where an effective directive value originates:
// either directly on the object ("local") or inherited from a template ("template").
type FieldProvenance struct {
	Key        string `json:"key"`
	Value      string `json:"value"`
	SourceType string `json:"source_type"` // "local" | "template"
	SourceName string `json:"source_name"`
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
}

// ObjectProvenance summarizes an object's source file, template chain, and
// directive-by-directive inheritance provenance for the form configuration editor.
type ObjectProvenance struct {
	Type      string            `json:"type"`
	Name      string            `json:"name"`
	HostName  string            `json:"host_name,omitempty"`
	File      string            `json:"file"`
	Line      int               `json:"line"`
	Templates []string          `json:"templates"`
	Fields    []FieldProvenance `json:"fields"`
}

// ListTemplates returns sorted template names (`name` directive) for objType in raw.
func ListTemplates(raw *RawConfig, objType string) []string {
	if raw == nil {
		return nil
	}
	objType = strings.ToLower(strings.TrimSpace(objType))
	seen := make(map[string]bool)
	var out []string
	for _, b := range raw.Blocks {
		if !strings.EqualFold(b.Type, objType) {
			continue
		}
		if nd, ok := b.Directives["name"]; ok {
			tname := strings.TrimSpace(nd.Value)
			if tname != "" && !seen[tname] {
				seen[tname] = true
				out = append(out, tname)
			}
		}
	}
	sort.Strings(out)
	return out
}

// FindBlockFile locates the file containing the block matching key in raw.
func FindBlockFile(raw *RawConfig, key BlockKey) (string, bool) {
	if raw == nil {
		return "", false
	}
	for _, b := range raw.Blocks {
		if rawBlockMatchesKey(b, key) {
			return b.File, true
		}
	}
	return "", false
}

func rawBlockMatchesKey(b *RawBlock, key BlockKey) bool {
	if b == nil || !strings.EqualFold(b.Type, strings.TrimSpace(key.Type)) {
		return false
	}
	get := func(k string) string {
		if d, ok := b.Directives[k]; ok {
			return strings.TrimSpace(d.Value)
		}
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(key.Type)) {
	case "host":
		return key.Name != "" && (strings.EqualFold(get("host_name"), key.Name) || strings.EqualFold(get("name"), key.Name))
	case "service":
		if key.HostName != "" && key.ServiceDesc != "" {
			return strings.EqualFold(get("host_name"), key.HostName) && strings.EqualFold(get("service_description"), key.ServiceDesc)
		}
		return key.Name != "" && strings.EqualFold(get("name"), key.Name)
	case "hostgroup":
		return key.Name != "" && (strings.EqualFold(get("hostgroup_name"), key.Name) || strings.EqualFold(get("name"), key.Name))
	case "servicegroup":
		return key.Name != "" && (strings.EqualFold(get("servicegroup_name"), key.Name) || strings.EqualFold(get("name"), key.Name))
	case "contact":
		return key.Name != "" && (strings.EqualFold(get("contact_name"), key.Name) || strings.EqualFold(get("name"), key.Name))
	case "contactgroup":
		return key.Name != "" && (strings.EqualFold(get("contactgroup_name"), key.Name) || strings.EqualFold(get("name"), key.Name))
	case "command":
		return key.Name != "" && (strings.EqualFold(get("command_name"), key.Name) || strings.EqualFold(get("name"), key.Name))
	case "timeperiod":
		return key.Name != "" && (strings.EqualFold(get("timeperiod_name"), key.Name) || strings.EqualFold(get("name"), key.Name))
	case typeSource:
		return key.Name != "" && (strings.EqualFold(get("source_name"), key.Name) || strings.EqualFold(get("name"), key.Name))
	default:
		return key.Name != "" && strings.EqualFold(get("name"), key.Name)
	}
}

// ComputeProvenance resolves effective directives and exact inheritance origins
// for one object in raw (using Nagios/Shinken left-to-right `use` precedence).
func ComputeProvenance(raw *RawConfig, key BlockKey) (*ObjectProvenance, error) {
	if raw == nil {
		return nil, fmt.Errorf("raw config is nil")
	}
	objType := strings.ToLower(strings.TrimSpace(key.Type))
	var target *RawBlock
	templates := make(map[string]*RawBlock)
	for _, b := range raw.Blocks {
		if !strings.EqualFold(b.Type, objType) {
			continue
		}
		if nd, ok := b.Directives["name"]; ok && strings.TrimSpace(nd.Value) != "" {
			templates[strings.TrimSpace(nd.Value)] = b
		}
		if target == nil && rawBlockMatchesKey(b, key) {
			target = b
		}
	}
	if target == nil {
		return nil, fmt.Errorf("%s %q not found", objType, key.Name)
	}

	resolved := make(map[string]FieldProvenance)
	var chain []string
	visited := make(map[string]bool)

	var applyTemplate func(tname string)
	applyTemplate = func(tname string) {
		if visited[tname] {
			return
		}
		visited[tname] = true
		tpl, ok := templates[tname]
		if !ok {
			return
		}
		chain = append(chain, tname)
		// Reverse `use` order so left-most template wins, matching ResolveInheritance.
		if useDir, hasUse := tpl.Directives["use"]; hasUse {
			for _, parent := range slices.Backward(splitList(useDir.Value)) {
				applyTemplate(parent)
			}
		}
		for k, d := range tpl.Directives {
			if k == "name" || k == "register" || k == "use" {
				continue
			}
			resolved[k] = FieldProvenance{
				Key:        k,
				Value:      d.Value,
				SourceType: "template",
				SourceName: tname,
				File:       d.File,
				Line:       d.Line,
			}
		}
	}

	if useDir, hasUse := target.Directives["use"]; hasUse {
		for _, tname := range slices.Backward(splitList(useDir.Value)) {
			applyTemplate(tname)
		}
	}

	localName := key.Name
	if localName == "" {
		localName = key.ServiceDesc
	}
	for k, d := range target.Directives {
		resolved[k] = FieldProvenance{
			Key:        k,
			Value:      d.Value,
			SourceType: "local",
			SourceName: localName,
			File:       d.File,
			Line:       d.Line,
		}
	}

	fields := make([]FieldProvenance, 0, len(resolved))
	for _, fp := range resolved {
		fields = append(fields, fp)
	}
	sort.Slice(fields, func(i, j int) bool { return fields[i].Key < fields[j].Key })

	return &ObjectProvenance{
		Type:      objType,
		Name:      localName,
		HostName:  key.HostName,
		File:      target.File,
		Line:      target.Line,
		Templates: chain,
		Fields:    fields,
	}, nil
}
