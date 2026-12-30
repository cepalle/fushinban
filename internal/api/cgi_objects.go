// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"slices"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/nagjson"
)

// objectJSON is objectjson.cgi: the configuration.
var objectJSON = &nagiosCGI{name: "objectjson.cgi", queries: configQueries()}

// configKind is a kind of object, which three queries are about: <name>count, <name>list and
// <name>.
type configKind struct {
	name    string
	filters []string // the options of the first two
	names   string   // the option that names one object; "" when they have no name
	table   func(*nagjson.Config, *cgiRequest) *nagjson.Table
}

func configQueries() map[string]cgiQuery {
	plain := func(table func(*nagjson.Config) *nagjson.Table) func(*nagjson.Config, *cgiRequest) *nagjson.Table {
		return func(c *nagjson.Config, _ *cgiRequest) *nagjson.Table { return table(c) }
	}
	queries := make(map[string]cgiQuery)
	for _, kind := range []configKind{
		{"host", []string{"hostgroup", "parenthost"}, "hostname", hostTable},
		{"service", []string{"hostname", "servicegroup", "servicedescription"}, "servicedescription", serviceTable},
		{"hostgroup", nil, "hostgroup", plain((*nagjson.Config).HostGroups)},
		{"servicegroup", nil, "servicegroup", plain((*nagjson.Config).ServiceGroups)},
		{"contact", nil, "contactname", plain((*nagjson.Config).Contacts)},
		{"contactgroup", nil, "contactgroup", plain((*nagjson.Config).ContactGroups)},
		{"timeperiod", nil, "timeperiod", plain((*nagjson.Config).TimePeriods)},
		{"command", nil, "command", plain((*nagjson.Config).Commands)},
		{"hostdependency", nil, "", plain((*nagjson.Config).HostDependencies)},
		{"servicedependency", nil, "", plain((*nagjson.Config).ServiceDependencies)},
		{"hostescalation", nil, "", plain((*nagjson.Config).HostEscalations)},
		{"serviceescalation", nil, "", plain((*nagjson.Config).ServiceEscalations)},
	} {
		queries[kind.name+"count"] = cgiQuery{kind.filters, func(s *Server, r *cgiRequest) (nagjson.Object, error) {
			table, err := s.cgiTable(r, kind)
			if err != nil {
				return nil, err
			}
			return nagjson.Object{"count": table.Count()}, nil
		}}
		queries[kind.name+"list"] = cgiQuery{kind.filters, func(s *Server, r *cgiRequest) (nagjson.Object, error) {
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
	return cgiQuery{options, func(s *Server, r *cgiRequest) (nagjson.Object, error) {
		var name, host string
		for _, option := range options {
			value, err := r.need(option)
			if err != nil {
				return nil, err
			}
			host, name = name, value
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
	if s.config == nil {
		return nil, &cgiError{http.StatusServiceUnavailable, cgiReadError, errBrokerNotConfigured.Error()}
	}
	snap, err := s.getConfigSnapshot(r.Context())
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
	return kind.table(nagjson.NewConfig(r.format, objects), r), nil
}

func hostTable(c *nagjson.Config, r *cgiRequest) *nagjson.Table {
	group, parent := r.get("hostgroup"), r.get("parenthost")
	return c.Hosts(func(h *domain.Host) bool {
		if parent == "none" && len(h.Parents) > 0 || parent != "" && parent != "none" && !slices.Contains(h.Parents, parent) {
			return false
		}
		return group == "" || slices.Contains(h.HostGroups, group)
	})
}

func serviceTable(c *nagjson.Config, r *cgiRequest) *nagjson.Table {
	host, description, group := r.get("hostname"), r.get("servicedescription"), r.get("servicegroup")
	return c.Services(func(s *domain.Service) bool {
		return (host == "" || s.HostName == host) && (description == "" || s.Description == description) &&
			(group == "" || slices.Contains(s.ServiceGroups, group))
	})
}
