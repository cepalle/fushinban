// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// A configuration written for Nagios or Shinken holds directives that mean nothing here, and typos.
// They are accepted, but not in silence: see checkDirectives and checkGlobalDirectives.

func words(lists ...string) map[string]bool {
	out := make(map[string]bool)
	for _, list := range lists {
		for w := range strings.FieldsSeq(list) {
			out[w] = true
		}
	}
	return out
}

const (
	everyObject = "use name register definition_order imported_from id alias notes"
	targets     = " host_name hostgroup_name hostgroups "
	checkable   = ` alias display_name check_command check_period check_interval normal_check_interval
		retry_interval retry_check_interval max_check_attempts fushinban_check_timeout check_freshness freshness_threshold
		active_checks_enabled passive_checks_enabled initial_state parents
		notifications_enabled notification_interval notification_period notification_options first_notification_delay
		contacts contact_groups escalations
		event_handler event_handler_enabled event_handler_period low_flap_threshold high_flap_threshold flap_detection_enabled
		flap_detection_options stalking_options process_perf_data
		retain_status_information retain_nonstatus_information
		business_impact criticity importance hourly_value poller_tag reactionner_tag fushinban_triggers labels
		checkmodulations resultmodulations macromodulations business_impact_modulations
		business_rule_output_template business_rule_smart_notifications business_rule_downtime_as_ack
		business_rule_host_notification_options business_rule_service_notification_options
		maintenance_period maintenance_checks_enabled maintenance_check_command maintenance_check_period
		maintenance_check_interval maintenance_retry_interval snapshot_enabled snapshot_command snapshot_period snapshot_criteria snapshot_interval
		fushinban_sla_burn_rate_alert fushinban_sla_period fushinban_sla_target fushinban_sla_warning_margin fushinban_sla_window `
	display     = " notes notes_url action_url icon_image icon_image_alt "
	hostDisplay = " statusmap_image 2d_coords 3d_coords vrml_image "
	groupTexts  = " alias notes members "
	linked      = " notes_url action_url "
	notifying   = ` host_notifications_enabled service_notifications_enabled host_notification_period
		service_notification_period host_notification_options service_notification_options
		host_notification_commands service_notification_commands min_business_impact min_criticity `
	dependency = targets + `dependent_host_name dependent_hostgroup_name dependent_hostgroups inherits_parent
		execution_failure_criteria execution_failure_options notification_failure_criteria
		notification_failure_options dependency_period `
	escalating = ` first_notification last_notification first_notification_time last_notification_time
		notification_interval escalation_period escalation_options contacts contact_groups `
	satellite = ` address port realm spare passive modules manage_sub_realms data_timeout `
)

// knownDirectives are the directives that each type of object uses. The types left out hold
// directives of any name.
var knownDirectives = map[string]map[string]bool{
	"host": words(everyObject, checkable, display, hostDisplay,
		"host_name hostgroups address realm obsess_over_host service_overrides service_excludes service_includes"),
	"service": words(everyObject, targets, checkable, display,
		`service_description servicegroups service_groups is_volatile obsess_over_service duplicate_foreach
		default_value service_dependencies merge_host_contacts host_dependency_enabled`),
	"contact": words(everyObject, notifying,
		`contact_name alias email pager address1 address2 address3 address4 address5 address6 contactgroups
		contact_groups notificationways minimum_importance minimum_value`),
	"notificationway":   words(everyObject, notifying, "notificationway_name"),
	"contactgroup":      words(everyObject, groupTexts, "contactgroup_name contactgroup_members"),
	"hostgroup":         words(everyObject, groupTexts, linked, "hostgroup_name hostgroup_members realm contacts contact_groups"),
	"servicegroup":      words(everyObject, groupTexts, linked, "servicegroup_name servicegroup_members contacts contact_groups"),
	"command":           words(everyObject, "command_name command_line poller_tag timeout"),
	"realm":             words(everyObject, "realm_name realm_members default"),
	"hostdependency":    words(everyObject, dependency),
	"servicedependency": words(everyObject, dependency, "service_description dependent_service_description servicegroup_name servicegroups dependent_servicegroup_name dependent_servicegroups"),
	"escalation":        words(everyObject, escalating, "escalation_name"),
	"hostescalation":    words(everyObject, escalating, targets),
	"serviceescalation": words(everyObject, escalating, targets, "service_description servicegroup_name servicegroups"),
	"hostextinfo":       words(everyObject, "host_name hostgroup_name", display, hostDisplay),
	"serviceextinfo":    words(everyObject, "host_name hostgroup_name", display, "service_description"),
	"checkmodulation":   words(everyObject, "checkmodulation_name check_command check_period fushinban_check_interval fushinban_retry_interval fushinban_max_check_attempts"),
	"resultmodulation":  words(everyObject, "resultmodulation_name exit_codes_match exit_code_modulation modulation_period fushinban_exit_codes_translate fushinban_critical_is_warning"),
	"businessimpactmodulation": words(everyObject,
		"business_impact_modulation_name business_impact modulation_period"),
	"macromodulation": words(everyObject, "macromodulation_name modulation_period"),
	typeSNMPTrap:      words(everyObject, "snmptrap_name trap_oid host_name service_description state output variable variable_matches"),
	typeTrigger:       words(everyObject, "trigger_name condition action target value enabled"),
	typeSource:        words(everyObject, "source_name source_type address credentials_env credentials_file interval rules output_file realm enabled folder base_dn filter namespace community ports region project subscription insecure"),
	"arbiter":         words(everyObject, satellite, "arbiter_name"),
	"scheduler":       words(everyObject, satellite, "scheduler_name"),
	"poller":          words(everyObject, satellite, "poller_name poller_tags"),
	"reactionner":     words(everyObject, satellite, "reactionner_name reactionner_tags"),
	"broker":          words(everyObject, satellite, "broker_name"),
	"receiver":        words(everyObject, satellite, "receiver_name"),
}

