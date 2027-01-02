// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cepalle/fushinban/internal/cryptobox"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/textenc"
)

const serviceLongOutputKeepCond = `$47::bool` +
	` OR (EXCLUDED.long_output_sha256 <> '' AND EXCLUDED.long_output_sha256 = service_states.long_output_sha256 AND (` +
	`(length(service_states.long_output_blob) > 0 AND (EXCLUDED.long_output_dict_id IS NOT DISTINCT FROM service_states.long_output_dict_id OR (service_states.long_output_dict_id IS NOT NULL AND EXCLUDED.long_output_dict_id IS NULL)))` +
	` OR (length(EXCLUDED.long_output_blob) = 0 AND length(service_states.long_output_blob) = 0)))`

// serviceHotUpsertSQL writes only hot runtime columns (plus bp_explanation) on service_states
// for PostgreSQL HOT updates. scheduler_epoch is cluster-wide monotonic (bumped by Arbiter on
// cross-scheduler reassignment, failover, and BootID restarts); direct epoch=0 writes are accepted
// only while the existing row also has scheduler_epoch=0.
// Parameter $47 (bool) signals BrokLongOutputUnchanged so INSERT never poisons long_output_sha256
// and ON CONFLICT preserves all existing long_output columns intact.
const serviceHotUpsertSQL = `
INSERT INTO service_states (
	host_name, description, realm,
	state, state_type, attempt, max_attempts,
	output, long_output, long_output_dict_id, long_output_blob, long_output_sha256, perfdata, perfdata_raw,
	latency_ms, execution_time_ms,
	last_check, next_check, last_state_change, last_hard_state_change,
	last_hard_state, last_notification, notification_number, problem_started_at,
	flapping, percent_state_change, state_history,
	acknowledged, in_downtime, downtime_depth,
	active_checks_enabled, passive_checks_enabled, notifications_enabled,
	business_impact, effective_business_impact,
	is_problem, is_impact, source_problems, impacts,
	has_bp_rule, bp_explanation, active_modulations, scheduler_name, updated_at,
	scheduler_epoch, brok_seq,
	last_state, event_id, last_event_id, problem_id, last_problem_id,
	check_type, ack_type, ack_author, ack_comment, modified_attributes,
	state_times, check_source, notification_id
) VALUES (
	$1,$2,$3,
	$4,$5,$6,$7,
	$8,$9,$10,$11,CASE WHEN $47::bool THEN '' ELSE $12::text END,$13,$14,
	$15,$16,
	$17,$18,$19,$20,
	$21,$22,$23,$24,
	$25,$26,$27,
	$28,$29,$30,
	$31,$32,$33,
	$34,$35,
	$36,$37,$38,$39,
	$40,$41,$42,$43,$44,
	$45,$46,
	$48,$49,$50,$51,$52,
	$53,$54,$55,$56,$57,
	$58,$59,$60
)
ON CONFLICT (host_name, description) DO UPDATE SET
	realm=EXCLUDED.realm,
	state=EXCLUDED.state, state_type=EXCLUDED.state_type,
	attempt=EXCLUDED.attempt, max_attempts=EXCLUDED.max_attempts,
	output=CASE WHEN service_states.output IS DISTINCT FROM EXCLUDED.output THEN EXCLUDED.output ELSE service_states.output END,
	long_output=CASE WHEN ` + serviceLongOutputKeepCond + ` THEN service_states.long_output ELSE EXCLUDED.long_output END,
	long_output_dict_id=CASE WHEN ` + serviceLongOutputKeepCond + ` THEN service_states.long_output_dict_id ELSE EXCLUDED.long_output_dict_id END,
	long_output_blob=CASE WHEN ` + serviceLongOutputKeepCond + ` THEN service_states.long_output_blob ELSE EXCLUDED.long_output_blob END,
	long_output_sha256=CASE WHEN $47::bool THEN service_states.long_output_sha256 WHEN service_states.long_output_sha256 IS DISTINCT FROM EXCLUDED.long_output_sha256 THEN EXCLUDED.long_output_sha256 ELSE service_states.long_output_sha256 END,
	perfdata=CASE WHEN service_states.perfdata IS DISTINCT FROM EXCLUDED.perfdata THEN EXCLUDED.perfdata ELSE service_states.perfdata END,
	perfdata_raw=CASE WHEN service_states.perfdata_raw IS DISTINCT FROM EXCLUDED.perfdata_raw THEN EXCLUDED.perfdata_raw ELSE service_states.perfdata_raw END,
	latency_ms=EXCLUDED.latency_ms, execution_time_ms=EXCLUDED.execution_time_ms,
	last_check=EXCLUDED.last_check, next_check=EXCLUDED.next_check,
	last_state_change=EXCLUDED.last_state_change, last_hard_state_change=EXCLUDED.last_hard_state_change,
	last_hard_state=EXCLUDED.last_hard_state, last_notification=EXCLUDED.last_notification,
	notification_number=EXCLUDED.notification_number, problem_started_at=EXCLUDED.problem_started_at,
	flapping=EXCLUDED.flapping, percent_state_change=EXCLUDED.percent_state_change,
	state_history=CASE WHEN service_states.state_history IS DISTINCT FROM EXCLUDED.state_history THEN EXCLUDED.state_history ELSE service_states.state_history END,
	acknowledged=EXCLUDED.acknowledged, in_downtime=EXCLUDED.in_downtime,
	downtime_depth=EXCLUDED.downtime_depth,
	active_checks_enabled=EXCLUDED.active_checks_enabled,
	passive_checks_enabled=EXCLUDED.passive_checks_enabled,
	notifications_enabled=EXCLUDED.notifications_enabled,
	business_impact=EXCLUDED.business_impact,
	effective_business_impact=EXCLUDED.effective_business_impact,
	last_state=EXCLUDED.last_state,
	event_id=EXCLUDED.event_id, last_event_id=EXCLUDED.last_event_id,
	problem_id=EXCLUDED.problem_id, last_problem_id=EXCLUDED.last_problem_id,
	check_type=EXCLUDED.check_type, ack_type=EXCLUDED.ack_type,
	ack_author=EXCLUDED.ack_author, ack_comment=EXCLUDED.ack_comment,
	modified_attributes=EXCLUDED.modified_attributes,
	state_times=EXCLUDED.state_times, check_source=EXCLUDED.check_source,
	notification_id=EXCLUDED.notification_id,
	is_problem=EXCLUDED.is_problem, is_impact=EXCLUDED.is_impact,
	source_problems=CASE WHEN service_states.source_problems IS DISTINCT FROM EXCLUDED.source_problems THEN EXCLUDED.source_problems ELSE service_states.source_problems END,
	impacts=CASE WHEN service_states.impacts IS DISTINCT FROM EXCLUDED.impacts THEN EXCLUDED.impacts ELSE service_states.impacts END,
	has_bp_rule=EXCLUDED.has_bp_rule,
	bp_explanation=EXCLUDED.bp_explanation,
	active_modulations=CASE WHEN service_states.active_modulations IS DISTINCT FROM EXCLUDED.active_modulations THEN EXCLUDED.active_modulations ELSE service_states.active_modulations END,
	scheduler_name=EXCLUDED.scheduler_name,
	updated_at=EXCLUDED.updated_at,
	scheduler_epoch=EXCLUDED.scheduler_epoch,
	brok_seq=CASE
		WHEN EXCLUDED.scheduler_epoch > service_states.scheduler_epoch THEN EXCLUDED.brok_seq
		ELSE GREATEST(service_states.brok_seq, EXCLUDED.brok_seq)
	END
WHERE EXCLUDED.scheduler_epoch > service_states.scheduler_epoch
   OR (EXCLUDED.scheduler_epoch = service_states.scheduler_epoch
       AND (EXCLUDED.brok_seq >= service_states.brok_seq
            OR (EXCLUDED.scheduler_epoch = 0 AND EXCLUDED.brok_seq = 0 AND service_states.scheduler_epoch = 0)))
`

