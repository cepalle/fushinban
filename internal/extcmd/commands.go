// SPDX-License-Identifier: AGPL-3.0-or-later

package extcmd

import (
	"slices"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
)

// commands holds every supported command. This table is the only place that knows the classic
// names: past it, a command is a verb, a scope and arguments.
var commands = buildCommands()

// refused lists the commands that exist in Nagios and are not carried out here, with the reason
// given to whoever sends them. Accepting them silently would be worse.
var refused = map[string]string{
	"RESTART_PROGRAM":                      "restart the daemons with the service manager",
	"RESTART_PROCESS":                      "restart the daemons with the service manager",
	"SHUTDOWN_PROGRAM":                     "stop the daemons with the service manager",
	"SHUTDOWN_PROCESS":                     "stop the daemons with the service manager",
	"READ_STATE_INFORMATION":               "the state lives in the Broker store, there is no retention file to read again",
	"CHANGE_HOST_EVENT_HANDLER_TIMEPERIOD": "event handlers have no time period",
	"CHANGE_SVC_EVENT_HANDLER_TIMEPERIOD":  "event handlers have no time period",
}

// toggle is a pair of verbs switching something on and off.
type toggle struct{ on, off domain.ExternalCommandKind }

var (
	checks        = toggle{domain.CmdEnableChecks, domain.CmdDisableChecks}
	notifications = toggle{domain.CmdEnableNotifications, domain.CmdDisableNotifications}
	passiveChecks = toggle{domain.CmdEnablePassiveChecks, domain.CmdDisablePassiveChecks}
	eventHandler  = toggle{domain.CmdEnableEventHandler, domain.CmdDisableEventHandler}
	flapDetection = toggle{domain.CmdEnableFlapDetection, domain.CmdDisableFlapDetection}
	perfData      = toggle{domain.CmdEnablePerformanceData, domain.CmdDisablePerformanceData}
	freshness     = toggle{domain.CmdEnableFreshnessChecks, domain.CmdDisableFreshnessChecks}
	obsessing     = toggle{domain.CmdStartObsessing, domain.CmdStopObsessing}
)

const (
	host    = domain.ObjectHost
	service = domain.ObjectService
	both    = domain.ObjectType("")
)

