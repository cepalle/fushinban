// SPDX-License-Identifier: AGPL-3.0-or-later

package extcmd

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestWave2_FlexibleAndTriggeredDowntimes(t *testing.T) {
	flex, err := ParseExternalCommand("[1700000020] SCHEDULE_HOST_DOWNTIME;db-01;1700000100;1700003700;0;42;1800;sre;Flex window", "pipe")
	if err != nil {
		t.Fatalf("expected flexible+triggered downtime accepted, got %v", err)
	}
	if flex.Fixed == nil || *flex.Fixed {
		t.Fatalf("expected Fixed=false, got %v", flex.Fixed)
	}
	if flex.Duration != 1800*time.Second || flex.TriggerID != "42" {
		t.Fatalf("unexpected duration/trigger: %+v", flex)
	}

	if _, err := ParseExternalCommand("[1700000020] SCHEDULE_HOST_DOWNTIME;db-01;1700000100;1700003700;0;0;0;sre;Zero dur", "pipe"); err == nil {
		t.Fatal("expected fixed=0 with duration=0 to fail")
	}
}

func TestWave2_AllNewCommandsParse(t *testing.T) {
	lines := []struct {
		line string
		kind domain.ExternalCommandKind
	}{
		// Global
		{"ENABLE_NOTIFICATIONS", domain.CmdEnableGlobalNotifications},
		{"DISABLE_NOTIFICATIONS", domain.CmdDisableGlobalNotifications},
		{"START_EXECUTING_SVC_CHECKS", domain.CmdStartExecutingSvcChecks},
		{"STOP_EXECUTING_SVC_CHECKS", domain.CmdStopExecutingSvcChecks},
		{"START_EXECUTING_HOST_CHECKS", domain.CmdStartExecutingHostChecks},
		{"STOP_EXECUTING_HOST_CHECKS", domain.CmdStopExecutingHostChecks},
		{"START_ACCEPTING_PASSIVE_SVC_CHECKS", domain.CmdStartAcceptingPassiveSvcChecks},
		{"STOP_ACCEPTING_PASSIVE_SVC_CHECKS", domain.CmdStopAcceptingPassiveSvcChecks},
		{"START_ACCEPTING_PASSIVE_HOST_CHECKS", domain.CmdStartAcceptingPassiveHostChecks},
		{"STOP_ACCEPTING_PASSIVE_HOST_CHECKS", domain.CmdStopAcceptingPassiveHostChecks},
		{"ENABLE_EVENT_HANDLERS", domain.CmdEnableGlobalEventHandlers},
		{"DISABLE_EVENT_HANDLERS", domain.CmdDisableGlobalEventHandlers},
		{"ENABLE_FLAP_DETECTION", domain.CmdEnableGlobalFlapDetection},
		{"DISABLE_FLAP_DETECTION", domain.CmdDisableGlobalFlapDetection},
		{"ENABLE_PERFORMANCE_DATA", domain.CmdEnablePerformanceData},
		{"DISABLE_PERFORMANCE_DATA", domain.CmdDisablePerformanceData},
		{"ENABLE_HOST_FRESHNESS_CHECKS", domain.CmdEnableHostFreshnessChecks},
		{"DISABLE_HOST_FRESHNESS_CHECKS", domain.CmdDisableHostFreshnessChecks},
		{"ENABLE_SERVICE_FRESHNESS_CHECKS", domain.CmdEnableServiceFreshnessChecks},
		{"DISABLE_SERVICE_FRESHNESS_CHECKS", domain.CmdDisableServiceFreshnessChecks},
		{"START_OBSESSING_OVER_SVC_CHECKS", domain.CmdStartObsessingSvcChecks},
		{"STOP_OBSESSING_OVER_SVC_CHECKS", domain.CmdStopObsessingSvcChecks},
		{"START_OBSESSING_OVER_HOST_CHECKS", domain.CmdStartObsessingHostChecks},
		{"STOP_OBSESSING_OVER_HOST_CHECKS", domain.CmdStopObsessingHostChecks},
		{"RESTART_PROGRAM", domain.CmdRestartProgram},
		{"SHUTDOWN_PROGRAM", domain.CmdShutdownProgram},
		// Groups
		{"ENABLE_HOSTGROUP_HOST_CHECKS;web", domain.CmdEnableHostgroupChecks},
		{"DISABLE_HOSTGROUP_HOST_CHECKS;web", domain.CmdDisableHostgroupChecks},
		{"ENABLE_HOSTGROUP_SVC_CHECKS;web", domain.CmdEnableHostgroupChecks},
		{"DISABLE_HOSTGROUP_SVC_CHECKS;web", domain.CmdDisableHostgroupChecks},
		{"ENABLE_HOSTGROUP_HOST_NOTIFICATIONS;web", domain.CmdEnableHostgroupNotifications},
		{"DISABLE_HOSTGROUP_HOST_NOTIFICATIONS;web", domain.CmdDisableHostgroupNotifications},
		{"ENABLE_HOSTGROUP_SVC_NOTIFICATIONS;web", domain.CmdEnableHostgroupNotifications},
		{"DISABLE_HOSTGROUP_SVC_NOTIFICATIONS;web", domain.CmdDisableHostgroupNotifications},
		{"SCHEDULE_HOSTGROUP_HOST_CHECKS;web;1700000100", domain.CmdScheduleHostgroupChecks},
		{"SCHEDULE_HOSTGROUP_SVC_CHECKS;web;1700000100", domain.CmdScheduleHostgroupChecks},
		{"ENABLE_SERVICEGROUP_SVC_CHECKS;http", domain.CmdEnableServicegroupChecks},
		{"DISABLE_SERVICEGROUP_SVC_CHECKS;http", domain.CmdDisableServicegroupChecks},
		{"ENABLE_SERVICEGROUP_SVC_NOTIFICATIONS;http", domain.CmdEnableServicegroupNotifications},
		{"DISABLE_SERVICEGROUP_SVC_NOTIFICATIONS;http", domain.CmdDisableServicegroupNotifications},
		{"SCHEDULE_SERVICEGROUP_SVC_CHECKS;http;1700000100", domain.CmdScheduleServicegroupChecks},
		{"SCHEDULE_SERVICEGROUP_SVC_DOWNTIME;http;1700000100;1700003700;1;0;0;alice;maint", domain.CmdScheduleServicegroupDowntime},
		// Extended downtimes
		{"SCHEDULE_AND_PROPAGATE_HOST_DOWNTIME;gw-01;1700000100;1700003700;1;0;0;alice;maint", domain.CmdScheduleAndPropagateHostDowntime},
		{"SCHEDULE_AND_PROPAGATE_TRIGGERED_HOST_DOWNTIME;gw-01;1700000100;1700003700;0;0;600;alice;trig", domain.CmdScheduleAndPropagateHostDowntime},
		{"DEL_DOWNTIME_BY_HOST_NAME;web-01;HTTP;1700000100;maint", domain.CmdDelDowntimeByHostName},
		{"DEL_DOWNTIME_BY_HOSTGROUP_NAME;web;web-01;HTTP;1700000100;maint", domain.CmdDelDowntimeByHostgroupName},
		{"DEL_DOWNTIME_BY_START_TIME_COMMENT;1700000100;maint", domain.CmdDelDowntimeByStartTimeComment},
		// Adaptive
		{"CHANGE_RETRY_HOST_CHECK_INTERVAL;web-01;2", domain.CmdChangeRetryCheckInterval},
		{"CHANGE_RETRY_SVC_CHECK_INTERVAL;web-01;HTTP;3", domain.CmdChangeRetryCheckInterval},
		{"CHANGE_MAX_HOST_CHECK_ATTEMPTS;web-01;5", domain.CmdChangeMaxCheckAttempts},
		{"CHANGE_MAX_SVC_CHECK_ATTEMPTS;web-01;HTTP;4", domain.CmdChangeMaxCheckAttempts},
		{"CHANGE_CUSTOM_HOST_VAR;web-01;_TIER;gold", domain.CmdChangeCustomVar},
		{"CHANGE_CUSTOM_SVC_VAR;web-01;HTTP;_ENV;prod", domain.CmdChangeCustomVar},
		{"CHANGE_HOST_EVENT_HANDLER;web-01;restart_host", domain.CmdChangeEventHandler},
		{"CHANGE_SVC_EVENT_HANDLER;web-01;HTTP;restart_nginx", domain.CmdChangeEventHandler},
		{"CHANGE_GLOBAL_HOST_EVENT_HANDLER;global_host_eh", domain.CmdChangeGlobalEventHandler},
		{"CHANGE_GLOBAL_SVC_EVENT_HANDLER;global_svc_eh", domain.CmdChangeGlobalEventHandler},
		{"DELAY_HOST_NOTIFICATION;web-01;1700003700", domain.CmdDelayNotification},
		{"DELAY_SVC_NOTIFICATION;web-01;HTTP;1700003700", domain.CmdDelayNotification},
		{"SET_HOST_NOTIFICATION_NUMBER;web-01;3", domain.CmdSetNotificationNumber},
		{"SET_SVC_NOTIFICATION_NUMBER;web-01;HTTP;2", domain.CmdSetNotificationNumber},
	}

	for _, tc := range lines {
		cmd, err := ParseExternalCommand(tc.line, "pipe")
		if err != nil {
			t.Errorf("ParseExternalCommand(%q) failed: %v", tc.line, err)
			continue
		}
		if cmd.Kind != tc.kind {
			t.Errorf("ParseExternalCommand(%q): kind=%q, want %q", tc.line, cmd.Kind, tc.kind)
		}
	}
}
