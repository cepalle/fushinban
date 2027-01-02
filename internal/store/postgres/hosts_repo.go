// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"errors"
	"fmt"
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

const hostLongOutputKeepCond = `$44::bool` +
	` OR (EXCLUDED.long_output_sha256 <> '' AND EXCLUDED.long_output_sha256 = host_states.long_output_sha256 AND (` +
	`(length(host_states.long_output_blob) > 0 AND (EXCLUDED.long_output_dict_id IS NOT DISTINCT FROM host_states.long_output_dict_id OR (host_states.long_output_dict_id IS NOT NULL AND EXCLUDED.long_output_dict_id IS NULL)))` +
	` OR (length(EXCLUDED.long_output_blob) = 0 AND length(host_states.long_output_blob) = 0)))`

// hostHotUpsertSQL writes only hot runtime columns on host_states for PostgreSQL HOT updates.
// scheduler_epoch is cluster-wide monotonic (bumped by Arbiter on cross-scheduler reassignment,
// failover, and BootID restarts), so a higher epoch takes ownership cleanly while direct epoch=0
// writes are accepted only while the existing row also has scheduler_epoch=0 (preventing unfenced
// regression of epoch-fenced rows).
// Parameter $44 (bool) signals BrokLongOutputUnchanged so INSERT never poisons long_output_sha256
// and ON CONFLICT preserves all existing long_output columns intact.
const hostHotUpsertSQL = `
INSERT INTO host_states (
	name, realm,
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
	active_modulations, scheduler_name, updated_at,
	scheduler_epoch, brok_seq,
	last_state, event_id, last_event_id, problem_id, last_problem_id,
	check_type, ack_type, ack_author, ack_comment, modified_attributes,
	state_times, check_source, notification_id
) VALUES (
	$1,$2,
	$3,$4,$5,$6,
	$7,$8,$9,$10,CASE WHEN $44::bool THEN '' ELSE $11::text END,$12,$13,
	$14,$15,
	$16,$17,$18,$19,
	$20,$21,$22,$23,
	$24,$25,$26,
	$27,$28,$29,
	$30,$31,$32,
	$33,$34,
	$35,$36,$37,$38,
	$39,$40,$41,
	$42,$43,
	$45,$46,$47,$48,$49,
	$50,$51,$52,$53,$54,
	$55,$56,$57
)
ON CONFLICT (name) DO UPDATE SET
	realm=EXCLUDED.realm,
	state=EXCLUDED.state, state_type=EXCLUDED.state_type,
	attempt=EXCLUDED.attempt, max_attempts=EXCLUDED.max_attempts,
	output=CASE WHEN host_states.output IS DISTINCT FROM EXCLUDED.output THEN EXCLUDED.output ELSE host_states.output END,
	long_output=CASE WHEN ` + hostLongOutputKeepCond + ` THEN host_states.long_output ELSE EXCLUDED.long_output END,
	long_output_dict_id=CASE WHEN ` + hostLongOutputKeepCond + ` THEN host_states.long_output_dict_id ELSE EXCLUDED.long_output_dict_id END,
	long_output_blob=CASE WHEN ` + hostLongOutputKeepCond + ` THEN host_states.long_output_blob ELSE EXCLUDED.long_output_blob END,
	long_output_sha256=CASE WHEN $44::bool THEN host_states.long_output_sha256 WHEN host_states.long_output_sha256 IS DISTINCT FROM EXCLUDED.long_output_sha256 THEN EXCLUDED.long_output_sha256 ELSE host_states.long_output_sha256 END,
	perfdata=CASE WHEN host_states.perfdata IS DISTINCT FROM EXCLUDED.perfdata THEN EXCLUDED.perfdata ELSE host_states.perfdata END,
	perfdata_raw=CASE WHEN host_states.perfdata_raw IS DISTINCT FROM EXCLUDED.perfdata_raw THEN EXCLUDED.perfdata_raw ELSE host_states.perfdata_raw END,
	latency_ms=EXCLUDED.latency_ms, execution_time_ms=EXCLUDED.execution_time_ms,
	last_check=EXCLUDED.last_check, next_check=EXCLUDED.next_check,
	last_state_change=EXCLUDED.last_state_change, last_hard_state_change=EXCLUDED.last_hard_state_change,
	last_hard_state=EXCLUDED.last_hard_state, last_notification=EXCLUDED.last_notification,
	notification_number=EXCLUDED.notification_number, problem_started_at=EXCLUDED.problem_started_at,
	flapping=EXCLUDED.flapping, percent_state_change=EXCLUDED.percent_state_change,
	state_history=CASE WHEN host_states.state_history IS DISTINCT FROM EXCLUDED.state_history THEN EXCLUDED.state_history ELSE host_states.state_history END,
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
	source_problems=CASE WHEN host_states.source_problems IS DISTINCT FROM EXCLUDED.source_problems THEN EXCLUDED.source_problems ELSE host_states.source_problems END,
	impacts=CASE WHEN host_states.impacts IS DISTINCT FROM EXCLUDED.impacts THEN EXCLUDED.impacts ELSE host_states.impacts END,
	active_modulations=CASE WHEN host_states.active_modulations IS DISTINCT FROM EXCLUDED.active_modulations THEN EXCLUDED.active_modulations ELSE host_states.active_modulations END,
	scheduler_name=EXCLUDED.scheduler_name,
	updated_at=EXCLUDED.updated_at,
	scheduler_epoch=EXCLUDED.scheduler_epoch,
	brok_seq=CASE
		WHEN EXCLUDED.scheduler_epoch > host_states.scheduler_epoch THEN EXCLUDED.brok_seq
		ELSE GREATEST(host_states.brok_seq, EXCLUDED.brok_seq)
	END
WHERE EXCLUDED.scheduler_epoch > host_states.scheduler_epoch
   OR (EXCLUDED.scheduler_epoch = host_states.scheduler_epoch
       AND (EXCLUDED.brok_seq >= host_states.brok_seq
            OR (EXCLUDED.scheduler_epoch = 0 AND EXCLUDED.brok_seq = 0 AND host_states.scheduler_epoch = 0)))
`