func buildCommands() map[string]*spec {
	table := make(map[string]*spec, 192)
	add := func(name string, cmd domain.ExternalCommand, args ...arg) *spec {
		if _, dup := table[name]; dup {
			panic("extcmd: " + name + " is described twice")
		}
		s := &spec{cmd: cmd, args: args}
		table[name] = s
		return s
	}
	// on describes a command acting on the objects of a scope.
	on := func(kind domain.ExternalCommandKind, scope domain.CommandScope, object domain.ObjectType) domain.ExternalCommand {
		return domain.ExternalCommand{Kind: kind, Scope: scope, ObjectType: object}
	}
	// change describes a command setting an attribute.
	change := func(attr domain.Attribute, scope domain.CommandScope, object domain.ObjectType) domain.ExternalCommand {
		cmd := on(domain.CmdChangeAttribute, scope, object)
		cmd.Attribute = attr
		return cmd
	}

	// Each command naming a host exists for services too, with the service as second argument.
	hostAndService := func(hostName, svcName string, cmd domain.ExternalCommand, args ...arg) {
		cmd.ObjectType = host
		add(hostName, cmd, slices.Concat([]arg{hostArg}, args)...)
		cmd.ObjectType = service
		add(svcName, cmd, slices.Concat([]arg{hostArg, serviceArg}, args)...)
	}
	plain := func(kind domain.ExternalCommandKind) domain.ExternalCommand {
		return domain.ExternalCommand{Kind: kind}
	}

	// Checks.
	hostAndService("SCHEDULE_HOST_CHECK", "SCHEDULE_SVC_CHECK", plain(domain.CmdScheduleCheck), checkTimeArg)
	hostAndService("SCHEDULE_FORCED_HOST_CHECK", "SCHEDULE_FORCED_SVC_CHECK", plain(domain.CmdForceCheck), checkTimeArg)
	add("SCHEDULE_HOST_SVC_CHECKS", on(domain.CmdScheduleHostSvcChecks, "", host), hostArg, checkTimeArg)
	forced := on(domain.CmdScheduleHostSvcChecks, "", host)
	forced.Forced = true
	add("SCHEDULE_FORCED_HOST_SVC_CHECKS", forced, hostArg, checkTimeArg)
	add("SCHEDULE_HOSTGROUP_HOST_CHECKS", on(domain.CmdScheduleCheck, domain.ScopeHostgroup, host), hostgroupArg, checkTimeArg)
	add("SCHEDULE_HOSTGROUP_SVC_CHECKS", on(domain.CmdScheduleCheck, domain.ScopeHostgroup, service), hostgroupArg, checkTimeArg)
	add("SCHEDULE_SERVICEGROUP_SVC_CHECKS", on(domain.CmdScheduleCheck, domain.ScopeServicegroup, service), servicegroupArg, checkTimeArg)
	add("PROCESS_HOST_CHECK_RESULT", on(domain.CmdPassiveCheckResult, "", host), hostArg, hostStatusArg, pluginOutputArg)
	add("PROCESS_SERVICE_CHECK_RESULT", on(domain.CmdPassiveCheckResult, "", service),
		hostArg, serviceArg, serviceStatusArg, pluginOutputArg)

	// Acknowledgements.
	hostAndService("ACKNOWLEDGE_HOST_PROBLEM", "ACKNOWLEDGE_SVC_PROBLEM", plain(domain.CmdAcknowledge),
		stickyArg, notifyArg, persistentArg, authorArg, commentArg)
	hostAndService("ACKNOWLEDGE_HOST_PROBLEM_EXPIRE", "ACKNOWLEDGE_SVC_PROBLEM_EXPIRE", plain(domain.CmdAcknowledge),
		stickyArg, notifyArg, persistentArg, expiresArg, authorArg, commentArg)
	hostAndService("REMOVE_HOST_ACKNOWLEDGEMENT", "REMOVE_SVC_ACKNOWLEDGEMENT", plain(domain.CmdRemoveAck))

	// Comments.
	hostAndService("ADD_HOST_COMMENT", "ADD_SVC_COMMENT", plain(domain.CmdAddComment), persistentArg, authorArg, saidCommentArg)
	hostAndService("DEL_ALL_HOST_COMMENTS", "DEL_ALL_SVC_COMMENTS", plain(domain.CmdDeleteAllComments))
	id := func(name string) arg {
		return target(name, func(c *domain.ExternalCommand) *string { return &c.TargetID })
	}
	add("DEL_HOST_COMMENT", on(domain.CmdDeleteComment, "", host), id("comment_id"))
	add("DEL_SVC_COMMENT", on(domain.CmdDeleteComment, "", service), id("comment_id"))

	// Downtimes.
	window := []arg{startArg, endArg, fixedArg, triggerArg, durationArg, authorArg, commentArg}
	downtime := func(name string, cmd domain.ExternalCommand, targets ...arg) {
		add(name, cmd, slices.Concat(targets, window)...).check = checkDowntime
	}
	downtime("SCHEDULE_HOST_DOWNTIME", on(domain.CmdScheduleDowntime, "", host), hostArg)
	downtime("SCHEDULE_SVC_DOWNTIME", on(domain.CmdScheduleDowntime, "", service), hostArg, serviceArg)
	downtime("SCHEDULE_HOST_SVC_DOWNTIME", on(domain.CmdScheduleHostSvcDowntime, "", host), hostArg)
	downtime("SCHEDULE_HOSTGROUP_HOST_DOWNTIME", on(domain.CmdScheduleHostgroupDowntime, "", host), hostgroupArg)
	groupServices := on(domain.CmdScheduleHostgroupDowntime, "", service)
	groupServices.IncludeServices = true
	downtime("SCHEDULE_HOSTGROUP_SVC_DOWNTIME", groupServices, hostgroupArg)
	downtime("SCHEDULE_SERVICEGROUP_HOST_DOWNTIME", on(domain.CmdScheduleDowntime, domain.ScopeServicegroup, host), servicegroupArg)
	downtime("SCHEDULE_SERVICEGROUP_SVC_DOWNTIME", on(domain.CmdScheduleDowntime, domain.ScopeServicegroup, service), servicegroupArg)
	tree := on(domain.CmdScheduleDowntime, domain.ScopeHostTree, host)
	downtime("SCHEDULE_AND_PROPAGATE_HOST_DOWNTIME", tree, hostArg)
	tree.Triggered = true
	downtime("SCHEDULE_AND_PROPAGATE_TRIGGERED_HOST_DOWNTIME", tree, hostArg)
	add("DEL_HOST_DOWNTIME", on(domain.CmdCancelDowntime, "", host), id("downtime_id"))
	add("DEL_SVC_DOWNTIME", on(domain.CmdCancelDowntime, "", service), id("downtime_id"))
	add("DEL_DOWNTIME_BY_HOST_NAME", on(domain.CmdCancelDowntimes, domain.ScopeHost, both),
		hostArg, optional(serviceArg), startOrNothingArg, optional(commentArg))
	add("DEL_DOWNTIME_BY_HOSTGROUP_NAME", on(domain.CmdCancelDowntimes, domain.ScopeHostgroup, both),
		hostgroupArg, optional(hostArg), optional(serviceArg), startOrNothingArg, optional(commentArg))
	add("DEL_DOWNTIME_BY_START_TIME_COMMENT", on(domain.CmdCancelDowntimes, domain.ScopeProgram, both),
		startOrNothingArg, optional(commentArg)).check = checkDowntimeFilter
	contact := on(domain.CmdScheduleContactDowntime, "", both)
	add("SCHEDULE_CONTACT_DOWNTIME", contact, contactArg, startArg, endArg, optional(authorArg), optional(commentArg)).
		prepare = dropHostDowntimeArgs
	table["SCHEDULE_CONTACT_DOWNTIME"].check = checkDowntime
	add("DEL_CONTACT_DOWNTIME", on(domain.CmdCancelContactDowntime, "", both), id("downtime_id"))

	// Notifications.
	hostAndService("SEND_CUSTOM_HOST_NOTIFICATION", "SEND_CUSTOM_SVC_NOTIFICATION", plain(domain.CmdSendCustomNotification),
		notificationOptionsArg, authorArg, saidCommentArg)
	hostAndService("DELAY_HOST_NOTIFICATION", "DELAY_SVC_NOTIFICATION", plain(domain.CmdDelayNotification), delayArg)
	hostAndService("SET_HOST_NOTIFICATION_NUMBER", "SET_SVC_NOTIFICATION_NUMBER", plain(domain.CmdSetNotificationNumber), notifNumberArg)
	hostAndService("CLEAR_HOST_FLAPPING_STATE", "CLEAR_SVC_FLAPPING_STATE", plain(domain.CmdClearFlapping))

	// Switches: the verb goes in front of the name.
	switches := func(onVerb, offVerb, name string, t toggle, cmd domain.ExternalCommand, args ...arg) {
		cmd.Kind = t.on
		add(onVerb+name, cmd, args...)
		cmd.Kind = t.off
		add(offVerb+name, cmd, args...)
	}
	enable := func(name string, t toggle, scope domain.CommandScope, object domain.ObjectType, args ...arg) {
		switches("ENABLE_", "DISABLE_", name, t, on("", scope, object), args...)
	}
	start := func(name string, t toggle, scope domain.CommandScope, object domain.ObjectType, args ...arg) {
		switches("START_", "STOP_", name, t, on("", scope, object), args...)
	}
	enable("HOST_CHECK", checks, "", host, hostArg)
	enable("SVC_CHECK", checks, "", service, hostArg, serviceArg)
	enable("HOST_NOTIFICATIONS", notifications, "", host, hostArg)
	enable("SVC_NOTIFICATIONS", notifications, "", service, hostArg, serviceArg)
	enable("PASSIVE_HOST_CHECKS", passiveChecks, "", host, hostArg)
	enable("PASSIVE_SVC_CHECKS", passiveChecks, "", service, hostArg, serviceArg)
	enable("HOST_EVENT_HANDLER", eventHandler, "", host, hostArg)
	enable("SVC_EVENT_HANDLER", eventHandler, "", service, hostArg, serviceArg)
	enable("HOST_FLAP_DETECTION", flapDetection, "", host, hostArg)
	enable("SVC_FLAP_DETECTION", flapDetection, "", service, hostArg, serviceArg)
	start("OBSESSING_OVER_HOST", obsessing, "", host, hostArg)
	start("OBSESSING_OVER_SVC", obsessing, "", service, hostArg, serviceArg)

	hostServices := on("", "", host)
	hostServices.IncludeServices = true
	switches("ENABLE_", "DISABLE_", "HOST_SVC_CHECKS", checks, hostServices, hostArg)
	switches("ENABLE_", "DISABLE_", "HOST_SVC_NOTIFICATIONS", notifications, hostServices, hostArg)
	enable("HOST_AND_CHILD_NOTIFICATIONS", notifications, domain.ScopeHostTree, host, hostArg)
	enable("ALL_NOTIFICATIONS_BEYOND_HOST", notifications, domain.ScopeHostChildren, both, hostArg)

	for _, group := range []struct {
		prefix string
		scope  domain.CommandScope
		arg    arg
	}{
		{"HOSTGROUP_", domain.ScopeHostgroup, hostgroupArg},
		{"SERVICEGROUP_", domain.ScopeServicegroup, servicegroupArg},
	} {
		enable(group.prefix+"HOST_CHECKS", checks, group.scope, host, group.arg)
		enable(group.prefix+"SVC_CHECKS", checks, group.scope, service, group.arg)
		enable(group.prefix+"HOST_NOTIFICATIONS", notifications, group.scope, host, group.arg)
		enable(group.prefix+"SVC_NOTIFICATIONS", notifications, group.scope, service, group.arg)
		enable(group.prefix+"PASSIVE_HOST_CHECKS", passiveChecks, group.scope, host, group.arg)
		enable(group.prefix+"PASSIVE_SVC_CHECKS", passiveChecks, group.scope, service, group.arg)
	}
	enable("CONTACT_HOST_NOTIFICATIONS", notifications, domain.ScopeContact, host, contactArg)
	enable("CONTACT_SVC_NOTIFICATIONS", notifications, domain.ScopeContact, service, contactArg)
	enable("CONTACTGROUP_HOST_NOTIFICATIONS", notifications, domain.ScopeContactgroup, host, contactgroupArg)
	enable("CONTACTGROUP_SVC_NOTIFICATIONS", notifications, domain.ScopeContactgroup, service, contactgroupArg)

	enable("NOTIFICATIONS", notifications, domain.ScopeProgram, both)
	enable("EVENT_HANDLERS", eventHandler, domain.ScopeProgram, both)
	enable("FLAP_DETECTION", flapDetection, domain.ScopeProgram, both)
	enable("PERFORMANCE_DATA", perfData, domain.ScopeProgram, both)
	enable("HOST_FRESHNESS_CHECKS", freshness, domain.ScopeProgram, host)
	enable("SERVICE_FRESHNESS_CHECKS", freshness, domain.ScopeProgram, service)
	start("EXECUTING_HOST_CHECKS", checks, domain.ScopeProgram, host)
	start("EXECUTING_SVC_CHECKS", checks, domain.ScopeProgram, service)
	start("ACCEPTING_PASSIVE_HOST_CHECKS", passiveChecks, domain.ScopeProgram, host)
	start("ACCEPTING_PASSIVE_SVC_CHECKS", passiveChecks, domain.ScopeProgram, service)
	start("OBSESSING_OVER_HOST_CHECKS", obsessing, domain.ScopeProgram, host)
	start("OBSESSING_OVER_SVC_CHECKS", obsessing, domain.ScopeProgram, service)

	// Settings.
	hostAndService("CHANGE_NORMAL_HOST_CHECK_INTERVAL", "CHANGE_NORMAL_SVC_CHECK_INTERVAL", plain(domain.CmdChangeCheckInterval), intervalArg)
	for _, setting := range []struct {
		hostName, svcName string
		attr              domain.Attribute
		arg               arg
	}{
		{"CHANGE_RETRY_HOST_CHECK_INTERVAL", "CHANGE_RETRY_SVC_CHECK_INTERVAL", domain.AttrRetryInterval, intervalArg},
		{"CHANGE_MAX_HOST_CHECK_ATTEMPTS", "CHANGE_MAX_SVC_CHECK_ATTEMPTS", domain.AttrMaxCheckAttempts, attemptsArg},
		{"CHANGE_HOST_EVENT_HANDLER", "CHANGE_SVC_EVENT_HANDLER", domain.AttrEventHandler, eventHandlerArg},
		{"CHANGE_HOST_CHECK_COMMAND", "CHANGE_SVC_CHECK_COMMAND", domain.AttrCheckCommand, checkCommandArg},
		{"CHANGE_HOST_CHECK_TIMEPERIOD", "CHANGE_SVC_CHECK_TIMEPERIOD", domain.AttrCheckPeriod, checkPeriodArg},
		{"CHANGE_HOST_NOTIFICATION_TIMEPERIOD", "CHANGE_SVC_NOTIFICATION_TIMEPERIOD", domain.AttrNotificationPeriod, notifPeriodArg},
		{"CHANGE_HOST_NOTIFICATION_OPTIONS", "CHANGE_SVC_NOTIFICATION_OPTIONS", domain.AttrNotificationOptions, optionListArg},
	} {
		hostAndService(setting.hostName, setting.svcName, change(setting.attr, "", ""), setting.arg)
	}
	hostAndService("CHANGE_CUSTOM_HOST_VAR", "CHANGE_CUSTOM_SVC_VAR", plain(domain.CmdChangeAttribute), varNameArg, varValueArg)
	hostAndService("CHANGE_HOST_MODATTR", "CHANGE_SVC_MODATTR", plain(domain.CmdChangeModifiedAttributes), modAttrArg)
	add("CHANGE_GLOBAL_HOST_EVENT_HANDLER", change(domain.AttrGlobalHostEventHandler, domain.ScopeProgram, both), eventHandlerArg)
	add("CHANGE_GLOBAL_SVC_EVENT_HANDLER", change(domain.AttrGlobalServiceEventHandler, domain.ScopeProgram, both), eventHandlerArg)
	add("CHANGE_CONTACT_HOST_NOTIFICATION_TIMEPERIOD",
		change(domain.AttrHostNotificationPeriod, domain.ScopeContact, both), contactArg, notifPeriodArg)
	add("CHANGE_CONTACT_SVC_NOTIFICATION_TIMEPERIOD",
		change(domain.AttrServiceNotificationPeriod, domain.ScopeContact, both), contactArg, notifPeriodArg)
	add("CHANGE_CUSTOM_CONTACT_VAR", on(domain.CmdChangeAttribute, domain.ScopeContact, both), contactArg, varNameArg, varValueArg)
	add("CHANGE_CONTACT_MODATTR", on(domain.CmdChangeModifiedAttributes, domain.ScopeContact, both), contactArg, modAttrArg)
	add("CHANGE_CONTACT_MODHATTR", on(domain.CmdChangeModifiedAttributes, domain.ScopeContact, host), contactArg, modAttrArg)
	add("CHANGE_CONTACT_MODSATTR", on(domain.CmdChangeModifiedAttributes, domain.ScopeContact, service), contactArg, modAttrArg)

	// Housekeeping.
	add("PROCESS_FILE", plain(domain.CmdProcessFile), fileArg, deleteArg)
	add("SAVE_STATE_INFORMATION", on(domain.CmdSaveStateInformation, domain.ScopeProgram, both))
	return table
}

// dropHostDowntimeArgs lets SCHEDULE_CONTACT_DOWNTIME take the arguments of a host downtime,
// whose fixed, trigger and duration mean nothing for a contact: both forms are found in the field.
func dropHostDowntimeArgs(args []string) []string {
	const first, last, atLeast = 3, 6, 8
	if len(args) < atLeast {
		return args
	}
	var ignored domain.ExternalCommand
	for i, a := range []arg{fixedArg, triggerArg, durationArg} {
		if a.set(&ignored, strings.TrimSpace(args[first+i])) != nil {
			return args
		}
	}
	return slices.Concat(args[:first], args[last:])
}