const serviceMetadataUpsertSQL = `
INSERT INTO service_metadata (
	host_name, description, display_name, service_groups,
	bp_rule, check_command, event_handler, event_handler_enabled,
	notes, notes_url, action_url, icon_image, icon_image_alt, coords_2d,
	custom_vars, updated_at
) VALUES (
	$1,$2,$3,$4,
	$5,$6,$7,$8,
	$9,$10,$11,$12,$13,$14,
	$15,$16
)
ON CONFLICT (host_name, description) DO UPDATE SET
	display_name=EXCLUDED.display_name,
	service_groups=EXCLUDED.service_groups,
	bp_rule=EXCLUDED.bp_rule,
	check_command=EXCLUDED.check_command,
	event_handler=EXCLUDED.event_handler,
	event_handler_enabled=EXCLUDED.event_handler_enabled,
	notes=EXCLUDED.notes,
	notes_url=EXCLUDED.notes_url,
	action_url=EXCLUDED.action_url,
	icon_image=EXCLUDED.icon_image,
	icon_image_alt=EXCLUDED.icon_image_alt,
	coords_2d=EXCLUDED.coords_2d,
	custom_vars=EXCLUDED.custom_vars,
	updated_at=EXCLUDED.updated_at
WHERE service_metadata.display_name IS DISTINCT FROM EXCLUDED.display_name
   OR service_metadata.service_groups IS DISTINCT FROM EXCLUDED.service_groups
   OR service_metadata.bp_rule IS DISTINCT FROM EXCLUDED.bp_rule
   OR service_metadata.check_command IS DISTINCT FROM EXCLUDED.check_command
   OR service_metadata.event_handler IS DISTINCT FROM EXCLUDED.event_handler
   OR service_metadata.event_handler_enabled IS DISTINCT FROM EXCLUDED.event_handler_enabled
   OR service_metadata.notes IS DISTINCT FROM EXCLUDED.notes
   OR service_metadata.notes_url IS DISTINCT FROM EXCLUDED.notes_url
   OR service_metadata.action_url IS DISTINCT FROM EXCLUDED.action_url
   OR service_metadata.icon_image IS DISTINCT FROM EXCLUDED.icon_image
   OR service_metadata.icon_image_alt IS DISTINCT FROM EXCLUDED.icon_image_alt
   OR service_metadata.coords_2d IS DISTINCT FROM EXCLUDED.coords_2d
   OR service_metadata.custom_vars IS DISTINCT FROM EXCLUDED.custom_vars
`

// serviceHotArgs builds the 60-column parameter slice for serviceHotUpsertSQL (pre-encoding outside tx).
func serviceHotArgs(ctx context.Context, codecStore *Store, svc domain.ServiceStatus, epoch, brokSeq int64, pre *preEncodedLongOutput) ([]any, error) {
	updated := svc.UpdatedAt
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	familyKey := outputcodec.FamilyKeyForRealm(svc.Realm, string(domain.ObjectService), svc.CheckCommand, svc.Description)
	plainLongOut, longOutDictID, longOutBlob, longOutSHA, isUnchanged, err := codecStore.encodeLongOutputForWrite(ctx, familyKey, svc.LongOutput, pre)
	if err != nil {
		return nil, err
	}
	pg := textenc.SanitizeUTF8
	encAckComment, err := codecStore.crypto.EncryptWithAAD(pg(svc.AckComment), "service_states|"+pg(svc.HostName)+"|"+pg(svc.Description)+"|ack_comment")
	if err != nil {
		return nil, err
	}
	return []any{
		pg(svc.HostName), pg(svc.Description), pg(svc.Realm),
		int(svc.State), int(svc.StateType), svc.Attempt, svc.MaxAttempts,
		pg(svc.Output), plainLongOut, nullableDictID(longOutDictID), nonNilBytes(longOutBlob), pg(longOutSHA), mustJSON(svc.Perfdata, "[]"), pg(svc.PerfdataRaw),
		svc.LatencyMs, svc.ExecutionTimeMs,
		svc.LastCheck, svc.NextCheck, svc.LastStateChange, svc.LastHardStateChange,
		int(svc.LastHardState), svc.LastNotification, svc.NotificationNumber, svc.ProblemStartedAt,
		svc.Flapping, svc.PercentStateChange, mustJSON(svc.StateHistory, "[]"),
		svc.Acknowledged, svc.InDowntime, svc.DowntimeDepth,
		svc.ActiveChecksEnabled, svc.PassiveChecksEnabled, svc.NotificationsEnabled,
		int(svc.BusinessImpact), int(svc.EffectiveBusinessImpact),
		svc.IsProblem, svc.IsImpact, mustJSON(svc.SourceProblems, "[]"), mustJSON(svc.Impacts, "[]"),
		svc.BPRule != "", pg(svc.BPExplanation), mustJSON(svc.ActiveModulations, "[]"), pg(svc.SchedulerName), updated,
		epoch, brokSeq, isUnchanged,
		int(svc.LastState), int64(svc.EventID), int64(svc.LastEventID), int64(svc.ProblemID), int64(svc.LastProblemID),
		svc.CheckType, svc.AckType, pg(svc.AckAuthor), encAckComment, int64(svc.ModifiedAttributes),
		svc.StateTimes[:], pg(svc.CheckSource), int64(svc.NotificationID),
	}, nil
}

// serviceMetadataArgs builds the 16-column parameter slice for serviceMetadataUpsertSQL.
func serviceMetadataArgs(svc domain.ServiceStatus) []any {
	updated := svc.UpdatedAt
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	return []any{
		pg(svc.HostName), pg(svc.Description), pg(svc.DisplayName), mustJSON(svc.ServiceGroups, "[]"),
		pg(svc.BPRule), pg(svc.CheckCommand), pg(svc.EventHandler), svc.EventHandlerEnabled,
		pg(svc.Notes), pg(svc.NotesURL), pg(svc.ActionURL), pg(svc.IconImage), pg(svc.IconImageAlt), pg(svc.Coords2D),
		mustJSON(svc.CustomVars, "{}"), updated,
	}
}

const serviceSelectCols = `
	ss.host_name, ss.description, COALESCE(sm.display_name, ''), ss.realm,
	COALESCE(sm.service_groups, '[]'::jsonb),
	ss.state, ss.state_type, ss.attempt, ss.max_attempts,
	ss.output, ss.long_output, COALESCE(ss.long_output_dict_id, 0), ss.long_output_blob, ss.long_output_sha256, ss.perfdata, ss.perfdata_raw,
	ss.latency_ms, ss.execution_time_ms,
	ss.last_check, ss.next_check, ss.last_state_change, ss.last_hard_state_change,
	ss.last_hard_state, ss.last_notification, ss.notification_number, ss.problem_started_at,
	ss.flapping, ss.percent_state_change, ss.state_history,
	ss.acknowledged, ss.in_downtime, ss.downtime_depth,
	ss.active_checks_enabled, ss.passive_checks_enabled, ss.notifications_enabled,
	ss.business_impact, ss.effective_business_impact,
	ss.is_problem, ss.is_impact, ss.source_problems, ss.impacts,
	COALESCE(sm.bp_rule, ''), ss.bp_explanation,
	COALESCE(sm.check_command, ''), COALESCE(sm.event_handler, ''),
	COALESCE(sm.event_handler_enabled, FALSE), ss.active_modulations,
	COALESCE(sm.notes, ''), COALESCE(sm.notes_url, ''), COALESCE(sm.action_url, ''),
	COALESCE(sm.icon_image, ''), COALESCE(sm.icon_image_alt, ''), COALESCE(sm.coords_2d, ''),
	ss.scheduler_name, COALESCE(sm.custom_vars, '{}'::jsonb), ss.updated_at,
	ss.last_state, ss.event_id, ss.last_event_id, ss.problem_id, ss.last_problem_id,
	ss.check_type, ss.ack_type, ss.ack_author, ss.ack_comment, ss.modified_attributes,
	ss.state_times, ss.check_source, ss.notification_id
`

const serviceListSelectCols = `
	ss.host_name, ss.description, COALESCE(sm.display_name, ''), ss.realm,
	COALESCE(sm.service_groups, '[]'::jsonb),
	ss.state, ss.state_type, ss.attempt, ss.max_attempts,
	ss.output, ''::text, 0::int, ''::bytea, ss.long_output_sha256, ss.perfdata, ss.perfdata_raw,
	ss.latency_ms, ss.execution_time_ms,
	ss.last_check, ss.next_check, ss.last_state_change, ss.last_hard_state_change,
	ss.last_hard_state, ss.last_notification, ss.notification_number, ss.problem_started_at,
	ss.flapping, ss.percent_state_change, ss.state_history,
	ss.acknowledged, ss.in_downtime, ss.downtime_depth,
	ss.active_checks_enabled, ss.passive_checks_enabled, ss.notifications_enabled,
	ss.business_impact, ss.effective_business_impact,
	ss.is_problem, ss.is_impact, ss.source_problems, ss.impacts,
	COALESCE(sm.bp_rule, ''), ss.bp_explanation,
	COALESCE(sm.check_command, ''), COALESCE(sm.event_handler, ''),
	COALESCE(sm.event_handler_enabled, FALSE), ss.active_modulations,
	COALESCE(sm.notes, ''), COALESCE(sm.notes_url, ''), COALESCE(sm.action_url, ''),
	COALESCE(sm.icon_image, ''), COALESCE(sm.icon_image_alt, ''), COALESCE(sm.coords_2d, ''),
	ss.scheduler_name, COALESCE(sm.custom_vars, '{}'::jsonb), ss.updated_at,
	ss.last_state, ss.event_id, ss.last_event_id, ss.problem_id, ss.last_problem_id,
	ss.check_type, ss.ack_type, ss.ack_author, ss.ack_comment, ss.modified_attributes,
	ss.state_times, ss.check_source, ss.notification_id
`

