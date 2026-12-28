// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"sort"
	"strings"
)

var additiveKeys = map[string]bool{
	"parents":                     true,
	"hostgroups":                  true,
	"hostgroup_name":              true,
	"servicegroups":               true,
	"service_groups":              true,
	"contacts":                    true,
	"contact_groups":              true,
	"contactgroups":               true,
	"members":                     true,
	"exclude":                     true,
	"realm_members":               true,
	"modules":                     true,
	"check_modulations":           true,
	"result_modulations":          true,
	"business_impact_modulations": true,
	"criticity_modulations":       true,
	"macro_modulations":           true,
	"notificationways":            true,
	"triggers":                    true,
}

// ResolveInheritance expands Nagios/Shinken templates (register 0 + use t1,t2),
// additive "+" list directives, "null" directive cancellations, and detects cycles.
func ResolveInheritance(blocks []*RawBlock) ([]*RawBlock, []ValidationIssue) {
	templates := make(map[string]map[string]*RawBlock)
	var issues []ValidationIssue

	for _, b := range blocks {
		nameDir, hasName := b.Directives["name"]
		if !hasName || strings.TrimSpace(nameDir.Value) == "" {
			continue
		}
		if templates[b.Type] == nil {
			templates[b.Type] = make(map[string]*RawBlock)
		}
		tname := strings.TrimSpace(nameDir.Value)
		if prev, exists := templates[b.Type][tname]; exists {
			issues = append(issues, ValidationIssue{
				Severity: "error",
				Object:   b.Type + ":" + tname,
				File:     b.File,
				Line:     b.Line,
				Message:  fmt.Sprintf("duplicate template name %q (previously defined at %s:%d)", tname, prev.File, prev.Line),
			})
			continue
		}
		templates[b.Type][tname] = b
	}

	resolved := make([]*RawBlock, 0, len(blocks))
	for _, b := range blocks {
		if isTemplate(b) {
			continue
		}
		merged, err := flattenBlock(b, templates[b.Type], make(map[*RawBlock]bool))
		if err != nil {
			issues = append(issues, ValidationIssue{
				Severity: "error",
				Object:   b.Type,
				File:     b.File,
				Line:     b.Line,
				Message:  err.Error(),
			})
			continue
		}
		resolved = append(resolved, merged)
	}
	return resolved, issues
}

func isTemplate(b *RawBlock) bool {
	reg, ok := b.Directives["register"]
	if !ok {
		return false
	}
	v := strings.TrimSpace(reg.Value)
	return v == "0" || strings.EqualFold(v, "false")
}

func flattenBlock(b *RawBlock, pool map[string]*RawBlock, visiting map[*RawBlock]bool) (*RawBlock, error) {
	if visiting[b] {
		name := b.Directives["name"].Value
		return nil, fmt.Errorf("circular template inheritance involving %s %q", b.Type, name)
	}
	visiting[b] = true
	defer delete(visiting, b)

	out := make(map[string]Directive)
	inherited := make(map[string]bool)

	if useDir, ok := b.Directives["use"]; ok && strings.TrimSpace(useDir.Value) != "" {
		names := splitList(useDir.Value)
		// Nagios/Shinken gives precedence to the leftmost template in "use a,b".
		// Apply from right to left so earlier templates win when overriding.
		for i := len(names) - 1; i >= 0; i-- {
			tname := names[i]
			tpl, exists := pool[tname]
			if !exists {
				return nil, fmt.Errorf("%s:%d: unknown %s template %q", useDir.File, useDir.Line, b.Type, tname)
			}
			flatTpl, err := flattenBlock(tpl, pool, visiting)
			if err != nil {
				return nil, err
			}
			inherited[tname] = true
			for anc := range flatTpl.InheritedTemplates {
				inherited[anc] = true
			}
			mergeDirectives(out, flatTpl.Directives)
		}
	}
	if nameDir, ok := b.Directives["name"]; ok && strings.TrimSpace(nameDir.Value) != "" {
		inherited[strings.TrimSpace(nameDir.Value)] = true
	}

	mergeDirectives(out, b.Directives)

	// Remove template-only keys from concrete objects.
	delete(out, "use")
	delete(out, "name")
	delete(out, "register")

	// Remove explicitly cancelled "null" directives.
	for k, d := range out {
		if strings.EqualFold(strings.TrimSpace(d.Value), "null") {
			delete(out, k)
		}
	}

	keys := make([]string, 0, len(out))
	for k := range out {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ordered := make([]Directive, 0, len(out))
	for _, k := range keys {
		ordered = append(ordered, out[k])
	}
	return &RawBlock{
		Type:               b.Type,
		File:               b.File,
		Line:               b.Line,
		Directives:         out,
		Ordered:            ordered,
		InheritedTemplates: inherited,
	}, nil
}

func mergeDirectives(dst, src map[string]Directive) {
	for k, d := range src {
		if k == "use" || k == "name" || k == "register" {
			continue
		}
		val := strings.TrimSpace(d.Value)
		if strings.EqualFold(val, "null") {
			dst[k] = d
			continue
		}
		if strings.HasPrefix(val, "+") && additiveKeys[k] {
			addition := strings.TrimSpace(val[1:])
			if existing, ok := dst[k]; ok && strings.TrimSpace(existing.Value) != "" && !strings.EqualFold(strings.TrimSpace(existing.Value), "null") {
				combined := mergeUniqueLists(splitList(existing.Value), splitList(addition))
				dst[k] = Directive{Key: k, Value: strings.Join(combined, ","), File: d.File, Line: d.Line}
				continue
			}
			dst[k] = Directive{Key: k, Value: addition, File: d.File, Line: d.Line}
			continue
		}
		dst[k] = d
	}
}

func splitList(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func mergeUniqueLists(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, item := range a {
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	for _, item := range b {
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}
