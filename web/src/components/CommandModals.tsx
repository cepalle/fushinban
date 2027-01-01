// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useReducer, useRef } from 'react';
import { useMutation } from '@tanstack/react-query';
import type { ObjectType } from '../api/types';
import { api, getErrorMessage } from '../api/client';
import { assertNever } from '../utils/assertNever';
import {
  buildAcknowledgeExpireCommand,
  buildCustomNotificationCommand,
} from '../utils/commandBuilder';
import { ModalDialog } from './ModalDialog';
import { AckOptionsFields } from './commands/AckOptionsFields';
import { DowntimeWindowFields } from './commands/DowntimeWindowFields';
import {
  createCommandModalModel,
  updateCommandModal,
  validateCommandModalSubmission,
  type CommandModalKind,
  type CommandModalSubmission,
  type CurrentAck,
} from './commands/commandModalMachine';
import { type Message, msg, show, t } from '../i18n/i18n';

export type ModalKind = CommandModalKind | null;

interface Props {
  kind: ModalKind;
  objectType: ObjectType;
  hostName: string;
  serviceDesc?: string;
  author?: string;
  /** The acknowledgement in force, if any. */
  currentAck?: CurrentAck;
  onClose: () => void;
  onSuccess: () => void;
}

const MODAL_TITLES: Record<CommandModalKind, Message> = {
  ack: msg('Acknowledge Problem'),
  downtime: msg('Schedule Downtime'),
  comment: msg('Add Operator Comment'),
  custom_notification: msg('Send Custom Notification'),
  passive: msg('Submit Passive Check Result'),
};

