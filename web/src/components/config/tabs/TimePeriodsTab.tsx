// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import type { ConfigTimePeriod } from '../../../api/types';
import { summarizeTimePeriod } from '../ConfigTabs';
import { VirtualConfigTable } from '../VirtualConfigTable';
import { t } from '../../../i18n/i18n';

export const TimePeriodsTab: React.FC<{ items: ConfigTimePeriod[] }> = ({ items }) => (
  <VirtualConfigTable
    items={items}
    rowKey={(tp) => tp.name}
    empty={t('No time periods match the current filter.')}
    columns={[
      {
        label: t('Name'),
        width: 'w-[18%]',
        card: 'title',
        className: 'truncate font-mono font-semibold text-sky-700 dark:text-sky-400',
        cell: (tp) => tp.name,
      },
      {
        label: t('Alias'),
        width: 'w-[22%]',
        className: 'truncate text-slate-600 dark:text-slate-300',
        cell: (tp) => tp.alias || '—',
      },
      {
        label: t('Windows'),
        width: 'w-[35%]',
        className: 'font-mono text-[11px] text-slate-600 dark:text-slate-300',
        cell: (tp) => summarizeTimePeriod(tp),
      },
      {
        label: t('Exceptions / Excludes'),
        width: 'w-[25%]',
        className: 'font-mono text-[11px] text-slate-600 dark:text-slate-400 space-y-1',
        cell: (tp) => (
          <>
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
          </>
        ),
      },
    ]}
  />
);
