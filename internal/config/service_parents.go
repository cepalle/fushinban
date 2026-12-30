// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"slices"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
)

// linkServiceParents fills Service.Parents, once every service is known.
func (b *objectBuilder) linkServiceParents() {
	exists := func(k domain.ServiceKey) bool {
		_, ok := b.cfg.Services[k]
		return ok
	}
	for key, raw := range b.serviceParents {
		svc := b.cfg.Services[key]
		svc.Parents = parseServiceParents(key.HostName, raw, exists)
		b.cfg.Services[key] = svc
	}
	b.serviceParents = nil
}

// parseServiceParents reads the parents directive of a service of host. Each parent is written
// as a service of the same host, as two items "host,service" (Nagios 4), or as "host/service".
// Descriptions may contain "/", so what exists decides. A parent that does not exist is read as
// a service of the same host, which validation then refuses.
func parseServiceParents(host string, raw []string, exists func(domain.ServiceKey) bool) []domain.ServiceKey {
	var parents []domain.ServiceKey
	for i := 0; i < len(raw); i++ {
		parent := domain.ServiceKey{HostName: host, Description: raw[i]}
		if !exists(parent) {
			if i+1 < len(raw) && exists(domain.ServiceKey{HostName: raw[i], Description: raw[i+1]}) {
				parent = domain.ServiceKey{HostName: raw[i], Description: raw[i+1]}
				i++
			} else if other, ok := splitServicePath(raw[i], exists); ok {
				parent = other
			}
		}
		if !slices.Contains(parents, parent) {
			parents = append(parents, parent)
		}
	}
	return parents
}

func splitServicePath(path string, exists func(domain.ServiceKey) bool) (domain.ServiceKey, bool) {
	for i := range path {
		if path[i] != '/' {
			continue
		}
		k := domain.ServiceKey{HostName: strings.TrimSpace(path[:i]), Description: strings.TrimSpace(path[i+1:])}
		if exists(k) {
			return k, true
		}
	}
	return domain.ServiceKey{}, false
}