const hostMetadataUpsertSQL = `
INSERT INTO host_metadata (
	name, alias, address, host_groups, parents,
	check_command, event_handler, event_handler_enabled,
	notes, notes_url, action_url, icon_image, icon_image_alt, coords_2d,
	custom_vars, updated_at, display_name
) VALUES (
	$1,$2,$3,$4,$5,
	$6,$7,$8,
	$9,$10,$11,$12,$13,$14,
	$15,$16,$17
)
ON CONFLICT (name) DO UPDATE SET
	display_name=EXCLUDED.display_name,
	alias=EXCLUDED.alias,
	address=EXCLUDED.address,
	host_groups=EXCLUDED.host_groups,
	parents=EXCLUDED.parents,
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
WHERE host_metadata.alias IS DISTINCT FROM EXCLUDED.alias
   OR host_metadata.display_name IS DISTINCT FROM EXCLUDED.display_name
   OR host_metadata.address IS DISTINCT FROM EXCLUDED.address
   OR host_metadata.host_groups IS DISTINCT FROM EXCLUDED.host_groups
   OR host_metadata.parents IS DISTINCT FROM EXCLUDED.parents
   OR host_metadata.check_command IS DISTINCT FROM EXCLUDED.check_command
   OR host_metadata.event_handler IS DISTINCT FROM EXCLUDED.event_handler
   OR host_metadata.event_handler_enabled IS DISTINCT FROM EXCLUDED.event_handler_enabled
   OR host_metadata.notes IS DISTINCT FROM EXCLUDED.notes
   OR host_metadata.notes_url IS DISTINCT FROM EXCLUDED.notes_url
   OR host_metadata.action_url IS DISTINCT FROM EXCLUDED.action_url
   OR host_metadata.icon_image IS DISTINCT FROM EXCLUDED.icon_image
   OR host_metadata.icon_image_alt IS DISTINCT FROM EXCLUDED.icon_image_alt
   OR host_metadata.coords_2d IS DISTINCT FROM EXCLUDED.coords_2d
   OR host_metadata.custom_vars IS DISTINCT FROM EXCLUDED.custom_vars
`

// hostHotArgs builds the 57-column parameter slice for hostHotUpsertSQL (pre-encoding outside tx).
func hostHotArgs(ctx context.Context, codecStore *Store, h domain.HostStatus, epoch, brokSeq int64, pre *preEncodedLongOutput) ([]any, error) {
	updated := h.UpdatedAt
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	familyKey := outputcodec.FamilyKeyForRealm(h.Realm, string(domain.ObjectHost), h.CheckCommand, "")
	plainLongOut, longOutDictID, longOutBlob, longOutSHA, isUnchanged, err := codecStore.encodeLongOutputForWrite(ctx, familyKey, h.LongOutput, pre)
	if err != nil {
		return nil, err
	}
	pg := textenc.SanitizeUTF8
	encAckComment, err := codecStore.crypto.EncryptWithAAD(pg(h.AckComment), "host_states|"+pg(h.Name)+"|ack_comment")
	if err != nil {
		return nil, err
	}
	return []any{
		pg(h.Name), pg(h.Realm),
		int(h.State), int(h.StateType), h.Attempt, h.MaxAttempts,
		pg(h.Output), plainLongOut, nullableDictID(longOutDictID), nonNilBytes(longOutBlob), pg(longOutSHA), mustJSON(h.Perfdata, "[]"), pg(h.PerfdataRaw),
		h.LatencyMs, h.ExecutionTimeMs,
		h.LastCheck, h.NextCheck, h.LastStateChange, h.LastHardStateChange,
		int(h.LastHardState), h.LastNotification, h.NotificationNumber, h.ProblemStartedAt,
		h.Flapping, h.PercentStateChange, mustJSON(h.StateHistory, "[]"),
		h.Acknowledged, h.InDowntime, h.DowntimeDepth,
		h.ActiveChecksEnabled, h.PassiveChecksEnabled, h.NotificationsEnabled,
		int(h.BusinessImpact), int(h.EffectiveBusinessImpact),
		h.IsProblem, h.IsImpact, mustJSON(h.SourceProblems, "[]"), mustJSON(h.Impacts, "[]"),
		mustJSON(h.ActiveModulations, "[]"), pg(h.SchedulerName), updated,
		epoch, brokSeq, isUnchanged,
		int(h.LastState), int64(h.EventID), int64(h.LastEventID), int64(h.ProblemID), int64(h.LastProblemID),
		h.CheckType, h.AckType, pg(h.AckAuthor), encAckComment, int64(h.ModifiedAttributes),
		h.StateTimes[:], pg(h.CheckSource), int64(h.NotificationID),
	}, nil
}

// hostMetadataArgs builds the 17-column parameter slice for hostMetadataUpsertSQL.
func hostMetadataArgs(h domain.HostStatus) []any {
	updated := h.UpdatedAt
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	pg := textenc.SanitizeUTF8
	return []any{
		pg(h.Name), pg(h.Alias), pg(h.Address), mustJSON(h.HostGroups, "[]"), mustJSON(h.Parents, "[]"),
		pg(h.CheckCommand), pg(h.EventHandler), h.EventHandlerEnabled,
		pg(h.Notes), pg(h.NotesURL), pg(h.ActionURL), pg(h.IconImage), pg(h.IconImageAlt), pg(h.Coords2D),
		mustJSON(h.CustomVars, "{}"), updated, pg(h.DisplayName),
	}
}

