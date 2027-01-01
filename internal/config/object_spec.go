// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import "strings"

// ObjectCategory classifies a Shinken configuration object type by its compilation role.
type ObjectCategory string

const (
	ObjectCategoryCore       ObjectCategory = "core"       // Standalone core definitions (commands, timeperiods, contacts, realms, groups, triggers, discovery rules)
	ObjectCategoryHost       ObjectCategory = "host"       // Monitored hosts
	ObjectCategoryService    ObjectCategory = "service"    // Monitored services
	ObjectCategoryRelation   ObjectCategory = "relation"   // Dependencies and escalations
	ObjectCategoryExtInfo    ObjectCategory = "extinfo"    // Metadata overlays merged onto hosts or services
	ObjectCategorySatellite  ObjectCategory = "satellite"  // Distributed Fushinban daemon definitions
	ObjectCategoryModulation ObjectCategory = "modulation" // Runtime check/result/business-impact/macro modulations
	ObjectCategoryLegacy     ObjectCategory = "legacy"     // Legacy Shinken 2.x directives handled by migration only
)

// ObjectSpec declaratively describes a supported Shinken/Nagios configuration
// object type: its identity directives, additive "+" inheritance keys,
// canonical output file bucket, and CompiledConfig / hash / duplicate metadata.
type ObjectSpec struct {
	Type             string         // Nagios/Shinken "define <type>" name (lowercase)
	Category         ObjectCategory // Compilation role category
	PrimaryKeys      []string       // Directive(s) identifying an object instance (e.g. "host_name", "service_description")
	AdditiveKeys     []string       // Directives supporting Nagios/Shinken "+" additive template inheritance
	CanonicalFile    string         // Canonical .cfg output file bucket (e.g. "hosts.cfg", "services.cfg")
	TemplateFile     string         // Optional canonical file bucket for register=0 templates (e.g. "templates.cfg")
	CompiledField    string         // Corresponding field name on CompiledConfig (empty for LegacyOnly)
	CountKey         string         // Corresponding key in CompiledConfig.Counts() (empty for ExtInfo/LegacyOnly)
	DeduplicateByKey bool           // Whether resolver rejects duplicate objects with the same primary key
	InConfigHash     bool           // Whether objects of this type contribute to computeConfigHash
	LegacyOnly       bool           // Recognized for legacy Shinken 2.x migration only; ignored during compilation
}