const (
	pythonCode     = "code in Python cannot run here: write a fushinban_trigger object, and name it in fushinban_triggers"
	consoleUsers   = "the users of the web console are managed apart from contacts"
	ownMap         = "the web console draws its own maps"
	readForDisplay = "nothing here uses it"
	resultLost     = "a check whose result does not come is run again by itself"
	daemonLinks    = "the services of Fushinban connect to each other by themselves"
)

// inertDirectives are the directives of Nagios and Shinken that change nothing here, and why.
var inertDirectives = map[string]string{
	"failure_prediction_enabled":           "Nagios itself never used it",
	"failure_prediction_options":           "Nagios itself never used it",
	"parallelize_check":                    "checks always run in parallel",
	"icon_set":                             readForDisplay,
	"vrml_image":                           ownMap,
	"gd2_image":                            ownMap,
	"3d_coords":                            ownMap,
	"time_to_orphanage":                    resultLost,
	"trending_policies":                    "Shinken itself never used it",
	"custom_views":                         "the web console has the same view for all objects",
	"trigger":                              pythonCode,
	"trigger_name":                         pythonCode,
	"trigger_broker_raise_enabled":         pythonCode,
	"code_src":                             pythonCode,
	"aggregation":                          readForDisplay,
	"initial_output":                       "an object has no output before its first check",
	"priority":                             "checks run at their time, without any order",
	"explode_hostgroup":                    "each host of the group depends on the services of the same host",
	"is_admin":                             consoleUsers,
	"expert":                               consoleUsers,
	"password":                             consoleUsers,
	"module_type":                          "modules of Shinken cannot run here",
	"enable_environment_macros":            "it is set for all commands, in the main file",
	"higher_realms":                        "set realm_members in the realm above",
	"broker_complete_links":                daemonLinks,
	"timeout":                              daemonLinks,
	"check_interval":                       daemonLinks,
	"max_check_attempts":                   daemonLinks,
	"polling_interval":                     daemonLinks,
	"satellitemap":                         daemonLinks,
	"use_ssl":                              "the encryption is an option of each service",
	"hard_ssl_name_check":                  "the encryption is an option of each service",
	"use_timezone":                         "it is set for all, in the main file",
	"host_name":                            "it takes over by itself, whatever the machine it runs on",
	"weight":                               "Schedulers share hosts equally",
	"skip_initial_broks":                   daemonLinks,
	"accept_passive_unknown_check_results": "results of unknown objects are always refused",
	"broks_batch":                          daemonLinks,
	"harakiri_threshold":                   "limit the memory of the service in the system",
	"max_q_size":                           workersOption,
	"q_factor":                             workersOption,
	"results_batch":                        workersOption,
	"direct_routing":                       daemonLinks,
	"reactionner_tag":                      "set it on hosts and services",
	"retain_status_information":            "the state of contacts is always kept",
	"retain_nonstatus_information":         "the state of contacts is always kept",
	"obsess_over_service":                  "it belongs to services",
	"obsess_over_host":                     "it belongs to hosts",
}

type directiveUse struct{ objType, key string }

// directiveNote is what there is to say about a directive, once for all the objects that have it.
type directiveNote struct {
	severity string
	first    Directive
	count    int
	message  string
}

