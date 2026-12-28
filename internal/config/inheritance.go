// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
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

	// Stage 1: Pre-flatten and memoize every template once using 3-color DFS cycle detection.
	// This collapses O(N * 2^D * K log K) repeated recursive flattening into O(T * K) total.
	memo := make(map[string]map[string]*RawBlock, len(templates))
	tplState := make(map[*RawBlock]uint8) // 0=unvisited, 1=visiting, 2=done
	tplErr := make(map[*RawBlock]error)

	var flattenTemplate func(b *RawBlock, pool map[string]*RawBlock) (*RawBlock, error)
	flattenTemplate = func(b *RawBlock, pool map[string]*RawBlock) (*RawBlock, error) {
		if tplState[b] == 2 {
			if err := tplErr[b]; err != nil {
				return nil, err
			}
			tname := strings.TrimSpace(b.Directives["name"].Value)
			return memo[b.Type][tname], nil
		}
		if tplState[b] == 1 {
			name := b.Directives["name"].Value
			return nil, fmt.Errorf("circular template inheritance involving %s %q", b.Type, name)
		}
		tplState[b] = 1

		out := make(map[string]Directive, len(b.Directives)+4)
		var inherited map[string]bool
		if b.Type == "host" {
			inherited = make(map[string]bool, 4)
		}

		if useDir, ok := b.Directives["use"]; ok && strings.TrimSpace(useDir.Value) != "" {
			names := splitList(useDir.Value)
			for i := len(names) - 1; i >= 0; i-- {
				tname := names[i]
				tpl, exists := pool[tname]
				if !exists {
					err := fmt.Errorf("%s:%d: unknown %s template %q", useDir.File, useDir.Line, b.Type, tname)
					tplState[b] = 2
					tplErr[b] = err
					return nil, err
				}
				flatTpl, err := flattenTemplate(tpl, pool)
				if err != nil {
					tplState[b] = 2
					tplErr[b] = err
					return nil, err
				}
				if inherited != nil {
					inherited[tname] = true
					for anc := range flatTpl.InheritedTemplates {
						inherited[anc] = true
					}
				}
				mergeDirectives(out, flatTpl.Directives)
			}
		}
		if inherited != nil {
			if nameDir, ok := b.Directives["name"]; ok && strings.TrimSpace(nameDir.Value) != "" {
				inherited[strings.TrimSpace(nameDir.Value)] = true
			}
		}
		mergeDirectives(out, b.Directives)
		delete(out, "use")
		delete(out, "name")
		delete(out, "register")
		for k, d := range out {
			if strings.EqualFold(strings.TrimSpace(d.Value), "null") {
				delete(out, k)
			}
		}

		flat := &RawBlock{
			Type:               b.Type,
			File:               b.File,
			Line:               b.Line,
			Directives:         out,
			InheritedTemplates: inherited,
		}
		if memo[b.Type] == nil {
			memo[b.Type] = make(map[string]*RawBlock, len(pool))
		}
		tname := strings.TrimSpace(b.Directives["name"].Value)
		memo[b.Type][tname] = flat
		tplState[b] = 2
		return flat, nil
	}

	// Collect concrete blocks so we can resolve them in parallel into deterministic index slots.
	concrete := make([]*RawBlock, 0, len(blocks))
	for _, b := range blocks {
		if !isTemplate(b) {
			concrete = append(concrete, b)
		}
	}

	// Pre-flatten all templates referenced (or declared) sequentially before parallel read-only phase.
	for _, pool := range templates {
		for _, tpl := range pool {
			_, _ = flattenTemplate(tpl, pool)
		}
	}

	// Stage 2: Resolve concrete blocks (parallelized across CPU cores for large configs).
	type resolveSlot struct {
		block *RawBlock
		issue *ValidationIssue
	}
	slots := make([]resolveSlot, len(concrete))

	resolveOne := func(idx int) {
		b := concrete[idx]
		merged, err := flattenConcreteBlock(b, memo[b.Type], templates[b.Type], tplErr)
		if err != nil {
			slots[idx].issue = &ValidationIssue{
				Severity: "error",
				Object:   b.Type,
				File:     b.File,
				Line:     b.Line,
				Message:  err.Error(),
			}
			return
		}
		slots[idx].block = merged
	}

	workers := runtime.GOMAXPROCS(0)
	if len(concrete) < 256 || workers <= 1 {
		for i := range concrete {
			resolveOne(i)
		}
	} else {
		if workers > len(concrete) {
			workers = len(concrete)
		}
		chunk := (len(concrete) + workers - 1) / workers
		var wg sync.WaitGroup
		for w := range workers {
			start := w * chunk
			if start >= len(concrete) {
				break
			}
			end := start + chunk
			if end > len(concrete) {
				end = len(concrete)
			}
			wg.Add(1)
			go func(lo, hi int) {
				defer wg.Done()
				for i := lo; i < hi; i++ {
					resolveOne(i)
				}
			}(start, end)
		}
		wg.Wait()
	}

	resolved := make([]*RawBlock, 0, len(concrete))
	for i := range slots {
		if slots[i].issue != nil {
			issues = append(issues, *slots[i].issue)
		} else if slots[i].block != nil {
			resolved = append(resolved, slots[i].block)
		}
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

func flattenConcreteBlock(b *RawBlock, memoPool, rawPool map[string]*RawBlock, tplErr map[*RawBlock]error) (*RawBlock, error) {
	out := make(map[string]Directive, len(b.Directives)+6)
	var inherited map[string]bool
	if b.Type == "host" {
		inherited = make(map[string]bool, 4)
	}

	if useDir, ok := b.Directives["use"]; ok && strings.TrimSpace(useDir.Value) != "" {
		names := splitList(useDir.Value)
		// Nagios/Shinken gives precedence to the leftmost template in "use a,b".
		// Apply from right to left so earlier templates win when overriding.
		for i := len(names) - 1; i >= 0; i-- {
			tname := names[i]
			rawTpl, exists := rawPool[tname]
			if !exists {
				return nil, fmt.Errorf("%s:%d: unknown %s template %q", useDir.File, useDir.Line, b.Type, tname)
			}
			if err := tplErr[rawTpl]; err != nil {
				return nil, err
			}
			flatTpl := memoPool[tname]
			if flatTpl == nil {
				return nil, fmt.Errorf("%s:%d: unknown %s template %q", useDir.File, useDir.Line, b.Type, tname)
			}
			if inherited != nil {
				inherited[tname] = true
				for anc := range flatTpl.InheritedTemplates {
					inherited[anc] = true
				}
			}
			mergeDirectives(out, flatTpl.Directives)
		}
	}
	if inherited != nil {
		if nameDir, ok := b.Directives["name"]; ok && strings.TrimSpace(nameDir.Value) != "" {
			inherited[strings.TrimSpace(nameDir.Value)] = true
		}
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

	// Only timeperiod blocks require deterministic Ordered directive iteration.
	var ordered []Directive
	if b.Type == "timeperiod" {
		keys := make([]string, 0, len(out))
		for k := range out {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		ordered = make([]Directive, 0, len(out))
		for _, k := range keys {
			ordered = append(ordered, out[k])
		}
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