// objectSpecs is the single declarative source of truth for every Shinken/Nagios
// configuration object type supported by Fushinban.
var objectSpecs = []ObjectSpec{
	{
		Type:             "timeperiod",
		Category:         ObjectCategoryCore,
		PrimaryKeys:      []string{"timeperiod_name"},
		AdditiveKeys:     []string{"exclude"},
		CanonicalFile:    "timeperiods.cfg",
		CompiledField:    "TimePeriod",
		CountKey:         "time_periods",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:             "command",
		Category:         ObjectCategoryCore,
		PrimaryKeys:      []string{"command_name"},
		CanonicalFile:    "commands.cfg",
		CompiledField:    "Commands",
		CountKey:         "commands",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:        "contact",
		Category:    ObjectCategoryCore,
		PrimaryKeys: []string{"contact_name"},
		AdditiveKeys: []string{
			"contactgroups",
			"contact_groups",
			"notificationways",
			"host_notification_options",
			"service_notification_options",
			"host_notification_commands",
			"service_notification_commands",
		},
		CanonicalFile:    "contacts.cfg",
		CompiledField:    "Contacts",
		CountKey:         "contacts",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:             "contactgroup",
		Category:         ObjectCategoryCore,
		PrimaryKeys:      []string{"contactgroup_name"},
		AdditiveKeys:     []string{"members", "contactgroup_members"},
		CanonicalFile:    "contacts.cfg",
		CompiledField:    "ContactGrp",
		CountKey:         "contact_groups",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:        "notificationway",
		Category:    ObjectCategoryCore,
		PrimaryKeys: []string{"notificationway_name"},
		AdditiveKeys: []string{
			"host_notification_options",
			"service_notification_options",
			"host_notification_commands",
			"service_notification_commands",
		},
		CanonicalFile:    "contacts.cfg",
		CompiledField:    "NotificationWays",
		CountKey:         "notification_ways",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:             "realm",
		Category:         ObjectCategoryCore,
		PrimaryKeys:      []string{"realm_name"},
		AdditiveKeys:     []string{"realm_members"},
		CanonicalFile:    "realms.cfg",
		CompiledField:    "Realms",
		CountKey:         "realms",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:        "host",
		Category:    ObjectCategoryHost,
		PrimaryKeys: []string{"host_name"},
		AdditiveKeys: []string{
			"parents",
			"hostgroups",
			"hostgroup_name",
			"contacts",
			"contact_groups",
			"contactgroups",
			"notification_options",
			"check_modulations",
			"checkmodulations",
			"result_modulations",
			"resultmodulations",
			"business_impact_modulations",
			"criticity_modulations",
			"macro_modulations",
			"macromodulations",
			"escalations",
			"labels",
			"triggers",
		},
		CanonicalFile:    "hosts.cfg",
		TemplateFile:     "templates.cfg",
		CompiledField:    "Hosts",
		CountKey:         "hosts",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:             "hostgroup",
		Category:         ObjectCategoryCore,
		PrimaryKeys:      []string{"hostgroup_name"},
		AdditiveKeys:     []string{"members", "hostgroup_members", "contacts", "contact_groups", "contactgroups"},
		CanonicalFile:    "hosts.cfg",
		TemplateFile:     "templates.cfg",
		CompiledField:    "HostGrp",
		CountKey:         "host_groups",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:        "service",
		Category:    ObjectCategoryService,
		PrimaryKeys: []string{"host_name", "service_description"},
		AdditiveKeys: []string{
			"host_name",
			"parents",
			"hostgroups",
			"hostgroup_name",
			"servicegroups",
			"service_groups",
			"contacts",
			"contact_groups",
			"contactgroups",
			"notification_options",
			"check_modulations",
			"checkmodulations",
			"result_modulations",
			"resultmodulations",
			"business_impact_modulations",
			"criticity_modulations",
			"macro_modulations",
			"macromodulations",
			"escalations",
			"labels",
			"triggers",
		},
		CanonicalFile:    "services.cfg",
		TemplateFile:     "templates.cfg",
		CompiledField:    "Services",
		CountKey:         "services",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:             "servicegroup",
		Category:         ObjectCategoryCore,
		PrimaryKeys:      []string{"servicegroup_name"},
		AdditiveKeys:     []string{"members", "servicegroup_members", "contacts", "contact_groups", "contactgroups"},
		CanonicalFile:    "services.cfg",
		TemplateFile:     "templates.cfg",
		CompiledField:    "ServiceGrp",
		CountKey:         "service_groups",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:        "hostdependency",
		Category:    ObjectCategoryRelation,
		PrimaryKeys: []string{"host_name", "dependent_host_name"},
		AdditiveKeys: []string{
			"host_name",
			"dependent_host_name",
			"hostgroups",
			"hostgroup_name",
			"dependent_hostgroups",
			"dependent_hostgroup_name",
			"execution_failure_criteria",
			"execution_failure_options",
			"notification_failure_criteria",
			"notification_failure_options",
		},
		CanonicalFile: "dependencies.cfg",
		CompiledField: "HostDeps",
		CountKey:      "host_dependencies",
		InConfigHash:  true,
	},
	{
		Type:        "servicedependency",
		Category:    ObjectCategoryRelation,
		PrimaryKeys: []string{"host_name", "service_description", "dependent_host_name", "dependent_service_description"},
		AdditiveKeys: []string{
			"host_name",
			"dependent_host_name",
			"service_description",
			"dependent_service_description",
			"hostgroups",
			"hostgroup_name",
			"dependent_hostgroups",
			"dependent_hostgroup_name",
			"servicegroups",
			"servicegroup_name",
			"dependent_servicegroups",
			"dependent_servicegroup_name",
			"execution_failure_criteria",
			"execution_failure_options",
			"notification_failure_criteria",
			"notification_failure_options",
		},
		CanonicalFile: "dependencies.cfg",
		CompiledField: "ServiceDeps",
		CountKey:      "service_deps",
		InConfigHash:  true,
	},
	{
		Type:        "hostescalation",
		Category:    ObjectCategoryRelation,
		PrimaryKeys: []string{"host_name"},
		AdditiveKeys: []string{
			"host_name",
			"hostgroups",
			"hostgroup_name",
			"contacts",
			"contact_groups",
			"contactgroups",
			"escalation_options",
		},
		CanonicalFile: "dependencies.cfg",
		CompiledField: "HostEscs",
		CountKey:      "host_escalations",
		InConfigHash:  true,
	},
	{
		Type:        "serviceescalation",
		Category:    ObjectCategoryRelation,
		PrimaryKeys: []string{"host_name", "service_description"},
		AdditiveKeys: []string{
			"host_name",
			"service_description",
			"hostgroups",
			"hostgroup_name",
			"servicegroups",
			"servicegroup_name",
			"contacts",
			"contact_groups",
			"contactgroups",
			"escalation_options",
		},
		CanonicalFile: "dependencies.cfg",
		CompiledField: "ServiceEscs",
		CountKey:      "service_escs",
		InConfigHash:  true,
	},
	{
		Type:          "escalation",
		Category:      ObjectCategoryRelation,
		PrimaryKeys:   []string{"escalation_name"},
		AdditiveKeys:  []string{"contacts", "contact_groups", "contactgroups", "escalation_options"},
		CanonicalFile: "dependencies.cfg",
		CompiledField: "HostEscs",
		CountKey:      "host_escalations",
		InConfigHash:  true,
	},
	{
		Type:          "hostextinfo",
		Category:      ObjectCategoryExtInfo,
		PrimaryKeys:   []string{"host_name"},
		AdditiveKeys:  []string{"host_name", "hostgroups", "hostgroup_name"},
		CanonicalFile: "advanced.cfg",
		CompiledField: "Hosts",
		InConfigHash:  true,
	},
	{
		Type:          "serviceextinfo",
		Category:      ObjectCategoryExtInfo,
		PrimaryKeys:   []string{"host_name", "service_description"},
		AdditiveKeys:  []string{"host_name", "service_description", "hostgroups", "hostgroup_name"},
		CanonicalFile: "advanced.cfg",
		CompiledField: "Services",
		InConfigHash:  true,
	},
	{
		Type:             "checkmodulation",
		Category:         ObjectCategoryModulation,
		PrimaryKeys:      []string{"checkmodulation_name"},
		CanonicalFile:    "advanced.cfg",
		CompiledField:    "CheckMods",
		CountKey:         "check_modulations",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:             "resultmodulation",
		Category:         ObjectCategoryModulation,
		PrimaryKeys:      []string{"resultmodulation_name"},
		CanonicalFile:    "advanced.cfg",
		CompiledField:    "ResultMods",
		CountKey:         "result_modulations",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:             "businessimpactmodulation",
		Category:         ObjectCategoryModulation,
		PrimaryKeys:      []string{"businessimpactmodulation_name"},
		CanonicalFile:    "advanced.cfg",
		CompiledField:    "BIMods",
		CountKey:         "business_impact_modulations",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:             "macromodulation",
		Category:         ObjectCategoryModulation,
		PrimaryKeys:      []string{"macromodulation_name"},
		CanonicalFile:    "advanced.cfg",
		CompiledField:    "MacroMods",
		CountKey:         "macro_modulations",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:             "trigger",
		Category:         ObjectCategoryCore,
		PrimaryKeys:      []string{"trigger_name"},
		CanonicalFile:    "advanced.cfg",
		CompiledField:    "Triggers",
		CountKey:         "triggers",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:             "snmptrap",
		Category:         ObjectCategoryCore,
		PrimaryKeys:      []string{"snmptrap_name"},
		CanonicalFile:    "advanced.cfg",
		CompiledField:    "SNMPTraps",
		CountKey:         "snmp_traps",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:             "discoveryrule",
		Category:         ObjectCategoryCore,
		PrimaryKeys:      []string{"discoveryrule_name"},
		AdditiveKeys:     []string{"use_templates", "add_host_groups", "add_services"},
		CanonicalFile:    "advanced.cfg",
		CompiledField:    "DiscoveryRules",
		CountKey:         "discovery_rules",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:             "source",
		Category:         ObjectCategoryCore,
		PrimaryKeys:      []string{"source_name"},
		AdditiveKeys:     []string{"rules"},
		CanonicalFile:    "advanced.cfg",
		CompiledField:    "CollectorSources",
		CountKey:         "collector_sources",
		DeduplicateByKey: true,
		InConfigHash:     true,
	},
	{
		Type:          "arbiter",
		Category:      ObjectCategorySatellite,
		PrimaryKeys:   []string{"arbiter_name"},
		AdditiveKeys:  []string{"modules"},
		CanonicalFile: "satellites.cfg",
		CompiledField: "Satellites",
		CountKey:      "satellites",
		InConfigHash:  true,
	},
	{
		Type:          "scheduler",
		Category:      ObjectCategorySatellite,
		PrimaryKeys:   []string{"scheduler_name"},
		AdditiveKeys:  []string{"modules"},
		CanonicalFile: "satellites.cfg",
		CompiledField: "Satellites",
		CountKey:      "satellites",
		InConfigHash:  true,
	},
	{
		Type:          "poller",
		Category:      ObjectCategorySatellite,
		PrimaryKeys:   []string{"poller_name"},
		AdditiveKeys:  []string{"modules"},
		CanonicalFile: "satellites.cfg",
		CompiledField: "Satellites",
		CountKey:      "satellites",
		InConfigHash:  true,
	},
	{
		Type:          "reactionner",
		Category:      ObjectCategorySatellite,
		PrimaryKeys:   []string{"reactionner_name"},
		AdditiveKeys:  []string{"modules"},
		CanonicalFile: "satellites.cfg",
		CompiledField: "Satellites",
		CountKey:      "satellites",
		InConfigHash:  true,
	},
	{
		Type:          "broker",
		Category:      ObjectCategorySatellite,
		PrimaryKeys:   []string{"broker_name"},
		AdditiveKeys:  []string{"modules"},
		CanonicalFile: "satellites.cfg",
		CompiledField: "Satellites",
		CountKey:      "satellites",
		InConfigHash:  true,
	},
	{
		Type:          "receiver",
		Category:      ObjectCategorySatellite,
		PrimaryKeys:   []string{"receiver_name"},
		AdditiveKeys:  []string{"modules"},
		CanonicalFile: "satellites.cfg",
		CompiledField: "Satellites",
		CountKey:      "satellites",
		InConfigHash:  true,
	},
	{
		Type:          "discoveryrun",
		Category:      ObjectCategoryLegacy,
		PrimaryKeys:   []string{"discoveryrun_name"},
		CanonicalFile: "advanced.cfg",
		LegacyOnly:    true,
	},
	{
		Type:          "module",
		Category:      ObjectCategoryLegacy,
		PrimaryKeys:   []string{"module_name"},
		AdditiveKeys:  []string{"modules"},
		CanonicalFile: "satellites.cfg",
		LegacyOnly:    true,
	},
}

