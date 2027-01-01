// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useReducer } from 'react';
import { ModalDialog } from './ModalDialog';
import { AckOptionsFields } from './commands/AckOptionsFields';
import { DowntimeWindowFields } from './commands/DowntimeWindowFields';
import {
  createCommandModalModel,
  updateCommandModal,
  validateCommandModalSubmission,
} from './commands/commandModalMachine';
import { show, t } from '../i18n/i18n';

export type BulkModalKind = 'ack' | 'downtime' | null;

export interface BulkAckParams {
  comment: string;
  sticky: boolean;
  persistent: boolean;
  notify: boolean;
  /** Also acknowledge the objects that already are. */
  includeAcknowledged: boolean;
}

export interface BulkDowntimeParams {
  comment: string;
  startTime: string;
  endTime: string;
}

interface Props {
  kind: BulkModalKind;
  count: number;
  /** Selected objects left out because they have no problem to acknowledge. */
  skippedCount?: number;
  /** Objects of `count` that are already acknowledged. */
  acknowledgedCount?: number;
  objectLabel: string;
  busy: boolean;
  onClose: () => void;
  onSubmitAck: (params: BulkAckParams) => void;
  onSubmitDowntime: (params: BulkDowntimeParams) => void;
}

export const BulkActionModal: React.FC<Props> = ({
  kind,
  count,
  skippedCount = 0,
  acknowledgedCount = 0,
  objectLabel,
  busy,
  onClose,
  onSubmitAck,
  onSubmitDowntime,
}) => {
  const [model, dispatch] = useReducer(
    updateCommandModal,
    kind,
    (initialKind) => createCommandModalModel(initialKind, Date.now()),
  );

  // Re-initialize cleanly with fresh timestamps whenever opened or closed.
  useEffect(() => {
    if (kind === null) {
      dispatch({ type: 'close' });
    } else {
      dispatch({ type: 'open', kind, nowMs: Date.now() });
    }
  }, [kind]);

  if (!kind || (model.tag !== 'ack' && model.tag !== 'downtime')) return null;

  const leftOut = model.tag === 'ack' && !model.includeAcknowledged ? acknowledgedCount : 0;
  const applyCount = count - leftOut;

  const handleSubmit = (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    const res = validateCommandModalSubmission(model, Date.now(), {
      ackComment: 'Bulk acknowledged via NOC console',
      downtimeComment: 'Bulk scheduled maintenance',
    });
    if (!res.ok) {
      dispatch({ type: 'set_validation_error', error: res.error });
      return;
    }
    if (res.value.kind === 'ack') {
      onSubmitAck({
        comment: res.value.comment,
        sticky: res.value.sticky,
        persistent: res.value.persistent,
        notify: res.value.notify,
        includeAcknowledged: res.value.includeAcknowledged,
      });
    } else if (res.value.kind === 'downtime') {
      onSubmitDowntime({
        comment: res.value.comment,
        startTime: res.value.window.startTime,
        endTime: res.value.window.endTime,
      });
    }
  };

  return (
    <ModalDialog
      open
      busy={busy}
      onClose={onClose}
      title={model.tag === 'ack' ? t('Bulk Acknowledge') : t('Bulk Schedule Downtime')}
      subtitle={t('{count} selected {objectLabel}', { count, objectLabel })}
    >
      <form onSubmit={handleSubmit} className="space-y-4">
        {model.tag === 'downtime' && (
          <DowntimeWindowFields
            idPrefix="bulk-dt"
            groupAriaLabel={t('Bulk downtime duration')}
            durationPreset={model.durationPreset}
            customStart={model.customStart}
            customEnd={model.customEnd}
            onSelectPreset={(value) => dispatch({ type: 'set_duration_preset', value })}
            onChangeCustomStart={(value) => dispatch({ type: 'set_custom_start', value })}
            onChangeCustomEnd={(value) => dispatch({ type: 'set_custom_end', value })}
            disabled={busy}
          />
        )}

        <div>
          <label htmlFor="bulk-note" className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300">
            {t('Note')}
          </label>
          <textarea
            id="bulk-note"
            rows={3}
            value={model.comment}
            disabled={busy}
            onChange={(e) => dispatch({ type: 'set_comment', value: e.target.value })}
            placeholder={t('Reason or ticket reference...')}
            className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm"
          />
        </div>

        {model.tag === 'ack' && (
          <AckOptionsFields
            sticky={model.sticky}
            persistent={model.persistent}
            notify={model.notify}
            disabled={busy}
            onChangeSticky={(value) => dispatch({ type: 'set_sticky', value })}
            onChangePersistent={(value) => dispatch({ type: 'set_persistent', value })}
            onChangeNotify={(value) => dispatch({ type: 'set_notify', value })}
          />
        )}

        {model.tag === 'ack' && acknowledgedCount > 0 && (
          <div className="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-900 dark:text-amber-200">
            <p>
              {t(
                model.includeAcknowledged
                  ? '{count} selected {objectLabel} already acknowledged.'
                  : '{count} selected {objectLabel} already acknowledged will be left as they are.',
                { count: acknowledgedCount, objectLabel },
              )}
            </p>
            <label className="mt-1 flex items-center gap-1.5">
              <input
                type="checkbox"
                checked={model.includeAcknowledged}
                disabled={busy}
                onChange={(e) =>
                  dispatch({ type: 'set_include_acknowledged', value: e.target.checked })
                }
              />
              {t(
                model.notify
                  ? 'Acknowledge them again (notifies their contacts again)'
                  : 'Acknowledge them again',
              )}
            </label>
          </div>
        )}

        {skippedCount > 0 && (
          <p className="text-xs text-slate-600 dark:text-slate-400">
            {t('{count} selected {objectLabel} without any problem will be skipped.', { count: skippedCount, objectLabel })}
          </p>
        )}

        {model.validationError && (
          <div
            role="alert"
            className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
          >
            {show(model.validationError)}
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
            disabled={busy || applyCount <= 0}
            className="rounded-lg bg-sky-700 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
          >
            {busy ? t('Applying…') : t('Apply to {count}', { count: applyCount })}
          </button>
        </div>
      </form>
    </ModalDialog>
  );
};
