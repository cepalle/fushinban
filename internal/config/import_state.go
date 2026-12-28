// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/store"
)

// LegacyDataImportOptions specifies legacy Nagios/Shinken runtime and history inputs.
type LegacyDataImportOptions struct {
	RetentionFile string   // Nagios/Shinken retention.dat or status.dat path
	LogFiles      []string // nagios.log / shinken.log / archives/*.log paths (or directories)
	PerfdataFiles []string // Nagios/Shinken host/service perfdata spool files (or directories)
	DryRun        bool     // Parse and report counts without mutating the store
	RunRollups    bool     // Trigger PostgreSQL hourly perfdata rollups after importing perfdata
}

// LegacyDataImportReport summarizes every imported record for zero-loss verification.
type LegacyDataImportReport struct {
	DryRun           bool     `json:"dry_run"`
	HostsImported    int      `json:"hosts_imported"`
	ServicesImported int      `json:"services_imported"`
	Downtimes        int      `json:"downtimes"`
	ContactDowntimes int      `json:"contact_downtimes"`
	Acknowledgements int      `json:"acknowledgements"`
	Comments         int      `json:"comments"`
	StateHistory     int      `json:"state_history"`
	Notifications    int      `json:"notifications"`
	PerfdataPoints   int      `json:"perfdata_points"`
	RollupsCreated   int64    `json:"rollups_created,omitempty"`
	Warnings         []string `json:"warnings,omitempty"`
}

// ImportLegacyData reads legacy Nagios/Shinken retention.dat/status.dat, archive logs,
// and perfdata spool logs and imports them idempotently into a Shinken-Go Store.
func ImportLegacyData(ctx context.Context, st store.Store, opts LegacyDataImportOptions) (*LegacyDataImportReport, error) {
	if !opts.DryRun && st == nil {
		return nil, fmt.Errorf("store is required when dry-run is false")
	}
	report := &LegacyDataImportReport{DryRun: opts.DryRun}

	if strings.TrimSpace(opts.RetentionFile) != "" {
		if err := importRetentionDat(ctx, st, opts.RetentionFile, opts.DryRun, report); err != nil {
			return report, err
		}
	}

	logPaths, err := expandInputFiles(opts.LogFiles)
	if err != nil {
		return report, err
	}
	for _, p := range logPaths {
		if err := importNagiosLog(ctx, st, p, opts.DryRun, report); err != nil {
			return report, err
		}
	}

	perfPaths, err := expandInputFiles(opts.PerfdataFiles)
	if err != nil {
		return report, err
	}
	for _, p := range perfPaths {
		if err := importPerfdataLog(ctx, st, p, opts.DryRun, report); err != nil {
			return report, err
		}
	}

	if !opts.DryRun && opts.RunRollups && report.PerfdataPoints > 0 {
		stats, err := st.RunRetentionMaintenance(ctx, store.DefaultRetentionPolicy())
		if err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("post-import hourly rollup warning: %v", err))
		} else {
			report.RollupsCreated = stats.RolledUpLastRun
		}
	}

	return report, nil
}

