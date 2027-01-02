// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Bell, BellOff, Check, Clock, PauseCircle, PlayCircle, RefreshCw } from 'lucide-react';
import { t } from '../i18n/i18n';

export type BulkToggleAction =
  | 'disable_notifications'
  | 'enable_notifications'
  | 'disable_checks'
  | 'enable_checks';

interface BulkActionBarProps {
  ariaLabel: string;
  count: number;
  /** How many of them have a problem: the others cannot be acknowledged. */
  problemCount: number;
  objectLabel: string;
  busy: boolean;
  onRecheck: () => void;
  onAck: () => void;
  onDowntime: () => void;
  onToggle?: (action: BulkToggleAction) => void;
  onClear: () => void;
}

export const BulkActionBar: React.FC<BulkActionBarProps> = ({
  ariaLabel,
  count,
  problemCount,
  objectLabel,
  busy,
  onRecheck,
  onAck,
  onDowntime,
  onToggle,
  onClear,
}) => {
  if (count <= 0) return null;

  return (
    <div
      role="region"
      aria-label={ariaLabel}
      className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-sky-500/40 bg-sky-500/10 px-4 py-2.5 text-xs"
    >
      <span className="font-mono font-semibold text-sky-700 dark:text-sky-300">
        {t('{count} {objectLabel} selected', { count, objectLabel })}
      </span>
      <div className="flex flex-wrap items-center gap-2">
        <button
          type="button"
          disabled={busy}
          onClick={onRecheck}
          className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-1 font-medium hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-50"
        >
          <RefreshCw className="h-3 w-3" aria-hidden="true" />{' '}{t('Bulk Recheck')}
        </button>
        <button
          type="button"
          disabled={busy || problemCount === 0}
          title={problemCount === 0 ? t('None of the selected objects has a problem') : undefined}
          onClick={onAck}
          className="inline-flex items-center gap-1 rounded-lg border border-sky-500/40 bg-sky-700 px-3 py-1 font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
        >
          <Check className="h-3 w-3" aria-hidden="true" />{' '}{t('Bulk Ack')}
        </button>
        <button
          type="button"
          disabled={busy}
          onClick={onDowntime}
          className="inline-flex items-center gap-1 rounded-lg border border-amber-500/40 bg-amber-700 px-3 py-1 font-semibold text-white hover:bg-amber-800 disabled:opacity-50"
        >
          <Clock className="h-3 w-3" aria-hidden="true" />{' '}{t('Bulk Downtime')}
        </button>
        {onToggle && (
          <>
            <span
              className="hidden h-4 w-px bg-sky-500/30 sm:inline-block"
              aria-hidden="true"
            />
            <button
              type="button"
              disabled={busy}
              onClick={() => onToggle('disable_notifications')}
              className="inline-flex items-center gap-1 rounded-lg border border-rose-500/35 bg-white dark:bg-slate-900 px-2.5 py-1 font-medium text-rose-800 dark:text-rose-300 hover:bg-rose-500/10 disabled:opacity-50"
            >
              <BellOff className="h-3 w-3" aria-hidden="true" />{' '}{t('Disable Alerts')}
            </button>
            <button
              type="button"
              disabled={busy}
              onClick={() => onToggle('enable_notifications')}
              className="inline-flex items-center gap-1 rounded-lg border border-emerald-500/35 bg-white dark:bg-slate-900 px-2.5 py-1 font-medium text-emerald-800 dark:text-emerald-300 hover:bg-emerald-500/10 disabled:opacity-50"
            >
              <Bell className="h-3 w-3" aria-hidden="true" />{' '}{t('Enable Alerts')}
            </button>
            <button
              type="button"
              disabled={busy}
              onClick={() => onToggle('disable_checks')}
              className="inline-flex items-center gap-1 rounded-lg border border-rose-500/35 bg-white dark:bg-slate-900 px-2.5 py-1 font-medium text-rose-800 dark:text-rose-300 hover:bg-rose-500/10 disabled:opacity-50"
            >
              <PauseCircle className="h-3 w-3" aria-hidden="true" />{' '}{t('Disable Checks')}
            </button>
            <button
              type="button"
              disabled={busy}
              onClick={() => onToggle('enable_checks')}
              className="inline-flex items-center gap-1 rounded-lg border border-emerald-500/35 bg-white dark:bg-slate-900 px-2.5 py-1 font-medium text-emerald-800 dark:text-emerald-300 hover:bg-emerald-500/10 disabled:opacity-50"
            >
              <PlayCircle className="h-3 w-3" aria-hidden="true" />{' '}{t('Enable Checks')}
            </button>
          </>
        )}
        <button
          type="button"
          disabled={busy}
          onClick={onClear}
          className="rounded-lg px-2 py-1 text-slate-600 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200"
        >
          {t('Clear')}
        </button>
      </div>
    </div>
  );
};