func serviceCols(omitLongOutput bool) string {
	if omitLongOutput {
		return serviceListSelectCols
	}
	return serviceSelectCols
}

const serviceFromSQL = " FROM service_states ss LEFT JOIN service_metadata sm ON sm.host_name = ss.host_name AND sm.description = ss.description"

type rawServiceRow struct {
	svc    domain.ServiceStatus
	dictID int32
	blob   []byte
	sha    string
}

func scanServiceRaw(row pgx.Row) (rawServiceRow, error) {
	var rs rawServiceRow
	var sgroups, perf, hist, sources, impacts, activeMods, cv []byte
	var state, stType, lastHard, lastState, bi, effBI int
	var stateTimes []int64
	err := row.Scan(
		&rs.svc.HostName, &rs.svc.Description, &rs.svc.DisplayName, &rs.svc.Realm, &sgroups,
		&state, &stType, &rs.svc.Attempt, &rs.svc.MaxAttempts,
		&rs.svc.Output, &rs.svc.LongOutput, &rs.dictID, &rs.blob, &rs.sha, &perf, &rs.svc.PerfdataRaw,
		&rs.svc.LatencyMs, &rs.svc.ExecutionTimeMs,
		&rs.svc.LastCheck, &rs.svc.NextCheck, &rs.svc.LastStateChange, &rs.svc.LastHardStateChange,
		&lastHard, &rs.svc.LastNotification, &rs.svc.NotificationNumber, &rs.svc.ProblemStartedAt,
		&rs.svc.Flapping, &rs.svc.PercentStateChange, &hist,
		&rs.svc.Acknowledged, &rs.svc.InDowntime, &rs.svc.DowntimeDepth,
		&rs.svc.ActiveChecksEnabled, &rs.svc.PassiveChecksEnabled, &rs.svc.NotificationsEnabled,
		&bi, &effBI,
		&rs.svc.IsProblem, &rs.svc.IsImpact, &sources, &impacts,
		&rs.svc.BPRule, &rs.svc.BPExplanation, &rs.svc.CheckCommand, &rs.svc.EventHandler, &rs.svc.EventHandlerEnabled, &activeMods,
		&rs.svc.Notes, &rs.svc.NotesURL, &rs.svc.ActionURL, &rs.svc.IconImage, &rs.svc.IconImageAlt, &rs.svc.Coords2D,
		&rs.svc.SchedulerName, &cv, &rs.svc.UpdatedAt,
		&lastState, &rs.svc.EventID, &rs.svc.LastEventID, &rs.svc.ProblemID, &rs.svc.LastProblemID,
		&rs.svc.CheckType, &rs.svc.AckType, &rs.svc.AckAuthor, &rs.svc.AckComment, &rs.svc.ModifiedAttributes,
		&stateTimes, &rs.svc.CheckSource, &rs.svc.NotificationID,
	)
	if err != nil {
		return rs, err
	}
	rs.svc.State = domain.ServiceState(state)
	rs.svc.StateType = domain.StateType(stType)
	copy(rs.svc.StateTimes[:], stateTimes)
	rs.svc.LastHardState = domain.ServiceState(lastHard)
	rs.svc.LastState = domain.ServiceState(lastState)
	rs.svc.BusinessImpact = domain.BusinessImpact(bi)
	rs.svc.EffectiveBusinessImpact = domain.BusinessImpact(effBI)
	if err := unmarshalJSONB(sgroups, &rs.svc.ServiceGroups); err != nil {
		return rs, fmt.Errorf("decode service %s/%s service_groups: %w", rs.svc.HostName, rs.svc.Description, err)
	}
	if err := unmarshalJSONB(perf, &rs.svc.Perfdata); err != nil {
		return rs, fmt.Errorf("decode service %s/%s perfdata: %w", rs.svc.HostName, rs.svc.Description, err)
	}
	if err := unmarshalJSONB(hist, &rs.svc.StateHistory); err != nil {
		return rs, fmt.Errorf("decode service %s/%s state_history: %w", rs.svc.HostName, rs.svc.Description, err)
	}
	if err := unmarshalJSONB(sources, &rs.svc.SourceProblems); err != nil {
		return rs, fmt.Errorf("decode service %s/%s source_problems: %w", rs.svc.HostName, rs.svc.Description, err)
	}
	if err := unmarshalJSONB(impacts, &rs.svc.Impacts); err != nil {
		return rs, fmt.Errorf("decode service %s/%s impacts: %w", rs.svc.HostName, rs.svc.Description, err)
	}
	if err := unmarshalJSONB(activeMods, &rs.svc.ActiveModulations); err != nil {
		return rs, fmt.Errorf("decode service %s/%s active_modulations: %w", rs.svc.HostName, rs.svc.Description, err)
	}
	if err := unmarshalJSONB(cv, &rs.svc.CustomVars); err != nil {
		return rs, fmt.Errorf("decode service %s/%s custom_vars: %w", rs.svc.HostName, rs.svc.Description, err)
	}
	return rs, nil
}

func hydrateServicesLongOutputs(ctx context.Context, q rowQuerier, codec *outputcodec.Codec, raw []rawServiceRow) ([]domain.ServiceStatus, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var needIDs []int32
	for i := range raw {
		if len(raw[i].blob) > 0 && raw[i].dictID > 0 {
			if codec == nil {
				return nil, fmt.Errorf("decode service %s/%s long_output: output codec unavailable for dict %d", raw[i].svc.HostName, raw[i].svc.Description, raw[i].dictID)
			}
			needIDs = append(needIDs, raw[i].dictID)
		}
	}
	if len(needIDs) > 0 {
		if err := fetchMissingDictsQ(ctx, q, codec, needIDs); err != nil {
			return nil, err
		}
	}
	out := make([]domain.ServiceStatus, len(raw))
	for i := range raw {
		svc := raw[i].svc
		if len(raw[i].blob) > 0 {
			if codec == nil {
				return nil, fmt.Errorf("decode service %s/%s long_output: output codec unavailable for dict %d", svc.HostName, svc.Description, raw[i].dictID)
			}
			decoded, err := codec.Decode(ctx, raw[i].dictID, raw[i].blob)
			raw[i].blob = nil
			if err != nil {
				return nil, fmt.Errorf("decode service %s/%s long_output (dict %d): %w", svc.HostName, svc.Description, raw[i].dictID, err)
			}
			svc.LongOutput = decoded
		}
		out[i] = svc
	}
	return out, nil
}

func scanServiceRawWithBox(box *cryptobox.Box) func(pgx.Row) (rawServiceRow, error) {
	return func(row pgx.Row) (rawServiceRow, error) {
		rs, err := scanServiceRaw(row)
		if err != nil {
			return rs, err
		}
		rs.svc.AckComment = box.DecryptOrPlaceholder(rs.svc.AckComment, "service_states|"+rs.svc.HostName+"|"+rs.svc.Description+"|ack_comment")
		return rs, nil
	}
}

func scanServicesFromQuery(ctx context.Context, q rowQuerier, codec *outputcodec.Codec, box *cryptobox.Box, rows pgx.Rows) ([]domain.ServiceStatus, error) {
	raw, err := scanRows(rows, scanServiceRawWithBox(box))
	if err != nil {
		return nil, err
	}
	return hydrateServicesLongOutputs(ctx, q, codec, raw)
}

// UpsertServiceStatus writes both hot runtime state and cold metadata atomically.
// If a cached output dictionary was pruned mid-flight (PG 23503 FK violation), it evicts
// the stale codec cache entry and retries once cleanly.
func (s *Store) UpsertServiceStatus(ctx context.Context, svc domain.ServiceStatus) error {
	metaArgs := serviceMetadataArgs(svc)
	for attempt := range 2 {
		hotArgs, err := serviceHotArgs(ctx, s, svc, 0, 0, nil)
		if err != nil {
			return err
		}
		var rawFK error
		err = s.inTx(ctx, func(tx pgx.Tx) error {
			tag, execErr := tx.Exec(ctx, serviceHotUpsertSQL, hotArgs...)
			if execErr != nil {
				if isLongOutputDictFKViolation(execErr) {
					rawFK = execErr
				}
				return execErr
			}
			if tag.RowsAffected() > 0 {
				if _, execErr := tx.Exec(ctx, serviceMetadataUpsertSQL, metaArgs...); execErr != nil {
					return execErr
				}
			}
			return nil
		})
		if err != nil {
			if rawFK != nil {
				if id, ok := hotArgs[9].(pgtype.Int4); ok && id.Valid && id.Int32 > 0 && s.outputCodec != nil {
					s.outputCodec.EvictDictionary(id.Int32)
				}
				if attempt == 0 {
					continue
				}
				return fmt.Errorf("%w: %w", store.ErrLongOutputDesync, rawFK)
			}
			return err
		}
		return nil
	}
	return store.ErrLongOutputDesync
}

