// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"fmt"
	"maps"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/config"
)

var legacyNoopDirectives = map[string]bool{
	"failure_prediction_enabled":     true,
	"parallelize_check":              true,
	"can_submit_commands":            true,
	"is_admin":                       true,
	"password":                       true,
	"icon_set":                       true,
	"max_plugins_output_length":      true,
	"use_ssl":                        true,
	"hard_ssl_name_check":            true,
	"check_interval_in_seconds":      true,
	"status_update_interval":         true,
	"high_flap_threshold_percentage": true,
}

func renderNormalizedBlock(
	b *config.RawBlock,
	intervalScale int,
	opts MigrateOptions,
	report *MigrationReport,
	needExternalNote *bool,
) string {
	objLabel := blockLabel(b)

	type kv struct {
		key string
		val string
	}
	var entries []kv
	seen := make(map[string]int)

	setEntry := func(k, v string) {
		if idx, ok := seen[k]; ok {
			entries[idx].val = v
			return
		}
		seen[k] = len(entries)
		entries = append(entries, kv{key: k, val: v})
	}
	mergeListEntry := func(k, v string) {
		idx, ok := seen[k]
		if !ok {
			seen[k] = len(entries)
			entries = append(entries, kv{key: k, val: v})
			return
		}
		cur := strings.TrimSpace(entries[idx].val)
		nv := strings.TrimSpace(v)
		if nv == "" {
			return
		}
		if cur == "" || strings.EqualFold(cur, "null") || strings.EqualFold(nv, "null") {
			entries[idx].val = nv
			return
		}
		keepPlus := strings.HasPrefix(cur, "+")
		cur = strings.TrimSpace(strings.TrimPrefix(cur, "+"))
		nv = strings.TrimSpace(strings.TrimPrefix(nv, "+"))
		seenItem := make(map[string]bool)
		var combined []string
		for _, rawList := range []string{cur, nv} {
			for part := range strings.SplitSeq(rawList, ",") {
				item := strings.TrimSpace(part)
				if item != "" && !seenItem[item] {
					seenItem[item] = true
					combined = append(combined, item)
				}
			}
		}
		joined := strings.Join(combined, ",")
		if keepPlus && joined != "" {
			joined = "+" + joined
		}
		entries[idx].val = joined
	}

	orderedDirs := b.Ordered
	if len(orderedDirs) == 0 && len(b.Directives) > 0 {
		orderedDirs = make([]config.Directive, 0, len(b.Directives))
		for _, d := range b.Directives {
			orderedDirs = append(orderedDirs, d)
		}
		sort.Slice(orderedDirs, func(i, j int) bool {
			if orderedDirs[i].Line != orderedDirs[j].Line {
				return orderedDirs[i].Line < orderedDirs[j].Line
			}
			return orderedDirs[i].Key < orderedDirs[j].Key
		})
	}

	for _, d := range orderedDirs {
		k := d.Key
		lk := strings.ToLower(k)
		v := strings.TrimSpace(d.Value)

		if b.Type == "command" && lk == "command_line" {
			if opts.ConvertPlugins {
				newCmd, item, warn := convertLegacyCommandLine(objLabel, v)
				if item != nil {
					report.Conversions = append(report.Conversions, *item)
				}
				if warn != nil {
					report.Warnings = append(report.Warnings, *warn)
					if warn.Category == "plugin" && strings.Contains(warn.Message, "--allow-external-plugins") {
						*needExternalNote = true
					}
				}
				v = newCmd
			} else if !strings.HasPrefix(strings.ToLower(v), "builtin://") {
				*needExternalNote = true
				if warn := warnPreservedExternalArgBundle(objLabel, v); warn != nil {
					report.Warnings = append(report.Warnings, *warn)
				}
			}
			setEntry("command_line", v)
			continue
		}

		if (b.Type == "host" || b.Type == "service") && lk == "trigger_name" {
			report.Warnings = append(report.Warnings, MigrationItem{
				Severity: "warning",
				Category: "trigger",
				Object:   objLabel,
				Before:   fmt.Sprintf("trigger_name %s", v),
				After:    fmt.Sprintf("triggers %s (define a declarative `define trigger` block)", v),
				Message:  fmt.Sprintf("Legacy Python trigger_name %q requires a declarative `define trigger { condition ...; action ... }` block in Shinken-Go.", v),
			})
			continue
		}

		if (b.Type == "host" || b.Type == "service") && lk == "check_command" && strings.HasPrefix(strings.ToLower(v), "bp_rule!") {
			expr := strings.TrimSpace(v[len("bp_rule!"):])
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "converted",
				Category: "bp_rule",
				Object:   objLabel,
				Before:   "check_command " + v,
				After:    "bp_rule " + expr,
				Message:  "Converted legacy Shinken `check_command bp_rule!...` into canonical `bp_rule` directive.",
			})
			setEntry("bp_rule", expr)
			continue
		}

		switch lk {
		case "normal_check_interval":
			nv := scaleIntervalValue(v, intervalScale)
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "converted", Category: "directive", Object: objLabel,
				Before: "normal_check_interval " + v, After: "check_interval " + nv,
				Message: "Renamed legacy Nagios `normal_check_interval` to `check_interval`.",
			})
			setEntry("check_interval", nv)
			continue
		case "retry_check_interval":
			nv := scaleIntervalValue(v, intervalScale)
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "converted", Category: "directive", Object: objLabel,
				Before: "retry_check_interval " + v, After: "retry_interval " + nv,
				Message: "Renamed legacy Nagios `retry_check_interval` to `retry_interval`.",
			})
			setEntry("retry_interval", nv)
			continue
		case "criticity":
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "converted", Category: "directive", Object: objLabel,
				Before: "criticity " + v, After: "business_impact " + v,
				Message: "Renamed legacy Shinken `criticity` to `business_impact`.",
			})
			setEntry("business_impact", v)
			continue
		case "criticity_modulations":
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "converted", Category: "directive", Object: objLabel,
				Before: "criticity_modulations " + v, After: "business_impact_modulations " + v,
				Message: "Renamed legacy Shinken `criticity_modulations` to `business_impact_modulations`.",
			})
			setEntry("business_impact_modulations", v)
			continue
		case "hourly_value":
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "converted", Category: "directive", Object: objLabel,
				Before: "hourly_value " + v, After: "importance " + v,
				Message: "Renamed deprecated Nagios 4 `hourly_value` to `importance`.",
			})
			setEntry("importance", v)
			continue
		case "minimum_value":
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "converted", Category: "directive", Object: objLabel,
				Before: "minimum_value " + v, After: "minimum_importance " + v,
				Message: "Renamed deprecated Nagios 4 `minimum_value` to `minimum_importance`.",
			})
			setEntry("minimum_importance", v)
			continue
		case "stalk_on":
			report.Conversions = append(report.Conversions, MigrationItem{
				Severity: "converted", Category: "directive", Object: objLabel,
				Before: "stalk_on " + v, After: "stalking_options " + v,
				Message: "Normalized Nagios 4.4 `stalk_on` alias to `stalking_options` (preserving uppercase `N` casing).",
			})
			mergeListEntry("stalking_options", v)
			continue
		case "stalking_options":
			mergeListEntry("stalking_options", v)
			continue
		case "check_interval", "retry_interval", "notification_interval", "first_notification_delay",
			"snapshot_interval", "maintenance_check_interval", "maintenance_retry_interval", "first_notification_time", "last_notification_time":
			nv := scaleIntervalValue(v, intervalScale)
			setEntry(lk, nv)
			continue
		case "hostgroup_name":
			if b.Type == "host" {
				mergeListEntry("hostgroups", v)
				continue
			}
		case "hostgroups":
			if b.Type == "host" {
				mergeListEntry("hostgroups", v)
				continue
			}
			if b.Type == "service" || b.Type == "hostdependency" || b.Type == "servicedependency" || b.Type == "hostescalation" || b.Type == "serviceescalation" {
				mergeListEntry("hostgroup_name", v)
				continue
			}
		case "service_groups", "servicegroups":
			mergeListEntry("servicegroups", v)
			continue
		case "contactgroups":
			if b.Type == "host" || b.Type == "service" || b.Type == "hostescalation" || b.Type == "serviceescalation" {
				mergeListEntry("contact_groups", v)
				continue
			}
			if b.Type == "contact" {
				mergeListEntry("contactgroups", v)
				continue
			}
		case "contact_groups":
			if b.Type == "contact" {
				mergeListEntry("contactgroups", v)
				continue
			}
			if b.Type == "host" || b.Type == "service" || b.Type == "hostescalation" || b.Type == "serviceescalation" {
				mergeListEntry("contact_groups", v)
				continue
			}
		}

		if b.Type != "timeperiod" && legacyNoopDirectives[lk] {
			if lk == "can_submit_commands" || lk == "is_admin" || lk == "password" {
				report.Warnings = append(report.Warnings, MigrationItem{
					Severity: "warning",
					Category: "directive",
					Object:   objLabel,
					Before:   fmt.Sprintf("%s %s", lk, v),
					After:    "local/OIDC RBAC (admin / operator / viewer)",
					Message:  fmt.Sprintf("Legacy contact auth directive `%s` was omitted; configure permissions via Shinken-Go local users or OIDC/OAuth2 RBAC instead.", lk),
				})
			} else {
				report.Conversions = append(report.Conversions, MigrationItem{
					Severity: "dropped",
					Category: "directive",
					Object:   objLabel,
					Before:   fmt.Sprintf("%s %s", lk, v),
					Message:  fmt.Sprintf("Removed obsolete legacy directive `%s` (handled automatically by Shinken-Go).", lk),
				})
			}
			continue
		}

		outKey := lk
		if b.Type == "timeperiod" || strings.HasPrefix(k, "_") {
			outKey = k
		}
		setEntry(outKey, v)
	}

	maxKey := 0
	for _, e := range entries {
		if len(e.key) > maxKey {
			maxKey = len(e.key)
		}
	}
	if maxKey > 32 {
		maxKey = 32
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "define %s {\n", b.Type)
	for _, e := range entries {
		pad := strings.Repeat(" ", max(maxKey-len(e.key)+1, 1))
		// A directive that is repeated has a line for each value.
		for line := range strings.SplitSeq(e.val, "\n") {
			fmt.Fprintf(&sb, "    %s\n", strings.TrimRight(e.key+pad+line, " "))
		}
	}
	sb.WriteString("}\n")
	return sb.String()
}

