// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

func importNagiosLog(ctx context.Context, st store.Store, path string, dryRun bool, seenHist, seenNotif *recentHashes, report *LegacyDataImportReport) error {
	sc, closer, err := openStreamingScanner(path)
	if err != nil {
		return fmt.Errorf("open log file %s: %w", path, err)
	}
	defer func() { _ = closer.Close() }()

	batchStore, hasBatch := st.(store.BrokBatchStore)
	var broks []domain.Brok

	flush := func() error {
		if len(broks) == 0 {
			return nil
		}
		if !dryRun && hasBatch {
			if err := batchStore.ApplyBroksBatch(ctx, broks); err != nil {
				return fmt.Errorf("apply legacy log brok batch: %w", err)
			}
		}
		broks = broks[:0]
		return nil
	}

	emitHistory := func(entry domain.StateHistoryEntry) error {
		seq := deterministicBrokSeq(
			"hist",
			string(entry.ObjectType),
			entry.HostName,
			entry.ServiceDesc,
			entry.State,
			strconv.Itoa(int(entry.StateType)),
			strconv.Itoa(entry.Attempt),
			entry.Output,
			strconv.FormatInt(entry.OccurredAt.UTC().Unix(), 10),
		)
		if seenHist.seenOrAdd(seq) {
			return nil
		}
		report.StateHistory++
		if dryRun {
			return nil
		}
		if hasBatch {
			payload, err := json.Marshal(entry)
			if err != nil {
				return err
			}
			broks = append(broks, domain.Brok{
				Seq:       seq,
				Type:      domain.BrokStateHistory,
				Source:    legacyImportBrokSrc,
				Timestamp: entry.OccurredAt.UTC(),
				Payload:   payload,
			})
			if len(broks) >= legacyImportBatchSize {
				return flush()
			}
			return nil
		}
		if err := st.AppendStateHistory(ctx, entry); err != nil {
			return fmt.Errorf("append state history: %w", err)
		}
		return nil
	}

	emitNotification := func(entry store.NotificationLogEntry) error {
		seq := deterministicBrokSeq(
			"notif",
			string(entry.ObjectType),
			entry.HostName,
			entry.ServiceDesc,
			entry.ContactName,
			entry.NotificationType,
			entry.State,
			entry.CommandName,
			entry.Output,
			strconv.FormatInt(entry.OccurredAt.UTC().Unix(), 10),
		)
		if seenNotif.seenOrAdd(seq) {
			return nil
		}
		report.Notifications++
		if dryRun {
			return nil
		}
		if hasBatch {
			payload, err := json.Marshal(entry)
			if err != nil {
				return err
			}
			broks = append(broks, domain.Brok{
				Seq:       seq,
				Type:      domain.BrokNotification,
				Source:    legacyImportBrokSrc,
				Timestamp: entry.OccurredAt.UTC(),
				Payload:   payload,
			})
			if len(broks) >= legacyImportBatchSize {
				return flush()
			}
			return nil
		}
		if err := st.AppendNotification(ctx, entry); err != nil {
			return fmt.Errorf("append notification: %w", err)
		}
		return nil
	}

	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(textenc.DecodeBytes(sc.Bytes()))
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
			parts := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(body, "HOST ALERT:")), ";", 5)
			if len(parts) < 5 {
				report.addWarning(fmt.Sprintf("%s:%d: malformed HOST ALERT line", filepath.Base(path), lineNo))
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
			if err := emitHistory(entry); err != nil {
				return err
			}

		case strings.HasPrefix(body, "SERVICE ALERT:"):
			parts := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(body, "SERVICE ALERT:")), ";", 6)
			if len(parts) < 6 {
				report.addWarning(fmt.Sprintf("%s:%d: malformed SERVICE ALERT line", filepath.Base(path), lineNo))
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
			if err := emitHistory(entry); err != nil {
				return err
			}

		case strings.HasPrefix(body, "HOST NOTIFICATION:"):
			parts := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(body, "HOST NOTIFICATION:")), ";", 5)
			if len(parts) < 5 {
				report.addWarning(fmt.Sprintf("%s:%d: malformed HOST NOTIFICATION line", filepath.Base(path), lineNo))
				continue
			}
			state := strings.ToUpper(strings.TrimSpace(parts[2]))
			entry := store.NotificationLogEntry{
				ObjectType:       domain.ObjectHost,
				ContactName:      strings.TrimSpace(parts[0]),
				HostName:         strings.TrimSpace(parts[1]),
				NotificationType: classifyNotificationType(state, true),
				State:            state,
				CommandName:      strings.TrimSpace(parts[3]),
				Output:           strings.TrimSpace(parts[4]),
				Success:          true,
				OccurredAt:       ts,
			}
			if err := emitNotification(entry); err != nil {
				return err
			}

		case strings.HasPrefix(body, "SERVICE NOTIFICATION:"):
			parts := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(body, "SERVICE NOTIFICATION:")), ";", 6)
			if len(parts) < 6 {
				report.addWarning(fmt.Sprintf("%s:%d: malformed SERVICE NOTIFICATION line", filepath.Base(path), lineNo))
				continue
			}
			state := strings.ToUpper(strings.TrimSpace(parts[3]))
			entry := store.NotificationLogEntry{
				ObjectType:       domain.ObjectService,
				ContactName:      strings.TrimSpace(parts[0]),
				HostName:         strings.TrimSpace(parts[1]),
				ServiceDesc:      strings.TrimSpace(parts[2]),
				NotificationType: classifyNotificationType(state, false),
				State:            state,
				CommandName:      strings.TrimSpace(parts[4]),
				Output:           strings.TrimSpace(parts[5]),
				Success:          true,
				OccurredAt:       ts,
			}
			if err := emitNotification(entry); err != nil {
				return err
			}
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("scan log file %s: %w", path, err)
	}
	return flush()
}

func classifyNotificationType(rawState string, isHost bool) domain.NotificationType {
	upper := strings.ToUpper(strings.TrimSpace(rawState))
	switch {
	case strings.HasPrefix(upper, "FLAPPINGSTART"):
		return domain.NotificationFlappingStart
	case strings.HasPrefix(upper, "FLAPPINGSTOP"), strings.HasPrefix(upper, "FLAPPINGDISABLED"):
		return domain.NotificationFlappingStop
	case strings.HasPrefix(upper, "DOWNTIMESTART"):
		return domain.NotificationDowntimeStart
	case strings.HasPrefix(upper, "DOWNTIMEEND"), strings.HasPrefix(upper, "DOWNTIMECANCELLED"):
		return domain.NotificationDowntimeEnd
	case strings.HasPrefix(upper, "ACKNOWLEDGEMENT"):
		return domain.NotificationAcknowledgement
	case strings.HasPrefix(upper, "RECOVERY"):
		return domain.NotificationRecovery
	}
	if isHost && upper == "UP" {
		return domain.NotificationRecovery
	}
	if !isHost && upper == "OK" {
		return domain.NotificationRecovery
	}
	return domain.NotificationProblem
}