func (s *Store) SyncSchedulerState(ctx context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	return s.SyncSchedulerStateFenced(ctx, schedulerName, 0, hosts, services)
}

func collectHotDictIDs(hostHot, svcHot [][]any) []int32 {
	var ids []int32
	for _, a := range hostHot {
		if len(a) > 8 {
			if id, ok := a[8].(pgtype.Int4); ok && id.Valid && id.Int32 > 0 {
				ids = append(ids, id.Int32)
			}
		}
	}
	for _, a := range svcHot {
		if len(a) > 9 {
			if id, ok := a[9].(pgtype.Int4); ok && id.Valid && id.Int32 > 0 {
				ids = append(ids, id.Int32)
			}
		}
	}
	return ids
}

// SyncSchedulerStateFenced atomically synchronizes a Scheduler's host/service inventory
// guarded by monotonic scheduler_epoch fencing so stale/zombie Schedulers cannot regress
// newer state or delete rows owned by a newer epoch.
func (s *Store) SyncSchedulerStateFenced(ctx context.Context, schedulerName string, epoch int64, hosts []domain.HostStatus, services []domain.ServiceStatus) error {
	for attempt := range 2 {
		sortedHosts, hostHot, sortedSvcs, svcHot, err := preEncodeSyncState(ctx, s, schedulerName, epoch, 0, hosts, nil, services, nil)
		if err != nil {
			return err
		}
		var rawFK error
		err = s.inTx(ctx, func(tx pgx.Tx) error {
			txErr := syncSchedulerStatePreparedTx(ctx, tx, schedulerName, epoch, 0, sortedHosts, hostHot, sortedSvcs, svcHot)
			if isLongOutputDictFKViolation(txErr) {
				rawFK = txErr
			}
			return txErr
		})
		if err != nil {
			if rawFK != nil {
				if _, evictErr := s.evictMissingDicts(ctx, collectHotDictIDs(hostHot, svcHot)); evictErr != nil {
					return mapPGError(evictErr)
				}
				if attempt == 0 {
					continue
				}
				return fmt.Errorf("%w: %w", store.ErrLongOutputDesync, rawFK)
			}
			return err
		}
		return nil
	}
	return store.ErrLongOutputDesync
}

func preEncodeSyncState(
	ctx context.Context,
	codecStore *Store,
	schedulerName string,
	epoch, brokSeq int64,
	hosts []domain.HostStatus,
	hostSidecars []domain.LongOutputSidecar,
	services []domain.ServiceStatus,
	svcSidecars []domain.LongOutputSidecar,
) ([]domain.HostStatus, [][]any, []domain.ServiceStatus, [][]any, error) {
	type hEntry struct {
		h  domain.HostStatus
		sc *preEncodedLongOutput
	}
	hEntries := make([]hEntry, len(hosts))
	hasHSC := len(hostSidecars) == len(hosts)
	for i, h := range hosts {
		h.SchedulerName = schedulerName
		var sc *preEncodedLongOutput
		if hasHSC && hostSidecars[i].Mode != "" {
			sc = &preEncodedLongOutput{
				mode:   hostSidecars[i].Mode,
				dictID: hostSidecars[i].DictID,
				sha256: hostSidecars[i].SHA256,
				blob:   hostSidecars[i].Blob,
			}
		}
		hEntries[i] = hEntry{h: h, sc: sc}
	}
	sort.Slice(hEntries, func(i, j int) bool { return hEntries[i].h.Name < hEntries[j].h.Name })

	sortedHosts := make([]domain.HostStatus, len(hEntries))
	hostHot := make([][]any, len(hEntries))
	for i, he := range hEntries {
		sortedHosts[i] = he.h
		args, err := hostHotArgs(ctx, codecStore, he.h, epoch, brokSeq, he.sc)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		hostHot[i] = args
	}

	type sEntry struct {
		s  domain.ServiceStatus
		sc *preEncodedLongOutput
	}
	sEntries := make([]sEntry, len(services))
	hasSSC := len(svcSidecars) == len(services)
	for i, svc := range services {
		svc.SchedulerName = schedulerName
		var sc *preEncodedLongOutput
		if hasSSC && svcSidecars[i].Mode != "" {
			sc = &preEncodedLongOutput{
				mode:   svcSidecars[i].Mode,
				dictID: svcSidecars[i].DictID,
				sha256: svcSidecars[i].SHA256,
				blob:   svcSidecars[i].Blob,
			}
		}
		sEntries[i] = sEntry{s: svc, sc: sc}
	}
	sort.Slice(sEntries, func(i, j int) bool {
		if sEntries[i].s.HostName != sEntries[j].s.HostName {
			return sEntries[i].s.HostName < sEntries[j].s.HostName
		}
		return sEntries[i].s.Description < sEntries[j].s.Description
	})

	sortedSvcs := make([]domain.ServiceStatus, len(sEntries))
	svcHot := make([][]any, len(sEntries))
	for i, se := range sEntries {
		sortedSvcs[i] = se.s
		args, err := serviceHotArgs(ctx, codecStore, se.s, epoch, brokSeq, se.sc)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		svcHot[i] = args
	}
	return sortedHosts, hostHot, sortedSvcs, svcHot, nil
}

