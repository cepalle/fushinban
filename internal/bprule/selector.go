// SPDX-License-Identifier: AGPL-3.0-or-later

package bprule

import (
	"regexp"
	"slices"
	"strings"
)

// GroupLookup is implemented by the StateLookup values that know the groups of objects.
type GroupLookup interface {
	HostGroupMembers(groupName string) []string
	ServiceGroupMembers(groupName string) []NodeID
}

// LabelLookup is implemented by the StateLookup values that know the labels of objects and the
// templates of hosts.
type LabelLookup interface {
	HostsWithTemplate(template string) []string
	HostsWithLabel(label string) []string
	ServicesWithLabel(label string) []NodeID
}

// The selectors of Shinken: "g:group", "r:regular expression", "l:label" and "t:template". "h:group"
// is another way to write "g:group" for hosts.
const (
	hostFlags    = "grlth"
	serviceFlags = "grl"
)

// splitSelector separates the flag of a selector from its value. As in Shinken, a group wins over
// the other flags when there are several.
func splitSelector(pattern, flags string) (flag byte, value string, ok bool) {
	head, value, found := strings.Cut(pattern, ":")
	if !found || head == "" {
		return 0, "", false
	}
	for i := range len(head) {
		if strings.IndexByte(flags, head[i]) < 0 {
			return 0, "", false
		}
	}
	for i := range len(flags) {
		if strings.IndexByte(head, flags[i]) >= 0 {
			return flags[i], strings.TrimSpace(value), true
		}
	}
	return 0, "", false
}

// selectsMany reports whether a reference picks objects by something else than their exact names.
func (r RefNode) selectsMany() bool {
	if hasGlobWildcard(r.HostPattern) || hasGlobWildcard(r.ServicePattern) {
		return true
	}
	if _, _, ok := splitSelector(r.HostPattern, hostFlags); ok {
		return true
	}
	_, _, ok := splitSelector(r.ServicePattern, serviceFlags)
	return ok
}

// checkSelectors reports the regular expressions that are not valid.
func (r RefNode) checkSelectors() error {
	for _, s := range []struct{ pattern, flags string }{{r.HostPattern, hostFlags}, {r.ServicePattern, serviceFlags}} {
		if flag, value, ok := splitSelector(s.pattern, s.flags); ok && flag == 'r' {
			if _, err := compileSelector(value); err != nil {
				return err
			}
		}
	}
	return nil
}

// compileSelector prepares the expression of a "r:" selector. Like Shinken, it applies to the
// beginning of names.
func compileSelector(expr string) (*regexp.Regexp, error) {
	return regexp.Compile(`^(?:` + expr + `)`)
}

func matchingNames(names []string, expr string) []string {
	re, err := compileSelector(expr)
	if err != nil {
		return nil // reported by Parse
	}
	var out []string
	for _, n := range names {
		if re.MatchString(n) {
			out = append(out, n)
		}
	}
	return out
}

func matchingGlob(names []string, pattern string) []string {
	if pattern == "*" {
		return names
	}
	var out []string
	for _, n := range names {
		if MatchBPGlob(pattern, n) {
			out = append(out, n)
		}
	}
	if len(out) == 0 && strings.ContainsRune(pattern, '[') {
		for _, n := range names {
			if MatchGlob(pattern, n) {
				out = append(out, n)
			}
		}
	}
	return out
}

// selectHosts returns the hosts that the host part of a reference picks.
func selectHosts(pattern string, lookup StateLookup, hostsFn func() []string) []string {
	flag, value, ok := splitSelector(pattern, hostFlags)
	if !ok {
		if hasGlobWildcard(pattern) {
			return matchingGlob(hostsFn(), pattern)
		}
		return []string{pattern}
	}
	groups, _ := lookup.(GroupLookup)
	labels, _ := lookup.(LabelLookup)
	switch {
	case (flag == 'g' || flag == 'h') && groups != nil:
		return groups.HostGroupMembers(value)
	case flag == 'r':
		return matchingNames(hostsFn(), value)
	case flag == 'l' && labels != nil:
		return labels.HostsWithLabel(value)
	case flag == 't' && labels != nil:
		return labels.HostsWithTemplate(value)
	default:
		return nil
	}
}

