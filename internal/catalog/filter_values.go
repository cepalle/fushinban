// SPDX-License-Identifier: AGPL-3.0-or-later

package catalog

import (
	"maps"
	"slices"
)

// FilterValues are the names that lists of hosts, services and problems can be filtered by.
type FilterValues struct {
	Realms        []string `json:"realms"`
	HostGroups    []string `json:"host_groups"`
	ServiceGroups []string `json:"service_groups"`
}

// FilterValues returns the sorted names that concern what s allows: a contact does not learn the
// names of the groups and realms of others.
func (c *Catalog) FilterValues(s *Scope) FilterValues {
	out := FilterValues{Realms: []string{}, HostGroups: []string{}, ServiceGroups: []string{}}
	if c == nil || s == nil {
		return out
	}
	realms := make(map[string]struct{})
	if s.everything || s.allHosts {
		for _, realm := range c.realms {
			realms[realm] = struct{}{}
		}
	} else {
		for host := range s.hosts {
			realms[c.realms[host]] = struct{}{}
		}
		for key := range s.services {
			realms[c.realms[key.HostName]] = struct{}{}
		}
	}
	delete(realms, "")
	out.Realms = slices.AppendSeq(out.Realms, maps.Keys(realms))
	for i := range c.tables.HostGroups {
		if g := &c.tables.HostGroups[i]; s.everything || slices.ContainsFunc(g.Members, s.AllowsHost) {
			out.HostGroups = append(out.HostGroups, g.Name)
		}
	}
	for i := range c.tables.ServiceGroups {
		g := &c.tables.ServiceGroups[i]
		if s.everything || slices.ContainsFunc(g.Members, s.allowsKey) {
			out.ServiceGroups = append(out.ServiceGroups, g.Name)
		}
	}
	slices.Sort(out.Realms)
	slices.Sort(out.HostGroups)
	slices.Sort(out.ServiceGroups)
	return out
}
