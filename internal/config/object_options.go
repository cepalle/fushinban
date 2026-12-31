// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"cmp"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

const defaultMaintenanceCheckInterval = 5 * time.Minute

// objectOptions reads the settings that hosts and services share. snapshotStates are the states in
// which a snapshot is taken when the definition names none.
func (b *objectBuilder) objectOptions(blk *RawBlock, snapshotStates []string, onErr func(msg string)) domain.ObjectOptions {
	out := domain.ObjectOptions{
		MaintenancePeriod:  getStr(blk, "maintenance_period"),
		EventHandlerPeriod: getStr(blk, "event_handler_period"),
	}
	rule := domain.BusinessRuleOptions{
		OutputTemplate:     getStr(blk, "business_rule_output_template"),
		SmartNotifications: getBool(blk, "business_rule_smart_notifications", false, onErr),
		DowntimeAsAck:      getBool(blk, "business_rule_downtime_as_ack", false, onErr),
	}
	if rule != (domain.BusinessRuleOptions{}) {
		out.BusinessRuleOptions = &rule
	}
	if getBool(blk, "maintenance_checks_enabled", false, onErr) {
		if command := getStr(blk, "maintenance_check_command"); command == "" {
			onErr("maintenance_checks_enabled needs a maintenance_check_command")
		} else {
			out.MaintenanceCheck = &domain.MaintenanceCheck{
				Command:       command,
				Period:        getStr(blk, "maintenance_check_period"),
				Interval:      cmp.Or(parseDurationDirAny(blk, []string{"maintenance_check_interval"}, 0, b.intervalUnit, onErr), defaultMaintenanceCheckInterval),
				RetryInterval: parseDurationDirAny(blk, []string{"maintenance_retry_interval"}, 0, b.intervalUnit, onErr),
			}
		}
	}
	command := getStr(blk, "snapshot_command")
	if getBool(blk, "snapshot_enabled", false, onErr) {
		if command == "" {
			onErr("snapshot_enabled needs a snapshot_command")
			return out
		}
		out.Snapshot = &domain.Snapshot{
			Command:  command,
			Period:   getStr(blk, "snapshot_period"),
			Criteria: defaultSlice(getList(blk, "snapshot_criteria"), snapshotStates),
			Interval: parseDurationDirAny(blk, []string{"snapshot_interval"}, 5*time.Minute, b.intervalUnit, onErr),
		}
	}
	return out
}

func processPerfData(blk *RawBlock, onErr func(msg string)) *bool {
	if v := getBoolPtr(blk, "process_perf_data", onErr); v != nil {
		return v
	}
	return getBoolPtr(blk, "process_performance_data", onErr)
}

// splitRuleCommand separates a business rule from a command: Shinken writes it
// "check_command bp_rule!expression".
func splitRuleCommand(command, rule string) (newCommand, newRule string) {
	if name, expr, ok := strings.Cut(command, "!"); ok && rule == "" && strings.EqualFold(strings.TrimSpace(name), "bp_rule") {
		return "", strings.TrimSpace(expr)
	}
	const keyword = "bp_rule "
	if command == "" && len(rule) > len(keyword) && strings.EqualFold(rule[:len(keyword)], keyword) {
		rule = strings.TrimSpace(rule[len(keyword):])
	}
	return command, rule
}

// applyCommandDefaults gives an object the poller_tag and the timeout of its command, unless it has
// its own.
func (b *objectBuilder) applyCommandDefaults(command string, pollerTag *string, noTimeout bool, timeout *time.Duration) {
	defaults, ok := b.commandDefaults[commandNameOf(command)]
	if !ok {
		return
	}
	if *pollerTag == "" {
		*pollerTag = defaults.pollerTag
	}
	if noTimeout && defaults.timeout > 0 {
		*timeout = defaults.timeout
	}
}
