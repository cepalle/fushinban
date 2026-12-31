// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"slices"
	"strings"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/nagfmt"
)

// The options that choose hosts and services on their configuration. Those of the first list
// apply to services through their host.
var (
	cgiOnHost    = []string{"hostgroup", "parenthost", "childhost"}
	cgiOnService = []string{"servicegroup", "parentservice", "childservice"}
	cgiOnObject  = []string{"contactname", "contactgroup", "checktimeperiod", "checkcommand", "eventhandler"}
)

// cgiObjects keeps the hosts and the services that options choose.
type cgiObjects struct {
	host, description string

	hostGroup, parentHost, childHost          string
	serviceGroup, parentService, childService string
	contact, contactGroup                     string
	checkPeriod, checkCommand, eventHandler   string
	hostNotifications, serviceNotifications   string // the time periods

	configured bool // whether a choice is about the configuration
	catalog    *catalog.Catalog
	settings   nagfmt.Settings

	parentHosts    map[string]bool            // of childHost, or of any host when it is "none"
	parentServices map[domain.ServiceKey]bool // of childService, or of any service
}

func (s *Server) cgiObjects(r *cgiRequest) (*cgiObjects, error) {
	c := &cgiObjects{
		host: r.get("hostname"), description: r.get("servicedescription"),
		hostGroup: r.get("hostgroup"), parentHost: r.get("parenthost"), childHost: r.get("childhost"),
		serviceGroup: r.get("servicegroup"), parentService: r.get("parentservice"), childService: r.get("childservice"),
		contact: r.get("contactname"), contactGroup: r.get("contactgroup"),
		checkPeriod: r.get("checktimeperiod"), checkCommand: r.get("checkcommand"), eventHandler: r.get("eventhandler"),
		hostNotifications: r.get("hostnotificationtimeperiod"), serviceNotifications: r.get("servicenotificationtimeperiod"),
	}
	c.configured = slices.ContainsFunc(
		slices.Concat(cgiOnHost, cgiOnService, cgiOnObject, []string{"hostnotificationtimeperiod", "servicenotificationtimeperiod"}),
		func(option string) bool { return r.get(option) != "" },
	)
	if !c.configured {
		return c, nil
	}
	snap, err := s.cgiConfiguration(r)
	if err != nil {
		return nil, err
	}
	c.catalog = snap.catalog
	if c.settings, err = snap.objectSettings(); err != nil {
		return nil, err
	}
	if c.childHost != "" {
		c.parentHosts = make(map[string]bool)
	}
	if c.childService != "" {
		c.parentServices = make(map[domain.ServiceKey]bool)
	}
	for key, about := range c.settings {
		if c.childHost == cgiNone || c.childHost == key.HostName && key.Description == "" {
			for _, parent := range about.Parents {
				c.parentHosts[parent] = true
			}
		}
		if c.childService == cgiNone || c.childService != "" && c.childService == key.Description {
			for _, parent := range about.ServiceParents {
				c.parentServices[parent] = true
			}
		}
	}
	return c, nil
}

// among tells whether a list has the one asked for, which can be "none".
func among(asked string, list []string) bool {
	return asked == "" || asked == cgiNone && len(list) == 0 || slices.Contains(list, asked)
}

// parentOf tells whether an object is among the parents of the child asked for, or is the parent
// of none.
func parentOf[K comparable](asked string, parents map[K]bool, object K) bool {
	return asked == "" || parents[object] == (asked != cgiNone)
}

func (c *cgiObjects) onHost(name string, about *nagfmt.Details) bool {
	return (c.hostGroup == "" || slices.Contains(about.Groups, c.hostGroup)) &&
		among(c.parentHost, about.Parents) && parentOf(c.childHost, c.parentHosts, name)
}

func (c *cgiObjects) onObject(about *nagfmt.Details, audience catalog.Audience) bool {
	return (c.contact == "" || c.catalog.Concerns(c.contact, &audience)) &&
		(c.contactGroup == "" || slices.Contains(audience.ContactGroups, c.contactGroup)) &&
		(c.checkPeriod == "" || about.CheckPeriod == c.checkPeriod) &&
		(c.checkCommand == "" || commandName(about.CheckCommand) == c.checkCommand) &&
		(c.eventHandler == "" || commandName(about.EventHandler) == c.eventHandler)
}

// commandName returns the command that a directive calls, without its arguments.
func commandName(call string) string {
	name, _, _ := strings.Cut(call, "!")
	return name
}