// checkDirectives reports the directives that change nothing, and those that have another name, on
// the definitions as written.
func checkDirectives(blocks []*RawBlock) []ValidationIssue {
	notes := make(map[directiveUse]*directiveNote)
	add := func(objType, severity string, d Directive, format string, args ...any) {
		use := directiveUse{objType, d.Key}
		if n := notes[use]; n != nil {
			n.count++
			return
		}
		notes[use] = &directiveNote{severity: severity, first: d, count: 1, message: fmt.Sprintf(format, args...)}
	}
	for _, blk := range blocks {
		known := knownDirectives[blk.Type]
		for key, d := range blk.Directives {
			key = strings.TrimPrefix(key, "+")
			if severity, message, found := formerNameIssue(blk.Type, key); found {
				add(blk.Type, severity, d, "%s", message)
				continue
			}
			switch {
			case known == nil, strings.HasPrefix(key, "_"):
			case !known[key]:
				if slices.ContainsFunc(satelliteDirectivesWithoutEffect, func(w directiveWithoutEffect) bool { return w.key == key }) {
					continue // see buildSatellite
				}
				if why := inertDirectives[key]; why != "" {
					if !isOff(d.Value) {
						add(blk.Type, "warning", d, "%s has no effect: %s", key, why)
					}
					continue
				}
				add(blk.Type, "warning", d, "unknown directive %q: it is ignored", key)
			case strings.TrimSpace(d.Value) == "":
				add(blk.Type, "warning", d, "%s has no value: it is ignored", key)
			}
		}
	}
	out := make([]ValidationIssue, 0, len(notes))
	for use, n := range notes {
		msg := n.message
		if n.count > 1 {
			msg += fmt.Sprintf(" (%d definitions have it)", n.count)
		}
		out = append(out, ValidationIssue{Severity: n.severity, Object: use.objType, File: n.first.File, Line: n.first.Line, Message: msg})
	}
	return out
}

// isOff reports whether a directive asks for nothing.
func isOff(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "0", "false", "no", "off", "null", "none":
		return true
	default:
		return false
	}
}

// usedGlobals are the directives of the main file that change something. The others are listed in
// quietGlobals and inertGlobals.
var usedGlobals = words(`accept_passive_host_checks accept_passive_service_checks additional_freshness_latency
	admin_email admin_pager allow_empty_hostgroup_assignment cached_host_check_horizon check_host_freshness
	check_service_freshness date_format enable_environment_macros enable_event_handlers enable_flap_detection
	enable_notifications escape_html_tags event_handler_timeout execute_host_checks execute_service_checks
	global_host_event_handler global_service_event_handler high_host_flap_threshold high_service_flap_threshold
	host_check_timeout host_down_disable_service_checks host_freshness_check_interval
	host_skip_check_dependency_status illegal_macro_output_chars illegal_object_name_chars interval_length
	keep_unknown_macros log_event_handlers log_external_commands log_host_retries log_initial_states
	log_long_plugin_output log_notifications log_passive_checks log_rotation_method log_service_retries
	low_host_flap_threshold low_service_flap_threshold max_check_result_file_age max_concurrent_checks
	no_event_handlers_during_downtimes notification_timeout obsess_over_hosts obsess_over_services ochp_command
	ocsp_command passive_host_checks_are_soft process_performance_data retained_host_attribute_mask
	retained_service_attribute_mask service_check_timeout service_check_timeout_state
	service_freshness_check_interval service_skip_check_dependency_status service_skip_check_host_down_status
	service_skip_check_parent_status soft_state_dependencies timeout_exit_status translate_passive_host_checks
	use_regexp_matching use_retained_program_state use_retained_scheduling_info use_timezone
	use_true_regexp_matching auto_reschedule_checks enable_predictive_host_dependency_checks
	enable_predictive_service_dependency_checks host_perfdata_command host_perfdata_file
	host_perfdata_file_mode host_perfdata_file_processing_command host_perfdata_file_processing_interval
	host_perfdata_file_template host_perfdata_process_empty_results service_perfdata_command
	service_perfdata_file service_perfdata_file_mode service_perfdata_file_processing_command
	service_perfdata_file_processing_interval service_perfdata_file_template
	service_perfdata_process_empty_results perfdata_timeout ocsp_timeout ochp_timeout
	use_large_installation_tweaks website_url freshness_check_interval log_current_states
	time_change_threshold retention_scheduling_horizon auto_rescheduling_interval auto_rescheduling_window
	cached_service_check_horizon retained_process_host_attribute_mask retained_process_service_attribute_mask
	retained_contact_host_attribute_mask retained_contact_service_attribute_mask use_syslog`)

