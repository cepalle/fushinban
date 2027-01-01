// SPDX-License-Identifier: AGPL-3.0-or-later

package catalog

import (
	"cmp"
	"slices"
	"strings"

	"github.com/cepalle/fushinban/internal/domain"
)

// Scope is what a caller may see and command. It follows the rule of the Nagios CGIs: a contact
// of a host, notified directly, through a group or by an escalation, has access to the host and
// to all its services; a contact of a service has access to that service only.
//
// The zero and nil Scopes allow nothing, so that forgetting to resolve one hides data instead of
// leaking it.
type Scope struct {
	everything  bool
	allHosts    bool // sees/allows all hosts (without widening services on unauthorized hosts)
	allServices bool // sees/allows all services
	contact     string
	readOnly    bool // the contact has can_submit_commands 0
	hosts       map[string]bool
	services    map[domain.ServiceKey]bool // those on hosts out of reach
	hostList    []string
	svcList     []domain.ServiceKey
}

var everything = &Scope{everything: true}

// Everything is the scope of a caller that is not bound to a contact.
func Everything() *Scope { return everything }

// ScopeFor returns the scope of a contact. A contact missing from the configuration has access
// to nothing.
func (c *Catalog) ScopeFor(name string) *Scope {
	ct, known := c.Contact(name)
	if !known {
		return newScope(strings.TrimSpace(name))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.scopes[ct.Name]
	if s == nil {
		s = c.computeScope(ct.Name)
		s.readOnly = ct.CanSubmitCommands != nil && !*ct.CanSubmitCommands
		c.scopes[ct.Name] = s
	}
	return s
}

func newScope(contact string) *Scope {
	return &Scope{contact: contact, hosts: make(map[string]bool), services: make(map[domain.ServiceKey]bool)}
}

func (c *Catalog) computeScope(contact string) *Scope {
	s := newScope(contact)
	for name, a := range c.hosts {
		if c.Concerns(contact, &a) {
			s.hosts[name] = true
		}
	}
	for i := range c.escalated {
		if e := &c.escalated[i]; e.service == "" && c.Concerns(contact, &e.Audience) {
			s.hosts[e.host] = true
		}
	}
	for key, a := range c.services {
		if !s.hosts[key.HostName] && c.Concerns(contact, &a) {
			s.services[key] = true
		}
	}
	for i := range c.escalated {
		if e := &c.escalated[i]; e.service != "" && !s.hosts[e.host] && c.Concerns(contact, &e.Audience) {
			s.services[domain.ServiceKey{HostName: e.host, Description: e.service}] = true
		}
	}
	for name := range s.hosts {
		s.hostList = append(s.hostList, name)
	}
	slices.Sort(s.hostList)
	for key := range s.services {
		s.svcList = append(s.svcList, key)
	}
	slices.SortFunc(s.svcList, func(a, b domain.ServiceKey) int {
		return cmp.Or(cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.Description, b.Description))
	})
	return s
}

// Unrestricted reports whether the caller has access to everything.
func (s *Scope) Unrestricted() bool { return s != nil && s.everything }

// Contact returns the contact the caller is bound to, or "" when it is not bound to any.
func (s *Scope) Contact() string {
	if s == nil {
		return ""
	}
	return s.contact
}

// Hosts returns the hosts within reach, as store filters take them: nil means every host.
func (s *Scope) Hosts() []string {
	switch {
	case s != nil && (s.everything || s.allHosts):
		return nil
	case s == nil || s.hostList == nil: // never nil, which would lift the restriction
		return []string{}
	}
	return s.hostList
}

// Services returns the services within reach although their host is not, as store filters take
// them along with Hosts: nil means every service.
func (s *Scope) Services() []domain.ServiceKey {
	switch {
	case s != nil && s.everything:
		return nil
	case s == nil || s.svcList == nil:
		return []domain.ServiceKey{}
	}
	return s.svcList
}

// AllowsHost reports whether the host is within reach.
func (s *Scope) AllowsHost(host string) bool {
	return s != nil && (s.everything || s.allHosts || s.hosts[host])
}

// AllowsService reports whether the service is within reach.
func (s *Scope) AllowsService(host, description string) bool {
	return s != nil && (s.everything || s.allServices || s.hosts[host] ||
		s.services[domain.ServiceKey{HostName: host, Description: description}])
}

func (s *Scope) allowsKey(key domain.ServiceKey) bool {
	return s.AllowsService(key.HostName, key.Description)
}

