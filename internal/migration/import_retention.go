// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

type datBlock struct {
	kind   string
	fields map[string]string
}

func importRetentionDat(ctx context.Context, st store.Store, path string, dryRun bool, now time.Time, report *LegacyDataImportReport) error {
	sc, closer, err := openStreamingScanner(path)
	if err != nil {
		return fmt.Errorf("open retention file %s: %w", path, err)
	}
	defer func() { _ = closer.Close() }()

	baseName := filepath.Base(path)
	blockIdx := 0
	var cur *datBlock
	for sc.Scan() {
		line := strings.TrimSpace(textenc.DecodeBytes(sc.Bytes()))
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
			blockIdx++
			if err := applyRetentionBlock(ctx, st, baseName, blockIdx, *cur, dryRun, now, report); err != nil {
				return err
			}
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
		return fmt.Errorf("scan retention file %s: %w", path, err)
	}
	if cur != nil {
		blockIdx++
		report.addWarning(fmt.Sprintf("%s: unclosed %s block at EOF; flushing parsed fields", baseName, cur.kind))
		if err := applyRetentionBlock(ctx, st, baseName, blockIdx, *cur, dryRun, now, report); err != nil {
			return err
		}
	}
	return nil
}

func parseCheckedHostState(raw string, fallback domain.HostState, hostName, field string, report *LegacyDataImportReport) domain.HostState {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil {
		report.addWarning(fmt.Sprintf("host %s: invalid %s %q, defaulting to %s", hostName, field, raw, domain.HostPending))
		return domain.HostPending
	}
	st, ok := domain.ValidHostState(n)
	if !ok {
		report.addWarning(fmt.Sprintf("host %s: out-of-range %s %d, defaulting to %s", hostName, field, n, domain.HostPending))
		return domain.HostPending
	}
	return st
}

func parseCheckedServiceState(raw string, fallback domain.ServiceState, hostName, desc, field string, report *LegacyDataImportReport) domain.ServiceState {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil {
		report.addWarning(fmt.Sprintf("service %s/%s: invalid %s %q, defaulting to %s", hostName, desc, field, raw, domain.ServicePending))
		return domain.ServicePending
	}
	st, ok := domain.ValidServiceState(n)
	if !ok {
		report.addWarning(fmt.Sprintf("service %s/%s: out-of-range %s %d, defaulting to %s", hostName, desc, field, n, domain.ServicePending))
		return domain.ServicePending
	}
	return st
}

