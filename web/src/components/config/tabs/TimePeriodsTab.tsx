// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ConfigTimePeriod } from '../../../api/types';
import { summarizeTimePeriod } from '../ConfigTabs';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const TimePeriodsTab: React.FC<{ items: ConfigTimePeriod[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    colWidths={['w-[18%]', 'w-[22%]', 'w-[35%]', 'w-[25%]']}
    emptyText={t('No time periods match the current filter.')}
    headers={
      <tr>
        <th className="px-4 py-2.5">{t('Name')}</th>
        <th className="px-4 py-2.5">{t('Alias')}</th>
        <th className="px-4 py-2.5">{t('Windows')}</th>
        <th className="px-4 py-2.5">{t('Exceptions / Excludes')}</th>
      </tr>
    }
    renderRow={(tp) => (
      <tr
        key={tp.name}
        className="border-b border-slate-200 dark:border-slate-800/70 hover:bg-slate-50 dark:hover:bg-slate-800/40"
      >
        <td data-card="title" className="px-4 py-2.5 truncate font-mono font-semibold text-sky-700 dark:text-sky-400">
          {tp.name}
        </td>
        <td data-label={t('Alias')} className="px-4 py-2.5 truncate text-slate-600 dark:text-slate-300">
          {tp.alias || '—'}
        </td>
        <td data-label={t('Windows')} className="px-4 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-300">
          {summarizeTimePeriod(tp)}
        </td>
        <td data-label={t('Exceptions / Excludes')} className="px-4 py-2.5 font-mono text-[11px] text-slate-600 dark:text-slate-400 space-y-1">
          {tp.exceptions?.map((ex, i) => (
            <div key={i}>{ex.raw || ex.kind}</div>
          ))}
          {tp.exclude && tp.exclude.length > 0 && (
            <div className="text-amber-800 dark:text-amber-400">
              {t('exclude: {names}', { names: tp.exclude.join(', ') })}
            </div>
          )}
          {(!tp.exceptions || tp.exceptions.length === 0) &&
            (!tp.exclude || tp.exclude.length === 0) &&
            '—'}
        </td>
      </tr>
    )}
  />
);