func syncSchedulerStatePreparedTx(
	ctx context.Context,
	tx pgx.Tx,
	schedulerName string,
	epoch, brokSeq int64,
	sortedHosts []domain.HostStatus,
	hostHot [][]any,
	sortedSvcs []domain.ServiceStatus,
	svcHot [][]any,
) error {
	if schedulerName != "" && epoch > 0 {
		var cursorEpoch int64
		err := tx.QueryRow(ctx,
			"SELECT scheduler_epoch FROM brok_cursors WHERE scheduler_name = $1 FOR UPDATE",
			schedulerName,
		).Scan(&cursorEpoch)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var maxStateEpoch int64
		if err := tx.QueryRow(ctx, `
			SELECT GREATEST(
				COALESCE((SELECT MAX(scheduler_epoch) FROM host_states WHERE scheduler_name = $1), 0),
				COALESCE((SELECT MAX(scheduler_epoch) FROM service_states WHERE scheduler_name = $1), 0)
			)
		`, schedulerName).Scan(&maxStateEpoch); err != nil {
			return err
		}
		if max(cursorEpoch, maxStateEpoch) > epoch {
			return store.ErrStaleEpoch
		}
	}

	const batchChunk = 500
	for start := 0; start < len(sortedHosts); start += batchChunk {
		end := min(start+batchChunk, len(sortedHosts))
		batch := &pgx.Batch{}
		for i := start; i < end; i++ {
			batch.Queue(hostHotUpsertSQL, hostHot[i]...)
		}
		br := tx.SendBatch(ctx, batch)
		var metaIdx []int
		for i := start; i < end; i++ {
			tag, execErr := br.Exec()
			if execErr != nil {
				_ = br.Close()
				return execErr
			}
			if tag.RowsAffected() > 0 {
				metaIdx = append(metaIdx, i)
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
		if len(metaIdx) > 0 {
			metaBatch := &pgx.Batch{}
			for _, i := range metaIdx {
				metaBatch.Queue(hostMetadataUpsertSQL, hostMetadataArgs(sortedHosts[i])...)
			}
			mbr := tx.SendBatch(ctx, metaBatch)
			for range metaIdx {
				if _, execErr := mbr.Exec(); execErr != nil {
					_ = mbr.Close()
					return execErr
				}
			}
			if err := mbr.Close(); err != nil {
				return err
			}
		}
	}

	for start := 0; start < len(sortedSvcs); start += batchChunk {
		end := min(start+batchChunk, len(sortedSvcs))
		batch := &pgx.Batch{}
		for i := start; i < end; i++ {
			batch.Queue(serviceHotUpsertSQL, svcHot[i]...)
		}
		br := tx.SendBatch(ctx, batch)
		var metaIdx []int
		for i := start; i < end; i++ {
			tag, execErr := br.Exec()
			if execErr != nil {
				_ = br.Close()
				return execErr
			}
			if tag.RowsAffected() > 0 {
				metaIdx = append(metaIdx, i)
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
		if len(metaIdx) > 0 {
			metaBatch := &pgx.Batch{}
			for _, i := range metaIdx {
				metaBatch.Queue(serviceMetadataUpsertSQL, serviceMetadataArgs(sortedSvcs[i])...)
			}
			mbr := tx.SendBatch(ctx, metaBatch)
			for range metaIdx {
				if _, execErr := mbr.Exec(); execErr != nil {
					_ = mbr.Close()
					return execErr
				}
			}
			if err := mbr.Close(); err != nil {
				return err
			}
		}
	}

	if schedulerName != "" {
		if len(sortedHosts) == 0 {
			if _, err := tx.Exec(ctx, "DELETE FROM host_states WHERE scheduler_name = $1 AND scheduler_epoch <= $2", schedulerName, epoch); err != nil {
				return err
			}
		} else {
			hostNames := make([]string, len(sortedHosts))
			for i, h := range sortedHosts {
				hostNames[i] = textenc.SanitizeUTF8(h.Name)
			}
			if _, err := tx.Exec(ctx, `
				DELETE FROM host_states hs
				WHERE hs.scheduler_name = $1
				  AND hs.scheduler_epoch <= $2
				  AND NOT EXISTS (SELECT 1 FROM UNNEST($3::text[]) AS t(name) WHERE t.name = hs.name)
			`, schedulerName, epoch, hostNames); err != nil {
				return err
			}
		}

		if len(sortedSvcs) == 0 {
			if _, err := tx.Exec(ctx, "DELETE FROM service_states WHERE scheduler_name = $1 AND scheduler_epoch <= $2", schedulerName, epoch); err != nil {
				return err
			}
		} else {
			svcHosts := make([]string, len(sortedSvcs))
			svcDescs := make([]string, len(sortedSvcs))
			for i, svc := range sortedSvcs {
				svcHosts[i] = textenc.SanitizeUTF8(svc.HostName)
				svcDescs[i] = textenc.SanitizeUTF8(svc.Description)
			}
			if _, err := tx.Exec(ctx, `
				DELETE FROM service_states ss
				WHERE ss.scheduler_name = $1
				  AND ss.scheduler_epoch <= $2
				  AND NOT EXISTS (
				      SELECT 1 FROM UNNEST($3::text[], $4::text[]) AS t(host_name, description)
				      WHERE t.host_name = ss.host_name AND t.description = ss.description
				  )
			`, schedulerName, epoch, svcHosts, svcDescs); err != nil {
				return err
			}
		}

		if epoch > 0 {
			if _, err := tx.Exec(ctx, `
				INSERT INTO brok_cursors (scheduler_name, scheduler_epoch, last_seq, updated_at)
				VALUES ($1, $2, $3, NOW())
				ON CONFLICT (scheduler_name) DO UPDATE SET
					scheduler_epoch = EXCLUDED.scheduler_epoch,
					last_seq = CASE
						WHEN EXCLUDED.scheduler_epoch > brok_cursors.scheduler_epoch THEN EXCLUDED.last_seq
						ELSE GREATEST(brok_cursors.last_seq, EXCLUDED.last_seq)
					END,
					updated_at = NOW()
				WHERE EXCLUDED.scheduler_epoch >= brok_cursors.scheduler_epoch
			`, schedulerName, epoch, brokSeq); err != nil {
				return err
			}
		}
	}
	return nil
}

// visibilityCondition limits rows to those about allowed hosts, their services, or allowed
// services. It returns "" when both lists are nil: nothing is hidden.
func visibilityCondition(hostCol, serviceCol string, hosts []string, services []domain.ServiceKey, arg func(any) string) string {
	if hosts == nil && services == nil {
		return ""
	}
	var either []string
	if len(hosts) > 0 {
		names := make([]string, len(hosts))
		for i, h := range hosts {
			names[i] = textenc.SanitizeUTF8(h)
		}
		either = append(either, hostCol+" = ANY("+arg(names)+"::text[])")
	}
	if len(services) > 0 {
		names, descs := make([]string, len(services)), make([]string, len(services))
		for i, k := range services {
			names[i], descs[i] = textenc.SanitizeUTF8(k.HostName), textenc.SanitizeUTF8(k.Description)
		}
		either = append(either, "("+hostCol+", "+serviceCol+") IN (SELECT * FROM unnest("+arg(names)+"::text[], "+arg(descs)+"::text[]))")
	}
	if len(either) == 0 {
		return "FALSE"
	}
	return "(" + strings.Join(either, " OR ") + ")"
}

func buildServiceFilterWhere(f store.ServiceFilter) (string, []any, bool) {
	var conds []string
	var args []any
	needsMeta := false
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	pg := textenc.SanitizeUTF8
	if f.State != "" {
		if st, ok := domain.ParseServiceState(f.State); ok {
			conds = append(conds, "ss.state = "+arg(int(st)))
		}
	}
	if f.HostName != "" {
		conds = append(conds, "ss.host_name = "+arg(pg(f.HostName)))
	}
	if f.Realm != "" {
		conds = append(conds, "ss.realm = "+arg(pg(f.Realm)))
	}
	if f.HostGroup != "" {
		conds = append(conds, "ss.host_name IN (SELECT hm_hg.name FROM host_metadata hm_hg WHERE hm_hg.host_groups @> "+arg(mustJSON([]string{pg(f.HostGroup)}, "[]"))+"::jsonb)")
	}
	if f.ServiceGroup != "" {
		needsMeta = true
		conds = append(conds, "sm.service_groups @> "+arg(mustJSON([]string{pg(f.ServiceGroup)}, "[]"))+"::jsonb")
	}
	if cond := visibilityCondition("ss.host_name", "ss.description", f.AllowedHosts, f.AllowedServices, arg); cond != "" {
		conds = append(conds, cond)
	}
	if f.BPOnly {
		conds = append(conds, "ss.has_bp_rule = TRUE")
	}
	if f.Problem {
		conds = append(conds, "ss.state IN (1, 2, 3)")
	}
	if f.Unhandled {
		conds = append(conds, "ss.is_problem = TRUE AND ss.state IN (1, 2, 3) AND ss.acknowledged = FALSE AND ss.in_downtime = FALSE")
	}
	conds = appendFacetConds(conds, "ss.", f.StateType, f.Flapping, f.InDowntime, f.Acknowledged, f.ChecksDisabled, f.NotificationsDisabled, arg)
	if f.Query != "" {
		p := arg(escapeLikePattern(pg(f.Query)))
		// Split metadata trigram search from hot output search via UNION so PostgreSQL uses
		// Bitmap Index Scans on service_metadata GIN pg_trgm indexes instead of a full join scan.
		conds = append(conds, fmt.Sprintf(
			`(ss.host_name, ss.description) IN (SELECT sm_q.host_name, sm_q.description FROM service_metadata sm_q WHERE sm_q.host_name ILIKE %s ESCAPE '\' OR sm_q.description ILIKE %s ESCAPE '\' UNION SELECT ss_q.host_name, ss_q.description FROM service_states ss_q WHERE ss_q.output ILIKE %s ESCAPE '\')`,
			p, p, p,
		))
	}
	if len(conds) == 0 {
		return "", args, needsMeta
	}
	return " WHERE " + strings.Join(conds, " AND "), args, needsMeta
}

const serviceSeverityExpr = "CASE ss.state WHEN 2 THEN 4 WHEN 1 THEN 3 WHEN 3 THEN 2 WHEN 0 THEN 1 ELSE 0 END"

func serviceStateSeverity(st domain.ServiceState) int {
	switch st {
	case domain.ServiceCritical:
		return 4
	case domain.ServiceWarning:
		return 3
	case domain.ServiceUnknown:
		return 2
	case domain.ServiceOK:
		return 1
	default:
		return 0
	}
}

func serviceOrderSQL(sortBy string) string {
	switch store.NormalizeSort(sortBy) {
	case "impact":
		return " ORDER BY ss.effective_business_impact DESC, ss.state DESC, ss.host_name ASC, ss.description ASC"
	case "state":
		return " ORDER BY " + serviceSeverityExpr + " DESC, ss.effective_business_impact DESC, ss.host_name ASC, ss.description ASC"
	default:
		return " ORDER BY ss.host_name ASC, ss.description ASC"
	}
}

func identityHydrateServices(_ context.Context, _ rowQuerier, _ *outputcodec.Codec, rows []domain.ServiceStatus) ([]domain.ServiceStatus, error) {
	return rows, nil
}

func (s *Store) ListServices(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, error) {
	where, args, _ := buildServiceFilterWhere(f)
	if f.CompactExport {
		sql, args := appendLimit("SELECT "+serviceCompactExportCols+serviceFromSQL+where+serviceOrderSQL(f.Sort), args, f.Limit, f.Offset)
		out, err := queryRows(ctx, s.pool, scanServiceCompactExport(), sql, args...)
		return out, mapPGError(err)
	}
	if f.StatesOnly {
		sql, args := appendLimit("SELECT "+serviceSummaryCols+serviceFromSQL+where+serviceOrderSQL(f.Sort), args, f.Limit, f.Offset)
		out, err := queryRows(ctx, s.pool, scanServiceSummary(), sql, args...)
		return out, mapPGError(err)
	}
	sql, args := appendLimit("SELECT "+serviceCols(f.OmitLongOutput)+serviceFromSQL+where+serviceOrderSQL(f.Sort), args, f.Limit, f.Offset)
	out, _, err := readPage(ctx, s, pageQuery{sql: sql, args: args, codec: s.outputCodec}, scanServiceRawWithBox(s.crypto), hydrateServicesLongOutputs)
	return out, err
}

func serviceCountSQL(where string, needsMeta bool) string {
	if needsMeta {
		return "SELECT COUNT(*)::INT" + serviceFromSQL + where
	}
	return "SELECT COUNT(*)::INT FROM service_states ss" + where
}

func buildServiceHasMoreSQL(where string, needsMeta bool, args []any, maxRows int) (string, []any) {
	outArgs := append([]any(nil), args...)
	outArgs = append(outArgs, max(maxRows, 0))
	from := " FROM service_states ss"
	if needsMeta {
		from = serviceFromSQL
	}
	return fmt.Sprintf("SELECT EXISTS (SELECT 1%s%s LIMIT 1 OFFSET $%d)", from, where, len(outArgs)), outArgs
}

// HasMoreServicesThan implements store.ExportTruncatedProber via a bounded LIMIT 1 OFFSET maxRows
// existence probe instead of an unbounded COUNT(*).
func (s *Store) HasMoreServicesThan(ctx context.Context, f store.ServiceFilter, maxRows int) (bool, error) {
	where, whereArgs, needsMeta := buildServiceFilterWhere(f)
	sql, args := buildServiceHasMoreSQL(where, needsMeta, whereArgs, maxRows)
	var exists bool
	if err := s.pool.QueryRow(ctx, sql, args...).Scan(&exists); err != nil {
		return false, mapPGError(err)
	}
	return exists, nil
}

// ListServicesPage reads a page and the exact total in the same snapshot.
func (s *Store) ListServicesPage(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, int, error) {
	where, whereArgs, needsMeta := buildServiceFilterWhere(f)
	q := pageQuery{countSQL: serviceCountSQL(where, needsMeta), countArgs: whereArgs, offset: max(f.Offset, 0)}
	if f.CompactExport {
		q.sql, q.args = appendLimit("SELECT "+serviceCompactExportCols+serviceFromSQL+where+serviceOrderSQL(f.Sort), whereArgs, f.Limit, f.Offset)
		return readPage(ctx, s, q, scanServiceCompactExport(), identityHydrateServices)
	}
	q.codec = s.outputCodec
	q.sql, q.args = appendLimit("SELECT "+serviceCols(f.OmitLongOutput)+serviceFromSQL+where+serviceOrderSQL(f.Sort), whereArgs, f.Limit, f.Offset)
	return readPage(ctx, s, q, scanServiceRawWithBox(s.crypto), hydrateServicesLongOutputs)
}

func buildServiceKeysetSQL(f store.ServiceFilter, sortKey, baseWhere string, baseArgs []any, hasCursor bool, cur store.ServiceCursor) (string, []any) {
	args := append([]any(nil), baseArgs...)
	cols := serviceCols(f.OmitLongOutput)
	if f.CompactExport {
		cols = serviceCompactExportCols
	}

	if !hasCursor || sortKey == "name" {
		pageWhere := baseWhere
		if hasCursor {
			hIdx := len(args) + 1
			dIdx := len(args) + 2
			args = append(args, cur.HostName, cur.Description)
			pageWhere = appendWhereCond(pageWhere, fmt.Sprintf("(ss.host_name, ss.description) > ($%d, $%d)", hIdx, dIdx))
		}
		sql := "SELECT " + cols + serviceFromSQL + pageWhere + serviceOrderSQL(sortKey)
		if f.Limit > 0 {
			return appendLimit(sql, args, f.Limit+1, 0)
		}
		return sql, args
	}

	// Mixed-direction keyset pagination (impact DESC / state DESC / (host_name, description) ASC):
	// 3 mutually exclusive equality-constrained branches wrapped in UNION ALL for O(log N + limit) seeks.
	var b1, b2, b3, orderIn, orderOut string
	if sortKey == "impact" {
		biIdx := len(args) + 1
		stIdx := len(args) + 2
		hIdx := len(args) + 3
		dIdx := len(args) + 4
		args = append(args, cur.Impact, cur.State, cur.HostName, cur.Description)
		b1 = fmt.Sprintf("ss.effective_business_impact = $%d AND ss.state = $%d AND (ss.host_name, ss.description) > ($%d, $%d)", biIdx, stIdx, hIdx, dIdx)
		b2 = fmt.Sprintf("ss.effective_business_impact = $%d AND ss.state < $%d", biIdx, stIdx)
		b3 = fmt.Sprintf("ss.effective_business_impact < $%d", biIdx)
		orderIn = " ORDER BY ss.effective_business_impact DESC, ss.state DESC, ss.host_name ASC, ss.description ASC"
		orderOut = " ORDER BY u.effective_business_impact DESC, u.state DESC, u.host_name ASC, u.description ASC"
	} else {
		sevIdx := len(args) + 1
		biIdx := len(args) + 2
		hIdx := len(args) + 3
		dIdx := len(args) + 4
		args = append(args, serviceStateSeverity(domain.ServiceState(cur.State)), cur.Impact, cur.HostName, cur.Description)
		b1 = fmt.Sprintf("("+serviceSeverityExpr+") = $%d AND ss.effective_business_impact = $%d AND (ss.host_name, ss.description) > ($%d, $%d)", sevIdx, biIdx, hIdx, dIdx)
		b2 = fmt.Sprintf("("+serviceSeverityExpr+") = $%d AND ss.effective_business_impact < $%d", sevIdx, biIdx)
		b3 = fmt.Sprintf("("+serviceSeverityExpr+") < $%d", sevIdx)
		orderIn = " ORDER BY " + serviceSeverityExpr + " DESC, ss.effective_business_impact DESC, ss.host_name ASC, ss.description ASC"
		orderOut = " ORDER BY (CASE u.state WHEN 2 THEN 4 WHEN 1 THEN 3 WHEN 3 THEN 2 WHEN 0 THEN 1 ELSE 0 END) DESC, u.effective_business_impact DESC, u.host_name ASC, u.description ASC"
	}

	limitSQL := ""
	if f.Limit > 0 {
		args = append(args, f.Limit+1)
		limitSQL = fmt.Sprintf(" LIMIT $%d", len(args))
	}
	branch := func(cond string) string {
		return "(SELECT " + cols + serviceFromSQL + appendWhereCond(baseWhere, cond) + orderIn + limitSQL + ")"
	}
	sql := "SELECT * FROM (" + branch(b1) + " UNION ALL " + branch(b2) + " UNION ALL " + branch(b3) + ") u" + orderOut + limitSQL
	return sql, args
}

// ListServicesKeyset performs O(log N + limit) cursor-based pagination over service_states + service_metadata.
// The total is exact and comes from the same snapshot as the page, or is -1 when f.SkipCount is set.
func (s *Store) ListServicesKeyset(ctx context.Context, f store.ServiceFilter) ([]domain.ServiceStatus, string, int, error) {
	where, whereArgs, needsMeta := buildServiceFilterWhere(f)
	sortKey := store.NormalizeSort(f.Sort)
	var cur store.ServiceCursor
	if f.Cursor != "" {
		var err error
		if cur, err = store.DecodeServiceCursor(f.Cursor, sortKey); err != nil {
			return nil, "", 0, err
		}
		cur.HostName = textenc.SanitizeUTF8(cur.HostName)
		cur.Description = textenc.SanitizeUTF8(cur.Description)
	}
	var q pageQuery
	q.sql, q.args = buildServiceKeysetSQL(f, sortKey, where, whereArgs, f.Cursor != "", cur)
	if !f.SkipCount {
		q.countSQL, q.countArgs = serviceCountSQL(where, needsMeta), whereArgs
	}
	var (
		out   []domain.ServiceStatus
		total int
		err   error
	)
	if f.CompactExport {
		out, total, err = readPage(ctx, s, q, scanServiceCompactExport(), identityHydrateServices)
	} else {
		if !f.OmitLongOutput {
			q.codec = s.outputCodec
		}
		out, total, err = readPage(ctx, s, q, scanServiceRawWithBox(s.crypto), hydrateServicesLongOutputs)
	}
	if err != nil {
		return nil, "", 0, err
	}
	out, next := store.CutPage(out, f.Limit, func(svc *domain.ServiceStatus) string { return store.EncodeServiceCursor(sortKey, svc) })
	return out, next, total, nil
}

func (s *Store) GetService(ctx context.Context, hostName, desc string) (*domain.ServiceStatus, error) {
	pg := textenc.SanitizeUTF8
	rs, err := scanServiceRawWithBox(s.crypto)(s.pool.QueryRow(ctx, "SELECT "+serviceSelectCols+serviceFromSQL+" WHERE ss.host_name = $1 AND ss.description = $2", pg(hostName), pg(desc)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, mapPGError(err)
	}
	out, err := hydrateServicesLongOutputs(ctx, s.pool, s.outputCodec, []rawServiceRow{rs})
	if err != nil {
		return nil, mapPGError(err)
	}
	return &out[0], nil
}

// GetServicesByKeys fetches multiple services in a single SQL query using UNNEST,
// deduplicating input keys and returning matches ordered by (host_name ASC, description ASC).
func (s *Store) GetServicesByKeys(ctx context.Context, keys []domain.ServiceKey, omitLongOutput bool) ([]domain.ServiceStatus, error) {
	if len(keys) == 0 {
		return nil, ctx.Err()
	}
	pg := textenc.SanitizeUTF8
	seen := make(map[domain.ServiceKey]struct{}, len(keys))
	hNames := make([]string, 0, len(keys))
	descs := make([]string, 0, len(keys))
	for _, k := range keys {
		clean := domain.ServiceKey{HostName: pg(k.HostName), Description: pg(k.Description)}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		hNames = append(hNames, clean.HostName)
		descs = append(descs, clean.Description)
	}
	rows, err := s.pool.Query(ctx,
		"SELECT "+serviceCols(omitLongOutput)+serviceFromSQL+
			" JOIN UNNEST($1::text[], $2::text[]) AS req(h, d) ON ss.host_name = req.h AND ss.description = req.d"+
			" ORDER BY ss.host_name ASC, ss.description ASC",
		hNames, descs,
	)
	if err != nil {
		return nil, mapPGError(err)
	}
	var codec *outputcodec.Codec
	if !omitLongOutput {
		codec = s.outputCodec
	}
	out, err := scanServicesFromQuery(ctx, s.pool, codec, s.crypto, rows)
	return out, mapPGError(err)
}

// ListRootProblemsPage implements store.StateStore.
func (s *Store) ListRootProblemsPage(ctx context.Context, f store.ProblemFilter) ([]store.ProblemSummary, int, error) {
	f = f.Normalized()
	if f.Query != "" && f.Redact != nil {
		out, total, err := s.searchRedactedProblems(ctx, f)
		return out, total, mapPGError(err)
	}
	var (
		out   []store.ProblemSummary
		total int
	)
	err := s.inReadOnlyTx(ctx, func(tx pgx.Tx) error {
		hostWhere, svcWhere, args := rootProblemWheres(f)
		if err := tx.QueryRow(ctx, "SELECT (SELECT COUNT(*) FROM host_states hs WHERE "+hostWhere+
			")::INT + (SELECT COUNT(*) FROM service_states ss WHERE "+svcWhere+")::INT", args...).Scan(&total); err != nil {
			return err
		}
		if f.Offset >= total {
			out = []store.ProblemSummary{}
			return nil
		}
		var err error
		out, err = rootProblemsQ(ctx, tx, f)
		return err
	})
	return out, total, mapPGError(err)
}

// searchRedactedProblems reads every problem that contains the query, and keeps those in which it
// can still be seen once the output is redacted. Impacts JSONB is decoded only for the returned page.
func (s *Store) searchRedactedProblems(ctx context.Context, f store.ProblemFilter) ([]store.ProblemSummary, int, error) {
	all := f
	all.Limit, all.Offset = 0, 0
	out, total, query := []store.ProblemSummary{}, 0, strings.ToLower(f.Query)
	err := scanRootProblems(ctx, s.pool, all, func(p *store.ProblemSummary, impactsRaw []byte) error {
		if !f.MatchesText(query, p.HostName, p.ServiceDesc, p.State, p.Realm, p.Output) {
			return nil
		}
		if total >= f.Offset && len(out) < f.Limit {
			if err := unmarshalJSONB(impactsRaw, &p.Impacts); err != nil {
				return fmt.Errorf("decode root problem impacts: %w", err)
			}
			out = append(out, *p)
		}
		total++
		return nil
	})
	return out, total, err
}

// rootProblemWheres returns the conditions on host_states hs and service_states ss, which share
// their arguments.
func rootProblemWheres(f store.ProblemFilter) (hostWhere, svcWhere string, args []any) {
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	pg := textenc.SanitizeUTF8
	hosts := []string{"hs.is_problem = TRUE", "hs.state IN (1, 2)"}
	svcs := []string{"ss.is_problem = TRUE", "ss.state IN (1, 2, 3)"}
	if f.Realm != "" {
		p := arg(pg(f.Realm))
		hosts = append(hosts, "LOWER(hs.realm) = LOWER("+p+"::TEXT)")
		svcs = append(svcs, "LOWER(ss.realm) = LOWER("+p+"::TEXT)")
	}
	if f.Query != "" {
		p := arg(escapeLikePattern(pg(f.Query)))
		hosts = append(hosts, fmt.Sprintf(`(hs.name ILIKE %[1]s ESCAPE '\' OR hs.realm ILIKE %[1]s ESCAPE '\' OR CASE hs.state WHEN 1 THEN 'DOWN' ELSE 'UNREACHABLE' END ILIKE %[1]s ESCAPE '\' OR hs.output ILIKE %[1]s ESCAPE '\')`, p))
		svcs = append(svcs, fmt.Sprintf(`(ss.host_name ILIKE %[1]s ESCAPE '\' OR ss.description ILIKE %[1]s ESCAPE '\' OR ss.realm ILIKE %[1]s ESCAPE '\' OR CASE ss.state WHEN 1 THEN 'WARNING' WHEN 2 THEN 'CRITICAL' ELSE 'UNKNOWN' END ILIKE %[1]s ESCAPE '\' OR ss.output ILIKE %[1]s ESCAPE '\')`, p))
	}
	if f.State != "" {
		p := arg(strings.ToUpper(pg(f.State)))
		hosts = append(hosts, "CASE hs.state WHEN 1 THEN 'DOWN' ELSE 'UNREACHABLE' END = "+p+"::TEXT")
		svcs = append(svcs, "CASE ss.state WHEN 1 THEN 'WARNING' WHEN 2 THEN 'CRITICAL' ELSE 'UNKNOWN' END = "+p+"::TEXT")
	}
	if f.UnhandledOnly {
		hosts = append(hosts, "NOT hs.acknowledged", "NOT hs.in_downtime")
		svcs = append(svcs, "NOT ss.acknowledged", "NOT ss.in_downtime")
	}
	if cond := visibilityCondition("hs.name", "''", f.AllowedHosts, f.AllowedServices, arg); cond != "" {
		hosts = append(hosts, cond)
	}
	if cond := visibilityCondition("ss.host_name", "ss.description", f.AllowedHosts, f.AllowedServices, arg); cond != "" {
		svcs = append(svcs, cond)
	}
	return strings.Join(hosts, " AND "), strings.Join(svcs, " AND "), args
}

func rootProblemsQ(ctx context.Context, q rowQuerier, f store.ProblemFilter) ([]store.ProblemSummary, error) {
	out := []store.ProblemSummary{}
	err := scanRootProblems(ctx, q, f, func(p *store.ProblemSummary, impactsRaw []byte) error {
		if err := unmarshalJSONB(impactsRaw, &p.Impacts); err != nil {
			return fmt.Errorf("decode root problem impacts: %w", err)
		}
		out = append(out, *p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// scanRootProblems streams root problems that match f, in the order of store.CompareProblems,
// deferring impacts JSONB decoding to fn so skipped rows avoid allocations and JSON parsing.
// Inner ORDER BY clauses match the partial expression indexes in 0022_root_problems_severity_indexes.sql.
func scanRootProblems(ctx context.Context, q rowQuerier, f store.ProblemFilter, fn func(*store.ProblemSummary, []byte) error) error {
	hostWhere, svcWhere, args := rootProblemWheres(f)
	var inner, outer string
	if f.Limit > 0 {
		args = append(args, f.Limit+f.Offset, f.Limit, f.Offset)
		n := len(args)
		inner = fmt.Sprintf(" LIMIT $%d", n-2)
		outer = fmt.Sprintf(" LIMIT $%d OFFSET $%d", n-1, n)
	}
	// The names sort as Go sorts them, byte by byte, whatever the collation of the database.
	rows, err := q.Query(ctx, `
		SELECT object_type, host_name, service_desc, state_code, state_type, output,
		       business_impact, effective_business_impact, acknowledged, in_downtime,
		       flapping, impacts, problem_started_at, last_check, realm
		FROM (
			(
				SELECT 'host'::TEXT AS object_type, hs.name AS host_name, ''::TEXT AS service_desc,
				       hs.state AS state_code, hs.state_type, hs.output, hs.business_impact, hs.effective_business_impact,
				       hs.acknowledged, hs.in_downtime, hs.flapping, hs.impacts, hs.problem_started_at, hs.last_check, hs.realm,
				       (CASE hs.state WHEN 1 THEN 5 ELSE 3 END) AS severity
				FROM host_states hs
				WHERE `+hostWhere+`
				ORDER BY hs.effective_business_impact DESC, (CASE hs.state WHEN 1 THEN 5 ELSE 3 END) DESC, hs.name COLLATE "C" ASC`+inner+`
			)
			UNION ALL
			(
				SELECT 'service'::TEXT AS object_type, ss.host_name, ss.description AS service_desc,
				       ss.state AS state_code, ss.state_type, ss.output, ss.business_impact, ss.effective_business_impact,
				       ss.acknowledged, ss.in_downtime, ss.flapping, ss.impacts, ss.problem_started_at, ss.last_check, ss.realm,
				       (CASE ss.state WHEN 2 THEN 4 WHEN 3 THEN 2 ELSE 1 END) AS severity
				FROM service_states ss
				WHERE `+svcWhere+`
				ORDER BY ss.effective_business_impact DESC, (CASE ss.state WHEN 2 THEN 4 WHEN 3 THEN 2 ELSE 1 END) DESC, ss.host_name COLLATE "C" ASC, ss.description COLLATE "C" ASC`+inner+`
			)
		) p
		ORDER BY effective_business_impact DESC, severity DESC, host_name COLLATE "C" ASC, service_desc COLLATE "C" ASC`+outer, args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			p          store.ProblemSummary
			objType    string
			stateCode  int
			stateType  int
			bi, effBI  int
			impactsRaw []byte
		)
		if err := rows.Scan(
			&objType, &p.HostName, &p.ServiceDesc, &stateCode, &stateType, &p.Output,
			&bi, &effBI, &p.Acknowledged, &p.InDowntime,
			&p.Flapping, &impactsRaw, &p.ProblemStartedAt, &p.LastCheck, &p.Realm,
		); err != nil {
			return err
		}
		p.ObjectType = domain.ObjectType(objType)
		if p.ObjectType == domain.ObjectHost {
			p.State = domain.HostState(stateCode).String()
		} else {
			p.State = domain.ServiceState(stateCode).String()
		}
		p.StateType = domain.StateType(stateType)
		p.BusinessImpact = domain.BusinessImpact(bi)
		p.EffectiveBusinessImpact = domain.BusinessImpact(effBI)
		if err := fn(&p, impactsRaw); err != nil {
			return err
		}
	}
	return rows.Err()
}

// StorageBackend implements store.StorageBackendProvider.
func (s *Store) StorageBackend() string { return "SQL Database" }

// GetOverview computes cluster counters directly on the hot single tables (no metadata JOIN)
// inside a single RepeatableRead read-only snapshot using COUNT(*) FILTER aggregates and
// guarantees TopImpacts is never nil.
func (s *Store) GetOverview(ctx context.Context) (store.OverviewStats, error) {
	stats := store.OverviewStats{
		HostsByState:    map[string]int{"UP": 0, "DOWN": 0, "UNREACHABLE": 0, "PENDING": 0},
		ServicesByState: map[string]int{"OK": 0, "WARNING": 0, "CRITICAL": 0, "UNKNOWN": 0, "PENDING": 0},
		StorageBackend:  s.StorageBackend(),
		TopImpacts:      []store.ProblemSummary{},
	}

	err := s.inReadOnlyTx(ctx, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue(`
			SELECT
				COUNT(*)::INT,
				COUNT(*) FILTER (WHERE state = 0)::INT,
				COUNT(*) FILTER (WHERE state = 1)::INT,
				COUNT(*) FILTER (WHERE state = 2)::INT,
				COUNT(*) FILTER (WHERE state = 3)::INT,
				COUNT(*) FILTER (WHERE is_problem)::INT,
				COUNT(*) FILTER (WHERE is_impact)::INT,
				COUNT(*) FILTER (WHERE state IN (1, 2) AND NOT acknowledged AND NOT in_downtime AND is_problem)::INT
			FROM host_states
		`)
		batch.Queue(`
			SELECT
				COUNT(*)::INT,
				COUNT(*) FILTER (WHERE state = 0)::INT,
				COUNT(*) FILTER (WHERE state = 1)::INT,
				COUNT(*) FILTER (WHERE state = 2)::INT,
				COUNT(*) FILTER (WHERE state = 3)::INT,
				COUNT(*) FILTER (WHERE state = 4)::INT,
				COUNT(*) FILTER (WHERE has_bp_rule)::INT,
				COUNT(*) FILTER (WHERE is_problem)::INT,
				COUNT(*) FILTER (WHERE is_impact)::INT,
				COUNT(*) FILTER (WHERE state IN (1, 2, 3) AND NOT acknowledged AND NOT in_downtime AND is_problem)::INT
			FROM service_states
		`)
		batch.Queue(`SELECT COUNT(*)::INT, COUNT(*) FILTER (WHERE healthy)::INT FROM daemons`)
		br := tx.SendBatch(ctx, batch)

		var hUp, hDown, hUnreach, hPending, hRoot, hImp, hUnhandled int
		if err := br.QueryRow().Scan(&stats.TotalHosts, &hUp, &hDown, &hUnreach, &hPending, &hRoot, &hImp, &hUnhandled); err != nil {
			_ = br.Close()
			return err
		}
		stats.HostsByState["UP"] = hUp
		stats.HostsByState["DOWN"] = hDown
		stats.HostsByState["UNREACHABLE"] = hUnreach
		stats.HostsByState["PENDING"] = hPending

		var sOK, sWarn, sCrit, sUnk, sPend, sBP, sRoot, sImp, sUnhandled int
		if err := br.QueryRow().Scan(&stats.TotalServices, &sOK, &sWarn, &sCrit, &sUnk, &sPend, &sBP, &sRoot, &sImp, &sUnhandled); err != nil {
			_ = br.Close()
			return err
		}
		stats.ServicesByState["OK"] = sOK
		stats.ServicesByState["WARNING"] = sWarn
		stats.ServicesByState["CRITICAL"] = sCrit
		stats.ServicesByState["UNKNOWN"] = sUnk
		stats.ServicesByState["PENDING"] = sPend
		stats.BPRuleServices = sBP
		stats.RootProblems = hRoot + sRoot
		stats.ImpactedNodes = hImp + sImp
		stats.UnhandledProblems = hUnhandled + sUnhandled

		if err := br.QueryRow().Scan(&stats.DaemonsTotal, &stats.DaemonsHealthy); err != nil {
			_ = br.Close()
			return err
		}
		if err := br.Close(); err != nil {
			return err
		}

		problems, err := rootProblemsQ(ctx, tx, store.ProblemFilter{Limit: store.MaxTopImpacts})
		if err != nil {
			return err
		}
		if problems != nil {
			stats.TopImpacts = problems
		}
		return nil
	})
	return stats, err
}

// GetScheduleQueueStats implements store.ScheduleQueueStatsStore via a single lightweight
// COUNT(*) FILTER batch on hot tables without touching metadata JOINs or long_output blobs.
func (s *Store) GetScheduleQueueStats(ctx context.Context) (store.ScheduleQueueStats, error) {
	var out store.ScheduleQueueStats
	err := s.inReadOnlyTx(ctx, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue(`SELECT COUNT(*) FILTER (WHERE active_checks_enabled AND next_check IS NOT NULL)::INT FROM host_states`)
		batch.Queue(`SELECT COUNT(*) FILTER (WHERE active_checks_enabled AND next_check IS NOT NULL)::INT FROM service_states`)
		batch.Queue(`
			SELECT
				COUNT(*) FILTER (WHERE start_time > NOW())::INT,
				COUNT(*) FILTER (WHERE start_time <= NOW() AND end_time > NOW())::INT
			FROM downtimes
			WHERE ` + downtimePendingSQL)
		br := tx.SendBatch(ctx, batch)
		if err := br.QueryRow().Scan(&out.HostChecks); err != nil {
			_ = br.Close()
			return err
		}
		if err := br.QueryRow().Scan(&out.ServiceChecks); err != nil {
			_ = br.Close()
			return err
		}
		if err := br.QueryRow().Scan(&out.ScheduledDowntimeStart, &out.ScheduledDowntimeEnd); err != nil {
			_ = br.Close()
			return err
		}
		return br.Close()
	})
	return out, err
}