// hasHost tells whether a host is chosen. None is by an option that is about services.
func (c *cgiObjects) hasHost(name string) bool {
	switch {
	case c.host != "" && c.host != name, c.description != "":
		return false
	case !c.configured:
		return true
	case c.serviceGroup != "" || c.parentService != "" || c.childService != "" || c.serviceNotifications != "":
		return false
	}
	about, known := c.settings[domain.ServiceKey{HostName: name}]
	return known && c.onHost(name, &about) && c.onObject(&about, c.catalog.HostAudience(name)) &&
		(c.hostNotifications == "" || about.NotificationPeriod == c.hostNotifications)
}

// hasService tells whether a service is chosen.
func (c *cgiObjects) hasService(host, description string) bool {
	switch {
	case c.host != "" && c.host != host, c.description != "" && c.description != description:
		return false
	case !c.configured:
		return true
	case c.hostNotifications != "":
		return false
	}
	key := domain.ServiceKey{HostName: host, Description: description}
	about, known := c.settings[key]
	if !known || !c.onObject(&about, c.catalog.ServiceAudience(host, description)) ||
		c.serviceNotifications != "" && about.NotificationPeriod != c.serviceNotifications ||
		c.serviceGroup != "" && !slices.Contains(about.Groups, c.serviceGroup) {
		return false
	}
	parents := make([]string, len(about.ServiceParents))
	for i, parent := range about.ServiceParents {
		parents[i] = parent.Description
	}
	of, known := c.settings[domain.ServiceKey{HostName: host}]
	return known && c.onHost(host, &of) && among(c.parentService, parents) && parentOf(c.childService, c.parentServices, key)
}

func (c *cgiObjects) has(objType domain.ObjectType, host, description string) bool {
	if objType == domain.ObjectService || description != "" {
		return c.hasService(host, description)
	}
	return c.hasHost(host)
}

func (s *Server) cgiConfiguration(r *cgiRequest) (*configSnapshot, error) {
	if s.config == nil {
		return nil, errCGINoConfig
	}
	return s.getConfigSnapshot(r.Context())
}

// cgiKnown refuses the options that name an object which does not exist: a misspelt name would
// find nothing. The archives still tell about the hosts and services that are gone.
func (s *Server) cgiKnown(r *cgiRequest, cgi *nagiosCGI, options []string) error {
	if !r.scope.Unrestricted() || s.config == nil {
		return nil // what one may not see is not to be told from what does not exist
	}
	var snap *configSnapshot
	for _, option := range options {
		about, name := cgiOptions[option], r.get(option)
		if _, isValue := about.code(name); name == "" || isValue || !strings.HasPrefix(about.kind, "nagios:objectjson/") {
			continue
		}
		if cgi == archiveJSON && (option == "hostname" || option == "servicedescription") {
			continue
		}
		if snap == nil {
			var err error
			if snap, err = s.cgiConfiguration(r); err != nil {
				return err
			}
		}
		what, known, err := snap.knows(about.kind, r.get(about.dependsOn), name)
		if err != nil {
			return err
		}
		if !known {
			return cgiNoSuch(what, name)
		}
	}
	return nil
}

// knows tells whether the configuration has an object. host is the one of a service, when it is
// known.
func (c *configSnapshot) knows(kind, host, name string) (what string, known bool, err error) {
	switch kind {
	case cgiOneHost, cgiOneService:
		settings, err := c.objectSettings()
		if err != nil {
			return "", false, err
		}
		if kind == cgiOneHost {
			_, known = settings[domain.ServiceKey{HostName: name}]
			return "host", known, nil
		}
		if host != "" {
			_, known = settings[domain.ServiceKey{HostName: host, Description: name}]
			return "service", known, nil
		}
		for key := range settings {
			if key.Description == name {
				return "service", true, nil
			}
		}
		return "service", false, nil
	case cgiOneHostGroup:
		return "hostgroup", hasNamed(c.catalog.HostGroups(), name, func(g *domain.HostGroup) string { return g.Name }), nil
	case cgiOneServiceGroup:
		return "servicegroup", hasNamed(c.catalog.ServiceGroups(), name, func(g *domain.ServiceGroup) string { return g.Name }), nil
	case cgiOneContact:
		return "contact", hasNamed(c.catalog.Contacts(), name, func(ct *domain.Contact) string { return ct.Name }), nil
	case cgiOneContactGroup:
		return "contactgroup", hasNamed(c.catalog.ContactGroups(), name, func(g *domain.ContactGroup) string { return g.Name }), nil
	case cgiOneTimePeriod:
		return "timeperiod", hasNamed(c.catalog.TimePeriods(), name, func(p *domain.TimePeriod) string { return p.Name }), nil
	case cgiOneCommand:
		return "command", hasNamed(c.catalog.Commands(), name, func(cmd *domain.Command) string { return cmd.Name }), nil
	default:
		return "", true, nil
	}
}

func hasNamed[T any](items []T, name string, nameOf func(*T) string) bool {
	for i := range items {
		if nameOf(&items[i]) == name {
			return true
		}
	}
	return false
}