export const CommandModal: React.FC<Props> = ({
  kind,
  objectType,
  hostName,
  serviceDesc,
  author = 'console',
  currentAck,
  onClose,
  onSuccess,
}) => {
  const alreadyAcknowledged = currentAck !== undefined;
  const [model, dispatch] = useReducer(
    updateCommandModal,
    kind,
    (initialKind) => createCommandModalModel(initialKind, Date.now(), alreadyAcknowledged),
  );
  const alreadyAcknowledgedRef = useRef(alreadyAcknowledged);
  alreadyAcknowledgedRef.current = alreadyAcknowledged;

  useEffect(() => {
    if (kind === null) {
      dispatch({ type: 'close' });
    } else {
      // Read once, when it opens: an acknowledgement that arrives later must not reset the form.
      dispatch({
        type: 'open',
        kind,
        nowMs: Date.now(),
        alreadyAcknowledged: alreadyAcknowledgedRef.current,
      });
    }
  }, [kind]);

  const mutation = useMutation({
    mutationFn: async (submission: CommandModalSubmission) => {
      const nowMs = Date.now();
      switch (submission.kind) {
        case 'ack': {
          if (submission.expireAt) {
            const cmd = buildAcknowledgeExpireCommand(
              {
                objectType,
                hostName,
                serviceDesc,
                sticky: submission.sticky,
                notify: submission.notify,
                persistent: submission.persistent,
                expireAt: submission.expireAt,
                author,
                comment: submission.comment,
              },
              nowMs,
            );
            if (!cmd.ok) {
              throw new Error(show(cmd.error));
            }
            return api.sendRawCommand(cmd.value);
          }
          return api.acknowledge({
            object_type: objectType,
            host_name: hostName,
            service_desc: serviceDesc,
            comment: submission.comment,
            sticky: submission.sticky,
            persistent: submission.persistent,
            notify: submission.notify,
          });
        }
        case 'downtime':
          return api.scheduleDowntime({
            object_type: objectType,
            host_name: hostName,
            service_desc: serviceDesc,
            comment: submission.comment,
            start_time: submission.window.startTime,
            end_time: submission.window.endTime,
          });
        case 'comment':
          return api.addComment({
            object_type: objectType,
            host_name: hostName,
            service_desc: serviceDesc,
            content: submission.content,
            persistent: submission.persistent,
          });
        case 'custom_notification': {
          const cmd = buildCustomNotificationCommand(
            {
              objectType,
              hostName,
              serviceDesc,
              broadcast: submission.broadcast,
              forced: submission.forced,
              author,
              comment: submission.comment,
            },
            nowMs,
          );
          if (!cmd.ok) {
            throw new Error(show(cmd.error));
          }
          return api.sendRawCommand(cmd.value);
        }
        case 'passive':
          return api.submitPassive({
            host_name: hostName,
            service_desc: serviceDesc,
            exit_code: submission.exitCode,
            output: submission.output,
            perfdata_raw: submission.perfRaw,
          });
        default:
          return assertNever(submission, 'CommandModal submission');
      }
    },
    onSuccess: () => {
      onSuccess();
      onClose();
    },
  });

  if (!kind || model.tag === 'closed') return null;

  const target = serviceDesc ? `${hostName} / ${serviceDesc}` : hostName;
  const busy = mutation.isPending;

  const submit = (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    const res = validateCommandModalSubmission(model, Date.now());
    if (!res.ok) {
      dispatch({ type: 'set_validation_error', error: res.error });
      return;
    }
    mutation.mutate(res.value);
  };

  const errMsg =
    show(model.validationError) ||
    (mutation.error ? getErrorMessage(mutation.error, t('Command failed')) : '');

  return (
    <ModalDialog
      open
      busy={busy}
      onClose={onClose}
      title={t(MODAL_TITLES[model.tag])}
      subtitle={target}
    >
      <form onSubmit={submit} className="space-y-4">
        {model.tag === 'ack' && currentAck !== undefined && (
          <div
            role="note"
            className="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-900 dark:text-amber-200"
          >
            <p className="font-semibold">
              {currentAck.author
                ? t('Already acknowledged by {author}.', { author: currentAck.author })
                : t('Already acknowledged.')}
            </p>
            {currentAck.comment && <p className="break-words">“{currentAck.comment}”</p>}
            <p>
              {model.notify
                ? t('The contacts will be notified again.')
                : t('The contacts will not be notified again.')}
            </p>
          </div>
        )}
        {model.tag === 'downtime' && (
          <DowntimeWindowFields
            idPrefix="cmd-dt"
            durationPreset={model.durationPreset}
            customStart={model.customStart}
            customEnd={model.customEnd}
            onSelectPreset={(value) => dispatch({ type: 'set_duration_preset', value })}
            onChangeCustomStart={(value) => dispatch({ type: 'set_custom_start', value })}
            onChangeCustomEnd={(value) => dispatch({ type: 'set_custom_end', value })}
            disabled={busy}
          />
        )}

        {model.tag === 'passive' ? (
          <>
            <div>
              <label htmlFor="cmd-exit-state" className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                {t('Exit State')}
              </label>
              <select
                id="cmd-exit-state"
                value={model.exitCode}
                disabled={busy}
                onChange={(e) => dispatch({ type: 'set_exit_code', value: Number(e.target.value) })}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm"
              >
                <option value={0}>0 — {objectType === 'host' ? 'UP' : 'OK'}</option>
                <option value={1}>1 — {objectType === 'host' ? 'DOWN' : 'WARNING'}</option>
                <option value={2}>2 — {objectType === 'host' ? 'UNREACHABLE' : 'CRITICAL'}</option>
                {objectType !== 'host' && <option value={3}>3 — UNKNOWN</option>}
              </select>
            </div>
            <div>
              <label htmlFor="cmd-passive-output" className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                {t('Output')}
              </label>
              <input
                id="cmd-passive-output"
                value={model.output}
                disabled={busy}
                onChange={(e) => dispatch({ type: 'set_output', value: e.target.value })}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm"
                required
              />
            </div>
            <div>
              <label htmlFor="cmd-passive-perf" className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
                {t('Perfdata (optional)')}
              </label>
              <input
                id="cmd-passive-perf"
                value={model.perfRaw}
                disabled={busy}
                onChange={(e) => dispatch({ type: 'set_perf_raw', value: e.target.value })}
                placeholder="latency=12.4ms;100;200;0"
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm font-mono"
              />
            </div>
          </>
        ) : (
          <div>
            <label htmlFor="cmd-note" className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
              {model.tag === 'comment' || model.tag === 'custom_notification' ? t('Comment') : t('Note')}
            </label>
            <textarea
              id="cmd-note"
              rows={3}
              value={model.comment}
              disabled={busy}
              onChange={(e) => dispatch({ type: 'set_comment', value: e.target.value })}
              required={model.tag === 'comment' || model.tag === 'custom_notification'}
              placeholder={t('Reason or ticket reference...')}
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm"
            />
          </div>
        )}

        {model.tag === 'ack' && (
          <AckOptionsFields
            sticky={model.sticky}
            persistent={model.persistent}
            notify={model.notify}
            expireAt={model.ackExpire}
            expireInputId="cmd-ack-expire"
            disabled={busy}
            onChangeSticky={(value) => dispatch({ type: 'set_sticky', value })}
            onChangePersistent={(value) => dispatch({ type: 'set_persistent', value })}
            onChangeNotify={(value) => dispatch({ type: 'set_notify', value })}
            onChangeExpireAt={(value) => dispatch({ type: 'set_ack_expire', value })}
          />
        )}

        {model.tag === 'custom_notification' && (
          <div className="flex flex-wrap gap-4 text-xs text-slate-700 dark:text-slate-300">
            <label className="flex items-center gap-1.5">
              <input
                type="checkbox"
                checked={model.broadcast}
                disabled={busy}
                onChange={(e) => dispatch({ type: 'set_broadcast', value: e.target.checked })}
              />{' '}{t('Broadcast (all contacts)')}
            </label>
            <label className="flex items-center gap-1.5">
              <input
                type="checkbox"
                checked={model.forced}
                disabled={busy}
                onChange={(e) => dispatch({ type: 'set_forced', value: e.target.checked })}
              />{' '}{t('Forced (ignore downtime/period)')}
            </label>
          </div>
        )}

        {model.tag === 'comment' && (
          <label className="flex items-center gap-1.5 text-xs text-slate-700 dark:text-slate-300">
            <input
              type="checkbox"
              checked={model.persistent}
              disabled={busy}
              onChange={(e) => dispatch({ type: 'set_persistent', value: e.target.checked })}
            />{' '}{t('Persistent')}
          </label>
        )}

        {errMsg && (
          <div
            role="alert"
            className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
          >
            {errMsg}
          </div>
        )}

        <div className="flex justify-end gap-2 pt-2">
          <button
            type="button"
            disabled={busy}
            onClick={onClose}
            className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-700 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
          >
            {t('Cancel')}
          </button>
          <button
            type="submit"
            disabled={busy}
            className="rounded-lg bg-sky-700 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
          >
            {busy ? t('Sending…') : t('Submit')}
          </button>
        </div>
      </form>
    </ModalDialog>
  );
};
