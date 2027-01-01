// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"path/filepath"
	"strings"
)

// nagiosIntervalLength is what Nagios and Shinken take when interval_length is not set, where
// Fushinban takes one second.
const nagiosIntervalLength = 60

// assumedInterval says how to read "check_interval 5" when the files do not set interval_length.
type assumedInterval struct {
	length  int // 0 for one second
	warning string
}

// scaledDirectives are those a number without a unit multiplies by interval_length.
var scaledDirectives = []string{
	"check_interval", "normal_check_interval", "retry_interval", "retry_check_interval",
	"fushinban_check_interval", "fushinban_retry_interval",
	"notification_interval", "first_notification_delay",
}

// shinkenDaemonSettings are main-file settings that only the Python Shinken had.
var shinkenDaemonSettings = []string{
	"modules_dir", "triggers_dir", "pack_distribution_file", "shinken_user", "shinken_group",
	"daemon_thread_pool_size", "idontcareaboutsecurity",
}

// assumeInterval recognizes files written for Nagios or the Python Shinken, which count in
// minutes: taken for seconds, every check would run sixty times too often. Directives that
// only hint at them do not outweigh the built-in checks, the mark of Fushinban files.
func assumeInterval(rc *RawConfig, mainFile string) assumedInterval {
	if rc.IntervalLength > 0 || rc.GlobalSettings["interval_length"] != "" {
		return assumedInterval{}
	}
	legacy, hint, native, scaled := mainFile == "nagios.cfg", false, false, false
	for _, key := range shinkenDaemonSettings {
		if _, ok := rc.GlobalSettings[key]; ok {
			legacy = true
		}
	}
	for _, f := range rc.Files {
		if strings.Contains(strings.ToLower(filepath.Base(f)), "shinken-specific") {
			legacy = true
		}
	}
	for _, v := range rc.UserMacros {
		native = native || strings.HasPrefix(v, "builtin://")
	}
	for _, b := range rc.Blocks {
		_, renamed := CurrentType(b)
		if spec, ok := LookupObjectSpec(b.Type); ok && spec.LegacyOnly && !renamed {
			legacy = true
		}
		for _, key := range []string{"criticity", "normal_check_interval", "retry_check_interval"} {
			if _, ok := b.Directives[key]; ok {
				hint = true
			}
		}
		native = native || strings.Contains(getStr(b, "command_line"), "builtin://")
		for _, key := range scaledDirectives {
			scaled = scaled || isPositiveNumber(getStr(b, key))
		}
	}
	legacy = legacy || hint && !native
	switch {
	case legacy && scaled:
		return assumedInterval{nagiosIntervalLength, "interval_length is not set: these files come from Nagios or Shinken, so intervals without a unit are taken as minutes. Set interval_length=60 to confirm it, or interval_length=1 for seconds"}
	case legacy:
		return assumedInterval{length: nagiosIntervalLength}
	case scaled && !native:
		return assumedInterval{warning: "interval_length is not set: intervals without a unit are taken as seconds, where Nagios counts in minutes. Set interval_length=60 if they are minutes, or write the unit, as in 30s or 5m"}
	}
	return assumedInterval{}
}

// isPositiveNumber reports whether v is a number other than zero, without a unit.
func isPositiveNumber(v string) bool {
	return strings.Trim(v, "0123456789.") == "" && strings.Trim(v, "0.") != ""
}
