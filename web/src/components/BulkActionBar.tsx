// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { Check, Clock, RefreshCw } from 'lucide-react';
import { t } from '../i18n/i18n';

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