func scaleIntervalValue(val string, intervalScale int) string {
	v := strings.TrimSpace(val)
	if v == "" || strings.EqualFold(v, "null") || strings.ContainsAny(v, "smhuµn") {
		return v
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
		return v
	}
	if intervalScale <= 1 {
		return v
	}
	if n == 0 {
		return "0s"
	}
	secs := n * float64(intervalScale)
	dur := time.Duration(math.Round(secs * float64(time.Second)))
	if dur <= 0 {
		return "1ms"
	}
	if dur%time.Hour == 0 {
		return fmt.Sprintf("%dh", dur/time.Hour)
	}
	if dur%time.Minute == 0 {
		return fmt.Sprintf("%dm", dur/time.Minute)
	}
	if dur%time.Second == 0 {
		return fmt.Sprintf("%ds", dur/time.Second)
	}
	return dur.String()
}

func blockLabel(b *config.RawBlock) string {
	if spec, ok := config.LookupObjectSpec(b.Type); ok {
		for _, key := range spec.PrimaryKeys {
			if v := getStr(b, key); v != "" {
				return b.Type + ":" + v
			}
		}
	}
	if v := getStr(b, "name"); v != "" {
		return b.Type + ":" + v
	}
	return b.Type
}

func getStr(b *config.RawBlock, key string) string {
	d, ok := b.Directives[key]
	if !ok {
		return ""
	}
	return strings.TrimSpace(d.Value)
}

func defaultStr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

func isTemplate(b *config.RawBlock) bool {
	reg, ok := b.Directives["register"]
	if !ok {
		return false
	}
	v := strings.TrimSpace(reg.Value)
	return v == "0" || strings.EqualFold(v, "false")
}

func copyMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	maps.Copy(out, in)
	return out
}
