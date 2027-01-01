// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import "strings"

const (
	masterAliases = `host=host_name master_host=host_name master_host_name=host_name
		hostgroup=hostgroup_name dependent_host=dependent_host_name dependent_hostgroup=dependent_hostgroup_name `
	targetAliases = " host=host_name hostgroup=hostgroup_name "
)

// directiveAliases are the other names that Nagios accepts for directives, by type of object.
var directiveAliases = map[string]map[string]string{
	"host": aliases("checks_enabled=active_checks_enabled obsess=obsess_over_host host_groups=hostgroups hostgroup=hostgroups gd2_image=statusmap_image"),
	"service": aliases(targetAliases, `hosts=host_name description=service_description obsess=obsess_over_service
		checks_enabled=active_checks_enabled`),
	"hostdependency": aliases(masterAliases),
	"servicedependency": aliases(masterAliases, `description=service_description master_description=service_description
		master_service_description=service_description servicegroup=servicegroup_name
		dependent_description=dependent_service_description dependent_servicegroup=dependent_servicegroup_name`),
	"hostescalation":    aliases(targetAliases),
	"serviceescalation": aliases(targetAliases, "description=service_description servicegroup=servicegroup_name"),
	"hostextinfo":       aliases(targetAliases, "gd2_image=statusmap_image"),
	"serviceextinfo":    aliases(targetAliases),
}

func aliases(lists ...string) map[string]string {
	out := make(map[string]string)
	for _, list := range lists {
		for pair := range strings.FieldsSeq(list) {
			alias, name, _ := strings.Cut(pair, "=")
			out[alias] = name
		}
	}
	return out
}

// useMainNames renames the directives of a definition that have several names. One that is there
// under its main name too keeps that value.
func useMainNames(blk *RawBlock) {
	for alias, name := range directiveAliases[blk.Type] {
		for _, plus := range []string{"", "+"} {
			d, ok := blk.Directives[plus+alias]
			if !ok {
				continue
			}
			delete(blk.Directives, plus+alias)
			if _, taken := blk.Directives[plus+name]; !taken {
				d.Key = plus + name
				blk.Directives[plus+name] = d
			}
		}
	}
}