func applyRetentionBlock(ctx context.Context, st store.Store, sourceFile string, blockIdx int, b datBlock, dryRun bool, now time.Time, report *LegacyDataImportReport) error {
	switch b.kind {
	case "host", "hoststatus":
		hostName := b.fields["host_name"]
		if hostName == "" {
			return nil
		}
		hostState := parseCheckedHostState(b.fields["current_state"], domain.HostUp, hostName, "current_state", report)
		lastHardState := parseCheckedHostState(b.fields["last_hard_state"], hostState, hostName, "last_hard_state", report)
		rawPerf := b.fields["performance_data"]
		var parsedPerf []domain.PerfMetric
		if rawPerf != "" {
			var parseErr error
			parsedPerf, parseErr = perfdata.Parse(rawPerf)
			if parseErr != nil {
				report.addWarning(fmt.Sprintf("host %s: perfdata parse warning: %v", hostName, parseErr))
			}
		}
		hs := domain.HostStatus{
			Name:                 hostName,
			Alias:                defaultStr(b.fields["alias"], hostName),
			Address:              defaultStr(b.fields["address"], hostName),
			Realm:                defaultStr(b.fields["realm"], "All"),
			State:                hostState,
			LastHardState:        lastHardState,
			StateType:            parseStateType(b.fields["state_type"]),
			Attempt:              parseIntDef(b.fields["current_attempt"], 1),
			MaxAttempts:          parseIntDef(b.fields["max_attempts"], 3),
			Output:               b.fields["plugin_output"],
			LongOutput:           strings.ReplaceAll(b.fields["long_plugin_output"], `\n`, "\n"),
			Perfdata:             parsedPerf,
			PerfdataRaw:          rawPerf,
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
			IsProblem:            hostState.IsProblem(),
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
			return nil
		}
		svcState := parseCheckedServiceState(b.fields["current_state"], domain.ServiceOK, hostName, desc, "current_state", report)
		lastHardState := parseCheckedServiceState(b.fields["last_hard_state"], svcState, hostName, desc, "last_hard_state", report)
		rawPerf := b.fields["performance_data"]
		var parsedPerf []domain.PerfMetric
		if rawPerf != "" {
			var parseErr error
			parsedPerf, parseErr = perfdata.Parse(rawPerf)
			if parseErr != nil {
				report.addWarning(fmt.Sprintf("service %s/%s: perfdata parse warning: %v", hostName, desc, parseErr))
			}
		}
		ss := domain.ServiceStatus{
			HostName:             hostName,
			Description:          desc,
			DisplayName:          defaultStr(b.fields["display_name"], desc),
			Realm:                defaultStr(b.fields["realm"], "All"),
			State:                svcState,
			LastHardState:        lastHardState,
			StateType:            parseStateType(b.fields["state_type"]),
			Attempt:              parseIntDef(b.fields["current_attempt"], 1),
			MaxAttempts:          parseIntDef(b.fields["max_attempts"], 3),
			Output:               b.fields["plugin_output"],
			LongOutput:           strings.ReplaceAll(b.fields["long_plugin_output"], `\n`, "\n"),
			Perfdata:             parsedPerf,
			PerfdataRaw:          rawPerf,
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
			IsProblem:            svcState.IsProblem(),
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
			return nil
		}
		svcDesc := b.fields["service_description"]
		objType := domain.ObjectHost
		if b.kind == "servicedowntime" || svcDesc != "" {
			objType = domain.ObjectService
		}
		startPtr := parseUnixPtr(b.fields["start_time"])
		endPtr := parseUnixPtr(b.fields["end_time"])
		startT := now
		if startPtr != nil {
			startT = *startPtr
		}
		endT := startT.Add(time.Hour)
		if endPtr != nil {
			endT = *endPtr
		}
		if !endT.After(startT) {
			return nil
		}
		author := defaultStr(b.fields["author"], "legacy-migration")
		comment := b.fields["comment"]
		id := b.fields["downtime_id"]
		if id == "" {
			startKey := strconv.FormatInt(startT.Unix(), 10)
			if startPtr == nil {
				startKey = "missing-start:" + stableLegacyID("block", sourceFile, strconv.Itoa(blockIdx), b.kind, hostName, svcDesc, author, comment)
				report.addWarning(fmt.Sprintf("%s: %s for %s missing start_time; using stable file/block hash for idempotency", sourceFile, b.kind, hostName))
			}
			endKey := strconv.FormatInt(endT.Unix(), 10)
			if endPtr == nil {
				endKey = "missing-end:" + b.fields["end_time"]
			}
			id = stableLegacyID("dt", hostName, svcDesc, author, startKey, endKey, comment, b.fields["entry_time"])
		} else {
			id = legacyDowntimeID(id)
		}
		dt := domain.Downtime{
			ID:          id,
			ObjectType:  objType,
			HostName:    hostName,
			ServiceDesc: svcDesc,
			Author:      author,
			Comment:     comment,
			StartTime:   startT,
			EndTime:     endT,
			Fixed:       parseDatBool(b.fields["fixed"], true),
			Duration:    time.Duration(parseIntDef(b.fields["duration"], 0)) * time.Second,
			// The number stays valid in the commands that cancel the downtime.
			TriggerID: int64(parseIntDef(b.fields["downtime_id"], 0)),
			CreatedAt: parseUnixVal(b.fields["entry_time"], now),
		}
		if by := parseIntDef(b.fields["triggered_by"], 0); by > 0 {
			dt.TriggeredBy = legacyDowntimeID(strconv.Itoa(by))
		}
		if dt.Flexible() {
			// It lasts from the problem that started it, or waits for one.
			dt.StartedAt = parseUnixPtr(b.fields["flex_downtime_start"])
			dt.Active = dt.StartedAt != nil && now.Before(dt.ExpiresAt())
		} else if dt.Active = !now.Before(startT) && now.Before(endT); dt.Active {
			dt.StartedAt = &startT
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
			return nil
		}
		startPtr := parseUnixPtr(b.fields["start_time"])
		endPtr := parseUnixPtr(b.fields["end_time"])
		startT := now
		if startPtr != nil {
			startT = *startPtr
		}
		endT := startT.Add(time.Hour)
		if endPtr != nil {
			endT = *endPtr
		}
		if !endT.After(startT) {
			return nil
		}
		author := defaultStr(b.fields["author"], "legacy-migration")
		comment := b.fields["comment"]
		id := b.fields["downtime_id"]
		if id == "" {
			startKey := strconv.FormatInt(startT.Unix(), 10)
			if startPtr == nil {
				startKey = "missing-start:" + stableLegacyID("block", sourceFile, strconv.Itoa(blockIdx), b.kind, contact, author, comment)
				report.addWarning(fmt.Sprintf("%s: %s for %s missing start_time; using stable file/block hash for idempotency", sourceFile, b.kind, contact))
			}
			endKey := strconv.FormatInt(endT.Unix(), 10)
			if endPtr == nil {
				endKey = "missing-end:" + b.fields["end_time"]
			}
			id = stableLegacyID("cdt", contact, author, startKey, endKey, comment, b.fields["entry_time"])
		} else {
			id = "legacy-cdt-" + id
		}
		cdt := domain.ContactDowntime{
			ID:          id,
			ContactName: contact,
			Author:      author,
			Comment:     comment,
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
			return nil
		}
		svcDesc := b.fields["service_description"]
		objType := domain.ObjectHost
		if b.kind == "servicecomment" || svcDesc != "" {
			objType = domain.ObjectService
		}
		author := defaultStr(b.fields["author"], "legacy-migration")
		id := b.fields["comment_id"]
		if id == "" {
			id = stableLegacyID("cmt", hostName, svcDesc, author, b.fields["entry_time"], content)
		} else {
			id = "legacy-cmt-" + id
		}
		cmt := domain.Comment{
			ID:          id,
			ObjectType:  objType,
			HostName:    hostName,
			ServiceDesc: svcDesc,
			Author:      author,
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
	return nil
}

// legacyDowntimeID returns the ID given to the downtime number of a retention file.
func legacyDowntimeID(number string) string { return "legacy-dt-" + number }
