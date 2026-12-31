// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
)

// BusinessRule is the rule of a host or service, ready to use. Rule is nil when Err is not.
type BusinessRule struct {
	Text string // with its macros resolved
	Rule *bprule.CompiledRule
	Err  error
}

// BusinessRules returns the rules of the configuration. The key of the rule of a host has no
// description.
func (c *CompiledConfig) BusinessRules() map[domain.ServiceKey]BusinessRule {
	if c.businessRules != nil {
		return c.businessRules
	}
	return c.compileBusinessRules()
}

func (c *CompiledConfig) compileBusinessRules() map[domain.ServiceKey]BusinessRule {
	out := make(map[domain.ServiceKey]BusinessRule)
	var topology *bprule.Topology
	c.eachRule(func(key domain.ServiceKey, text string) {
		if topology == nil {
			topology = bprule.NewTopology(maps.Values(c.Hosts), maps.Values(c.Services), c.HostGrp, c.ServiceGrp)
		}
		rule := BusinessRule{Text: text}
		if node, err := bprule.Parse(text); err != nil {
			rule.Err = err
		} else {
			rule.Rule = bprule.CompileFor(key.HostName, node, topology)
		}
		out[key] = rule
	})
	return out
}

// eachRule calls do with every rule, its macros resolved.
func (c *CompiledConfig) eachRule(do func(key domain.ServiceKey, text string)) {
	for name, h := range c.Hosts {
		if h.BPRule != "" {
			do(domain.ServiceKey{HostName: name}, ResolveRule(&h, nil, c.UserMacros))
		}
	}
	for key, s := range c.Services {
		if s.BPRule != "" {
			h := c.Hosts[key.HostName]
			do(key, ResolveRule(&h, &s, c.UserMacros))
		}
	}
}

// ResolveRule replaces the macros of the rule of a host, or of a service when it is not nil.
func ResolveRule(host *domain.Host, service *domain.Service, userMacros map[string]string) string {
	raw := host.BPRule
	if service != nil {
		raw = service.BPRule
	}
	if !strings.ContainsRune(raw, '$') {
		return raw
	}
	return macro.Resolve(raw, macro.Context{Host: host, Service: service, UserMacros: userMacros})
}

// ruleNotificationOptions are the notification options that a business rule gives to its objects.
type ruleNotificationOptions struct{ hosts, services []string }

func (b *objectBuilder) readRuleNotificationOptions(blk *RawBlock, key domain.ServiceKey) {
	o := ruleNotificationOptions{
		hosts:    getList(blk, "business_rule_host_notification_options"),
		services: getList(blk, "business_rule_service_notification_options"),
	}
	if len(o.hosts) > 0 || len(o.services) > 0 {
		b.ruleOptions[key] = o
	}
}

// buildBusinessRules compiles the rules once hosts and services are known, and gives their objects
// the notification options that rules ask for.
func (b *objectBuilder) buildBusinessRules() {
	templates := make(map[string]bool)
	b.cfg.eachRule(func(_ domain.ServiceKey, text string) {
		if !strings.Contains(text, "t") || !strings.ContainsRune(text, ':') {
			return
		}
		node, err := bprule.Parse(text)
		if err != nil {
			return // reported by Validate
		}
		for _, ref := range bprule.References(node) {
			if name, ok := ref.HostTemplate(); ok {
				templates[name] = true
			}
		}
	})
	for _, tpl := range slices.Sorted(maps.Keys(templates)) {
		for _, name := range b.targetIdx.hostsByTemplate[tpl] {
			h := b.cfg.Hosts[name]
			h.Templates = append(h.Templates, tpl)
			b.cfg.Hosts[name] = h
		}
	}
	b.cfg.businessRules = b.cfg.compileBusinessRules()

	for _, key := range slices.SortedFunc(maps.Keys(b.ruleOptions), compareServiceKeys) {
		rule, options := b.cfg.businessRules[key].Rule, b.ruleOptions[key]
		if rule == nil {
			continue
		}
		for _, id := range rule.Dependencies {
			if !id.IsService() {
				if h, ok := b.cfg.Hosts[id.HostName]; ok && len(options.hosts) > 0 {
					h.NotificationOptions = cloneStringSlice(options.hosts)
					b.cfg.Hosts[id.HostName] = h
				}
				continue
			}
			child := domain.ServiceKey{HostName: id.HostName, Description: id.ServiceDesc}
			if s, ok := b.cfg.Services[child]; ok && len(options.services) > 0 {
				s.NotificationOptions = cloneStringSlice(options.services)
				b.cfg.Services[child] = s
			}
		}
	}
}

// ruleObject names the object of a rule in messages.
func ruleObject(key domain.ServiceKey) string {
	if key.Description == "" {
		return "host:" + key.HostName
	}
	return "service:" + key.String()
}

func validateBusinessRules(cfg *CompiledConfig, addErr, addWarn func(obj, msg string)) {
	rules := cfg.BusinessRules()
	adj := make(map[string][]string)
	for key, r := range rules {
		if r.Err != nil {
			addErr(ruleObject(key), fmt.Sprintf("invalid bp_rule %q: %v", r.Text, r.Err))
			continue
		}
		if len(r.Rule.Unmatched) > 0 {
			addWarn(ruleObject(key), fmt.Sprintf("bp_rule names what does not exist: %s", strings.Join(r.Rule.Unmatched, ", ")))
		}
		from := ruleObject(key)
		for _, id := range r.Rule.Dependencies {
			to := domain.ServiceKey{HostName: id.HostName, Description: id.ServiceDesc}
			if _, isRule := rules[to]; isRule {
				adj[from] = append(adj[from], ruleObject(to))
			}
		}
		slices.Sort(adj[from])
	}
	if cycle := detectStringGraphCycle(adj); len(cycle) > 0 {
		addErr("bp_rules", fmt.Sprintf("circular bp_rule dependency: %s", strings.Join(cycle, " -> ")))
	}
}