const hostSelectCols = `
	hs.name, COALESCE(hm.alias, ''), COALESCE(hm.address, ''), hs.realm,
	COALESCE(hm.host_groups, '[]'::jsonb), COALESCE(hm.parents, '[]'::jsonb),
	hs.state, hs.state_type, hs.attempt, hs.max_attempts,
	hs.output, hs.long_output, COALESCE(hs.long_output_dict_id, 0), hs.long_output_blob, hs.long_output_sha256, hs.perfdata, hs.perfdata_raw,
	hs.latency_ms, hs.execution_time_ms,
	hs.last_check, hs.next_check, hs.last_state_change, hs.last_hard_state_change,
	hs.last_hard_state, hs.last_notification, hs.notification_number, hs.problem_started_at,
	hs.flapping, hs.percent_state_change, hs.state_history,
	hs.acknowledged, hs.in_downtime, hs.downtime_depth,
	hs.active_checks_enabled, hs.passive_checks_enabled, hs.notifications_enabled,
	hs.business_impact, hs.effective_business_impact,
	hs.is_problem, hs.is_impact, hs.source_problems, hs.impacts,
	COALESCE(hm.check_command, ''), COALESCE(hm.event_handler, ''),
	COALESCE(hm.event_handler_enabled, FALSE), hs.active_modulations,
	COALESCE(hm.notes, ''), COALESCE(hm.notes_url, ''), COALESCE(hm.action_url, ''),
	COALESCE(hm.icon_image, ''), COALESCE(hm.icon_image_alt, ''), COALESCE(hm.coords_2d, ''),
	hs.scheduler_name, COALESCE(hm.custom_vars, '{}'::jsonb), hs.updated_at,
	hs.last_state, hs.event_id, hs.last_event_id, hs.problem_id, hs.last_problem_id,
	hs.check_type, hs.ack_type, hs.ack_author, hs.ack_comment, hs.modified_attributes,
	hs.state_times, hs.check_source, hs.notification_id,
	COALESCE(hm.display_name, '')
`

const hostListSelectCols = `
	hs.name, COALESCE(hm.alias, ''), COALESCE(hm.address, ''), hs.realm,
	COALESCE(hm.host_groups, '[]'::jsonb), COALESCE(hm.parents, '[]'::jsonb),
	hs.state, hs.state_type, hs.attempt, hs.max_attempts,
	hs.output, ''::text, 0::int, ''::bytea, hs.long_output_sha256, hs.perfdata, hs.perfdata_raw,
	hs.latency_ms, hs.execution_time_ms,
	hs.last_check, hs.next_check, hs.last_state_change, hs.last_hard_state_change,
	hs.last_hard_state, hs.last_notification, hs.notification_number, hs.problem_started_at,
	hs.flapping, hs.percent_state_change, hs.state_history,
	hs.acknowledged, hs.in_downtime, hs.downtime_depth,
	hs.active_checks_enabled, hs.passive_checks_enabled, hs.notifications_enabled,
	hs.business_impact, hs.effective_business_impact,
	hs.is_problem, hs.is_impact, hs.source_problems, hs.impacts,
	COALESCE(hm.check_command, ''), COALESCE(hm.event_handler, ''),
	COALESCE(hm.event_handler_enabled, FALSE), hs.active_modulations,
	COALESCE(hm.notes, ''), COALESCE(hm.notes_url, ''), COALESCE(hm.action_url, ''),
	COALESCE(hm.icon_image, ''), COALESCE(hm.icon_image_alt, ''), COALESCE(hm.coords_2d, ''),
	hs.scheduler_name, COALESCE(hm.custom_vars, '{}'::jsonb), hs.updated_at,
	hs.last_state, hs.event_id, hs.last_event_id, hs.problem_id, hs.last_problem_id,
	hs.check_type, hs.ack_type, hs.ack_author, hs.ack_comment, hs.modified_attributes,
	hs.state_times, hs.check_source, hs.notification_id,
	COALESCE(hm.display_name, '')
`

func hostCols(omitLongOutput bool) string {
	if omitLongOutput {
		return hostListSelectCols
	}
	return hostSelectCols
}

const hostFromSQL = " FROM host_states hs LEFT JOIN host_metadata hm ON hm.name = hs.name"

type rawHostRow struct {
	host   domain.HostStatus
	dictID int32
	blob   []byte
	sha    string
}

