// SPDX-License-Identifier: AGPL-3.0-or-later

package catalog

import (
	"cmp"
	"slices"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
)

// Scope is what a caller may see and command. It follows the rule of the Nagios CGIs: a contact
// of a host, notified directly, through a group or by an escalation, has access to the host and
// to all its services; a contact of a service has access to that service only.
//
// The zero and nil Scopes allow nothing, so that forgetting to resolve one hides data instead of
// leaking it.
type Scope struct {
	everything bool
	contact    string
	readOnly   bool // the contact has can_submit_commands 0
	hosts      map[string]bool
	services   map[domain.ServiceKey]bool // those on hosts out of reach
	hostList   []string
	svcList    []domain.ServiceKey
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
		if c.concerns(contact, &a) {
			s.hosts[name] = true
		}
	}
	for i := range c.escalated {
		if e := &c.escalated[i]; e.service == "" && c.concerns(contact, &e.Audience) {
			s.hosts[e.host] = true
		}
	}
	for key, a := range c.services {
		if !s.hosts[key.HostName] && c.concerns(contact, &a) {
			s.services[key] = true
		}
	}
	for i := range c.escalated {
		if e := &c.escalated[i]; e.service != "" && !s.hosts[e.host] && c.concerns(contact, &e.Audience) {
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
	case s != nil && s.everything:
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
	return s != nil && (s.everything || s.hosts[host])
}

// AllowsService reports whether the service is within reach.
func (s *Scope) AllowsService(host, description string) bool {
	return s != nil && (s.everything || s.hosts[host] ||
		s.services[domain.ServiceKey{HostName: host, Description: description}])
}

// Allows reports whether an object is within reach: a service when it has a description, a host
// otherwise.
func (s *Scope) Allows(objType domain.ObjectType, host, description string) bool {
	if objType == domain.ObjectService || description != "" {
		return s.AllowsService(host, description)
	}
	return s.AllowsHost(host)
}

// AllowsCommand reports whether the caller may send a command. Beyond the hosts and services
// within reach, a contact may only plan its own downtime: commands on groups, on the hosts
// behind another one or on the whole installation reach objects it may not see.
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
		domain.CmdRestartProgram, domain.CmdShutdownProgram, domain.CmdProcessFile:
		return false // they ignore the host they may name
	default:
	}
	switch cmd.Scope {
	case domain.ScopeObject:
		return s.Allows(cmd.ObjectType, cmd.HostName, cmd.ServiceDesc)
	case domain.ScopeHost:
		return s.AllowsHost(cmd.HostName)
	case domain.ScopeHostTree, domain.ScopeHostChildren, domain.ScopeHostgroup, domain.ScopeServicegroup,
		domain.ScopeContact, domain.ScopeContactgroup, domain.ScopeProgram:
	}
	return false
}