func expandInputFiles(inputs []string) ([]string, error) {
	var out []string
	seen := make(map[string]bool)
	for _, raw := range inputs {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("stat %s: %w", p, err)
		}
		if !info.IsDir() {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil, fmt.Errorf("read dir %s: %w", p, err)
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			full := filepath.Join(p, e.Name())
			if !seen[full] {
				seen[full] = true
				out = append(out, full)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

type datBlock struct {
	kind   string
	fields map[string]string
}

func parseRetentionDatFile(path string) ([]datBlock, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open retention file %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	var blocks []datBlock
	var cur *datBlock

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	firstLine := true
	for sc.Scan() {
		raw := sc.Text()
		if firstLine {
			raw = strings.TrimPrefix(raw, "\uFEFF")
			firstLine = false
		}
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if cur == nil {
			if strings.HasSuffix(line, "{") {
				kind := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(line, "{")))
				cur = &datBlock{kind: kind, fields: make(map[string]string)}
			}
			continue
		}
		if line == "}" {
			blocks = append(blocks, *cur)
			cur = nil
			continue
		}
		if eq := strings.IndexByte(line, '='); eq > 0 {
			k := strings.ToLower(strings.TrimSpace(line[:eq]))
			v := strings.TrimSpace(line[eq+1:])
			cur.fields[k] = v
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan retention file %s: %w", path, err)
	}
	return blocks, nil
}

func importRetentionDat(ctx context.Context, st store.Store, path string, dryRun bool, report *LegacyDataImportReport) error {
	blocks, err := parseRetentionDatFile(path)
	if err != nil {
		return err
	}
	now := time.Now().UTC()

	for idx, b := range blocks {
		switch b.kind {
		case "host", "hoststatus":
			hostName := b.fields["host_name"]
			if hostName == "" {
				continue
			}
			stVal := parseIntDef(b.fields["current_state"], 0)
			hs := domain.HostStatus{
				Name:                 hostName,
				Alias:                defaultStr(b.fields["alias"], hostName),
				Address:              defaultStr(b.fields["address"], hostName),
				Realm:                defaultStr(b.fields["realm"], "All"),
				State:                domain.HostState(stVal),
				StateType:            parseStateType(b.fields["state_type"]),
				Attempt:              parseIntDef(b.fields["current_attempt"], 1),
				MaxAttempts:          parseIntDef(b.fields["max_attempts"], 3),
				Output:               b.fields["plugin_output"],
				LongOutput:           strings.ReplaceAll(b.fields["long_plugin_output"], `\n`, "\n"),
				PerfdataRaw:          b.fields["performance_data"],
				LastCheck:            parseUnixPtr(b.fields["last_check"]),
				NextCheck:            parseUnixPtr(b.fields["next_check"]),
				LastStateChange:      parseUnixPtr(b.fields["last_state_change"]),
				LastHardStateChange:  parseUnixPtr(b.fields["last_hard_state_change"]),
				Acknowledged:         parseDatBool(b.fields["problem_has_been_acknowledged"], false),
				InDowntime:           parseIntDef(b.fields["scheduled_downtime_depth"], 0) > 0,
				DowntimeDepth:        parseIntDef(b.fields["scheduled_downtime_depth"], 0),
				Flapping:             parseDatBool(b.fields["is_flapping"], false),
				PercentStateChange:   parseFloatDef(b.fields["percent_state_change"], 0),
				ActiveChecksEnabled:  parseDatBool(b.fields["active_checks_enabled"], true),
				PassiveChecksEnabled: parseDatBool(b.fields["passive_checks_enabled"], true),
				NotificationsEnabled: parseDatBool(b.fields["notifications_enabled"], true),
				NotificationNumber:   parseIntDef(b.fields["current_notification_number"], 0),
				LastNotification:     parseUnixPtr(b.fields["last_notification"]),
				BusinessImpact:       domain.BusinessImpact(parseIntDef(b.fields["business_impact"], int(domain.ImpactMedium))).Clamp(),
				EffectiveBusinessImpact: domain.BusinessImpact(
					parseIntDef(b.fields["business_impact"], int(domain.ImpactMedium)),
				).Clamp(),
				UpdatedAt: now,
			}
			if !dryRun {
				if err := st.UpsertHostStatus(ctx, hs); err != nil {
					return fmt.Errorf("upsert host %s: %w", hostName, err)
				}
			}
			report.HostsImported++

			if hs.Acknowledged {
				ack := domain.Acknowledgement{
					ID:         stableLegacyID("ack-host", hostName, "", b.fields["last_state_change"]),
					ObjectType: domain.ObjectHost,
					HostName:   hostName,
					Author:     defaultStr(b.fields["acknowledgement_author"], "legacy-migration"),
					Comment:    defaultStr(b.fields["acknowledgement_comment"], "Migrated active host acknowledgement"),
					Sticky:     parseIntDef(b.fields["acknowledgement_type"], 1) == 2,
					Persistent: true,
					Active:     true,
					CreatedAt:  now,
				}
				if !dryRun {
					if err := st.UpsertAcknowledgement(ctx, ack); err != nil {
						return fmt.Errorf("upsert host ack %s: %w", hostName, err)
					}
				}
				report.Acknowledgements++
			}

		case "service", "servicestatus":
			hostName := b.fields["host_name"]
			desc := b.fields["service_description"]
			if hostName == "" || desc == "" {
				continue
			}
			stVal := parseIntDef(b.fields["current_state"], 0)
			ss := domain.ServiceStatus{
				HostName:             hostName,
				Description:          desc,
				DisplayName:          defaultStr(b.fields["display_name"], desc),
				Realm:                defaultStr(b.fields["realm"], "All"),
				State:                domain.ServiceState(stVal),
				StateType:            parseStateType(b.fields["state_type"]),
				Attempt:              parseIntDef(b.fields["current_attempt"], 1),
				MaxAttempts:          parseIntDef(b.fields["max_attempts"], 3),
				Output:               b.fields["plugin_output"],
				LongOutput:           strings.ReplaceAll(b.fields["long_plugin_output"], `\n`, "\n"),
				PerfdataRaw:          b.fields["performance_data"],
				LastCheck:            parseUnixPtr(b.fields["last_check"]),
				NextCheck:            parseUnixPtr(b.fields["next_check"]),
				LastStateChange:      parseUnixPtr(b.fields["last_state_change"]),
				LastHardStateChange:  parseUnixPtr(b.fields["last_hard_state_change"]),
				Acknowledged:         parseDatBool(b.fields["problem_has_been_acknowledged"], false),
				InDowntime:           parseIntDef(b.fields["scheduled_downtime_depth"], 0) > 0,
				DowntimeDepth:        parseIntDef(b.fields["scheduled_downtime_depth"], 0),
				Flapping:             parseDatBool(b.fields["is_flapping"], false),
				PercentStateChange:   parseFloatDef(b.fields["percent_state_change"], 0),
				ActiveChecksEnabled:  parseDatBool(b.fields["active_checks_enabled"], true),
				PassiveChecksEnabled: parseDatBool(b.fields["passive_checks_enabled"], true),
				NotificationsEnabled: parseDatBool(b.fields["notifications_enabled"], true),
				NotificationNumber:   parseIntDef(b.fields["current_notification_number"], 0),
				LastNotification:     parseUnixPtr(b.fields["last_notification"]),
				BusinessImpact:       domain.BusinessImpact(parseIntDef(b.fields["business_impact"], int(domain.ImpactMedium))).Clamp(),
				EffectiveBusinessImpact: domain.BusinessImpact(
					parseIntDef(b.fields["business_impact"], int(domain.ImpactMedium)),
				).Clamp(),
				UpdatedAt: now,
			}
			if !dryRun {
				if err := st.UpsertServiceStatus(ctx, ss); err != nil {
					return fmt.Errorf("upsert service %s/%s: %w", hostName, desc, err)
				}
			}
			report.ServicesImported++

			if ss.Acknowledged {
				ack := domain.Acknowledgement{
					ID:          stableLegacyID("ack-svc", hostName, desc, b.fields["last_state_change"]),
					ObjectType:  domain.ObjectService,
					HostName:    hostName,
					ServiceDesc: desc,
					Author:      defaultStr(b.fields["acknowledgement_author"], "legacy-migration"),
					Comment:     defaultStr(b.fields["acknowledgement_comment"], "Migrated active service acknowledgement"),
					Sticky:      parseIntDef(b.fields["acknowledgement_type"], 1) == 2,
					Persistent:  true,
					Active:      true,
					CreatedAt:   now,
				}
				if !dryRun {
					if err := st.UpsertAcknowledgement(ctx, ack); err != nil {
						return fmt.Errorf("upsert service ack %s/%s: %w", hostName, desc, err)
					}
				}
				report.Acknowledgements++
			}

		case "hostdowntime", "servicedowntime":
			hostName := b.fields["host_name"]
			if hostName == "" {
				continue
			}
			svcDesc := b.fields["service_description"]
			objType := domain.ObjectHost
			if b.kind == "servicedowntime" || svcDesc != "" {
				objType = domain.ObjectService
			}
			startT := parseUnixVal(b.fields["start_time"], now)
			endT := parseUnixVal(b.fields["end_time"], startT.Add(time.Hour))
			if !endT.After(startT) {
				continue
			}
			id := b.fields["downtime_id"]
			if id == "" {
				id = stableLegacyID("dt", hostName, svcDesc, fmt.Sprintf("%d-%d", startT.Unix(), idx))
			} else {
				id = "legacy-dt-" + id
			}
			dt := domain.Downtime{
				ID:          id,
				ObjectType:  objType,
				HostName:    hostName,
				ServiceDesc: svcDesc,
				Author:      defaultStr(b.fields["author"], "legacy-migration"),
				Comment:     b.fields["comment"],
				StartTime:   startT,
				EndTime:     endT,
				Active:      !now.Before(startT) && now.Before(endT),
				Cancelled:   false,
				CreatedAt:   parseUnixVal(b.fields["entry_time"], now),
			}
			if !dryRun {
				if err := st.UpsertDowntime(ctx, dt); err != nil {
					return fmt.Errorf("upsert downtime %s: %w", dt.ID, err)
				}
			}
			report.Downtimes++

		case "contactdowntime":
			contact := b.fields["contact_name"]
			if contact == "" {
				continue
			}
			startT := parseUnixVal(b.fields["start_time"], now)
			endT := parseUnixVal(b.fields["end_time"], startT.Add(time.Hour))
			if !endT.After(startT) {
				continue
			}
			id := b.fields["downtime_id"]
			if id == "" {
				id = stableLegacyID("cdt", contact, "", fmt.Sprintf("%d-%d", startT.Unix(), idx))
			} else {
				id = "legacy-cdt-" + id
			}
			cdt := domain.ContactDowntime{
				ID:          id,
				ContactName: contact,
				Author:      defaultStr(b.fields["author"], "legacy-migration"),
				Comment:     b.fields["comment"],
				StartTime:   startT,
				EndTime:     endT,
				Active:      !now.Before(startT) && now.Before(endT),
				Cancelled:   false,
				CreatedAt:   parseUnixVal(b.fields["entry_time"], now),
			}
			if !dryRun {
				if err := st.UpsertContactDowntime(ctx, cdt); err != nil {
					return fmt.Errorf("upsert contact downtime %s: %w", cdt.ID, err)
				}
			}
			report.ContactDowntimes++

		case "hostcomment", "servicecomment":
			hostName := b.fields["host_name"]
			content := b.fields["comment_data"]
			if hostName == "" || content == "" {
				continue
			}
			svcDesc := b.fields["service_description"]
			objType := domain.ObjectHost
			if b.kind == "servicecomment" || svcDesc != "" {
				objType = domain.ObjectService
			}
			id := b.fields["comment_id"]
			if id == "" {
				id = stableLegacyID("cmt", hostName, svcDesc, fmt.Sprintf("%s-%d", content, idx))
			} else {
				id = "legacy-cmt-" + id
			}
			cmt := domain.Comment{
				ID:          id,
				ObjectType:  objType,
				HostName:    hostName,
				ServiceDesc: svcDesc,
				Author:      defaultStr(b.fields["author"], "legacy-migration"),
				Content:     content,
				Persistent:  parseDatBool(b.fields["persistent"], true),
				CreatedAt:   parseUnixVal(b.fields["entry_time"], now),
			}
			if !dryRun {
				if err := st.UpsertComment(ctx, cmt); err != nil {
					return fmt.Errorf("upsert comment %s: %w", cmt.ID, err)
				}
			}
			report.Comments++
		}
	}
	return nil
}

func importNagiosLog(ctx context.Context, st store.Store, path string, dryRun bool, report *LegacyDataImportReport) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open log file %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	firstLine := true
	for sc.Scan() {
		raw := sc.Text()
		if firstLine {
			raw = strings.TrimPrefix(raw, "\uFEFF")
			firstLine = false
		}
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, "[") {
			continue
		}
		closeIdx := strings.IndexByte(line, ']')
		if closeIdx <= 1 {
			continue
		}
		tsUnix, err := strconv.ParseInt(strings.TrimSpace(line[1:closeIdx]), 10, 64)
		if err != nil {
			continue
		}
		ts := time.Unix(tsUnix, 0).UTC()
		body := strings.TrimSpace(line[closeIdx+1:])

		switch {
		case strings.HasPrefix(body, "HOST ALERT:"):
			// HOST ALERT: <host>;<state>;<state_type>;<attempt>;<output>
			parts := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(body, "HOST ALERT:")), ";", 5)
			if len(parts) < 5 {
				continue
			}
			entry := domain.StateHistoryEntry{
				ObjectType: domain.ObjectHost,
				HostName:   strings.TrimSpace(parts[0]),
				State:      strings.ToUpper(strings.TrimSpace(parts[1])),
				StateType:  parseStateType(parts[2]),
				Attempt:    parseIntDef(parts[3], 1),
				Output:     strings.TrimSpace(parts[4]),
				OccurredAt: ts,
			}
			if !dryRun {
				if err := st.AppendStateHistory(ctx, entry); err != nil {
					return fmt.Errorf("append host alert history: %w", err)
				}
			}
			report.StateHistory++

		case strings.HasPrefix(body, "SERVICE ALERT:"):
			// SERVICE ALERT: <host>;<service>;<state>;<state_type>;<attempt>;<output>
			parts := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(body, "SERVICE ALERT:")), ";", 6)
			if len(parts) < 6 {
				continue
			}
			entry := domain.StateHistoryEntry{
				ObjectType:  domain.ObjectService,
				HostName:    strings.TrimSpace(parts[0]),
				ServiceDesc: strings.TrimSpace(parts[1]),
				State:       strings.ToUpper(strings.TrimSpace(parts[2])),
				StateType:   parseStateType(parts[3]),
				Attempt:     parseIntDef(parts[4], 1),
				Output:      strings.TrimSpace(parts[5]),
				OccurredAt:  ts,
			}
			if !dryRun {
				if err := st.AppendStateHistory(ctx, entry); err != nil {
					return fmt.Errorf("append service alert history: %w", err)
				}
			}
			report.StateHistory++

		case strings.HasPrefix(body, "HOST NOTIFICATION:"):
			// HOST NOTIFICATION: <contact>;<host>;<state>;<command>;<output>
			parts := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(body, "HOST NOTIFICATION:")), ";", 5)
			if len(parts) < 5 {
				continue
			}
			entry := store.NotificationLogEntry{
				ObjectType:       domain.ObjectHost,
				ContactName:      strings.TrimSpace(parts[0]),
				HostName:         strings.TrimSpace(parts[1]),
				NotificationType: "PROBLEM",
				State:            strings.ToUpper(strings.TrimSpace(parts[2])),
				CommandName:      strings.TrimSpace(parts[3]),
				Output:           strings.TrimSpace(parts[4]),
				Success:          true,
				OccurredAt:       ts,
			}
			if strings.Contains(entry.State, "UP") || strings.Contains(entry.State, "RECOVERY") {
				entry.NotificationType = "RECOVERY"
			}
			if !dryRun {
				if err := st.AppendNotification(ctx, entry); err != nil {
					return fmt.Errorf("append host notification: %w", err)
				}
			}
			report.Notifications++

		case strings.HasPrefix(body, "SERVICE NOTIFICATION:"):
			// SERVICE NOTIFICATION: <contact>;<host>;<service>;<state>;<command>;<output>
			parts := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(body, "SERVICE NOTIFICATION:")), ";", 6)
			if len(parts) < 6 {
				continue
			}
			entry := store.NotificationLogEntry{
				ObjectType:       domain.ObjectService,
				ContactName:      strings.TrimSpace(parts[0]),
				HostName:         strings.TrimSpace(parts[1]),
				ServiceDesc:      strings.TrimSpace(parts[2]),
				NotificationType: "PROBLEM",
				State:            strings.ToUpper(strings.TrimSpace(parts[3])),
				CommandName:      strings.TrimSpace(parts[4]),
				Output:           strings.TrimSpace(parts[5]),
				Success:          true,
				OccurredAt:       ts,
			}
			if strings.Contains(entry.State, "OK") || strings.Contains(entry.State, "RECOVERY") {
				entry.NotificationType = "RECOVERY"
			}
			if !dryRun {
				if err := st.AppendNotification(ctx, entry); err != nil {
					return fmt.Errorf("append service notification: %w", err)
				}
			}
			report.Notifications++
		}
	}
	return sc.Err()
}

