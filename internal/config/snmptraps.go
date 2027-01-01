// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/snmptrap"
)

// trapStates gives the exit code of each state that a snmptrap object can name.
var trapStates = map[string]int{
	"ok": 0, "up": 0, "0": 0,
	"warning": 1, "1": 1,
	"critical": 2, "down": 2, "2": 2,
	"unknown": 3, "unreachable": 3, "3": 3,
}

func (b *objectBuilder) buildSNMPTrap(blk *RawBlock) {
	name := getStr(blk, "snmptrap_name")
	if name == "" {
		b.addErr(typeSNMPTrap, blk, "missing snmptrap_name")
		return
	}
	obj := typeSNMPTrap + ":" + name
	if _, dup := b.cfg.SNMPTraps[name]; dup {
		b.addErr(obj, blk, fmt.Sprintf("duplicate snmptrap %q", name))
		return
	}
	state := strings.ToLower(getStr(blk, "state"))
	code, known := trapStates[state]
	if !known {
		b.addErr(obj, blk, fmt.Sprintf("invalid state %q (expected ok, warning, critical, unknown, up or down)", state))
		return
	}
	if b.cfg.SNMPTraps == nil {
		b.cfg.SNMPTraps = make(map[string]domain.SNMPTrapRule)
	}
	b.cfg.SNMPTraps[name] = domain.SNMPTrapRule{
		Name:        name,
		OID:         strings.TrimPrefix(getStr(blk, "trap_oid"), "."),
		Variable:    strings.TrimPrefix(getStr(blk, "variable"), "."),
		Matches:     getStr(blk, "variable_matches"),
		HostName:    getStr(blk, "host_name"),
		ServiceDesc: getStr(blk, "service_description"),
		ExitCode:    code,
		Output:      getStr(blk, "output"),
	}
	b.recordLoc(obj, blk)
}

func validateSNMPTraps(cfg *CompiledConfig, addErr, addWarn func(obj, msg string)) {
	for name, rule := range cfg.SNMPTraps {
		obj := typeSNMPTrap + ":" + name
		if err := snmptrap.Validate(&rule); err != nil {
			addErr(obj, err.Error())
		}
		if rule.HostName == "" {
			continue
		}
		if _, ok := cfg.Hosts[rule.HostName]; !ok {
			addErr(obj, fmt.Sprintf("unknown host_name %q", rule.HostName))
			continue
		}
		key := domain.ServiceKey{HostName: rule.HostName, Description: rule.ServiceDesc}
		svc, ok := cfg.Services[key]
		switch {
		case rule.ServiceDesc == "":
		case !ok:
			addErr(obj, fmt.Sprintf("unknown service %s", key))
		case !svc.PassiveChecksEnabled:
			addWarn(obj, fmt.Sprintf("the service %s refuses passive results: set passive_checks_enabled 1", key))
		}
	}
}

// SNMPTrapConfig returns what a Receiver needs to turn traps into results, nil when no object
// says anything about them.
func (c *CompiledConfig) SNMPTrapConfig() *domain.SNMPTrapConfig {
	if len(c.SNMPTraps) == 0 {
		return nil
	}
	out := &domain.SNMPTrapConfig{Senders: make(map[string][]string)}
	for _, rule := range c.SNMPTraps {
		out.Rules = append(out.Rules, rule)
	}
	slices.SortFunc(out.Rules, func(a, b domain.SNMPTrapRule) int { return strings.Compare(a.Name, b.Name) })
	for name := range c.Hosts {
		address := c.Hosts[name].Address
		if address == "" {
			address = name
		}
		if ip, err := netip.ParseAddr(address); err == nil {
			key := ip.Unmap().String()
			out.Senders[key] = append(out.Senders[key], name)
		}
	}
	for _, names := range out.Senders {
		slices.Sort(names)
	}
	return out
}
