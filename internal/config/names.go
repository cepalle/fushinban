// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"strings"
)

// A name of Nagios or Shinken is only accepted for what Nagios or Shinken do with it. What this
// project adds has a name of its own, which starts with OwnPrefix: a configuration shows at once
// which parts another program would not understand.

// OwnPrefix starts the names of the directives and objects that only Fushinban has.
const OwnPrefix = "fushinban_"

// RuleCommand is the name of the command that, for Shinken, computes a business rule.
const RuleCommand = "bp_rule"

// Custom variables that Fushinban writes itself.
const (
	VarSource     = "_FUSHINBAN_SOURCE"
	VarExternalID = "_FUSHINBAN_EXTERNAL_ID"
	VarFolder     = "_FUSHINBAN_FOLDER"
	VarSLAManaged = "_FUSHINBAN_SLA_MANAGED"
)

const (
	typeTrigger  = OwnPrefix + "trigger"
	typeSNMPTrap = OwnPrefix + "snmptrap"
	typeSource   = OwnPrefix + "source"
)

// formerTypes are the names that the objects of this project had before. Shinken has a trigger too,
// which holds code in Python: see isPythonTrigger.
var formerTypes = map[string]string{"trigger": typeTrigger, "snmptrap": typeSNMPTrap, "source": typeSource}

const ownCheckable = "sla_target sla_window sla_warning_margin sla_period sla_burn_rate_alert check_timeout triggers"

const (
	checkableVariants = ` check_modulations=checkmodulations macro_modulations=macromodulations
		result_modulations=resultmodulations criticity_modulations=business_impact_modulations
		stalk_on=stalking_options process_performance_data=process_perf_data contactgroups=contact_groups
		bp_rule=check_command `
	groupVariants     = " contactgroups=contact_groups "
	satelliteVariants = " poller_tag=poller_tags reactionner_tag=reactionner_tags "
)

// formerDirectives are the names that earlier versions of this project read, by type of object, and
// the right ones. None of them was ever a directive of Nagios or Shinken for that type.
var formerDirectives = map[string]map[string]string{
	"host":    former(ownCheckable, checkableVariants, "hostgroup_name=hostgroups obsess_over=obsess_over_host"),
	"service": former(ownCheckable, checkableVariants, "obsess_over=obsess_over_service"),
	"checkmodulation": former("check_interval retry_interval max_check_attempts",
		"normal_check_interval=fushinban_check_interval retry_check_interval=fushinban_retry_interval"),
	"resultmodulation":         former("critical_is_warning exit_codes_translate"),
	"businessimpactmodulation": former("businessimpactmodulation_name=business_impact_modulation_name"),
	"discoveryrule": former(`matches_ports matches_banner matches_labels matches_folder host_pattern
		host_template add_host_groups add_services use_templates`),
	"hostextinfo":       former("hostgroups=hostgroup_name"),
	"serviceextinfo":    former("hostgroups=hostgroup_name"),
	"hostgroup":         former(groupVariants),
	"servicegroup":      former(groupVariants),
	"escalation":        former(groupVariants),
	"hostescalation":    former(groupVariants),
	"serviceescalation": former(groupVariants),
	"arbiter":           former(satelliteVariants),
	"scheduler":         former(satelliteVariants),
	"poller":            former(satelliteVariants),
	"reactionner":       former(satelliteVariants),
	"broker":            former(satelliteVariants),
	"receiver":          former(satelliteVariants),
}

// former reads lists of names. One without "=" only takes the prefix.
func former(lists ...string) map[string]string {
	out := make(map[string]string)
	for _, list := range lists {
		for pair := range strings.FieldsSeq(list) {
			old, name, renamed := strings.Cut(pair, "=")
			if !renamed {
				name = OwnPrefix + old
			}
			out[old] = name
		}
	}
	return out
}

// CurrentDirective returns the name of a directive that an earlier version of this project read
// under another one, and false when the directive has kept its name.
func CurrentDirective(objType, key string) (string, bool) {
	name, ok := formerDirectives[strings.ToLower(objType)][strings.ToLower(key)]
	return name, ok
}

// CurrentType returns the type of a definition that an earlier version of this project knew under
// another name, and false when the type is right.
func CurrentType(blk *RawBlock) (string, bool) {
	if isPythonTrigger(blk) {
		return "", false
	}
	name, ok := formerTypes[strings.ToLower(blk.Type)]
	return name, ok
}

// isPythonTrigger reports whether a definition is a trigger of Shinken: it has no condition to read.
func isPythonTrigger(blk *RawBlock) bool {
	if !strings.EqualFold(blk.Type, "trigger") {
		return false
	}
	_, code := blk.Directives["code_src"]
	return code || (getStr(blk, "condition") == "" && getStr(blk, "action") == "")
}

// formerNameIssue is what there is to say about a directive that has another name now. Without a
// directive of its own, this project would silently do something else than what is asked: that is an
// error. The other names are variants that Nagios and Shinken ignore too.
func formerNameIssue(objType, key string) (severity, message string, found bool) {
	name, found := formerDirectives[objType][key]
	if !found {
		return "", "", false
	}
	if key == RuleCommand {
		return "error", "a business rule is written \"check_command bp_rule!...\", as in Shinken: change it, or run migrate-config", true
	}
	if strings.HasPrefix(name, OwnPrefix) {
		return "error", fmt.Sprintf("%s is called %s: rename it, or run migrate-config", key, name), true
	}
	return "warning", fmt.Sprintf("%s is ignored: the directive of Nagios and Shinken is %s", key, name), true
}