// Allows reports whether an object is within reach: a service when it has a description, a host
// otherwise.
func (s *Scope) Allows(objType domain.ObjectType, host, description string) bool {
	if objType == domain.ObjectService || description != "" {
		return s.AllowsService(host, description)
	}
	return s.AllowsHost(host)
}

// WidenScope returns a copy of base widened by CGI all-hosts and/or all-services rights without
// over-widening services when only allHosts is granted (or hosts when only allServices is granted).
func (c *Catalog) WidenScope(base *Scope, allHosts, allServices bool) *Scope {
	if base.Unrestricted() || (allHosts && allServices) {
		return Everything()
	}
	if !allHosts && !allServices {
		if base == nil {
			return &Scope{}
		}
		return base
	}
	w := &Scope{
		allHosts:    allHosts,
		allServices: allServices,
		hosts:       make(map[string]bool),
		services:    make(map[domain.ServiceKey]bool),
	}
	if base != nil {
		w.contact = base.contact
		w.readOnly = base.readOnly
		for h, ok := range base.hosts {
			if ok {
				w.hosts[h] = true
			}
		}
		for k, ok := range base.services {
			if ok {
				w.services[k] = true
			}
		}
		w.hostList = slices.Clone(base.hostList)
		w.svcList = slices.Clone(base.svcList)
	}
	if allHosts {
		// Hosts() returns nil (every host is visible). Store service/history filters treat
		// AllowedHosts=nil + AllowedServices!=nil as exact ServiceKey allowlist, so explicitly
		// enumerate services on contact-owned hosts AND host-level history markers (Description=="").
		seen := make(map[domain.ServiceKey]struct{}, len(w.svcList))
		for _, k := range w.svcList {
			seen[k] = struct{}{}
		}
		addKey := func(k domain.ServiceKey) {
			if _, ok := seen[k]; !ok {
				seen[k] = struct{}{}
				w.svcList = append(w.svcList, k)
			}
		}
		if c != nil {
			for name := range c.hosts {
				addKey(domain.ServiceKey{HostName: name, Description: ""})
			}
			for key := range c.services {
				if w.hosts[key.HostName] {
					addKey(key)
				}
			}
		}
		for name := range w.hosts {
			addKey(domain.ServiceKey{HostName: name, Description: ""})
		}
		slices.SortFunc(w.svcList, func(a, b domain.ServiceKey) int {
			return cmp.Or(cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.Description, b.Description))
		})
	} else if allServices && c != nil {
		// Hosts() stays restricted to base.hostList; enumerate all configured services in svcList.
		seen := make(map[domain.ServiceKey]struct{}, len(w.svcList))
		for _, k := range w.svcList {
			seen[k] = struct{}{}
		}
		for key := range c.services {
			if !w.hosts[key.HostName] {
				if _, ok := seen[key]; !ok {
					seen[key] = struct{}{}
					w.svcList = append(w.svcList, key)
				}
			}
		}
		slices.SortFunc(w.svcList, func(a, b domain.ServiceKey) int {
			return cmp.Or(cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.Description, b.Description))
		})
	}
	return w
}

// AllowsCommand reports whether the caller may send a command. Beyond the hosts and services
// within reach, a contact may only plan its own downtime: commands on groups, on the hosts
// behind another one, on the whole installation, or modifying runtime attributes/commands reach
// objects or privileges it must not control.
func (s *Scope) AllowsCommand(cmd domain.ExternalCommand) bool {
	if s == nil || s.everything {
		return s != nil
	}
	if s.readOnly {
		return false
	}
	cmd = cmd.Normalize()
	switch cmd.Kind {
	case domain.CmdScheduleContactDowntime:
		return cmd.ContactName != "" && cmd.ContactName == s.contact
	case domain.CmdCancelContactDowntime, domain.CmdSaveStateInformation, domain.CmdReadStateInformation,
		domain.CmdRestartProgram, domain.CmdShutdownProgram, domain.CmdProcessFile,
		domain.CmdChangeAttribute, domain.CmdChangeModifiedAttributes:
		return false // they ignore the host they may name, or alter runtime attributes/commands
	default:
	}
	switch cmd.Scope {
	case domain.ScopeObject:
		return s.Allows(cmd.ObjectType, cmd.HostName, cmd.ServiceDesc)
	case domain.ScopeHost:
		if s.allHosts && !s.allServices {
			return s.hosts[cmd.HostName]
		}
		return s.AllowsHost(cmd.HostName)
	case domain.ScopeHostTree, domain.ScopeHostChildren, domain.ScopeHostgroup, domain.ScopeServicegroup,
		domain.ScopeContact, domain.ScopeContactgroup, domain.ScopeProgram:
	}
	return false
}