func scanHostRaw(row pgx.Row) (rawHostRow, error) {
	var rh rawHostRow
	var hgroups, parents, perf, hist, sources, impacts, activeMods, cv []byte
	var state, stType, lastHard, lastState, bi, effBI int
	var stateTimes []int64
	err := row.Scan(
		&rh.host.Name, &rh.host.Alias, &rh.host.Address, &rh.host.Realm, &hgroups, &parents,
		&state, &stType, &rh.host.Attempt, &rh.host.MaxAttempts,
		&rh.host.Output, &rh.host.LongOutput, &rh.dictID, &rh.blob, &rh.sha, &perf, &rh.host.PerfdataRaw,
		&rh.host.LatencyMs, &rh.host.ExecutionTimeMs,
		&rh.host.LastCheck, &rh.host.NextCheck, &rh.host.LastStateChange, &rh.host.LastHardStateChange,
		&lastHard, &rh.host.LastNotification, &rh.host.NotificationNumber, &rh.host.ProblemStartedAt,
		&rh.host.Flapping, &rh.host.PercentStateChange, &hist,
		&rh.host.Acknowledged, &rh.host.InDowntime, &rh.host.DowntimeDepth,
		&rh.host.ActiveChecksEnabled, &rh.host.PassiveChecksEnabled, &rh.host.NotificationsEnabled,
		&bi, &effBI,
		&rh.host.IsProblem, &rh.host.IsImpact, &sources, &impacts,
		&rh.host.CheckCommand, &rh.host.EventHandler, &rh.host.EventHandlerEnabled, &activeMods,
		&rh.host.Notes, &rh.host.NotesURL, &rh.host.ActionURL, &rh.host.IconImage, &rh.host.IconImageAlt, &rh.host.Coords2D,
		&rh.host.SchedulerName, &cv, &rh.host.UpdatedAt,
		&lastState, &rh.host.EventID, &rh.host.LastEventID, &rh.host.ProblemID, &rh.host.LastProblemID,
		&rh.host.CheckType, &rh.host.AckType, &rh.host.AckAuthor, &rh.host.AckComment, &rh.host.ModifiedAttributes,
		&stateTimes, &rh.host.CheckSource, &rh.host.NotificationID,
		&rh.host.DisplayName,
	)
	if err != nil {
		return rh, err
	}
	rh.host.State = domain.HostState(state)
	rh.host.StateType = domain.StateType(stType)
	copy(rh.host.StateTimes[:], stateTimes)
	rh.host.LastHardState = domain.HostState(lastHard)
	rh.host.LastState = domain.HostState(lastState)
	rh.host.BusinessImpact = domain.BusinessImpact(bi)
	rh.host.EffectiveBusinessImpact = domain.BusinessImpact(effBI)
	if err := unmarshalJSONB(hgroups, &rh.host.HostGroups); err != nil {
		return rh, fmt.Errorf("decode host %s host_groups: %w", rh.host.Name, err)
	}
	if err := unmarshalJSONB(parents, &rh.host.Parents); err != nil {
		return rh, fmt.Errorf("decode host %s parents: %w", rh.host.Name, err)
	}
	if err := unmarshalJSONB(perf, &rh.host.Perfdata); err != nil {
		return rh, fmt.Errorf("decode host %s perfdata: %w", rh.host.Name, err)
	}
	if err := unmarshalJSONB(hist, &rh.host.StateHistory); err != nil {
		return rh, fmt.Errorf("decode host %s state_history: %w", rh.host.Name, err)
	}
	if err := unmarshalJSONB(sources, &rh.host.SourceProblems); err != nil {
		return rh, fmt.Errorf("decode host %s source_problems: %w", rh.host.Name, err)
	}
	if err := unmarshalJSONB(impacts, &rh.host.Impacts); err != nil {
		return rh, fmt.Errorf("decode host %s impacts: %w", rh.host.Name, err)
	}
	if err := unmarshalJSONB(activeMods, &rh.host.ActiveModulations); err != nil {
		return rh, fmt.Errorf("decode host %s active_modulations: %w", rh.host.Name, err)
	}
	if err := unmarshalJSONB(cv, &rh.host.CustomVars); err != nil {
		return rh, fmt.Errorf("decode host %s custom_vars: %w", rh.host.Name, err)
	}
	return rh, nil
}

func hydrateHostsLongOutputs(ctx context.Context, q rowQuerier, codec *outputcodec.Codec, raw []rawHostRow) ([]domain.HostStatus, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var needIDs []int32
	for i := range raw {
		if len(raw[i].blob) > 0 && raw[i].dictID > 0 {
			if codec == nil {
				return nil, fmt.Errorf("decode host %s long_output: output codec unavailable for dict %d", raw[i].host.Name, raw[i].dictID)
			}
			needIDs = append(needIDs, raw[i].dictID)
		}
	}
	if len(needIDs) > 0 {
		if err := fetchMissingDictsQ(ctx, q, codec, needIDs); err != nil {
			return nil, err
		}
	}
	out := make([]domain.HostStatus, len(raw))
	for i := range raw {
		h := raw[i].host
		if len(raw[i].blob) > 0 {
			if codec == nil {
				return nil, fmt.Errorf("decode host %s long_output: output codec unavailable for dict %d", h.Name, raw[i].dictID)
			}
			decoded, err := codec.Decode(ctx, raw[i].dictID, raw[i].blob)
			raw[i].blob = nil
			if err != nil {
				return nil, fmt.Errorf("decode host %s long_output (dict %d): %w", h.Name, raw[i].dictID, err)
			}
			h.LongOutput = decoded
		}
		out[i] = h
	}
	return out, nil
}

func scanHostRawWithBox(box *cryptobox.Box) func(pgx.Row) (rawHostRow, error) {
	return func(row pgx.Row) (rawHostRow, error) {
		rh, err := scanHostRaw(row)
		if err != nil {
			return rh, err
		}
		rh.host.AckComment = box.DecryptOrPlaceholder(rh.host.AckComment, "host_states|"+rh.host.Name+"|ack_comment")
		return rh, nil
	}
}

func scanHostsFromQuery(ctx context.Context, q rowQuerier, codec *outputcodec.Codec, box *cryptobox.Box, rows pgx.Rows) ([]domain.HostStatus, error) {
	raw, err := scanRows(rows, scanHostRawWithBox(box))
	if err != nil {
		return nil, err
	}
	return hydrateHostsLongOutputs(ctx, q, codec, raw)
}

