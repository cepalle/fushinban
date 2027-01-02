// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { t } from '../../i18n/i18n';

/** No problem at all, or none that the filters let through: never one for the other. */
export const NoProblem: React.FC<{ narrowed: boolean; onClear: () => void }> = ({ narrowed, onClear }) =>
  narrowed ? (
    <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-12 text-center text-sm text-slate-600 dark:text-slate-400 space-y-3">
      <p>{t('No root problem matches these filters. There may be others.')}</p>
      <button
        type="button"
        onClick={onClear}
        className="rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
      >
        {t('Clear filters')}
      </button>
    </div>
  ) : (
    <div className="rounded-2xl border border-emerald-500/30 bg-emerald-500/5 p-12 text-center text-emerald-800 dark:text-emerald-400">
      {t('Zero root problems detected across the cluster.')}
    </div>
  );