// quietGlobals tell where Nagios and Shinken keep their files, how their processes work, or ask for
// what is always done here. No one misses them.
var quietGlobals = words(`log_file object_cache_file precached_object_file resource_file temp_file temp_path
	status_file status_update_interval state_retention_file retention_update_interval retain_state_information
	command_file command_check_interval check_external_commands external_command_buffer_slots lock_file
	log_archive_path check_result_path check_result_reaper_frequency max_check_result_reaper_time
	debug_file debug_level debug_verbosity max_debug_file_size p1_file enable_embedded_perl
	use_embedded_perl_implicitly daemon_dumps_core nagios_user nagios_group shinken_user shinken_group
	sleep_time service_inter_check_delay_method host_inter_check_delay_method service_interleave_factor
	max_service_check_spread max_host_check_spread
	free_child_process_memory child_processes_fork_twice
	check_for_updates bare_update_checks check_for_orphaned_services check_for_orphaned_hosts
	event_broker_options
	use_aggressive_host_checking use_agressive_host_checking service_reaper_frequency bare_update_check
	auth_file enable_failure_prediction prefix workdir config_base_dir modules_dir
	triggers_dir packs_dir share_dir use_local_log log_level local_log idontcareaboutsecurity daemon_enabled
	graceful_enabled aggressive_memory_management daemon_thread_pool_size cleaning_queues_interval
	disable_old_nagios_parameters_whining resource_macros_names http_backend use_ssl ca_cert server_cert
	server_key hard_ssl_name_check human_timestamp_log runners_timeout pack_distribution_file webui_lock_file
	webui_port webui_host use_multiprocesses_serializer query_socket
	check_workers loadctl_options cfg_file cfg_dir modified_attributes`)

const problemInfo = "the impacts of a problem are always computed"

// inertGlobals are the directives of the main file that ask for something not done here, and why.
var inertGlobals = map[string]string{ //nolint:gosec // names of settings, not credentials
	"conflict_policy":                            "two definitions of the same object are an error",
	"broker_module":                              "modules of Nagios and Shinken cannot run here",
	"flap_history":                               "flapping is judged on the last 21 checks",
	"max_plugins_output_length":                  "the Pollers have their own limit",
	"enable_problem_impacts_states_change":       problemInfo,
	"enable_problem_impacts_states_reprocessing": problemInfo,
	"strip_idname_fqdn":                          "it is about modules",
	"api_key":                                    "it is about a service of Shinken",
	"secret":                                     "it is about a service of Shinken",
	"http_proxy":                                 "it is about a service of Shinken",
	"statsd_host":                                "metrics are at /metrics, for Prometheus",
	"statsd_port":                                "metrics are at /metrics, for Prometheus",
	"statsd_prefix":                              "metrics are at /metrics, for Prometheus",
	"statsd_enabled":                             "metrics are at /metrics, for Prometheus",
	"statsd_interval":                            "metrics are at /metrics, for Prometheus",
	"statsd_types":                               "metrics are at /metrics, for Prometheus",
	"statsd_pattern":                             "metrics are at /metrics, for Prometheus",
}

// SupportedGlobalDirectives returns a copy of the main-file global directives
// actively used by Fushinban at runtime.
func SupportedGlobalDirectives() map[string]bool {
	return maps.Clone(usedGlobals)
}

// IsKnownNagiosGlobalDirective reports whether key is a recognized standard
// Nagios/Shinken main-configuration directive.
func IsKnownNagiosGlobalDirective(key string) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	return usedGlobals[lk] || quietGlobals[lk]
}

// checkGlobalDirectives reports the directives of the main file that change nothing.
func checkGlobalDirectives(settings map[string]string) []ValidationIssue {
	warn := func(format string, args ...any) ValidationIssue {
		return ValidationIssue{Severity: "warning", Object: "global", Message: fmt.Sprintf(format, args...)}
	}
	var out []ValidationIssue
	var unknown []string
	byReason := make(map[string][]string)
	for _, key := range slices.Sorted(maps.Keys(settings)) {
		why := inertGlobals[key]
		switch {
		case usedGlobals[key], quietGlobals[key], strings.HasPrefix(key, "$"):
		case why == "":
			unknown = append(unknown, key)
		case !isOff(settings[key]):
			byReason[why] = append(byReason[why], key)
		}
	}
	for _, why := range slices.SortedFunc(maps.Keys(byReason), func(a, b string) int { return cmp.Compare(byReason[a][0], byReason[b][0]) }) {
		verb := "has"
		if len(byReason[why]) > 1 {
			verb = "have"
		}
		out = append(out, warn("%s %s no effect: %s", strings.Join(byReason[why], ", "), verb, why))
	}
	if len(unknown) > 0 {
		out = append(out, warn("unknown directives of the main file, they are ignored: %s", strings.Join(unknown, ", ")))
	}
	return out
}
