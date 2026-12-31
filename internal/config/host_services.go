// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// serviceOverrides is the directive with which a host changes the services it gets. It may be
// repeated: the values are kept in one directive, a line each.
const serviceOverrides = "service_overrides"

func appendOverride(known, d Directive) Directive {
	if strings.TrimSpace(known.Value) != "" && !strings.EqualFold(strings.TrimSpace(d.Value), "null") {
		d.Value = known.Value + "\n" + d.Value
	}
	return d
}

// hostServiceRules is what a host asks for the services that groups and templates give it.
type hostServiceRules struct {
	blk       *RawBlock
	includes  []serviceMatcher // when there are some, the only services wanted
	hasList   bool
	excludes  []serviceMatcher
	overrides []serviceOverride
}

type serviceMatcher struct {
	raw   string
	exact string
	re    *regexp.Regexp
	all   bool
}

// newServiceMatcher reads "*", "r:regular expression" or the description of a service.
func newServiceMatcher(raw string) (serviceMatcher, error) {
	raw = strings.TrimSpace(raw)
	m := serviceMatcher{raw: raw, exact: raw, all: raw == "*"}
	if expr, ok := strings.CutPrefix(raw, "r:"); ok {
		re, err := regexp.Compile(`^(?:` + expr + `)`)
		if err != nil {
			return m, fmt.Errorf("invalid regular expression %q: %w", expr, err)
		}
		m.re = re
	}
	return m, nil
}

func (m *serviceMatcher) matches(description string) bool {
	switch {
	case m.all:
		return true
	case m.re != nil:
		return m.re.MatchString(description)
	default:
		return m.exact == description
	}
}

type serviceOverride struct {
	service   serviceMatcher
	directive string
	value     string
	used      bool
}

var overrideSyntax = regexp.MustCompile(`^([^,]+),\s*(\S+)\s+(.*)$`)

// lockedDirectives cannot be overridden: they tell which service it is, or how it is defined.
var lockedDirectives = []string{"host_name", "service_description", "use", "servicegroups", "trigger", "trigger_name"}

func parseServiceOverride(raw string) (serviceOverride, error) {
	m := overrideSyntax.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return serviceOverride{}, fmt.Errorf("invalid service_overrides %q (expected \"service,directive value\")", raw)
	}
	o := serviceOverride{directive: m[2], value: strings.TrimSpace(m[3])}
	if strings.HasPrefix(o.directive, "_") {
		o.directive = strings.ToUpper(o.directive)
	} else {
		o.directive = strings.ToLower(o.directive)
	}
	if slices.Contains(lockedDirectives, o.directive) {
		return o, fmt.Errorf("service_overrides cannot change %s", o.directive)
	}
	var err error
	o.service, err = newServiceMatcher(m[1])
	return o, err
}

// readServiceRules collects what a host asks for its services, nil when it is nothing.
func (b *objectBuilder) readServiceRules(name string, blk *RawBlock) *hostServiceRules {
	includes, excludes, overrides := getStr(blk, "service_includes"), getStr(blk, "service_excludes"), getStr(blk, serviceOverrides)
	if includes == "" && excludes == "" && overrides == "" {
		return nil
	}
	rules := &hostServiceRules{blk: blk, hasList: includes != ""}
	fail := func(err error) { b.addErr("host:"+name, blk, err.Error()) }
	matchers := func(directive string) []serviceMatcher {
		var out []serviceMatcher
		for _, raw := range getList(blk, directive) {
			m, err := newServiceMatcher(raw)
			if err != nil {
				fail(fmt.Errorf("%s: %w", directive, err))
				continue
			}
			out = append(out, m)
		}
		return out
	}
	rules.includes, rules.excludes = matchers("service_includes"), matchers("service_excludes")
	for line := range strings.SplitSeq(overrides, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		o, err := parseServiceOverride(line)
		if err != nil {
			fail(err)
			continue
		}
		rules.overrides = append(rules.overrides, o)
	}
	return rules
}

// refuses reports whether the host does not want the service.
func (r *hostServiceRules) refuses(description string) bool {
	matches := func(m serviceMatcher) bool { return m.matches(description) }
	if r.hasList && !slices.ContainsFunc(r.includes, matches) {
		return true
	}
	return slices.ContainsFunc(r.excludes, matches)
}

// override returns the definition of the service as the host wants it.
func (r *hostServiceRules) override(blk *RawBlock, description string) (*RawBlock, bool) {
	var out *RawBlock
	for i := range r.overrides {
		o := &r.overrides[i]
		if !o.service.matches(description) {
			continue
		}
		o.used = true
		if out == nil {
			cp := *blk
			cp.Directives = maps.Clone(blk.Directives)
			out = &cp
		}
		if strings.EqualFold(o.value, "null") {
			delete(out.Directives, o.directive)
			continue
		}
		value := o.value
		if added, ok := strings.CutPrefix(value, "+"); ok && IsAdditiveDirectiveFor("service", o.directive) {
			value = strings.Join(mergeUniqueLists(getList(out, o.directive), splitList(added)), ",")
		}
		out.Directives[o.directive] = Directive{Key: o.directive, Value: value, File: r.blk.File, Line: r.blk.Line}
	}
	return out, out != nil
}

// reportUnusedOverrides tells which overrides changed nothing.
func (b *objectBuilder) reportUnusedOverrides() {
	for _, name := range slices.Sorted(maps.Keys(b.serviceRules)) {
		rules := b.serviceRules[name]
		for i := range rules.overrides {
			if o := &rules.overrides[i]; !o.used {
				b.addWarn("host:"+name, rules.blk, fmt.Sprintf("service_overrides names a service that the host does not have: %q", o.service.raw))
			}
		}
	}
}
