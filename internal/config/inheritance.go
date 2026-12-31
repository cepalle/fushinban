// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Additive "+" inheritance directives are declared in objectSpecs and
// materialized into additiveKeys at package init (see object_spec.go).

// ResolveInheritance expands Nagios/Shinken templates (register 0 + use t1,t2),
// additive "+" list directives, "null" directive cancellations, and detects cycles.
func ResolveInheritance(blocks []*RawBlock) ([]*RawBlock, []ValidationIssue) {
	for _, b := range blocks {
		useMainNames(b)
	}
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
	var missing missingTemplates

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
		var tplOrdered [][]Directive

		if useDir, ok := b.Directives["use"]; ok && strings.TrimSpace(useDir.Value) != "" {
			names := splitList(useDir.Value)
			for _, tname := range slices.Backward(names) {
				tpl, exists := pool[tname]
				if !exists {
					missing.add(b.Type, tname, &useDir)
					if inherited != nil {
						inherited[tname] = true // services may be attached to it
					}
					continue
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
				if b.Type == "timeperiod" && len(flatTpl.Ordered) > 0 {
					tplOrdered = append(tplOrdered, flatTpl.Ordered)
				}
				mergeDirectives(out, flatTpl.Directives, b.Type)
			}
		}
		if inherited != nil {
			if nameDir, ok := b.Directives["name"]; ok && strings.TrimSpace(nameDir.Value) != "" {
				inherited[strings.TrimSpace(nameDir.Value)] = true
			}
		}
		mergeDirectives(out, b.Directives, b.Type)
		delete(out, "use")
		delete(out, "name")
		delete(out, "register")
		// Preserve "null" tombstones in flattened templates so concrete merges
		// still cancel directives inherited from lower-precedence sibling templates.

		var ordered []Directive
		if b.Type == "timeperiod" {
			ordered = buildTimePeriodOrdered(tplOrdered, b.Ordered, out)
		}

		flat := &RawBlock{
			Type:               b.Type,
			File:               b.File,
			Line:               b.Line,
			Directives:         out,
			Ordered:            ordered,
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
		if !isTemplate(b) || b.Type == "service" {
			concrete = append(concrete, b)
		}
	}

	// Pre-flatten all templates in deterministic sorted order before parallel read-only phase.
	// Broken/cyclic templates are recorded in tplErr; unused ones are still reported below.
	tplTypes := make([]string, 0, len(templates))
	for typ := range templates {
		tplTypes = append(tplTypes, typ)
	}
	sort.Strings(tplTypes)
	for _, typ := range tplTypes {
		pool := templates[typ]
		tplNames := make([]string, 0, len(pool))
		for tname := range pool {
			tplNames = append(tplNames, tname)
		}
		sort.Strings(tplNames)
		for _, tname := range tplNames {
			tpl := pool[tname]
			if _, err := flattenTemplate(tpl, pool); err != nil && tplErr[tpl] == nil {
				tplErr[tpl] = err
			}
		}
	}

	// Stage 2: Resolve concrete blocks (parallelized across CPU cores for large configs).
	type resolveSlot struct {
		block   *RawBlock
		issue   *ValidationIssue
		errTpl  *RawBlock
		missing []string
	}
	slots := make([]resolveSlot, len(concrete))

	resolveOne := func(idx int) {
		b := concrete[idx]
		merged, errTpl, err := flattenConcreteBlock(b, memo[b.Type], templates[b.Type], tplErr, &slots[idx].missing)
		if isTemplate(b) {
			// Only a service of host templates is more than a model for others. What is wrong with
			// it is told where it is used, or below.
			if err == nil && getStr(merged, "host_name") != "" {
				merged.attached, merged.index = true, idx
				slots[idx].block = merged
			}
			slots[idx].missing = nil
			return
		}
		if err != nil {
			slots[idx].issue = &ValidationIssue{
				Severity: "error",
				Object:   b.Type,
				File:     b.File,
				Line:     b.Line,
				Message:  err.Error(),
			}
			slots[idx].errTpl = errTpl
			return
		}
		merged.index = idx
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
			end := min(start+chunk, len(concrete))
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

	reportedErrTpls := make(map[*RawBlock]bool)
	resolved := make([]*RawBlock, 0, len(concrete))
	for i := range slots {
		for _, tname := range slots[i].missing {
			use := concrete[i].Directives["use"]
			missing.add(concrete[i].Type, tname, &use)
		}
		if slots[i].issue != nil {
			issues = append(issues, *slots[i].issue)
			if slots[i].errTpl != nil {
				reportedErrTpls[slots[i].errTpl] = true
			}
		} else if slots[i].block != nil {
			resolved = append(resolved, slots[i].block)
		}
	}

	issues = append(issues, missing.issues()...)

	// Report unused cyclic templates deterministically.
	for _, typ := range tplTypes {
		pool := templates[typ]
		tplNames := make([]string, 0, len(pool))
		for tname := range pool {
			tplNames = append(tplNames, tname)
		}
		sort.Strings(tplNames)
		for _, tname := range tplNames {
			tpl := pool[tname]
			err := tplErr[tpl]
			if err == nil || reportedErrTpls[tpl] {
				continue
			}
			issues = append(issues, ValidationIssue{
				Severity: "error",
				Object:   tpl.Type + ":" + tname,
				File:     tpl.File,
				Line:     tpl.Line,
				Message:  fmt.Sprintf("unused template: %s", err.Error()),
			})
		}
	}
	return resolved, issues
}

// missingTemplates remembers the templates that do not exist, and the first block that uses each.
// Like Shinken, the objects do without them.
type missingTemplates struct {
	order []templateRef
	first map[templateRef]*missingTemplate
}

type templateRef struct{ objType, name string }

type missingTemplate struct {
	use   Directive
	count int
}

func (m *missingTemplates) add(objType, name string, use *Directive) {
	ref := templateRef{objType, name}
	if known := m.first[ref]; known != nil {
		known.count++
		return
	}
	if m.first == nil {
		m.first = make(map[templateRef]*missingTemplate)
	}
	m.first[ref] = &missingTemplate{use: *use, count: 1}
	m.order = append(m.order, ref)
}

func (m *missingTemplates) issues() []ValidationIssue {
	out := make([]ValidationIssue, 0, len(m.order))
	for _, ref := range m.order {
		t := m.first[ref]
		msg := fmt.Sprintf("unknown %s template %q: it is ignored", ref.objType, ref.name)
		if t.count > 1 {
			msg += fmt.Sprintf(", as in %d other definitions", t.count-1)
		}
		out = append(out, ValidationIssue{Severity: "warning", Object: ref.objType, File: t.use.File, Line: t.use.Line, Message: msg})
	}
	return out
}

func isTemplate(b *RawBlock) bool {
	reg, ok := b.Directives["register"]
	if !ok {
		return false
	}
	v := strings.TrimSpace(reg.Value)
	return v == "0" || strings.EqualFold(v, "false")
}

func flattenConcreteBlock(b *RawBlock, memoPool, rawPool map[string]*RawBlock, tplErr map[*RawBlock]error, missing *[]string) (*RawBlock, *RawBlock, error) {
	outCap := len(b.Directives) + 6
	if useDir, ok := b.Directives["use"]; ok && strings.TrimSpace(useDir.Value) != "" {
		first := strings.TrimSpace(useDir.Value)
		if comma := strings.IndexByte(first, ','); comma >= 0 {
			first = strings.TrimSpace(first[:comma])
		}
		if ft := memoPool[first]; ft != nil {
			outCap = len(b.Directives) + len(ft.Directives)
		}
	}
	out := make(map[string]Directive, outCap)
	var inherited map[string]bool
	if b.Type == "host" {
		inherited = make(map[string]bool, 4)
	}
	var tplOrdered [][]Directive

	if useDir, ok := b.Directives["use"]; ok && strings.TrimSpace(useDir.Value) != "" {
		names := splitList(useDir.Value)
		// In Shinken 2.4 discoveryrule blocks, "use" / "+use" specifies the template(s)
		// applied to discovered hosts rather than inheritance for the rule itself.
		if b.Type == "discoveryrule" {
			allRuleTemplates := true
			for _, tn := range names {
				tn = strings.TrimSpace(strings.TrimPrefix(tn, "+"))
				if tn == "" {
					continue
				}
				if _, exists := rawPool[tn]; !exists {
					allRuleTemplates = false
					break
				}
			}
			if !allRuleTemplates {
				cleaned := make([]string, 0, len(names))
				for _, tn := range names {
					tn = strings.TrimSpace(strings.TrimPrefix(tn, "+"))
					if tn != "" {
						cleaned = append(cleaned, tn)
					}
				}
				if len(cleaned) > 0 {
					out["use_templates"] = Directive{Key: "use_templates", Value: strings.Join(cleaned, ","), File: useDir.File, Line: useDir.Line}
				}
				names = nil
			}
		}
		// Nagios/Shinken gives precedence to the leftmost template in "use a,b".
		// Apply from right to left so earlier templates win when overriding.
		// Keep leading "+" until all templates and concrete directives are merged
		// so multi-pack compositions (e.g. use pack-http-host,pack-linux-host) accumulate.
		for _, tname := range slices.Backward(names) {
			rawTpl, exists := rawPool[tname]
			if !exists {
				*missing = append(*missing, tname)
				if inherited != nil {
					inherited[tname] = true // services may be attached to it
				}
				continue
			}
			if err := tplErr[rawTpl]; err != nil {
				return nil, rawTpl, err
			}
			flatTpl := memoPool[tname]
			if flatTpl == nil {
				return nil, nil, fmt.Errorf("%s:%d: unknown %s template %q", useDir.File, useDir.Line, b.Type, tname)
			}
			if inherited != nil {
				inherited[tname] = true
				for anc := range flatTpl.InheritedTemplates {
					inherited[anc] = true
				}
			}
			if b.Type == "timeperiod" && len(flatTpl.Ordered) > 0 {
				tplOrdered = append(tplOrdered, flatTpl.Ordered)
			}
			mergeDirectives(out, flatTpl.Directives, b.Type)
		}
	}
	if inherited != nil {
		if nameDir, ok := b.Directives["name"]; ok && strings.TrimSpace(nameDir.Value) != "" {
			inherited[strings.TrimSpace(nameDir.Value)] = true
		}
	}

	mergeDirectives(out, b.Directives, b.Type)

	// In Shinken 2.4 discoveryrule blocks, "+use" sets templates applied to discovered hosts.
	if b.Type == "discoveryrule" {
		if plusUse, ok := b.Directives["+use"]; ok && strings.TrimSpace(plusUse.Value) != "" {
			var existing []string
			if cur, hasCur := out["use_templates"]; hasCur {
				existing = splitList(cur.Value)
			}
			combined := mergeUniqueLists(existing, splitList(plusUse.Value))
			out["use_templates"] = Directive{Key: "use_templates", Value: strings.Join(combined, ","), File: plusUse.File, Line: plusUse.Line}
			delete(out, "+use")
		}
	}

	// Remove template-only keys from concrete objects.
	delete(out, "use")
	delete(out, "name")
	delete(out, "register")

	// Remove explicitly cancelled "null" directives and finalize any remaining
	// leading "+" prefixes on additive directives once all templates are merged.
	var adds, refuses [2]bool // contacts, contact groups
	for k, d := range out {
		val := strings.TrimSpace(d.Value)
		switch k {
		case "contacts":
			adds[0], refuses[0] = strings.HasPrefix(val, "+"), strings.EqualFold(val, "null")
		case "contact_groups", "contactgroups":
			adds[1], refuses[1] = strings.HasPrefix(val, "+"), strings.EqualFold(val, "null")
		default:
		}
		if strings.EqualFold(val, "null") {
			delete(out, k)
			continue
		}
		if strings.HasPrefix(val, "+") && IsAdditiveDirectiveFor(b.Type, k) {
			out[k] = Directive{Key: k, Value: strings.TrimSpace(val[1:]), File: d.File, Line: d.Line}
		}
	}

	// Only timeperiod blocks require deterministic Ordered directive iteration.
	var ordered []Directive
	if b.Type == "timeperiod" {
		ordered = buildTimePeriodOrdered(tplOrdered, b.Ordered, out)
	}
	return &RawBlock{
		addsContacts:       adds[0],
		addsContactGroups:  adds[1],
		refusesContacts:    refuses[0] || refuses[1],
		Type:               b.Type,
		File:               b.File,
		Line:               b.Line,
		Directives:         out,
		Ordered:            ordered,
		InheritedTemplates: inherited,
	}, nil, nil
}

// buildTimePeriodOrdered preserves repeated timeperiod directives (such as
// multiple date exceptions with the same key) while honoring template precedence,
// null cancellations, and merged exclude lists.
func buildTimePeriodOrdered(tplOrdered [][]Directive, ownOrdered []Directive, out map[string]Directive) []Directive {
	if len(tplOrdered) == 0 && len(ownOrdered) == 0 {
		keys := make([]string, 0, len(out))
		for k := range out {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		ordered := make([]Directive, 0, len(out))
		for _, k := range keys {
			ordered = append(ordered, out[k])
		}
		return ordered
	}

	// For each non-exclude key, the last source defining it wins (templates are
	// supplied right-to-left so earlier templates and ownOrdered win).
	winners := make(map[string][]Directive, len(out))
	for _, slice := range tplOrdered {
		grouped := groupTimePeriodDirectives(slice)
		for k, dirs := range grouped {
			if _, keep := out[k]; !keep {
				continue
			}
			winners[k] = dirs
		}
	}
	ownGrouped := groupTimePeriodDirectives(ownOrdered)
	for k, dirs := range ownGrouped {
		if _, keep := out[k]; !keep {
			continue
		}
		winners[k] = dirs
	}

	keys := make([]string, 0, len(out))
	for k := range out {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var ordered []Directive
	for _, k := range keys {
		if k == "exclude" {
			ordered = append(ordered, out[k])
			continue
		}
		if dirs, ok := winners[k]; ok && len(dirs) > 0 {
			ordered = append(ordered, dirs...)
			continue
		}
		ordered = append(ordered, out[k])
	}
	return ordered
}

func groupTimePeriodDirectives(dirs []Directive) map[string][]Directive {
	grouped := make(map[string][]Directive, len(dirs))
	for _, d := range dirs {
		k := strings.ToLower(d.Key)
		if k == "use" || k == "name" || k == "register" || k == "exclude" {
			continue
		}
		d.Key = k
		grouped[k] = append(grouped[k], d)
	}
	return grouped
}

func mergeDirectives(dst, src map[string]Directive, objType string) {
	isTP := objType == "timeperiod"
	// Iterate deterministically when normalizing timeperiod keys so casing collisions
	// resolve predictably regardless of Go map iteration order.
	if isTP && len(src) > 1 {
		keys := make([]string, 0, len(src))
		for k := range src {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			mergeSingleDirective(dst, k, src[k], objType, isTP)
		}
		return
	}
	for k, d := range src {
		mergeSingleDirective(dst, k, d, objType, isTP)
	}
}

var additiveAliases = map[string][]string{
	"hostgroups":                  {"hostgroup_name"},
	"hostgroup_name":              {"hostgroups"},
	"dependent_hostgroups":        {"dependent_hostgroup_name"},
	"dependent_hostgroup_name":    {"dependent_hostgroups"},
	"servicegroups":               {"service_groups", "servicegroup_name"},
	"service_groups":              {"servicegroups", "servicegroup_name"},
	"servicegroup_name":           {"servicegroups", "service_groups"},
	"dependent_servicegroups":     {"dependent_servicegroup_name"},
	"dependent_servicegroup_name": {"dependent_servicegroups"},
	"contactgroups":               {"contact_groups"},
	"contact_groups":              {"contactgroups"},
	"business_impact_modulations": {"criticity_modulations"},
	"criticity_modulations":       {"business_impact_modulations"},
	"check_modulations":           {"checkmodulations"},
	"checkmodulations":            {"check_modulations"},
	"result_modulations":          {"resultmodulations"},
	"resultmodulations":           {"result_modulations"},
	"macro_modulations":           {"macromodulations"},
	"macromodulations":            {"macro_modulations"},
}

func mergeSingleDirective(dst map[string]Directive, k string, d Directive, objType string, isTP bool) {
	if isTP {
		k = strings.ToLower(k)
		d.Key = k
	}
	if k == "use" || k == "name" || k == "register" {
		return
	}
	if k == serviceOverrides {
		// Those of an object complete those of its templates.
		dst[k] = appendOverride(dst[k], d)
		return
	}
	val := strings.TrimSpace(d.Value)
	isKeyAdditive := strings.HasPrefix(k, "+")
	if isKeyAdditive {
		strippedKey := strings.TrimSpace(k[1:])
		if IsAdditiveDirectiveFor(objType, strippedKey) {
			k = strippedKey
			d.Key = k
			if !strings.HasPrefix(val, "+") && !strings.EqualFold(val, "null") {
				val = "+" + val
				d.Value = val
			}
		}
	}
	if strings.EqualFold(val, "null") {
		dst[k] = d
		for _, alias := range additiveAliases[k] {
			if IsAdditiveDirectiveFor(objType, alias) {
				delete(dst, alias)
			}
		}
		return
	}
	if strings.HasPrefix(val, "+") && IsAdditiveDirectiveFor(objType, k) {
		addition := strings.TrimSpace(val[1:])
		existingKey := k
		existing, ok := dst[k]
		if !ok || strings.TrimSpace(existing.Value) == "" {
			for _, alias := range additiveAliases[k] {
				if ae, aok := dst[alias]; aok && strings.TrimSpace(ae.Value) != "" {
					existing = ae
					ok = true
					existingKey = alias
					break
				}
			}
		}
		if ok && strings.TrimSpace(existing.Value) != "" && !strings.EqualFold(strings.TrimSpace(existing.Value), "null") {
			exVal := strings.TrimSpace(existing.Value)
			keepPlus := strings.HasPrefix(exVal, "+")
			if keepPlus {
				exVal = strings.TrimSpace(exVal[1:])
			}
			combined := mergeUniqueLists(splitList(exVal), splitList(addition))
			joined := strings.Join(combined, ",")
			if keepPlus && joined != "" {
				joined = "+" + joined
			}
			if existingKey != k {
				delete(dst, existingKey)
			}
			dst[k] = Directive{Key: k, Value: joined, File: d.File, Line: d.Line}
			return
		}
		dst[k] = Directive{Key: k, Value: "+" + addition, File: d.File, Line: d.Line}
		return
	}
	dst[k] = d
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
	total := len(a) + len(b)
	if total <= 8 {
		out := make([]string, 0, total)
		for _, item := range a {
			if !slices.Contains(out, item) {
				out = append(out, item)
			}
		}
		for _, item := range b {
			if !slices.Contains(out, item) {
				out = append(out, item)
			}
		}
		return out
	}
	seen := make(map[string]bool, total)
	out := make([]string, 0, total)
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
