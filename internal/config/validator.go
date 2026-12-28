// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"strings"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
)

// Validate checks cross-object references, circular host parents, bp_rule syntax,
// and emits structured errors and warnings.
func Validate(cfg *CompiledConfig) ([]ValidationIssue, []ValidationIssue) {
	var errs, warns []ValidationIssue

	addErr := func(obj, msg string) {
		errs = append(errs, ValidationIssue{Severity: "error", Object: obj, Message: msg})
	}
	addWarn := func(obj, msg string) {
		warns = append(warns, ValidationIssue{Severity: "warning", Object: obj, Message: msg})
	}

	// Validate hosts.
	for name, h := range cfg.Hosts {
		if h.CheckCommand != "" {
			cmdName, _ := macro.SplitCommandCall(h.CheckCommand)
			if _, ok := cfg.Commands[cmdName]; !ok {
				addErr("host:"+name, fmt.Sprintf("unknown check_command %q", cmdName))
			}
		} else if h.ActiveChecksEnabled {
			addWarn("host:"+name, "active_checks_enabled=1 without check_command")
		}
		if h.CheckPeriod != "" {
			if _, ok := cfg.TimePeriod[h.CheckPeriod]; !ok {
				addErr("host:"+name, fmt.Sprintf("unknown check_period %q", h.CheckPeriod))
			}
		}
		if h.NotificationPeriod != "" {
			if _, ok := cfg.TimePeriod[h.NotificationPeriod]; !ok {
				addErr("host:"+name, fmt.Sprintf("unknown notification_period %q", h.NotificationPeriod))
			}
		}
		for _, p := range h.Parents {
			if p == name {
				addErr("host:"+name, "host cannot list itself as a parent")
			} else if _, ok := cfg.Hosts[p]; !ok {
				addErr("host:"+name, fmt.Sprintf("unknown parent host %q", p))
			}
		}
		for _, c := range h.Contacts {
			if _, ok := cfg.Contacts[c]; !ok {
				addErr("host:"+name, fmt.Sprintf("unknown contact %q", c))
			}
		}
		for _, cg := range h.ContactGroups {
			if _, ok := cfg.ContactGrp[cg]; !ok {
				addErr("host:"+name, fmt.Sprintf("unknown contact_group %q", cg))
			}
		}
		if _, ok := cfg.Realms[h.Realm]; !ok {
			addErr("host:"+name, fmt.Sprintf("unknown realm %q", h.Realm))
		}
	}

	// Detect circular host parent chains.
	if cycle := detectParentCycle(cfg.Hosts); len(cycle) > 0 {
		addErr("hosts", fmt.Sprintf("circular host parent relationship: %s", strings.Join(cycle, " -> ")))
	}

	// Validate services.
	for key, s := range cfg.Services {
		obj := "service:" + key.String()
		if _, ok := cfg.Hosts[s.HostName]; !ok {
			addErr(obj, fmt.Sprintf("unknown host %q", s.HostName))
		}
		if s.BPRule != "" {
			if _, err := bprule.Parse(s.BPRule); err != nil {
				addErr(obj, fmt.Sprintf("invalid bp_rule %q: %v", s.BPRule, err))
			}
		} else if s.CheckCommand != "" {
			cmdName, _ := macro.SplitCommandCall(s.CheckCommand)
			if _, ok := cfg.Commands[cmdName]; !ok {
				addErr(obj, fmt.Sprintf("unknown check_command %q", cmdName))
			}
		} else if s.ActiveChecksEnabled {
			addWarn(obj, "active service has neither check_command nor bp_rule")
		}
		if s.CheckPeriod != "" {
			if _, ok := cfg.TimePeriod[s.CheckPeriod]; !ok {
				addErr(obj, fmt.Sprintf("unknown check_period %q", s.CheckPeriod))
			}
		}
		if s.NotificationPeriod != "" {
			if _, ok := cfg.TimePeriod[s.NotificationPeriod]; !ok {
				addErr(obj, fmt.Sprintf("unknown notification_period %q", s.NotificationPeriod))
			}
		}
		for _, c := range s.Contacts {
			if _, ok := cfg.Contacts[c]; !ok {
				addErr(obj, fmt.Sprintf("unknown contact %q", c))
			}
		}
		for _, cg := range s.ContactGroups {
			if _, ok := cfg.ContactGrp[cg]; !ok {
				addErr(obj, fmt.Sprintf("unknown contact_group %q", cg))
			}
		}
		if s.MaxCheckAttempts < 1 {
			addErr(obj, "max_check_attempts must be >= 1")
		}
	}

	// Validate contacts notification commands.
	for cname, c := range cfg.Contacts {
		for _, cmd := range c.HostNotificationCommands {
			cmdName, _ := macro.SplitCommandCall(cmd)
			if _, ok := cfg.Commands[cmdName]; !ok {
				addErr("contact:"+cname, fmt.Sprintf("unknown host_notification_command %q", cmdName))
			}
		}
		for _, cmd := range c.ServiceNotificationCommands {
			cmdName, _ := macro.SplitCommandCall(cmd)
			if _, ok := cfg.Commands[cmdName]; !ok {
				addErr("contact:"+cname, fmt.Sprintf("unknown service_notification_command %q", cmdName))
			}
		}
	}

	// Validate dependencies.
	for _, sd := range cfg.ServiceDeps {
		if _, ok := cfg.Services[domain.ServiceKey{HostName: sd.HostName, Description: sd.ServiceDescription}]; !ok {
			addWarn("servicedependency", fmt.Sprintf("master service %s/%s not found", sd.HostName, sd.ServiceDescription))
		}
		if _, ok := cfg.Services[domain.ServiceKey{HostName: sd.DependentHostName, Description: sd.DependentServiceDescription}]; !ok {
			addWarn("servicedependency", fmt.Sprintf("dependent service %s/%s not found", sd.DependentHostName, sd.DependentServiceDescription))
		}
	}

	if len(cfg.Hosts) == 0 {
		addWarn("config", "configuration contains no hosts")
	}
	return errs, warns
}

func detectParentCycle(hosts map[string]domain.Host) []string {
	// 0=unvisited, 1=visiting, 2=visited
	state := make(map[string]int, len(hosts))
	var stack []string

	var dfs func(name string) []string
	dfs = func(name string) []string {
		state[name] = 1
		stack = append(stack, name)
		for _, p := range hosts[name].Parents {
			if _, ok := hosts[p]; !ok {
				continue
			}
			if state[p] == 1 {
				for i, s := range stack {
					if s == p {
						return append(append([]string(nil), stack[i:]...), p)
					}
				}
			}
			if state[p] == 0 {
				if cycle := dfs(p); len(cycle) > 0 {
					return cycle
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[name] = 2
		return nil
	}

	for name := range hosts {
		if state[name] == 0 {
			if cycle := dfs(name); len(cycle) > 0 {
				return cycle
			}
		}
	}
	return nil
}