var (
	objectSpecByType map[string]ObjectSpec
	// additiveKeys is derived from objectSpecs at package initialization as the
	// union of all additive directives across all object types.
	additiveKeys map[string]bool
	// additiveKeysByType scopes "+" additive inheritance strictly per object type.
	additiveKeysByType map[string]map[string]bool
)

func init() {
	objectSpecByType = make(map[string]ObjectSpec, len(objectSpecs))
	additiveKeys = make(map[string]bool, 32)
	additiveKeysByType = make(map[string]map[string]bool, len(objectSpecs))
	for _, spec := range objectSpecs {
		objectSpecByType[spec.Type] = spec
		if len(spec.AdditiveKeys) > 0 {
			perType := make(map[string]bool, len(spec.AdditiveKeys))
			for _, k := range spec.AdditiveKeys {
				additiveKeys[k] = true
				perType[k] = true
			}
			additiveKeysByType[spec.Type] = perType
		}
	}
}

func cloneObjectSpec(spec ObjectSpec) ObjectSpec {
	spec.PrimaryKeys = cloneStringSlice(spec.PrimaryKeys)
	spec.AdditiveKeys = cloneStringSlice(spec.AdditiveKeys)
	return spec
}

// LookupObjectSpec returns the declarative ObjectSpec for a Shinken/Nagios
// define block type (case-insensitive).
func LookupObjectSpec(objType string) (ObjectSpec, bool) {
	spec, ok := objectSpecByType[strings.ToLower(strings.TrimSpace(objType))]
	if !ok {
		return ObjectSpec{}, false
	}
	return cloneObjectSpec(spec), true
}

