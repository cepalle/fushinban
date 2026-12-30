// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import "github.com/cepalle/shinken-go/internal/domain"

// visibility is the set of objects a filter lets through: the allowed hosts with their services,
// and the allowed services.
type visibility struct {
	restricted bool
	hosts      map[string]struct{}
	services   map[domain.ServiceKey]struct{}
}

// visibilityOf reads the AllowedHosts and AllowedServices of a filter. Nothing is hidden when
// both are nil.
func visibilityOf(hosts []string, services []domain.ServiceKey) visibility {
	v := visibility{restricted: hosts != nil || services != nil}
	if len(hosts) > 0 {
		v.hosts = make(map[string]struct{}, len(hosts))
		for _, h := range hosts {
			v.hosts[h] = struct{}{}
		}
	}
	if len(services) > 0 {
		v.services = make(map[domain.ServiceKey]struct{}, len(services))
		for _, k := range services {
			v.services[k] = struct{}{}
		}
	}
	return v
}

// allows reports whether a host, or one of its services when desc is set, gets through.
func (v visibility) allows(host, desc string) bool {
	if !v.restricted {
		return true
	}
	if _, ok := v.hosts[host]; ok {
		return true
	}
	_, ok := v.services[domain.ServiceKey{HostName: host, Description: desc}]
	return ok
}
