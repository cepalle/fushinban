// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
)

// commandTargetsLocked returns the hosts and services a command acts on, among those of this
// Scheduler.
func (d *Daemon) commandTargetsLocked(cmd *domain.ExternalCommand) ([]checkKey, error) {
	switch cmd.Scope {
	case domain.ScopeHostgroup:
		hosts := d.hostsInGroupLocked(cmd.HostGroup)
		if len(hosts) == 0 {
			return nil, fmt.Errorf("%w: no host here in hostgroup %q", ErrNotFound, cmd.HostGroup)
		}
		return d.expandHostsLocked(hosts, cmd.ObjectType), nil
	case domain.ScopeServicegroup:
		services := d.servicesInGroupLocked(cmd.ServiceGroup)
		if len(services) == 0 {
			return nil, fmt.Errorf("%w: no service here in servicegroup %q", ErrNotFound, cmd.ServiceGroup)
		}
		return withHosts(services, cmd.ObjectType), nil
	default:
	}

	if _, ok := d.hostCfg[cmd.HostName]; !ok {
		return nil, fmt.Errorf("%w: %q", ErrHostNotOwned, cmd.HostName)
	}
	switch cmd.Scope {
	case domain.ScopeObject:
		key := makeCheckKey(cmd.ObjectType, cmd.HostName, cmd.ServiceDesc)
		if _, ok := d.svcCfg[key.service()]; !ok && !key.isHost() {
			return nil, fmt.Errorf("%w: unknown %s", ErrNotFound, key)
		}
		return []checkKey{key}, nil
	case domain.ScopeHost:
		return d.expandHostsLocked([]string{cmd.HostName}, cmd.ObjectType), nil
	case domain.ScopeHostTree:
		return d.expandHostsLocked(append([]string{cmd.HostName}, d.hostsBehindLocked(cmd.HostName)...), cmd.ObjectType), nil
	case domain.ScopeHostChildren:
		return d.expandHostsLocked(d.hostsBehindLocked(cmd.HostName), cmd.ObjectType), nil
	default:
		return nil, fmt.Errorf("%w: command %q does not apply to %q", domain.ErrValidation, cmd.Kind, cmd.Scope)
	}
}

// checkOwnedLocked refuses a command about a host of another Scheduler.
func (d *Daemon) checkOwnedLocked(cmd *domain.ExternalCommand) error {
	if _, ok := d.hostCfg[cmd.HostName]; !ok && cmd.HostName != "" {
		return fmt.Errorf("%w: %q", ErrHostNotOwned, cmd.HostName)
	}
	return nil
}

// checkTargetLocked reports whether key is what a command that also carries an identifier
// designates, as far as it says.
func (d *Daemon) checkTargetLocked(cmd *domain.ExternalCommand, key checkKey) error {
	if cmd.ObjectType != "" && key.objectType != cmd.ObjectType {
		return fmt.Errorf("%w: %q does not belong to a %s", ErrNotFound, cmd.TargetID, cmd.ObjectType)
	}
	if cmd.HostName != "" && key.hostName != cmd.HostName {
		return fmt.Errorf("%w: %q does not belong to host %q", ErrNotFound, cmd.TargetID, cmd.HostName)
	}
	if cmd.ServiceDesc != "" && key.svcDesc != cmd.ServiceDesc {
		return fmt.Errorf("%w: %q does not belong to service %q", ErrNotFound, cmd.TargetID, cmd.ServiceDesc)
	}
	return nil
}

// expandHostsLocked returns the hosts, their services, or both when object is empty.
func (d *Daemon) expandHostsLocked(hosts []string, object domain.ObjectType) []checkKey {
	var keys []checkKey
	for _, name := range hosts {
		if object != domain.ObjectService {
			keys = append(keys, hostCheckKey(name))
		}
		if object != domain.ObjectHost {
			for _, desc := range d.hostServices[name] {
				keys = append(keys, makeCheckKey(domain.ObjectService, name, desc))
			}
		}
	}
	return keys
}

// withHosts returns the services, the hosts they run on, or both when object is empty.
func withHosts(services []domain.ServiceKey, object domain.ObjectType) []checkKey {
	var keys []checkKey
	if object != domain.ObjectService {
		seen := make(map[string]bool)
		for _, k := range services {
			if !seen[k.HostName] {
				seen[k.HostName] = true
				keys = append(keys, hostCheckKey(k.HostName))
			}
		}
	}
	if object != domain.ObjectHost {
		for _, k := range services {
			keys = append(keys, serviceCheckKey(k))
		}
	}
	return keys
}

func (d *Daemon) hostsInGroupLocked(group string) []string {
	group = strings.TrimSpace(group)
	var hosts []string
	for _, name := range d.sortedHosts {
		if slices.Contains(d.hostCfg[name].HostGroups, group) {
			hosts = append(hosts, name)
		}
	}
	return hosts
}

func (d *Daemon) servicesInGroupLocked(group string) []domain.ServiceKey {
	group = strings.TrimSpace(group)
	var services []domain.ServiceKey
	for _, name := range d.sortedHosts {
		for _, desc := range d.hostServices[name] {
			k := domain.ServiceKey{HostName: name, Description: desc}
			if slices.Contains(d.svcCfg[k].ServiceGroups, group) {
				services = append(services, k)
			}
		}
	}
	return services
}

// hostsBehindLocked returns every host reached through root, nearest first.
func (d *Daemon) hostsBehindLocked(root string) []string {
	seen := map[string]bool{root: true}
	var behind []string
	for next := d.hostChildren[root]; len(next) > 0; {
		var further []string
		for _, name := range next {
			if !seen[name] {
				seen[name] = true
				behind = append(behind, name)
				further = append(further, d.hostChildren[name]...)
			}
		}
		next = further
	}
	return behind
}

// buildHostChildren returns the hosts that have each host as a parent.
func buildHostChildren(sortedHosts []string, hosts map[string]domain.Host) map[string][]string {
	children := make(map[string][]string)
	for _, name := range sortedHosts {
		for _, parent := range hosts[name].Parents {
			children[parent] = append(children[parent], name)
		}
	}
	return children
}

// commandContactsLocked returns the contacts a command acts on.
func (d *Daemon) commandContactsLocked(cmd *domain.ExternalCommand) ([]string, error) {
	if cmd.Scope == domain.ScopeContact {
		if _, ok := d.contacts[cmd.ContactName]; !ok {
			return nil, fmt.Errorf("%w: unknown contact %q", ErrNotFound, cmd.ContactName)
		}
		return []string{cmd.ContactName}, nil
	}
	group, ok := d.contactGrps[cmd.ContactGroup]
	if !ok {
		return nil, fmt.Errorf("%w: unknown contactgroup %q", ErrNotFound, cmd.ContactGroup)
	}
	var names []string
	for _, name := range group.Members {
		if _, ok := d.contacts[name]; ok && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names, nil
}