// AllObjectSpecs returns a defensive copy of all registered ObjectSpecs in
// deterministic canonical order.
func AllObjectSpecs() []ObjectSpec {
	out := make([]ObjectSpec, len(objectSpecs))
	for i, spec := range objectSpecs {
		out[i] = cloneObjectSpec(spec)
	}
	return out
}

// IsAdditiveDirective reports whether directive supports Nagios/Shinken "+"
// additive list inheritance according to the ObjectSpec registry.
func IsAdditiveDirective(directive string) bool {
	return additiveKeys[strings.ToLower(strings.TrimSpace(directive))]
}

// IsAdditiveDirectiveFor reports whether directive supports Nagios/Shinken "+"
// additive list inheritance on the specified object type.
func IsAdditiveDirectiveFor(objType, directive string) bool {
	perType, ok := additiveKeysByType[strings.ToLower(strings.TrimSpace(objType))]
	if !ok {
		return false
	}
	return perType[strings.ToLower(strings.TrimSpace(directive))]
}

// CanonicalFileFor returns the canonical .cfg output file bucket for objType,
// honoring TemplateFile when template is true.
func CanonicalFileFor(objType string, template bool) (string, bool) {
	spec, ok := objectSpecByType[strings.ToLower(strings.TrimSpace(objType))]
	if !ok {
		return "", false
	}
	if template && spec.TemplateFile != "" {
		return spec.TemplateFile, true
	}
	return spec.CanonicalFile, true
}
