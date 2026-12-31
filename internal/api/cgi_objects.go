// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"slices"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/nagfmt"
	"github.com/cepalle/shinken-go/internal/nagjson"
)

// objectJSON is objectjson.cgi: the configuration.
var objectJSON = &nagiosCGI{name: "objectjson.cgi", queries: configQueries()}

// configKind is a kind of object, which three queries are about: <name>count, <name>list and
// <name>.
type configKind struct {
	name    string
	plural  string
	filters []string // the options of the first two
	names   string   // the option that names one object; "" when they have no name
	table   func(*nagjson.Config, *cgiObjectQuery) *nagjson.Table
}

// cgiObjectQuery is what a query about the configuration chooses among the objects within reach.
type cgiObjectQuery struct {
	*cgiRequest

	chosen   *cgiObjects
	catalog  *catalog.Catalog
	settings nagfmt.Settings
}

var (
	cgiHostDependencyOptions = []string{"masterhostname", "masterhostgroupname", "dependenthostname", "dependenthostgroupname"}
	cgiHostEscalationOptions = []string{"hostname", "hostgroup", "contactname", "contactgroup"}

	configKinds = []configKind{
		{"host", "hosts", slices.Concat(cgiOnHost, cgiOnObject, []string{"hostnotificationtimeperiod"}), "hostname", hostTable},
		{
			"service", "services",
			slices.Concat(cgiOnHost, cgiOnService, cgiOnObject, []string{"hostname", "servicedescription", "servicenotificationtimeperiod"}),
			"servicedescription", serviceTable,
		},
		{"hostgroup", "host groups", []string{"hostgroupmember"}, "hostgroup", hostGroupTable},
		{"servicegroup", "service groups", []string{"servicegroupmemberhost", "servicegroupmemberservice"}, "servicegroup", serviceGroupTable},
		{"contact", "contacts", []string{"contactgroup", "hostnotificationtimeperiod", "servicenotificationtimeperiod"}, "contactname", contactTable},
		{"contactgroup", "contact groups", []string{"contactgroupmember"}, "contactgroup", contactGroupTable},
		{"timeperiod", "time periods", nil, "timeperiod", func(c *nagjson.Config, _ *cgiObjectQuery) *nagjson.Table { return c.TimePeriods() }},
		{"command", "commands", nil, "command", func(c *nagjson.Config, _ *cgiObjectQuery) *nagjson.Table { return c.Commands() }},
		{
			"hostdependency", "host dependencies", cgiHostDependencyOptions, "",
			func(c *nagjson.Config, q *cgiObjectQuery) *nagjson.Table { return c.HostDependencies(q.dependency) },
		},
		{
			"servicedependency", "service dependencies",
			slices.Concat(cgiHostDependencyOptions, []string{
				"masterservicedescription", "masterservicegroupname", "dependentservicedescription", "dependentservicegroupname",
			}), "",
			func(c *nagjson.Config, q *cgiObjectQuery) *nagjson.Table { return c.ServiceDependencies(q.dependency) },
		},
		{"hostescalation", "host escalations", cgiHostEscalationOptions, "", hostEscalationTable},
		{
			"serviceescalation", "service escalations",
			slices.Concat(cgiHostEscalationOptions, []string{"servicegroup", "servicedescription"}), "", serviceEscalationTable,
		},
	}
)

func configQueries() map[string]cgiQuery {
	queries := make(map[string]cgiQuery)
	for _, kind := range configKinds {
		queries[kind.name+"count"] = cgiQuery{"The number of " + kind.plural, nil, kind.filters, func(s *Server, r *cgiRequest) (nagjson.Object, error) {
			table, err := s.cgiTable(r, kind)
			if err != nil {
				return nil, err
			}
			return nagjson.Object{"count": table.Count()}, nil
		}}
		queries[kind.name+"list"] = cgiQuery{"The " + kind.plural, nil, kind.filters, func(s *Server, r *cgiRequest) (nagjson.Object, error) {
			table, err := s.cgiTable(r, kind)
			if err != nil {
				return nil, err
			}
			return nagjson.Object{kind.name + "list": table.List(r.page, r.details)}, nil
		}}
		if kind.names != "" {
			queries[kind.name] = singleConfigQuery(kind)
		}
	}
	return queries
}

func singleConfigQuery(kind configKind) cgiQuery {
	options := []string{kind.names}
	if kind.name == "service" {
		options = []string{"hostname", kind.names}
	}
	return cgiQuery{"One of the " + kind.plural, options, nil, func(s *Server, r *cgiRequest) (nagjson.Object, error) {
		var name, host string
		for _, option := range options {
			host, name = name, r.get(option)
		}
		table, err := s.cgiTable(r, kind)
		if err != nil {
			return nil, err
		}
		object, found := table.Find(host, name)
		if !found {
			return nil, errCGINotFound
		}
		return nagjson.Object{kind.name: object}, nil
	}}
}