// selectAmong keeps the services of candidates that the service part of a reference picks.
func selectAmong(candidates []NodeID, pattern string, lookup StateLookup) []NodeID {
	byHost := make(map[string][]string)
	var hosts []string
	for _, id := range candidates {
		if id.IsService() {
			if byHost[id.HostName] == nil {
				hosts = append(hosts, id.HostName)
			}
			byHost[id.HostName] = append(byHost[id.HostName], id.ServiceDesc)
		}
	}
	return selectServices(hosts, pattern, lookup, func(h string) []string { return byHost[h] })
}

// selectServices returns the services of hosts that the service part of a reference picks.
func selectServices(hosts []string, pattern string, lookup StateLookup, servicesOf func(host string) []string) []NodeID {
	pick := func(names []string) []string {
		if slices.Contains(names, pattern) {
			return []string{pattern}
		}
		return nil
	}
	if flag, value, ok := splitSelector(pattern, serviceFlags); ok {
		var members []NodeID
		switch flag {
		case 'g':
			if groups, ok := lookup.(GroupLookup); ok {
				members = groups.ServiceGroupMembers(value)
			}
		case 'l':
			if labels, ok := lookup.(LabelLookup); ok {
				members = labels.ServicesWithLabel(value)
			}
		case 'r':
			re, err := compileSelector(value)
			if err != nil {
				return nil // reported by Parse
			}
			pick = func(names []string) []string {
				var out []string
				for _, n := range names {
					if re.MatchString(n) {
						out = append(out, n)
					}
				}
				return out
			}
		}
		if flag != 'r' {
			wanted := make(map[string]struct{}, len(hosts))
			for _, h := range hosts {
				wanted[h] = struct{}{}
			}
			var out []NodeID
			for _, id := range members {
				if _, ok := wanted[id.HostName]; ok && id.IsService() {
					out = append(out, id)
				}
			}
			return out
		}
	} else if hasGlobWildcard(pattern) {
		pick = func(names []string) []string { return matchingGlob(names, pattern) }
	}
	var out []NodeID
	for _, h := range hosts {
		for _, desc := range pick(servicesOf(h)) {
			out = append(out, NodeID{HostName: h, ServiceDesc: desc})
		}
	}
	return out
}

// expandRef returns the objects a reference picks. bound is the host that carries the rule: it
// stands for a host left empty, as in ",service".
func expandRef(ref RefNode, lookup StateLookup, bound string, hostsFn func() []string) []NodeID {
	if ref.HostPattern == "" {
		ref.HostPattern = bound
	}
	if !ref.selectsMany() {
		if ref.HostPattern == "" {
			return nil
		}
		return []NodeID{{HostName: ref.HostPattern, ServiceDesc: ref.ServicePattern}}
	}
	hosts := selectHosts(ref.HostPattern, lookup, hostsFn)
	if ref.ServicePattern != "" {
		if len(hosts) == 0 {
			if members := serviceGroupInHostPosition(ref.HostPattern, lookup); len(members) > 0 {
				return selectAmong(members, ref.ServicePattern, lookup)
			}
		}
		return selectServices(hosts, ref.ServicePattern, lookup, lookup.Services)
	}
	if len(hosts) == 0 {
		return serviceGroupInHostPosition(ref.HostPattern, lookup)
	}
	out := make([]NodeID, len(hosts))
	for i, h := range hosts {
		out[i] = NodeID{HostName: h}
	}
	return out
}

// serviceGroupInHostPosition lets "g:group" name a service group when no host group has that name.
func serviceGroupInHostPosition(pattern string, lookup StateLookup) []NodeID {
	flag, value, ok := splitSelector(pattern, hostFlags)
	if !ok || flag != 'g' {
		return nil
	}
	if groups, ok := lookup.(GroupLookup); ok {
		return groups.ServiceGroupMembers(value)
	}
	return nil
}

// References returns the references of a rule.
func References(node Node) []RefNode {
	var items []Node
	switch n := node.(type) {
	case RefNode:
		return []RefNode{n}
	case NotNode:
		items = []Node{n.Inner}
	case AndNode:
		items = n.Items
	case OrNode:
		items = n.Items
	case ThresholdNode:
		items = n.Items
	}
	var out []RefNode
	for _, it := range items {
		out = append(out, References(it)...)
	}
	return out
}

// HostTemplate returns the template that the host part of a reference selects, if it does so.
func (r RefNode) HostTemplate() (string, bool) {
	flag, value, ok := splitSelector(r.HostPattern, hostFlags)
	return value, ok && flag == 't'
}
