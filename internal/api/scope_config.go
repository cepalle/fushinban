// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"encoding/json"
	"fmt"

	"github.com/cepalle/shinken-go/internal/catalog"
)

type configObject = map[string]any

// scopedConfig returns the part of the configuration that a contact may see, with the secrets
// hidden. A table that is not listed here is left out.
func scopedConfig(snap *configSnapshot, scope *catalog.Scope) ([]byte, error) {
	var all map[string]any
	if err := json.Unmarshal(snap.adminBody, &all); err != nil {
		return nil, fmt.Errorf("decode configuration objects: %w", err)
	}
	visible := make(map[string]any)
	for _, key := range []string{"hash", "source", "loaded_at", "settings", "interval_length"} {
		if v, ok := all[key]; ok {
			visible[key] = v
		}
	}
	counts := make(map[string]int)
	countKeys := map[string]string{"service_dependencies": "service_deps", "service_escalations": "service_escs"}
	keep := func(table string, within func(configObject) bool) {
		rows, ok := all[table].([]any)
		if !ok {
			return
		}
		kept := make([]any, 0, len(rows))
		for _, row := range rows {
			if o, ok := row.(configObject); ok && within(o) {
				kept = append(kept, o)
			}
		}
		visible[table] = kept
		counts[cmp.Or(countKeys[table], table)] = len(kept)
	}
	always := func(configObject) bool { return true }
	host := func(o configObject) bool { return scope.AllowsHost(text(o, "host_name")) }
	service := func(o configObject) bool {
		return scope.AllowsService(text(o, "host_name"), text(o, "service_description"))
	}

	keep("hosts", func(o configObject) bool { return scope.AllowsHost(text(o, "name")) })
	keep("services", func(o configObject) bool {
		return scope.AllowsService(text(o, "host_name"), text(o, "description"))
	})
	keep("host_groups", func(o configObject) bool {
		return keepMembers(o, func(member any) bool {
			name, ok := member.(string)
			return ok && scope.AllowsHost(name)
		})
	})
	keep("service_groups", func(o configObject) bool {
		return keepMembers(o, func(member any) bool {
			m, ok := member.(configObject)
			return ok && scope.AllowsService(text(m, "host_name"), text(m, "description"))
		})
	})
	keep("contacts", func(o configObject) bool { return isSelf(scope, text(o, "name")) })
	keep("contact_groups", func(o configObject) bool {
		return snap.catalog.InGroup(scope.Contact(), text(o, "name"))
	})
	keep("host_dependencies", func(o configObject) bool {
		return host(o) && scope.AllowsHost(text(o, "dependent_host_name"))
	})
	keep("service_dependencies", func(o configObject) bool {
		return service(o) && scope.AllowsService(text(o, "dependent_host_name"), text(o, "dependent_service_description"))
	})
	keep("host_escalations", host)
	keep("service_escalations", service)
	keep("commands", always)
	keep("time_periods", always)
	keep("realms", always)
	visible["counts"] = counts
	return json.Marshal(redactConfigValueInPlace("", visible))
}

// keepMembers removes the members of a group out of reach, and reports whether any is left.
func keepMembers(group configObject, within func(any) bool) bool {
	members, ok := group["members"].([]any)
	if !ok {
		return false
	}
	kept := make([]any, 0, len(members))
	for _, m := range members {
		if within(m) {
			kept = append(kept, m)
		}
	}
	group["members"] = kept
	return len(kept) > 0
}

func text(o configObject, key string) string {
	s, ok := o[key].(string)
	if !ok {
		return ""
	}
	return s
}

func isSelf(scope *catalog.Scope, contact string) bool {
	return contact != "" && contact == scope.Contact()
}