// cgiTable returns the objects of a kind that the caller may see, without the secrets that are
// not for their role.
func (s *Server) cgiTable(r *cgiRequest, kind configKind) (*nagjson.Table, error) {
	snap, err := s.cgiConfiguration(r)
	if err != nil {
		return nil, err
	}
	body, err := snap.visibleTo(r.role, r.scope)
	if err != nil {
		return nil, err
	}
	objects, err := catalog.ParseObjects(body)
	if err != nil {
		return nil, err
	}
	q := &cgiObjectQuery{cgiRequest: r, catalog: snap.catalog}
	if q.settings, err = snap.objectSettings(); err != nil {
		return nil, err
	}
	if q.chosen, err = s.cgiObjects(r); err != nil {
		return nil, err
	}
	return kind.table(nagjson.NewConfig(r.format, objects), q), nil
}

func hostTable(c *nagjson.Config, q *cgiObjectQuery) *nagjson.Table {
	return c.Hosts(func(h *domain.Host) bool { return q.chosen.hasHost(h.Name) })
}

func serviceTable(c *nagjson.Config, q *cgiObjectQuery) *nagjson.Table {
	return c.Services(func(s *domain.Service) bool { return q.chosen.hasService(s.HostName, s.Description) })
}

func hostGroupTable(c *nagjson.Config, q *cgiObjectQuery) *nagjson.Table {
	member := q.get("hostgroupmember")
	return c.HostGroups(func(g *domain.HostGroup) bool { return member == "" || slices.Contains(g.Members, member) })
}

func serviceGroupTable(c *nagjson.Config, q *cgiObjectQuery) *nagjson.Table {
	host, description := q.get("servicegroupmemberhost"), q.get("servicegroupmemberservice")
	return c.ServiceGroups(func(g *domain.ServiceGroup) bool {
		return host == "" && description == "" || slices.ContainsFunc(g.Members, func(member domain.ServiceKey) bool {
			return (host == "" || member.HostName == host) && (description == "" || member.Description == description)
		})
	})
}

func contactTable(c *nagjson.Config, q *cgiObjectQuery) *nagjson.Table {
	group, onHosts, onServices := q.get("contactgroup"), q.get("hostnotificationtimeperiod"), q.get("servicenotificationtimeperiod")
	return c.Contacts(func(ct *domain.Contact) bool {
		return (group == "" || q.catalog.InGroup(ct.Name, group)) &&
			(onHosts == "" || ct.HostNotificationPeriod == onHosts) && (onServices == "" || ct.ServiceNotificationPeriod == onServices)
	})
}

func contactGroupTable(c *nagjson.Config, q *cgiObjectQuery) *nagjson.Table {
	member := q.get("contactgroupmember")
	return c.ContactGroups(func(g *domain.ContactGroup) bool { return member == "" || q.catalog.InGroup(member, g.Name) })
}

// inGroup tells whether a host, or a service, belongs to a group. No group asked for has them all.
func (q *cgiObjectQuery) inGroup(object domain.ServiceKey, group string) bool {
	return group == "" || slices.Contains(q.settings[object].Groups, group)
}

func (q *cgiObjectQuery) dependency(master, dependent domain.ServiceKey) bool {
	chosen := func(side string, object domain.ServiceKey) bool {
		host, description := q.get(side+"hostname"), q.get(side+"servicedescription")
		return (host == "" || host == object.HostName) && (description == "" || description == object.Description) &&
			q.inGroup(domain.ServiceKey{HostName: object.HostName}, q.get(side+"hostgroupname")) &&
			q.inGroup(object, q.get(side+"servicegroupname"))
	}
	return chosen("master", master) && chosen("dependent", dependent)
}

func (q *cgiObjectQuery) escalation(object domain.ServiceKey, told catalog.Audience) bool {
	host, description, contact, group := q.get("hostname"), q.get("servicedescription"), q.get("contactname"), q.get("contactgroup")
	return (host == "" || host == object.HostName) && (description == "" || description == object.Description) &&
		(contact == "" || q.catalog.Concerns(contact, &told)) && (group == "" || slices.Contains(told.ContactGroups, group)) &&
		q.inGroup(domain.ServiceKey{HostName: object.HostName}, q.get("hostgroup")) && q.inGroup(object, q.get("servicegroup"))
}

func hostEscalationTable(c *nagjson.Config, q *cgiObjectQuery) *nagjson.Table {
	return c.HostEscalations(func(e *domain.HostEscalation) bool {
		return q.escalation(domain.ServiceKey{HostName: e.HostName}, catalog.Audience{Contacts: e.Contacts, ContactGroups: e.ContactGroups})
	})
}

func serviceEscalationTable(c *nagjson.Config, q *cgiObjectQuery) *nagjson.Table {
	return c.ServiceEscalations(func(e *domain.ServiceEscalation) bool {
		return q.escalation(domain.ServiceKey{HostName: e.HostName, Description: e.ServiceDescription},
			catalog.Audience{Contacts: e.Contacts, ContactGroups: e.ContactGroups})
	})
}