// UpsertHostStatus writes both hot runtime state and cold metadata atomically.
// If a cached output dictionary was pruned mid-flight (PG 23503 FK violation), it evicts
// the stale codec cache entry and retries once cleanly.
func (s *Store) UpsertHostStatus(ctx context.Context, h domain.HostStatus) error {
	metaArgs := hostMetadataArgs(h)
	for attempt := range 2 {
		hotArgs, err := hostHotArgs(ctx, s, h, 0, 0, nil)
		if err != nil {
			return err
		}
		var rawFK error
		err = s.inTx(ctx, func(tx pgx.Tx) error {
			tag, execErr := tx.Exec(ctx, hostHotUpsertSQL, hotArgs...)
			if execErr != nil {
				if isLongOutputDictFKViolation(execErr) {
					rawFK = execErr
				}
				return execErr
			}
			if tag.RowsAffected() > 0 {
				if _, execErr := tx.Exec(ctx, hostMetadataUpsertSQL, metaArgs...); execErr != nil {
					return execErr
				}
			}
			return nil
		})
		if err != nil {
			if rawFK != nil {
				if id, ok := hotArgs[8].(pgtype.Int4); ok && id.Valid && id.Int32 > 0 && s.outputCodec != nil {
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

func boolCondSQL(col string, want bool) string {
	if want {
		return col + " = TRUE"
	}
	return col + " = FALSE"
}

func appendFacetConds(conds []string, prefix, stateType string, flapping, inDowntime, acknowledged, checksDisabled, notificationsDisabled *bool, arg func(any) string) []string {
	if flapping != nil {
		conds = append(conds, boolCondSQL(prefix+"flapping", *flapping))
	}
	if inDowntime != nil {
		conds = append(conds, boolCondSQL(prefix+"in_downtime", *inDowntime))
	}
	if acknowledged != nil {
		conds = append(conds, boolCondSQL(prefix+"acknowledged", *acknowledged))
	}
	if stRaw := strings.TrimSpace(stateType); stRaw != "" {
		if want, ok := store.ParseStateTypeFilter(stRaw); ok {
			conds = append(conds, prefix+"state_type = "+arg(int(want)))
		} else {
			conds = append(conds, "FALSE")
		}
	}
	if checksDisabled != nil {
		conds = append(conds, boolCondSQL(prefix+"active_checks_enabled", !*checksDisabled))
	}
	if notificationsDisabled != nil {
		conds = append(conds, boolCondSQL(prefix+"notifications_enabled", !*notificationsDisabled))
	}
	return conds
}

func buildHostFilterWhere(f store.HostFilter) (string, []any, bool) {
	var conds []string
	var args []any
	needsMeta := false
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	pg := textenc.SanitizeUTF8
	if f.State != "" {
		if st, ok := domain.ParseHostState(f.State); ok {
			conds = append(conds, "hs.state = "+arg(int(st)))
		}
	}
	if f.Realm != "" {
		conds = append(conds, "hs.realm = "+arg(pg(f.Realm)))
	}
	if f.HostGroup != "" {
		needsMeta = true
		conds = append(conds, "hm.host_groups @> "+arg(mustJSON([]string{pg(f.HostGroup)}, "[]"))+"::jsonb")
	}
	if f.AllowedHosts != nil {
		if len(f.AllowedHosts) == 0 {
			conds = append(conds, "FALSE")
		} else {
			clean := make([]string, len(f.AllowedHosts))
			for i, hn := range f.AllowedHosts {
				clean[i] = pg(hn)
			}
			conds = append(conds, "hs.name = ANY("+arg(clean)+"::text[])")
		}
	}
	if f.Problem {
		conds = append(conds, "hs.state IN (1, 2)")
	}
	if f.Unhandled {
		conds = append(conds, "hs.is_problem = TRUE AND hs.state IN (1, 2) AND hs.acknowledged = FALSE AND hs.in_downtime = FALSE")
	}
	conds = appendFacetConds(conds, "hs.", f.StateType, f.Flapping, f.InDowntime, f.Acknowledged, f.ChecksDisabled, f.NotificationsDisabled, arg)
	if f.Query != "" {
		p := arg(escapeLikePattern(pg(f.Query)))
		// Split metadata trigram search from hot output search via UNION so PostgreSQL uses
		// Bitmap Index Scans on host_metadata GIN pg_trgm indexes instead of a full join scan.
		conds = append(conds, fmt.Sprintf(
			`hs.name IN (SELECT hm_q.name FROM host_metadata hm_q WHERE hm_q.name ILIKE %s ESCAPE '\' OR hm_q.alias ILIKE %s ESCAPE '\' OR hm_q.address ILIKE %s ESCAPE '\' UNION SELECT hs_q.name FROM host_states hs_q WHERE hs_q.output ILIKE %s ESCAPE '\')`,
			p, p, p, p,
		))
	}
	if len(conds) == 0 {
		return "", args, needsMeta
	}
	return " WHERE " + strings.Join(conds, " AND "), args, needsMeta
}

const hostSeverityExpr = "CASE hs.state WHEN 1 THEN 3 WHEN 2 THEN 2 WHEN 0 THEN 1 ELSE 0 END"

func hostStateSeverity(st domain.HostState) int {
	switch st {
	case domain.HostDown:
		return 3
	case domain.HostUnreachable:
		return 2
	case domain.HostUp:
		return 1
	default:
		return 0
	}
}

func hostOrderSQL(sortBy string) string {
	switch store.NormalizeSort(sortBy) {
	case "impact":
		return " ORDER BY hs.effective_business_impact DESC, hs.state DESC, hs.name ASC"
	case "state":
		return " ORDER BY " + hostSeverityExpr + " DESC, hs.effective_business_impact DESC, hs.name ASC"
	default:
		return " ORDER BY hs.name ASC"
	}
}

func identityHydrateHosts(_ context.Context, _ rowQuerier, _ *outputcodec.Codec, rows []domain.HostStatus) ([]domain.HostStatus, error) {
	return rows, nil
}

func (s *Store) ListHosts(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, error) {
	where, args, _ := buildHostFilterWhere(f)
	if f.CompactExport {
		sql, args := appendLimit("SELECT "+hostCompactExportCols+hostFromSQL+where+hostOrderSQL(f.Sort), args, f.Limit, f.Offset)
		out, err := queryRows(ctx, s.pool, scanHostCompactExport(), sql, args...)
		return out, mapPGError(err)
	}
	if f.StatesOnly {
		sql, args := appendLimit("SELECT "+hostSummaryCols+hostFromSQL+where+hostOrderSQL(f.Sort), args, f.Limit, f.Offset)
		out, err := queryRows(ctx, s.pool, scanHostSummary(), sql, args...)
		return out, mapPGError(err)
	}
	sql, args := appendLimit("SELECT "+hostCols(f.OmitLongOutput)+hostFromSQL+where+hostOrderSQL(f.Sort), args, f.Limit, f.Offset)
	out, _, err := readPage(ctx, s, pageQuery{sql: sql, args: args, codec: s.outputCodec}, scanHostRawWithBox(s.crypto), hydrateHostsLongOutputs)
	return out, err
}

func hostCountSQL(where string, needsMeta bool) string {
	if needsMeta {
		return "SELECT COUNT(*)::INT" + hostFromSQL + where
	}
	return "SELECT COUNT(*)::INT FROM host_states hs" + where
}

func buildHostHasMoreSQL(where string, needsMeta bool, args []any, maxRows int) (string, []any) {
	outArgs := append([]any(nil), args...)
	outArgs = append(outArgs, max(maxRows, 0))
	from := " FROM host_states hs"
	if needsMeta {
		from = hostFromSQL
	}
	return fmt.Sprintf("SELECT EXISTS (SELECT 1%s%s LIMIT 1 OFFSET $%d)", from, where, len(outArgs)), outArgs
}

var _ store.ExportTruncatedProber = (*Store)(nil)

// HasMoreHostsThan implements store.ExportTruncatedProber via a bounded LIMIT 1 OFFSET maxRows
// existence probe instead of an unbounded COUNT(*).
func (s *Store) HasMoreHostsThan(ctx context.Context, f store.HostFilter, maxRows int) (bool, error) {
	where, whereArgs, needsMeta := buildHostFilterWhere(f)
	sql, args := buildHostHasMoreSQL(where, needsMeta, whereArgs, maxRows)
	var exists bool
	if err := s.pool.QueryRow(ctx, sql, args...).Scan(&exists); err != nil {
		return false, mapPGError(err)
	}
	return exists, nil
}

// ListHostsPage reads a page and the exact total in the same snapshot.
func (s *Store) ListHostsPage(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, int, error) {
	where, whereArgs, needsMeta := buildHostFilterWhere(f)
	q := pageQuery{countSQL: hostCountSQL(where, needsMeta), countArgs: whereArgs, offset: max(f.Offset, 0)}
	if f.CompactExport {
		q.sql, q.args = appendLimit("SELECT "+hostCompactExportCols+hostFromSQL+where+hostOrderSQL(f.Sort), whereArgs, f.Limit, f.Offset)
		return readPage(ctx, s, q, scanHostCompactExport(), identityHydrateHosts)
	}
	q.codec = s.outputCodec
	q.sql, q.args = appendLimit("SELECT "+hostCols(f.OmitLongOutput)+hostFromSQL+where+hostOrderSQL(f.Sort), whereArgs, f.Limit, f.Offset)
	return readPage(ctx, s, q, scanHostRawWithBox(s.crypto), hydrateHostsLongOutputs)
}

func appendWhereCond(baseWhere, extra string) string {
	if baseWhere == "" {
		return " WHERE " + extra
	}
	return baseWhere + " AND " + extra
}

func buildHostKeysetSQL(f store.HostFilter, sortKey, baseWhere string, baseArgs []any, hasCursor bool, cur store.HostCursor) (string, []any) {
	args := append([]any(nil), baseArgs...)
	cols := hostCols(f.OmitLongOutput)
	if f.CompactExport {
		cols = hostCompactExportCols
	}

	if !hasCursor || sortKey == "name" {
		pageWhere := baseWhere
		if hasCursor {
			args = append(args, cur.Name)
			pageWhere = appendWhereCond(pageWhere, fmt.Sprintf("hs.name > $%d", len(args)))
		}
		sql := "SELECT " + cols + hostFromSQL + pageWhere + hostOrderSQL(sortKey)
		if f.Limit > 0 {
			return appendLimit(sql, args, f.Limit+1, 0)
		}
		return sql, args
	}

	// Mixed-direction keyset pagination (impact DESC / state DESC / name ASC):
	// Split into 3 mutually exclusive equality-constrained branches wrapped in UNION ALL
	// so PostgreSQL performs O(log N + limit) B-tree seeks on idx_host_states_sort_impact
	// or idx_host_states_state_sort instead of scanning across a disjunction.
	var b1, b2, b3, orderIn, orderOut string
	if sortKey == "impact" {
		biIdx := len(args) + 1
		stIdx := len(args) + 2
		nIdx := len(args) + 3
		args = append(args, cur.Impact, cur.State, cur.Name)
		b1 = fmt.Sprintf("hs.effective_business_impact = $%d AND hs.state = $%d AND hs.name > $%d", biIdx, stIdx, nIdx)
		b2 = fmt.Sprintf("hs.effective_business_impact = $%d AND hs.state < $%d", biIdx, stIdx)
		b3 = fmt.Sprintf("hs.effective_business_impact < $%d", biIdx)
		orderIn = " ORDER BY hs.effective_business_impact DESC, hs.state DESC, hs.name ASC"
		orderOut = " ORDER BY u.effective_business_impact DESC, u.state DESC, u.name ASC"
	} else {
		sevIdx := len(args) + 1
		biIdx := len(args) + 2
		nIdx := len(args) + 3
		args = append(args, hostStateSeverity(domain.HostState(cur.State)), cur.Impact, cur.Name)
		b1 = fmt.Sprintf("("+hostSeverityExpr+") = $%d AND hs.effective_business_impact = $%d AND hs.name > $%d", sevIdx, biIdx, nIdx)
		b2 = fmt.Sprintf("("+hostSeverityExpr+") = $%d AND hs.effective_business_impact < $%d", sevIdx, biIdx)
		b3 = fmt.Sprintf("("+hostSeverityExpr+") < $%d", sevIdx)
		orderIn = " ORDER BY " + hostSeverityExpr + " DESC, hs.effective_business_impact DESC, hs.name ASC"
		orderOut = " ORDER BY (CASE u.state WHEN 1 THEN 3 WHEN 2 THEN 2 WHEN 0 THEN 1 ELSE 0 END) DESC, u.effective_business_impact DESC, u.name ASC"
	}

	limitSQL := ""
	if f.Limit > 0 {
		args = append(args, f.Limit+1)
		limitSQL = fmt.Sprintf(" LIMIT $%d", len(args))
	}
	branch := func(cond string) string {
		return "(SELECT " + cols + hostFromSQL + appendWhereCond(baseWhere, cond) + orderIn + limitSQL + ")"
	}
	sql := "SELECT * FROM (" + branch(b1) + " UNION ALL " + branch(b2) + " UNION ALL " + branch(b3) + ") u" + orderOut + limitSQL
	return sql, args
}

// ListHostsKeyset performs O(log N + limit) cursor-based pagination over host_states + host_metadata.
// The total is exact and comes from the same snapshot as the page, or is -1 when f.SkipCount is set.
func (s *Store) ListHostsKeyset(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, string, int, error) {
	where, whereArgs, needsMeta := buildHostFilterWhere(f)
	sortKey := store.NormalizeSort(f.Sort)
	var cur store.HostCursor
	if f.Cursor != "" {
		var err error
		if cur, err = store.DecodeHostCursor(f.Cursor, sortKey); err != nil {
			return nil, "", 0, err
		}
		cur.Name = textenc.SanitizeUTF8(cur.Name)
	}
	var q pageQuery
	q.sql, q.args = buildHostKeysetSQL(f, sortKey, where, whereArgs, f.Cursor != "", cur)
	if !f.SkipCount {
		q.countSQL, q.countArgs = hostCountSQL(where, needsMeta), whereArgs
	}
	var (
		out   []domain.HostStatus
		total int
		err   error
	)
	if f.CompactExport {
		out, total, err = readPage(ctx, s, q, scanHostCompactExport(), identityHydrateHosts)
	} else {
		if !f.OmitLongOutput {
			q.codec = s.outputCodec
		}
		out, total, err = readPage(ctx, s, q, scanHostRawWithBox(s.crypto), hydrateHostsLongOutputs)
	}
	if err != nil {
		return nil, "", 0, err
	}
	out, next := store.CutPage(out, f.Limit, func(h *domain.HostStatus) string { return store.EncodeHostCursor(sortKey, h) })
	return out, next, total, nil
}

func (s *Store) GetHost(ctx context.Context, name string) (*domain.HostStatus, error) {
	rh, err := scanHostRawWithBox(s.crypto)(s.pool.QueryRow(ctx, "SELECT "+hostSelectCols+hostFromSQL+" WHERE hs.name = $1", textenc.SanitizeUTF8(name)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, mapPGError(err)
	}
	out, err := hydrateHostsLongOutputs(ctx, s.pool, s.outputCodec, []rawHostRow{rh})
	if err != nil {
		return nil, mapPGError(err)
	}
	return &out[0], nil
}

// GetHostsByNames fetches multiple hosts in a single SQL query using ANY($1::text[]),
// deduplicating input names and returning matches ordered by host name ASC.
func (s *Store) GetHostsByNames(ctx context.Context, names []string, omitLongOutput bool) ([]domain.HostStatus, error) {
	if len(names) == 0 {
		return nil, ctx.Err()
	}
	uniq := sortedUnique(names)
	rows, err := s.pool.Query(ctx,
		"SELECT "+hostCols(omitLongOutput)+hostFromSQL+" WHERE hs.name = ANY($1::text[]) ORDER BY hs.name ASC",
		uniq,
	)
	if err != nil {
		return nil, mapPGError(err)
	}
	var codec *outputcodec.Codec
	if !omitLongOutput {
		codec = s.outputCodec
	}
	out, err := scanHostsFromQuery(ctx, s.pool, codec, s.crypto, rows)
	return out, mapPGError(err)
}

// ListImpactSubgraph returns a bounded host/service subgraph (<= maxNodes) scoped
// to root (following impacts, source_problems, and parent->child host links) or to
// top root-problem / impacted / BP-rule nodes when root is empty.
func (s *Store) ListImpactSubgraph(ctx context.Context, root string, maxNodes int) ([]domain.HostStatus, []domain.ServiceStatus, error) {
	if maxNodes <= 0 {
		maxNodes = 200
	} else if maxNodes > 1000 {
		maxNodes = 1000
	}

	var (
		hosts []domain.HostStatus
		svcs  []domain.ServiceStatus
	)
	trimmedRoot := textenc.SanitizeUTF8(strings.TrimSpace(root))
	err := s.inReadOnlyTx(ctx, func(tx pgx.Tx) error {
		var err error
		if trimmedRoot == "" {
			hosts, svcs, err = listTopImpactSubgraphTx(ctx, tx, s.outputCodec, s.crypto, maxNodes)
		} else {
			hosts, svcs, err = listRootedImpactSubgraphTx(ctx, tx, s.outputCodec, s.crypto, trimmedRoot, maxNodes)
		}
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return hosts, svcs, nil
}

func listTopImpactSubgraphTx(ctx context.Context, tx pgx.Tx, codec *outputcodec.Codec, box *cryptobox.Box, maxNodes int) ([]domain.HostStatus, []domain.ServiceStatus, error) {
	var hosts []domain.HostStatus
	var svcs []domain.ServiceStatus

	queryHosts := func(where string, limit int) error {
		if limit <= 0 {
			return nil
		}
		rows, err := tx.Query(ctx,
			"SELECT "+hostListSelectCols+hostFromSQL+where+" ORDER BY hs.is_problem DESC, hs.effective_business_impact DESC, hs.state DESC, hs.name ASC LIMIT $1",
			limit,
		)
		if err != nil {
			return err
		}
		batch, err := scanHostsFromQuery(ctx, tx, nil, box, rows)
		if err != nil {
			return err
		}
		hosts = append(hosts, batch...)
		return nil
	}

	querySvcs := func(where string, limit int) error {
		if limit <= 0 {
			return nil
		}
		rows, err := tx.Query(ctx,
			"SELECT "+serviceListSelectCols+serviceFromSQL+where+" ORDER BY ss.is_problem DESC, ss.effective_business_impact DESC, ss.state DESC, ss.host_name ASC, ss.description ASC LIMIT $1",
			limit,
		)
		if err != nil {
			return err
		}
		batch, err := scanServicesFromQuery(ctx, tx, nil, box, rows)
		if err != nil {
			return err
		}
		svcs = append(svcs, batch...)
		return nil
	}

	if err := queryHosts(" WHERE hs.is_problem = TRUE OR hs.is_impact = TRUE", maxNodes); err != nil {
		return nil, nil, err
	}
	if err := querySvcs(" WHERE ss.is_problem = TRUE OR ss.is_impact = TRUE OR ss.has_bp_rule = TRUE", maxNodes-len(hosts)); err != nil {
		return nil, nil, err
	}
	if len(hosts) == 0 && len(svcs) == 0 {
		if err := queryHosts("", maxNodes); err != nil {
			return nil, nil, err
		}
		if err := querySvcs("", maxNodes-len(hosts)); err != nil {
			return nil, nil, err
		}
	}
	return hosts, svcs, nil
}

func listRootedImpactSubgraphTx(ctx context.Context, tx pgx.Tx, codec *outputcodec.Codec, box *cryptobox.Box, root string, maxNodes int) ([]domain.HostStatus, []domain.ServiceStatus, error) {
	visitedHosts := make(map[string]bool)
	visitedSvcs := make(map[domain.ServiceKey]bool)
	var hostFrontier []string
	var svcFrontier []domain.ServiceKey

	enqueueRef := func(ref string) {
		h, d, isSvc := store.ParseSubgraphRef(ref)
		if h == "" {
			return
		}
		if isSvc {
			k := domain.ServiceKey{HostName: h, Description: d}
			if !visitedSvcs[k] {
				visitedSvcs[k] = true
				svcFrontier = append(svcFrontier, k)
			}
			return
		}
		if !visitedHosts[h] {
			visitedHosts[h] = true
			hostFrontier = append(hostFrontier, h)
		}
	}

	enqueueRef(root)

	var hosts []domain.HostStatus
	var svcs []domain.ServiceStatus

	for (len(hostFrontier) > 0 || len(svcFrontier) > 0) && len(hosts)+len(svcs) < maxNodes {
		remaining := maxNodes - (len(hosts) + len(svcs))

		if len(hostFrontier) > 0 && remaining > 0 {
			batchHosts := hostFrontier
			hostFrontier = nil

			rows, err := tx.Query(ctx,
				"SELECT "+hostListSelectCols+hostFromSQL+" WHERE hs.name = ANY($1) ORDER BY hs.name ASC LIMIT $2",
				batchHosts, remaining,
			)
			if err != nil {
				return nil, nil, err
			}
			batch, err := scanHostsFromQuery(ctx, tx, nil, box, rows)
			if err != nil {
				return nil, nil, err
			}
			var loadedNames []string
			for _, h := range batch {
				hosts = append(hosts, h)
				loadedNames = append(loadedNames, h.Name)
				for _, imp := range h.Impacts {
					enqueueRef(imp)
				}
				for _, sp := range h.SourceProblems {
					enqueueRef(sp)
				}
			}

			// Follow static parent->child links via GIN jsonb_ops index on host_metadata(parents),
			// excluding already-visited hosts so unvisited children are never displaced by LIMIT.
			if len(loadedNames) > 0 && len(hosts)+len(svcs) < maxNodes {
				visitedNames := make([]string, 0, len(visitedHosts))
				for name := range visitedHosts {
					visitedNames = append(visitedNames, name)
				}
				childRows, err := tx.Query(ctx, `
					SELECT hm.name
					FROM host_metadata hm
					WHERE hm.parents ?| $1::text[]
					  AND NOT (hm.name = ANY($3::text[]))
					ORDER BY hm.name ASC
					LIMIT $2
				`, loadedNames, maxNodes-(len(hosts)+len(svcs)), visitedNames)
				if err != nil {
					return nil, nil, err
				}
				for childRows.Next() {
					var child string
					if scanErr := childRows.Scan(&child); scanErr != nil {
						childRows.Close()
						return nil, nil, scanErr
					}
					enqueueRef(child)
				}
				if err := childRows.Err(); err != nil {
					childRows.Close()
					return nil, nil, err
				}
				childRows.Close()
			}
		}

		remaining = maxNodes - (len(hosts) + len(svcs))
		if len(svcFrontier) > 0 && remaining > 0 {
			batchSvcs := svcFrontier
			svcFrontier = nil

			hNames := make([]string, len(batchSvcs))
			descs := make([]string, len(batchSvcs))
			for i, k := range batchSvcs {
				hNames[i] = k.HostName
				descs[i] = k.Description
			}
			rows, err := tx.Query(ctx,
				"SELECT "+serviceListSelectCols+serviceFromSQL+
					" JOIN UNNEST($1::text[], $2::text[]) AS req(h, d) ON ss.host_name = req.h AND ss.description = req.d"+
					" ORDER BY ss.host_name ASC, ss.description ASC LIMIT $3",
				hNames, descs, remaining,
			)
			if err != nil {
				return nil, nil, err
			}
			batch, err := scanServicesFromQuery(ctx, tx, nil, box, rows)
			if err != nil {
				return nil, nil, err
			}
			for _, svc := range batch {
				svcs = append(svcs, svc)
				for _, imp := range svc.Impacts {
					enqueueRef(imp)
				}
				for _, sp := range svc.SourceProblems {
					enqueueRef(sp)
				}
			}
		}
	}

	return hosts, svcs, nil
}