func importPerfdataLog(ctx context.Context, st store.Store, path string, dryRun bool, report *LegacyDataImportReport) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open perfdata file %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	var batch []domain.PerfdataPoint
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if !dryRun {
			if err := st.InsertPerfdata(ctx, batch); err != nil {
				return fmt.Errorf("insert perfdata batch: %w", err)
			}
		}
		report.PerfdataPoints += len(batch)
		batch = batch[:0]
		return nil
	}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	firstLine := true
	for sc.Scan() {
		raw := sc.Text()
		if firstLine {
			raw = strings.TrimPrefix(raw, "\uFEFF")
			firstLine = false
		}
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		kv := make(map[string]string)
		for _, tok := range strings.Split(line, "\t") {
			if sep := strings.Index(tok, "::"); sep > 0 {
				kv[strings.ToUpper(strings.TrimSpace(tok[:sep]))] = strings.TrimSpace(tok[sep+2:])
			}
		}
		host := kv["HOSTNAME"]
		if host == "" {
			continue
		}
		ts := parseUnixVal(kv["TIMET"], time.Now().UTC())
		svc := kv["SERVICEDESC"]
		rawPerf := kv["SERVICEPERFDATA"]
		if rawPerf == "" {
			rawPerf = kv["HOSTPERFDATA"]
		}
		if rawPerf == "" {
			continue
		}
		metrics, _ := perfdata.Parse(rawPerf)
		for _, m := range metrics {
			batch = append(batch, domain.PerfdataPoint{
				Time:        ts,
				HostName:    host,
				ServiceDesc: svc,
				Metric:      m.Label,
				Value:       m.Value,
				UOM:         m.UOM,
				Warn:        m.Warn,
				Crit:        m.Crit,
			})
		}
		if len(batch) >= 500 {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return flush()
}

func parseIntDef(raw string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil {
		return n
	}
	return def
}

func parseFloatDef(raw string, def float64) float64 {
	if f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil {
		return f
	}
	return def
}

func parseDatBool(raw string, def bool) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return def
	}
	return s == "1" || s == "true" || s == "yes"
}

func parseStateType(raw string) domain.StateType {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if s == "0" || s == "SOFT" {
		return domain.StateSoft
	}
	return domain.StateHard
}

func parseUnixPtr(raw string) *time.Time {
	s := strings.TrimSpace(raw)
	if s == "" || s == "0" {
		return nil
	}
	sec, err := strconv.ParseInt(s, 10, 64)
	if err != nil || sec <= 0 {
		return nil
	}
	t := time.Unix(sec, 0).UTC()
	return &t
}

func parseUnixVal(raw string, fallback time.Time) time.Time {
	if p := parseUnixPtr(raw); p != nil {
		return *p
	}
	return fallback
}

func stableLegacyID(prefix, a, b, c string) string {
	sum := sha256.Sum256([]byte(prefix + "\x1f" + a + "\x1f" + b + "\x1f" + c))
	return prefix + "-" + hex.EncodeToString(sum[:8])
}
